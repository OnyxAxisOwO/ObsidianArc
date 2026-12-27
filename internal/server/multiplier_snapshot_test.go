package server

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/server/testrequest"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/wallet"
)

// A request's group billing multiplier is fixed when its reservation is
// computed. Editing the group while the turn is in flight must not make the
// settlement charge a different multiplier than the hold covered, which used
// to overdraw a wallet when the multiplier rose.
func TestImageBillingMultiplierChangeInFlightDoesNotOverdrawWallet(t *testing.T) {
	f := newWalletBilling(t, 1)
	f.fund(15000)
	stub := newBlockingStub(t, writeOneImage)
	createImageModel(t, f.in, f.admin, stub.server.URL)

	rec := runWhileBlocked(t, f.in.handler,
		apiRequest(http.MethodPost, "/v1/images/generations", f.token,
			`{"model":"painter","prompt":"a lighthouse","n":1}`),
		stub, func() { f.setMultiplier(3) })
	if rec.Code != http.StatusOK {
		t.Fatalf("image call status = %d: %s", rec.Code, rec.Body.String())
	}

	assertWalletState(t, f.in, f.member.userID, 5000, 0, 10000)
	usage := latestUsageSnapshot(t, f.in, f.member.userID)
	if usage.status != "ok" || usage.costMicros != 10000 || math.Abs(usage.credits-0.01) > 1e-9 {
		t.Fatalf("usage = %+v, want ok / 0.01 credits / 10000 micros", usage)
	}
}

// Legacy pricing bills an image through the model's request weight. The frozen
// multiplier must keep the settlement at the reserved 0.5 credits.
func TestLegacyImageBillingMultiplierChangeInFlight(t *testing.T) {
	f := newWalletBilling(t, 1)
	f.fund(1_000_000)
	stub := newBlockingStub(t, writeOneImage)
	createLegacyImageModel(t, f.in, f.admin, stub.server.URL)

	rec := runWhileBlocked(t, f.in.handler,
		apiRequest(http.MethodPost, "/v1/images/generations", f.token,
			`{"model":"painter","prompt":"a lighthouse","n":1}`),
		stub, func() { f.setMultiplier(3) })
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy image call status = %d: %s", rec.Code, rec.Body.String())
	}

	assertWalletState(t, f.in, f.member.userID, 500000, 0, 500000)
	usage := latestUsageSnapshot(t, f.in, f.member.userID)
	if usage.status != "ok" || usage.costMicros != 500000 || math.Abs(usage.credits-0.5) > 1e-9 {
		t.Fatalf("usage = %+v, want ok / 0.5 credits / 500000 micros", usage)
	}
}

