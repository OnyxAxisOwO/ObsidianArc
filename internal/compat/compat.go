// Package compat serves the agent-facing API at /v1.
//
// It exists so that a script, an editor plugin or a coding agent that already
// speaks somebody else's protocol can point at this instance and work. That
// is the whole ambition: it is a translation layer, not a second product.
//
// Three protocols, in three files, onto one set of adapters:
//
//   - completions.go — OpenAI's chat/completions, which most clients speak
//   - messages.go    — Anthropic's messages, which Claude Code speaks and
//     which nothing will make it stop speaking
//   - responses.go   — OpenAI's responses, which current Codex speaks and
//     which it now speaks exclusively
//
// Three rather than one because the clients do not agree and none of them
// can be talked out of it. They share everything below the wire format: the
// same key check, the same model resolution and routing, the same spend
// guard, the same ledger. What differs between the files is only spelling.
//
// Three things about all of them are deliberate.
//
// It is stateless. A completion here writes no conversation, no message and
// no attachment — the client sends the whole exchange every time, because
// that is what the protocol says. What it does write is the usage ledger,
// through exactly the same hooks the browser gateway uses, so a turn spent
// over the API counts against the same allowance as one spent in the tab.
//
// It authenticates with a key and only a key. A session cookie is ignored
// here even when the browser sends one, so a page on another origin cannot
// reach this surface by riding a signed-in user's session.
//
// It never forwards anything a provider said. Every field in every response
// below is constructed from the adapter's neutral event stream, so a
// provider's own identifiers, endpoints, reasoning signatures and internal
// metadata have no path out — not because they are filtered, but because
// they never reach this layer in the first place. The one identifier a
// caller sees is the model string they themselves sent; if the operator has
// routed it elsewhere, the answer still comes back under the name they asked
// for.
package compat

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/apikey"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/chat"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/reqlog"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
)

// Guard is the spend check, shared with the browser gateway rather than
// reimplemented: one account, a bounded number of open generations, and an
// allowance reserved at the worst case. The release it returns gives the
// reservation back and is called however the turn ends. The int is how many
// pictures the call may bill, one for anything that is not an image call.
type Guard func(context.Context, user.User, model.Model, int) (func(), error)

type Handlers struct {
	settings *settings.Service
	users    *user.Store
	groups   *group.Store
	models   *model.Store
	keys     *apikey.Store
	registry *adapter.Registry

	// Both wired to the same closures the chat gateway uses, so a turn spent
	// here is accounted for identically to one spent in a browser.
	Guard  Guard
	OnTurn func(context.Context, chat.TurnRecord)

	// Optional generic turn hooks (implemented by enabled plugins) inspected
	// before quota reservation / provider call and after generation finishes.
	BeforeTurn func(context.Context, chat.TurnHookInput) error
	AfterTurn  func(context.Context, chat.TurnHookOutput) error

	// The operator's per-picture limit, read per request so a change takes
	// effect without a restart. The browser reads the same setting, so /v1 and
	// the browser cannot disagree about how large a picture may be. Nil or zero
	// means the built-in default.
	MaxUploadBytes func() int64

	// The two holds the browser's gates apply, with the same predicates they
	// use, so the two doors cannot disagree about who is held. Those gates
	// read the session cookie and never see a bearer key, so a key has to be
	// checked here. Read per request, so a policy switched on takes effect on
	// the next call. Nil means no hold; the server wires both.
	MustEnrolTwoFactor func(user.User) bool
	MustBindOIDC       func(context.Context, user.User) (bool, error)

	// Bounds how many request bodies each account may be reading at once. It
	// belongs to this Handlers, so to this server, and every /v1 body is read
	// through it. See bodyPlaces.
	bodies bodyPlaces

	// How long a body may take to arrive once its place is granted. Zero means
	// bodyReadWindow. Tests shorten it, so a real server can show the window
	// running out without waiting minutes.
	bodyWindow time.Duration
}

func NewHandlers(
	set *settings.Service,
	users *user.Store,
	groups *group.Store,
	models *model.Store,
	keys *apikey.Store,
	registry *adapter.Registry,
) *Handlers {
	return &Handlers{
		settings: set,
		users:    users,
		groups:   groups,
		models:   models,
		keys:     keys,
		registry: registry,
	}
}

