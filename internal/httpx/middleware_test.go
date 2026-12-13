package httpx

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The challenge widget is a script, an iframe and a callback to somebody
// else's origin, and the policy this file exists to keep tight forbids all
// three. Widening it is therefore the difference between the feature working
// and the feature being three dead network requests — and the widening has
// to disappear again when the challenge does.
func TestTheChallengeOriginIsAllowedOnlyWhileAChallengeIsConfigured(t *testing.T) {
	const origin = "https://challenges.cloudflare.com"

	configured := false
	handler := SecurityHeaders(false, nil, func() bool { return configured }, nil)(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	policy := func() string {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
		return recorder.Header().Get("Content-Security-Policy")
	}

	// Off: an instance with no challenge keeps exactly the policy it had
	// before this feature existed.
	if strings.Contains(policy(), origin) {
		t.Errorf("the exception was granted with no challenge configured: %s", policy())
	}

	configured = true
	granted := policy()
	// All three, because two of them working is a widget that draws and
	// never reports, which is worse than one that never draws.
	for _, directive := range []string{
		"script-src 'self' " + origin,
		"connect-src 'self' " + origin,
		"frame-src 'self' " + origin,
	} {
		if !strings.Contains(granted, directive) {
			t.Errorf("missing %q in %s", directive, granted)
		}
	}
	// And nothing else moved.
	if strings.Contains(granted, "unsafe-inline'; script") || strings.Contains(granted, "script-src 'self' 'unsafe-inline'") {
		t.Errorf("the exception loosened something else: %s", granted)
	}

	configured = false
	if strings.Contains(policy(), origin) {
		t.Errorf("switching the challenge off left the exception behind: %s", policy())
	}
}

// An in-page service a plugin runs — a self-hosted CAPTCHA one, say, is the
// example — is a script, a telemetry connection and the images its puzzles
// are drawn from, with no frame of its own, which is the one difference from
// the Turnstile widening above. Its exception follows the same rule: granted
// only while the service is configured, gone the moment it is not.
func TestAPluginOriginIsAllowedOnlyWhileItsServiceIsConfigured(t *testing.T) {
	const origin = "https://service.example.com"

	originNow := ""
	handler := SecurityHeaders(false, nil, nil, func() []string { return []string{originNow} })(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	policy := func() string {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
		return recorder.Header().Get("Content-Security-Policy")
	}

	if strings.Contains(policy(), origin) {
		t.Errorf("the exception was granted with no service configured: %s", policy())
	}

	originNow = origin
	granted := policy()
	for _, directive := range []string{
		"script-src 'self' " + origin,
		"connect-src 'self' " + origin,
		"img-src 'self' data: blob: " + origin,
	} {
		if !strings.Contains(granted, directive) {
			t.Errorf("missing %q in %s", directive, granted)
		}
	}
	// Nothing of the service's renders in a frame, so the policy still has
	// no frame-src to hand out.
	if strings.Contains(granted, "frame-src") {
		t.Errorf("the service origin opened a frame exception: %s", granted)
	}

	originNow = ""
	if strings.Contains(policy(), origin) {
		t.Errorf("unconfiguring the service left the exception behind: %s", policy())
	}
}

// Both challenges at once: each origin lands in each list exactly once, and
// the two exceptions neither overwrite nor duplicate each other.
func TestBothChallengeOriginsCompose(t *testing.T) {
	const turnstile = "https://challenges.cloudflare.com"
	const service = "https://service.example.com"

	handler := SecurityHeaders(false, nil,
		func() bool { return true },
		func() []string { return []string{service} },
	)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	granted := recorder.Header().Get("Content-Security-Policy")

	for _, directive := range []string{
		"script-src 'self' " + turnstile + " " + service,
		"connect-src 'self' " + turnstile + " " + service,
		"img-src 'self' data: blob: " + service,
		"frame-src 'self' " + turnstile,
	} {
		if !strings.Contains(granted, directive) {
			t.Errorf("missing %q in %s", directive, granted)
		}
	}
}

// What a plugin may widen the policy by is an origin, or blob:. A wildcard, a
// bare scheme or a keyword is a grant to the whole web (or to eval) and an
// origin with a path is not one, so none of them is written — whoever asked.
func TestOnlyOriginsWidenThePolicy(t *testing.T) {
	good := []string{
		"https://a.example.com", "http://localhost:8080", "https://cdn-1.example.org:8443",
		"http://127.0.0.1:3000", "https://[::1]:8443", "blob:",
	}
	bad := []string{
		"*", "https:", "http:", "data:", "'unsafe-eval'", "'unsafe-inline'", "'self'", "'none'",
		"https://*", "https://*.example.com", "*.example.com", "https://example.com/path", "https://example.com/",
		"https://example.com?x=1", "https://user@example.com", "ftp://example.com", "wss://example.com",
		"https://", "https://.example.com", "https://example..com", "javascript:alert(1)", "blob:https://example.com/x",
	}
	for _, origin := range good {
		if !ValidOrigin(origin) {
			t.Errorf("%q was refused", origin)
		}
	}
	for _, origin := range bad {
		if ValidOrigin(origin) {
			t.Errorf("%q was accepted", origin)
		}
	}

	handler := SecurityHeaders(false, nil, nil, func() []string { return append(append([]string{}, bad...), good...) })(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	policy := recorder.Header().Get("Content-Security-Policy")
	for _, directive := range []string{
		"script-src 'self' " + strings.Join(good, " ") + ";",
		"connect-src 'self' " + strings.Join(good, " ") + ";",
		"img-src 'self' data: blob: " + strings.Join(good, " ") + " " + avatarImageSources + ";",
	} {
		if !strings.Contains(policy, directive) {
			t.Errorf("the policy does not carry exactly the good origins; want %q in\n%s", directive, policy)
		}
	}
}

// An origin is one token of the header. A value carrying a separator would
// end the directive and start one of its own, so it is dropped rather than
// written — and two plugins' origins compose in the order given.
func TestPluginOriginsCannotInjectADirective(t *testing.T) {
	handler := SecurityHeaders(false, nil, nil, func() []string {
		return []string{"https://a.example.com", "https://b.example.com; script-src *", "", "https://c.example.com"}
	})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	granted := recorder.Header().Get("Content-Security-Policy")

	if !strings.Contains(granted, "script-src 'self' https://a.example.com https://c.example.com;") {
		t.Errorf("the clean origins did not compose: %s", granted)
	}
	if strings.Contains(granted, "b.example.com") || strings.Contains(granted, "script-src *") {
		t.Errorf("an origin with a separator reached the header: %s", granted)
	}
}

// A browser sends Sec-Fetch-Site on every write, so an origin the operator
// listed in ALLOWED_ORIGINS would never be reached if the header were checked
// first. The list is the operator's explicit exception; it has to win.
func TestAnAllowedOriginPassesEvenWhenTheBrowserCallsItCrossSite(t *testing.T) {
	const allowed = "https://other.example"
	reached := false
	handler := SameOrigin([]string{allowed}, ProxyTrust{})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		reached = true
	}))

	post := func(origin, site string) int {
		request := httptest.NewRequest(http.MethodPost, "https://app.example/api/x", nil)
		request.Header.Set("Origin", origin)
		request.Header.Set("Sec-Fetch-Site", site)
		recorder := httptest.NewRecorder()
		reached = false
		handler.ServeHTTP(recorder, request)
		if reached {
			return http.StatusOK
		}
		return recorder.Code
	}

	if got := post(allowed, "cross-site"); got != http.StatusOK {
		t.Fatalf("allowlisted cross-site origin: status %d, want 200", got)
	}
	if got := post(allowed+"/", "same-site"); got != http.StatusOK {
		t.Fatalf("allowlisted same-site origin with trailing slash: status %d, want 200", got)
	}
	if got := post("https://evil.example", "cross-site"); got != http.StatusForbidden {
		t.Fatalf("unlisted cross-site origin: status %d, want 403", got)
	}
	if got := post("", "cross-site"); got != http.StatusForbidden {
		t.Fatalf("cross-site request with no Origin: status %d, want 403", got)
	}
}

