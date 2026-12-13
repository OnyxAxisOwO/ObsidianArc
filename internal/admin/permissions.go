package admin

import (
	"net/http"
	"strings"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/quota"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
)

func permissionDenied() error {
	return httpx.ForbiddenCode("admin_permission_denied", "You do not have permission to access this page or perform this action.")
}

func hasPermission(account user.User, permissions string) bool {
	if permissions == "" {
		return account.IsAdmin()
	}
	// The spelling Protect already understands. Without this a setting or a
	// plugin's key marked super_admin would be refused to everybody, because
	// it is not a grant CanAdmin knows and delegation can never hand it out.
	if permissions == "super_admin" {
		return account.IsSuperAdmin()
	}
	for _, permission := range strings.Split(permissions, ",") {
		if account.CanAdmin(permission) {
			return true
		}
	}
	return false
}

// settingPermission names the grants, comma-separated as hasPermission reads
// them, that may read and write one setting. The shared settings route lets
// in any of them; which keys each one then sees and saves is decided here,
// key by key, so a grant reaches its own page's settings and nobody else's.
//
// It asks the service rather than the process-wide registry, because the service
// also knows the keys of plugins installed while the server runs. The registry
// alone judged such a key by the default grant instead of the one its package
// declared.
func settingPermission(s *settings.Service, key string) string {
	d, ok := s.LookupDefinition(key)
	if ok && d.Permission != "" {
		return d.Permission
	}
	core := corePermission(key)
	// A package installed at run time may name a key with a core prefix, such as
	// health., and the prefix would hand it to a core grant that was never meant
	// to reach a package's settings. Without a declared grant it is the super
	// administrator's. Compiled-in plugins keep the prefix rule their definitions
	// are documented to follow.
	if ok && core != "settings" && !compiledIn(key) {
		return "super_admin"
	}
	return core
}

// compiledIn reports whether key was defined by a plugin compiled into the
// binary, as opposed to one installed while the server runs.
func compiledIn(key string) bool {
	for _, d := range settings.AllDefinitions() {
		if d.Key == key {
			return true
		}
	}
	return false
}

// CanWriteSetting is whether account may read and write one setting, by the
// grant the shared settings route asks for. It takes the same service the route
// uses, so a key is judged here as the route judges it, compiled in or installed.
func CanWriteSetting(s *settings.Service, account user.User, key string) bool {
	return hasPermission(account, settingPermission(s, key))
}

// settingPermission is the answer for this server's own service, whose plugins
// may have been installed after it started.
func (h *Handlers) settingPermission(key string) string {
	return settingPermission(h.settings, key)
}

// superAdminSettings are the provider settings that decide whose word an
// account is opened on. A delegated security grant used to cover them, and
// with them an issuer of its holder's own choosing could vouch for anybody's
// address — so they were one sign-in from anybody's account — and the
// stored client secret would be posted to wherever the token URL pointed.
//
// The GitHub and Google client credentials are here for the same reason as the
// OIDC ones: a delegate who could swap them in signs people in to an OAuth app
// the delegate owns. Their endpoints are fixed in code, so only the identity
// of the app is at stake, which is why they are not listed with the URLs.
var superAdminSettings = map[string]bool{
	settings.OAuthOIDCIssuer:       true,
	settings.OAuthOIDCClientID:     true,
	settings.OAuthOIDCClientSecret: true,
	settings.OAuthOIDCAuthURL:      true,
	settings.OAuthOIDCTokenURL:     true,
	settings.OAuthOIDCUserInfoURL:  true,
	settings.OAuthOIDCTrustEmail:   true,
	settings.OAuthLinkByEmail:      true,
	settings.OAuthGitHubID:         true,
	settings.OAuthGitHubSecret:     true,
	settings.OAuthGoogleID:         true,
	settings.OAuthGoogleSecret:     true,
	settings.AdminsBypassQuota:     true,
}

