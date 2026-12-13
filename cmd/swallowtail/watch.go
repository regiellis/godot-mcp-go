package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bynine/godot-mcp-go/internal/client"
	"github.com/bynine/godot-mcp-go/internal/protocol"
	"github.com/bynine/godot-mcp-go/internal/ui"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// watchTopics are the addon's pushed-event topics, in the order the addon
// lists them (websocket_server.gd EVENT_TOPICS).
var watchTopics = []string{"activity", "calls", "game"}

type watchFlags struct {
	topics  *string
	format  *string
	port    *int
	project *string
}

// newWatchFlags builds watch's flag set. Split out so a test can hold it
// against completion.go's list.
func newWatchFlags() (*flag.FlagSet, watchFlags) {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	w := watchFlags{
		topics:  fs.String("topics", "all", "comma-separated topics: activity, calls, game, or all"),
		format:  fs.String("format", "", "json (one JSON line per event, the piped default) or pretty (a short human line, the terminal default); env SWALLOWTAIL_FORMAT applies when unset"),
		port:    fs.Int("port", 0, "addon WebSocket port (0 = env SWALLOWTAIL_PORT, then discovery file, then default 9080)"),
		project: fs.String("project", "", "Godot project dir for discovery (default: cwd)"),
	}
	fs.Usage = subHelp(fs, "print the editor's pushed events as they happen",
		[]string{
			"swallowtail watch [--topics activity,calls,game] [--format json|pretty] [--project DIR] [--port N]",
		},
		`Subscribes over the addon's WebSocket (events.subscribe) and prints one line
per event until interrupted: {"topic": ..., "data": ...} when piped or with
--format json, a time/topic/summary line on a terminal. Topics: activity (an
editor.activity entry: selection, scene switches, saves, edits), calls (each
routed command, as stats snapshot's recent entries carry it), game
({"playing": bool}, the current state once, then each change). A data object
carrying "dropped": N means N earlier events were lost because this reader fell
behind. Ctrl-C exits 0; a lost connection or an addon without pushed events
exits 1.`)
	return fs, w
}

// runWatch is the local `watch` subcommand: one long-lived subscription.
func runWatch(args []string) int {
	fs, opts := newWatchFlags()
	if rc := parseSub(fs, args); rc >= 0 {
		return rc
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "watch: unexpected argument %q (topics go in --topics)\n", fs.Arg(0))
		return 2
	}
	topics, err := parseWatchTopics(*opts.topics)
	if err != nil {
		fmt.Fprintln(os.Stderr, "watch:", err)
		return 2
	}
	format, err := resolveWatchFormat(*opts.format, globalFlagValue("format"), client.Env("SWALLOWTAIL_FORMAT"), ui.IsTerminal(os.Stdout))
	if err != nil {
		fmt.Fprintln(os.Stderr, "watch:", err)
		return 2
	}

	port := *opts.port
	if port == 0 { // `swallowtail --port N watch` names it before the subcommand
		port, _ = strconv.Atoi(globalFlagValue("port"))
	}
	cwd := *opts.project
	if cwd == "" {
		cwd = cliWorkingDirectory()
	}
	res := client.ResolvePortSource(port, cwd)
	if res.Err != nil {
		fmt.Fprintln(os.Stderr, "watch:", res.Err)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// The same guard as the <group> <command> path: a guessed port can belong to
	// another project's editor, whose events would read as this one's.
	if *opts.project != "" {
		res.Disc = nil
	}
	if mm := client.CheckProject(ctx, res); mm != nil {
		printMismatch(mm)
		if mm.Fatal() || *opts.project != "" {
			return 1
		}
	}

	emit := newWatchPrinter(format, os.Stdout, ui.Out, time.Now)
	rc := watchEvents(ctx, res.Port, topics, emit, os.Stderr)
	if rc == watchDialFailed {
		printDiagnosis(client.Diagnose(cwd, res.Port))
		return 1
	}
	return rc
}

// globalFlagValue reads a global flag set before the subcommand name, or "".
func globalFlagValue(name string) string {
	if f := flag.Lookup(name); f != nil {
		return f.Value.String()
	}
	return ""
}

