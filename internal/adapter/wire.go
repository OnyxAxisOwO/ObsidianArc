package adapter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/text"
)

// Shared plumbing: base-URL handling, the Server-Sent Events reader, inline
// reasoning extraction, and the error-body parser. Both adapters use all of
// it; none of it is specific to either protocol.

// MaxErrorBodyBytes bounds how much of a failed response is read. A provider
// returning a megabyte of HTML on an error should not cost us a megabyte of
// memory per failed request.
const MaxErrorBodyBytes = 32 * 1024

const (
	// MaxResponseBytes is the most one upstream response is read for, stream
	// or document. A normal answer is kilobytes and a very long one a few
	// megabytes; this sits well above anything a real generation produces and
	// exists so that a provider (or a hostile base URL an administrator was
	// talked into) cannot make a request cost unbounded memory by never
	// ending, or by answering with one enormous document. A client-level
	// timeout cannot do it: it would cut a long stream short, and a fast
	// link moves gigabytes inside any deadline a long stream is allowed.
	MaxResponseBytes = 64 << 20
	// MaxToolArgumentBytes is the most one tool call's arguments may grow to.
	MaxToolArgumentBytes = 8 << 20
)

// responseLimit is MaxResponseBytes, a variable only so a test can reach it
// without streaming sixty-four megabytes.
var responseLimit int64 = MaxResponseBytes

// errResponseTooLarge is what responseTooLarge wraps, so a caller can tell
// the ceiling from any other read failure.
var errResponseTooLarge = errors.New("adapter: response exceeds the size ceiling")

// A new value each time: an *Error is mutable, and these cross goroutines.
func responseTooLarge() *Error {
	return &Error{
		Kind:    ErrorUpstream,
		Message: "The provider's response was larger than this server will read.",
		cause:   errResponseTooLarge,
	}
}

func toolArgumentsTooLarge() *Error {
	return &Error{
		Kind:    ErrorUpstream,
		Message: "The model produced tool-call arguments larger than this server will accept.",
	}
}

// limitedReader fails, rather than ending quietly, once more than max bytes
// have been read: a plain io.LimitReader reports EOF, which a stream reader
// takes for a complete answer and a decoder for a truncated document.
type limitedReader struct {
	r    io.Reader
	left int64
}

func newLimitedReader(r io.Reader, max int64) *limitedReader {
	return &limitedReader{r: r, left: max}
}

func (l *limitedReader) Read(p []byte) (int, error) {
	// One byte of look-ahead, so a response of exactly max bytes is not
	// mistaken for one that goes on.
	if int64(len(p)) > l.left+1 {
		p = p[:l.left+1]
	}
	n, err := l.r.Read(p)
	if int64(n) > l.left {
		n = int(l.left)
		l.left = 0
		return n, responseTooLarge()
	}
	l.left -= int64(n)
	return n, err
}

type limitedBody struct {
	*limitedReader
	io.Closer
}

// limitResponse bounds how much of a response body can be read, keeping the
// body's own Close (and so the request's cancel) intact.
func limitResponse(response *http.Response) *http.Response {
	if response != nil && response.Body != nil {
		response.Body = limitedBody{
			limitedReader: newLimitedReader(response.Body, responseLimit),
			Closer:        response.Body,
		}
	}
	return response
}

// unreadable is the error for a response that arrived and could not be
// decoded. One cut off by the size ceiling keeps saying so, because "we could
// not read it" would send an administrator looking for a malformed document.
func unreadable(err error, message string) *Error {
	if errors.Is(err, errResponseTooLarge) {
		return responseTooLarge()
	}
	return &Error{Kind: ErrorUpstream, Message: message, cause: err}
}

// NormalizeBaseURL validates the address a provider's key will be sent to.
//
// It is validated rather than interpolated as typed because it is the
// destination of a credential: a mistyped scheme downgrades the key to
// plaintext on the wire, and embedded credentials in the URL would end up in
// logs. Plain http is allowed for loopback, which is how a local Ollama or
// vLLM is reached, and otherwise only when the administrator has opted that
// one provider into it: a self-hosted endpoint on a public address with no
// certificate is a real deployment, but not one to arrive at by typo.
func NormalizeBaseURL(raw string, allowInsecure bool) (string, error) {
	candidate := strings.TrimSpace(raw)
	if candidate == "" {
		return "", fmt.Errorf("base URL is required")
	}
	if !strings.Contains(candidate, "://") {
		candidate = "https://" + candidate
	}

	parsed, err := url.Parse(candidate)
	if err != nil {
		return "", fmt.Errorf("invalid base URL: %s", raw)
	}
	if parsed.Host == "" {
		return "", fmt.Errorf("invalid base URL: %s", raw)
	}
	if parsed.User != nil {
		return "", fmt.Errorf("base URL must not embed credentials")
	}

	host := parsed.Hostname()
	loopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	// The opt-in widens http and nothing else: any other scheme is still a
	// mistake, and an address typed without one still defaults to https.
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && (loopback || allowInsecure)) {
		return "", fmt.Errorf("base URL must use https (plain http needs the provider's own opt-in, and is always allowed for localhost)")
	}

	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String(), nil
}

