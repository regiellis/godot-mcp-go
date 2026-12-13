package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bynine/godot-mcp-go/internal/ui"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestParseWatchTopics(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"all", []string{"activity", "calls", "game"}},
		{"", []string{"activity", "calls", "game"}},
		{" , ", []string{"activity", "calls", "game"}},
		{"calls,activity", []string{"activity", "calls"}},
		{" Game , game", []string{"game"}},
		{"game,all", []string{"activity", "calls", "game"}},
	} {
		got, err := parseWatchTopics(tc.in)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("parseWatchTopics(%q) = %v, %v; want %v", tc.in, got, err, tc.want)
		}
	}
	_, err := parseWatchTopics("calls,activty")
	if err == nil || !strings.Contains(err.Error(), "did you mean 'activity'") {
		t.Errorf("unknown topic: got %v, want a did-you-mean naming activity", err)
	}
	if _, err := parseWatchTopics("zzz"); err == nil || strings.Contains(err.Error(), "did you mean") {
		t.Errorf("nothing close: got %v, want a refusal without a suggestion", err)
	}
}

func TestResolveWatchFormat(t *testing.T) {
	for _, tc := range []struct {
		flag, global, env string
		terminal          bool
		want              string
		wantErr           bool
	}{
		{"", "", "", true, "pretty", false},
		{"", "", "", false, "json", false},
		{"json", "", "", true, "json", false},
		{"ndjson", "", "", true, "json", false},
		{"pretty", "", "", false, "pretty", false},
		{"", "json", "", true, "json", false},
		{"", "", "json", true, "json", false},
		{"pretty", "json", "json", false, "pretty", false},
		{"", "", "tsv", true, "pretty", false}, // an env value watch cannot render falls through
		{"tsv", "", "", true, "", true},
		{"", "tsv", "", true, "", true},
	} {
		got, err := resolveWatchFormat(tc.flag, tc.global, tc.env, tc.terminal)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("resolveWatchFormat(%q, %q, %q, %v) = %q, %v; want %q (err %v)", tc.flag, tc.global, tc.env, tc.terminal, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestWatchLine(t *testing.T) {
	at := time.Date(2026, 12, 3, 14, 5, 9, 0, time.Local)
	p := ui.Palette{} // styling off
	for _, tc := range []struct {
		topic, data, want string
	}{
		{"activity", `{"seq":12,"at":1,"type":"selection","nodes":["Player","Camera3D"],"count":2}`, "14:05:09 activity selection Player, Camera3D #12"},
		{"activity", `{"seq":3,"at":1,"type":"selection","nodes":[],"count":0}`, "14:05:09 activity selection (nothing selected) #3"},
		{"activity", `{"seq":4,"at":1,"type":"scene_saved","path":"res://main.tscn"}`, "14:05:09 activity scene_saved res://main.tscn #4"},
		{"activity", `{"seq":5,"at":1,"type":"edit"}`, "14:05:09 activity edit #5"},
		{"activity", `{"seq":6,"at":1,"type":"novel","b":2,"a":"x"}`, `14:05:09 activity novel a="x" b=2 #6`},
		{"activity", `{"seq":9,"type":"edit","dropped":4}`, "14:05:09 activity edit #9 (4 earlier events dropped)"},
		{"calls", `{"ts":1,"method":"project.info","ok":true,"ms":3,"params":""}`, "14:05:09 calls    project.info ok 3ms"},
		{"calls", `{"ts":1,"method":"node.get","ok":false,"ms":1,"params":"{\"node_path\":\"X\"}","error":{"code":-32001,"message":"Node not found: X"}}`, `14:05:09 calls    node.get FAIL 1ms {"node_path":"X"} Node not found: X`},
		{"game", `{"playing":true}`, "14:05:09 game     playing"},
		{"game", `{"playing":false}`, "14:05:09 game     stopped"},
		{"future", `{"x": 1}`, `14:05:09 future   {"x":1}`},
	} {
		if got := watchLine(tc.topic, json.RawMessage(tc.data), p, at); got != tc.want {
			t.Errorf("watchLine(%s, %s)\n got %q\nwant %q", tc.topic, tc.data, got, tc.want)
		}
	}
}

func TestWatchJSONPrinter(t *testing.T) {
	var buf bytes.Buffer
	emit := newWatchPrinter("json", &buf, ui.Palette{}, time.Now)
	if err := emit("activity", json.RawMessage("{\n \"seq\": 1,\n \"type\": \"edit\"\n}")); err != nil {
		t.Fatal(err)
	}
	if err := emit("game", nil); err != nil {
		t.Fatal(err)
	}
	if err := emit("calls", json.RawMessage(`{"params":"a > b && c < d"}`)); err != nil {
		t.Fatal(err)
	}
	want := `{"topic":"activity","data":{"seq":1,"type":"edit"}}` + "\n" + `{"topic":"game","data":null}` + "\n" +
		`{"topic":"calls","data":{"params":"a > b && c < d"}}` + "\n"
	if buf.String() != want {
		t.Errorf("json lines\n got %q\nwant %q", buf.String(), want)
	}
}

// watch's flags, its completion entry and its dispatch must agree, the way
// every local subcommand's do.
func TestWatchRegistered(t *testing.T) {
	fs, _ := newWatchFlags()
	var names []string
	fs.VisitAll(func(f *flag.Flag) { names = append(names, "--"+f.Name) })
	slices.Sort(names)
	got := slices.Clone(localCompletionFlags["watch"])
	slices.Sort(got)
	if !slices.Equal(names, got) {
		t.Errorf("completion.go lists %v for watch, its flag set defines %v", got, names)
	}
	if c := completionCandidates([]string{"wat"}, cliCatalog{}); !slices.Contains(c, "watch") {
		t.Errorf("completion of 'wat' = %v, want watch", c)
	}
	if c := completionCandidates([]string{"watch", "--to"}, cliCatalog{}); !slices.Contains(c, "--topics") {
		t.Errorf("completion of 'watch --to' = %v, want --topics", c)
	}
}

// fakeAddon serves one WebSocket connection: it reads the subscribe request,
// hands it to answer, and then runs whatever answer does with the connection.
func fakeAddon(t *testing.T, answer func(ctx context.Context, c *websocket.Conn, req map[string]any)) int {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		var req map[string]any
		if wsjson.Read(r.Context(), c, &req) != nil {
			return
		}
		answer(r.Context(), c, req)
	}))
	t.Cleanup(srv.Close)
	_, portText, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	port, _ := strconv.Atoi(portText)
	return port
}

