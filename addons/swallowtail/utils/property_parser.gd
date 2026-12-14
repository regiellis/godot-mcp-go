@tool
extends RefCounted

## Converts loosely-typed wire values (usually strings from the CLI) into Godot
## types, and serializes Godot types back into JSON-safe values. Strings like
## "Vector2(10, 20)", "#ff0000", "true" are recognized.

## Parse `value` toward `target_type` (the type of the property being set).
## TYPE_NIL means "infer from the string".
static func parse_value(value: Variant, target_type: int = TYPE_NIL) -> Variant:
	if value == null:
		return null
	value = _unquote_json_string(value)
	if target_type == TYPE_NIL:
		return _auto_parse(value)

	match target_type:
		TYPE_BOOL:
			if value is bool: return value
			if value is String: return (value as String).to_lower() in ["true", "1", "yes"]
			return bool(value)
		TYPE_INT:
			return int(value)
		TYPE_FLOAT:
			return float(value)
		TYPE_STRING, TYPE_STRING_NAME:
			return str(value)
		TYPE_VECTOR2:
			return _vec(value, 2)
		TYPE_VECTOR2I:
			var v: Vector2 = _vec(value, 2)
			return Vector2i(int(v.x), int(v.y))
		TYPE_VECTOR3:
			return _vec3(value)
		TYPE_VECTOR3I:
			var v: Vector3 = _vec3(value)
			return Vector3i(int(v.x), int(v.y), int(v.z))
		TYPE_RECT2:
			return _rect2(value)
		TYPE_COLOR:
			return _color(value)
		TYPE_NODE_PATH:
			return NodePath(str(value))
		TYPE_ARRAY:
			return value if value is Array else [value]
		TYPE_DICTIONARY:
			return value if value is Dictionary else {}
		TYPE_PACKED_VECTOR2_ARRAY:
			var v2out := PackedVector2Array()
			for item in _as_array(value):
				v2out.append(_vec(item, 2))
			return v2out
		TYPE_PACKED_VECTOR3_ARRAY:
			var v3out := PackedVector3Array()
			for item in _as_array(value):
				v3out.append(_vec3(item))
			return v3out
		TYPE_PACKED_COLOR_ARRAY:
			var cout := PackedColorArray()
			for item in _as_array(value):
				cout.append(_color(item))
			return cout
		TYPE_PACKED_FLOAT32_ARRAY, TYPE_PACKED_FLOAT64_ARRAY:
			var fout: Array[float] = []
			for item in _as_array(value):
				fout.append(float(item))
			return PackedFloat64Array(fout) if target_type == TYPE_PACKED_FLOAT64_ARRAY else PackedFloat32Array(fout)
		TYPE_PACKED_INT32_ARRAY, TYPE_PACKED_INT64_ARRAY:
			var iout: Array[int] = []
			for item in _as_array(value):
				iout.append(int(item))
			return PackedInt64Array(iout) if target_type == TYPE_PACKED_INT64_ARRAY else PackedInt32Array(iout)
		TYPE_PACKED_STRING_ARRAY:
			var sout := PackedStringArray()
			for item in _as_array(value):
				sout.append(str(item))
			return sout
		_:
			return value


static func _as_array(value: Variant) -> Array:
	return value if value is Array else [value]


## A JSON string literal ("abc") reaches here with its quotes, because the CLI
## parses a value as JSON only when it opens with [ or {. Params documented as
## JSON mean the string inside: keeping the quotes once wrote
## NodePath("\"../Child/Target\"") and reported success.
static func _unquote_json_string(value: Variant) -> Variant:
	if not value is String:
		return value
	var s: String = value
	if s.length() < 2 or not s.begins_with("\"") or not s.ends_with("\""):
		return value
	var json := JSON.new()
	if json.parse(s) == OK and json.data is String:
		return json.data
	return value


static func _auto_parse(value: Variant) -> Variant:
	if not value is String:
		return value
	var s: String = value
	if s == "true": return true
	if s == "false": return false
	if s.is_valid_int(): return s.to_int()
	if s.is_valid_float(): return s.to_float()
	if s.begins_with("Vector2(") or s.begins_with("Vector2i("): return _vec(s, 2)
	if s.begins_with("Vector3(") or s.begins_with("Vector3i("): return _vec3(s)
	if s.begins_with("Rect2("): return _rect2(s)
	if s.begins_with("Color(") or s.begins_with("#"): return _color(s)
	return s


