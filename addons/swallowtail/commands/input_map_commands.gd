@tool
extends "res://addons/swallowtail/commands/base_command.gd"

const KeyNames := preload("res://addons/swallowtail/utils/key_names.gd")


func get_commands() -> Dictionary:
	return {
		"input_map.get_actions": _get_actions,
		"input_map.set_action": _set_action,
	}


## List the PROJECT's input actions.
##
## Read from ProjectSettings, not from the InputMap singleton. This runs in the
## EDITOR process, whose InputMap holds the editor's own bindings (ui_* plus
## spatial_editor/*, canvas_item_editor/*, ...) and NOT the game's, so the
## command used to answer with editor shortcuts and could not see `jump` or
## `beam_left` at all, while input_map.set_action (which writes ProjectSettings)
## persisted them correctly. project.godot is where the actions actually live,
## and it is what the running game loads.
func _get_actions(params: Dictionary) -> Dictionary:
	var filter := optional_string(params, "filter", "")
	var include_builtin := optional_bool(params, "include_builtin", false)

	var actions: Dictionary = {}
	var source := "project_settings"
	var settings_seen := 0
	for prop in ProjectSettings.get_property_list():
		var setting := String(prop["name"])
		if not setting.begins_with("input/"):
			continue
		settings_seen += 1
		var action_str := setting.substr(6)  # keeps any ".<feature>" override suffix
		if action_str.is_empty():
			continue
		if not include_builtin and action_str.begins_with("ui_"):
			continue
		if not filter.is_empty() and not action_str.contains(filter):
			continue
		var value: Variant = ProjectSettings.get_setting(setting)
		if not value is Dictionary:
			continue
		var events: Array = []
		for event: Variant in (value as Dictionary).get("events", []):
			if event is InputEvent:
				events.append(_serialize_event(event))
		actions[action_str] = {
			"deadzone": float((value as Dictionary).get("deadzone", 0.5)),
			"events": events,
		}

	# Nothing under input/ AT ALL (not merely nothing matching the filter): fall
	# back to the process InputMap rather than claiming the project has no actions.
	if settings_seen == 0:
		source = "input_map"
		for action: StringName in InputMap.get_actions():
			var action_str := String(action)
			if not include_builtin and action_str.begins_with("ui_"):
				continue
			if not filter.is_empty() and not action_str.contains(filter):
				continue
			var events: Array = []
			for event: InputEvent in InputMap.action_get_events(action):
				events.append(_serialize_event(event))
			actions[action_str] = {
				"deadzone": InputMap.action_get_deadzone(action),
				"events": events,
			}

	return success({"actions": actions, "count": actions.size(), "source": source})


func _set_action(params: Dictionary) -> Dictionary:
	var r := require_string(params, "action")
	if r[1] != null:
		return r[1]
	var action_name: String = r[0]

	if not params.has("events") or not params["events"] is Array:
		return error_invalid_params("'events' array is required")
	var event_defs: Array = params["events"]

	var deadzone := float(params.get("deadzone", 0.5))

	# Every key name is checked before anything is written, so one typo refuses
	# the whole call rather than saving the other events beside a keycode 0.
	for i in event_defs.size():
		if event_defs[i] is Dictionary:
			var bad_key := _key_event_error(event_defs[i], i)
			if not bad_key.is_empty():
				return bad_key

	var events: Array[InputEvent] = []
	for event_def in event_defs:
		if not event_def is Dictionary:
			continue
		var event := _parse_event(event_def)
		if event != null:
			events.append(event)

	ProjectSettings.set_setting("input/" + action_name, {"deadzone": deadzone, "events": events})
	var err := ProjectSettings.save()
	if err != OK:
		return error_internal("Failed to save project settings: %s" % error_string(err))

	if not InputMap.has_action(action_name):
		InputMap.add_action(action_name, deadzone)
	else:
		InputMap.action_set_deadzone(action_name, deadzone)
		InputMap.action_erase_events(action_name)
	for event in events:
		InputMap.action_add_event(action_name, event)

	return success({
		"action": action_name,
		"deadzone": deadzone,
		"events_count": events.size(),
		"saved": true,
	})


