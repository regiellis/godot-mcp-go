package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bynine/godot-mcp-go/internal/client"
	"github.com/bynine/godot-mcp-go/internal/playtest"
)

// The PLAYTESTS panel lists the sessions the game's recorder wrote, renders
// one session's report from internal/playtest's analysis structs (never from
// its Markdown), and diffs two sessions with playtest.Compare. Recording itself
// (playtest.start/mark/stop/status) goes through Studio.call from the page.
//
//	GET /panel/playtest                                   the panel shell
//	GET /panel/playtest/list                              the sessions, newest first (HTML)
//	GET /panel/playtest/report?file=NAME&fps=60           one session's report (HTML)
//	GET /panel/playtest/compare?before=A&after=B&fps=60   two sessions compared (HTML)
//
// Sessions live in <game user-data dir>/swallowtail-playtests/, resolved from
// the project with client.GameUserDataDir exactly as `playtest report --latest`
// resolves it. A request names a file by its bare name; playtestFileName
// refuses anything that could leave that directory.

const (
	playtestStripBars = 720 // frame-time strip columns at most
	playtestListSlow  = 12  // slow frames listed, worst first
	playtestListMax   = 100 // events and marks listed in full before a "more" note
	// playtestSlowFactor mirrors internal/playtest's slowFrameFactor (unexported):
	// a frame over budget x this counts as slow. TestPlaytestSlowFactorMatches
	// pins the two together through the report's SlowFramesPct.
	playtestSlowFactor = 1.5
)

func init() {
	funcs["ptNum"] = playtestNum
	funcs["ptSigned"] = playtestSigned
	funcs["ptPct"] = func(p *float64) string {
		if p == nil {
			return ""
		}
		return "(" + playtestSigned(*p, 1) + "%)"
	}
	funcs["ptWhen"] = func(unix float64) string {
		if unix <= 0 {
			return "-"
		}
		return time.Unix(int64(unix), 0).Format("2006-01-02 15:04:05")
	}
	funcs["ptJoinInts"] = func(v []int) string {
		parts := make([]string, len(v))
		for i, n := range v {
			parts[i] = strconv.Itoa(n)
		}
		return strings.Join(parts, "x")
	}
	funcs["ptSection"] = playtestSectionLabel
	funcs["ptCounters"] = playtestCounterDeltas
	funcs["ptNeg"] = func(v float64) float64 { return -v }
	funcs["ptDiv"] = func(v, d float64) float64 { return v / d }
}

// playtestNum formats with at most digits decimals and no trailing zeros, the
// same rule the Markdown report uses.
func playtestNum(v float64, digits int) string {
	s := strconv.FormatFloat(v, 'f', digits, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "-0" {
		s = "0"
	}
	return s
}

func playtestSigned(v float64, digits int) string {
	s := playtestNum(v, digits)
	if v > 0 && s != "0" {
		return "+" + s
	}
	return s
}

func (s *server) playtestRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /panel/playtest", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, "panel-playtest", playtestShellVM{ProjectDir: s.opts.ProjectDir, TargetFPS: playtest.DefaultTargetFPS})
	})
	mux.HandleFunc("GET /panel/playtest/list", s.handlePlaytestList)
	mux.HandleFunc("GET /panel/playtest/report", s.handlePlaytestReport)
	mux.HandleFunc("GET /panel/playtest/compare", s.handlePlaytestCompare)
}

type playtestShellVM struct {
	ProjectDir string
	TargetFPS  int
}

// errPlaytestNoProject is the state when Studio does not know the project.
var errPlaytestNoProject = errors.New("no project directory")

// playtestDir is the sessions folder for the project Studio serves.
func (s *server) playtestDir() (string, error) {
	if s.opts.ProjectDir == "" {
		return "", errPlaytestNoProject
	}
	dir, err := client.GameUserDataDir(s.opts.ProjectDir)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", filepath.Join(s.opts.ProjectDir, "project.godot"), err)
	}
	return filepath.Join(dir, playtest.SessionsDir), nil
}

