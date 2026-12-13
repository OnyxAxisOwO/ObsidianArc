package admin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/conversation"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/database"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/quota"
	securityevents "github.com/OnyxAxisOwO/ObsidianArc/internal/security"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/usage"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
)

// Users and groups.
//
// Two rules run through all of it. An administrator cannot remove the last
// way into the instance — demoting, disabling or deleting the final active
// administrator is refused. And reading someone else's conversations, which
// the operator of a shared server legitimately needs, goes through the same
// owner-scoped queries everything else does: the handler resolves whose
// transcript it is and passes that id down, so there is no unscoped read path
// to leave lying around.

// Returned from inside a transaction so the check and the refusal are not
// separated by a commit boundary.
var errLastAdmin = errors.New("admin: that is the last administrator")

// recordAccountAction writes one account action to the security log. It runs
// after the action has happened, so a failure here is logged rather than
// reported: the password is already changed or the account already gone.
func (h *Handlers) recordAccountAction(r *http.Request, event string, actor, target user.User, reason string) {
	if h.security == nil {
		return
	}
	if err := h.recordDetached(r.Context(), securityevents.Event{
		Event: event, Severity: securityevents.SeverityWarning,
		UserID: target.ID, Username: target.Username,
		ActorID: actor.ID, ActorUsername: actor.Username,
		IP: h.clientIP(r), Source: "admin", Reason: reason,
	}); err != nil {
		slog.ErrorContext(r.Context(), "could not record an account action", "event", event, "error", err)
	}
}

// recordDetached writes a security-log row for a change that has already
// committed. It runs on a context that outlives the request: a client that
// hung up after the commit must not leave a reset or a deletion with no row
// saying who made it. The write is bounded the way push is, so a stalled
// database delays the response by five seconds at most.
func (h *Handlers) recordDetached(ctx context.Context, event securityevents.Event) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return h.security.Record(recordCtx, nil, event)
}

// lockAdminPopulation takes the row lock every change to the set of active
// administrators must hold.
//
// The invariant — never zero administrators — is a read followed by a write,
// and two of those running at once each see the other's administrator and both
// proceed, leaving nobody able to administer the instance. A mutex would only
// cover one process; this covers the database, which is what the deployment
// notes promise when they allow a second instance against one of them.
//
// It is the same row auth takes when it decides who the first administrator
// is, so a registration and a demotion serialise against each other too.
// Upserting a known settings key without changing its value is what takes the
// lock on both supported engines.
func lockAdminPopulation(ctx context.Context, tx *database.Tx) error {
	return settings.Lock(ctx, tx)
}

func (h *Handlers) listUsers(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()

	filter := user.ListFilter{
		Search:   query.Get("q"),
		Username: query.Get("username"),
		Role:     user.Role(query.Get("role")),
		Status:   user.Status(query.Get("status")),
		GroupID:  query.Get("group_id"),
		Limit:    intParam(query.Get("limit"), 50),
		Offset:   intParam(query.Get("offset"), 0),
	}
	if filter.GroupID != "" && !id.Valid(filter.GroupID) {
		return httpx.BadRequestCode("malformed_group_id", "Malformed group id.")
	}
	switch filter.Role {
	case "", user.RoleUser, user.RoleAdmin, user.RoleSuperAdmin:
	default:
		return httpx.BadRequestCode("role_filter_unknown", "Unknown role filter.")
	}
	switch filter.Status {
	case "", user.StatusActive, user.StatusDisabled:
	default:
		return httpx.BadRequestCode("status_filter_unknown", "Unknown status filter.")
	}

	users, total, err := h.users.List(r.Context(), filter)
	if err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"users": users, "total": total})
}

// showUser is the detail panel: the account, what it has spent, and the
// limits that apply to it — in one request, because a panel that opens with
// three spinners is three chances to fail.
func (h *Handlers) showUser(w http.ResponseWriter, r *http.Request) error {
	userID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// Holds the panel to the rule the account's other reads answer to: the
	// usage, policy and held cards below are an administrator's own spend and
	// limits, which a users grant alone may not read. It also confirms the
	// account exists, so a guessed id is "no such account".
	if err := h.authoriseSessionAction(r, userID); err != nil {
		return err
	}
	account, err := h.users.ByID(r.Context(), nil, userID)
	if err != nil {
		return translateUserError(err)
	}

	summary, err := h.quota.SummaryFor(r.Context(), account)
	if err != nil {
		return httpx.Internal(err)
	}
	totals, err := h.usage.Totals(r.Context(), usage.Filter{UserID: userID})
	if err != nil {
		return httpx.Internal(err)
	}
	// Which models this account reaches for, over its whole life, and it is
	// the question an operator asks next after "how much": on what.
	models, err := h.usage.GroupBy(r.Context(), "model", usage.MetricTokens, usage.Filter{UserID: userID})
	if err != nil {
		return httpx.Internal(err)
	}
	policy, err := h.quota.Policies().GetOrEmpty(r.Context(), nil, quota.ScopeUser, userID)
	if err != nil {
		return httpx.Internal(err)
	}

	// Beside the allowance rather than behind a second request: "why has this
	// person no allowance left" and "how many resets are they holding" are
	// one thought, and the panel already asks for everything else at once.
	held, err := h.cards.Held(r.Context(), userID)
	if err != nil {
		return httpx.Internal(err)
	}

	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"user":     account,
		"usage":    summary,
		"lifetime": totals,
		"models":   models,
		"policy":   policy,
		"cards":    held,
	})
}

