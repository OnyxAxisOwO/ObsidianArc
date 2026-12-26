// Package chat is the gateway: the one path from a user's message to a
// provider and back.
//
//	permission → transcript → adapter → stream → persist
//
// Two things about it are worth stating up front, because everything else
// follows from them.
//
// Cancellation is the request context. When the browser closes the stream —
// which is what pressing Stop does — r.Context() is cancelled, which cancels
// the outbound HTTP request, which closes the connection to the provider, so
// it stops generating and stops billing. There is no stop endpoint and no
// registry of in-flight requests to keep in step.
//
// Persistence outlives cancellation. The partial answer a user read before
// pressing Stop is theirs, and the tokens it cost were spent, so the save
// runs on a context detached from the request's.
package chat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/conversation"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/database"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/plugingate"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
)

type Service struct {
	db            *database.DB
	conversations *conversation.Store
	models        *model.Store
	registry      *adapter.Registry
	settings      *settings.Service
	// Called once per completed turn, whatever its outcome. Phase 5 hangs the
	// usage ledger here; nil until then.
	OnTurn func(context.Context, TurnRecord)
	// Authorize runs once a turn is resolved and before anything is
	// written. The release it hands back is called when the turn is over,
	// however it ends — that is where a reservation is given back and a
	// concurrency slot freed.
	Authorize func(context.Context, TurnRequest, model.Resolved) (Release, error)
	// ProjectInstructions is the standing brief of the project a
	// conversation was opened in, appended after the operator's prompt and
	// the model's. Appended, never substituted: the instance prompt is
	// where the rules an account must not switch off live, and this text is
	// written by that account. Optional; nil means projects add nothing.
	ProjectInstructions func(ctx context.Context, actor user.User, projectID string) string

	gate      plugingate.Gate
	turnHooks []TurnHook
}

func NewService(
	db *database.DB,
	conversations *conversation.Store,
	models *model.Store,
	registry *adapter.Registry,
	set *settings.Service,
) *Service {
	return &Service{
		db:            db,
		conversations: conversations,
		models:        models,
		registry:      registry,
		settings:      set,
	}
}

// TurnRequest is one turn, as the client asked for it.
type TurnRequest struct {
	User           user.User
	ConversationID string
	ModelID        string
	Content        string
	AttachmentIDs  []string
	Reasoning      adapter.Reasoning
	// Remove this message and everything after it before answering. One field
	// covers all three ways a transcript is rewound:
	//
	//	regenerate    — the assistant message, with no new content
	//	edit & resend — the user message, with the rewritten content
	//	retry a failure — the failed assistant message, no content
	TruncateFromMessageID string
	// Search the public web for this turn and hand the results to the model
	// as reference material. Only honoured while the operator has the switch
	// on; the handler refuses the turn otherwise.
	WebSearch bool
	Stream    bool
	// Where a new conversation belongs, read only when one is created: the
	// project of an existing thread is its own, and a later turn cannot
	// move it.
	ProjectID string
	// Resolved by Prepare, then used by the quota hook.
	Model model.Model
	// How many pictures an image call may bill. The allowance reserves for
	// each of them, because the ledger charges each one that comes back. Zero
	// for a text turn, which is one generation.
	Pictures int
}

// TurnRecord is what happened, handed to OnTurn once the turn is over.
type TurnRecord struct {
	User           user.User
	Model          model.Model
	ProviderID     string
	ProviderName   string
	ConversationID string
	MessageID      string
	RequestID      string
	Usage          adapter.Usage
	Credits        float64
	CostMicros     int64
	Status         Status
	ErrorCode      string
	StartedAt      time.Time
	FinishedAt     time.Time
}

type Status string

const (
	StatusOK       Status = "ok"
	StatusError    Status = "error"
	StatusAborted  Status = "aborted"
	StatusRejected Status = "rejected"
)

// Events the handler forwards to the browser. Named rather than free-form so
// the client's reader and this file cannot drift.
const (
	EventStart     = "start"
	EventSearch    = "search"
	EventDelta     = "delta"
	EventReasoning = "reasoning"
	EventUsage     = "usage"
	EventDone      = "done"
	EventError     = "error"
)

