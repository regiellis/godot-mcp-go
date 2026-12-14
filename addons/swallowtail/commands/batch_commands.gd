@tool
extends "res://addons/swallowtail/commands/base_command.gd"

const SceneText := preload("res://addons/swallowtail/utils/scene_text.gd")

## Bulk scene queries and mutations: find nodes/signals, set properties across
## many nodes (live or across closed scenes on disk), batch-create nodes and
## inspect resource dependencies. Scene mutations go through UndoRedo.


func get_commands() -> Dictionary:
	return {
		"batch.find_nodes_by_type": _find_nodes_by_type,
		"batch.find_signal_connections": _find_signal_connections,
		"batch.set_property": _set_property,
		"batch.add_nodes": _add_nodes,
		"batch.find_node_references": _find_node_references,
		"batch.scene_dependencies": _scene_dependencies,
		"batch.cross_scene_set_property": _cross_scene_set_property,
	}


func _find_nodes_by_type(params: Dictionary) -> Dictionary:
	var r := require_string(params, "type")
	if r[1] != null:
		return r[1]
	var type_name: String = r[0]
	var resolved := resolve_node_type(type_name)
	if resolved[1] != null:
		return resolved[1]
	var matcher: Dictionary = resolved[0]

	var root := get_edited_root()
	if root == null:
		return error_no_scene()

	var recursive := optional_bool(params, "recursive", true)
	var matches: Array = []
	_search_by_type(root, root, matcher, recursive, matches)

	return success({"type": type_name, "matches": matches, "count": matches.size()})


func _search_by_type(node: Node, root: Node, matcher: Dictionary, recursive: bool, matches: Array) -> void:
	if node_matches_type(node, matcher):
		matches.append({
			"name": String(node.name),
			"path": str(root.get_path_to(node)),
			"type": node.get_class(),
		})
	if recursive:
		for child in node.get_children():
			_search_by_type(child, root, matcher, recursive, matches)


func _find_signal_connections(params: Dictionary) -> Dictionary:
	var root := get_edited_root()
	if root == null:
		return error_no_scene()

	var signal_filter := optional_string(params, "signal_name", "")
	var node_filter := optional_string(params, "node_path", "")

	var connections: Array = []
	_collect_signals(root, root, signal_filter, node_filter, connections)

	return success({"connections": connections, "count": connections.size()})


func _collect_signals(node: Node, root: Node, signal_filter: String, node_filter: String, connections: Array) -> void:
	var node_path := str(root.get_path_to(node))

	if node_filter.is_empty() or node_path.contains(node_filter):
		for sig_info: Dictionary in node.get_signal_list():
			var sig_name: String = sig_info["name"]
			if not signal_filter.is_empty() and not sig_name.contains(signal_filter):
				continue
			for conn: Dictionary in node.get_signal_connection_list(sig_name):
				var callable: Callable = conn["callable"]
				connections.append({
					"source": node_path,
					"signal": sig_name,
					"target": str(root.get_path_to(callable.get_object())),
					"method": callable.get_method(),
				})

	for child in node.get_children():
		_collect_signals(child, root, signal_filter, node_filter, connections)


func _set_property(params: Dictionary) -> Dictionary:
	var r := require_string(params, "type")
	if r[1] != null:
		return r[1]
	var type_name: String = r[0]
	var resolved := resolve_node_type(type_name)
	if resolved[1] != null:
		return resolved[1]
	var matcher: Dictionary = resolved[0]

	var rp := require_string(params, "property")
	if rp[1] != null:
		return rp[1]
	var property: String = rp[0]

	if not params.has("value"):
		return error_invalid_params("Missing required parameter: value")
	var value: Variant = _eval_value(params["value"])

	var root := get_edited_root()
	if root == null:
		return error_no_scene()

	var affected: Array = []
	var changes: Array = []
	_collect_property_changes(root, root, matcher, property, value, affected, changes)
	if not changes.is_empty():
		_apply_changes_with_undo(changes, property, "MCP: Batch set %s" % property)

	return success({"property": property, "affected": affected, "count": affected.size()})


func _collect_property_changes(node: Node, root: Node, matcher: Dictionary, property: String, value: Variant, affected: Array, changes: Array) -> void:
	if node_matches_type(node, matcher):
		if property in node:
			affected.append(str(root.get_path_to(node)))
			changes.append({"node": node, "old_value": node.get(property), "new_value": value})
	for child in node.get_children():
		_collect_property_changes(child, root, matcher, property, value, affected, changes)


