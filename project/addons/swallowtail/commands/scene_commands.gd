@tool
extends "res://addons/swallowtail/commands/base_command.gd"

const NodeUtils := preload("res://addons/swallowtail/utils/node_utils.gd")
const SceneText := preload("res://addons/swallowtail/utils/scene_text.gd")


func get_commands() -> Dictionary:
	return {
		"scene.tree": _tree,
		"scene.content": _content,
		"scene.create": _create,
		"scene.open": _open,
		"scene.close": _close,
		"scene.delete": _delete,
		"scene.instance": _instance,
		"scene.play": _play,
		"scene.stop": _stop,
		"scene.save": _save,
		"scene.validate": _validate,
	}


func _tree(params: Dictionary) -> Dictionary:
	var root := get_edited_root()
	if root == null:
		return error_no_scene()
	var max_depth := optional_int(params, "max_depth", -1)
	return success({"scene_path": root.scene_file_path, "tree": NodeUtils.get_node_tree(root, root, max_depth)})


func _content(params: Dictionary) -> Dictionary:
	var r := require_string(params, "path")
	if r[1] != null:
		return r[1]
	var path: String = r[0]
	if not FileAccess.file_exists(path):
		return error_not_found("Scene file '%s'" % path)
	var file := FileAccess.open(path, FileAccess.READ)
	if file == null:
		return error_internal("Cannot read file: %s" % error_string(FileAccess.get_open_error()))
	var content := file.get_as_text()
	file.close()
	return success({"path": path, "content": content, "size": content.length()})


func _create(params: Dictionary) -> Dictionary:
	var r := require_string(params, "path")
	if r[1] != null:
		return r[1]
	var path: String = r[0]

	var path_guard := guard_project_path(path)
	if not path_guard.is_empty():
		return path_guard
	var guard := guard_offline_scene_save(path)
	if not guard.is_empty():
		return guard

	var root_type := optional_string(params, "root_type", "Node2D")
	var root_name := optional_string(params, "root_name", "")
	if not ClassDB.class_exists(root_type):
		return error_invalid_params("Unknown node type: %s" % root_type)

	var root: Node = ClassDB.instantiate(root_type)
	if root_name.is_empty():
		root_name = path.get_file().get_basename()
	root.name = root_name

	var scene := PackedScene.new()
	var err := scene.pack(root)
	root.queue_free()
	if err != OK:
		return error_internal("Failed to pack scene: %s" % error_string(err))

	var made_dir := ensure_parent_dir(path)
	err = save_resource(scene, path)
	if err != OK:
		return error_internal("Failed to save scene: %s" % error_string(err))

	notify_fs_changed(path)
	if made_dir:
		await notify_fs_rescan()

	# Open what we just made. Creating a scene and then working on it is the whole
	# point of the command, and leaving the editor on the previous scene meant every
	# following node.* call silently targeted THAT scene, or, with nothing open,
	# failed with "no scene open, use scene.open or scene.create first" right after
	# scene.create had been used. --open=false keeps the old behaviour for a batch
	# that writes many files and doesn't want the editor churning through tabs.
	var opened := optional_bool(params, "open", true)
	var normalized := normalize_project_path(path)
	if opened:
		EditorInterface.open_scene_from_path(normalized)
	var root_now := get_edited_root()
	return success({
		"path": path,
		"root_type": root_type,
		"root_name": root_name,
		"opened": opened,
		"active_scene": normalize_project_path(root_now.scene_file_path) if root_now != null else "",
	})


