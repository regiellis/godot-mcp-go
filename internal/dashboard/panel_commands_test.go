package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/bynine/godot-mcp-go/internal/protocol"
)

// commandsFakeCaller answers engine.commands from a canned result, or fails
// with err.
type commandsFakeCaller struct {
	result string
	err    error
	calls  []string
	params []map[string]any
}

func (f *commandsFakeCaller) Call(_ context.Context, method string, params map[string]any) (json.RawMessage, error) {
	f.calls = append(f.calls, method)
	f.params = append(f.params, params)
	if f.err != nil {
		return nil, f.err
	}
	return json.RawMessage(f.result), nil
}

const commandsTestPort = 8199

func commandsTestServer(t *testing.T, c Caller) *server {
	t.Helper()
	s, err := newServer(Options{HTTPPort: commandsTestPort}, c, nil, newHub())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func commandsDo(t *testing.T, s *server, method, path, body string, token bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = "127.0.0.1:8199"
	if token {
		req.Header.Set(tokenHeader, s.token)
	}
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	return rec
}

const commandsTestCatalog = `{
  "count": 5,
  "methods": ["node.get", "editor.run_script", "fs.delete", "scene.save", "test.run_scenario", "custom.ping"],
  "groups": {"node": ["get"], "editor": ["run_script"], "scene": ["save", "tree"]},
  "docs": {
    "node.get": {"description": "Read a node's properties.", "params": [
      {"name": "node_path", "type": "NodePath", "required": true, "desc": "Target node."},
      {"name": "properties", "type": "Array", "required": false, "desc": "Names."}
    ]},
    "editor.run_script": {"description": "Run ad-hoc @tool GDScript in the editor.", "params": [
      {"name": "code", "type": "String", "required": true, "desc": "Source."}
    ]},
    "fs.delete": {"description": "Delete a file under the project.", "params": []},
    "scene.save": {"description": "Save the edited scene.", "params": []},
    "test.run_scenario": {"description": "Run a scripted scenario.", "params": [
      {"name": "steps", "type": "Array", "required": true, "desc": "Steps.", "schema": {
        "type": "array", "minItems": 1, "items": {"oneOf": [
          {"type": "object", "required": ["type", "seconds"], "properties": {
            "type": {"type": "string", "enum": ["wait"]}, "seconds": {"type": "number", "minimum": 0}}},
          {"type": "object", "required": ["type", "text"], "properties": {
            "type": {"type": "string", "enum": ["assert"]}, "text": {"type": "string"}, "partial": {"type": "boolean"}}}
        ]}}}
    ]},
    "custom.ping": {"description": "Ping."}
  }
}`

func TestCommandsBuildCatalog(t *testing.T) {
	var raw commandsRawCatalog
	if err := json.Unmarshal([]byte(commandsTestCatalog), &raw); err != nil {
		t.Fatal(err)
	}
	cat := commandsBuildCatalog(raw)
	// The flat list is the authority; the group map (bare command names) adds
	// only what the list lacks, here scene.tree.
	if cat.Count != 7 {
		t.Fatalf("count = %d, want 7", cat.Count)
	}
	var names []string
	byMethod := map[string]commandsCommand{}
	for _, g := range cat.Groups {
		names = append(names, g.Name)
		for _, c := range g.Commands {
			byMethod[c.Method] = c
		}
	}
	if want := []string{"custom", "editor", "fs", "node", "scene", "test"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("groups = %v, want %v", names, want)
	}
	ng := byMethod["node.get"]
	if ng.Command != "get" || ng.Group != "node" || len(ng.Params) != 2 || ng.Params[0].Flag != "--node-path" || !ng.Params[0].Required {
		t.Fatalf("node.get entry = %+v", ng)
	}
	if ng.Write != "" || ng.Confirm {
		t.Fatalf("node.get flagged: write=%q confirm=%v", ng.Write, ng.Confirm)
	}
	if byMethod["custom.ping"].Params == nil {
		t.Fatal("a doc without a params key must still give an empty params list, not null")
	}
	if c := byMethod["editor.run_script"]; !strings.HasPrefix(c.Write, "runs code") || c.Confirm {
		t.Fatalf("editor.run_script: write=%q confirm=%v", c.Write, c.Confirm)
	}
	if c := byMethod["fs.delete"]; c.Write == "" || !c.Confirm {
		t.Fatalf("fs.delete: write=%q confirm=%v", c.Write, c.Confirm)
	}
	steps := byMethod["test.run_scenario"].Params[0]
	if steps.Schema == nil || steps.SchemaSummary == "" {
		t.Fatalf("steps lost its schema: %+v", steps)
	}
	wantSum := "array (min 1) of\n  one of:\n    · {seconds*: number >=0, type*: \"wait\"}\n    · {text*: string, type*: \"assert\", partial: boolean}"
	if steps.SchemaSummary != wantSum {
		t.Fatalf("schema summary =\n%s\nwant\n%s", steps.SchemaSummary, wantSum)
	}
	if steps.SchemaExample != `[{"seconds":0,"type":"wait"}]` {
		t.Fatalf("schema example = %s", steps.SchemaExample)
	}
}

func TestCommandsWriteReason(t *testing.T) {
	cases := []struct {
		method, desc string
		write        bool
	}{
		{"editor.run_script", "Run ad-hoc @tool GDScript in the editor.", true},
		{"runtime.eval", "Execute ad-hoc GDScript inside the running game.", true},
		{"node.call", "Call a method on a node in the edited scene and return its result.", true},
		{"csharp.build", "Run `dotnet build` without blocking the editor main thread.", true},
		{"fs.mkdir", "Create a folder under the project.", true},
		{"cleanup.fix_imports", "Fix broken imports.", true},
		{"scene.save", "Save the edited scene.", true},
		{"android.deploy", "Install the APK.", true},
		{"scene.create", "Create a new scene file with a root node.", true},
		{"project.set_setting", "Set a project setting and save project.godot.", true},
		{"batch.cross_scene_set_property", "Set a property in every scene on disk.", true},
		{"script.create", "Create a new script at --path (.gd or .cs).", true},
		{"script.edit", "Edit an existing script via one of four modes.", true},
		{"theme.create", "Create and save an empty Theme .tres resource.", true},
		{"resource.create", "Create and save a new Resource of --type.", true},
		{"project.add_autoload", "Register an autoload singleton (--name pointing at --path) and save.", true},
		{"input_map.set_action", "Create or overwrite an input action's events, persisted to project.godot.", true},
		{"import.set", "Set import options in an asset's .import [params], then reimport.", true},
		// Reads and in-scene edits are not WRITE.
		{"node.get", "Read a node's properties.", false},
		{"node.delete", "Delete a node from the edited scene (undoable).", false},
		{"export.project", "Return a ready-to-run headless CLI command line that exports the chosen preset.", false},
		{"export.info", "Report the export templates and the editor executable.", false},
		{"debug.set_breakpoint", "Arm a breakpoint; it hits the next time that line executes.", false},
		{"script.read", "Read a script file.", false},
		{"animation.create", "Create a new empty Animation in the AnimationPlayer. Undoable.", false},
		{"cleanup_like.unreal_env", "Fix an Environment. Run scene.save to persist. Undoable.", false},
		{"node.connect", "Connect a signal with CONNECT_PERSIST, so scene.save writes it into the .tscn.", false},
		{"node.set_editable_instance", "Without it the write paths refuse rather than report a success the .tscn will not hold.", false},
	}
	for _, c := range cases {
		got := commandsWriteReason(c.method, c.desc)
		if (got != "") != c.write {
			t.Errorf("commandsWriteReason(%s) = %q, want write=%v", c.method, got, c.write)
		}
	}
}

func TestCommandsNeedsConfirm(t *testing.T) {
	for m, want := range map[string]bool{
		"fs.delete": true, "node.delete": true, "scene.delete": true, "cleanup.strip_junk": true,
		"cleanup.fix_imports": true, "node.get": false, "fs.copy": false, "editor.run_script": false,
	} {
		if got := commandsNeedsConfirm(m); got != want {
			t.Errorf("commandsNeedsConfirm(%s) = %v, want %v", m, got, want)
		}
	}
}

func TestCommandsCLILine(t *testing.T) {
	cases := []struct {
		name   string
		method string
		params map[string]any
		order  []string
		want   string
		notes  int
	}{
		{"no params", "project.info", nil, nil, "swallowtail project info", 0},
		{"kebab flag", "node.get", map[string]any{"node_path": "Player/Sprite"}, nil, "swallowtail node get --node-path Player/Sprite", 0},
		{"kebab group and command", "input_map.set_action", map[string]any{"action": "jump"}, nil, "swallowtail input-map set-action --action jump", 0},
		{"bools", "scene.play", map[string]any{"wait": true, "debug": false}, []string{"wait", "debug"}, "swallowtail scene play --wait --debug=false", 0},
		{"numbers stay their text", "scene.tree", map[string]any{"max_depth": float64(-1), "scale": 2.5}, []string{"max_depth", "scale"}, "swallowtail scene tree --max-depth -1 --scale 2.5", 0},
		{"array is single-quoted JSON", "node.get", map[string]any{"node_path": ".", "properties": []any{"text", "it's"}}, []string{"node_path", "properties"},
			`swallowtail node get --node-path . --properties '["text","it'\''s"]'`, 0},
		{"object keeps < unescaped", "node.add", map[string]any{"properties": map[string]any{"text": "a<b"}}, nil,
			`swallowtail node add --properties '{"text":"a<b"}'`, 0},
		{"godot literal string", "scene2d.add_sprite", map[string]any{"position": "Vector2(1, 2)"}, nil, `swallowtail scene2d add-sprite --position 'Vector2(1, 2)'`, 0},
		{"color hex", "lighting.add_2d", map[string]any{"color": "#ff800040"}, nil, `swallowtail lighting add-2d --color '#ff800040'`, 0},
		{"string opening with a bracket gets the backslash", "node.set", map[string]any{"value": "[literal]"}, nil, `swallowtail node set --value '\[literal]'`, 0},
		{"string opening with -- uses =", "editor.log", map[string]any{"filter": "--x"}, nil, `swallowtail editor log --filter=--x`, 0},
		{"empty string", "node.rename", map[string]any{"name": ""}, nil, `swallowtail node rename --name ''`, 0},
		{"string true is noted", "node.set", map[string]any{"value": "true"}, nil, `swallowtail node set --value true`, 1},
		{"null is noted and dropped", "node.set", map[string]any{"value": nil}, nil, `swallowtail node set`, 1},
		{"declared order first, the rest sorted", "node.set", map[string]any{"z": "1", "a": "2", "node_path": "."}, []string{"node_path"},
			`swallowtail node set --node-path . --a 2 --z 1`, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, notes := commandsCLILine(c.method, c.params, c.order)
			if got != c.want {
				t.Errorf("line =\n  %s\nwant\n  %s", got, c.want)
			}
			if len(notes) != c.notes {
				t.Errorf("notes = %q, want %d", notes, c.notes)
			}
		})
	}
}

