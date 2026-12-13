package dashboard

import (
	"html"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// The API panel is a live ClassDB browser: search (engine.search), a class page
// (engine.class_info plus the inheritance chain), and doc prose (engine.docs).
// The browser renders the JSON these endpoints answer; the endpoints exist so
// the result shapes are normalized and the doc prose is escaped in one tested
// place rather than in the page.
//
//	GET /panel/api                                   the panel shell
//	GET /panel/api/search?q=&limit=                  matches grouped by kind
//	GET /panel/api/class?class=&inherited=1&filter=  members, signatures, chain (chain=0 skips the walk)
//	GET /panel/api/doc?class=&member=                prose as escaped, lightly formatted HTML
//
// Every endpoint is a read; an editor refusal answers 200 with {"error": ...},
// an unreachable editor 502, a missing parameter 400.

const (
	apiDefaultLimit = 200
	apiMaxLimit     = 1000
	apiMaxChain     = 32
	// apiNoMatch is a member filter no identifier contains, so a chain walk
	// fetches a class's parent without its member lists. It stays printable:
	// the addon echoes call params into stats.snapshot's recent ring, and a
	// control character there came back unescaped and broke every reader of
	// the snapshot (Studio's bridge included).
	apiNoMatch = "~"
)

func (s *server) apiRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /panel/api", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, "panel-api", nil)
	})
	mux.HandleFunc("GET /panel/api/search", s.handleAPISearch)
	mux.HandleFunc("GET /panel/api/class", s.handleAPIClass)
	mux.HandleFunc("GET /panel/api/doc", s.handleAPIDoc)
}

// apiFail answers a failed editor call in /api/call's convention.
func apiFail(w http.ResponseWriter, err error) {
	ce := asCallError(err)
	status := http.StatusOK
	if ce.Code == -1 {
		status = http.StatusBadGateway
	}
	writeJSON(w, status, map[string]any{"error": ce})
}

func apiBadRequest(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, map[string]any{"error": callError{Code: -32602, Message: msg}})
}

// --- Search ------------------------------------------------------------------

// apiSearchRaw is engine.search's result: one entry per class, carrying the
// properties and methods that matched, or a global class_name script.
type apiSearchRaw struct {
	Query     string `json:"query"`
	Count     int    `json:"count"`
	Total     int    `json:"total_matched"`
	Truncated bool   `json:"truncated"`
	MatchMode string `json:"match_mode"`
	Matches   []struct {
		Class      string   `json:"class"`
		Kind       string   `json:"kind"`
		Base       string   `json:"base"`
		ScriptPath string   `json:"script_path"`
		Properties []string `json:"properties"`
		Methods    []string `json:"methods"`
	} `json:"matches"`
}

type apiSearchClass struct {
	Class      string `json:"class"`
	Base       string `json:"base,omitempty"`
	ScriptPath string `json:"script_path,omitempty"`
}

type apiSearchMember struct {
	Class string `json:"class"`
	Name  string `json:"name"`
}

// apiSearchView is a search regrouped by kind: classes whose name matched,
// matching properties and methods (each with its class), and scripts.
type apiSearchView struct {
	Query      string            `json:"query"`
	MatchMode  string            `json:"match_mode"`
	Entries    int               `json:"entries"`       // class entries the editor returned
	Total      int               `json:"total_matched"` // class entries that matched before the limit
	Truncated  bool              `json:"truncated"`
	Limit      int               `json:"limit"`
	Classes    []apiSearchClass  `json:"classes"`
	Properties []apiSearchMember `json:"properties"`
	Methods    []apiSearchMember `json:"methods"`
	Scripts    []apiSearchClass  `json:"scripts"`
}