func TestSameOriginEnforcesHTTPSBehindTrustedProxy(t *testing.T) {
	trust, err := NewProxyTrust(true, []string{"127.0.0.1/32"})
	if err != nil {
		t.Fatal(err)
	}
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := SameOrigin(nil, trust)(okHandler)

	send := func(remoteAddr, proto, origin string, directTLS bool) int {
		req := httptest.NewRequest(http.MethodPost, "http://app.example/api/x", nil)
		req.RemoteAddr = remoteAddr
		if proto != "" {
			req.Header.Set("X-Forwarded-Proto", proto)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if directTLS {
			req.TLS = &tls.ConnectionState{}
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	// Behind a trusted TLS-terminating proxy: http:// Origin must be refused, https:// accepted.
	if got := send("127.0.0.1:45000", "https", "http://app.example", false); got != http.StatusForbidden {
		t.Fatalf("http Origin behind trusted HTTPS proxy: status %d, want 403", got)
	}
	if got := send("127.0.0.1:45000", "https", "https://app.example", false); got != http.StatusOK {
		t.Fatalf("https Origin behind trusted HTTPS proxy: status %d, want 200", got)
	}
	// Plain HTTP behind trusted proxy still permits http:// Origin.
	if got := send("127.0.0.1:45000", "http", "http://app.example", false); got != http.StatusOK {
		t.Fatalf("http Origin behind trusted HTTP proxy: status %d, want 200", got)
	}
	// Direct TLS rejects http:// Origin even without proxy headers.
	if got := send("203.0.113.9:45000", "", "http://app.example", true); got != http.StatusForbidden {
		t.Fatalf("http Origin over direct TLS: status %d, want 403", got)
	}
	// Untrusted peer spoofing X-Forwarded-Proto: https does not alter scheme.
	if got := send("203.0.113.9:45000", "https", "http://app.example", false); got != http.StatusOK {
		t.Fatalf("untrusted peer with spoofed X-Forwarded-Proto: status %d, want 200", got)
	}
	// Multi-hop proxy chain trusts the rightmost entry written by our edge proxy.
	if got := send("127.0.0.1:45000", "http, https", "http://app.example", false); got != http.StatusForbidden {
		t.Fatalf("http Origin with X-Forwarded-Proto 'http, https': status %d, want 403", got)
	}
	if got := send("127.0.0.1:45000", "https, http", "http://app.example", false); got != http.StatusOK {
		t.Fatalf("http Origin with X-Forwarded-Proto 'https, http': status %d, want 200", got)
	}
}
