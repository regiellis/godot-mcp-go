@tool
extends Node

## Base class for command groups. Subclasses override get_commands() to return
## {"<group>.<command>": Callable}. Helpers below keep handlers terse.

const PropertyParser := preload("res://addons/swallowtail/utils/property_parser.gd")
const ImageCapture := preload("res://addons/swallowtail/utils/image_capture.gd")
const ExecErrors := preload("res://addons/swallowtail/utils/exec_errors.gd")

var editor_plugin: EditorPlugin


## Transport-owned callbacks, passed separately from untrusted command params.
func operation_cancelled(operation: Dictionary) -> bool:
	return operation.has("cancelled") and operation.cancelled.call()


func operation_progress(operation: Dictionary, done: int, total: int, message: String) -> void:
	if operation.has("progress") and not operation_cancelled(operation):
		operation.progress.call(done, total, message)


func operation_wait(operation: Dictionary, seconds: float) -> bool:
	var deadline := Time.get_ticks_msec() + int(seconds * 1000)
	while Time.get_ticks_msec() < deadline:
		if operation_cancelled(operation):
			return false
		await get_tree().process_frame
	return not operation_cancelled(operation)


func get_commands() -> Dictionary:
	return {}


# --- Result helpers ---------------------------------------------------------

func success(data: Dictionary = {}) -> Dictionary:
	return {"result": data}


func error(code: int, message: String, data: Dictionary = {}) -> Dictionary:
	var err := {"code": code, "message": message}
	if not data.is_empty():
		err["data"] = data
	return {"error": err}


func error_invalid_params(message: String) -> Dictionary:
	return error(-32602, message)


func error_not_found(what: String, suggestion: String = "") -> Dictionary:
	var data := {}
	if suggestion:
		data["suggestion"] = suggestion
	return error(-32001, "%s not found" % what, data)


func error_no_scene() -> Dictionary:
	# Naming scene.create here read as an accusation when scene.create was exactly
	# what the caller had just run (it now opens what it writes, so this is the
	# --open=false / closed-tab case).
	return error(-32000, "No scene is currently open in the editor", {
		"suggestion": "Open one with scene.open --path res://…, or create one with scene.create (which opens it unless --open=false).",
	})


func error_conflict(message: String, data: Dictionary = {}) -> Dictionary:
	return error(-32009, message, data)


func error_internal(message: String) -> Dictionary:
	return error(-32603, "Internal error: %s" % message)


## Refusal for a command that needs an engine symbol this build lacks. The
## addon's floor is Godot 4.3, and anything added after it must be reached
## dynamically -- Object.call() behind has_method(), ClassDB.instantiate() or
## ClassDB.class_get_integer_constant() behind an existence check -- because
## naming it directly is resolved at COMPILE time, so a missing one is a parse
## error that costs the whole group, not just the command. `owner` defaults to
## EditorInterface, the common case; pass the class for a node method
## (CSGShape3D) or a constant's owner (Environment). One wording, one place.
func editor_method_error(symbol: String, min_version: String, owner: String = "EditorInterface") -> Dictionary:
	var running := str(Engine.get_version_info().get("string", "unknown"))
	var qualified := "%s.%s" % [owner, symbol]
	return error(-32601, "This command requires Godot %s+: %s is not available on this build (%s)" % [
		min_version, qualified, running], {
		"missing_method": qualified,
		"required_godot_version": min_version,
		"godot_version": running,
	})


# --- Param helpers ----------------------------------------------------------

func require_string(params: Dictionary, key: String) -> Array:
	if not params.has(key) or not params[key] is String or (params[key] as String).is_empty():
		return [null, error_invalid_params("Missing required parameter: %s" % key)]
	return [params[key] as String, null]


func optional_string(params: Dictionary, key: String, default: String = "") -> String:
	if params.has(key) and params[key] is String:
		return params[key] as String
	return default


func optional_int(params: Dictionary, key: String, default: int = 0) -> int:
	if params.has(key):
		return int(params[key])
	return default


func optional_bool(params: Dictionary, key: String, default: bool = false) -> bool:
	if not params.has(key):
		return default
	var v: Variant = params[key]
	if v is bool:
		return v
	if v is String:
		return (v as String).to_lower() in ["true", "1", "yes"]
	return bool(v)


## Require a Dictionary param. Accepts a Dictionary, or a JSON object passed as a
## string; errors clearly otherwise. Returns [Dictionary, error_or_null], matching
## require_string. Use when a param must be an object, so a malformed value gets
## feedback instead of a silent skip or a hard `var x: Dictionary = ...` cast-crash.
func require_dict(params: Dictionary, key: String) -> Array:
	if not params.has(key):
		return [{}, error_invalid_params("Missing required parameter: %s" % key)]
	var v: Variant = params[key]
	if v is Dictionary:
		return [v, null]
	if v is String:
		var parsed: Variant = JSON.parse_string(v)
		if parsed is Dictionary:
			return [parsed, null]
	return [{}, error_invalid_params("Parameter '%s' must be an object, got %s" % [key, type_string(typeof(v))])]


## Optional counterpart to require_dict: absent means an empty map, which is not an
## error. A value that is present but not an object still is: a malformed
## --properties used to be iterated as a String and drop every key without a word.
func optional_dict(params: Dictionary, key: String) -> Array:
	if not params.has(key):
		return [{}, null]
	return require_dict(params, key)


## Require an Array param. Accepts an Array, or a JSON array passed as a string.
## Returns [Array, error_or_null], matching require_dict.
func require_array(params: Dictionary, key: String) -> Array:
	if not params.has(key):
		return [[], error_invalid_params("Missing required parameter: %s" % key)]
	var v: Variant = params[key]
	if v is Array:
		return [v, null]
	if v is String:
		var parsed: Variant = JSON.parse_string(v)
		if parsed is Array:
			return [parsed, null]
	return [[], error_invalid_params("Parameter '%s' must be an array, got %s" % [key, type_string(typeof(v))])]


## Parse an optional Vector3 param. Accepts a "Vector3(x,y,z)" string, a 3-element
## Array, or a {x,y,z} Dictionary; returns `default` when absent. Replaces the ~13
## per-group _v3/_v3param/_v3p copies.
func vec3_param(params: Dictionary, key: String, default: Vector3 = Vector3.ZERO) -> Vector3:
	if not params.has(key):
		return default
	var v: Variant = params[key]
	if v is Array and (v as Array).size() >= 3:
		return Vector3(float(v[0]), float(v[1]), float(v[2]))
	return PropertyParser.parse_value(v, TYPE_VECTOR3)