type StartPayload struct {
	ConversationID string `json:"conversation_id"`
	Title          string `json:"title"`
	UserMessageID  string `json:"user_message_id,omitempty"`
	ModelID        string `json:"model_id"`
	ModelName      string `json:"model_name"`
}

type TextPayload struct {
	Text string `json:"text"`
}

// SearchPayload is how the reader learns that the wait before the first token
// included a search, without putting the query or the results themselves into
// the stream. The first frame says the search has started; the second says how
// it ended.
type SearchPayload struct {
	Searching bool `json:"searching,omitempty"`
	Results   int  `json:"results"`
	Failed    bool `json:"failed,omitempty"`
}

type UsagePayload struct {
	InputTokens     int `json:"input_tokens"`
	OutputTokens    int `json:"output_tokens"`
	ReasoningTokens int `json:"reasoning_tokens"`
}

type DonePayload struct {
	MessageID string              `json:"message_id"`
	Stats     *conversation.Stats `json:"stats,omitempty"`
	Stopped   bool                `json:"stopped"`
	Refused   bool                `json:"refused,omitempty"`
	Streamed  bool                `json:"streamed"`
	// Set when streaming was asked for but the endpoint could not, naming
	// why, so the interface can say what happened rather than behaving
	// differently in silence.
	StreamFallback string `json:"stream_fallback,omitempty"`
}

type ErrorPayload struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Present when a message row was written for the failure, so the client
	// can render it in place rather than as a toast.
	MessageID string `json:"message_id,omitempty"`
}

// Emit is how the gateway talks to the transport. Returning an error stops
// the turn, which is how a disconnected client cancels the provider call.
type Emit func(event string, payload any) error

var ErrNoModel = errors.New("chat: no model selected")

// Release undoes what Prepare claimed. Always non-nil, so a caller can
// defer it without checking.
type Release func()

// Prepare resolves and authorises everything a turn needs before any of it is
// written, so a rejected turn leaves the transcript untouched.
//
// The release it returns must be called when the turn is over. It is what
// gives back the allowance reserved for a turn that overestimated, and
// the concurrency slot for one that never ran; deferring it in the caller
// is what makes both leak-free on every path out, including the ones that
// fail between here and the first token.
func (s *Service) Prepare(ctx context.Context, req *TurnRequest) (model.Resolved, Release, error) {
	noop := Release(func() {})
	if req.ModelID == "" {
		return model.Resolved{}, noop, ErrNoModel
	}

	resolved, err := s.models.Authorize(ctx, req.User.GroupID, req.ModelID, req.User.IsAdmin())
	if err != nil {
		return model.Resolved{}, noop, err
	}
	req.Model = resolved.Model

	if len(s.turnHooks) > 0 && strings.TrimSpace(req.Content) != "" {
		if err := s.CheckBeforeTurn(ctx, TurnHookInput{
			User:   req.User,
			Model:  resolved.Model,
			Source: "web",
			Prompt: req.Content,
		}); err != nil {
			return model.Resolved{}, noop, err
		}
	}

	if s.Authorize == nil {
		return resolved, noop, nil
	}
	release, err := s.Authorize(ctx, *req, resolved)
	if err != nil {
		return model.Resolved{}, noop, err
	}
	if release == nil {
		release = noop
	}
	return resolved, release, nil
}

