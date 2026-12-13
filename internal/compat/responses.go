package compat

// The OpenAI Responses API at /v1/responses.
//
// It exists for the same reason the Anthropic surface does: Codex removed
// `wire_api = "chat"` and now refuses to start against a chat/completions
// endpoint at all, so an instance without this cannot be its backend however
// complete the other two surfaces are.
//
// It is the same translation as the others and none of the protocol's own
// ambition. There is no `store`, no `previous_response_id`, no `conversation`
// and no background mode, because all four mean the server keeps something
// between requests — and this package's first promise is that it keeps nothing.
// A client that asks for one is told so rather than silently answered as though
// its transcript had been remembered, or a response it expects to fetch later
// had been stored.

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
)

type responsesRequest struct {
	Model string `json:"model"`
	// A bare string, or the array of items that carries a whole transcript.
	Input        json.RawMessage `json:"input"`
	Instructions string          `json:"instructions"`
	Stream       *bool           `json:"stream"`

	// This protocol's name for the ceiling. `max_tokens` is not read: it
	// means something else here and no client sends it.
	MaxOutputTokens *int     `json:"max_output_tokens"`
	Temperature     *float64 `json:"temperature"`

	CacheControl         *adapter.CacheControl `json:"cache_control"`
	PromptCacheKey       string                `json:"prompt_cache_key"`
	PromptCacheRetention string                `json:"prompt_cache_retention"`
	ParallelToolCalls    *bool                 `json:"parallel_tool_calls"`
	Text                 *struct {
		Format json.RawMessage `json:"format"`
	} `json:"text"`
	Tools      []responsesTool `json:"tools"`
	ToolChoice json.RawMessage `json:"tool_choice"`

	Reasoning *struct {
		Effort string `json:"effort"`
	} `json:"reasoning"`

	// Read only to be refused: each means the server is keeping the
	// conversation, or a response, and this one does not. Background is
	// refused only when true; false is what a synchronous client sends.
	Store              *bool           `json:"store"`
	PreviousResponseID string          `json:"previous_response_id"`
	Conversation       json.RawMessage `json:"conversation"`
	Background         *bool           `json:"background"`
}

// responsesTool is flat, unlike the chat/completions shape that nests the
// same fields under `function`. Same tool, different spelling.
type responsesTool struct {
	Type         string                `json:"type"`
	Name         string                `json:"name,omitempty"`
	Description  string                `json:"description,omitempty"`
	Parameters   json.RawMessage       `json:"parameters,omitempty"`
	Strict       *bool                 `json:"strict,omitempty"`
	CacheControl *adapter.CacheControl `json:"cache_control,omitempty"`
	// A namespace is a group rather than a tool: the functions inside it are
	// what the model can call. Codex sends one for its sub-agent tools.
	Tools []responsesTool `json:"tools,omitempty"`
}

// customToolParameters is the schema a custom tool is offered under.
//
// A custom tool takes one free-form string rather than JSON arguments — Codex's
// apply_patch is one, taking the patch text itself. The providers below only
// call functions, so it travels as a function with a single string field and is
// unwrapped again on the way back out.
const customToolParameters = `{"type":"object","properties":{"input":{"type":"string",` +
	`"description":"The raw text input for this tool."}},"required":["input"]}`

// One item of the input array, in every shape this endpoint reads.
type responsesItem struct {
	Type string `json:"type"`
	Role string `json:"role"`
	// A string, or an array of typed parts.
	Content json.RawMessage `json:"content"`

	// function_call and custom_tool_call
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	// custom_tool_call carries its payload here rather than in arguments.
	Input string `json:"input"`

	// function_call_output and custom_tool_call_output
	Output json.RawMessage `json:"output"`

	// additional_tools
	Tools []responsesTool `json:"tools"`
}

type responsesPart struct {
	Type         string                `json:"type"`
	Text         string                `json:"text"`
	ImageURL     string                `json:"image_url"`
	Refusal      string                `json:"refusal"`
	CacheControl *adapter.CacheControl `json:"cache_control"`
}

func (h *Handlers) responses(w http.ResponseWriter, r *http.Request, who caller) error {
	var body responsesRequest
	if err := h.decode(w, r, who, &body); err != nil {
		return err
	}

	// Said plainly rather than answered as though the transcript had been
	// remembered, which would drop everything before this turn.
	if strings.TrimSpace(body.PreviousResponseID) != "" {
		return badRequest("previous_response_id",
			"This server keeps no conversations. Send the whole transcript in input, and set store to false.")
	}
	if body.Store != nil && *body.Store {
		return badRequest("store",
			"This server keeps no conversations. Set store to false.")
	}
	// A conversation is named by id, and the server would have to hold the
	// transcript to answer it. Read as absent, the answer would come back
	// without any of the history the client believes it sent.
	if conversation := strings.TrimSpace(string(body.Conversation)); conversation != "" && conversation != "null" {
		return badRequest("conversation",
			"This server keeps no conversations. Send the whole transcript in input, and leave conversation out.")
	}
	// A background response is answered later, from storage this server does
	// not have, so a GET for it would find nothing.
	if body.Background != nil && *body.Background {
		return badRequest("background",
			"This server answers within the request and keeps no responses to fetch later. Set background to false.")
	}

	resolved, err := h.authorize(r, who, body.Model)
	if err != nil {
		return err
	}

	request, custom, err := h.buildResponsesRequest(&body, resolved)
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
		return h.responsesStreamed(w, r, who, request, resolved, label, custom, &body)
	}
	return h.responsesBuffered(w, r, who, request, resolved, label, custom, &body)
}