func _add_nodes(params: Dictionary) -> Dictionary:
	if not params.has("nodes") or not params["nodes"] is Array:
		return error_invalid_params("Missing required parameter: nodes (Array)")

	var nodes_data: Array = params["nodes"]
	if nodes_data.is_empty():
		return error_invalid_params("nodes array is empty")

	var root := get_edited_root()
	if root == null:
		return error_no_scene()

	var created: Array = []
	var errors: Array = []

	for i: int in nodes_data.size():
		var entry: Dictionary = nodes_data[i]

		if not entry.has("type") or not entry["type"] is String:
			errors.append({"index": i, "error": "Missing or invalid 'type'"})
			continue

		var type: String = entry["type"]
		if not ClassDB.class_exists(type):
			errors.append({"index": i, "error": "Unknown node type: %s" % type})
			continue

		var parent_path: String = entry["parent_path"] if entry.has("parent_path") and entry["parent_path"] is String else "."
		var node_name: String = entry["name"] if entry.has("name") and entry["name"] is String else ""
		var properties: Dictionary = entry["properties"] if entry.has("properties") and entry["properties"] is Dictionary else {}

		var parent := find_node_by_path(parent_path)
		if parent == null:
			errors.append({"index": i, "error": "Parent node '%s' not found" % parent_path})
			continue

		var node: Node = ClassDB.instantiate(type)
		if not node_name.is_empty():
			node.name = node_name

		# A refused coercion fails only this entry: batch reports per-index errors
		# and keeps going, so one bad property must not abort the rest of the run.
		var props := apply_initial_properties(node, properties)
		if not props["failures"].is_empty():
			node.free()
			errors.append({"index": i, "error": "Could not set properties", "failed": props["failures"]})
			continue

		add_child_with_undo(parent, node, root, "MCP: Batch add %s" % type)

		created.append({
			"index": i,
			"type": type,
			"name": String(node.name),
			"parent": parent_path,
			"node_path": str(root.get_path_to(node)),
		})

	var result := {"created": created, "count": created.size()}
	if not errors.is_empty():
		result["errors"] = errors
	return success(result)


func _find_node_references(params: Dictionary) -> Dictionary:
	var r := require_string(params, "pattern")
	if r[1] != null:
		return r[1]
	var pattern: String = r[0]

	var matches: Array = []
	_search_files_for_pattern("res://", pattern, matches, 100)

	return success({"pattern": pattern, "matches": matches, "count": matches.size()})


func _search_files_for_pattern(path: String, pattern: String, matches: Array, max_results: int) -> void:
	if matches.size() >= max_results:
		return
	var dir := DirAccess.open(path)
	if dir == null:
		return
	dir.list_dir_begin()
	var file_name := dir.get_next()
	while not file_name.is_empty() and matches.size() < max_results:
		if file_name.begins_with("."):
			file_name = dir.get_next()
			continue
		var full_path := path.path_join(file_name)
		if dir.current_is_dir():
			_search_files_for_pattern(full_path, pattern, matches, max_results)
		elif file_name.get_extension() in ["tscn", "gd", "tres", "gdshader"]:
			var file := FileAccess.open(full_path, FileAccess.READ)
			if file != null:
				var content := file.get_as_text()
				file.close()
				if content.contains(pattern):
					var lines := content.split("\n")
					var line_matches: Array = []
					for i in lines.size():
						if lines[i].contains(pattern):
							line_matches.append(i + 1)
							if line_matches.size() >= 5:
								break
					matches.append({"file": full_path, "lines": line_matches})
		file_name = dir.get_next()
	dir.list_dir_end()


