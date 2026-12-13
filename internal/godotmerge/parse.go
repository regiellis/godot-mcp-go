// Package godotmerge merges Godot's text resource files (.tscn, .tres) and
// project.godot three ways, by section and property instead of by line.
//
// Line merges fail on these files in two ways, both measured with parallel
// editors on one scene: the editor appends new nodes, resources and settings at
// the same few places, so two branches adding anything collide; and a
// keep-both resolution splits blocks that share their last lines, dropping
// properties and leaving project.godot unparseable. Since 4.4 the saver also
// seeds generated resource ids from the save path, so two branches give their
// new sub-resources the same id. Merging whole sections keyed by identity, and
// renaming an id both sides added, resolves all three without a person.
package godotmerge

import (
	"fmt"
	"regexp"
	"strings"
)

// kind selects the file grammar.
type kind int

const (
	kindResource kind = iota // .tscn and .tres: "key = value"
	kindConfig               // project.godot: "key=value", ';' comments
)

// entry is one property, or one raw line kept verbatim (a comment). raw holds
// the whole text including its trailing newline and any continuation lines.
type entry struct {
	key string
	raw string
}

// section is one [header] block. The preamble before the first header is a
// section with an empty header.
type section struct {
	key     string
	header  string // the header line without its newline; "" for the preamble
	lead    string // blank lines right after the header
	entries []entry
	trailer string // blank lines after the last entry
	next    string // key of the section that followed this one in its source file
}

type document struct {
	kind     kind
	sections []*section
}

var attrRe = regexp.MustCompile(`(\w+)=("(?:[^"\\]|\\.)*"|[^\s\]]+)`)

// attrs reads a header's key="value" and key=value pairs.
func attrs(header string) map[string]string {
	out := map[string]string{}
	inner := strings.TrimSuffix(strings.TrimPrefix(header, "["), "]")
	if i := strings.IndexByte(inner, ' '); i >= 0 {
		inner = inner[i+1:]
	} else {
		return out
	}
	for _, m := range attrRe.FindAllStringSubmatch(inner, -1) {
		out[m[1]] = strings.Trim(m[2], `"`)
	}
	return out
}

func headerTag(header string) string {
	inner := strings.TrimPrefix(header, "[")
	if i := strings.IndexAny(inner, " ]"); i >= 0 {
		return inner[:i]
	}
	return inner
}

// sectionKey names a section by what it is, so the same node or resource is
// matched across the three versions whatever line it sits on.
func sectionKey(k kind, header string) string {
	if header == "" {
		return "preamble"
	}
	tag := headerTag(header)
	if k == kindConfig {
		return "section:" + tag
	}
	a := attrs(header)
	switch tag {
	case "gd_scene", "gd_resource":
		return "head"
	case "ext_resource":
		return "ext:" + a["id"]
	case "sub_resource":
		return "sub:" + a["id"]
	case "node":
		parent, ok := a["parent"]
		if !ok {
			return "node:<root>"
		}
		return "node:" + parent + "/" + a["name"]
	case "connection":
		return "connection:" + a["signal"] + "|" + a["from"] + "|" + a["to"] + "|" + a["method"]
	case "editable":
		return "editable:" + a["path"]
	case "resource":
		return "resource"
	}
	return "other:" + header
}

var resourceKeyRe = regexp.MustCompile(`^("(?:[^"\\]|\\.)*"|[^\s=\[\]";]+) = `)
var configKeyRe = regexp.MustCompile(`^([^\s=\[\];][^=]*?)=`)

