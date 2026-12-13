package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/bynine/godot-mcp-go/internal/protocol"
)

// sceneFakeCaller answers editor calls from a table of handlers and records
// every call it receives.
type sceneFakeCaller struct {
	mu       sync.Mutex
	handlers map[string]func(params map[string]any) (json.RawMessage, error)
	calls    []sceneCall
}

type sceneCall struct {
	Method string
	Params map[string]any
}

func (f *sceneFakeCaller) Call(_ context.Context, method string, params map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	f.calls = append(f.calls, sceneCall{method, params})
	h, ok := f.handlers[method]
	f.mu.Unlock()
	if !ok {
		return nil, &protocol.Error{Code: -32601, Message: "no fake for " + method}
	}
	return h(params)
}

func (f *sceneFakeCaller) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.Method == method {
			n++
		}
	}
	return n
}

func (f *sceneFakeCaller) last(method string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].Method == method {
			return f.calls[i].Params
		}
	}
	return nil
}

func sceneRaw(s string) func(map[string]any) (json.RawMessage, error) {
	return func(map[string]any) (json.RawMessage, error) { return json.RawMessage(s), nil }
}

// sceneLabelFake is a Label under a two-link class chain (Label, Node), with a
// float, a Vector2, a Color, a resource, and two script variables no class declares.
func sceneLabelFake() *sceneFakeCaller {
	return &sceneFakeCaller{handlers: map[string]func(map[string]any) (json.RawMessage, error){
		"node.get": sceneRaw(`{"node_path":"Label","type":"Label","properties":{
			"text":"hi","visible_ratio":1.0,"size":{"x":10.0,"y":2.5},
			"modulate":{"r":1.0,"g":0.5,"b":1.0,"a":1.0,"html":"#ff80ffff"},
			"label_settings":{"type":"LabelSettings","path":"res://main.tscn::LabelSettings_1"},
			"process_mode":0,"name":"Label",
			"speed":2.0,"lives":3}}`),
		"engine.class_info": func(p map[string]any) (json.RawMessage, error) {
			switch p["class"] {
			case "Label":
				return json.RawMessage(`{"class":"Label","inherits":"Node","properties":[
					{"name":"text","type":"String"},{"name":"label_settings","type":"LabelSettings"},
					{"name":"visible_ratio","type":"float"},{"name":"size","type":"Vector2"},
					{"name":"modulate","type":"Color"},{"name":"not_in_node_get","type":"int"}]}`), nil
			case "Node":
				return json.RawMessage(`{"class":"Node","inherits":"Object","properties":[
					{"name":"name","type":"StringName"},{"name":"process_mode","type":"int"}]}`), nil
			}
			return nil, &protocol.Error{Code: -32001, Message: "Class not found"}
		},
	}}
}

func sceneServer(t *testing.T, c Caller) http.Handler {
	t.Helper()
	s, err := newServer(Options{HTTPPort: 8101}, c, nil, newHub())
	if err != nil {
		t.Fatal(err)
	}
	return s.handler()
}

func sceneGet(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = "127.0.0.1:8101"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body, _ := io.ReadAll(rec.Body)
	return rec.Code, string(body)
}

func sceneDecodeInspect(t *testing.T, body string) sceneInspect {
	t.Helper()
	var out sceneInspect
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return out
}

func TestSceneInspectGroupsByClassAndTypesRows(t *testing.T) {
	f := sceneLabelFake()
	code, body := sceneGet(t, sceneServer(t, f), "/panel/scene/inspect?node=Label")
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	got := sceneDecodeInspect(t, body)
	if got.NodePath != "Label" || got.Type != "Label" || got.Count != 9 {
		t.Fatalf("header = %+v", got)
	}
	if strings.Join(got.Chain, ",") != "Label,Node" {
		t.Fatalf("chain = %v", got.Chain)
	}
	var classes []string
	kinds := map[string]string{}
	types := map[string]string{}
	for _, sec := range got.Sections {
		classes = append(classes, sec.Class)
		for _, p := range sec.Props {
			kinds[p.Name], types[p.Name] = p.Kind, p.Type
		}
	}
	if strings.Join(classes, ",") != "Label,Node,other" {
		t.Fatalf("sections = %v", classes)
	}
	// Label's section keeps the class's declaration order.
	var order []string
	for _, p := range got.Sections[0].Props {
		order = append(order, p.Name)
	}
	if strings.Join(order, ",") != "text,label_settings,visible_ratio,size,modulate" {
		t.Fatalf("Label order = %v", order)
	}
	want := map[string]string{
		"text": "string", "label_settings": "json", "visible_ratio": "float", "size": "vector2",
		"modulate": "color", "name": "string", "process_mode": "int",
		"speed": "float", "lives": "int", // undeclared: typed from the value
	}
	for name, kind := range want {
		if kinds[name] != kind {
			t.Errorf("%s kind = %q, want %q", name, kinds[name], kind)
		}
	}
	if types["speed"] != "float" || types["lives"] != "int" || types["name"] != "StringName" {
		t.Errorf("types = %v", types)
	}
	// A float keeps its literal text, so the browser can show 1.0 as a float.
	if !strings.Contains(body, `"value":1.0`) || !strings.Contains(body, `"value":2.0`) {
		t.Errorf("float literals lost: %s", body)
	}
	if p := f.last("node.get"); p["node_path"] != "Label" || p["category"] != nil || p["properties"] != nil {
		t.Errorf("node.get params = %v", p)
	}
}