// Run executes one turn. It writes the user's message, streams the answer,
// saves it, and reports what it cost.
//
// Everything it does to the database happens in one of two short
// transactions — one before the provider call and one after — never across
// it. A transaction held open for the length of a generation would hold a
// connection for minutes.
func (s *Service) Run(ctx context.Context, req TurnRequest, resolved model.Resolved, emit Emit) error {
	startedAt := time.Now()
	// Identifies this turn in the usage ledger, and makes writing that row
	// idempotent if it is ever retried.
	requestID := id.New()

	prepared, err := s.openTurn(ctx, req)
	if err != nil {
		return err
	}

	// The pictures in this conversation stop being ours the moment the turn
	// carrying them has been dispatched. Deferred rather than placed after
	// the provider call so that it also covers the paths that never get
	// there, and detached because the request context is cancelled the
	// instant the browser goes away.
	if !s.settings.Bool(settings.AttachmentRetain) {
		defer func() {
			dropCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), SaveBudget)
			defer cancel()
			if _, err := s.conversations.Discard(dropCtx, prepared.conversationID); err != nil {
				slog.ErrorContext(dropCtx, "could not discard attachment data",
					"error", err, "conversation", prepared.conversationID)
			}
		}()
	}

	// Once the user's message is committed, every way out has to leave a record
	// of the turn: an error row when something failed, an aborted usage row when
	// the reader went away. Returning bare left neither.
	var clientGone bool
	watched := func(event string, payload any) error {
		if err := emit(event, payload); err != nil {
			clientGone = true
			return err
		}
		return nil
	}
	abandon := func(err error) error {
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), SaveBudget)
		defer cancel()
		return s.finishFailed(saveCtx, ctx, finished{
			requestID: requestID,
			request:   req,
			resolved:  resolved,
			prepared:  prepared,
			startedAt: startedAt,
		}, err, emit, clientGone)
	}

	if err := watched(EventStart, StartPayload{
		ConversationID: prepared.conversationID,
		Title:          prepared.title,
		UserMessageID:  prepared.userMessageID,
		ModelID:        resolved.Model.ID,
		ModelName:      resolved.Model.DisplayName,
	}); err != nil {
		return abandon(err)
	}

	chatRequest, err := s.buildRequest(ctx, req, resolved, prepared, emit)
	if err != nil {
		return abandon(err)
	}

	var (
		answer     strings.Builder
		reasoning  strings.Builder
		usage      adapter.Usage
		firstToken time.Time
	)

	sink := func(event adapter.Event) error {
		switch event.Type {
		case adapter.EventDelta:
			if firstToken.IsZero() {
				firstToken = time.Now()
			}
			answer.WriteString(event.Text)
			return watched(EventDelta, TextPayload{Text: event.Text})
		case adapter.EventReasoning:
			if firstToken.IsZero() {
				firstToken = time.Now()
			}
			reasoning.WriteString(event.Text)
			return watched(EventReasoning, TextPayload{Text: event.Text})
		case adapter.EventUsage:
			usage = usage.Merge(event.Usage)
			return watched(EventUsage, UsagePayload{
				InputTokens:     usage.InputTokens,
				OutputTokens:    usage.OutputTokens,
				ReasoningTokens: usage.ReasoningTokens,
			})
		}
		return nil
	}

	result, chatErr := s.registry.Chat(ctx, resolved.Provider, chatRequest, sink)
	usage = usage.Merge(result.Usage)

	// The provider call is over. Saving must not be cancelled along with it:
	// the partial answer is what the user read, and the tokens are spent
	// either way.
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), SaveBudget)
	defer cancelSave()

	finish := finished{
		requestID:  requestID,
		request:    req,
		resolved:   resolved,
		prepared:   prepared,
		answer:     answer.String(),
		reasoning:  reasoning.String(),
		usage:      usage,
		startedAt:  startedAt,
		firstToken: firstToken,
		streamed:   result.Streamed,
		fallback:   result.StreamFallbackReason,
	}

	// Non-streaming adapters can return either field independently. Fill
	// before failure handling too, so a delivered refusal is not discarded.
	if result.Text != "" && answer.Len() == 0 {
		finish.answer = result.Text
	}
	if result.Reasoning != "" && reasoning.Len() == 0 {
		finish.reasoning = result.Reasoning
	}
	if chatErr != nil {
		var upstream *adapter.Error
		if !clientGone && ctx.Err() == nil && errors.As(chatErr, &upstream) && upstream.Kind == adapter.ErrorRefusal && finish.answer != "" {
			return s.finishReply(saveCtx, finish, emit, StatusError, "refusal")
		}
		return s.finishFailed(saveCtx, ctx, finish, chatErr, emit, clientGone)
	}
	if len(s.turnHooks) > 0 && (finish.answer != "" || finish.reasoning != "") {
		reply := finish.answer
		if finish.reasoning != "" {
			if reply != "" {
				reply = finish.reasoning + "\n" + reply
			} else {
				reply = finish.reasoning
			}
		}
		if err := s.CheckAfterTurn(saveCtx, TurnHookOutput{
			User:      req.User,
			Model:     resolved.Model,
			Source:    "web",
			Prompt:    req.Content,
			Reply:     reply,
			RequestID: requestID,
		}); err != nil {
			return s.finishFailed(saveCtx, ctx, finish, err, emit, clientGone)
		}
	}
	return s.finishOK(saveCtx, finish, emit)
}