func _cross_scene_set_property(params: Dictionary) -> Dictionary:
	var r := require_string(params, "type")
	if r[1] != null:
		return r[1]
	var type_name: String = r[0]
	var resolved := resolve_node_type(type_name)
	if resolved[1] != null:
		return resolved[1]
	var matcher: Dictionary = resolved[0]

	var rp := require_string(params, "property")
	if rp[1] != null:
		return rp[1]
	var property: String = rp[0]

	if not params.has("value"):
		return error_invalid_params("Missing required parameter: value")
	var value: Variant = _eval_value(params["value"])

	var path_filter := normalize_project_path(optional_string(params, "path_filter", "res://"))
	var exclude_addons := optional_bool(params, "exclude_addons", true)
	var force := optional_bool(params, "force", false)
	var dry_run := optional_bool(params, "dry_run", not force)
	if not dry_run and not force:
		return error_invalid_params("cross_scene_set_property requires force=true when dry_run=false")

	var scene_files: Array = []
	var files_err := _scene_files_for_filter(path_filter, exclude_addons, scene_files)
	if not files_err.is_empty():
		return files_err

	var scenes_affected: Array = []
	var skipped_open_scenes: Array = []
	var unloadable_scenes: Array = []
	var skipped_no_match := 0
	var loaded_scenes := 0
	var total_nodes := 0

	for scene_path: String in scene_files:
		var normalized := normalize_project_path(scene_path)

		if is_scene_path_open(normalized):
			if is_active_scene_path(normalized) and force and not dry_run:
				var root := get_edited_root()
				var live_changes: Array = []
				var live_affected: Array = []
				_collect_property_changes(root, root, matcher, property, value, live_affected, live_changes)
				if not live_changes.is_empty():
					_apply_changes_with_undo(live_changes, property, "MCP: Cross-scene set %s" % property)
					scenes_affected.append({
						"scene": normalized,
						"nodes": live_affected,
						"count": live_affected.size(),
						"mode": "live_open_scene",
					})
					total_nodes += live_affected.size()
			else:
				var reason := "open scene skipped during dry_run" if dry_run else "open scene is not the active editor scene"
				skipped_open_scenes.append({"scene": normalized, "reason": reason})
			continue

		# Read the text before loading anything: a preview promises to change
		# nothing, and loading a broken scene writes its errors into the
		# editor's Output panel on every run.
		var text := FileAccess.get_file_as_string(scene_path)
		var summary := SceneText.node_header_summary(text)
		if not summary["has_instances"] and not SceneText.any_type_matches(summary["types"], String(matcher["native"])):
			skipped_no_match += 1
			continue
		var missing := SceneText.missing_ext_resources(text)
		if not missing.is_empty():
			unloadable_scenes.append({"scene": normalized, "reason": "missing_ext_resource", "missing": missing,
				"detail": "not loaded: the scene references files that are not on disk, and writing it back would drop those references"})
			continue

		loaded_scenes += 1
		var logger := start_error_capture()
		var packed := ResourceLoader.load(scene_path) as PackedScene
		# The edit state is what lets pack() tell a value the scene inherits from
		# one it overrides. A plain instantiate() drops it, and packing then bakes
		# every child value in and turns an inherited scene into a standalone copy.
		var instance: Node = packed.instantiate(PackedScene.GEN_EDIT_STATE_MAIN) if packed != null else null
		var load_errors: Array = []
		for entry: Dictionary in stop_error_capture(logger):
			if entry.get("kind", "error") != "warning":
				load_errors.append(String(entry.get("message", "")))
		if packed == null or instance == null or not load_errors.is_empty():
			if instance != null:
				instance.free()
			var reason := "load_failed" if packed == null else ("instantiate_failed" if instance == null else "load_errors")
			unloadable_scenes.append({"scene": normalized, "reason": reason, "errors": load_errors,
				"detail": "skipped: the scene did not load cleanly, and packing a partly loaded scene would save the loss"})
			continue

		var affected: Array = []
		var changes: Array = []
		_collect_property_changes(instance, instance, matcher, property, value, affected, changes)

		if not changes.is_empty():
			if not dry_run:
				var guard := guard_offline_scene_save(normalized)
				if not guard.is_empty():
					instance.free()
					return guard
				for change: Dictionary in changes:
					(change["node"] as Node).set(property, value)
				var new_packed := PackedScene.new()
				var pack_err := new_packed.pack(instance)
				if pack_err != OK:
					instance.free()
					return error_internal("Failed to pack scene '%s': %s" % [normalized, error_string(pack_err)])
				var save_err := save_resource(new_packed, normalized)
				if save_err != OK:
					instance.free()
					return error_internal("Failed to save scene '%s': %s" % [normalized, error_string(save_err)])
			scenes_affected.append({
				"scene": normalized,
				"nodes": affected,
				"count": affected.size(),
				"mode": "dry_run" if dry_run else "offline_saved",
			})
			total_nodes += affected.size()

		instance.free()

	var written: Array = []
	for entry: Dictionary in scenes_affected:
		if entry["mode"] == "offline_saved":
			written.append(entry["scene"])
	var dependents := {}
	if not written.is_empty():
		notify_fs_changed(written)
		dependents = _refresh_open_dependents(written)

	var out := {
		"type": type_name,
		"property": property,
		"dry_run": dry_run,
		"force": force,
		"path_filter": path_filter,
		"scenes_affected": scenes_affected,
		"skipped_open_scenes": skipped_open_scenes,
		"unloadable_scenes": unloadable_scenes,
		"scanned_scenes": scene_files.size(),
		"skipped_no_match": skipped_no_match,
		"loaded_scenes": loaded_scenes,
		"total_scenes": scenes_affected.size(),
		"total_nodes": total_nodes,
		"message": "Dry run only. Re-run with force=true and dry_run=false to write closed scenes and live-edit the active open scene." if dry_run else "Changes applied.",
	}
	out.merge(dependents)
	return success(out)


