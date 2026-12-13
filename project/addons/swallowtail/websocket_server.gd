@tool
extends Node

const Identity = preload("res://addons/swallowtail/identity.gd")
const JsonWire := preload("res://addons/swallowtail/utils/json_wire.gd")

## WebSocket server hosted inside the editor. Listens on 127.0.0.1:<port>,
## accepts multiple concurrent clients, and dispatches JSON-RPC 2.0 requests
## to the command router. Godot 4 has no high-level WS server, so we drive a
## TCPServer and wrap each accepted stream in a WebSocketPeer.

var command_router: Node
## The sibling HTTP endpoint (mcp_http_server.gd), set by the plugin. We stamp its
## bound port into the shared discovery file so a CLI/client can find both
## transports from one file. Null when the HTTP endpoint is disabled ⇒ http_port 0.
var http_server: Node = null

const DEFAULT_PORT := 9080
const PORT_RANGE := 16        # scan DEFAULT_PORT .. DEFAULT_PORT+PORT_RANGE-1
const BIND_ADDRESS := "127.0.0.1"
const INBOUND_BUFFER := 1 * 1024 * 1024     # 1MB, since requests are small JSON
const OUTBOUND_BUFFER := 16 * 1024 * 1024   # 16MB, since responses can be large (screenshots)
const MAX_PEERS := 16                        # cap concurrent clients to bound memory
const CONNECT_TIMEOUT := 5.0                 # drop peers stuck mid-handshake
const IDLE_TIMEOUT := 120.0                  # reap dead/half-open peers with no request pending
const RESUME_GAP_MS := 15000                 # frame gap this large ⇒ host slept/suspended
                                             # (well above any heavy synchronous command)
## Pushed events (events.subscribe). Transport-level: handled here, before the
## router, so they are not commands and engine.commands does not list them.
const EVENT_TOPICS := ["activity", "calls", "game"]
const DISCOVERY_PATH := "res://.godot/swallowtail.json"
const LEGACY_DISCOVERY_PATH := "res://.godot/godot-mcp.json"

var _tcp := TCPServer.new()
var _peers: Array = []  # each: {"ws": WebSocketPeer, "age": float, "idle": float, "in_flight": int, "counted": bool,
                        #        "topics": {topic: true}, "queue": [[topic, params, text]], "dropped": int}
var _port: int = DEFAULT_PORT
var _running: bool = false
var _last_tick: int = 0

## Per-peer bound on queued notifications. A peer that reads too slowly loses the
## OLDEST ones, and the next notification it gets carries "dropped": N. Vars, not
## consts, so the isolated test can shrink them.
var event_queue_max: int = 256
## Stop writing a peer's queue while this much is still unsent in its socket.
var event_backpressure_bytes: int = 1024 * 1024
## Ping a subscribed peer this often (engines with WebSocketPeer heartbeats), so
## a client that vanished without a close is dropped when the pong never comes.
var event_heartbeat: float = 30.0
## Play-state source for events/game, set by the plugin to
## EditorInterface.is_playing_scene. Empty (no game events) outside the editor.
var play_state: Callable = Callable()
var _topic_counts: Dictionary = {}  # topic -> subscribed peers, so a publish
                                    # with no subscriber returns before any work
var _last_playing: bool = false


func start() -> void:
	# A crash leaves a stale discovery file behind (clean shutdown removes it), so
	# the CLI would read it as "crashed" until we bind. Clear it up front, but only
	# if its process is gone, never a live sibling instance's file.
	_clear_stale_discovery()
	# Bind the first free port in the range so multiple editor instances can run
	# at once (each writes its actual port to its own discovery file).
	for port in _candidate_ports():
		if _tcp.listen(port, BIND_ADDRESS) == OK:
			_port = port
			_running = true
			_write_discovery()
			print("[MCP] Server listening on ws://%s:%d" % [BIND_ADDRESS, _port])
			return
	push_error("[MCP] No free port in %d-%d for the MCP server" % [DEFAULT_PORT, DEFAULT_PORT + PORT_RANGE - 1])


func stop() -> void:
	_running = false
	for p in _peers:
		(p["ws"] as WebSocketPeer).close(1000, "Editor shutting down")
	_peers.clear()
	_topic_counts.clear()
	if _tcp.is_listening():
		_tcp.stop()
	_remove_discovery()
	print("[MCP] Server stopped")


