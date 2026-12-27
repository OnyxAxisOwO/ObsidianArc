package adapter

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
	"strings"
	"testing"
	"time"
)

func TestAudioEndpointResolution(t *testing.T) {
	cases := []struct {
		in         string
		speech     string
		transcribe string
	}{
		{
			"https://api.openai.com",
			"https://api.openai.com/v1/audio/speech",
			"https://api.openai.com/v1/audio/transcriptions",
		},
		{
			"https://api.openai.com/v1/",
			"https://api.openai.com/v1/audio/speech",
			"https://api.openai.com/v1/audio/transcriptions",
		},
		{
			"https://api.openai.com/v1/chat/completions",
			"https://api.openai.com/v1/audio/speech",
			"https://api.openai.com/v1/audio/transcriptions",
		},
		{
			"https://api.openai.com/v1/audio/speech",
			"https://api.openai.com/v1/audio/speech",
			"https://api.openai.com/v1/audio/transcriptions",
		},
		{
			"https://api.openai.com/v1/audio/transcriptions",
			"https://api.openai.com/v1/audio/speech",
			"https://api.openai.com/v1/audio/transcriptions",
		},
		{
			"https://open.bigmodel.cn/api/paas/v4",
			"https://open.bigmodel.cn/api/paas/v4/audio/speech",
			"https://open.bigmodel.cn/api/paas/v4/audio/transcriptions",
		},
		{
			"https://v1.example.com",
			"https://v1.example.com/v1/audio/speech",
			"https://v1.example.com/v1/audio/transcriptions",
		},
		{
			"https://gateway.example.com/openai",
			"https://gateway.example.com/openai/v1/audio/speech",
			"https://gateway.example.com/openai/v1/audio/transcriptions",
		},
		{
			"https://api.openai.com/v1/chat/completions/",
			"https://api.openai.com/v1/audio/speech",
			"https://api.openai.com/v1/audio/transcriptions",
		},
		{
			"https://api.openai.com/v1/audio/speech/",
			"https://api.openai.com/v1/audio/speech",
			"https://api.openai.com/v1/audio/transcriptions",
		},
		{
			"https://api.openai.com/v1/images/generations",
			"https://api.openai.com/v1/audio/speech",
			"https://api.openai.com/v1/audio/transcriptions",
		},
		{
			"https://api.openai.com/v1/images/edits",
			"https://api.openai.com/v1/audio/speech",
			"https://api.openai.com/v1/audio/transcriptions",
		},
		{
			"https://api.openai.com/v1/audio",
			"https://api.openai.com/v1/audio/speech",
			"https://api.openai.com/v1/audio/transcriptions",
		},
		{
			"https://api.openai.com/v1/audio/",
			"https://api.openai.com/v1/audio/speech",
			"https://api.openai.com/v1/audio/transcriptions",
		},
	}
	for _, tc := range cases {
		if got := speechEndpoint(tc.in); got != tc.speech {
			t.Errorf("speechEndpoint(%q) = %q, want %q", tc.in, got, tc.speech)
		}
		if got := transcriptionsEndpoint(tc.in); got != tc.transcribe {
			t.Errorf("transcriptionsEndpoint(%q) = %q, want %q", tc.in, got, tc.transcribe)
		}
	}
}

func TestSpeechOpenAIForwardsFieldsAndReturnsAudio(t *testing.T) {
	audio := []byte{0xff, 0xfb, 0x90, 0x00, 0x01, 0x02}
	var gotPath, gotAuth, gotContentType string
	var gotBody map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotContentType = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write(audio)
	}))
	defer server.Close()

	reg := testRegistry()
	res, err := reg.Speech(context.Background(), Provider{
		Kind: KindOpenAI, BaseURL: server.URL + "/v1", APIKey: "sk-provider",
	}, SpeechRequest{
		Model: "upstream-tts",
		Fields: map[string]json.RawMessage{
			"model":       json.RawMessage(`"client-supplied"`),
			"input":       json.RawMessage(`"hello world"`),
			"voice":       json.RawMessage(`"alloy"`),
			"speed":       json.RawMessage(`1.25`),
			"extra_field": json.RawMessage(`{"nested":true}`),
		},
	})
	if err != nil {
		t.Fatalf("Speech: %v", err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}

	if gotPath != "/v1/audio/speech" {
		t.Errorf("path = %q, want /v1/audio/speech", gotPath)
	}
	if gotAuth != "Bearer sk-provider" {
		t.Errorf("Authorization = %q, want Bearer sk-provider", gotAuth)
	}
	if gotContentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", gotContentType)
	}
	if gotBody["model"] != "upstream-tts" {
		t.Errorf("upstream model = %v, want upstream-tts", gotBody["model"])
	}
	if gotBody["input"] != "hello world" || gotBody["voice"] != "alloy" || gotBody["speed"] != 1.25 {
		t.Errorf("forwarded fields = %v", gotBody)
	}
	extra, _ := gotBody["extra_field"].(map[string]any)
	if extra["nested"] != true {
		t.Errorf("extra_field was not preserved: %v", gotBody["extra_field"])
	}
	if res.ContentType != "audio/mpeg" {
		t.Errorf("Content-Type = %q, want audio/mpeg", res.ContentType)
	}
	if !bytes.Equal(body, audio) {
		t.Errorf("audio bytes = %v, want %v", body, audio)
	}
}