static func _numbers(s: String) -> PackedFloat64Array:
	var cleaned := s
	for prefix in ["Vector4i(", "Vector4(", "Vector3i(", "Vector3(", "Vector2i(", "Vector2(", "Rect2i(", "Rect2(", "Color(", "Quaternion(", "(", "["]:
		if cleaned.begins_with(prefix):
			cleaned = cleaned.substr(prefix.length())
			break
	# Trim both bracket styles: a JSON array reached this path as "[28, 28]", and
	# leaving the '[' made "[28".to_float() == 0.0, i.e. Vector2(0, 28).
	cleaned = cleaned.trim_suffix(")").trim_suffix("]").strip_edges()
	var out: PackedFloat64Array = []
	for part in cleaned.split(",", false):
		out.append(part.strip_edges().to_float())
	return out


## Arrays are handled element-wise, never stringified: `str([28, 28])` is
## "[28, 28]", which the number scanner used to read as (0, 28).
static func _vec(value: Variant, _dim: int) -> Vector2:
	if value is Vector2: return value
	if value is Vector2i: return Vector2(value)
	if value is Array:
		var a: Array = value
		return Vector2(float(a[0]), float(a[1])) if a.size() >= 2 else Vector2.ZERO
	if value is Dictionary:
		return Vector2(float(value.get("x", 0)), float(value.get("y", 0)))
	var n := _numbers(str(value))
	return Vector2(n[0], n[1]) if n.size() >= 2 else Vector2.ZERO


static func _vec3(value: Variant) -> Vector3:
	if value is Vector3: return value
	if value is Vector3i: return Vector3(value)
	if value is Array:
		var a: Array = value
		return Vector3(float(a[0]), float(a[1]), float(a[2])) if a.size() >= 3 else Vector3.ZERO
	if value is Dictionary:
		return Vector3(float(value.get("x", 0)), float(value.get("y", 0)), float(value.get("z", 0)))
	var n := _numbers(str(value))
	return Vector3(n[0], n[1], n[2]) if n.size() >= 3 else Vector3.ZERO


static func _rect2(value: Variant) -> Rect2:
	if value is Rect2: return value
	if value is Array:
		var a: Array = value
		return Rect2(float(a[0]), float(a[1]), float(a[2]), float(a[3])) if a.size() >= 4 else Rect2()
	var n := _numbers(str(value))
	return Rect2(n[0], n[1], n[2], n[3]) if n.size() >= 4 else Rect2()


static func _color(value: Variant) -> Color:
	if value is Color: return value
	if value is Array:
		var a: Array = value
		if a.size() >= 4: return Color(float(a[0]), float(a[1]), float(a[2]), float(a[3]))
		if a.size() >= 3: return Color(float(a[0]), float(a[1]), float(a[2]))
		return Color.WHITE
	if value is Dictionary:
		return Color(float(value.get("r", 0)), float(value.get("g", 0)), float(value.get("b", 0)), float(value.get("a", 1)))
	var s := str(value)
	if s.begins_with("#"): return Color.html(s)
	if s.begins_with("Color("):
		var n := _numbers(s)
		if n.size() == 4: return Color(n[0], n[1], n[2], n[3])
		if n.size() == 3: return Color(n[0], n[1], n[2])
	if Color.html_is_valid(s): return Color.html(s)
	return Color.WHITE


## Resolve the DECLARED type of `property` on `obj`, which is what a value has to
## coerce to. Callers used to pass `typeof(obj.get(prop))`, which reads the CURRENT
## value and lies twice: a null Resource property reports TYPE_NIL (so a res:// path
## was passed through as a String and silently rejected on assign), and a property
## already holding Vector2(0,0) is indistinguishable from one holding an int.
## Returns {found, type, class_name}; class_name is set for Object properties.
## The method entry from an object's own method list, or {} when absent.
static func method_info(obj: Object, method: String) -> Dictionary:
	if obj == null:
		return {}
	for m: Dictionary in obj.get_method_list():
		if String(m["name"]) == method:
			return m
	return {}