func _open(params: Dictionary) -> Dictionary:
	var r := require_string(params, "path")
	if r[1] != null:
		return r[1]
	var path: String = r[0]
	if not FileAccess.file_exists(path):
		return error_not_found("Scene file '%s'" % path)

	var normalized := normalize_project_path(path)
	var force := optional_bool(params, "force", false)
	var was_open := is_scene_path_open(normalized)
	var was_active := is_active_scene_path(normalized)

	# Opening the already-active scene is a no-op: open_scene_from_path keeps the
	# live edited instance (it does not reload from disk), so calling it again
	# only risks desyncing editor state. Make it idempotent unless force=true.
	if was_active and not force:
		return _open_result(normalized, false, true, true, false)

	# force=true on an open scene reloads from disk, discarding unsaved edits.
	# reload_scene_from_path does NOT change which tab is current, so a scene that
	# was open but inactive used to stay inactive while this reported opened=true,
	# and every later command then targeted the previously-active scene instead.
	# Switch first: before 4.7, reloading a tab to the right of the current one
	# left the editor unable to switch to it in the same call.
	if force and was_open and EditorInterface.has_method("reload_scene_from_path"):
		if not was_active:
			EditorInterface.open_scene_from_path(normalized)
		EditorInterface.reload_scene_from_path(normalized)
		var reload_refusal := _open_failure(normalized)
		if not reload_refusal.is_empty():
			return reload_refusal
		return _open_result(normalized, true, was_active, true, true)

	EditorInterface.open_scene_from_path(normalized)
	var refusal := _open_failure(normalized)
	if not refusal.is_empty():
		return refusal
	return _open_result(normalized, true, was_active, was_open, false)


## Every scene.open success carries the same keys, so a plan can assert on any
## of them whatever state the editor was in. `active` is always true on success;
## `opened` says whether this call switched tabs.
func _open_result(path: String, opened: bool, already_active: bool, was_already_open: bool, reloaded: bool) -> Dictionary:
	return success({
		"path": path,
		"active": true,
		"opened": opened,
		"already_active": already_active,
		"was_already_open": was_already_open,
		"reloaded": reloaded,
	})


## Refuse an open that did not land, or {} when it did.
##
## `EditorInterface.open_scene_from_path` returns nothing and reports nothing, so
## a scene the editor could not load leaves the previous scene current while the
## call looks like it worked. Verified live on 4.7.2: a scene whose `ext_resource`
## path no longer exists fails to load WHOLE, the editor stays where it was, and
## `scene.open` used to answer `opened: true` for it, after which every `node.*`
## call silently targeted the scene the caller had left. (An unknown node *class*
## is different: that scene loads, with a `MissingNode` placeholder, which is what
## `scene.validate` reports.) The dead paths ride along in the error, since they
## are the usual cause and the caller cannot read them out of a tree that does
## not exist.
func _open_failure(normalized: String) -> Dictionary:
	if is_active_scene_path(normalized):
		return {}
	var now := get_edited_root()
	var active := normalize_project_path(now.scene_file_path) if now != null else ""
	var dead := _missing_ext_resources(normalized)
	return error(-32603, "The editor could not load '%s'; it is still on '%s'" % [normalized, active], {
		"path": normalized,
		"active_scene": active,
		"missing_ext_resources": dead,
		"suggestion": "A scene whose ext_resource path no longer exists fails to load whole. Repair the paths (fs.move updates references), then open it again.",
	})