## Parse an optional Vector2 param (see vec3_param).
func vec2_param(params: Dictionary, key: String, default: Vector2 = Vector2.ZERO) -> Vector2:
	if not params.has(key):
		return default
	var v: Variant = params[key]
	if v is Array and (v as Array).size() >= 2:
		return Vector2(float(v[0]), float(v[1]))
	return PropertyParser.parse_value(v, TYPE_VECTOR2)


# --- Editor access ----------------------------------------------------------

func get_edited_root() -> Node:
	return EditorInterface.get_edited_scene_root()


func get_undo_redo() -> EditorUndoRedoManager:
	return editor_plugin.get_undo_redo()


## The running game's user data dir, used for editor<->game file IPC.
## OS.get_user_data_dir() is cached at editor startup and won't reflect a
## project-name change; the game derives its dir from project.godot on disk,
## so we resolve it the same way to keep both sides pointing at one folder.
func get_game_user_dir() -> String:
	var cached := OS.get_user_data_dir()
	var cfg := ConfigFile.new()
	if cfg.load(ProjectSettings.globalize_path("res://project.godot")) != OK:
		return cached
	if cfg.get_value("application", "config/use_custom_user_dir", false):
		return cached
	var disk_name = cfg.get_value("application", "config/name", "")
	if typeof(disk_name) != TYPE_STRING or (disk_name as String).is_empty():
		return cached
	var sanitized: String = preload("res://addons/swallowtail/identity.gd").safe_dir_name(disk_name)
	if sanitized.is_empty():
		return cached
	var game_dir := cached.get_base_dir().path_join(sanitized)
	if not DirAccess.dir_exists_absolute(game_dir):
		DirAccess.make_dir_recursive_absolute(game_dir)
	return game_dir


## ResourceSaver.save for every command that writes a resource file. New
## sub-resources and external references get random ids first, because 4.4+ seeds
## the generated ids from the save path and two branches editing one file would
## otherwise generate the same ones (services/resource_ids.gd). The preload is
## inline so no project-local command's own name collides.
func save_resource(res: Resource, path: String, flags: int = 0) -> Error:
	var ids := preload("res://addons/swallowtail/services/resource_ids.gd")
	if bool(preload("res://addons/swallowtail/identity.gd").setting(ids.SETTING, true)):
		ids.stamp_file(res, path)
	return ResourceSaver.save(res, path, flags)


## Absolute path of one game IPC file (`mcp_game_request`, `mcp_game_response`,
## `mcp_input_commands`), keyed to this checkout so two worktrees of one project
## never answer each other's requests (identity.gd ipc_suffix). The preload is
## inline rather than a constant so no project-local command's own name collides.
func game_ipc_path(file_name: String) -> String:
	return get_game_user_dir() + "/" + file_name + preload("res://addons/swallowtail/identity.gd").ipc_suffix()


## Precondition for every editor->game file-IPC call: the launched game reads
## project.godot FROM DISK, so a game-side autoload the editor holds only in
## memory does not exist in the game.
##
## Worth checking rather than discovering by timeout. plugin.gd injects these on
## enable and saves, but the on-disk file can lose them between then and now: a
## git revert or checkout of project.godot (common in projects that keep dev-only
## autoloads out of version control), a branch switch, an external edit. The
## editor keeps its in-memory copy either way, so `project.info` still lists the
## autoloads and every editor-side command keeps answering normally; only the game
## hop is broken, which is what makes this one hard to see.
##
## Without the check the failure is both expensive and mute: runtime.* burns its
## entire timeout and then GUESSES at this cause in a suggestion string, and
## input.*, fire-and-forget with no response to wait on, reports
## `{"sent": true}` for an event nothing will ever read.
##
## Returns {} when the channel can work (including when project.godot cannot be
## read at all, since attempting the call beats blocking on a guess), or an
## error dict ready to return.
func game_autoload_error(autoload_name: String) -> Dictionary:
	var cfg := ConfigFile.new()
	if cfg.load(ProjectSettings.globalize_path("res://project.godot")) != OK:
		return {}
	if cfg.has_section_key("autoload", autoload_name):
		return {}
	return error(
		-32000,
		"%s is missing from project.godot on disk, so the running game never loaded it" % autoload_name,
		{
			"suggestion": (
				"The plugin injects this autoload when it is enabled, and the on-disk file has "
				+ "lost it since (a git revert or checkout of project.godot does exactly this). "
				+ "Re-save project settings from the editor, then stop and replay the game."
			),
			"missing_setting": "autoload/%s" % autoload_name,
		}
	)


## Read a game IPC response file, tolerating the moment right after it appears.
## The game publishes the file by rename so a torn read should be impossible, but
## the OS can still hold it locked for an instant, and treating that as fatal is
## what produced the intermittent "-32603 Could not read game response file" that
## an immediate retry always cured. Returns the text, or "" after `attempts`
## tries. The caller deletes the file.
func read_game_response(response_path: String, attempts: int = 10) -> Array:
	var text := ""
	var tries := 0
	while tries < attempts:
		tries += 1
		var file := FileAccess.open(response_path, FileAccess.READ)
		if file != null:
			text = file.get_as_text()
			file.close()
			if not text.strip_edges().is_empty():
				break
		await get_tree().create_timer(0.05).timeout
	return [text, tries]


## A correlation id to stamp into a game IPC request. The game echoes it in the
## response, so an answer the game produced LATE for an EARLIER request is
## recognizable. A debugger break landing mid-command is how that happens: the
## editor gives up waiting, the break is released, and the old reply lands while
## a new request is in flight. Before this, test.assert_node_state answered with
## a stranded runtime.eval's payload ({"output": []}, no `passed` field at all).
func next_game_request_id() -> String:
	return "%d-%d" % [Time.get_ticks_usec(), randi()]


## True when a game response belongs to some earlier request. An UNTAGGED
## response is accepted: nothing may hang the hop over a missing id.
func is_stale_game_response(text: String, request_id: String) -> bool:
	var parsed: Variant = JSON.parse_string(text)
	if not parsed is Dictionary:
		return false
	var got := str((parsed as Dictionary).get("_id", ""))
	return not got.is_empty() and got != request_id