// quota_only charges rolling windows rather than the wallet; the frozen
// multiplier must keep the 5h counter and usage row at the reserved 0.01.
func TestQuotaOnlyImageBillingMultiplierChangeInFlight(t *testing.T) {
	f := newGroupBilling(t, group.BillingQuotaOnly, 1)
	stub := newBlockingStub(t, writeOneImage)
	createImageModel(t, f.in, f.admin, stub.server.URL)

	res := f.in.do(http.MethodPut, "/api/admin/quota/policies", map[string]any{
		"scope": "group", "scope_id": f.groupID,
		"windows": map[string]any{"5h": map[string]any{"enabled": true, "credits": 0.015}},
	}, f.admin)
	if res.Code != http.StatusOK {
		t.Fatalf("save group quota policy: %d %s", res.Code, res.Body.String())
	}

	rec := runWhileBlocked(t, f.in.handler,
		apiRequest(http.MethodPost, "/v1/images/generations", f.token,
			`{"model":"painter","prompt":"a lighthouse","n":1}`),
		stub, func() { f.setMultiplier(3) })
	if rec.Code != http.StatusOK {
		t.Fatalf("quota_only image call status = %d: %s", rec.Code, rec.Body.String())
	}

	usage := latestUsageSnapshot(t, f.in, f.member.userID)
	if usage.status != "ok" || usage.costMicros != 10000 || math.Abs(usage.credits-0.01) > 1e-9 ||
		usage.billingSource != "quota" {
		t.Fatalf("usage = %+v, want ok / 0.01 credits / 10000 micros / quota source", usage)
	}
	var windowCredits float64
	if err := f.in.db.QueryRow(f.in.t.Context(),
		`SELECT COALESCE(SUM(credits), 0) FROM usage_counters WHERE scope_key = ? AND window_kind = '5h'`,
		"u:"+f.member.userID).Scan(&windowCredits); err != nil {
		t.Fatal(err)
	}
	if math.Abs(windowCredits-0.01) > 1e-9 {
		t.Fatalf("5h window credits = %v, want 0.01", windowCredits)
	}
	var holds int
	if err := f.in.db.QueryRow(f.in.t.Context(),
		`SELECT COUNT(*) FROM wallet_holds WHERE user_id = ?`, f.member.userID).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	if holds != 0 {
		t.Fatalf("wallet holds = %d, want 0", holds)
	}
	bal, err := f.in.server.wallet.Balance(f.in.t.Context(), nil, f.member.userID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != 0 || bal.ReservedMicros != 0 || bal.TotalSpent != 0 {
		t.Fatalf("wallet changed under quota_only: %+v", bal)
	}
}

// Lowering the multiplier in flight keeps the multiplier the reservation was
// made under (3x), so the charge still matches the hold.
func TestImageBillingMultiplierDecreaseInFlightKeepsReservedMultiplier(t *testing.T) {
	f := newWalletBilling(t, 3)
	f.fund(50000)
	stub := newBlockingStub(t, writeOneImage)
	createImageModel(t, f.in, f.admin, stub.server.URL)

	rec := runWhileBlocked(t, f.in.handler,
		apiRequest(http.MethodPost, "/v1/images/generations", f.token,
			`{"model":"painter","prompt":"a lighthouse","n":1}`),
		stub, func() { f.setMultiplier(1) })
	if rec.Code != http.StatusOK {
		t.Fatalf("image call status = %d: %s", rec.Code, rec.Body.String())
	}

	assertWalletState(t, f.in, f.member.userID, 20000, 0, 30000)
	usage := latestUsageSnapshot(t, f.in, f.member.userID)
	if usage.status != "ok" || usage.costMicros != 30000 || math.Abs(usage.credits-0.03) > 1e-9 {
		t.Fatalf("usage = %+v, want ok / 0.03 credits / 30000 micros", usage)
	}
}

// The token-billed branch settles through the model's CalculateCost, which
// also takes the group multiplier; it must use the same frozen snapshot.
func TestChatCompletionBillingMultiplierChangeInFlight(t *testing.T) {
	f := newWalletBilling(t, 1)
	f.fund(50000)
	stub := newBlockingStub(t, writeChatCompletion)
	createChatModel(t, f.in, f.admin, stub.server.URL)

	rec := runWhileBlocked(t, f.in.handler,
		apiRequest(http.MethodPost, "/v1/chat/completions", f.token,
			`{"model":"chat-1","messages":[{"role":"user","content":"hi"}]}`),
		stub, func() { f.setMultiplier(3) })
	if rec.Code != http.StatusOK {
		t.Fatalf("chat call status = %d: %s", rec.Code, rec.Body.String())
	}

	assertWalletState(t, f.in, f.member.userID, 49800, 0, 200)
	usage := latestUsageSnapshot(t, f.in, f.member.userID)
	if usage.status != "ok" || usage.costMicros != 200 || math.Abs(usage.credits-0.0002) > 1e-9 ||
		usage.inputTokens != 10 || usage.outputTokens != 5 {
		t.Fatalf("usage = %+v, want ok / 0.0002 credits / 200 micros / 10+5 tokens", usage)
	}

	// A later call with no edit in flight settles at the current group
	// multiplier, so the ordinary path still bills 3x (600 micros).
	normal := f.in.doWithKeyBody(http.MethodPost, "/v1/chat/completions", f.token,
		`{"model":"chat-1","messages":[{"role":"user","content":"hi"}]}`)
	if normal.Code != http.StatusOK {
		t.Fatalf("second chat call status = %d: %s", normal.Code, normal.Body.String())
	}
	assertWalletState(t, f.in, f.member.userID, 49200, 0, 800)
	usage = latestUsageSnapshot(t, f.in, f.member.userID)
	if usage.status != "ok" || usage.costMicros != 600 || math.Abs(usage.credits-0.0006) > 1e-9 {
		t.Fatalf("second usage = %+v, want ok / 0.0006 credits / 600 micros", usage)
	}
}

// The browser chat path reaches settlement through chat.Service.Run, which
// derives its save context from the request; the frozen multiplier must
// survive that context hop too.
func TestBrowserChatBillingMultiplierChangeInFlight(t *testing.T) {
	f := newWalletBilling(t, 1)
	f.fund(50000)
	stub := newBlockingStub(t, writeChatCompletion)
	modelID := createChatModel(t, f.in, f.admin, stub.server.URL)

	request := testrequest.New(t, http.MethodPost, "/api/chat", map[string]any{
		"model_id": modelID, "content": "hi", "stream": false,
	}, f.member.cookie, "", nil)
	rec := runWhileBlocked(t, f.in.handler, request, stub, func() { f.setMultiplier(3) })
	if rec.Code != http.StatusOK {
		t.Fatalf("browser chat status = %d: %s", rec.Code, rec.Body.String())
	}
	assertWalletState(t, f.in, f.member.userID, 49800, 0, 200)
	usage := latestUsageSnapshot(t, f.in, f.member.userID)
	if usage.status != "ok" || usage.costMicros != 200 {
		t.Fatalf("usage = %+v, want ok / 200 micros", usage)
	}
}

// A failed turn still releases its hold for nothing even when the group
// multiplier was edited while it ran.
func TestFailedImageAfterMultiplierChangeChargesNothing(t *testing.T) {
	f := newWalletBilling(t, 1)
	f.fund(50000)
	stub := newBlockingStub(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream failed", http.StatusInternalServerError)
	})
	createImageModel(t, f.in, f.admin, stub.server.URL)

	rec := runWhileBlocked(t, f.in.handler,
		apiRequest(http.MethodPost, "/v1/images/generations", f.token,
			`{"model":"painter","prompt":"a lighthouse","n":1}`),
		stub, func() { f.setMultiplier(3) })
	if rec.Code == http.StatusOK {
		t.Fatalf("failed image call answered 200: %s", rec.Body.String())
	}

	assertWalletState(t, f.in, f.member.userID, 50000, 0, 0)
	usage := latestUsageSnapshot(t, f.in, f.member.userID)
	if usage.status != "error" || usage.costMicros != 0 || usage.credits != 0 {
		t.Fatalf("usage = %+v, want error / 0 credits / 0 micros", usage)
	}
}

