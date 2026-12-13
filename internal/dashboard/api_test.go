package dashboard

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bynine/godot-mcp-go/internal/protocol"
)

// coreFakeCaller answers from a table: method -> result JSON, or an error.
type coreFakeCaller struct {
	results map[string]string
	errs    map[string]error
	got     []string
}

func (f *coreFakeCaller) Call(_ context.Context, method string, _ map[string]any) (json.RawMessage, error) {
	f.got = append(f.got, method)
	if err, ok := f.errs[method]; ok {
		return nil, err
	}
	if r, ok := f.results[method]; ok {
		return json.RawMessage(r), nil
	}
	return nil, &protocol.Error{Code: -32601, Message: "Method not found: " + method}
}

func coreTestServer(t *testing.T, c Caller) (*server, http.Handler) {
	t.Helper()
	s, err := newServer(Options{HTTPPort: 8090}, c, nil, newHub())
	if err != nil {
		t.Fatal(err)
	}
	return s, s.handler()
}

func coreDo(h http.Handler, method, target, body, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Host = "127.0.0.1:8090"
	if token != "" {
		r.Header.Set(tokenHeader, token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestIndexCarriesTheSessionToken(t *testing.T) {
	s, h := coreTestServer(t, &coreFakeCaller{})
	w := coreDo(h, "GET", "/", "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `content="`+s.token+`"`) {
		t.Fatalf("index %d does not carry the token", w.Code)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("the token page must not be cached")
	}
}

func TestCallRelaysResultsAndErrors(t *testing.T) {
	fake := &coreFakeCaller{
		results: map[string]string{"project.info": `{"name":"demo"}`},
		errs:    map[string]error{"node.get": &protocol.Error{Code: -32001, Message: "Node 'X' not found"}, "scene.tree": ErrNotConnected},
	}
	s, h := coreTestServer(t, fake)

	w := coreDo(h, "POST", "/api/call", `{"method":"project.info"}`, s.token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"result":{"name":"demo"}`) {
		t.Fatalf("ok call: %d %s", w.Code, w.Body)
	}
	w = coreDo(h, "POST", "/api/call", `{"method":"node.get","params":{"node_path":"X"}}`, s.token)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"code":-32001`) {
		t.Fatalf("refused call: %d %s", w.Code, w.Body)
	}
	w = coreDo(h, "POST", "/api/call", `{"method":"scene.tree"}`, s.token)
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), `"code":-1`) {
		t.Fatalf("unreachable editor: %d %s", w.Code, w.Body)
	}
	w = coreDo(h, "POST", "/api/call", `not json`, s.token)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad body: %d", w.Code)
	}
	w = coreDo(h, "POST", "/api/call", `{"method":"project.info"}`, "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("tokenless call reached the editor: %d", w.Code)
	}
}

func TestEventsStreamsHubEvents(t *testing.T) {
	s, h := coreTestServer(t, &coreFakeCaller{})
	srv := httptest.NewServer(h)
	defer srv.Close()
	// The guard wants Host 127.0.0.1:8090; point the request at the test server
	// but present that Host.
	req, _ := http.NewRequest("GET", srv.URL+"/events?token="+s.token, nil)
	req.Host = "127.0.0.1:8090"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	rd := bufio.NewReader(resp.Body)
	readFrame := func() string {
		var b strings.Builder
		for {
			line, err := rd.ReadString('\n')
			if err != nil {
				t.Fatalf("stream ended: %v", err)
			}
			if line == "\n" {
				return b.String()
			}
			b.WriteString(line)
		}
	}
	if f := readFrame(); !strings.HasPrefix(f, "event: connection\n") {
		t.Fatalf("first frame %q", f)
	}
	// Multi-line JSON must arrive as one data line.
	s.hub.publish(Event{Topic: "activity", Data: json.RawMessage("{\n  \"type\": \"saved\"\n}")})
	if f := readFrame(); f != "event: activity\ndata: {\"type\":\"saved\"}\n" {
		t.Fatalf("activity frame %q", f)
	}
}
