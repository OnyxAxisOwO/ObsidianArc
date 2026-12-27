package compat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/apikey"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/chat"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/provider"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
)

func audioModel(t *testing.T, fix *fixture, modelID string, tts, asr bool) model.Model {
	t.Helper()
	record, err := fix.models.Create(context.Background(), model.CreateInput{
		ProviderID:   fix.model.ProviderID,
		ModelID:      modelID,
		DisplayName:  "Audio " + modelID,
		Enabled:      true,
		Capabilities: model.Capabilities{SupportsTTS: tts, SupportsASR: asr},
		Weights:      model.Weights{Request: 2.5},
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func postTranscription(t *testing.T, fix *fixture, token, modelName, prompt string, fileBytes []byte, filename, fileType string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	_ = writer.WriteField("model", modelName)
	_ = writer.WriteField("language", "en")
	_ = writer.WriteField("response_format", "json")
	_ = writer.WriteField("extra_field", "extra value")
	if prompt != "" {
		_ = writer.WriteField("prompt", prompt)
	}
	if filename != "" {
		headers := make(textproto.MIMEHeader)
		headers.Set("Content-Disposition", `form-data; name="file"; filename="`+filename+`"`)
		if fileType != "" {
			headers.Set("Content-Type", fileType)
		}
		part, err := writer.CreatePart(headers)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(fileBytes)
	}
	_ = writer.Close()

	req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", &body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	w := httptest.NewRecorder()
	fix.mux.ServeHTTP(w, req)
	return w
}

func TestSpeechForwardsRequestAndStreamsAudio(t *testing.T) {
	fix := newFixture(t)
	tts := audioModel(t, fix, "tts-upstream", true, false)
	audio := "\xff\xfb\x90\x00binary-audio"
	fix.upstream.replyWithType("audio/mpeg", audio)

	w := fix.do(t, http.MethodPost, "/v1/audio/speech", fix.token,
		`{"model":"`+tts.DisplayName+`","input":"hello there","voice":"alloy","speed":1.25,"custom_flag":{"k":1}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "audio/mpeg" {
		t.Errorf("Content-Type = %q, want audio/mpeg", got)
	}
	if w.Body.String() != audio {
		t.Errorf("body = %q, want the upstream audio bytes", w.Body.String())
	}
	sent := fix.upstream.received()
	if sent["model"] != "tts-upstream" {
		t.Errorf("upstream model = %v, want tts-upstream", sent["model"])
	}
	if sent["input"] != "hello there" || sent["voice"] != "alloy" || sent["speed"] != 1.25 {
		t.Errorf("forwarded body = %v", sent)
	}
	if extra, _ := sent["custom_flag"].(map[string]any); extra["k"] != float64(1) {
		t.Errorf("custom_flag not preserved: %v", sent["custom_flag"])
	}
	if fix.upstream.receivedPath() != "/v1/audio/speech" {
		t.Errorf("upstream path = %q, want /v1/audio/speech", fix.upstream.receivedPath())
	}
	if got := fix.upstream.receivedHeaders().Get("Authorization"); got != "Bearer sk-provider-secret" {
		t.Errorf("provider Authorization = %q, want bearer provider key", got)
	}

	records := fix.turns()
	if len(records) != 1 {
		t.Fatalf("wrote %d records, want 1", len(records))
	}
	if records[0].Credits != 2.5 || records[0].Status != chat.StatusOK || records[0].Usage.Total() != 0 {
		t.Errorf("record = %+v, want a 2.5-credit successful zero-token turn", records[0])
	}
}

func TestSpeechRequestOverrideWinsButModelStaysUpstream(t *testing.T) {
	fix := newFixture(t)
	record, err := fix.models.Create(context.Background(), model.CreateInput{
		ProviderID: fix.model.ProviderID, ModelID: "tts-upstream", DisplayName: "Voice Model", Enabled: true,
		Capabilities:    model.Capabilities{SupportsTTS: true},
		RequestOverride: `{"model":"hijacked","voice":"override-voice","custom_flag":null,"extra":"from-override"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	fix.upstream.replyWithType("audio/wav", "RIFF")

	w := fix.do(t, http.MethodPost, "/v1/audio/speech", fix.token,
		`{"model":"`+record.DisplayName+`","input":"hello","voice":"alloy","custom_flag":1}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}
	sent := fix.upstream.received()
	if sent["model"] != "tts-upstream" {
		t.Errorf("upstream model = %v, want tts-upstream even with an override", sent["model"])
	}
	if sent["voice"] != "override-voice" || sent["extra"] != "from-override" {
		t.Errorf("override not applied: %v", sent)
	}
	if _, present := sent["custom_flag"]; present {
		t.Errorf("null override did not remove custom_flag: %v", sent)
	}
}

func TestTranscriptionsForwardMultipartAndPassThrough(t *testing.T) {
	fix := newFixture(t)
	asr := audioModel(t, fix, "whisper-upstream", false, true)
	fileBytes := []byte("RIFF\x24\x00\x00\x00WAVEfmt ")
	fix.upstream.replyWithType("application/json", `{"text":"hello world"}`)

	w := postTranscription(t, fix, fix.token, asr.DisplayName, "context prompt", fileBytes, "meeting.wav", "audio/wav")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if w.Body.String() != `{"text":"hello world"}` {
		t.Errorf("body = %q, want pass-through JSON", w.Body.String())
	}
	if fix.upstream.receivedPath() != "/v1/audio/transcriptions" {
		t.Errorf("upstream path = %q", fix.upstream.receivedPath())
	}
	if got := fix.upstream.receivedHeaders().Get("Authorization"); got != "Bearer sk-provider-secret" {
		t.Errorf("provider Authorization = %q, want bearer provider key", got)
	}
	upstreamType := fix.upstream.receivedHeaders().Get("Content-Type")
	if !strings.HasPrefix(upstreamType, "multipart/form-data; boundary=") {
		t.Fatalf("upstream Content-Type = %q, want multipart with boundary", upstreamType)
	}
	_, params, err := mime.ParseMediaType(upstreamType)
	if err != nil {
		t.Fatal(err)
	}
	form, err := multipart.NewReader(strings.NewReader(fix.upstream.receivedRaw()), params["boundary"]).ReadForm(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	defer form.RemoveAll()
	if got := form.Value["model"]; len(got) != 1 || got[0] != "whisper-upstream" {
		t.Errorf("upstream model = %v, want whisper-upstream", got)
	}
	if got := form.Value["language"]; len(got) != 1 || got[0] != "en" {
		t.Errorf("language = %v, want en", got)
	}
	if got := form.Value["response_format"]; len(got) != 1 || got[0] != "json" {
		t.Errorf("response_format = %v, want json", got)
	}
	if got := form.Value["extra_field"]; len(got) != 1 || got[0] != "extra value" {
		t.Errorf("extra_field = %v, want extra value", got)
	}
	if got := form.Value["prompt"]; len(got) != 1 || got[0] != "context prompt" {
		t.Errorf("prompt = %v, want context prompt", got)
	}
	files := form.File["file"]
	if len(files) != 1 {
		t.Fatalf("upstream file parts = %d, want 1", len(files))
	}
	if files[0].Filename != "meeting.wav" {
		t.Errorf("filename = %q, want meeting.wav", files[0].Filename)
	}
	if got := files[0].Header.Get("Content-Type"); got != "audio/wav" {
		t.Errorf("file Content-Type = %q, want audio/wav", got)
	}
	f, err := files[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	gotBytes, _ := io.ReadAll(f)
	_ = f.Close()
	if !bytes.Equal(gotBytes, fileBytes) {
		t.Errorf("file bytes = %q, want %q", gotBytes, fileBytes)
	}

	records := fix.turns()
	if len(records) != 1 || records[0].Credits != 2.5 || records[0].Status != chat.StatusOK {
		t.Errorf("records = %+v, want one successful 2.5-credit turn", records)
	}
}

func TestTranscriptionsPassThroughPlainText(t *testing.T) {
	fix := newFixture(t)
	asr := audioModel(t, fix, "whisper-upstream", false, true)
	for _, contentType := range []string{"text/plain; charset=utf-8", "text/vtt", "text/srt", "application/x-subrip", "application/srt"} {
		fix.upstream.replyWithType(contentType, "hello world")
		w := postTranscription(t, fix, fix.token, asr.DisplayName, "", []byte("audio"), "a.wav", "audio/wav")
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200: %s", contentType, w.Code, w.Body.String())
		}
		if got := w.Header().Get("Content-Type"); got != contentType {
			t.Errorf("Content-Type = %q, want %q", got, contentType)
		}
		if w.Body.String() != "hello world" {
			t.Errorf("%s: body = %q, want hello world", contentType, w.Body.String())
		}
	}
}

func TestAudioEndpointsRefuseCustomersWithoutAccess(t *testing.T) {
	ctx := context.Background()
	fix := newFixture(t)
	tts := audioModel(t, fix, "tts-upstream", true, false)
	asr := audioModel(t, fix, "whisper-upstream", false, true)

	// A bad key, on both endpoints, gets the OpenAI envelope and 401.
	speechBody := `{"model":"` + tts.DisplayName + `","input":"hello"}`
	if w := fix.do(t, http.MethodPost, "/v1/audio/speech", "sk-oa-not-a-real-key", speechBody); w.Code != http.StatusUnauthorized || errorCode(t, w) != "invalid_api_key" {
		t.Errorf("bad key speech: %d %s", w.Code, w.Body.String())
	}
	if w := postTranscription(t, fix, "sk-oa-not-a-real-key", asr.DisplayName, "", []byte("audio"), "a.wav", "audio/wav"); w.Code != http.StatusUnauthorized || errorCode(t, w) != "invalid_api_key" {
		t.Errorf("bad key transcriptions: %d %s", w.Code, w.Body.String())
	}

	// API switched off answers 404, as every /v1 route does.
	if err := fix.settings.Set(ctx, settings.APIEnabled, "false"); err != nil {
		t.Fatal(err)
	}
	if w := fix.do(t, http.MethodPost, "/v1/audio/speech", fix.token, speechBody); w.Code != http.StatusNotFound || errorCode(t, w) != "api_disabled" {
		t.Errorf("api disabled speech: %d %s", w.Code, w.Body.String())
	}
	if w := postTranscription(t, fix, fix.token, asr.DisplayName, "", []byte("audio"), "a.wav", "audio/wav"); w.Code != http.StatusNotFound || errorCode(t, w) != "api_disabled" {
		t.Errorf("api disabled transcriptions: %d %s", w.Code, w.Body.String())
	}
	if err := fix.settings.Set(ctx, settings.APIEnabled, "true"); err != nil {
		t.Fatal(err)
	}

	// A key restricted to another model is refused before any upstream call.
	_, restricted, err := fix.keys.IssueModels(ctx, fix.account.ID, "restricted", []string{fix.model.ID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if w := fix.do(t, http.MethodPost, "/v1/audio/speech", restricted, speechBody); w.Code != http.StatusForbidden || errorCode(t, w) != "model_not_permitted" {
		t.Errorf("restricted speech: %d %s", w.Code, w.Body.String())
	}
	if w := postTranscription(t, fix, restricted, asr.DisplayName, "", []byte("audio"), "a.wav", "audio/wav"); w.Code != http.StatusForbidden || errorCode(t, w) != "model_not_permitted" {
		t.Errorf("restricted transcriptions: %d %s", w.Code, w.Body.String())
	}

	// Hidden and disabled models stay hidden: no existence leak.
	hidden, err := fix.models.Create(ctx, model.CreateInput{
		ProviderID: fix.model.ProviderID, ModelID: "hidden-tts", DisplayName: "Hidden TTS", Enabled: true, Hidden: true,
		Capabilities: model.Capabilities{SupportsTTS: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if w := fix.do(t, http.MethodPost, "/v1/audio/speech", fix.token, `{"model":"`+hidden.DisplayName+`","input":"hello"}`); w.Code != http.StatusNotFound || errorCode(t, w) != "model_not_found" {
		t.Errorf("hidden model: %d %s", w.Code, w.Body.String())
	}
	disabled := audioModel(t, fix, "disabled-asr", false, true)
	off := false
	if _, err := fix.models.Update(ctx, disabled.ID, model.Update{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	// A disabled model is not in the usable set, so it reads as unknown exactly
	// as it does on the other /v1 routes.
	if w := postTranscription(t, fix, fix.token, disabled.DisplayName, "", []byte("audio"), "a.wav", "audio/wav"); w.Code != http.StatusNotFound || errorCode(t, w) != "model_not_found" {
		t.Errorf("disabled model: %d %s", w.Code, w.Body.String())
	}

	if got := fix.upstream.received(); got != nil {
		t.Errorf("refused calls reached the upstream: %v", got)
	}
}

func TestAudioEndpointsValidateInputWithoutCallingUpstream(t *testing.T) {
	fix := newFixture(t)
	tts := audioModel(t, fix, "tts-upstream", true, false)
	asr := audioModel(t, fix, "whisper-upstream", false, true)
	chatModel := fix.model
	guardCalls := 0
	fix.handlers.Guard = func(context.Context, user.User, model.Model, int) (func(), error) {
		guardCalls++
		return func() {}, nil
	}

	speech := func(body string) *httptest.ResponseRecorder {
		return fix.do(t, http.MethodPost, "/v1/audio/speech", fix.token, body)
	}
	// Missing, empty, whitespace and non-string input are the caller's fault.
	for name, body := range map[string]string{
		"missing input": `{"model":"` + tts.DisplayName + `"}`,
		"empty input":   `{"model":"` + tts.DisplayName + `","input":""}`,
		"blank input":   `{"model":"` + tts.DisplayName + `","input":"   "}`,
		"non-string":    `{"model":"` + tts.DisplayName + `","input":42}`,
	} {
		if w := speech(body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400: %s", name, w.Code, w.Body.String())
		}
	}
	// Capability marking keeps chat models and the other audio half out.
	if w := speech(`{"model":"` + chatModel.DisplayName + `","input":"hello"}`); w.Code != http.StatusBadRequest {
		t.Errorf("chat model on speech: %d %s", w.Code, w.Body.String())
	}
	if w := speech(`{"model":"` + asr.DisplayName + `","input":"hello"}`); w.Code != http.StatusBadRequest {
		t.Errorf("asr model on speech: %d %s", w.Code, w.Body.String())
	}
	if w := postTranscription(t, fix, fix.token, tts.DisplayName, "", []byte("audio"), "a.wav", "audio/wav"); w.Code != http.StatusBadRequest {
		t.Errorf("tts model on transcriptions: %d %s", w.Code, w.Body.String())
	}

	// Missing, empty or zero-length file is refused.
	if w := postTranscription(t, fix, fix.token, asr.DisplayName, "", nil, "", ""); w.Code != http.StatusBadRequest {
		t.Errorf("missing file: %d %s", w.Code, w.Body.String())
	}
	if w := postTranscription(t, fix, fix.token, asr.DisplayName, "", []byte{}, "empty.wav", "audio/wav"); w.Code != http.StatusBadRequest {
		t.Errorf("empty file: %d %s", w.Code, w.Body.String())
	}
	if w := postTranscription(t, fix, fix.token, "", "", []byte("audio"), "a.wav", "audio/wav"); w.Code != http.StatusBadRequest {
		t.Errorf("missing model on transcriptions: %d %s", w.Code, w.Body.String())
	}

	// A speech body past the JSON cap is 413 rather than parsed without bound.
	huge := `{"model":"` + tts.DisplayName + `","input":"` + strings.Repeat("a", int(maxBodyBytes)+10) + `"}`
	if w := speech(huge); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized speech body: %d %s", w.Code, w.Body.String()[:min(len(w.Body.String()), 200)])
	}

	// A multipart body past the audio ceiling is 413, including padding the
	// handler never reads.
	reader, pipe := io.Pipe()
	writer := multipart.NewWriter(pipe)
	go func() {
		_ = writer.WriteField("model", asr.DisplayName)
		part, _ := writer.CreateFormFile("file", "a.wav")
		_, _ = part.Write([]byte("audio"))
		padding, _ := writer.CreateFormFile("padding", "padding.bin")
		_, err := io.Copy(padding, io.LimitReader(zeros{}, maxAudioUploadBytes+1))
		if err == nil {
			err = writer.Close()
		}
		_ = pipe.CloseWithError(err)
	}()
	defer reader.Close()
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", reader)
	req.Header.Set("Authorization", "Bearer "+fix.token)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	w := httptest.NewRecorder()
	fix.mux.ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized transcriptions body: %d %s", w.Code, w.Body.String())
	}

	// A non-multipart transcription post is refused before any provider call.
	wrongType := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", strings.NewReader(`{"model":"x"}`))
	wrongType.Header.Set("Authorization", "Bearer "+fix.token)
	wrongType.Header.Set("Content-Type", "application/json")
	wrongResp := httptest.NewRecorder()
	fix.mux.ServeHTTP(wrongResp, wrongType)
	if wrongResp.Code != http.StatusBadRequest {
		t.Errorf("wrong transcriptions content type: %d %s", wrongResp.Code, wrongResp.Body.String())
	}

	if guardCalls != 0 {
		t.Errorf("refused calls reserved quota %d times, want 0", guardCalls)
	}
	if got := fix.upstream.received(); got != nil {
		t.Errorf("refused calls reached the upstream: %v", got)
	}
}

func TestAudioUpstreamFailuresAreSafeAndFree(t *testing.T) {
	fix := newFixture(t)
	tts := audioModel(t, fix, "tts-upstream", true, false)
	asr := audioModel(t, fix, "whisper-upstream", false, true)
	fix.upstream.fail(http.StatusTooManyRequests, `{"error":{"message":"secret endpoint https://internal.example"}}`)

	w := fix.do(t, http.MethodPost, "/v1/audio/speech", fix.token,
		`{"model":"`+tts.DisplayName+`","input":"hello"}`)
	if w.Code != http.StatusTooManyRequests || errorCode(t, w) != "provider_rate_limited" {
		t.Fatalf("speech 429: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "internal.example") || strings.Contains(w.Body.String(), "secret") {
		t.Errorf("upstream detail leaked: %s", w.Body.String())
	}
	records := fix.turns()
	if len(records) != 1 || records[0].Status != chat.StatusError || records[0].Credits != 0 || records[0].ErrorCode != "provider_rate_limited" {
		t.Errorf("failed speech record = %+v, want error with no credits", records)
	}

	fix.upstream.fail(http.StatusInternalServerError, `{"error":{"message":"secret upstream failure"}}`)
	w = postTranscription(t, fix, fix.token, asr.DisplayName, "", []byte("audio"), "a.wav", "audio/wav")
	if w.Code != http.StatusBadGateway || errorCode(t, w) != "provider_error" {
		t.Fatalf("transcriptions 500: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "secret") {
		t.Errorf("upstream detail leaked: %s", w.Body.String())
	}
	records = fix.turns()
	if len(records) != 2 || records[1].Status != chat.StatusError || records[1].Credits != 0 {
		t.Errorf("failed transcriptions record = %+v, want error with no credits", records[1])
	}
}

func TestAudioEndpointsReserveOneRequestAndReleaseIt(t *testing.T) {
	fix := newFixture(t)
	tts := audioModel(t, fix, "tts-upstream", true, false)
	asr := audioModel(t, fix, "whisper-upstream", false, true)

	var prompts []string
	fix.handlers.BeforeTurn = func(_ context.Context, in chat.TurnHookInput) error {
		prompts = append(prompts, in.Prompt)
		return nil
	}
	var (
		guardCalls int
		reserved   []int
		releases   int
	)
	fix.handlers.Guard = func(_ context.Context, _ user.User, _ model.Model, pictures int) (func(), error) {
		guardCalls++
		reserved = append(reserved, pictures)
		return func() { releases++ }, nil
	}

	fix.upstream.replyWithType("audio/mpeg", "audio")
	if w := fix.do(t, http.MethodPost, "/v1/audio/speech", fix.token,
		`{"model":"`+tts.DisplayName+`","input":"read this aloud"}`); w.Code != http.StatusOK {
		t.Fatalf("speech: %d %s", w.Code, w.Body.String())
	}
	if guardCalls != 1 || releases != 1 || len(reserved) != 1 || reserved[0] != 1 {
		t.Errorf("success guard calls=%d releases=%d reserved=%v, want one reservation of one released once",
			guardCalls, releases, reserved)
	}
	if len(prompts) != 1 || prompts[0] != "read this aloud" {
		t.Errorf("BeforeTurn prompts = %v, want the speech input", prompts)
	}

	fix.upstream.replyWithType("application/json", `{"text":"hi"}`)
	if w := postTranscription(t, fix, fix.token, asr.DisplayName, "transcription hint", []byte("audio"), "a.wav", "audio/wav"); w.Code != http.StatusOK {
		t.Fatalf("transcriptions: %d %s", w.Code, w.Body.String())
	}
	if guardCalls != 2 || releases != 2 || reserved[1] != 1 {
		t.Errorf("transcriptions guard calls=%d releases=%d reserved=%v", guardCalls, releases, reserved)
	}
	if len(prompts) != 2 || prompts[1] != "transcription hint" {
		t.Errorf("BeforeTurn prompts = %v, want prompt field", prompts)
	}

	fix.upstream.replyWithType("application/json", `{"text":"hi"}`)
	if w := postTranscription(t, fix, fix.token, asr.DisplayName, "", []byte("audio"), "recording.wav", "audio/wav"); w.Code != http.StatusOK {
		t.Fatalf("transcriptions without prompt: %d %s", w.Code, w.Body.String())
	}
	if len(prompts) != 3 || prompts[2] != "recording.wav" {
		t.Errorf("BeforeTurn prompts = %v, want filename fallback", prompts)
	}

	// An upstream failure still releases the one request it reserved.
	fix.upstream.fail(http.StatusBadGateway, `{"error":{"message":"down"}}`)
	if w := fix.do(t, http.MethodPost, "/v1/audio/speech", fix.token,
		`{"model":"`+tts.DisplayName+`","input":"hello"}`); w.Code != http.StatusBadGateway {
		t.Fatalf("failed speech: %d %s", w.Code, w.Body.String())
	}
	if guardCalls != 4 || releases != 4 || reserved[3] != 1 {
		t.Errorf("failed speech guard calls=%d releases=%d reserved=%v", guardCalls, releases, reserved)
	}
}

func TestTranscriptionsRequestOverrideWinsButModelAndFileStay(t *testing.T) {
	fix := newFixture(t)
	record, err := fix.models.Create(context.Background(), model.CreateInput{
		ProviderID: fix.model.ProviderID, ModelID: "whisper-upstream", DisplayName: "Whisper", Enabled: true,
		Capabilities:    model.Capabilities{SupportsASR: true},
		RequestOverride: `{"model":"hijack","file":"hijack","language":"fr","temperature":"0.2","extra_field":null}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	fix.upstream.replyWithType("application/json", `{"text":"bonjour"}`)

	w := postTranscription(t, fix, fix.token, record.DisplayName, "", []byte("audio-bytes"), "clip.wav", "audio/wav")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}
	upstreamType := fix.upstream.receivedHeaders().Get("Content-Type")
	_, params, err := mime.ParseMediaType(upstreamType)
	if err != nil {
		t.Fatal(err)
	}
	form, err := multipart.NewReader(strings.NewReader(fix.upstream.receivedRaw()), params["boundary"]).ReadForm(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	defer form.RemoveAll()
	if got := form.Value["model"]; len(got) != 1 || got[0] != "whisper-upstream" {
		t.Errorf("model = %v, want whisper-upstream", got)
	}
	if got := form.Value["language"]; len(got) != 1 || got[0] != "fr" {
		t.Errorf("language = %v, want fr from override", got)
	}
	if got := form.Value["temperature"]; len(got) != 1 || got[0] != "0.2" {
		t.Errorf("temperature = %v, want 0.2 from override", got)
	}
	if _, present := form.Value["extra_field"]; present {
		t.Errorf("null override did not remove extra_field: %v", form.Value)
	}
	if files := form.File["file"]; len(files) != 1 || files[0].Filename != "clip.wav" {
		t.Errorf("file part = %v, want the caller's file kept", form.File["file"])
	}
}

func TestModelsListingStillIncludesAudioModels(t *testing.T) {
	fix := newFixture(t)
	tts := audioModel(t, fix, "tts-upstream", true, false)
	asr := audioModel(t, fix, "whisper-upstream", false, true)

	w := fix.do(t, http.MethodGet, "/v1/models", fix.token, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", w.Code, w.Body.String())
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, entry := range payload.Data {
		seen[entry.ID] = true
	}
	if !seen[tts.ModelID] || !seen[asr.ModelID] {
		t.Errorf("/v1/models listed %v, want both audio models %q and %q", payload.Data, tts.ModelID, asr.ModelID)
	}
}

func TestAudioRejectsProviderNonAudioSuccessfulBody(t *testing.T) {
	fix := newFixture(t)
	tts := audioModel(t, fix, "tts-upstream", true, false)
	asr := audioModel(t, fix, "whisper-upstream", false, true)

	cases := []struct {
		name        string
		contentType string
		body        string
		transcribe  bool
	}{
		{"speech html login page", "text/html", "<html>login https://internal.example</html>", false},
		{"speech json error envelope", "application/json", `{"error":{"message":"secret https://internal.example"}}`, false},
		{"transcription html login page", "text/html", "<html>login https://internal.example</html>", true},
		{"transcription json error envelope", "application/json", `{"error":{"message":"upstream error http://provider.internal secret sk-mock-upstream-secret-123"}}`, true},
	}
	for _, tc := range cases {
		fix.upstream.replyWithType(tc.contentType, tc.body)
		var w *httptest.ResponseRecorder
		if tc.transcribe {
			w = postTranscription(t, fix, fix.token, asr.DisplayName, "", []byte("audio"), "a.wav", "audio/wav")
		} else {
			w = fix.do(t, http.MethodPost, "/v1/audio/speech", fix.token,
				`{"model":"`+tts.DisplayName+`","input":"hello"}`)
		}
		if w.Code != http.StatusBadGateway || errorCode(t, w) != "provider_error" {
			t.Errorf("%s: status %d body %s, want 502 provider_error", tc.name, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "internal.example") || strings.Contains(w.Body.String(), "login") || strings.Contains(w.Body.String(), "secret") {
			t.Errorf("%s: provider content reached the caller: %s", tc.name, w.Body.String())
		}
		records := fix.turns()
		last := records[len(records)-1]
		if last.Status != chat.StatusError || last.Credits != 0 || last.ErrorCode != "provider_error" {
			t.Errorf("%s: record = %+v, want error/provider_error with no credits", tc.name, last)
		}
	}
}

func TestAudioEndpointsRefuseAnthropicProvider(t *testing.T) {
	ctx := context.Background()
	fix := newFixture(t)
	anthropic, err := fix.providers.Create(ctx, provider.CreateInput{
		Name: "Anthropic Audio", Kind: adapter.KindAnthropic,
		BaseURL: fix.upstream.server.URL, APIKey: "sk-ant", Enabled: true,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	tts, err := fix.models.Create(ctx, model.CreateInput{
		ProviderID: anthropic.ID, ModelID: "tts-ant", DisplayName: "Anthropic TTS", Enabled: true,
		Capabilities: model.Capabilities{SupportsTTS: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	asr, err := fix.models.Create(ctx, model.CreateInput{
		ProviderID: anthropic.ID, ModelID: "asr-ant", DisplayName: "Anthropic ASR", Enabled: true,
		Capabilities: model.Capabilities{SupportsASR: true},
	})
	if err != nil {
		t.Fatal(err)
	}

	w := fix.do(t, http.MethodPost, "/v1/audio/speech", fix.token,
		`{"model":"`+tts.DisplayName+`","input":"hello"}`)
	if w.Code != http.StatusBadRequest || errorCode(t, w) != "audio_unsupported" {
		t.Errorf("anthropic speech: %d %s", w.Code, w.Body.String())
	}
	w = postTranscription(t, fix, fix.token, asr.DisplayName, "", []byte("audio"), "a.wav", "audio/wav")
	if w.Code != http.StatusBadRequest || errorCode(t, w) != "audio_unsupported" {
		t.Errorf("anthropic transcriptions: %d %s", w.Code, w.Body.String())
	}
	if got := fix.upstream.received(); got != nil {
		t.Errorf("anthropic audio calls reached the upstream: %v", got)
	}
}

func TestAudioEndpointsAuthMatrixAndRouting(t *testing.T) {
	ctx := context.Background()
	fix := newFixture(t)
	tts := audioModel(t, fix, "tts-upstream", true, false)
	speechBody := `{"model":"` + tts.DisplayName + `","input":"hello"}`

	// Paused key.
	keyRecord, pausedToken, err := fix.keys.IssueModels(ctx, fix.account.ID, "paused-audio", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	paused := true
	if _, err := fix.keys.Update(ctx, fix.account.ID, keyRecord.ID, apikey.Update{Disabled: &paused}); err != nil {
		t.Fatal(err)
	}
	if w := fix.do(t, http.MethodPost, "/v1/audio/speech", pausedToken, speechBody); w.Code != http.StatusUnauthorized || errorCode(t, w) != "api_key_paused" {
		t.Errorf("paused key: %d %s", w.Code, w.Body.String())
	}

	// Banned account.
	disabled, reason := user.StatusDisabled, "spam"
	if _, err := fix.users.UpdateAdminFields(ctx, nil, fix.account.ID, user.AdminUpdate{
		Status: &disabled, BanReason: &reason,
	}); err != nil {
		t.Fatal(err)
	}
	if w := fix.do(t, http.MethodPost, "/v1/audio/speech", fix.token, speechBody); w.Code != http.StatusForbidden || errorCode(t, w) != "account_banned" {
		t.Errorf("banned user: %d %s", w.Code, w.Body.String())
	}
	active := user.StatusActive
	if _, err := fix.users.UpdateAdminFields(ctx, nil, fix.account.ID, user.AdminUpdate{Status: &active}); err != nil {
		t.Fatal(err)
	}

	// API restricted account.
	if _, err := fix.users.UpdateAPIRestriction(ctx, nil, fix.account.ID, true, time.Now().Add(time.Hour).UnixMilli(), "review"); err != nil {
		t.Fatal(err)
	}
	if w := fix.do(t, http.MethodPost, "/v1/audio/speech", fix.token, speechBody); w.Code != http.StatusForbidden || errorCode(t, w) != "api_restricted" {
		t.Errorf("api restricted: %d %s", w.Code, w.Body.String())
	}
	if _, err := fix.users.UpdateAPIRestriction(ctx, nil, fix.account.ID, true, time.Now().Add(-time.Minute).UnixMilli(), "review"); err != nil {
		t.Fatal(err)
	}

	// Group without API access.
	enabled := false
	if _, err := fix.groups.Update(ctx, nil, fix.openGroup.ID, group.Update{APIAccess: &enabled}); err != nil {
		t.Fatal(err)
	}
	if w := fix.do(t, http.MethodPost, "/v1/audio/speech", fix.token, speechBody); w.Code != http.StatusUnauthorized || errorCode(t, w) != "invalid_api_key" {
		t.Errorf("group without api access: %d %s", w.Code, w.Body.String())
	}
	enabled = true
	if _, err := fix.groups.Update(ctx, nil, fix.openGroup.ID, group.Update{APIAccess: &enabled}); err != nil {
		t.Fatal(err)
	}

	if got := fix.upstream.received(); got != nil {
		t.Fatalf("refused audio calls reached the upstream: %v", got)
	}

	// API name and a one-hop route resolve the same way they do for chat.
	target, err := fix.models.Create(ctx, model.CreateInput{
		ProviderID: fix.model.ProviderID, ModelID: "tts-upstream-target", DisplayName: "Target Voice",
		Enabled: true, Capabilities: model.Capabilities{SupportsTTS: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	source, err := fix.models.Create(ctx, model.CreateInput{
		ProviderID: fix.model.ProviderID, ModelID: "tts-source-upstream", DisplayName: "Source Voice",
		APIName: "voice-alias", RouteToID: target.ID, Enabled: true,
		Capabilities: model.Capabilities{SupportsTTS: true},
		Weights:      model.Weights{Request: 3.5},
	})
	if err != nil {
		t.Fatal(err)
	}
	fix.upstream.replyWithType("audio/mpeg", "audio")
	w := fix.do(t, http.MethodPost, "/v1/audio/speech", fix.token,
		`{"model":"voice-alias","input":"hello"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("routed audio name: %d %s", w.Code, w.Body.String())
	}
	if sent := fix.upstream.received(); sent["model"] != target.ModelID {
		t.Errorf("upstream model = %v, want route target %q", sent["model"], target.ModelID)
	}
	records := fix.turns()
	if len(records) != 1 || records[0].Model.ID != source.ID || records[0].Credits != 3.5 {
		t.Errorf("records = %+v, want the source row billed at 3.5", records)
	}
}

func TestTranscriptionsForwardOnlyTheFirstFilePart(t *testing.T) {
	fix := newFixture(t)
	asr := audioModel(t, fix, "whisper-upstream", false, true)
	fix.upstream.replyWithType("application/json", `{"text":"ok"}`)

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	_ = writer.WriteField("model", asr.DisplayName)
	for _, name := range []string{"first.wav", "second.wav"} {
		part, err := writer.CreateFormFile("file", name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write([]byte(name + "-bytes"))
	}
	_ = writer.Close()
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", &body)
	req.Header.Set("Authorization", "Bearer "+fix.token)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	w := httptest.NewRecorder()
	fix.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("transcriptions with two files: %d %s", w.Code, w.Body.String())
	}

	upstreamType := fix.upstream.receivedHeaders().Get("Content-Type")
	_, params, err := mime.ParseMediaType(upstreamType)
	if err != nil {
		t.Fatal(err)
	}
	form, err := multipart.NewReader(strings.NewReader(fix.upstream.receivedRaw()), params["boundary"]).ReadForm(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	defer form.RemoveAll()
	files := form.File["file"]
	if len(files) != 1 {
		t.Fatalf("upstream file parts = %d, want only the first", len(files))
	}
	if files[0].Filename != "first.wav" {
		t.Errorf("upstream filename = %q, want first.wav", files[0].Filename)
	}
	f, err := files[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(f)
	_ = f.Close()
	if string(got) != "first.wav-bytes" {
		t.Errorf("upstream file bytes = %q, want first.wav-bytes", got)
	}
}

func TestAudioStreamFailureClassification(t *testing.T) {
	record := func(h *Handlers, w http.ResponseWriter, r *http.Request, body io.Reader) chat.TurnRecord {
		var got chat.TurnRecord
		h.OnTurn = func(_ context.Context, rec chat.TurnRecord) { got = rec }
		resolved := model.Resolved{Model: model.Model{ID: "m", DisplayName: "Voice", Weights: model.Weights{Request: 2.5}}}
		err := h.streamAudio(w, r, caller{account: user.User{ID: "u1"}}, resolved, "req-1", time.Now(),
			&adapter.AudioResponse{ContentType: "audio/mpeg", Body: io.NopCloser(body)})
		if err != nil {
			t.Fatalf("streamAudio returned %v, want nil after committing the response", err)
		}
		return got
	}

	t.Run("normal success", func(t *testing.T) {
		h := &Handlers{}
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", nil)
		got := record(h, w, r, strings.NewReader("audio-bytes"))
		if got.Status != chat.StatusOK || got.Credits != 2.5 || got.ErrorCode != "" {
			t.Errorf("record = %+v, want ok with 2.5 credits", got)
		}
		if w.Body.String() != "audio-bytes" || w.Header().Get("Content-Type") != "audio/mpeg" {
			t.Errorf("response = %q type %q", w.Body.String(), w.Header().Get("Content-Type"))
		}
	})

	t.Run("write error is an abort", func(t *testing.T) {
		h := &Handlers{}
		w := &failingAudioWriter{}
		r := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", nil)
		got := record(h, w, r, strings.NewReader("audio-bytes"))
		if got.Status != chat.StatusAborted || got.ErrorCode != "cancelled" || got.Credits != 0 {
			t.Errorf("record = %+v, want aborted/cancelled with no credits", got)
		}
	})

	t.Run("provider read error stays an error even when the client cancelled", func(t *testing.T) {
		h := &Handlers{}
		w := httptest.NewRecorder()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		r := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", nil).WithContext(ctx)
		reader := &failingAudioReader{}
		got := record(h, w, r, reader)
		if got.Status != chat.StatusError || got.ErrorCode != "provider_error" || got.Credits != 0 {
			t.Errorf("record = %+v, want error/provider_error with no credits", got)
		}
	})
}

type failingAudioWriter struct {
	header http.Header
	status int
}

func (w *failingAudioWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *failingAudioWriter) WriteHeader(status int) { w.status = status }

func (w *failingAudioWriter) Write([]byte) (int, error) {
	return 0, errors.New("client gone")
}

type failingAudioReader struct {
	sent bool
}

func (r *failingAudioReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, "part"), nil
	}
	return 0, &adapter.Error{Kind: adapter.ErrorUpstream, Message: "provider detail"}
}
