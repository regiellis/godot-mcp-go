package dashboard

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bynine/godot-mcp-go/internal/client"
	"github.com/bynine/godot-mcp-go/internal/playtest"
)

// playtestNoEditor is a caller the playtest endpoints must never need.
func playtestNoEditor() Caller {
	return &apiFakeCaller{fn: func(string, map[string]any) (any, error) { return nil, ErrNotConnected }}
}

// playtestEnv makes a project whose game user-data dir lives under a temp
// root, and returns the project dir and its sessions folder (created).
func playtestEnv(t *testing.T) (project, sessions string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("APPDATA", filepath.Join(root, "appdata"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "xdg"))
	t.Setenv("HOME", filepath.Join(root, "home"))
	project = filepath.Join(root, "project")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	godot := "config_version=5\n\n[application]\n\nconfig/name=\"Playtest Studio Test\"\n"
	if err := os.WriteFile(filepath.Join(project, "project.godot"), []byte(godot), 0o644); err != nil {
		t.Fatal(err)
	}
	dir, err := client.GameUserDataDir(project)
	if err != nil {
		t.Fatal(err)
	}
	sessions = filepath.Join(dir, playtest.SessionsDir)
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	return project, sessions
}

// playtestFrames is n frames of 16.6 ms with the given extra-long frames.
func playtestFrames(n int, slow map[int]float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = 16.6
		if ms, ok := slow[i]; ok {
			out[i] = ms
		}
	}
	return out
}

// playtestWrite writes a session file and sets its modification time.
func playtestWrite(t *testing.T, dir, file, name string, frames []float64, mod time.Time, marks ...playtest.Mark) string {
	t.Helper()
	total := 0.0
	for _, f := range frames {
		total += f
	}
	s := playtest.Session{
		Schema: playtest.SessionSchema, Kind: playtest.SessionKind, Name: name, ProjectName: "Playtest Studio Test",
		EngineVersion: "4.7", DisplayServer: "Windows", Scene: "res://main.tscn", StartedUnix: float64(mod.Unix()) - total/1000,
		DurationMS: total, EndedBy: "stop", SampleEvery: 30, ErrorsCapture: "on",
		Frames: playtest.FrameSeries{FirstFrame: 100, FirstTickMS: 0.5, Count: float64(len(frames)), TimesMS: frames},
		Marks:  marks,
		Events: []playtest.Event{{TMS: 500, Frame: 130, Name: "pickup", Source: "game", Data: map[string]any{"coin": 1}}},
	}
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, file)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPlaytestFileNameRefusesTraversal(t *testing.T) {
	for _, bad := range []string{
		"", "../secret.json", `..\secret.json`, "sub/x.json", `sub\x.json`, "..", "..json", "a..b.json",
		"C:x.json", "x.json:stream", "/abs.json", `C:\abs.json`, ".hidden.json", "x.txt", "x.json.bak", "x\x00.json",
		strings.Repeat("a", 260) + ".json",
	} {
		if err := playtestFileName(bad); err == nil {
			t.Errorf("playtestFileName(%q) accepted", bad)
		}
	}
	for _, ok := range []string{"20261203-003009_run1.json", "session.JSON", "a b.json"} {
		if err := playtestFileName(ok); err != nil {
			t.Errorf("playtestFileName(%q) refused: %v", ok, err)
		}
	}
}

