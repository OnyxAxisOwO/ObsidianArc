package oauth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/database"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
)

// Turning "GitHub says this is user 4218" into an account of this instance's.
//
// Three outcomes, in this order: the identity is already connected and its
// account signs in; the provider has proved an address this instance already
// holds, and the two are the same person; or nobody here is that person yet
// and an account is opened. The order is the whole design — the subject is
// the identity, and the address is only ever a way to recognise an account
// that predates the connection.

var (
	// The address is spoken for and this sign-in may not adopt it: either the
	// operator turned that off, or the account already answers to a different
	// account at the same provider. Both have the same remedy, which is to
	// sign in the usual way and connect from the settings screen.
	ErrAddressTaken = errors.New("oauth: an account here already uses that address")
	// A provider identity nobody knows, on an instance that does not open
	// accounts this way.
	ErrSignupClosed = errors.New("oauth: this server does not open accounts from a provider sign-in")
	// Removing this connection would leave no way into the account.
	ErrLastWayIn = errors.New("oauth: this is the only way left into this account")
	// A connection whose subject a plugin bound to an account field (see
	// BindSubject) is kept for the life of the account: removing it would
	// leave the field's value on the account with no way left to prove it.
	ErrOIDCPinned          = errors.New("oauth: an OpenID Connect connection cannot be removed")
	ErrNotConnected        = errors.New("oauth: that provider is not connected to this account")
	errNeedsEmailScreening = errors.New("oauth: email screening must run before opening this account")
	ErrPasswordNotAllowed  = errors.New("oauth: password setting is not allowed for third-party signup")
	// The operator's sign-up challenge stands in front of the account this
	// sign-in would open, and the sign-in did not pass it at the sign-up door.
	ErrSignupChallengeRequired = errors.New("oauth: a sign-up challenge must be passed before this server opens an account")
	// A plugin's sign-up guard turned this sign-up away, or could not answer
	// for it. A guard that cannot answer refuses, and so does this.
	ErrSignupRefused     = errors.New("oauth: a sign-up guard refused this sign-up")
	errNeedsSignupGuards = errors.New("oauth: sign-up guards must run before opening this account")
	// The pending sign-up ticket was already consumed by another request.
	ErrStaleSignup = errors.New("oauth: that sign-up ticket has already been spent")
)

// MoreDetailsNeeded says the sign-in stopped one step short.
//
// The instance requires something no provider has to give — a plugin's
// account field, or an address where the provider proved none — so the person has to be asked
// before an account can be opened for them. Nothing has been written when this
// is returned: the answer is a form, not an apology, and the account is opened
// by Complete once it comes back.
type MoreDetailsNeeded struct {
	Identity Identity
	Missing  auth.Missing
}

func (e *MoreDetailsNeeded) Error() string {
	return "oauth: this sign-in needs details the provider could not supply"
}

// Admission is what the sign-up door says about a sign-in that may end in a new
// account. Only the handler knows which door the browser came through and
// whether the challenge there was passed, so the handler decides and resolve
// enforces it.
//
// The zero value is not cleared. A caller that does not decide is refused a new
// account on an instance with people on it, rather than being handed one.
type Admission struct {
	// The sign-up challenge does not stand in the way of this sign-in: it is
	// switched off, or this sign-in passed it at the sign-up door.
	SignUpCleared bool
}

// Details are those answers.
type Details struct {
	Username string
	Password string
	// Plugin account fields the completion form asked for, by key.
	Fields map[string]string
	Email  string
	// Empty unless MissingFor asked for one (an invite-only instance) and
	// the completion form was shown it.
	Invite        string
	LegalAccepted map[string]bool
	// Optional single-use pending signup ticket spent atomically inside the
	// account-creation transaction so replaying the cookie cannot open a second
	// account or spend another invite code.
	TicketNonce  string
	TicketExpiry int64
}

// credentials names the three settings each provider is configured with.
//
// A map rather than a key built out of the provider id, so that the strings
// here are the same constants the settings screen and the writable list use,
// and TestEveryProviderHasItsSettings can tell when a provider is added
// without them.
var credentials = map[string][]string{
	"github": {settings.OAuthGitHubEnabled, settings.OAuthGitHubID, settings.OAuthGitHubSecret},
	"google": {settings.OAuthGoogleEnabled, settings.OAuthGoogleID, settings.OAuthGoogleSecret},
	"oidc": {
		settings.OAuthOIDCEnabled,
		settings.OAuthOIDCClientID,
		settings.OAuthOIDCClientSecret,
		settings.OAuthOIDCIssuer,
		settings.OAuthOIDCDisplayName,
		settings.OAuthOIDCScopes,
		settings.OAuthOIDCAuthURL,
		settings.OAuthOIDCTokenURL,
		settings.OAuthOIDCUserInfoURL,
		settings.OAuthOIDCTrustEmail,
		settings.OAuthOIDCOnlySignup,
		settings.OAuthOIDCRequireCompletion,
	},
}