## Coerce positional arguments toward a method's declared parameter types.
## Returns {ok, args, reason}.
##
## Shared by node.call (editor) and the inspector's call_node_method (game), which
## must agree: a caller sends JSON either way, so "Vector3(1,2,3)" arrives as a
## String and would be passed straight through as one. A TYPE_NIL parameter is an
## untyped Variant and takes its value unchanged.
static func coerce_call_args(info: Dictionary, raw: Array, method: String) -> Dictionary:
	var expected: Array = info.get("args", [])
	var defaults: Array = info.get("default_args", [])
	var required := expected.size() - defaults.size()
	if raw.size() < required or raw.size() > expected.size():
		var shape := "%d" % expected.size() if defaults.is_empty() else "%d-%d" % [required, expected.size()]
		return {
			"ok": false,
			"args": [],
			"reason": "%s() takes %s argument(s), got %d" % [method, shape, raw.size()],
		}

	var out: Array = []
	for i in range(raw.size()):
		var want: Dictionary = expected[i]
		var want_type := int(want["type"])
		if want_type == TYPE_NIL:
			out.append(raw[i])
			continue
		var parsed := parse_checked(raw[i], want_type, String(want.get("class_name", "")))
		if not parsed["ok"]:
			return {
				"ok": false,
				"args": [],
				"reason": "argument %d ('%s'): %s" % [i + 1, want["name"], parsed["reason"]],
			}
		out.append(parsed["value"])
	return {"ok": true, "args": out, "reason": ""}


## True when `obj`'s script is `s` or extends it.
static func _script_matches(s: Script, obj: Object) -> bool:
	var cur: Script = obj.get_script()
	while cur != null:
		if cur == s:
			return true
		cur = cur.get_base_script()
	return false


## Build a PROPERLY TYPED copy of `current` (the typed Array read from the target
## property) holding `raw`'s elements. Object.set() with an untyped Array on an
## Array[X] property either gets refused by the engine or stores a value the
## serializer drops, and neither is visible to the caller: the 2026-08-19 gate
## build saw resource.create list `planets` under properties_set while the saved
## file held []. Elements coerce toward the array's element type: an Object
## passes a class or script check, a res:// or uid:// String is loaded, a
## Dictionary instantiates the element class and applies its keys strictly
## (nested typed arrays recurse), and scalars go through parse_checked. Any
## element that cannot be carried refuses the WHOLE array, naming its index.
static func build_typed_array(current: Array, raw: Variant) -> Dictionary:
	var out := current.duplicate()
	out.clear()
	var items: Array = raw if raw is Array else [raw]
	var elem_type := current.get_typed_builtin()
	var elem_class := String(current.get_typed_class_name())
	var elem_script: Variant = current.get_typed_script()
	for i in items.size():
		var item: Variant = items[i]
		var value: Variant = null
		if elem_type == TYPE_OBJECT:
			if item is Object:
				value = item
			elif item is String and (String(item).begins_with("res://") or String(item).begins_with("uid://")):
				value = load(item)
				if value == null:
					return {"ok": false, "value": null, "reason": "element %d: could not load '%s'" % [i, item]}
			elif item is Dictionary:
				var inst: Object = null
				if elem_script is Script:
					inst = (elem_script as Script).new()
				elif not elem_class.is_empty() and ClassDB.can_instantiate(elem_class):
					inst = ClassDB.instantiate(elem_class)
				if inst == null:
					var label := elem_class if not elem_class.is_empty() else "the element type"
					return {"ok": false, "value": null, "reason": "element %d: cannot instantiate %s from a Dictionary" % [i, label]}
				for k in item:
					var pname := String(k)
					if not pname in inst:
						return {"ok": false, "value": null, "reason": "element %d: %s has no property '%s'" % [i, inst.get_class(), pname]}
					var decl := declared_type(inst, pname)
					var ptype: int = int(decl["type"]) if decl["found"] else typeof(inst.get(pname))
					var pcurrent: Variant = inst.get(pname)
					if ptype == TYPE_ARRAY and pcurrent is Array and (pcurrent as Array).is_typed():
						var nested := build_typed_array(pcurrent, item[k])
						if not bool(nested["ok"]):
							return {"ok": false, "value": null, "reason": "element %d.%s: %s" % [i, pname, String(nested["reason"])]}
						inst.set(pname, nested["value"])
						continue
					var pres := parse_checked(item[k], ptype, String(decl["class_name"]))
					if not bool(pres["ok"]):
						return {"ok": false, "value": null, "reason": "element %d.%s: %s" % [i, pname, String(pres["reason"])]}
					inst.set(pname, pres["value"])
				value = inst
			else:
				var want := elem_class if not elem_class.is_empty() else "Object"
				return {"ok": false, "value": null, "reason": "element %d: cannot make %s from %s" % [i, want, type_string(typeof(item))]}
			if elem_script is Script and not _script_matches(elem_script, value):
				return {"ok": false, "value": null, "reason": "element %d: expected the array's element script class, got %s" % [i, (value as Object).get_class()]}
			if elem_script == null and not elem_class.is_empty() and not (value as Object).is_class(elem_class):
				return {"ok": false, "value": null, "reason": "element %d: expected %s, got %s" % [i, elem_class, (value as Object).get_class()]}
		else:
			var sres := parse_checked(item, elem_type, "")
			if not bool(sres["ok"]):
				return {"ok": false, "value": null, "reason": "element %d: %s" % [i, String(sres["reason"])]}
			value = sres["value"]
		out.append(value)
	return {"ok": true, "value": out, "reason": ""}


