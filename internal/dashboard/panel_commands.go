package dashboard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// The COMMANDS panel is the command palette: every addon command, browsable
// from the live catalog (engine.commands {docs: true}) and runnable from a form
// generated from its own param docs. The browser runs commands through the
// generic POST /api/call; this file serves the catalog in the shape the form
// needs (flags derived, schemas summarized) and builds the exact CLI line and
// JSON-RPC envelope for the copy helpers, so that logic is Go and unit-tested.
//
// Endpoints:
//
//	GET  /panel/commands          the panel skeleton (template "panel-commands")
//	GET  /panel/commands/catalog  the catalog, fetched live from the editor
//	POST /panel/commands/cli      {method, params, order} -> {cli, jsonrpc, notes}
func (s *server) commandsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /panel/commands", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, "panel-commands", nil)
	})
	mux.HandleFunc("GET /panel/commands/catalog", s.handleCommandsCatalog)
	mux.HandleFunc("POST /panel/commands/cli", s.handleCommandsCLI)
}

// --- Catalog -------------------------------------------------------------------

// commandsRawCatalog is engine.commands' result with docs.
type commandsRawCatalog struct {
	Methods []string                  `json:"methods"`
	Groups  map[string][]string       `json:"groups"`
	Docs    map[string]commandsRawDoc `json:"docs"`
	Unavail []map[string]any          `json:"unavailable_groups"`
}

type commandsRawDoc struct {
	Description string             `json:"description"`
	Params      []commandsRawParam `json:"params"`
}

type commandsRawParam struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
	Desc     string `json:"desc"`
	Schema   any    `json:"schema"`
}

// commandsParam is one form field.
type commandsParam struct {
	Name     string `json:"name"`
	Flag     string `json:"flag"` // the CLI spelling, --node-path
	Type     string `json:"type"`
	Required bool   `json:"required"`
	Desc     string `json:"desc,omitempty"`
	// Schema, when the param carries a nested JSON-schema override (the steps of
	// test.run_scenario), plus a readable summary and a minimal valid example.
	Schema        any    `json:"schema,omitempty"`
	SchemaSummary string `json:"schema_summary,omitempty"`
	SchemaExample string `json:"schema_example,omitempty"`
}

// commandsCommand is one palette entry.
type commandsCommand struct {
	Method      string          `json:"method"`
	Group       string          `json:"group"`
	Command     string          `json:"command"`
	Description string          `json:"description"`
	Params      []commandsParam `json:"params"`
	// Write names why the command is marked WRITE (it writes files or runs
	// code), or is empty. Confirm asks before running (deletes, cleanup).
	Write   string `json:"write,omitempty"`
	Confirm bool   `json:"confirm,omitempty"`
}

type commandsGroup struct {
	Name     string            `json:"name"`
	Commands []commandsCommand `json:"commands"`
}

type commandsCatalog struct {
	Count       int              `json:"count"`
	Groups      []commandsGroup  `json:"groups"`
	Unavailable []map[string]any `json:"unavailable_groups,omitempty"`
}

func (s *server) handleCommandsCatalog(w http.ResponseWriter, r *http.Request) {
	var raw commandsRawCatalog
	if err := s.callInto(r.Context(), "engine.commands", map[string]any{"docs": true}, &raw); err != nil {
		ce := asCallError(err)
		status := http.StatusOK
		if ce.Code == -1 {
			status = http.StatusBadGateway
		}
		writeJSON(w, status, map[string]any{"error": ce})
		return
	}
	writeJSON(w, http.StatusOK, commandsBuildCatalog(raw))
}

// commandsBuildCatalog turns engine.commands' result into groups of palette
// entries, sorted by group then command. The method list is the authority; a
// method without docs still appears, with no description and no params.
func commandsBuildCatalog(raw commandsRawCatalog) commandsCatalog {
	methods := append([]string(nil), raw.Methods...)
	seen := map[string]bool{}
	for _, m := range methods {
		seen[m] = true
	}
	for g, cmds := range raw.Groups { // an addon that sent groups but no flat list
		for _, m := range cmds {
			if !strings.Contains(m, ".") { // the group map lists bare command names
				m = g + "." + m
			}
			if !seen[m] {
				seen[m] = true
				methods = append(methods, m)
			}
		}
	}
	byGroup := map[string][]commandsCommand{}
	for _, m := range methods {
		doc := raw.Docs[m]
		g := groupOf(m)
		c := commandsCommand{
			Method:      m,
			Group:       g,
			Command:     strings.TrimPrefix(m, g+"."),
			Description: doc.Description,
			Params:      make([]commandsParam, 0, len(doc.Params)),
			Write:       commandsWriteReason(m, doc.Description),
			Confirm:     commandsNeedsConfirm(m),
		}
		for _, p := range doc.Params {
			cp := commandsParam{Name: p.Name, Flag: commandsFlag(p.Name), Type: p.Type, Required: p.Required, Desc: p.Desc}
			if p.Schema != nil {
				cp.Schema = p.Schema
				cp.SchemaSummary = commandsSchemaSummary(p.Schema)
				if ex, err := commandsMarshal(commandsSchemaExample(p.Schema)); err == nil {
					cp.SchemaExample = ex
				}
			}
			c.Params = append(c.Params, cp)
		}
		byGroup[g] = append(byGroup[g], c)
	}
	out := commandsCatalog{Count: len(methods), Unavailable: raw.Unavail}
	names := make([]string, 0, len(byGroup))
	for g := range byGroup {
		names = append(names, g)
	}
	sort.Strings(names)
	for _, g := range names {
		cmds := byGroup[g]
		sort.Slice(cmds, func(i, j int) bool { return cmds[i].Method < cmds[j].Method })
		out.Groups = append(out.Groups, commandsGroup{Name: g, Commands: cmds})
	}
	return out
}

