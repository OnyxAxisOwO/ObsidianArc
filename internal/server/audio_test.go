package server

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/wallet"
)

type audioStub struct {
	server *httptest.Server

	mu              sync.Mutex
	status          int
	contentType     string
	contentEncoding string
	body            string
	truncate        bool
	chunkedEmpty    bool
	paths           []string
}

func newAudioStub(t *testing.T) *audioStub {
	t.Helper()
	stub := &audioStub{status: http.StatusOK, contentType: "audio/mpeg", body: "audio-bytes"}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = raw
		stub.mu.Lock()
		status, contentType, contentEncoding, body, truncate, chunkedEmpty := stub.status, stub.contentType, stub.contentEncoding, stub.body, stub.truncate, stub.chunkedEmpty
		stub.paths = append(stub.paths, r.URL.Path)
		stub.mu.Unlock()
		w.Header().Set("Content-Type", contentType)
		if contentEncoding != "" {
			w.Header().Set("Content-Encoding", contentEncoding)
		}
		if truncate {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)+64))
		}
		w.WriteHeader(status)
		if chunkedEmpty {
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(stub.server.Close)
	return stub
}

func (s *audioStub) reply(status int, contentType, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.contentType, s.contentEncoding, s.body, s.truncate, s.chunkedEmpty = status, contentType, "", body, false, false
}

func (s *audioStub) replyEncoded(status int, contentType, encoding, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.contentType, s.contentEncoding, s.body, s.truncate, s.chunkedEmpty = status, contentType, encoding, body, false, false
}

func (s *audioStub) truncateReply(status int, contentType, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.contentType, s.contentEncoding, s.body, s.truncate, s.chunkedEmpty = status, contentType, "", body, true, false
}

func (s *audioStub) chunkedEmptyReply(status int, contentType string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.contentType, s.contentEncoding, s.body, s.truncate, s.chunkedEmpty = status, contentType, "", "", false, true
}

func (s *audioStub) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.paths)
}

func (s *audioStub) seenPaths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

func createAudioProvider(t *testing.T, in *instance, admin *session, upstream *audioStub) string {
	t.Helper()
	response := in.do(http.MethodPost, "/api/admin/providers", map[string]any{
		"name": "Audio host", "kind": "openai", "base_url": upstream.server.URL + "/v1", "api_key": "sk-test-key",
	}, admin)
	if response.Code != http.StatusCreated {
		t.Fatalf("create provider: %d %s", response.Code, response.Body.String())
	}
	return decode[map[string]any](t, response)["provider"].(map[string]any)["id"].(string)
}

func createAudioModel(t *testing.T, in *instance, admin *session, providerID string, body map[string]any) string {
	t.Helper()
	payload := map[string]any{
		"provider_id": providerID, "model_id": "tts-1", "display_name": "Voice Model", "enabled": true,
		"supports_tts": true, "request_price": 0.05, "price_multiplier": 2.0,
		"pricing_mode": "per_million", "input_price_per_m": 100.0, "output_price_per_m": 100.0,
	}
	for key, value := range body {
		payload[key] = value
	}
	created := in.do(http.MethodPost, "/api/admin/models", payload, admin)
	if created.Code != http.StatusCreated {
		t.Fatalf("create model: %d %s", created.Code, created.Body.String())
	}
	return decode[map[string]any](t, created)["model"].(map[string]any)["id"].(string)
}

func grantDefaultGroupBilling(t *testing.T, in *instance, mode group.BillingMode, multiplier float64) {
	t.Helper()
	allowAll := true
	if _, err := group.NewStore(in.db).Update(t.Context(), nil, storedDefaultGroupID(t, in), group.Update{
		AllowAllModels: &allowAll, BillingMode: &mode, BillingMultiplier: &multiplier,
	}); err != nil {
		t.Fatal(err)
	}
}

func grantDefaultGroupWallet(t *testing.T, in *instance, multiplier float64) {
	t.Helper()
	grantDefaultGroupBilling(t, in, group.BillingWalletOnly, multiplier)
}

func fundWallet(t *testing.T, in *instance, userID string, micros int64) {
	t.Helper()
	if _, _, err := in.server.wallet.Credit(t.Context(), nil, wallet.EntryInput{
		UserID: userID, DeltaMicros: micros, Kind: wallet.KindTopUp,
	}); err != nil {
		t.Fatal(err)
	}
}

func postAudioMultipart(t *testing.T, in *instance, path, token, modelName string, fileBytes []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	_ = writer.WriteField("model", modelName)
	_ = writer.WriteField("language", "en")
	_ = writer.WriteField("response_format", "json")
	part, err := writer.CreateFormFile("file", "clip.wav")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(fileBytes)
	_ = writer.Close()
	request := httptest.NewRequest(http.MethodPost, path, &body)
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	recorder := httptest.NewRecorder()
	in.handler.ServeHTTP(recorder, request)
	return recorder
}

