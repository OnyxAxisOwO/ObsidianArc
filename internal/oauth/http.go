package oauth

import (
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/pow"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/turnstile"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/usercheck"
)

// The two halves of a sign-in are ordinary navigations, not API calls: the
// browser leaves for the provider and comes back, and both ends of that trip
// have to be something a person can land on. So these two answer with a
// redirect even when they fail — a page that says what went wrong in the
// reader's own language, rather than a JSON error rendered raw in a tab. The
// start's post is the one exception in form, not in substance: it answers with
// the same address as JSON, and the page goes there itself (see leave).
//
// The other two are API calls like any other, and answer like them.

// statePath scopes the state cookie. Every route below sits under it.
const statePath = "/api/auth/oauth"

type Handlers struct {
	service *Service
	stamp   *stamp
	// A second signature for the half-finished sign-ups, derived separately
	// so one kind of ticket can never be presented as the other.
	pending *stamp

	// Whether the state cookie is marked Secure. Follows the session
	// cookie's own setting, so a plain-HTTP development instance still works
	// and a real one never sends it in the clear.
	SecureCookie bool
	// The address this instance answers at, resolved by the wiring through
	// httpx.PublicOrigin so that every URL this server hands to somebody else
	// agrees. Nil falls back to the request's own host and TLS state, which
	// is wrong behind a proxy and right in a test.
	Origin func(*http.Request) string
	// Who is calling, for the per-address registration limit.
	ClientIP func(*http.Request) string
	// One client for every provider call, so a token exchange reuses the
	// connection the identity lookup just opened.
	Client *http.Client

	Challenge       turnstile.Gate
	SignupChallenge turnstile.Gate
	LoginChallenge  turnstile.Gate
	signupLimit     *httpx.TokenBucketLimiter
}

func NewHandlers(service *Service, secret []byte) *Handlers {
	return &Handlers{
		service:     service,
		stamp:       newStamp(secret),
		pending:     newPendingStamp(secret),
		signupLimit: httpx.NewTokenBucketLimiter(30.0/60.0, 30),
	}
}

func (h *Handlers) Routes(mux *http.ServeMux) {
	// Public, and necessarily so: nobody signing in has a session yet, and
	// the provider sends the browser back with nothing but the code.
	mux.HandleFunc("GET /api/auth/oauth/start/{provider}", h.start)
	// The same door as a JSON post, which is how the sign-in page goes through
	// it when it carries a challenge token or a proof: both are one-use, but in
	// a query string they are written into proxy logs, history and the Referer.
	// The post answers with the address to leave for rather than a redirect,
	// because the shell's CSP says form-action 'self' and Chrome holds a form's
	// redirects to it, so a form posted here could never reach the provider.
	// The GET stays for a page still running an older bundle, and for the plain
	// link.
	mux.HandleFunc("POST /api/auth/oauth/start/{provider}", h.start)
	mux.HandleFunc("GET /api/auth/oauth/callback/{provider}", h.callback)

	protected := func(handler httpx.Handler) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			auth.RequireUser(httpx.Wrap(handler)).ServeHTTP(w, r)
		}
	}
	// Public, and necessarily so: the person filling this in has no account
	// yet — that is the whole point of the form. What stands in for a session
	// is the signed cookie the callback left behind.
	mux.HandleFunc("GET /api/auth/oauth/signup", httpx.Wrap(h.pendingSignup))
	mux.HandleFunc("POST /api/auth/oauth/signup", httpx.Wrap(h.completeSignup))
	mux.HandleFunc("GET /api/auth/oauth/connections", protected(h.connections))
	mux.HandleFunc("POST /api/auth/oauth/connections/{provider}", protected(h.connect))
	mux.HandleFunc("DELETE /api/auth/oauth/connections/{provider}", protected(h.disconnect))
}

// --- the browser's round trip -------------------------------------------------

// gateFor is the Turnstile gate in front of one of the two doors a sign-in can
// come through: the sign-up door when the browser asked for the register page's
// flow, the login door otherwise. A door with no gate of its own falls back to
// the general one. start and admission both ask it, so they agree on the
// Turnstile gate in front of sign-up.
//
// Proof of work is not a case in this function, and not because it cannot apply
// to a provider sign-up: the sign-up door checks it in start (see proofRequired).
// What decides where a check can run is where the browser's answer can travel.
// The provider's redirect back carries nothing the browser solved, so the
// callback has no answer to check. start is the browser's own navigation to this
// server, so it carries the proof of work in its query, as it carries the
// Turnstile token, and the pass it records travels in the signed state.
//
// So a provider sign-up is covered by the Turnstile gate and the proof of work
// at the sign-up door, and by the plugin guards the callback asks before it
// opens an account. The AI sign-up reviewer does not run for it (see
// docs/admin/sign-in.md).
func (h *Handlers) gateFor(signingUp bool) turnstile.Gate {
	gate := h.LoginChallenge
	if signingUp {
		gate = h.SignupChallenge
	}
	if gate.Enabled == nil && h.Challenge.Enabled != nil {
		gate = h.Challenge
	}
	return gate
}