// --- Safety flags ----------------------------------------------------------------

// commandsWriteGroups are groups whose every command changes files on disk.
// (export is not one: export.project returns a command line and exports
// nothing itself, and export.info / list_presets only read.)
var commandsWriteGroups = map[string]string{
	"fs":      "the fs group changes project files",
	"cleanup": "the cleanup group rewrites or deletes project files",
}

// commandsWriteVerbs are command-name words that mean a write to disk or a
// build: scene.save, script.edit (scripts, shaders and resources are files),
// csharp.build, android.deploy, import.reimport.
var commandsWriteVerbs = map[string]string{
	"save":     "saves to disk",
	"edit":     "edits a file",
	"write":    "writes files",
	"build":    "runs a build",
	"deploy":   "deploys a build",
	"reimport": "rewrites import files",
}

var (
	// A description that says it writes, saves, creates or deletes a file
	// (named, by extension, or as project.godot), works on disk, saves what
	// it changed, persists to a file, or reimports.
	commandsWriteDescRe = regexp.MustCompile(`(?i)\b(?:writes?|written|writing|rewrites?|saves?|saving|overwrites?|deletes?|deleting|creates?)\b[^.;]{0,60}?(?:\bfiles?\b|\bdisk\b|res://|\.(?:tres|res|tscn|gd|gdshader|cs|csv|import)\b|project\.godot)|\b(?:on|to) disk\b|\b(?:and|then) saves?\b|\bsave it back\b|\bpersist(?:s|ed)?\b[^.;]{0,30}?(?:project\.godot|\.tres)|\breimports?\b`)
	// Phrases that name a write without this command doing one: "scene.save
	// writes it" (another command is the subject) and "the write paths" (a noun).
	commandsOtherVerbRe = regexp.MustCompile(`(?i)\b[a-z0-9_]+\.[a-z0-9_]+\s+(?:writes?|saves?|deletes?|creates?|overwrites?)\b|\bwrite paths?\b`)
	// A description that says it runs code: ad-hoc GDScript, or a method call
	// on a live object. (A build is the "build" verb.)
	commandsRunDescRe = regexp.MustCompile(`(?i)\b(?:execute|run)s?\s+(?:ad-hoc|arbitrary)\b|\bcall a method\b`)
)

// commandsWriteReason reports why a command is marked WRITE (it writes files
// or runs code), derived from its group, the verbs in its name and what its
// own description says, or "" when nothing says so. The reason is shown on
// the chip, so the mark is never unexplained.
func commandsWriteReason(method, desc string) string {
	g := groupOf(method)
	if why, ok := commandsWriteGroups[g]; ok {
		return why
	}
	if m := commandsRunDescRe.FindString(desc); m != "" {
		return "runs code: \"" + strings.TrimSpace(m) + "\""
	}
	for _, word := range strings.Split(strings.TrimPrefix(method, g+"."), "_") {
		if why, ok := commandsWriteVerbs[word]; ok {
			return why
		}
	}
	if m := commandsWriteDescRe.FindString(commandsOtherVerbRe.ReplaceAllString(desc, "")); m != "" {
		return "writes files: \"" + strings.TrimSpace(m) + "\""
	}
	return ""
}

// commandsNeedsConfirm reports whether the palette asks before running: any
// delete, and the cleanup group, which deletes and rewrites in bulk.
func commandsNeedsConfirm(method string) bool {
	return groupOf(method) == "cleanup" || strings.Contains(method, "delete")
}

// --- Schema summary ----------------------------------------------------------------

