extends RefCounted
## The run side of an ad-hoc exec (editor.run_script, runtime.eval): the class a
## snippet is wrapped in, running it to its end with its awaits, and the reply.
## The error side is exec_errors.gd. Shared by both processes (the editor and
## the game), so static only, no editor API, and it must parse at the 4.3 floor.

const ExecErrors := preload("res://addons/swallowtail/utils/exec_errors.gd")

## The snippet class. run() is UNTYPED on purpose. Declared `-> void`, a
## `return <value>` was a parse error only when the compiler could type the
## value; an untyped one (a call returning Variant, a property it cannot
## resolve) compiled, and the VM dropped the value, so the reply was
## `{"output": []}` with nothing said. `-> Variant` is no better: it refuses a
## snippet with no return at all. Untyped, every shape compiles and the value
## comes back from call(), to be reported as `returned`. The warning_ignore sits
## where a blank line was, keeping the preamble length, so a project that
## escalates untyped_declaration cannot fail every exec.
const WRAPPER := "extends Node\n\nvar output: Array = []\n\nfunc emit(value: Variant) -> void:\n\toutput.append(str(value))\n@warning_ignore(\"untyped_declaration\")\nfunc run():\n%s\n"
## Lines before the body, so a reported line maps back to the caller's code as
## `line - PREAMBLE_LINES`.
const PREAMBLE_LINES := 8
## The editor's form: scripting is off in the editor, so the throwaway must be
## @tool to run there, which adds one preamble line.
const TOOL_WRAPPER := "@tool\n" + WRAPPER
const TOOL_PREAMBLE_LINES := PREAMBLE_LINES + 1


static func is_function_state(value: Variant) -> bool:
	return value is Object and is_instance_valid(value) and (value as Object).get_class() == "GDScriptFunctionState"


## Run a compiled snippet as a child of `parent` and wait for it to finish, for
## at most `await_sec` once it reaches an `await`. Returns {output, suspended},
## plus `returned` (str of the value) when run() returned something non-null.
## Await it: it is a coroutine whenever the snippet is.
static func run(parent: Node, script: Script, await_sec: float) -> Dictionary:
	var node := Node.new()
	node.set_script(script)
	parent.add_child(node)
	# A snippet that reaches an `await` returns a GDScriptFunctionState here;
	# one that ran `return <x>` returns x (see WRAPPER for why run() is untyped).
	var returned: Variant = null
	var suspended := false
	if node.has_method("run"):
		returned = node.call("run")
		if is_function_state(returned):
			# Not awaiting the coroutine is how everything after its first
			# `await` used to vanish from the reply with no word said.
			var waited: Dictionary = await _await_completion(returned, parent.get_tree(), await_sec)
			suspended = not waited["done"]
			returned = waited["value"]
	var out: Variant = node.get("output") if is_instance_valid(node) else []
	if is_instance_valid(node):
		# Freeing the instance also drops a coroutine still parked at an await
		# (the engine clears an instance's pending function states with it), so
		# a timed-out snippet never resumes later into a node that is gone.
		node.queue_free()
	var outcome := {"output": out if out is Array else [], "suspended": suspended}
	# Stringified like emit() does, and kept out of `output`, which stays
	# exactly the emit() calls in order.
	if typeof(returned) != TYPE_NIL:
		outcome["returned"] = str(returned)
	return outcome


## Wait for a suspended snippet to finish, up to `await_sec`. Returns {done,
## value}: `value` is the coroutine's return value when it finished. The first
## function state of a chain emits `completed` only once the whole function
## returns, however many awaits it passes through on the way.
static func _await_completion(state: Object, tree: SceneTree, await_sec: float) -> Dictionary:
	var box := {"done": false, "value": null}
	state.connect("completed", func(value: Variant) -> void:
		box["done"] = true
		box["value"] = value)
	var deadline := Time.get_ticks_msec() + int(await_sec * 1000.0)
	while not box["done"] and Time.get_ticks_msec() < deadline:
		await tree.process_frame
	return box


## The reply for a run, in the router's envelope: {"result": {...}} or
## {"error": {code, message, data}}. `outcome` is run()'s, `ran` is
## ExecErrors.classify's over what was captured across compile and run, and
## `capture_available` is false where the engine has no Logger (below 4.5),
## which the reply says rather than reading as a clean run.
static func reply(outcome: Dictionary, ran: Dictionary, capture_available: bool, await_sec: float) -> Dictionary:
	var output: Array = outcome.get("output", [])
	var errors: Array = ran.get("errors", [])
	if ran.get("aborted", false):
		return {"error": {"code": -32603, "message": ExecErrors.abort_text(ran), "data": {"output": output, "errors": errors}}}
	if outcome.get("suspended", false):
		var data := {"output": output, "suspended_at_await": true, "await_timeout_sec": await_sec}
		if not errors.is_empty():
			data["errors"] = errors
		return {"error": {"code": -32603, "data": data,
			"message": "Snippet suspended at await: it had not finished after %s s, so it was stopped. error.data.output holds what it emitted before that." % await_sec}}
	var result := {"output": output}
	if outcome.has("returned"):
		result["returned"] = outcome["returned"]
	if not capture_available:
		result["error_capture"] = "unavailable"
	elif not errors.is_empty():
		result["errors"] = errors
	return {"result": result}
