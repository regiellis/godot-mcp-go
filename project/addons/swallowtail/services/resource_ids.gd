@tool
extends RefCounted

## Random ids for new built-in and external resources, stamped before a save.
##
## Since 4.4 the text and binary savers re-seed the scene-unique-id generator
## with a hash of the save path (resource_format_text.cpp, "deterministic for
## importers"), so the Nth new sub-resource gets the same id in every checkout
## of a project. Two branches that each add one to the same scene collide: git
## folds identical blocks into one resource both nodes then share, and differing
## blocks meet as a conflict that reads as one resource with two values. The
## saver keeps an id a resource already carries, so stamping new resources with a
## random id first removes the collision and leaves every existing id, and every
## diff, as it was. External resources take their id from get_id_for_path(scene),
## which the saver reuses the same way. Only 4.4 and later need this: 4.3's ids
## were already random, and it has no get_id_for_path, so the 4.4+ calls go
## through call() and this file still parses at the floor.

const _ALPHABET := "abcdefghijklmnopqrstuvwxyz0123456789"
const SETTING := "swallowtail/scene/random_resource_ids"

static var _rng: RandomNumberGenerator = null


static func supported() -> bool:
	return ClassDB.class_has_method("Resource", "get_id_for_path")


## Stamp every resource reachable from the scene under `root`, to be saved at
## `scene_path`. Returns {"sub_resources": n, "ext_resources": n} stamped.
static func stamp_scene(root: Node, scene_path: String) -> Dictionary:
	var counts := {"sub_resources": 0, "ext_resources": 0}
	if root == null or not supported():
		return counts
	var seen := {}
	var stack: Array[Node] = [root]
	while not stack.is_empty():
		var node: Node = stack.pop_back()
		if node != root and not node.scene_file_path.is_empty():
			_stamp_resource(ResourceLoader.load(node.scene_file_path), scene_path, seen, counts)
		_walk_object(node, scene_path, seen, counts)
		for child in node.get_children():
			stack.append(child)
	return counts


## Stamp the resources inside a resource about to be written with
## ResourceSaver.save: a PackedScene's node properties and instances, or any
## other resource's own properties. The resource itself is the file's main
## resource, so it takes no id.
static func stamp_file(res: Resource, path: String) -> Dictionary:
	var counts := {"sub_resources": 0, "ext_resources": 0}
	if res == null or not supported():
		return counts
	var seen := {res.get_instance_id(): true}
	if res is PackedScene:
		var state: SceneState = (res as PackedScene).get_state()
		for i in state.get_node_count():
			var instance: PackedScene = state.get_node_instance(i)
			if instance != null:
				_stamp_resource(instance, path, seen, counts)
			for j in state.get_node_property_count(i):
				_walk_value(state.get_node_property_value(i, j), path, seen, counts)
	else:
		_walk_object(res, path, seen, counts)
	return counts


static func _walk_object(obj: Object, path: String, seen: Dictionary, counts: Dictionary) -> void:
	for prop: Dictionary in obj.get_property_list():
		if not (int(prop["usage"]) & PROPERTY_USAGE_STORAGE):
			continue
		var type := int(prop["type"])
		if type == TYPE_OBJECT or type == TYPE_ARRAY or type == TYPE_DICTIONARY:
			_walk_value(obj.get(prop["name"]), path, seen, counts)


static func _walk_value(value: Variant, path: String, seen: Dictionary, counts: Dictionary) -> void:
	if value is Resource:
		_stamp_resource(value, path, seen, counts)
	elif value is Array:
		for item: Variant in value:
			_walk_value(item, path, seen, counts)
	elif value is Dictionary:
		for key: Variant in value:
			_walk_value(key, path, seen, counts)
			_walk_value(value[key], path, seen, counts)


static func _stamp_resource(res: Resource, path: String, seen: Dictionary, counts: Dictionary) -> void:
	if res == null or seen.has(res.get_instance_id()):
		return
	seen[res.get_instance_id()] = true
	var res_path := res.resource_path
	if res_path.is_empty() or res_path.contains("::"):
		if res.get_scene_unique_id().is_empty():
			res.set_scene_unique_id(res.get_class() + "_" + _token())
			counts["sub_resources"] += 1
		_walk_object(res, path, seen, counts)
	elif not path.is_empty() and str(res.call("get_id_for_path", path)).is_empty():
		# The numeric prefix only orders the ext_resource lines; the token is the id.
		res.call("set_id_for_path", path, "%d_%s" % [int(counts["ext_resources"]) + 1, _token()])
		counts["ext_resources"] += 1


static func _token() -> String:
	if _rng == null:
		_rng = RandomNumberGenerator.new()
		_rng.randomize()
		# Two editors started in the same tick still differ by process id.
		_rng.seed = hash([_rng.seed, OS.get_process_id(), Time.get_ticks_usec(), Time.get_unix_time_from_system()])
	var token := ""
	for i in 5:
		token += _ALPHABET[_rng.randi() % _ALPHABET.length()]
	return token