// commandsSchemaSummary renders a JSON-schema override as a few readable
// lines: "array (min 1) of one of:" then one line per variant, required keys
// first and starred, enums inline.
func commandsSchemaSummary(schema any) string {
	var b strings.Builder
	commandsSchemaWrite(&b, schema, "")
	return strings.TrimRight(b.String(), "\n")
}

func commandsSchemaWrite(b *strings.Builder, schema any, indent string) {
	m, ok := schema.(map[string]any)
	if !ok {
		b.WriteString(indent + "any\n")
		return
	}
	if alts, ok := m["oneOf"].([]any); ok {
		b.WriteString(indent + "one of:\n")
		for _, a := range alts {
			b.WriteString(indent + "  · " + commandsSchemaInline(a) + "\n")
		}
		return
	}
	if m["type"] == "array" {
		head := "array"
		if n, ok := m["minItems"].(float64); ok {
			head += fmt.Sprintf(" (min %d)", int(n))
		}
		if items, ok := m["items"]; ok {
			if im, ok := items.(map[string]any); ok && (im["oneOf"] != nil || im["type"] == "array") {
				b.WriteString(indent + head + " of\n")
				commandsSchemaWrite(b, items, indent+"  ")
				return
			}
			b.WriteString(indent + head + " of " + commandsSchemaInline(items) + "\n")
			return
		}
		b.WriteString(indent + head + "\n")
		return
	}
	b.WriteString(indent + commandsSchemaInline(schema) + "\n")
}

// commandsSchemaInline is one schema on one line.
func commandsSchemaInline(schema any) string {
	m, ok := schema.(map[string]any)
	if !ok || len(m) == 0 {
		return "any"
	}
	if enum, ok := m["enum"].([]any); ok {
		parts := make([]string, len(enum))
		for i, e := range enum {
			parts[i] = commandsJSONInline(e)
		}
		return strings.Join(parts, "|")
	}
	if alts, ok := m["oneOf"].([]any); ok {
		parts := make([]string, len(alts))
		for i, a := range alts {
			parts[i] = commandsSchemaInline(a)
		}
		return strings.Join(parts, " | ")
	}
	t, _ := m["type"].(string)
	switch t {
	case "object":
		props, _ := m["properties"].(map[string]any)
		req := map[string]bool{}
		if rl, ok := m["required"].([]any); ok {
			for _, r := range rl {
				if s, ok := r.(string); ok {
					req[s] = true
				}
			}
		}
		keys := make([]string, 0, len(props))
		for k := range props {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if req[keys[i]] != req[keys[j]] {
				return req[keys[i]] // required keys lead
			}
			return keys[i] < keys[j]
		})
		parts := make([]string, len(keys))
		for i, k := range keys {
			star := ""
			if req[k] {
				star = "*"
			}
			parts[i] = k + star + ": " + commandsSchemaInline(props[k])
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case "array":
		if items, ok := m["items"]; ok {
			return "[" + commandsSchemaInline(items) + "]"
		}
		return "array"
	case "":
		return "any"
	}
	lo, hasLo := m["minimum"].(float64)
	hi, hasHi := m["maximum"].(float64)
	switch {
	case hasLo && hasHi:
		return fmt.Sprintf("%s %s..%s", t, commandsNum(lo), commandsNum(hi))
	case hasLo:
		return fmt.Sprintf("%s >=%s", t, commandsNum(lo))
	case hasHi:
		return fmt.Sprintf("%s <=%s", t, commandsNum(hi))
	}
	return t
}

// commandsSchemaExample builds a minimal value that satisfies schema: the
// first variant of a oneOf, required keys only, enums at their first value.
func commandsSchemaExample(schema any) any {
	m, ok := schema.(map[string]any)
	if !ok {
		return nil
	}
	if enum, ok := m["enum"].([]any); ok && len(enum) > 0 {
		return enum[0]
	}
	if alts, ok := m["oneOf"].([]any); ok && len(alts) > 0 {
		return commandsSchemaExample(alts[0])
	}
	switch m["type"] {
	case "array":
		n := 1
		if mi, ok := m["minItems"].(float64); ok && int(mi) > n {
			n = int(mi)
		}
		out := make([]any, n)
		for i := range out {
			out[i] = commandsSchemaExample(m["items"])
		}
		return out
	case "object":
		out := map[string]any{}
		props, _ := m["properties"].(map[string]any)
		if rl, ok := m["required"].([]any); ok {
			for _, r := range rl {
				if k, ok := r.(string); ok {
					out[k] = commandsSchemaExample(props[k])
				}
			}
		}
		return out
	case "string":
		return ""
	case "integer", "number":
		if lo, ok := m["minimum"].(float64); ok {
			return lo
		}
		return 0
	case "boolean":
		return false
	}
	return nil
}

// --- CLI line and JSON-RPC envelope ---------------------------------------------------

