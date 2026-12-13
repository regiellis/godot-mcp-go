package godotmerge

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Result is a finished merge. Text is written back whether or not Conflicts is
// zero; a conflicting section carries git-style markers around both versions.
type Result struct {
	Text      string
	Conflicts int
	// Renamed lists the resource ids changed on the theirs side, as "old -> new":
	// a colliding id given a fresh one, or a file's id pointed at ours'.
	Renamed []string
}

// Supported reports whether path names a file this package merges: a .tscn or
// .tres text resource, or a project.godot.
func Supported(path string) bool {
	_, ok := kindFor(path)
	return ok
}

func kindFor(path string) (kind, bool) {
	base := strings.ToLower(filepath.Base(path))
	switch {
	case base == "project.godot":
		return kindConfig, true
	case strings.HasSuffix(base, ".tscn"), strings.HasSuffix(base, ".tres"):
		return kindResource, true
	}
	return 0, false
}

// Merge three-way merges ours and theirs against base. path decides the grammar
// and is not read. An error means a version did not parse; the caller should
// fall back to a line merge.
func Merge(base, ours, theirs, path string) (Result, error) {
	k, ok := kindFor(path)
	if !ok {
		return Result{}, fmt.Errorf("%s is not a Godot text resource or project.godot", path)
	}
	crlf := strings.Contains(ours, "\r\n")
	base, ours, theirs = lf(base), lf(ours), lf(theirs)

	o, err := parse(base, k)
	if err != nil {
		return Result{}, fmt.Errorf("base: %w", err)
	}
	a, err := parse(ours, k)
	if err != nil {
		return Result{}, fmt.Errorf("ours: %w", err)
	}
	b, err := parse(theirs, k)
	if err != nil {
		return Result{}, fmt.Errorf("theirs: %w", err)
	}
	var res Result
	if k == kindResource {
		theirs, res.Renamed = renameCollisions(o, a, b, theirs)
		if len(res.Renamed) > 0 {
			if b, err = parse(theirs, k); err != nil {
				return Result{}, fmt.Errorf("theirs after renaming: %w", err)
			}
		}
	}

	out := &document{kind: k}
	for _, key := range orderKeys(o, a, b) {
		os, as, bs := o.find(key), a.find(key), b.find(key)
		merged, conflict := mergeSection(key, os, as, bs)
		if conflict {
			res.Conflicts++
		}
		if merged != nil {
			out.sections = append(out.sections, merged)
		}
	}
	if k == kindResource {
		fixLoadSteps(out)
	}
	res.Text = out.render(a.ending())
	if crlf {
		res.Text = strings.ReplaceAll(res.Text, "\n", "\r\n")
	}
	return res, nil
}