func TestSpeechFailuresAreClassified(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"secret endpoint https://internal.example"}}`)
	}))
	defer server.Close()

	reg := testRegistry()
	_, err := reg.Speech(context.Background(), Provider{
		Kind: KindOpenAI, BaseURL: server.URL, APIKey: "sk-provider",
	}, SpeechRequest{Model: "tts", Fields: map[string]json.RawMessage{"input": json.RawMessage(`"hi"`)}})
	var upstream *Error
	if !errors.As(err, &upstream) || upstream.Kind != ErrorRateLimit {
		t.Fatalf("err = %v, want rate limit classification", err)
	}
	if upstream.RetryAfter.String() != "7s" {
		t.Errorf("RetryAfter = %v, want 7s", upstream.RetryAfter)
	}
	if strings.Contains(upstream.PublicMessage(), "internal.example") {
		t.Errorf("public message leaked upstream detail: %s", upstream.PublicMessage())
	}
}

func TestTranscribeOpenAISendsMultipartAndPassesResponseThrough(t *testing.T) {
	fileBytes := []byte("RIFF\x24\x00\x00\x00WAVEfmt ")
	var (
		gotPath, gotAuth, gotContentType           string
		gotModel, gotLanguage, gotFormat, gotExtra string
		gotFilename, gotFileType                   string
		gotFile                                    []byte
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotContentType = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		_, params, err := mime.ParseMediaType(gotContentType)
		if err != nil {
			http.Error(w, "bad content type", http.StatusBadRequest)
			return
		}
		form, err := multipart.NewReader(r.Body, params["boundary"]).ReadForm(1 << 20)
		if err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		defer form.RemoveAll()
		gotModel = form.Value["model"][0]
		gotLanguage = form.Value["language"][0]
		gotFormat = form.Value["response_format"][0]
		gotExtra = form.Value["extra_field"][0]
		files := form.File["file"]
		if len(files) == 1 {
			fh := files[0]
			gotFilename = fh.Filename
			gotFileType = fh.Header.Get("Content-Type")
			f, _ := fh.Open()
			gotFile, _ = io.ReadAll(f)
			_ = f.Close()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"text":"hello world"}`)
	}))
	defer server.Close()

	reg := testRegistry()
	res, err := reg.Transcribe(context.Background(), Provider{
		Kind: KindOpenAI, BaseURL: server.URL + "/v1", APIKey: "sk-provider",
	}, TranscriptionRequest{
		Model: "upstream-whisper",
		Fields: []TranscriptionField{
			{Name: "language", Value: "en"},
			{Name: "response_format", Value: "json"},
			{Name: "extra_field", Value: "extra value"},
		},
		File: TranscriptionFile{
			FieldName: "file", Filename: "clip.wav", ContentType: "audio/wav", Data: fileBytes,
		},
	})
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)

	if gotPath != "/v1/audio/transcriptions" {
		t.Errorf("path = %q, want /v1/audio/transcriptions", gotPath)
	}
	if gotAuth != "Bearer sk-provider" {
		t.Errorf("Authorization = %q, want Bearer sk-provider", gotAuth)
	}
	if !strings.HasPrefix(gotContentType, "multipart/form-data; boundary=") {
		t.Errorf("Content-Type = %q, want multipart/form-data with boundary", gotContentType)
	}
	if gotModel != "upstream-whisper" || gotLanguage != "en" || gotFormat != "json" || gotExtra != "extra value" {
		t.Errorf("form values model=%q language=%q format=%q extra=%q", gotModel, gotLanguage, gotFormat, gotExtra)
	}
	if gotFilename != "clip.wav" || gotFileType != "audio/wav" || !bytes.Equal(gotFile, fileBytes) {
		t.Errorf("file part filename=%q type=%q bytes=%q", gotFilename, gotFileType, gotFile)
	}
	if res.ContentType != "application/json" || string(body) != `{"text":"hello world"}` {
		t.Errorf("response content-type=%q body=%q", res.ContentType, body)
	}
}