// parseWatchTopics turns --topics into the list sent to events.subscribe.
// "all" (or nothing) means every topic; an unknown name is refused with the
// router's did-you-mean, before anything is dialed.
func parseWatchTopics(s string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(s, ",") {
		t := strings.ToLower(strings.TrimSpace(part))
		switch {
		case t == "":
			continue
		case t == "all":
			return append([]string(nil), watchTopics...), nil
		case !slices.Contains(watchTopics, t):
			return nil, fmt.Errorf("unknown topic %s%s; topics are %s, or all", quoteKey(t), didYouMean(t, watchTopics), strings.Join(watchTopics, ", "))
		case !seen[t]:
			seen[t] = true
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return append([]string(nil), watchTopics...), nil
	}
	// The addon's order, so the subscribe echo reads the same however it was typed.
	sort.SliceStable(out, func(i, j int) bool { return slices.Index(watchTopics, out[i]) < slices.Index(watchTopics, out[j]) })
	return out, nil
}

// resolveWatchFormat picks json or pretty: watch's own --format, then a global
// --format given before the subcommand, then SWALLOWTAIL_FORMAT, then pretty on
// a terminal and json when piped. ndjson is accepted as json, since json here
// already means one object per line; an env value watch cannot render falls
// through to the default, as the main path treats a bad env value.
func resolveWatchFormat(flagValue, globalValue, envValue string, terminal bool) (string, error) {
	for i, v := range []string{flagValue, globalValue, envValue} {
		v = strings.ToLower(strings.TrimSpace(v))
		switch v {
		case "":
			continue
		case "json", "ndjson":
			return "json", nil
		case "pretty":
			return "pretty", nil
		}
		if i < 2 {
			return "", fmt.Errorf("unknown --format %q (watch prints json or pretty)", v)
		}
	}
	if terminal {
		return "pretty", nil
	}
	return "json", nil
}

// watchDialFailed is watchEvents' code for "nothing answered", which the caller
// turns into the discovery verdict the <group> <command> path prints.
const watchDialFailed = -1

// watchEvents dials the addon, subscribes, and hands every pushed event to
// emit until ctx ends (exit 0) or the connection drops (exit 1). Notes for a
// person go to errOut, never into the event stream.
func watchEvents(ctx context.Context, port int, topics []string, emit func(topic string, data json.RawMessage) error, errOut io.Writer) int {
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	conn, _, err := websocket.Dial(dctx, fmt.Sprintf("ws://127.0.0.1:%d", port), nil)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return 0
		}
		return watchDialFailed
	}
	defer conn.CloseNow()
	conn.SetReadLimit(64 << 20)

	const subscribeID = 1
	if err := wsjson.Write(ctx, conn, protocol.NewRequest(subscribeID, "events.subscribe", map[string]any{"topics": topics})); err != nil {
		if ctx.Err() != nil {
			return 0
		}
		fmt.Fprintln(errOut, "watch: sending events.subscribe:", err)
		return 1
	}
	for {
		var f struct {
			protocol.Response
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := protocol.ReadFrame(ctx, conn, &f); err != nil {
			if errors.Is(err, protocol.ErrBadFrame) && ctx.Err() == nil {
				fmt.Fprintln(errOut, "watch: skipped a frame that is not JSON:", err)
				continue
			}
			if ctx.Err() != nil {
				_ = conn.Close(websocket.StatusNormalClosure, "")
				return 0
			}
			fmt.Fprintln(errOut, "watch: connection to the editor closed:", watchCloseReason(err))
			return 1
		}
		if f.ID != "" {
			if !f.IDEquals(subscribeID) {
				continue
			}
			if f.Error != nil {
				return watchSubscribeRefused(f.Error, errOut)
			}
			var res struct {
				Topics []string `json:"topics"`
			}
			_ = json.Unmarshal(f.Result, &res)
			fmt.Fprintf(errOut, "watch: subscribed to %s on port %d (Ctrl-C to stop)\n", strings.Join(res.Topics, ", "), port)
			continue
		}
		topic, ok := strings.CutPrefix(f.Method, "events/")
		if !ok {
			continue // godot/progress and heartbeats are not events
		}
		if err := emit(topic, f.Params); err != nil {
			if errors.Is(err, os.ErrClosed) || ctx.Err() != nil {
				return 0
			}
			fmt.Fprintln(errOut, "watch: writing event:", err)
			return 1
		}
	}
}

func watchSubscribeRefused(e *protocol.Error, errOut io.Writer) int {
	if e.Code == -32601 {
		fmt.Fprintln(errOut, "watch: this editor's Swallowtail addon predates pushed events (events.subscribe answered -32601).")
		fmt.Fprintln(errOut, "Update the addon in the project (swallowtail install --force), then restart the editor.")
		return 1
	}
	msg := fmt.Sprintf("watch: events.subscribe refused (%d): %s", e.Code, e.Message)
	if hint, ok := e.Data["unknown_topics_hint"].(string); ok && hint != "" {
		msg += "\n" + hint
	}
	fmt.Fprintln(errOut, msg)
	return 1
}