// --- request translation ------------------------------------------------------

// buildResponsesRequest translates the body into a provider request. It also
// reports which tool names are custom tools, whose calls must go back to the
// client as custom_tool_call items rather than function_call ones.
func (h *Handlers) buildResponsesRequest(body *responsesRequest, resolved model.Resolved) (adapter.ChatRequest, map[string]bool, error) {
	pictureLimit := h.pictureCeiling()
	items, err := readResponsesInput(body.Input)
	if err != nil {
		return adapter.ChatRequest{}, nil, err
	}
	if len(items) == 0 {
		return adapter.ChatRequest{}, nil, badRequest("input", "At least one input item is required.")
	}
	var system strings.Builder
	var systemParts []adapter.Part
	if body.Instructions != "" {
		system.WriteString(body.Instructions)
		systemParts = append(systemParts, adapter.Part{Kind: adapter.PartText, Text: body.Instructions})
	}

	// Tools arrive in two places. Codex declares some at the top level and
	// sends the rest as an additional_tools item inside input — refusing that
	// item stopped every Codex session at its first request. Both halves are
	// what the model may call, so they are offered together.
	declared := append([]responsesTool(nil), body.Tools...)
	for _, item := range items {
		if item.Type == "additional_tools" {
			declared = append(declared, item.Tools...)
		}
	}

	messages := make([]adapter.Message, 0, len(items))
	for _, item := range items {
		switch item.Type {
		case "function_call":
			if item.Name == "" {
				continue
			}
			messages = append(messages, adapter.Message{
				Role: adapter.RoleAssistant,
				Parts: []adapter.Part{{
					Kind:       adapter.PartToolCall,
					ToolCallID: item.CallID,
					ToolName:   item.Name,
					ToolArgs:   item.Arguments,
				}},
			})

		case "custom_tool_call":
			if item.Name == "" {
				continue
			}
			// Rewrapped in the shape the tool was offered under, so the
			// model sees its own earlier call the way it made it.
			messages = append(messages, adapter.Message{
				Role: adapter.RoleAssistant,
				Parts: []adapter.Part{{
					Kind:       adapter.PartToolCall,
					ToolCallID: item.CallID,
					ToolName:   item.Name,
					ToolArgs:   wrapCustomInput(item.Input),
				}},
			})

		case "function_call_output", "custom_tool_call_output":
			if item.CallID == "" {
				return adapter.ChatRequest{}, nil, badRequest("input",
					"A "+item.Type+" must name the call it answers in call_id.")
			}
			output, err := readResponsesOutput(item.Output, pictureLimit)
			if err != nil {
				return adapter.ChatRequest{}, nil, err
			}
			messages = append(messages, adapter.Message{
				Role: adapter.RoleTool,
				Parts: []adapter.Part{{
					Kind:       adapter.PartToolResult,
					ToolCallID: item.CallID,
					Text:       output,
				}},
			})

		case "reasoning":
			// The model's own thinking, replayed. Dropped for the reason the
			// Anthropic surface drops it: what it carries is an encrypted
			// payload only its author can read.

		case "additional_tools":
			// Declarations rather than a turn; gathered into the tools above.

		case "message", "":
			parts, err := readResponsesContent(item.Content, pictureLimit)
			if err != nil {
				return adapter.ChatRequest{}, nil, err
			}
			switch strings.ToLower(strings.TrimSpace(item.Role)) {
			case "system", "developer":
				// Hoisted, as on the other surfaces: the adapters take the
				// system prompt as its own field.
				for _, part := range parts {
					if part.Kind == adapter.PartText {
						systemParts = append(systemParts, part)
					}
				}
				if text := joinText(parts); text != "" {
					if system.Len() > 0 {
						system.WriteString("\n\n")
					}
					system.WriteString(text)
				}
			case "assistant":
				if len(parts) > 0 {
					messages = append(messages, adapter.Message{Role: adapter.RoleAssistant, Parts: parts})
				}
			default:
				if len(parts) > 0 {
					messages = append(messages, adapter.Message{Role: adapter.RoleUser, Parts: parts})
				}
			}

		default:
			return adapter.ChatRequest{}, nil, badRequest("input", "Unsupported input item: "+item.Type+".")
		}
	}

	if len(messages) == 0 {
		return adapter.ChatRequest{}, nil, badRequest("input", "At least one message is required.")
	}

	prompt := system.String()
	if prompt == "" {
		prompt = resolved.Model.Prompt(h.settings.Get(settings.DefaultSystemPrompt))
	}

	tools, custom, err := body.readResponsesTools(declared)
	if err != nil {
		return adapter.ChatRequest{}, nil, err
	}
	choice, err := readToolChoice(body.ToolChoice)
	if err != nil {
		return adapter.ChatRequest{}, nil, err
	}

	reasoning := adapter.Reasoning{}
	if body.Reasoning != nil {
		if effort, ok := parseEffort(body.Reasoning.Effort); ok &&
			resolved.Model.SupportsReasoning && resolved.Upstream.SupportsReasoning {
			reasoning = adapter.Reasoning{Enabled: true, Effort: effort}
		}
	}

	stream := false
	if body.Stream != nil {
		stream = *body.Stream
	}

	// Each function_call is an item on this surface, but parallel calls are
	// one assistant message upstream, followed by all their tool results.
	messages = joinResponseCalls(messages)
	var format adapter.OutputFormat
	if body.Text != nil {
		var err error
		format, err = readOutputFormat(body.Text.Format)
		if err != nil {
			return adapter.ChatRequest{}, nil, err
		}
	}
	if !partsHaveCache(systemParts) {
		systemParts = nil
	}
	return adapter.ChatRequest{
		SystemParts:  systemParts,
		CacheControl: body.CacheControl, PromptCacheKey: body.PromptCacheKey, PromptCacheRetention: body.PromptCacheRetention,
		OutputFormat: format, ParallelToolCalls: body.ParallelToolCalls,
		Model:       resolved.Upstream.Spec(),
		System:      prompt,
		Messages:    messages,
		Temperature: body.Temperature,
		MaxTokens:   responsesCeiling(resolved, body.MaxOutputTokens),
		Reasoning:   reasoning,
		Stream:      stream,
		Tools:       tools,
		ToolChoice:  choice,
		Extra:       resolved.Upstream.Extra(),
	}, custom, nil
}