func TestTranscribePlainTextPassesThrough(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "hello world")
	}))
	defer server.Close()

	reg := testRegistry()
	res, err := reg.Transcribe(context.Background(), Provider{
		Kind: KindOpenAI, BaseURL: server.URL,
	}, TranscriptionRequest{
		Model: "whisper",
		File:  TranscriptionFile{FieldName: "file", Filename: "a.wav", ContentType: "audio/wav", Data: []byte("x")},
	})
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.ContentType != "text/plain; charset=utf-8" || string(body) != "hello world" {
		t.Errorf("content-type=%q body=%q", res.ContentType, body)
	}
}

func TestAudioEndpointsRefuseAnthropicWithoutCallingUpstream(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	defer server.Close()

	reg := testRegistry()
	p := Provider{Kind: KindAnthropic, BaseURL: server.URL, APIKey: "sk-ant"}
	_, err := reg.Speech(context.Background(), p, SpeechRequest{Model: "tts", Fields: map[string]json.RawMessage{"input": json.RawMessage(`"hi"`)}})
	var upstream *Error
	if !errors.As(err, &upstream) || upstream.Kind != ErrorAudioUnsupported {
		t.Fatalf("Speech err = %v, want audio unsupported", err)
	}
	_, err = reg.Transcribe(context.Background(), p, TranscriptionRequest{
		Model: "whisper",
		File:  TranscriptionFile{FieldName: "file", Filename: "a.wav", ContentType: "audio/wav", Data: []byte("x")},
	})
	if !errors.As(err, &upstream) || upstream.Kind != ErrorAudioUnsupported {
		t.Fatalf("Transcribe err = %v, want audio unsupported", err)
	}
	if calls != 0 {
		t.Errorf("anthropic provider called upstream %d times, want 0", calls)
	}
}

func TestAudioNon2xxIncludingRedirectIsRefused(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.example/v1/audio/speech", http.StatusFound)
	}))
	defer server.Close()

	reg := testRegistry()
	_, err := reg.Speech(context.Background(), Provider{
		Kind: KindOpenAI, BaseURL: server.URL, APIKey: "sk-provider",
	}, SpeechRequest{Model: "tts", Fields: map[string]json.RawMessage{"input": json.RawMessage(`"hi"`)}})
	var upstream *Error
	if !errors.As(err, &upstream) {
		t.Fatalf("302 err = %v, want a classified refusal rather than an audio response", err)
	}
}

func TestSpeechPreservesLargeIntegerParameters(t *testing.T) {
	var raw []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte("audio"))
	}))
	defer server.Close()

	reg := testRegistry()
	res, err := reg.Speech(context.Background(), Provider{
		Kind: KindOpenAI, BaseURL: server.URL, APIKey: "sk-provider",
	}, SpeechRequest{
		Model: "tts",
		Fields: map[string]json.RawMessage{
			"input": json.RawMessage(`"hi"`),
			"seed":  json.RawMessage(`9007199254740993`),
		},
	})
	if err != nil {
		t.Fatalf("Speech: %v", err)
	}
	_ = res.Body.Close()
	if !strings.Contains(string(raw), `"seed":9007199254740993`) {
		t.Errorf("large integer parameter was altered: %s", raw)
	}
}

