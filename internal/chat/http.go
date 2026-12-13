package chat

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/conversation"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/pow"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/reqlog"
	securityevents "github.com/OnyxAxisOwO/ObsidianArc/internal/security"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/turnstile"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
)

// Handlers is the transport for chatting and for the transcript behind it.
type Handlers struct {
	service       *Service
	conversations *conversation.Store
	// Consulted before an upload is stored. Optional; nil means every
	// signed-in account may upload. Wired to the same check that gates
	// sending, because this endpoint writes too.
	Uploadable func(context.Context, user.User) error
	// Consulted before a conversation is removed. Optional; nil means every
	// signed-in account may delete their own. Wired the same way as
	// Uploadable, and for the same reason: whether a group permits something
	// is the server's business, and this package does not know what a group
	// is.
	Deletable func(context.Context, user.User) error
	// Consulted before a conversation is archived. Optional; nil means permitted.
	Archivable func(context.Context, user.User) error
	// Consulted before a turn opens a conversation inside a project.
	// Without it a well-formed id for a project that does not exist, or
	// belongs to somebody else, reaches the insert and comes back as a
	// foreign-key violation — a 500 for what is a plainly bad request.
	// Optional; nil accepts any id.
	ProjectAllowed func(context.Context, user.User, string) error
	// The operator's per-file ceiling, read per request so a change takes
	// effect without a restart. Optional; nil means the package default.
	MaxUploadBytes func() int64
	// A fast run of browser turns asks for a fresh proof of a person before
	// another provider call is made. All are optional so the zero handler used
	// by tests and deployments with the feature off behaves as before.
	Security            *securityevents.Store
	ChatChallenge       turnstile.Gate
	ChatChallengePolicy func() securityevents.ChatPolicy
	ClientIP            func(*http.Request) string
	// What stands in front of the generation lab, each optional and each
	// answered by its own settings per request: a Turnstile token, a proof
	// of work, and the plugin guards' tokens. Administrators are asked like anybody else:
	// the lab spends provider money whoever clicks, and a check nobody on the
	// operator's side ever meets is one nobody on the operator's side can test.
	ImageChallenge  turnstile.Gate
	ImagePoW        *pow.Manager
	ImagePoWEnabled func() bool
	// The difficulty this address must meet now. The challenge endpoint raises
	// it per address, so a solution taken at the base tier has to be refused
	// once the tier has risen; nil keeps the check to the signature alone.
	ImagePoWTier func(ip string) int64
	// Nil keeps every picture, as before the switch existed.
	ImageHistoryEnabled func() bool
	ImageGuards         func(ctx context.Context, tokens map[string]string, ip, username string) error
	// Slots for in-flight attachment decodes. See uploadAttachment.
	decoding chan struct{}
	// One place per account, claimed before one of the global slots. See
	// acquireDecode.
	accountDecoding KeyedPlaces
}

// How many uploads may be decoding at once, across every account.
//
// An upload holds the encoded body and the decoded picture at the same time,
// so each one costs several times the file's size while it runs. The stored
// caps say nothing about that: they are checked after the allocation. Small
// enough that a burst cannot exhaust memory, large enough that nobody sharing
// an instance waits behind one.
const maxConcurrentDecodes = 4

// How long a body may take to arrive while it holds one of those slots. The
// slot is claimed before the first byte is read, so a client that sends its
// headers and then trickles would otherwise sit on it for the server's whole
// five-minute read timeout; four of them stop everybody's uploads.
const decodeReadWindow = 2 * time.Minute

// decodePlacesPerAccount is the per-account half of the decoding bound. An
// account gets one place at a time, so its own queue waits there rather than
// on the global slots, where it would take the places every other account is
// waiting for.
const decodePlacesPerAccount = 1

// acquireDecode claims the account's place and then one of the decoding slots,
// waiting for each for as long as the request is still wanted. The release
// gives both back and is idempotent, so a path can hand them back early and
// still defer it.
func (h *Handlers) acquireDecode(ctx context.Context, account string) (func(), error) {
	// The account's place comes first, so a request queued behind its own
	// account holds no global slot while it waits.
	releaseAccount, err := h.accountDecoding.Acquire(ctx, account, decodePlacesPerAccount)
	if err != nil {
		return nil, err
	}
	select {
	case h.decoding <- struct{}{}:
	case <-ctx.Done():
		releaseAccount()
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			<-h.decoding
			releaseAccount()
		})
	}, nil
}

// boundBodyRead gives the body decodeReadWindow to arrive while a decoding
// slot is held. See BoundBodyRead for when the deadline is lifted.
func boundBodyRead(w http.ResponseWriter, r *http.Request) (bodyRead func()) {
	return BoundBodyRead(w, r, decodeReadWindow)
}

func NewHandlers(service *Service, conversations *conversation.Store) *Handlers {
	return &Handlers{
		service:       service,
		conversations: conversations,
		decoding:      make(chan struct{}, maxConcurrentDecodes),
	}
}

func (h *Handlers) Routes(mux *http.ServeMux) {
	protected := func(handler httpx.Handler) http.Handler {
		return auth.RequireUser(httpx.Wrap(handler))
	}

	mux.Handle("POST /api/chat", protected(h.chat))

	mux.Handle("GET /api/conversations", protected(h.listConversations))
	mux.Handle("GET /api/conversations/{id}", protected(h.getConversation))
	mux.Handle("PATCH /api/conversations/{id}", protected(h.updateConversation))
	mux.Handle("DELETE /api/conversations/{id}", protected(h.deleteConversation))
	mux.Handle("DELETE /api/conversations", protected(h.deleteAllConversations))
	mux.Handle("PATCH /api/conversations/{id}/messages/{message_id}", protected(h.updateMessage))

	mux.Handle("POST /api/attachments", protected(h.uploadAttachment))
	mux.Handle("GET /api/attachments/{id}", protected(h.getAttachment))

	mux.Handle("POST /api/images/generate", protected(h.generateImage))
	mux.Handle("GET /api/images/generations", protected(h.listImageGenerations))
	mux.Handle("DELETE /api/images/generations/{id}", protected(h.deleteImageGeneration))
}

// --- chat ---------------------------------------------------------------------