// Providers document the full endpoint rather than a base, so that is what
// people paste. Every partial form is accepted, because there is no way to
// tell a user which of the three they should have entered.
func chatEndpoint(kind Kind, base string) string {
	trimmed := strings.TrimRight(base, "/")
	if kind == KindAnthropic {
		switch {
		case strings.HasSuffix(trimmed, "/messages"):
			return trimmed
		case strings.HasSuffix(trimmed, "/v1"):
			return trimmed + "/messages"
		default:
			return trimmed + "/v1/messages"
		}
	}
	if strings.HasSuffix(trimmed, "/chat/completions") {
		return trimmed
	}
	return trimmed + "/chat/completions"
}

func modelsEndpoint(kind Kind, base string) string {
	trimmed := strings.TrimRight(base, "/")
	if kind == KindAnthropic {
		root := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(trimmed, "/v1/messages"), "/messages"), "/v1")
		return root + "/v1/models?limit=200"
	}
	return strings.TrimSuffix(trimmed, "/chat/completions") + "/models"
}

func imagesEndpoint(base string) string {
	return imagesAction(base, "generations")
}

// imageEditsEndpoint is where a picture is sent to be worked from, which is a
// sibling of the generations endpoint rather than a parameter on it.
func imageEditsEndpoint(base string) string {
	return imagesAction(base, "edits")
}

func imagesAction(base, action string) string {
	trimmed := strings.TrimRight(base, "/")
	if strings.HasSuffix(trimmed, "/chat/completions") {
		trimmed = strings.TrimSuffix(trimmed, "/chat/completions")
	}
	// A base URL that already names one action is pointed at the sibling
	// rather than having a second path appended to it.
	if strings.HasSuffix(trimmed, "/images/generations") {
		return strings.TrimSuffix(trimmed, "generations") + action
	}
	if strings.HasSuffix(trimmed, "/v1") {
		return trimmed + "/images/" + action
	}
	// A base that already names its API version (".../api/v3", ".../api/paas/v4")
	// is complete as it stands, the same as the chat endpoint treats it. Only a
	// base that names none gets the version added.
	if !hasVersionSegment(trimmed) {
		return trimmed + "/v1/images/" + action
	}
	return trimmed + "/images/" + action
}

func speechEndpoint(base string) string { return audioAction(base, "speech") }

func transcriptionsEndpoint(base string) string { return audioAction(base, "transcriptions") }

// audioAction resolves the sibling endpoint for a base URL, including one
// that already names the other audio action, the same way imagesAction does
// for images.
func audioAction(base, action string) string {
	trimmed := strings.TrimRight(base, "/")
	for _, suffix := range []string{"/chat/completions", "/images/generations", "/images/edits"} {
		if strings.HasSuffix(trimmed, suffix) {
			trimmed = strings.TrimSuffix(trimmed, suffix)
			break
		}
	}
	if strings.HasSuffix(trimmed, "/audio/speech") {
		return strings.TrimSuffix(trimmed, "speech") + action
	}
	if strings.HasSuffix(trimmed, "/audio/transcriptions") {
		return strings.TrimSuffix(trimmed, "transcriptions") + action
	}
	if strings.HasSuffix(trimmed, "/audio") {
		return trimmed + "/" + action
	}
	if strings.HasSuffix(trimmed, "/v1") {
		return trimmed + "/audio/" + action
	}
	if !hasVersionSegment(trimmed) {
		return trimmed + "/v1/audio/" + action
	}
	return trimmed + "/audio/" + action
}

// hasVersionSegment reports whether the path of base has a segment that names
// an API version, such as v1 or v4, wherever it sits in the path. Checked on
// the parsed path rather than the whole string, so a version in the host
// ("https://v1.example.com") does not count.
func hasVersionSegment(base string) bool {
	parsed, err := url.Parse(base)
	if err != nil {
		return false
	}
	for _, segment := range strings.Split(parsed.Path, "/") {
		if len(segment) >= 2 && segment[0] == 'v' && segment[1] >= '0' && segment[1] <= '9' {
			return true
		}
	}
	return false
}