// playtestFileName validates a session file name from a request: a bare name
// ending in .json, with no path separator, no drive or stream colon, no "..",
// and not hidden. It is the whole of what may name a file.
func playtestFileName(name string) error {
	switch {
	case name == "":
		return errors.New("no session file named")
	case len(name) > 255:
		return errors.New("session file name is too long")
	case strings.ContainsAny(name, `/\:`) || strings.ContainsRune(name, 0):
		return fmt.Errorf("%q is not a bare file name", name)
	case strings.Contains(name, ".."):
		return fmt.Errorf("%q may not contain ..", name)
	case strings.HasPrefix(name, "."):
		return fmt.Errorf("%q is a hidden file", name)
	case !strings.HasSuffix(strings.ToLower(name), ".json"):
		return fmt.Errorf("%q is not a .json session file", name)
	case filepath.Base(name) != name:
		return fmt.Errorf("%q is not a bare file name", name)
	}
	return nil
}

// playtestPath resolves a requested name to a regular file inside dir. A
// symlink or anything else that is not a plain file is refused, so a link
// planted in the folder cannot point the panel outside it.
func playtestPath(dir, name string) (string, error) {
	if err := playtestFileName(name); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if filepath.Dir(path) != filepath.Clean(dir) {
		return "", fmt.Errorf("%q resolves outside the sessions folder", name)
	}
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%s is not in %s", name, dir)
		}
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", name)
	}
	return path, nil
}

// --- Session list -----------------------------------------------------------

// playtestEntry is one row of the list: the session header's cheap facts, or
// the error that kept the file from being read.
type playtestEntry struct {
	File      string
	Path      string
	Modified  time.Time
	Size      int64
	Err       string
	Name      string
	Started   float64
	DurationS float64
	Frames    int
	Marks     int
	Events    int
	Errors    int
	Inputs    int
	Scene     string
	EndedBy   string
	Headless  bool
	Truncated bool
}

// playtestCache keeps parsed list rows by path, size and modification time, so
// the list does not reparse every session on every refresh.
var playtestCache = struct {
	sync.Mutex
	m map[string]playtestEntry
}{m: map[string]playtestEntry{}}

func playtestEntryFor(path string) playtestEntry {
	e := playtestEntry{File: filepath.Base(path), Path: path}
	info, err := os.Lstat(path)
	if err != nil {
		e.Err = err.Error()
		return e
	}
	e.Modified, e.Size = info.ModTime(), info.Size()
	if !info.Mode().IsRegular() {
		e.Err = "not a regular file; the panel reads only plain session files"
		return e
	}
	playtestCache.Lock()
	c, ok := playtestCache.m[path]
	playtestCache.Unlock()
	if ok && c.Size == e.Size && c.Modified.Equal(e.Modified) {
		return c
	}
	sess, err := playtest.Load(path)
	if err != nil {
		e.Err = err.Error()
	} else {
		e.Name, e.Started, e.DurationS = sess.Name, sess.StartedUnix, sess.DurationMS/1000
		e.Frames = len(sess.Frames.TimesMS)
		e.Marks, e.Events, e.Errors, e.Inputs = len(sess.Marks), len(sess.Events), len(sess.Errors), len(sess.Inputs)
		e.Scene, e.EndedBy, e.Headless, e.Truncated = sess.Scene, sess.EndedBy, sess.Headless, sess.Truncated
	}
	playtestCache.Lock()
	playtestCache.m[path] = e
	playtestCache.Unlock()
	return e
}

type playtestListVM struct {
	NoProject  bool
	Dir        string
	Err        string
	NoSessions bool
	Entries    []playtestEntry
}

