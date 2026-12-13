package dashboard

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/bynine/godot-mcp-go/internal/protocol"
)

// runtimeFakeCaller answers editor calls from a per-method table and records
// every call it was given.
type runtimeFakeCaller struct {
	mu      sync.Mutex
	answers map[string]func(params map[string]any) (json.RawMessage, error)
	calls   []runtimeCall
}

type runtimeCall struct {
	Method string
	Params map[string]any
}

func (f *runtimeFakeCaller) Call(_ context.Context, method string, params map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	f.calls = append(f.calls, runtimeCall{method, params})
	fn := f.answers[method]
	f.mu.Unlock()
	if fn == nil {
		return nil, &protocol.Error{Code: -32601, Message: "Method not found: " + method}
	}
	return fn(params)
}

func (f *runtimeFakeCaller) last(t *testing.T) runtimeCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("no editor call was made")
	}
	return f.calls[len(f.calls)-1]
}

func runtimeAnswer(v any) func(map[string]any) (json.RawMessage, error) {
	return func(map[string]any) (json.RawMessage, error) {
		b, err := json.Marshal(v)
		return b, err
	}
}

const runtimeTestPort = 8102

// runtimeServer builds a Studio server over the fake and returns its full,
// security-gated handler and session token.
func runtimeServer(t *testing.T, f *runtimeFakeCaller) (http.Handler, string) {
	t.Helper()
	s, err := newServer(Options{HTTPPort: runtimeTestPort}, f, nil, newHub())
	if err != nil {
		t.Fatal(err)
	}
	return s.handler(), s.token
}