## Close a scene tab: --path, or the active scene when no path is given.
##
## The counterpart every other scene command assumed existed. `scene.delete` and
## `fs.delete` both refuse a scene that is open and told the caller to close the
## tab, which nothing could do, so a throwaway scene could not be cleaned up
## without a human at the editor or a restart. `scene.create` opening what it
## writes made that the default path, which is what surfaced it.
##
## `EditorInterface.close_scene()` closes the CURRENT scene, so a named path is
## made current first, and the switch is verified before the close, because
## closing the wrong tab is unrecoverable. It discards unsaved changes SILENTLY
## (no prompt, verified live on 4.7.2), so the refusal below is the only thing
## standing between a caller and lost work: unsaved changes need an explicit
## --discard.
##
## Two version-gated APIs, both reached through EditorInterface.call() so naming
## them cannot break the group's compile on an older editor (the addon's floor is
## 4.3): `close_scene` arrived in 4.5, and `get_unsaved_scenes` in 4.7. Without
## the latter the editor cannot tell us whether the tab is dirty, so the close is
## refused without --discard rather than guessing. Nobody's work gets discarded
## on an assumption.
##
## ⚠️ Call close_scene() at most ONCE per command. Looping it over the open-scene
## list inside one frame crashed the editor (found while testing this).
func _close(params: Dictionary) -> Dictionary:
	# Ahead of everything: refusing after the make-current switch would leave the
	# editor on a tab the caller never chose, for a call that did nothing.
	if not EditorInterface.has_method("close_scene"):
		return editor_method_error("close_scene", "4.5")
	var path := optional_string(params, "path", "")
	var target := ""
	if path.is_empty():
		var root := get_edited_root()
		if root == null:
			return error_no_scene()
		target = normalize_project_path(root.scene_file_path)
		if target.is_empty():
			return error_invalid_params("The active scene has never been saved, so it has no path to close by. Save it with scene.save --path first.")
	else:
		target = normalize_project_path(path)

	if not is_scene_path_open(target):
		return error_not_found("Open scene '%s'" % target,
			"It is not open in the editor, so there is no tab to close. Open scenes: %s" % str(get_open_scene_paths()))

	var discard := optional_bool(params, "discard", false)
	var unsaved_known := EditorInterface.has_method("get_unsaved_scenes")
	var unsaved: Array = []
	if unsaved_known:
		for p: String in EditorInterface.call("get_unsaved_scenes"):
			unsaved.append(normalize_project_path(p))
	elif not discard:
		# Unknown is not clean. Closing discards without prompting, so an editor
		# that cannot report dirty tabs gets the refusal, not the benefit of the doubt.
		return error_conflict("Refusing to close '%s': this editor cannot report which scenes have unsaved changes" % target, {
			"path": target,
			"unsaved_check": "unavailable",
			"required_godot_version": "4.7",
			"missing_method": "EditorInterface.get_unsaved_scenes",
			"suggestion": "Save it with scene.save first, then pass --discard true to close it (closing does not prompt).",
		})
	var dirty: bool = target in unsaved
	if dirty and not discard:
		return error_conflict("Refusing to close '%s': it has unsaved changes" % target, {
			"path": target,
			"unsaved_scenes": unsaved,
			"suggestion": "Save it with scene.save first, or pass --discard true to close it and lose the changes (closing does not prompt).",
		})

	var was_active := is_active_scene_path(target)
	# Closing a BACKGROUND tab must not move the editor. Godot picks the neighbour
	# of the closed tab, so closing tab 0 while tab 2 was current left the editor on
	# tab 1, and every following node.* command silently targets the current scene,
	# which is the same trap scene.create's missing open was.
	var previous_active := ""
	if not was_active:
		var before := get_edited_root()
		if before != null:
			previous_active = normalize_project_path(before.scene_file_path)
		EditorInterface.open_scene_from_path(target)
	# Never close on trust: close_scene() acts on whatever is current, so if the
	# switch did not land we would silently close somebody else's tab.
	if not is_active_scene_path(target):
		var now := get_edited_root()
		return error_internal("Could not make '%s' the current scene before closing it (current: '%s')" % [
			target, normalize_project_path(now.scene_file_path) if now != null else ""])

	# Variant, not int: a dynamic call to a void method hands back null, and a typed
	# assignment would fault on exactly the older editors this gate exists for.
	var err: Variant = EditorInterface.call("close_scene")
	if err is int and (err as int) != OK:
		return error_internal("close_scene failed for '%s': %s" % [target, error_string(err as int)])

	var remaining := get_open_scene_paths()
	# Put the caller back where it was (see previous_active above). An unsaved,
	# never-saved scene has no path to return to, so that case reports honestly
	# rather than guessing at a tab.
	var restored := false
	if not previous_active.is_empty() and previous_active in remaining and not is_active_scene_path(previous_active):
		EditorInterface.open_scene_from_path(previous_active)
		restored = is_active_scene_path(previous_active)

	var root_now := get_edited_root()
	var payload := {
		"path": target,
		"closed": true,
		"was_active": was_active,
		"restored_active_scene": restored,
		"open_scenes": remaining,
		"active_scene": normalize_project_path(root_now.scene_file_path) if root_now != null else "",
	}
	if unsaved_known:
		payload["discarded_changes"] = dirty
	else:
		# No discarded_changes here rather than a false one: the editor never told
		# us, and a bool would read as an answer.
		payload["unsaved_check"] = "unavailable"
	return success(payload)