// signUpChallenged is whether a sign-up through this server stands behind a
// challenge at all: the Turnstile gate for sign-up, or the proof of work the
// registration captcha mode asks for. While it does, a sign-in that opens an
// account has to have passed the sign-up door it started at (see admission).
func (h *Handlers) signUpChallenged() bool {
	gate := h.gateFor(true)
	return (gate.Enabled != nil && gate.Enabled()) || h.proofRequired()
}

// proofRequired is whether the sign-up door asks for a proof of work. It reads
// the captcha mode the way Register does, so both doors ask for the same thing.
func (h *Handlers) proofRequired() bool {
	mode := h.service.settings.RegistrationCaptchaMode()
	return mode == settings.CaptchaModePoW || mode == settings.CaptchaModeBoth
}

// admission is what the sign-up door says about a sign-in that may open an
// account. While the sign-up challenge is on, a sign-in gets past it only by
// having passed it at the door it started at, because the provider's redirect
// back carries no answer to it.
func (h *Handlers) admission(passedSignUp bool) Admission {
	return Admission{SignUpCleared: !h.signUpChallenged() || passedSignUp}
}

// proofFrom reads the proof-of-work solution a sign-up carried on its start
// request. A value that is not one is no solution, and the check refuses it the
// way it refuses a missing one.
func proofFrom(raw string) *pow.Solution {
	var solution pow.Solution
	if err := json.Unmarshal([]byte(raw), &solution); err != nil {
		return nil
	}
	return &solution
}

// startPostBytes bounds the sign-in post: four short fields, the longest a
// proof-of-work solution of a few hundred bytes.
const startPostBytes = 16 * 1024

func (h *Handlers) start(w http.ResponseWriter, r *http.Request) {
	provider := ByID(r.PathValue("provider"))
	if provider == nil {
		httpx.WriteError(w, r, httpx.NotFound("No such sign-in provider."))
		return
	}

	// A post carries its fields in the body and a navigation in the query;
	// each reads only its own, so a post cannot be steered by a query string
	// glued onto its address.
	param := r.URL.Query().Get
	if r.Method == http.MethodPost {
		var body struct {
			Next      string          `json:"next"`
			Turnstile string          `json:"turnstile"`
			PoW       json.RawMessage `json:"pow"`
			Register  bool            `json:"register"`
		}
		if err := httpx.DecodeJSON(w, r, &body, startPostBytes); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		fields := map[string]string{
			"next":      body.Next,
			"turnstile": body.Turnstile,
			"pow":       string(body.PoW),
		}
		if body.Register {
			fields["register"] = "1"
		}
		param = func(key string) string { return fields[key] }
	}

	// The link this navigation used to start is retired, and refused rather than
	// read as a sign-in. A page still running the old bundle asks for it, and a
	// sign-in here would switch that browser to whichever account the provider
	// names, or open a new one. A connection is started by connect, which asks for
	// the account's proof; a navigation has nowhere to carry one.
	if param("link") == "1" {
		h.fail(w, r, linkBack(param("next")), "failed")
		return
	}

	// Whether this sign-in began on the register page. Every failure before the
	// provider is reached goes back to the page it was started from, carrying the
	// page it was meant to reach, as a failure at the callback does: a visitor
	// refused at the door of a sign-up for a consent request keeps that request.
	signingUp := param("register") == "1"
	back := signInBack(signingUp, param("next"))

	if !h.service.Enabled(provider.ID) {
		h.fail(w, r, back, "unavailable")
		return
	}

	// Whether this sign-in passed the sign-up challenge at this door. Only a
	// pass counts: a sign-up started while the challenge was off is held to it
	// if the operator turns it on before the provider comes back. Set only once
	// a check has actually run here: a challenge that is off at this moment
	// passes nothing.
	checked := false
	gate := h.gateFor(signingUp)
	if gate.Enabled != nil && gate.Enabled() {
		if err := gate.Check(r.Context(), param("turnstile"), h.address(r)); err != nil {
			h.fail(w, r, back, "challenge_failed")
			return
		}
		checked = true
	}
	if signingUp && h.proofRequired() {
		proof := proofFrom(param("pow"))
		if err := h.service.auth.CheckSignupProof(r.Context(), h.address(r), proof); err != nil {
			h.fail(w, r, back, "challenge_failed")
			return
		}
		checked = true
	}
	passedSignUp := signingUp && checked

	creds, err := h.service.ResolveCredentials(r.Context(), h.Client, provider.ID)
	if err != nil {
		h.fail(w, r, back, "unavailable")
		return
	}

	target, err := h.begin(w, r, provider, creds, state{
		Provider: provider.ID,
		Nonce:    token(),
		Next:     safeNext(param("next")),
		SignUp:   passedSignUp,
		Register: signingUp,
		Expiry:   time.Now().Add(stateTTL).UnixMilli(),
	})
	switch {
	case errors.Is(err, ErrNotConfigured):
		h.fail(w, r, back, "unavailable")
		return
	case err != nil:
		h.fail(w, r, back, "failed")
		return
	}
	h.leave(w, r, target)
}