static func declared_type(obj: Object, property: String) -> Dictionary:
	if obj == null:
		return {"found": false, "type": TYPE_NIL, "class_name": ""}
	for p in obj.get_property_list():
		if String(p.get("name", "")) != property:
			continue
		var cls := String(p.get("class_name", ""))
		if cls.is_empty():
			cls = String(p.get("hint_string", ""))
		return {"found": true, "type": int(p.get("type", TYPE_NIL)), "class_name": cls}
	return {"found": false, "type": TYPE_NIL, "class_name": ""}


## Why the object will not take `value` for an enum property, or "". An engine
## enum setter rejects an index outside its range with an Output line and keeps
## the old value, so the write reads as done. The hint alone cannot decide (some
## properties take values their list leaves out), so a value outside the list is
## tried and put back, and only one the object did not keep is refused. Call it
## before the undo action opens.
static func enum_refusal(obj: Object, property: String, value: Variant) -> String:
	if typeof(value) != TYPE_INT:
		return ""
	for p in obj.get_property_list():
		if String(p.get("name", "")) != property:
			continue
		if int(p.get("type", TYPE_NIL)) != TYPE_INT or int(p.get("hint", 0)) != PROPERTY_HINT_ENUM:
			return ""
		var allowed := PackedStringArray()
		var next := 0
		for item in String(p.get("hint_string", "")).split(",", false):
			var at := item.rfind(":")
			if at > 0 and item.substr(at + 1).strip_edges().is_valid_int():
				next = item.substr(at + 1).strip_edges().to_int()
				item = item.substr(0, at)
			if next == int(value):
				return ""
			allowed.append("%d (%s)" % [next, item.strip_edges()])
			next += 1
		if allowed.is_empty():
			return ""
		var before: Variant = obj.get(property)
		# The setter's own error line would sit in editor.errors or runtime.errors
		# beside a refusal the caller already has.
		var printing := Engine.print_error_messages
		Engine.print_error_messages = false
		obj.set(property, value)
		var kept: Variant = obj.get(property)
		obj.set(property, before)
		Engine.print_error_messages = printing
		if kept == value:
			return ""
		return "%s refuses %d. Values: %s" % [obj.get_class(), value, ", ".join(allowed)]
	return ""


## Compare what a write asked for with what the object now holds. Returns {} when
## they agree, else {requested, kept, applied}: `applied` is false when the old
## value is still there. It is a report and never an error, because a setter may
## clamp, and an @export used as a button reads back unchanged by design.
static func write_difference(requested: Variant, old: Variant, kept: Variant) -> Dictionary:
	if _same_value(requested, kept):
		return {}
	return {
		"requested": serialize_value(requested),
		"kept": serialize_value(kept),
		"applied": not _same_value(old, kept),
	}


