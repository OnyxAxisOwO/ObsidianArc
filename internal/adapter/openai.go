package adapter

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// The OpenAI chat-completions shape, which is what almost every
// non-Anthropic endpoint speaks: OpenAI itself, DeepSeek, xAI, OpenRouter,
// Groq, Together, a local Ollama or vLLM.
//
// "Compatible" is generous in practice — servers differ over where reasoning
// appears, whether usage is reported at all, and which flag turns thinking
// on. Those differences are handled here, not by asking an operator to pick a
// vendor from a list.
type openAIAdapter struct{}

type openAIMessage struct {
	Role string `json:"role"`
	// Left null on an assistant turn that was nothing but tool calls, which
	// is what the protocol says and what the models emit.
	Content any `json:"content"`
	// Omitted rather than sent empty: several compatible servers reject a
	// null or `[]` here on an ordinary message.
	ToolCalls []openAIToolCall `json:"tool_calls,omitempty"`
	// On a tool result, naming the call it answers.
	ToolCallID string `json:"tool_call_id,omitempty"`
}

type openAIToolCall struct {
	ID       string             `json:"id"`
	Type     string             `json:"type"`
	Function openAIToolFunction `json:"function"`
}

type openAIToolFunction struct {
	Name string `json:"name"`
	// JSON text rather than an object, which is what the protocol carries in
	// both directions.
	Arguments string `json:"arguments"`
}

type openAITextPart struct {
	Type         string        `json:"type"`
	Text         string        `json:"text"`
	CacheControl *CacheControl `json:"cache_control,omitempty"`
}

type openAIImagePart struct {
	Type     string `json:"type"`
	ImageURL struct {
		URL string `json:"url"`
	} `json:"image_url"`
}

func (a openAIAdapter) buildBody(p Provider, req ChatRequest) (map[string]any, bool) {
	messages, carriedImages := a.buildMessages(req)

	if (req.System != "" || len(req.SystemParts) > 0) && req.Model.SupportsSystem {
		// Unlike Anthropic, the system prompt is a message here.
		messages = append([]openAIMessage{{Role: "system", Content: req.System}}, messages...)
	}

	body := map[string]any{
		"model":    req.Model.ModelID,
		"messages": messages,
	}
	if len(req.SystemParts) > 0 && req.Model.SupportsSystem {
		parts := make([]openAITextPart, 0, len(req.SystemParts))
		for _, part := range req.SystemParts {
			parts = append(parts, openAITextPart{Type: "text", Text: part.Text, CacheControl: part.CacheControl})
		}
		messages[0].Content = parts
	}
	body["messages"] = messages
	if len(req.Stop) > 0 {
		body["stop"] = req.Stop
	}
	if req.CacheControl != nil {
		body["cache_control"] = req.CacheControl
	}
	if req.PromptCacheKey != "" {
		body["prompt_cache_key"] = req.PromptCacheKey
	}
	if req.PromptCacheRetention != "" {
		body["prompt_cache_retention"] = req.PromptCacheRetention
	}
	if req.ParallelToolCalls != nil {
		body["parallel_tool_calls"] = *req.ParallelToolCalls
	}
	if format := req.OutputFormat; format.Type != "" {
		rendered := map[string]any{"type": format.Type}
		if format.Type == "json_schema" {
			schema := map[string]any{"name": format.Name, "schema": format.Schema}
			if format.Strict != nil {
				schema["strict"] = *format.Strict
			}
			rendered["json_schema"] = schema
		}
		body["response_format"] = rendered
	}
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}

	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = req.Model.MaxOutputTokens
	}
	if maxTokens > 0 {
		// OpenAI o-series and GPT-5 models reject max_tokens and require
		// max_completion_tokens; other OpenAI-compatible servers still expect
		// max_tokens.
		if usesMaxCompletionTokens(req.Model.ModelID) {
			body["max_completion_tokens"] = maxTokens
		} else {
			body["max_tokens"] = maxTokens
		}
	}

	if req.Reasoning.Enabled && req.Model.SupportsReasoning {
		effort := string(req.Reasoning.Effort)
		if effort == "" {
			effort = string(EffortMedium)
		}
		switch resolveReasoningStyle(p) {
		case ReasoningEffort:
			body["reasoning_effort"] = effort
		case ReasoningOpenRouter:
			body["reasoning"] = map[string]any{"effort": effort}
		case ReasoningQwen:
			body["enable_thinking"] = true
		case ReasoningNone:
			// The endpoint has no switch. Reasoning models on such servers
			// emit <think>…</think> inline, which the reader below splits out
			// anyway, so the feature still works.
		}
	}

	if len(req.Tools) > 0 {
		body["tools"] = openAITools(req.Tools)
		if choice, ok := openAIToolChoice(req.ToolChoice); ok {
			body["tool_choice"] = choice
		}
	}

	for key, value := range req.Extra {
		// Explicit null in request_override removes a default adapter field.
		if value == nil {
			delete(body, key)
			continue
		}
		body[key] = value
	}
	return body, carriedImages
}

// usesMaxCompletionTokens reports whether an OpenAI model rejects legacy
// max_tokens in favor of max_completion_tokens.
func usesMaxCompletionTokens(modelID string) bool {
	name := strings.ToLower(strings.TrimSpace(modelID))
	if slash := strings.LastIndex(name, "/"); slash >= 0 {
		name = name[slash+1:]
	}
	for _, prefix := range []string{"o1", "o3", "o4", "gpt-5"} {
		if name == prefix || strings.HasPrefix(name, prefix+"-") {
			return true
		}
	}
	return false
}

func openAITools(tools []Tool) []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		function := map[string]any{"name": tool.Name, "parameters": schemaOrEmpty(tool.Parameters)}
		if tool.Strict != nil {
			function["strict"] = *tool.Strict
		}

		if tool.Description != "" {
			function["description"] = tool.Description
		}
		entry := map[string]any{"type": "function", "function": function}
		if tool.CacheControl != nil {
			entry["cache_control"] = tool.CacheControl
		}
		out = append(out, entry)
	}
	return out
}

func openAIToolChoice(choice ToolChoice) (any, bool) {
	switch choice.Mode {
	case ToolChoiceNone:
		return "none", true
	case ToolChoiceRequired:
		return "required", true
	case ToolChoiceNamed:
		if choice.Name == "" {
			return nil, false
		}
		return map[string]any{
			"type":     "function",
			"function": map[string]any{"name": choice.Name},
		}, true
	}
	// Auto is the default on every endpoint, so saying it adds a field that
	// an older compatible server might not know and changes nothing.
	return nil, false
}

