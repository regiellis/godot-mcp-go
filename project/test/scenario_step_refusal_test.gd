extends RefCounted

## test.run_scenario's step preflight refuses an unknown step key or step type in
## the router's unknown-param shape (unknown_params, a did-you-mean hint,
## declared_params), one layer below the router. Run: swallowtail test.

var _cmd: Node = load("res://addons/swallowtail/commands/test_commands.gd").new()


func _refuse(steps: Array, i: int) -> Dictionary:
	return _cmd._step_refusal(i, steps[i], _cmd._step_errors(steps[i]))


func test_unknown_step_key_gets_the_router_shape(t) -> void:
	var steps := [{"type": "wait", "seconds": 0}, {"type": "input", "action": "ui_accept", "presed": false}]
	t.eq(_cmd._step_errors(steps[0]), [], "a valid step has no problems")
	var err: Dictionary = _refuse(steps, 1)["error"]
	t.eq(err["code"], -32602, "invalid params")
	t.ok(str(err["message"]).contains("step 1"), "message names the step: %s" % err["message"])
	t.ok(str(err["message"]).begins_with("Unknown param(s) for test.run_scenario"), "router wording: %s" % err["message"])
	var data: Dictionary = err["data"]
	t.eq(data["unknown_params"], ["presed"], "unknown_params")
	t.ok(str(data["unknown_params_hint"]).contains("Did you mean 'pressed'?"), "did-you-mean: %s" % data["unknown_params_hint"])
	t.ok("pressed" in data["declared_params"] and "keycode" in data["declared_params"], "declared_params is the input type's key set")
	t.eq(data["step"], 1, "zero-based step")
	t.eq(data["step_type"], "input", "step_type")
	t.ok(not (data["problems"] as Array).is_empty(), "problems kept for older callers")


func test_screenshot_half_res_typo_is_refused(t) -> void:
	var data: Dictionary = _refuse([{"type": "screenshot", "save_path": "user://x.png", "half_res": true}], 0)["error"]["data"]
	t.eq(data["unknown_params"], ["half_res"], "the year-long silent no-op is a refusal")
	t.ok(str(data["unknown_params_hint"]).contains("'half_resolution'"), "points at the real key")


func test_unknown_step_type_names_the_closest_type(t) -> void:
	var err: Dictionary = _refuse([{"type": "screenshoot"}], 0)["error"]
	t.eq(err["code"], -32602, "invalid params")
	t.eq(err["data"]["unknown_step_type"], "screenshoot", "unknown_step_type")
	t.ok(str(err["data"]["unknown_step_type_hint"]).contains("Did you mean 'screenshot'?"), "did-you-mean: %s" % err["data"]["unknown_step_type_hint"])
	t.eq(err["data"]["declared_step_types"], ["input", "wait", "assert", "screenshot"], "declared_step_types")


func test_a_key_of_the_other_form_keeps_the_problem_wording(t) -> void:
	# keycode is an input key, just not beside action: not unknown, still invalid.
	var err: Dictionary = _refuse([{"type": "input", "action": "ui_accept", "keycode": "A"}], 0)["error"]
	t.eq(err["code"], -32602, "invalid params")
	t.ok(str(err["message"]).begins_with("Invalid scenario step 0"), "problem wording: %s" % err["message"])
	t.ok(not err["data"].has("unknown_params"), "not reported as unknown")


func test_every_table_form_passes_preflight(t) -> void:
	for step in [
		{"type": "input", "action": "a", "pressed": true, "strength": 0.5, "auto_release": false, "frame_delay": 2, "consume_timeout": 1.0},
		{"type": "input", "keycode": "KEY_A", "pressed": false, "shift": true, "ctrl": false, "alt": false, "frame_delay": 1, "consume_timeout": 0.5},
		{"type": "wait", "seconds": 0.1},
		{"type": "wait", "node_path": "Player", "timeout": 2.0, "poll_frames": 3},
		{"type": "assert", "text": "Score", "partial": false},
		{"type": "assert", "node_path": "Player", "property": "visible", "expected": true, "operator": "eq"},
		{"type": "screenshot", "save_path": "user://shot.png", "half_resolution": true},
	]:
		t.eq(_cmd._step_errors(step), [], "accepted: %s" % str(step))
