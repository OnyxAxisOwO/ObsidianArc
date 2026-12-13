package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestOpenAICacheControlImageOmitsNullAndMarksCarriedImages(t *testing.T) {
	a := openAIAdapter{}
	req := ChatRequest{
		Model: ModelSpec{ModelID: "gpt-4o", SupportsImages: true, SupportsSystem: true},
		Messages: []Message{{
			Role: RoleUser,
			Parts: []Part{
				{Kind: PartText, Text: "cached prefix", CacheControl: &CacheControl{Type: "ephemeral"}},
				{Kind: PartImage, MediaType: "image/png", Data: []byte("png")},
			},
		}},
	}
	body, carried := a.buildBody(Provider{Kind: KindOpenAI}, req)
	if !carried {
		t.Fatal("carriedImages = false, want true")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"cache_control":null`) {
		t.Fatalf("emitted literal null cache_control on image part: %s", raw)
	}
}

func TestOpenAIMaxCompletionTokensAndExtraDelete(t *testing.T) {
	a := openAIAdapter{}
	temp := 0.7
	for _, tc := range []struct {
		modelID string
		wantKey string
		dropKey string
	}{
		{"gpt-5", "max_completion_tokens", "max_tokens"},
		{"openai/o3-mini", "max_completion_tokens", "max_tokens"},
		{"o1", "max_completion_tokens", "max_tokens"},
		{"gpt-4o", "max_tokens", "max_completion_tokens"},
	} {
		body, _ := a.buildBody(Provider{Kind: KindOpenAI}, ChatRequest{
			Model:       ModelSpec{ModelID: tc.modelID},
			Messages:    []Message{{Role: RoleUser, Parts: []Part{{Kind: PartText, Text: "hi"}}}},
			MaxTokens:   1024,
			Temperature: &temp,
			Extra:       map[string]any{"temperature": nil},
		})
		if body[tc.wantKey] != 1024 {
			t.Errorf("%s: %s = %v, want 1024", tc.modelID, tc.wantKey, body[tc.wantKey])
		}
		if _, exists := body[tc.dropKey]; exists {
			t.Errorf("%s: unexpected %s present", tc.modelID, tc.dropKey)
		}
		if _, exists := body["temperature"]; exists {
			t.Errorf("%s: Extra nil failed to delete temperature", tc.modelID)
		}
	}
}

func TestOpenAIUsageCacheAliasesAndMergePreservesCacheCounts(t *testing.T) {
	// Additive proxy dialect with top-level cache_read_input_tokens / cache_creation_input_tokens
	raw := `{"prompt_tokens":100,"completion_tokens":50,"cache_read_input_tokens":700,"cache_creation_input_tokens":200}`
	var u openAIUsage
	if err := json.Unmarshal([]byte(raw), &u); err != nil {
		t.Fatal(err)
	}
	got := u.toUsage()
	if got.InputTokens != 1000 || got.CacheReadTokens != 700 || got.CacheCreationTokens != 200 || got.OutputTokens != 50 {
		t.Fatalf("additive proxy usage = %+v", got)
	}

	// Merging a subsequent chunk that reports input totals without cache detail must not wipe cache counts.
	merged := got.Merge(Usage{InputTokens: 1000, OutputTokens: 60, inputReported: true, outputReported: true})
	if merged.CacheReadTokens != 700 || merged.CacheCreationTokens != 200 || merged.OutputTokens != 60 {
		t.Fatalf("merged clobbered cache counts: %+v", merged)
	}

	// prompt_tokens_details.cache_creation_tokens alias
	var u2 openAIUsage
	if err := json.Unmarshal([]byte(`{"prompt_tokens":500,"completion_tokens":10,"prompt_tokens_details":{"cached_tokens":100,"cache_creation_tokens":250}}`), &u2); err != nil {
		t.Fatal(err)
	}
	got2 := u2.toUsage()
	if got2.CacheReadTokens != 100 || got2.CacheCreationTokens != 250 || got2.InputTokens != 500 {
		t.Fatalf("details alias usage = %+v", got2)
	}

	// input_tokens_details alias (Responses-style proxy)
	var u3 openAIUsage
	if err := json.Unmarshal([]byte(`{"prompt_tokens":400,"completion_tokens":20,"input_tokens_details":{"cached_tokens":300,"cache_write_tokens":50}}`), &u3); err != nil {
		t.Fatal(err)
	}
	got3 := u3.toUsage()
	if got3.CacheReadTokens != 300 || got3.CacheCreationTokens != 50 || got3.InputTokens != 400 {
		t.Fatalf("input_tokens_details usage = %+v", got3)
	}

	// Gemini OpenAI-compat cached_content_token_count
	var u4 openAIUsage
	if err := json.Unmarshal([]byte(`{"prompt_tokens":600,"completion_tokens":30,"cached_content_token_count":450}`), &u4); err != nil {
		t.Fatal(err)
	}
	got4 := u4.toUsage()
	if got4.CacheReadTokens != 450 || got4.InputTokens != 600 {
		t.Fatalf("gemini cached_content_token_count usage = %+v", got4)
	}

	// Additive proxy where prompt_tokens >= cached+write, identified via total_tokens
	var u5 openAIUsage
	if err := json.Unmarshal([]byte(`{"prompt_tokens":2000,"completion_tokens":100,"cache_read_input_tokens":1000,"cache_creation_input_tokens":500,"total_tokens":3600}`), &u5); err != nil {
		t.Fatal(err)
	}
	got5 := u5.toUsage()
	if got5.InputTokens != 3500 || got5.CacheReadTokens != 1000 || got5.CacheCreationTokens != 500 {
		t.Fatalf("additive total_tokens usage = %+v", got5)
	}
}

func TestAnthropicExtendedCacheTTLAndCacheControlBranch(t *testing.T) {
	req := ChatRequest{
		Model: ModelSpec{ModelID: "claude-sonnet-4", SupportsImages: true, SupportsSystem: true},
		SystemParts: []Part{
			{Kind: PartText, Text: "system", CacheControl: &CacheControl{Type: "ephemeral", TTL: "1h"}},
		},
		Messages: []Message{{
			Role: RoleUser,
			Parts: []Part{
				{Kind: PartText, Text: ""},
				{Kind: PartText, Text: "hello", CacheControl: &CacheControl{Type: "ephemeral"}},
				{Kind: PartImage, MediaType: "image/png", Data: []byte("img")},
				{Kind: PartToolCall, ToolName: ""},
				{Kind: PartToolResult, ToolCallID: ""},
			},
		}},
	}
	if !requestUsesExtendedCacheTTL(req) {
		t.Fatal("requestUsesExtendedCacheTTL = false, want true for 1h system part")
	}
	a := anthropicAdapter{}
	msgs, carried := a.buildMessages(req)
	if !carried {
		t.Fatal("carriedImages = false in hasCacheControl branch, want true")
	}
	if len(msgs) != 1 {
		t.Fatalf("len(msgs) = %d, want 1", len(msgs))
	}
	blocks, _ := msgs[0].Content.([]any)
	if len(blocks) != 2 {
		t.Fatalf("blocks = %#v, want 2 (non-empty text + image; empty text/tool skipped)", blocks)
	}
}

func TestAnthropicSignedThinkingRoundTripAndStreamSignature(t *testing.T) {
	a := anthropicAdapter{}

	// 1. Stream with thinking_delta, signature_delta, redacted_thinking, and text_delta.
	ssePayload := strings.Join([]string{
		`data: {"type":"message_start","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":40,"cache_creation_input_tokens":20,"cache_creation":{"ephemeral_5m_input_tokens":15,"ephemeral_1h_input_tokens":5}}}}`,
		``,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		``,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"step 1"}}`,
		``,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig_part_1"}}`,
		``,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"_part_2"}}`,
		``,
		`data: {"type":"content_block_stop","index":0}`,
		``,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"enc_blob"}}`,
		``,
		`data: {"type":"content_block_stop","index":1}`,
		``,
		`data: {"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`,
		``,
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"answer"}}`,
		``,
		`data: {"type":"content_block_stop","index":2}`,
		``,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":12}}`,
		``,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(bytes.NewBufferString(ssePayload)),
	}
	var gotSig, gotRedacted string
	res, err := a.readStream(context.Background(), resp, func(e Event) error {
		switch e.Type {
		case EventThinkingSignature:
			gotSig += e.Signature
		case EventRedactedThinking:
			gotRedacted = e.RedactedData
		}
		return nil
	}, "secret")
	if err != nil {
		t.Fatalf("readStream: %v", err)
	}
	if gotSig != "sig_part_1_part_2" || gotRedacted != "enc_blob" {
		t.Fatalf("stream events: sig=%q redacted=%q", gotSig, gotRedacted)
	}
	if len(res.ThinkingBlocks) != 2 || res.ThinkingBlocks[0].Signature != "sig_part_1_part_2" || !res.ThinkingBlocks[1].Redacted || res.ThinkingBlocks[1].RedactedData != "enc_blob" {
		t.Fatalf("ThinkingBlocks = %+v", res.ThinkingBlocks)
	}
	if res.Usage.CacheCreation5mTokens != 15 || res.Usage.CacheCreation1hTokens != 5 || res.Usage.CacheReadTokens != 40 || res.Usage.InputTokens != 70 {
		t.Fatalf("Usage = %+v", res.Usage)
	}

	// 2. Replaying signed thinking on a tool continuation keeps thinking enabled.
	signedContinuation := ChatRequest{
		Model:     ModelSpec{ModelID: "claude-sonnet-4", SupportsReasoning: true, MaxOutputTokens: 8192},
		Reasoning: Reasoning{Enabled: true, Budget: 2048},
		Messages: []Message{
			{Role: RoleUser, Parts: []Part{{Kind: PartText, Text: "read main.go"}}},
			{Role: RoleAssistant, Parts: []Part{
				{Kind: PartThinking, Text: "step 1", Signature: "sig_part_1_part_2"},
				{Kind: PartToolCall, ToolCallID: "t1", ToolName: "read_file", ToolArgs: `{"path":"main.go"}`},
			}},
			{Role: RoleTool, Parts: []Part{{Kind: PartToolResult, ToolCallID: "t1", Text: "package main"}}},
		},
	}
	body, _ := a.buildBody(Provider{Kind: KindAnthropic}, signedContinuation)
	if _, ok := body["thinking"]; !ok {
		t.Fatalf("signed tool continuation dropped thinking: %v", body)
	}
}

type blockingReadCloser struct {
	mu     sync.Mutex
	closed bool
	ch     chan struct{}
}

func (b *blockingReadCloser) Read(p []byte) (int, error) {
	<-b.ch
	return 0, io.EOF
}

func (b *blockingReadCloser) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.closed {
		b.closed = true
		close(b.ch)
	}
	return nil
}

func TestIdleBodyTimeoutAndCloseRaceFree(t *testing.T) {
	rc := &blockingReadCloser{ch: make(chan struct{})}
	ib := &idleBody{rc: rc, timeout: 15 * time.Millisecond}
	buf := make([]byte, 16)
	_, err := ib.Read(buf)
	if err == nil || !strings.Contains(err.Error(), "idle") {
		t.Fatalf("Read err = %v, want idle timeout", err)
	}
	if err := ib.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