## The debugger bridge's current break, or {} when nothing is paused (also when
## the bridge is unavailable, such as a plugin mid-reload or an older install).
func debugger_break() -> Dictionary:
	if editor_plugin == null or not ("debugger_bridge" in editor_plugin):
		return {}
	var bridge: Variant = editor_plugin.debugger_bridge
	if bridge == null:
		return {}
	bridge.ensure_connected()
	return bridge.current_break()


## The error for a game command that never answered. A game stopped at a DEBUGGER
## BREAK is the common cause and the one the old message got wrong: it blamed a
## missing autoload (already ruled out on disk by game_autoload_error) while the
## game sat paused, with its _process loop and so the IPC poll frozen. The
## debugger bridge knows the break state, so ask it instead of guessing.
func game_timeout_error(timeout_sec: float) -> Dictionary:
	var brk := debugger_break()
	if not brk.is_empty():
		var reason := str(brk.get("reason", "")).strip_edges()
		return error(-32000, "Game command timed out after %.1fs: the game is paused at a debugger break%s" % [
			timeout_sec, (" (%s)" % reason) if not reason.is_empty() else ""],
			{
				"debugger_breaked": true,
				"break_reason": reason,
				"can_debug": brk.get("can_debug", false),
				"suggestion": "Read the stop with debug.state, then debug.resume (or debug.step) to let the game run. runtime.* and input.* cannot be served while it is stopped.",
			})
	return error(-32000, "Game command timed out after %.1fs" % timeout_sec,
		{"suggestion": "Ensure the game is running with the MCPGameInspector autoload active"})


## The file hop is one request file and one response file, so it carries one
## request at a time. Two at once used to lose a reply: both pollers watch the
## same response file, and the one that read the other's answer dropped it as
## stale, so the second caller timed out and was told to check its autoload.
## Calls now queue for the hop. One still waiting after GAME_HOP_QUEUE_SEC gets
## -32009 naming the command that holds it, which beats a silent wait on a
## 150 s await_signal. The 20 s cap keeps queue wait plus a default 5 s command
## inside the CLI's default 30 s deadline.
const GAME_HOP_QUEUE_SEC := 20.0
## Slack past the holder's own timeout before a hold counts as abandoned. A
## script error inside the held call skips its release, and without the expiry
## that would lock the hop until the editor restarted.
const GAME_HOP_STALE_SLACK_SEC := 10.0
## Shared by every group (all extend this script). Empty while the hop is free,
## else {token, command, since_msec, until_msec, timeout_sec}.
static var _game_hop: Dictionary = {}


## Wait for the game hop and take it. Returns [token, {}] on success, or
## ["", error] when the queue wait ran out.
func acquire_game_hop(command: String, timeout_sec: float) -> Array:
	var start := Time.get_ticks_msec()
	var deadline := start + int(GAME_HOP_QUEUE_SEC * 1000.0)
	while not _game_hop.is_empty() and Time.get_ticks_msec() < int(_game_hop["until_msec"]):
		if Time.get_ticks_msec() >= deadline:
			var now := Time.get_ticks_msec()
			return ["", error(-32009, "Game channel busy: %s has held it for %.1fs" % [
				_game_hop["command"], (now - int(_game_hop["since_msec"])) / 1000.0], {
				"busy_with": _game_hop["command"],
				"held_ms": now - int(_game_hop["since_msec"]),
				"holder_timeout_sec": _game_hop["timeout_sec"],
				"queued_ms": now - start,
				"suggestion": "The editor-to-game channel carries one request at a time. Retry after the other call returns, or run each agent against its own editor and game.",
			})]
		await get_tree().create_timer(0.05).timeout
	var token := next_game_request_id()
	var now_msec := Time.get_ticks_msec()
	_game_hop = {
		"token": token, "command": command, "since_msec": now_msec, "timeout_sec": timeout_sec,
		"until_msec": now_msec + int((timeout_sec + GAME_HOP_STALE_SLACK_SEC) * 1000.0),
	}
	return [token, {}]


## Release the hop if this caller still holds it (an expired hold may have been
## taken over, and the new holder's claim must survive the old one's release).
func release_game_hop(token: String) -> void:
	if not _game_hop.is_empty() and str(_game_hop["token"]) == token:
		_game_hop = {}


## Send one command to the running game's MCPGameInspector over the file IPC and
## return its answer as a success()/error() envelope. The whole editor half of the
## game hop: the one-at-a-time queue, playing check, on-disk autoload check,
## request id, tolerant read, stale-reply drop, and the break-aware timeout.
## runtime.*, playtest.* and test.* all go through here, so a fix to the hop
## lands on every group that crosses it.
func send_game_command(command: String, params: Dictionary, timeout_sec: float = 5.0) -> Dictionary:
	var held: Array = await acquire_game_hop(command, timeout_sec)
	if not (held[1] as Dictionary).is_empty():
		return held[1]
	var result: Dictionary = await _send_game_command_held(command, params, timeout_sec)
	release_game_hop(str(held[0]))
	return result


