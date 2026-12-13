package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"sync"
)

// The SCENE panel: the edited scene's tree and an inspector for one node,
// synced with the editor through activity events (assets/panels/scene.js).
//
// The browser reads and writes through Studio.call (scene.tree, node.set,
// scene.save, scene.open, editor.select); this file adds the two reads that
// need shaping on the server:
//
//	GET /panel/scene/scenes   every *.tscn in the project, flattened from project.tree
//	GET /panel/scene/inspect  node.get, grouped by owning class and typed for an editor
//
// node.get reports values only, and JSON cannot tell 1.0 from 1, so inspect
// joins it with engine.class_info's declared types along the class chain
// (Label, Control, CanvasItem, Node) and keeps every number's literal text.

// sceneProp is one inspector row. Kind picks the browser's editor: bool, int,
// float, string, vector2, vector2i, vector3, vector3i, color, or json for
// anything else (resources, arrays, rects, ...).
type sceneProp struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Kind  string `json:"kind"`
	Value any    `json:"value"`
}

// sceneSection groups the rows a class declares, own class first. Properties no
// class in the chain declares (script variables, theme overrides, metadata)
// land in a last section named "other".
type sceneSection struct {
	Class string      `json:"class"`
	Props []sceneProp `json:"props"`
}

type sceneInspect struct {
	NodePath string         `json:"node_path"`
	Type     string         `json:"type"`
	Chain    []string       `json:"chain"`
	Sections []sceneSection `json:"sections"`
	Count    int            `json:"count"`
	Missing  []string       `json:"missing,omitempty"`
}

// sceneClass is one class's own properties, as engine.class_info reports them.
type sceneClass struct {
	Inherits string
	Props    []struct{ Name, Type string }
}

// sceneClasses caches engine.class_info per class for one server. The engine's
// classes do not change while an editor runs; a different editor may be another
// build, so the cache is keyed by the editor's port and dropped when it changes.
type sceneClasses struct {
	mu   sync.Mutex
	key  int
	byID map[string]sceneClass
}

// sceneClassCaches holds each server's cache (the server struct is core's), so
// two servers in one process, as in tests, never share class data.
var sceneClassCaches sync.Map // *server -> *sceneClasses

func (s *server) sceneClassCache() *sceneClasses {
	c, _ := sceneClassCaches.LoadOrStore(s, &sceneClasses{byID: map[string]sceneClass{}})
	return c.(*sceneClasses)
}

func (s *server) sceneRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /panel/scene", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, "panel-scene", nil)
	})
	mux.HandleFunc("GET /panel/scene/scenes", s.handleSceneScenes)
	mux.HandleFunc("GET /panel/scene/inspect", s.handleSceneInspect)
}

// sceneFail answers a failed editor call the way /api/call does: an addon
// refusal is a 200 carrying the error, an unreachable editor a 502.
func sceneFail(w http.ResponseWriter, err error) {
	ce := asCallError(err)
	status := http.StatusOK
	if ce.Code == -1 {
		status = http.StatusBadGateway
	}
	writeJSON(w, status, map[string]any{"error": ce})
}

// handleSceneScenes lists the project's scenes for the open-scene picker:
// {"scenes": ["res://main.tscn", ...]}, sorted.
func (s *server) handleSceneScenes(w http.ResponseWriter, r *http.Request) {
	var res struct {
		Tree sceneFileNode `json:"tree"`
	}
	if err := s.callInto(r.Context(), "project.tree", map[string]any{"filter": "*.tscn", "max_depth": 64}, &res); err != nil {
		sceneFail(w, err)
		return
	}
	scenes := []string{}
	res.Tree.walk(func(n sceneFileNode) {
		if n.Type != "directory" && strings.HasSuffix(n.Path, ".tscn") {
			scenes = append(scenes, n.Path)
		}
	})
	sort.Strings(scenes)
	writeJSON(w, http.StatusOK, map[string]any{"scenes": scenes})
}

type sceneFileNode struct {
	Path     string          `json:"path"`
	Type     string          `json:"type"`
	Children []sceneFileNode `json:"children"`
}

func (n sceneFileNode) walk(fn func(sceneFileNode)) {
	fn(n)
	for _, c := range n.Children {
		c.walk(fn)
	}
}