// leave sends the browser on to target: a 302 for a navigation, and for the
// page's post an answer naming the address, which the page then navigates to
// itself. A form post answered with a redirect off this site is blocked by the
// shell's form-action 'self' in Chrome; a navigation page script makes is not
// a form's, and nothing in the policy holds it.
func (h *Handlers) leave(w http.ResponseWriter, r *http.Request, target string) {
	if r.Method == http.MethodPost {
		_ = httpx.WriteJSON(w, http.StatusOK, map[string]string{"redirect": target})
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// connect starts connecting a provider to the account that asks, and answers
// with the address the browser has to leave for. It is a POST and not a
// navigation because the connection needs the account's proof, its password or
// a sign-in made just now, and a navigation has nowhere to carry a password but
// the address bar, where it would be written into logs and history.
//
// Nothing is connected here. The connection is made by the callback, and only
// when the state this answer hands out comes back with the provider's code.
func (h *Handlers) connect(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())
	provider := ByID(r.PathValue("provider"))
	if provider == nil {
		return httpx.NotFound("No such sign-in provider.")
	}

	var body struct {
		Password string `json:"password"`
		Next     string `json:"next"`
	}
	if err := httpx.DecodeJSON(w, r, &body, 4*1024); err != nil {
		return err
	}
	if !h.service.Enabled(provider.ID) {
		return httpx.UnavailableCode("unavailable", "This server is not offering that sign-in right now.")
	}

	// A session that is not on the request proves nothing here: the sign-in
	// time it would be judged by is read from the session row, and an empty id
	// has no row.
	session, _ := auth.SessionFrom(r.Context())
	if err := h.service.auth.ConfirmNewSignIn(r.Context(), account.ID, body.Password, session.ID); err != nil {
		return connectError(w, err)
	}

	creds, err := h.service.ResolveCredentials(r.Context(), h.Client, provider.ID)
	if err != nil {
		return httpx.UnavailableCode("unavailable", "This server is not offering that sign-in right now.")
	}
	target, err := h.begin(w, r, provider, creds, state{
		Provider: provider.ID,
		Nonce:    token(),
		Next:     safeNext(body.Next),
		UserID:   account.ID,
		Expiry:   time.Now().Add(stateTTL).UnixMilli(),
	})
	switch {
	case errors.Is(err, ErrNotConfigured):
		return httpx.UnavailableCode("unavailable", "This server is not offering that sign-in right now.")
	case err != nil:
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"redirect": target})
}

// begin issues the state the provider's answer will be checked against, sets
// its cookie in the browser, and returns the address the browser is sent to for
// the provider's consent screen. Both halves that leave for a provider use it:
// a sign-in's navigation and a connection's answer.
func (h *Handlers) begin(
	w http.ResponseWriter, r *http.Request, provider *Provider, creds Credentials, value state,
) (string, error) {
	challenge := ""
	if provider.PKCE {
		value.Verifier = token()
		challenge = challengeFor(value.Verifier)
	}
	if provider.ID == "oidc" {
		value.OIDCNonce = token()
		creds.ExpectedNonce = value.OIDCNonce
	}
	value.Issuer = creds.identitySource(provider.ID)
	cookie, err := h.stamp.issue(value)
	if err != nil {
		return "", err
	}
	h.setState(w, cookie)

	target := provider.authorise(creds, h.redirectURI(r, provider.ID), value.Nonce, challenge)
	if target == "" {
		return "", ErrNotConfigured
	}
	return target, nil
}

// connectError words the refusals the proof can make. The rest is the password
// confirmation's own mapping, which the account screens already use.
func connectError(w http.ResponseWriter, err error) error {
	switch {
	case errors.Is(err, auth.ErrReauthRequired):
		return httpx.ForbiddenCode("reauth_required", "Sign in again to connect a provider.")
	case errors.Is(err, auth.ErrSessionNotFound):
		// Same session code as the other account screens: a page whose session
		// ended signs itself out instead of showing the sentence on a dead session.
		return httpx.UnauthorizedCode("session_required", "Sign in to continue.")
	}
	return auth.TranslateTwoFactorError(w, err)
}