## Drop all peers and the TCP listener, then bind a fresh socket. Called after a
## suspend/resume gap so we never poll an OS-invalidated socket handle. Prefers
## the same port, else the first free one in range.
func _relisten() -> void:
	push_warning("[MCP] Resume detected, rebuilding the WebSocket listener")
	for p in _peers:
		(p["ws"] as WebSocketPeer).close(1001, "Server resuming")
		if p["counted"] and command_router:
			command_router.note_connection(-1)
	_peers.clear()
	_topic_counts.clear()
	if _tcp.is_listening():
		_tcp.stop()

	var ports: Array = [_port]
	for c in _candidate_ports():
		if c != _port:
			ports.append(c)
	for port in ports:
		if _tcp.listen(port, BIND_ADDRESS) == OK:
			_port = port
			_write_discovery()
			print("[MCP] Listener rebuilt on ws://%s:%d" % [BIND_ADDRESS, _port])
			return
	_running = false
	push_error("[MCP] Could not rebind after resume, server stopped")


## Port precedence: SWALLOWTAIL_PORT env pins a single port (wins); else the
## per-project setting swallowtail/network/port if > 0 (how concurrent projects get
## deterministic ports); else scan the range so instances each grab a free one.
func _candidate_ports() -> Array:
	var env := Identity.env("SWALLOWTAIL_PORT")
	if not env.is_empty() and env.is_valid_int():
		return [env.to_int()]
	var pinned := int(Identity.setting("swallowtail/network/port", 0))
	if pinned > 0:
		return [pinned]
	var ports: Array = []
	for p in range(DEFAULT_PORT, DEFAULT_PORT + PORT_RANGE):
		ports.append(p)
	return ports


func _process(delta: float) -> void:
	if not _running:
		return

	# Sleep/resume guard. The OS can invalidate the listening socket across a
	# suspend; polling a dead native socket handle every frame can take Godot
	# down in C++ with no GDScript trace (fits "crash on resume, no exit code").
	# A large wall-clock gap between frames means we just resumed, so rebuild the
	# listener on fresh sockets instead of touching the stale one.
	var now := Time.get_ticks_msec()
	if _last_tick != 0 and (now - _last_tick > RESUME_GAP_MS or delta > float(RESUME_GAP_MS) / 1000.0):
		_last_tick = now
		_relisten()
		return
	_last_tick = now

	# Accept pending connections, up to the cap. Beyond it, take and discard so
	# the accept queue doesn't wedge (a flood can't grow memory without bound).
	while _tcp.is_connection_available():
		var conn := _tcp.take_connection()
		if _peers.size() >= MAX_PEERS:
			if conn:
				conn.disconnect_from_host()
			continue
		var ws := WebSocketPeer.new()
		ws.inbound_buffer_size = INBOUND_BUFFER
		ws.outbound_buffer_size = OUTBOUND_BUFFER
		if ws.accept_stream(conn) == OK:
			_peers.append({"ws": ws, "age": 0.0, "idle": 0.0, "in_flight": 0, "counted": false,
				"topics": {}, "queue": [], "dropped": 0})

	if play_state.is_valid() and int(_topic_counts.get("game", 0)) > 0:
		_check_play_state()

	# Poll each peer; read complete text frames and dispatch. Reap peers stuck
	# mid-handshake and dead/half-open peers (no traffic for IDLE_TIMEOUT) so a
	# Ctrl+C'd or killed client can't leak a 16MB peer forever. A peer with a
	# request still running is never idle: the client sends nothing while it
	# waits, so reaping on silence alone cut every command past 120 s short.
	# A subscribed peer is never idle either: it listens and sends nothing. That
	# exemption holds only while the socket is OPEN, and a subscribed peer is
	# pinged every event_heartbeat (4.4+), so a client that vanished without a
	# close still drops out when the pong never comes or the write fails.
	var still_open: Array = []
	for p in _peers:
		var ws: WebSocketPeer = p["ws"]
		ws.poll()
		var state := ws.get_ready_state()
		p["age"] += delta
		p["idle"] += delta
		var keep := false
		if state == WebSocketPeer.STATE_OPEN:
			if not p["counted"]:
				p["counted"] = true
				if command_router:
					command_router.note_connection(1)
			while ws.get_available_packet_count() > 0:
				_dispatch(p, ws.get_packet().get_string_from_utf8())
				p["idle"] = 0.0
			if not (p["queue"] as Array).is_empty():
				_flush(p)
			if p["idle"] > IDLE_TIMEOUT and int(p["in_flight"]) == 0 and (p["topics"] as Dictionary).is_empty():
				ws.close(4000, "Idle timeout")
			else:
				keep = true
		elif state == WebSocketPeer.STATE_CONNECTING:
			keep = p["age"] <= CONNECT_TIMEOUT
		# STATE_CLOSING / STATE_CLOSED peers are dropped.
		if keep:
			still_open.append(p)
		else:
			# The subscription dies with the peer.
			_set_topics(p, {})
			if p["counted"] and command_router:
				command_router.note_connection(-1)
	_peers = still_open


