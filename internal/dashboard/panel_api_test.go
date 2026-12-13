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
	"unicode"

	"github.com/bynine/godot-mcp-go/internal/protocol"
)

// apiFakeCaller answers editor calls from a function and records them.
type apiFakeCaller struct {
	mu    sync.Mutex
	calls []apiFakeCall
	fn    func(method string, params map[string]any) (any, error)
}

type apiFakeCall struct {
	Method string
	Params map[string]any
}

func (f *apiFakeCaller) Call(_ context.Context, method string, params map[string]any) (json.RawMessage, error) {
	f.mu.Lock()
	f.calls = append(f.calls, apiFakeCall{method, params})
	f.mu.Unlock()
	v, err := f.fn(method, params)
	if err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

func (f *apiFakeCaller) count(method string) int {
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

const apiTestPort = 8104

func apiTestServer(t *testing.T, opts Options, caller Caller) http.Handler {
	t.Helper()
	opts.HTTPPort = apiTestPort
	s, err := newServer(opts, caller, nil, newHub())
	if err != nil {
		t.Fatal(err)
	}
	return s.handler()
}

// apiGet runs one GET through the whole handler, security gate included.
func apiGet(t *testing.T, h http.Handler, target string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Host = "127.0.0.1:8104"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body, _ := io.ReadAll(rec.Result().Body)
	return rec.Code, string(body)
}

func apiGetJSON(t *testing.T, h http.Handler, target string, out any) int {
	t.Helper()
	code, body := apiGet(t, h, target)
	if err := json.Unmarshal([]byte(body), out); err != nil {
		t.Fatalf("GET %s: %d %q is not JSON: %v", target, code, body, err)
	}
	return code
}

func TestAPIPanelShellRenders(t *testing.T) {
	h := apiTestServer(t, Options{}, &apiFakeCaller{fn: func(string, map[string]any) (any, error) { return nil, nil }})
	code, body := apiGet(t, h, "/panel/api")
	if code != 200 || !strings.Contains(body, `id="api-root"`) || !strings.Contains(body, "data-example=") {
		t.Fatalf("shell: %d %s", code, body)
	}
}

func TestAPISearchGroupsByKind(t *testing.T) {
	fake := &apiFakeCaller{fn: func(method string, p map[string]any) (any, error) {
		return map[string]any{
			"query": p["query"], "count": 4, "total_matched": 9, "truncated": true, "match_mode": "substring",
			"matches": []any{
				map[string]any{"class": "AcceptDialog", "methods": []string{"get_label"}},
				map[string]any{"class": "Label"},
				map[string]any{"class": "LabelSettings", "properties": []string{"label_x"}, "methods": []string{"set_label_x"}},
				map[string]any{"class": "MyLabel", "kind": "script", "base": "Label", "script_path": "res://my_label.gd"},
			},
		}, nil
	}}
	h := apiTestServer(t, Options{}, fake)
	var v apiSearchView
	if code := apiGetJSON(t, h, "/panel/api/search?q=Label&limit=4", &v); code != 200 {
		t.Fatalf("status %d", code)
	}
	if got := fake.calls[0].Params; got["query"] != "Label" || got["limit"] != 4 {
		t.Fatalf("engine.search params = %v", got)
	}
	var classes []string
	for _, c := range v.Classes {
		classes = append(classes, c.Class)
	}
	if strings.Join(classes, ",") != "Label,LabelSettings" {
		t.Fatalf("classes = %v (a member-only hit like AcceptDialog is not a class match)", classes)
	}
	if len(v.Properties) != 1 || v.Properties[0] != (apiSearchMember{"LabelSettings", "label_x"}) {
		t.Fatalf("properties = %+v", v.Properties)
	}
	if len(v.Methods) != 2 || v.Methods[0] != (apiSearchMember{"AcceptDialog", "get_label"}) {
		t.Fatalf("methods = %+v", v.Methods)
	}
	if len(v.Scripts) != 1 || v.Scripts[0].Base != "Label" || v.Scripts[0].ScriptPath != "res://my_label.gd" {
		t.Fatalf("scripts = %+v", v.Scripts)
	}
	if !v.Truncated || v.Total != 9 || v.Entries != 4 {
		t.Fatalf("truncation not carried: %+v", v)
	}
}

func TestAPISearchFuzzyEntryWithoutMembersIsAClass(t *testing.T) {
	raw := apiSearchRaw{MatchMode: "fuzzy"}
	raw.Matches = append(raw.Matches, struct {
		Class      string   `json:"class"`
		Kind       string   `json:"kind"`
		Base       string   `json:"base"`
		ScriptPath string   `json:"script_path"`
		Properties []string `json:"properties"`
		Methods    []string `json:"methods"`
	}{Class: "CharacterBody2D"})
	v := apiGroupSearch(raw, "chbody", 50)
	if len(v.Classes) != 1 || v.Classes[0].Class != "CharacterBody2D" {
		t.Fatalf("fuzzy class hit lost: %+v", v)
	}
}

func TestAPISearchStates(t *testing.T) {
	h := apiTestServer(t, Options{}, &apiFakeCaller{fn: func(string, map[string]any) (any, error) {
		return nil, ErrNotConnected
	}})
	if code, _ := apiGet(t, h, "/panel/api/search?q=+"); code != 400 {
		t.Fatalf("empty query: %d, want 400", code)
	}
	var body struct {
		Error callError `json:"error"`
	}
	if code := apiGetJSON(t, h, "/panel/api/search?q=x", &body); code != 502 || body.Error.Code != -1 {
		t.Fatalf("offline: %d %+v, want 502 code -1", code, body)
	}
}

// apiFakeClassDB answers engine.class_info for a tiny hierarchy.
func apiFakeClassDB() *apiFakeCaller {
	parents := map[string]string{"Label": "Control", "Control": "CanvasItem", "CanvasItem": "Node", "Node": "Object", "Object": ""}
	return &apiFakeCaller{fn: func(method string, p map[string]any) (any, error) {
		cls, _ := p["class"].(string)
		parent, ok := parents[cls]
		if method != "engine.class_info" || !ok {
			return nil, &protocol.Error{Code: -32001, Message: "Class '" + cls + "' not found"}
		}
		res := map[string]any{"class": cls, "inherits": parent, "can_instantiate": true, "own_members_only": p["inherited"] == nil}
		if cls == "Label" && p["filter"] != apiNoMatch {
			res["properties"] = []any{map[string]any{"name": "text", "type": "String"}}
			res["methods"] = []any{
				map[string]any{"name": "set_text", "return": "Nil", "args": []any{map[string]any{"name": "text", "type": "String"}}},
				map[string]any{"name": "get_line_count", "return": "int", "args": []any{}},
			}
			res["signals"] = []any{map[string]any{"name": "changed", "args": []any{}}}
		}
		return res, nil
	}}
}

func TestAPIClassPageAndChain(t *testing.T) {
	fake := apiFakeClassDB()
	h := apiTestServer(t, Options{}, fake)
	var v apiClassView
	if code := apiGetJSON(t, h, "/panel/api/class?class=Label&inherited=1&filter=te", &v); code != 200 {
		t.Fatalf("status %d", code)
	}
	if got := strings.Join(v.Chain, " > "); got != "Label > Control > CanvasItem > Node > Object" {
		t.Fatalf("chain = %q", got)
	}
	if !v.Inherited || v.Filter != "te" {
		t.Fatalf("toggle/filter not echoed: %+v", v)
	}
	first := fake.calls[0].Params
	if first["inherited"] != true || first["filter"] != "te" {
		t.Fatalf("class_info params = %v", first)
	}
	for _, c := range fake.calls[1:] {
		if c.Params["filter"] != apiNoMatch {
			t.Fatalf("chain step fetched members: %v", c.Params)
		}
	}
	if v.Methods[0].Signature != "set_text(text: String) -> Nil" || v.Methods[1].Signature != "get_line_count() -> int" {
		t.Fatalf("signatures = %q, %q", v.Methods[0].Signature, v.Methods[1].Signature)
	}
	if v.Signals[0].Signature != "changed()" {
		t.Fatalf("signal signature = %q", v.Signals[0].Signature)
	}

	before := fake.count("engine.class_info")
	if code := apiGetJSON(t, h, "/panel/api/class?class=Label&chain=0", &v); code != 200 || len(v.Chain) != 0 {
		t.Fatalf("chain=0: %d %+v", code, v.Chain)
	}
	if fake.count("engine.class_info")-before != 1 {
		t.Fatal("chain=0 still walked the chain")
	}
}

func TestAPIClassRefusalIsA200WithTheAddonsError(t *testing.T) {
	h := apiTestServer(t, Options{}, apiFakeClassDB())
	var body struct {
		Error callError `json:"error"`
	}
	if code := apiGetJSON(t, h, "/panel/api/class?class=Vector2", &body); code != 200 || body.Error.Code != -32001 {
		t.Fatalf("refusal: %d %+v", code, body)
	}
	if code, _ := apiGet(t, h, "/panel/api/class"); code != 400 {
		t.Fatalf("missing class: %d, want 400", code)
	}
}

// The chain walk's filter travels to the editor and back through
// stats.snapshot's recent ring, where a control character broke the JSON.
func TestAPINoMatchFilterIsPrintableAndNoIdentifier(t *testing.T) {
	for _, r := range apiNoMatch {
		if !unicode.IsPrint(r) || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) {
			t.Fatalf("apiNoMatch %q must be printable and never part of an identifier", apiNoMatch)
		}
	}
}

func TestAPIDocMemberAndProse(t *testing.T) {
	fake := &apiFakeCaller{fn: func(method string, p map[string]any) (any, error) {
		if p["member"] == "text" {
			return map[string]any{"class": "Label", "member": "text", "hits": []any{
				map[string]any{"kind": "property", "owner": "Label", "signature": `text: String [default: ""]`, "description": "The [b]text[/b] to show."},
			}}, nil
		}
		return map[string]any{"class": "Label", "inherits": "Control", "brief": "A [Control] for text.", "description": "Use [RichTextLabel].",
			"tutorials": []any{map[string]any{"title": "ok", "link": "https://godotengine.org"}, map[string]any{"title": "bad", "link": "javascript:alert(1)"}}}, nil
	}}
	h := apiTestServer(t, Options{}, fake)
	var page apiDocView
	apiGetJSON(t, h, "/panel/api/doc?class=Label", &page)
	if !strings.Contains(page.BriefHTML, `data-class="Control"`) || len(page.Tutorials) != 1 {
		t.Fatalf("class doc: %+v", page)
	}
	var mem apiDocView
	apiGetJSON(t, h, "/panel/api/doc?class=Label&member=text", &mem)
	if fake.calls[1].Params["member"] != "text" || len(mem.Hits) != 1 || mem.Hits[0].HTML != "The <b>text</b> to show." {
		t.Fatalf("member doc: %+v", mem)
	}
}

func TestAPIProseEscapesEverythingButItsOwnTags(t *testing.T) {
	in := `<script>alert(1)</script> "q" [b]bold [code]x[/code][/b] [Node] [int] [method Node.get_child] [member text] [param idx]` +
		"\n[codeblock]var a = [Node]\n<b>[/codeblock] [url=javascript:alert(1)]js[/url] [url=https://a.b/c?d=1&e=2]docs[/url] [unknown tag]"
	out := apiProseHTML(in)
	for _, bad := range []string{"<script", `href="javascript`, "<b>\n"} {
		if strings.Contains(out, bad) {
			t.Fatalf("%q leaked into %s", bad, out)
		}
	}
	for _, want := range []string{
		"&lt;script&gt;alert(1)&lt;/script&gt;",
		"&#34;q&#34;",
		"<b>bold <code>x</code></b>",
		`<a class="api-xref" data-class="Node">Node</a>`,
		`<a class="api-xref" data-class="int">int</a>`,
		`data-class="Node" data-member="get_child"`,
		`<a class="api-xref" data-member="text"><code>text</code></a>`,
		`<code class="api-param">idx</code>`,
		"<pre class=\"api-code\">var a = [Node]\n&lt;b&gt;</pre>",
		"js",
		`<a href="https://a.b/c?d=1&amp;e=2" target="_blank" rel="noopener noreferrer">docs</a>`,
		"[unknown tag]",
		"<br>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if apiProseHTML("  \n ") != "" {
		t.Error("blank prose should render empty")
	}
}