type Service struct {
	db       *database.DB
	store    *Store
	users    *user.Store
	auth     *auth.Service
	settings *settings.Service

	// What a sign-up through a provider asks before it opens an account: the
	// plugin guards that stand in front of sign-up, which the auth service owns.
	// Nil is off, as every optional hook here is, so a service built without
	// them runs without them; server.go always sets it.
	SignupGuards func(ctx context.Context, ip, username string) (auth.Verdict, error)

	discoveryMu   sync.Mutex
	cachedIssuer  string
	cachedDoc     oidcDiscovery
	cachedExpires time.Time

	// Set by the plugin that owns it, if any: during setup, or when one is
	// installed or removed while the server runs.
	bindingMu sync.RWMutex
	binding   *SubjectBinding
}

// SubjectBinding ties one provider's subject to an account field: an
// identity provider that vouches for the value itself — a community's own
// sign-in, whose subject is the member's number there — proves it the way a
// confirmed address is proved. With a binding in place, a sign-in whose
// subject Matches reaches the account already carrying that value, a new
// account opens with it filled in, connecting from the settings screen writes
// it onto an account that has none, and the connection can no longer be
// removed.
type SubjectBinding struct {
	Provider string
	// The key of a unique user field (see user.DefineField).
	Field string
	// Whether this subject is a value of the field at all. A provider that
	// sometimes hands out something else is left to behave like any other.
	Matches func(subject string) bool
}

// BindSubject installs b. One binding per instance: two plugins that both
// claimed a provider's subject would each be right about a different field.
func (s *Service) BindSubject(b SubjectBinding) {
	if err := s.TryBindSubject(b); err != nil {
		panic(err.Error())
	}
}

// TryBindSubject is BindSubject for a plugin installed while the server
// runs, where a second claim on the provider is an answer for the operator
// and not a bug to crash on.
func (s *Service) TryBindSubject(b SubjectBinding) error {
	s.bindingMu.Lock()
	defer s.bindingMu.Unlock()
	if s.binding != nil {
		return errors.New("oauth: a subject binding is already installed")
	}
	s.binding = &b
	return nil
}

// SubjectBindingField is the account field the installed binding writes, or
// "" when there is none — how an install finds out whether the provider's
// subject is already spoken for.
func (s *Service) SubjectBindingField() string {
	s.bindingMu.RLock()
	defer s.bindingMu.RUnlock()
	if s.binding == nil {
		return ""
	}
	return s.binding.Field
}

// UnbindSubject removes the binding on field, if that is the one installed,
// for the plugin that owns the field being removed.
func (s *Service) UnbindSubject(field string) {
	s.bindingMu.Lock()
	defer s.bindingMu.Unlock()
	if s.binding != nil && s.binding.Field == field {
		s.binding = nil
	}
}

// bound is the binding in force: installed, and its field one the accounts
// table is read with now. A binding whose plugin is switched off would write
// a column no query names — or one uninstalling has dropped.
func (s *Service) bound() *SubjectBinding {
	s.bindingMu.RLock()
	binding := s.binding
	s.bindingMu.RUnlock()
	if binding == nil || !s.users.HasField(binding.Field) {
		return nil
	}
	return binding
}

// boundValue is the field and value identity's subject stands for, or "".
func (s *Service) boundValue(identity Identity) (string, string) {
	binding := s.bound()
	if binding == nil || identity.Provider != binding.Provider {
		return "", ""
	}
	if binding.Matches != nil && !binding.Matches(identity.Subject) {
		return "", ""
	}
	return binding.Field, identity.Subject
}

// SuggestedFields is what the completion form arrives filled with: the
// bound field's value, when this identity's subject is one.
func (s *Service) SuggestedFields(provider, subject string) map[string]string {
	field, value := s.boundValue(Identity{Provider: provider, Subject: subject})
	if field == "" {
		return map[string]string{}
	}
	return map[string]string{field: value}
}

func NewService(
	db *database.DB, store *Store, users *user.Store, authService *auth.Service, set *settings.Service,
) *Service {
	return &Service{db: db, store: store, users: users, auth: authService, settings: set}
}

// Enabled reports whether the operator has both switched this provider on and
// finished configuring it. A button drawn for a provider with no client id is
// a button that leads to an apology.
func (s *Service) Enabled(providerID string) bool {
	keys, known := credentials[providerID]
	if !known {
		return false
	}
	return s.settings.Bool(keys[0]) && s.Credentials(providerID).configuredFor(providerID)
}