func applyHeaders(req *http.Request, p Provider) {
	// The provider's own extras go on first, so the protocol headers below
	// cannot be overridden into something that breaks the request.
	for name, value := range p.Headers {
		if name == "" {
			continue
		}
		req.Header.Set(name, value)
	}

	if p.Kind == KindAnthropic {
		req.Header.Set("X-Api-Key", p.APIKey)
		version := p.AnthropicVersion
		if version == "" {
			version = defaultAnthropicVersion
		}
		req.Header.Set("Anthropic-Version", version)
	} else {
		req.Header.Set("Authorization", "Bearer "+p.APIKey)
	}
	req.Header.Set("Accept-Encoding", "identity")
}

func postJSON(ctx context.Context, client *http.Client, p Provider, endpoint string, body any) (*http.Response, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, &Error{Kind: ErrorInvalidRequest, Message: "Could not encode the request.", cause: err}
	}
	return post(ctx, client, p, endpoint, "application/json", encoded)
}

// post sends an already-encoded body. postJSON is this with the encoding in
// front of it; the image edits endpoint takes multipart, which is the only
// reason the two are separate.
func post(
	ctx context.Context, client *http.Client, p Provider, endpoint, contentType string, encoded []byte,
) (*http.Response, error) {
	send, timedOut, done := providerDeadline(ctx, p)

	req, err := http.NewRequestWithContext(send, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		done(nil, err)
		return nil, &Error{Kind: ErrorInvalidRequest, Message: "Invalid provider endpoint.", cause: err}
	}
	req.Header.Set("Content-Type", contentType)
	applyHeaders(req, p)

	response, err := client.Do(req)
	if err != nil {
		done(nil, err)
		if timedOut() {
			return nil, providerTimedOut(err)
		}
		return nil, networkError(ctx, err)
	}
	// The headers are here, so the provider is answering. Everything from now
	// on is the caller's to bound, and the deadline is handed to the body so
	// closing the response releases it.
	response = done(response, nil)
	if p.StreamIdleTimeout > 0 && strings.Contains(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream") {
		response.Body = &idleBody{rc: response.Body, timeout: p.StreamIdleTimeout}
	}
	return limitResponse(response), nil
}

// providerTimedOut is the error for a provider that did not start answering
// within its own timeout. post and the model listing both apply the deadline,
// so both report it the same way.
func providerTimedOut(err error) *Error {
	return &Error{
		Kind:    ErrorNetwork,
		Message: "The provider did not start responding within its configured timeout.",
		cause:   err,
	}
}

// providerDeadline bounds how long a provider may take to *start* answering.
//
// The per-provider timeout an operator sets in the backoffice bounds how long a
// provider may take to start answering, and it is enforced here. A client-level
// Timeout would cut a long streamed answer off mid-sentence, so the client has no
// Timeout unless an operator sets UPSTREAM_REQUEST_TIMEOUT.
//
// So the timer is stopped once the headers land, and its cancel is handed to
// the response body: reading the stream keeps the context alive for as long
// as the caller wants, and closing the body releases it.
//
// It narrows, it does not widen. The transport's own ResponseHeaderTimeout
// (UPSTREAM_HEADER_TIMEOUT, 90s by default) bounds the same event, so the
// smaller of the two always wins and a per-provider value above it has no
// effect — including the 120s this field defaults to. Only a provider timeout
// set below the global one changes anything.
func providerDeadline(ctx context.Context, p Provider) (
	send context.Context, timedOut func() bool, done func(*http.Response, error) *http.Response,
) {
	if p.Timeout <= 0 {
		return ctx, func() bool { return false },
			func(r *http.Response, _ error) *http.Response { return r }
	}

	timed, cancel := context.WithCancel(ctx)
	var fired atomic.Bool
	timer := time.AfterFunc(p.Timeout, func() {
		fired.Store(true)
		cancel()
	})

	// done runs on every way out, not only the successful one. A request that
	// fails in a millisecond against a refused port would otherwise leave the
	// timer armed for the whole configured timeout, holding a context alive
	// with it.
	return timed, fired.Load, func(response *http.Response, err error) *http.Response {
		stopped := timer.Stop()
		if err != nil || response == nil {
			cancel()
			return response
		}
		if !stopped {
			// The timer has already fired, or is about to: the context is
			// cancelled either way, so the body is dead and the caller will
			// find out on its first read.
			cancel()
			return response
		}
		response.Body = &cancelOnClose{ReadCloser: response.Body, cancel: cancel}
		return response
	}
}

