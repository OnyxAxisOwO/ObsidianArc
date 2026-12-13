package server

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/conversation"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/wallet"
)

// Item 1: chatService.Authorize must scope conversation history sizing strictly
// to the caller's user_id (no cross-user size oracle) and exclude messages that
// truncate_from_message_id will remove before estimating prompt tokens.
func TestAuthorizeHistoryEstimateIsOwnerScopedAndHonorsTruncation(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	alice := in.register("alice", "a-good-password")
	bob := in.register("bob", "a-good-password")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}))
	t.Cleanup(upstream.Close)

	provider := decode[map[string]any](t, in.do(http.MethodPost, "/api/admin/providers", map[string]any{
		"name": "Chat host", "kind": "openai", "base_url": upstream.URL, "api_key": "sk-test",
	}, admin))["provider"].(map[string]any)["id"].(string)
	created := in.do(http.MethodPost, "/api/admin/models", map[string]any{
		"provider_id": provider, "model_id": "chat-1", "display_name": "Chat 1", "enabled": true,
		"max_output_tokens": 100,
		"pricing_mode":      "per_million", "input_price_per_m": 100.0, "output_price_per_m": 0.0,
	}, admin)
	if created.Code != http.StatusCreated {
		t.Fatalf("create model: %d %s", created.Code, created.Body.String())
	}
	modelID := decode[map[string]any](t, created)["model"].(map[string]any)["id"].(string)

	// Switch default group to wallet_only with allow_all_models so reservations
	// are checked strictly against the caller's wallet balance.
	allowAll := true
	walletOnly := group.BillingWalletOnly
	if _, err := group.NewStore(in.db).Update(t.Context(), nil, storedDefaultGroupID(t, in), group.Update{
		AllowAllModels: &allowAll,
		BillingMode:    &walletOnly,
	}); err != nil {
		t.Fatal(err)
	}

	// Bob owns a massive conversation (~400,000 chars ≈ 100,000 tokens -> $10 input cost).
	convStore := conversation.NewStore(in.db)
	bobConv, err := convStore.Create(t.Context(), nil, bob.userID, conversation.NewConversation{Title: "Bob Huge", ModelID: modelID})
	if err != nil {
		t.Fatal(err)
	}
	hugeText := strings.Repeat("A", 100_000)
	for i := 0; i < 4; i++ {
		if _, err := convStore.Append(t.Context(), nil, conversation.AppendInput{
			ConversationID: bobConv.ID, UserID: bob.userID, Role: conversation.RoleUser, Content: hugeText,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Give Alice $0.05 (50,000 micros): enough for a tiny prompt, far too little for Bob's $10 history.
	if _, _, err := in.server.wallet.Credit(t.Context(), nil, wallet.EntryInput{
		UserID: alice.userID, DeltaMicros: 50_000, Kind: wallet.KindTopUp,
	}); err != nil {
		t.Fatal(err)
	}

	// Alice probes Bob's conversation_id. Because Authorize scopes history by
	// user_id, Bob's messages contribute 0 bytes, Authorize succeeds, and chat
	// returns 404 Not Found rather than leaking Bob's conversation size via 402/429.
	res := in.do(http.MethodPost, "/api/chat", map[string]any{
		"conversation_id": bobConv.ID, "model_id": modelID, "content": "hi", "stream": false,
	}, alice)
	if res.Code != http.StatusNotFound {
		t.Fatalf("cross-user conversation probe status = %d (want 404, never wallet/quota refusal): %s", res.Code, res.Body.String())
	}

	// Now create a huge conversation owned by Alice and rewind from message #1:
	// the truncated huge messages must NOT block Alice's $0.05 wallet!
	aliceConv, err := convStore.Create(t.Context(), nil, alice.userID, conversation.NewConversation{Title: "Alice Rewind", ModelID: modelID})
	if err != nil {
		t.Fatal(err)
	}
	firstMsg, err := convStore.Append(t.Context(), nil, conversation.AppendInput{
		ConversationID: aliceConv.ID, UserID: alice.userID, Role: conversation.RoleUser, Content: hugeText,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := convStore.Append(t.Context(), nil, conversation.AppendInput{
			ConversationID: aliceConv.ID, UserID: alice.userID, Role: conversation.RoleAssistant, Content: hugeText,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Without truncation, Alice's $0.05 wallet cannot cover ~$10 of history -> refused.
	blocked := in.do(http.MethodPost, "/api/chat", map[string]any{
		"conversation_id": aliceConv.ID, "model_id": modelID, "content": "more", "stream": false,
	}, alice)
	if blocked.Code == http.StatusOK {
		t.Fatalf("expected un-truncated huge thread to exceed Alice's $0.05 wallet, got 200")
	}

	// Rewinding from firstMsg removes all 4 huge messages, so the reservation
	// covers only "hi" and succeeds with 200 OK.
	rewound := in.do(http.MethodPost, "/api/chat", map[string]any{
		"conversation_id":          aliceConv.ID,
		"truncate_from_message_id": firstMsg.ID,
		"model_id":                 modelID,
		"content":                  "hi",
		"stream":                   false,
	}, alice)
	if rewound.Code != http.StatusOK || !strings.Contains(rewound.Body.String(), "event: done") {
		t.Fatalf("truncated rewind status = %d, want 200 with done event: %s", rewound.Code, rewound.Body.String())
	}
}

// Item 2: Admin wallet adjustment must reject out-of-range floats and int64s
// instead of overflowing int64 and wrapping negative.
func TestAdminWalletAdjustRejectsInt64Overflow(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	member := in.register("member", "a-good-password")

	badPayloads := []map[string]any{
		{"delta": 1e20, "note": "huge positive"},
		{"delta": -1e20, "note": "huge negative"},
		{"delta": 1e13, "note": "above 1T limit"},
		{"delta": -1e13, "note": "below -1T limit"},
		{"delta_micros": math.MaxInt64, "note": "max int64"},
		{"delta_micros": math.MinInt64, "note": "min int64"},
	}
	for _, body := range badPayloads {
		res := in.do(http.MethodPost, "/api/admin/users/"+member.userID+"/wallet/adjust", body, admin)
		if res.Code != http.StatusBadRequest {
			t.Fatalf("body=%v: status=%d, want 400: %s", body, res.Code, res.Body.String())
		}
	}

	bal, err := in.server.wallet.Balance(t.Context(), nil, member.userID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != 0 {
		t.Fatalf("wallet balance mutated after rejected overflow attempts: %d", bal.BalanceMicros)
	}

	// Valid adjustment still works.
	okRes := in.do(http.MethodPost, "/api/admin/users/"+member.userID+"/wallet/adjust", map[string]any{
		"delta": 12.5, "note": "valid topup",
	}, admin)
	if okRes.Code != http.StatusOK {
		t.Fatalf("valid adjust status=%d: %s", okRes.Code, okRes.Body.String())
	}
	bal, _ = in.server.wallet.Balance(t.Context(), nil, member.userID)
	if bal.BalanceMicros != 12_500_000 {
		t.Fatalf("wallet balance = %d, want 12500000", bal.BalanceMicros)
	}
}

// Item 3: Image generation reservations must use per-picture request cost with
// zero text tokens rather than ReservationEstimateFor (which adds DefaultMaxOutput
// output tokens and output token cost on every picture).
func TestImageReservationUsesPerPictureRequestCostWithoutOutputTokens(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	member := in.register("member", "a-good-password")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			N int `json:"n"`
		}
		_ = json.NewDecoder(r.Body).Decode(&asked)
		if asked.N < 1 {
			asked.N = 1
		}
		var data strings.Builder
		for i := 0; i < asked.N; i++ {
			if i > 0 {
				data.WriteString(",")
			}
			data.WriteString(`{"b64_json":"` + generatedPNGForServerTests + `"}`)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"created":1,"data":[%s]}`, data.String())
	}))
	t.Cleanup(upstream.Close)

	provider := decode[map[string]any](t, in.do(http.MethodPost, "/api/admin/providers", map[string]any{
		"name": "Painter host", "kind": "openai", "base_url": upstream.URL, "api_key": "sk-test-key",
	}, admin))["provider"].(map[string]any)["id"].(string)

	// Per-million model with $0.05 per image AND a high $100/M output text rate.
	// If guard wrongly called ReservationEstimateFor(0,0,0,1), each picture would
	// reserve 4096 tokens + $0.4596 instead of 0 tokens + $0.05!
	created := in.do(http.MethodPost, "/api/admin/models", map[string]any{
		"provider_id": provider, "model_id": "painter-pm", "display_name": "Painter PM", "enabled": true,
		"supports_image_gen": true,
		"pricing_mode":       "per_million",
		"input_price_per_m":  10.0,
		"output_price_per_m": 100.0,
		"request_price":      0.05,
	}, admin)
	if created.Code != http.StatusCreated {
		t.Fatalf("create model: %d %s", created.Code, created.Body.String())
	}
	modelID := decode[map[string]any](t, created)["model"].(map[string]any)["id"].(string)

	allowAll := true
	walletOnly := group.BillingWalletOnly
	if _, err := group.NewStore(in.db).Update(t.Context(), nil, storedDefaultGroupID(t, in), group.Update{
		AllowAllModels: &allowAll,
		BillingMode:    &walletOnly,
	}); err != nil {
		t.Fatal(err)
	}

	// Enforce a tiny TPM ceiling (100 tokens/min, far below DefaultMaxOutput=4096)
	// to prove image calls reserve 0 tokens.
	if res := in.do(http.MethodPut, "/api/admin/quota/policies", map[string]any{
		"scope": "global", "tpm": 100,
	}, admin); res.Code != http.StatusOK {
		t.Fatalf("save TPM policy: %d %s", res.Code, res.Body.String())
	}

	// Fund member with exactly $0.10 (100,000 micros) — enough for 2 images at $0.05 each.
	if _, _, err := in.server.wallet.Credit(t.Context(), nil, wallet.EntryInput{
		UserID: member.userID, DeltaMicros: int64(0.10 * float64(model.MicrosPerUnit)), Kind: wallet.KindTopUp,
	}); err != nil {
		t.Fatal(err)
	}

	// 3 images ($0.15) must be refused against $0.10 wallet.
	tooMany := in.do(http.MethodPost, "/api/images/generate", map[string]any{
		"model_id": modelID, "prompt": "cat", "n": 3,
	}, member)
	if tooMany.Code == http.StatusOK {
		t.Fatalf("3 images ($0.15) succeeded with $0.10 balance")
	}

	// 2 images ($0.10) must succeed (0 tokens against TPM=100, $0.10 against $0.10 wallet).
	okRes := in.do(http.MethodPost, "/api/images/generate", map[string]any{
		"model_id": modelID, "prompt": "cat", "n": 2,
	}, member)
	if okRes.Code != http.StatusOK {
		t.Fatalf("2 images ($0.10) refused with $0.10 balance and TPM=100: %d %s", okRes.Code, okRes.Body.String())
	}

	bal, err := in.server.wallet.Balance(t.Context(), nil, member.userID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != 0 {
		t.Fatalf("wallet balance after 2x $0.05 images = %d, want 0", bal.BalanceMicros)
	}
}