type userRequest struct {
	Nickname *string `json:"nickname"`
	Avatar   *string `json:"avatar"`
	Bio      *string `json:"bio"`
	Email    *string `json:"email"`
	// Plugin account fields to change, by key.
	Fields map[string]string `json:"fields"`

	Role             *user.Role   `json:"role"`
	AdminPermissions *[]string    `json:"admin_permissions"`
	GroupID          *string      `json:"group_id"`
	GroupExpiresAt   *int64       `json:"group_expires_at"`
	Status           *user.Status `json:"status"`
	BanReason        *string      `json:"ban_reason"`

	APIRestricted        *bool   `json:"api_restricted"`
	APIRestrictionHours  *int    `json:"api_restriction_hours"`
	APIRestrictionReason *string `json:"api_restriction_reason"`
}

// createUser is the operator making an account directly, for the cases
// registration cannot serve: a service account for something that talks to
// this instance, or a person the operator is onboarding while signups are
// closed. It therefore skips the registration switch, the per-address limit
// and the signup throttle — those exist to govern strangers arriving on their
// own, and an administrator typing a username is not that.
//
// What it does not skip is the escalation guard. A delegated operator with
// "users" could otherwise mint themselves a super administrator, which is a
// shorter path to owning the instance than anything else on this page.
func (h *Handlers) createUser(w http.ResponseWriter, r *http.Request) error {
	actor := auth.MustUser(r.Context())

	var body newUserRequest
	if err := httpx.DecodeJSON(w, r, &body, 16*1024); err != nil {
		return err
	}

	// Shape first, outside the transaction and before hashing: a malformed
	// request should not take the population lock, and it should not pay for
	// an Argon2 hash either.
	if err := h.checkNewUser(r.Context(), &body); err != nil {
		return err
	}

	hash := ""
	if body.Password != "" {
		var err error
		if hash, err = h.auth.Hasher().Hash(r.Context(), body.Password); err != nil {
			return httpx.Internal(err)
		}
	}

	var created user.User
	err := h.db.Tx(r.Context(), func(tx *database.Tx) error {
		// The same lock every change to the administrator population takes:
		// the actor's own grants may be revoked while this is in flight.
		if err := lockAdminPopulation(r.Context(), tx); err != nil {
			return err
		}
		fresh, err := h.users.ByID(r.Context(), tx, actor.ID)
		if err != nil {
			return err
		}
		if err := authoriseNewUser(fresh, &body); err != nil {
			return err
		}

		created, err = h.users.Create(r.Context(), tx, user.CreateInput{
			Username:     body.Username,
			Email:        body.Email,
			Fields:       body.Fields,
			Nickname:     body.Nickname,
			PasswordHash: hash,
			Role:         body.Role,
			GroupID:      body.GroupID,
			Status:       body.Status,
			BanReason:    body.BanReason,
			// Nothing to confirm: an operator typed this address, and no mail
			// was sent asking anyone to prove it.
			Unverified: false,
		})
		if err != nil {
			return err
		}
		// Create has no grant list of its own, so the second write is how an
		// administrator gets one. Same transaction: an account that exists as
		// an administrator with nobody's permissions is a worse halfway state
		// than not existing at all.
		if len(body.AdminPermissions) > 0 {
			created, err = h.users.UpdateAdminFields(r.Context(), tx, created.ID, user.AdminUpdate{
				AdminPermissions: &body.AdminPermissions,
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return responseOr(err, translateUserError)
	}

	slog.InfoContext(r.Context(), "administrator created an account",
		"actor", actor.ID, "created", created.ID, "role", created.Role)
	return httpx.WriteJSON(w, http.StatusCreated, map[string]any{"user": created})
}

// newUserRequest is createUser's body.
type newUserRequest struct {
	Username         string            `json:"username"`
	Password         string            `json:"password"`
	Email            string            `json:"email"`
	Fields           map[string]string `json:"fields"`
	Nickname         string            `json:"nickname"`
	Role             user.Role         `json:"role"`
	AdminPermissions []string          `json:"admin_permissions"`
	GroupID          string            `json:"group_id"`
	Status           user.Status       `json:"status"`
	BanReason        string            `json:"ban_reason"`
}

// checkNewUser refuses a malformed account and fills in the defaults a body
// may leave out. It reads the group but takes no lock.
func (h *Handlers) checkNewUser(ctx context.Context, body *newUserRequest) error {
	if body.Role == "" {
		body.Role = user.RoleUser
	}
	if body.Role != user.RoleUser && body.Role != user.RoleAdmin && body.Role != user.RoleSuperAdmin {
		return httpx.BadRequestCode("role_invalid", "Role must be user, admin or super_admin.")
	}
	if body.Status == "" {
		body.Status = user.StatusActive
	}
	if body.Status != user.StatusActive && body.Status != user.StatusDisabled {
		return httpx.BadRequestCode("account_status_invalid", "Status must be active or disabled.")
	}
	if utf8.RuneCountInString(strings.TrimSpace(body.BanReason)) > user.MaxBanReasonChars {
		return httpx.BadRequestCode("ban_reason_too_long", "Ban reason must be %d characters or fewer.", user.MaxBanReasonChars).
			WithDetails(map[string]any{"max": user.MaxBanReasonChars})
	}
	for _, permission := range body.AdminPermissions {
		if !user.ValidPermission(permission) {
			return httpx.BadRequestCode("permission_unknown", "Unknown permission %q.", permission).
				WithDetails(map[string]any{"value": permission})
		}
	}
	// Grants only mean anything on an administrator, and leaving them on a
	// plain account is a trap for whoever promotes it later.
	if body.Role != user.RoleAdmin {
		body.AdminPermissions = nil
	}
	if body.GroupID != "" {
		if !id.Valid(body.GroupID) {
			return httpx.BadRequestCode("malformed_group_id", "Malformed group id.")
		}
		if _, err := h.groups.ByID(ctx, nil, body.GroupID); err != nil {
			return translateGroupError(err)
		}
	}
	// An account with no password cannot be signed into with one. That is a
	// legitimate shape here — a service account that only ever arrives through
	// a provider — so it is allowed. A missing field and an empty one both mean
	// no password.
	if body.Password != "" {
		if err := auth.ValidatePassword(body.Password); err != nil {
			return httpx.BadRequest("%s", err.Error())
		}
	}
	return nil
}

// authoriseNewUser holds the actor, as read under the population lock, to the
// account it asked for.
func authoriseNewUser(fresh user.User, body *newUserRequest) error {
	if !fresh.CanAdmin("users") {
		return permissionDenied()
	}
	if body.Role == user.RoleAdmin || body.Role == user.RoleSuperAdmin {
		// CanManageAdmin wants the account being managed; the one about to
		// exist is described by what was asked for.
		wanted := user.User{Role: body.Role, AdminPermissions: body.AdminPermissions}
		if !fresh.CanManageAdmin(wanted) {
			return permissionDenied()
		}
	}
	if !fresh.IsSuperAdmin() {
		if body.Role == user.RoleSuperAdmin {
			return permissionDenied()
		}
		// Nobody may hand out a key they do not hold themselves.
		for _, permission := range body.AdminPermissions {
			if !fresh.CanAdmin(permission) {
				return permissionDenied()
			}
		}
	}
	return nil
}

// loggedValue is what a request field reads as in the log. A pointer prints as
// an address under the text handler and as its value under the JSON one, so
// the same audit line would say different things depending on the handler.
// An absent field is "", which is also what the audit line means by unchanged.
func loggedValue[T ~string](v *T) string {
	if v == nil {
		return ""
	}
	return string(*v)
}

func (h *Handlers) updateUser(w http.ResponseWriter, r *http.Request) error {
	actor := auth.MustUser(r.Context())
	userID, err := pathID(r, "id")
	if err != nil {
		return err
	}

	var body userRequest
	if err := httpx.DecodeJSON(w, r, &body, user.MaxAvatarChars+16*1024); err != nil {
		return err
	}

	// Shape first, and outside the transaction: a malformed request should be
	// refused without taking a lock the rest of the instance queues behind.
	if body.Role != nil && *body.Role != user.RoleUser && *body.Role != user.RoleAdmin && *body.Role != user.RoleSuperAdmin {
		return httpx.BadRequestCode("role_invalid", "Role must be user, admin or super_admin.")
	}
	if body.AdminPermissions != nil {
		for _, permission := range *body.AdminPermissions {
			if !user.ValidPermission(permission) {
				return httpx.BadRequestCode("permission_unknown", "Unknown permission %q.", permission).
					WithDetails(map[string]any{"value": permission})
			}
		}
	}
	if body.Status != nil && *body.Status != user.StatusActive && *body.Status != user.StatusDisabled {
		return httpx.BadRequestCode("account_status_invalid", "Status must be active or disabled.")
	}
	if body.BanReason != nil && utf8.RuneCountInString(strings.TrimSpace(*body.BanReason)) > user.MaxBanReasonChars {
		return httpx.BadRequestCode("ban_reason_too_long", "Ban reason must be %d characters or fewer.", user.MaxBanReasonChars).
			WithDetails(map[string]any{"max": user.MaxBanReasonChars})
	}
	if body.APIRestrictionReason != nil && utf8.RuneCountInString(strings.TrimSpace(*body.APIRestrictionReason)) > user.MaxBanReasonChars {
		return httpx.BadRequestCode("api_restriction_reason_too_long", "API restriction reason must be %d characters or fewer.", user.MaxBanReasonChars)
	}
	if body.APIRestrictionHours != nil &&
		(*body.APIRestrictionHours < 0 || *body.APIRestrictionHours > 24*365) {
		return httpx.BadRequestCode("api_restriction_hours_range", "API restriction hours must be between 0 and 8760.")
	}
	if body.APIRestrictionHours != nil && body.APIRestricted == nil {
		return httpx.BadRequestCode("api_restriction_choice_required", "API restriction hours require an API restriction choice.")
	}
	if body.GroupID != nil && *body.GroupID != "" {
		if !id.Valid(*body.GroupID) {
			return httpx.BadRequestCode("malformed_group_id", "Malformed group id.")
		}
		if _, err := h.groups.ByID(r.Context(), nil, *body.GroupID); err != nil {
			return translateGroupError(err)
		}
	}
	if body.GroupExpiresAt != nil {
		if body.GroupID == nil || (*body.GroupID == "" && *body.GroupExpiresAt != 0) {
			return httpx.BadRequestCode("membership_expiry_needs_group", "A group is required when setting membership expiry.")
		}
		if err := validateMembershipExpiry(*body.GroupExpiresAt); err != nil {
			return err
		}
	}

	var updated, previous user.User
	err = h.db.Tx(r.Context(), func(tx *database.Tx) error {
		ctx := r.Context()
		target, err := h.lockUpdateTarget(ctx, tx, userID)
		if err != nil {
			return err
		}
		previous = target

		if actor, err = h.authoriseUserUpdate(ctx, tx, actor.ID, target, &body); err != nil {
			return err
		}
		if err := h.refuseLosingLastAdmin(ctx, tx, userID, target, &body); err != nil {
			return err
		}
		if err := refuseSelfBan(userID, actor, &body); err != nil {
			return err
		}
		if err := h.settleAdminAddressChange(ctx, tx, userID, target, &body); err != nil {
			return err
		}

		updated, err = h.users.UpdateProfile(ctx, tx, userID, user.ProfileUpdate{
			Nickname: body.Nickname,
			Avatar:   body.Avatar,
			Bio:      body.Bio,
			Email:    body.Email,
			Fields:   body.Fields,
		})
		if err != nil {
			return err
		}
		if updated, err = h.applyAdminFields(ctx, tx, userID, updated, &body); err != nil {
			return err
		}
		if updated, err = h.applyAPIRestriction(ctx, tx, actor, target, updated, &body); err != nil {
			return err
		}
		if body.APIRestrictionReason != nil && (body.APIRestricted == nil || *body.APIRestricted) {
			if updated, err = h.users.UpdateAPIRestrictionReason(ctx, tx, userID, *body.APIRestrictionReason); err != nil {
				return err
			}
		}
		return h.revokeDisabledSessions(ctx, tx, userID, &body)
	})
	if err != nil {
		if errors.Is(err, errLastAdmin) {
			return httpx.Conflict("last_admin", "This is the last super administrator; promote someone else first.")
		}
		return translateUserError(err)
	}

	// A move, an expiry or a ban changes which accounts the allowances list
	// and which policies they are read against, so a ranking cached before it
	// is stale. A role or profile edit changes neither.
	if body.GroupID != nil || body.GroupExpiresAt != nil || body.Status != nil {
		h.forgetAllowanceRankings()
	}

	noteAccount(r.Context(), previous, updated)
	slog.InfoContext(r.Context(), "administrator changed an account",
		"actor", actor.ID, "target", userID, "role", loggedValue(body.Role), "status", loggedValue(body.Status))

	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"user": updated})
}

// The steps below are updateUser's transaction, in the order it runs them.
// Each takes the transaction it is part of; none commits or opens one.

// lockUpdateTarget takes the locks an account edit needs and reads the account
// under them.
func (h *Handlers) lockUpdateTarget(ctx context.Context, tx *database.Tx, userID string) (user.User, error) {
	// Profile edits also need this lock now: their target may be promoted
	// while a delegated operator is waiting to change its login address.
	if err := lockAdminPopulation(ctx, tx); err != nil {
		return user.User{}, err
	}

	// Profile edits and membership expiry both read this row before writing
	// it. Lock first so a renewal cannot be replaced by that earlier read.
	if _, err := tx.Exec(ctx, `UPDATE users SET updated_at = updated_at WHERE id = ?`, userID); err != nil {
		return user.User{}, err
	}
	return h.users.ByID(ctx, tx, userID)
}

// authoriseUserUpdate re-reads the actor and holds it to what the request
// asks, returning the actor as it reads now. A role other than administrator
// clears the grant list on the way out, so the writes after it see one.
func (h *Handlers) authoriseUserUpdate(ctx context.Context, tx *database.Tx, actorID string, target user.User, body *userRequest) (user.User, error) {
	// Re-read the actor while holding the population lock: a concurrent
	// revocation must win before another grant can be delegated.
	actor, err := h.users.ByID(ctx, tx, actorID)
	if err != nil {
		return user.User{}, err
	}
	if !actor.CanAdmin("users") {
		return user.User{}, permissionDenied()
	}
	// Role writes are an action on the users page with their own grant.
	// Even a no-op role field must not be accepted without that grant.
	if target.IsAdmin() || body.Role != nil || body.AdminPermissions != nil {
		if !actor.CanManageAdmin(target) {
			return user.User{}, permissionDenied()
		}
	}
	if !actor.IsSuperAdmin() {
		if body.Role != nil && *body.Role == user.RoleSuperAdmin {
			return user.User{}, permissionDenied()
		}
		if body.AdminPermissions != nil {
			for _, permission := range *body.AdminPermissions {
				if !actor.CanAdmin(permission) {
					return user.User{}, permissionDenied()
				}
			}
		}
	}
	if body.Role != nil && *body.Role != user.RoleAdmin {
		empty := []string{}
		body.AdminPermissions = &empty
	}
	return actor, nil
}

// refuseLosingLastAdmin answers errLastAdmin when the edit would leave the
// instance without an active super administrator.
func (h *Handlers) refuseLosingLastAdmin(ctx context.Context, tx *database.Tx, userID string, target user.User, body *userRequest) error {
	// Losing the last administrator locks everyone out of the instance for
	// good, so the two changes that could cause it are checked first.
	losingAdmin := (body.Role != nil && *body.Role != user.RoleSuperAdmin && target.IsSuperAdmin()) ||
		(body.Status != nil && *body.Status != user.StatusActive && target.IsSuperAdmin())
	if !losingAdmin {
		return nil
	}
	remaining, err := h.users.CountActiveAdmins(ctx, tx, userID)
	if err != nil {
		return err
	}
	if remaining == 0 {
		return errLastAdmin
	}
	return nil
}

// refuseSelfBan is refused as deleting one's own account is: the same request
// signs the administrator out, and only another administrator could undo it.
// Checked after the last-administrator rule, so the lone super administrator
// still gets the answer that explains their whole situation.
func refuseSelfBan(userID string, actor user.User, body *userRequest) error {
	if body.Status != nil && *body.Status == user.StatusDisabled && userID == actor.ID {
		return httpx.BadRequestCode("cannot_ban_self", "You cannot ban your own account.")
	}
	return nil
}

// settleAdminAddressChange settles the confirmation when the edit moves the
// account's address.
//
// An address an administrator typed is not one its owner proved. The
// owner's own form withdraws the confirmation and drops whatever links
// are outstanding when the address moves. This one used to do neither,
// so an administrator could hand any account a confirmed address it had
// never seen, and a link issued for the address being left stayed open
// behind it. Both now settle the move through auth.SettleAddressChange,
// the one place that writes the confirmation for it.
//
// Folded the same way the store folds it — see the note in
// auth.Service.UpdateProfile about why EqualFold is the wrong
// alphabet for this comparison.
//
// No allowlist check: an administrator setting an address is a
// deliberate act rather than a claim, and no new link is posted
// either. The account asks for one itself, through the resend button
// and its throttle.
func (h *Handlers) settleAdminAddressChange(ctx context.Context, tx *database.Tx, userID string, target user.User, body *userRequest) error {
	if body.Email == nil ||
		strings.ToLower(strings.TrimSpace(*body.Email)) == strings.ToLower(target.Email) {
		return nil
	}
	// Nothing to confirm and nothing to hold back when there is no
	// address, which is the rule user.Store.Create keeps.
	confirmed := strings.TrimSpace(*body.Email) == "" || !h.auth.VerificationRequired()
	if err := h.auth.SettleAddressChange(ctx, tx, userID, confirmed); err != nil {
		return httpx.Internal(err)
	}
	return nil
}

// applyAdminFields writes the role, grants, group and status the request
// carries, and returns the account as it reads after; with none of them, the
// account it was given.
func (h *Handlers) applyAdminFields(ctx context.Context, tx *database.Tx, userID string, updated user.User, body *userRequest) (user.User, error) {
	if body.Role == nil && body.GroupID == nil && body.Status == nil && body.AdminPermissions == nil && body.BanReason == nil {
		return updated, nil
	}
	// The store keeps the reason in step with the status, so the request's
	// reason goes in as sent: an account left active drops it there.
	return h.users.UpdateAdminFields(ctx, tx, userID, user.AdminUpdate{
		Role:             body.Role,
		AdminPermissions: body.AdminPermissions,
		GroupID:          body.GroupID,
		GroupExpiresAt:   body.GroupExpiresAt,
		Status:           body.Status,
		BanReason:        body.BanReason,
	})
}

// applyAPIRestriction writes the API restriction the request carries and
// records it as a security event; without one, it returns the account it
// was given.
func (h *Handlers) applyAPIRestriction(ctx context.Context, tx *database.Tx, actor, target, updated user.User, body *userRequest) (user.User, error) {
	if body.APIRestricted == nil {
		return updated, nil
	}
	userID := target.ID
	until := int64(0)
	if *body.APIRestricted && body.APIRestrictionHours != nil && *body.APIRestrictionHours > 0 {
		until = time.Now().Add(time.Duration(*body.APIRestrictionHours) * time.Hour).UnixMilli()
	}
	updated, err := h.users.UpdateAPIRestriction(ctx, tx, userID, *body.APIRestricted, until, "admin")
	if err != nil {
		return user.User{}, err
	}
	decision := "allow"
	eventType := securityevents.EventAPIRestrictionLift
	severity := securityevents.SeverityInfo
	reason := "administrator lifted the API restriction"
	if *body.APIRestricted {
		decision = "restrict"
		eventType = securityevents.EventAPIRestriction
		severity = securityevents.SeverityWarning
		reason = "administrator restricted API access permanently"
		if body.APIRestrictionHours != nil && *body.APIRestrictionHours > 0 {
			reason = "administrator restricted API access for " +
				strconv.Itoa(*body.APIRestrictionHours) + " hours"
		}
	}
	if err := h.security.Record(ctx, tx, securityevents.Event{
		Event: eventType, Severity: severity,
		UserID: userID, Username: target.Username, Source: "admin",
		ActorID: actor.ID, ActorUsername: actor.Username,
		Decision: decision, Reason: reason,
	}); err != nil {
		return user.User{}, err
	}
	return updated, nil
}

// revokeDisabledSessions signs a disabled account out.
func (h *Handlers) revokeDisabledSessions(ctx context.Context, tx *database.Tx, userID string, body *userRequest) error {
	// A disabled account must stop working now, not at its next expiry.
	// Inside the transaction, so an account is never left disabled with a
	// session still good because the delete failed after the commit.
	if body.Status != nil && *body.Status == user.StatusDisabled {
		return h.auth.Sessions().DeleteByUser(ctx, tx, userID)
	}
	return nil
}

func (h *Handlers) resetPassword(w http.ResponseWriter, r *http.Request) error {
	actor := auth.MustUser(r.Context())
	userID, err := pathID(r, "id")
	if err != nil {
		return err
	}

	var body struct {
		NewPassword string `json:"new_password"`
	}
	if err := httpx.DecodeJSON(w, r, &body, 4*1024); err != nil {
		return err
	}
	// One's own password is changed from the profile, which asks for the
	// current one. Here it needed only the session, so a stolen super
	// administrator session became the account for good — the reason
	// resetTwoFactor already refuses the same.
	if userID == actor.ID {
		return httpx.BadRequestCode("own_password", "Change your own password from your profile.")
	}
	target, err := h.users.ByID(r.Context(), nil, userID)
	if err != nil {
		return translateUserError(err)
	}

	// Every session for the account goes, because whoever knew the old
	// password may be exactly who this reset is aimed at.
	if err := h.auth.SetPassword(r.Context(), userID, body.NewPassword, func(q database.Queryer, target user.User) error {
		fresh, err := h.users.ByID(r.Context(), q, actor.ID)
		if err != nil {
			return err
		}
		if !fresh.CanAdmin("users") || (target.IsAdmin() && !fresh.CanManageAdmin(target)) {
			return permissionDenied()
		}
		return nil
	}); err != nil {
		return responseOr(err, func(err error) error {
			if errors.Is(err, auth.ErrPasswordTooShort) || errors.Is(err, auth.ErrPasswordTooLong) {
				return httpx.BadRequest("%s", err.Error())
			}
			return httpx.Internal(err)
		})
	}

	// Recorded in the security log as well as the process log: the request log
	// that shows this action can be pruned, and this one must outlive it.
	h.recordAccountAction(r, securityevents.EventPasswordReset, actor, target, "password reset by an administrator")

	slog.InfoContext(r.Context(), "administrator reset a password", "actor", actor.ID, "target", userID)
	return httpx.NoContent(w)
}

func (h *Handlers) deleteUser(w http.ResponseWriter, r *http.Request) error {
	actor := auth.MustUser(r.Context())
	userID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if userID == actor.ID {
		return httpx.BadRequestCode("cannot_delete_self", "You cannot delete your own account.")
	}

	var removed user.User
	err = h.db.Tx(r.Context(), func(tx *database.Tx) error {
		if err := lockAdminPopulation(r.Context(), tx); err != nil {
			return err
		}
		actor, err = h.users.ByID(r.Context(), tx, actor.ID)
		if err != nil {
			return err
		}
		if !actor.CanAdmin("users") {
			return permissionDenied()
		}

		target, err := h.users.ByID(r.Context(), tx, userID)
		if err != nil {
			return err
		}
		removed = target
		if target.IsAdmin() && !actor.CanManageAdmin(target) {
			return permissionDenied()
		}
		if target.IsSuperAdmin() {
			remaining, err := h.users.CountActiveAdmins(r.Context(), tx, userID)
			if err != nil {
				return err
			}
			if remaining == 0 {
				return errLastAdmin
			}
		}

		// Conversations, messages, attachments, sessions and preferences all
		// cascade. The usage ledger cascades too: a deleted account should not
		// leave rows nobody can attribute.
		return h.users.Delete(r.Context(), tx, userID)
	})
	if err != nil {
		if errors.Is(err, errLastAdmin) {
			return httpx.Conflict("last_admin", "This is the last super administrator; promote someone else first.")
		}
		return translateUserError(err)
	}
	h.forgetAllowanceRankings()
	h.recordAccountAction(r, securityevents.EventAccountDeleted, actor, removed, "account deleted by an administrator")
	slog.WarnContext(r.Context(), "administrator deleted an account", "actor", actor.ID, "target", userID)
	return httpx.NoContent(w)
}

// userConversations and userTranscript are the "view chat history" capability
// an operator of a shared instance needs. Both go through the owner-scoped
// store methods with the target's id, so no unscoped read exists.
func (h *Handlers) userConversations(w http.ResponseWriter, r *http.Request) error {
	actor := auth.MustUser(r.Context())
	userID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// An administrator's conversations answer to the rule their sessions do:
	// a delegated users grant does not read a super administrator's.
	if err := h.authoriseSessionAction(r, userID); err != nil {
		return err
	}

	limit := intParam(r.URL.Query().Get("limit"), 0)
	records, total, err := h.conversations.ListPage(r.Context(), userID, limit, intParam(r.URL.Query().Get("offset"), 0))
	if err != nil {
		return httpx.Internal(err)
	}

	// Reading someone else's messages is a real intrusion even when it is
	// justified, so it leaves a trace in the log.
	slog.InfoContext(r.Context(), "administrator listed another account's conversations",
		"actor", actor.ID, "target", userID)

	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"conversations": records, "total": total})
}