type idleBody struct {
	rc        io.ReadCloser
	timeout   time.Duration
	fired     atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

func (b *idleBody) Close() error {
	b.closeOnce.Do(func() {
		b.closeErr = b.rc.Close()
	})
	return b.closeErr
}

func (b *idleBody) Read(p []byte) (int, error) {
	done := make(chan struct{})
	var claimed atomic.Bool
	timer := time.AfterFunc(b.timeout, func() {
		if claimed.CompareAndSwap(false, true) {
			b.fired.Store(true)
			_ = b.Close()
		}
		close(done)
	})
	n, err := b.rc.Read(p)
	if !timer.Stop() {
		// If the callback already won the race, wait for its Close to finish so
		// it cannot overlap a later Read or Close on the underlying body.
		if !claimed.CompareAndSwap(false, true) {
			<-done
		}
	}
	if b.fired.Load() {
		return n, &Error{Kind: ErrorNetwork, Message: "The provider's stream was idle beyond its configured timeout."}
	}
	return n, err
}

// cancelOnClose releases a request context when the caller is finished with
// the stream it belongs to.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelOnClose) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// extractErrorMessage digs the human-readable part out of an error body.
// Both protocols nest it, and several compatible servers invent their own
// shape, so a few likely shapes are tried before falling back to the raw
// text.
//
// The key is removed before anything is cut. A key that straddles the
// 400-character cut would otherwise leave its first characters behind, and a
// prefix of a key is still the key. The JSON shapes are decoded first, so a
// key the body spelled with escapes is found as well.
func extractErrorMessage(payload []byte, secret string) string {
	if len(payload) == 0 {
		return ""
	}

	var envelope struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	if err := json.Unmarshal(payload, &envelope); err == nil {
		for _, candidate := range []string{envelope.Error.Message, envelope.Message, envelope.Detail, envelope.Error.Type} {
			if trimmed := strings.TrimSpace(candidate); trimmed != "" {
				return redactSecret(trimmed, secret)
			}
		}
	}

	// Some gateways answer with `{"error": "a string"}`.
	var stringly struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(payload, &stringly); err == nil && strings.TrimSpace(stringly.Error) != "" {
		return redactSecret(strings.TrimSpace(stringly.Error), secret)
	}

	body := strings.TrimSpace(string(payload))
	// An HTML error page (a proxy, a login wall) is noise in a chat bubble.
	if strings.HasPrefix(body, "<") {
		return ""
	}
	body = redactSecret(body, secret)
	// Cut on a rune boundary. This is whatever the gateway wrote and is not
	// necessarily UTF-8; a byte offset can land inside a multi-byte character,
	// and the invalid bytes that produces are logged, stored, and — on
	// PostgreSQL — refused outright.
	if cut := text.Truncate(body, 400); cut != body {
		return cut + "…"
	}
	return body
}

func readErrorBody(response *http.Response) []byte {
	payload, _ := io.ReadAll(io.LimitReader(response.Body, MaxErrorBodyBytes))
	return payload
}

// --- server-sent events -----------------------------------------------------

func sseLines() bufio.SplitFunc {
	skipLF := false
	return func(data []byte, atEOF bool) (int, []byte, error) {
		if skipLF && len(data) > 0 {
			skipLF = false
			if data[0] == '\n' {
				return 1, nil, nil
			}
		}
		for i, c := range data {
			if c == '\n' {
				return i + 1, data[:i], nil
			}
			if c == '\r' {
				advance := i + 1
				if advance < len(data) && data[advance] == '\n' {
					advance++
				} else if advance == len(data) {
					skipLF = true
				}
				return advance, data[:i], nil
			}
		}
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	}
}

var errStreamDone = errors.New("adapter: stream complete")

func malformedStream() *Error {
	return &Error{Kind: ErrorUpstream, Message: "The provider sent a malformed stream event."}
}
func incompleteStream() *Error {
	return &Error{Kind: ErrorUpstream, Message: "The answer stopped before it finished."}
}

// SSE joins data lines until the blank line ending an event. Comments are
// keepalives, not JSON, and must not be confused with damaged data frames.
func readEventStream(body io.Reader, fn func(data []byte) error) error {
	const maxEventBytes = 1024 * 1024
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 16*1024), maxEventBytes)
	scanner.Split(sseLines())
	firstLine := true
	var data []byte
	dispatch := func() error {
		if len(data) == 0 {
			return nil
		}
		payload := bytes.TrimSpace(data[:len(data)-1])
		if len(payload) == 0 {
			data = data[:0]
			return nil
		}
		err := fn(payload)
		data = data[:0]
		return err
	}
	for scanner.Scan() {
		line := scanner.Bytes()
		if firstLine {
			line = bytes.TrimPrefix(line, []byte{0xef, 0xbb, 0xbf})
			firstLine = false
		}
		if len(line) == 0 {
			if err := dispatch(); err != nil {
				if errors.Is(err, errStreamDone) {
					return nil
				}
				return err
			}
			continue
		}
		if line[0] == ':' {
			continue
		}
		value, found := bytes.CutPrefix(line, []byte("data:"))
		if !found && string(line) != "data" {
			continue
		}
		value = bytes.TrimPrefix(value, []byte(" "))
		if len(data)+len(value)+1 > maxEventBytes {
			return &Error{Kind: ErrorUpstream, Message: "The provider sent one event larger than this server reads."}
		}
		data = append(data, value...)
		data = append(data, '\n')
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return &Error{Kind: ErrorUpstream, Message: "The provider sent one event larger than this server reads."}
		}
		return err
	}
	// Some compatible endpoints omit the final blank line. Dispatch that last
	// event, but the protocol reader still requires a completion marker.
	if err := dispatch(); err != nil && !errors.Is(err, errStreamDone) {
		return err
	}
	return nil
}