func (s *Service) Credentials(providerID string) Credentials {
	keys, known := credentials[providerID]
	if !known {
		return Credentials{}
	}
	values := s.settings.Values(keys)
	creds := Credentials{
		ClientID:     strings.TrimSpace(values[keys[1]]),
		ClientSecret: strings.TrimSpace(values[keys[2]]),
	}
	if providerID == "oidc" {
		creds.Issuer = strings.TrimSpace(values[settings.OAuthOIDCIssuer])
		creds.DisplayName = strings.TrimSpace(values[settings.OAuthOIDCDisplayName])
		if scopes := strings.TrimSpace(values[settings.OAuthOIDCScopes]); scopes != "" {
			creds.Scopes = strings.Fields(scopes)
		}
		creds.AuthURL = strings.TrimSpace(values[settings.OAuthOIDCAuthURL])
		creds.TokenURL = strings.TrimSpace(values[settings.OAuthOIDCTokenURL])
		creds.UserInfoURL = strings.TrimSpace(values[settings.OAuthOIDCUserInfoURL])
		creds.TrustEmail = strings.EqualFold(strings.TrimSpace(values[settings.OAuthOIDCTrustEmail]), "true")
	}
	return creds
}

// RequireForAll reports whether the operator has switched on the "every
// account must bind OIDC" policy. Separate from Enabled("oidc"): a policy
// left on after the provider itself was switched off would otherwise hold
// every account at a binding screen with no button that could ever satisfy
// it, so the gate below treats an unavailable provider as the policy having
// nothing to ask for yet.
func (s *Service) RequireForAll() bool {
	return s.settings.Bool(settings.OAuthOIDCRequireForAll) && s.Enabled("oidc")
}

// MustBindOIDC reports whether this account is being held for want of an
// OpenID Connect connection. True only once the identity lookup below
// confirms none exists — the account's own field is not enough by itself,
// the way TwoFactorEnabled is, because binding an identity happens through
// this package's own Connect and this is the one place that would otherwise
// duplicate that read.
func (s *Service) MustBindOIDC(ctx context.Context, account user.User) (bool, error) {
	if !s.RequireForAll() {
		return false, nil
	}
	bound, err := s.store.HasProvider(ctx, nil, account.ID, "oidc", s.Credentials("oidc").identitySource("oidc"))
	if err != nil {
		return false, err
	}
	return !bound, nil
}

// DisplayName returns the label for a provider button or connection.
func (s *Service) DisplayName(providerID string) string {
	if providerID == "oidc" {
		if custom := strings.TrimSpace(s.settings.Get(settings.OAuthOIDCDisplayName)); custom != "" {
			return custom
		}
	}
	if p := ByID(providerID); p != nil {
		return p.Name
	}
	return providerID
}

// SignIn resolves a provider's answer to an account, opening one if this
// instance allows it.
//
// It returns MoreDetailsNeeded rather than opening an account that would break
// one of this instance's registration rules. See resolve. adm is what the
// sign-up door decided for this sign-in; see Admission.
func (s *Service) SignIn(ctx context.Context, identity Identity, adm Admission, ip, ua string) (user.User, error) {
	return s.resolve(ctx, identity, Details{}, true, adm, ip, ua)
}

// Complete opens the account SignIn stopped short of, with the answers the
// person has since given.
//
// The same resolution runs again from the top rather than picking up where it
// left off: minutes have passed while a form was being filled in, and in that
// time the identity may have been connected in another tab, the instance may
// have closed registration, or somebody else may have taken the address. What
// was true when the question was asked is not what decides.
func (s *Service) Complete(
	ctx context.Context, identity Identity, details Details, adm Admission, ip, ua string,
) (user.User, error) {
	return s.resolve(ctx, identity, details, false, adm, ip, ua)
}