func _send_game_command_held(command: String, params: Dictionary, timeout_sec: float) -> Dictionary:
	if not EditorInterface.is_playing_scene():
		return error(-32000, "No scene is currently playing", {"suggestion": "Use scene.play first"})
	# Answer in microseconds from the on-disk project.godot rather than spending the
	# whole timeout to then guess at this exact cause.
	var no_autoload := game_autoload_error("MCPGameInspector")
	if not no_autoload.is_empty():
		return no_autoload

	var request_path := game_ipc_path("mcp_game_request")
	var response_path := game_ipc_path("mcp_game_response")

	if FileAccess.file_exists(response_path):
		DirAccess.remove_absolute(response_path)

	var request_id := next_game_request_id()
	var req := FileAccess.open(request_path, FileAccess.WRITE)
	if req == null:
		return error_internal("Could not create game request file at %s" % request_path)
	req.store_string(JSON.stringify({"command": command, "params": params, "_id": request_id}))
	req.close()

	var attempts := int(timeout_sec / 0.1)
	var text := ""
	var read_attempts := 1
	var unreadable := false
	while attempts > 0:
		await get_tree().create_timer(0.1).timeout
		if FileAccess.file_exists(response_path):
			# The response file can be locked for an instant after the game renames
			# it into place, so the read retries briefly.
			var read: Array = await read_game_response(response_path)
			DirAccess.remove_absolute(response_path)
			read_attempts = int(read[1])
			var body := String(read[0])
			if body.strip_edges().is_empty():
				unreadable = true
				break
			# A response carrying a different id answers an EARLIER request the game
			# finished late. It is not this call's answer, so drop it and keep waiting.
			if is_stale_game_response(body, request_id):
				attempts -= 1
				continue
			text = body
			break
		if not EditorInterface.is_playing_scene():
			if FileAccess.file_exists(request_path):
				DirAccess.remove_absolute(request_path)
			return error(-32000, "Game stopped during command execution")
		attempts -= 1

	if unreadable:
		return error_internal("Could not read game response file after %d attempts (%s)" % [read_attempts, response_path])
	if text.is_empty():
		if FileAccess.file_exists(request_path):
			DirAccess.remove_absolute(request_path)
		return game_timeout_error(timeout_sec)

	var parsed = JSON.parse_string(text)
	if not parsed is Dictionary:
		return error_internal("Invalid response JSON from game")
	(parsed as Dictionary).erase("_id")
	if parsed.has("error"):
		# The game may name the wire code and attach data (runtime.eval's aborted
		# snippet carries its partial output and the captured errors).
		var code := int(parsed.get("error_code", -32000))
		var data: Variant = parsed.get("error_data", {})
		return error(code, str(parsed["error"]), data if data is Dictionary else {})
	if read_attempts > 1:
		(parsed as Dictionary)["response_read_attempts"] = read_attempts
	return success(parsed)


## Resolve a global class_name (an addon/project script class) to its Script, or
## null. Lets node/resource commands use third-party addon types by name.
func find_script_class(class_name_str: String) -> Script:
	for entry in ProjectSettings.get_global_class_list():
		if String(entry.get("class", "")) == class_name_str:
			var path: String = entry.get("path", "")
			if not path.is_empty():
				return load(path) as Script
	return null


## Resolve a node type a caller named, an engine class or a script class_name,
## into what node_matches_type compares against. Returns [matcher, error]. A name
## that is neither is refused: matching it found nothing and read as a clean
## answer.
func resolve_node_type(type: String) -> Array:
	if ClassDB.class_exists(type):
		if type != "Object" and not ClassDB.is_parent_class(type, "Node"):
			return [{}, error_invalid_params("'%s' is not a node class" % type)]
		return [{"name": type, "native": type, "script": ""}, null]
	var classes := {}
	for entry: Dictionary in ProjectSettings.get_global_class_list():
		classes[String(entry.get("class", ""))] = entry
	if not classes.has(type):
		var best := ""
		var best_score := 0.5
		for known: String in Array(ClassDB.get_inheriters_from_class("Node")) + classes.keys():
			var score := known.to_lower().similarity(type.to_lower())
			if score > best_score:
				best = known
				best_score = score
		return [{}, error_invalid_params("Unknown node type '%s': neither an engine class nor a script class_name in this project.%s" % [
			type, " Did you mean '%s'?" % best if not best.is_empty() else ""])]
	# The list names each class's immediate parent, which may be a script class too.
	var native := type
	while classes.has(native):
		native = String(classes[native].get("base", ""))
	if not ClassDB.is_parent_class(native, "Node"):
		return [{}, error_invalid_params("'%s' is a script class extending %s, not a node class" % [type, native])]
	return [{"name": type, "native": native, "script": String(classes[type].get("path", ""))}, null]


## Whether `node` is of the type resolve_node_type described, subclasses included.
## Object.is_class knows engine classes only, so a script class is matched by
## walking the attached script's bases.
func node_matches_type(node: Node, matcher: Dictionary) -> bool:
	if String(matcher["script"]).is_empty():
		return node.is_class(String(matcher["name"]))
	var script := node.get_script() as Script
	while script != null:
		if script.resource_path == matcher["script"]:
			return true
		script = script.get_base_script()
	return false


## Instantiate a Resource by ClassDB class name OR by a class_name Resource
## script (so addon resource types work too). Returns null if not a Resource.
func make_resource(type: String) -> Resource:
	if ClassDB.class_exists(type):
		if not ClassDB.is_parent_class(type, "Resource"):
			return null
		return ClassDB.instantiate(type)
	var script := find_script_class(type)
	if script == null:
		return null
	var base := script.get_instance_base_type()
	if not ClassDB.is_parent_class(base, "Resource"):
		return null
	var res: Resource = ClassDB.instantiate(base)
	if res != null:
		res.set_script(script)
	return res


func normalize_project_path(path: String) -> String:
	if path.is_empty():
		return ""
	if path.begins_with("res://") or path.begins_with("user://"):
		return path.simplify_path()
	return ProjectSettings.localize_path(path).simplify_path()


## Reject a write target that escapes the project. Returns an error dict if `path`
## resolves outside res:// / user:// (an absolute OS path, or a `..` chain that climbs
## past the root); empty dict if safe. Call at file-WRITE entry points before saving.
func guard_project_path(path: String) -> Dictionary:
	var n := normalize_project_path(path)
	if not (n.begins_with("res://") or n.begins_with("user://")):
		return error_invalid_params("Path '%s' is outside the project; write targets must be res:// or user://" % path)
	# simplify_path() collapses interior "../"; any left means it climbed past the root.
	if n.trim_prefix("res://").trim_prefix("user://").contains(".."):
		return error_invalid_params("Path '%s' escapes the project root (.. outside res://)" % path)
	return {}


# --- EditorFileSystem currency ----------------------------------------------
#
# A command that writes through FileAccess / DirAccess / ResourceSaver bypasses
# the editor's own save path, so the editor's filesystem view does not know what
# just happened. Making it current is the command's job, not a ritual we teach
# the caller: every write sink below calls one of these two before returning.

## Tell the editor about files this command wrote, moved, or deleted. Pass a
## String or an Array, and pass EVERY path the call touched (for a move, that is
## the source as well as the destination). Measured live on 4.7.2:
##  - update_file() is SYNCHRONOUS (~1 ms) and covers both halves: it registers a
##    new or changed file, and DROPS one whose path no longer exists on disk.
##  - a path the editor never knew, one under user://, and a bogus one are all
##    ignored without complaint, so callers need no existence check.
## Prefer this over notify_fs_rescan() wherever the paths are known. A full scan
## of a real project is seconds of editor work, and it is asynchronous besides.
func notify_fs_changed(paths: Variant) -> void:
	var efs := EditorInterface.get_resource_filesystem()
	if efs == null:
		return
	var list: Array = paths if paths is Array else [paths]
	for raw: Variant in list:
		var path := normalize_project_path(str(raw))
		# user:// is outside the editor's filesystem; .godot/ is never scanned.
		if not path.begins_with("res://") or path.begins_with("res://.godot/"):
			continue
		efs.update_file(path)
		# An imported asset's .import sidecar is its own entry. Unconditional on
		# purpose: for a deletion the sidecar is already gone, and telling the
		# editor about a path that never existed costs nothing.
		efs.update_file(path + ".import")


