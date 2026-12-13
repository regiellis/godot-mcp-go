@tool
extends RefCounted

## Text-level reads of a Godot text scene or resource (.tscn/.tres), for the
## facts a loaded PackedScene no longer carries or that must be known before
## loading one. Static functions over the file text (missing_ext_resources also
## asks the disk), no editor state, so scripts/test-scene-text.gd drives them
## with no editor.
##
## Tokenizing follows the engine's own text loader (VariantParser::
## parse_tag_assign_eof): a body key is every char above 32 up to `=` (so
## whitespace inside it is dropped), or a double-quoted string when the name
## needs quoting (property_name_encode); `;` at key position starts a comment;
## strings are double-quoted with backslash escapes and may span lines, and a
## value may span lines inside ( ) [ ] { }. A line is a new statement only when
## it starts outside any string and at bracket depth zero, which is where the
## engine's writer puts every key and every [section] header.


## Every body key assigned more than once inside one section.
##
## The loader applies both assignments in order and the later one silently
## wins, so a merge that kept both sides of one property loads as one value
## with nothing reporting the other. Keys are compared exactly as the loader
## reads them, so indexed or sub-path keys (`tracks/0/path` and `tracks/1/path`,
## `metadata/a` and `metadata/b`, `surface_material_override/0`) are distinct,
## the same key in two different sections is not a repeat, and header
## attributes ([connection], [editable], [ext_resource] carry nothing else) are
## not body keys. Each entry: section, header_line, property, lines (1-based,
## every occurrence), plus `node` (path relative to the scene root, "." for the
## root) for a [node] block or `id` for a [sub_resource] block.
static func duplicate_properties(text: String) -> Array:
	var out: Array = []
	var section := {}
	var keys := {}
	var in_string := false
	var depth := 0
	var lines := text.split("\n")
	for i in lines.size():
		var line: String = lines[i]
		var pos := 0
		if not in_string and depth == 0:
			var lead := line.strip_edges(true, false)
			if lead.is_empty() or lead.begins_with(";"):
				continue
			if lead.begins_with("["):
				_flush_duplicates(section, keys, out)
				section = _parse_header(lead, i + 1)
				keys = {}
			else:
				var key := _read_key(line)
				if key["ok"]:
					var name: String = key["name"]
					if not keys.has(name):
						keys[name] = []
					keys[name].append(i + 1)
					pos = key["value_at"]
		var state := _advance(line, pos, in_string, depth)
		in_string = state[0]
		depth = state[1]
	_flush_duplicates(section, keys, out)
	return out


## Node classes named by `type="..."` on [node] headers, and whether any [node]
## header instances another scene (`instance=` / `instance_placeholder=`).
## A typeless [node] block only ever overrides a node an instanced or inherited
## scene provides, so its class is unknowable from this file's text and
## `has_instances` is the caller's cue to load the scene. Matches header lines
## by pattern, so a string spanning lines that happens to start one with
## `[node` can add a false type; callers use this as a pre-filter, where a
## false positive costs one load and nothing else.
static func node_header_summary(text: String) -> Dictionary:
	var types := {}
	var has_instances := false
	var header := RegEx.create_from_string("(?m)^[ \\t]*\\[node\\b([^\\n]*)")
	var type_attr := RegEx.create_from_string("\\btype=\"([^\"]*)\"")
	var instance_attr := RegEx.create_from_string("\\binstance(_placeholder)?=")
	for m in header.search_all(text):
		var attrs := m.get_string(1)
		var t := type_attr.search(attrs)
		if t != null:
			types[t.get_string(1)] = true
		if instance_attr.search(attrs) != null:
			has_instances = true
	return {"types": types.keys(), "has_instances": has_instances}


## True when a node class named in a scene's headers would match `type_name`
## once loaded. batch's loaded-tree match is Object.is_class, which walks the
## same registered-class hierarchy ClassDB.is_parent_class does (script
## class_names are in neither), so a scene this rejects could not have matched.
static func any_type_matches(types: Array, type_name: String) -> bool:
	for t: String in types:
		if t == type_name or (ClassDB.class_exists(t) and ClassDB.is_parent_class(t, type_name)):
			return true
	return false


