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