static func _same_value(a: Variant, b: Variant) -> bool:
	if a == null or b == null:
		return a == null and b == null
	if typeof(a) != typeof(b):
		# A StringName, a NodePath or a resource reference reads back in another
		# type than it was written in; text settles those, numbers compare as floats.
		if typeof(a) in [TYPE_BOOL, TYPE_INT, TYPE_FLOAT] and typeof(b) in [TYPE_BOOL, TYPE_INT, TYPE_FLOAT]:
			return is_equal_approx(float(a), float(b))
		return str(a) == str(b)
	match typeof(a):
		TYPE_FLOAT:
			# Godot stores most floats in 32 bits, so 0.1 comes back as 0.100000001.
			return a == b or is_equal_approx(a, b) or (is_nan(a) and is_nan(b))
		TYPE_VECTOR2, TYPE_VECTOR3, TYPE_VECTOR4, TYPE_COLOR, TYPE_RECT2, TYPE_AABB, \
		TYPE_QUATERNION, TYPE_BASIS, TYPE_TRANSFORM2D, TYPE_TRANSFORM3D, TYPE_PLANE:
			return a.is_equal_approx(b)
		TYPE_ARRAY, TYPE_DICTIONARY, TYPE_PACKED_FLOAT32_ARRAY, TYPE_PACKED_FLOAT64_ARRAY:
			return a.size() == b.size() # elements convert on assignment; a refused container comes back a different size
	return a == b


## Resolve a property path for a read: a plain name, a path into a held object
## (shape:size), or a component of a built-in value (position:x, modulate:a).
## Returns {ok, value, reason}. Reads only: writing a component is refused.
static func read_path(obj: Object, path: String) -> Dictionary:
	var parts := path.split(":")
	var holder: Variant = obj
	for i in parts.size():
		var at := ":".join(parts.slice(0, i + 1))
		if parts[i].is_empty():
			return {"ok": false, "value": null, "reason": "Malformed property path '%s'" % path}
		if holder is Object:
			if not parts[i] in holder:
				return {"ok": false, "value": null, "reason": "Property '%s' not found on %s" % [at, (holder as Object).get_class()]}
			holder = (holder as Object).get(parts[i])
		else:
			# get_indexed answers null for a name the value does not have, where
			# indexing it directly would stop the game at a debugger break.
			var parent_type := type_string(typeof(holder))
			holder = obj.get_indexed(NodePath(at))
			if holder == null:
				return {"ok": false, "value": null, "reason": "Property '%s' not found: %s has no '%s'" % [at, parent_type, parts[i]]}
	return {"ok": true, "value": holder, "reason": ""}


