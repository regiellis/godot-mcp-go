package dashboard

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Studio can change the project (node.set, input, editor.run_script through the
// command palette), where the read-only dashboard it grew from could not. A web
// page open in the same browser must not be able to drive it, so every request
// passes three gates:
//
//  1. Host must name this server on a loopback address. A DNS-rebinding page
//     reaches 127.0.0.1 under its own hostname, and its Host header gives it away.
//  2. Origin, when the browser sends one, must be this server's own loopback
//     origin. A cross-site fetch or EventSource carries the attacker's origin.
//  3. Anything that is not a GET or HEAD carries the session token in the
//     X-Studio-Token header, and the event stream carries it as ?token=. The token
//     is minted at startup and only ever written into the page this server
//     serves, which another origin cannot read.
//
// The addon's own WebSocket stays open to local processes by design (see the
// threat-model notes in docs/); this guards the new door Studio adds.

const tokenHeader = "X-Studio-Token"

func newToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic("studio: no randomness for the session token: " + err.Error())
	}
	return hex.EncodeToString(b)
}

type guard struct {
	port  int
	token string
}

func (g guard) tokenOK(got string) bool {
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(g.token)) == 1
}

// loopbackHost reports whether hostport names this server's port on a loopback
// address (127.0.0.0/8, ::1, or localhost).
func (g guard) loopbackHost(hostport string) bool {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return false
	}
	if p, err := strconv.Atoi(port); err != nil || p != g.port {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// check returns "" when r may proceed, or the reason it is refused.
func (g guard) check(r *http.Request) string {
	if !g.loopbackHost(r.Host) {
		return "host not allowed"
	}
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		if err != nil || u.Scheme != "http" || !g.loopbackHost(u.Host) {
			return "origin not allowed"
		}
	}
	switch {
	case r.URL.Path == "/events":
		if !g.tokenOK(r.URL.Query().Get("token")) {
			return "missing or wrong session token"
		}
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		if !g.tokenOK(r.Header.Get(tokenHeader)) {
			return "missing or wrong session token"
		}
	}
	return ""
}

func (g guard) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if why := g.check(r); why != "" {
			http.Error(w, "studio: "+why, http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}
