package compat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/chat"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
)

// maxAudioUploadBytes caps a transcription upload. Audio files are much larger
// than chat bodies, but 25 MiB covers ordinary voice notes and meeting clips
// while keeping the parsed file and the rebuilt multipart form bounded in
// memory. A whole instance setting would be more knobs than the endpoint needs.
const maxAudioUploadBytes = 25 << 20

// Files larger than this go to temporary files instead of staying whole in
// memory inside the parsed form. The handler still reads the one file into
// memory to rebuild the outbound form, so holding every upload twice is
// avoidable weight; RemoveAll below deletes any spilled files.
const audioFormMemoryBytes = 1 << 20

func (h *Handlers) speech(w http.ResponseWriter, r *http.Request, who caller) error {
	releasePlace, err := h.claimBody(w, r, who)
	if err != nil {
		return err
	}
	defer releasePlace()

	var fields map[string]json.RawMessage
	if err := httpx.DecodeJSONLenient(w, r, &fields, h.bodyLimit()); err != nil {
		var decided *httpx.Error
		if errors.As(err, &decided) {
			return apiError{
				status:  decided.Status,
				kind:    "invalid_request_error",
				code:    "invalid_body",
				message: decided.Message,
			}
		}
		return internalError(err)
	}
	// Nothing after this reads the body, so the place goes back before the
	// provider call instead of after it.
	releasePlace()

	var bodyModel string
	if raw, ok := fields["model"]; ok {
		_ = json.Unmarshal(raw, &bodyModel)
	}
	var input string
	rawInput, ok := fields["input"]
	if !ok || json.Unmarshal(rawInput, &input) != nil || strings.TrimSpace(input) == "" {
		return badRequest("input", "Input is required.")
	}

	resolved, err := h.authorize(r, who, bodyModel)
	if err != nil {
		return err
	}
	if !resolved.Model.SupportsTTS {
		return badRequest("model", "That model does not support speech synthesis.")
	}

	fields, err = mergeSpeechOverride(fields, resolved.Upstream.Extra())
	if err != nil {
		return err
	}

	if err := h.checkBeforeTurn(r.Context(), who, resolved, input); err != nil {
		return err
	}
	release, err := h.reserve(r.Context(), who, resolved, 1)
	if err != nil {
		return err
	}
	defer release()

	startedAt := time.Now()
	requestID := id.New()
	result, err := h.registry.Speech(r.Context(), resolved.Provider, adapter.SpeechRequest{
		Model:  resolved.Upstream.ModelID,
		Fields: fields,
	})
	if err != nil {
		h.recordAudio(r.Context(), who, resolved, requestID, startedAt, err)
		return translateUpstream(err)
	}
	return h.streamAudio(w, r, who, resolved, requestID, startedAt, result)
}