## Strict counterpart to parse_value: returns {ok, value, reason} and REFUSES a
## coercion it cannot perform, instead of substituting a zero or a default. That is
## the difference between `area_size = 34` quietly becoming Vector2(0, 0) with a
## success envelope and an error naming the literal the property wanted. Also loads
## res:// / uid:// strings into real Resource references, which a bare assignment
## drops on the floor.
##
## Use this on every write path. parse_value stays for read/convenience callers.
static func parse_checked(value: Variant, target_type: int, expected_class: String = "") -> Dictionary:
	if value == null:
		return {"ok": true, "value": null, "reason": ""}

	# Resource / Object properties: a path has to be LOADED, never assigned as text.
	if target_type == TYPE_OBJECT:
		if value is Object:
			return {"ok": true, "value": value, "reason": ""}
		var s := str(value).strip_edges()
		if s.is_empty():
			return {"ok": true, "value": null, "reason": ""}
		if s.begins_with("res://") or s.begins_with("uid://"):
			var res: Resource = ResourceLoader.load(s)
			if res == null:
				return {"ok": false, "value": null, "reason": "could not load resource '%s'" % s}
			if not expected_class.is_empty() and not _is_a(res, expected_class):
				return {"ok": false, "value": null, "reason": "'%s' is a %s but the property expects %s" % [s, res.get_class(), expected_class]}
			return {"ok": true, "value": res, "reason": ""}
		var want := expected_class if not expected_class.is_empty() else "Object"
		return {"ok": false, "value": null, "reason": "expected a res:// or uid:// path for the %s property, got '%s'" % [want, s]}

	# Packed arrays parse element-wise, and a String has to yield the WHOLE list.
	if _PACKED_ELEMENT.has(target_type):
		return _parse_packed(value, target_type)

	# Scalars: the lenient path turns text it cannot read into the type's zero
	# (float("abc") is 0.0, an unknown word is false), which set light_energy to 0
	# and hid a light inside a success envelope (found 2026-09-07). Refuse instead.
	if value is String and target_type in [TYPE_FLOAT, TYPE_INT, TYPE_BOOL]:
		var text := (value as String).strip_edges()
		match target_type:
			TYPE_FLOAT:
				if not (text.is_valid_float() or text.is_valid_int()):
					return {"ok": false, "value": null, "reason": "expected a number for a float property, got '%s'" % text}
			TYPE_INT:
				if not text.is_valid_int():
					return {"ok": false, "value": null, "reason": "expected a whole number for an int property, got '%s'" % text}
			TYPE_BOOL:
				if not (text.to_lower() in ["true", "false", "1", "0", "yes", "no"]):
					return {"ok": false, "value": null, "reason": "expected true or false for a bool property, got '%s'" % text}
	elif target_type in [TYPE_FLOAT, TYPE_INT, TYPE_BOOL] and not (value is bool or value is int or value is float):
		return {"ok": false, "value": null, "reason": "expected a %s, got %s" % [_type_label(target_type), type_string(typeof(value))]}

	# Composite numeric types: the lenient path pads with zeros when the input is
	# short, which is how a scalar became Vector2(0, 0).
	var needed := _components_needed(target_type)
	if needed > 0 and not _has_components(value, target_type, needed):
		return {"ok": false, "value": null, "reason": "expected %d numbers for %s (e.g. \"%s\"), got '%s'" % [needed, _type_label(target_type), _literal_example(target_type), str(value)]}

	return {"ok": true, "value": parse_value(value, target_type), "reason": ""}


static func _is_a(res: Object, cls: String) -> bool:
	# hint_string can carry a comma list ("Texture2D,-AtlasTexture,...") or a
	# script class_name that ClassDB has never heard of; accept either.
	for part in cls.split(","):
		var want := part.strip_edges()
		if want.is_empty() or want.begins_with("-"):
			continue
		if res.is_class(want):
			return true
		if ClassDB.class_exists(want) and ClassDB.is_parent_class(res.get_class(), want):
			return true
		var scr := res.get_script()
		if scr != null and scr is Script:
			var gname := String((scr as Script).get_global_name())
			if gname == want:
				return true
	return false


## Element type per packed-array type. Membership doubles as "parse_checked reads
## this one element-wise".
const _PACKED_ELEMENT := {
	TYPE_PACKED_VECTOR2_ARRAY: TYPE_VECTOR2,
	TYPE_PACKED_VECTOR3_ARRAY: TYPE_VECTOR3,
	TYPE_PACKED_COLOR_ARRAY: TYPE_COLOR,
	TYPE_PACKED_FLOAT32_ARRAY: TYPE_FLOAT,
	TYPE_PACKED_FLOAT64_ARRAY: TYPE_FLOAT,
	TYPE_PACKED_INT32_ARRAY: TYPE_INT,
	TYPE_PACKED_INT64_ARRAY: TYPE_INT,
	TYPE_PACKED_STRING_ARRAY: TYPE_STRING,
}


## Parse a packed array completely or refuse it. A String used to fall through
## _as_array as ONE item, and the number scanner then read a single element out of
## it: `"[Vector2(0,-18),Vector2(15,10),Vector2(-15,10)]"` set a three-point polygon
## to one point and returned success. The string is now split (JSON first, then a
## bracket/paren/quote-aware scan) and every element goes through parse_checked, so
## a list either lands whole or names the element that failed.
static func _parse_packed(value: Variant, target_type: int) -> Dictionary:
	if typeof(value) == target_type:
		return {"ok": true, "value": value, "reason": ""}
	var elem_type: int = _PACKED_ELEMENT[target_type]
	var items: Array = []
	if value is Array:
		items = value
	elif value is String:
		var split := _split_literal_list(value)
		if not bool(split["ok"]):
			return {"ok": false, "value": null, "reason": "expected a list of %s for %s (e.g. %s), got '%s'" % [
				_type_label(elem_type), _type_label(target_type), _literal_example(target_type), value]}
		items = split["items"]
	else:
		items = [value]

	var out: Array = []
	for i in range(items.size()):
		var item: Variant = items[i]
		# int("banana") is 0 and float("") is 0.0, so a numeric element has to be
		# checked as text before parse_checked's permissive scalar path sees it.
		if item is String and (elem_type == TYPE_INT or elem_type == TYPE_FLOAT) \
				and not String(item).strip_edges().is_valid_float():
			return {"ok": false, "value": null, "reason": "element %d of %s: '%s' is not a number" % [i, _type_label(target_type), item]}
		var parsed := parse_checked(item, elem_type)
		if not bool(parsed["ok"]):
			return {"ok": false, "value": null, "reason": "element %d of %s: %s" % [i, _type_label(target_type), String(parsed["reason"])]}
		out.append(parsed["value"])
	return {"ok": true, "value": parse_value(out, target_type), "reason": ""}