// wrapCustomInput puts a custom tool's raw text into the one-field object it is
// offered to the provider as.
func wrapCustomInput(input string) string {
	wrapped, err := json.Marshal(map[string]string{"input": input})
	if err != nil {
		return `{"input":""}`
	}
	return string(wrapped)
}

// unwrapCustomInput reads the raw text back out of a call to a custom tool.
//
// A model that ignored the wrapper and answered with plain text, or with JSON
// of another shape, still meant that text as the input — passing it through
// whole is closer to the call than dropping it.
func unwrapCustomInput(arguments string) string {
	var wrapped struct {
		Input *string `json:"input"`
	}
	if err := json.Unmarshal([]byte(arguments), &wrapped); err == nil && wrapped.Input != nil {
		return *wrapped.Input
	}
	return arguments
}

func responsesCeiling(resolved model.Resolved, asked *int) int {
	limit := resolved.Upstream.MaxOutputTokens
	if limit == 0 {
		limit = resolved.Model.MaxOutputTokens
	}
	if asked == nil || *asked <= 0 {
		return limit
	}
	if limit > 0 && *asked > limit {
		return limit
	}
	return *asked
}

// readResponsesInput accepts both shapes the field takes: one string, which
// is the whole prompt, or the array of items that carries a transcript.
func readResponsesInput(raw json.RawMessage) ([]responsesItem, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}

	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		if strings.TrimSpace(text) == "" {
			return nil, nil
		}
		content, _ := json.Marshal(text)
		return []responsesItem{{Type: "message", Role: "user", Content: content}}, nil
	}

	var items []responsesItem
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, badRequest("input", "input must be a string or an array of items.")
	}
	return items, nil
}

func readResponsesContent(raw json.RawMessage, pictureLimit int64) ([]adapter.Part, error) {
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

	var parts []responsesPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, badRequest("input", "Item content must be a string or an array of parts.")
	}

	out := make([]adapter.Part, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		// output_text appears on an assistant turn the client is replaying;
		// the rest are what a caller sends.
		case "input_text", "output_text", "text", "":
			if strings.TrimSpace(part.Text) != "" {
				out = append(out, adapter.Part{Kind: adapter.PartText, Text: part.Text, CacheControl: part.CacheControl})
			}
		case "input_image", "image_url":
			if part.ImageURL == "" {
				continue
			}
			image, err := decodeDataURL(part.ImageURL, pictureLimit)
			if err != nil {
				return nil, err
			}
			image.CacheControl = part.CacheControl
			out = append(out, image)
		case "refusal":
			if part.Refusal != "" {
				out = append(out, adapter.Part{Kind: adapter.PartText, Text: part.Refusal})
			}
		default:
			return nil, badRequest("input", "Unsupported content part: "+part.Type+".")
		}
	}
	return out, nil
}

// A function_call_output's payload is a string in every client, and an array
// of parts in the newest schema. Both flatten to the one string the layer
// below carries. A picture in the array cannot be carried in that string, so it
// is refused: flattening it away would show the model a result with nothing
// attached to it.
func readResponsesOutput(raw json.RawMessage, pictureLimit int64) (string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text, nil
	}
	// Decided by type before anything decodes the picture. A picture that fails
	// the size or sniff check is an error from readResponsesContent, and falling
	// back to the raw JSON there would hand its base64 to the provider unchecked.
	if responsesOutputHasPicture(raw) {
		return "", badRequest("input",
			"A function_call_output may contain only text: an image cannot travel inside one. Send the picture in a user message instead.")
	}
	parts, err := readResponsesContent(raw, pictureLimit)
	if err != nil {
		// Not a refusal: an output this layer cannot read is still an answer
		// the model should see, and the raw JSON is closer to it than
		// nothing.
		return trimmed, nil
	}
	for _, part := range parts {
		if part.Kind != adapter.PartText {
			return "", badRequest("input",
				"A function_call_output may contain only text: an image cannot travel inside one. Send the picture in a user message instead.")
		}
	}
	return joinText(parts), nil
}