## The one case update_file() cannot cover: a DIRECTORY appeared or disappeared.
## It will not create or drop a directory node, so a file written into a folder
## the editor has never seen stays invisible however many times it is updated
## (verified live on 4.7.2). Only scan() registers a new directory, an empty one
## included, and only scan() forgets a removed one.
##
## scan() is ASYNCHRONOUS: it returns with is_scanning() still true, so a command
## that kicks one and returns has published a result the editor has not caught up
## with. That was the whole bug. A created file was invisible to the very next
## call on the same connection, and a deleted one was still listed. So this waits
## for the scan to settle, and CALLERS MUST `await` it in turn.
func notify_fs_rescan() -> void:
	var efs := EditorInterface.get_resource_filesystem()
	if efs == null:
		return
	# Bounded: a scan that never settles must not hold the connection forever.
	var deadline := Time.get_ticks_msec() + 30000
	# scan() does nothing while another scan runs, such as the one an editor starts
	# with, and that one may have passed the caller's files already.
	while efs.is_scanning() and Time.get_ticks_msec() < deadline:
		await get_tree().process_frame
	efs.scan()
	while efs.is_scanning() and Time.get_ticks_msec() < deadline:
		await get_tree().process_frame


## Create `path`'s parent directory if it is missing, the preamble every command
## that writes a file to a caller-named path needs. Returns true when a new
## res:// directory now exists, which is the caller's signal to await
## notify_fs_rescan() rather than settle for notify_fs_changed(): a file written
## into a folder the editor has never seen stays invisible until a full scan.
func ensure_parent_dir(path: String) -> bool:
	var dir_path := path.get_base_dir()
	if dir_path.is_empty():
		return false
	if DirAccess.dir_exists_absolute(ProjectSettings.globalize_path(dir_path)):
		return false
	DirAccess.make_dir_recursive_absolute(ProjectSettings.globalize_path(dir_path))
	return dir_path.begins_with("res://")


## Audit trail for ad-hoc code execution (editor.run_script / runtime.eval): write the
## full body to stderr BEFORE running, so a destructive one-off is always traceable.
func audit_exec(kind: String, code: String) -> void:
	# print (not printerr): this is an audit trail, not an error. Using printerr
	# rendered every line red as "ERROR:" in the Output panel, so editor.errors
	# (which scans for "ERROR") collected the whole script body as fake errors.
	print("[swallowtail] %s executing (%d bytes):\n%s\n[swallowtail] --- end %s ---" % [kind, code.length(), code, kind])


## Scoped error capture around one editor-side compile or run: a Logger
## subclass registered for the duration, so what the operation logged comes
## back in the result rather than only in the Output panel. Logger is 4.5+ and
## the subclass cannot parse below it, so both are reached dynamically; null
## means capture is unavailable on this engine, and the caller says so. Never
## reads or clears the editor's own buffer.
func start_error_capture() -> Object:
	if not (ClassDB.class_exists("Logger") and OS.has_method("add_logger") and OS.has_method("remove_logger")):
		return null
	var logger_script: Variant = load("res://addons/swallowtail/services/game_error_log.gd")
	if logger_script == null or not logger_script.can_instantiate():
		return null
	var logger: Object = logger_script.new()
	OS.call("add_logger", logger)
	return logger


## Unregister the capture and return everything it saw, oldest first.
func stop_error_capture(logger: Object) -> Array:
	if logger == null:
		return []
	OS.call("remove_logger", logger)
	return logger.poll(0, false).errors


## Resolve a node path relative to the edited scene root. Accepts ".", the root
## name, a relative path, or a path prefixed with the root name.
func find_node_by_path(node_path: String) -> Node:
	var root := get_edited_root()
	if root == null:
		return null
	# "selected" resolves to the editor's current selection (first node), which lets the
	# user click a node and the agent act on it without guessing the path.
	if node_path == "selected":
		var sel := EditorInterface.get_selection().get_selected_nodes()
		return sel[0] if sel.size() > 0 else null
	if node_path == "." or node_path == root.name:
		return root
	if root.has_node(node_path):
		return root.get_node(node_path)
	if node_path.begins_with(root.name + "/"):
		var rel := node_path.substr(root.name.length() + 1)
		if root.has_node(rel):
			return root.get_node(rel)
	return null


## Require an edited scene root. Returns [Node, error_or_null].
func require_scene_root() -> Array:
	var root := get_edited_root()
	if root == null:
		return [null, error_no_scene()]
	return [root, null]


## Require a 3D edited scene root. `group` names the command for a clear error.
## Returns [Node3D, error_or_null].
func require_scene_root_3d(group: String = "this command") -> Array:
	var root := get_edited_root()
	if root == null:
		return [null, error_no_scene()]
	if not root is Node3D:
		return [null, error_invalid_params("%s needs a 3D scene (root is not a Node3D)" % group)]
	return [root as Node3D, null]


## Resolve a `node_path` param to a node under the edited scene root, with clear
## errors for missing-param / no-scene / not-found. Returns [Node, error_or_null].
func resolve_node_param(params: Dictionary, key: String = "node_path") -> Array:
	var r := require_string(params, key)
	if r[1] != null:
		return [null, r[1]]
	if get_edited_root() == null:
		return [null, error_no_scene()]
	var node := find_node_by_path(r[0])
	if node == null:
		return [null, error_not_found("Node '%s'" % r[0], "Use scene.tree to see available nodes")]
	return [node, null]


# --- 3D / spatial helpers ---------------------------------------------------

## Every node in `root`'s subtree (root included), depth-first. One traversal for
## the many hand-rolled stack walks across command groups.
func walk_tree(root: Node) -> Array:
	var out: Array = []
	if root == null:
		return out
	var stack: Array = [root]
	while not stack.is_empty():
		var n: Node = stack.pop_back()
		out.append(n)
		for c in n.get_children():
			stack.append(c)
	return out