// apiGroupSearch regroups engine.search's per-class entries by kind. A class
// counts as a class match when its own name holds the query; on the fuzzy pass,
// where names need not hold it, an entry with no member matches is one too.
func apiGroupSearch(raw apiSearchRaw, query string, limit int) apiSearchView {
	v := apiSearchView{
		Query: query, MatchMode: raw.MatchMode, Entries: raw.Count, Total: raw.Total,
		Truncated: raw.Truncated, Limit: limit,
		Classes: []apiSearchClass{}, Properties: []apiSearchMember{}, Methods: []apiSearchMember{}, Scripts: []apiSearchClass{},
	}
	q := strings.ToLower(query)
	for _, m := range raw.Matches {
		if m.Kind == "script" {
			v.Scripts = append(v.Scripts, apiSearchClass{Class: m.Class, Base: m.Base, ScriptPath: m.ScriptPath})
			continue
		}
		noMembers := len(m.Properties) == 0 && len(m.Methods) == 0
		if strings.Contains(strings.ToLower(m.Class), q) || (raw.MatchMode == "fuzzy" && noMembers) {
			v.Classes = append(v.Classes, apiSearchClass{Class: m.Class})
		}
		for _, p := range m.Properties {
			v.Properties = append(v.Properties, apiSearchMember{Class: m.Class, Name: p})
		}
		for _, name := range m.Methods {
			v.Methods = append(v.Methods, apiSearchMember{Class: m.Class, Name: name})
		}
	}
	return v
}

func (s *server) handleAPISearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		apiBadRequest(w, "q is required")
		return
	}
	limit := apiDefaultLimit
	if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && l > 0 {
		limit = min(l, apiMaxLimit)
	}
	var raw apiSearchRaw
	if err := s.callInto(r.Context(), "engine.search", map[string]any{"query": q, "limit": limit}, &raw); err != nil {
		apiFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, apiGroupSearch(raw, q, limit))
}

// --- Class page --------------------------------------------------------------

type apiArg struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type apiProp struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type apiMethod struct {
	Name      string   `json:"name"`
	Return    string   `json:"return"`
	Args      []apiArg `json:"args"`
	Signature string   `json:"signature"`
}

type apiSignal struct {
	Name      string   `json:"name"`
	Args      []apiArg `json:"args"`
	Signature string   `json:"signature"`
}

// apiClassRaw is engine.class_info's result, for a ClassDB class or a global
// class_name script (which adds kind, base_type and script_path).
type apiClassRaw struct {
	Class          string      `json:"class"`
	Inherits       string      `json:"inherits"`
	Kind           string      `json:"kind"`
	BaseType       string      `json:"base_type"`
	ScriptPath     string      `json:"script_path"`
	CanInstantiate bool        `json:"can_instantiate"`
	OwnOnly        *bool       `json:"own_members_only"`
	Properties     []apiProp   `json:"properties"`
	Methods        []apiMethod `json:"methods"`
	Signals        []apiSignal `json:"signals"`
}

// apiClassView is one class page. Chain runs from the class up to the root
// (["Label", "Control", "CanvasItem", "Node", "Object"]); ChainError says why
// it stopped early, if it did.
type apiClassView struct {
	Class          string      `json:"class"`
	Inherits       string      `json:"inherits"`
	Kind           string      `json:"kind"`
	BaseType       string      `json:"base_type,omitempty"`
	ScriptPath     string      `json:"script_path,omitempty"`
	CanInstantiate bool        `json:"can_instantiate"`
	Inherited      bool        `json:"inherited"`
	Filter         string      `json:"filter"`
	Chain          []string    `json:"chain"`
	ChainError     string      `json:"chain_error,omitempty"`
	Properties     []apiProp   `json:"properties"`
	Methods        []apiMethod `json:"methods"`
	Signals        []apiSignal `json:"signals"`
}

func apiArgList(args []apiArg) string {
	parts := make([]string, len(args))
	for i, a := range args {
		parts[i] = a.Name + ": " + a.Type
	}
	return strings.Join(parts, ", ")
}

// apiMethodSignature is "name(arg: Type, ...) -> Return", with the return type
// exactly as ClassDB reports it ("Nil" covers both void and Variant there).
func apiMethodSignature(m apiMethod) string {
	sig := m.Name + "(" + apiArgList(m.Args) + ")"
	if m.Return != "" {
		sig += " -> " + m.Return
	}
	return sig
}

