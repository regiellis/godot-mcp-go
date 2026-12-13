package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bynine/godot-mcp-go/internal/protocol"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// coreFakeAddon is a minimal stand-in for the editor's WebSocket server. Like
// Godot, it echoes ids back as floats (1.0). push decides whether it accepts
// events.subscribe; its answers are delayed by the "delay_ms" param so tests
// can prove responses are routed by id, not by order.
type coreFakeAddon struct {
	push bool

	mu       sync.Mutex
	conns    []*websocket.Conn
	activity []map[string]any
}

func (a *coreFakeAddon) serve(t *testing.T) (port int, stop func()) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		a.mu.Lock()
		a.conns = append(a.conns, c)
		a.mu.Unlock()
		var wmu sync.Mutex
		write := func(v any) {
			wmu.Lock()
			defer wmu.Unlock()
			_ = wsjson.Write(context.Background(), c, v)
		}
		for {
			var req struct {
				ID     float64        `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if err := wsjson.Read(context.Background(), c, &req); err != nil {
				return
			}
			go func() {
				id := json.Number(strconv.FormatFloat(req.ID, 'f', 1, 64)) // "3.0", as Godot sends
				reply := map[string]any{"jsonrpc": "2.0", "id": id}
				switch req.Method {
				case "events.subscribe":
					if !a.push {
						reply["error"] = map[string]any{"code": -32601, "message": "Method not found: events.subscribe"}
					} else {
						reply["result"] = map[string]any{"topics": req.Params["topics"]}
					}
				case "editor.activity":
					a.mu.Lock()
					var evs []map[string]any
					since := -1
					if s, ok := req.Params["since_seq"].(float64); ok {
						since = int(s)
					}
					for _, e := range a.activity {
						if since < 0 || e["seq"].(int) >= since {
							evs = append(evs, e)
						}
					}
					a.mu.Unlock()
					reply["result"] = map[string]any{"events": evs}
				case "fail":
					reply["error"] = map[string]any{"code": -32001, "message": "Node 'X' not found", "data": map[string]any{"suggestion": "Use scene.tree"}}
				default:
					if d, ok := req.Params["delay_ms"].(float64); ok {
						time.Sleep(time.Duration(d) * time.Millisecond)
					}
					reply["result"] = map[string]any{"method": req.Method, "echo": req.Params["n"]}
				}
				write(reply)
			}()
		}
	}))
	u := strings.TrimPrefix(srv.URL, "http://127.0.0.1:")
	p, err := strconv.Atoi(u)
	if err != nil {
		t.Fatalf("test server url %s", srv.URL)
	}
	return p, func() {
		a.mu.Lock()
		for _, c := range a.conns {
			_ = c.CloseNow()
		}
		a.mu.Unlock()
		srv.Close()
	}
}

// notify pushes a notification to every connected client.
func (a *coreFakeAddon) notify(method string, params any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.conns {
		_ = wsjson.Write(context.Background(), c, map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	}
}

func (a *coreFakeAddon) addActivity(e map[string]any) {
	a.mu.Lock()
	e["seq"] = len(a.activity)
	a.activity = append(a.activity, e)
	a.mu.Unlock()
}

func coreStartBridge(t *testing.T, port int) (*bridge, *hub, <-chan Event) {
	t.Helper()
	h := newHub()
	events, unsub := h.subscribe()
	b := newBridge(func() (int, error) { return port, nil }, h)
	ctx, cancel := context.WithCancel(context.Background())
	go b.run(ctx)
	t.Cleanup(func() { cancel(); unsub() })
	deadline := time.Now().Add(5 * time.Second)
	for {
		if up, _, _ := b.state(); up {
			return b, h, events
		}
		if time.Now().After(deadline) {
			t.Fatal("bridge never connected")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func coreWaitEvent(t *testing.T, ch <-chan Event, topic string) Event {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case e := <-ch:
			if e.Topic == topic {
				return e
			}
		case <-timeout:
			t.Fatalf("no %q event", topic)
		}
	}
}

func TestBridgeRoutesConcurrentCallsByID(t *testing.T) {
	addon := &coreFakeAddon{push: true}
	port, stop := addon.serve(t)
	defer stop()
	b, _, _ := coreStartBridge(t, port)

	// The first call answers last: a bridge that matched by order would cross them.
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			raw, err := b.Call(context.Background(), "echo", map[string]any{"n": n, "delay_ms": (10 - n) * 15})
			if err != nil {
				errs <- err
				return
			}
			var res struct {
				Echo float64 `json:"echo"`
			}
			_ = json.Unmarshal(raw, &res)
			if int(res.Echo) != n {
				errs <- fmt.Errorf("call %d got the answer for %v", n, res.Echo)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestBridgeReturnsAddonErrorsAsProtocolErrors(t *testing.T) {
	addon := &coreFakeAddon{push: true}
	port, stop := addon.serve(t)
	defer stop()
	b, _, _ := coreStartBridge(t, port)

	_, err := b.Call(context.Background(), "fail", nil)
	var pe *protocol.Error
	if !errors.As(err, &pe) || pe.Code != -32001 {
		t.Fatalf("err = %v, want a -32001 protocol error", err)
	}
	ce := asCallError(err)
	if ce.Data["suggestion"] != "Use scene.tree" {
		t.Fatalf("data lost: %+v", ce)
	}
	if asCallError(ErrNotConnected).Code != -1 {
		t.Fatal("transport errors must map to code -1")
	}
}

func TestBridgeForwardsPushedEvents(t *testing.T) {
	addon := &coreFakeAddon{push: true}
	port, stop := addon.serve(t)
	defer stop()
	b, _, events := coreStartBridge(t, port)
	if e := coreWaitEvent(t, events, "connection"); !strings.Contains(string(e.Data), `"push":true`) {
		t.Fatalf("connection event %s: want push true", e.Data)
	}
	if _, push, _ := b.state(); !push {
		t.Fatal("state reports no push after a successful subscribe")
	}

	addon.notify("events/activity", map[string]any{"seq": 7, "type": "selection", "nodes": []string{"Label"}})
	if e := coreWaitEvent(t, events, "activity"); !strings.Contains(string(e.Data), `"Label"`) {
		t.Fatalf("activity event %s", e.Data)
	}
	// game events are change-only: two identical pushes make one event.
	addon.notify("events/game", map[string]any{"playing": true})
	addon.notify("events/game", map[string]any{"playing": true})
	addon.notify("events/game", map[string]any{"playing": false})
	first := coreWaitEvent(t, events, "game")
	second := coreWaitEvent(t, events, "game")
	if string(first.Data) != `{"playing":true}` || string(second.Data) != `{"playing":false}` {
		t.Fatalf("game events %s then %s", first.Data, second.Data)
	}
}

func TestBridgePollsActivityWhenAddonHasNoPush(t *testing.T) {
	addon := &coreFakeAddon{push: false}
	addon.addActivity(map[string]any{"type": "scene_changed", "path": "res://old.tscn"}) // backlog: not news
	port, stop := addon.serve(t)
	defer stop()
	b, _, events := coreStartBridge(t, port)
	if e := coreWaitEvent(t, events, "connection"); !strings.Contains(string(e.Data), `"push":false`) {
		t.Fatalf("connection event %s: want push false", e.Data)
	}
	_ = b
	time.Sleep(1200 * time.Millisecond) // let the poller take its first (backlog) read
	addon.addActivity(map[string]any{"type": "selection", "nodes": []string{"Player"}})
	e := coreWaitEvent(t, events, "activity")
	if strings.Contains(string(e.Data), "old.tscn") || !strings.Contains(string(e.Data), "Player") {
		t.Fatalf("activity event %s: want only the new selection", e.Data)
	}
}

func TestBridgeCallFailsFastWhenDown(t *testing.T) {
	b := newBridge(func() (int, error) { return 0, errors.New("no editor") }, newHub())
	if _, err := b.Call(context.Background(), "x", nil); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("err = %v, want ErrNotConnected", err)
	}
}

func TestBridgeReleasesWaitersWhenTheEditorGoes(t *testing.T) {
	addon := &coreFakeAddon{push: true}
	port, stop := addon.serve(t)
	b, _, _ := coreStartBridge(t, port)
	done := make(chan error, 1)
	go func() {
		_, err := b.Call(context.Background(), "slow", map[string]any{"delay_ms": 5000})
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	stop()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("call succeeded after the editor went away")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a pending call stayed blocked after the connection dropped")
	}
}