// responsesOutputHasPicture reports whether a function_call_output's payload
// holds a picture part. Each element is read for its type alone, so one whose
// other fields are malformed is still seen; a payload that is not a list is
// read as a single part.
func responsesOutputHasPicture(raw json.RawMessage) bool {
	var elements []json.RawMessage
	if err := json.Unmarshal(raw, &elements); err != nil {
		elements = []json.RawMessage{raw}
	}
	for _, element := range elements {
		var part struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(element, &part) != nil {
			continue
		}
		if part.Type == "input_image" || part.Type == "image_url" {
			return true
		}
	}
	return false
}

// readResponsesTools turns the declared tools into the ones offered to the
// provider, and reports which of them are custom tools.
func (body *responsesRequest) readResponsesTools(declared []responsesTool) ([]adapter.Tool, map[string]bool, error) {
	if len(declared) == 0 {
		return nil, nil, nil
	}

	out := make([]adapter.Tool, 0, len(declared))
	custom := map[string]bool{}
	accepted := make([]responsesTool, 0, len(declared))
	// A tool can be declared at the top level and again in additional_tools.
	// Offering it twice is a request most providers reject outright.
	seen := map[string]string{}
	var walk func(tools []responsesTool, depth int, namespace string) error
	walk = func(tools []responsesTool, depth int, namespace string) error {
		for _, tool := range tools {
			switch tool.Type {
			case "function", "":
				name := strings.TrimSpace(tool.Name)
				if name == "" {
					return badRequest("tools", "Every tool needs a name.")
				}
				identity, _ := json.Marshal(tool)
				signature := namespace + ":" + string(identity)
				if previous, exists := seen[name]; exists {
					if previous != signature {
						return badRequest("tools", "Tool names must be unique across namespaces and tool types: "+name+".")
					}
					continue
				}
				seen[name] = signature
				tool.Type, tool.Name = "function", name
				accepted = append(accepted, tool)
				out = append(out, adapter.Tool{
					Name: name, Description: tool.Description, Parameters: tool.Parameters, Strict: tool.Strict, CacheControl: tool.CacheControl,
				})
			case "custom":
				// Run by the client like a function, so it is offered rather
				// than dropped with the hosted tools below. Dropping it took
				// apply_patch away from Codex, which then had no way to edit a
				// file but through the shell.
				name := strings.TrimSpace(tool.Name)
				if name == "" {
					return badRequest("tools", "Every tool needs a name.")
				}
				identity, _ := json.Marshal(tool)
				signature := namespace + ":" + string(identity)
				if previous, exists := seen[name]; exists {
					if previous != signature {
						return badRequest("tools", "Tool names must be unique across namespaces and tool types: "+name+".")
					}
					continue
				}
				seen[name] = signature
				custom[name] = true
				tool.Name = name
				accepted = append(accepted, tool)
				description := strings.TrimSpace(tool.Description +
					"\n\nThis tool takes one free-form text input: put the raw text in the `input` field.")
				out = append(out, adapter.Tool{
					Name: name, Description: description,
					Parameters: json.RawMessage(customToolParameters), CacheControl: tool.CacheControl,
				})
			case "namespace":
				// Flattened to the functions inside, which carry their own
				// names and are what the model actually calls. A bound on
				// the depth because the shape is recursive and a body is not
				// a place to accept unbounded recursion from.
				if depth >= 4 {
					return badRequest("tools", "Tool namespaces are nested too deeply.")
				}
				if err := walk(tool.Tools, depth+1, namespace+"/"+tool.Name); err != nil {
					return err
				}
			default:
				// A tool the client's own vendor runs: a web search, a code
				// interpreter, a hosted container. Dropped rather than
				// refused — this server cannot run one, and a model never
				// told about it cannot call it, while refusing would stop an
				// agent that offers one by default from starting at all.
				// Codex sends web_search on every request.
			}
		}
		return nil
	}

	if err := walk(declared, 0, ""); err != nil {
		return nil, nil, err
	}
	if len(out) > maxTools {
		return nil, nil, badRequest("tools", tooManyToolsMessage(len(out)))
	}
	body.Tools = accepted
	return out, custom, nil
}

// --- the buffered shape -------------------------------------------------------