func apiSignalSignature(sg apiSignal) string {
	return sg.Name + "(" + apiArgList(sg.Args) + ")"
}

func (s *server) handleAPIClass(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	cls := strings.TrimSpace(q.Get("class"))
	if cls == "" {
		apiBadRequest(w, "class is required")
		return
	}
	inherited := q.Get("inherited") == "1" || q.Get("inherited") == "true"
	filter := q.Get("filter")
	params := map[string]any{"class": cls}
	if inherited {
		params["inherited"] = true
	}
	if filter != "" {
		params["filter"] = filter
	}
	var raw apiClassRaw
	if err := s.callInto(r.Context(), "engine.class_info", params, &raw); err != nil {
		apiFail(w, err)
		return
	}
	v := apiClassView{
		Class: raw.Class, Inherits: raw.Inherits, Kind: raw.Kind, BaseType: raw.BaseType,
		ScriptPath: raw.ScriptPath, CanInstantiate: raw.CanInstantiate, Filter: filter,
		Inherited: inherited, Properties: raw.Properties, Methods: raw.Methods, Signals: raw.Signals,
	}
	if v.Class == "" {
		v.Class = cls
	}
	if v.Kind == "" {
		v.Kind = "class"
	}
	if raw.OwnOnly != nil {
		v.Inherited = !*raw.OwnOnly
	}
	if v.Properties == nil {
		v.Properties = []apiProp{}
	}
	if v.Methods == nil {
		v.Methods = []apiMethod{}
	}
	if v.Signals == nil {
		v.Signals = []apiSignal{}
	}
	for i := range v.Methods {
		if v.Methods[i].Args == nil {
			v.Methods[i].Args = []apiArg{}
		}
		v.Methods[i].Signature = apiMethodSignature(v.Methods[i])
	}
	for i := range v.Signals {
		if v.Signals[i].Args == nil {
			v.Signals[i].Args = []apiArg{}
		}
		v.Signals[i].Signature = apiSignalSignature(v.Signals[i])
	}
	if q.Get("chain") == "0" { // the page already holds it (a filter or toggle refetch)
		v.Chain = []string{}
	} else {
		v.Chain, v.ChainError = s.apiChain(r, v.Class, raw.Inherits)
	}
	writeJSON(w, http.StatusOK, v)
}

// apiChain walks class_info's parent links from cls to the root. class_info
// names only the direct parent, so each step is one more call, asked with a
// filter no member matches so it carries no member lists.
func (s *server) apiChain(r *http.Request, cls, parent string) ([]string, string) {
	chain := []string{cls}
	seen := map[string]bool{cls: true}
	for parent != "" && len(chain) < apiMaxChain {
		if seen[parent] {
			return chain, "inheritance loops back to " + parent
		}
		seen[parent] = true
		chain = append(chain, parent)
		var step struct {
			Inherits string `json:"inherits"`
		}
		if err := s.callInto(r.Context(), "engine.class_info", map[string]any{"class": parent, "filter": apiNoMatch}, &step); err != nil {
			return chain, "stopped at " + parent + ": " + asCallError(err).Message
		}
		parent = step.Inherits
	}
	return chain, ""
}

// --- Docs --------------------------------------------------------------------

type apiDocRaw struct {
	Class        string `json:"class"`
	Inherits     string `json:"inherits"`
	Brief        string `json:"brief"`
	Description  string `json:"description"`
	Deprecated   string `json:"deprecated"`
	Experimental string `json:"experimental"`
	Tutorials    []struct {
		Title string `json:"title"`
		Link  string `json:"link"`
	} `json:"tutorials"`
	Member          string `json:"member"`
	ValuesTruncated int    `json:"values_truncated"`
	Hits            []struct {
		Kind        string `json:"kind"`
		Owner       string `json:"owner"`
		Signature   string `json:"signature"`
		Description string `json:"description"`
	} `json:"hits"`
}