// parse splits a file into sections and entries. Values may span lines: a new
// entry starts only at bracket depth zero outside a string.
func parse(text string, k kind) (*document, error) {
	doc := &document{kind: k}
	cur := &section{key: "preamble"}
	doc.sections = append(doc.sections, cur)
	lines := strings.SplitAfter(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	keyRe := resourceKeyRe
	if k == kindConfig {
		keyRe = configKeyRe
	}
	depth, inString, raw := 0, false, 0
	for i, line := range lines {
		trimmed := strings.TrimRight(line, "\r\n")
		if depth == 0 && !inString {
			switch {
			case strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]"):
				next := &section{header: trimmed, key: sectionKey(k, trimmed)}
				cur.next = next.key
				cur = next
				doc.sections = append(doc.sections, cur)
				continue
			case trimmed == "":
				if len(cur.entries) == 0 {
					cur.lead += line
				} else {
					cur.trailer += line
				}
				continue
			}
			if cur.trailer != "" {
				// A blank line between two entries belongs to the entries, not the end.
				cur.entries[len(cur.entries)-1].raw += cur.trailer
				cur.trailer = ""
			}
			if m := keyRe.FindStringSubmatch(trimmed); m != nil {
				cur.entries = append(cur.entries, entry{key: strings.TrimSpace(m[1]), raw: line})
			} else {
				raw++
				cur.entries = append(cur.entries, entry{key: fmt.Sprintf("raw:%d:%s", raw, trimmed), raw: line})
				if strings.HasPrefix(trimmed, ";") {
					continue // a comment's brackets and quotes are prose, not structure
				}
			}
		} else {
			if len(cur.entries) == 0 {
				return nil, fmt.Errorf("line %d continues a value no entry started", i+1)
			}
			cur.entries[len(cur.entries)-1].raw += line
		}
		depth, inString = scan(trimmed, depth, inString)
		if depth < 0 {
			return nil, fmt.Errorf("line %d closes a bracket that was never opened", i+1)
		}
	}
	if depth != 0 || inString {
		return nil, fmt.Errorf("file ends inside a value")
	}
	return doc, nil
}

// scan advances bracket depth and string state across one line.
func scan(line string, depth int, inString bool) (int, bool) {
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inString {
			switch c {
			case '\\':
				i++
			case '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		}
	}
	return depth, inString
}

// render writes the document back, ending the file with `ending` (the blank
// lines that closed ours). A section keeps the spacing it had in its source when
// it still sits before the same neighbour, so an untouched file comes back byte
// for byte. Where a merge put two sections side by side that never were, the
// spacing follows Godot's own writer: consecutive ext_resource, connection and
// editable lines sit together, and any other pair is separated by one blank line.
func (d *document) render(ending string) string {
	var b strings.Builder
	for i, s := range d.sections {
		if s.header != "" {
			b.WriteString(s.header)
			b.WriteString("\n")
		}
		if i == len(d.sections)-1 {
			b.WriteString(s.lead)
			for _, e := range s.entries {
				b.WriteString(e.raw)
			}
			break
		}
		next := d.sections[i+1]
		if d.kind == kindResource && s.next != next.key && tight(s, next) {
			continue
		}
		b.WriteString(s.lead)
		for _, e := range s.entries {
			b.WriteString(e.raw)
		}
		gap := s.trailer
		if len(s.entries) == 0 {
			gap = s.lead
		}
		switch {
		case s.next == next.key:
			b.WriteString(s.trailer) // the lead, when there are no entries, is already written
		case s.header == "" && len(s.entries) == 0:
		case gap != "":
			b.WriteString(s.trailer)
		default:
			b.WriteString("\n")
		}
	}
	out := strings.TrimRight(b.String(), "\n") + "\n"
	return out + ending
}

// tight reports whether Godot writes these two one-line sections on adjacent lines.
func tight(s, next *section) bool {
	tag := headerTag(s.header)
	if tag != headerTag(next.header) || len(s.entries) > 0 || strings.TrimSpace(s.lead) != "" {
		return false
	}
	return tag == "ext_resource" || tag == "connection" || tag == "editable"
}

// ending is the run of blank lines a document closes with, after its last line.
func (d *document) ending() string {
	if len(d.sections) == 0 {
		return ""
	}
	last := d.sections[len(d.sections)-1]
	if len(last.entries) == 0 {
		return last.lead
	}
	return last.trailer
}

func (d *document) find(key string) *section {
	for _, s := range d.sections {
		if s.key == key {
			return s
		}
	}
	return nil
}