## Split a bracketed list written as text into its elements. JSON first (the
## documented form arrives that way when it is nested inside another JSON string);
## otherwise a depth- and quote-aware scan, so a Godot literal's own commas
## (`Vector2(0, -18)`) do not split an element in half. Returns {ok, items}; an
## unbalanced or non-bracketed string is refused rather than half-read.
static func _split_literal_list(text: String) -> Dictionary:
	var s := text.strip_edges()
	var as_json: Variant = JSON.parse_string(s)
	if as_json is Array:
		return {"ok": true, "items": as_json}
	if not (s.begins_with("[") and s.ends_with("]")):
		return {"ok": false, "items": []}
	var inner := s.substr(1, s.length() - 2).strip_edges()
	if inner.is_empty():
		return {"ok": true, "items": []}

	var items: Array = []
	var current := ""
	var depth := 0
	var quote := ""
	for i in range(inner.length()):
		var ch := inner[i]
		if not quote.is_empty():
			current += ch
			if ch == quote:
				quote = ""
			continue
		match ch:
			"\"", "'":
				quote = ch
				current += ch
			"(", "[", "{":
				depth += 1
				current += ch
			")", "]", "}":
				depth -= 1
				current += ch
			",":
				if depth == 0:
					items.append(_unquote(current))
					current = ""
				else:
					current += ch
			_:
				current += ch
	if depth != 0 or not quote.is_empty():
		return {"ok": false, "items": []}
	items.append(_unquote(current))
	for item: String in items:
		if item.is_empty():
			return {"ok": false, "items": []}
	return {"ok": true, "items": items}


static func _unquote(part: String) -> String:
	var s := part.strip_edges()
	if s.length() >= 2 and (s.begins_with("\"") and s.ends_with("\"") or s.begins_with("'") and s.ends_with("'")):
		return s.substr(1, s.length() - 2)
	return s


static func _components_needed(target_type: int) -> int:
	match target_type:
		TYPE_VECTOR2, TYPE_VECTOR2I: return 2
		TYPE_VECTOR3, TYPE_VECTOR3I: return 3
		TYPE_VECTOR4, TYPE_VECTOR4I, TYPE_QUATERNION: return 4
		TYPE_RECT2, TYPE_RECT2I: return 4
		TYPE_COLOR: return 3
		_: return 0


static func _has_components(value: Variant, target_type: int, needed: int) -> bool:
	if typeof(value) == target_type:
		return true
	if value is Dictionary:
		var keys := ["x", "y", "z", "w"] if target_type != TYPE_COLOR else ["r", "g", "b"]
		var have := 0
		for k in keys:
			if (value as Dictionary).has(k):
				have += 1
		return have >= needed
	if value is Array:
		return (value as Array).size() >= needed
	if target_type == TYPE_COLOR:
		var cs := str(value).strip_edges()
		if cs.begins_with("#") or Color.html_is_valid(cs):
			return true
	return _numbers(str(value)).size() >= needed