// resolve is both of the above. `ask` is what separates them: the first pass
// may stop and ask, the second has the answers and must either open the
// account or be refused.
func (s *Service) resolve(
	ctx context.Context, identity Identity, details Details, ask bool, adm Admission, ip, ua string,
) (user.User, error) {
	// Direct callers carry a subject verified against this service's configuration.
	// HTTP callbacks carry the source of the actual exchange instead.
	source := s.Credentials(identity.Provider).identitySource(identity.Provider)
	if identity.Issuer == "" {
		identity.Issuer = source
	}
	if identity.Issuer != source {
		return user.User{}, ErrUnavailable
	}
	if details.TicketNonce != "" {
		spent, err := s.store.IsStateSpent(ctx, nil, "signup:"+details.TicketNonce)
		if err != nil {
			return user.User{}, err
		}
		if spent {
			return user.User{}, ErrStaleSignup
		}
	}
	// A completion that carries an invite code is a guess at it, and the paid
	// screening below runs before the transaction that would refuse the guess.
	// The place in the budget is taken before that work and held to the end of
	// this call, as a registration holds it: the transaction records a wrong code
	// against this same place rather than taking another.
	var guess *auth.Attempt
	if strings.TrimSpace(details.Invite) != "" {
		held, err := s.auth.ReserveInviteGuess(ip)
		if err != nil {
			return user.User{}, err
		}
		guess = held
		defer guess.Cancelled()
	}
	// The one address Provision could store. A provider's proven address wins;
	// otherwise the completion form supplied it. The provider call below must
	// stay outside the transaction, so cheap reads first keep linked identities
	// and addresses already held here from spending paid lookup credits.
	email := strings.TrimSpace(identity.Email)
	if email == "" {
		email = strings.TrimSpace(details.Email)
	}
	// Cheap local validation for completion forms before spending paid email
	// screening credits or Argon2id CPU/memory, so an attacker cannot loop an
	// invalid username/password on a single signup ticket to DoS the server.
	if !ask {
		linkedExisting := false
		if found, err := s.store.Account(ctx, nil, identity.Provider, identity.Subject, identity.Issuer); err == nil && found != "" {
			linkedExisting = true
		} else if err != nil && !errors.Is(err, ErrNoIdentity) {
			return user.User{}, err
		}
		if !linkedExisting && identity.Email != "" && !identity.EmailUnverified && s.settings.Bool(settings.OAuthLinkByEmail) {
			if existing, err := s.users.ByEmail(ctx, nil, identity.Email); err == nil && existing.EmailProvenAt != 0 && !existing.IsAdmin() {
				linkedExisting = true
			}
		}
		if !linkedExisting {
			if s.settings.Bool(settings.OAuthRequirePassword) && strings.TrimSpace(details.Password) == "" {
				return user.User{}, auth.ErrPasswordTooShort
			}
			if pw := details.Password; strings.TrimSpace(pw) != "" {
				if !s.settings.Bool(settings.OAuthAllowPassword) {
					return user.User{}, ErrPasswordNotAllowed
				}
				if err := auth.ValidatePassword(pw); err != nil {
					return user.User{}, err
				}
			}
			if desired := strings.TrimSpace(details.Username); desired != "" {
				if err := user.ValidateUsername(desired); err != nil {
					return user.User{}, err
				}
			} else if s.settings.Bool(settings.OAuthRequireUsername) {
				return user.User{}, user.ErrInvalidUsername
			}
			if email != "" {
				if err := user.ValidateEmail(email); err != nil {
					return user.User{}, err
				}
			}
			if err := s.auth.CheckLegalAcceptance(details.LegalAccepted); err != nil {
				return user.User{}, err
			}
		}
	}

	screened := false
	var screeningErr error
	if email != "" {
		found, err := s.store.Account(ctx, nil, identity.Provider, identity.Subject, identity.Issuer)
		if err != nil && !errors.Is(err, ErrNoIdentity) {
			return user.User{}, err
		}
		if errors.Is(err, ErrNoIdentity) {
			_, err := s.users.ByEmail(ctx, nil, email)
			switch {
			case err == nil:
				// The provider may connect to an address the instance already
				// holds; that is an existing account, not a new registration.
			case errors.Is(err, user.ErrNotFound):
				shouldOpen := true
				// A first pass that will only return the details form does not
				// create an account. The completion request screens the final
				// address instead.
				if ask {
					missing, missingErr := s.auth.MissingFor(ctx, nil, identity.Email)
					if missingErr != nil {
						return user.User{}, missingErr
					}
					shouldOpen = !missing.Any()
				}
				if shouldOpen {
					populated, err := s.users.Any(ctx, nil)
					if err != nil {
						return user.User{}, err
					}
					shouldOpen = !populated || s.settings.Bool(settings.OAuthAllowSignup)
					if populated && shouldOpen {
						// The challenge is a cheap refusal and the lookup is a paid
						// one, so the challenge goes first, as Register orders them.
						// The transaction below checks it again for the race where
						// the instance becomes populated after this read.
						if !adm.SignUpCleared {
							return user.User{}, ErrSignupChallengeRequired
						}
						screeningErr = s.auth.CheckRegistrationEmail(ctx, email)
						screened = true
						if ctx.Err() != nil {
							return user.User{}, ctx.Err()
						}
					}
				}
			default:
				return user.User{}, err
			}
		} else if found == "" {
			return user.User{}, ErrNoIdentity
		}
	}

	// The name the guards judge is the one the account would be opened under.
	// Read out here rather than inside the transaction, because the guards run
	// outside it and need the name before they can answer.
	guardName := strings.TrimSpace(details.Username)
	if guardName == "" {
		guardName = identity.Login
	}
	guarded := false
	var verdict auth.Verdict
	var review auth.SignupReview
	var reviewInput auth.RegisterInput

	// A completion password is hashed before any transaction opens, as Register
	// hashes its own. Argon2 under the instance lock would hold every other writer
	// for as long as the hash waited for a slot. Only a password the transaction
	// below will accept is hashed; that transaction makes the same checks and
	// refuses the rest, so nothing is accepted here that it would not accept.
	var passwordHash string
	if pw := details.Password; strings.TrimSpace(pw) != "" &&
		s.settings.Bool(settings.OAuthAllowPassword) && auth.ValidatePassword(pw) == nil {
		hash, err := s.auth.HashPassword(ctx, pw)
		if err != nil {
			return user.User{}, err
		}
		passwordHash = hash
	}

	consumeTicket := func(tx *database.Tx) error {
		if details.TicketNonce == "" {
			return nil
		}
		spent, err := s.store.SpendState(ctx, tx, "signup:"+details.TicketNonce, details.TicketExpiry)
		if err != nil {
			return err
		}
		if !spent {
			return ErrStaleSignup
		}
		return nil
	}

	var account user.User
	// Whether this call opened the account. Only then is an address somebody
	// typed one this instance asked for; a returning sign-in never is.
	opened := false
	for {
		account = user.User{}
		opened = false
		err := s.db.Tx(ctx, func(tx *database.Tx) error {
			// The common path, and the cheap one: somebody signing in again.
			found, err := s.store.Account(ctx, tx, identity.Provider, identity.Subject, identity.Issuer)
			if err == nil {
				if err := consumeTicket(tx); err != nil {
					return err
				}
				account, err = s.returning(ctx, tx, found, identity)
				return err
			}
			if !errors.Is(err, ErrNoIdentity) {
				return err
			}

			// From here the transaction may create an account, so it takes the
			// instance lock — the one Register and Provision take — before
			// deciding anything. Provision takes it again and that is free; what
			// matters is that the lookup below and the write after it cannot be
			// split by another sign-in doing the same thing.
			if err := settings.Lock(ctx, tx); err != nil {
				return err
			}
			// Read again under the lock: the request that was ahead of this one
			// may have just connected this very identity.
			if found, err := s.store.Account(ctx, tx, identity.Provider, identity.Subject, identity.Issuer); err == nil {
				if err := consumeTicket(tx); err != nil {
					return err
				}
				account, err = s.returning(ctx, tx, found, identity)
				return err
			} else if !errors.Is(err, ErrNoIdentity) {
				return err
			}

			if identity.Provider == "oidc" {
				// Until an owner rebinds or an operator verifies the legacy issuer,
				// this subject cannot open a duplicate account or adopt the old one.
				if _, err := s.store.Account(ctx, tx, "oidc", identity.Subject, ""); err == nil {
					return ErrAddressTaken
				} else if !errors.Is(err, ErrNoIdentity) {
					return err
				}
			}

			// An address the provider has proved, on an account that already
			// exists here: the same person, arriving a different way — but only
			// when this account proved it too. Matching on an address nobody
			// here confirmed let anybody register a stranger's address first,
			// keep the password, and wait for the stranger to sign in through
			// a provider into an account somebody else could still open.
			//
			// Never onto an administrator, proved or not. Whoever can point
			// a provider at an issuer of their own can have it vouch for any
			// address, and an operator's account must not be one sign-in away
			// from that; an administrator connects a provider from Settings,
			// signed in, like anybody whose address was never proved.
			if identity.Email != "" && !identity.EmailUnverified {
				existing, err := s.users.ByEmail(ctx, tx, identity.Email)
				switch {
				case err == nil:
					if !s.settings.Bool(settings.OAuthLinkByEmail) ||
						existing.EmailProvenAt == 0 || existing.IsAdmin() {
						return ErrAddressTaken
					}
					if !existing.IsActive() {
						return &auth.AccountDisabledError{Reason: existing.BanReason}
					}
					if err := consumeTicket(tx); err != nil {
						return err
					}
					if err := s.store.Link(ctx, tx, existing.ID, identity); err != nil {
						// The account already answers to a different account at
						// this provider. Said as "taken" rather than as a
						// conflict, because from outside that is what it is.
						if errors.Is(err, ErrAlreadyLinked) {
							return ErrAddressTaken
						}
						return err
					}
					account = existing
					return nil
				case !errors.Is(err, user.ErrNotFound):
					return err
				}
			}

			// A subject bound to an account field proves that value — but an
			// account here that already carries it is not thereby the same
			// person, because nothing proved the account's copy: it is whatever
			// the registrant typed. Linking on it let anybody who knew a
			// member's number register with it first and receive the member's
			// first community sign-in into an account they still held the
			// password to. The holder connects the provider from Settings,
			// signed in, the way an unproved address does.
			if field, value := s.boundValue(identity); field != "" {
				switch _, err := s.users.ByField(ctx, tx, field, value); {
				case err == nil:
					return ErrAddressTaken
				case !errors.Is(err, user.ErrNotFound):
					return err
				}
			}

			// Nobody here is this person yet.
			populated, err := s.users.Any(ctx, tx)
			if err != nil {
				return err
			}
			if !s.settings.Bool(settings.OAuthAllowSignup) && populated {
				// Unless there is nobody here at all. An empty instance is being
				// set up, and refusing the first account would leave a deployment
				// with no way in but the setting nobody can reach to change.
				return ErrSignupClosed
			}
			// The sign-up challenge stands in front of every account but the
			// first, for the reason Register exempts it: the first account is the
			// one that turns an empty instance into an administered one. It is
			// answered before the details form is offered, so that nobody who
			// could not pass it is asked for their details first.
			if populated && !adm.SignUpCleared {
				return ErrSignupChallengeRequired
			}

			// What this instance requires that the provider could not supply. On
			// the first pass that is a question to go and ask; on the second the
			// answers are in hand and Provision checks them itself.
			if ask {
				missing, err := s.auth.MissingFor(ctx, tx, identity.Email)
				if err != nil {
					return err
				}
				needDetails := missing.Any() ||
					user.ValidateUsername(identity.Login) != nil ||
					s.settings.Bool(settings.OAuthRequireUsername) ||
					s.settings.Bool(settings.OAuthRequirePassword) ||
					(identity.Provider == "oidc" && s.settings.Bool(settings.OAuthOIDCRequireCompletion))
				if needDetails {
					return &MoreDetailsNeeded{Identity: identity, Missing: missing}
				}
			}

			// The provider's address when it proved one, and the typed one
			// otherwise. Which of the two it is decides whether the account
			// arrives confirmed: a provider's verified address is as good as a
			// link this server posted, and a typed one is not.
			address := identity.Email
			if address == "" {
				address = strings.TrimSpace(details.Email)
			}
			// A bound subject rides into the account the way Connect writes it
			// on a settings-screen bind, and the provider's value always wins
			// over what the completion form carried for the same field. A
			// typed value is not a proof: storing it would put a number on the
			// account that the provider never vouched for, while the subject
			// is linked to that account. The form pre-fills the proved value,
			// so a different one is a mistake or a tampered request, and it is
			// overwritten rather than trusted.
			fields := map[string]string{}
			for key, value := range details.Fields {
				fields[key] = value
			}
			if field, value := s.boundValue(identity); field != "" {
				fields[field] = value
			}
			if populated && email != "" {
				if !screened {
					// The preflight saw an empty instance or a detail form. Another
					// account won the race before this transaction took the settings
					// row lock, so roll back, screen outside the transaction, then
					// repeat the authoritative identity/address checks.
					// An address this instance already holds is refused here, before the paid
					// lookup the retry would spend on it. Provision refuses it too, with the
					// same answer, so the check only moves the refusal earlier.
					if _, err := s.users.ByEmail(ctx, tx, email); err == nil {
						return user.ErrEmailTaken
					} else if !errors.Is(err, user.ErrNotFound) {
						return err
					}
					return errNeedsEmailScreening
				}
				if screeningErr != nil {
					return screeningErr
				}
			}

			if s.settings.Bool(settings.OAuthRequirePassword) && strings.TrimSpace(details.Password) == "" {
				return auth.ErrPasswordTooShort
			}
			password := details.Password
			if strings.TrimSpace(password) == "" {
				password = ""
			}
			if password != "" {
				if !s.settings.Bool(settings.OAuthAllowPassword) {
					return ErrPasswordNotAllowed
				}
				if err := auth.ValidatePassword(password); err != nil {
					return err
				}
			}

			explicitUsername := false
			desiredUsername := strings.TrimSpace(details.Username)
			if desiredUsername != "" {
				explicitUsername = true
			} else {
				if s.settings.Bool(settings.OAuthRequireUsername) {
					return user.ErrInvalidUsername
				}
				desiredUsername = identity.Login
			}
			// The plugin guards answer before the account is written. They answer
			// outside this transaction, because one may be a call to a service of
			// its own and a transaction is never held open across one. So the
			// transaction hands back here, and runs again once they have answered.
			if populated && !guarded {
				reviewInput = auth.RegisterInput{Username: desiredUsername, Email: address, Fields: fields, Nickname: nicknameFrom(identity.Name), IP: ip, UA: ua}
				return errNeedsSignupGuards
			}
			created, err := s.auth.Provision(ctx, tx, auth.ProvisionInput{
				Username:         desiredUsername,
				ExplicitUsername: explicitUsername,
				Password:         password,
				PasswordHash:     passwordHash,
				Email:            address,
				EmailVerified:    identity.Email != "",
				Fields:           fields,
				Nickname:         nicknameFrom(identity.Name),
				IP:               ip,
				UA:               ua,
				InviteCode:       strings.TrimSpace(details.Invite),
				LegalAccepted:    details.LegalAccepted,
				InviteGuess:      guess,
			})
			if err != nil {
				return err
			}
			// A guard that let the sign-up through without being sure of it keeps the
			// account's API access closed, for the lifetime and under the operator
			// setting a sign-up review restriction has when Register opens the
			// account. It is recorded as the guard's own, which the screening cohort
			// does not count as the reviewer's.
			if verdict.Restrict || review.Decision == auth.SignupRestrict {
				source, until := "guard", s.auth.SignupRestrictedUntil()
				if review.Decision == auth.SignupRestrict {
					source, until = "signup_review", review.RestrictedUntil
				}
				created, err = s.users.UpdateAPIRestriction(ctx, tx, created.ID, true, until, source)
				if err != nil {
					return err
				}
			}
			if err := consumeTicket(tx); err != nil {
				return err
			}
			if err := s.store.Link(ctx, tx, created.ID, identity); err != nil {
				return err
			}
			account = created
			opened = true
			return nil
		})
		if errors.Is(err, errNeedsSignupGuards) {
			verdict, err = s.askSignupGuards(ctx, ip, guardName)
			if err != nil {
				return user.User{}, err
			}
			if s.settings.Bool(settings.SignupReviewOAuth) {
				review, err = s.auth.ReviewRegistration(ctx, reviewInput)
				if errors.Is(err, auth.ErrSignupRefused) {
					return user.User{}, ErrSignupRefused
				}
				if err != nil {
					return user.User{}, err
				}
			}
			guarded = true
			continue
		}
		if errors.Is(err, errNeedsEmailScreening) {
			screeningErr = s.auth.CheckRegistrationEmail(ctx, email)
			screened = true
			if ctx.Err() != nil {
				return user.User{}, ctx.Err()
			}
			continue
		}
		if err != nil {
			return user.User{}, err
		}
		break
	}
	if opened {
		s.auth.RecordSignupReview(ctx, reviewInput, &account, review)
	}
	// Provision could not call this itself: it ran inside the transaction
	// above, and the invite use it may have recorded was not visible outside
	// that transaction until the commit this line is now past. A no-op for
	// every path through resolve that did not just provision a fresh account
	// through a personal code — see auth.Service.RewardInvite.
	if s.auth.Hooks.RewardInvite != nil {
		s.auth.Hooks.RewardInvite(ctx, account.ID, s.auth.VerificationRequired())
	}

	// An address somebody typed for an account this sign-in just opened is
	// unconfirmed, and this is the instance that asked for it — so the link goes
	// out the way it does for the sign-up form. Best effort: the account exists
	// either way, and there is a resend button behind the banner. A returning
	// sign-in is not mailed here: the link would be sent inside the callback for
	// an account nobody asked to confirm again.
	if opened && !account.EmailVerified && account.Email != "" {
		_ = s.auth.Resend(ctx, s.settings.Get(settings.SiteName), account.ID)
	}
	return account, nil
}