func _delete(params: Dictionary) -> Dictionary:
	var r := require_string(params, "path")
	if r[1] != null:
		return r[1]
	var path: String = r[0]
	if not FileAccess.file_exists(path):
		return error_not_found("Scene file '%s'" % path)
	if is_scene_path_open(path):
		return error_conflict("Refusing to delete open scene '%s'" % normalize_project_path(path),
			{"suggestion": "Close it first with scene.close --path %s (add --discard true if it has unsaved changes)." % normalize_project_path(path)})
	var err := DirAccess.remove_absolute(path)
	if err != OK:
		return error_internal("Failed to delete scene: %s" % error_string(err))
	# update_file on a path that no longer exists is how the editor is told to
	# forget it, and unlike scan() it has landed by the time this returns.
	notify_fs_changed(path)
	return success({"path": path, "deleted": true})


func _instance(params: Dictionary) -> Dictionary:
	# `path` is an accepted alias: every other scene command names the file --path,
	# so reaching for it here is the obvious mistake, and it used to be annotated as
	# an unknown param while the call failed on a missing scene_path.
	if not params.has("scene_path") and params.has("path"):
		params = params.duplicate()
		params["scene_path"] = params["path"]
	var r := require_string(params, "scene_path")
	if r[1] != null:
		return r[1]
	var scene_path: String = r[0]

	var root := get_edited_root()
	if root == null:
		return error_no_scene()
	if not FileAccess.file_exists(scene_path):
		return error_not_found("Scene file '%s'" % scene_path)

	var parent := find_node_by_path(optional_string(params, "parent_path", "."))
	if parent == null:
		return error_not_found("Parent node", "Use scene.tree to see available nodes")

	var packed: PackedScene = load(scene_path)
	if packed == null:
		return error_internal("Failed to load scene: %s" % scene_path)
	# GEN_EDIT_STATE_INSTANCE makes the editor treat this as a real scene
	# instance (collapsed, internal nodes owned by the instance, not local).
	var instance := packed.instantiate(PackedScene.GEN_EDIT_STATE_INSTANCE)
	var instance_name := optional_string(params, "name", "")
	if not instance_name.is_empty():
		instance.name = instance_name

	# Only the instance root is owned by the edited scene. Do NOT recurse owners
	# into the instance's internal nodes, which flattens them into duplicated
	# local nodes that clash with the instance's own content on reload.
	add_child_with_undo(parent, instance, root, "MCP: Instance %s" % scene_path)
	return success({
		"node_path": str(root.get_path_to(instance)),
		"scene_path": scene_path,
		"name": String(instance.name),
	})


func _play(params: Dictionary) -> Dictionary:
	var mode := optional_string(params, "mode", "main")  # "main", "current", or a scene path
	if mode != "main" and mode != "current" and not FileAccess.file_exists(mode):
		return error_not_found("Scene file '%s'" % mode)

	# Arm the Debug menu's two hot-reload flags for the launch, so debug.reload_scripts
	# can push edited scripts into this run. They must be on AT LAUNCH: a reload sent
	# to a run started without them silently breaks the running scripts instead of
	# updating them. The launched process keeps what it was launched with, so the
	# user's own menu goes straight back afterwards.
	var bridge: Variant = _debugger_bridge()
	var previous_flags: Dictionary = {}
	if bridge != null:
		previous_flags = bridge.arm_reload_flags()

	match mode:
		"main":
			EditorInterface.play_main_scene()
		"current":
			EditorInterface.play_current_scene()
		_:
			EditorInterface.play_custom_scene(mode)

	if bridge != null:
		bridge.restore_reload_flags(previous_flags)
		bridge.note_run(true)
	return success({"playing": true, "mode": mode, "live_reload": bridge != null})


## The debugger bridge, or null when the plugin is mid-reload or predates it.
func _debugger_bridge() -> Variant:
	if editor_plugin == null or not ("debugger_bridge" in editor_plugin):
		return null
	return editor_plugin.debugger_bridge


func _stop(_params: Dictionary) -> Dictionary:
	if not EditorInterface.is_playing_scene():
		return success({"stopped": false, "message": "No scene is currently playing"})
	EditorInterface.stop_playing_scene()
	return success({"stopped": true})


