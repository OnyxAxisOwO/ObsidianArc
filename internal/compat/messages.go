package compat

// The Anthropic Messages API at /v1/messages.
//
// It exists because Claude Code speaks this protocol and only this protocol —
// there is no setting that makes it talk chat/completions — so an instance
// that serves only the OpenAI shape cannot be an agent's backend however
// complete that shape is. The same is true of anything else built on
// Anthropic's SDK.
//
// Everything the other surface promises holds here too: a key and only a key,
// no conversation written, the usage ledger through the same hooks, and
// nothing a provider said forwarded verbatim. What differs is only the
// spelling — blocks instead of messages, named SSE events instead of one
// chunk shape, and an error envelope of its own.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
)

type messagesRequest struct {
	Model     string            `json:"model"`
	Messages  []anthropicInMsg  `json:"messages"`
	System    json.RawMessage   `json:"system"`
	MaxTokens int               `json:"max_tokens"`
	Stream    *bool             `json:"stream"`
	Tools     []anthropicInTool `json:"tools"`
	// A string in no version of this protocol, but an object in every one.
	ToolChoice    json.RawMessage       `json:"tool_choice"`
	Temperature   *float64              `json:"temperature"`
	StopSequences []string              `json:"stop_sequences"`
	CacheControl  *adapter.CacheControl `json:"cache_control"`
	OutputConfig  *struct {
		Format json.RawMessage `json:"format"`
	} `json:"output_config"`
	Thinking *struct {
		Type         string `json:"type"`
		BudgetTokens int    `json:"budget_tokens"`
	} `json:"thinking"`
}

type anthropicInMsg struct {
	Role string `json:"role"`
	// A string, or an array of blocks. Both are current.
	Content json.RawMessage `json:"content"`
}

type anthropicInTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
	// Set on the tools Anthropic hosts itself — a text editor, a bash
	// sandbox. Named so they can be refused rather than silently offered.
	Type         string                `json:"type"`
	CacheControl *adapter.CacheControl `json:"cache_control"`
	Strict       *bool                 `json:"strict"`
}