func TestSceneInspectCachesClassInfo(t *testing.T) {
	f := sceneLabelFake()
	h := sceneServer(t, f)
	for i := 0; i < 3; i++ {
		if code, body := sceneGet(t, h, "/panel/scene/inspect?node=Label"); code != http.StatusOK {
			t.Fatalf("status %d: %s", code, body)
		}
	}
	if n := f.count("engine.class_info"); n != 2 {
		t.Fatalf("engine.class_info called %d times, want 2 (Label and Node, once each)", n)
	}
	if n := f.count("node.get"); n != 3 {
		t.Fatalf("node.get called %d times, want 3 (values are never cached)", n)
	}
}

func TestSceneInspectForwardsCategoryAndProps(t *testing.T) {
	f := sceneLabelFake()
	h := sceneServer(t, f)
	sceneGet(t, h, "/panel/scene/inspect?node=Label&category=vis")
	if p := f.last("node.get"); p["category"] != "vis" || p["properties"] != nil {
		t.Fatalf("category read params = %v", p)
	}
	// props wins over category, and splits on commas (sub-property paths kept whole).
	sceneGet(t, h, "/panel/scene/inspect?node=Label&category=vis&props=text,+shape:size,")
	p := f.last("node.get")
	props, _ := p["properties"].([]string)
	if strings.Join(props, "|") != "text|shape:size" || p["category"] != nil {
		t.Fatalf("props read params = %v", p)
	}
}

func TestSceneInspectReportsMissing(t *testing.T) {
	f := sceneLabelFake()
	f.handlers["node.get"] = sceneRaw(`{"node_path":"Body","type":"Node","properties":{"shape:size":{"x":4.0,"y":4.0}},"missing":["nope"]}`)
	code, body := sceneGet(t, sceneServer(t, f), "/panel/scene/inspect?node=Body&props=shape:size,nope")
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	got := sceneDecodeInspect(t, body)
	if len(got.Missing) != 1 || got.Missing[0] != "nope" {
		t.Fatalf("missing = %v", got.Missing)
	}
	if len(got.Sections) != 1 || got.Sections[0].Class != "other" || got.Sections[0].Props[0].Kind != "vector2" {
		t.Fatalf("sections = %+v", got.Sections)
	}
}

func TestSceneInspectUnknownClassFallsBackToValues(t *testing.T) {
	f := sceneLabelFake()
	f.handlers["node.get"] = sceneRaw(`{"node_path":".","type":"Mystery","properties":{"on":true,"tint":{"r":0.0,"g":0.0,"b":0.0,"a":1.0,"html":"#000000ff"},"pos":{"x":1.0,"y":2.0,"z":3.0},"items":[1,2],"blob":{"k":1},"res":null}}`)
	code, body := sceneGet(t, sceneServer(t, f), "/panel/scene/inspect?node=.")
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	got := sceneDecodeInspect(t, body)
	if len(got.Chain) != 0 || len(got.Sections) != 1 || got.Sections[0].Class != "other" {
		t.Fatalf("got %+v", got)
	}
	kinds := map[string]string{}
	for _, p := range got.Sections[0].Props {
		kinds[p.Name] = p.Kind + "/" + p.Type
	}
	want := map[string]string{"on": "bool/bool", "tint": "color/Color", "pos": "vector3/Vector3",
		"items": "json/Array", "blob": "json/Dictionary", "res": "json/Nil"}
	for k, v := range want {
		if kinds[k] != v {
			t.Errorf("%s = %q, want %q", k, kinds[k], v)
		}
	}
}