func (h *Handlers) userTranscript(w http.ResponseWriter, r *http.Request) error {
	actor := auth.MustUser(r.Context())
	userID, err := pathID(r, "id")
	if err != nil {
		return err
	}
	conversationID, err := pathID(r, "conversation")
	if err != nil {
		return err
	}
	if err := h.authoriseSessionAction(r, userID); err != nil {
		return err
	}

	record, err := h.conversations.Get(r.Context(), nil, userID, conversationID)
	if err != nil {
		if errors.Is(err, conversation.ErrNotFound) {
			return httpx.NotFoundCode("conversation_not_found", "No such conversation.")
		}
		return httpx.Internal(err)
	}
	messages, err := h.conversations.Messages(r.Context(), nil, userID, conversationID)
	if err != nil {
		return httpx.Internal(err)
	}

	slog.InfoContext(r.Context(), "administrator read another account's transcript",
		"actor", actor.ID, "target", userID, "conversation", conversationID)

	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"conversation": record,
		"messages":     messages,
	})
}

// --- groups ------------------------------------------------------------------------

func (h *Handlers) listGroups(w http.ResponseWriter, r *http.Request) error {
	groups, err := h.groups.List(r.Context(), nil)
	if err != nil {
		return httpx.Internal(err)
	}

	// Member counts and grants alongside, so the table needs one request.
	type row struct {
		group.Group
		Members     int                `json:"members"`
		ModelIDs    []string           `json:"model_ids"`
		ModelGrants []model.GroupGrant `json:"model_grants"`
	}
	// Expired memberships go before the counts, as a user listing would have
	// sent them, so a lapsed member is counted in the group they now belong to.
	// Every count and every grant set is then read in one query each, rather
	// than a membership sweep and two reads per group.
	if err := h.users.ExpireMemberships(r.Context(), nil, time.Now()); err != nil {
		return httpx.Internal(err)
	}
	counts, err := h.users.CountByGroup(r.Context(), nil)
	if err != nil {
		return httpx.Internal(err)
	}
	grantsByGroup, err := h.models.AllGroupGrants(r.Context(), nil)
	if err != nil {
		return httpx.Internal(err)
	}
	out := make([]row, 0, len(groups))
	for _, record := range groups {
		count := counts[record.ID]
		modelGrants := grantsByGroup[record.ID]
		if modelGrants == nil {
			modelGrants = []model.GroupGrant{}
		}
		modelIDs := make([]string, 0, len(modelGrants))
		for _, g := range modelGrants {
			if g.Access == model.AccessUse {
				modelIDs = append(modelIDs, g.ModelID)
			}
		}
		out = append(out, row{Group: record, Members: count, ModelIDs: modelIDs, ModelGrants: modelGrants})
	}

	// Filtered the way the policy list is, so this response carries only the
	// limits the same grant could list at /api/admin/quota/policies. The groups
	// page itself reads group-scoped limits only.
	actor := auth.MustUser(r.Context())
	all, err := h.quota.Policies().List(r.Context())
	if err != nil {
		return httpx.Internal(err)
	}
	admins, err := h.users.AdminAccounts(r.Context(), nil)
	if err != nil {
		return httpx.Internal(err)
	}
	policies := all[:0]
	for _, policy := range all {
		if policyVisible(actor, policy, admins) {
			policies = append(policies, policy)
		}
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"groups": out, "policies": policies})
}