func (s *Service) GenerateImage(ctx context.Context, resolved model.Resolved, req adapter.ImageRequest) (adapter.ImageResult, error) {
	return s.registry.GenerateImage(ctx, resolved.Provider, req)
}

// prepared is what openTurn established: which conversation this is, and
// which message the user just added.
type prepared struct {
	conversationID string
	title          string
	userMessageID  string
	branchRevision int64
	isNew          bool
	projectID      string
}

// openTurn does every write that has to happen before the provider is called,
// in one transaction: create the conversation if this is the first turn,
// rewind the transcript if the client asked to, and append the new message.
func (s *Service) openTurn(ctx context.Context, req TurnRequest) (prepared, error) {
	var out prepared

	err := s.db.Tx(ctx, func(tx *database.Tx) error {
		conversationID := req.ConversationID
		title := ""

		if conversationID == "" {
			created, err := s.conversations.Create(ctx, tx, req.User.ID, conversation.NewConversation{
				Title:     conversation.DeriveTitle(req.Content),
				ModelID:   req.ModelID,
				ProjectID: req.ProjectID,
			})
			if err != nil {
				return err
			}
			conversationID = created.ID
			title = created.Title
			out.projectID = created.ProjectID
			out.isNew = true
		} else {
			existing, err := s.conversations.Get(ctx, tx, req.User.ID, conversationID)
			if err != nil {
				return err
			}
			title = existing.Title
			out.projectID = existing.ProjectID
		}

		if req.TruncateFromMessageID != "" {
			// Pictures the edit re-sends are lifted off the messages about to be
			// deleted first. Otherwise the delete takes them, and the claim below
			// finds nothing and quietly sends the message without them.
			if err := s.conversations.DetachPictures(ctx, tx, req.User.ID, conversationID, req.TruncateFromMessageID, req.AttachmentIDs); err != nil {
				return err
			}
			if err := s.conversations.TruncateFrom(ctx, tx, req.User.ID, conversationID, req.TruncateFromMessageID); err != nil {
				return err
			}
		}

		if req.Content != "" || len(req.AttachmentIDs) > 0 {
			message, err := s.conversations.Append(ctx, tx, conversation.AppendInput{
				ConversationID: conversationID,
				UserID:         req.User.ID,
				Role:           conversation.RoleUser,
				Content:        req.Content,
				AttachmentIDs:  req.AttachmentIDs,
			})
			if err != nil {
				return err
			}
			out.userMessageID = message.ID
		}

		if title == "" && req.Content != "" {
			title = conversation.DeriveTitle(req.Content)
			if err := s.conversations.SetTitle(ctx, tx, req.User.ID, conversationID, title); err != nil {
				return err
			}
		}
		if err := s.conversations.SetModel(ctx, tx, req.User.ID, conversationID, req.ModelID); err != nil {
			return err
		}

		revision, err := s.conversations.BranchRevision(ctx, tx, req.User.ID, conversationID)
		if err != nil {
			return err
		}
		out.branchRevision = revision
		out.conversationID = conversationID
		out.title = title
		return nil
	})
	if err != nil {
		return prepared{}, err
	}
	return out, nil
}

// systemPrompt is the prompt chain, in the order that decides who can
// overrule whom: the model's own or the operator's instance default, and
// then — appended, so it can add but never remove — whatever the project
// this conversation lives in says.
func (s *Service) systemPrompt(ctx context.Context, req TurnRequest, resolved model.Resolved, state prepared) string {
	prompt := resolved.Model.Prompt(s.settings.Get(settings.DefaultSystemPrompt))
	if s.ProjectInstructions == nil || state.projectID == "" {
		return prompt
	}
	brief := strings.TrimSpace(s.ProjectInstructions(ctx, req.User, state.projectID))
	if brief == "" {
		return prompt
	}
	if prompt == "" {
		return brief
	}
	return prompt + "\n\n" + brief
}