func (h *Handlers) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/models", h.serve(h.listModels))
	mux.HandleFunc("GET /v1/models/{id}", h.serve(h.getModel))
	mux.HandleFunc("POST /v1/chat/completions", h.serve(h.completions))

	// The Anthropic shape, for the clients that speak only it. Its own error
	// envelope, because that is the one thing its callers parse before they
	// have anything else to go on.
	mux.HandleFunc("POST /v1/messages", h.serveAs(writeAnthropicError, h.messages))
	mux.HandleFunc("POST /v1/messages/count_tokens", h.serveAs(writeAnthropicError, h.countTokens))

	// The Responses shape, which is the only one current Codex will speak.
	// Its errors are the same envelope as chat/completions.
	mux.HandleFunc("POST /v1/responses", h.serve(h.responses))

	// Image generations and edits, OpenAI shape.
	mux.HandleFunc("POST /v1/images/generations", h.serve(h.imagesGenerations))
	mux.HandleFunc("POST /v1/images/edits", h.serve(h.imagesGenerations))

	// Audio, OpenAI shape: speech synthesis and audio transcription.
	mux.HandleFunc("POST /v1/audio/speech", h.serve(h.speech))
	mux.HandleFunc("POST /v1/audio/transcriptions", h.serve(h.transcriptions))

	// Anything else under /v1 is a client pointed at an endpoint this server
	// does not implement, and should read as that rather than as the SPA.
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, notFound("Unknown endpoint: "+r.URL.Path))
	})
}

// caller is who is on the other end of a /v1 request.
type caller struct {
	account user.User
	key     apikey.Key
}

type handler func(http.ResponseWriter, *http.Request, caller) error

// serve authenticates, then runs the handler and renders whatever it returns
// in OpenAI's error shape. Every route goes through it or serveAs; there is
// no unauthenticated path under /v1.
func (h *Handlers) serve(next handler) http.HandlerFunc {
	return h.serveAs(writeError, next)
}

// serveAs is serve with another protocol's error envelope. The failures
// themselves are the same values either way — an apiError carries a decided
// status and a sentence written for a person — and only the wrapper around
// them changes.
func (h *Handlers) serveAs(render func(http.ResponseWriter, error), next handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Before authenticate, so a refused request is still a row marked as an
		// API call. The account is added by authenticate once it is known.
		reqlog.Annotate(r.Context(), reqlog.Annotation{Channel: reqlog.ChannelAPI})

		who, err := h.authenticate(r)
		if err != nil {
			annotateFailure(r, err)
			logFailure(r, err)
			render(w, err)
			return
		}
		// Only now, once the request is genuinely being served: recording it
		// on every presentation would make an unauthenticated probe a write.
		// Resolve already returned LastUsedAt, so ordinary hot-key traffic can
		// skip both the goroutine and its database round trip.
		if who.key.NeedsTouch(time.Now()) {
			go func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
				defer cancel()
				_ = h.keys.Touch(ctx, who.key.ID)
			}()
		}

		// The session middleware saw no cookie on this request, so the log
		// would have it as anonymous. This is the only layer that knows whose
		// key it was.
		reqlog.Annotate(r.Context(), reqlog.Annotation{
			UserID:   who.account.ID,
			Username: who.account.Username,
			Channel:  reqlog.ChannelAPI,
		})

		if h.settings.Bool(settings.APIRequestContentEnabled) && r.Method == http.MethodPost {
			switch r.URL.Path {
			case "/v1/chat/completions", "/v1/messages", "/v1/responses":
				reqlog.CaptureRequest(r)
			}
		}
		if err := next(w, r, who); err != nil {
			annotateFailure(r, err)
			logFailure(r, err)
			render(w, err)
		}
	}
}

// annotateFailure puts the error code of an answer on its request-log row. A
// refusal from authenticate and a failure from a handler both go through it,
// so the log reads the same whichever of the two answered the request.
func annotateFailure(r *http.Request, err error) {
	var rendered apiError
	if asAPIError(err, &rendered) {
		reqlog.Annotate(r.Context(), reqlog.Annotation{ErrorCode: rendered.code})
	}
}

// logFailure writes the cause of a server-side failure to the log. The envelope
// withholds it on purpose, and the request log has only the status and the
// path, so without this a database error answered as a 500 leaves no trace of
// what failed. Client errors are not logged here: they are the caller's doing.
func logFailure(r *http.Request, err error) {
	var rendered apiError
	if !asAPIError(err, &rendered) {
		rendered = internalError(err)
	}
	if rendered.status < http.StatusInternalServerError {
		return
	}
	// A caller who hung up cancels whatever it was waiting on, and the lookup
	// that was interrupted is not a fault on this side. Logged, every disconnect
	// during sign-in would read as an error.
	if r.Context().Err() != nil && errors.Is(err, context.Canceled) {
		return
	}
	slog.ErrorContext(r.Context(), "API request failed",
		"code", rendered.code, "error", rendered.cause)
}