type groupRequest struct {
	Name           *string `json:"name"`
	Description    *string `json:"description"`
	IsDefault      *bool   `json:"is_default"`
	AllowAllModels *bool   `json:"allow_all_models"`
	APIAccess      *bool   `json:"api_access"`

	AllowStats               *bool `json:"allow_stats"`
	AllowDeleteConversations *bool `json:"allow_delete_conversations"`
	AllowTerminal            *bool `json:"allow_terminal"`
	ShowExpiry               *bool `json:"show_expiry"`

	BillingMode       *group.BillingMode `json:"billing_mode"`
	BillingMultiplier *float64           `json:"billing_multiplier"`

	SortOrder   *int                `json:"sort_order"`
	ModelIDs    *[]string           `json:"model_ids"`
	ModelGrants *[]model.GroupGrant `json:"model_grants"`
}

// checkGroupModelAccess is checkModelGroupAccess for the group side. The grants
// share the group's transaction, so a refused word would roll the group back on
// its own. This check exists so the word is answered as a 400 rather than the
// 500 translateGroupError gives an unexpected write error.
func checkGroupModelAccess(grants *[]model.GroupGrant) error {
	if grants == nil {
		return nil
	}
	for _, grant := range *grants {
		// The store drops a grant with no model before it reads the access word,
		// so a word on one is not a refusal here either.
		if grant.ModelID == "" {
			continue
		}
		if err := model.CheckAccess(grant.Access); err != nil {
			return model.TranslateError(err)
		}
	}
	return nil
}