// buildRequest turns the stored transcript into what an adapter takes.
func (s *Service) buildRequest(ctx context.Context, req TurnRequest, resolved model.Resolved, state prepared, emit Emit) (adapter.ChatRequest, error) {
	// A cap on how much history is re-sent, and therefore re-billed, on every
	// turn, applied in the query along with leaving failed turns out — see
	// conversation.Store.ForRequest for why neither is done here any more.
	usable, err := s.conversations.ForRequest(ctx, nil, req.User.ID, state.conversationID,
		s.settings.Int(settings.ConversationMaxTurns, 40))
	if err != nil {
		return adapter.ChatRequest{}, err
	}

	// Search before the provider call, so the model gets the results in the
	// same request rather than spending a tool round on them. A failure is
	// reported and then ignored: an answer without search is still worth
	// having, and a search engine being down must not fail the whole turn.
	system := s.systemPrompt(ctx, req, resolved, state)
	if req.WebSearch {
		// Results are reference material for the system prompt. A model whose
		// adapter cannot carry one would pay for a search and never see it.
		if !resolved.Upstream.SupportsSystemPrompt {
			if emit != nil {
				_ = emit(EventSearch, SearchPayload{Failed: true})
			}
		} else if query := searchQuery(req, usable); query != "" {
			if emit != nil {
				_ = emit(EventSearch, SearchPayload{Searching: true})
			}
			results, searchErr := s.webSearch(ctx, query)
			if searchErr != nil {
				slog.WarnContext(ctx, "web search failed", "error", searchErr)
				if emit != nil {
					_ = emit(EventSearch, SearchPayload{Failed: true})
				}
			} else {
				if emit != nil {
					_ = emit(EventSearch, SearchPayload{Results: len(results)})
				}
				if len(results) > 0 {
					notes := webSearchContext(results)
					if system == "" {
						system = notes
					} else {
						system += "\n\n" + notes
					}
				}
			}
		}
	}

	// Collected after the trim, not before. Gathered first, this asked the
	// database for the bytes of every picture in the conversation and then
	// dropped the ones belonging to turns the trim had just removed — several
	// megabytes read and discarded on every turn of a long conversation.
	withImages := make([]string, 0, 4)
	for _, message := range usable {
		if len(message.Attachments) > 0 {
			withImages = append(withImages, message.ID)
		}
	}

	images := map[string][]conversation.ImageData{}
	if resolved.Model.SupportsImages && len(withImages) > 0 {
		images, err = s.conversations.LoadForMessages(ctx, nil, req.User.ID, withImages)
		if err != nil {
			return adapter.ChatRequest{}, err
		}
	}

	// The same picture referenced across several turns is sent once: image
	// identity is its bytes, and a duplicate would be billed twice. The
	// fingerprint only narrows the candidates; a match is confirmed byte for
	// byte, because two different pictures can share a fingerprint.
	seen := map[string][][]byte{}

	out := make([]adapter.Message, 0, len(usable))
	for _, message := range usable {
		role := adapter.RoleUser
		if message.Role == conversation.RoleAssistant {
			role = adapter.RoleAssistant
		}

		parts := []adapter.Part{}
		if message.Content != "" {
			parts = append(parts, adapter.Part{Kind: adapter.PartText, Text: message.Content})
		}
		for _, image := range images[message.ID] {
			key := fingerprint(image.Data)
			if slices.ContainsFunc(seen[key], func(prior []byte) bool { return bytes.Equal(prior, image.Data) }) {
				continue
			}
			seen[key] = append(seen[key], image.Data)
			parts = append(parts, adapter.Part{
				Kind:      adapter.PartImage,
				MediaType: image.Mime,
				Data:      image.Data,
			})
		}
		if len(parts) == 0 {
			continue
		}
		out = append(out, adapter.Message{Role: role, Parts: parts})
	}

	reasoning := req.Reasoning
	// Both, because they can differ under a route: the user was offered the
	// toggle on the model they picked, but the flag is sent to whichever one
	// actually answers, and an endpoint that has no reasoning switch will
	// reject a request that carries one.
	if !resolved.Model.SupportsReasoning || !resolved.Upstream.SupportsReasoning {
		reasoning = adapter.Reasoning{}
	}
	if reasoning.Enabled {
		// Against the model the reader picked, not the one that answers: the
		// tiers on the slider were that model's, and a route's target has a
		// list of its own that nobody was offered.
		reasoning.Effort, reasoning.Budget = resolved.Model.ResolveTier(reasoning.Effort)
	}

	maxTokens := resolved.Upstream.MaxOutputTokens
	if maxTokens == 0 {
		maxTokens = resolved.Model.MaxOutputTokens
	}

	// Upstream, not Model: this is the only place the difference shows, and
	// it is the request leaving the server. Everything the user can observe —
	// the name on the answer, the ledger row, the credit weights — is still
	// taken from the model they picked.
	chatReq := adapter.ChatRequest{
		Model:     resolved.Upstream.Spec(),
		System:    system,
		Messages:  out,
		MaxTokens: maxTokens,
		Reasoning: reasoning,
		Stream:    req.Stream,
		Extra:     resolved.Upstream.Extra(),
	}
	if resolved.Model.EnablePromptCache || resolved.Upstream.EnablePromptCache {
		switch resolved.Provider.Kind {
		case adapter.KindAnthropic:
			// Place ephemeral cache breakpoints on the system prompt and on the
			// last prior message so multi-turn web conversations hit Anthropic's
			// prompt cache without altering proxy/API requests.
			if system != "" && resolved.Upstream.SupportsSystemPrompt {
				chatReq.SystemParts = []adapter.Part{{
					Kind:         adapter.PartText,
					Text:         system,
					CacheControl: &adapter.CacheControl{Type: "ephemeral"},
				}}
			}
			if len(chatReq.Messages) >= 2 {
				prev := &chatReq.Messages[len(chatReq.Messages)-2]
				// Attach the breakpoint to the last non-empty cacheable part;
				// Anthropic rejects cache_control on empty text or thinking blocks.
				for i := len(prev.Parts) - 1; i >= 0; i-- {
					p := &prev.Parts[i]
					cacheable := (p.Kind == adapter.PartText && p.Text != "") ||
						(p.Kind == adapter.PartImage && len(p.Data) > 0) ||
						(p.Kind == adapter.PartToolCall && p.ToolName != "") ||
						(p.Kind == adapter.PartToolResult && p.ToolCallID != "")
					if cacheable {
						p.CacheControl = &adapter.CacheControl{Type: "ephemeral"}
						break
					}
				}
			}
		case adapter.KindOpenAI:
			if state.conversationID != "" {
				chatReq.PromptCacheKey = "conv:" + state.conversationID
			}
		}
	}
	return chatReq, nil
}