static func _type_label(target_type: int) -> String:
	match target_type:
		TYPE_VECTOR2: return "Vector2"
		TYPE_VECTOR2I: return "Vector2i"
		TYPE_VECTOR3: return "Vector3"
		TYPE_VECTOR3I: return "Vector3i"
		TYPE_VECTOR4: return "Vector4"
		TYPE_QUATERNION: return "Quaternion"
		TYPE_RECT2: return "Rect2"
		TYPE_RECT2I: return "Rect2i"
		TYPE_COLOR: return "Color"
		TYPE_INT: return "int"
		TYPE_FLOAT: return "float"
		TYPE_STRING: return "String"
		TYPE_PACKED_VECTOR2_ARRAY: return "PackedVector2Array"
		TYPE_PACKED_VECTOR3_ARRAY: return "PackedVector3Array"
		TYPE_PACKED_COLOR_ARRAY: return "PackedColorArray"
		TYPE_PACKED_FLOAT32_ARRAY: return "PackedFloat32Array"
		TYPE_PACKED_FLOAT64_ARRAY: return "PackedFloat64Array"
		TYPE_PACKED_INT32_ARRAY: return "PackedInt32Array"
		TYPE_PACKED_INT64_ARRAY: return "PackedInt64Array"
		TYPE_PACKED_STRING_ARRAY: return "PackedStringArray"
		_: return "value"


static func _literal_example(target_type: int) -> String:
	match target_type:
		TYPE_VECTOR2, TYPE_VECTOR2I: return "Vector2(34, 34)"
		TYPE_VECTOR3, TYPE_VECTOR3I: return "Vector3(1, 2, 3)"
		TYPE_VECTOR4, TYPE_VECTOR4I, TYPE_QUATERNION: return "Vector4(0, 0, 0, 1)"
		TYPE_RECT2, TYPE_RECT2I: return "Rect2(0, 0, 10, 10)"
		TYPE_COLOR: return "Color(1, 0, 0, 1)"
		TYPE_PACKED_VECTOR2_ARRAY: return "[\"Vector2(0, -18)\", \"Vector2(15, 10)\"]"
		TYPE_PACKED_VECTOR3_ARRAY: return "[\"Vector3(0, 0, 0)\", \"Vector3(1, 0, 0)\"]"
		TYPE_PACKED_COLOR_ARRAY: return "[\"Color(1, 0, 0, 1)\", \"#00ff00\"]"
		TYPE_PACKED_FLOAT32_ARRAY, TYPE_PACKED_FLOAT64_ARRAY: return "[0.0, 1.5]"
		TYPE_PACKED_INT32_ARRAY, TYPE_PACKED_INT64_ARRAY: return "[0, 1, 2]"
		TYPE_PACKED_STRING_ARRAY: return "[\"idle\", \"run\"]"
		_: return ""


## Serialize a Variant into a JSON-safe value for the response.
static func serialize_value(value: Variant) -> Variant:
	if value == null:
		return null
	match typeof(value):
		TYPE_VECTOR2, TYPE_VECTOR2I:
			return {"x": value.x, "y": value.y}
		TYPE_VECTOR3, TYPE_VECTOR3I:
			return {"x": value.x, "y": value.y, "z": value.z}
		TYPE_RECT2, TYPE_RECT2I:
			return {"x": value.position.x, "y": value.position.y, "width": value.size.x, "height": value.size.y}
		TYPE_COLOR:
			var c: Color = value
			return {"r": c.r, "g": c.g, "b": c.b, "a": c.a, "html": "#" + c.to_html()}
		TYPE_NODE_PATH:
			return str(value)
		TYPE_OBJECT:
			if value is Resource:
				var res: Resource = value
				return {"type": res.get_class(), "path": res.resource_path}
			return str(value)
		TYPE_ARRAY, TYPE_PACKED_VECTOR2_ARRAY, TYPE_PACKED_VECTOR3_ARRAY, TYPE_PACKED_COLOR_ARRAY, \
		TYPE_PACKED_FLOAT32_ARRAY, TYPE_PACKED_FLOAT64_ARRAY, TYPE_PACKED_INT32_ARRAY, \
		TYPE_PACKED_INT64_ARRAY, TYPE_PACKED_STRING_ARRAY, TYPE_PACKED_BYTE_ARRAY:
			var arr: Array = []
			for item in value:
				arr.append(serialize_value(item))
			return arr
		TYPE_DICTIONARY:
			var d: Dictionary = {}
			for key in value:
				d[str(key)] = serialize_value(value[key])
			return d
		_:
			return value
