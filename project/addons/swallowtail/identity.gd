extends RefCounted

static func env(name: String) -> String:
	var value := OS.get_environment(name)
	if not value.is_empty():
		return value
	return OS.get_environment(name.replace("SWALLOWTAIL_", "GODOT_MCP_"))

static func setting(name: String, fallback: Variant) -> Variant:
	if ProjectSettings.has_setting(name):
		return ProjectSettings.get_setting(name)
	return ProjectSettings.get_setting(name.replace("swallowtail/", "godot_mcp/"), fallback)

## Suffix for the game IPC file names. user:// is named after config/name, so
## two checkouts of one project (worktrees running agents in parallel) share it,
## and before this every editor's request was answered by whichever game polled
## first. The editor and the game it launched see the same absolute res:// path,
## so each side derives the same suffix with nothing passed between them.
static func ipc_suffix() -> String:
	return "_" + ProjectSettings.globalize_path("res://").md5_text().substr(0, 12)

## The folder name Godot gives a project's user:// data, from its name: a copy of
## OS::get_safe_dir_name (core/os/os.cpp, unchanged 4.3 to 4.8), which is not
## bound. An approximation here sends the editor's game IPC to a folder the game
## never reads. scripts/test-user-dir-name.gd holds it to the engine, and the Go
## CLI has its own copy (internal/client/game_discovery.go safeDirName).
static func safe_dir_name(project_name: String) -> String:
	var dir_name := project_name.strip_edges()
	if dir_name == ".":
		dir_name = "dot"
	elif dir_name == "..":
		dir_name = "twodots"
	for invalid in [":", "*", "?", "\"", "<", ">", "|", "/", "\\"]:
		dir_name = dir_name.replace(invalid, "-")
	return dir_name.rstrip(".")
