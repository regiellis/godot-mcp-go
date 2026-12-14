@tool
extends RefCounted

## Text edits for script.edit and shader.edit that respect the file's own line
## endings. Pure and static, so scripts/test-text-edit.gd drives them with no
## editor.
##
## A caller cannot see which ending a file uses, and a CRLF checkout is ordinary
## on Windows. A "\n" search used to find nothing there, and text inserted with
## "\n" left the file mixed. So a file that is CRLF throughout is edited as LF and
## converted back, and a file already mixed is matched exactly as given.


## The file's one line ending, "\n" or "\r\n", or "" when it mixes them.
static func ending(text: String) -> String:
	var crlf := text.count("\r\n")
	if crlf == 0:
		return "\n"
	return "\r\n" if crlf == text.count("\n") else ""


static func to_lf(text: String) -> String:
	return text.replace("\r\n", "\n")


## Apply a [{search, replace, regex?}] list in order. Returns {content, changes,
## unmatched, error}: `changes` counts the entries that matched, `unmatched` holds
## the indexes that did not, and `error` is a message for a list that cannot run.
## Nothing is written here, so an error leaves the file alone.
static func replace_all(original: String, replacements: Array) -> Dictionary:
	var eol := ending(original)
	var content := to_lf(original) if eol == "\r\n" else original
	var changes := 0
	var unmatched: Array = []
	for i in replacements.size():
		var entry: Variant = replacements[i]
		if not entry is Dictionary or str(entry.get("search", "")).is_empty():
			return _failed(original, "replacements[%d] needs an object with a non-empty 'search'" % i)
		var search := str(entry["search"])
		var replace := str(entry.get("replace", ""))
		if not eol.is_empty():
			search = to_lf(search)
			replace = to_lf(replace)
		if entry.get("regex", false):
			# The pattern may spell the ending as an escape; the text it runs on has none.
			if not eol.is_empty():
				search = search.replace("\\r\\n", "\\n")
			var regex := RegEx.new()
			if regex.compile(search) != OK:
				return _failed(original, "replacements[%d] is not a valid regular expression: %s" % [i, search])
			if regex.search(content) == null:
				unmatched.append(i)
				continue
			content = regex.sub(content, replace, true)
		elif content.contains(search):
			content = content.replace(search, replace)
		else:
			unmatched.append(i)
			continue
		changes += 1
	if eol == "\r\n":
		content = content.replace("\n", "\r\n")
	return {"content": content, "changes": changes, "unmatched": unmatched, "error": ""}


## Why nothing matched, in terms the caller can act on.
static func no_match_message(path: String, original: String, replacements: Array) -> String:
	var message := "No replacement matched anything in '%s', so the file was not changed" % path
	var multi_line := false
	for entry: Variant in replacements:
		multi_line = multi_line or str(entry.get("search", "")).contains("\n")
	if multi_line and ending(original).is_empty():
		message += ". The file mixes CRLF and LF line endings, so a search over several lines has to spell each one exactly"
	return message


static func _failed(original: String, message: String) -> Dictionary:
	return {"content": original, "changes": 0, "unmatched": [], "error": message}