func _dispatch(peer: Dictionary, text: String) -> void:
	var ws: WebSocketPeer = peer["ws"]
	var json := JSON.new()
	if json.parse(text) != OK:
		_send(ws, null, null, {"code": -32700, "message": "Parse error"})
		return
	var msg: Variant = json.data
	if not msg is Dictionary:
		_send(ws, null, null, {"code": -32600, "message": "Invalid request"})
		return

	var req: Dictionary = msg
	var id: Variant = req.get("id")
	# Typed assignments straight from the request raised a script error on a
	# non-string method or `"params": null`, and the caller got no answer at all.
	var raw_method: Variant = req.get("method", "")
	if not raw_method is String or (raw_method as String).is_empty():
		_send(ws, id, null, {"code": -32600, "message": "Missing method" if raw_method is String else "method must be a string"})
		return
	var method: String = raw_method
	var raw_params: Variant = req.get("params", {})
	if raw_params == null:
		raw_params = {}
	if not raw_params is Dictionary:
		_send(ws, id, null, {"code": -32602, "message": "params must be an object, got %s" % type_string(typeof(raw_params))})
		return
	var params: Dictionary = raw_params
	# Transport-level, answered here and never routed: a subscription belongs to
	# this connection, which the router cannot see.
	if method == "events.subscribe" or method == "events.unsubscribe":
		_handle_events(peer, id, method, params)
		return
	if not command_router:
		_send(ws, id, null, {"code": -32603, "message": "No command router"})
		return

	# Counted from here, not from _execute, so the deferral gap is covered too.
	peer["in_flight"] = int(peer["in_flight"]) + 1
	_execute.call_deferred(peer, id, method, params)


func _execute(peer: Dictionary, id: Variant, method: String, params: Dictionary) -> void:
	await _run_request(peer["ws"], id, method, params)
	peer["in_flight"] = int(peer["in_flight"]) - 1
	# Silence is measured from the last reply, not from the request.
	peer["idle"] = 0.0


func _run_request(ws: WebSocketPeer, id: Variant, method: String, params: Dictionary) -> void:
	# The peer may have closed while the call was deferred.
	if ws.get_ready_state() != WebSocketPeer.STATE_OPEN:
		return
	var operation := {"cancelled": func() -> bool: return ws.get_ready_state() != WebSocketPeer.STATE_OPEN,
		"progress": func(done: int, total: int, message: String) -> void:
			if ws.get_ready_state() == WebSocketPeer.STATE_OPEN:
				ws.send_text(JsonWire.stringify({"jsonrpc": "2.0", "method": "godot/progress", "params": {"progress": done, "total": total, "message": message}}))}
	var result: Dictionary = await command_router.execute(method, params, operation)
	# A command can span several frames; the client may have gone since.
	if ws.get_ready_state() != WebSocketPeer.STATE_OPEN:
		return
	if result.has("error"):
		_send(ws, id, null, result["error"])
	else:
		_send(ws, id, result.get("result", {}), null)


func _send(ws: WebSocketPeer, id: Variant, result: Variant, err: Variant) -> void:
	var resp: Dictionary = {"jsonrpc": "2.0", "id": id}
	if err != null:
		resp["error"] = err
	else:
		resp["result"] = result if result != null else {}
	ws.send_text(JsonWire.stringify(resp))


# --- Pushed events -------------------------------------------------------------