// commandsShellSplit splits a POSIX command line built by commandsShellQuote
// (bare words and single-quoted words only).
func commandsShellSplit(t *testing.T, line string) []string {
	t.Helper()
	var out []string
	var cur strings.Builder
	in, have := false, false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		switch {
		case in && ch == '\'':
			in = false
		case in:
			cur.WriteByte(ch)
		case ch == '\'':
			in, have = true, true
		case ch == '\\' && i+1 < len(line):
			i++
			cur.WriteByte(line[i])
			have = true
		case ch == ' ':
			if have || cur.Len() > 0 {
				out = append(out, cur.String())
			}
			cur.Reset()
			have = false
		default:
			cur.WriteByte(ch)
		}
	}
	if in {
		t.Fatalf("unterminated quote in %s", line)
	}
	if have || cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// TestCommandsCLILineRoundTrip splits each built line the way a shell does and
// reads the flags back with the CLI's own rules (cmd/swallowtail/params.go:
// '-' to '_', true/false and a bare flag are bools, a value opening with [ or
// { is JSON, a leading backslash before one is stripped), checking the CLI
// would send what the form sends (numbers arrive as their text, by design).
func TestCommandsCLILineRoundTrip(t *testing.T) {
	params := map[string]any{
		"node_path":  "UI/Score Label",
		"text":       "it's a \"quote\" $HOME `x`",
		"bracketed":  "{not json",
		"dashes":     "--looks-like-a-flag",
		"properties": []any{"a", "b'c"},
		"dict":       map[string]any{"k": []any{1.0, "two"}},
		"on":         true,
		"off":        false,
	}
	line, _ := commandsCLILine("node.set", params, nil)
	words := commandsShellSplit(t, line)
	if words[0] != "swallowtail" || words[1] != "node" || words[2] != "set" {
		t.Fatalf("head = %v", words[:3])
	}
	got := map[string]any{}
	args := words[3:]
	for i := 0; i < len(args); {
		body := strings.TrimPrefix(args[i], "--")
		var key, val string
		has := false
		if k, v, ok := strings.Cut(body, "="); ok {
			key, val, has = k, v, true
			i++
		} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
			key, val, has = body, args[i+1], true
			i += 2
		} else {
			key = body
			i++
		}
		key = strings.ReplaceAll(key, "-", "_")
		tv := strings.TrimSpace(val)
		switch {
		case !has || val == "true":
			got[key] = true
		case val == "false":
			got[key] = false
		case strings.HasPrefix(tv, `\[`) || strings.HasPrefix(tv, `\{`):
			got[key] = tv[1:]
		case strings.HasPrefix(tv, "[") || strings.HasPrefix(tv, "{"):
			var v any
			if err := json.Unmarshal([]byte(tv), &v); err != nil {
				t.Fatalf("%s: %v", key, err)
			}
			got[key] = v
		default:
			got[key] = val
		}
	}
	if !reflect.DeepEqual(got, params) {
		t.Fatalf("round trip:\n got  %#v\n want %#v\n line %s", got, params, line)
	}
}