func (h *Handlers) transcriptions(w http.ResponseWriter, r *http.Request, who caller) error {
	releasePlace, err := h.claimBody(w, r, who)
	if err != nil {
		return err
	}
	defer releasePlace()

	if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		return badRequest("body", "Could not parse multipart form.")
	}
	// The body is capped before anything parses it. ParseMultipartForm's
	// argument is only where it stops holding parts in memory; without this
	// ceiling a sender could make it write unbounded temp files.
	r.Body = http.MaxBytesReader(w, r.Body, maxAudioUploadBytes)
	if err := r.ParseMultipartForm(audioFormMemoryBytes); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return apiError{
				status:  http.StatusRequestEntityTooLarge,
				kind:    "invalid_request_error",
				code:    "invalid_body",
				message: "That request is larger than this server accepts.",
			}
		}
		return badRequest("body", "Could not parse multipart form.")
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	modelName := firstFormValue(r.MultipartForm.Value, "model")
	fileHeaders := r.MultipartForm.File["file"]
	if len(fileHeaders) == 0 {
		return badRequest("file", "A file is required.")
	}
	header := fileHeaders[0]
	file, err := header.Open()
	if err != nil {
		return badRequest("file", "Could not read the audio file.")
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maxAudioUploadBytes+1))
	_ = file.Close()
	if readErr != nil {
		return badRequest("file", "Could not read the audio file.")
	}
	if len(data) == 0 {
		return badRequest("file", "The audio file is empty.")
	}

	names := make([]string, 0, len(r.MultipartForm.Value))
	for name := range r.MultipartForm.Value {
		if name == "model" || name == "file" {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	fields := make([]adapter.TranscriptionField, 0, len(names))
	for _, name := range names {
		for _, value := range r.MultipartForm.Value[name] {
			fields = append(fields, adapter.TranscriptionField{Name: name, Value: value})
		}
	}
	prompt := strings.TrimSpace(firstFormValue(r.MultipartForm.Value, "prompt"))
	if prompt == "" {
		prompt = header.Filename
	}
	releasePlace()

	resolved, err := h.authorize(r, who, modelName)
	if err != nil {
		return err
	}
	if !resolved.Model.SupportsASR {
		return badRequest("model", "That model does not support audio transcription.")
	}

	fields, err = mergeTranscriptionOverride(fields, resolved.Upstream.Extra())
	if err != nil {
		return err
	}

	if err := h.checkBeforeTurn(r.Context(), who, resolved, prompt); err != nil {
		return err
	}
	release, err := h.reserve(r.Context(), who, resolved, 1)
	if err != nil {
		return err
	}
	defer release()

	startedAt := time.Now()
	requestID := id.New()
	result, err := h.registry.Transcribe(r.Context(), resolved.Provider, adapter.TranscriptionRequest{
		Model:  resolved.Upstream.ModelID,
		Fields: fields,
		File: adapter.TranscriptionFile{
			FieldName:   "file",
			Filename:    header.Filename,
			ContentType: header.Header.Get("Content-Type"),
			Data:        data,
		},
	})
	if err != nil {
		h.recordAudio(r.Context(), who, resolved, requestID, startedAt, err)
		return translateUpstream(err)
	}
	return h.streamAudio(w, r, who, resolved, requestID, startedAt, result)
}

// streamAudio copies an upstream audio answer to the caller while preserving
// its Content-Type, then records the turn. Both endpoints use it so speech and
// transcription charge and fail the same way.
func (h *Handlers) streamAudio(
	w http.ResponseWriter, r *http.Request, who caller,
	resolved model.Resolved, requestID string, startedAt time.Time, result *adapter.AudioResponse,
) error {
	defer result.Body.Close()
	if result.ContentType != "" {
		w.Header().Set("Content-Type", result.ContentType)
	}
	w.WriteHeader(http.StatusOK)
	failure, clientGone := copyAudioStream(w, result.Body)
	if failure != nil {
		// A write failure is the caller hanging up. A provider read failure is
		// still the provider's failure even if the caller also cancelled, so it
		// must not be rewritten into an abort. Transport read errors arrive
		// unwrapped, so classify them as upstream faults for the ledger.
		gone := abandoned(clientGone, r, failure)
		final := abortedWhenGone(failure, gone)
		if !gone {
			var upstream *adapter.Error
			if !errors.As(final, &upstream) {
				final = &adapter.Error{Kind: adapter.ErrorUpstream, Message: "The provider's audio stream failed: " + final.Error()}
			}
		}
		status, code := turnOutcome(final)
		slog.ErrorContext(r.Context(), "audio stream failed",
			"code", code, "status", string(status), "error", final)
		h.recordAudio(r.Context(), who, resolved, requestID, startedAt, final)
		// The status line and audio bytes are already on the wire; returning an
		// error here would append a JSON envelope to the audio the caller is
		// reading. The failure is recorded so it is still billed as a failure.
		return nil
	}
	h.recordAudio(r.Context(), who, resolved, requestID, startedAt, nil)
	return nil
}

// copyAudioStream copies one upstream audio answer to the caller and reports
// which side failed: a write error means the caller is gone; a read error is
// the provider's and stays an error even if the caller also hangs up.
func copyAudioStream(w http.ResponseWriter, body io.Reader) (failure error, clientGone bool) {
	buffer := make([]byte, 32*1024)
	for {
		n, readErr := body.Read(buffer)
		if n > 0 {
			if _, writeErr := w.Write(buffer[:n]); writeErr != nil {
				return writeErr, true
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil, false
			}
			return readErr, false
		}
	}
}

// recordAudio settles an audio call the way record settles a completion, with
// one fixed charge per request.
//
// Audio models carry a per-request price rather than token rates, so the whole
// charge is CalculateCost on an empty usage at the default multiplier: recordTurn
// applies the group multiplier once, the same arithmetic guard reserves with
// pictures=1 and ImageTurnRecord uses. Usage stays zero so recordTurn does not
// recompute the charge from tokens, and failed calls record zero credits so the
// reservation is returned in full.
func (h *Handlers) recordAudio(
	ctx context.Context, who caller, resolved model.Resolved,
	requestID string, startedAt time.Time, failure error,
) {
	if h.OnTurn == nil {
		return
	}
	status, code := turnOutcome(failure)
	var (
		credits    float64
		costMicros int64
	)
	if status == chat.StatusOK {
		cost := resolved.Model.CalculateCost(adapter.Usage{}, 1)
		credits = cost.Credits
		costMicros = cost.CostMicros
	}

	// Detached like record: the provider may already have delivered the audio
	// or been billed for it, so the entry is owed either way.
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), chat.SaveBudget)
	defer cancel()

	h.OnTurn(recordCtx, chat.TurnRecord{
		User:         who.account,
		Model:        resolved.Model,
		ProviderID:   resolved.Provider.ID,
		ProviderName: resolved.Provider.Name,
		RequestID:    requestID,
		Credits:      credits,
		CostMicros:   costMicros,
		Status:       status,
		ErrorCode:    code,
		StartedAt:    startedAt,
		FinishedAt:   time.Now(),
	})
}