func (h *Handlers) callback(w http.ResponseWriter, r *http.Request) {
	provider := ByID(r.PathValue("provider"))
	if provider == nil {
		httpx.WriteError(w, r, httpx.NotFound("No such sign-in provider."))
		return
	}

	// Spent either way. A state that has come back is finished whether the
	// sign-in worked or not, and leaving it behind would leave a replayable
	// one in the browser. This clears the browser's copy only; the server
	// keeps its own record of the nonce, written once the state has checked
	// out, because a copy kept anywhere else is refused by that record alone.
	cookie, err := r.Cookie(h.cookieName(stateCookie))
	h.clearState(w)
	if err != nil {
		h.fail(w, r, "", "state")
		return
	}
	value, err := h.stamp.read(cookie.Value)
	if err != nil {
		h.fail(w, r, "", "state")
		return
	}
	linking := value.UserID != ""
	back := ""
	if linking {
		back = linkBack(value.Next)
	} else {
		back = signInBack(value.Register, value.Next)
	}

	query := r.URL.Query()
	// The provider refusing, or the person pressing cancel on the consent
	// screen. Its own words are not shown: they are English, sometimes
	// untranslatable, and "you did not authorise this" is the whole of it.
	if query.Get("error") != "" {
		h.fail(w, r, back, "denied")
		return
	}
	if value.Provider != provider.ID ||
		!hmac.Equal([]byte(query.Get("state")), []byte(value.Nonce)) {
		h.fail(w, r, back, "state")
		return
	}
	code := query.Get("code")
	if code == "" {
		h.fail(w, r, back, "denied")
		return
	}
	if !h.service.Enabled(provider.ID) {
		// Switched off while somebody was at the consent screen.
		h.fail(w, r, back, "unavailable")
		return
	}

	// A link belongs to the account that started it. A callback from any other
	// session is refused here, before the state is spent, so a stranger who
	// holds a copy of the cookie cannot use up the state the owner still needs.
	if linking {
		if account, signedIn := auth.UserFrom(r.Context()); !signedIn || account.ID != value.UserID {
			h.fail(w, r, back, "state")
			return
		}
	}

	// Spent before anything is asked of the provider, and not after: the
	// cookie is a ten-minute ticket, and clearing the browser's copy does not
	// reach a copy somebody else kept. Two callbacks carrying the same state
	// race on this insert, and only the one that lands goes on to the code.
	spent, err := h.service.store.SpendState(r.Context(), nil, value.Nonce, value.Expiry)
	if err != nil {
		h.fail(w, r, back, "failed")
		return
	}
	if !spent {
		h.fail(w, r, back, "state")
		return
	}

	creds, err := h.service.ResolveCredentials(r.Context(), h.Client, provider.ID)
	if err != nil {
		h.fail(w, r, back, "unavailable")
		return
	}

	if value.Issuer != creds.identitySource(provider.ID) {
		h.fail(w, r, back, "state")
		return
	}
	if provider.ID == "oidc" && value.OIDCNonce != "" {
		creds.ExpectedNonce = value.OIDCNonce
	}
	identity, err := provider.Authenticate(r.Context(), h.Client,
		creds, code, h.redirectURI(r, provider.ID), value.Verifier)
	if err != nil {
		h.fail(w, r, back, providerFailure(err))
		return
	}

	if linking {
		h.finishLink(w, r, value, identity)
		return
	}

	// A provider sign-in is a sign-in whichever door it came through, so the
	// login guards stand in front of it as they stand in front of the sign-in
	// form. Asked here rather than at start, because the identity the guard
	// judges is only known once the provider has answered, and before SignIn,
	// which is where an account may be written.
	if err := h.service.auth.CheckGuards(r.Context(), auth.GuardLogin, nil, h.address(r), identity.Login); err != nil {
		h.fail(w, r, back, "login_refused")
		return
	}

	account, err := h.service.SignIn(r.Context(), identity, h.admission(value.SignUp), h.address(r), r.UserAgent())
	if err != nil {
		// This instance wants something the provider had no way to supply.
		// Nothing has been written; the person is sent to a form and the
		// account is opened when it comes back.
		var more *MoreDetailsNeeded
		if errors.As(err, &more) {
			h.askForDetails(w, r, more.Identity, value.Next, value.SignUp, back)
			return
		}
		var disabledErr *auth.AccountDisabledError
		if errors.As(err, &disabledErr) && disabledErr.Reason != "" {
			h.failWithReason(w, r, back, "disabled", disabledErr.Reason)
			return
		}
		h.fail(w, r, back, signInFailure(err))
		return
	}
	next := value.Next
	if next == "" {
		next = "/"
	}
	ip, ua := h.address(r), r.UserAgent()
	token, err := h.service.auth.StartSession(r.Context(), account, ip, ua, h.service.auth.RememberedFrom(r))
	// The provider vouched for them and the account wants a code as well.
	// The pending session goes into the cookie and the sign-in page asks
	// for the rest, then carries on to wherever this was going.
	var second *auth.SecondFactorRequired
	if errors.As(err, &second) {
		h.service.auth.SetCookie(w, second.Token)
		http.Redirect(w, r, "/login?next="+url.QueryEscape(next), http.StatusFound)
		return
	}
	if err != nil {
		h.fail(w, r, back, "failed")
		return
	}
	h.service.auth.SetCookie(w, token)
	// Reached only past the *SecondFactorRequired branch above, so this is
	// always a full session — a provider vouching for somebody is a first
	// factor the same way a password is (see StartSession's own comment).
	h.service.auth.AttachDevice(r.Context(), w, r, account, token, ip, ua)
	http.Redirect(w, r, next, http.StatusFound)
}

// askForDetails parks the sign-in and sends the browser to the form. A ticket
// that cannot be issued fails back to the page the sign-in began from, the same
// as any other failure at the callback.
func (h *Handlers) askForDetails(
	w http.ResponseWriter, r *http.Request, identity Identity, next string, passedSignUp bool, back string,
) {
	ticket, err := h.pending.issuePending(pending{
		Issuer:          identity.Issuer,
		Provider:        identity.Provider,
		Subject:         identity.Subject,
		Login:           identity.Login,
		Name:            identity.Name,
		Email:           identity.Email,
		EmailUnverified: identity.EmailUnverified,
		Next:            safeNext(next),
		SignUp:          passedSignUp,
		Nonce:           token(),
		Expiry:          time.Now().Add(pendingTTL).UnixMilli(),
	})
	if err != nil {
		h.fail(w, r, back, "failed")
		return
	}
	h.setPending(w, ticket)
	http.Redirect(w, r, "/oauth/complete", http.StatusFound)
}