type chatRequest struct {
	ConversationID string   `json:"conversation_id"`
	ModelID        string   `json:"model_id"`
	Content        string   `json:"content"`
	AttachmentIDs  []string `json:"attachment_ids"`
	Reasoning      struct {
		Enabled bool   `json:"enabled"`
		Effort  string `json:"effort"`
	} `json:"reasoning"`
	TruncateFromMessageID string `json:"truncate_from_message_id"`
	WebSearch             bool   `json:"web_search"`
	Stream                *bool  `json:"stream"`
	Turnstile             string `json:"turnstile"`
	// Read only when this turn opens a new conversation; an existing one
	// keeps the project it was opened with.
	ProjectID string `json:"project_id"`
	// Accepted and ignored. The work surface that read it is gone, and the
	// decoder refuses unknown fields, so a tab still running the page from
	// before would otherwise fail every send until it was reloaded.
	Mode string `json:"mode"`
}

// chat answers one turn over Server-Sent Events.
//
// The response is a stream, which means the status code is committed before
// anything can go wrong in the middle. Everything that can be checked — the
// model, the permission, the quota — is therefore checked before the stream
// opens, so a refusal is still an ordinary JSON error with the right status.
func (h *Handlers) chat(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())

	var body chatRequest
	if err := httpx.DecodeJSON(w, r, &body, 256*1024); err != nil {
		return err
	}

	if body.ConversationID != "" && !id.Valid(body.ConversationID) {
		return httpx.BadRequest("Malformed conversation id.")
	}
	if body.TruncateFromMessageID != "" && !id.Valid(body.TruncateFromMessageID) {
		return httpx.BadRequest("Malformed message id.")
	}
	for _, attachmentID := range body.AttachmentIDs {
		if !id.Valid(attachmentID) {
			return httpx.BadRequest("Malformed attachment id.")
		}
	}
	if len(body.AttachmentIDs) > conversation.MaxAttachmentsPerMessage {
		return httpx.BadRequest("At most %d images per message.", conversation.MaxAttachmentsPerMessage)
	}
	// Trimmed before the check, as updateMessage trims. Untrimmed, a message of
	// spaces passed here, was stored empty, and was billed as a turn whose
	// transcript held no question.
	body.Content = strings.TrimSpace(body.Content)
	// A turn with neither new text nor a rewind has nothing to answer.
	if body.Content == "" && len(body.AttachmentIDs) == 0 && body.TruncateFromMessageID == "" {
		return httpx.BadRequest("Nothing to send.")
	}
	if len([]rune(body.Content)) > conversation.MaxContentChars {
		return httpx.BadRequest("Message must be %d characters or fewer.", conversation.MaxContentChars)
	}
	// The switch is drawn only while the operator offers it, but a hidden
	// control is not a permission: a page left open from before it was turned
	// off must not keep searching.
	if body.WebSearch && !h.service.WebSearchEnabled() {
		return httpx.BadRequestCode("web_search_disabled", "Web search is not enabled on this instance.")
	}
	if err := h.requireChatChallenge(r, account, body.Turnstile); err != nil {
		return err
	}

	stream := true
	if body.Stream != nil {
		stream = *body.Stream
	}

	if body.ProjectID != "" {
		if !id.Valid(body.ProjectID) {
			return httpx.BadRequest("Malformed project id.")
		}
		if h.ProjectAllowed != nil {
			if err := h.ProjectAllowed(r.Context(), account, body.ProjectID); err != nil {
				return err
			}
		}
	}

	request := TurnRequest{
		User:                  account,
		ConversationID:        body.ConversationID,
		ProjectID:             body.ProjectID,
		ModelID:               body.ModelID,
		Content:               body.Content,
		AttachmentIDs:         body.AttachmentIDs,
		TruncateFromMessageID: body.TruncateFromMessageID,
		WebSearch:             body.WebSearch,
		Stream:                stream,
		Reasoning: adapter.Reasoning{
			Enabled: body.Reasoning.Enabled,
			Effort:  adapter.Effort(body.Reasoning.Effort),
		},
	}

	resolved, release, err := h.service.Prepare(r.Context(), &request)
	if err != nil {
		translated := translatePrepareError(err)
		var decided *httpx.Error
		if errors.As(translated, &decided) {
			reqlog.Annotate(r.Context(), reqlog.Annotation{ErrorCode: decided.Code})
		}
		return translated
	}
	// Named for the request log, so "everything this account asked of this
	// model" includes the attempts that never produced a ledger row.
	reqlog.Annotate(r.Context(), reqlog.Annotation{
		ModelID:   resolved.Model.ID,
		ModelName: resolved.Model.DisplayName,
	})
	// Every path out from here, including the ones that never reach the
	// provider: an allowance reserved and not spent has to come back, and
	// a concurrency slot has to be freed.
	defer release()

	// A conversation deleted in another tab, or someone else's, is answered here
	// as the 404 it is. Once the stream is committed the only thing left to say
	// is a generic failure. The gateway reads the conversation again inside its
	// own transaction, which stays the authority.
	if body.ConversationID != "" {
		if _, err := h.conversations.Get(r.Context(), nil, account.ID, body.ConversationID); err != nil {
			return translateConversationError(err)
		}
	}
	// An edit names a message that must still be in the transcript. Once the
	// stream is open, a message that another tab removed is a generic failure,
	// so it is looked up here too. A new conversation has no messages to rewind
	// to, so naming one there is the same miss.
	if body.TruncateFromMessageID != "" {
		if body.ConversationID == "" {
			return translateConversationError(conversation.ErrMessageNotFound)
		}
		if _, err := h.conversations.Message(r.Context(), nil, account.ID, body.ConversationID, body.TruncateFromMessageID); err != nil {
			return translateConversationError(err)
		}
	}

	sse, err := httpx.NewSSE(w)
	if err != nil {
		return httpx.Internal(err)
	}

	emit := func(event string, payload any) error {
		return sse.Event(event, payload)
	}

	streamCtx, stopHeartbeat := sse.KeepAlive(r.Context())
	defer stopHeartbeat()
	if err := h.service.Run(streamCtx, request, resolved, emit); err != nil {
		// The stream is already committed, so there is no status left to set.
		// A write failure means the client went away, which the gateway has
		// already handled by saving what it had.
		if streamCtx.Err() != nil {
			return nil
		}
		// Refused before anything was written, so the person is told what to do
		// rather than that something failed. The code is what the interface
		// switches on; the sentence is the fallback for a client that does not.
		if errors.Is(err, conversation.ErrAttachmentUnavailable) {
			_ = sse.Event(EventError, ErrorPayload{
				Code:    "attachment_unavailable",
				Message: attachmentUnavailableMessage,
			})
			return nil
		}
		// The browser is told only that something went wrong, so this is the one
		// place the cause is written down.
		slog.ErrorContext(r.Context(), "chat turn failed before an answer", "error", err, "user", account.ID)
		_ = sse.Event(EventError, ErrorPayload{
			Code:    "internal",
			Message: "Something went wrong on our side.",
		})
		return nil
	}
	return nil
}