func lf(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// orderKeys is ours' order with each section only theirs has placed after the
// section that precedes it in theirs, which keeps parents ahead of children and
// resources ahead of their users. When ours added sections at that same spot,
// theirs go after them: sibling order is draw order in 2D, so both sides'
// additions keep the order git itself would give them, ours then theirs. That
// holds within one block of the file only: a node theirs added goes ahead of the
// connections ours added, or the next editor save moves the whole block.
func orderKeys(o, a, b *document) []string {
	keys := make([]string, 0, len(a.sections)+len(b.sections))
	have := map[string]bool{}
	for _, s := range a.sections {
		keys = append(keys, s.key)
		have[s.key] = true
	}
	oursAdded := func(key string) bool {
		return o.find(key) == nil && b.find(key) == nil
	}
	prev := ""
	for _, s := range b.sections {
		if !have[s.key] {
			at := 0
			if prev != "" {
				for i, k := range keys {
					if k == prev {
						at = i + 1
					}
				}
			}
			for at < len(keys) && (blockRank(keys[at]) < blockRank(s.key) ||
				blockRank(keys[at]) == blockRank(s.key) && oursAdded(keys[at])) {
				at++
			}
			keys = append(keys[:at], append([]string{s.key}, keys[at:]...)...)
			have[s.key] = true
		}
		prev = s.key
	}
	return keys
}

// blockRank is where Godot's writer puts a kind of section in a .tscn or .tres.
// project.godot sections all rank the same.
func blockRank(key string) int {
	tag, _, _ := strings.Cut(key, ":")
	switch tag {
	case "preamble", "head":
		return 0
	case "ext":
		return 1
	case "sub":
		return 2
	case "connection":
		return 4
	case "editable":
		return 5
	}
	return 3
}

// mergeSection decides one section. A nil result drops it.
func mergeSection(key string, o, a, b *section) (*section, bool) {
	switch {
	case a != nil && b != nil:
		return mergeBoth(key, o, a, b)
	case a != nil:
		if o == nil {
			return a, false
		}
		if sameSection(a, o) {
			return nil, false // theirs deleted it, ours left it alone
		}
		return conflictSection(key, a, nil), true
	case b != nil:
		if o == nil {
			return b, false
		}
		if sameSection(b, o) {
			return nil, false
		}
		return conflictSection(key, nil, b), true
	}
	return nil, false
}

func mergeBoth(key string, o, a, b *section) (*section, bool) {
	picked, ok := pick3(headerFor(key, o), headerFor(key, a), headerFor(key, b), o != nil)
	if !ok {
		return conflictSection(key, a, b), true
	}
	// The picked value is a comparison form; write the real line it came from.
	header := b.header
	if picked == headerFor(key, a) {
		header = a.header
	}
	out := &section{key: key, header: header, lead: a.lead, trailer: a.trailer, next: a.next}
	oe, ae, be := entryMap(o), entryMap(a), entryMap(b)
	for _, ek := range orderEntries(oe, a, b, be) {
		ov, oIn := oe[ek]
		av, aIn := ae[ek]
		bv, bIn := be[ek]
		v, in, ok := merge3(ov, oIn, av, aIn, bv, bIn)
		if !ok {
			return conflictSection(key, a, b), true
		}
		if in {
			out.entries = append(out.entries, entry{key: ek, raw: v})
		}
	}
	if out.lead == "" && len(out.entries) == 0 && strings.TrimSpace(b.lead) != "" {
		out.lead = b.lead
	}
	return out, false
}

// headerFor compares headers without load_steps, which every resource added
// on either side changes.
func headerFor(key string, s *section) string {
	if s == nil {
		return ""
	}
	if key == "head" {
		return loadStepsRe.ReplaceAllString(s.header, "")
	}
	return s.header
}

func pick3(o, a, b string, haveBase bool) (string, bool) {
	switch {
	case a == b:
		return a, true
	case haveBase && a == o:
		return b, true
	case haveBase && b == o:
		return a, true
	}
	return "", false
}

func merge3(o string, oIn bool, a string, aIn bool, b string, bIn bool) (string, bool, bool) {
	same := func(x string, xIn bool, y string, yIn bool) bool {
		return xIn == yIn && (!xIn || strings.TrimRight(x, "\n") == strings.TrimRight(y, "\n"))
	}
	switch {
	case same(a, aIn, b, bIn):
		return a, aIn, true
	case same(a, aIn, o, oIn):
		return b, bIn, true
	case same(b, bIn, o, oIn):
		return a, aIn, true
	}
	return "", false, false
}

// orderEntries places properties the way orderKeys places sections, ours' new
// ones ahead of theirs'. Order carries meaning here too: autoloads initialize in
// the order project.godot lists them.
func orderEntries(oe map[string]string, a, b *section, be map[string]string) []string {
	keys := []string{}
	have := map[string]bool{}
	for _, e := range a.entries {
		keys = append(keys, e.key)
		have[e.key] = true
	}
	oursAdded := func(key string) bool {
		_, inO := oe[key]
		_, inB := be[key]
		return !inO && !inB
	}
	prev := ""
	for _, e := range b.entries {
		if !have[e.key] {
			at := 0
			if prev != "" {
				for i, k := range keys {
					if k == prev {
						at = i + 1
					}
				}
			}
			for at < len(keys) && oursAdded(keys[at]) {
				at++
			}
			keys = append(keys[:at], append([]string{e.key}, keys[at:]...)...)
			have[e.key] = true
		}
		prev = e.key
	}
	return keys
}

func entryMap(s *section) map[string]string {
	m := map[string]string{}
	if s != nil {
		for _, e := range s.entries {
			m[e.key] = e.raw
		}
	}
	return m
}

func sameSection(x, y *section) bool {
	return x.header == y.header && strings.TrimRight(renderEntries(x), "\n") == strings.TrimRight(renderEntries(y), "\n")
}

func renderEntries(s *section) string {
	var b strings.Builder
	for _, e := range s.entries {
		b.WriteString(e.raw)
	}
	return b.String()
}

func renderAlone(s *section) string {
	if s == nil {
		return ""
	}
	text := ""
	if s.header != "" {
		text = s.header + "\n"
	}
	text += s.lead + renderEntries(s)
	return strings.TrimRight(text, "\n") + "\n"
}

// conflictSection keeps both versions between markers, whole sections only, so
// a person resolving it never sees half a block.
func conflictSection(key string, a, b *section) *section {
	raw := "<<<<<<< ours\n" + renderAlone(a) + "=======\n" + renderAlone(b) + ">>>>>>> theirs\n"
	return &section{key: key, entries: []entry{{key: "conflict", raw: raw}}}
}

var loadStepsRe = regexp.MustCompile(` load_steps=\d+`)

// fixLoadSteps recomputes the head's load_steps (resources plus one), which
// pre-4.7 files carry and every added resource changes.
func fixLoadSteps(d *document) {
	head := d.find("head")
	if head == nil || !loadStepsRe.MatchString(head.header) {
		return
	}
	n := 1
	for _, s := range d.sections {
		if strings.HasPrefix(s.key, "ext:") || strings.HasPrefix(s.key, "sub:") {
			n++
		}
	}
	head.header = loadStepsRe.ReplaceAllString(head.header, " load_steps="+strconv.Itoa(n))
}

// renameCollisions gives theirs a fresh id for every sub-resource both sides
// added under one id, and for every ext_resource both added under one id with
// different targets, rewriting theirs' references to match. Two branches never
// mean the same sub-resource by a shared new id: each side's editor made its own,
// and the 4.4+ saver seeds ids from the save path, so they coincide by
// construction. A shared ext_resource id with the same path is one file and stays.
func renameCollisions(o, a, b *document, theirs string) (string, []string) {
	used := map[string]bool{}
	for _, d := range []*document{o, a, b} {
		for _, s := range d.sections {
			if id, ok := resourceID(s.key); ok {
				used[id] = true
			}
		}
	}
	var renamed []string
	for _, s := range b.sections {
		id, ok := resourceID(s.key)
		if !ok || o.find(s.key) != nil {
			continue
		}
		mine := a.find(s.key)
		if mine == nil && strings.HasPrefix(s.key, "ext:") {
			// Theirs added a file ours already lists under another id (each side's
			// editor stamped its own): one ext_resource per file, theirs' uses ours'.
			if same := sameFile(a, s.header); same != "" {
				theirs = strings.Replace(theirs, s.header+"\n", "", 1)
				theirs = strings.ReplaceAll(theirs, `ExtResource("`+id+`")`, `ExtResource("`+same+`")`)
				renamed = append(renamed, id+" -> "+same)
			}
			continue
		}
		if mine == nil {
			continue
		}
		if strings.HasPrefix(s.key, "ext:") && sameTarget(mine.header, s.header) {
			continue
		}
		fresh := freshID(id, used)
		used[fresh] = true
		ref := "SubResource"
		if strings.HasPrefix(s.key, "ext:") {
			ref = "ExtResource"
		}
		theirs = strings.Replace(theirs, s.header, strings.Replace(s.header, `id="`+id+`"`, `id="`+fresh+`"`, 1), 1)
		theirs = strings.ReplaceAll(theirs, ref+`("`+id+`")`, ref+`("`+fresh+`")`)
		renamed = append(renamed, id+" -> "+fresh)
	}
	return theirs, renamed
}

func resourceID(key string) (string, bool) {
	for _, p := range []string{"sub:", "ext:"} {
		if strings.HasPrefix(key, p) {
			return strings.TrimPrefix(key, p), true
		}
	}
	return "", false
}

// sameFile returns the id under which d already lists the file header names.
func sameFile(d *document, header string) string {
	for _, s := range d.sections {
		if strings.HasPrefix(s.key, "ext:") && sameTarget(s.header, header) {
			return strings.TrimPrefix(s.key, "ext:")
		}
	}
	return ""
}

func sameTarget(x, y string) bool {
	ax, ay := attrs(x), attrs(y)
	return ax["path"] == ay["path"] && ax["type"] == ay["type"]
}

const idAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

// freshID keeps the id's prefix (the class name, or the ext_resource order
// number) and replaces the random part, as Godot's own generator shapes them.
func freshID(id string, used map[string]bool) string {
	prefix := id
	if i := strings.LastIndexByte(id, '_'); i >= 0 {
		prefix = id[:i+1]
	} else {
		prefix = id + "_"
	}
	for {
		token := make([]byte, 5)
		for i := range token {
			n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(idAlphabet))))
			token[i] = idAlphabet[n.Int64()]
		}
		if candidate := prefix + string(token); !used[candidate] {
			return candidate
		}
	}
}