// returning signs in the account an identity is already connected to. Both
// lookups in resolve end here — the cheap one and the one repeated under the
// lock after a racing request connected the identity — so the two cannot
// disagree about what a returning sign-in checks and records.
func (s *Service) returning(ctx context.Context, tx *database.Tx, userID string, identity Identity) (user.User, error) {
	account, err := s.users.ByID(ctx, tx, userID)
	if err != nil {
		return user.User{}, err
	}
	if !account.IsActive() {
		return user.User{}, &auth.AccountDisabledError{Reason: account.BanReason}
	}
	// A provider that checks addresses vouching for the one this account
	// holds is proof of it, as good as a mailed link — and the only way an
	// account that predates the record of proof can come to have one without
	// being asked to confirm again.
	if identity.Email != "" && account.EmailProvenAt == 0 &&
		strings.EqualFold(identity.Email, account.Email) {
		if err := s.users.MarkEmailProven(ctx, tx, account.ID, identity.Email); err != nil {
			return user.User{}, err
		}
	}
	return account, s.store.Touch(ctx, tx, identity)
}

// askSignupGuards asks the plugin guards whether this sign-up may open an
// account. Every failure is a refusal: a guard that cannot answer refuses, the
// same as one that says no, so an outage at a plugin never opens an account.
func (s *Service) askSignupGuards(ctx context.Context, ip, username string) (auth.Verdict, error) {
	if s.SignupGuards == nil {
		return auth.Verdict{}, nil
	}
	verdict, err := s.SignupGuards(ctx, ip, username)
	if err != nil {
		return auth.Verdict{}, fmt.Errorf("%w: %w", ErrSignupRefused, err)
	}
	return verdict, nil
}