func (s *server) playtestList() playtestListVM {
	dir, err := s.playtestDir()
	if errors.Is(err, errPlaytestNoProject) {
		return playtestListVM{NoProject: true}
	}
	if err != nil {
		return playtestListVM{Err: err.Error()}
	}
	vm := playtestListVM{Dir: dir}
	paths, err := playtest.Newest(dir)
	if err != nil {
		if errors.Is(err, playtest.ErrNoSessions) {
			vm.NoSessions = true
		} else {
			vm.Err = err.Error()
		}
		return vm
	}
	for _, p := range paths {
		vm.Entries = append(vm.Entries, playtestEntryFor(p))
	}
	return vm
}

func (s *server) handlePlaytestList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, "playtest-list", s.playtestList())
}

// --- Report -----------------------------------------------------------------

// playtestFPS reads ?fps=, defaulting to 60 and bounded like --target-fps.
func playtestFPS(r *http.Request) (float64, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("fps"))
	if raw == "" {
		return playtest.DefaultTargetFPS, nil
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(f) || f <= 0 || f > 1000 {
		return 0, fmt.Errorf("target fps must be a number between 0 and 1000, got %q", raw)
	}
	return f, nil
}

type playtestErrVM struct {
	Title   string
	Message string
	File    string
}

func (s *server) playtestError(w http.ResponseWriter, status int, title, file string, err error) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = s.tmpl.ExecuteTemplate(w, "playtest-error", playtestErrVM{Title: title, Message: err.Error(), File: file})
}

// playtestLoad resolves, reads and analyzes one requested session.
func (s *server) playtestLoad(name string, fps float64) (*playtest.Session, playtest.Report, int, error) {
	dir, err := s.playtestDir()
	if err != nil {
		if errors.Is(err, errPlaytestNoProject) {
			return nil, playtest.Report{}, http.StatusConflict, errors.New("Studio does not know the project: run studio from the project, or pass --project")
		}
		return nil, playtest.Report{}, http.StatusInternalServerError, err
	}
	path, err := playtestPath(dir, name)
	if err != nil {
		status := http.StatusBadRequest
		if playtestFileName(name) == nil {
			status = http.StatusNotFound
		}
		return nil, playtest.Report{}, status, err
	}
	sess, err := playtest.Load(path)
	if err != nil {
		// The file is there but is not a readable session: show why, as a page.
		return nil, playtest.Report{}, http.StatusOK, err
	}
	rep := playtest.Analyze(sess, playtest.Options{TargetFPS: fps})
	rep.Source = path
	return sess, rep, http.StatusOK, nil
}

// playtestBar is one column of the frame-time strip, in viewBox units.
type playtestBar struct {
	X, Y, W, H float64
	Class      string
}

// playtestTick is a checkpoint drawn on the strip, at a percentage across it.
type playtestTick struct {
	Pct   float64
	Label string
}

// playtestStrip is the frame-time strip: one bar per group of frames, each the
// worst frame in its group, against the budget and slow-frame lines. Bars over
// the scale are clipped and counted, never rescaled out of sight.
type playtestStrip struct {
	Frames    int
	PerBar    int
	Bars      []playtestBar
	ViewW     float64
	ViewH     float64
	ScaleMS   float64
	BudgetMS  float64
	SlowMS    float64
	SpikeMS   float64
	BudgetPct float64 // height of the budget line, % from the bottom
	SlowPct   float64
	Clipped   int
	Ticks     []playtestTick
	DurationS float64
}