func _save(params: Dictionary) -> Dictionary:
	var root := get_edited_root()
	if root == null:
		return error_no_scene()

	var path := optional_string(params, "path", "")
	if path.is_empty():
		path = root.scene_file_path
	if path.is_empty():
		return error_invalid_params("No save path specified and scene has no existing path")
	var normalized := normalize_project_path(path)

	if is_scene_path_open(normalized) and not is_active_scene_path(normalized):
		return error_conflict("Refusing to save inactive open scene '%s'" % normalized,
			{"active_scene": normalize_project_path(root.scene_file_path),
			"suggestion": "Open the target scene tab before saving it."})

	# The router runs handlers through call_deferred, and a save inside that flush
	# opens the editor's ProgressDialog where it refuses to run: six engine errors
	# per save on 4.7.2, though the file still lands. Save on the next frame, and
	# refuse if the scene changed under the call while it waited.
	var scene_path := root.scene_file_path
	await get_tree().process_frame
	if get_edited_root() != root or root.scene_file_path != scene_path:
		var now := get_edited_root()
		return error_conflict("The active scene changed before '%s' could be saved" % normalized,
			{"active_scene": normalize_project_path(now.scene_file_path) if now != null else "",
			"suggestion": "Open the target scene tab and save again."})

	var made_dir := ensure_parent_dir(normalized)

	var err := OK
	var method := ""
	if root.scene_file_path.is_empty() or normalize_project_path(root.scene_file_path) != normalized:
		EditorInterface.save_scene_as(normalized)
		method = "save_scene_as"
	else:
		err = EditorInterface.save_scene()
		method = "save_scene"
	if err != OK:
		return error_internal("Failed to save scene via %s: %s" % [method, error_string(err)])
	# The editor's own save already tells EditorFileSystem about the file, but not
	# about a folder that did not exist a moment ago.
	if made_dir:
		await notify_fs_rescan()
	return success({"path": normalized, "saved": true, "method": method})


# --- Scene integrity validation (read-only) ---------------------------------

## Scan the open scene for integrity problems that don't surface until play,
## chiefly AnimationPlayer tracks whose node path doesn't resolve ("track doesn't
## lead to a Node") and exported/stored NodePath references that point nowhere.
## Returns {valid, issue_count, issues:[...]}. Never mutates the scene; script
## parse errors are out of scope (use script.validate).
func _validate(params: Dictionary) -> Dictionary:
	if params.has("path"):
		var requested := require_string(params, "path")
		if requested[1] != null:
			return requested[1]
		return _validate_saved_scene(normalize_project_path(requested[0]))
	var root := get_edited_root()
	if root == null:
		return error_no_scene()
	var issues: Array = []
	_validate_node(root, root, issues)
	issues.append_array(_missing_ext_resources(root.scene_file_path))
	return success({
		"scene_path": root.scene_file_path,
		"valid": issues.is_empty(),
		"issue_count": issues.size(),
		"issues": issues,
	})