// The two things the completion form says about an address, for the same
// reason the sign-up form says them: which addresses would be accepted, and
// whether a link is coming. Read from the settings here rather than by the
// handler, so there is one place that knows where they live.
func (s *Service) emailDomains() []string {
	return auth.ParseDomains(s.settings.Get(settings.EmailDomains))
}

func (s *Service) verificationRequired() bool { return s.auth.VerificationRequired() }

// nicknameFrom is the provider's display name as a nickname. A name longer than
// a nickname may hold is clipped rather than refused: the completion form never
// asks for a nickname, so a refusal here would leave the person no way to open
// the account at all.
func nicknameFrom(name string) string {
	runes := []rune(strings.TrimSpace(name))
	if len(runes) > user.MaxNicknameChars {
		runes = runes[:user.MaxNicknameChars]
	}
	return strings.TrimSpace(string(runes))
}

// Connect adds a provider to an account that is already signed in.
//
// Connecting a provider whose subject is bound to an account field (see
// BindSubject) also writes that value onto the account when it has none — the
// settings screen binds the account the same way a sign-in would. A value
// another account already carries refuses the connection with
// ErrAddressTaken, as sign-up does: that copy was typed, and the link must not
// ride on it.
func (s *Service) Connect(ctx context.Context, userID string, identity Identity) error {
	// Direct callers carry a subject verified against this service's configuration.
	// HTTP callbacks carry the source of the actual exchange instead.
	source := s.Credentials(identity.Provider).identitySource(identity.Provider)
	if identity.Issuer == "" {
		identity.Issuer = source
	}
	if identity.Issuer != source {
		return ErrUnavailable
	}
	return s.db.Tx(ctx, func(tx *database.Tx) error {
		// The account's own row, because what follows is a check — is this
		// identity spoken for — and then a write against the same account.
		if _, err := tx.Exec(ctx,
			`UPDATE users SET updated_at = updated_at WHERE id = ?`, userID); err != nil {
			return err
		}
		switch existing, err := s.store.Account(ctx, tx, identity.Provider, identity.Subject, identity.Issuer); {
		case err == nil:
			if existing == userID {
				// Already connected, to this very account. Refreshing what
				// the provider says is the whole of the work.
				return s.store.Touch(ctx, tx, identity)
			}
			return ErrAlreadyLinked
		case !errors.Is(err, ErrNoIdentity):
			return err
		}
		if identity.Provider == "oidc" {
			// Only an authenticated connect may replace a link to an old issuer.
			// A failed replacement rolls this deletion back in the same transaction.
			if _, err := tx.Exec(ctx, `DELETE FROM oauth_identities WHERE user_id = ? AND provider = 'oidc' AND issuer <> ?`, userID, identity.Issuer); err != nil {
				return err
			}
		}
		if err := s.store.Link(ctx, tx, userID, identity); err != nil {
			return err
		}
		// The bound value rides along with the connection. Only a first
		// binding writes it: the account's own value, if any, is the one it
		// answered to first.
		if field, value := s.boundValue(identity); field != "" {
			current, err := s.users.ByID(ctx, tx, userID)
			if err != nil {
				return err
			}
			if current.Fields[field] == "" {
				// Another account holding the value is the case sign-up refuses
				// as well: its copy was typed, not proved, so this link is not
				// allowed to ride on it. Refused rather than linked and left
				// unwritten, so the two paths answer alike.
				switch _, err := s.users.ByField(ctx, tx, field, value); {
				case err == nil:
					return ErrAddressTaken
				case errors.Is(err, user.ErrNotFound):
					if _, err := s.users.UpdateProfile(ctx, tx, userID, user.ProfileUpdate{
						Fields: map[string]string{field: value},
					}); err != nil {
						return err
					}
				default:
					return err
				}
			}
		}
		return nil
	})
}