// clientIP is the address the challenge checks and the security log record. It
// is empty when the server cannot read one, and the checks accept that.
func (h *Handlers) clientIP(r *http.Request) string {
	if h.ClientIP == nil {
		return ""
	}
	return h.ClientIP(r)
}

// challengeFailure answers a verification that did not pass. Both gates use
// it, so a browser sees the same code and sentence whichever one asked; the
// wording itself is turnstile's, shared with every other challenged endpoint.
func challengeFailure(err error) error {
	if apiErr := turnstile.HTTPError(err); apiErr != nil {
		return apiErr
	}
	return httpx.Internal(err)
}

func (h *Handlers) requireChatChallenge(r *http.Request, account user.User, token string) error {
	if account.IsAdmin() || h.Security == nil || h.ChatChallengePolicy == nil {
		return nil
	}
	policy := h.ChatChallengePolicy()
	state, err := h.Security.ChatAttempt(
		r.Context(), account.ID, time.Now(), policy.Requests, policy.Window)
	if err != nil {
		return httpx.Internal(err)
	}
	if !state.Required {
		return nil
	}

	ip := h.clientIP(r)
	record := func(decision, reason string, severity securityevents.Severity) {
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer cancel()
		if err := h.Security.Record(recordCtx, nil, securityevents.Event{
			Event: securityevents.EventChatChallenge, Severity: severity,
			UserID: account.ID, Username: account.Username, IP: ip,
			Source: "chat_speed", Decision: decision, Reason: reason,
		}); err != nil {
			slog.ErrorContext(r.Context(), "could not record chat challenge", "error", err)
		}
	}

	if strings.TrimSpace(token) == "" {
		if state.Attempt == policy.Requests+1 {
			record("required", "chat submission speed crossed the configured threshold", securityevents.SeverityWarning)
		}
		return httpx.ForbiddenCode("chat_challenge_required",
			"Complete a verification check to continue chatting.")
	}
	if err := h.ChatChallenge.Check(r.Context(), token, ip); err != nil {
		// One failure explains the outcome without giving a bot a database-write
		// amplifier by submitting an unlimited stream of bogus tokens.
		if state.Attempt <= policy.Requests+2 {
			record("failed", err.Error(), securityevents.SeverityWarning)
		}
		return challengeFailure(err)
	}
	clearance := policy.Clearance
	if clearance <= 0 {
		clearance = 30 * time.Minute
	}
	clearCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	if err := h.Security.ClearChatChallenge(clearCtx, account.ID, time.Now().Add(clearance)); err != nil {
		return httpx.Internal(err)
	}
	record("passed", "visitor passed the chat speed challenge", securityevents.SeverityInfo)
	return nil
}

// requireImageChallenge asks the generation lab's checks in order of cost: the
// proof of work is arithmetic, Turnstile is a call to Cloudflare, and the
// plugin guards are calls to somebody's service. Each is a one-shot token, so
// the browser asks for a fresh one per picture.
func (h *Handlers) requireImageChallenge(r *http.Request, account user.User, body imageGenRequest) error {
	ip := h.clientIP(r)

	if h.ImagePoW != nil && h.ImagePoWEnabled != nil && h.ImagePoWEnabled() {
		if body.PoW == nil {
			return httpx.BadRequestCode("pow_required", "Proof of work challenge solution is required.")
		}
		var required int64
		if h.ImagePoWTier != nil {
			required = h.ImagePoWTier(ip)
		}
		if err := h.ImagePoW.VerifyAt(r.Context(), body.PoW, required); err != nil {
			return powError(err)
		}
	}

	if err := h.ImageChallenge.Check(r.Context(), body.Turnstile, ip); err != nil {
		return challengeFailure(err)
	}

	if h.ImageGuards != nil {
		// A guard's refusal is already worded and coded by the plugin that
		// refused; WriteError finds the *httpx.Error inside it.
		return h.ImageGuards(r.Context(), body.Guards, ip, account.Username)
	}
	return nil
}

func powError(err error) error {
	switch {
	case errors.Is(err, pow.ErrExpired):
		return httpx.BadRequestCode("pow_expired", "Proof of work challenge has expired. Please try again.")
	// Issued before activity raised the difficulty. The browser answers it the
	// way it answers an expired one, by fetching a new challenge, so it shares
	// that code, as the sign-up path does.
	case errors.Is(err, pow.ErrBelowTier):
		return httpx.BadRequestCode("pow_expired", "Proof of work challenge has expired. Please try again.")
	case errors.Is(err, pow.ErrInvalidSignature):
		return httpx.BadRequestCode("pow_invalid_signature", "Invalid proof of work challenge signature.")
	case errors.Is(err, pow.ErrMaxExceeded):
		return httpx.BadRequestCode("pow_max_exceeded", "Proof of work nonce exceeds maximum allowed number.")
	case errors.Is(err, pow.ErrInvalidNonce):
		return httpx.BadRequestCode("pow_invalid_nonce", "Invalid proof of work solution.")
	case errors.Is(err, pow.ErrReplayed):
		return httpx.BadRequestCode("pow_replayed", "Proof of work challenge salt has already been used.")
	case errors.Is(err, pow.ErrMissingSolution):
		// A solution with a field missing has always been answered as an invalid
		// one, and clients read that code, so it stays as it was.
		return httpx.BadRequestCode("pow_invalid", "Proof of work could not be verified.")
	default:
		// Not a verdict on the solution. What is left is the salt store failing,
		// which solving again cannot fix, so it is a server fault. It was answered
		// as a bad solution, which told an operator the wrong thing.
		return httpx.Internal(err)
	}
}

// attachmentUnavailableMessage is the fallback sentence for attachment_unavailable.
// The interface shows its own translation of the code; this is what an API
// client reads.
const attachmentUnavailableMessage = "An attached image is no longer available. Attach it again."