// handleSceneInspect reads one node for the inspector.
//
//	?node=<path relative to the scene root>   required
//	&category=<prefix>                        node.get's name-prefix filter
//	&props=a,shape:size                       read exactly these (sub-property paths too)
func (s *server) handleSceneInspect(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	node := q.Get("node")
	if node == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": callError{Code: -32602, Message: "missing ?node= (a path relative to the scene root, '.' for the root)"}})
		return
	}
	params := map[string]any{"node_path": node}
	if props := sceneSplitList(q.Get("props")); len(props) > 0 {
		params["properties"] = props
	} else if c := q.Get("category"); c != "" {
		params["category"] = c
	}
	raw, err := s.call(r.Context(), "node.get", params)
	if err != nil {
		sceneFail(w, err)
		return
	}
	var got struct {
		NodePath string   `json:"node_path"`
		Type     string   `json:"type"`
		Missing  []string `json:"missing"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		sceneFail(w, err)
		return
	}
	names, values, err := sceneProperties(raw)
	if err != nil {
		sceneFail(w, err)
		return
	}
	chain := s.sceneClassChain(r.Context(), got.Type)
	out := sceneInspect{NodePath: got.NodePath, Type: got.Type, Missing: got.Missing, Count: len(names)}
	out.Chain, out.Sections = sceneGroup(chain, names, values)
	writeJSON(w, http.StatusOK, out)
}

func sceneSplitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// sceneProperties pulls node.get's "properties" object apart with every number
// kept as its literal text (json.Number), so a float reads 1.0, not 1.
func sceneProperties(raw json.RawMessage) ([]string, map[string]any, error) {
	var env struct {
		Properties json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, nil, err
	}
	values := map[string]any{}
	if len(env.Properties) == 0 || string(env.Properties) == "null" {
		return nil, values, nil
	}
	dec := json.NewDecoder(bytes.NewReader(env.Properties))
	dec.UseNumber()
	if err := dec.Decode(&values); err != nil {
		return nil, nil, err
	}
	names := make([]string, 0, len(values))
	for k := range values {
		names = append(names, k)
	}
	sort.Strings(names)
	return names, values, nil
}

// sceneNamedClass is one link of the class chain, own class first.
type sceneNamedClass struct {
	Name string
	sceneClass
}

// sceneClassChain walks engine.class_info from class up to Object. A class the
// editor cannot describe ends the walk: its properties fall to "other" and are
// typed from their values, which is still a working inspector.
func (s *server) sceneClassChain(ctx context.Context, class string) []sceneNamedClass {
	key := 0
	if s.opts.Resolve != nil {
		key, _ = s.opts.Resolve()
	}
	c := s.sceneClassCache()
	c.mu.Lock()
	if c.key != key {
		c.key, c.byID = key, map[string]sceneClass{}
	}
	c.mu.Unlock()

	var chain []sceneNamedClass
	for name := class; name != "" && name != "Object" && len(chain) < 32; {
		c.mu.Lock()
		info, ok := c.byID[name]
		c.mu.Unlock()
		if !ok {
			var res struct {
				Inherits   string                        `json:"inherits"`
				Properties []struct{ Name, Type string } `json:"properties"`
			}
			if err := s.callInto(ctx, "engine.class_info", map[string]any{"class": name}, &res); err != nil {
				break
			}
			info = sceneClass{Inherits: res.Inherits, Props: res.Properties}
			c.mu.Lock()
			c.byID[name] = info
			c.mu.Unlock()
		}
		chain = append(chain, sceneNamedClass{Name: name, sceneClass: info})
		name = info.Inherits
	}
	return chain
}

// sceneGroup sorts node.get's properties into the class sections that declare
// them, in the class's own declaration order, typed from the declaration.
func sceneGroup(chain []sceneNamedClass, names []string, values map[string]any) ([]string, []sceneSection) {
	placed := map[string]bool{}
	classes := make([]string, 0, len(chain))
	sections := []sceneSection{}
	for _, cl := range chain {
		classes = append(classes, cl.Name)
		sec := sceneSection{Class: cl.Name}
		for _, p := range cl.Props {
			v, ok := values[p.Name]
			if !ok || placed[p.Name] {
				continue
			}
			placed[p.Name] = true
			sec.Props = append(sec.Props, sceneProp{Name: p.Name, Type: p.Type, Kind: sceneKind(p.Type, v), Value: v})
		}
		if len(sec.Props) > 0 {
			sections = append(sections, sec)
		}
	}
	other := sceneSection{Class: "other"}
	for _, n := range names {
		if placed[n] {
			continue
		}
		v := values[n]
		t := sceneInferType(v)
		other.Props = append(other.Props, sceneProp{Name: n, Type: t, Kind: sceneKind(t, v), Value: v})
	}
	if len(other.Props) > 0 {
		sections = append(sections, other)
	}
	return classes, sections
}

// sceneKind maps a declared (or inferred) type to the inspector's editor kind.
func sceneKind(typ string, v any) string {
	switch typ {
	case "bool":
		return "bool"
	case "int":
		return "int"
	case "float":
		return "float"
	case "String", "StringName", "NodePath":
		if _, ok := v.(string); ok {
			return "string"
		}
	case "Vector2", "Vector2i", "Vector3", "Vector3i", "Color":
		if _, ok := v.(map[string]any); ok {
			return strings.ToLower(typ)
		}
	}
	return "json"
}

// sceneInferType names a value's type from its JSON shape, for a property no
// class declares. node.get serializes Vector2 as {x, y}, Vector3 as {x, y, z},
// Color as {r, g, b, a, html} and a Resource as {type, path}.
func sceneInferType(v any) string {
	switch t := v.(type) {
	case nil:
		return "Nil"
	case bool:
		return "bool"
	case json.Number:
		if strings.ContainsAny(string(t), ".eE") {
			return "float"
		}
		return "int"
	case string:
		return "String"
	case []any:
		return "Array"
	case map[string]any:
		has := func(keys ...string) bool {
			for _, k := range keys {
				if _, ok := t[k]; !ok {
					return false
				}
			}
			return len(t) == len(keys)
		}
		switch {
		case has("x", "y"):
			return "Vector2"
		case has("x", "y", "z"):
			return "Vector3"
		case has("r", "g", "b", "a", "html"):
			return "Color"
		case has("type", "path"):
			return "Resource"
		}
		return "Dictionary"
	}
	return "Variant"
}