// One block of a message, in every shape this endpoint reads. Kept as one
// struct rather than a union because the fields do not collide and a union
// here would be three decodes of the same bytes.
type anthropicInBlock struct {
	Type   string `json:"type"`
	Text   string `json:"text"`
	Source *struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
	} `json:"source"`

	// tool_use
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`

	// tool_result
	ToolUseID    string                `json:"tool_use_id"`
	Content      json.RawMessage       `json:"content"`
	IsError      bool                  `json:"is_error"`
	CacheControl *adapter.CacheControl `json:"cache_control"`

	// thinking / redacted_thinking
	Thinking  string `json:"thinking"`
	Signature string `json:"signature"`
	Data      string `json:"data"`
}

func (h *Handlers) messages(w http.ResponseWriter, r *http.Request, who caller) error {
	var body messagesRequest
	if err := h.decode(w, r, who, &body); err != nil {
		return err
	}

	resolved, err := h.authorize(r, who, body.Model)
	if err != nil {
		return err
	}

	request, err := h.buildMessagesRequest(body, resolved)
	if err != nil {
		return err
	}

	if err := validateProtocolControls(resolved.Provider, request); err != nil {
		return err
	}

	if err := h.checkBeforeTurn(r.Context(), who, resolved, extractPromptText(request)); err != nil {
		return err
	}

	release, err := h.reserveForRequest(r.Context(), who, resolved, request)
	if err != nil {
		return err
	}
	defer release()

	label := strings.TrimSpace(body.Model)
	if request.Stream {
		return h.messagesStreamed(w, r, who, request, resolved, label)
	}
	return h.messagesBuffered(w, r, who, request, resolved, label)
}

// --- request translation ------------------------------------------------------

func (h *Handlers) buildMessagesRequest(body messagesRequest, resolved model.Resolved) (adapter.ChatRequest, error) {
	if len(body.Messages) == 0 {
		return adapter.ChatRequest{}, anthropicBadRequest("At least one message is required.")
	}
	messages := make([]adapter.Message, 0, len(body.Messages))
	pictureLimit := h.pictureCeiling()
	for _, incoming := range body.Messages {
		blocks, err := readAnthropicContent(incoming.Content, false, pictureLimit)
		if err != nil {
			return adapter.ChatRequest{}, err
		}
		if len(blocks) == 0 {
			continue
		}

		// A turn carrying results is a tool turn, whatever role it arrived
		// under: this protocol puts them in a user message, and the layer
		// below keeps the two apart because the other protocol does not.
		results, rest := splitToolResults(blocks)
		if len(results) > 0 {
			messages = append(messages, adapter.Message{Role: adapter.RoleTool, Parts: results})
		}
		if len(rest) == 0 {
			continue
		}
		role := adapter.RoleUser
		if strings.EqualFold(strings.TrimSpace(incoming.Role), "assistant") {
			role = adapter.RoleAssistant
		}
		messages = append(messages, adapter.Message{Role: role, Parts: rest})
	}

	if len(messages) == 0 {
		return adapter.ChatRequest{}, anthropicBadRequest("At least one message with content is required.")
	}

	prompt, err := readAnthropicSystem(body.System)
	if err != nil {
		return adapter.ChatRequest{}, err
	}
	if prompt == "" {
		prompt = resolved.Model.Prompt(h.settings.Get(settings.DefaultSystemPrompt))
	}

	tools, err := readAnthropicTools(body.Tools)
	if err != nil {
		return adapter.ChatRequest{}, err
	}
	choice, err := readAnthropicToolChoice(body.ToolChoice)
	if err != nil {
		return adapter.ChatRequest{}, err
	}

	reasoning := adapter.Reasoning{}
	if body.Thinking != nil && body.Thinking.Type == "enabled" &&
		resolved.Model.SupportsReasoning && resolved.Upstream.SupportsReasoning {
		// The budget is the caller's to name but not to spend past the
		// operator's ceiling: the upstream request raises max_tokens to fit
		// the budget, and nothing else caps that raise on this path.
		budget, fits := adapter.ClampThinkingBudget(body.Thinking.BudgetTokens, anthropicOutputLimit(resolved))
		if fits {
			reasoning = adapter.Reasoning{Enabled: true, Budget: budget}
		}
	}

	// Absent means false here, as it does everywhere: this protocol's clients
	// send the field when they want a stream.
	stream := false
	if body.Stream != nil {
		stream = *body.Stream
	}

	var systemParts []adapter.Part
	var blocks []anthropicInBlock
	if json.Unmarshal(body.System, &blocks) == nil {
		for _, block := range blocks {
			if block.Type == "text" || block.Type == "" {
				systemParts = append(systemParts, adapter.Part{Kind: adapter.PartText, Text: block.Text, CacheControl: block.CacheControl})
			}
		}
	}
	if !partsHaveCache(systemParts) {
		systemParts = nil
	}
	var format adapter.OutputFormat
	if body.OutputConfig != nil {
		var err error
		format, err = readOutputFormat(body.OutputConfig.Format)
		if err != nil {
			return adapter.ChatRequest{}, err
		}
	}
	for _, message := range messages {
		for _, part := range message.Parts {
			if part.Kind == adapter.PartImage && !resolved.Upstream.SupportsImages {
				return adapter.ChatRequest{}, anthropicBadRequest("This model does not accept images, including images returned by tools. Choose a model with image input support.")
			}
		}
	}
	return adapter.ChatRequest{
		SystemParts: systemParts, CacheControl: body.CacheControl, OutputFormat: format, Stop: body.StopSequences,
		Model:       resolved.Upstream.Spec(),
		System:      prompt,
		Messages:    messages,
		Temperature: body.Temperature,
		MaxTokens:   anthropicCeiling(resolved, body.MaxTokens),
		Reasoning:   reasoning,
		Stream:      stream,
		Tools:       tools,
		ToolChoice:  choice,
		Extra:       resolved.Upstream.Extra(),
	}, nil
}

// splitToolResults pulls a turn's results out of its blocks. They travel as
// their own message because the two protocols disagree about whose turn a
// result belongs to, and the layer below is the one that knows.
func splitToolResults(blocks []adapter.Part) (results, rest []adapter.Part) {
	for _, block := range blocks {
		if block.Kind == adapter.PartToolResult {
			results = append(results, block)
			continue
		}
		rest = append(rest, block)
	}
	return results, rest
}

// anthropicCeiling is how many tokens the answer may run to. Unlike the
// upstream API this does not insist on max_tokens: a caller that leaves it
// out gets the model's own ceiling rather than a refusal.
func anthropicCeiling(resolved model.Resolved, asked int) int {
	limit := anthropicOutputLimit(resolved)
	if asked <= 0 {
		return limit
	}
	if limit > 0 && asked > limit {
		return limit
	}
	return asked
}

// anthropicOutputLimit is the most output the operator allows this model, or
// zero when none is set. The upstream's own figure wins, since that is the one
// the provider enforces.
func anthropicOutputLimit(resolved model.Resolved) int {
	limit := resolved.Upstream.MaxOutputTokens
	if limit == 0 {
		limit = resolved.Model.MaxOutputTokens
	}
	return limit
}

func readAnthropicSystem(raw json.RawMessage) (string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", nil
	}

	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text, nil
	}

	var blocks []anthropicInBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return "", anthropicBadRequest("system must be a string or an array of text blocks.")
	}
	var out strings.Builder
	for _, block := range blocks {
		if block.Type != "text" && block.Type != "" {
			continue
		}
		if out.Len() > 0 {
			out.WriteString("\n\n")
		}
		out.WriteString(block.Text)
	}
	return out.String(), nil
}

// readAnthropicContent reads a message's content, or a tool_result's when
// inToolResult is set. Results accept text and images, but not other calls or
// results. Images are lifted next to the result for the shared message model:
// OpenAI tool messages hold text, while both providers accept user images.
// Each level copies its children while the parent is still live, so a result
// inside a result would hold its payload once per level, and a request a few
// thousand levels deep would hold it thousands of times. Refusing the nesting
// keeps every byte decoded a fixed number of times, however deep the body goes.
func readAnthropicContent(raw json.RawMessage, inToolResult bool, pictureLimit int64) ([]adapter.Part, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}

	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		if strings.TrimSpace(text) == "" {
			return nil, nil
		}
		return []adapter.Part{{Kind: adapter.PartText, Text: text}}, nil
	}

	var blocks []anthropicInBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, anthropicBadRequest("Message content must be a string or an array of blocks.")
	}

	out := make([]adapter.Part, 0, len(blocks))
	for _, block := range blocks {
		if inToolResult && block.CacheControl != nil {
			return nil, anthropicBadRequest("Put cache_control on the tool_result block; nested result cache breakpoints are not supported.")
		}
		if inToolResult && (block.Type == "tool_result" || block.Type == "tool_use") {
			return nil, anthropicBadRequest("A tool_result may contain only text and image blocks, not nested tool calls or results.")
		}
		switch block.Type {
		case "text", "":
			if strings.TrimSpace(block.Text) != "" {
				out = append(out, adapter.Part{Kind: adapter.PartText, Text: block.Text, CacheControl: block.CacheControl})
			}
		case "image":
			part, err := readAnthropicImage(block, pictureLimit)
			if err != nil {
				return nil, err
			}
			part.CacheControl = block.CacheControl
			out = append(out, part)
		case "tool_use":
			if block.Name == "" {
				continue
			}
			out = append(out, adapter.Part{
				Kind:         adapter.PartToolCall,
				ToolCallID:   block.ID,
				ToolName:     block.Name,
				ToolArgs:     strings.TrimSpace(string(block.Input)),
				CacheControl: block.CacheControl,
			})
		case "tool_result":
			if block.ToolUseID == "" {
				return nil, anthropicBadRequest("A tool_result block must name the call it answers in tool_use_id.")
			}
			nested, err := readAnthropicContent(block.Content, true, pictureLimit)
			if err != nil {
				return nil, err
			}
			out = append(out, adapter.Part{
				Kind:        adapter.PartToolResult,
				ToolCallID:  block.ToolUseID,
				Text:        joinText(nested),
				ToolIsError: block.IsError, CacheControl: block.CacheControl,
			})
			for _, part := range nested {
				if part.Kind == adapter.PartImage {
					out = append(out, adapter.Part{Kind: adapter.PartText, Text: "Image returned by tool " + block.ToolUseID + ":"}, part)
				}
			}
		case "thinking":
			// Forward signed thinking blocks so Anthropic upstreams can preserve
			// extended thinking across multi-turn tool continuations; OpenAI
			// adapters ignore PartThinking cleanly.
			if !inToolResult && block.Signature != "" {
				out = append(out, adapter.Part{
					Kind:         adapter.PartThinking,
					Text:         block.Thinking,
					Signature:    block.Signature,
					CacheControl: block.CacheControl,
				})
			}
		case "redacted_thinking":
			if !inToolResult && block.Data != "" {
				out = append(out, adapter.Part{
					Kind:         adapter.PartRedactedThinking,
					RedactedData: block.Data,
					CacheControl: block.CacheControl,
				})
			}
		default:
			return nil, anthropicBadRequest("Unsupported content block: " + block.Type + ".")
		}
	}
	return out, nil
}

func readAnthropicImage(block anthropicInBlock, pictureLimit int64) (adapter.Part, error) {
	// Only inline bytes. A url source would have this server fetch an address
	// of the caller's choosing, which is the request forgery primitive the
	// other surface refuses for the same reason.
	if block.Source == nil || block.Source.Type != "base64" {
		return adapter.Part{}, anthropicBadRequest(
			"Images must be inline base64 sources; this server does not fetch remote images.")
	}
	if !strings.HasPrefix(block.Source.MediaType, "image/") {
		return adapter.Part{}, anthropicBadRequest("Only images may be sent as image blocks.")
	}
	data, err := base64.StdEncoding.DecodeString(block.Source.Data)
	if err != nil {
		return adapter.Part{}, anthropicBadRequest("Image data is not valid base64.")
	}
	checked, sniffed, err := inlinePicture(data, pictureLimit)
	if err != nil {
		return adapter.Part{}, anthropicBadRequest(pictureRefusal(err, pictureLimit))
	}
	return adapter.Part{Kind: adapter.PartImage, MediaType: sniffed, Data: checked}, nil
}

func readAnthropicTools(declared []anthropicInTool) ([]adapter.Tool, error) {
	if len(declared) == 0 {
		return nil, nil
	}
	if len(declared) > maxTools {
		return nil, anthropicBadRequest(tooManyToolsMessage(len(declared)))
	}

	out := make([]adapter.Tool, 0, len(declared))
	for _, tool := range declared {
		// A `type` other than custom names one of the tools the vendor runs
		// on its own side — a text editor, a bash sandbox, a web search.
		// Dropped rather than refused: this server cannot run one, a model
		// never told about it cannot call it, and refusing would stop a
		// client that offers one by default from starting at all.
		if tool.Type != "" && !strings.HasPrefix(tool.Type, "custom") {
			continue
		}
		name := strings.TrimSpace(tool.Name)
		if name == "" {
			return nil, anthropicBadRequest("Every tool needs a name.")
		}
		out = append(out, adapter.Tool{
			Name: name, Description: tool.Description, Parameters: tool.InputSchema,
			CacheControl: tool.CacheControl, Strict: tool.Strict,
		})
	}
	return out, nil
}

func readAnthropicToolChoice(raw json.RawMessage) (adapter.ToolChoice, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return adapter.ToolChoice{}, nil
	}

	var choice struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &choice); err != nil {
		return adapter.ToolChoice{}, anthropicBadRequest("tool_choice must be an object naming a type.")
	}

	switch choice.Type {
	case "auto", "":
		return adapter.ToolChoice{}, nil
	case "none":
		return adapter.ToolChoice{Mode: adapter.ToolChoiceNone}, nil
	case "any":
		return adapter.ToolChoice{Mode: adapter.ToolChoiceRequired}, nil
	case "tool":
		if choice.Name == "" {
			return adapter.ToolChoice{}, anthropicBadRequest("tool_choice of type tool must name the tool.")
		}
		return adapter.ToolChoice{Mode: adapter.ToolChoiceNamed, Name: choice.Name}, nil
	}
	return adapter.ToolChoice{}, anthropicBadRequest("Unknown tool_choice type: " + choice.Type + ".")
}

// --- the buffered shape -------------------------------------------------------

func (h *Handlers) messagesBuffered(
	w http.ResponseWriter, r *http.Request, who caller,
	request adapter.ChatRequest, resolved model.Resolved, label string,
) error {
	startedAt := time.Now()
	requestID := id.New()

	var answer strings.Builder
	usage := adapter.Usage{}
	var calls []adapter.ToolCall

	sink := func(event adapter.Event) error {
		switch event.Type {
		case adapter.EventDelta:
			answer.WriteString(event.Text)
		case adapter.EventToolCall:
			calls = append(calls, event.ToolCall)
		case adapter.EventUsage:
			usage = usage.Merge(event.Usage)
		}
		return nil
	}

	// Streamed from the provider for the reason completions' buffered path
	// gives: a long answer without a stream outlasts the header timeout.
	request.Stream = true
	result, chatErr := h.registry.Chat(r.Context(), resolved.Provider, request, sink)
	chatErr = messagesResultError(result, chatErr)
	usage = usage.Merge(result.Usage)
	if result.Text != "" && answer.Len() == 0 {
		answer.WriteString(result.Text)
	}
	if len(calls) == 0 {
		calls = result.ToolCalls
	}

	if chatErr != nil && !deliveredRefusal(result, chatErr) {
		h.record(r.Context(), who, resolved, requestID, usage, startedAt, chatErr)
		return translateUpstream(chatErr)
	}
	h.record(r.Context(), who, resolved, requestID, usage, startedAt, chatErr)
	if err := h.checkAfterTurn(r.Context(), who, resolved, requestID, extractPromptText(request), combineReplyText(result.Reasoning, answer.String())); err != nil {
		return err
	}
	if deliveredRefusal(result, chatErr) {
		result.FinishReason = "refusal"
	}

	return writeJSON(w, http.StatusOK, anthropicMessage{
		ID:           messageID(requestID),
		Type:         "message",
		Role:         "assistant",
		Model:        label,
		Content:      anthropicContent(result.ThinkingBlocks, answer.String(), calls, requestID),
		StopReason:   anthropicStopReason(result.FinishReason, len(calls)),
		Usage:        anthropicUsage(usage),
		StopSequence: result.StopSequence,
	})
}

// --- the streamed shape -------------------------------------------------------

// messagesStreamed answers in this protocol's event stream.
//
// Its shape is more prescribed than the other surface's: every piece of the
// answer is a numbered content block that must be opened, filled and closed,
// and the client tracks those indices. Text is one block; each tool call is
// another, opened and closed around the arguments it carries.
func (h *Handlers) messagesStreamed(
	w http.ResponseWriter, r *http.Request, who caller,
	request adapter.ChatRequest, resolved model.Resolved, label string,
) error {
	startedAt := time.Now()
	requestID := id.New()

	// Defer opening the SSE response until the first upstream event arrives so
	// pre-stream provider failures (429/500/502/503) return real HTTP status
	// codes instead of a 200 OK stream.
	streamCtx, cancelStream := context.WithCancel(r.Context())
	defer cancelStream()
	var (
		sse           *httpx.SSE
		stopHeartbeat = func() error { return nil }
		usage         adapter.Usage
		calls         []adapter.ToolCall
		index         = 0
		thinkingOpen  = false
		textOpen      = false
		started       = false
		forwardThink  = resolved.Provider.Kind == adapter.KindAnthropic
	)
	defer func() { _ = stopHeartbeat() }()

	openStream := func() error {
		if sse != nil {
			return nil
		}
		opened, err := httpx.NewSSE(w)
		if err != nil {
			return err
		}
		sse = opened
		hbCtx, stopHB := sse.KeepAlive(streamCtx)
		hbDone := make(chan struct{})
		go func() {
			select {
			case <-hbCtx.Done():
				cancelStream()
			case <-hbDone:
			}
		}()
		stopped := false
		stopHeartbeat = func() error {
			if stopped {
				return nil
			}
			stopped = true
			close(hbDone)
			return stopHB()
		}
		return nil
	}

	startMessage := func() error {
		if err := openStream(); err != nil {
			return err
		}
		if started {
			return nil
		}
		started = true
		initial := usage
		if !initial.HasInputCount() {
			initial.InputTokens = adapter.EstimatePrompt(request)
		}
		return sse.Event("message_start", map[string]any{"type": "message_start", "message": anthropicMessage{
			ID: messageID(requestID), Type: "message", Role: "assistant", Model: label, Content: []anthropicOutBlock{}, Usage: anthropicUsage(initial),
		}})
	}

	closeThinking := func() {
		if !thinkingOpen {
			return
		}
		_ = sse.Event("content_block_stop", map[string]any{
			"type": "content_block_stop", "index": index,
		})
		thinkingOpen = false
		index++
	}

	closeText := func() {
		if !textOpen {
			return
		}
		_ = sse.Event("content_block_stop", map[string]any{
			"type": "content_block_stop", "index": index,
		})
		textOpen = false
		index++
	}

	sink := func(event adapter.Event) error {
		switch event.Type {
		case adapter.EventUsage:
			usage = usage.Merge(event.Usage)
			return nil

		case adapter.EventReasoning:
			if !forwardThink {
				// Unsigned reasoning from non-Anthropic upstreams cannot carry a
				// cryptographic signature and would be rejected if replayed.
				return nil
			}
			if err := startMessage(); err != nil {
				return err
			}
			closeText()
			if !thinkingOpen {
				if err := sse.Event("content_block_start", map[string]any{
					"type": "content_block_start", "index": index,
					"content_block": map[string]any{"type": "thinking", "thinking": ""},
				}); err != nil {
					return err
				}
				thinkingOpen = true
			}
			return sse.Event("content_block_delta", map[string]any{
				"type": "content_block_delta", "index": index,
				"delta": map[string]any{"type": "thinking_delta", "thinking": event.Text},
			})

		case adapter.EventThinkingSignature:
			if !forwardThink {
				return nil
			}
			if err := startMessage(); err != nil {
				return err
			}
			if !thinkingOpen {
				closeText()
				if err := sse.Event("content_block_start", map[string]any{
					"type": "content_block_start", "index": index,
					"content_block": map[string]any{"type": "thinking", "thinking": ""},
				}); err != nil {
					return err
				}
				thinkingOpen = true
			}
			return sse.Event("content_block_delta", map[string]any{
				"type": "content_block_delta", "index": index,
				"delta": map[string]any{"type": "signature_delta", "signature": event.Signature},
			})

		case adapter.EventRedactedThinking:
			if !forwardThink || event.RedactedData == "" {
				return nil
			}
			if err := startMessage(); err != nil {
				return err
			}
			closeThinking()
			closeText()
			if err := sse.Event("content_block_start", map[string]any{
				"type": "content_block_start", "index": index,
				"content_block": map[string]any{"type": "redacted_thinking", "data": event.RedactedData},
			}); err != nil {
				return err
			}
			if err := sse.Event("content_block_stop", map[string]any{
				"type": "content_block_stop", "index": index,
			}); err != nil {
				return err
			}
			index++
			return nil

		case adapter.EventDelta:
			if err := startMessage(); err != nil {
				return err
			}
			closeThinking()
			if !textOpen {
				if err := sse.Event("content_block_start", map[string]any{
					"type": "content_block_start", "index": index,
					"content_block": map[string]any{"type": "text", "text": ""},
				}); err != nil {
					return err
				}
				textOpen = true
			}
			return sse.Event("content_block_delta", map[string]any{
				"type": "content_block_delta", "index": index,
				"delta": map[string]any{"type": "text_delta", "text": event.Text},
			})

		case adapter.EventToolCall:
			if err := startMessage(); err != nil {
				return err
			}
			// A call cannot share a block with the text or thinking before it.
			closeThinking()
			closeText()
			calls = append(calls, event.ToolCall)
			return streamToolUse(sse, event.ToolCall, requestID, len(calls)-1, &index)
		}
		return nil
	}

	clientGone := false
	result, chatErr := h.registry.Chat(streamCtx, resolved.Provider, request, watchWrites(sink, &clientGone))
	if heartbeatErr := stopHeartbeat(); heartbeatErr != nil {
		chatErr = heartbeatErr
		clientGone = true
	}
	chatErr = messagesResultError(result, chatErr)
	usage = usage.Merge(result.Usage)

	defer func() {
		failure := chatErr
		if sse != nil {
			if writeErr := sse.Err(); writeErr != nil {
				clientGone = true
				if failure == nil {
					failure = writeErr
				}
			}
		}
		h.settleStream(r, who, resolved, requestID, usage, startedAt, failure, clientGone)
	}()
	gone := abandoned(clientGone, r, chatErr)

	// If the upstream failed before any event opened the SSE stream, answer
	// with a proper HTTP error status and JSON envelope so SDKs can retry.
	if chatErr != nil && !deliveredRefusal(result, chatErr) && sse == nil {
		if gone {
			return nil
		}
		return translateUpstream(chatErr)
	}

	if !clientGone {
		if err := startMessage(); err != nil {
			return internalError(err)
		}
	}

	// A provider that could not stream answered all at once, and the answer
	// still has to reach the client as blocks.
	if forwardThink && len(result.ThinkingBlocks) > 0 && !thinkingOpen && !textOpen && len(calls) == 0 {
		for _, tb := range result.ThinkingBlocks {
			if tb.Redacted {
				if tb.RedactedData == "" {
					continue
				}
				_ = sse.Event("content_block_start", map[string]any{
					"type": "content_block_start", "index": index,
					"content_block": map[string]any{"type": "redacted_thinking", "data": tb.RedactedData},
				})
				_ = sse.Event("content_block_stop", map[string]any{
					"type": "content_block_stop", "index": index,
				})
				index++
				continue
			}
			_ = sse.Event("content_block_start", map[string]any{
				"type": "content_block_start", "index": index,
				"content_block": map[string]any{"type": "thinking", "thinking": ""},
			})
			if tb.Thinking != "" {
				_ = sse.Event("content_block_delta", map[string]any{
					"type": "content_block_delta", "index": index,
					"delta": map[string]any{"type": "thinking_delta", "thinking": tb.Thinking},
				})
			}
			if tb.Signature != "" {
				_ = sse.Event("content_block_delta", map[string]any{
					"type": "content_block_delta", "index": index,
					"delta": map[string]any{"type": "signature_delta", "signature": tb.Signature},
				})
			}
			_ = sse.Event("content_block_stop", map[string]any{
				"type": "content_block_stop", "index": index,
			})
			index++
		}
	}
	if result.Text != "" && !textOpen && len(calls) == 0 {
		closeThinking()
		_ = sse.Event("content_block_start", map[string]any{
			"type": "content_block_start", "index": index,
			"content_block": map[string]any{"type": "text", "text": ""},
		})
		textOpen = true
		_ = sse.Event("content_block_delta", map[string]any{
			"type": "content_block_delta", "index": index,
			"delta": map[string]any{"type": "text_delta", "text": result.Text},
		})
	}
	if len(calls) == 0 && len(result.ToolCalls) > 0 {
		closeThinking()
		closeText()
		for position, call := range result.ToolCalls {
			calls = append(calls, call)
			_ = streamToolUse(sse, call, requestID, position, &index)
		}
	}
	closeThinking()
	closeText()

	if chatErr != nil && !deliveredRefusal(result, chatErr) {
		if gone {
			return nil
		}
		rendered := translateUpstream(chatErr)
		_ = sse.Event("error", map[string]any{
			"type":  "error",
			"error": map[string]any{"type": anthropicErrorType(rendered.status), "message": rendered.message},
		})
		logFailure(r, rendered)
		return nil
	}

	if modErr := h.checkAfterTurn(context.WithoutCancel(r.Context()), who, resolved, requestID, extractPromptText(request), combineReplyText(result.Reasoning, result.Text)); modErr != nil {
		var rendered apiError
		if !asAPIError(modErr, &rendered) {
			rendered = internalError(modErr)
		}
		_ = sse.Event("error", map[string]any{
			"type":  "error",
			"error": map[string]any{"type": anthropicErrorType(rendered.status), "message": rendered.message},
		})
		return nil
	}

	if deliveredRefusal(result, chatErr) {
		result.FinishReason = "refusal"
	}

	_ = sse.Event("message_delta", map[string]any{
		"type": "message_delta",
		"delta": map[string]any{
			"stop_reason":   anthropicStopReason(result.FinishReason, len(calls)),
			"stop_sequence": result.StopSequence,
		},
		"usage": anthropicUsage(usage),
	})
	_ = sse.Event("message_stop", map[string]any{"type": "message_stop"})
	return nil
}

// streamToolUse writes one call as its own content block: opened with the id
// and name, filled with the arguments in one delta, closed. `at` is advanced
// past the block this used.
func streamToolUse(
	sse *httpx.SSE, call adapter.ToolCall, requestID string, position int, at *int,
) error {
	index := *at
	if err := sse.Event("content_block_start", map[string]any{
		"type": "content_block_start", "index": index,
		"content_block": map[string]any{
			"type": "tool_use", "id": callID(requestID, position),
			"name": call.Name, "input": map[string]any{},
		},
	}); err != nil {
		return err
	}
	// One delta rather than fragments, for the reason the adapters assemble
	// calls before handing them up: half an arguments object is not something
	// a client can do anything with.
	if err := sse.Event("content_block_delta", map[string]any{
		"type": "content_block_delta", "index": index,
		"delta": map[string]any{"type": "input_json_delta", "partial_json": call.Arguments},
	}); err != nil {
		return err
	}
	if err := sse.Event("content_block_stop", map[string]any{
		"type": "content_block_stop", "index": index,
	}); err != nil {
		return err
	}
	*at = index + 1
	return nil
}

// --- response shapes ----------------------------------------------------------

type anthropicMessage struct {
	ID      string              `json:"id"`
	Type    string              `json:"type"`
	Role    string              `json:"role"`
	Model   string              `json:"model"`
	Content []anthropicOutBlock `json:"content"`
	// A pointer so an opening message renders it as null, which is what says
	// the turn is not finished.
	StopReason   *string              `json:"stop_reason"`
	StopSequence *string              `json:"stop_sequence"`
	Usage        *anthropicUsageBlock `json:"usage,omitempty"`
}

type anthropicOutBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`

	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
	Data      string `json:"data,omitempty"`

	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
}