func (s *server) handleCommandsCLI(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
		Order  []string       `json:"order"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Method == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": callError{Code: -32700, Message: "body must be {\"method\": \"group.command\", \"params\": {...}, \"order\": [...]}"}})
		return
	}
	cli, notes := commandsCLILine(req.Method, req.Params, req.Order)
	rpc, err := commandsJSONRPC(req.Method, req.Params)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": callError{Code: -32700, Message: err.Error()}})
		return
	}
	if notes == nil {
		notes = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"cli": cli, "jsonrpc": rpc, "notes": notes})
}

// commandsFlag is a param's CLI spelling. The CLI maps '-' back to '_'
// (params.go), so --node-path reaches the addon as node_path.
func commandsFlag(name string) string {
	return "--" + strings.ReplaceAll(name, "_", "-")
}

// commandsCLILine builds the `swallowtail <group> <command> --flag value` line
// that sends exactly params, quoted for a POSIX shell, keys in order (the
// declared param order; keys not in it follow, sorted). notes name any value
// the CLI cannot reproduce exactly.
//
// The CLI's parse (cmd/swallowtail/params.go) decides each encoding:
//   - true is a bare --flag, false is --flag=false;
//   - a number is passed as its text, which the addon coerces like the CLI's
//     own numbers;
//   - an array or object is compact JSON in single quotes, which the CLI parses;
//   - a string is passed as is, but one opening with [ or { gets the leading
//     backslash the CLI strips (so it stays a string), and one opening with --
//     uses the --flag=value form so it is not read as the next flag.
func commandsCLILine(method string, params map[string]any, order []string) (string, []string) {
	g, cmd, ok := strings.Cut(method, ".")
	parts := []string{"swallowtail", strings.ReplaceAll(g, "_", "-")}
	if ok {
		parts = append(parts, strings.ReplaceAll(cmd, "_", "-"))
	}
	var notes []string
	for _, k := range commandsOrderedKeys(params, order) {
		flag := commandsFlag(k)
		switch v := params[k].(type) {
		case nil:
			notes = append(notes, flag+": null has no CLI spelling; it is left out")
		case bool:
			if v {
				parts = append(parts, flag)
			} else {
				parts = append(parts, flag+"=false")
			}
		case float64:
			parts = append(parts, flag, commandsNum(v))
		case json.Number:
			parts = append(parts, flag, v.String())
		case string:
			t := strings.TrimSpace(v)
			switch {
			case v == "true" || v == "false":
				parts = append(parts, flag, v)
				notes = append(notes, flag+": the CLI reads the string \""+v+"\" as a bool")
			case strings.HasPrefix(t, `\[`) || strings.HasPrefix(t, `\{`):
				parts = append(parts, flag, commandsShellQuote(v))
				notes = append(notes, flag+": the CLI strips a leading backslash before [ or {, so this string arrives without it")
			case strings.HasPrefix(t, "[") || strings.HasPrefix(t, "{"):
				parts = append(parts, flag, commandsShellQuote(`\`+t))
				if t != v {
					notes = append(notes, flag+": the CLI trims the surrounding whitespace of a bracketed string")
				}
			case strings.HasPrefix(v, "--"):
				parts = append(parts, commandsShellQuote(flag+"="+v))
			default:
				parts = append(parts, flag, commandsShellQuote(v))
			}
		default:
			js, err := commandsMarshal(v)
			if err != nil {
				notes = append(notes, flag+": "+err.Error())
				continue
			}
			parts = append(parts, flag, commandsShellQuote(js))
		}
	}
	return strings.Join(parts, " "), notes
}

// commandsJSONRPC is the request envelope the addon receives for params.
func commandsJSONRPC(method string, params map[string]any) (string, error) {
	if params == nil {
		params = map[string]any{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}

func commandsOrderedKeys(params map[string]any, order []string) []string {
	keys := make([]string, 0, len(params))
	used := map[string]bool{}
	for _, k := range order {
		if _, ok := params[k]; ok && !used[k] {
			keys = append(keys, k)
			used[k] = true
		}
	}
	var rest []string
	for k := range params {
		if !used[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(keys, rest...)
}

// commandsShellSafe are the characters a POSIX shell passes through unquoted.
var commandsShellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// commandsShellQuote quotes s for a POSIX shell: bare when every character is
// safe, else single-quoted, each embedded quote closed, escaped and reopened.
func commandsShellQuote(s string) string {
	if commandsShellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// commandsMarshal is compact JSON without HTML escaping (a < stays a <).
func commandsMarshal(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}

func commandsJSONInline(v any) string {
	s, err := commandsMarshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return s
}

// commandsNum formats a JSON number the way a person types it: 5, 2.5, 1e-07.
func commandsNum(f float64) string {
	return strconv.FormatFloat(f, 'g', -1, 64)
}
