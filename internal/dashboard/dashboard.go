// Package dashboard serves Swallowtail Studio: the opt-in local web workspace
// that grew out of the stats dashboard. It holds one persistent, multiplexed
// WebSocket to the editor addon (bridge.go), keeps the stats.snapshot cache the
// OVERVIEW and TIMELINE tabs read, and serves the Studio panels (scene tree and
// inspector, runtime workspace, command palette, API browser, playtest
// reports), each in its own panel_*.go with its template, script and styles
// under assets/panels/. Every request passes the loopback and session-token
// gate in security.go, because Studio can change the project.
package dashboard

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed assets
var assetsFS embed.FS

const pollInterval = 1500 * time.Millisecond

type Call struct {
	Ts     int64  `json:"ts"`
	Method string `json:"method"`
	OK     bool   `json:"ok"`
	Ms     int    `json:"ms"`
	Params string `json:"params"`
}

type Snapshot struct {
	UptimeMs          int64          `json:"uptime_ms"`
	TotalCalls        int            `json:"total_calls"`
	Errors            int            `json:"errors"`
	ActiveConnections int            `json:"active_connections"`
	TotalConnections  int            `json:"total_connections"`
	CommandCount      int            `json:"command_count"`
	Playing           bool           `json:"playing"`
	ByGroup           map[string]int `json:"by_group"`
	ByMethod          map[string]int `json:"by_method"`
	Recent            []Call         `json:"recent"`
}

// Options configures one Studio server.
type Options struct {
	HTTPPort int
	// Resolve returns the addon's WebSocket port, fresh on every (re)connect.
	Resolve func() (int, error)
	// ProjectDir is the Godot project root (the directory holding project.godot),
	// for panels that read the project's files directly, such as playtest reports.
	ProjectDir string
}

type server struct {
	opts   Options
	caller Caller  // the editor; the bridge in production, a fake in tests
	bridge *bridge // nil in tests
	hub    *hub
	token  string
	tmpl   *template.Template
	index  *template.Template

	mu   sync.RWMutex
	snap Snapshot
	have bool // at least one snapshot arrived on the current connection
}

// panelRoutes is every Studio panel's route registration, in tab order. Each
// panel owns its panel_*.go file and its assets/panels/<name>.* files.
func (s *server) panelRoutes(mux *http.ServeMux) {
	s.sceneRoutes(mux)
	s.runtimeRoutes(mux)
	s.commandsRoutes(mux)
	s.apiRoutes(mux)
	s.playtestRoutes(mux)
}

func parseTemplates() (*template.Template, *template.Template, error) {
	tmpl, err := template.New("frag").Funcs(funcs).ParseFS(assetsFS, "assets/fragments.tmpl", "assets/panels/*.tmpl")
	if err != nil {
		return nil, nil, err
	}
	index, err := template.New("index.html").Funcs(funcs).ParseFS(assetsFS, "assets/index.html")
	if err != nil {
		return nil, nil, err
	}
	return tmpl, index, nil
}

func newServer(opts Options, caller Caller, b *bridge, h *hub) (*server, error) {
	tmpl, index, err := parseTemplates()
	if err != nil {
		return nil, err
	}
	return &server{opts: opts, caller: caller, bridge: b, hub: h, token: newToken(), tmpl: tmpl, index: index}, nil
}

// handler is the whole Studio HTTP surface behind the security gate.
func (s *server) handler() http.Handler {
	staticFS, _ := fs.Sub(assetsFS, "assets")
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))))
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /fragment/overview", s.handleOverview)
	mux.HandleFunc("GET /fragment/feed", s.handleFeed)
	mux.HandleFunc("POST /api/call", s.handleCall)
	mux.HandleFunc("GET /api/state", s.handleState)
	mux.HandleFunc("GET /events", s.handleEvents)
	s.panelRoutes(mux)
	return guard{port: s.opts.HTTPPort, token: s.token}.wrap(mux)
}

