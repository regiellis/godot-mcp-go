@tool
extends RefCounted

## JSON text for anything that leaves the addon (WebSocket frames, HTTP bodies,
## the game's response files). Godot's JSON.stringify escapes \b \f \n \r \t,
## the quote and the backslash, but writes every other control character
## (U+0001-U+001F) raw, which RFC 8259 forbids inside a string. One char(1) in a
## call's params made stats.snapshot, the events/calls notification and any
## result quoting it unreadable to every strict parser (Go's included), which
## dropped Studio's editor connection until the history rolled over. stringify()
## escapes them as \u00XX. The check is one RegEx pass (about 8 ms over 16 MB),
## so a clean payload, which is nearly every one, is returned without a copy.

static var _control: RegEx


static func stringify(value: Variant, indent: String = "") -> String:
	var text := JSON.stringify(value, indent)
	if _control == null:
		# Built from char() so the pattern holds the raw characters: the class
		# skips \t, \n and \r, which Godot already escapes inside strings and
		# which an indented document uses between tokens.
		_control = RegEx.create_from_string("[" + char(1) + "-" + char(8) + char(11) + char(12) + char(14) + "-" + char(31) + "]")
	if _control.search(text) == null:
		return text
	for code in range(1, 32):
		if code == 9 or code == 10 or code == 13:
			continue
		var ch := char(code)
		if text.contains(ch):
			text = text.replace(ch, "\\u%04x" % code)
	return text