func _serialize_event(event: InputEvent) -> Dictionary:
	if event is InputEventKey:
		var ke := event as InputEventKey
		var info := {
			"type": "key",
			"keycode": OS.get_keycode_string(ke.keycode) if ke.keycode != KEY_NONE else "",
			"physical_keycode": OS.get_keycode_string(ke.physical_keycode) if ke.physical_keycode != KEY_NONE else "",
		}
		if ke.ctrl_pressed: info["ctrl"] = true
		if ke.shift_pressed: info["shift"] = true
		if ke.alt_pressed: info["alt"] = true
		if ke.meta_pressed: info["meta"] = true
		return info
	if event is InputEventMouseButton:
		return {"type": "mouse_button", "button_index": (event as InputEventMouseButton).button_index}
	if event is InputEventJoypadButton:
		return {"type": "joypad_button", "button_index": (event as InputEventJoypadButton).button_index}
	if event is InputEventJoypadMotion:
		var jm := event as InputEventJoypadMotion
		return {"type": "joypad_motion", "axis": jm.axis, "axis_value": jm.axis_value}
	return {"type": event.get_class()}


## Accept both "KEY_SPACE" (GlobalScope constant) and "Space" (display name),
## through the lookup game_input uses (utils/key_names.gd).
func _keycode(s: String) -> int:
	return KeyNames.keycode(s)


## The -32602 refusal for key event `i` of input_map.set_action, or {}. keycode
## and physical_keycode are each optional, since an empty one is how a binding
## names only the other (the editor saves a physical-key binding with keycode 0),
## but a name that is given must resolve, and at least one must be given: a key
## event with neither is saved as a binding no key ever triggers.
func _key_event_error(def: Dictionary, i: int) -> Dictionary:
	if String(def.get("type", "")) != "key":
		return {}
	var given := 0
	for field in ["keycode", "physical_keycode"]:
		var key_name := str(def.get(field, ""))
		if key_name.is_empty():
			continue
		given += 1
		var check := KeyNames.resolve(key_name, field)
		if not check["ok"]:
			var data: Dictionary = check["data"]
			data["event"] = i
			return error(-32602, "events[%d]: %s" % [i, check["message"]], data)
	if given == 0:
		return error(-32602, "events[%d]: a key event needs keycode or physical_keycode" % i, {"event": i})
	return {}


func _parse_event(def: Dictionary) -> InputEvent:
	match String(def.get("type", "")):
		"key":
			var event := InputEventKey.new()
			event.keycode = _keycode(def.get("keycode", ""))
			event.physical_keycode = _keycode(def.get("physical_keycode", ""))
			event.ctrl_pressed = def.get("ctrl", false)
			event.shift_pressed = def.get("shift", false)
			event.alt_pressed = def.get("alt", false)
			event.meta_pressed = def.get("meta", false)
			return event
		"mouse_button":
			var event := InputEventMouseButton.new()
			event.button_index = int(def.get("button_index", 1))
			return event
		"joypad_button":
			var event := InputEventJoypadButton.new()
			event.button_index = int(def.get("button_index", 0))
			return event
		"joypad_motion":
			var event := InputEventJoypadMotion.new()
			event.axis = int(def.get("axis", 0))
			event.axis_value = float(def.get("axis_value", 1.0))
			return event
	return null


func get_command_docs() -> Dictionary:
	return {
		"input_map.get_actions": {
			"description": "List the PROJECT's input actions (from ProjectSettings 'input/*', where project.godot keeps them and where the running game reads them, NOT the editor process's own InputMap, which only holds editor shortcuts) with their deadzone and serialized events. Skips built-in ui_* actions unless --include-builtin, and narrows to names containing --filter. The result reports which source answered.",
			"params": [
				doc_param("filter", "String", false, "Only actions whose name contains this substring."),
				doc_param("include_builtin", "bool", false, "Include the engine's ui_* actions (default false)."),
			],
		},
		"input_map.set_action": {
			"description": "Create or overwrite an input action's events and deadzone, persisted to project.godot. Replaces the action's existing events. Keys accept both 'KEY_SPACE' and 'Space' forms; an unknown key name, or a key event with neither keycode nor physical_keycode, refuses the whole call with -32602 (with a did-you-mean) and saves nothing.",
			"params": [
				doc_param("action", "String", true, "Action name to create or overwrite (e.g. 'jump')."),
				doc_param("events", "Array", true, "JSON array of event objects. Each has 'type' (key, mouse_button, joypad_button, or joypad_motion) plus fields: key uses keycode/physical_keycode (and ctrl/shift/alt/meta); mouse_button and joypad_button use button_index; joypad_motion uses axis and axis_value."),
				doc_param("deadzone", "float", false, "Analog deadzone for the action (default 0.5)."),
			],
		},
	}