// pendingSignup is what the form reads before it draws: who the provider said
// this is, and what this instance still wants.
func (h *Handlers) pendingSignup(w http.ResponseWriter, r *http.Request) error {
	held, err := h.heldSignup(r)
	if err != nil {
		return err
	}
	missing, err := h.service.auth.MissingFor(r.Context(), nil, held.Email)
	if err != nil {
		return httpx.Internal(err)
	}

	name := ""
	if provider := ByID(held.Provider); provider != nil {
		name = provider.Name
	}
	// A subject bound to an account field has already answered the question
	// this form exists to ask. The field arrives filled with what the provider
	// proved, and the account opens with that value whatever is typed into the
	// field, so the form shows it rather than asking for it.
	suggested := h.service.SuggestedFields(held.Provider, held.Subject)
	needsPassword := h.service.settings.Bool(settings.OAuthAllowPassword)
	passwordRequired := h.service.settings.Bool(settings.OAuthRequirePassword)
	usernameRequired := h.service.settings.Bool(settings.OAuthRequireUsername)

	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"provider":      held.Provider,
		"provider_name": name,
		// What the provider calls them, so the form can say whose sign-in
		// this is finishing rather than asking a stranger for details.
		"login":              held.Login,
		"suggested_username": suggestedUsername(held.Login, held.Name),
		"fields":             suggested,
		"email":              held.Email,
		"legal_documents":    h.service.settings.LegalDocuments(),
		"needs":              map[string]any{"fields": nonNil(missing.Fields), "email": missing.Email, "invite": missing.Invite},
		"needs_password":     needsPassword,
		"password_required":  passwordRequired,
		"username_required":  usernameRequired,
		// The same two things the sign-up form says about an address, for the
		// same reason: they are worth knowing before typing rather than after.
		"email_domains": h.service.emailDomains(),
		"verify_email":  h.service.verificationRequired(),
	})
}

func (h *Handlers) completeSignup(w http.ResponseWriter, r *http.Request) error {
	if h.signupLimit != nil {
		if !h.signupLimit.Allow(h.address(r)) {
			w.Header().Set("Retry-After", "2")
			return httpx.TooManyRequests("too_many_attempts", "Too many attempts. Try again shortly.")
		}
	}
	held, err := h.heldSignup(r)
	if err != nil {
		return err
	}
	if held.Nonce == "" {
		return staleSignup()
	}

	var body struct {
		Username      string            `json:"username"`
		Password      string            `json:"password"`
		Fields        map[string]string `json:"fields"`
		Email         string            `json:"email"`
		Invite        string            `json:"invite_code"`
		LegalAccepted map[string]bool   `json:"legal_accepted"`
	}
	if err := httpx.DecodeJSON(w, r, &body, 8*1024); err != nil {
		return err
	}

	// The callback has asked the login guards already, but this request runs the
	// sign-in from the top again: an identity connected in another tab while the
	// form was open lands on an existing account here, and the guards must answer
	// for that sign-in too. Asked on every completion, because only Complete knows
	// which account it will land on. Asked before Complete, as the callback asks
	// before SignIn.
	if err := h.service.auth.CheckGuards(r.Context(), auth.GuardLogin, nil, h.address(r), held.Login); err != nil {
		return httpx.ForbiddenCode("login_refused", "This sign-in was refused on this server.")
	}

	account, err := h.service.Complete(r.Context(), Identity{
		Issuer:          held.Issuer,
		Provider:        held.Provider,
		Subject:         held.Subject,
		Login:           held.Login,
		Name:            held.Name,
		Email:           held.Email,
		EmailUnverified: held.EmailUnverified,
	}, Details{
		Username:      body.Username,
		Password:      body.Password,
		Fields:        body.Fields,
		Email:         body.Email,
		Invite:        body.Invite,
		LegalAccepted: body.LegalAccepted,
		TicketNonce:   held.Nonce,
		TicketExpiry:  held.Expiry,
	}, h.admission(held.SignUp), h.address(r), r.UserAgent())
	if err != nil {
		if errors.Is(err, ErrStaleSignup) {
			return staleSignup()
		}
		// Set here for the same reason as on the sign-up form: the header belongs
		// to the response, which completionError does not have.
		var limited *auth.RateLimitError
		if errors.As(err, &limited) {
			w.Header().Set("Retry-After", strconv.Itoa(int(limited.RetryAfter.Seconds())+1))
		}
		return completionError(err)
	}

	next := held.Next
	if next == "" {
		next = "/"
	}
	// An account this form just opened has no second step yet — but the
	// completion can also land on an existing account by address, and that
	// one may.
	ip, ua := h.address(r), r.UserAgent()
	token, err := h.service.auth.StartSession(r.Context(), account, ip, ua, h.service.auth.RememberedFrom(r))
	var second *auth.SecondFactorRequired
	if errors.As(err, &second) {
		h.clearPending(w)
		h.service.auth.SetCookie(w, second.Token)
		return httpx.WriteJSON(w, http.StatusOK, map[string]any{"redirect": "/login?next=" + url.QueryEscape(next)})
	}
	if err != nil {
		return httpx.Internal(err)
	}
	h.clearPending(w)
	h.service.auth.SetCookie(w, token)
	// Reached only past the *SecondFactorRequired branch above, so this is
	// always a full session.
	h.service.auth.AttachDevice(r.Context(), w, r, account, token, ip, ua)
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"redirect": next})
}

