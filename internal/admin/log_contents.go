package admin

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/database"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	securityevents "github.com/OnyxAxisOwO/ObsidianArc/internal/security"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
)

func (h *Handlers) logContentSettings(w http.ResponseWriter, r *http.Request) error {
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"enabled": h.settings.Bool(settings.APIRequestContentEnabled)})
}

func (h *Handlers) setLogContentSettings(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := httpx.DecodeJSON(w, r, &body, 4096); err != nil {
		return err
	}
	if body.Enabled == nil {
		return httpx.BadRequest("Give enabled.")
	}
	value := "false"
	if *body.Enabled {
		value = "true"
	}
	if err := h.settings.Set(r.Context(), settings.APIRequestContentEnabled, value); err != nil {
		return httpx.Internal(err)
	}
	return h.logContentSettings(w, r)
}

func (h *Handlers) logContent(w http.ResponseWriter, r *http.Request) error {
	key := r.PathValue("id")
	if !id.Valid(key) {
		return httpx.BadRequest("Malformed log id.")
	}
	actor := auth.MustUser(r.Context())
	if !actor.IsSuperAdmin() {
		ownerID, err := h.requests.ContentOwner(r.Context(), key)
		if err != nil {
			return httpx.Internal(err)
		}
		if ownerID != "" {
			target, err := h.users.ByID(r.Context(), nil, ownerID)
			if err != nil && !errors.Is(err, user.ErrNotFound) {
				return httpx.Internal(err)
			}
			if err == nil && target.IsAdmin() && !actor.CanManageAdmin(target) {
				return permissionDenied()
			}
		}
	}
	content, err := h.requests.Content(r.Context(), key)
	if database.IsNotFound(err) {
		return httpx.WriteJSON(w, http.StatusOK, map[string]any{"body": "", "truncated": false})
	}
	if err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, content)
}

func (h *Handlers) pruneLogContents(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Days *int `json:"days"`
	}
	if err := httpx.DecodeJSON(w, r, &body, 4096); err != nil {
		return err
	}
	if body.Days == nil || *body.Days < 0 || *body.Days > 3650 {
		return httpx.BadRequest("Give days between 0 and 3650; zero clears all recorded content.")
	}
	actor := auth.MustUser(r.Context())
	if *body.Days == 0 && !actor.IsSuperAdmin() {
		return permissionDenied()
	}
	if h.security != nil {
		if err := h.security.Record(r.Context(), nil, securityevents.Event{
			Event: eventLogPrune, Severity: securityevents.SeverityWarning,
			ActorID: actor.ID, ActorUsername: actor.Username,
			Source: "admin", Decision: "prune_contents",
			Reason: fmt.Sprintf("prune requested for request log contents older than %d days", *body.Days),
		}); err != nil {
			return httpx.Internal(err)
		}
	}
	removed, err := h.requests.PruneContents(r.Context(), *body.Days)
	if err != nil {
		return httpx.Internal(err)
	}
	if h.security != nil {
		if err := h.recordDetached(r.Context(), securityevents.Event{
			Event: eventLogPrune, Severity: securityevents.SeverityWarning,
			ActorID: actor.ID, ActorUsername: actor.Username,
			Source: "admin", Decision: "pruned_contents",
			Reason: fmt.Sprintf("request log contents older than %d days removed: %d", *body.Days, removed),
		}); err != nil {
			slog.ErrorContext(r.Context(), "could not record a completed request-log contents prune", "error", err)
		}
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"removed": removed})
}