## Descendants of `root` (root included) whose class is or derives from `klass`.
func find_descendants_of_type(root: Node, klass: String) -> Array:
	var out: Array = []
	for n: Node in walk_tree(root):
		if n.is_class(klass):
			out.append(n)
	return out


## World-space AABB of `node`: union of its own and descendants' measurable
## geometry, each local box transformed to global via all 8 corners (correct under
## rotation, so do NOT use `global_transform * get_aabb()`, which only moves the
## origin). Measurable means a VisualInstance3D's `get_aabb()` or a GridMap's used
## cells (`gridmap_local_aabb`): a GridMap is a Node3D, not a VisualInstance3D, so
## without the second branch a whole GridMap room read as no geometry at all.
## Returns {has: bool, aabb: AABB}.
func world_aabb(node: Node) -> Dictionary:
	var has := false
	var acc := AABB()
	for n: Node in walk_tree(node):
		var local := AABB()
		if n is VisualInstance3D:
			local = (n as VisualInstance3D).get_aabb()
		elif n.is_class("GridMap"):
			var g := gridmap_local_aabb(n as Node3D)
			if not g["has"]:
				continue
			local = g["aabb"]
		else:
			continue
		var gt: Transform3D = (n as Node3D).global_transform
		var wa := AABB(gt * local.get_endpoint(0), Vector3.ZERO)
		for i in range(1, 8):
			wa = wa.expand(gt * local.get_endpoint(i))
		acc = wa if not has else acc.merge(wa)
		has = true
	return {"has": has, "aabb": acc}


## A GridMap's geometry in its OWN space: the union of every used cell's item mesh
## AABB, placed the way the engine places it (`grid_map.cpp` octant update: the
## cell's orthogonal basis scaled by `cell_scale`, at `map_to_local(cell)`, times
## the item's mesh transform). The box per (item, orientation) is cached, so a
## large map costs one offset per cell. Returns {has, aabb, cells, reason}, where
## `reason` says why nothing was measurable: `no_mesh_library`, `no_used_cells`, or
## `no_item_meshes` (cells whose items carry no mesh in the library).
## GridMap lives in an engine module that a custom build can compile out, and
## every command group loads this file, so `gm` is untyped and nothing here
## names the GridMap class: a build without it must lose GridMap measuring, not
## the whole addon.
func gridmap_local_aabb(gm) -> Dictionary:
	var out := {"has": false, "aabb": AABB(), "cells": 0, "reason": ""}
	var lib: MeshLibrary = gm.get("mesh_library")
	if lib == null:
		out["reason"] = "no_mesh_library"
		return out
	var cells: Array = gm.get_used_cells()
	out["cells"] = cells.size()
	if cells.is_empty():
		out["reason"] = "no_used_cells"
		return out
	var s: float = gm.get("cell_scale")
	var known := lib.get_item_list() # the engine skips a cell whose item is not in the library
	var boxes := {} # "item:orientation" -> AABB in cell space, or null (no mesh)
	var has := false
	var acc := AABB()
	for cell: Vector3i in cells:
		var item: int = gm.get_cell_item(cell)
		var key := "%d:%d" % [item, gm.get_cell_item_orientation(cell)]
		if not boxes.has(key):
			var mesh: Mesh = lib.get_item_mesh(item) if known.has(item) else null
			if mesh == null:
				boxes[key] = null
			else:
				var cell_basis: Basis = gm.get_cell_item_basis(cell)
				var xf := Transform3D(cell_basis.scaled(Vector3(s, s, s)), Vector3.ZERO) \
					* lib.get_item_mesh_transform(item)
				var m := mesh.get_aabb()
				var b := AABB(xf * m.get_endpoint(0), Vector3.ZERO)
				for i in range(1, 8):
					b = b.expand(xf * m.get_endpoint(i))
				boxes[key] = b
		if boxes[key] == null:
			continue
		var cb: AABB = boxes[key]
		var cell_pos: Vector3 = gm.map_to_local(cell)
		cb.position += cell_pos
		acc = cb if not has else acc.merge(cb)
		has = true
	out["has"] = has
	out["aabb"] = acc
	if not has:
		out["reason"] = "no_item_meshes"
	return out


## The edited scene's edit-time physics space (for raycasts against CSG
## use_collision / StaticBody colliders). Returns [PhysicsDirectSpaceState3D, err].
func edit_space_state() -> Array:
	var root := get_edited_root()
	if root == null:
		return [null, error_no_scene()]
	if not root is Node3D:
		return [null, error_invalid_params("edit-time raycast needs a 3D scene (root is not a Node3D)")]
	var world := (root as Node3D).get_world_3d()
	if world == null:
		return [null, error_internal("no World3D for the edited scene")]
	return [world.direct_space_state, null]


# --- Scene-open guards (avoid clobbering editor state) ----------------------

func is_scene_resource_path(path: String) -> bool:
	var ext := path.get_extension().to_lower()
	return ext == "tscn" or ext == "scn"


func get_open_scene_paths() -> Array[String]:
	var paths: Array[String] = []
	for scene_path: String in EditorInterface.get_open_scenes():
		var n := normalize_project_path(scene_path)
		if not n.is_empty() and n not in paths:
			paths.append(n)
	var root := get_edited_root()
	if root != null and not root.scene_file_path.is_empty():
		var active := normalize_project_path(root.scene_file_path)
		if active not in paths:
			paths.append(active)
	return paths


func is_scene_path_open(path: String) -> bool:
	var n := normalize_project_path(path)
	return not n.is_empty() and n in get_open_scene_paths()


func is_active_scene_path(path: String) -> bool:
	var root := get_edited_root()
	if root == null:
		return false
	return normalize_project_path(root.scene_file_path) == normalize_project_path(path)