// staleSignup is the answer to a sign-up ticket that cannot be used: one that
// has expired, was never issued, or has already opened its account.
func staleSignup() error {
	return httpx.BadRequest("That sign-in is no longer in progress. Start again from the sign-in page.")
}

// heldSignup reads the cookie the callback left behind. An absent or expired
// one is the ordinary case of somebody opening the page later, not an error
// worth a stack trace.
func (h *Handlers) heldSignup(r *http.Request) (pending, error) {
	cookie, err := r.Cookie(h.cookieName(pendingCookie))
	if err != nil {
		return pending{}, staleSignup()
	}
	held, err := h.pending.readPending(cookie.Value)
	if err != nil {
		return pending{}, staleSignup()
	}
	// The ticket lives for twenty minutes, and an operator who switches the
	// provider off in that time must not still get an account through it. The
	// callback checks this too, but only on the way in.
	if held.Issuer != h.service.Credentials(held.Provider).identitySource(held.Provider) {
		return pending{}, staleSignup()
	}
	if !h.service.Enabled(held.Provider) {
		return pending{}, httpx.UnavailableCode("unavailable", "This server is not offering that sign-in right now.")
	}
	return held, nil
}

// finishLink attaches a provider to the account that started the flow.
//
// The account is the one named in the signed state, and it has to still be
// the one holding the session: a browser that signed out and in as somebody
// else between the two halves must not hand that somebody else the
// connection.
func (h *Handlers) finishLink(w http.ResponseWriter, r *http.Request, value state, identity Identity) {
	back := linkBack(value.Next)
	account, signedIn := auth.UserFrom(r.Context())
	if !signedIn || account.ID != value.UserID {
		h.fail(w, r, back, "state")
		return
	}
	if err := h.service.Connect(r.Context(), account.ID, identity); err != nil {
		if errors.Is(err, ErrAlreadyLinked) {
			h.fail(w, r, back, "already_linked")
			return
		}
		// The bound value belongs to another account, and the person has to be
		// told why: a generic failure here leaves them with nothing to act on.
		if errors.Is(err, ErrAddressTaken) {
			h.fail(w, r, back, "address_taken")
			return
		}
		h.fail(w, r, back, "failed")
		return
	}
	// Back where it was started, settings when it named no page: the way this
	// flow has always landed. The binding gate starts its own link with its
	// destination as next, so a connection made to satisfy that gate belongs
	// there, not at a settings screen the gate would immediately bounce it out
	// of again.
	http.Redirect(w, r, withQuery(back, "oauth", "connected"), http.StatusFound)
}

// fail sends the browser to a page that can say what happened.
//
// A code rather than a sentence, for the reason every other refusal on this
// path carries one: the server has no idea what language the reader has the
// interface in.
//
// back is the page a link returns to, or the sign-in page it was started from
// (see signInBack). Empty means nothing about the flow is known yet, as when the
// state cookie has gone missing: the failure then goes to the login card, or to
// the register page when the request itself began there (register=1).
func (h *Handlers) fail(w http.ResponseWriter, r *http.Request, back, code string) {
	h.failWithReason(w, r, back, code, "")
}

func (h *Handlers) failWithReason(w http.ResponseWriter, r *http.Request, back, code, reason string) {
	page := "/login"
	if back != "" {
		page = back
	} else if r.URL.Query().Get("register") == "1" {
		page = "/register"
	}
	u := withQuery(page, "oauth_error", code)
	if reason != "" {
		u = withQuery(u, "ban_reason", reason)
	}
	h.leave(w, r, u)
}

// signInBack is the page a sign-in that failed returns to: the page it was
// started from, with the page it was meant to reach carried along, so that the
// card can take the visitor there once they have tried again. The provider's
// redirect has no query of its own, so the state is the only record of either.
func signInBack(register bool, next string) string {
	page := "/login"
	if register {
		page = "/register"
	}
	if next = safeNext(next); next != "" {
		return withQuery(page, "next", next)
	}
	return page
}

// linkBack is the page a link returns to, whether it worked or not: the page it
// was started from when that is one of this site's, and the settings screen it
// has always returned to otherwise.
func linkBack(next string) string {
	if page := safeNext(next); page != "" {
		return page
	}
	return "/settings"
}

// withQuery adds one parameter to a page of this site. It goes before the
// fragment, because a browser reads everything after '#' as the fragment, and a
// page that already has a query keeps it.
func withQuery(page, key, value string) string {
	path, fragment, hasFragment := strings.Cut(page, "#")
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	out := path + sep + key + "=" + url.QueryEscape(value)
	if hasFragment {
		out += "#" + fragment
	}
	return out
}

