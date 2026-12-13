extends RefCounted
## Named-key resolution shared by input_map_commands (the editor, writing
## project.godot), input_commands and test_commands (the editor, before the
## one-way input hop), game_server (the direct channel, before injection),
## game_inspector (runtime.replay) and game_input (the running game, injecting
## events). Static only, so either process can preload it, and it must parse at
## the 4.3 floor.

## Accept the documented "KEY_SPACE" constant spelling and the "Space" display
## name alike. @GlobalScope is not a ClassDB class, so asking ClassDB for a KEY_*
## constant logs `core_bind.cpp - Condition "!found"` on every call and returns 0.
## OS.find_keycode_from_string matches display names case-insensitively; the
## constant spelling differs only by the prefix and, for keypad keys, by
## underscores where the display name has spaces (KEY_KP_ENTER is "Kp Enter").
## An empty or unknown name is KEY_NONE: callers that can still answer check the
## name with resolve() first, because KEY_NONE injected or saved is a key nothing
## ever presses.
static func keycode(key_name: String) -> int:
	if key_name.is_empty():
		return KEY_NONE
	if key_name.begins_with("KEY_"):
		key_name = key_name.substr(4).replace("_", " ")
	return OS.find_keycode_from_string(key_name)


## The one validation rule for a caller-supplied key name. Returns
## {"ok": true, "keycode": int} or {"ok": false, "message": String, "data": {...}},
## the message naming the key and `field`, with a did-you-mean hint by the
## router's rule (String.similarity, best match at 0.4 or above).
##
## Unknown means the key part resolves to KEY_NONE. find_keycode_from_string also
## reads "Ctrl+A" style modifiers and returns their mask bits even when the key
## after them is unknown ("Ctrl+Spcae" is KEY_MASK_CTRL alone), so only the
## KEY_CODE_MASK bits count. An empty name is refused too: every caller that
## allows an unset key (input_map's keycode beside a physical_keycode) skips the
## check for an empty field itself.
static func resolve(key_name: String, field: String = "keycode") -> Dictionary:
	var code := keycode(key_name)
	if (code & KEY_CODE_MASK) != KEY_NONE:
		return {"ok": true, "keycode": code}
	var data := {"field": field, "key": key_name}
	if key_name.strip_edges().is_empty():
		return {"ok": false, "message": "Empty key name for %s" % field, "data": data}
	var guess := closest_name(key_name)
	var message := "Unknown key name '%s' for %s" % [key_name, field]
	if not guess.is_empty():
		data["suggestion"] = guess
		message += ". Did you mean '%s'?" % guess
	else:
		message += " (use a display name such as 'Space' or a KEY_* constant such as 'KEY_SPACE')"
	return {"ok": false, "message": message, "data": data}


## The display name closest to `key_name` by String.similarity, compared
## case-insensitively and with any KEY_ prefix and modifiers removed, or "" when
## nothing scores 0.4.
static func closest_name(key_name: String) -> String:
	var word := key_name
	if word.contains("+"):
		word = word.get_slice("+", word.get_slice_count("+") - 1)
	if word.begins_with("KEY_"):
		word = word.substr(4).replace("_", " ")
	word = word.to_lower()
	var best := ""
	var best_score := 0.0
	for candidate: String in names():
		var score := word.similarity(candidate.to_lower())
		if score > best_score:
			best_score = score
			best = candidate
	return best if best_score >= 0.4 else ""


static var _names := PackedStringArray()


## Every display name the running engine both prints and reads back: the
## printable range plus the KEY_SPECIAL block, kept where the name round-trips.
## Built once, on the first refusal, from the engine's own table, so a key a
## newer engine adds is a valid suggestion with no list to maintain here (about
## 190 names on 4.7). get_keycode_string falls back to String::chr for a code the
## table lacks, and in the KEY_SPECIAL block that is past U+10FFFF, so each gap
## prints a "Unicode parsing error" line (about 150 of them on 4.7.3): error
## printing is off for this one synchronous walk and restored to what it was.
static func names() -> PackedStringArray:
	if _names.is_empty():
		var printing := Engine.print_error_messages
		Engine.print_error_messages = false
		for span: Array in [[KEY_SPACE, 256], [KEY_SPECIAL + 1, KEY_SPECIAL + 256]]:
			for code in range(span[0], span[1]):
				var display := OS.get_keycode_string(code)
				if not display.is_empty() and OS.find_keycode_from_string(display) == code:
					_names.append(display)
		Engine.print_error_messages = printing
	return _names