## Block a write the scene packer would throw away.
##
## PackedScene.pack() keeps a node only if the edited scene owns it, or if the
## instance that owns it is marked editable. So an edit to a node inside an
## instanced child scene lands in memory, scene.save reports success, and the
## .tscn gains nothing: the value is gone on the next reload, and reading it back
## from the live tree agrees with the caller the whole time. Refuse instead, and
## name the remedy (node.set_editable_instance), which is deliberately a separate
## call because enabling it rewrites the .tscn's structure.
##
## Returns {} when the write will persist.
func guard_instance_write(node: Node) -> Dictionary:
	var root := get_edited_root()
	if root == null or node == null or node == root:
		return {}
	var holder := node.owner
	if holder == null or holder == root or root.is_editable_instance(holder):
		return {}
	var holder_path := str(root.get_path_to(holder))
	return error_conflict(
		"'%s' is inside the instanced scene '%s', whose children are not editable, so this edit would be discarded when the scene is saved" % [
			str(root.get_path_to(node)), holder_path],
		{
			"instance": holder_path,
			"instance_scene": holder.scene_file_path,
			"suggestion": "Run node.set_editable_instance --node-path %s --editable true and repeat this call, or edit %s directly." % [
				holder_path, holder.scene_file_path],
		}
	)


## True if `path` is currently open in the script editor (script or shader tab).
func is_text_resource_open_in_script_editor(path: String) -> bool:
	var target := normalize_project_path(path)
	if target.is_empty():
		return false
	var script_editor := EditorInterface.get_script_editor()
	if script_editor == null:
		return false
	for open_resource in script_editor.get_open_scripts():
		if open_resource is Resource:
			if normalize_project_path((open_resource as Resource).resource_path) == target:
				return true
	return false


## Block offline writes to a text resource open in the script editor (would lose
## the editor's unsaved buffer). Pass force=true to override deliberately.
func guard_text_resource_write(path: String, force: bool) -> Dictionary:
	if not force and is_text_resource_open_in_script_editor(path):
		return error_conflict(
			"Refusing to write '%s' while it's open in the script editor" % normalize_project_path(path),
			{
				"path": normalize_project_path(path),
				"suggestion": "Close it in Godot's script editor, or pass force=true to overwrite the buffer.",
			}
		)
	return {}


## Block offline writes to a scene that's open in the editor (would desync state).
func guard_offline_scene_save(path: String) -> Dictionary:
	if is_scene_resource_path(path) and is_scene_path_open(path):
		return error_conflict(
			"Refusing to write open scene '%s' outside the editor" % normalize_project_path(path),
			{
				"path": normalize_project_path(path),
				"open_scenes": get_open_scene_paths(),
				"suggestion": "Edit it live and use scene.save, or close the tab first with scene.close --path %s." % normalize_project_path(path),
			}
		)
	return {}


# --- UndoRedo helpers -------------------------------------------------------

## Add `child` under `parent` in one undoable action. `index` >= 0 seats it at that
## sibling position instead of appending, inside the same action, since sibling
## order is draw order in 2D and a second action would make that two undo steps.
func add_child_with_undo(parent: Node, child: Node, root: Node, action_name: String, index: int = -1) -> void:
	var undo_redo := get_undo_redo()
	undo_redo.create_action(action_name)
	undo_redo.add_do_method(parent, "add_child", child)
	undo_redo.add_do_method(child, "set_owner", root)
	if index >= 0:
		undo_redo.add_do_method(parent, "move_child", child, index)
	undo_redo.add_do_reference(child)
	undo_redo.add_undo_method(parent, "remove_child", child)
	undo_redo.commit_action()


## Set one property through a single undoable action (old value captured from obj).
func set_property_with_undo(obj: Object, prop: String, value: Variant, action_name: String) -> void:
	var undo_redo := get_undo_redo()
	undo_redo.create_action(action_name)
	undo_redo.add_do_property(obj, prop, value)
	undo_redo.add_undo_property(obj, prop, obj.get(prop))
	undo_redo.commit_action()


## Set several properties in ONE undoable action. Values must be fully resolved
## before calling, since the action is created and committed here with no early exit, so
## callers can't leave a dangling uncommitted action (the failure mode this fixes).
func set_properties_with_undo(obj: Object, props: Dictionary, action_name: String) -> void:
	var undo_redo := get_undo_redo()
	undo_redo.create_action(action_name)
	for prop: String in props:
		undo_redo.add_do_property(obj, prop, props[prop])
		undo_redo.add_undo_property(obj, prop, obj.get(prop))
	undo_redo.commit_action()


# --- Initial property maps --------------------------------------------------

## Apply an initial {property: value} map to a freshly built object, coercing each
## value against its DECLARED type via parse_checked. Returns
## {applied, ignored, failures}: `ignored` names the object does not have, and
## `failures` coercions parse_checked refused.
##
## Use this for every `--properties` / `--mesh_properties` map. The shortcut it
## replaces, `obj.set(name, parse_value(raw, typeof(obj.get(name))))`, failed
## silently twice over: `typeof` on a null Resource property reads TYPE_NIL, so a
## `res://` path was assigned as text and dropped, and the lenient parse zero-pads
## a short numeric literal instead of refusing it. Both returned success.
func apply_initial_properties(obj: Object, props: Dictionary) -> Dictionary:
	var applied: Array = []
	var ignored: Array = []
	var failures: Array = []
	for prop_name: String in props:
		if not prop_name in obj:
			ignored.append(prop_name)
			continue
		var decl := PropertyParser.declared_type(obj, prop_name)
		var target_type: int = int(decl["type"]) if decl["found"] else typeof(obj.get(prop_name))
		var res := PropertyParser.parse_checked(props[prop_name], target_type, String(decl["class_name"]))
		if not bool(res["ok"]):
			failures.append("%s: %s" % [prop_name, String(res["reason"])])
			continue
		var value: Variant = res["value"]
		# A typed Array[X] property refuses an untyped Array silently (or takes a
		# value the serializer drops); build the typed copy first. 2026-08-19
		# gate finding: `planets` sat in properties_set while the file held [].
		if target_type == TYPE_ARRAY:
			var current: Variant = obj.get(prop_name)
			if current is Array and (current as Array).is_typed():
				var built := PropertyParser.build_typed_array(current, value)
				if not bool(built["ok"]):
					failures.append("%s: %s" % [prop_name, String(built["reason"])])
					continue
				value = built["value"]
		var refusal := PropertyParser.enum_refusal(obj, prop_name, value)
		if not refusal.is_empty():
			failures.append("%s: %s" % [prop_name, refusal])
			continue
		obj.set(prop_name, value)
		# Containers can refuse an assignment with no error the caller sees;
		# read the size back so a refusal cannot hide inside a success.
		if target_type == TYPE_ARRAY and value is Array:
			var now: Variant = obj.get(prop_name)
			if not (now is Array) or (now as Array).size() != (value as Array).size():
				failures.append("%s: the engine refused the array assignment" % prop_name)
				continue
		applied.append(prop_name)
	return {"applied": applied, "ignored": ignored, "failures": failures}