func (h *Handlers) createGroup(w http.ResponseWriter, r *http.Request) error {
	var body groupRequest
	if err := httpx.DecodeJSON(w, r, &body, 32*1024); err != nil {
		return err
	}
	if body.Name == nil {
		return httpx.BadRequestCode("name_required", "A name is required.")
	}
	if err := checkGroupModelAccess(body.ModelGrants); err != nil {
		return err
	}

	in := group.CreateInput{Name: *body.Name}
	if body.Description != nil {
		in.Description = *body.Description
	}
	if body.IsDefault != nil {
		in.IsDefault = *body.IsDefault
	}
	if body.AllowAllModels != nil {
		in.AllowAllModels = *body.AllowAllModels
	}
	// Ticked unless the form said otherwise, matching the column default: a
	// group made while the API is on should work like the ones that predate
	// it being turned on.
	in.APIAccess = body.APIAccess == nil || *body.APIAccess
	// Same reasoning, and the same default as the columns: a new group can
	// do what every existing group can until somebody says otherwise.
	in.AllowStats = body.AllowStats == nil || *body.AllowStats
	in.AllowDeleteConversations = body.AllowDeleteConversations == nil || *body.AllowDeleteConversations
	in.AllowTerminal = body.AllowTerminal == nil || *body.AllowTerminal
	in.ShowExpiry = body.ShowExpiry == nil || *body.ShowExpiry
	if body.BillingMode != nil {
		in.BillingMode = *body.BillingMode
	}
	if body.BillingMultiplier != nil {
		in.BillingMultiplier = *body.BillingMultiplier
	}
	if body.SortOrder != nil {
		in.SortOrder = *body.SortOrder
	}

	// A group made as the default clears the one the instance has, which is the
	// same change deleteGroup and updateGroup make under the instance lock.
	// Unlocked, two creates at once can each clear the other's default before
	// either commits, and leave the instance with none.
	// The grants share the group's transaction: written after it, a grant that
	// fails leaves a group with no grants, and the retry is then refused as a
	// duplicate name.
	var record group.Group
	err := h.db.Tx(r.Context(), func(tx *database.Tx) error {
		if err := settings.Lock(r.Context(), tx); err != nil {
			return err
		}
		created, err := h.groups.Create(r.Context(), tx, in)
		if err != nil {
			return err
		}
		record = created
		return setGroupGrants(r.Context(), h.models, tx, record.ID, body.ModelGrants, body.ModelIDs)
	})
	if err != nil {
		return translateGroupError(err)
	}
	return httpx.WriteJSON(w, http.StatusCreated, map[string]any{"group": record})
}