## Inspect serialized SceneState, including inherited and instanced scenes.
## No Node is instantiated, so @tool node constructors cannot run and editor
## selection, tabs, and unsaved changes remain untouched.
func _validate_saved_scene(path: String) -> Dictionary:
	if not path.begins_with("res://") or path.contains(".."):
		return error_invalid_params("scene.validate path must be inside res://")
	if path.get_extension().to_lower() not in ["tscn", "scn"]:
		return error_invalid_params("scene.validate path must name a .tscn or .scn file")
	if not FileAccess.file_exists(path):
		return error_not_found("Scene file '%s'" % path)
	var issues := _missing_ext_resources(path)
	if issues.is_empty():
		var cache_mode := ResourceLoader.CACHE_MODE_IGNORE
		if ClassDB.class_has_integer_constant("ResourceLoader", "CACHE_MODE_IGNORE_DEEP"):
			cache_mode = ClassDB.class_get_integer_constant("ResourceLoader", "CACHE_MODE_IGNORE_DEEP")
		var packed := ResourceLoader.load(path, "PackedScene", cache_mode) as PackedScene
		if packed == null:
			issues.append({"type": "scene_load_error", "file": path, "detail": "Saved scene could not be loaded"})
		else:
			var nodes: Dictionary = {}
			_collect_saved_nodes(packed.get_state(), ".", nodes, issues, [])
			for node_path: String in nodes:
				var entry: Dictionary = nodes[node_path]
				var props: Dictionary = entry["properties"]
				for prop: String in props:
					var value: Variant = props[prop]
					if value is NodePath and not value.is_empty():
						var target := _saved_node_target(node_path, value)
						if target != "" and not nodes.has(target):
							issues.append({"type": "unresolved_node_path", "node": node_path, "property": prop, "path": String(value)})
				if entry["type"] == "AnimationPlayer":
					var anim_root := _saved_node_target(node_path, props.get("root_node", NodePath("..")))
					if anim_root == "":
						continue
					var libraries: Dictionary = props.get("libraries", {})
					for lib_name: String in libraries:
						var lib := libraries[lib_name] as AnimationLibrary
						if lib == null:
							continue
						for anim_name in lib.get_animation_list():
							var anim := lib.get_animation(anim_name)
							for track in anim.get_track_count():
								var track_path := anim.track_get_path(track)
								var target := _saved_node_target(anim_root, track_path)
								if target != "" and not nodes.has(target):
									issues.append({"type": "missing_animation_track", "node": node_path, "animation": String(anim_name) if lib_name == "" else lib_name + "/" + anim_name, "track": track, "track_path": String(track_path)})
	issues.append_array(_duplicate_properties(path))
	return success({"scene_path": path, "source": "disk", "valid": issues.is_empty(), "issue_count": issues.size(), "issues": issues,
		"note": "Checks saved node paths, classes, animation tracks, external resources and (in .tscn text) properties set twice in one block, without opening the scene. Absolute paths depend on the runtime tree and are not checked; use script.validate for script diagnostics."})


## A property key assigned twice inside one [node] or [sub_resource] block of a
## text scene. The loader applies both and the later one silently wins, so the
## loaded SceneState holds one value and nothing else can see the other: only
## the text can. A keep-both merge produces exactly this. Binary .scn has no
## such form.
func _duplicate_properties(path: String) -> Array:
	var out: Array = []
	if path.get_extension().to_lower() != "tscn":
		return out
	for dup: Dictionary in SceneText.duplicate_properties(FileAccess.get_file_as_string(path)):
		var issue := {
			"type": "duplicate_property",
			"file": path,
			"section": dup["section"],
			"property": dup["property"],
			"lines": dup["lines"],
			"detail": "this key is assigned %d times in one [%s] block; the loader keeps the last value and drops the others without a word" % [dup["lines"].size(), dup["section"]],
		}
		if dup.has("node"):
			issue["node"] = dup["node"]
		if dup.has("id"):
			issue["id"] = dup["id"]
		out.append(issue)
	return out


func _saved_node_target(base: String, path: NodePath) -> String:
	if path.is_absolute():
		return ""
	var names := String(path.get_concatenated_names())
	return (base + "/" + names).simplify_path().trim_prefix("./") if names != "" else base


func _collect_saved_nodes(state: SceneState, prefix: String, nodes: Dictionary, issues: Array, ancestors: Array) -> void:
	if state == null:
		return
	if ancestors.has(state) or ancestors.size() >= 64:
		issues.append({"type": "scene_recursion", "node": prefix, "detail": "Scene nesting is cyclic or exceeds 64 levels"})
		return
	var chain := ancestors.duplicate()
	chain.append(state)
	_collect_saved_nodes(state.get_base_scene_state(), prefix, nodes, issues, chain)
	for i in state.get_node_count():
		var node_path := _saved_node_target(prefix, state.get_node_path(i))
		var instance := state.get_node_instance(i)
		if instance != null:
			_collect_saved_nodes(instance.get_state(), node_path, nodes, issues, chain)
		var node_type := String(state.get_node_type(i))
		var entry: Dictionary = nodes.get(node_path, {"type": node_type, "properties": {}})
		if node_type != "":
			entry["type"] = node_type
			if not ClassDB.class_exists(node_type):
				issues.append({"type": "missing_node", "node": node_path, "original_class": node_type})
		for p in state.get_node_property_count(i):
			entry["properties"][String(state.get_node_property_name(i, p))] = state.get_node_property_value(i, p)
		nodes[node_path] = entry