// authenticate resolves the bearer token to an account and checks every
// condition that must hold before it may spend anything.
//
// The failures are deliberately indistinguishable from one another: a bad
// key, a revoked key and a key belonging to a group without API access all
// answer the same way, so the endpoint cannot be used to learn which of those
// is true. A banned account is the exception, as it is at sign-in: only a
// working key reaches that answer, so it tells nobody anything they could not
// learn by holding the key, and the person holding it is owed the reason —
// a client that only says "invalid key" sends them to look for a typo.
func (h *Handlers) authenticate(r *http.Request) (caller, error) {
	if !h.settings.Bool(settings.APIEnabled) {
		return caller{}, apiError{
			status:  http.StatusNotFound,
			kind:    "invalid_request_error",
			code:    "api_disabled",
			message: "The API is not enabled on this instance.",
		}
	}

	token := bearer(r)
	if token == "" {
		return caller{}, unauthorized("No API key provided. Send it as: Authorization: Bearer <key>.")
	}

	// Only a lookup that found nothing is a bad key. A database failure here
	// answered as one would send the client to replace a working key, and it
	// would never reach the log.
	key, err := h.keys.Resolve(r.Context(), token)
	if err != nil {
		if errors.Is(err, apikey.ErrPaused) {
			// Named like the refusals below, so the request log says whose key was
			// paused. A failed lookup only leaves the row unnamed; the answer is
			// the same either way.
			if account, lookupErr := h.users.ByID(r.Context(), nil, key.UserID); lookupErr == nil {
				reqlog.Annotate(r.Context(), reqlog.Annotation{UserID: account.ID, Username: account.Username})
			}
			return caller{}, apiError{
				status:  http.StatusUnauthorized,
				kind:    "invalid_request_error",
				code:    "api_key_paused",
				message: "This API key has been paused. Resume it in your account settings to continue.",
			}
		}
		if !errors.Is(err, apikey.ErrNotFound) {
			return caller{}, internalError(err)
		}
		return caller{}, invalidKey()
	}

	account, err := h.users.ByID(r.Context(), nil, key.UserID)
	if err != nil {
		if !errors.Is(err, user.ErrNotFound) {
			return caller{}, internalError(err)
		}
		return caller{}, invalidKey()
	}
	// Named before any refusal below, so the request log says whose key was
	// refused and why. Only an unknown key is logged without a name: there is
	// no account to put on the row.
	reqlog.Annotate(r.Context(), reqlog.Annotation{UserID: account.ID, Username: account.Username})
	if account.Status == user.StatusDisabled {
		return caller{}, banned(account.BanReason)
	}
	if !account.IsActive() {
		return caller{}, invalidKey()
	}
	if !account.IsAdmin() && account.APIRestrictedAt(time.Now()) {
		message := "API access is restricted for this account."
		if reason := strings.TrimSpace(account.APIRestrictionReason); reason != "" {
			message += " Reason: " + reason
		}
		return caller{}, apiError{
			status:  http.StatusForbidden,
			kind:    "permission_error",
			code:    "api_restricted",
			message: message,
		}
	}

	// No confirmation check here. The gateway's guard and the upload path hold
	// the rule, and they run before anything is spent with the whole condition
	// in view. A copy here would have to decide whether verification is in
	// force at all, and would refuse an account the rest of the site lets
	// through. Listing what a key may use costs nothing and is what the browser
	// already lets an unconfirmed account do.

	// Administrators bypass the per-group grant, the way they bypass every
	// other group restriction — but not the instance-wide switch above.
	if !account.IsAdmin() {
		membership, err := h.groups.ByID(r.Context(), nil, account.GroupID)
		if err != nil {
			if !errors.Is(err, group.ErrNotFound) {
				return caller{}, internalError(err)
			}
			return caller{}, invalidKey()
		}
		if !membership.APIAccess {
			return caller{}, invalidKey()
		}
	}

	// The two holds the session gates apply. A key issued before the operator
	// switched a policy on would otherwise keep spending through it. Unlike the
	// refusals above these name the hold: whoever holds the key is the account
	// that has to enrol or link, and the browser says the same. They come after
	// the grant check so a key in a group without API access still answers
	// exactly as a bad key does.
	if h.MustEnrolTwoFactor != nil && h.MustEnrolTwoFactor(account) {
		return caller{}, apiError{
			status:  http.StatusForbidden,
			kind:    "permission_error",
			code:    "two_factor_enrolment_required",
			message: "Set up two-step sign-in before continuing.",
		}
	}
	if h.MustBindOIDC != nil {
		must, err := h.MustBindOIDC(r.Context(), account)
		if err != nil {
			// The browser's binding gate lets the account through on this same
			// error. Here it refuses instead: letting a held key through on a
			// failed lookup is the one thing the hold exists to prevent, and the
			// client can simply ask again. The caller of authenticate logs the
			// failure once, with its cause.
			return caller{}, internalError(err)
		}
		if must {
			return caller{}, apiError{
				status:  http.StatusForbidden,
				kind:    "permission_error",
				code:    "oidc_binding_required",
				message: "Link an OpenID Connect identity before continuing.",
			}
		}
	}
	return caller{account: account, key: key}, nil
}