// The admin model API accepts and returns both audio capabilities, and an edit
// changes only the one named.
func TestAudioCapabilitiesThroughAdminModelAPI(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	upstream := newAudioStub(t)
	provider := createAudioProvider(t, in, admin, upstream)

	created := in.do(http.MethodPost, "/api/admin/models", map[string]any{
		"provider_id": provider, "model_id": "tts-1", "display_name": "Voice Model", "enabled": true,
		"supports_tts": true, "supports_asr": true,
	}, admin)
	if created.Code != http.StatusCreated {
		t.Fatalf("create model: %d %s", created.Code, created.Body.String())
	}
	modelID := decode[map[string]any](t, created)["model"].(map[string]any)["id"].(string)
	check := func(label string, payload map[string]any) {
		record := payload["model"].(map[string]any)
		if record["supports_tts"] != true || record["supports_asr"] != true {
			t.Errorf("%s: supports_tts=%v supports_asr=%v, want both true",
				label, record["supports_tts"], record["supports_asr"])
		}
	}
	check("create", decode[map[string]any](t, created))

	public := decode[map[string]any](t, in.do(http.MethodGet, "/api/models", nil, admin))
	for _, raw := range public["models"].([]any) {
		record := raw.(map[string]any)
		if record["id"] == modelID {
			if record["supports_tts"] != true || record["supports_asr"] != true {
				t.Errorf("/api/models: supports_tts=%v supports_asr=%v, want both true",
					record["supports_tts"], record["supports_asr"])
			}
		}
	}

	listed := decode[map[string]any](t, in.do(http.MethodGet, "/api/admin/models", nil, admin))
	for _, raw := range listed["models"].([]any) {
		record := raw.(map[string]any)
		if record["id"] == modelID {
			if record["supports_tts"] != true || record["supports_asr"] != true {
				t.Errorf("list: supports_tts=%v supports_asr=%v, want both true",
					record["supports_tts"], record["supports_asr"])
			}
		}
	}

	patched := in.do(http.MethodPatch, "/api/admin/models/"+modelID, map[string]any{
		"supports_tts": false,
	}, admin)
	if patched.Code != http.StatusOK {
		t.Fatalf("patch model: %d %s", patched.Code, patched.Body.String())
	}
	after := decode[map[string]any](t, patched)["model"].(map[string]any)
	if after["supports_tts"] != false || after["supports_asr"] != true {
		t.Errorf("patch: supports_tts=%v supports_asr=%v, want tts false asr true",
			after["supports_tts"], after["supports_asr"])
	}
}