// Run starts Studio (blocking): the editor bridge, the stats poller and the
// HTTP server on 127.0.0.1:opts.HTTPPort.
func Run(opts Options) error {
	h := newHub()
	b := newBridge(opts.Resolve, h)
	s, err := newServer(opts, b, b, h)
	if err != nil {
		return err
	}
	ctx := context.Background()
	go b.run(ctx)
	go s.pollStats(ctx)

	addr := fmt.Sprintf("127.0.0.1:%d", opts.HTTPPort)
	fmt.Fprintf(os.Stderr, "swallowtail studio → http://%s\n", addr)
	return http.ListenAndServe(addr, s.handler())
}

// --- Stats poller (over the shared bridge) -----------------------------------

func (s *server) pollStats(ctx context.Context) {
	for ctx.Err() == nil {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		raw, err := s.caller.Call(cctx, "stats.snapshot", nil)
		cancel()
		if err == nil {
			var snap Snapshot
			if json.Unmarshal(raw, &snap) == nil {
				s.set(snap)
				if s.bridge != nil {
					s.bridge.notePlaying(snap.Playing)
				}
			}
		} else {
			s.mu.Lock()
			s.have = false
			s.mu.Unlock()
		}
		select {
		case <-time.After(pollInterval):
		case <-ctx.Done():
			return
		}
	}
}

func (s *server) set(snap Snapshot) {
	s.mu.Lock()
	s.snap, s.have = snap, true
	s.mu.Unlock()
}

// read returns the cached snapshot, whether the editor is connected, and the
// last connection error.
func (s *server) read() (Snapshot, bool, string) {
	s.mu.RLock()
	snap, have := s.snap, s.have
	s.mu.RUnlock()
	if s.bridge == nil {
		return snap, have, ""
	}
	up, _, lastErr := s.bridge.state()
	return snap, up && have, lastErr
}

// --- HTTP handlers ----------------------------------------------------------

func (s *server) handleIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := s.index.Execute(w, map[string]string{"Token": s.token}); err != nil {
		http.Error(w, err.Error(), 500)
	}
}

type kv struct {
	Key string
	Val int
	Pct int
}

type overviewVM struct {
	Snapshot
	Connected      bool
	LastErr        string
	Uptime         string
	ErrRate        int
	Groups         []kv   // by-group counts, sorted desc, capped to the top 8
	RecentErrors   []Call // latest failed calls, newest first, max 5
	RecentErrCount int    // failed calls within the recent window
	LatestErr      *Call  // newest failed call (drives the banner), nil when none
	Buckets        []int  // 10 per-minute bars as height % (idx 0 oldest .. idx 9 now)
	CadenceEmpty   bool   // no calls in the last 10 min (or offline): render the flat state
}

func (s *server) handleOverview(w http.ResponseWriter, r *http.Request) {
	snap, conn, lerr := s.read()
	vm := overviewVM{
		Snapshot:  snap,
		Connected: conn,
		LastErr:   lerr,
		Uptime:    humanDur(snap.UptimeMs),
		Groups:    topKV(sortedKV(snap.ByGroup), 8),
	}
	if snap.TotalCalls > 0 {
		vm.ErrRate = snap.Errors * 100 / snap.TotalCalls
	}
	vm.RecentErrors, vm.RecentErrCount, vm.LatestErr = recentErrors(snap.Recent, 5)
	vm.Buckets, vm.CadenceEmpty = cadenceBuckets(snap.Recent, time.Now())
	if !conn {
		vm.CadenceEmpty = true // no live cadence to plot when the editor is unreachable
	}
	s.render(w, "overview", vm)
}

type feedRow struct {
	Call
	GapMin int // >0 → render a "gap" separator before this row (minutes since the newer row)
}

type feedVM struct {
	Rows      []feedRow
	Connected bool
	Total     int  // rows in the recent window
	ErrCount  int  // failed rows in the window
	Groups    []kv // top-4 groups within the window (filter chips)
}

func (s *server) handleFeed(w http.ResponseWriter, r *http.Request) {
	snap, conn, _ := s.read()
	s.render(w, "feed", buildFeedVM(snap, conn))
}