func watchCloseReason(err error) string {
	var ce websocket.CloseError
	if errors.As(err, &ce) {
		if ce.Reason != "" {
			return fmt.Sprintf("%s (code %d)", ce.Reason, ce.Code)
		}
		return fmt.Sprintf("code %d", ce.Code)
	}
	return err.Error()
}

// newWatchPrinter returns the per-event writer for a format: a JSON line of
// {"topic", "data"} with data passed through as the addon sent it, or a short
// human line of time, topic and summary.
func newWatchPrinter(format string, w io.Writer, p ui.Palette, now func() time.Time) func(string, json.RawMessage) error {
	if format == "json" {
		return func(topic string, data json.RawMessage) error {
			var buf bytes.Buffer
			if len(data) == 0 || json.Compact(&buf, data) != nil {
				buf.Reset()
				buf.WriteString("null")
			}
			// The addon's text as it sent it: Marshal would HTML-escape <, > and &
			// inside the passed-through data.
			enc := json.NewEncoder(w)
			enc.SetEscapeHTML(false)
			return enc.Encode(struct {
				Topic string          `json:"topic"`
				Data  json.RawMessage `json:"data"`
			}{topic, buf.Bytes()})
		}
	}
	return func(topic string, data json.RawMessage) error {
		_, err := fmt.Fprintln(w, watchLine(topic, data, p, now()))
		return err
	}
}

// watchLine renders one event for a person: "15:04:05 activity selection Player".
func watchLine(topic string, data json.RawMessage, p ui.Palette, at time.Time) string {
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	summary := watchSummary(topic, m, data, p)
	line := p.Dim(at.Format("15:04:05")) + " " + p.Key(padRight(topic, 8)) + " " + summary
	if n, ok := m["dropped"].(float64); ok && n > 0 {
		line += " " + p.Warn(fmt.Sprintf("(%d earlier events dropped)", int(n)))
	}
	return line
}

func watchSummary(topic string, m map[string]any, raw json.RawMessage, p ui.Palette) string {
	str := func(k string) string {
		if v, ok := m[k].(string); ok {
			return v
		}
		return ""
	}
	switch topic {
	case "activity":
		kind := str("type")
		detail := ""
		switch kind {
		case "selection":
			var nodes []string
			if arr, ok := m["nodes"].([]any); ok {
				for _, n := range arr {
					nodes = append(nodes, fmt.Sprint(n))
				}
			}
			detail = strings.Join(nodes, ", ")
			if detail == "" {
				detail = p.Dim("(nothing selected)")
			}
		case "scene_changed", "scene_closed", "scene_saved", "resource_saved":
			detail = str("path")
			if detail == "" {
				detail = p.Dim("(unsaved scene)")
			}
		case "edit":
		default:
			detail = watchRest(m, "seq", "at", "type", "dropped")
		}
		out := p.Bold(kind)
		if detail != "" {
			out += " " + detail
		}
		if seq, ok := m["seq"].(float64); ok {
			out += " " + p.Dim(fmt.Sprintf("#%d", int(seq)))
		}
		return out
	case "calls":
		status := p.OK("ok")
		if ok, _ := m["ok"].(bool); !ok {
			status = p.Fail("FAIL")
		}
		out := p.Bold(str("method")) + " " + status
		if ms, ok := m["ms"].(float64); ok {
			out += " " + p.Num(fmt.Sprintf("%dms", int(ms)))
		}
		if params := str("params"); params != "" {
			out += " " + p.Dim(params)
		}
		if e, ok := m["error"].(map[string]any); ok {
			if msg, ok := e["message"].(string); ok && msg != "" {
				out += " " + p.Fail(msg)
			}
		}
		return out
	case "game":
		if playing, _ := m["playing"].(bool); playing {
			return p.OK("playing")
		}
		return p.Dim("stopped")
	}
	var buf bytes.Buffer
	if json.Compact(&buf, raw) != nil {
		return string(raw)
	}
	return buf.String()
}

// watchRest renders the fields of an unfamiliar activity entry, minus the ones
// the line already shows, as compact sorted key=value pairs.
func watchRest(m map[string]any, skip ...string) string {
	var keys []string
	for k := range m {
		if !slices.Contains(skip, k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		v, _ := json.Marshal(m[k])
		parts = append(parts, k+"="+string(v))
	}
	return strings.Join(parts, " ")
}
