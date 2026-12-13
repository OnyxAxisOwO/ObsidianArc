package httpx

import (
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
)

// PolicyExtensions carries optional CSP / Permissions-Policy widenings requested
// by enabled plugins (such as payment checkout iframes or gateway redirects).
// When zero, the strict core policy is unchanged.
type PolicyExtensions struct {
	FrameOrigins []string
	FormActions  []string
	AllowPayment bool
}

// cspCache holds the last policy this middleware assembled, with the inputs
// that produced it. See SecurityHeaders.
type cspCache struct {
	challenge    bool
	extra        string
	frameExtra   string
	formExtra    string
	allowPayment bool
	policy       string
	permissions  string
}

// originRE is a scheme, a host that names one machine and an optional port:
// the host-source of a policy with no wildcard and no path in it. A wildcard
// here would be a site-wide grant (script-src https://*), and a path would be a
// narrower grant than the page ever means to give.
var originRE = regexp.MustCompile(`^https?://(?:[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)*|\[[0-9A-Fa-f:.]+\])(?::[0-9]{1,5})?$`)

// ValidOrigin reports whether s may widen the page's policy: an http(s) origin
// without wildcard or path, or the literal blob:. Everything else a source list
// can say — a bare scheme, a keyword such as 'unsafe-eval', a wildcard — lets
// code or data from anywhere in, which nothing that asks for an origin has
// any business doing.
func ValidOrigin(s string) bool {
	return len(s) <= 255 && (s == "blob:" || originRE.MatchString(s))
}

// joinOrigins is the extra origins as one space-separated list. An origin is
// one token of the header, so a value that could end a directive is not an
// origin, and neither is anything ValidOrigin refuses.
func joinOrigins(origins []string) string {
	kept := make([]string, 0, len(origins))
	for _, origin := range origins {
		origin = strings.TrimSpace(origin)
		if !ValidOrigin(origin) {
			continue
		}
		kept = append(kept, origin)
	}
	return strings.Join(kept, " ")
}

// Middleware is the usual decorator shape. Chain applies them so the first
// argument is the outermost — the order they appear in main is the order a
// request passes through them.
type Middleware func(http.Handler) http.Handler

func Chain(handler http.Handler, middleware ...Middleware) http.Handler {
	for i := len(middleware) - 1; i >= 0; i-- {
		handler = middleware[i](handler)
	}
	return handler
}

// recorder captures the status and size for the access log. Unwrap is what
// keeps http.ResponseController working through it, which is what makes SSE
// flushing possible from a handler several layers down.
type recorder struct {
	http.ResponseWriter
	status    int
	written   int64
	committed bool
}

func (r *recorder) WriteHeader(status int) {
	if r.committed {
		return
	}
	r.status = status
	r.committed = true
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(b []byte) (int, error) {
	if !r.committed {
		r.WriteHeader(http.StatusOK)
	}
	n, err := r.ResponseWriter.Write(b)
	r.written += int64(n)
	return n, err
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Committed reports whether a response has already begun, so an error handler
// knows whether it may still write a body.
func Committed(w http.ResponseWriter) bool {
	for {
		if rec, ok := w.(*recorder); ok {
			return rec.committed
		}
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return false
		}
		w = unwrapper.Unwrap()
	}
}

// validRequestID rejects empty, oversized, or control-character-bearing IDs
// (CR/LF/NUL/ESC/DEL) that could forge log entries or split headers, while
// preserving printable trace IDs and non-ASCII bytes for downstream cleaners.
func validRequestID(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

// RequestID gives every request an identifier, honouring one supplied by a
// proxy so a trace survives the hop. It is echoed in the response header and
// in every log line for the request.
func RequestID() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			value := r.Header.Get("X-Request-Id")
			if !validRequestID(value) {
				value = id.New()
			}
			w.Header().Set("X-Request-Id", value)
			next.ServeHTTP(w, r.WithContext(withRequestID(r.Context(), value)))
		})
	}
}

// Recover turns a panic into a 500 rather than a dropped connection, and logs
// the stack once. Without it a single nil dereference in one handler takes
// down the request with no record of where.
func Recover() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				recovered := recover()
				if recovered == nil {
					return
				}
				// A client that went away mid-write surfaces as this sentinel;
				// it is not a bug and does not deserve a stack trace.
				if recovered == http.ErrAbortHandler {
					panic(recovered)
				}
				slog.ErrorContext(r.Context(), "panic recovered",
					"panic", recovered,
					"method", r.Method,
					"path", r.URL.Path,
					"request_id", RequestIDFrom(r.Context()),
					"stack", string(debug.Stack()),
				)
				// The stack is in the log above, so the answer carries only the envelope.
				writeErrorBody(w, Internal(nil))
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// isAPIPath reports whether a request belongs to the JSON API or to the
// OpenAI-compatible /v1 surface, as opposed to a page or an asset. The logger,
// the no-store header and the plain-HTTP redirect all ask this question, and
// they must give the same answer: the logger once kept its own copy without
// /v1, which demoted successful /v1 calls to debug along with the assets.
func isAPIPath(path string) bool {
	return strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/v1/")
}