func (h *Handlers) responsesBuffered(
	w http.ResponseWriter, r *http.Request, who caller,
	request adapter.ChatRequest, resolved model.Resolved, label string, custom map[string]bool, body *responsesRequest,
) error {
	startedAt := time.Now()
	requestID := id.New()

	var refusal strings.Builder
	var thinking strings.Builder
	var answer strings.Builder
	usage := adapter.Usage{}
	var calls []adapter.ToolCall

	sink := func(event adapter.Event) error {
		switch event.Type {
		case adapter.EventDelta:
			if event.Refusal {
				refusal.WriteString(event.Text)
			} else {
				answer.WriteString(event.Text)
			}
		case adapter.EventReasoning:
			thinking.WriteString(event.Text)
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
	chatErr = representableStop(result, chatErr)
	usage = usage.Merge(result.Usage)
	if refusal.Len() == 0 {
		refusal.WriteString(result.Refusal)
	}
	if text := answerOf(result); text != "" && answer.Len() == 0 {
		answer.WriteString(text)
	}
	if result.Reasoning != "" && thinking.Len() == 0 {
		thinking.WriteString(result.Reasoning)
	}
	if len(calls) == 0 {
		calls = result.ToolCalls
	}

	if chatErr != nil && !deliveredRefusal(result, chatErr) {
		h.record(r.Context(), who, resolved, requestID, usage, startedAt, chatErr)
		return translateUpstream(chatErr)
	}
	h.record(r.Context(), who, resolved, requestID, usage, startedAt, chatErr)
	if err := h.checkAfterTurn(r.Context(), who, resolved, requestID, extractPromptText(request), combineReplyText(thinking.String(), answer.String())); err != nil {
		return err
	}

	output := responsesOutput(requestID, thinking.String(), answer.String(), calls, custom)
	if refusal.Len() > 0 {
		output = append(output, refusalItem("msg_"+requestID+"_refusal", refusal.String()))
	}
	status, incomplete := responsesStatus(result.FinishReason)
	return writeJSON(w, http.StatusOK, responseObject(
		requestID, label, startedAt, status, incomplete,
		output, usage, body,
	))
}

// --- the streamed shape -------------------------------------------------------

// responsesStreamed answers in this protocol's event stream.
//
// Its unit is the output item rather than the content block: text is one
// item, each call is another, and a client learns what an item finally was
// from the `done` event that closes it. Codex builds its whole turn from
// those and from `response.completed`, so those are the events that must be
// right even when the deltas in between are not read.
func (h *Handlers) responsesStreamed(
	w http.ResponseWriter, r *http.Request, who caller,
	request adapter.ChatRequest, resolved model.Resolved, label string, custom map[string]bool, body *responsesRequest,
) error {
	startedAt := time.Now()
	requestID := id.New()

	// Defer opening SSE until the first upstream event arrives so pre-stream
	// provider errors (429/500/502/503) return a real HTTP error status JSON.
	streamCtx, cancelStream := context.WithCancel(r.Context())
	defer cancelStream()
	var (
		sse           *httpx.SSE
		stopHeartbeat = func() error { return nil }
		preludeSent   = false
		usage         adapter.Usage
		calls         []adapter.ToolCall
		refusal       strings.Builder
		answer        strings.Builder
		thinking      strings.Builder
	)
	defer func() { _ = stopHeartbeat() }()

	// Every event carries its position in the stream, which is what a client
	// resuming or reordering them counts on.
	sequence := 0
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
	emitRaw := func(name string, payload map[string]any) error {
		payload["type"] = name
		payload["sequence_number"] = sequence
		sequence++
		return sse.Event(name, payload)
	}
	ensurePrelude := func() error {
		if err := openStream(); err != nil {
			return err
		}
		if preludeSent {
			return nil
		}
		preludeSent = true
		if err := emitRaw("response.created", map[string]any{
			"response": responseObject(requestID, label, startedAt, "in_progress", nil, nil, adapter.Usage{}, body),
		}); err != nil {
			return err
		}
		return emitRaw("response.in_progress", map[string]any{
			"response": responseObject(requestID, label, startedAt, "in_progress", nil, nil, adapter.Usage{}, body),
		})
	}
	emit := func(name string, payload map[string]any) error {
		if err := ensurePrelude(); err != nil {
			return err
		}
		return emitRaw(name, payload)
	}

	// Each open item has its own text and id. The turn-wide answer and thinking
	// stay cumulative for the checks below; the done events of an item carry
	// only what that item holds, or a segment after a tool call would repeat
	// the text before it.
	index := 0
	textOpen := false
	refusalPart := false
	textItems := 0
	textItemID := ""
	var segmentText strings.Builder
	reasoningOpen := false
	reasoningItems := 0
	reasoningItemID := ""
	var segmentThinking strings.Builder
	// The items as they finished, in stream order. response.completed lists
	// these, so the final object is the one the stream described.
	var finished []map[string]any
	var closeText func() error

	// The model's thinking. It is an output item like any other, and it closes
	// before whatever follows it.
	openReasoning := func() error {
		if reasoningOpen {
			return nil
		}
		reasoningOpen = true
		// Thinking that follows an answer is its own item, and the answer
		// closes first so the two arrive in the order they happened.
		if err := closeText(); err != nil {
			return err
		}
		reasoningItems++
		reasoningItemID = streamItemID("rs_", requestID, reasoningItems)
		segmentThinking.Reset()
		if err := emit("response.output_item.added", map[string]any{
			"output_index": index,
			"item": map[string]any{
				"type": "reasoning", "id": reasoningItemID, "summary": []any{},
			},
		}); err != nil {
			return err
		}
		return emit("response.reasoning_summary_part.added", map[string]any{
			"item_id": reasoningItemID, "output_index": index, "summary_index": 0,
			"part": map[string]any{"type": "summary_text", "text": ""},
		})
	}

	closeReasoning := func() error {
		if !reasoningOpen {
			return nil
		}
		reasoningOpen = false
		segment := segmentThinking.String()
		if err := emit("response.reasoning_summary_text.done", map[string]any{
			"item_id": reasoningItemID, "output_index": index, "summary_index": 0,
			"text": segment,
		}); err != nil {
			return err
		}
		if err := emit("response.reasoning_summary_part.done", map[string]any{
			"item_id": reasoningItemID, "output_index": index, "summary_index": 0,
			"part": map[string]any{"type": "summary_text", "text": segment},
		}); err != nil {
			return err
		}
		done := reasoningItem(reasoningItemID, segment)
		if err := emit("response.output_item.done", map[string]any{
			"output_index": index,
			"item":         done,
		}); err != nil {
			return err
		}
		finished = append(finished, done)
		index++
		return nil
	}

	openText := func(refusing bool) error {
		if textOpen && refusalPart == refusing {
			return nil
		}
		if err := closeText(); err != nil {
			return err
		}
		refusalPart = refusing
		// The thinking that led here is its own item and closes before the
		// answer opens, so the two arrive in the order they happened.
		if err := closeReasoning(); err != nil {
			return err
		}
		textOpen = true
		textItems++
		textItemID = streamItemID("msg_", requestID, textItems)
		segmentText.Reset()
		if err := emit("response.output_item.added", map[string]any{
			"output_index": index,
			"item": map[string]any{
				"type": "message", "id": textItemID, "status": "in_progress",
				"role": "assistant", "content": []any{},
			},
		}); err != nil {
			return err
		}
		part := map[string]any{"type": "output_text", "text": "", "annotations": []any{}}
		if refusalPart {
			part = map[string]any{"type": "refusal", "refusal": ""}
		}
		return emit("response.content_part.added", map[string]any{
			"item_id": textItemID, "output_index": index, "content_index": 0,
			"part": part,
		})
	}

	closeText = func() error {
		if !textOpen {
			return nil
		}
		textOpen = false
		segment := segmentText.String()
		event, field := "response.output_text.done", "text"
		part := map[string]any{"type": "output_text", "text": segment, "annotations": []any{}}
		done := textItem(textItemID, segment)
		if refusalPart {
			event, field = "response.refusal.done", "refusal"
			part = map[string]any{"type": "refusal", "refusal": segment}
			done = refusalItem(textItemID, segment)
		}
		if err := emit(event, map[string]any{"item_id": textItemID, "output_index": index, "content_index": 0, field: segment}); err != nil {
			return err
		}
		if err := emit("response.content_part.done", map[string]any{"item_id": textItemID, "output_index": index, "content_index": 0, "part": part}); err != nil {
			return err
		}

		if err := emit("response.output_item.done", map[string]any{
			"output_index": index,
			"item":         done,
		}); err != nil {
			return err
		}
		finished = append(finished, done)
		index++
		return nil
	}

	sendCall := func(call adapter.ToolCall, position int) error {
		if err := closeReasoning(); err != nil {
			return err
		}
		if err := closeText(); err != nil {
			return err
		}
		item := callItem(requestID, call, position, custom)
		opening := map[string]any{}
		for key, value := range item {
			opening[key] = value
		}
		opening["status"] = "in_progress"

		// A custom call streams its text under its own event names; a client
		// that receives function-call events for one has no arguments object
		// to build from them.
		payloadField, deltaEvent, doneEvent := "arguments",
			"response.function_call_arguments.delta", "response.function_call_arguments.done"
		payload := call.Arguments
		if custom[call.Name] {
			payloadField, deltaEvent, doneEvent = "input",
				"response.custom_tool_call_input.delta", "response.custom_tool_call_input.done"
			payload = unwrapCustomInput(call.Arguments)
		}
		opening[payloadField] = ""

		if err := emit("response.output_item.added", map[string]any{
			"output_index": index, "item": opening,
		}); err != nil {
			return err
		}
		if err := emit(deltaEvent, map[string]any{
			"item_id": item["id"], "output_index": index, "delta": payload,
		}); err != nil {
			return err
		}
		if err := emit(doneEvent, map[string]any{
			"item_id": item["id"], "output_index": index, payloadField: payload,
		}); err != nil {
			return err
		}
		if err := emit("response.output_item.done", map[string]any{
			"output_index": index, "item": item,
		}); err != nil {
			return err
		}
		finished = append(finished, item)
		index++
		return nil
	}

	sink := func(event adapter.Event) error {
		switch event.Type {
		case adapter.EventDelta:
			if err := openText(event.Refusal); err != nil {
				return err
			}
			name := "response.output_text.delta"
			if event.Refusal {
				refusal.WriteString(event.Text)
				name = "response.refusal.delta"
			} else {
				answer.WriteString(event.Text)
			}
			segmentText.WriteString(event.Text)
			return emit(name, map[string]any{"item_id": textItemID, "output_index": index, "content_index": 0, "delta": event.Text})
		case adapter.EventReasoning:
			if err := openReasoning(); err != nil {
				return err
			}
			thinking.WriteString(event.Text)
			segmentThinking.WriteString(event.Text)
			return emit("response.reasoning_summary_text.delta", map[string]any{
				"item_id": reasoningItemID, "output_index": index, "summary_index": 0,
				"delta": event.Text,
			})
		case adapter.EventToolCall:
			calls = append(calls, event.ToolCall)
			return sendCall(event.ToolCall, len(calls)-1)
		case adapter.EventUsage:
			usage = usage.Merge(event.Usage)
		}
		return nil
	}

	clientGone := false
	result, chatErr := h.registry.Chat(streamCtx, resolved.Provider, request, watchWrites(sink, &clientGone))
	if heartbeatErr := stopHeartbeat(); heartbeatErr != nil {
		chatErr = heartbeatErr
		clientGone = true
	}
	chatErr = representableStop(result, chatErr)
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

	// Return a proper HTTP status error when the upstream failed before any
	// streamed event was written to the client.
	if chatErr != nil && !deliveredRefusal(result, chatErr) && sse == nil {
		if gone {
			return nil
		}
		return translateUpstream(chatErr)
	}

	// A provider that could not stream answered all at once, and the answer
	// still has to reach the client as items. The reasoning is not tied to the
	// text: a turn that only called a tool may still have reasoned first.
	if result.Reasoning != "" && thinking.Len() == 0 {
		_ = openReasoning()
		thinking.WriteString(result.Reasoning)
		segmentThinking.WriteString(result.Reasoning)
		_ = emit("response.reasoning_summary_text.delta", map[string]any{
			"item_id": reasoningItemID, "output_index": index, "summary_index": 0,
			"delta": result.Reasoning,
		})
	}
	if text := answerOf(result); text != "" && answer.Len() == 0 {
		_ = openText(false)
		answer.WriteString(text)
		segmentText.WriteString(text)
		_ = emit("response.output_text.delta", map[string]any{
			"item_id": textItemID, "output_index": index, "content_index": 0,
			"delta": text,
		})
	}
	if result.Refusal != "" && refusal.Len() == 0 {
		_ = openText(true)
		refusal.WriteString(result.Refusal)
		segmentText.WriteString(result.Refusal)
		_ = emit("response.refusal.delta", map[string]any{"item_id": textItemID, "output_index": index, "content_index": 0, "delta": result.Refusal})
	}

	if len(calls) == 0 {
		for position, call := range result.ToolCalls {
			calls = append(calls, call)
			_ = sendCall(call, position)
		}
	}
	_ = closeReasoning()
	_ = closeText()

	if chatErr != nil && !deliveredRefusal(result, chatErr) {
		if gone {
			return nil
		}
		rendered := translateUpstream(chatErr)
		_ = emit("response.failed", map[string]any{
			"response": map[string]any{
				"id": responseID(requestID), "object": "response", "status": "failed",
				"error": map[string]any{"code": rendered.code, "message": rendered.message},
			},
		})
		logFailure(r, rendered)
		return nil
	}

	if err := ensurePrelude(); err != nil {
		return internalError(err)
	}
	if modErr := h.checkAfterTurn(context.WithoutCancel(r.Context()), who, resolved, requestID, extractPromptText(request), combineReplyText(thinking.String(), answer.String())); modErr != nil {
		var rendered apiError
		if !asAPIError(modErr, &rendered) {
			rendered = internalError(modErr)
		}
		_ = emit("response.failed", map[string]any{
			"response": map[string]any{
				"id": responseID(requestID), "object": "response", "status": "failed",
				"error": map[string]any{"code": rendered.code, "message": rendered.message},
			},
		})
		return nil
	}
	status, incomplete := responsesStatus(result.FinishReason)
	// `response.incomplete` rather than `response.completed` when the turn
	// was cut short, because a client that reads only the event that closes
	// the stream learns from its name alone that the answer is not whole.
	closing := "response.completed"
	if status != "completed" {
		closing = "response." + status
	}
	_ = emit(closing, map[string]any{
		"response": responseObject(requestID, label, startedAt, status, incomplete, finished, usage, body),
	})
	return nil
}

// --- response shapes ----------------------------------------------------------

// responseObject is the envelope, which this protocol repeats in full on
// several events rather than sending once.
func responseObject(
	requestID, label string, startedAt time.Time,
	status string, incomplete map[string]any, output []map[string]any, usage adapter.Usage, body *responsesRequest,
) map[string]any {
	if output == nil {
		output = []map[string]any{}
	}
	object := map[string]any{
		"id":         responseID(requestID),
		"object":     "response",
		"created_at": startedAt.Unix(),
		"status":     status,
		"model":      label,
		"output":     output,
		"error":      nil,
		// Named because a client reading a finished response looks for them,
		// and an absent field is not the same as a stated null.
		"incomplete_details":  incomplete,
		"instructions":        nil,
		"parallel_tool_calls": true,
		"tool_choice":         "auto",
		"tools":               []any{},
	}
	if body.Instructions != "" {
		object["instructions"] = body.Instructions
	}
	if len(body.Tools) > 0 {
		object["tools"] = body.Tools
	}
	if choice := strings.TrimSpace(string(body.ToolChoice)); choice != "" && choice != "null" {
		object["tool_choice"] = body.ToolChoice
	}
	if body.ParallelToolCalls != nil {
		object["parallel_tool_calls"] = *body.ParallelToolCalls
	}

	if usage.HasUsage() {
		object["usage"] = map[string]any{
			"input_tokens":          usage.InputTokens,
			"output_tokens":         usage.OutputTokens + usage.ReasoningTokens,
			"total_tokens":          usage.Total(),
			"input_tokens_details":  map[string]any{"cached_tokens": usage.CacheReadTokens, "cache_write_tokens": usage.CacheCreationTokens},
			"output_tokens_details": map[string]any{"reasoning_tokens": usage.ReasoningTokens},
		}
	}
	return object
}

// streamItemID names the nth text or reasoning item of one turn. The first keeps
// the id the non-streamed output has always used; a later one carries its number,
// because a client that keys its items by id would otherwise merge them.
func streamItemID(prefix, requestID string, n int) string {
	if n <= 1 {
		return prefix + requestID
	}
	return prefix + requestID + "_" + strconv.Itoa(n)
}

func responsesOutput(requestID, thinking, text string, calls []adapter.ToolCall, custom map[string]bool) []map[string]any {
	out := make([]map[string]any, 0, len(calls)+2)
	if thinking != "" {
		out = append(out, reasoningItem("rs_"+requestID, thinking))
	}
	if text != "" {
		out = append(out, textItem("msg_"+requestID, text))
	}
	for position, call := range calls {
		out = append(out, callItem(requestID, call, position, custom))
	}
	return out
}

// responsesStatus reads how the turn ended, in this protocol's vocabulary.
//
// A turn stopped at the ceiling is `incomplete`, not `completed`. That is
// the difference between an agent sending the transcript round again and an
// agent acting on half an answer as though it were whole — and the other
// two surfaces already say so, in `finish_reason` and in `stop_reason`.
//
// Codex answers `response.incomplete` by retrying the turn a few times and
// then failing with the reason, which is what it does against the real API
// for the same event. That is the client's policy and it costs a generation
// each time, so it looks like a regression from the outside — it is not.
// Saying "completed" instead would hand every client on this surface a
// truncated answer with nothing in it to detect the truncation by.
func responsesStatus(upstream string) (string, map[string]any) {
	switch strings.ToLower(strings.TrimSpace(upstream)) {
	case "length", "max_tokens", "model_length", "model_context_window_exceeded":
		return "incomplete", map[string]any{"reason": "max_output_tokens"}
	case "content_filter", "refusal":
		return "incomplete", map[string]any{"reason": "content_filter"}
	}
	return "completed", nil
}

// reasoningItem carries the model's thinking.
//
// In `summary` rather than in `content`, because the summary slot is the
// one a client renders without being asked: Codex reads the
// reasoning_summary_text events and shows what they carry, while the raw
// slot is behind a setting most people never turn on. The text is the same
// text the browser shows in a thinking block, so the slot that displays it
// is the honest one.
//
// Sendable in a way the Anthropic surface's thinking blocks are not: this
// is plain text with no signature to mint, and a client that replays the
// item is answered by buildResponsesRequest dropping it again.
func reasoningItem(itemID, text string) map[string]any {
	return map[string]any{
		"type": "reasoning", "id": itemID,
		"summary": []map[string]any{{"type": "summary_text", "text": text}},
	}
}

func textItem(itemID, text string) map[string]any {
	return map[string]any{
		"type": "message", "id": itemID, "status": "completed", "role": "assistant",
		"content": []map[string]any{{
			"type": "output_text", "text": text, "annotations": []any{},
		}},
	}
}

func callItem(requestID string, call adapter.ToolCall, position int, custom map[string]bool) map[string]any {
	// `id` names the item and `call_id` names the call the client answers.
	// They are distinct fields in this protocol and a client that confuses
	// them addresses its result at nothing.
	if custom[call.Name] {
		// The raw text, unwrapped from the object it travelled to the provider
		// in: a custom tool's client reads `input` and runs it as written.
		return map[string]any{
			"type":    "custom_tool_call",
			"id":      "ctc_" + requestID + "_" + strconv.Itoa(position),
			"call_id": callID(requestID, position),
			"name":    call.Name,
			"input":   unwrapCustomInput(call.Arguments),
			"status":  "completed",
		}
	}
	return map[string]any{
		"type":      "function_call",
		"id":        "fc_" + requestID + "_" + strconv.Itoa(position),
		"call_id":   callID(requestID, position),
		"name":      call.Name,
		"arguments": call.Arguments,
		"status":    "completed",
	}
}

func responseID(requestID string) string { return "resp_" + requestID }

func refusalItem(itemID, text string) map[string]any {
	return map[string]any{"type": "message", "id": itemID, "status": "completed", "role": "assistant", "content": []map[string]any{{"type": "refusal", "refusal": text}}}
}
