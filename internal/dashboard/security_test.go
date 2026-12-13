package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func coreGuardHandler(token string) http.Handler {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	return guard{port: 8090, token: token}.wrap(ok)
}

func TestGuardRefusesWhatABrowserPageCouldForge(t *testing.T) {
	const tok = "s3cret"
	h := coreGuardHandler(tok)
	cases := []struct {
		name, method, target, host, origin, token string
		want                                      int
	}{
		{"page GET on loopback", "GET", "/", "127.0.0.1:8090", "", "", 200},
		{"localhost host", "GET", "/", "localhost:8090", "", "", 200},
		{"ipv6 loopback host", "GET", "/", "[::1]:8090", "", "", 200},
		{"DNS rebinding host", "GET", "/", "evil.example:8090", "", "", 403},
		{"loopback on another port", "GET", "/", "127.0.0.1:9999", "", "", 403},
		{"host without port", "GET", "/", "127.0.0.1", "", "", 403},
		{"cross-site origin GET", "GET", "/api/state", "127.0.0.1:8090", "http://evil.example", "", 403},
		{"null origin", "GET", "/api/state", "127.0.0.1:8090", "null", "", 403},
		{"https loopback origin", "GET", "/api/state", "127.0.0.1:8090", "https://127.0.0.1:8090", "", 403},
		{"same origin GET", "GET", "/api/state", "127.0.0.1:8090", "http://127.0.0.1:8090", "", 200},
		{"POST without token", "POST", "/api/call", "127.0.0.1:8090", "http://127.0.0.1:8090", "", 403},
		{"POST wrong token", "POST", "/api/call", "127.0.0.1:8090", "http://127.0.0.1:8090", "nope", 403},
		{"POST right token", "POST", "/api/call", "127.0.0.1:8090", "http://127.0.0.1:8090", tok, 200},
		{"POST right token, cross origin", "POST", "/api/call", "127.0.0.1:8090", "http://evil.example", tok, 403},
		{"PUT without token", "PUT", "/panel/scene/x", "127.0.0.1:8090", "", "", 403},
		{"events without token", "GET", "/events", "127.0.0.1:8090", "", "", 403},
		{"events wrong token", "GET", "/events?token=nope", "127.0.0.1:8090", "", "", 403},
		{"events right token", "GET", "/events?token=" + tok, "127.0.0.1:8090", "", "", 200},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(c.method, c.target, strings.NewReader("{}"))
			r.Host = c.host
			if c.origin != "" {
				r.Header.Set("Origin", c.origin)
			}
			if c.token != "" {
				r.Header.Set(tokenHeader, c.token)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != c.want {
				t.Fatalf("status %d, want %d (%s)", w.Code, c.want, strings.TrimSpace(w.Body.String()))
			}
		})
	}
}

func TestGuardSetsHardeningHeaders(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.Host = "127.0.0.1:8090"
	w := httptest.NewRecorder()
	coreGuardHandler("t").ServeHTTP(w, r)
	for k, v := range map[string]string{"X-Frame-Options": "DENY", "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer"} {
		if got := w.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

func TestNewTokenIsLongAndFresh(t *testing.T) {
	a, b := newToken(), newToken()
	if len(a) != 48 || a == b {
		t.Fatalf("tokens %q / %q: want 48 hex chars, distinct", a, b)
	}
}