// Logger writes one line per request. Static assets are logged at debug so a
// page load does not bury the API calls that matter.
func Logger() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			started := time.Now()
			rec := &recorder{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(rec, r)

			level := slog.LevelInfo
			switch {
			case rec.status >= 500:
				level = slog.LevelError
			case rec.status >= 400:
				level = slog.LevelWarn
			case !isAPIPath(r.URL.Path):
				level = slog.LevelDebug
			}

			slog.Log(r.Context(), level, "request",
				"method", r.Method,
				"path", r.URL.Path,
				"status", rec.status,
				"bytes", rec.written,
				"duration_ms", time.Since(started).Milliseconds(),
				"request_id", RequestIDFrom(r.Context()),
			)
		})
	}
}

// challengeOrigin is the one host Cloudflare Turnstile loads its script from,
// draws its frame from, and reports to.
const challengeOrigin = "https://challenges.cloudflare.com"

const avatarImageSources = "https://gravatar.com/avatar/ https://www.gravatar.com/avatar/ https://0.gravatar.com/avatar/ https://1.gravatar.com/avatar/ https://2.gravatar.com/avatar/ https://weavatar.com/avatar/"

// cspPolicy is the one place the policy exists. Every directive is fixed except
// the origins the script, connection and image lists carry and whether a frame
// list exists at all, so whatever combination of challenges an operator runs,
// the output is readable here rather than reconstructed per combination.
//
// hashList is the script digests joined with a leading space, or empty. dev
// replaces the production script rules, so hashList is not consulted then.
func cspPolicy(dev bool, hashList string, challenge bool, extra, frameExtra, formExtra string) string {
	script := "script-src 'self'"
	connect := "connect-src 'self'"
	img := "img-src 'self' data: blob:"
	frame := ""
	if dev {
		// Vite serves modules over its own origin and opens a websocket
		// for hot reload; neither survives the production policy.
		script += " 'unsafe-inline' 'unsafe-eval'"
		connect += " ws: wss:"
	} else if hashList != "" {
		script += hashList
	}
	if challenge {
		script += " " + challengeOrigin
		connect += " " + challengeOrigin
		// 'self' kept: without a frame list default-src grants it, and
		// a page background drawn in a frame from this origin must not
		// vanish the moment a challenge is switched on.
		frame = "frame-src 'self' " + challengeOrigin
	}
	if frameExtra != "" {
		if frame == "" {
			frame = "frame-src 'self' " + frameExtra
		} else {
			frame += " " + frameExtra
		}
	}
	if extra != "" {
		script += " " + extra
		connect += " " + extra
		img += " " + extra
	}
	// Only avatar image paths are granted; these hosts never join script-src
	// or connect-src. The client separately validates hashes and parameters.
	img += " " + avatarImageSources
	parts := []string{
		"default-src 'self'",
		script,
		"worker-src 'self' blob:",
		"style-src 'self' 'unsafe-inline'",
		img,
		"font-src 'self' data:",
		connect,
	}
	if frame != "" {
		parts = append(parts, frame)
	}
	formAction := "form-action 'self'"
	if formExtra != "" {
		formAction += " " + formExtra
	}
	parts = append(parts,
		"base-uri 'none'",
		formAction,
		"frame-ancestors 'none'",
		"object-src 'none'",
	)
	return strings.Join(parts, "; ")
}

// SecurityHeaders sets the response headers that constrain what a page loaded
// from this origin is allowed to do.
//
// The CSP is deliberately tight: scripts only from this origin (so an
// injected <script src> is dead), no framing, no plugins, no base tag
// rewriting. `style-src` allows inline because the interface sets CSS custom
// properties on the document element for the accent colour and the markdown
// renderer sets text-align on table cells — element style attributes, never
// attacker-supplied values.
//
// scriptHashes carries the digests of the shell's own inline scripts (see
// internal/web.InlineScriptHashes), which is what keeps 'unsafe-inline' out
// of script-src entirely.
// Cloudflare Turnstile needs three of the directives widened: the script it
// loads, the iframe it draws the challenge in, and the origin that iframe
// reports the result to. A plugin that runs a service's SDK in the page —
// the self-hosted risk control one is the example — needs a different three:
// its script, its connections, and the images it draws from; such checks
// render in the page, so no frame is involved. Nothing else is relaxed, and
// none of it is relaxed on an instance that has not configured a challenge —
// which is why both take functions rather than flags: the widening follows
// the setting, and switching a challenge off takes its exception away with
// it.
//
// challenging reports whether the Turnstile challenge is configured. Nil
// means never; the same is true of origins, which reports the scheme and host
// of every in-page service currently in use, or nothing.
func SecurityHeaders(dev bool, scriptHashes []string, challenging func() bool, origins func() []string) Middleware {
	return SecurityHeadersWithPolicy(dev, scriptHashes, challenging, origins, nil)
}