// setGroupGrants writes whichever grant list the request carried, inside the
// caller's transaction. Neither list present leaves the grants as they are.
func setGroupGrants(ctx context.Context, models *model.Store, tx *database.Tx, groupID string, grants *[]model.GroupGrant, modelIDs *[]string) error {
	if grants != nil {
		return models.SetGroupModels(ctx, tx, groupID, *grants)
	}
	if modelIDs != nil {
		return models.SetGroupModelIDs(ctx, tx, groupID, *modelIDs)
	}
	return nil
}

func (h *Handlers) updateGroup(w http.ResponseWriter, r *http.Request) error {
	groupID, err := pathID(r, "id")
	if err != nil {
		return err
	}

	var body groupRequest
	if err := httpx.DecodeJSON(w, r, &body, 32*1024); err != nil {
		return err
	}
	if err := checkGroupModelAccess(body.ModelGrants); err != nil {
		return err
	}

	// The default group is an instance-wide invariant, so a change to it holds
	// the same lock deleteGroup does. Without it, a delete that has checked
	// this group is not the default can race a change that makes it one, and
	// leave the instance with no default at all.
	// Same transaction as the rename and the default change: a grant that fails
	// must not leave the rest of the edit applied.
	var record group.Group
	err = h.db.Tx(r.Context(), func(tx *database.Tx) error {
		if err := settings.Lock(r.Context(), tx); err != nil {
			return err
		}
		record, err = h.groups.Update(r.Context(), tx, groupID, group.Update{
			Name:                     body.Name,
			Description:              body.Description,
			IsDefault:                body.IsDefault,
			AllowAllModels:           body.AllowAllModels,
			APIAccess:                body.APIAccess,
			AllowStats:               body.AllowStats,
			AllowDeleteConversations: body.AllowDeleteConversations,
			AllowTerminal:            body.AllowTerminal,
			ShowExpiry:               body.ShowExpiry,
			BillingMode:              body.BillingMode,
			BillingMultiplier:        body.BillingMultiplier,
			SortOrder:                body.SortOrder,
		})
		if err != nil {
			return err
		}
		return setGroupGrants(r.Context(), h.models, tx, groupID, body.ModelGrants, body.ModelIDs)
	})
	if err != nil {
		return translateGroupError(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"group": record})
}