## An open scene keeps the instances it loaded, so one holding a scene this
## command just wrote still shows the old values. Reload the open scenes with no
## unsaved changes, and report the others, whose edits a reload would discard.
## Before 4.7 the editor cannot say which those are, so all of them are reported.
func _refresh_open_dependents(written: Array) -> Dictionary:
	var unsaved_known := EditorInterface.has_method("get_unsaved_scenes")
	var unsaved: Array = []
	if unsaved_known:
		for p: String in EditorInterface.call("get_unsaved_scenes"):
			unsaved.append(normalize_project_path(p))
	var reloaded: Array = []
	var stale: Array = []
	for scene: String in get_open_scene_paths():
		var uses := _depends_on_any(scene, written, {})
		if not uses and is_active_scene_path(scene):
			# An instance added since the last save is in the tree and not in the file.
			for node: Node in walk_tree(get_edited_root()):
				var from := node.scene_file_path
				if node != get_edited_root() and not from.is_empty() and (from in written or _depends_on_any(from, written, {})):
					uses = true
					break
		if not uses:
			continue
		if unsaved_known and scene not in unsaved:
			EditorInterface.reload_scene_from_path(scene)
			reloaded.append(scene)
		else:
			stale.append(scene)
	var out := {}
	if not reloaded.is_empty():
		out["reloaded_scenes"] = reloaded
	if not stale.is_empty():
		out["stale_open_scenes"] = stale
		out["suggestion"] = "The scenes in stale_open_scenes are open, instance a scene this call wrote, and %s, so they still show the old values. Save each with scene.save, then run scene.open --path <scene> --force." % (
			"have unsaved changes" if unsaved_known else "may have unsaved changes (this editor cannot say)")
	return out


## Whether `path` reaches one of `targets` through the scenes it references.
func _depends_on_any(path: String, targets: Array, seen: Dictionary) -> bool:
	if seen.has(path) or not FileAccess.file_exists(path):
		return false
	seen[path] = true
	for dep: String in ResourceLoader.get_dependencies(path):
		# "uid://...::::res://..." or a bare path, by engine version and file.
		var parts := dep.split("::", false)
		var target := normalize_project_path(parts[parts.size() - 1])
		if not is_scene_resource_path(target):
			continue
		if target in targets or _depends_on_any(target, targets, seen):
			return true
	return false


## Resolve path_filter to the scenes it names: every .tscn under a folder, or
## the one .tscn it names. Anything else is refused, because an empty scan of
## a path that is not a folder used to answer total_scenes 0 with no warning.
func _scene_files_for_filter(path_filter: String, exclude_addons: bool, files: Array) -> Dictionary:
	if not path_filter.begins_with("res://") or path_filter.trim_prefix("res://").contains(".."):
		return error_invalid_params("path_filter must be a folder or a .tscn file inside res:// (got '%s')" % path_filter)
	if DirAccess.dir_exists_absolute(path_filter):
		_collect_scene_files(path_filter, files, exclude_addons)
		return {}
	if path_filter.get_extension().to_lower() == "tscn":
		if not FileAccess.file_exists(path_filter):
			return error_not_found("Scene file '%s'" % path_filter)
		files.append(path_filter)
		return {}
	if FileAccess.file_exists(path_filter):
		return error_invalid_params("path_filter '%s' is a file but not a .tscn scene; pass a folder or one .tscn file" % path_filter)
	return error_not_found("path_filter folder '%s'" % path_filter, "Pass a folder under res:// or one .tscn file.")


func _collect_scene_files(path: String, files: Array, exclude_addons: bool) -> void:
	var dir := DirAccess.open(path)
	if dir == null:
		return
	dir.list_dir_begin()
	var file_name := dir.get_next()
	while not file_name.is_empty():
		if file_name.begins_with("."):
			file_name = dir.get_next()
			continue
		var full_path := path.path_join(file_name)
		if dir.current_is_dir():
			if exclude_addons and file_name == "addons":
				file_name = dir.get_next()
				continue
			_collect_scene_files(full_path, files, exclude_addons)
		elif file_name.get_extension() == "tscn":
			files.append(full_path)
		file_name = dir.get_next()
	dir.list_dir_end()