type finished struct {
	requestID     string
	request       TurnRequest
	resolved      model.Resolved
	prepared      prepared
	answer        string
	reasoning     string
	usage         adapter.Usage
	startedAt     time.Time
	firstToken    time.Time
	streamed      bool
	fallback      string
	attachmentIDs []string
}

func (s *Service) finishOK(ctx context.Context, f finished, emit Emit) error {
	return s.finishReply(ctx, f, emit, StatusOK, "")
}

func (s *Service) finishReply(ctx context.Context, f finished, emit Emit, status Status, code string) error {
	stats := buildStats(f)

	message, err := s.conversations.Append(ctx, nil, conversation.AppendInput{
		ConversationID: f.prepared.conversationID,
		ExpectedBranch: &f.prepared.branchRevision,
		UserID:         f.request.User.ID,
		Role:           conversation.RoleAssistant,
		Content:        f.answer,
		Reasoning:      f.reasoning,
		ErrorCode:      code,
		ModelID:        f.resolved.Model.ID,
		ModelName:      f.resolved.Model.DisplayName,
		ProviderID:     f.resolved.Provider.ID,
		Stats:          stats,
		AttachmentIDs:  f.attachmentIDs,
	})
	if err != nil {
		// Recorded even though the answer has nowhere to go. The usual
		// cause is the conversation being deleted while it streamed, and the
		// provider answered and billed all the same; returning first left no
		// ledger row and no settle, and the reservation's refund then made a
		// whole generation free to anybody who deleted the chat in time.
		s.record(ctx, f, "", status, code)
		return err
	}

	s.record(ctx, f, message.ID, status, code)

	return emit(EventDone, DonePayload{
		MessageID:      message.ID,
		Refused:        code == "refusal",
		Stats:          stats,
		Streamed:       f.streamed,
		StreamFallback: f.fallback,
	})
}