type walletBilling struct {
	in      *instance
	admin   *session
	member  *session
	groupID string
	token   string
}

func newWalletBilling(t *testing.T, multiplier float64) *walletBilling {
	t.Helper()
	return newGroupBilling(t, group.BillingWalletOnly, multiplier)
}

func newGroupBilling(t *testing.T, mode group.BillingMode, multiplier float64) *walletBilling {
	t.Helper()
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	member := in.register("member", "a-good-password")
	groupID := storedDefaultGroupID(t, in)
	allowAll := true
	if _, err := group.NewStore(in.db).Update(t.Context(), nil, groupID, group.Update{
		AllowAllModels:    &allowAll,
		BillingMode:       &mode,
		BillingMultiplier: &multiplier,
	}); err != nil {
		t.Fatal(err)
	}
	in.enableAPI(admin)
	return &walletBilling{in: in, admin: admin, member: member, groupID: groupID, token: in.mintKey(member)}
}

func (f *walletBilling) fund(micros int64) {
	f.in.t.Helper()
	if _, _, err := f.in.server.wallet.Credit(f.in.t.Context(), nil, wallet.EntryInput{
		UserID: f.member.userID, DeltaMicros: micros, Kind: wallet.KindTopUp,
	}); err != nil {
		f.in.t.Fatal(err)
	}
}

func (f *walletBilling) setMultiplier(mult float64) {
	f.in.t.Helper()
	res := f.in.do(http.MethodPatch, "/api/admin/groups/"+f.groupID, map[string]any{
		"billing_multiplier": mult,
	}, f.admin)
	if res.Code != http.StatusOK {
		f.in.t.Fatalf("set group multiplier: %d %s", res.Code, res.Body.String())
	}
}

func createProvider(t *testing.T, in *instance, admin *session, upstreamURL string) string {
	t.Helper()
	res := in.do(http.MethodPost, "/api/admin/providers", map[string]any{
		"name": "Stub host", "kind": "openai", "base_url": upstreamURL, "api_key": "sk-test",
	}, admin)
	if res.Code != http.StatusCreated {
		t.Fatalf("create provider: %d %s", res.Code, res.Body.String())
	}
	return decode[map[string]any](t, res)["provider"].(map[string]any)["id"].(string)
}

func createImageModel(t *testing.T, in *instance, admin *session, upstreamURL string) string {
	t.Helper()
	provider := createProvider(t, in, admin, upstreamURL)
	created := in.do(http.MethodPost, "/api/admin/models", map[string]any{
		"provider_id": provider, "model_id": "painter", "display_name": "Painter", "enabled": true,
		"supports_image_gen": true,
		"pricing_mode":       "per_million",
		"request_price":      0.01,
		"price_multiplier":   1.0,
	}, admin)
	if created.Code != http.StatusCreated {
		t.Fatalf("create image model: %d %s", created.Code, created.Body.String())
	}
	return decode[map[string]any](t, created)["model"].(map[string]any)["id"].(string)
}

func createLegacyImageModel(t *testing.T, in *instance, admin *session, upstreamURL string) string {
	t.Helper()
	provider := createProvider(t, in, admin, upstreamURL)
	created := in.do(http.MethodPost, "/api/admin/models", map[string]any{
		"provider_id": provider, "model_id": "painter", "display_name": "Painter", "enabled": true,
		"supports_image_gen": true,
		"pricing_mode":       "legacy",
		"request_weight":     0.5,
		"price_multiplier":   1.0,
	}, admin)
	if created.Code != http.StatusCreated {
		t.Fatalf("create legacy image model: %d %s", created.Code, created.Body.String())
	}
	return decode[map[string]any](t, created)["model"].(map[string]any)["id"].(string)
}