## events.subscribe {topics?} replaces the peer's set (omitted means every
## topic); events.unsubscribe {topics?} removes from it (omitted means all).
## Both answer {topics: [the peer's set], available: [every topic]}. An unknown
## topic or param refuses the whole call with -32602 and changes nothing.
func _handle_events(peer: Dictionary, id: Variant, method: String, raw_params: Variant) -> void:
	var ws: WebSocketPeer = peer["ws"]
	if raw_params == null:
		raw_params = {}
	if not raw_params is Dictionary:
		_send(ws, id, null, {"code": -32602, "message": "%s params must be an object" % method})
		return
	var params: Dictionary = raw_params
	var unknown_params: Array = []
	for key in params:
		if str(key) != "topics":
			unknown_params.append(str(key))
	if not unknown_params.is_empty():
		var hints: Array = []
		for k: String in unknown_params:
			if k.similarity("topics") >= 0.4:
				hints.append("'%s' is not a %s param. Did you mean 'topics'?" % [k, method])
			else:
				hints.append("'%s' is not a %s param (it takes only topics)" % [k, method])
		_send(ws, id, null, {"code": -32602,
			"message": "Unknown param(s) for %s: %s" % [method, ", ".join(unknown_params)],
			"data": {"unknown_params": unknown_params, "unknown_params_hint": "; ".join(hints), "declared_params": ["topics"]}})
		return

	var named: Array = EVENT_TOPICS.duplicate()
	if params.has("topics") and params["topics"] != null:
		var topics: Variant = params["topics"]
		if not topics is Array:
			_send(ws, id, null, {"code": -32602, "message": "topics must be an array of topic names (available: %s)" % ", ".join(EVENT_TOPICS),
				"data": {"available": EVENT_TOPICS}})
			return
		named = []
		var unknown: Array = []
		var hints: Array = []
		for t in topics:
			var name := str(t)
			if not t is String or not EVENT_TOPICS.has(name):
				unknown.append(name)
				hints.append(_topic_hint(name))
			elif not named.has(name):
				named.append(name)
		if not unknown.is_empty():
			_send(ws, id, null, {"code": -32602,
				"message": "Unknown event topic(s): %s" % ", ".join(unknown),
				"data": {"unknown_topics": unknown, "unknown_topics_hint": "; ".join(hints), "available": EVENT_TOPICS}})
			return

	var before: Dictionary = peer["topics"]
	var after: Dictionary = {}
	if method == "events.subscribe":
		for t: String in named:
			after[t] = true
	else:
		after = before.duplicate()
		for t: String in named:
			after.erase(t)
	var newly_game := after.has("game") and not before.has("game")
	# Settle the play state for the peers already watching before this one joins,
	# so a change in this very frame reaches them rather than being absorbed here.
	if newly_game and play_state.is_valid() and int(_topic_counts.get("game", 0)) > 0:
		_check_play_state()
	_set_topics(peer, after)
	var listed: Array = []
	for t: String in EVENT_TOPICS:
		if after.has(t):
			listed.append(t)
	_send(ws, id, {"topics": listed, "available": EVENT_TOPICS}, null)
	# A new game subscriber learns the current state once, then only changes.
	if newly_game and play_state.is_valid():
		_last_playing = bool(play_state.call())
		_enqueue(peer, "game", {"playing": _last_playing}, "")
		_flush(peer)


func _topic_hint(name: String) -> String:
	var best := ""
	var best_score := 0.0
	for t: String in EVENT_TOPICS:
		var score: float = name.similarity(t)
		if score > best_score:
			best_score = score
			best = t
	if best_score >= 0.4:
		return "'%s' is not an event topic. Did you mean '%s'?" % [name, best]
	return "'%s' is not an event topic (available: %s)" % [name, ", ".join(EVENT_TOPICS)]


## Swap a peer's topic set, keeping the per-topic subscriber counts true. An
## emptied set also drops anything still queued for the peer.
func _set_topics(peer: Dictionary, topics: Dictionary) -> void:
	for t in (peer["topics"] as Dictionary):
		_topic_counts[t] = maxi(0, int(_topic_counts.get(t, 0)) - 1)
	for t in topics:
		_topic_counts[t] = int(_topic_counts.get(t, 0)) + 1
	peer["topics"] = topics
	if topics.is_empty():
		(peer["queue"] as Array).clear()
		peer["dropped"] = 0
	var ws: WebSocketPeer = peer["ws"]
	if ws.has_method("set_heartbeat_interval") and ws.get_ready_state() == WebSocketPeer.STATE_OPEN:
		ws.call("set_heartbeat_interval", 0.0 if topics.is_empty() else event_heartbeat)


## Push one event to every peer subscribed to `topic`. Returns before building
## anything when nobody is subscribed.
func publish_event(topic: String, params: Dictionary) -> void:
	if int(_topic_counts.get(topic, 0)) == 0:
		return
	var text := ""
	for p in _peers:
		if not (p["topics"] as Dictionary).has(topic):
			continue
		if (p["ws"] as WebSocketPeer).get_ready_state() != WebSocketPeer.STATE_OPEN:
			continue
		if text.is_empty():
			text = _notification_text(topic, params)
		_enqueue(p, topic, params, text)
		_flush(p)