// deleteGroup moves the members somewhere before the row goes. Leaving them
// with a dangling group would silently strip their model access.
//
// The default and last-group rules are checked and acted on inside one
// transaction that holds the instance-wide lock, as the admin-population rule
// does. Plain reads here would let two deletes, or a delete and a change of
// default, each pass the check the other was about to falsify.
func (h *Handlers) deleteGroup(w http.ResponseWriter, r *http.Request) error {
	groupID, err := pathID(r, "id")
	if err != nil {
		return err
	}

	var fallbackID string
	err = h.db.Tx(r.Context(), func(tx *database.Tx) error {
		if err := settings.Lock(r.Context(), tx); err != nil {
			return err
		}
		record, err := h.groups.ByID(r.Context(), tx, groupID)
		if err != nil {
			return err
		}
		if record.IsDefault {
			return group.ErrDeleteDefault
		}
		count, err := h.groups.Count(r.Context(), tx)
		if err != nil {
			return err
		}
		if count <= 1 {
			return group.ErrDeleteLast
		}
		fallback, err := h.groups.Default(r.Context(), tx)
		if err != nil {
			return err
		}
		fallbackID = fallback.ID
		if err := h.users.MoveGroupMembers(r.Context(), tx, groupID, fallback.ID); err != nil {
			return err
		}
		return h.groups.Delete(r.Context(), tx, groupID)
	})
	if err != nil {
		return translateGroupError(err)
	}
	// The group is already gone, so a failure here cannot be returned; it is
	// logged, since a leftover policy otherwise surfaces with no trace of why.
	if err := h.quota.Policies().Delete(r.Context(), quota.ScopeGroup, groupID); err != nil {
		slog.ErrorContext(r.Context(), "could not remove a deleted group's quota policy", "group", groupID, "error", err)
	}
	// The members have moved and the policy is gone, so a ranking cached against
	// either is stale. This runs after the policy delete, so a rebuild cannot
	// read the old policy back.
	h.forgetAllowanceRankings()

	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"moved_to": fallbackID})
}