// SecurityHeadersWithPolicy extends SecurityHeaders with dynamic plugin policy
// extensions (frame-src, form-action, payment Permissions-Policy) that remain
// strictly closed whenever no enabled plugin asks for them.
func SecurityHeadersWithPolicy(
	dev bool,
	scriptHashes []string,
	challenging func() bool,
	origins func() []string,
	ext func() PolicyExtensions,
) Middleware {
	// The digests joined once; the policy below is the only consumer.
	hashList := ""
	if len(scriptHashes) > 0 {
		hashList = " " + strings.Join(scriptHashes, " ")
	}

	var memo atomic.Pointer[cspCache]

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			challenge := challenging != nil && challenging()
			extra := ""
			if origins != nil {
				extra = joinOrigins(origins())
			}
			frameExtra, formExtra := "", ""
			allowPayment := false
			if ext != nil {
				pe := ext()
				frameExtra = joinOrigins(pe.FrameOrigins)
				formExtra = joinOrigins(pe.FormActions)
				allowPayment = pe.AllowPayment
			}

			active := ""
			perms := ""
			if got := memo.Load(); got != nil &&
				got.challenge == challenge &&
				got.extra == extra &&
				got.frameExtra == frameExtra &&
				got.formExtra == formExtra &&
				got.allowPayment == allowPayment {
				active = got.policy
				perms = got.permissions
			} else {
				active = cspPolicy(dev, hashList, challenge, extra, frameExtra, formExtra)
				if allowPayment {
					perms = "camera=(), microphone=(), geolocation=(), payment=(self)"
				} else {
					perms = "camera=(), microphone=(), geolocation=(), payment=()"
				}
				memo.Store(&cspCache{
					challenge:    challenge,
					extra:        extra,
					frameExtra:   frameExtra,
					formExtra:    formExtra,
					allowPayment: allowPayment,
					policy:       active,
					permissions:  perms,
				})
			}

			header := w.Header()
			header.Set("Content-Security-Policy", active)
			header.Set("X-Content-Type-Options", "nosniff")
			// Verification links carry a one-time secret in their query string.
			// Never copy the current URL into a Referer header, even for a
			// same-origin asset or API request.
			header.Set("Referrer-Policy", "no-referrer")
			header.Set("X-Frame-Options", "DENY")
			header.Set("Permissions-Policy", perms)
			// Cookie-authenticated GET responses are not protected by the
			// Authorization-header cache rules. Make the default safe for
			// conversations, account details, admin data, and generated output.
			// File handlers that intentionally permit private caching overwrite it.
			if isAPIPath(r.URL.Path) {
				header.Set("Cache-Control", "no-store")
			}
			if !dev {
				header.Set("Strict-Transport-Security", "max-age=31536000")
			}
			next.ServeHTTP(w, r)
		})
	}
}

// SameOrigin rejects state-changing requests that did not come from this
// site. Together with a SameSite=Lax session cookie this is the whole CSRF
// defence: no token table, no hidden form field, nothing to keep in sync.
//
// The operator's allowlist is consulted first, then Sec-Fetch-Site, because
// every current browser sends that header and page script cannot set it.
// Origin is the fallback for clients that send no Sec-Fetch-Site.
func SameOrigin(allowed []string, trust ProxyTrust) Middleware {
	permitted := map[string]bool{}
	for _, origin := range allowed {
		permitted[strings.ToLower(strings.TrimRight(origin, "/"))] = true
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			// OAuth 2.0 / OIDC token and revocation endpoints are authenticated
			// by client credentials or PKCE codes rather than browser session
			// cookies, so cross-origin public SPAs must be allowed to reach them.
			if r.URL.Path == "/oauth/token" || r.URL.Path == "/oauth/revoke" {
				next.ServeHTTP(w, r)
				return
			}

			// An operator-listed origin is checked before Sec-Fetch-Site:
			// every current browser sends that header, so a cross-site or
			// same-site origin the operator deliberately allowed would
			// otherwise never reach this list.
			origin := strings.ToLower(strings.TrimSpace(r.Header.Get("Origin")))
			if origin != "" && permitted[strings.TrimRight(origin, "/")] {
				next.ServeHTTP(w, r)
				return
			}

			switch r.Header.Get("Sec-Fetch-Site") {
			case "same-origin", "none":
				next.ServeHTTP(w, r)
				return
			case "cross-site", "same-site":
				WriteError(w, r, Forbidden("Cross-site requests are not accepted."))
				return
			}

			if origin == "" {
				// No Origin and no Sec-Fetch-Site: an old browser or a
				// non-browser client. A session cookie would not have been
				// attached cross-site in the first place, so this is allowed.
				next.ServeHTTP(w, r)
				return
			}
			parsed, err := url.Parse(origin)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || !strings.EqualFold(parsed.Host, r.Host) {
				WriteError(w, r, Forbidden("Request origin is not allowed."))
				return
			}
			if ClientScheme(r, trust) == "https" && parsed.Scheme != "https" {
				WriteError(w, r, Forbidden("Request origin is not allowed."))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