// finishFailed covers the ways a turn ends after its user message is saved:
// the user stopped, the client disappeared, or the turn failed. A failure may
// come from the provider, a write to the browser, or the history read before
// the provider call.
//
// requestCtx is the original (possibly cancelled) context — the only way to
// tell "the user pressed Stop" from "the provider broke".
//
// clientGone is set when a write to the browser failed. A stalled reader hits
// the write deadline without cancelling the request, and its error comes back
// through the adapter looking like a provider failure, so it is named here.
func (s *Service) finishFailed(ctx, requestCtx context.Context, f finished, chatErr error, emit Emit, clientGone bool) error {
	stopped := clientGone || requestCtx.Err() != nil || Cancelled(chatErr)

	if stopped {
		// Whatever happened before the stop is kept: it is what the user read
		// while deciding to stop, and it was paid for.
		if strings.TrimSpace(f.answer) == "" && strings.TrimSpace(f.reasoning) == "" {
			s.record(ctx, f, "", StatusAborted, "cancelled")
			return nil
		}
		stats := buildStats(f)
		message, err := s.conversations.Append(ctx, nil, conversation.AppendInput{
			ConversationID: f.prepared.conversationID,
			ExpectedBranch: &f.prepared.branchRevision,
			UserID:         f.request.User.ID,
			Role:           conversation.RoleAssistant,
			Content:        f.answer,
			Reasoning:      f.reasoning,
			ModelID:        f.resolved.Model.ID,
			// Named here as it is on every other path. Without it a stopped
			// answer is the one row in a transcript that cannot say what
			// wrote it.
			ModelName:  f.resolved.Model.DisplayName,
			ProviderID: f.resolved.Provider.ID,
			Stats:      stats,
		})
		if err != nil {
			// Recorded regardless, for the reason finishOK gives.
			s.record(ctx, f, "", StatusAborted, "cancelled")
			return err
		}
		s.record(ctx, f, message.ID, StatusAborted, "cancelled")

		// The client is gone; emitting would fail, and that is not an error.
		_ = emit(EventDone, DonePayload{
			MessageID: message.ID,
			Stats:     stats,
			Stopped:   true,
			Streamed:  f.streamed,
		})
		return nil
	}

	code, friendly := Describe(chatErr)

	message, err := s.conversations.Append(ctx, nil, conversation.AppendInput{
		ConversationID: f.prepared.conversationID,
		ExpectedBranch: &f.prepared.branchRevision,
		UserID:         f.request.User.ID,
		Role:           conversation.RoleAssistant,
		// The interface still renders the error. Keep partial output for
		// transcript/export review; error rows stay out of future model context.
		Content:   f.answer,
		Reasoning: f.reasoning,
		Error:     friendly,
		// The code lets the reader's screen translate the failure. The sentence
		// stays as the fallback for rows written before codes were stored.
		ErrorCode:  code,
		ModelID:    f.resolved.Model.ID,
		ModelName:  f.resolved.Model.DisplayName,
		ProviderID: f.resolved.Provider.ID,
	})
	if err != nil {
		// Recorded regardless, for the reason finishOK gives.
		s.record(ctx, f, "", StatusError, code)
		return err
	}
	s.record(ctx, f, message.ID, StatusError, code)

	return emit(EventError, ErrorPayload{Code: code, Message: friendly, MessageID: message.ID})
}