## One editor.activity entry, from activity_log's `recorded` signal.
func publish_activity(entry: Dictionary) -> void:
	publish_event("activity", entry)


## One routed call, from command_router's `call_recorded` signal.
func publish_call(entry: Dictionary) -> void:
	publish_event("calls", entry)


func _check_play_state() -> void:
	var playing := bool(play_state.call())
	if playing != _last_playing:
		_last_playing = playing
		publish_event("game", {"playing": playing})


func _notification_text(topic: String, params: Dictionary) -> String:
	return JsonWire.stringify({"jsonrpc": "2.0", "method": "events/" + topic, "params": params})


func _enqueue(peer: Dictionary, topic: String, params: Dictionary, text: String) -> void:
	var queue: Array = peer["queue"]
	queue.append([topic, params, text])
	while queue.size() > maxi(1, event_queue_max):
		queue.pop_front()
		peer["dropped"] = int(peer["dropped"]) + 1


## Write a peer's queue until it is empty or its socket is backed up. The first
## notification after a loss carries the count of events dropped before it.
func _flush(peer: Dictionary) -> void:
	var ws: WebSocketPeer = peer["ws"]
	var queue: Array = peer["queue"]
	while not queue.is_empty():
		if ws.get_ready_state() != WebSocketPeer.STATE_OPEN:
			return
		if ws.get_current_outbound_buffered_amount() >= event_backpressure_bytes:
			return
		var item: Array = queue[0]
		var text: String = item[2]
		if int(peer["dropped"]) > 0 or text.is_empty():
			var params: Dictionary = (item[1] as Dictionary).duplicate()
			if int(peer["dropped"]) > 0:
				params["dropped"] = int(peer["dropped"])
			text = _notification_text(item[0], params)
		if ws.send_text(text) != OK:
			return  # outbound buffer full; retry next frame
		peer["dropped"] = 0
		queue.pop_front()


## Rewrite the discovery file on demand (e.g. after the HTTP endpoint rebinds on
## resume and its port changed). No-op unless we're bound.
func rewrite_discovery() -> void:
	if _running:
		_write_discovery()


func _write_discovery() -> void:
	DirAccess.make_dir_recursive_absolute(ProjectSettings.globalize_path("res://.godot"))
	var info := {
		"port": _port,
		"http_port": (http_server.bound_port() if (http_server != null and http_server.has_method("bound_port")) else 0),
		"pid": OS.get_process_id(),
		"godot_version": "%s.%s.%s" % [
			Engine.get_version_info()["major"],
			Engine.get_version_info()["minor"],
			Engine.get_version_info()["patch"],
		],
		"project_path": ProjectSettings.globalize_path("res://"),
		"started_unix": int(Time.get_unix_time_from_system()),
	}
	for path: String in [DISCOVERY_PATH, LEGACY_DISCOVERY_PATH]:
		var f := FileAccess.open(path, FileAccess.WRITE)
		if f:
			f.store_string(JSON.stringify(info))
			f.close()


func _remove_discovery() -> void:
	for path: String in [DISCOVERY_PATH, LEGACY_DISCOVERY_PATH]:
		_remove_discovery_path(path)


func _remove_discovery_path(path: String) -> void:
	if FileAccess.file_exists(path):
		var file := FileAccess.open(path, FileAccess.READ)
		if not file:
			return
		var data: Variant = JSON.parse_string(file.get_as_text())
		file.close()
		if data is Dictionary and int(data.get("pid", 0)) != OS.get_process_id():
			return
		DirAccess.remove_absolute(ProjectSettings.globalize_path(path))


## Remove a leftover discovery file unless its recorded pid is still running (a
## live sibling instance). Junk/unparseable files are treated as stale.
func _clear_stale_discovery() -> void:
	for path: String in [DISCOVERY_PATH, LEGACY_DISCOVERY_PATH]:
		_clear_stale_discovery_path(path)


func _clear_stale_discovery_path(path: String) -> void:
	if not FileAccess.file_exists(path):
		return
	var f := FileAccess.open(path, FileAccess.READ)
	if not f:
		return
	var text := f.get_as_text()
	f.close()
	var data: Variant = JSON.parse_string(text)
	if data is Dictionary and data.has("pid") and OS.has_method("is_process_running"):
		var pid := int(data["pid"])
		if pid > 0 and OS.is_process_running(pid):
			return # a live instance owns it, so leave it alone
	DirAccess.remove_absolute(ProjectSettings.globalize_path(path))