func _validate_node(node: Node, root: Node, issues: Array) -> void:
	if node is AnimationPlayer:
		_validate_animations(node, root, issues)
	# A node whose class the running build no longer registers loads as a
	# MissingNode placeholder carrying the original name, and the scene opens
	# normally around it (verified live on 4.7.2). Nothing else reports it, and
	# saving the scene from that state is what makes the loss permanent. Matched
	# by class NAME so the addon's 4.3 floor is unaffected.
	if node.get_class() == "MissingNode":
		issues.append({
			"type": "missing_node",
			"node": str(root.get_path_to(node)),
			"original_class": String(node.get("original_class")),
			"detail": "the running build does not register this class; the node is a placeholder and saving the scene keeps only the placeholder",
		})
	for prop in node.get_property_list():
		var usage := int(prop.get("usage", 0))
		var ptype := int(prop.get("type", TYPE_NIL))
		if not (usage & PROPERTY_USAGE_STORAGE):
			continue
		if ptype == TYPE_OBJECT:
			var res: Variant = node.get(prop["name"])
			if res is Resource and (res as Resource).get_class() == "MissingResource":
				issues.append({
					"type": "missing_resource",
					"node": str(root.get_path_to(node)),
					"property": String(prop["name"]),
					"original_class": String((res as Resource).get("original_class")),
					"detail": "the running build does not register this resource class; the property holds a placeholder",
				})
			continue
		if ptype != TYPE_NODE_PATH:
			continue
		var np: NodePath = node.get(prop["name"])
		if np == null or np.is_empty():
			continue
		if node.get_node_or_null(np) == null:
			issues.append({
				"type": "unresolved_node_path",
				"node": str(root.get_path_to(node)),
				"property": String(prop["name"]),
				"path": String(np),
			})
	for child in node.get_children():
		_validate_node(child, root, issues)


## Every ext_resource path in a scene or resource file that is not on disk.
##
## This reads the FILE rather than the loaded tree, and it has to: a scene whose
## ext_resource path no longer exists does not load at all on 4.7 (verified
## live), so by the time there is a tree to walk, the broken case is the one that
## never got here. Reading the text also lets scene.open explain a refusal for a
## scene it could not load. Quoted spans only, so a comment mentioning a path
## cannot produce a finding.
func _missing_ext_resources(scene_path: String) -> Array:
	var out: Array = []
	if scene_path.is_empty() or not FileAccess.file_exists(scene_path):
		return out
	for ref: Dictionary in SceneText.missing_ext_resources(FileAccess.get_file_as_string(scene_path)):
		out.append({
			"type": "missing_ext_resource",
			"file": scene_path,
			"line": ref["line"],
			"path": ref["path"],
			"detail": "the file this scene references no longer exists; a scene with a dead ext_resource fails to load whole",
		})
	return out


func _validate_animations(player: AnimationPlayer, root: Node, issues: Array) -> void:
	var anim_root: Node = player.get_node_or_null(player.root_node)
	if anim_root == null:
		anim_root = player
	for lib_name in player.get_animation_library_list():
		var lib := player.get_animation_library(lib_name)
		if lib == null:
			continue
		for anim_name in lib.get_animation_list():
			var anim := lib.get_animation(anim_name)
			if anim == null:
				continue
			for ti in range(anim.get_track_count()):
				var tpath := String(anim.track_get_path(ti))
				var colon := tpath.find(":")
				var node_part := tpath.substr(0, colon) if colon >= 0 else tpath
				if node_part.is_empty():
					continue
				if anim_root.get_node_or_null(NodePath(node_part)) == null:
					var qual: String = anim_name if String(lib_name).is_empty() else "%s/%s" % [lib_name, anim_name]
					issues.append({
						"type": "missing_animation_track",
						"node": str(root.get_path_to(player)),
						"animation": qual,
						"track": ti,
						"track_path": tpath,
						"detail": "track node path does not resolve under the player's root_node",
					})