type anthropicUsageBlock struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheCreation            *struct {
		Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
		Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation,omitempty"`
}

func anthropicUsage(u adapter.Usage) *anthropicUsageBlock {
	block := &anthropicUsageBlock{InputTokens: max(0, u.InputTokens-u.CacheReadTokens-u.CacheCreationTokens), OutputTokens: u.OutputTokens + u.ReasoningTokens, CacheReadInputTokens: u.CacheReadTokens, CacheCreationInputTokens: u.CacheCreationTokens}
	if u.CacheCreation5mTokens+u.CacheCreation1hTokens > 0 {
		block.CacheCreation = &struct {
			Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
			Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
		}{u.CacheCreation5mTokens, u.CacheCreation1hTokens}
	}
	return block
}

func anthropicContent(thinking []adapter.ThinkingBlock, text string, calls []adapter.ToolCall, requestID string) []anthropicOutBlock {
	out := make([]anthropicOutBlock, 0, len(thinking)+len(calls)+1)
	for _, block := range thinking {
		if block.Redacted {
			if block.RedactedData != "" {
				out = append(out, anthropicOutBlock{Type: "redacted_thinking", Data: block.RedactedData})
			}
			continue
		}
		if block.Thinking != "" || block.Signature != "" {
			out = append(out, anthropicOutBlock{Type: "thinking", Thinking: block.Thinking, Signature: block.Signature})
		}
	}
	if text != "" {
		out = append(out, anthropicOutBlock{Type: "text", Text: text})
	}
	for position, call := range calls {
		out = append(out, anthropicOutBlock{
			Type: "tool_use", ID: callID(requestID, position),
			Name: call.Name, Input: json.RawMessage(call.Arguments),
		})
	}
	// The protocol has no empty content, and a client that gets one has
	// nothing to render.
	if len(out) == 0 {
		out = append(out, anthropicOutBlock{Type: "text", Text: ""})
	}
	return out
}