type apiDocLink struct {
	Title string `json:"title"`
	Link  string `json:"link"`
}

type apiDocHit struct {
	Kind      string `json:"kind"`
	Owner     string `json:"owner"`
	Signature string `json:"signature"`
	HTML      string `json:"html"`
}

// apiDocView is doc prose ready for innerHTML: every *HTML field is escaped
// text with the light formatting apiProseHTML allows, and nothing else.
type apiDocView struct {
	Class            string       `json:"class"`
	Member           string       `json:"member,omitempty"`
	Inherits         string       `json:"inherits,omitempty"`
	BriefHTML        string       `json:"brief_html,omitempty"`
	DescriptionHTML  string       `json:"description_html,omitempty"`
	DeprecatedHTML   string       `json:"deprecated_html,omitempty"`
	ExperimentalHTML string       `json:"experimental_html,omitempty"`
	Tutorials        []apiDocLink `json:"tutorials,omitempty"`
	Hits             []apiDocHit  `json:"hits,omitempty"`
	ValuesTruncated  int          `json:"values_truncated,omitempty"`
}

func (s *server) handleAPIDoc(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	cls := strings.TrimSpace(q.Get("class"))
	if cls == "" {
		apiBadRequest(w, "class is required")
		return
	}
	member := strings.TrimSpace(q.Get("member"))
	params := map[string]any{"class": cls}
	if member != "" {
		params["member"] = member
	}
	var raw apiDocRaw
	if err := s.callInto(r.Context(), "engine.docs", params, &raw); err != nil {
		apiFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, apiDocFrom(raw))
}

func apiDocFrom(raw apiDocRaw) apiDocView {
	v := apiDocView{
		Class: raw.Class, Member: raw.Member, Inherits: raw.Inherits,
		BriefHTML: apiProseHTML(raw.Brief), DescriptionHTML: apiProseHTML(raw.Description),
		DeprecatedHTML: apiProseHTML(raw.Deprecated), ExperimentalHTML: apiProseHTML(raw.Experimental),
		ValuesTruncated: raw.ValuesTruncated,
	}
	for _, t := range raw.Tutorials {
		if apiSafeURL(t.Link) {
			v.Tutorials = append(v.Tutorials, apiDocLink{Title: t.Title, Link: t.Link})
		}
	}
	for _, h := range raw.Hits {
		v.Hits = append(v.Hits, apiDocHit{Kind: h.Kind, Owner: h.Owner, Signature: h.Signature, HTML: apiProseHTML(h.Description)})
	}
	return v
}

// --- Doc prose ---------------------------------------------------------------

// Godot's doc prose is BBCode-like markup. apiProseHTML escapes all of it, then
// turns a small set of tags back into markup: [b] [i] [code] [kbd], code
// blocks, [br], class references (clickable, data-class), member references
// ([method Class.name] gives data-class and data-member), [param x], and
// [url=https://...]. Anything else stays as the escaped literal text.
var (
	apiReBlock    = regexp.MustCompile(`(?s)\[(codeblock|gdscript|csharp)(?:\s[^\]]*)?\](.*?)\[/(?:codeblock|gdscript|csharp)\]`)
	apiReBlocks   = regexp.MustCompile(`\[/?codeblocks\]`)
	apiReURL      = regexp.MustCompile(`(?s)\[url=([^\]\s]+)\](.*?)\[/url\]`)
	apiReBareURL  = regexp.MustCompile(`\[url\]([^\[\s]+)\[/url\]`)
	apiReMemberRf = regexp.MustCompile(`\[(method|member|signal|constant|enum|theme_item|annotation|constructor|operator) ([A-Za-z0-9_@.]+)\]`)
	apiReParam    = regexp.MustCompile(`\[param ([A-Za-z0-9_]+)\]`)
	apiReClass    = regexp.MustCompile(`\[(@?[A-Z][A-Za-z0-9_]*|int|float|bool)\]`)
	apiBlockToken = regexp.MustCompile("\x00(\\d+)\x00")
)