func providerFailure(err error) string {
	switch {
	case errors.Is(err, ErrDenied):
		return "denied"
	case errors.Is(err, ErrNotConfigured):
		return "unavailable"
	default:
		return "provider"
	}
}

// completionError words the refusals the form can do something about. They
// are the sign-up form's own refusals, because this is the sign-up form with
// the parts a provider already answered taken out.
func completionError(err error) error {
	var throttled *auth.SignupThrottleError
	if errors.As(err, &throttled) {
		return httpx.TooManyRequests("signups_throttled",
			"Too many accounts have been created just now. Try again shortly.").
			WithDetails(map[string]any{
				"retry_after_seconds": int(throttled.RetryAfter.Seconds()) + 1,
			})
	}
	// Only a completion that carries an invite code can reach this: the guessing
	// budget for codes, which the form words the same way as any other limit.
	var limited *auth.RateLimitError
	if errors.As(err, &limited) {
		return httpx.TooManyRequests("too_many_attempts", limited.Error()).
			WithDetails(map[string]any{
				"retry_after_seconds": int(limited.RetryAfter.Seconds()) + 1,
			})
	}
	var domain *auth.EmailDomainError
	if errors.As(err, &domain) {
		return httpx.BadRequestCode("email_domain", "%s", domain.Error()).
			WithDetails(map[string]any{"allowed_domains": domain.Allowed})
	}
	if fieldErr := auth.FieldHTTPError(err); fieldErr != nil {
		return fieldErr
	}
	switch {
	case errors.Is(err, usercheck.ErrDisposable):
		return httpx.BadRequestCode("disposable_email", "Disposable email addresses cannot be used here.")
	case errors.Is(err, usercheck.ErrUnavailable), errors.Is(err, usercheck.ErrNotConfigured):
		return httpx.UnavailableCode("email_screening_unavailable", "Email screening is temporarily unavailable. Try again shortly.")
	}
	switch {
	case errors.Is(err, user.ErrUsernameTaken):
		return httpx.Conflict("username_taken", "That username is already taken.")
	case errors.Is(err, user.ErrInvalidUsername):
		return httpx.BadRequestCode("invalid_username", "That username is not valid.")
	case errors.Is(err, user.ErrEmailTaken):
		return httpx.Conflict("email_taken", "That email address is already registered.")
	case errors.Is(err, user.ErrInvalidEmail):
		return httpx.BadRequestCode("invalid_email", "That email address is not valid.")
	case errors.Is(err, auth.ErrEmailRequired):
		return httpx.BadRequestCode("email_required", "An email address is required on this server.")
	case errors.Is(err, auth.ErrRegistrationClosed):
		return httpx.ForbiddenCode("registration_closed", "Registration is closed on this server.")
	case errors.Is(err, auth.ErrThirdPartyOnlyRegistration):
		return httpx.ForbiddenCode("third_party_only_registration", "Registration is only permitted via third-party providers.")
	case errors.Is(err, auth.ErrLegalAcceptanceRequired):
		return httpx.BadRequestCode("legal_acceptance_required", "Agree to the required user agreement and privacy policy before registering.")
	case errors.Is(err, auth.ErrInviteRequired):
		return httpx.BadRequestCode("invite_required", "An invite code is required to register here.")
	case errors.Is(err, auth.ErrInviteInvalid):
		return httpx.BadRequestCode("invite_invalid", "That invite code is not valid.")
	case errors.Is(err, ErrSignupClosed):
		return httpx.ForbiddenCode("signup_closed",
			"This server does not open accounts from a provider sign-in.")
	case errors.Is(err, ErrAddressTaken):
		return httpx.Conflict("address_taken", "An account here already uses that address.")
	case errors.Is(err, auth.ErrSignupIPBlocked):
		return httpx.ForbiddenCode("signup_ip_blocked", "You have been blocked from registering.")
	case errors.Is(err, ErrSignupChallengeRequired):
		return httpx.ForbiddenCode("signup_challenge_required",
			"This server asks for a human check before it opens an account. Start from the register page.")
	case errors.Is(err, ErrSignupRefused):
		return httpx.ForbiddenCode("signup_refused", "This sign-up was refused on this server.")
	case errors.Is(err, auth.ErrPasswordTooShort), errors.Is(err, auth.ErrPasswordTooLong):
		return httpx.BadRequestCode("invalid_password", "%s", err.Error())
	case errors.Is(err, ErrPasswordNotAllowed):
		return httpx.ForbiddenCode("password_not_allowed", "Password setting is not enabled on this server.")
	case errors.Is(err, auth.ErrAccountDisabled):
		reason := ""
		var disabledErr *auth.AccountDisabledError
		if errors.As(err, &disabledErr) {
			reason = disabledErr.Reason
		}
		msg := "This account has been banned. Contact an administrator."
		if reason != "" {
			msg = fmt.Sprintf("This account has been banned: %s", reason)
		}
		resp := httpx.ForbiddenCode("account_banned", msg)
		if reason != "" {
			resp = resp.WithDetails(map[string]any{"ban_reason": reason})
		}
		return resp
	default:
		return httpx.Internal(err)
	}
}

