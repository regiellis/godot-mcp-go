package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bynine/godot-mcp-go/internal/protocol"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// Caller is what Studio's panels need from the editor: one JSON-RPC call. A
// failed command comes back as a *protocol.Error, so a handler can show the
// addon's own code and message; anything else is a transport failure.
type Caller interface {
	Call(ctx context.Context, method string, params map[string]any) (json.RawMessage, error)
}

// ErrNotConnected is the transport failure when no editor is reachable.
var ErrNotConnected = errors.New("editor not reachable")

// Event is one pushed item on the Studio event stream. Topics:
//   - "activity": an editor.activity entry (selection, scene_changed, saved, history ...)
//   - "calls":    one routed command, as stats.snapshot's recent entries carry it
//   - "game":     {"playing": bool}, sent on change
//   - "connection": {"connected": bool, "push": bool}, sent on change
type Event struct {
	Topic string          `json:"topic"`
	Data  json.RawMessage `json:"data"`
}

// bridge holds one persistent WebSocket to the editor addon and multiplexes
// concurrent calls over it by id. It reconnects on its own (resolving the port
// fresh each time, so an editor restart on a new port is followed), subscribes
// to the addon's pushed events where the addon offers them, and otherwise polls
// editor.activity so the event stream behaves the same against an older addon.
type bridge struct {
	resolve func() (int, error)
	hub     *hub

	mu      sync.Mutex
	conn    *websocket.Conn
	pending map[int]chan protocol.Response
	nextID  int
	push    bool   // the addon accepted events.subscribe
	lastErr string // why we are not connected, for the UI

	writeMu sync.Mutex
	playing *bool // last published game state, for change detection
}

func newBridge(resolve func() (int, error), h *hub) *bridge {
	return &bridge{resolve: resolve, hub: h, pending: map[int]chan protocol.Response{}, lastErr: "connecting"}
}

// state reports whether a connection is up, whether pushed events are flowing,
// and the last connection error.
func (b *bridge) state() (connected, push bool, lastErr string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.conn != nil, b.push, b.lastErr
}

// run keeps the connection alive until ctx ends.
func (b *bridge) run(ctx context.Context) {
	for ctx.Err() == nil {
		b.session(ctx)
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
			return
		}
	}
}

func (b *bridge) session(ctx context.Context) {
	port, err := b.resolve()
	if err != nil {
		b.setDown(err.Error())
		return
	}
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	conn, _, err := websocket.Dial(dctx, fmt.Sprintf("ws://127.0.0.1:%d", port), nil)
	cancel()
	if err != nil {
		b.setDown("editor not reachable")
		return
	}
	conn.SetReadLimit(32 << 20) // screenshots and captures come back base64

	sctx, stop := context.WithCancel(ctx)
	defer stop()
	b.mu.Lock()
	b.conn, b.lastErr, b.push = conn, "", false
	b.mu.Unlock()

	done := make(chan struct{})
	go func() { b.readLoop(sctx, conn); close(done) }()

	push := b.subscribe(sctx)
	b.mu.Lock()
	b.push = push
	b.mu.Unlock()
	b.publishConnection()
	if !push {
		go b.pollActivity(sctx)
	}

	select {
	case <-done:
	case <-ctx.Done():
	}
	stop()
	_ = conn.Close(websocket.StatusNormalClosure, "")
	b.setDown("connection lost")
}

// subscribe asks the addon to push activity, calls and game events. An addon
// that predates the method answers -32601, and Studio falls back to polling.
func (b *bridge) subscribe(ctx context.Context) bool {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := b.Call(cctx, "events.subscribe", map[string]any{"topics": []string{"activity", "calls", "game"}})
	return err == nil
}

func (b *bridge) setDown(msg string) {
	b.mu.Lock()
	wasUp := b.conn != nil || b.lastErr == "connecting"
	b.conn, b.push, b.lastErr = nil, false, msg
	for id, ch := range b.pending {
		close(ch)
		delete(b.pending, id)
	}
	b.playing = nil
	b.mu.Unlock()
	if wasUp {
		b.publishConnection()
	}
}

func (b *bridge) publishConnection() {
	up, push, _ := b.state()
	data, _ := json.Marshal(map[string]bool{"connected": up, "push": push})
	b.hub.publish(Event{Topic: "connection", Data: data})
}