func createChatModel(t *testing.T, in *instance, admin *session, upstreamURL string) string {
	t.Helper()
	provider := createProvider(t, in, admin, upstreamURL)
	created := in.do(http.MethodPost, "/api/admin/models", map[string]any{
		"provider_id": provider, "model_id": "chat-1", "display_name": "Chat 1", "enabled": true,
		"max_output_tokens":  100,
		"pricing_mode":       "per_million",
		"input_price_per_m":  10.0,
		"output_price_per_m": 20.0,
		"price_multiplier":   1.0,
	}, admin)
	if created.Code != http.StatusCreated {
		t.Fatalf("create chat model: %d %s", created.Code, created.Body.String())
	}
	return decode[map[string]any](t, created)["model"].(map[string]any)["id"].(string)
}

func writeOneImage(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"created":1,"data":[{"b64_json":"`+generatedPNGForServerTests+`"}]}`)
}

func writeChatCompletion(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"id":"c1","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
}

type blockingStub struct {
	server      *httptest.Server
	arrived     chan struct{}
	release     chan struct{}
	arrivedOnce sync.Once
	releaseOnce sync.Once
}

func newBlockingStub(t *testing.T, respond func(http.ResponseWriter, *http.Request)) *blockingStub {
	t.Helper()
	stub := &blockingStub{arrived: make(chan struct{}), release: make(chan struct{})}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stub.arrivedOnce.Do(func() { close(stub.arrived) })
		select {
		case <-stub.release:
		case <-r.Context().Done():
			return
		}
		respond(w, r)
	}))
	t.Cleanup(func() {
		stub.unblock()
		stub.server.Close()
	})
	return stub
}

func (s *blockingStub) unblock() {
	s.releaseOnce.Do(func() { close(s.release) })
}

func apiRequest(method, path, token, body string) *http.Request {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	return request
}

func asyncServe(handler http.Handler, request *http.Request) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, request)
		done <- rec
	}()
	return done
}

// runWhileBlocked starts request, waits until the upstream handler holds it,
// runs during (e.g. a group edit), then unblocks the provider and returns the
// response.
func runWhileBlocked(
	t *testing.T, handler http.Handler, request *http.Request,
	stub *blockingStub, during func(),
) *httptest.ResponseRecorder {
	t.Helper()
	done := asyncServe(handler, request)
	select {
	case <-stub.arrived:
	case rec := <-done:
		t.Fatalf("request finished before reaching the upstream: %d %s", rec.Code, rec.Body.String())
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the upstream request")
	}
	defer stub.unblock()
	during()
	stub.unblock()
	select {
	case rec := <-done:
		return rec
	case <-time.After(10 * time.Second):
		t.Fatal("in-flight request did not finish")
		return nil
	}
}

func assertWalletState(t *testing.T, in *instance, userID string, balance, reserved, spent int64) {
	t.Helper()
	bal, err := in.server.wallet.Balance(t.Context(), nil, userID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != balance || bal.ReservedMicros != reserved || bal.TotalSpent != spent {
		t.Fatalf("wallet = %+v, want balance %d / reserved %d / spent %d",
			bal, balance, reserved, spent)
	}
	var holds int
	if err := in.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM wallet_holds WHERE user_id = ?`, userID).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	if holds != 0 {
		t.Fatalf("wallet holds = %d, want 0", holds)
	}
	var ledgerSum int64
	if err := in.db.QueryRow(t.Context(), `SELECT COALESCE(SUM(delta_micros), 0) FROM wallet_ledger WHERE user_id = ?`, userID).Scan(&ledgerSum); err != nil {
		t.Fatal(err)
	}
	if ledgerSum != bal.BalanceMicros {
		t.Fatalf("wallet ledger sum = %d, balance = %d", ledgerSum, bal.BalanceMicros)
	}
}

type usageSnapshot struct {
	credits       float64
	costMicros    int64
	status        string
	billingSource string
	inputTokens   int
	outputTokens  int
}

func latestUsageSnapshot(t *testing.T, in *instance, userID string) usageSnapshot {
	t.Helper()
	var snap usageSnapshot
	err := in.db.QueryRow(t.Context(), `SELECT credits, cost_micros, status, billing_source, input_tokens, output_tokens
		FROM usage_records WHERE user_id = ? ORDER BY started_at DESC, id DESC LIMIT 1`, userID).
		Scan(&snap.credits, &snap.costMicros, &snap.status, &snap.billingSource, &snap.inputTokens, &snap.outputTokens)
	if err != nil {
		t.Fatalf("read usage record: %v", err)
	}
	return snap
}