func runtimeDo(h http.Handler, method, target, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	req.Host = "127.0.0.1:8102"
	if token != "" {
		req.Header.Set(tokenHeader, token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func runtimeDecodeErr(t *testing.T, rec *httptest.ResponseRecorder) callError {
	t.Helper()
	var body struct {
		Error *callError `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error == nil {
		t.Fatalf("want a JSON error body, got %q (%v)", rec.Body.String(), err)
	}
	return *body.Error
}

func TestRuntimePanelRenders(t *testing.T) {
	h, _ := runtimeServer(t, &runtimeFakeCaller{})
	rec := runtimeDo(h, "GET", "/panel/runtime", "")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{`id="rt-root"`, `id="rt-tree"`, `id="rt-shot"`, `id="rt-actions"`, `id="rt-code"`, `id="rt-errors"`, `id="rt-pt-start"`, "swallowtail launch"} {
		if !strings.Contains(body, want) {
			t.Errorf("panel is missing %s", want)
		}
	}
}

// A tiny but real PNG header is enough: the handler only decodes base64.
var runtimePNG = []byte("\x89PNG\r\n\x1a\nfake-image-bytes")

func TestRuntimeScreenshotAnswersPNG(t *testing.T) {
	f := &runtimeFakeCaller{answers: map[string]func(map[string]any) (json.RawMessage, error){
		"runtime.screenshot": runtimeAnswer(map[string]any{
			"image_base64": base64.StdEncoding.EncodeToString(runtimePNG),
			"width":        1280.0, "height": 720.0, "black_frame": true, "format": "png",
		}),
	}}
	h, tok := runtimeServer(t, f)
	rec := runtimeDo(h, "POST", "/panel/runtime/screenshot?half=1", tok)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("Content-Type %q", ct)
	}
	if !bytes.Equal(rec.Body.Bytes(), runtimePNG) {
		t.Errorf("body is not the decoded PNG: %q", rec.Body.Bytes())
	}
	for k, want := range map[string]string{"X-Runtime-Width": "1280", "X-Runtime-Height": "720", "X-Runtime-Black-Frame": "true"} {
		if got := rec.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if got := f.last(t); got.Method != "runtime.screenshot" || got.Params["half_resolution"] != true {
		t.Errorf("call = %+v, want runtime.screenshot with half_resolution true", got)
	}

	runtimeDo(h, "POST", "/panel/runtime/screenshot", tok)
	if got := f.last(t); got.Params["half_resolution"] != false {
		t.Errorf("no ?half should ask for full resolution, got %+v", got.Params)
	}
}

func TestRuntimeScreenshotIsTokenGated(t *testing.T) {
	f := &runtimeFakeCaller{answers: map[string]func(map[string]any) (json.RawMessage, error){
		"runtime.screenshot": runtimeAnswer(map[string]any{"image_base64": base64.StdEncoding.EncodeToString(runtimePNG)}),
	}}
	h, _ := runtimeServer(t, f)
	if rec := runtimeDo(h, "POST", "/panel/runtime/screenshot", ""); rec.Code != http.StatusForbidden {
		t.Errorf("POST without the token: status %d, want 403", rec.Code)
	}
	if rec := runtimeDo(h, "POST", "/panel/runtime/screenshot", "wrong"); rec.Code != http.StatusForbidden {
		t.Errorf("POST with a wrong token: status %d, want 403", rec.Code)
	}
	if rec := runtimeDo(h, "GET", "/panel/runtime/screenshot", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: status %d, want 405 (a capture is not a drive-by GET)", rec.Code)
	}
	if len(f.calls) != 0 {
		t.Errorf("a refused request reached the editor: %+v", f.calls)
	}
}

func TestRuntimeScreenshotRefusal(t *testing.T) {
	f := &runtimeFakeCaller{answers: map[string]func(map[string]any) (json.RawMessage, error){
		"runtime.screenshot": func(map[string]any) (json.RawMessage, error) {
			return nil, &protocol.Error{Code: -32000, Message: "No scene is currently playing", Data: map[string]any{"suggestion": "Use scene.play first"}}
		},
	}}
	h, tok := runtimeServer(t, f)
	rec := runtimeDo(h, "POST", "/panel/runtime/screenshot", tok)
	if rec.Code != 200 {
		t.Fatalf("an addon refusal is a 200 carrying the error, got %d", rec.Code)
	}
	ce := runtimeDecodeErr(t, rec)
	if ce.Code != -32000 || ce.Message != "No scene is currently playing" || ce.Data["suggestion"] != "Use scene.play first" {
		t.Errorf("error = %+v", ce)
	}
}

func TestRuntimeScreenshotEditorDown(t *testing.T) {
	f := &runtimeFakeCaller{answers: map[string]func(map[string]any) (json.RawMessage, error){
		"runtime.screenshot": func(map[string]any) (json.RawMessage, error) { return nil, ErrNotConnected },
	}}
	h, tok := runtimeServer(t, f)
	rec := runtimeDo(h, "POST", "/panel/runtime/screenshot", tok)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", rec.Code)
	}
	if ce := runtimeDecodeErr(t, rec); ce.Code != -1 {
		t.Errorf("code %d, want -1", ce.Code)
	}
}

func TestRuntimeScreenshotWithoutImage(t *testing.T) {
	for name, res := range map[string]any{
		"missing":   map[string]any{"width": 10.0},
		"not-b64":   map[string]any{"image_base64": "%%%not base64%%%"},
		"empty-str": map[string]any{"image_base64": ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := &runtimeFakeCaller{answers: map[string]func(map[string]any) (json.RawMessage, error){"runtime.screenshot": runtimeAnswer(res)}}
			h, tok := runtimeServer(t, f)
			rec := runtimeDo(h, "POST", "/panel/runtime/screenshot", tok)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("status %d, want 502", rec.Code)
			}
			if ce := runtimeDecodeErr(t, rec); ce.Code != -32603 {
				t.Errorf("code %d, want -32603", ce.Code)
			}
		})
	}
}

func TestRuntimeActionsSortedWithLabels(t *testing.T) {
	f := &runtimeFakeCaller{answers: map[string]func(map[string]any) (json.RawMessage, error){
		"input_map.get_actions": runtimeAnswer(map[string]any{
			"source": "project_settings",
			"count":  4,
			"actions": map[string]any{
				"move_right": map[string]any{"deadzone": 0.5, "events": []any{
					map[string]any{"type": "key", "keycode": "", "physical_keycode": "D"},
					map[string]any{"type": "joypad_motion", "axis": 0.0, "axis_value": 1.0},
				}},
				"jump": map[string]any{"deadzone": 0.5, "events": []any{
					map[string]any{"type": "key", "keycode": "Space", "physical_keycode": ""},
					map[string]any{"type": "joypad_button", "button_index": 0.0},
				}},
				"save":  map[string]any{"deadzone": 0.2, "events": []any{map[string]any{"type": "key", "keycode": "S", "ctrl": true, "shift": true}}},
				"fire":  map[string]any{"deadzone": 0.5, "events": []any{map[string]any{"type": "mouse_button", "button_index": 1.0}, map[string]any{"type": "InputEventScreenTouch"}}},
				"empty": map[string]any{"deadzone": 0.5, "events": []any{}},
			},
		}),
	}}
	h, _ := runtimeServer(t, f)
	rec := runtimeDo(h, "GET", "/panel/runtime/actions", "")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Actions []runtimeAction `json:"actions"`
		Source  string          `json:"source"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want := []runtimeAction{
		{Name: "empty", Deadzone: 0.5, Bindings: []string{}},
		{Name: "fire", Deadzone: 0.5, Bindings: []string{"mouse 1", "InputEventScreenTouch"}},
		{Name: "jump", Deadzone: 0.5, Bindings: []string{"Space", "joy button 0"}},
		{Name: "move_right", Deadzone: 0.5, Bindings: []string{"D", "joy axis 0+"}},
		{Name: "save", Deadzone: 0.2, Bindings: []string{"Ctrl+Shift+S"}},
	}
	if !reflect.DeepEqual(body.Actions, want) {
		t.Errorf("actions =\n%+v\nwant\n%+v", body.Actions, want)
	}
	if body.Source != "project_settings" {
		t.Errorf("source %q", body.Source)
	}
	if got := f.last(t); got.Method != "input_map.get_actions" || len(got.Params) != 0 {
		t.Errorf("call = %+v", got)
	}

	runtimeDo(h, "GET", "/panel/runtime/actions?builtin=1", "")
	if got := f.last(t); got.Params["include_builtin"] != true {
		t.Errorf("?builtin=1 should pass include_builtin, got %+v", got.Params)
	}
}

func TestRuntimeActionsRefusal(t *testing.T) {
	f := &runtimeFakeCaller{} // input_map.get_actions unknown: -32601
	h, _ := runtimeServer(t, f)
	rec := runtimeDo(h, "GET", "/panel/runtime/actions", "")
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	if ce := runtimeDecodeErr(t, rec); ce.Code != -32601 {
		t.Errorf("code %d, want -32601", ce.Code)
	}
}

func TestRuntimeScenesSkipsAddonsAndSorts(t *testing.T) {
	f := &runtimeFakeCaller{answers: map[string]func(map[string]any) (json.RawMessage, error){
		"project.search": runtimeAnswer(map[string]any{"count": 4, "matches": []string{
			"res://levels/b.tscn", "res://addons/swallowtail/fixture.tscn", "res://a.tscn", "res://levels/a.tscn",
		}}),
	}}
	h, _ := runtimeServer(t, f)
	rec := runtimeDo(h, "GET", "/panel/runtime/scenes", "")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Scenes    []string `json:"scenes"`
		Truncated bool     `json:"truncated"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want := []string{"res://a.tscn", "res://levels/a.tscn", "res://levels/b.tscn"}
	if !reflect.DeepEqual(body.Scenes, want) || body.Truncated {
		t.Errorf("scenes = %v truncated=%v, want %v false", body.Scenes, body.Truncated, want)
	}
	got := f.last(t)
	if got.Method != "project.search" || got.Params["file_type"] != "tscn" || got.Params["max_results"] != runtimeSceneCap {
		t.Errorf("call = %+v", got)
	}
}

func TestRuntimeScenesEditorDown(t *testing.T) {
	f := &runtimeFakeCaller{answers: map[string]func(map[string]any) (json.RawMessage, error){
		"project.search": func(map[string]any) (json.RawMessage, error) { return nil, errors.New("editor not reachable") },
	}}
	h, _ := runtimeServer(t, f)
	if rec := runtimeDo(h, "GET", "/panel/runtime/scenes", ""); rec.Code != http.StatusBadGateway {
		t.Errorf("status %d, want 502", rec.Code)
	}
}

func TestRuntimeBindingLabel(t *testing.T) {
	cases := []struct {
		e    runtimeEvent
		want string
	}{
		{runtimeEvent{Type: "key", Keycode: "Space"}, "Space"},
		{runtimeEvent{Type: "key", PhysicalKeycode: "W"}, "W"},
		{runtimeEvent{Type: "key"}, "key"},
		{runtimeEvent{Type: "key", Keycode: "Q", Alt: true, Meta: true}, "Alt+Meta+Q"},
		{runtimeEvent{Type: "joypad_motion", Axis: 1, AxisValue: -1}, "joy axis 1-"},
		{runtimeEvent{}, "event"},
	}
	for _, c := range cases {
		if got := runtimeBindingLabel(c.e); got != c.want {
			t.Errorf("runtimeBindingLabel(%+v) = %q, want %q", c.e, got, c.want)
		}
	}
}