// Connections is what an account's settings screen shows, with the one fact
// the screen needs beside them: whether there is also a password, because
// that is what decides whether a connection may be removed.
func (s *Service) Connections(ctx context.Context, userID string) ([]Connection, bool, error) {
	items, err := s.store.For(ctx, nil, userID, s.Credentials("oidc").identitySource("oidc"))
	if err != nil {
		return nil, false, err
	}
	hash, err := s.users.PasswordHash(ctx, nil, userID)
	if err != nil {
		return nil, false, err
	}
	return items, hash != "", nil
}

// Disconnect removes a connection, unless it is the last way in.
//
// An account with no password whose only connection is removed is an account
// nobody can reach — not disabled, not deleted, simply unreachable, with its
// conversations still in it. The check and the delete hold the account's row
// lock, because two clicks on two providers would otherwise each see the
// other still there and both go through.
func (s *Service) Disconnect(ctx context.Context, userID, provider string) error {
	// A connection whose subject is bound to an account field is the proof
	// behind that value; unbinding it would leave the value without a way to
	// prove it. Deleting the account is the only way it comes off.
	if binding := s.bound(); binding != nil && provider == binding.Provider {
		return ErrOIDCPinned
	}
	if provider == "oidc" && s.RequireForAll() {
		return ErrOIDCPinned
	}
	return s.db.Tx(ctx, func(tx *database.Tx) error {
		if _, err := tx.Exec(ctx,
			`UPDATE users SET updated_at = updated_at WHERE id = ?`, userID); err != nil {
			return err
		}
		// Asked before the last-way-in rule: a provider the account never held
		// removes nothing, so the account must not be told to set a password
		// first for a disconnect that did not happen.
		held, err := s.store.HasProvider(ctx, tx, userID, provider, s.Credentials(provider).identitySource(provider))
		if err != nil {
			return err
		}
		if !held {
			return ErrNotConnected
		}
		hash, err := s.users.PasswordHash(ctx, tx, userID)
		if err != nil {
			return err
		}
		count, err := s.store.Count(ctx, tx, userID, s.Credentials("oidc").identitySource("oidc"))
		if err != nil {
			return err
		}
		if hash == "" && count <= 1 {
			return ErrLastWayIn
		}
		removed, err := s.store.Unlink(ctx, tx, userID, provider)
		if err != nil {
			return err
		}
		if !removed {
			return ErrNotConnected
		}
		return nil
	})
}