// --- inline reasoning --------------------------------------------------------

const (
	thinkOpen  = "<think>"
	thinkClose = "</think>"
)

// splitThinking separates reasoning that a model emitted inline in its answer,
// which is what several reasoning models do on an OpenAI-compatible endpoint
// instead of using a dedicated field.
//
// An opening tag at the head of the answer starts reasoning whether or not it
// is ever closed. One after visible text is reasoning only once its closing tag
// arrives; see inlineThinking.
//
// One shot, for a response that arrived whole. A stream uses inlineThinking
// below, which is the same rule with a memory of where it has already looked.
func splitThinking(buffer string) (reasoning, answer string) {
	var once inlineThinking
	reasoning, answer = once.split(buffer)
	if once.unresolved() {
		return "", buffer
	}
	return reasoning, answer
}

// inlineThinking is that split, kept across the deltas of one answer.
//
// It has to be re-derived on every delta because a stream can stop anywhere,
// including inside the tag — but re-deriving it from the top each time makes
// the *ordinary* answer the most expensive case there is. A buffer with no
// tag in it cannot be ruled out until it has been read to the end, so every
// delta rescans everything received so far, and the cost is quadratic in the
// length of the answer. Measured on a 256 kB answer arriving four bytes at a
// time: 159 ms of scanning with no tag present, against 3 ms with one, where
// the search stops at the first byte.
//
// So each scan resumes where the last one stopped, backing off by one tag's
// width because a tag can straddle two deltas, and each offset is kept once
// it is known.
type inlineThinking struct {
	openAt      int
	openFound   bool
	openScanned int
	// Whether visible text comes before the opening tag. An answer that
	// mentions the literal tag ("wrap it in <think> tags") must not have
	// everything after the mention taken for reasoning, so such a tag is
	// reasoning only once its closing tag has arrived. Until then the text
	// after it is held back from the answer rather than shown and taken back.
	afterText bool

	// Measured from the end of the opening tag rather than from the buffer,
	// which is where the closing one is looked for.
	closeAt      int
	closeFound   bool
	closeScanned int
}

// Enough to cover a tag split across two deltas: the longer of the two is
// eight bytes, so resuming that far back cannot step over one.
const tagStraddle = len(thinkClose)

func (s *inlineThinking) split(buffer string) (reasoning, answer string) {
	if !s.openFound {
		from := min(max(0, s.openScanned-tagStraddle), len(buffer))
		index := strings.Index(buffer[from:], thinkOpen)
		if index < 0 {
			s.openScanned = len(buffer)
			return "", buffer
		}
		s.openAt, s.openFound = from+index, true
		s.afterText = strings.TrimSpace(buffer[:s.openAt]) != ""
	}

	rest := buffer[s.openAt+len(thinkOpen):]
	if !s.closeFound {
		from := min(max(0, s.closeScanned-tagStraddle), len(rest))
		index := strings.Index(rest[from:], thinkClose)
		if index < 0 {
			s.closeScanned = len(rest)
			if s.afterText {
				return "", buffer[:s.openAt]
			}
			return rest, buffer[:s.openAt]
		}
		s.closeAt, s.closeFound = from+index, true
	}
	return rest[:s.closeAt], buffer[:s.openAt] + rest[s.closeAt+len(thinkClose):]
}

// unresolved reports a tag after visible text whose closing tag has not come.
// It was never reasoning, so the answer is the whole buffer, the tag included.
// A stream learns this only when it ends, which is why the caller asks.
func (s *inlineThinking) unresolved() bool {
	return s.openFound && s.afterText && !s.closeFound
}