func get_command_docs() -> Dictionary:
	return {
		"scene.tree": {
			"description": "Return the edited scene's node tree (names, types, and paths relative to the root).",
			"params": [
				doc_param("max_depth", "int", false, "Max depth to descend (-1 = unlimited, the default)."),
			],
		},
		"scene.content": {
			"description": "Read a scene file's raw text from disk by --path (does not open it in the editor).",
			"params": [
				doc_param("path", "String", true, "res:// path to a .tscn/.scn file."),
			],
		},
		"scene.create": {
			"description": "Create a new scene file with a fresh root of --root-type, save it to --path, and open it as the edited scene (the result reports active_scene). Pass --open=false to write the file without touching the editor's current scene.",
			"params": [
				doc_param("path", "String", true, "res:// path to write the scene to."),
				doc_param("root_type", "String", false, "Root node class (default 'Node2D')."),
				doc_param("root_name", "String", false, "Root node name (default the file basename)."),
				doc_param("open", "bool", false, "Open the new scene in the editor and make it current (default true)."),
			],
		},
		"scene.open": {
			"description": "Open a scene in the editor and make it the edited scene. Idempotent on the already-active scene; --force reloads from disk, discarding unsaved edits.",
			"params": [
				doc_param("path", "String", true, "res:// path to the scene."),
				doc_param("force", "bool", false, "Reload from disk even if already open/active (discards unsaved edits)."),
			],
		},
		"scene.close": {
			"description": "Close a scene tab: --path, or the active scene when no path is given. The way to release a scene that scene.delete / fs.delete / fs.move refuse because it is open. Closing DISCARDS unsaved changes without prompting, so a scene with unsaved changes is refused (-32009) unless --discard true. Closing a background tab keeps the current scene current (reported as restored_active_scene); the result also lists the remaining open_scenes and the resulting active_scene. Needs Godot 4.5+ (EditorInterface.close_scene); below 4.7 the editor cannot report unsaved scenes, so every close is refused without --discard and the result carries unsaved_check: \"unavailable\" in place of discarded_changes.",
			"params": [
				doc_param("path", "String", false, "res:// path of the open scene to close (default the active scene)."),
				doc_param("discard", "bool", false, "Close even with unsaved changes, losing them (default false)."),
			],
		},
		"scene.delete": {
			"description": "Delete a scene file from disk (refuses a scene currently open in the editor; close it with scene.close first).",
			"params": [
				doc_param("path", "String", true, "res:// path to the scene."),
			],
		},
		"scene.instance": {
			"description": "Instance an existing scene (--scene-path, or --path as an alias) as a child under --parent-path in the edited scene. Undoable.",
			"params": [
				doc_param("scene_path", "String", true, "res:// path to the scene to instance (--path is accepted as an alias)."),
				doc_param("parent_path", "NodePath", false, "Parent to add under, relative to the root (default '.')."),
				doc_param("name", "String", false, "Name for the instance node."),
			],
		},
		"scene.play": {
			"description": "Run the project. --mode 'main' (default), 'current' (the edited scene), or a res:// scene path to run a specific scene. Launches with the Debug menu's two hot-reload flags armed (the user's own settings are restored right after), so debug.reload_scripts can push edited scripts into the run.",
			"params": [
				doc_param("mode", "String", false, "'main', 'current', or a res:// scene path (default 'main')."),
			],
		},
		"scene.stop": {
			"description": "Stop the currently playing scene (a no-op if nothing is playing).",
		},
		"scene.save": {
			"description": "Save the edited scene. --path saves to a new path (save-as); otherwise saves in place. Refuses to save an inactive open scene.",
			"params": [
				doc_param("path", "String", false, "res:// path to save to (default the scene's current path)."),
			],
		},
		"scene.validate": {
			"description": "Validate the active scene, or a saved scene by path without switching tabs or changing unsaved work. Checks node paths, animation tracks, missing classes and external resources; saved .tscn mode also reports a property key set twice in one [node] or [sub_resource] block, with the line of each. Saved mode inspects serialized state without instantiating nodes; absolute runtime paths and script diagnostics are outside its scope.",
			"params": [doc_param("path", "String", false, "Saved .tscn/.scn under res:// to inspect from disk. Omit to validate the active scene including unsaved changes.")],
		},
	}