func signInFailure(err error) string {
	var throttled *auth.SignupThrottleError
	if errors.As(err, &throttled) {
		return "throttled"
	}
	var domain *auth.EmailDomainError
	if errors.As(err, &domain) {
		return "domain"
	}
	if errors.Is(err, usercheck.ErrDisposable) {
		return "disposable_email"
	}
	if errors.Is(err, usercheck.ErrUnavailable) || errors.Is(err, usercheck.ErrNotConfigured) {
		return "email_screening_unavailable"
	}
	switch {
	case errors.Is(err, auth.ErrThirdPartyOnlyRegistration):
		return "third_party_only"
	case errors.Is(err, ErrAddressTaken):
		return "address_taken"
	case errors.Is(err, ErrSignupClosed):
		return "signup_closed"
	case errors.Is(err, auth.ErrRegistrationClosed):
		return "registration_closed"
	case errors.Is(err, auth.ErrAccountDisabled):
		return "disabled"
	case errors.Is(err, auth.ErrSignupIPBlocked):
		return "ip_blocked"
	case errors.Is(err, ErrSignupChallengeRequired):
		return "signup_challenge_required"
	case errors.Is(err, ErrSignupRefused):
		return "signup_refused"
	case errors.Is(err, auth.ErrEmailRequired):
		return "email_required"
	case errors.Is(err, user.ErrFieldRequired):
		var fieldErr *user.FieldError
		if errors.As(err, &fieldErr) {
			return fieldErr.Key + "_required"
		}
		return "failed"
	case errors.Is(err, user.ErrEmailTaken):
		return "address_taken"
	default:
		return "failed"
	}
}

// --- the account's own screen -------------------------------------------------

func (h *Handlers) connections(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())
	linked, hasPassword, err := h.service.Connections(r.Context(), account.ID)
	if err != nil {
		return httpx.Internal(err)
	}

	offered := make([]map[string]any, 0, len(Providers()))
	for _, provider := range Providers() {
		offered = append(offered, map[string]any{
			"id":      provider.ID,
			"name":    h.service.DisplayName(provider.ID),
			"enabled": h.service.Enabled(provider.ID),
		})
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"connections": linked,
		"providers":   offered,
		// What decides whether a connection may be removed, and whether the
		// password box says "set" or "change".
		"has_password": hasPassword,
	})
}

func (h *Handlers) disconnect(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())
	provider := ByID(r.PathValue("provider"))
	if provider == nil {
		return httpx.NotFound("No such sign-in provider.")
	}

	var body struct {
		Password string `json:"password"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := httpx.DecodeJSON(w, r, &body, 4*1024); err != nil {
			var he *httpx.Error
			if !errors.As(err, &he) || he.Code != "invalid_json" {
				return err
			}
		}
	}
	if session, ok := auth.SessionFrom(r.Context()); ok && session.ID != "" {
		if err := h.service.auth.ConfirmNewSignIn(r.Context(), account.ID, body.Password, session.ID); err != nil {
			return connectError(w, err)
		}
	}

	switch err := h.service.Disconnect(r.Context(), account.ID, provider.ID); {
	case err == nil:
		return httpx.NoContent(w)
	case errors.Is(err, ErrLastWayIn):
		return httpx.Conflict("last_way_in",
			"Set a password first — this is the only way left into this account.")
	case errors.Is(err, ErrOIDCPinned):
		return httpx.Conflict("oidc_pinned",
			"An OpenID Connect connection cannot be removed; it is what proves a detail of this account.")
	case errors.Is(err, ErrNotConnected):
		return httpx.NotFound("That provider is not connected to this account.")
	default:
		return httpx.Internal(err)
	}
}

// --- where the provider sends the browser back --------------------------------

// redirectURI is the address this instance answers the provider at.
//
// Built from the request unless an operator has configured a public URL,
// which sounds like trusting a header and is not: the provider will only
// redirect to a URI registered in its own console, and the same value is sent
// again at the exchange, where it has to match the one the code was issued
// for. A caller who tampers with either only breaks their own sign-in — there
// is no host they can name here that would receive anything.
func (h *Handlers) redirectURI(r *http.Request, providerID string) string {
	if h.Origin != nil {
		return h.Origin(r) + statePath + "/callback/" + providerID
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host + statePath + "/callback/" + providerID
}

// address is the caller's address for the per-address limits and the sign-in
// log. A blank one is exactly what those limits skip, so a blank must never
// reach them: an unwired resolver, or one that cannot read the request, falls
// back to the peer the connection came from. Only a request with no peer at all
// is counted, under one shared key, rather than waved past every limit.
func (h *Handlers) address(r *http.Request) string {
	if h.ClientIP != nil {
		if ip := h.ClientIP(r); strings.TrimSpace(ip) != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if strings.TrimSpace(host) == "" {
		return unknownAddress
	}
	return host
}

// unknownAddress is the one key a request without any address is counted under.
const unknownAddress = "unknown"

func nonNil(keys []string) []string {
	if keys == nil {
		return []string{}
	}
	return keys
}

func suggestedUsername(login, name string) string {
	candidate := strings.TrimSpace(login)
	if user.ValidateUsername(candidate) == nil {
		return candidate
	}
	candidate = strings.TrimSpace(name)
	if user.ValidateUsername(candidate) == nil {
		return candidate
	}
	return ""
}