func TestSceneInspectErrors(t *testing.T) {
	f := sceneLabelFake()
	h := sceneServer(t, f)
	if code, body := sceneGet(t, h, "/panel/scene/inspect"); code != http.StatusBadRequest || !strings.Contains(body, "-32602") {
		t.Fatalf("no node: %d %s", code, body)
	}
	f.handlers["node.get"] = func(map[string]any) (json.RawMessage, error) {
		return nil, &protocol.Error{Code: -32001, Message: "Node 'Nope' not found", Data: map[string]any{"suggestion": "Use scene.tree"}}
	}
	code, body := sceneGet(t, h, "/panel/scene/inspect?node=Nope")
	if code != http.StatusOK || !strings.Contains(body, `"code":-32001`) || !strings.Contains(body, "Use scene.tree") {
		t.Fatalf("addon refusal: %d %s", code, body)
	}
	f.handlers["node.get"] = func(map[string]any) (json.RawMessage, error) { return nil, ErrNotConnected }
	code, body = sceneGet(t, h, "/panel/scene/inspect?node=Label")
	if code != http.StatusBadGateway || !strings.Contains(body, `"code":-1`) {
		t.Fatalf("offline: %d %s", code, body)
	}
}

func TestSceneScenesFlattensAndSorts(t *testing.T) {
	f := &sceneFakeCaller{handlers: map[string]func(map[string]any) (json.RawMessage, error){
		"project.tree": sceneRaw(`{"tree":{"name":"","path":"res://","type":"directory","children":[
			{"name":"z.tscn","path":"res://z.tscn","type":"file"},
			{"name":"levels","path":"res://levels","type":"directory","children":[
				{"name":"a.tscn","path":"res://levels/a.tscn","type":"file"},
				{"name":"deep","path":"res://levels/deep","type":"directory","children":[
					{"name":"b.tscn","path":"res://levels/deep/b.tscn","type":"file"}]}]},
			{"name":"main.tscn","path":"res://main.tscn","type":"file"}]}}`),
	}}
	code, body := sceneGet(t, sceneServer(t, f), "/panel/scene/scenes")
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	var got struct{ Scenes []string }
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Scenes, ",") != "res://levels/a.tscn,res://levels/deep/b.tscn,res://main.tscn,res://z.tscn" {
		t.Fatalf("scenes = %v", got.Scenes)
	}
	if p := f.last("project.tree"); p["filter"] != "*.tscn" {
		t.Fatalf("project.tree params = %v", p)
	}
}

func TestSceneScenesEmptyAndOffline(t *testing.T) {
	f := &sceneFakeCaller{handlers: map[string]func(map[string]any) (json.RawMessage, error){
		"project.tree": sceneRaw(`{"tree":{"name":"","path":"res://","type":"directory"}}`),
	}}
	h := sceneServer(t, f)
	if code, body := sceneGet(t, h, "/panel/scene/scenes"); code != http.StatusOK || !strings.Contains(body, `"scenes":[]`) {
		t.Fatalf("empty: %d %s", code, body)
	}
	f.handlers["project.tree"] = func(map[string]any) (json.RawMessage, error) { return nil, ErrNotConnected }
	if code, body := sceneGet(t, h, "/panel/scene/scenes"); code != http.StatusBadGateway || !strings.Contains(body, `"code":-1`) {
		t.Fatalf("offline: %d %s", code, body)
	}
}

func TestScenePanelFragment(t *testing.T) {
	code, body := sceneGet(t, sceneServer(t, &sceneFakeCaller{}), "/panel/scene")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	for _, id := range []string{`id="sc-root"`, `id="sc-tree"`, `id="sc-insp"`, `id="sc-node"`, `id="sc-follow"`, `id="sc-save"`, `class="sp-offline"`} {
		if !strings.Contains(body, id) {
			t.Errorf("fragment lacks %s", id)
		}
	}
}

func TestSceneKindAndInference(t *testing.T) {
	cases := []struct {
		typ  string
		v    any
		want string
	}{
		{"String", "x", "string"},
		{"NodePath", "../A", "string"},
		{"String", nil, "json"}, // declared String but no string value: do not guess
		{"Vector2i", map[string]any{"x": json.Number("1"), "y": json.Number("2")}, "vector2i"},
		{"Vector3", "Vector3(1,2,3)", "json"},
		{"Color", map[string]any{"r": 1}, "color"},
		{"Rect2", map[string]any{"x": 0}, "json"},
		{"PackedFloat32Array", []any{}, "json"},
	}
	for _, c := range cases {
		if got := sceneKind(c.typ, c.v); got != c.want {
			t.Errorf("sceneKind(%q, %v) = %q, want %q", c.typ, c.v, got, c.want)
		}
	}
	if got := sceneInferType(json.Number("1e3")); got != "float" {
		t.Errorf("1e3 inferred %q", got)
	}
	if got := sceneInferType(map[string]any{"type": "Theme", "path": ""}); got != "Resource" {
		t.Errorf("resource inferred %q", got)
	}
}