// frame is any message the addon sends: a response (id set) or a notification.
type frame struct {
	ID     *json.Number    `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *protocol.Error `json:"error"`
}

func (b *bridge) readLoop(ctx context.Context, conn *websocket.Conn) {
	for {
		var f frame
		if err := protocol.ReadFrame(ctx, conn, &f); err != nil {
			if errors.Is(err, protocol.ErrBadFrame) {
				continue // one unreadable frame is not a dead connection
			}
			return
		}
		if f.ID != nil {
			// Godot parses every JSON number as a float, so ids come back as 1.0.
			fid, err := f.ID.Float64()
			if err != nil {
				continue
			}
			id := int64(fid)
			b.mu.Lock()
			ch, ok := b.pending[int(id)]
			delete(b.pending, int(id))
			b.mu.Unlock()
			if ok {
				ch <- protocol.Response{JSONRPC: protocol.Version, ID: *f.ID, Result: f.Result, Error: f.Error}
			}
			continue
		}
		if topic, ok := strings.CutPrefix(f.Method, "events/"); ok {
			b.publish(topic, f.Params)
		}
		// godot/progress, ping and pong carry nothing Studio shows.
	}
}

// publish forwards one event, turning game events into change-only updates so
// the pushed and the polled sources never double up.
func (b *bridge) publish(topic string, data json.RawMessage) {
	if topic == "game" {
		var g struct {
			Playing bool `json:"playing"`
		}
		if json.Unmarshal(data, &g) != nil {
			return
		}
		b.notePlaying(g.Playing)
		return
	}
	b.hub.publish(Event{Topic: topic, Data: data})
}

// notePlaying publishes a game event when the playing state changes. The stats
// poller calls it too, so an addon without pushed events still drives it.
func (b *bridge) notePlaying(playing bool) {
	b.mu.Lock()
	changed := b.playing == nil || *b.playing != playing
	if changed {
		p := playing
		b.playing = &p
	}
	b.mu.Unlock()
	if changed {
		data, _ := json.Marshal(map[string]bool{"playing": playing})
		b.hub.publish(Event{Topic: "game", Data: data})
	}
}

// pollActivity stands in for pushed activity on an addon without
// events.subscribe: it reads editor.activity from a cursor once a second.
func (b *bridge) pollActivity(ctx context.Context) {
	cursor := -1
	for ctx.Err() == nil {
		params := map[string]any{"limit": 100}
		if cursor >= 0 {
			params["since_seq"] = cursor
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		raw, err := b.Call(cctx, "editor.activity", params)
		cancel()
		if err == nil {
			var res struct {
				Events  []json.RawMessage `json:"events"`
				NextSeq *int              `json:"next_seq"`
			}
			if json.Unmarshal(raw, &res) == nil {
				first := cursor < 0
				for _, e := range res.Events {
					var seq struct {
						Seq int `json:"seq"`
					}
					_ = json.Unmarshal(e, &seq)
					if seq.Seq+1 > cursor {
						cursor = seq.Seq + 1
					}
					if !first { // the backlog at connect time is history, not news
						b.hub.publish(Event{Topic: "activity", Data: e})
					}
				}
				if res.NextSeq != nil && *res.NextSeq > cursor {
					cursor = *res.NextSeq
				}
				if cursor < 0 {
					cursor = 0
				}
			}
		}
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return
		}
	}
}

// Call sends one request over the shared connection and waits for its answer.
func (b *bridge) Call(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
	b.mu.Lock()
	conn := b.conn
	if conn == nil {
		b.mu.Unlock()
		return nil, ErrNotConnected
	}
	b.nextID++
	id := b.nextID
	ch := make(chan protocol.Response, 1)
	b.pending[id] = ch
	b.mu.Unlock()

	forget := func() {
		b.mu.Lock()
		delete(b.pending, id)
		b.mu.Unlock()
	}
	b.writeMu.Lock()
	err := wsjson.Write(ctx, conn, protocol.NewRequest(id, method, params))
	b.writeMu.Unlock()
	if err != nil {
		forget()
		return nil, fmt.Errorf("send %s: %w", method, err)
	}
	select {
	case resp, ok := <-ch:
		if !ok {
			return nil, ErrNotConnected
		}
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	case <-ctx.Done():
		forget()
		return nil, fmt.Errorf("%s: %w", method, ctx.Err())
	}
}

// hub fans events out to every open Studio event stream. A slow subscriber
// loses events rather than stalling the editor connection.
type hub struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

func newHub() *hub { return &hub{subs: map[chan Event]struct{}{}} }

func (h *hub) subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 128)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if _, ok := h.subs[ch]; ok {
			delete(h.subs, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
}

func (h *hub) publish(e Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- e:
		default:
		}
	}
}