func (openAIAdapter) buildMessages(req ChatRequest) ([]openAIMessage, bool) {
	out := make([]openAIMessage, 0, len(req.Messages))
	carriedImages := false

	for _, message := range req.Messages {
		// A tool result is a message of its own here, one per call answered.
		// It never merges with anything: the protocol pairs a result with a
		// call by id, and two of them in one message would leave one call
		// unanswered.
		if message.Role == RoleTool {
			for _, part := range message.Parts {
				if part.Kind != PartToolResult || part.ToolCallID == "" {
					continue
				}
				content := part.Text
				if part.ToolIsError {
					content = "[tool_error]\n" + content
				}
				var rendered any = content
				if part.CacheControl != nil {
					rendered = []openAITextPart{{Type: "text", Text: content, CacheControl: part.CacheControl}}
				}
				out = append(out, openAIMessage{Role: "tool", Content: rendered, ToolCallID: part.ToolCallID})
			}
			continue
		}

		role := "user"
		if message.Role == RoleAssistant {
			role = "assistant"
		}

		parts := make([]any, 0, len(message.Parts))
		var calls []openAIToolCall
		text := strings.Builder{}
		for _, part := range message.Parts {
			switch part.Kind {
			case PartText:
				text.WriteString(part.Text)
			case PartImage:
				if !req.Model.SupportsImages || len(part.Data) == 0 {
					continue
				}
				block := openAIImagePart{Type: "image_url"}
				block.ImageURL.URL = "data:" + part.MediaType + ";base64," +
					base64.StdEncoding.EncodeToString(part.Data)
				parts = append(parts, block)
				carriedImages = true
			case PartToolCall:
				if part.ToolName == "" {
					continue
				}
				calls = append(calls, openAIToolCall{
					ID:   part.ToolCallID,
					Type: "function",
					Function: openAIToolFunction{
						Name:      part.ToolName,
						Arguments: toolArguments(part.ToolArgs),
					},
				})
			}
		}

		if hasCacheControl(message.Parts) {
			parts = nil
			for _, part := range message.Parts {
				switch part.Kind {
				case PartText:
					parts = append(parts, openAITextPart{Type: "text", Text: part.Text, CacheControl: part.CacheControl})
				case PartImage:
					if req.Model.SupportsImages && len(part.Data) > 0 {
						block := map[string]any{
							"type":      "image_url",
							"image_url": map[string]any{"url": "data:" + part.MediaType + ";base64," + base64.StdEncoding.EncodeToString(part.Data)},
						}
						// Never emit a literal null cache_control on untagged images.
						if part.CacheControl != nil {
							block["cache_control"] = part.CacheControl
						}
						parts = append(parts, block)
						carriedImages = true
					}
				}
			}
			text.Reset()
		}
		var content any
		if len(parts) == 0 {
			// A plain string, not a one-element array: several compatible
			// servers only accept the simple form, and the vast majority of
			// messages have no attachment.
			if text.Len() > 0 {
				content = text.String()
			} else if len(calls) == 0 {
				continue
			}
			// An assistant turn that was nothing but tool calls still
			// travels, with a null content. Dropping it would leave the
			// results after it answering a call the transcript no longer
			// contains, which both protocols refuse.
		} else {
			if text.Len() > 0 {
				parts = append([]any{openAITextPart{Type: "text", Text: text.String()}}, parts...)
			}
			content = parts
		}

		// Merging consecutive same-role messages repairs an edited
		// transcript. A message carrying tool calls is not one to repair:
		// the calls after it are addressed by id, and folding two turns
		// together would put a call and its answer on the same side.
		if last := len(out) - 1; last >= 0 && out[last].Role == role && content != nil &&
			len(calls) == 0 && len(out[last].ToolCalls) == 0 && !requestHasCacheControl(req) {
			out[last].Content = mergeOpenAIContent(out[last].Content, content)
			continue
		}
		out = append(out, openAIMessage{Role: role, Content: content, ToolCalls: calls})
	}

	for len(out) > 0 && out[0].Role != "user" {
		out = out[1:]
	}
	return out, carriedImages
}

// Two consecutive same-role messages are malformed for both protocols, and an
// edited transcript can produce them.
func mergeOpenAIContent(existing, incoming any) any {
	left, leftIsText := existing.(string)
	right, rightIsText := incoming.(string)
	if leftIsText && rightIsText {
		return left + "\n\n" + right
	}

	toParts := func(value any) []any {
		if text, ok := value.(string); ok {
			return []any{openAITextPart{Type: "text", Text: text}}
		}
		if parts, ok := value.([]any); ok {
			return parts
		}
		return nil
	}
	return append(toParts(existing), toParts(incoming)...)
}

func (a openAIAdapter) Chat(ctx context.Context, client *http.Client, p Provider, req ChatRequest, sink Sink) (Result, error) {
	body, carriedImages := a.buildBody(p, req)
	endpoint := chatEndpoint(KindOpenAI, p.BaseURL)

	streaming := req.Stream && req.Model.SupportsStreaming
	if streaming {
		body["stream"] = true
		// Without this most servers omit usage entirely on a streamed
		// response, which would leave every streamed turn unbilled.
		body["stream_options"] = map[string]any{"include_usage": true}
	}

	response, err := postJSON(ctx, client, p, endpoint, body)
	if err != nil {
		return Result{}, err
	}
	defer response.Body.Close()

	if response.StatusCode >= 400 {
		return Result{}, classifyHTTP(p, endpoint, response.StatusCode,
			response.Header.Get("Retry-After"), readErrorBody(response), carriedImages)
	}

	if streaming && strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream") {
		return a.readStream(ctx, response, sink, p.APIKey)
	}
	if streaming {
		result, err := a.readOnce(response)
		if err != nil {
			return result, err
		}
		result.StreamFallbackReason = "the endpoint answered with " +
			fallbackContentType(response.Header.Get("Content-Type")) + " instead of an event stream"
		if err := emitAll(sink, result); err != nil {
			return result, err
		}
		return result, nil
	}
	return a.readOnce(response)
}