// buildFeedVM enriches the newest-first recent window with per-row gap markers
// and computes the filter-chip counts (ALL / ERR / top-4 groups) over the window.
func buildFeedVM(snap Snapshot, conn bool) feedVM {
	vm := feedVM{Connected: conn, Total: len(snap.Recent)}
	counts := make(map[string]int, 8)
	rows := make([]feedRow, 0, len(snap.Recent))
	for i, c := range snap.Recent {
		if !c.OK {
			vm.ErrCount++
		}
		counts[groupOf(c.Method)]++
		row := feedRow{Call: c}
		if i > 0 { // Recent is newest-first; row i-1 is the newer neighbour
			if gap := snap.Recent[i-1].Ts - c.Ts; gap > 5*60*1000 {
				row.GapMin = int(gap / 60000)
			}
		}
		rows = append(rows, row)
	}
	vm.Rows = rows
	vm.Groups = topKV(sortedKV(counts), 4)
	return vm
}

func (s *server) render(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.ExecuteTemplate(w, name, data); err != nil {
		http.Error(w, err.Error(), 500)
	}
}

func sortedKV(m map[string]int) []kv {
	out := make([]kv, 0, len(m))
	max := 0
	for k, v := range m {
		out = append(out, kv{Key: k, Val: v})
		if v > max {
			max = v
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Val != out[j].Val {
			return out[i].Val > out[j].Val
		}
		return out[i].Key < out[j].Key
	})
	if max > 0 {
		for i := range out {
			out[i].Pct = out[i].Val * 100 / max
		}
	}
	return out
}

func topKV(in []kv, n int) []kv {
	if len(in) > n {
		return in[:n]
	}
	return in
}

// recentErrors walks the newest-first window and returns up to limit failed
// calls (newest first), the total failed count, and the newest failure (banner).
func recentErrors(recent []Call, limit int) (list []Call, count int, latest *Call) {
	for i := range recent {
		if recent[i].OK {
			continue
		}
		count++
		if latest == nil {
			c := recent[i]
			latest = &c
		}
		if len(list) < limit {
			list = append(list, recent[i])
		}
	}
	return
}

// cadenceBuckets bins recent-call timestamps into 10 one-minute buckets over the
// last 10 minutes and scales each to a 0-100 height percentage of the busiest
// bucket. Index 0 is the oldest minute, index 9 the current one. empty is true
// when no call lands in the window, so the chart renders its flat "none" state.
func cadenceBuckets(recent []Call, now time.Time) (pcts []int, empty bool) {
	counts := make([]int, 10)
	nowMs := now.UnixMilli()
	for _, c := range recent {
		age := nowMs - c.Ts
		if age < 0 {
			age = 0
		}
		mins := int(age / 60000)
		if mins > 9 {
			continue
		}
		counts[9-mins]++
	}
	peak := 0
	for _, v := range counts {
		if v > peak {
			peak = v
		}
	}
	if peak == 0 {
		return make([]int, 10), true
	}
	out := make([]int, 10)
	for i, v := range counts {
		out[i] = v * 100 / peak
	}
	return out, false
}

// groupOf returns the command group (the segment before the first dot).
func groupOf(method string) string {
	if i := strings.IndexByte(method, '.'); i >= 0 {
		return method[:i]
	}
	return method
}

var funcs = template.FuncMap{
	"timeAgo": func(ts int64) string {
		d := time.Since(time.UnixMilli(ts))
		switch {
		case d < time.Second:
			return "just now"
		case d < time.Minute:
			return fmt.Sprintf("%ds ago", int(d.Seconds()))
		case d < time.Hour:
			return fmt.Sprintf("%dm ago", int(d.Minutes()))
		default:
			return fmt.Sprintf("%dh ago", int(d.Hours()))
		}
	},
	// clock renders a millisecond Unix timestamp as HH:MM:SS (local time).
	"clock": func(ts int64) string {
		return time.UnixMilli(ts).Format("15:04:05")
	},
	// dur formats a millisecond duration as "12ms" or "3.6s".
	"dur": func(ms int) string {
		if ms < 1000 {
			return fmt.Sprintf("%dms", ms)
		}
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	},
	// trunc clips s to n runes, appending an ellipsis when it overflows.
	"trunc": func(n int, s string) string {
		r := []rune(s)
		if len(r) <= n {
			return s
		}
		return string(r[:n]) + "…"
	},
	"group": groupOf,
}

func humanDur(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
}