## Every `[ext_resource ... path="res://..."]` in the text whose file or folder
## is not on disk, as {path, line}. Quoted spans only, so a comment mentioning
## a path cannot produce a finding.
static func missing_ext_resources(text: String) -> Array:
	var out: Array = []
	var re := RegEx.create_from_string("\\[ext_resource[^\\]]*?path=\"([^\"]+)\"")
	var lines := text.split("\n")
	for i in lines.size():
		var m := re.search(lines[i])
		if m == null:
			continue
		var target := m.get_string(1)
		if not target.begins_with("res://"):
			continue
		if FileAccess.file_exists(target) or DirAccess.dir_exists_absolute(target):
			continue
		out.append({"path": target, "line": i + 1})
	return out


static func _flush_duplicates(section: Dictionary, keys: Dictionary, out: Array) -> void:
	for name: String in keys:
		var at: Array = keys[name]
		if at.size() < 2:
			continue
		var entry := {
			"section": section.get("section", ""),
			"header_line": section.get("line", 0),
			"property": name,
			"lines": at,
		}
		if section.has("node"):
			entry["node"] = section["node"]
		if section.has("id"):
			entry["id"] = section["id"]
		out.append(entry)


## Section name plus what identifies the block: a node's path relative to the
## scene root (the convention scene.validate reports in), a sub_resource's id.
static func _parse_header(lead: String, line_no: int) -> Dictionary:
	var name_end := lead.length()
	for j in range(1, lead.length()):
		var c := lead.unicode_at(j)
		if c <= 32 or c == 93: # whitespace or ']'
			name_end = j
			break
	var section := {"section": lead.substr(1, name_end - 1), "line": line_no}
	var attrs := {}
	var re := RegEx.create_from_string("(\\w+)=\"((?:[^\"\\\\]|\\\\.)*)\"")
	for m in re.search_all(lead):
		attrs[m.get_string(1)] = m.get_string(2).c_unescape()
	if section["section"] == "node":
		var node_name: String = attrs.get("name", "")
		if not attrs.has("parent"):
			section["node"] = "."
		elif attrs["parent"] == ".":
			section["node"] = node_name
		else:
			section["node"] = String(attrs["parent"]) + "/" + node_name
	elif section["section"] == "sub_resource" and attrs.has("id"):
		section["id"] = attrs["id"]
	return section


## The key of an assignment line, as the loader reads it. `value_at` is where
## the value starts, so string and bracket tracking never sees the key.
static func _read_key(line: String) -> Dictionary:
	var start := 0
	while start < line.length() and line.unicode_at(start) <= 32:
		start += 1
	if start < line.length() and line.unicode_at(start) == 34: # quoted key
		var close := _find_unescaped_quote(line, start + 1)
		if close == -1:
			return {"ok": false}
		var eq_q := line.find("=", close + 1)
		if eq_q == -1:
			return {"ok": false}
		return {"ok": true, "name": line.substr(start + 1, close - start - 1).c_unescape(), "value_at": eq_q + 1}
	var eq := line.find("=", start)
	if eq == -1:
		return {"ok": false}
	var name := ""
	for j in range(start, eq):
		if line.unicode_at(j) > 32:
			name += line[j]
	if name.is_empty():
		return {"ok": false}
	return {"ok": true, "name": name, "value_at": eq + 1}


## Carry string and bracket state across one line from `pos`. Returns
## [in_string, depth]. Brackets inside strings never count.
static func _advance(line: String, pos: int, in_string: bool, depth: int) -> Array:
	var n := line.length()
	while pos < n:
		if in_string:
			var close := _find_unescaped_quote(line, pos)
			if close == -1:
				return [true, depth]
			in_string = false
			pos = close + 1
		else:
			var open := line.find("\"", pos)
			var seg := line.substr(pos, (n if open == -1 else open) - pos)
			depth += seg.count("(") + seg.count("[") + seg.count("{")
			depth -= seg.count(")") + seg.count("]") + seg.count("}")
			if depth < 0:
				depth = 0
			if open == -1:
				break
			in_string = true
			pos = open + 1
	return [in_string, depth]


## The next `"` at or after `from` that is not escaped by an odd run of
## backslashes, or -1.
static func _find_unescaped_quote(line: String, from: int) -> int:
	var q := line.find("\"", from)
	while q != -1:
		var slashes := 0
		var k := q - 1
		while k >= from and line.unicode_at(k) == 92:
			slashes += 1
			k -= 1
		if slashes % 2 == 0:
			return q
		q = line.find("\"", q + 1)
	return -1