func playtestBuildStrip(sess *playtest.Session, rep playtest.Report) *playtestStrip {
	times := sess.Frames.TimesMS
	n := len(times)
	if n == 0 {
		return nil
	}
	fr := rep.Frames
	st := &playtestStrip{
		Frames: n, ViewH: 100, BudgetMS: fr.BudgetMS, SlowMS: fr.BudgetMS * playtestSlowFactor,
		SpikeMS: rep.Spikes.ThresholdMS, DurationS: rep.Session.DurationS,
	}
	st.PerBar = (n + playtestStripBars - 1) / playtestStripBars
	cols := (n + st.PerBar - 1) / st.PerBar
	st.ViewW = float64(cols)
	// The scale shows the budget and the tail with room to spare; a frame past
	// it is clipped and counted rather than squashing every other bar flat.
	scale := max(fr.BudgetMS*2.5, fr.P99MS*1.3)
	if fr.MaxMS*1.1 < scale {
		scale = max(fr.MaxMS*1.1, fr.BudgetMS*1.2)
	}
	st.ScaleMS = scale
	st.BudgetPct = math.Min(100, 100*fr.BudgetMS/scale)
	st.SlowPct = math.Min(100, 100*st.SlowMS/scale)
	for c := 0; c < cols; c++ {
		worst := 0.0
		for _, ms := range times[c*st.PerBar : min(n, (c+1)*st.PerBar)] {
			worst = max(worst, ms)
		}
		class := "ok"
		switch {
		case st.SpikeMS > 0 && worst > st.SpikeMS:
			class = "spike"
		case worst > st.SlowMS:
			class = "slow"
		case worst > fr.BudgetMS:
			class = "over"
		}
		h := 100 * worst / scale
		if h > 100 {
			h = 100
			class += " clip"
			st.Clipped++
		}
		st.Bars = append(st.Bars, playtestBar{X: float64(c), Y: 100 - h, W: 0.86, H: h, Class: class})
	}
	first := sess.Frames.FirstFrame
	for _, m := range sess.Marks {
		idx := m.Frame - first - 1
		if idx < 0 || idx > float64(n) {
			continue
		}
		st.Ticks = append(st.Ticks, playtestTick{Pct: 100 * idx / float64(n), Label: m.Label})
	}
	return st
}

// playtestSlowFrame is one frame over the slow line.
type playtestSlowFrame struct {
	TS      float64
	Frame   int64
	MS      float64
	Section string
}

type playtestSlow struct {
	ThresholdMS float64
	Count       int
	Pct         float64
	Worst       []playtestSlowFrame
}

func playtestSlowFrames(sess *playtest.Session, rep playtest.Report) playtestSlow {
	out := playtestSlow{ThresholdMS: rep.Frames.BudgetMS * playtestSlowFactor, Pct: rep.Frames.SlowFramesPct}
	t := sess.Frames.FirstTickMS
	var all []playtestSlowFrame
	for i, ms := range sess.Frames.TimesMS {
		start := t
		t += ms
		if ms <= out.ThresholdMS {
			continue
		}
		f := playtestSlowFrame{TS: start / 1000, Frame: int64(sess.Frames.FirstFrame) + 1 + int64(i), MS: ms}
		for _, sec := range rep.Sections {
			if start/1000 >= sec.StartS && start/1000 < sec.EndS {
				f.Section = playtestSectionLabel(sec)
			}
		}
		all = append(all, f)
	}
	out.Count = len(all)
	slices.SortStableFunc(all, func(a, b playtestSlowFrame) int {
		switch {
		case a.MS > b.MS:
			return -1
		case a.MS < b.MS:
			return 1
		}
		return 0
	})
	if len(all) > playtestListSlow {
		all = all[:playtestListSlow]
	}
	out.Worst = all
	return out
}

func playtestSectionLabel(s playtest.Section) string {
	if s.Visit > 1 {
		return fmt.Sprintf("%s (visit %d)", s.Label, s.Visit)
	}
	return s.Label
}

// playtestEventRow is one recorded event, its data as compact text.
type playtestEventRow struct {
	TS     float64
	Name   string
	Source string
	Data   string
}

type playtestReportVM struct {
	File       string
	Report     playtest.Report
	Strip      *playtestStrip
	Slow       playtestSlow
	SlowFactor float64
	Marks      []playtest.Mark
	MoreMarks  int
	Events     []playtestEventRow
	MoreEvents int
	ErrorsMore int
	Dropped    []string
	CLI        string
}