func TestTranscribeNonASCIIFilenameStaysInPlainFilenameParameter(t *testing.T) {
	var raw []byte
	var contentType string
	var parsedName string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		contentType = r.Header.Get("Content-Type")
		_, params, err := mime.ParseMediaType(contentType)
		if err != nil {
			http.Error(w, "bad content type", http.StatusBadRequest)
			return
		}
		form, err := multipart.NewReader(bytes.NewReader(raw), params["boundary"]).ReadForm(1 << 20)
		if err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		defer form.RemoveAll()
		if files := form.File["file"]; len(files) == 1 {
			parsedName = files[0].Filename
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"text":"ok"}`)
	}))
	defer server.Close()

	reg := testRegistry()
	res, err := reg.Transcribe(context.Background(), Provider{
		Kind: KindOpenAI, BaseURL: server.URL, APIKey: "sk-provider",
	}, TranscriptionRequest{
		Model: "whisper",
		File:  TranscriptionFile{FieldName: "file", Filename: "会议.wav", ContentType: "audio/wav", Data: []byte("x")},
	})
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	_ = res.Body.Close()
	header := string(raw)
	if strings.Contains(header, "filename*=") {
		t.Errorf("disposition used filename*= instead of filename=: %s", header)
	}
	if !strings.Contains(header, `filename="会议.wav"`) {
		t.Errorf("raw multipart has no quoted UTF-8 filename: %s", header)
	}
	if parsedName != "会议.wav" {
		t.Errorf("upstream parsed filename %q, want 会议.wav (content-type %q)", parsedName, contentType)
	}
}

func TestAudioRejectsUnexpectedSuccessfulResponses(t *testing.T) {
	cases := []struct {
		name            string
		transcribe      bool
		status          int
		contentType     string
		contentEncoding string
		body            string
	}{
		{"speech html", false, http.StatusOK, "text/html", "", "<html>login</html>"},
		{"speech json error", false, http.StatusOK, "application/json", "", `{"error":"provider url"}`},
		{"speech text", false, http.StatusOK, "text/plain", "", "oops"},
		{"speech 204", false, http.StatusNoContent, "audio/mpeg", "", ""},
		{"speech 206", false, http.StatusPartialContent, "audio/mpeg", "", "part"},
		{"speech gzip", false, http.StatusOK, "audio/mpeg", "gzip", "compressed"},
		{"transcription html", true, http.StatusOK, "text/html", "", "<html>login</html>"},
		{"transcription audio", true, http.StatusOK, "audio/mpeg", "", "bytes"},
		{"transcription 204", true, http.StatusNoContent, "application/json", "", ""},
		{"transcription gzip", true, http.StatusOK, "application/json", "gzip", "compressed"},
		{"transcription deflate", true, http.StatusOK, "text/plain", "deflate", "compressed"},
		{"transcription br", true, http.StatusOK, "application/json", "br", "compressed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				if tc.contentEncoding != "" {
					w.Header().Set("Content-Encoding", tc.contentEncoding)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()

			reg := testRegistry()
			p := Provider{Kind: KindOpenAI, BaseURL: server.URL, APIKey: "sk-provider"}
			var err error
			if tc.transcribe {
				_, err = reg.Transcribe(context.Background(), p, TranscriptionRequest{
					Model: "whisper",
					File:  TranscriptionFile{FieldName: "file", Filename: "a.wav", ContentType: "audio/wav", Data: []byte("x")},
				})
			} else {
				_, err = reg.Speech(context.Background(), p, SpeechRequest{
					Model: "tts", Fields: map[string]json.RawMessage{"input": json.RawMessage(`"hi"`)},
				})
			}
			var upstream *Error
			if !errors.As(err, &upstream) || upstream.Kind != ErrorUpstream {
				t.Fatalf("err = %v, want an ErrorUpstream refusal", err)
			}
			if upstream.Status != tc.status {
				t.Errorf("Status = %d, want %d", upstream.Status, tc.status)
			}
			if strings.Contains(upstream.PublicMessage(), "login") || strings.Contains(upstream.PublicMessage(), "provider url") {
				t.Errorf("PublicMessage leaked upstream content: %s", upstream.PublicMessage())
			}
		})
	}
}

func TestAudioRejectsMissingContentType(t *testing.T) {
	for name, accept := range map[string]func(string) bool{
		"speech":        isSpeechResponseType,
		"transcription": isTranscriptionResponseType,
	} {
		response := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("bytes"))}
		_, err := audioResponse(Provider{Kind: KindOpenAI}, "https://provider.example/v1/audio", response, accept)
		var upstream *Error
		if !errors.As(err, &upstream) || upstream.Kind != ErrorUpstream {
			t.Errorf("%s: err = %v, want an upstream refusal for a missing content type", name, err)
		}
	}
}

func TestSpeechAcceptsOctetStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.WriteString(w, "bytes")
	}))
	defer server.Close()
	reg := testRegistry()
	res, err := reg.Speech(context.Background(), Provider{Kind: KindOpenAI, BaseURL: server.URL},
		SpeechRequest{Model: "tts", Fields: map[string]json.RawMessage{"input": json.RawMessage(`"hi"`)}})
	if err != nil {
		t.Fatalf("Speech: %v", err)
	}
	_ = res.Body.Close()
	if res.ContentType != "application/octet-stream" {
		t.Errorf("Content-Type = %q", res.ContentType)
	}
}

func TestAudioHTTPStatusClassifications(t *testing.T) {
	cases := []struct {
		status int
		kind   ErrorKind
	}{
		{http.StatusUnauthorized, ErrorAuth},
		{http.StatusForbidden, ErrorAuth},
		{http.StatusTooManyRequests, ErrorRateLimit},
		{http.StatusInternalServerError, ErrorUpstream},
		{http.StatusBadRequest, ErrorInvalidRequest},
		{http.StatusFound, ErrorInvalidRequest},
	}
	for _, tc := range cases {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tc.status >= 300 && tc.status < 400 {
				http.Redirect(w, r, "https://elsewhere.example", tc.status)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, `{"error":{"message":"detail"}}`)
		}))
		reg := testRegistry()
		_, err := reg.Speech(context.Background(), Provider{Kind: KindOpenAI, BaseURL: server.URL},
			SpeechRequest{Model: "tts", Fields: map[string]json.RawMessage{"input": json.RawMessage(`"hi"`)}})
		server.Close()
		var upstream *Error
		if !errors.As(err, &upstream) || upstream.Kind != tc.kind || upstream.Status != tc.status {
			t.Errorf("HTTP %d: err = %v, want kind %s status %d", tc.status, err, tc.kind, tc.status)
		}
	}
}

func TestAudioTimeoutAndCancellationAreClassified(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = io.WriteString(w, "late")
	}))
	defer slow.Close()

	reg := testRegistry()
	_, err := reg.Speech(context.Background(), Provider{
		Kind: KindOpenAI, BaseURL: slow.URL, Timeout: 20 * time.Millisecond,
	}, SpeechRequest{Model: "tts", Fields: map[string]json.RawMessage{"input": json.RawMessage(`"hi"`)}})
	var upstream *Error
	if !errors.As(err, &upstream) || upstream.Kind != ErrorNetwork {
		t.Errorf("timeout err = %v, want network classification", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = reg.Speech(ctx, Provider{Kind: KindOpenAI, BaseURL: slow.URL},
		SpeechRequest{Model: "tts", Fields: map[string]json.RawMessage{"input": json.RawMessage(`"hi"`)}})
	if !errors.As(err, &upstream) || upstream.Kind != ErrorCancelled {
		t.Errorf("cancelled err = %v, want cancelled classification", err)
	}
}

func TestTranscribeAcceptsTextualResponseTypes(t *testing.T) {
	cases := []struct {
		contentType string
		body        string
	}{
		{"application/json", `{"text":"WEBVTT transcript"}`},
		{"text/plain; charset=utf-8", "WEBVTT transcript"},
		{"text/vtt", "WEBVTT transcript"},
		{"text/srt", "WEBVTT transcript"},
		{"application/x-subrip", "WEBVTT transcript"},
		{"application/srt", "WEBVTT transcript"},
	}
	for _, tc := range cases {
		t.Run(tc.contentType, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()

			reg := testRegistry()
			res, err := reg.Transcribe(context.Background(), Provider{Kind: KindOpenAI, BaseURL: server.URL},
				TranscriptionRequest{
					Model: "whisper",
					File:  TranscriptionFile{FieldName: "file", Filename: "a.wav", ContentType: "audio/wav", Data: []byte("x")},
				})
			if err != nil {
				t.Fatalf("Transcribe(%s): %v", tc.contentType, err)
			}
			defer res.Body.Close()
			body, _ := io.ReadAll(res.Body)
			if res.ContentType != tc.contentType || string(body) != tc.body {
				t.Errorf("content-type=%q body=%q, want %q", res.ContentType, body, tc.body)
			}
		})
	}
}

func TestTranscribeValidatesJSONResponses(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		wantErr bool
	}{
		{"error object", `{"error":{"message":"provider secret http://internal"}}`, true},
		{"empty error object", `{"error":{}}`, true},
		{"error string", `{"error":"boom"}`, true},
		{"invalid json", `not json`, true},
		{"empty body", ``, true},
		{"null json", `null`, true},
		{"null error", `{"error":null,"text":"hello"}`, false},
		{"normal transcript", `{"text":"ok"}`, false},
		{"verbose json", `{"task":"transcribe","text":"ok","segments":[]}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()

			reg := testRegistry()
			res, err := reg.Transcribe(context.Background(), Provider{Kind: KindOpenAI, BaseURL: server.URL},
				TranscriptionRequest{
					Model: "whisper",
					File:  TranscriptionFile{FieldName: "file", Filename: "a.wav", ContentType: "audio/wav", Data: []byte("x")},
				})
			if tc.wantErr {
				var upstream *Error
				if !errors.As(err, &upstream) || upstream.Kind != ErrorUpstream {
					t.Fatalf("err = %v, want ErrorUpstream", err)
				}
				if strings.Contains(err.Error(), "provider secret") || strings.Contains(err.Error(), "http://internal") || strings.Contains(upstream.PublicMessage(), "provider secret") {
					t.Errorf("error leaked provider content: %v / %s", err, upstream.PublicMessage())
				}
				return
			}
			if err != nil {
				t.Fatalf("Transcribe: %v", err)
			}
			defer res.Body.Close()
			body, _ := io.ReadAll(res.Body)
			if string(body) != tc.body || res.ContentType != "application/json" {
				t.Errorf("content-type=%q body=%q, want the original %q", res.ContentType, body, tc.body)
			}
		})
	}
}