// --- error translation --------------------------------------------------------------

func translateUserError(err error) error {
	if fieldErr := auth.FieldHTTPError(err); fieldErr != nil {
		return fieldErr
	}
	switch {
	case errors.Is(err, user.ErrNotFound):
		return httpx.NotFoundCode("account_not_found", "No such account.")
	case errors.Is(err, user.ErrEmailTaken):
		return httpx.Conflict("email_taken", "That email address is already registered.")
	case errors.Is(err, user.ErrUsernameTaken):
		return httpx.Conflict("username_taken", "That username is already taken.")
	case errors.Is(err, user.ErrInvalidUsername),
		errors.Is(err, user.ErrInvalidEmail),
		errors.Is(err, user.ErrNicknameTooLong),
		errors.Is(err, user.ErrBioTooLong),
		errors.Is(err, user.ErrAvatarTooLong):
		return httpx.BadRequest("%s", trimSentence(err.Error()))
	default:
		return responseOr(err, internalError)
	}
}

func translateGroupError(err error) error {
	switch {
	case errors.Is(err, group.ErrNotFound):
		return httpx.NotFoundCode("group_not_found", "No such group.")
	case errors.Is(err, group.ErrNameTaken):
		return httpx.Conflict("group_exists", "A group with that name already exists.")
	case errors.Is(err, group.ErrInvalidName):
		return httpx.BadRequestCode("group_name_length", "Name must be 1-40 characters.")
	case errors.Is(err, group.ErrInvalidBillingMode):
		return httpx.BadRequestCode("group_billing_mode_invalid", "Billing mode must be quota_only, wallet_only, quota_then_wallet or wallet_then_quota.")
	case errors.Is(err, group.ErrDeleteDefault), errors.Is(err, group.ErrUnsetDefault):
		return httpx.Conflict("default_group", "Make another group the default first.")
	case errors.Is(err, group.ErrDeleteLast):
		return httpx.Conflict("last_group", "The last group cannot be deleted.")
	case errors.Is(err, model.ErrGrantModelMissing):
		return httpx.BadRequestCode("model_missing", "A grant names a model that does not exist.")
	default:
		return httpx.Internal(err)
	}
}

// Sentinels are namespaced for the log ("user: …"); a browser should see the
// sentence, not the package it came from.
//
// The namespace comes off only when something follows it, and the sentence
// then starts with a capital.
func trimSentence(message string) string {
	if rest := trimPackagePrefix(message, "user: ", "group: ", "auth: ", "conversation: "); rest != "" {
		message = rest
	}
	if message == "" {
		return message
	}
	if message[0] >= 'a' && message[0] <= 'z' {
		return string(message[0]-32) + message[1:]
	}
	return message
}