func (s *server) handlePlaytestReport(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("file")
	fps, err := playtestFPS(r)
	if err != nil {
		s.playtestError(w, http.StatusBadRequest, "Bad target fps", name, err)
		return
	}
	sess, rep, status, err := s.playtestLoad(name, fps)
	if err != nil {
		s.playtestError(w, status, "Cannot read this session", name, err)
		return
	}
	vm := playtestReportVM{
		File: name, Report: rep, Strip: playtestBuildStrip(sess, rep), Slow: playtestSlowFrames(sess, rep),
		SlowFactor: playtestSlowFactor, Marks: sess.Marks,
		CLI: fmt.Sprintf(`swallowtail playtest report "%s" --target-fps %s`, rep.Source, playtestNum(fps, 2)),
	}
	if len(vm.Marks) > playtestListMax {
		vm.MoreMarks, vm.Marks = len(vm.Marks)-playtestListMax, vm.Marks[:playtestListMax]
	}
	for i, e := range sess.Events {
		if i == playtestListMax {
			vm.MoreEvents = len(sess.Events) - playtestListMax
			break
		}
		row := playtestEventRow{TS: e.TMS / 1000, Name: e.Name, Source: e.Source}
		if len(e.Data) > 0 {
			row.Data = playtestCompactJSON(e.Data)
		}
		vm.Events = append(vm.Events, row)
	}
	vm.ErrorsMore = rep.Errors.Count - len(rep.Errors.List)
	for _, k := range slices.Sorted(maps.Keys(rep.Session.Dropped)) {
		vm.Dropped = append(vm.Dropped, fmt.Sprintf("%s %d", k, rep.Session.Dropped[k]))
	}
	s.render(w, "playtest-report", vm)
}

// playtestCounterDeltas renders how the engine counters moved on a spike's
// frame, the same reading the Markdown report gives: "no sample" when no
// counter sample landed on it, "none" when nothing moved.
func playtestCounterDeltas(m map[string]float64) string {
	if m == nil {
		return "no sample"
	}
	var parts []string
	for _, k := range []string{"static_mb", "texture_mb", "video_mb", "nodes", "objects"} {
		v := m[k]
		if v == 0 {
			continue
		}
		if label, ok := strings.CutSuffix(k, "_mb"); ok {
			parts = append(parts, label+" "+playtestSigned(v, 2)+" MB")
		} else {
			parts = append(parts, k+" "+playtestSigned(v, 2))
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

// playtestCompactJSON renders event data on one line, clipped for a table cell.
func playtestCompactJSON(v map[string]any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	r := []rune(string(b))
	if len(r) > 160 {
		return string(r[:160]) + "…"
	}
	return string(r)
}

// --- Compare ----------------------------------------------------------------

type playtestCompareVM struct {
	Before, After string
	Cmp           playtest.Comparison
	Ungraded      int
	Graded        int
	CLI           string
}

func (s *server) handlePlaytestCompare(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	before, after := q.Get("before"), q.Get("after")
	fps, err := playtestFPS(r)
	if err != nil {
		s.playtestError(w, http.StatusBadRequest, "Bad target fps", "", err)
		return
	}
	if before == after {
		s.playtestError(w, http.StatusBadRequest, "Pick two different sessions", before, errors.New("before and after are the same file"))
		return
	}
	_, a, status, err := s.playtestLoad(before, fps)
	if err != nil {
		s.playtestError(w, status, "Cannot read the before session", before, err)
		return
	}
	_, b, status, err := s.playtestLoad(after, fps)
	if err != nil {
		s.playtestError(w, status, "Cannot read the after session", after, err)
		return
	}
	vm := playtestCompareVM{Before: before, After: after, Cmp: playtest.Compare(a, b),
		CLI: fmt.Sprintf(`swallowtail playtest compare "%s" "%s" --target-fps %s`, a.Source, b.Source, playtestNum(fps, 2))}
	for _, m := range vm.Cmp.Metrics {
		switch m.Verdict {
		case playtest.VerdictUngraded:
			vm.Ungraded++
		case playtest.VerdictImproved, playtest.VerdictRegressed, playtest.VerdictUnchanged:
			if m.Better != "none" {
				vm.Graded++
			}
		}
	}
	s.render(w, "playtest-compare", vm)
}