func translatePrepareError(err error) error {
	switch {
	case errors.Is(err, ErrNoModel):
		return httpx.BadRequest("Choose a model first.")
	case errors.Is(err, conversation.ErrNotFound):
		return httpx.NotFound("No such conversation.")
	case errors.Is(err, conversation.ErrMessageNotFound):
		return httpx.NotFound("No such message.")
	}

	var apiErr *httpx.Error
	if errors.As(err, &apiErr) {
		// Already a decided response — the quota hook's rejection.
		return apiErr
	}
	return model.TranslateError(err)
}

// --- conversations --------------------------------------------------------------

func (h *Handlers) listConversations(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())

	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	// The archive panel pages past its first page; without an offset the rows
	// beyond it could not be reached from this endpoint at all.
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	filter := conversation.ListFilter{Limit: limit, Offset: offset}

	q := r.URL.Query()
	if q.Has("archived") {
		archived, err := strconv.ParseBool(q.Get("archived"))
		if err == nil {
			filter.Archived = &archived
		}
	} else {
		f := false
		filter.Archived = &f
	}

	if q.Has("project_id") {
		pid := q.Get("project_id")
		filter.ProjectID = &pid
	}

	records, err := h.conversations.ListWithFilter(r.Context(), account.ID, filter)
	if err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"conversations": records})
}

func (h *Handlers) getConversation(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())
	conversationID, err := pathID(r)
	if err != nil {
		return err
	}

	record, err := h.conversations.Get(r.Context(), nil, account.ID, conversationID)
	if err != nil {
		return translateConversationError(err)
	}
	messages, err := h.conversations.Messages(r.Context(), nil, account.ID, conversationID)
	if err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"conversation": record,
		"messages":     messages,
	})
}

func (h *Handlers) updateConversation(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())
	conversationID, err := pathID(r)
	if err != nil {
		return err
	}

	var body struct {
		Title    *string `json:"title"`
		Pinned   *bool   `json:"pinned"`
		Archived *bool   `json:"archived"`
		// Files it under a project, or takes it out of one with "".
		ProjectID *string `json:"project_id"`
	}
	if err := httpx.DecodeJSON(w, r, &body, 8*1024); err != nil {
		return err
	}
	if body.ProjectID != nil && *body.ProjectID != "" && !id.Valid(*body.ProjectID) {
		return httpx.BadRequest("Malformed project id.")
	}

	if body.Archived != nil && *body.Archived {
		if err := h.mayArchive(r.Context(), account); err != nil {
			return err
		}
	}

	record, err := h.conversations.Update(r.Context(), account.ID, conversationID,
		conversation.Update{Title: body.Title, Pinned: body.Pinned, Archived: body.Archived, ProjectID: body.ProjectID})
	if err != nil {
		return translateConversationError(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"conversation": record})
}

func (h *Handlers) deleteConversation(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())
	if err := h.mayDelete(r.Context(), account); err != nil {
		return err
	}
	conversationID, err := pathID(r)
	if err != nil {
		return err
	}
	if err := h.conversations.Delete(r.Context(), account.ID, conversationID); err != nil {
		return translateConversationError(err)
	}
	return httpx.NoContent(w)
}

func (h *Handlers) deleteAllConversations(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())
	if err := h.mayDelete(r.Context(), account); err != nil {
		return err
	}
	removed, err := h.conversations.DeleteAll(r.Context(), account.ID)
	if err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": removed})
}

// Checked on both delete endpoints rather than in one place the client calls,
// because the client is not what enforces this: a hidden button is a courtesy
// and the refusal is the rule.
func (h *Handlers) mayDelete(ctx context.Context, account user.User) error {
	if h.Deletable == nil {
		return nil
	}
	return h.Deletable(ctx, account)
}

func (h *Handlers) mayArchive(ctx context.Context, account user.User) error {
	if h.Archivable == nil {
		return nil
	}
	return h.Archivable(ctx, account)
}

func (h *Handlers) updateMessage(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())
	conversationID, err := pathID(r)
	if err != nil {
		return err
	}
	messageID := r.PathValue("message_id")
	if !id.Valid(messageID) {
		return httpx.BadRequest("Malformed message id.")
	}

	var body struct {
		Content string `json:"content"`
	}
	if err := httpx.DecodeJSON(w, r, &body, 256*1024); err != nil {
		return err
	}

	content := strings.TrimSpace(body.Content)
	if content == "" {
		return httpx.BadRequest("Message content cannot be empty.")
	}
	if utf8.RuneCountInString(content) > conversation.MaxContentChars {
		return httpx.BadRequest("Message must be %d characters or fewer.", conversation.MaxContentChars)
	}

	record, err := h.conversations.UpdateMessage(r.Context(), nil, account.ID, conversationID, messageID, content)
	if err != nil {
		return translateConversationError(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"message": record})
}

// --- attachments ------------------------------------------------------------------