func TestTranscribeJSONErrorEnvelopeClosesBody(t *testing.T) {
	body := &trackingReadCloser{Reader: strings.NewReader(`{"error":{"message":"secret"}}`)}
	response := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       body,
	}
	_, err := audioResponse(Provider{Kind: KindOpenAI}, "https://provider.example/v1/audio/transcriptions", response, isTranscriptionResponseType)
	var upstream *Error
	if !errors.As(err, &upstream) || upstream.Kind != ErrorUpstream {
		t.Fatalf("err = %v, want ErrorUpstream", err)
	}
	if !body.closed {
		t.Error("rejected JSON error envelope body was not closed")
	}
}

func TestTranscribeFilenameEscapesQuotesBackslashesAndLineBreaks(t *testing.T) {
	stripLineBreaks := strings.NewReplacer("\r", "", "\n", "")
	filenames := []string{
		`a"b.c.wav`,
		`a\b.wav`,
		"会\"议\\w\r\nX: y",
	}
	for _, filename := range filenames {
		t.Run(filename, func(t *testing.T) {
			want := stripLineBreaks.Replace(filename)
			var raw []byte
			var parsed string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ = io.ReadAll(r.Body)
				_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if err != nil {
					http.Error(w, "bad content type", http.StatusBadRequest)
					return
				}
				form, err := multipart.NewReader(bytes.NewReader(raw), params["boundary"]).ReadForm(1 << 20)
				if err != nil {
					http.Error(w, "bad form", http.StatusBadRequest)
					return
				}
				defer form.RemoveAll()
				if files := form.File["file"]; len(files) == 1 {
					parsed = files[0].Filename
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"text":"ok"}`)
			}))
			defer server.Close()

			reg := testRegistry()
			res, err := reg.Transcribe(context.Background(), Provider{Kind: KindOpenAI, BaseURL: server.URL},
				TranscriptionRequest{
					Model: "whisper",
					File:  TranscriptionFile{FieldName: "file", Filename: filename, ContentType: "audio/wav", Data: []byte("x")},
				})
			if err != nil {
				t.Fatalf("Transcribe: %v", err)
			}
			_ = res.Body.Close()
			if parsed != want {
				t.Errorf("parsed filename = %q, want %q", parsed, want)
			}
			body := string(raw)
			if strings.Count(body, "filename=") != 1 {
				t.Errorf("expected exactly one filename parameter, raw body: %q", body)
			}
			if strings.Contains(body, "\r\nX: y") || strings.Contains(body, "\nX: y") {
				t.Errorf("line-break payload injected a header: %q", body)
			}
		})
	}
}

type trackingReadCloser struct {
	io.Reader
	closed bool
}

func (r *trackingReadCloser) Close() error {
	r.closed = true
	return nil
}

func TestAudioRejectsCompressedContentEncodingAndClosesBody(t *testing.T) {
	cases := []struct {
		name        string
		accept      func(string) bool
		contentType string
		encoding    string
	}{
		{"speech gzip", isSpeechResponseType, "audio/mpeg", "gzip"},
		{"speech deflate", isSpeechResponseType, "audio/wav", "deflate"},
		{"speech br", isSpeechResponseType, "audio/ogg", "br"},
		{"speech uppercase", isSpeechResponseType, "audio/mpeg", "GZIP"},
		{"speech mixed tokens", isSpeechResponseType, "audio/mpeg", "identity, gzip"},
		{"transcription gzip", isTranscriptionResponseType, "application/json", "gzip"},
		{"transcription deflate", isTranscriptionResponseType, "text/plain", "deflate"},
		{"transcription br", isTranscriptionResponseType, "text/vtt", "br"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := &trackingReadCloser{Reader: strings.NewReader("compressed")}
			response := &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"Content-Type":     {tc.contentType},
					"Content-Encoding": {tc.encoding},
				},
				Body: body,
			}
			_, err := audioResponse(Provider{Kind: KindOpenAI}, "https://provider.example/v1/audio", response, tc.accept)
			var upstream *Error
			if !errors.As(err, &upstream) || upstream.Kind != ErrorUpstream {
				t.Fatalf("err = %v, want an ErrorUpstream refusal", err)
			}
			if upstream.Status != http.StatusOK {
				t.Errorf("Status = %d, want 200", upstream.Status)
			}
			if !body.closed {
				t.Error("rejected compressed response body was not closed")
			}
			if strings.Contains(upstream.PublicMessage(), "gzip") || strings.Contains(upstream.PublicMessage(), "deflate") || strings.Contains(upstream.PublicMessage(), "compressed audio") {
				t.Errorf("PublicMessage leaked response detail: %s", upstream.PublicMessage())
			}
		})
	}
}

func TestAudioAcceptsIdentityContentEncoding(t *testing.T) {
	for name, accept := range map[string]func(string) bool{
		"speech":        isSpeechResponseType,
		"transcription": isTranscriptionResponseType,
	} {
		for _, encoding := range []string{"", "identity", "  Identity  "} {
			contentType, payload := "audio/mpeg", "bytes"
			if name == "transcription" {
				contentType, payload = "application/json", `{"text":"bytes"}`
			}
			body := &trackingReadCloser{Reader: strings.NewReader(payload)}
			header := http.Header{"Content-Type": {contentType}}
			if encoding != "" {
				header.Set("Content-Encoding", encoding)
			}
			response := &http.Response{StatusCode: http.StatusOK, Header: header, Body: body}
			res, err := audioResponse(Provider{Kind: KindOpenAI}, "https://provider.example/v1/audio", response, accept)
			if err != nil {
				t.Fatalf("%s encoding %q: %v", name, encoding, err)
			}
			got, readErr := io.ReadAll(res.Body)
			if readErr != nil || string(got) != payload {
				t.Errorf("%s encoding %q: body = %q, err %v, want %q", name, encoding, got, readErr, payload)
			}
			if name != "transcription" && body.closed {
				t.Errorf("%s encoding %q: accepted streaming body was closed", name, encoding)
			}
			_ = res.Body.Close()
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type failingReadCloser struct {
	err    error
	closed bool
}

func (r *failingReadCloser) Read([]byte) (int, error) { return 0, r.err }

func (r *failingReadCloser) Close() error {
	r.closed = true
	return nil
}

// An empty TTS answer must be refused before the caller can commit a 200 and
// bill for audio that never existed. Both an explicit zero length and a
// chunked response that ends before its first byte are empty.
func TestSpeechEmptyResponsesAreRejected(t *testing.T) {
	for _, tc := range []struct {
		name    string
		chunked bool
	}{
		{"zero content length", false},
		{"chunked immediate EOF", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "audio/mpeg")
				if !tc.chunked {
					w.Header().Set("Content-Length", "0")
				}
				w.WriteHeader(http.StatusOK)
				if tc.chunked {
					if flusher, ok := w.(http.Flusher); ok {
						flusher.Flush()
					}
				}
			}))
			defer server.Close()

			reg := testRegistry()
			res, err := reg.Speech(context.Background(), Provider{
				Kind: KindOpenAI, BaseURL: server.URL, APIKey: "sk-provider",
			}, SpeechRequest{Model: "tts", Fields: map[string]json.RawMessage{"input": json.RawMessage(`"hi"`)}})
			if err == nil {
				_ = res.Body.Close()
				t.Fatalf("Speech accepted an empty audio answer (Content-Type %q)", res.ContentType)
			}
			var upstream *Error
			if !errors.As(err, &upstream) || upstream.Kind != ErrorUpstream {
				t.Fatalf("Speech err = %v, want ErrorUpstream for an empty audio answer", err)
			}
			if upstream.Status != http.StatusOK {
				t.Errorf("Status = %d, want 200", upstream.Status)
			}
		})
	}
}

// A failure reading the first byte is an upstream failure, not a successful
// empty answer, and the provider body is closed.
func TestSpeechFirstReadFailureIsClassifiedAndClosesBody(t *testing.T) {
	body := &failingReadCloser{err: errors.New("provider connection reset")}
	reg := testRegistry()
	reg.client = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			Status:     "200 OK",
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"audio/mpeg"}},
			Body:       body,
			Request:    request,
		}, nil
	})}

	res, err := reg.Speech(context.Background(), Provider{
		Kind: KindOpenAI, BaseURL: "https://provider.example",
	}, SpeechRequest{Model: "tts", Fields: map[string]json.RawMessage{"input": json.RawMessage(`"hi"`)}})
	if err == nil {
		_ = res.Body.Close()
		t.Fatalf("Speech accepted a response whose first read failed")
	}
	var upstream *Error
	if !errors.As(err, &upstream) || upstream.Kind != ErrorUpstream {
		t.Fatalf("Speech err = %v, want ErrorUpstream", err)
	}
	if !body.closed {
		t.Error("first-read failure did not close the provider body")
	}
}

// The peeked byte is delivered unchanged and closing the returned stream still
// closes the provider's original body.
func TestSpeechDeliversOneByteAndKeepsOriginalClose(t *testing.T) {
	payload := []byte{0xff}
	body := &trackingReadCloser{Reader: bytes.NewReader(payload)}
	reg := testRegistry()
	reg.client = &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			Status:     "200 OK",
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"audio/mpeg"}},
			Body:       body,
			Request:    request,
		}, nil
	})}

	res, err := reg.Speech(context.Background(), Provider{
		Kind: KindOpenAI, BaseURL: "https://provider.example",
	}, SpeechRequest{Model: "tts", Fields: map[string]json.RawMessage{"input": json.RawMessage(`"hi"`)}})
	if err != nil {
		t.Fatalf("Speech: %v", err)
	}
	got, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("body = %q, want the single byte %q", got, payload)
	}
	if body.closed {
		t.Error("provider body closed before the caller finished reading")
	}
	if err := res.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if !body.closed {
		t.Error("closing the delivered body did not close the provider body")
	}
}

// A normal chunked stream keeps its first byte and every later chunk intact.
func TestSpeechStreamsChunkedAudio(t *testing.T) {
	chunks := []string{"\xff", "\xfb", "rest-of-audio"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		for _, chunk := range chunks {
			_, _ = io.WriteString(w, chunk)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer server.Close()

	reg := testRegistry()
	res, err := reg.Speech(context.Background(), Provider{
		Kind: KindOpenAI, BaseURL: server.URL,
	}, SpeechRequest{Model: "tts", Fields: map[string]json.RawMessage{"input": json.RawMessage(`"hi"`)}})
	if err != nil {
		t.Fatalf("Speech: %v", err)
	}
	defer res.Body.Close()
	got, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Join(chunks, ""); string(got) != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

// The non-empty rule belongs to speech only: a silent transcription may
// legitimately return an empty plain-text response.
func TestTranscribeEmptyPlainTextPassesThrough(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	reg := testRegistry()
	res, err := reg.Transcribe(context.Background(), Provider{
		Kind: KindOpenAI, BaseURL: server.URL,
	}, TranscriptionRequest{
		Model: "whisper",
		File:  TranscriptionFile{FieldName: "file", Filename: "silence.wav", ContentType: "audio/wav", Data: []byte("x")},
	})
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) != 0 || res.ContentType != "text/plain; charset=utf-8" {
		t.Errorf("empty transcription = content-type %q body %q, want empty text/plain", res.ContentType, body)
	}
}