func TestPlaytestHTTPRefusesFilesOutsideTheSessionsFolder(t *testing.T) {
	project, sessions := playtestEnv(t)
	now := time.Now()
	// A perfectly valid session one level up: reading it would be a traversal.
	playtestWrite(t, filepath.Dir(sessions), "secret.json", "SECRET-OUTSIDE", playtestFrames(50, nil), now)
	playtestWrite(t, sessions, "inside.json", "inside", playtestFrames(50, nil), now)
	h := apiTestServer(t, Options{ProjectDir: project}, playtestNoEditor())

	for _, name := range []string{"../secret.json", `..\secret.json`, "..%2Fsecret.json", filepath.Join(filepath.Dir(sessions), "secret.json"), "inside.txt"} {
		code, body := apiGet(t, h, "/panel/playtest/report?file="+url.QueryEscape(name))
		if code != http.StatusBadRequest || strings.Contains(body, "SECRET-OUTSIDE") {
			t.Errorf("report %q: %d, leaked=%v", name, code, strings.Contains(body, "SECRET-OUTSIDE"))
		}
		code, body = apiGet(t, h, "/panel/playtest/compare?before=inside.json&after="+url.QueryEscape(name))
		if code != http.StatusBadRequest || strings.Contains(body, "SECRET-OUTSIDE") {
			t.Errorf("compare %q: %d", name, code)
		}
	}
	if code, _ := apiGet(t, h, "/panel/playtest/report?file=missing.json"); code != http.StatusNotFound {
		t.Errorf("missing file: %d, want 404", code)
	}
	if code, body := apiGet(t, h, "/panel/playtest/report?file=inside.json"); code != 200 || !strings.Contains(body, "pt-report") {
		t.Errorf("inside file refused: %d", code)
	}
}

func TestPlaytestSymlinkInTheFolderIsRefused(t *testing.T) {
	project, sessions := playtestEnv(t)
	outside := playtestWrite(t, t.TempDir(), "elsewhere.json", "SECRET-LINKED", playtestFrames(50, nil), time.Now())
	if err := os.Symlink(outside, filepath.Join(sessions, "link.json")); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
	h := apiTestServer(t, Options{ProjectDir: project}, playtestNoEditor())
	code, body := apiGet(t, h, "/panel/playtest/report?file=link.json")
	if code == 200 || strings.Contains(body, "SECRET-LINKED") {
		t.Fatalf("symlink followed: %d", code)
	}
	if _, body := apiGet(t, h, "/panel/playtest/list"); strings.Contains(body, "SECRET-LINKED") {
		t.Fatal("list read through a symlink")
	}
}