func (openAIAdapter) readOnce(response *http.Response) (Result, error) {
	var payload struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
				// Two spellings are in the wild for the same thing.
				Reasoning        string           `json:"reasoning"`
				ReasoningContent string           `json:"reasoning_content"`
				Refusal          string           `json:"refusal"`
				ToolCalls        []openAIToolCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage openAIUsage `json:"usage"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return Result{}, unreadable(err, "The provider returned a response we could not read.")
	}
	// Every failure below arrives with usage the provider billed, so it goes
	// out with the error; the same reasoning as the Anthropic reader's refusal.
	usage := payload.Usage.toUsage()
	if len(payload.Choices) == 0 {
		return Result{Usage: usage}, &Error{Kind: ErrorUpstream, Message: "The provider returned no answer."}
	}

	choice := payload.Choices[0]
	reasoning, answer := splitThinking(choice.Message.Content)
	if choice.Message.Refusal != "" {
		return Result{Text: answer + choice.Message.Refusal, Refusal: choice.Message.Refusal, Reasoning: firstNonEmpty(choice.Message.ReasoningContent, choice.Message.Reasoning) + reasoning, Usage: usage, FinishReason: choice.FinishReason}, &Error{Kind: ErrorRefusal, Message: "The model declined to answer."}
	}
	result := Result{
		Text:         answer,
		Reasoning:    firstNonEmpty(choice.Message.ReasoningContent, choice.Message.Reasoning) + reasoning,
		FinishReason: choice.FinishReason,
		Usage:        usage,
	}
	for _, call := range choice.Message.ToolCalls {
		if call.Function.Name == "" {
			continue
		}
		if !wellFormedArguments(call.Function.Arguments) {
			return Result{Usage: usage}, malformedArguments()
		}
		result.ToolCalls = append(result.ToolCalls, ToolCall{
			ID:        call.ID,
			Name:      call.Function.Name,
			Arguments: toolArguments(call.Function.Arguments),
		})
	}
	return result, nil
}

type openAIUsage struct {
	TotalTokens         *int `json:"total_tokens"`
	PromptTokens        int  `json:"prompt_tokens"`
	CompletionTokens    int  `json:"completion_tokens"`
	PromptTokensDetails struct {
		CachedTokens        int `json:"cached_tokens"`
		CacheWriteTokens    int `json:"cache_write_tokens"`
		CacheCreationTokens int `json:"cache_creation_tokens"`
	} `json:"prompt_tokens_details"`
	// Responses-API / proxy dialects may report input_tokens_details instead.
	InputTokensDetails struct {
		CachedTokens        int `json:"cached_tokens"`
		CacheWriteTokens    int `json:"cache_write_tokens"`
		CacheCreationTokens int `json:"cache_creation_tokens"`
	} `json:"input_tokens_details"`
	// DeepSeek uses these instead of prompt_tokens_details.
	PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens"`
	// Gemini OpenAI-compatible proxies may expose cached_content_token_count.
	CachedContentTokenCount int `json:"cached_content_token_count"`
	// OpenAI-compatible proxies (OpenRouter, Anthropic relays) often surface
	// top-level cache read/write counts alongside prompt_tokens.
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	// Where the reasoning cost is reported, when it is reported separately.
	CompletionTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func (u openAIUsage) toUsage() Usage {
	completion := max(0, u.CompletionTokens)
	reasoning := max(0, u.CompletionTokensDetails.ReasoningTokens)
	cached := max(0, max(u.PromptTokensDetails.CachedTokens,
		max(u.InputTokensDetails.CachedTokens,
			max(u.PromptCacheHitTokens, max(u.CacheReadInputTokens, u.CachedContentTokenCount)))))
	cacheWrite := max(0, max(u.PromptTokensDetails.CacheWriteTokens,
		max(u.PromptTokensDetails.CacheCreationTokens,
			max(u.InputTokensDetails.CacheWriteTokens,
				max(u.InputTokensDetails.CacheCreationTokens, u.CacheCreationInputTokens)))))
	input := max(0, max(u.PromptTokens, u.PromptCacheHitTokens+u.PromptCacheMissTokens))
	if input < cached+cacheWrite {
		// Additive proxy dialect where prompt_tokens excludes cached/created tokens.
		input = max(0, u.PromptTokens) + cached + cacheWrite
	} else if u.TotalTokens != nil && (cached > 0 || cacheWrite > 0) {
		// Detect additive proxies even when prompt_tokens >= cached+cacheWrite
		// using total_tokens when it equals uncached + cached + cacheWrite + completion.
		total := max(0, *u.TotalTokens)
		if total == max(0, u.PromptTokens)+cached+cacheWrite+completion ||
			(reasoning > 0 && total == max(0, u.PromptTokens)+cached+cacheWrite+completion+reasoning) {
			input = max(0, u.PromptTokens) + cached + cacheWrite
		}
	}
	// Standard OpenAI counts reasoning inside completion. Some compatible
	// endpoints report a separate count: their total (or reasoning exceeding
	// completion when total is absent) identifies that additive dialect.
	separate := reasoning > completion
	if u.TotalTokens != nil {
		switch *u.TotalTokens {
		case input + completion:
			separate = false
		case input + completion + reasoning:
			separate = true
		}
	}
	output := completion
	if !separate {
		reasoning = min(reasoning, completion)
		output -= reasoning
	}
	zero := u.TotalTokens != nil && *u.TotalTokens == 0 && input+completion+reasoning == 0
	return Usage{
		InputTokens:         input,
		OutputTokens:        output,
		ReasoningTokens:     reasoning,
		CacheReadTokens:     min(cached, input),
		CacheCreationTokens: min(cacheWrite, max(0, input-cached)),
		inputReported:       input > 0 || zero,
		outputReported:      completion > 0 || zero,
	}
}

type openAIStreamChunk struct {
	Choices []struct {
		Delta struct {
			Content          string                `json:"content"`
			Refusal          string                `json:"refusal"`
			Reasoning        string                `json:"reasoning"`
			ReasoningContent string                `json:"reasoning_content"`
			ToolCalls        []openAIToolCallDelta `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *openAIUsage `json:"usage"`
	// Groq reports usage in a namespace of its own.
	XGroq struct {
		Usage *openAIUsage `json:"usage"`
	} `json:"x_groq"`
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
}

// One frame's worth of a tool call. Everything but the position is optional:
// the first frame usually carries the id and the name, and the ones after it
// carry a few more characters of the arguments and nothing else.
type openAIToolCallDelta struct {
	// A pointer because a server with one call in flight may leave it out,
	// and the zero value is a valid position.
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// toolCallAssembly reassembles the calls of one streamed answer.
//
// The wire index is the identity, not the order of arrival: a server may
// interleave two calls' argument fragments, and OpenAI's own client keys on
// the index for exactly that reason.
type toolCallAssembly struct {
	calls []ToolCall
	// Arguments are collected here, one builder per call and in the same
	// order, and written onto the call at finish. Appending to the string on
	// the call copied everything received so far on every fragment: quadratic
	// in the length of the arguments, from a server that picks the length.
	// Pointers because a Builder that has been written to must not be copied,
	// and the slice grows.
	arguments []*strings.Builder
	at        map[int]int
	// The call the previous fragment touched. A fragment with neither an
	// index nor an id continues it.
	last int
}

// absorb takes one frame's fragments. It fails when a call's arguments pass
// MaxToolArgumentBytes, which ends the stream rather than let a model that
// never closes its JSON fill memory.
func (a *toolCallAssembly) absorb(fragments []openAIToolCallDelta) error {
	for _, fragment := range fragments {
		position := a.position(fragment)
		if fragment.ID != "" {
			a.calls[position].ID = fragment.ID
		}
		if name := fragment.Function.Name; name != "" {
			previous := a.calls[position].Name
			switch {
			case name == previous:
			case strings.HasPrefix(name, previous):
				a.calls[position].Name = name
			default:
				a.calls[position].Name += name
			}
		}
		if a.arguments[position].Len()+len(fragment.Function.Arguments) > MaxToolArgumentBytes {
			return toolArgumentsTooLarge()
		}
		a.arguments[position].WriteString(fragment.Function.Arguments)
	}
	return nil
}

// position is the call a fragment belongs to, opening one when the fragment
// is the first of its call.
//
// An index places a fragment exactly. Without one, the id does, and a fragment
// with neither continues the call before it. A server that drops the index
// while two calls are in flight is naming each call by id: two ids are two
// calls, not one call with both sets of arguments run together.
func (a *toolCallAssembly) position(fragment openAIToolCallDelta) int {
	if a.at == nil {
		a.at = map[int]int{}
	}
	var position int
	switch {
	case fragment.Index != nil:
		known, seen := a.at[*fragment.Index]
		if !seen {
			// An index after an index-less opening fragment names that same
			// call: the server gave the id first and the index afterwards.
			// A call that already has an index of its own is not reused, since
			// a second index is a second call.
			known = a.continuation(fragment)
			if known < 0 {
				known = a.open()
			}
			a.at[*fragment.Index] = known
		}
		position = known
	case fragment.ID != "":
		position = a.callWithID(fragment.ID)
		if position < 0 {
			position = a.open()
		}
	case len(a.calls) > 0:
		position = a.last
	default:
		position = a.open()
	}
	a.last = position
	return position
}

// open starts a call and returns its position.
func (a *toolCallAssembly) open() int {
	a.calls = append(a.calls, ToolCall{})
	a.arguments = append(a.arguments, &strings.Builder{})
	return len(a.calls) - 1
}

// callWithID is the position of the call already holding id, or -1. A server
// that sends the id on every fragment but the index on none is still one call.
func (a *toolCallAssembly) callWithID(id string) int {
	for position, call := range a.calls {
		if call.ID == id {
			return position
		}
	}
	return -1
}

// bound reports whether an index already names the call at position.
func (a *toolCallAssembly) bound(position int) bool {
	for _, known := range a.at {
		if known == position {
			return true
		}
	}
	return false
}

// continuation is the call a new index continues when it does not open one of
// its own: the call its id names, or else the call before it if that call has
// no index yet. It is -1 when neither applies.
func (a *toolCallAssembly) continuation(fragment openAIToolCallDelta) int {
	if fragment.ID != "" {
		// Two parallel calls can share an id only through a server that repeats
		// it carelessly. Joining a call already bound to another index would
		// concatenate both argument strings into one, so a bound call is not
		// reused here either.
		position := a.callWithID(fragment.ID)
		if position >= 0 && a.bound(position) {
			return -1
		}
		return position
	}
	if len(a.calls) == 0 || a.bound(a.last) {
		return -1
	}
	return a.last
}

// finish emits each assembled call, once, now that no more fragments are
// coming.
func (a *toolCallAssembly) finish(result *Result, sink Sink) error {
	positions := make([]int, 0, len(a.calls))
	indexes := make([]int, 0, len(a.at))
	for index := range a.at {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	used := map[int]bool{}
	for _, index := range indexes {
		position := a.at[index]
		positions = append(positions, position)
		used[position] = true
	}
	for position := range a.calls {
		if !used[position] {
			positions = append(positions, position)
		}
	}
	for _, position := range positions {
		call := a.calls[position]
		if call.Name == "" {
			// Fragments for a call whose name never arrived. Nothing can be
			// invoked from that, and forwarding it would have the client
			// call a tool it does not have.
			continue
		}
		raw := a.arguments[position].String()
		if !wellFormedArguments(raw) {
			return malformedArguments()
		}
		call.Arguments = toolArguments(raw)
		result.ToolCalls = append(result.ToolCalls, call)
		if err := sink(Event{Type: EventToolCall, ToolCall: call}); err != nil {
			return err
		}
	}
	return nil
}

func (openAIAdapter) readStream(ctx context.Context, response *http.Response, sink Sink, secret string) (Result, error) {
	result := Result{Streamed: true}
	var sinkErr error

	// Reasoning reaches us two ways, and a stream can use both.
	//
	// A dedicated field (`reasoning` / `reasoning_content`) arrives already
	// separated and is passed straight through. Inline `<think>…</think>`,
	// which is what several reasoning models emit on servers with no
	// reasoning field, has to be re-derived from the whole content buffer on
	// every delta, because the tag can straddle two of them. The counters
	// below are how each event ends up carrying only what is new.
	var (
		content        strings.Builder
		fieldReasoning strings.Builder
		emittedAnswer  int
		emittedInline  int
		// Kept across deltas rather than rebuilt per delta: see inlineThinking.
		thinking inlineThinking
		tools    toolCallAssembly
		// The inline reasoning as of the last delta. The result's reasoning is
		// joined from it and the field's once, in settle, rather than on every
		// delta: joining two growing strings per delta copies both each time.
		inlineSoFar string
		refusal     strings.Builder
	)

	holdingTools := false
	var held []Event
	emitOutput := func(event Event) error {
		if holdingTools {
			held = append(held, event)
			return nil
		}
		return sink(event)
	}
	releaseHeld := func() error {
		for _, event := range held {
			if err := sink(event); err != nil {
				sinkErr = err
				return err
			}
		}
		held = nil
		holdingTools = false
		return nil
	}
	settle := func() {
		result.Reasoning = fieldReasoning.String() + inlineSoFar
		result.Refusal = refusal.String()
		result.Text += result.Refusal
	}

	flushContent := func(final bool) error {
		inline, answer := thinking.split(content.String())
		if final && thinking.unresolved() {
			// The stream ended on a tag after text that never closed: it was
			// the answer all along, and what was held back for it is released.
			answer = content.String()
		}

		// A trailing `<th` is not yet text — it may be the start of a tag.
		// Holding it back until the next delta is what stops a stray `<th`
		// appearing in the answer and then vanishing.
		visible := len(answer)
		if !final {
			visible -= partialTagLen(answer, thinkOpen)
		}

		// The same holds for reasoning while its closing tag is still
		// arriving: a trailing "</th" is not reasoning yet. Sent early, it
		// stays in the events, and when the tag completes the reasoning comes
		// out shorter than what was already sent.
		shownInline := len(inline)
		if !final && !thinking.closeFound {
			shownInline -= partialTagLen(inline, thinkClose)
		}

		if shownInline > emittedInline {
			delta := inline[emittedInline:shownInline]
			emittedInline = shownInline
			if err := emitOutput(Event{Type: EventReasoning, Text: delta}); err != nil {
				return err
			}
		}
		if visible > emittedAnswer {
			delta := answer[emittedAnswer:visible]
			emittedAnswer = visible
			if err := emitOutput(Event{Type: EventDelta, Text: delta}); err != nil {
				return err
			}
		}
		result.Text = answer
		inlineSoFar = inline
		return nil
	}

	sawDone, toolsFinished := false, false
	err := readEventStream(response.Body, func(data []byte) error {
		if string(data) == "[DONE]" {
			result.Usage.complete = result.Usage.outputReported
			sawDone = true
			return errStreamDone
		}
		var chunk openAIStreamChunk
		if err := json.Unmarshal(data, &chunk); err != nil {
			return malformedStream()
		}
		if chunk.Choices == nil && chunk.Usage == nil && chunk.XGroq.Usage == nil && chunk.Error.Message == "" {
			return malformedStream()
		}
		if chunk.Error.Message != "" {
			return &Error{Kind: ErrorUpstream, Message: redactSecret(chunk.Error.Message, secret)}
		}

		for _, usage := range []*openAIUsage{chunk.Usage, chunk.XGroq.Usage} {
			if usage == nil {
				continue
			}
			result.Usage = result.Usage.Merge(usage.toUsage())
			if result.FinishReason != "" {
				result.Usage.complete = true
			}
			if err := sink(Event{Type: EventUsage, Usage: result.Usage}); err != nil {
				sinkErr = err
				return err
			}
		}
		if len(chunk.Choices) == 0 {
			return nil
		}

		choice := chunk.Choices[0]
		if toolsFinished && (len(choice.Delta.ToolCalls) > 0 || choice.Delta.Content != "" || choice.Delta.Refusal != "") {
			return malformedStream()
		}

		if choice.FinishReason != "" {
			result.FinishReason = choice.FinishReason
			if chunk.Usage != nil || chunk.XGroq.Usage != nil {
				result.Usage.complete = true
			}
		}

		if thought := firstNonEmpty(choice.Delta.ReasoningContent, choice.Delta.Reasoning); thought != "" {
			fieldReasoning.WriteString(thought)
			if err := emitOutput(Event{Type: EventReasoning, Text: thought}); err != nil {
				sinkErr = err
				return err
			}
		}

		// Before the early return below: a tool-call frame usually carries no
		// content at all, so reading it after that test would read none of
		// them.
		if len(choice.Delta.ToolCalls) > 0 {
			holdingTools = true
		}
		if err := tools.absorb(choice.Delta.ToolCalls); err != nil {
			return err
		}

		content.WriteString(choice.Delta.Content)
		if err := flushContent(choice.FinishReason != ""); err != nil {
			sinkErr = err
			return err
		}
		if choice.Delta.Refusal != "" {
			refusal.WriteString(choice.Delta.Refusal)
			if err := emitOutput(Event{Type: EventDelta, Text: choice.Delta.Refusal, Refusal: true}); err != nil {
				sinkErr = err
				return err
			}
		}
		if choice.FinishReason != "" && !toolsFinished {
			if err := tools.finish(&result, func(event Event) error {
				err := sink(event)
				if err != nil {
					sinkErr = err
				}
				return err
			}); err != nil {
				return err
			}
			toolsFinished = true
			if err := releaseHeld(); err != nil {
				return err
			}
		}
		return nil
	})

	// Every return below carries the reasoning seen so far, including the ones
	// for a stream that failed part-way.
	if err != nil {
		settle()
		if sinkErr != nil {
			return result, sinkErr
		}
		var adapterErr *Error
		if asAdapterError(err, &adapterErr) {
			return result, adapterErr
		}
		return result, networkError(ctx, err)
	}

	if !sawDone && result.FinishReason == "" {
		settle()
		return result, incompleteStream()
	}
	if refusal.Len() > 0 {
		settle()
		return result, &Error{Kind: ErrorRefusal, Message: "The model declined to answer."}
	}
	// Release anything held back as a possible tag prefix now that no more
	// deltas are coming.
	err = flushContent(true)
	settle()
	if err != nil {
		return result, err
	}
	if !toolsFinished {
		if err := tools.finish(&result, sink); err != nil {
			return result, err
		}
	}
	if err := releaseHeld(); err != nil {
		return result, err
	}
	return result, nil
}

// --- listing -----------------------------------------------------------------

func (openAIAdapter) ListModels(ctx context.Context, client *http.Client, p Provider) ([]RemoteModel, error) {
	return listModels(ctx, client, p)
}

func (openAIAdapter) GenerateImage(ctx context.Context, client *http.Client, p Provider, req ImageRequest) (ImageResult, error) {
	endpoint := imagesEndpoint(p.BaseURL)

	var (
		response *http.Response
		err      error
	)

	images := req.Images
	if len(images) == 0 && len(req.Image) > 0 {
		images = []ImagePart{{Data: req.Image, Mime: req.ImageMime}}
	}

	if len(images) > 0 {
		endpoint = imageEditsEndpoint(p.BaseURL)
		contentType, encoded, buildErr := imageEditForm(req, images)
		if buildErr != nil {
			return ImageResult{}, buildErr
		}
		response, err = post(ctx, client, p, endpoint, contentType, encoded)
	} else {
		body := map[string]any{
			"model":  req.Model,
			"prompt": req.Prompt,
		}
		if req.Size != "" {
			body["size"] = req.Size
		}
		if req.Style != "" {
			body["style"] = req.Style
		}
		if req.Quality != "" {
			body["quality"] = req.Quality
		}
		if req.N > 0 {
			body["n"] = req.N
		}
		if req.ResponseFormat != "" {
			body["response_format"] = req.ResponseFormat
		} else {
			body["response_format"] = "b64_json"
		}
		response, err = postJSON(ctx, client, p, endpoint, body)
	}
	if err != nil {
		return ImageResult{}, err
	}
	defer response.Body.Close()

	if response.StatusCode >= 400 {
		return ImageResult{}, classifyHTTP(p, endpoint, response.StatusCode,
			response.Header.Get("Retry-After"), readErrorBody(response), false)
	}

	var payload struct {
		Created int64 `json:"created"`
		Data    []struct {
			URL           string `json:"url"`
			B64JSON       string `json:"b64_json"`
			RevisedPrompt string `json:"revised_prompt"`
		} `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return ImageResult{}, unreadable(err, "The provider returned an image response we could not read.")
	}
	if len(payload.Data) == 0 {
		return ImageResult{}, &Error{Kind: ErrorUpstream, Message: "The provider returned no images."}
	}

	out := ImageResult{
		Created: payload.Created,
		Data:    make([]GeneratedImage, 0, len(payload.Data)),
	}
	for _, item := range payload.Data {
		out.Data = append(out.Data, GeneratedImage{
			URL:           item.URL,
			B64JSON:       item.B64JSON,
			RevisedPrompt: item.RevisedPrompt,
		})
	}
	return out, nil
}

// Speech sends a text-to-speech request as JSON. Fields stays raw so parameters
// this build does not model (and large integers) cross the gateway untouched;
// only model is replaced, by the operator's upstream identifier.
func (openAIAdapter) Speech(ctx context.Context, client *http.Client, p Provider, req SpeechRequest) (*AudioResponse, error) {
	endpoint := speechEndpoint(p.BaseURL)
	body := make(map[string]json.RawMessage, len(req.Fields)+1)
	for key, raw := range req.Fields {
		if key == "model" {
			continue
		}
		body[key] = raw
	}
	model, err := json.Marshal(req.Model)
	if err != nil {
		return nil, &Error{Kind: ErrorInvalidRequest, Message: "Could not encode the request.", cause: err}
	}
	body["model"] = model
	response, err := postJSON(ctx, client, p, endpoint, body)
	if err != nil {
		return nil, err
	}
	result, err := audioResponse(p, endpoint, response, isSpeechResponseType)
	if err != nil {
		return nil, err
	}
	return requireSpeechByte(result, response.StatusCode)
}

// requireSpeechByte confirms a speech answer carries audio before the handler
// commits a 200 and bills the request. A 200 with an empty body, an unknown
// length that ends before its first byte, or a failed first read is a failed
// synthesis. The peeked byte is put back in front of the provider stream, which
// remains responsible for Close. Transcriptions are not held to this rule: a
// silent recording may legitimately produce an empty transcript.
func requireSpeechByte(result *AudioResponse, status int) (*AudioResponse, error) {
	var first [1]byte
	n, err := result.Body.Read(first[:])
	for n == 0 && err == nil {
		n, err = result.Body.Read(first[:])
	}
	if n == 0 || (err != nil && !errors.Is(err, io.EOF)) {
		_ = result.Body.Close()
		if n == 0 && errors.Is(err, io.EOF) {
			return nil, &Error{
				Kind:    ErrorUpstream,
				Status:  status,
				Message: "The provider returned an empty speech response.",
			}
		}
		return nil, unreadable(err, "The provider returned a speech response we could not read.")
	}
	body := result.Body
	result.Body = prefixedReadCloser{
		Reader: io.MultiReader(bytes.NewReader(first[:]), body),
		Closer: body,
	}
	return result, nil
}

// prefixedReadCloser puts consumed bytes back in front of a stream while
// leaving Close on the stream that opened it.
type prefixedReadCloser struct {
	io.Reader
	io.Closer
}

// Transcribe forwards a multipart transcription form, keeping the caller's
// file bytes, filename, part type and extra fields while replacing the model.
func (openAIAdapter) Transcribe(ctx context.Context, client *http.Client, p Provider, req TranscriptionRequest) (*AudioResponse, error) {
	endpoint := transcriptionsEndpoint(p.BaseURL)
	contentType, encoded, err := transcriptionForm(req)
	if err != nil {
		return nil, err
	}
	response, err := post(ctx, client, p, endpoint, contentType, encoded)
	if err != nil {
		return nil, err
	}
	return audioResponse(p, endpoint, response, isTranscriptionResponseType)
}

// isSpeechResponseType accepts audio bytes and the generic binary type some
// compatible servers send instead. Text, HTML and JSON are refused: a login
// page or error envelope must never be relayed and billed as speech.
func isSpeechResponseType(mediaType string) bool {
	return strings.HasPrefix(mediaType, "audio/") || mediaType == "application/octet-stream"
}

// isTranscriptionResponseType accepts JSON and the textual transcript formats
// OpenAI's transcription endpoint can return (plain text, SRT and VTT labels),
// while still refusing HTML pages and non-text bodies.
func isTranscriptionResponseType(mediaType string) bool {
	if mediaType == "application/json" || mediaType == "application/x-subrip" || mediaType == "application/srt" {
		return true
	}
	return strings.HasPrefix(mediaType, "text/") && mediaType != "text/html"
}

// audioResponse keeps the provider's answer from being relayed and billed
// without checking what it is: only HTTP 200 with the endpoint's expected media
// type, and only an identity content encoding, is an answer. The adapter asks
// for identity and the transport does not decompress for it, so a compressed
// body would reach the caller as unreadable bytes while its Content-Encoding is
// dropped. Any other status is classified as an upstream failure, and any
// other successful status, content type or encoding is an upstream error so
// the caller gets a neutral envelope instead of provider content.
func audioResponse(p Provider, endpoint string, response *http.Response, accept func(string) bool) (*AudioResponse, error) {
	if response.StatusCode != http.StatusOK {
		defer response.Body.Close()
		if response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices {
			return nil, &Error{Kind: ErrorUpstream, Status: response.StatusCode,
				Message: fmt.Sprintf("The provider answered HTTP %d instead of 200.", response.StatusCode)}
		}
		return nil, classifyHTTP(p, endpoint, response.StatusCode,
			response.Header.Get("Retry-After"), readErrorBody(response), false)
	}
	if !identityEncodingOnly(response.Header) {
		_ = response.Body.Close()
		return nil, &Error{Kind: ErrorUpstream, Status: response.StatusCode,
			Message: "The provider returned a compressed audio response this server will not accept."}
	}
	contentType := response.Header.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || !accept(mediaType) {
		_ = response.Body.Close()
		return nil, &Error{Kind: ErrorUpstream, Status: response.StatusCode,
			Message: fmt.Sprintf("The provider answered with an unexpected content type %q.", contentType)}
	}
	if mediaType == "application/json" {
		payload, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if readErr != nil {
			return nil, unreadable(readErr, "The provider returned a transcription response we could not read.")
		}
		if invalid := validateTranscriptionJSON(payload); invalid != nil {
			return nil, invalid
		}
		// Re-wrap the bytes already read so callers still receive the provider's
		// JSON verbatim (verbose_json and any future fields included).
		response.Body = io.NopCloser(bytes.NewReader(payload))
	}
	return &AudioResponse{ContentType: contentType, Body: response.Body}, nil
}

// validateTranscriptionJSON treats a valid JSON object carrying a non-null
// top-level error as an upstream failure: some compatible gateways answer 200
// with an error envelope, and relaying it would leak provider diagnostics and
// bill a failed transcription. A body that is not a JSON object despite an
// application/json content type is unreadable rather than passed through.
func validateTranscriptionJSON(payload []byte) *Error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(payload, &object); err != nil || object == nil {
		return &Error{Kind: ErrorUpstream, Message: "The provider returned a transcription response we could not read."}
	}
	if raw, present := object["error"]; present {
		value := bytes.TrimSpace(raw)
		if len(value) > 0 && !bytes.Equal(value, []byte("null")) {
			return &Error{Kind: ErrorUpstream, Message: "The provider returned an error."}
		}
	}
	return nil
}

// identityEncodingOnly reports whether Content-Encoding is absent or exactly
// the single identity token, case-insensitively. A list such as "identity,
// gzip" still carries a coding this server will not decode, so it is refused.
func identityEncodingOnly(header http.Header) bool {
	var encodings []string
	for _, raw := range header.Values("Content-Encoding") {
		for _, token := range strings.Split(raw, ",") {
			if trimmed := strings.TrimSpace(token); trimmed != "" {
				encodings = append(encodings, strings.ToLower(trimmed))
			}
		}
	}
	if len(encodings) == 0 {
		return true
	}
	return len(encodings) == 1 && encodings[0] == "identity"
}

// RFC 7578 expects the part's filename in a plain quoted parameter. mime.
// FormatMediaType moves non-ASCII names into filename*= alone, which strict
// upstreams ignore and then lose the extension; keep filename= present with
// raw UTF-8 and escape quotes/backslashes while dropping line breaks so a
// filename cannot split the part header.
var formDispositionEscaper = strings.NewReplacer("\\", "\\\\", `"`, `\"`, "\r", "", "\n", "")

func formDisposition(name, filename string) string {
	return fmt.Sprintf(`form-data; name="%s"; filename="%s"`,
		formDispositionEscaper.Replace(name), formDispositionEscaper.Replace(filename))
}

func transcriptionForm(req TranscriptionRequest) (string, []byte, error) {
	var buffer bytes.Buffer
	form := multipart.NewWriter(&buffer)
	encodeErr := func(err error) (string, []byte, error) {
		return "", nil, &Error{Kind: ErrorInvalidRequest, Message: "Could not encode the request.", cause: err}
	}
	if err := form.WriteField("model", req.Model); err != nil {
		return encodeErr(err)
	}
	for _, field := range req.Fields {
		if field.Name == "" || field.Name == "model" || field.Name == "file" {
			continue
		}
		if err := form.WriteField(field.Name, field.Value); err != nil {
			return encodeErr(err)
		}
	}
	fieldName := req.File.FieldName
	if fieldName == "" {
		fieldName = "file"
	}
	headers := make(textproto.MIMEHeader)
	headers.Set("Content-Disposition", formDisposition(fieldName, req.File.Filename))
	contentType := req.File.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	headers.Set("Content-Type", contentType)
	part, err := form.CreatePart(headers)
	if err != nil {
		return encodeErr(err)
	}
	if _, err := part.Write(req.File.Data); err != nil {
		return encodeErr(err)
	}
	if err := form.Close(); err != nil {
		return encodeErr(err)
	}
	return form.FormDataContentType(), buffer.Bytes(), nil
}

// imageEditForm encodes an edit request the way that endpoint takes it:
// multipart, with the pictures as file parts.
//
// Deliberately without `response_format`: the current image models reject the
// parameter on this endpoint and answer with bytes anyway, and the older ones
// that do accept it default to a link — which the caller takes delivery of in
// either case. Sending it would fail the request that needs it least.
func imageEditForm(req ImageRequest, images []ImagePart) (string, []byte, error) {
	var buffer bytes.Buffer
	form := multipart.NewWriter(&buffer)

	fields := [][2]string{
		{"model", req.Model},
		{"prompt", req.Prompt},
		{"size", req.Size},
		{"quality", req.Quality},
	}
	if req.N > 0 {
		fields = append(fields, [2]string{"n", strconv.Itoa(req.N)})
	}
	for _, field := range fields {
		if field[1] == "" {
			continue
		}
		if err := form.WriteField(field[0], field[1]); err != nil {
			return "", nil, &Error{Kind: ErrorInvalidRequest, Message: "Could not encode the request.", cause: err}
		}
	}

	for i, img := range images {
		mime := img.Mime
		if mime == "" {
			mime = "image/png"
		}
		headers := make(textproto.MIMEHeader)
		filename := "image" + imageExtension(mime)
		if len(images) > 1 {
			filename = fmt.Sprintf("image%d%s", i+1, imageExtension(mime))
		}
		headers.Set("Content-Disposition",
			fmt.Sprintf(`form-data; name="image"; filename="%s"`, filename))
		// The part's own type, rather than the octet-stream a plain file part
		// would carry: providers that sniff the upload by media type refuse the
		// generic one outright.
		headers.Set("Content-Type", mime)
		part, err := form.CreatePart(headers)
		if err != nil {
			return "", nil, &Error{Kind: ErrorInvalidRequest, Message: "Could not encode the request.", cause: err}
		}
		if _, err := part.Write(img.Data); err != nil {
			return "", nil, &Error{Kind: ErrorInvalidRequest, Message: "Could not encode the request.", cause: err}
		}
	}

	if err := form.Close(); err != nil {
		return "", nil, &Error{Kind: ErrorInvalidRequest, Message: "Could not encode the request.", cause: err}
	}
	return form.FormDataContentType(), buffer.Bytes(), nil
}

// The filename is not decoration: some providers read the extension rather
// than the part's media type to decide what was uploaded.
func imageExtension(mime string) string {
	switch mime {
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ".png"
	}
}

// maxModelPages bounds how far an Anthropic listing is followed. Each page is
// up to 200 models, so this is far beyond any real account; it exists so that
// an endpoint that keeps answering has_more cannot hold the admin catalogue
// open indefinitely.
const maxModelPages = 10

// Both protocols answer a models listing with `{"data": [...]}`, differing
// only in whether entries carry a display name, so one implementation serves
// both. Anthropic pages its listing and says so with has_more and last_id; the
// OpenAI shape has no such fields, so only the Anthropic kind follows the
// cursor.
func listModels(ctx context.Context, client *http.Client, p Provider) ([]RemoteModel, error) {
	first := modelsEndpoint(p.Kind, p.BaseURL)
	endpoint := first
	out := []RemoteModel{}
	for range maxModelPages {
		page, err := listModelsPage(ctx, client, p, endpoint)
		if err != nil {
			return nil, err
		}
		out = append(out, page.models...)
		if p.Kind != KindAnthropic || !page.hasMore || page.lastID == "" {
			break
		}
		// The first page's endpoint already carries a query (limit=200), so
		// the cursor is appended to it rather than starting a new one.
		endpoint = first + "&after_id=" + url.QueryEscape(page.lastID)
	}
	return out, nil
}

// modelsPage is one answer to a models listing and where the next one starts.
type modelsPage struct {
	models  []RemoteModel
	hasMore bool
	lastID  string
}

// listModelsPage fetches one page. It is bounded the way post bounds a
// request: the provider's own timeout applies until its headers arrive, so a
// listing from the admin catalogue cannot outlast the setting the operator
// chose for that provider.
func listModelsPage(ctx context.Context, client *http.Client, p Provider, endpoint string) (modelsPage, error) {
	send, timedOut, done := providerDeadline(ctx, p)

	req, err := http.NewRequestWithContext(send, http.MethodGet, endpoint, nil)
	if err != nil {
		done(nil, err)
		return modelsPage{}, &Error{Kind: ErrorInvalidRequest, Message: "Invalid provider endpoint.", cause: err}
	}
	applyHeaders(req, p)

	response, err := client.Do(req)
	if err != nil {
		done(nil, err)
		if timedOut() {
			return modelsPage{}, providerTimedOut(err)
		}
		return modelsPage{}, networkError(ctx, err)
	}
	response = limitResponse(done(response, nil))
	defer response.Body.Close()

	if response.StatusCode >= 400 {
		return modelsPage{}, classifyHTTP(p, endpoint, response.StatusCode,
			response.Header.Get("Retry-After"), readErrorBody(response), false)
	}

	var payload struct {
		Data []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			DisplayName string `json:"display_name"`
		} `json:"data"`
		Models []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			DisplayName string `json:"display_name"`
		} `json:"models"`
		HasMore bool   `json:"has_more"`
		LastID  string `json:"last_id"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return modelsPage{}, unreadable(err, "The endpoint answered with something other than a model list.")
	}

	entries := payload.Data
	if len(entries) == 0 {
		entries = payload.Models
	}

	page := modelsPage{
		models:  make([]RemoteModel, 0, len(entries)),
		hasMore: payload.HasMore,
		lastID:  payload.LastID,
	}
	for _, entry := range entries {
		id := firstNonEmpty(entry.ID, entry.Name)
		if id == "" {
			continue
		}
		display := entry.DisplayName
		if display == id {
			display = ""
		}
		page.models = append(page.models, RemoteModel{ID: id, DisplayName: display})
	}
	return page, nil
}

// --- shared helpers ----------------------------------------------------------

// toolArguments is the arguments field as the protocols want it: JSON text,
// always parseable. A call with no arguments is a call with `{}` — an empty
// string is not valid JSON, and a client that decodes it fails on a tool the
// model invoked correctly. It serves transcript replay, where a malformed
// argument would make the provider refuse the whole request, and the arguments
// the model produced. The streamed paths and the buffered OpenAI path check
// those with wellFormedArguments and refuse rather than replace them: a call
// cut short at max_tokens would otherwise run its tool with an empty argument
// list.
func toolArguments(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" || !json.Valid([]byte(trimmed)) {
		return "{}"
	}
	return raw
}

// wellFormedArguments reports whether arguments the provider produced can be
// handed on. Empty and null are a call with no arguments. Anything else must be
// an object: a number or an array would reach the caller's tool and fail there,
// which is the case the emulated path refuses too.
func wellFormedArguments(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return true
	}
	return strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed))
}

// malformedArguments ends the turn when the provider's arguments are not JSON,
// which is what a call cut off at max_tokens looks like. It is an upstream
// error, so the caller hears that the turn failed and never that a call was
// made.
func malformedArguments() *Error {
	return &Error{Kind: ErrorUpstream, Message: "The provider sent tool arguments that are not valid JSON."}
}

// schemaOrEmpty is the parameter schema a tool travels with. A tool that
// declared none takes no arguments, which is a schema both protocols accept
// — where a missing `parameters` is refused outright by several servers.
func schemaOrEmpty(schema json.RawMessage) any {
	if len(bytes.TrimSpace(schema)) == 0 {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return schema
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func fallbackContentType(value string) string {
	if trimmed := strings.TrimSpace(value); trimmed != "" {
		return trimmed
	}
	return "no content type"
}

// emitAll replays a non-streamed answer through the sink, so the caller's
// streaming path is the only path and a fallback needs no separate handling
// upstream.
func emitAll(sink Sink, result Result) error {
	if len(result.ThinkingBlocks) > 0 {
		for _, block := range result.ThinkingBlocks {
			if block.Redacted {
				if err := sink(Event{Type: EventRedactedThinking, RedactedData: block.RedactedData}); err != nil {
					return err
				}
				continue
			}
			if block.Thinking != "" {
				if err := sink(Event{Type: EventReasoning, Text: block.Thinking}); err != nil {
					return err
				}
			}
			if block.Signature != "" {
				if err := sink(Event{Type: EventThinkingSignature, Signature: block.Signature}); err != nil {
					return err
				}
			}
		}
	} else if result.Reasoning != "" {
		if err := sink(Event{Type: EventReasoning, Text: result.Reasoning}); err != nil {
			return err
		}
	}
	if result.Text != "" {
		if err := sink(Event{Type: EventDelta, Text: result.Text}); err != nil {
			return err
		}
	}
	for _, call := range result.ToolCalls {
		if err := sink(Event{Type: EventToolCall, ToolCall: call}); err != nil {
			return err
		}
	}
	if result.Usage.HasUsage() {
		if err := sink(Event{Type: EventUsage, Usage: result.Usage}); err != nil {
			return err
		}
	}
	return nil
}

func asAdapterError(err error, target **Error) bool {
	return errors.As(err, target)
}