func TestCommandsJSONRPC(t *testing.T) {
	got, err := commandsJSONRPC("node.get", map[string]any{"node_path": "a<b"})
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"id\": 1,\n  \"jsonrpc\": \"2.0\",\n  \"method\": \"node.get\",\n  \"params\": {\n    \"node_path\": \"a<b\"\n  }\n}"
	if got != want {
		t.Fatalf("envelope =\n%s\nwant\n%s", got, want)
	}
	empty, _ := commandsJSONRPC("project.info", nil)
	if !strings.Contains(empty, `"params": {}`) {
		t.Fatalf("nil params must send {}: %s", empty)
	}
}

func TestCommandsCatalogEndpoint(t *testing.T) {
	fake := &commandsFakeCaller{result: commandsTestCatalog}
	s := commandsTestServer(t, fake)
	rec := commandsDo(t, s, http.MethodGet, "/panel/commands/catalog", "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if len(fake.calls) != 1 || fake.calls[0] != "engine.commands" || fake.params[0]["docs"] != true {
		t.Fatalf("calls = %v %v", fake.calls, fake.params)
	}
	var cat commandsCatalog
	if err := json.Unmarshal(rec.Body.Bytes(), &cat); err != nil {
		t.Fatal(err)
	}
	if cat.Count != 7 || len(cat.Groups) != 6 {
		t.Fatalf("catalog = %+v", cat)
	}

	// Editor down: a 502 carrying code -1, so the panel shows the offline state.
	down := commandsTestServer(t, &commandsFakeCaller{err: ErrNotConnected})
	rec = commandsDo(t, down, http.MethodGet, "/panel/commands/catalog", "", false)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"code":-1`) {
		t.Fatalf("offline: %d %s", rec.Code, rec.Body)
	}

	// An addon refusal reached the editor: 200 with the addon's own error.
	refused := commandsTestServer(t, &commandsFakeCaller{err: &protocol.Error{Code: -32601, Message: "Method not found: engine.commands"}})
	rec = commandsDo(t, refused, http.MethodGet, "/panel/commands/catalog", "", false)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "-32601") {
		t.Fatalf("refused: %d %s", rec.Code, rec.Body)
	}

	// Any other transport failure is also -1.
	broken := commandsTestServer(t, &commandsFakeCaller{err: errors.New("boom")})
	if rec = commandsDo(t, broken, http.MethodGet, "/panel/commands/catalog", "", false); rec.Code != http.StatusBadGateway {
		t.Fatalf("broken: %d", rec.Code)
	}
}

func TestCommandsCLIEndpoint(t *testing.T) {
	s := commandsTestServer(t, &commandsFakeCaller{})
	body := `{"method":"node.get","params":{"properties":["text"],"node_path":"Label"},"order":["node_path","properties"]}`

	if rec := commandsDo(t, s, http.MethodPost, "/panel/commands/cli", body, false); rec.Code != http.StatusForbidden {
		t.Fatalf("no token: status %d, want 403", rec.Code)
	}
	rec := commandsDo(t, s, http.MethodPost, "/panel/commands/cli", body, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		CLI     string   `json:"cli"`
		JSONRPC string   `json:"jsonrpc"`
		Notes   []string `json:"notes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.CLI != `swallowtail node get --node-path Label --properties '["text"]'` {
		t.Fatalf("cli = %s", out.CLI)
	}
	if !strings.Contains(out.JSONRPC, `"method": "node.get"`) || out.Notes == nil {
		t.Fatalf("jsonrpc = %s notes = %v", out.JSONRPC, out.Notes)
	}
	if rec := commandsDo(t, s, http.MethodPost, "/panel/commands/cli", `{"params":{}}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("no method: status %d, want 400", rec.Code)
	}
}

func TestCommandsPanelRenders(t *testing.T) {
	s := commandsTestServer(t, &commandsFakeCaller{})
	rec := commandsDo(t, s, http.MethodGet, "/panel/commands", "", false)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `id="cmd-search"`) {
		t.Fatalf("panel: %d %s", rec.Code, rec.Body)
	}
}