func TestWatchEventsStreamsUntilCancelled(t *testing.T) {
	reqs := make(chan map[string]any, 1)
	port := fakeAddon(t, func(ctx context.Context, c *websocket.Conn, req map[string]any) {
		reqs <- req
		_ = wsjson.Write(ctx, c, map[string]any{"jsonrpc": "2.0", "id": 1.0, "result": map[string]any{"topics": []string{"activity", "game"}, "available": watchTopics}})
		_ = wsjson.Write(ctx, c, map[string]any{"jsonrpc": "2.0", "method": "events/game", "params": map[string]any{"playing": false}})
		_ = wsjson.Write(ctx, c, map[string]any{"jsonrpc": "2.0", "method": "godot/progress", "params": map[string]any{"progress": 1}})
		_ = wsjson.Write(ctx, c, map[string]any{"jsonrpc": "2.0", "method": "events/activity", "params": map[string]any{"seq": 1, "type": "edit"}})
		<-ctx.Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var events []string
	emit := func(topic string, data json.RawMessage) error {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, topic+" "+string(data))
		if len(events) == 2 {
			cancel() // Ctrl-C
		}
		return nil
	}
	var errOut bytes.Buffer
	rc := watchEvents(ctx, port, []string{"activity", "game"}, emit, &errOut)
	if rc != 0 {
		t.Fatalf("rc = %d after cancel, want 0 (stderr %q)", rc, errOut.String())
	}
	gotReq := <-reqs
	if gotReq["method"] != "events.subscribe" {
		t.Errorf("request = %v, want events.subscribe", gotReq)
	}
	if topics, _ := gotReq["params"].(map[string]any)["topics"].([]any); len(topics) != 2 || topics[0] != "activity" || topics[1] != "game" {
		t.Errorf("subscribe params = %v, want topics [activity game]", gotReq["params"])
	}
	want := []string{`game {"playing":false}`, `activity {"seq":1,"type":"edit"}`}
	if !slices.Equal(events, want) {
		t.Errorf("events = %v, want %v (progress frames are not events)", events, want)
	}
	if !strings.Contains(errOut.String(), "subscribed to activity, game") {
		t.Errorf("stderr = %q, want the subscribe echo", errOut.String())
	}
}

func TestWatchEventsOlderAddon(t *testing.T) {
	port := fakeAddon(t, func(ctx context.Context, c *websocket.Conn, _ map[string]any) {
		_ = wsjson.Write(ctx, c, map[string]any{"jsonrpc": "2.0", "id": 1.0, "error": map[string]any{"code": -32601, "message": "Method not found: events.subscribe"}})
		<-ctx.Done()
	})
	var errOut bytes.Buffer
	rc := watchEvents(context.Background(), port, watchTopics, func(string, json.RawMessage) error { return nil }, &errOut)
	if rc != 1 || !strings.Contains(errOut.String(), "predates pushed events") {
		t.Errorf("rc = %d, stderr %q; want 1 and the older-addon message", rc, errOut.String())
	}
}

func TestWatchEventsRefusedTopic(t *testing.T) {
	port := fakeAddon(t, func(ctx context.Context, c *websocket.Conn, _ map[string]any) {
		_ = wsjson.Write(ctx, c, map[string]any{"jsonrpc": "2.0", "id": 1.0, "error": map[string]any{"code": -32602, "message": "Unknown event topic(s): x",
			"data": map[string]any{"unknown_topics_hint": "'x' is not an event topic"}}})
		<-ctx.Done()
	})
	var errOut bytes.Buffer
	rc := watchEvents(context.Background(), port, watchTopics, func(string, json.RawMessage) error { return nil }, &errOut)
	if rc != 1 || !strings.Contains(errOut.String(), "-32602") || !strings.Contains(errOut.String(), "'x' is not an event topic") {
		t.Errorf("rc = %d, stderr %q; want 1 with the code and the hint", rc, errOut.String())
	}
}

func TestWatchEventsConnectionLost(t *testing.T) {
	port := fakeAddon(t, func(ctx context.Context, c *websocket.Conn, _ map[string]any) {
		_ = wsjson.Write(ctx, c, map[string]any{"jsonrpc": "2.0", "id": 1.0, "result": map[string]any{"topics": watchTopics}})
		_ = c.Close(websocket.StatusGoingAway, "Editor shutting down")
	})
	var errOut bytes.Buffer
	rc := watchEvents(context.Background(), port, watchTopics, func(string, json.RawMessage) error { return nil }, &errOut)
	if rc != 1 || !strings.Contains(errOut.String(), "Editor shutting down") {
		t.Errorf("rc = %d, stderr %q; want 1 naming the close reason", rc, errOut.String())
	}
}

func TestWatchEventsNothingListening(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	if rc := watchEvents(context.Background(), port, watchTopics, func(string, json.RawMessage) error { return nil }, &bytes.Buffer{}); rc != watchDialFailed {
		t.Errorf("rc = %d with nothing listening, want watchDialFailed", rc)
	}
}