## The error for a non-empty `failures` from apply_initial_properties. Callers
## refuse the whole call rather than persisting an object some of whose properties
## silently never landed.
func error_property_failures(result: Dictionary) -> Dictionary:
	var failures: Array = result["failures"]
	var noun := "property" if failures.size() == 1 else "properties"
	return error(-32602, "Could not set %d %s" % [failures.size(), noun], {
		"failed": failures,
		"applied": result["applied"],
		"ignored": result["ignored"],
	})


# --- Script introspection ---------------------------------------------------

## Friendly type string for a Variant type int, preferring the class name for
## objects (TYPE_OBJECT alone tells a caller nothing useful).
func type_name(t: int, hint_class: String = "") -> String:
	if t == TYPE_OBJECT and not hint_class.is_empty():
		return hint_class
	return type_string(t)


## One method entry (name, return type, arg names + types) for a symbol table.
func method_brief(m: Dictionary) -> Dictionary:
	var args: Array = []
	for a in m["args"]:
		args.append({"name": a["name"], "type": type_name(a["type"], a.get("class_name", ""))})
	var ret: Dictionary = m.get("return", {})
	return {
		"name": m["name"],
		"return": type_name(ret.get("type", TYPE_NIL), ret.get("class_name", "")),
		"args": args,
	}


## Name → occurrence count across a script list, used to subtract a base script's
## members from a derived one's.
func _name_counts(entries: Array) -> Dictionary:
	var counts := {}
	for e in entries:
		var n := String(e["name"])
		counts[n] = int(counts.get(n, 0)) + 1
	return counts


## Keep only the members `script` itself declares, given its base script's list.
##
## get_script_*_list() walks the whole SCRIPT chain, so a command group extending
## base_command.gd reports base_command's 50-odd helpers as its own. Subtracting by
## multiset rather than by name keeps overrides: a method the child redeclares
## appears twice in the child list and once in the base's, leaving one for the child.
func _own_members(entries: Array, base_entries: Array) -> Array:
	var budget := _name_counts(base_entries)
	var own: Array = []
	for e in entries:
		var n := String(e["name"])
		var left := int(budget.get(n, 0))
		if left > 0:
			budget[n] = left - 1
			continue
		own.append(e)
	return own


## Drop repeat names, keeping the first (most-derived) entry. An override otherwise
## surfaces once per level of the chain.
func _dedupe_by_name(entries: Array) -> Array:
	var seen := {}
	var out: Array = []
	for e in entries:
		var n := String(e["name"])
		if seen.has(n):
			continue
		seen[n] = true
		out.append(e)
	return out


## The API surface a Script exposes: properties, methods, signals, constants
## (enums included, since an enum is a constant whose value is a Dictionary).
##
## Shared by engine.class_info and script.symbols, which want different scopes and
## so pass `include_inherited` differently. false answers "what does this file
## declare", which is what a caller reading one script wants; true answers "what can
## I call on this type", which is what a caller resolving a class wants. Neither
## reports engine members, because a script chain stops at its base ENGINE type, so those
## come from engine.class_info on `base_type`.
func script_symbols(
	script: Script, filter: String = "", include_private: bool = false, include_inherited: bool = true
) -> Dictionary:
	var needle := filter.to_lower()
	var base := script.get_base_script()

	var raw_properties := Array(script.get_script_property_list())
	var raw_methods := Array(script.get_script_method_list())
	var raw_signals := Array(script.get_script_signal_list())
	if include_inherited:
		raw_properties = _dedupe_by_name(raw_properties)
		raw_methods = _dedupe_by_name(raw_methods)
		raw_signals = _dedupe_by_name(raw_signals)
	elif base != null:
		raw_properties = _own_members(raw_properties, Array(base.get_script_property_list()))
		raw_methods = _own_members(raw_methods, Array(base.get_script_method_list()))
		raw_signals = _own_members(raw_signals, Array(base.get_script_signal_list()))

	var properties: Array = []
	for p in raw_properties:
		if not (int(p["usage"]) & PROPERTY_USAGE_SCRIPT_VARIABLE) or p["type"] == TYPE_NIL:
			continue
		var pname: String = p["name"]
		if not needle.is_empty() and not pname.to_lower().contains(needle):
			continue
		properties.append({"name": pname, "type": type_name(p["type"], p.get("class_name", ""))})

	var methods: Array = []
	for m in raw_methods:
		var mname: String = m["name"]
		if not include_private and mname.begins_with("_"):
			continue
		if not needle.is_empty() and not mname.to_lower().contains(needle):
			continue
		methods.append(method_brief(m))

	var signals: Array = []
	for s in raw_signals:
		var sname: String = s["name"]
		if not needle.is_empty() and not sname.to_lower().contains(needle):
			continue
		var args: Array = []
		for a in s["args"]:
			args.append({"name": a["name"], "type": type_name(a["type"], a.get("class_name", ""))})
		signals.append({"name": sname, "args": args})

	# Constants are a flat map with no per-entry origin, so the base's map is
	# subtracted by key when the caller asked for this script's own declarations.
	var constant_map: Dictionary = script.get_script_constant_map()
	var base_constants: Dictionary = {} if (include_inherited or base == null) else base.get_script_constant_map()
	var constants: Dictionary = {}
	for k in constant_map:
		var cname := String(k)
		if base_constants.has(k):
			continue
		if not needle.is_empty() and not cname.to_lower().contains(needle):
			continue
		constants[cname] = PropertyParser.serialize_value(constant_map[k])

	return {
		"properties": properties,
		"methods": methods,
		"signals": signals,
		"constants": constants,
		"property_count": properties.size(),
		"method_count": methods.size(),
		"signal_count": signals.size(),
		"base_script": base.resource_path if base != null else "",
		"includes_inherited": include_inherited,
	}


# --- Command documentation --------------------------------------------------

## One param entry for a group's get_command_docs() table. Keeps the per-command
## param metadata (surfaced by engine.commands --group) terse to author. `ptype`
## is a friendly type string (String/int/float/bool/Vector2/Vector3/Color/Array/
## Dictionary/JSON/NodePath); `desc` is one actionable line.
func doc_param(pname: String, ptype: String, required: bool, desc: String) -> Dictionary:
	return {"name": pname, "type": ptype, "required": required, "desc": desc}