func firstFormValue(values map[string][]string, name string) string {
	if list := values[name]; len(list) > 0 {
		return strings.TrimSpace(list[0])
	}
	return ""
}

// mergeSpeechOverride folds the operator's request override into the caller's
// JSON fields. null removes a field, matching the chat adapter's override; the
// model field is never overridden because the upstream id is decided by routing.
func mergeSpeechOverride(fields map[string]json.RawMessage, override map[string]any) (map[string]json.RawMessage, error) {
	if len(override) == 0 {
		return fields, nil
	}
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	for key, value := range override {
		if key == "model" {
			continue
		}
		if value == nil {
			delete(fields, key)
			continue
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, internalError(err)
		}
		fields[key] = encoded
	}
	return fields, nil
}

// mergeTranscriptionOverride folds request override values into the form
// fields. The model and file parts cannot be replaced from an override, and a
// null value removes the named field.
func mergeTranscriptionOverride(fields []adapter.TranscriptionField, override map[string]any) ([]adapter.TranscriptionField, error) {
	if len(override) == 0 {
		return fields, nil
	}
	keys := make([]string, 0, len(override))
	for key := range override {
		if key == "model" || key == "file" {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := override[key]
		next := make([]adapter.TranscriptionField, 0, len(fields)+1)
		for _, field := range fields {
			if field.Name != key {
				next = append(next, field)
			}
		}
		if value != nil {
			var text string
			switch typed := value.(type) {
			case string:
				text = typed
			default:
				encoded, err := json.Marshal(value)
				if err != nil {
					return nil, internalError(err)
				}
				text = string(encoded)
			}
			next = append(next, adapter.TranscriptionField{Name: key, Value: text})
		}
		fields = next
	}
	return fields, nil
}