func corePermission(key string) string {
	if superAdminSettings[key] || strings.HasPrefix(key, "audit.") {
		return "super_admin"
	}
	switch {
	case strings.HasPrefix(key, "health."):
		return "availability"
	case strings.HasPrefix(key, "leaderboard."):
		return "leaderboard"
	// The invites page's registration-mode select writes this switch as well
	// as invites.required: "invite only" is registration on, with a code
	// required. An operator trusted with invites and not with the rest of
	// security can open and close sign-ups, and nothing else there.
	case key == "registration.enabled":
		return "security,invites"
	case strings.HasPrefix(key, "registration."), strings.HasPrefix(key, "turnstile."),
		strings.HasPrefix(key, "security."), strings.HasPrefix(key, "oauth."),
		strings.HasPrefix(key, "pow."), strings.HasPrefix(key, "legal."):
		return "security"
	case strings.HasPrefix(key, "invites."):
		return "invites"
	default:
		return "settings"
	}
}

func canPolicy(actor user.User, scope quota.Scope) bool {
	if actor.CanAdmin("usage") {
		return true
	}
	return (scope == quota.ScopeUser && actor.CanAdmin("users")) ||
		(scope == quota.ScopeGroup && actor.CanAdmin("groups"))
}

func (h *Handlers) visibleSettings(account user.User) map[string]string {
	values := redactedWith(h.settings.All(), h.secretKeys())
	for key := range values {
		if !hasPermission(account, h.settingPermission(key)) {
			delete(values, key)
		}
	}
	return values
}

// Forms need names from neighbouring pages. This endpoint deliberately
// returns just selector data, without granting access to those pages' records.
func (h *Handlers) references(w http.ResponseWriter, r *http.Request) error {
	actor := auth.MustUser(r.Context())
	if r.URL.Query().Get("kind") == "accounts" {
		if !hasPermission(actor, "audit,security,usage,logs") {
			return permissionDenied()
		}
		return h.accountOptions(w, r)
	}
	out := map[string]any{}
	// Invites is here because a code can carry a group, and an operator
	// trusted with invites alone must be able to pick one.
	if hasPermission(actor, "users,models,usage,security,settings,groups,invites") {
		groups, err := h.groups.List(r.Context(), nil)
		if err != nil {
			return httpx.Internal(err)
		}
		items := make([]map[string]any, 0, len(groups))
		for _, g := range groups {
			items = append(items, map[string]any{"id": g.ID, "name": g.Name})
		}
		out["groups"] = items
	}
	if hasPermission(actor, "groups,settings,security,usage") {
		models, err := h.models.ListAll(r.Context(), "")
		if err != nil {
			return httpx.Internal(err)
		}
		items := make([]map[string]any, 0, len(models))
		for _, m := range models {
			items = append(items, map[string]any{"id": m.ID, "display_name": m.DisplayName, "model_id": m.ModelID, "enabled": m.Enabled, "provider_name": m.ProviderName})
		}
		out["models"] = items
	}
	if actor.CanAdmin("models") {
		providers, err := h.providers.List(r.Context())
		if err != nil {
			return httpx.Internal(err)
		}
		items := make([]map[string]any, 0, len(providers))
		for _, p := range providers {
			items = append(items, map[string]any{"id": p.ID, "name": p.Name, "kind": p.Kind, "enabled": p.Enabled})
		}
		out["providers"] = items
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// Scoped operators can resolve a name to an ID without reading the account.
func (h *Handlers) accountOptions(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	accounts, total, err := h.users.List(r.Context(), user.ListFilter{Username: query.Get("username"), Search: query.Get("q"), NameOnly: true, Limit: intParam(query.Get("limit"), 20)})
	if err != nil {
		return httpx.Internal(err)
	}
	options := make([]map[string]string, 0, len(accounts))
	for _, a := range accounts {
		options = append(options, map[string]string{"id": a.ID, "username": a.Username, "nickname": a.Nickname})
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"users": options, "total": total})
}

func (h *Handlers) listMemberOptions(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	// The groups grant alone searches names. The email address is the users
	// grant's to read, so an actor without it matches on the name only.
	accounts, total, err := h.users.List(r.Context(), user.ListFilter{
		Search: query.Get("q"), GroupID: query.Get("group_id"),
		NameOnly: !auth.MustUser(r.Context()).CanAdmin("users"),
		Limit:    intParam(query.Get("limit"), 20), Offset: intParam(query.Get("offset"), 0),
	})
	if err != nil {
		return httpx.Internal(err)
	}
	items := make([]map[string]any, 0, len(accounts))
	for _, account := range accounts {
		items = append(items, map[string]any{"id": account.ID, "username": account.Username, "nickname": account.Nickname, "group_id": account.GroupID, "group_expires_at": account.GroupExpiresAt})
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"users": items, "total": total})
}