func (s *Service) record(ctx context.Context, f finished, messageID string, status Status, code string) {
	if s.OnTurn == nil {
		return
	}
	cost := f.resolved.Model.CalculateCost(f.usage, 1)
	credits := cost.Credits
	costMicros := cost.CostMicros
	// Do not charge request_weight when the upstream failed with zero tokens.
	if status == StatusError && f.usage.Total() == 0 {
		credits = 0
		costMicros = 0
	}
	s.OnTurn(ctx, TurnRecord{
		User:           f.request.User,
		Model:          f.resolved.Model,
		ProviderID:     f.resolved.Provider.ID,
		ProviderName:   f.resolved.Provider.Name,
		RequestID:      f.requestID,
		ConversationID: f.prepared.conversationID,
		MessageID:      messageID,
		Usage:          f.usage,
		Credits:        credits,
		CostMicros:     costMicros,
		Status:         status,
		ErrorCode:      code,
		StartedAt:      f.startedAt,
		FinishedAt:     time.Now(),
	})
}

func buildStats(f finished) *conversation.Stats {
	elapsed := time.Since(f.startedAt)
	stats := &conversation.Stats{
		MS:        elapsed.Milliseconds(),
		Streamed:  f.streamed,
		Estimated: f.usage.Estimated,
	}
	if !f.firstToken.IsZero() {
		first := f.firstToken.Sub(f.startedAt).Milliseconds()
		stats.FirstTokenMS = &first
	}
	if f.usage.InputTokens > 0 {
		value := f.usage.InputTokens
		stats.InputTokens = &value
	}
	if f.usage.OutputTokens > 0 {
		value := f.usage.OutputTokens
		stats.OutputTokens = &value
	}
	if f.usage.ReasoningTokens > 0 {
		value := f.usage.ReasoningTokens
		stats.ReasoningTokens = &value
	}

	// Tokens per second is measured over the generating window — after the
	// first token — because time spent waiting for a provider to start is not
	// time spent generating.
	if f.usage.OutputTokens > 0 {
		window := elapsed
		if !f.firstToken.IsZero() {
			if generating := time.Since(f.firstToken); generating >= 250*time.Millisecond {
				window = generating
			}
		}
		if window > 0 {
			rate := float64(f.usage.OutputTokens) / window.Seconds()
			rounded := float64(int(rate*10+0.5)) / 10
			stats.TPS = &rounded
		}
	}
	return stats
}

// Cancelled reports whether a failure is the turn being stopped rather than
// the provider failing. Exported because the API surface writes the same
// ledger entries, and a stopped turn must read the same on both.
func Cancelled(err error) bool {
	if errors.Is(err, context.Canceled) {
		return true
	}
	var upstream *adapter.Error
	if errors.As(err, &upstream) {
		return upstream.Kind == adapter.ErrorCancelled
	}
	return false
}

// Describe turns an adapter failure into the code and sentence the client
// gets. The classification was already made in the adapter; nothing here
// parses a provider's error text.
//
// Exported because the API surface answers for the same provider failures and
// must say the same things about them. No upstream diagnostic text may cross
// this boundary, regardless of the error's status or kind.
func Describe(err error) (code, message string) {
	var upstream *adapter.Error
	if !errors.As(err, &upstream) {
		return "internal", "Something went wrong on our side."
	}
	message = upstream.PublicMessage()
	switch upstream.Kind {
	case adapter.ErrorAuth:
		return "provider_auth", message
	case adapter.ErrorRateLimit:
		return "provider_rate_limited", message
	case adapter.ErrorImagesUnsupported:
		return "images_unsupported", message
	case adapter.ErrorAudioUnsupported:
		return "audio_unsupported", message
	case adapter.ErrorRefusal:
		return "refusal", message
	case adapter.ErrorNetwork:
		return "provider_unreachable", message
	case adapter.ErrorUpstream:
		return "provider_error", message
	default:
		return "provider_rejected", message
	}
}

// fingerprint identifies an image by its bytes cheaply: length plus a sample
// from each end. A full hash of several megabytes on every turn would cost
// more than the duplicate it prevents.
func fingerprint(data []byte) string {
	const sample = 64
	if len(data) <= sample*2 {
		return fmt.Sprintf("%d:%x", len(data), data)
	}
	return fmt.Sprintf("%d:%x:%x", len(data), data[:sample], data[len(data)-sample:])
}