// apiSimpleTag pairs an inline tag with the pattern for it and its own
// closing tag. apiSimpleTags runs inner tags first, so [b][code]x[/code][/b]
// nests correctly.
type apiSimpleTag struct {
	tag string
	re  *regexp.Regexp
}

var apiSimpleTags = []apiSimpleTag{
	{"code", regexp.MustCompile(`(?s)\[code\](.*?)\[/code\]`)},
	{"kbd", regexp.MustCompile(`(?s)\[kbd\](.*?)\[/kbd\]`)},
	{"b", regexp.MustCompile(`(?s)\[b\](.*?)\[/b\]`)},
	{"i", regexp.MustCompile(`(?s)\[i\](.*?)\[/i\]`)},
}

func apiProseHTML(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	// Code blocks come out first, so nothing inside one is reformatted; a NUL
	// token holds each place (the escaped text cannot contain NUL).
	text := html.EscapeString(strings.ReplaceAll(raw, "\x00", ""))
	text = apiReBlocks.ReplaceAllString(text, "")
	var blocks []string
	text = apiReBlock.ReplaceAllStringFunc(text, func(m string) string {
		sub := apiReBlock.FindStringSubmatch(m)
		lang := ""
		switch sub[1] {
		case "gdscript":
			lang = "GDScript"
		case "csharp":
			lang = "C#"
		}
		label := ""
		if lang != "" {
			label = `<span class="api-code-lang">` + lang + `</span>`
		}
		blocks = append(blocks, `<pre class="api-code">`+label+strings.Trim(sub[2], "\n")+`</pre>`)
		return "\x00" + strconv.Itoa(len(blocks)-1) + "\x00"
	})
	for _, t := range apiSimpleTags {
		text = t.re.ReplaceAllString(text, "<"+t.tag+">$1</"+t.tag+">")
	}
	text = apiReURL.ReplaceAllStringFunc(text, func(m string) string {
		sub := apiReURL.FindStringSubmatch(m)
		if !apiSafeURL(html.UnescapeString(sub[1])) {
			return sub[2]
		}
		return `<a href="` + sub[1] + `" target="_blank" rel="noopener noreferrer">` + sub[2] + `</a>`
	})
	text = apiReBareURL.ReplaceAllStringFunc(text, func(m string) string {
		u := apiReBareURL.FindStringSubmatch(m)[1]
		if !apiSafeURL(html.UnescapeString(u)) {
			return u
		}
		return `<a href="` + u + `" target="_blank" rel="noopener noreferrer">` + u + `</a>`
	})
	text = apiReMemberRf.ReplaceAllStringFunc(text, func(m string) string {
		sub := apiReMemberRf.FindStringSubmatch(m)
		ref := sub[2]
		if i := strings.LastIndexByte(ref, '.'); i > 0 && i < len(ref)-1 && sub[1] != "enum" && sub[1] != "constant" {
			return `<a class="api-xref" data-class="` + ref[:i] + `" data-member="` + ref[i+1:] + `"><code>` + ref + `</code></a>`
		}
		return `<a class="api-xref" data-member="` + ref + `"><code>` + ref + `</code></a>`
	})
	text = apiReParam.ReplaceAllString(text, `<code class="api-param">$1</code>`)
	text = apiReClass.ReplaceAllString(text, `<a class="api-xref" data-class="$1">$1</a>`)
	text = strings.ReplaceAll(text, "[br]", "\n")
	text = strings.ReplaceAll(text, "\n", "<br>")
	return apiBlockToken.ReplaceAllStringFunc(text, func(m string) string {
		i, _ := strconv.Atoi(strings.Trim(m, "\x00"))
		return blocks[i]
	})
}

// apiSafeURL admits only absolute http(s) links into an href.
func apiSafeURL(u string) bool {
	l := strings.ToLower(u)
	return (strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "http://")) && !strings.ContainsAny(u, "\"'<> ")
}