type uploadRequest struct {
	Mime   string `json:"mime"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	// Base64, without a data: prefix. The client has already downscaled it.
	Data string `json:"data"`
}

func (h *Handlers) uploadAttachment(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())

	// An account that cannot send a message has no reason to be filling the
	// database with pictures for one. The same gate as the chat itself,
	// applied here because this endpoint also writes.
	if h.Uploadable != nil {
		if err := h.Uploadable(r.Context(), account); err != nil {
			return err
		}
	}

	ceiling := int64(conversation.MaxAttachmentBytes)
	if h.MaxUploadBytes != nil {
		if configured := h.MaxUploadBytes(); configured > 0 {
			ceiling = configured
		}
	}

	// The slot comes before the body, not after it. What the slot protects is
	// this process's heap, and the heap is spent on reading the encoded body
	// and decoding the picture out of it — so a slot claimed once the body was
	// already buffered bounded nothing: any number of requests could be
	// holding their full body at the moment they queued for it. Deliberately
	// not a row lock: nothing here is read and then written, and what is
	// being protected is memory, not an invariant in the database.
	release, err := h.acquireDecode(r.Context(), account.ID)
	if err != nil {
		return err
	}
	defer release()
	bodyRead := boundBodyRead(w, r)

	var body uploadRequest
	// Base64 is a third larger than the bytes it carries, plus room for the
	// envelope.
	err = httpx.DecodeJSON(w, r, &body, ceiling*4/3+16*1024)
	bodyRead()
	if err != nil {
		// The body guard trips before the image is decoded, and its message
		// talks about encoded request bytes — a number that has nothing to do
		// with the picture the person chose. Say the limit they were given.
		var decided *httpx.Error
		if errors.As(err, &decided) && decided.Status == http.StatusRequestEntityTooLarge {
			return httpx.BadRequest("That image is larger than the %d MB this server accepts.",
				ceiling/(1024*1024))
		}
		return err
	}

	if !conversation.MediaAllowed(body.Mime) {
		return httpx.BadRequest("Images must be PNG, JPEG, WebP or GIF.")
	}
	data, err := base64.StdEncoding.DecodeString(body.Data)
	if err != nil {
		return httpx.BadRequest("Image data is not valid base64.")
	}
	// The declared type is what the browser says. What is stored is forwarded to
	// providers as a picture, so it is identified from its bytes the way a
	// picture a provider sent is, and stored under the type that check finds.
	checked, mime, err := checkImage(data, ceiling)
	if err != nil {
		if errors.Is(err, errImageSize) {
			return httpx.BadRequest("That image is larger than the %d MB this server accepts.",
				ceiling/(1024*1024))
		}
		return httpx.BadRequest("Images must be PNG, JPEG, WebP or GIF.")
	}

	// The encoded copy is the largest thing still reachable, and Upload is
	// about to make another one for the driver's bind.
	body.Data = ""

	record, err := h.conversations.Upload(r.Context(), conversation.UploadInput{
		UserID:   account.ID,
		Mime:     mime,
		Width:    body.Width,
		Height:   body.Height,
		Data:     checked,
		MaxBytes: ceiling,
	})
	if err != nil {
		switch {
		case errors.Is(err, conversation.ErrUnsupportedMedia):
			return httpx.BadRequest("Images must be PNG, JPEG, WebP or GIF.")
		case errors.Is(err, conversation.ErrAttachmentTooLarge):
			return httpx.BadRequest("That image is larger than the %d MB this server accepts.",
				ceiling/(1024*1024))
		case errors.Is(err, conversation.ErrTooManyPending):
			return httpx.TooManyRequests("too_many_pending_images",
				"Too many images are waiting to be sent. Send or discard some first.")
		case errors.Is(err, conversation.ErrAttachmentQuotaFull):
			return httpx.ForbiddenCode("attachment_quota_full",
				"This account is holding as many images as it may. Delete some conversations first.")
		default:
			return httpx.Internal(err)
		}
	}
	return httpx.WriteJSON(w, http.StatusCreated, map[string]any{"attachment": record})
}

func (h *Handlers) getAttachment(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())
	attachmentID, err := pathID(r)
	if err != nil {
		return err
	}

	mime, data, err := h.conversations.Blob(r.Context(), account.ID, attachmentID)
	if err != nil {
		switch {
		case errors.Is(err, conversation.ErrAttachmentDiscarded):
			// Distinct from "no such image": the picture was sent, and this
			// server simply no longer holds it. The transcript already shows
			// a placeholder, so this is the answer to a stale request.
			return httpx.NotFound("This image is no longer held on the server.")
		case errors.Is(err, conversation.ErrAttachmentNotFound):
			return httpx.NotFound("No such image.")
		}
		return httpx.Internal(err)
	}

	header := w.Header()
	header.Set("Content-Type", mime)
	header.Set("Content-Length", strconv.Itoa(len(data)))
	// Private: the URL is user-scoped, and a shared cache must not serve one
	// person's image to another.
	header.Set("Cache-Control", "private, max-age=31536000, immutable")
	// The bytes are user-supplied, so they are never rendered as a document.
	header.Set("Content-Disposition", "inline")
	header.Set("X-Content-Type-Options", "nosniff")

	http.ServeContent(w, r, "", time.Time{}, newReaderAt(data))
	return nil
}

func pathID(r *http.Request) (string, error) {
	value := r.PathValue("id")
	if !id.Valid(value) {
		return "", httpx.BadRequest("Malformed identifier.")
	}
	return value, nil
}

func translateConversationError(err error) error {
	switch {
	case errors.Is(err, conversation.ErrNotFound):
		return httpx.NotFound("No such conversation.")
	case errors.Is(err, conversation.ErrMessageNotFound):
		return httpx.NotFound("No such message.")
	case errors.Is(err, conversation.ErrProjectNotFound):
		return httpx.NotFound("No such project.")
	case errors.Is(err, conversation.ErrTitleTooLong):
		return httpx.BadRequest("Title must be %d characters or fewer.", conversation.MaxTitleChars)
	default:
		return httpx.Internal(err)
	}
}

// --- image generation ---------------------------------------------------------

// MaxImagesPerRequest is how many pictures one call may ask for.
//
// The panel only ever asks for one. The bound is here because the field is
// on the wire, and an unbounded count is a way to spend an account's
// allowance — and the operator's money with the provider — many times over
// in a single request that the quota reservation only counted once.
const MaxImagesPerRequest = 4

// MaxReferenceImages bounds how many pictures an edit request may carry.
const MaxReferenceImages = 5

// maxImageOptionChars bounds the size and style of an image call. Both are
// sent upstream and kept in the library, so an unbounded value would be stored
// and listed in full, a hundred rows at a time. Real values are a few
// characters.
const maxImageOptionChars = 64

// A generation request no longer than this carries no picture worth a
// decoding slot: it is a prompt and some settings.
const imagePromptOnlyBytes = 64 << 10

type imageGenRequest struct {
	ModelID string `json:"model_id"`
	Prompt  string `json:"prompt"`
	Size    string `json:"size"`
	Style   string `json:"style"`
	Quality string `json:"quality"`
	N       int    `json:"n"`
	// Pictures to work from, base64 as the attachment endpoint takes them.
	// Present turns the call into an edit rather than a generation.
	Image  string   `json:"image"`
	Images []string `json:"images"`
	// The lab's challenges, in the shapes sign-up takes them in — see
	// requireImageChallenge.
	Turnstile string            `json:"turnstile"`
	PoW       *pow.Solution     `json:"pow"`
	Guards    map[string]string `json:"guards"`
}

type imageGenItem struct {
	ID            string `json:"id,omitempty"`
	AttachmentID  string `json:"attachment_id,omitempty"`
	URL           string `json:"url,omitempty"`
	B64JSON       string `json:"b64_json,omitempty"`
	RevisedPrompt string `json:"revised_prompt,omitempty"`
	CreatedAt     int64  `json:"created_at,omitempty"`
	Mime          string `json:"mime,omitempty"`
}

// ImageTurnRecord is the ledger entry for an image call, built in one place
// for both doors an image request can come through, so they cannot price a
// picture differently.
//
// Image models report no token counts, so the whole charge is the model's
// per-request credit, taken once for each picture that came back — that being
// what the provider bills for. Without this the endpoint reserved an
// allowance, handed it straight back and settled nothing, so pictures were
// free and absent from the ledger while the same model used from the
// transcript was neither.
func ImageTurnRecord(
	account user.User, resolved model.Resolved, requestID string,
	startedAt time.Time, images int, status Status, code string,
) TurnRecord {
	var (
		credits    float64
		costMicros int64
	)
	// Failed image calls that produced zero images are not billed; successful
	// calls are billed per picture returned (at least one for a 200 OK call).
	if !(status == StatusError && images == 0) {
		billable := max(1, images)
		perImage := resolved.Model.CalculateCost(adapter.Usage{}, 1)
		credits = perImage.Credits * float64(billable)
		costMicros = perImage.CostMicros * int64(billable)
	}
	return TurnRecord{
		User:         account,
		Model:        resolved.Model,
		ProviderID:   resolved.Provider.ID,
		ProviderName: resolved.Provider.Name,
		RequestID:    requestID,
		Credits:      credits,
		CostMicros:   costMicros,
		Status:       status,
		ErrorCode:    code,
		StartedAt:    startedAt,
		FinishedAt:   time.Now(),
	}
}

// recordImages writes the ledger entry for an image call and settles what it
// cost; see ImageTurnRecord.
func (h *Handlers) recordImages(
	ctx context.Context, account user.User, resolved model.Resolved,
	requestID string, startedAt time.Time, images int, status Status, code string,
) {
	if h.service.OnTurn == nil {
		return
	}
	h.service.OnTurn(ctx, ImageTurnRecord(account, resolved, requestID, startedAt, images, status, code))
}

// imageFailure answers a provider call that failed, with the status that says
// whose problem it is. A rate limit is the caller's to wait out, and an outage
// or a misconfigured provider is this server's, so none of them is a 400 that
// blames the request. The code travels as a field the interface can switch on,
// not glued into the sentence.
func imageFailure(code, friendly string) error {
	switch code {
	case "provider_rate_limited":
		return httpx.TooManyRequests(code, friendly)
	case "provider_unreachable", "provider_error", "provider_auth":
		return httpx.UnavailableCode(code, friendly)
	}
	return httpx.BadRequestCode(code, "%s", friendly)
}

// SaveBudget bounds what a turn still owes once its request may be gone: the
// ledger entry, the transcript's save, the attachments it lets go of. Those
// run detached from the request, so this is the only thing that stops a
// stuck database from holding them open for ever. The OpenAI-compatible
// door's ledger writes use it too, so one turn is not given longer to be
// recorded through one door than the other.
const SaveBudget = 15 * time.Second

// pictureFetchBudget is how long each picture the provider only linked to may
// take to arrive. A picture sent inline never waits on it.
const pictureFetchBudget = 8 * time.Second

// imageDeliveryBudget is how long the library writes for one generation may
// take, measured from when the reads have finished. It is separate from the
// save budget, which the reads share: one stalled link can spend most of that.
const imageDeliveryBudget = 15 * time.Second

// fetchedPicture is one picture read from a provider's answer.
type fetchedPicture struct {
	data []byte
	mime string
	err  error
}

// readPictures reads every picture the provider returned, each on its own
// goroutine with its own budget. One deadline shared by the whole loop would
// let a single stalled URL leave the others nothing, and they would be dropped
// while still billed. Read together, a stall costs only itself.
func readPictures(
	ctx context.Context, items []adapter.GeneratedImage, ceiling int64, budget time.Duration,
	read func(context.Context, adapter.GeneratedImage, int64) ([]byte, string, error),
) []fetchedPicture {
	out := make([]fetchedPicture, len(items))
	var wg sync.WaitGroup
	for i, img := range items {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// This goroutine is outside the handler's recover, and a panic on it
			// would end the process, so a bad picture is a failed one instead.
			defer func() {
				if r := recover(); r != nil {
					slog.ErrorContext(ctx, "picture read panicked", "panic", r, "stack", string(debug.Stack()))
					out[i] = fetchedPicture{err: errImageMedia}
				}
			}()
			itemCtx, cancel := context.WithTimeout(ctx, budget)
			defer cancel()
			data, mime, err := read(itemCtx, img, ceiling)
			out[i] = fetchedPicture{data: data, mime: mime, err: err}
		}()
	}
	wg.Wait()
	return out
}

// errRecordImage marks a picture the provider delivered that this server could
// not write to its library. The fault is the server's, so it is answered as one.
var errRecordImage = errors.New("chat: could not record a generated image")

func (h *Handlers) generateImage(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())

	// The operator's per-file limit. It bounds a picture sent up to be worked
	// from as well as the ones that come back, which is why it is read before
	// the call rather than beside the writes that follow it.
	ceiling := int64(conversation.MaxAttachmentBytes)
	if h.MaxUploadBytes != nil {
		if configured := h.MaxUploadBytes(); configured > 0 {
			ceiling = configured
		}
	}

	// A prompt on its own is a few hundred bytes and needs no protection. A
	// request that carries pictures can be tens of megabytes of base64, which
	// is then decoded and sniffed below — the same cost as an upload, from an
	// endpoint that has to bound how many run at once. Those share
	// the upload endpoint's slots, claimed before the body is read for the
	// reason given there. An unknown length (chunked) is treated as large.
	releaseDecode := func() {}
	bodyRead := func() {}
	if r.ContentLength < 0 || r.ContentLength > imagePromptOnlyBytes {
		release, err := h.acquireDecode(r.Context(), account.ID)
		if err != nil {
			return err
		}
		// Handed back as soon as the reference pictures are decoded, not at
		// the end: the provider call below can take minutes, and a slot held
		// across it would stop everyone's uploads for as long. Deferred as
		// well for every path that leaves earlier.
		defer release()
		releaseDecode = release
		bodyRead = boundBodyRead(w, r)
	}

	var body imageGenRequest
	// Room for the prompt and the settings, plus each picture as base64 (a
	// third larger than the bytes it carries) with its quotes and comma. The
	// ceiling is per picture, so this is what a request at the limit needs and
	// nothing more.
	maxBodyBytes := (int64(base64.StdEncoding.EncodedLen(int(ceiling)))+16)*int64(MaxReferenceImages) + 64*1024
	err := httpx.DecodeJSON(w, r, &body, maxBodyBytes)
	bodyRead()
	if err != nil {
		var decided *httpx.Error
		if errors.As(err, &decided) && decided.Status == http.StatusRequestEntityTooLarge {
			return httpx.BadRequest("That request is larger than this server accepts.")
		}
		return err
	}
	if err := validateImageRequest(&body); err != nil {
		return err
	}

	// Decode reference pictures and release the global decoding slot BEFORE
	// external Turnstile/plugin-guard HTTP calls and quota database locks so a
	// slow external check never starves uploads across the instance.
	var rawImages []string
	if len(body.Images) > 0 {
		rawImages = body.Images
	} else if body.Image != "" {
		rawImages = []string{body.Image}
	}
	if len(rawImages) > MaxReferenceImages {
		return httpx.BadRequest("At most %d reference images may be provided.", MaxReferenceImages)
	}
	parts, err := DecodeReferencePictures(rawImages, ceiling)
	if err != nil {
		var refused *ReferenceError
		if errors.As(err, &refused) {
			return httpx.BadRequest("%s", refused.Message)
		}
		return err
	}
	body.Image, body.Images, rawImages = "", nil, nil
	releaseDecode()

	// Before the model is authorized and the quota is claimed: a refused
	// challenge costs nothing, and a script that fails one holds no slot.
	if err := h.requireImageChallenge(r, account, body); err != nil {
		return err
	}

	resolved, err := h.service.models.Authorize(r.Context(), account.GroupID, body.ModelID, account.IsAdmin())
	if err != nil {
		return translatePrepareError(err)
	}
	// The lab generates, so the model has to be one that generates. Nothing
	// about a conversation is decided here: a model can be marked for this
	// endpoint and still be an ordinary chat model in the transcript, which
	// is what most models that draw actually are.
	if !resolved.Model.SupportsImageGen {
		return httpx.BadRequest("That model does not generate images.")
	}

	reqlog.Annotate(r.Context(), reqlog.Annotation{
		ModelID:   resolved.Model.ID,
		ModelName: resolved.Model.DisplayName,
	})

	// Decided before the allowance is claimed, because the reservation has to
	// cover every picture the call may bill.
	n := body.N
	if n <= 0 {
		n = 1
	}
	if n > MaxImagesPerRequest {
		n = MaxImagesPerRequest
	}

	if strings.TrimSpace(body.Prompt) != "" {
		if err := h.service.CheckBeforeTurn(r.Context(), TurnHookInput{
			User:   account,
			Model:  resolved.Model,
			Source: "web",
			Prompt: body.Prompt,
		}); err != nil {
			return translatePrepareError(err)
		}
	}

	if h.service.Authorize != nil {
		release, err := h.service.Authorize(r.Context(), TurnRequest{
			User:     account,
			ModelID:  body.ModelID,
			Model:    resolved.Model,
			Pictures: n,
		}, resolved)
		if err != nil {
			return translatePrepareError(err)
		}
		defer release()
	}

	startedAt := time.Now()
	requestID := id.New()

	imgReq := adapter.ImageRequest{
		Model:          resolved.Upstream.ModelID,
		Prompt:         body.Prompt,
		Size:           body.Size,
		Style:          body.Style,
		Quality:        body.Quality,
		N:              n,
		ResponseFormat: resolved.Upstream.ImageResponseFormat(),
	}
	if len(parts) > 0 {
		imgReq.Images = parts
		imgReq.Image = parts[0].Data
		imgReq.ImageMime = parts[0].Mime
	}

	result, genErr := h.service.GenerateImage(r.Context(), resolved, imgReq)

	// Outliving a cancelled request for the same reason the turn path's save
	// does: the provider generated and billed for these whether or not the
	// browser is still listening, so the ledger entry is owed either way.
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(r.Context()), SaveBudget)
	defer cancelSave()

	if genErr != nil {
		// The same distinction the turn path draws in finishFailed: somebody
		// closing the panel is not the provider failing, and recording it as
		// one makes the dashboard's error rate a count of how often people
		// change their mind.
		if r.Context().Err() != nil || Cancelled(genErr) {
			h.recordImages(saveCtx, account, resolved, requestID, startedAt, 0, StatusAborted, "cancelled")
			// The client is gone; there is nobody to answer.
			return nil
		}
		code, friendly := Describe(genErr)
		h.recordImages(saveCtx, account, resolved, requestID, startedAt, 0, StatusError, code)
		return imageFailure(code, friendly)
	}
	// The reservation above covered n pictures and nothing more. A provider that
	// sends extra is billed and stored for the count that was asked for, so the
	// surplus is dropped here, before anything is charged for it.
	if len(result.Data) > n {
		result.Data = result.Data[:n]
	}
	h.recordImages(saveCtx, account, resolved, requestID, startedAt, len(result.Data), StatusOK, "")

	fetched := readPictures(saveCtx, result.Data, ceiling, pictureFetchBudget, GeneratedImageBytes)

	// Derived from the request, not saveCtx, for the same reason saveCtx is: the
	// generation is billed whether or not the browser is still there, so the
	// library rows it is owed must be written either way. The writes run one
	// after another, so one budget has to cover every picture's write.
	deliverCtx, cancelDeliver := context.WithTimeout(context.WithoutCancel(r.Context()), imageDeliveryBudget)
	defer cancelDeliver()

	delivery := imageDelivery{
		account:     account,
		modelID:     resolved.Model.ID,
		prompt:      body.Prompt,
		size:        body.Size,
		style:       body.Style,
		ceiling:     ceiling,
		keepHistory: h.ImageHistoryEnabled == nil || h.ImageHistoryEnabled(),
	}
	images, undelivered, lastFailure := h.deliverImages(deliverCtx, delivery, result.Data, fetched)

	// Every picture failing is a failure, not an empty success: the account
	// has been charged and has nothing to show, and the panel would otherwise
	// report that it generated none and say why to nobody.
	if len(images) == 0 && undelivered > 0 {
		return undeliveredFailure(lastFailure, undelivered, ceiling)
	}

	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"created": result.Created,
		"images":  images,
	})
}

// imageDelivery is what deliverImages needs from the request: who asked, with
// which model and words, and how the instance keeps what comes back.
type imageDelivery struct {
	account             user.User
	modelID             string
	prompt, size, style string
	ceiling             int64
	keepHistory         bool
}

// deliverImages takes delivery of the pictures the provider returned: inline
// when the instance keeps no history, otherwise stored and entered in the
// library. A picture that cannot be delivered is counted rather than returned
// empty, and the last reason is kept for undeliveredFailure.
func (h *Handlers) deliverImages(
	saveCtx context.Context, d imageDelivery, data []adapter.GeneratedImage, fetched []fetchedPicture,
) (images []imageGenItem, undelivered int, lastFailure error) {
	for i, img := range data {
		// No B64JSON from the provider here: inline delivery re-encodes the
		// bytes actually fetched, and a stored picture is reached by its URL,
		// so echoing the provider's copy only made the response a second
		// picture larger for the panel to hold in memory.
		item := imageGenItem{
			RevisedPrompt: img.RevisedPrompt,
		}

		picture, mime, err := fetched[i].data, fetched[i].mime, fetched[i].err
		if err == nil && !d.keepHistory {
			// Handed over inline, once: nothing is stored, so there is no
			// attachment to quota or sweep and no row to list later.
			item.B64JSON = base64.StdEncoding.EncodeToString(picture)
			item.Mime = mime
		} else if err == nil {
			var att conversation.Attachment
			att, err = h.conversations.Upload(saveCtx, conversation.UploadInput{
				UserID:   d.account.ID,
				Mime:     mime,
				Data:     picture,
				MaxBytes: d.ceiling,
			})
			if err == nil {
				item.AttachmentID = att.ID
				item.URL = "/api/attachments/" + att.ID

				gen, recErr := h.conversations.RecordImageGeneration(saveCtx, conversation.RecordImageGenerationInput{
					UserID:        d.account.ID,
					AttachmentID:  att.ID,
					ModelID:       d.modelID,
					Prompt:        d.prompt,
					RevisedPrompt: img.RevisedPrompt,
					Size:          d.size,
					Style:         d.style,
				})
				if recErr != nil {
					// Without the library row the picture cannot be found again
					// after this response, and the orphan sweep removes it. Report
					// it as undelivered rather than offer a URL that will not last.
					slog.ErrorContext(saveCtx, "could not record a generated image in the library",
						"error", recErr, "attachment", att.ID, "user", d.account.ID)
					err = fmt.Errorf("%w: %w", errRecordImage, recErr)
				} else {
					item.ID = gen.ID
					item.CreatedAt = gen.CreatedAt
				}
			}
		}
		if err != nil {
			// Dropped rather than returned empty. The provider's own URL is
			// deliberately not offered as a fallback — it is usually a
			// short-lived signed link, and handing it over makes the browser
			// fetch from the upstream, which is the one thing this endpoint
			// exists to avoid — so an item with nothing in it is a broken
			// picture on screen and no explanation.
			slog.WarnContext(saveCtx, "could not take delivery of a generated image",
				"error", err, "user", d.account.ID)
			undelivered++
			lastFailure = err
			continue
		}

		images = append(images, item)
	}

	return images, undelivered, lastFailure
}

// undeliveredFailure answers a call whose every picture failed to arrive, with
// the reason the last one gave.
func undeliveredFailure(lastFailure error, undelivered int, ceiling int64) error {
	switch {
	// A picture generated here is stored unattached, and nothing ever
	// links it to a message, so the panel fills the same pending-image
	// allowance the composer uses until the janitor clears it.
	case errors.Is(lastFailure, conversation.ErrTooManyPending):
		return httpx.TooManyRequests("too_many_pending_images",
			"Too many images are waiting to be sent. Send or discard some first.")
	case errors.Is(lastFailure, conversation.ErrAttachmentQuotaFull):
		return httpx.ForbiddenCode("attachment_quota_full",
			"This account is holding as many images as it may. Delete some conversations first.")
	case errors.Is(lastFailure, conversation.ErrAttachmentTooLarge):
		return httpx.BadRequest("The image the provider returned is larger than the %d MB this server accepts.",
			ceiling/(1024*1024))
	case errors.Is(lastFailure, errRecordImage):
		return httpx.Internal(lastFailure)
	}
	return httpx.BadRequest(
		"The provider returned %d image(s) this server could not accept.", undelivered)
}

// validateImageRequest trims the prompt and bounds what the request asks for,
// before anything is authorized or reserved for it.
func validateImageRequest(body *imageGenRequest) error {
	body.Prompt = strings.TrimSpace(body.Prompt)
	if body.Prompt == "" {
		return httpx.BadRequest("Prompt is required.")
	}
	// The same bound a chat message has. The prompt is stored with the picture
	// and listed back, so an unbounded one is kept and sent out in full each
	// time the library is opened.
	if len([]rune(body.Prompt)) > conversation.MaxContentChars {
		return httpx.BadRequest("Prompt must be %d characters or fewer.", conversation.MaxContentChars)
	}
	// Quality goes upstream and into the ledger like size and style do, so it is
	// bounded the same way; left open, it was the one option the whole-body cap
	// alone had to stop.
	if len([]rune(body.Size)) > maxImageOptionChars || len([]rune(body.Style)) > maxImageOptionChars ||
		len([]rune(body.Quality)) > maxImageOptionChars {
		return httpx.BadRequest("Size, style and quality must be %d characters or fewer.", maxImageOptionChars)
	}
	if body.ModelID == "" {
		return httpx.BadRequest("Model is required.")
	}
	return nil
}

func (h *Handlers) listImageGenerations(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())

	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	var before int64
	if raw := r.URL.Query().Get("before"); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			before = n
		}
	}
	// Sent with before by a client that has it. Without it the page is cut on
	// the timestamp alone, as older clients always were.
	beforeID := r.URL.Query().Get("before_id")

	list, err := h.conversations.ListImageGenerations(r.Context(), account.ID, limit, before, beforeID)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"generations": list,
	})
}

func (h *Handlers) deleteImageGeneration(w http.ResponseWriter, r *http.Request) error {
	account := auth.MustUser(r.Context())

	generationID := r.PathValue("id")
	if generationID == "" {
		return httpx.BadRequest("Generation ID is required.")
	}

	if err := h.conversations.DeleteImageGeneration(r.Context(), account.ID, generationID); err != nil {
		return err
	}
	return httpx.NoContent(w)
}
