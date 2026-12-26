package adapter

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ErrorKind classifies an upstream failure into the handful of cases the
// layers above actually behave differently for. The gateway maps these to
// HTTP statuses and to what the user is told; nothing above this package
// parses a provider's error text.
type ErrorKind string

const (
	// The key is wrong, or is for a different service than the provider says.
	ErrorAuth ErrorKind = "auth"
	// The provider is throttling us.
	ErrorRateLimit ErrorKind = "rate_limit"
	// We sent something the provider would not accept.
	ErrorInvalidRequest ErrorKind = "invalid_request"
	// The model or endpoint would not take an attached image.
	ErrorImagesUnsupported ErrorKind = "images_unsupported"
	// The provider protocol has no audio endpoint at all.
	ErrorAudioUnsupported ErrorKind = "audio_unsupported"
	// The model declined to answer.
	ErrorRefusal ErrorKind = "refusal"
	// The provider failed on its own side.
	ErrorUpstream ErrorKind = "upstream"
	// We could not reach the provider at all.
	ErrorNetwork ErrorKind = "network"
	// The caller went away, or a deadline passed.
	ErrorCancelled ErrorKind = "cancelled"
)

type Error struct {
	Kind ErrorKind
	// The upstream HTTP status, when there was one.
	Status int
	// Diagnostic text for operators. Upstream messages can echo credentials
	// in forms exact redaction cannot recognise; responses use PublicMessage.
	Message string
	// From a 429's Retry-After, when the provider sent one.
	RetryAfter time.Duration
	cause      error
}

func (e *Error) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("%s: %s: %v", e.Kind, e.Message, e.cause)
	}
	return fmt.Sprintf("%s: %s", e.Kind, e.Message)
}

func (e *Error) Unwrap() error { return e.cause }

// PublicMessage never trusts provider diagnostics with a credential boundary.
// Encoding or splitting an echoed key defeats literal replacement, so only
// locally authored sentences may leave through a response or transcript.
func (e *Error) PublicMessage() string {
	switch e.Kind {
	case ErrorAuth:
		return "This model is not configured correctly. Ask an administrator to check its provider."
	case ErrorRateLimit:
		return "The provider is rate limiting this server. Try again shortly."
	case ErrorImagesUnsupported:
		return "This model does not accept images."
	case ErrorAudioUnsupported:
		return "This model does not accept audio."
	case ErrorRefusal:
		return "The model declined to answer this request."
	case ErrorNetwork:
		return "Could not reach the provider."
	case ErrorCancelled:
		return "The request was cancelled."
	case ErrorUpstream:
		return "The provider could not complete this request. Try again shortly."
	default:
		return "The provider would not accept this request."
	}
}

// Retryable reports whether trying the same request again could plausibly
// work. Nothing retries automatically today — a chat turn is expensive and
// the user is watching — but the classification belongs with the error.
func (e *Error) Retryable() bool {
	return e.Kind == ErrorRateLimit || e.Kind == ErrorUpstream || e.Kind == ErrorNetwork
}

// rejectsImage reports whether a failure on a request that carried a picture
// is about the picture. A 400 or 422 is also how a provider refuses a context
// length or a bad parameter, and reading those as an image rejection tells
// the user the model cannot see what was attached. A 415 names the media
// itself, so it needs no wording to be trusted.
func rejectsImage(status int, message string) bool {
	if status == 415 {
		return true
	}
	if status != 400 && status != 422 {
		return false
	}
	lower := strings.ToLower(message)
	for _, term := range []string{"image", "media type", "content type", "content part", "multimodal"} {
		if strings.Contains(lower, term) {
			return true
		}
	}
	return false
}

// classifyHTTP turns a response status and a decoded error body into one of
// the kinds above.
//
// The two special cases are the ones that would otherwise leave a user
// staring at a message they cannot act on:
//
//   - A 401 or 403 almost never means "the key has a typo". It means the key
//     belongs to a different service than the provider is configured as, or
//     the base URL points somewhere that wants a different credential. Saying
//     which provider it was sent as, and where, is what makes it fixable.
//   - A text-only model behind an OpenAI-compatible base URL rejects an image
//     by naming the wire format. The cause is that the model cannot see.
func classifyHTTP(p Provider, endpoint string, status int, retryAfter string, payload []byte, carriedImages bool) *Error {
	message := extractErrorMessage(payload, p.APIKey)

	switch {
	case status == 401 || status == 403:
		if message == "" {
			message = fmt.Sprintf("The provider rejected our credentials (HTTP %d).", status)
		}
		return &Error{
			Kind:   ErrorAuth,
			Status: status,
			Message: fmt.Sprintf("%s (sent as %s to %s)", message, p.Kind,
				redactSecret(redactURL(endpoint), p.APIKey)),
		}

	case status == 429:
		if message == "" {
			message = "The provider is rate limiting this key."
		}
		return &Error{
			Kind:       ErrorRateLimit,
			Status:     status,
			Message:    message,
			RetryAfter: parseRetryAfter(retryAfter),
		}

	case carriedImages && rejectsImage(status, message):
		return &Error{
			Kind:    ErrorImagesUnsupported,
			Status:  status,
			Message: strings.TrimSpace("This model or endpoint did not accept an attached image. " + message),
		}

	case status >= 500:
		if message == "" {
			message = fmt.Sprintf("The provider returned HTTP %d.", status)
		}
		return &Error{Kind: ErrorUpstream, Status: status, Message: message}

	default:
		if message == "" {
			message = fmt.Sprintf("The provider rejected the request (HTTP %d).", status)
		}
		return &Error{Kind: ErrorInvalidRequest, Status: status, Message: message}
	}
}

// networkError wraps a transport failure, keeping cancellation distinct: a
// user pressing Stop is not an incident, and must not be logged as one.
func networkError(ctx context.Context, err error) *Error {
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		return &Error{Kind: ErrorCancelled, Message: "The request was cancelled.", cause: err}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Kind: ErrorNetwork, Message: "The provider did not respond in time.", cause: err}
	}
	// Said as a refusal, not as an unreachable provider: the base URL names an
	// address this server will not connect to, and trying again changes nothing.
	if errors.Is(err, errDestinationRefused) {
		return &Error{
			Kind:    ErrorNetwork,
			Message: "The provider's address is refused. This server does not connect to link-local, multicast, unspecified or cloud metadata addresses.",
			cause:   err,
		}
	}
	return &Error{
		Kind:    ErrorNetwork,
		Message: "Could not reach the provider.",
		cause:   err,
	}
}

// A URL is shown to an administrator to explain where a key was sent, so any
// credential carried in it has to go. Providers do not normally use query
// credentials, but a hand-written base URL might.
func redactURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	parsed.User = nil
	if parsed.RawQuery != "" {
		parsed.RawQuery = "…"
	}
	return parsed.String()
}

// redactSecret replaces every occurrence of the provider's key with ***.
//
// A provider that echoes the credential it was sent, in an error body or an
// error event, would otherwise hand the key to everything the message reaches:
// the chat bubble, the saved transcript, the API caller and the log. An empty
// key is left alone, because replacing "" would put *** between every
// character of the message.
func redactSecret(message, secret string) string {
	if secret == "" {
		return message
	}
	return strings.ReplaceAll(message, secret, "***")
}

func parseRetryAfter(value string) time.Duration {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(trimmed); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	if when, err := time.Parse(time.RFC1123, trimmed); err == nil {
		if wait := time.Until(when); wait > 0 {
			return wait
		}
	}
	return 0
}