// anthropicStopReason renders the end of a turn in this protocol's words.
//
// Constructed rather than passed through, the same as on the other surface: a
// provider's own vocabulary would tell the caller which family answered a
// model the operator presented under their own name.
func anthropicStopReason(upstream string, toolCalls int) *string {
	reason := "end_turn"
	switch strings.ToLower(strings.TrimSpace(upstream)) {
	case "length", "max_tokens", "model_length":
		reason = "max_tokens"
	case "tool_calls", "tool_use", "function_call":
		reason = "tool_use"
	case "content_filter", "refusal":
		reason = "refusal"
	case "stop_sequence", "pause_turn", "model_context_window_exceeded":
		reason = strings.ToLower(strings.TrimSpace(upstream))
	}
	if toolCalls > 0 && reason == "end_turn" {
		reason = "tool_use"
	}
	return &reason
}

func messageID(requestID string) string { return "msg_" + requestID }

// --- counting -----------------------------------------------------------------

// countTokens answers /v1/messages/count_tokens, which agent clients call to
// decide when to compact a conversation.
//
// It is an estimate and cannot be anything else; adapter.EstimatePrompt says
// why, and is the same rule used when a provider reports no usage at all.
//
// A 404 was the alternative, and it is worse: a client that cannot ask gets
// no number at all, where this one gets a number that is close. Being off by
// a fifth moves when it compacts; having none moves whether it can.
func (h *Handlers) countTokens(w http.ResponseWriter, r *http.Request, who caller) error {
	var body messagesRequest
	if err := h.decode(w, r, who, &body); err != nil {
		return err
	}

	resolved, err := h.authorize(r, who, body.Model)
	if err != nil {
		return err
	}
	request, err := h.buildMessagesRequest(body, resolved)
	if err != nil {
		return err
	}

	return writeJSON(w, http.StatusOK, map[string]any{
		"input_tokens": adapter.EstimatePrompt(request),
	})
}

// --- errors -------------------------------------------------------------------

func anthropicBadRequest(message string) apiError {
	return apiError{
		status:  http.StatusBadRequest,
		kind:    "invalid_request_error",
		code:    "invalid_request_error",
		message: message,
	}
}

// anthropicErrorType maps a decided status onto this protocol's small fixed
// set, which is what its clients branch on.
func anthropicErrorType(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusServiceUnavailable, http.StatusBadGateway:
		return "overloaded_error"
	}
	if status >= 500 {
		return "api_error"
	}
	return "invalid_request_error"
}

// writeAnthropicError renders a failure in this protocol's envelope. The
// message is the same sentence the other surface would have shown; only the
// wrapper differs.
func writeAnthropicError(w http.ResponseWriter, err error) {
	var rendered apiError
	if !asAPIError(err, &rendered) {
		rendered = internalError(err)
	}
	if rendered.status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer realm="api"`)
	}
	_ = writeJSON(w, rendered.status, map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    anthropicErrorType(rendered.status),
			"message": rendered.message,
		},
	})
}