func _apply_changes_with_undo(changes: Array, property: String, action_name: String) -> void:
	var undo_redo := get_undo_redo()
	undo_redo.create_action(action_name)
	for change: Dictionary in changes:
		var node: Node = change["node"]
		undo_redo.add_do_property(node, property, change["new_value"])
		undo_redo.add_undo_property(node, property, change["old_value"])
	undo_redo.commit_action()


func _scene_dependencies(params: Dictionary) -> Dictionary:
	var r := require_string(params, "path")
	if r[1] != null:
		return r[1]
	var path: String = r[0]

	if not FileAccess.file_exists(path):
		return error_not_found("File '%s'" % path)

	var dependencies: Array = []
	for dep: String in ResourceLoader.get_dependencies(path):
		var parts := dep.split("::")
		dependencies.append({
			"path": parts[0] if parts.size() > 0 else dep,
			"type": parts[2] if parts.size() > 2 else "",
		})

	return success({"path": path, "dependencies": dependencies, "count": dependencies.size()})


## Parse a loosely-typed wire value into a Godot type (auto-inferred), matching the
## rest of the command surface. Uses PropertyParser rather than Expression.execute(),
## which would evaluate arbitrary GDScript at edit time and misparse bare identifiers.
func _eval_value(value: Variant) -> Variant:
	return PropertyParser.parse_value(value)


func get_command_docs() -> Dictionary:
	return {
		"batch.find_nodes_by_type": {
			"description": "Find nodes in the edited scene matching an engine class or a script class_name, subclasses included. An unknown name is refused.",
			"params": [
				doc_param("type", "String", true, "Node class to match: an engine class such as 'Sprite2D', or a script class_name."),
				doc_param("recursive", "bool", false, "Recurse into the whole tree (default true)."),
			],
		},
		"batch.find_signal_connections": {
			"description": "List signal connections in the edited scene (source, signal, target, method), optionally filtered by signal name and/or node-path substring.",
			"params": [
				doc_param("signal_name", "String", false, "Only signals whose name contains this."),
				doc_param("node_path", "String", false, "Only source nodes whose path contains this."),
			],
		},
		"batch.set_property": {
			"description": "Set one property on every node of a given class in the edited scene, in one undo action. --value is type-inferred. Undoable.",
			"params": [
				doc_param("type", "String", true, "Node class to match: an engine class or a script class_name. An unknown name is refused."),
				doc_param("property", "String", true, "Property to set (only on nodes that have it)."),
				doc_param("value", "JSON", true, "Value (scalar, JSON, or Godot literal string), type-inferred."),
			],
		},
		"batch.add_nodes": {
			"description": "Create multiple nodes in the edited scene from one array; per-entry failures are reported, not fatal. Undoable.",
			"params": [
				doc_param("nodes", "Array", true, "JSON array of {type, parent_path?, name?, properties?} entries."),
			],
		},
		"batch.find_node_references": {
			"description": "Search project files (.tscn/.gd/.tres/.gdshader) for a literal string, returning matching files and line numbers (capped at 100 files).",
			"params": [
				doc_param("pattern", "String", true, "Literal text to search for."),
			],
		},
		"batch.scene_dependencies": {
			"description": "List a resource/scene's dependencies (path + type) via ResourceLoader.get_dependencies.",
			"params": [
				doc_param("path", "String", true, "File whose dependencies to list."),
			],
		},
		"batch.cross_scene_set_property": {
			"description": "Set a property on every matching-class node across scenes on disk (and live-edit the active open scene). Dry-run by default; writing needs --force with --dry-run=false. Skips open non-active scenes. A closed scene is loaded only when its text names a matching node type or instances another scene; one that references missing files, or logs errors while loading, is skipped and listed in unloadable_scenes rather than written. An open scene that instances a written one is reloaded (reloaded_scenes), unless it has unsaved changes or the editor is older than 4.7, when stale_open_scenes names it.",
			"params": [
				doc_param("type", "String", true, "Node class to match: an engine class or a script class_name. An unknown name is refused."),
				doc_param("property", "String", true, "Property to set."),
				doc_param("value", "JSON", true, "Value (type-inferred)."),
				doc_param("path_filter", "String", false, "Folder to scan, or one .tscn file to target (default res://). A path that is neither is refused."),
				doc_param("exclude_addons", "bool", false, "Skip the addons/ folder (default true)."),
				doc_param("force", "bool", false, "Required (with dry_run=false) to actually write."),
				doc_param("dry_run", "bool", false, "Preview only (defaults to true unless --force)."),
			],
		},
	}