// Two sequential audio calls must each settle exactly one per-request charge
// and leave no wallet hold behind. The tiny TPM ceiling proves the reservation
// does not include the default 4096-token output estimate of a text turn.
func TestAudioSpeechBillsPerRequestThroughWallet(t *testing.T) {
	for _, tc := range []struct {
		name       string
		multiplier float64
		wantMicros int64
		wantCredit float64
	}{
		{"group multiplier 0.5", 0.5, 50_000, 0.05},
		{"group multiplier 1", 1, 100_000, 0.1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := newInstance(t)
			admin := in.register("founder", "a-good-password")
			member := in.register("member", "a-good-password")
			upstream := newAudioStub(t)
			provider := createAudioProvider(t, in, admin, upstream)
			modelID := createAudioModel(t, in, admin, provider, map[string]any{"supports_tts": true})
			grantDefaultGroupWallet(t, in, tc.multiplier)
			in.enableAPI(admin)
			token := in.mintKey(member)
			fundWallet(t, in, member.userID, 1_000_000)

			if res := in.do(http.MethodPut, "/api/admin/quota/policies", map[string]any{
				"scope": "global", "tpm": 100,
			}, admin); res.Code != http.StatusOK {
				t.Fatalf("save TPM policy: %d %s", res.Code, res.Body.String())
			}

			for call := 1; call <= 2; call++ {
				res := in.doWithKeyBody(http.MethodPost, "/v1/audio/speech", token,
					`{"model":"Voice Model","input":"hello there","voice":"alloy"}`)
				if res.Code != http.StatusOK {
					t.Fatalf("call %d: %d %s", call, res.Code, res.Body.String())
				}
				if got := res.Header().Get("Content-Type"); got != "audio/mpeg" {
					t.Errorf("call %d Content-Type = %q, want audio/mpeg", call, got)
				}
				if res.Body.String() != "audio-bytes" {
					t.Errorf("call %d body = %q, want audio bytes", call, res.Body.String())
				}
			}
			if got := upstream.calls(); got != 2 {
				t.Errorf("upstream calls = %d, want 2", got)
			}
			for _, path := range upstream.seenPaths() {
				if path != "/v1/audio/speech" {
					t.Errorf("upstream path = %q, want /v1/audio/speech", path)
				}
			}

			bal, err := in.server.wallet.Balance(t.Context(), nil, member.userID)
			if err != nil {
				t.Fatal(err)
			}
			if want := int64(1_000_000) - 2*tc.wantMicros; bal.BalanceMicros != want {
				t.Errorf("wallet balance = %d micros, want %d after exactly two calls", bal.BalanceMicros, want)
			}
			if bal.ReservedMicros != 0 {
				t.Errorf("wallet reserved = %d micros, want 0", bal.ReservedMicros)
			}
			var holds int
			if err := in.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM wallet_holds WHERE user_id = ?`, member.userID).Scan(&holds); err != nil {
				t.Fatal(err)
			}
			if holds != 0 {
				t.Errorf("wallet_holds rows = %d, want 0", holds)
			}

			rows, err := in.db.Query(t.Context(),
				`SELECT model_id, model_name, credits, cost_micros, status, error_code, billing_source
				 FROM usage_records WHERE user_id = ? ORDER BY started_at, id`, member.userID)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			count := 0
			for rows.Next() {
				var (
					gotModelID, gotModelName, status, errorCode, billingSource string
					credits                                                    float64
					costMicros                                                 int64
				)
				if err := rows.Scan(&gotModelID, &gotModelName, &credits, &costMicros, &status, &errorCode, &billingSource); err != nil {
					t.Fatal(err)
				}
				count++
				if gotModelID != modelID {
					t.Errorf("row %d model_id = %q, want %q", count, gotModelID, modelID)
				}
				if gotModelName != "Voice Model" {
					t.Errorf("row %d model_name = %q, want Voice Model", count, gotModelName)
				}
				if math.Abs(credits-tc.wantCredit) > 1e-9 {
					t.Errorf("row %d credits = %v, want %v", count, credits, tc.wantCredit)
				}
				if costMicros != tc.wantMicros {
					t.Errorf("row %d cost_micros = %d, want %d", count, costMicros, tc.wantMicros)
				}
				if status != "ok" || errorCode != "" {
					t.Errorf("row %d status=%q error_code=%q, want ok/empty", count, status, errorCode)
				}
				if billingSource != "wallet" {
					t.Errorf("row %d billing_source = %q, want wallet", count, billingSource)
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if count != 2 {
				t.Errorf("usage_records rows = %d, want 2", count)
			}
		})
	}
}

// A failed provider call returns an OpenAI envelope without upstream text,
// leaves the wallet untouched, drops its hold, and does not wedge the next call.
func TestAudioUpstreamFailureReleasesHoldAndDoesNotCharge(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	member := in.register("member", "a-good-password")
	upstream := newAudioStub(t)
	provider := createAudioProvider(t, in, admin, upstream)
	createAudioModel(t, in, admin, provider, map[string]any{"supports_tts": true, "supports_asr": true})
	grantDefaultGroupWallet(t, in, 1)
	in.enableAPI(admin)
	token := in.mintKey(member)
	fundWallet(t, in, member.userID, 1_000_000)

	upstream.reply(http.StatusInternalServerError, "application/json",
		`{"error":{"message":"secret upstream host https://internal.example"}}`)
	failed := in.doWithKeyBody(http.MethodPost, "/v1/audio/speech", token,
		`{"model":"Voice Model","input":"hello"}`)
	if failed.Code != http.StatusBadGateway {
		t.Fatalf("failed speech status = %d, want 502: %s", failed.Code, failed.Body.String())
	}
	if code := errorCodeFromBody(t, failed.Body.Bytes()); code != "provider_error" {
		t.Errorf("error code = %q, want provider_error", code)
	}
	if body := failed.Body.String(); strings.Contains(body, "internal.example") || strings.Contains(body, "secret") {
		t.Errorf("upstream detail leaked: %s", body)
	}

	bal, err := in.server.wallet.Balance(t.Context(), nil, member.userID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != 1_000_000 || bal.ReservedMicros != 0 {
		t.Errorf("wallet after failure = balance %d reserved %d, want 1000000/0", bal.BalanceMicros, bal.ReservedMicros)
	}
	var holds int
	if err := in.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM wallet_holds WHERE user_id = ?`, member.userID).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	if holds != 0 {
		t.Errorf("wallet_holds after failure = %d, want 0", holds)
	}
	var (
		credits     float64
		costMicros  int64
		status      string
		errorCode   string
		billingFrom string
	)
	if err := in.db.QueryRow(t.Context(),
		`SELECT credits, cost_micros, status, error_code, billing_source FROM usage_records WHERE user_id = ?`,
		member.userID).Scan(&credits, &costMicros, &status, &errorCode, &billingFrom); err != nil {
		t.Fatal(err)
	}
	if credits != 0 || costMicros != 0 || status != "error" || errorCode != "provider_error" {
		t.Errorf("failed usage row = credits %v cost %d status %q code %q, want zero/error/provider_error",
			credits, costMicros, status, errorCode)
	}

	// The next call must succeed with its own hold, not a stuck one.
	upstream.reply(http.StatusOK, "audio/mpeg", "audio-bytes")
	ok := in.doWithKeyBody(http.MethodPost, "/v1/audio/speech", token,
		`{"model":"Voice Model","input":"hello again"}`)
	if ok.Code != http.StatusOK {
		t.Fatalf("next speech call: %d %s", ok.Code, ok.Body.String())
	}
	bal, err = in.server.wallet.Balance(t.Context(), nil, member.userID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != 900_000 || bal.ReservedMicros != 0 {
		t.Errorf("wallet after recovery = balance %d reserved %d, want 900000/0", bal.BalanceMicros, bal.ReservedMicros)
	}
	if err := in.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM wallet_holds WHERE user_id = ?`, member.userID).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	if holds != 0 {
		t.Errorf("wallet_holds after recovery = %d, want 0", holds)
	}
}

// Transcriptions settle the same fixed per-request price and release on failure.
func TestAudioTranscriptionBillsAndReleasesThroughWallet(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	member := in.register("member", "a-good-password")
	upstream := newAudioStub(t)
	provider := createAudioProvider(t, in, admin, upstream)
	modelID := createAudioModel(t, in, admin, provider, map[string]any{"supports_tts": false, "supports_asr": true})
	grantDefaultGroupWallet(t, in, 1)
	in.enableAPI(admin)
	token := in.mintKey(member)
	fundWallet(t, in, member.userID, 1_000_000)

	upstream.reply(http.StatusOK, "application/json", `{"text":"hello world"}`)
	res := postAudioMultipart(t, in, "/v1/audio/transcriptions", token, "Voice Model", []byte("RIFF-audio"))
	if res.Code != http.StatusOK {
		t.Fatalf("transcriptions: %d %s", res.Code, res.Body.String())
	}
	if got := res.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if res.Body.String() != `{"text":"hello world"}` {
		t.Errorf("body = %q, want pass-through JSON", res.Body.String())
	}
	if paths := upstream.seenPaths(); len(paths) != 1 || paths[0] != "/v1/audio/transcriptions" {
		t.Errorf("upstream paths = %v, want /v1/audio/transcriptions", paths)
	}
	bal, err := in.server.wallet.Balance(t.Context(), nil, member.userID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != 900_000 || bal.ReservedMicros != 0 {
		t.Errorf("wallet after transcription = balance %d reserved %d, want 900000/0", bal.BalanceMicros, bal.ReservedMicros)
	}
	var (
		credits    float64
		costMicros int64
		modelRef   string
	)
	if err := in.db.QueryRow(t.Context(),
		`SELECT credits, cost_micros, model_id FROM usage_records WHERE user_id = ?`,
		member.userID).Scan(&credits, &costMicros, &modelRef); err != nil {
		t.Fatal(err)
	}
	if math.Abs(credits-0.1) > 1e-9 || costMicros != 100_000 || modelRef != modelID {
		t.Errorf("transcription usage row = credits %v cost %d model %q, want 0.1/100000/%q",
			credits, costMicros, modelRef, modelID)
	}

	upstream.reply(http.StatusBadGateway, "application/json", `{"error":{"message":"down"}}`)
	failed := postAudioMultipart(t, in, "/v1/audio/transcriptions", token, "Voice Model", []byte("RIFF-audio"))
	if failed.Code != http.StatusBadGateway {
		t.Fatalf("failed transcriptions: %d %s", failed.Code, failed.Body.String())
	}
	bal, err = in.server.wallet.Balance(t.Context(), nil, member.userID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != 900_000 || bal.ReservedMicros != 0 {
		t.Errorf("wallet after failed transcription = balance %d reserved %d, want 900000/0", bal.BalanceMicros, bal.ReservedMicros)
	}
	var holds int
	if err := in.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM wallet_holds WHERE user_id = ?`, member.userID).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	if holds != 0 {
		t.Errorf("wallet_holds after failed transcription = %d, want 0", holds)
	}
}

// An empty speech answer must fail before the server commits 200: the caller
// gets a neutral 502, the wallet is not debited and no hold remains.
func TestAudioEmptySpeech(t *testing.T) {
	for _, tc := range []struct {
		name    string
		chunked bool
	}{
		{"zero content length", false},
		{"chunked immediate EOF", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := newInstance(t)
			admin := in.register("founder", "a-good-password")
			member := in.register("member", "a-good-password")
			upstream := newAudioStub(t)
			provider := createAudioProvider(t, in, admin, upstream)
			createAudioModel(t, in, admin, provider, map[string]any{"supports_tts": true})
			grantDefaultGroupWallet(t, in, 1)
			in.enableAPI(admin)
			token := in.mintKey(member)
			fundWallet(t, in, member.userID, 1_000_000)

			if tc.chunked {
				upstream.chunkedEmptyReply(http.StatusOK, "audio/mpeg")
			} else {
				upstream.reply(http.StatusOK, "audio/mpeg", "")
			}
			res := in.doWithKeyBody(http.MethodPost, "/v1/audio/speech", token,
				`{"model":"Voice Model","input":"hello"}`)
			if res.Code != http.StatusBadGateway {
				t.Fatalf("empty speech status = %d, want 502: %s", res.Code, res.Body.String())
			}
			if code := errorCodeFromBody(t, res.Body.Bytes()); code != "provider_error" {
				t.Errorf("error code = %q, want provider_error", code)
			}

			bal, err := in.server.wallet.Balance(t.Context(), nil, member.userID)
			if err != nil {
				t.Fatal(err)
			}
			debit := int64(1_000_000) - bal.BalanceMicros
			if debit != 0 || bal.ReservedMicros != 0 {
				t.Errorf("wallet after empty speech = debit %d reserved %d, want 0/0", debit, bal.ReservedMicros)
			}
			var holds int
			if err := in.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM wallet_holds WHERE user_id = ?`, member.userID).Scan(&holds); err != nil {
				t.Fatal(err)
			}
			if holds != 0 {
				t.Errorf("wallet_holds after empty speech = %d, want 0", holds)
			}
			var (
				credits    float64
				costMicros int64
				status     string
				errorCode  string
			)
			if err := in.db.QueryRow(t.Context(),
				`SELECT credits, cost_micros, status, error_code FROM usage_records WHERE user_id = ?`,
				member.userID).Scan(&credits, &costMicros, &status, &errorCode); err != nil {
				t.Fatal(err)
			}
			if credits != 0 || costMicros != 0 || status != "error" || errorCode != "provider_error" {
				t.Errorf("empty speech usage row = credits %v cost %d status %q code %q, want zero/error/provider_error",
					credits, costMicros, status, errorCode)
			}
		})
	}
}

func errorCodeFromBody(t *testing.T, body []byte) string {
	t.Helper()
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode error body %q: %v", body, err)
	}
	return payload.Error.Code
}

// One hold and one settlement must agree to the micro even when the per-request
// fee, model multiplier and group multiplier all have fractional digits.
func TestAudioFractionalPricingReserveMatchesSettlement(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	member := in.register("member", "a-good-password")
	upstream := newAudioStub(t)
	provider := createAudioProvider(t, in, admin, upstream)
	createAudioModel(t, in, admin, provider, map[string]any{
		"supports_tts": true, "request_price": 0.005, "price_multiplier": 0.3335,
	})
	grantDefaultGroupWallet(t, in, 0.7)
	in.enableAPI(admin)
	token := in.mintKey(member)
	fundWallet(t, in, member.userID, 1_000_000)

	res := in.doWithKeyBody(http.MethodPost, "/v1/audio/speech", token, `{"model":"Voice Model","input":"hello"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("speech: %d %s", res.Code, res.Body.String())
	}
	// CalculateCost(Usage{}, 1) rounds 0.005 * 0.3335 = 0.0016675 to 1668 micros
	// (0.001668 credits); * 0.7 = 0.0011676 -> 1168 micros, the same single
	// rounding the settlement applies.
	const wantMicros = int64(1168)
	bal, err := in.server.wallet.Balance(t.Context(), nil, member.userID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != 1_000_000-wantMicros || bal.ReservedMicros != 0 {
		t.Errorf("wallet = balance %d reserved %d, want %d/0", bal.BalanceMicros, bal.ReservedMicros, 1_000_000-wantMicros)
	}
	var holds int
	if err := in.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM wallet_holds WHERE user_id = ?`, member.userID).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	if holds != 0 {
		t.Errorf("wallet_holds = %d, want 0", holds)
	}
	var (
		credits    float64
		costMicros int64
	)
	if err := in.db.QueryRow(t.Context(),
		`SELECT credits, cost_micros FROM usage_records WHERE user_id = ?`, member.userID).
		Scan(&credits, &costMicros); err != nil {
		t.Fatal(err)
	}
	if costMicros != wantMicros {
		t.Errorf("usage cost_micros = %d, want %d", costMicros, wantMicros)
	}
	if math.Abs(credits-0.0011676) > 1e-9 {
		t.Errorf("usage credits = %v, want 0.0011676", credits)
	}
}

// Quota-backed modes reserve and settle the per-request charge in the allowance
// window, and an upstream failure restores the reservation completely.
func TestAudioQuotaBillingAndFailureRefund(t *testing.T) {
	for _, mode := range []group.BillingMode{group.BillingQuotaOnly, group.BillingQuotaThenWallet} {
		t.Run(string(mode), func(t *testing.T) {
			in := newInstance(t)
			admin := in.register("founder", "a-good-password")
			member := in.register("member", "a-good-password")
			upstream := newAudioStub(t)
			provider := createAudioProvider(t, in, admin, upstream)
			createAudioModel(t, in, admin, provider, map[string]any{
				"supports_tts": true, "request_price": 0.1, "price_multiplier": 1.0,
			})
			grantDefaultGroupBilling(t, in, mode, 1)
			in.enableAPI(admin)
			token := in.mintKey(member)
			if res := in.do(http.MethodPut, "/api/admin/quota/policies", map[string]any{
				"scope": "global", "windows": map[string]any{"5h": map[string]any{"enabled": true, "credits": 1.0}},
			}, admin); res.Code != http.StatusOK {
				t.Fatalf("save policy: %d %s", res.Code, res.Body.String())
			}

			windowCredits := func() float64 {
				var credits float64
				if err := in.db.QueryRow(t.Context(),
					`SELECT COALESCE(SUM(credits), 0) FROM usage_counters WHERE scope_key = ? AND window_kind = '5h'`,
					"u:"+member.userID).Scan(&credits); err != nil {
					t.Fatal(err)
				}
				return credits
			}

			ok := in.doWithKeyBody(http.MethodPost, "/v1/audio/speech", token, `{"model":"Voice Model","input":"hello"}`)
			if ok.Code != http.StatusOK {
				t.Fatalf("speech: %d %s", ok.Code, ok.Body.String())
			}
			if got := windowCredits(); math.Abs(got-0.1) > 1e-9 {
				t.Errorf("5h window credits after success = %v, want 0.1", got)
			}

			upstream.reply(http.StatusInternalServerError, "application/json", `{"error":{"message":"down"}}`)
			failed := in.doWithKeyBody(http.MethodPost, "/v1/audio/speech", token, `{"model":"Voice Model","input":"hello"}`)
			if failed.Code != http.StatusBadGateway {
				t.Fatalf("failed speech: %d %s", failed.Code, failed.Body.String())
			}
			if got := windowCredits(); math.Abs(got-0.1) > 1e-9 {
				t.Errorf("5h window credits after failure = %v, want 0.1 (reservation restored)", got)
			}
		})
	}
}

// Legacy pricing mode bills the per-request weight the same way per_million mode
// bills request_price.
func TestAudioLegacyRequestWeightBilling(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	member := in.register("member", "a-good-password")
	upstream := newAudioStub(t)
	provider := createAudioProvider(t, in, admin, upstream)
	createAudioModel(t, in, admin, provider, map[string]any{
		"supports_tts": true, "pricing_mode": "legacy", "request_weight": 2.0, "price_multiplier": 1.0,
	})
	grantDefaultGroupWallet(t, in, 1)
	in.enableAPI(admin)
	token := in.mintKey(member)
	fundWallet(t, in, member.userID, 10_000_000)

	res := in.doWithKeyBody(http.MethodPost, "/v1/audio/speech", token, `{"model":"Voice Model","input":"hello"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("speech: %d %s", res.Code, res.Body.String())
	}
	bal, err := in.server.wallet.Balance(t.Context(), nil, member.userID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != 8_000_000 || bal.ReservedMicros != 0 {
		t.Errorf("wallet = balance %d reserved %d, want 8000000/0", bal.BalanceMicros, bal.ReservedMicros)
	}
	var (
		credits    float64
		costMicros int64
	)
	if err := in.db.QueryRow(t.Context(),
		`SELECT credits, cost_micros FROM usage_records WHERE user_id = ?`, member.userID).
		Scan(&credits, &costMicros); err != nil {
		t.Fatal(err)
	}
	if credits != 2 || costMicros != 2_000_000 {
		t.Errorf("usage = credits %v cost %d, want 2 / 2000000", credits, costMicros)
	}
}

// A provider that answers 200 with HTML or a JSON error envelope is refused
// before the client sees it and without charging the account.
func TestAudioNonAudioSuccessIsRejectedWithoutCharge(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	member := in.register("member", "a-good-password")
	upstream := newAudioStub(t)
	provider := createAudioProvider(t, in, admin, upstream)
	createAudioModel(t, in, admin, provider, map[string]any{"supports_tts": true, "supports_asr": true})
	grantDefaultGroupWallet(t, in, 1)
	in.enableAPI(admin)
	token := in.mintKey(member)
	fundWallet(t, in, member.userID, 1_000_000)

	responses := []struct {
		contentType string
		body        string
		transcribe  bool
	}{
		{"text/html", "<html>login https://internal.example</html>", false},
		{"application/json", `{"error":{"message":"secret https://internal.example"}}`, false},
		{"text/html", "<html>login https://internal.example</html>", true},
		{"application/json", `{"error":{"message":"upstream error http://provider.internal secret sk-mock-upstream-secret-123"}}`, true},
	}
	for i, tc := range responses {
		upstream.reply(http.StatusOK, tc.contentType, tc.body)
		var res *httptest.ResponseRecorder
		if tc.transcribe {
			res = postAudioMultipart(t, in, "/v1/audio/transcriptions", token, "Voice Model", []byte("audio"))
		} else {
			res = in.doWithKeyBody(http.MethodPost, "/v1/audio/speech", token, `{"model":"Voice Model","input":"hello"}`)
		}
		if res.Code != http.StatusBadGateway {
			t.Fatalf("case %d: status = %d, want 502: %s", i, res.Code, res.Body.String())
		}
		if code := errorCodeFromBody(t, res.Body.Bytes()); code != "provider_error" {
			t.Errorf("case %d: code = %q, want provider_error", i, code)
		}
		if body := res.Body.String(); strings.Contains(body, "internal.example") || strings.Contains(body, "provider.internal") || strings.Contains(body, "sk-mock-upstream-secret-123") || strings.Contains(body, "login") || strings.Contains(body, "secret") {
			t.Errorf("case %d: provider content reached the caller: %s", i, body)
		}
	}
	bal, err := in.server.wallet.Balance(t.Context(), nil, member.userID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != 1_000_000 || bal.ReservedMicros != 0 {
		t.Errorf("wallet after rejections = balance %d reserved %d, want 1000000/0", bal.BalanceMicros, bal.ReservedMicros)
	}
	var holds int
	if err := in.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM wallet_holds WHERE user_id = ?`, member.userID).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	if holds != 0 {
		t.Errorf("wallet_holds = %d, want 0", holds)
	}
	var count int
	if err := in.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM usage_records WHERE user_id = ? AND (credits != 0 OR cost_micros != 0)`, member.userID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("%d rejected calls were charged", count)
	}
	var errorRows int
	if err := in.db.QueryRow(t.Context(),
		`SELECT COUNT(*) FROM usage_records WHERE user_id = ? AND status = 'error' AND error_code = 'provider_error' AND credits = 0 AND cost_micros = 0`,
		member.userID).Scan(&errorRows); err != nil {
		t.Fatal(err)
	}
	if errorRows != len(responses) {
		t.Errorf("error usage rows = %d, want %d", errorRows, len(responses))
	}
}

// A truncated upstream audio stream is recorded as a provider failure, charges
// nothing, and does not leave the reservation behind.
func TestAudioTruncatedStreamIsNotCharged(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	member := in.register("member", "a-good-password")
	upstream := newAudioStub(t)
	provider := createAudioProvider(t, in, admin, upstream)
	createAudioModel(t, in, admin, provider, map[string]any{"supports_tts": true})
	grantDefaultGroupWallet(t, in, 1)
	in.enableAPI(admin)
	token := in.mintKey(member)
	fundWallet(t, in, member.userID, 1_000_000)

	upstream.truncateReply(http.StatusOK, "audio/mpeg", "audio-bytes")
	res := in.doWithKeyBody(http.MethodPost, "/v1/audio/speech", token, `{"model":"Voice Model","input":"hello"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 headers already committed: %s", res.Code, res.Body.String())
	}
	bal, err := in.server.wallet.Balance(t.Context(), nil, member.userID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != 1_000_000 || bal.ReservedMicros != 0 {
		t.Errorf("wallet after truncated stream = balance %d reserved %d, want 1000000/0", bal.BalanceMicros, bal.ReservedMicros)
	}
	var holds int
	if err := in.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM wallet_holds WHERE user_id = ?`, member.userID).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	if holds != 0 {
		t.Errorf("wallet_holds after truncated stream = %d, want 0", holds)
	}
	var (
		credits   float64
		cost      int64
		status    string
		errorCode string
	)
	if err := in.db.QueryRow(t.Context(),
		`SELECT credits, cost_micros, status, error_code FROM usage_records WHERE user_id = ?`, member.userID).
		Scan(&credits, &cost, &status, &errorCode); err != nil {
		t.Fatal(err)
	}
	if credits != 0 || cost != 0 || status != "error" || errorCode != "provider_error" {
		t.Errorf("truncated usage row = credits %v cost %d status %q code %q, want zero/error/provider_error",
			credits, cost, status, errorCode)
	}

	// The next call still succeeds with a clean balance.
	upstream.reply(http.StatusOK, "audio/mpeg", "audio-bytes")
	ok := in.doWithKeyBody(http.MethodPost, "/v1/audio/speech", token, `{"model":"Voice Model","input":"hello again"}`)
	if ok.Code != http.StatusOK {
		t.Fatalf("next speech call: %d %s", ok.Code, ok.Body.String())
	}
	bal, err = in.server.wallet.Balance(t.Context(), nil, member.userID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != 900_000 || bal.ReservedMicros != 0 {
		t.Errorf("wallet after recovery = balance %d reserved %d, want 900000/0", bal.BalanceMicros, bal.ReservedMicros)
	}
}

// A compressed upstream body must not be relayed as audio and billed; the
// caller gets a neutral error and the account keeps its balance and no hold.
func TestAudioCompressedResponseIsRejectedWithoutCharge(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	member := in.register("member", "a-good-password")
	upstream := newAudioStub(t)
	provider := createAudioProvider(t, in, admin, upstream)
	createAudioModel(t, in, admin, provider, map[string]any{"supports_tts": true, "supports_asr": true})
	grantDefaultGroupWallet(t, in, 1)
	in.enableAPI(admin)
	token := in.mintKey(member)
	fundWallet(t, in, member.userID, 1_000_000)

	cases := []struct {
		contentType string
		encoding    string
		transcribe  bool
	}{
		{"audio/mpeg", "gzip", false},
		{"application/json", "gzip", true},
		{"text/plain", "deflate", true},
		{"application/json", "br", true},
	}
	for i, tc := range cases {
		upstream.replyEncoded(http.StatusOK, tc.contentType, tc.encoding, "compressed-provider-bytes")
		var res *httptest.ResponseRecorder
		if tc.transcribe {
			res = postAudioMultipart(t, in, "/v1/audio/transcriptions", token, "Voice Model", []byte("audio"))
		} else {
			res = in.doWithKeyBody(http.MethodPost, "/v1/audio/speech", token, `{"model":"Voice Model","input":"hello"}`)
		}
		if res.Code != http.StatusBadGateway {
			t.Fatalf("case %d: status = %d, want 502: %s", i, res.Code, res.Body.String())
		}
		if code := errorCodeFromBody(t, res.Body.Bytes()); code != "provider_error" {
			t.Errorf("case %d: code = %q, want provider_error", i, code)
		}
		body := res.Body.String()
		for _, leaked := range []string{tc.encoding, "compressed-provider-bytes", "Content-Encoding"} {
			if strings.Contains(body, leaked) {
				t.Errorf("case %d: response leaked %q: %s", i, leaked, body)
			}
		}
	}

	bal, err := in.server.wallet.Balance(t.Context(), nil, member.userID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != 1_000_000 || bal.ReservedMicros != 0 {
		t.Errorf("wallet after compressed rejections = balance %d reserved %d, want 1000000/0", bal.BalanceMicros, bal.ReservedMicros)
	}
	var holds int
	if err := in.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM wallet_holds WHERE user_id = ?`, member.userID).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	if holds != 0 {
		t.Errorf("wallet_holds = %d, want 0", holds)
	}
	var charged int
	if err := in.db.QueryRow(t.Context(),
		`SELECT COUNT(*) FROM usage_records WHERE user_id = ? AND (credits != 0 OR cost_micros != 0)`, member.userID).Scan(&charged); err != nil {
		t.Fatal(err)
	}
	if charged != 0 {
		t.Errorf("%d compressed responses were charged", charged)
	}

	// Explicit identity is still an ordinary answer.
	upstream.replyEncoded(http.StatusOK, "audio/mpeg", "identity", "audio-bytes")
	ok := in.doWithKeyBody(http.MethodPost, "/v1/audio/speech", token, `{"model":"Voice Model","input":"hello"}`)
	if ok.Code != http.StatusOK || ok.Body.String() != "audio-bytes" {
		t.Fatalf("identity speech: %d %s", ok.Code, ok.Body.String())
	}
	bal, err = in.server.wallet.Balance(t.Context(), nil, member.userID)
	if err != nil {
		t.Fatal(err)
	}
	if bal.BalanceMicros != 900_000 || bal.ReservedMicros != 0 {
		t.Errorf("wallet after identity call = balance %d reserved %d, want 900000/0", bal.BalanceMicros, bal.ReservedMicros)
	}
}

// A manual health probe must use the same chat-only rule as the background
// sweeper: TTS and ASR models never receive a chat ping, while an ordinary
// chat model and a mixed image model that also serves chat are still probed.
func TestAudioProbe(t *testing.T) {
	in := newInstance(t)
	admin := in.register("founder", "a-good-password")
	upstream := newAudioStub(t)
	upstream.reply(http.StatusOK, "application/json", `{"choices":[{"message":{"content":"pong"},"finish_reason":"stop"}]}`)
	provider := createAudioProvider(t, in, admin, upstream)
	tts := createAudioModel(t, in, admin, provider, map[string]any{"model_id": "tts-1", "supports_tts": true})
	asr := createAudioModel(t, in, admin, provider, map[string]any{
		"model_id": "whisper-1", "supports_tts": false, "supports_asr": true,
	})
	chat := createAudioModel(t, in, admin, provider, map[string]any{"model_id": "chat-1", "supports_tts": false})
	mixed := createAudioModel(t, in, admin, provider, map[string]any{
		"model_id": "image-chat", "supports_tts": false,
		"supports_image_gen": true, "supports_chat_image_gen": true,
	})

	response := in.do(http.MethodPost, "/api/admin/health/probe", nil, admin)
	if response.Code != http.StatusOK {
		t.Fatalf("POST /api/admin/health/probe = %d: %s", response.Code, response.Body.String())
	}
	if body := response.Body.String(); !strings.Contains(body, `"total":2`) || !strings.Contains(body, `"completed":2`) {
		t.Errorf("probe stream = %s, want only the chat-capable models in the run", body)
	}
	if got := upstream.calls(); got != 2 {
		t.Errorf("upstream chat probes = %d, want 2 for the chat and mixed image models", got)
	}
	for _, tc := range []struct {
		name  string
		id    string
		probe int
	}{
		{"TTS", tts, 0},
		{"ASR", asr, 0},
		{"chat", chat, 1},
		{"mixed image", mixed, 1},
	} {
		var probes int
		if err := in.db.QueryRow(t.Context(),
			`SELECT COUNT(*) FROM model_probes WHERE model_id = ?`, tc.id).Scan(&probes); err != nil {
			t.Fatal(err)
		}
		if probes != tc.probe {
			t.Errorf("%s model recorded %d probes, want %d", tc.name, probes, tc.probe)
		}
	}
}