func bearer(r *http.Request) string {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if header == "" {
		// What several clients send when they are configured for a service
		// that wants the key in its own header.
		return strings.TrimSpace(r.Header.Get("X-Api-Key"))
	}
	scheme, value, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(value)
}

// --- models -------------------------------------------------------------------

type modelObject struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
	// Not part of OpenAI's schema, and additive: a client that does not know
	// the field ignores it, and one listing models for a human can show
	// something better than an identifier.
	DisplayName string `json:"display_name,omitempty"`
	Description string `json:"description,omitempty"`
}

// ownedBy is a constant rather than the provider's name. Which upstream
// serves a model is the operator's business, and the field has no other use.
const ownedBy = "obsidian-arc"

func (h *Handlers) listModels(w http.ResponseWriter, r *http.Request, who caller) error {
	available, err := h.available(r.Context(), who)
	if err != nil {
		return err
	}

	refs := publicRefs(available)
	data := make([]modelObject, 0, len(available))
	for _, record := range available {
		data = append(data, describeModel(record, refs[record.ID]))
	}
	return writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (h *Handlers) getModel(w http.ResponseWriter, r *http.Request, who caller) error {
	available, err := h.available(r.Context(), who)
	if err != nil {
		return err
	}
	wanted := r.PathValue("id")
	refs := publicRefs(available)
	if record, ok := findListed(available, refs, wanted); ok {
		return writeJSON(w, http.StatusOK, describeModel(record, refs[record.ID]))
	}
	return unknownModel(wanted)
}

func describeModel(record model.Model, ref string) modelObject {
	return modelObject{
		ID:          ref,
		Object:      "model",
		Created:     record.CreatedAt / 1000,
		OwnedBy:     ownedBy,
		DisplayName: record.DisplayName,
		Description: record.Description,
	}
}

// --- what a model is called from outside ---------------------------------------

// publicRefs assigns each available model the identifier these endpoints
// advertise it under: the API name an administrator set, or failing that the
// model id they entered, which is the name the upstream itself knows it by.
//
// The row id is not used: it is a ULID, permanent and correct but unusable.
// Someone filling in a config file, or reading a dropdown their client built
// from /v1/models, would get twenty-six random characters and no way to tell
// one model from another. The model id is the string people already expect
// to type into an OpenAI-compatible client, so it is the one this instance
// answers to.
//
// That does mean the listing names the upstream model, and often its vendor
// with it. An operator who would rather it did not sets an API name on the
// model, and that is what is offered and accepted instead — the request still
// goes upstream under the model id. The provider's own name is not served
// anywhere either way.
//
// The row id and the display name keep resolving too, so a client configured
// before this goes on working. The upstream id does not, once an API name is
// set: leaving it live would be a second, unadvertised name for the thing the
// operator had just renamed.
func publicRefs(records []model.Model) map[string]string {
	claims := make(map[string]int, len(records))
	for _, record := range records {
		if name := model.PublicName(record.APIName, record.ModelID); name != "" {
			claims[name]++
		}
	}

	// model.APIRef holds the rules, because the lookup a request goes through
	// has to give out the same names this listing does.
	refs := make(map[string]string, len(records))
	for _, record := range records {
		refs[record.ID] = model.APIRef(record.ID, record.ModelID, record.APIName,
			claims[model.PublicName(record.APIName, record.ModelID)])
	}
	return refs
}

// findListed resolves a model id against the listing with model.PickAPIRow,
// the ranking model.FindAPIModel uses, so a GET and a POST naming the same
// model reach the same row. `refs` is what the listing gave out — the API
// name where one is set, and only that: the upstream id is not a fourth
// spelling.
func findListed(available []model.Model, refs map[string]string, wanted string) (model.Model, bool) {
	rows := make([]model.APIRow, 0, len(available))
	for _, record := range available {
		ref := refs[record.ID]
		rows = append(rows, model.APIRow{
			ID: record.ID, ModelID: record.ModelID, APIName: record.APIName,
			DisplayName: record.DisplayName, Ref: ref, Qualified: ref != record.ModelID,
		})
	}
	if i := model.PickAPIRow(rows, wanted); i >= 0 {
		return available[i], true
	}
	return model.Model{}, false
}

// available is what this caller may actually send to: the same listing the
// model picker gets, minus the entries their group can see but not use,
// and filtered by any model restriction configured on the API key.
func (h *Handlers) available(ctx context.Context, who caller) ([]model.Model, error) {
	listed, err := h.models.ListForUser(ctx, who.account.GroupID, who.account.IsAdmin())
	if err != nil {
		return nil, internalError(err)
	}
	usable := make([]model.Model, 0, len(listed))
	restrictions := keyModelIDs(who.key)
	for _, record := range listed {
		// A model the group may see but not query would be a listing entry
		// that fails on use. The picker shows those to advertise an upgrade;
		// an API client has nobody to advertise to.
		if !record.Usable {
			continue
		}
		if len(restrictions) > 0 && !matchesRestriction(record, restrictions) {
			continue
		}
		usable = append(usable, record)
	}
	return usable, nil
}

// resolveModel maps what the client asked for onto a row id.
//
// Identifiers are accepted first, then display names, because the listing
// above gives out identifiers but a person writing a config file would rather
// type the name they see in the interface. A name that matches nothing is
// reported exactly as one that is not permitted, so the endpoint cannot be
// used to enumerate what exists.
func (h *Handlers) resolveModel(ctx context.Context, who caller, wanted string) (string, error) {
	wanted = strings.TrimSpace(wanted)
	if wanted == "" {
		return "", badRequest("model", "No model was specified.")
	}

	restrictions := keyModelIDs(who.key)
	modelID, err := h.models.FindAPIModel(ctx, who.account.GroupID, who.account.IsAdmin(), restrictions, wanted)
	if err != nil {
		if !errors.Is(err, model.ErrNotFound) {
			return "", internalError(err)
		}
		if len(restrictions) > 0 {
			return "", apiError{
				status:  http.StatusForbidden,
				kind:    "invalid_request_error",
				code:    "model_not_permitted",
				message: "This API key is restricted to the selected models.",
			}
		}
		return "", unknownModel(wanted)
	}
	return modelID, nil
}

// keyModelIDs is the set of models a key may use; nil means any model. A key
// that names one model in ModelID alone must stay limited to it. The key store
// fills the list whenever it sets ModelID, so this branch is not reached today,
// but dropping it would turn such a key into one that may use every model.
func keyModelIDs(key apikey.Key) []string {
	if len(key.ModelIDs) > 0 {
		return key.ModelIDs
	}
	if key.ModelID != "" {
		return []string{key.ModelID}
	}
	return nil
}

func matchesRestriction(record model.Model, restrictions []string) bool {
	for _, restriction := range restrictions {
		if strings.EqualFold(record.ID, restriction) || strings.EqualFold(record.DisplayName, restriction) {
			return true
		}
	}
	return false
}

func (h *Handlers) checkBeforeTurn(ctx context.Context, who caller, resolved model.Resolved, prompt string) error {
	if h.BeforeTurn == nil || strings.TrimSpace(prompt) == "" {
		return nil
	}
	if err := h.BeforeTurn(ctx, chat.TurnHookInput{
		User:   who.account,
		Model:  resolved.Model,
		Source: "api",
		Prompt: prompt,
	}); err != nil {
		return translateGuardError(err)
	}
	return nil
}

func (h *Handlers) checkAfterTurn(ctx context.Context, who caller, resolved model.Resolved, requestID, prompt, reply string) error {
	if h.AfterTurn == nil || strings.TrimSpace(reply) == "" {
		return nil
	}
	if err := h.AfterTurn(ctx, chat.TurnHookOutput{
		User:      who.account,
		Model:     resolved.Model,
		Source:    "api",
		Prompt:    prompt,
		Reply:     reply,
		RequestID: requestID,
	}); err != nil {
		return translateGuardError(err)
	}
	return nil
}

func extractPromptText(req adapter.ChatRequest) string {
	var b strings.Builder
	write := func(s string) {
		if strings.TrimSpace(s) == "" {
			return
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(s)
	}
	write(req.System)
	for _, part := range req.SystemParts {
		if part.Kind == adapter.PartText {
			write(part.Text)
		}
	}
	for _, msg := range req.Messages {
		for _, part := range msg.Parts {
			if part.Kind == adapter.PartText || part.Kind == adapter.PartToolResult {
				write(part.Text)
			}
		}
	}
	return b.String()
}

func combineReplyText(reasoning, answer string) string {
	if reasoning != "" && answer != "" {
		return reasoning + "\n" + answer
	}
	if reasoning != "" {
		return reasoning
	}
	return answer
}

// --- errors -------------------------------------------------------------------

// statusClientClosedRequest answers a request the client abandoned before it
// was served. No standard code names that, and nobody reads the answer, so the
// value only has to be one the logs can recognise.
const statusClientClosedRequest = 499

// apiError is a failure in the shape OpenAI clients parse. It is separate
// from httpx.Error because the two vocabularies differ: this one carries a
// `type` from OpenAI's small fixed set, and clients branch on it.
type apiError struct {
	status  int
	kind    string
	code    string
	message string
	// Kept for the log and never rendered: it is the detail that would name
	// an endpoint or a provider.
	cause error
}

func (e apiError) Error() string {
	if e.cause != nil {
		return e.message + ": " + e.cause.Error()
	}
	return e.message
}

func (e apiError) Unwrap() error { return e.cause }

func unauthorized(message string) apiError {
	return apiError{
		status:  http.StatusUnauthorized,
		kind:    "invalid_request_error",
		code:    "invalid_api_key",
		message: message,
	}
}

func invalidKey() apiError {
	return unauthorized("Incorrect API key provided, or it is no longer valid.")
}

// The reason is the administrator's own words, in whatever language they
// wrote it; the sentence around it is English like every other answer here.
func banned(reason string) apiError {
	message := "This account has been banned."
	if reason = strings.TrimSpace(reason); reason != "" {
		message = "This account has been banned. Reason: " + reason
	}
	return apiError{
		status:  http.StatusForbidden,
		kind:    "permission_error",
		code:    "account_banned",
		message: message,
	}
}

// One wording for all three protocols, and it carries both numbers.
//
// The refusal names the number, because "Too many tools in one request." alone
// is a dead end: the person has no way to act on it, and the operator cannot
// tell 257 from 5000 without asking them to count.
func tooManyToolsMessage(declared int) string {
	return "Too many tools in one request: " + strconv.Itoa(declared) +
		" declared, at most " + strconv.Itoa(maxTools) + "."
}

func badRequest(param, message string) apiError {
	return apiError{
		status:  http.StatusBadRequest,
		kind:    "invalid_request_error",
		code:    param,
		message: message,
	}
}

func notFound(message string) apiError {
	return apiError{
		status:  http.StatusNotFound,
		kind:    "invalid_request_error",
		code:    "not_found",
		message: message,
	}
}

func unknownModel(wanted string) apiError {
	return apiError{
		status: http.StatusNotFound,
		kind:   "invalid_request_error",
		code:   "model_not_found",
		message: "The model '" + wanted +
			"' does not exist or you do not have access to it.",
	}
}

func internalError(err error) apiError {
	return apiError{
		status:  http.StatusInternalServerError,
		kind:    "server_error",
		code:    "internal_error",
		message: "Something went wrong on our side.",
		cause:   err,
	}
}

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
	Param   string `json:"param,omitempty"`
}

// asAPIError is errors.As for the one error type this package renders, named
// so the three surfaces read the same and none of them reaches for errors.As
// with the wrong target.
func asAPIError(err error, target *apiError) bool { return errors.As(err, target) }

func writeError(w http.ResponseWriter, err error) {
	var rendered apiError
	if !asAPIError(err, &rendered) {
		rendered = internalError(err)
	}
	if rendered.status == http.StatusUnauthorized {
		// Tells a client library that the credential was the problem, rather
		// than leaving it to guess from the body.
		w.Header().Set("WWW-Authenticate", `Bearer realm="api"`)
	}
	_ = writeJSON(w, rendered.status, errorEnvelope{Error: errorBody{
		Message: rendered.message,
		Type:    rendered.kind,
		Code:    rendered.code,
	}})
}

func writeJSON(w http.ResponseWriter, status int, payload any) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(payload)
}