func TestPlaytestListNewestFirstWithUnreadableFiles(t *testing.T) {
	project, sessions := playtestEnv(t)
	now := time.Now()
	playtestWrite(t, sessions, "20260101-000000_old.json", "old-run", playtestFrames(60, nil), now.Add(-2*time.Hour))
	playtestWrite(t, sessions, "20260101-010000_new.json", "new-run", playtestFrames(90, nil), now.Add(-time.Hour),
		playtest.Mark{TMS: 300, Frame: 120, Label: "wave 1"})
	bad := filepath.Join(sessions, "broken.json")
	if err := os.WriteFile(bad, []byte(`{"kind":"swallowtail-playtest","schema":1,"frames":{`), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(bad, now, now)
	_ = os.WriteFile(filepath.Join(sessions, "x.json.part"), []byte("{"), 0o644)

	h := apiTestServer(t, Options{ProjectDir: project}, playtestNoEditor())
	code, body := apiGet(t, h, "/panel/playtest/list")
	if code != 200 {
		t.Fatalf("list: %d", code)
	}
	iBad, iNew, iOld := strings.Index(body, "broken.json"), strings.Index(body, "new-run"), strings.Index(body, "old-run")
	if iBad < 0 || iNew < 0 || iOld < 0 || !(iBad < iNew && iNew < iOld) {
		t.Fatalf("want broken, new, old in mtime order; got indexes %d %d %d\n%s", iBad, iNew, iOld, body)
	}
	if !strings.Contains(body, `data-bad="1"`) || !strings.Contains(body, "not a playtest session") {
		t.Fatalf("unreadable file not shown with its error:\n%s", body)
	}
	if strings.Contains(body, ".part") {
		t.Fatal("an in-progress .part file was listed")
	}
	for _, want := range []string{"90 frames", "1 mark<", "1 event<"} {
		if !strings.Contains(body, want) {
			t.Errorf("list row lacks %q", want)
		}
	}
	// The unreadable file opens as an error page, not a crash.
	code, body = apiGet(t, h, "/panel/playtest/report?file=broken.json")
	if code != 200 || !strings.Contains(body, "Cannot read this session") || !strings.Contains(body, "sp-error") {
		t.Fatalf("broken report: %d %s", code, body)
	}
}

func TestPlaytestListStates(t *testing.T) {
	h := apiTestServer(t, Options{}, playtestNoEditor())
	if _, body := apiGet(t, h, "/panel/playtest/list"); !strings.Contains(body, "Run studio from the project, or pass <code>--project</code>") {
		t.Fatalf("no-project state:\n%s", body)
	}
	if code, body := apiGet(t, h, "/panel/playtest/report?file=a.json"); code != http.StatusConflict || !strings.Contains(body, "--project") {
		t.Fatalf("report without project: %d %s", code, body)
	}

	project, sessions := playtestEnv(t)
	h = apiTestServer(t, Options{ProjectDir: project}, playtestNoEditor())
	_, body := apiGet(t, h, "/panel/playtest/list")
	if !strings.Contains(body, "Record one: <code>swallowtail playtest start --name run1</code> while the game plays") {
		t.Fatalf("no-sessions state:\n%s", body)
	}
	if err := os.Remove(sessions); err != nil {
		t.Fatal(err)
	}
	if _, body := apiGet(t, h, "/panel/playtest/list"); !strings.Contains(body, "swallowtail playtest start --name run1") {
		t.Fatalf("a missing folder should read as no sessions:\n%s", body)
	}
}

func TestPlaytestReportRendersFromTheAnalysis(t *testing.T) {
	project, sessions := playtestEnv(t)
	frames := playtestFrames(400, map[int]float64{120: 95, 121: 80, 300: 30})
	playtestWrite(t, sessions, "run.json", `<script>x</script>`, frames, time.Now(),
		playtest.Mark{TMS: 2000, Frame: 220, Label: "boss"})
	h := apiTestServer(t, Options{ProjectDir: project}, playtestNoEditor())

	code, body := apiGet(t, h, "/panel/playtest/report?file=run.json")
	if code != 200 {
		t.Fatalf("report: %d %s", code, body)
	}
	if strings.Contains(body, "<script>x") || !strings.Contains(body, "&lt;script&gt;x&lt;/script&gt;") {
		t.Fatal("session name not escaped")
	}
	for _, want := range []string{
		"budget 16.67 ms at 60 fps", // the target
		"<svg viewBox=",             // the strip
		`<rect class="spike`,        // the merged 95+80 ms spike (clipped too)
		"1 spike(s), 2 frame(s)",    // spikes from the analysis
		"95 ms",                     // worst slow frame listed
		"boss",                      // the checkpoint section
		"(start)",                   // the stretch before it
		"pickup",                    // events
		`{&#34;coin&#34;:1}`,        // event data, escaped
		"Same report in a terminal", // the CLI equivalent
	} {
		if !strings.Contains(body, want) {
			t.Errorf("report lacks %q", want)
		}
	}
	_, body = apiGet(t, h, "/panel/playtest/report?file=run.json&fps=30")
	if !strings.Contains(body, "budget 33.33 ms at 30 fps") {
		t.Error("fps=30 did not move the budget")
	}
	for _, bad := range []string{"0", "-5", "abc", "1001", "NaN"} {
		if code, _ := apiGet(t, h, "/panel/playtest/report?file=run.json&fps="+bad); code != http.StatusBadRequest {
			t.Errorf("fps=%s: %d, want 400", bad, code)
		}
	}
}

// The panel lists slow frames with its own copy of the report's factor; this
// pins the copy to internal/playtest through the report's own percentage.
func TestPlaytestSlowFactorMatches(t *testing.T) {
	budget := 1000.0 / 60
	frames := playtestFrames(200, map[int]float64{
		10: budget*1.5 - 0.01, 11: budget*1.5 + 0.01, 12: budget*1.5 + 0.5, 13: budget * 1.3,
	})
	s := &playtest.Session{Frames: playtest.FrameSeries{TimesMS: frames}, DurationMS: 3400}
	rep := playtest.Analyze(s, playtest.Options{TargetFPS: 60})
	slow := playtestSlowFrames(s, rep)
	if slow.Count != 2 || rep.Frames.SlowFramesPct != 1 {
		t.Fatalf("panel counts %d slow frames, report says %v%%; playtestSlowFactor drifted from internal/playtest", slow.Count, rep.Frames.SlowFramesPct)
	}
}

func TestPlaytestStripBucketsAndClips(t *testing.T) {
	frames := playtestFrames(2000, map[int]float64{1500: 400})
	s := &playtest.Session{Frames: playtest.FrameSeries{FirstFrame: 0, TimesMS: frames}, DurationMS: 33600,
		Marks: []playtest.Mark{{Frame: 1001, Label: "half"}}}
	rep := playtest.Analyze(s, playtest.Options{TargetFPS: 60})
	st := playtestBuildStrip(s, rep)
	if st.PerBar != 3 || len(st.Bars) != 667 {
		t.Fatalf("2000 frames: %d per bar, %d bars", st.PerBar, len(st.Bars))
	}
	if st.Clipped != 1 || !strings.Contains(st.Bars[500].Class, "clip") || st.Bars[500].H != 100 {
		t.Fatalf("the 400 ms frame should clip in bar 500: clipped=%d bar=%+v", st.Clipped, st.Bars[500])
	}
	if len(st.Ticks) != 1 || st.Ticks[0].Pct != 50 {
		t.Fatalf("mark tick: %+v", st.Ticks)
	}
	if playtestBuildStrip(&playtest.Session{}, playtest.Report{}) != nil {
		t.Fatal("no frames should draw no strip")
	}
}

func TestPlaytestCompareShowsUngradedHonestly(t *testing.T) {
	project, sessions := playtestEnv(t)
	now := time.Now()
	// Two 300-frame runs whose worst frame moves by 30%: under tailMinFrames
	// and under the gross-change bar, so frame_max must read ungraded.
	playtestWrite(t, sessions, "before.json", "before", playtestFrames(300, map[int]float64{50: 40}), now.Add(-time.Minute))
	playtestWrite(t, sessions, "after.json", "after", playtestFrames(300, map[int]float64{50: 52}), now)
	h := apiTestServer(t, Options{ProjectDir: project}, playtestNoEditor())

	code, body := apiGet(t, h, "/panel/playtest/compare?before=before.json&after=after.json")
	if code != 200 {
		t.Fatalf("compare: %d %s", code, body)
	}
	a, _ := playtest.Load(filepath.Join(sessions, "before.json"))
	b, _ := playtest.Load(filepath.Join(sessions, "after.json"))
	cmp := playtest.Compare(playtest.Analyze(a, playtest.Options{}), playtest.Analyze(b, playtest.Options{}))
	var maxVerdict string
	for _, m := range cmp.Metrics {
		if m.Name == "frame_max" {
			maxVerdict = m.Verdict
		}
	}
	if maxVerdict != playtest.VerdictUngraded {
		t.Fatalf("fixture: frame_max verdict %q, want ungraded", maxVerdict)
	}
	if !strings.Contains(body, `<span class="pt-v v-ungraded">ungraded</span>`) || !strings.Contains(body, "ungraded because a session was too short") {
		t.Fatal("ungraded metric not shown as ungraded")
	}
	if !strings.Contains(body, `class="pt-verdict v-`+cmp.Verdict+`"`) {
		t.Fatalf("rendered verdict differs from playtest.Compare's %q", cmp.Verdict)
	}
	if code, _ := apiGet(t, h, "/panel/playtest/compare?before=after.json&after=after.json"); code != http.StatusBadRequest {
		t.Fatalf("same file twice: %d, want 400", code)
	}
}
