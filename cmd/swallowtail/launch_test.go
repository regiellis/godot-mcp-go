package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bynine/godot-mcp-go/internal/client"
)

// The verdict decides the move, and `running` is the one that must never spawn:
// a second editor on the same project breaks discovery for every client. The
// other three are the launch policy the skill teaches, in table form.
func TestDecideLaunch(t *testing.T) {
	cases := []struct {
		verdict client.Verdict
		want    launchAction
	}{
		{client.VerdictRunning, actionRefuse},
		{client.VerdictStarting, actionWait},
		{client.VerdictCrashed, actionSpawn},
		{client.VerdictClosed, actionSpawn},
		{client.Verdict("nonsense"), actionRefuse},
	}
	for _, c := range cases {
		got, reason := decideLaunch(client.Status{Verdict: c.verdict, Port: 9080, PID: 4242})
		if got != c.want {
			t.Errorf("decideLaunch(%s) = %v, want %v", c.verdict, got, c.want)
		}
		if reason == "" {
			t.Errorf("decideLaunch(%s) returned no reason line", c.verdict)
		}
	}
}

// A running editor reports the port it is on, since that is what the caller
// needs to know it is talking to the right one.
func TestDecideLaunchRefusalNamesThePort(t *testing.T) {
	_, reason := decideLaunch(client.Status{Verdict: client.VerdictRunning, Port: 9083})
	if !strings.Contains(reason, "already running") || !strings.Contains(reason, "9083") {
		t.Errorf("refusal reason = %q, want it to name the running editor and port 9083", reason)
	}
}

// The child is anchored on the project root with --path, which is what makes
// the addon bind for this project rather than whatever the binary last opened.
func TestEditorArgs(t *testing.T) {
	root := filepath.Join("C:", "games", "myproject")
	got := editorArgs(root, false)
	want := []string{"--path", root, "--editor"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("editorArgs(headless=false) = %v, want %v", got, want)
	}
	got = editorArgs(root, true)
	want = append(want, "--headless")
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("editorArgs(headless=true) = %v, want %v", got, want)
	}
}

// An explicit --godot wins over PATH, and an unrunnable one is an error rather
// than a silent fall back to whichever godot happens to be installed.
func TestResolveGodotBinaryOverride(t *testing.T) {
	dir := t.TempDir()
	name := "fakegodot"
	if runtime.GOOS == "windows" {
		name += ".cmd"
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("exit 0\n"), 0o755); err != nil {
		t.Fatalf("writing the stub: %v", err)
	}

	got, err := resolveGodotBinary(path)
	if err != nil {
		t.Fatalf("resolveGodotBinary(%q) errored: %v", path, err)
	}
	if got != path {
		t.Errorf("resolveGodotBinary(%q) = %q, want the path as given", path, got)
	}

	missing := filepath.Join(dir, "no-such-binary")
	if _, err := resolveGodotBinary(missing); err == nil {
		t.Errorf("resolveGodotBinary(%q) succeeded, want an error naming the flag", missing)
	}
}

// With no override the lookup goes to PATH, and "godot-dev" is never a
// candidate: that slot tracks engine master while work here targets stable.
func TestResolveGodotBinaryPathLookup(t *testing.T) {
	dir := t.TempDir()
	name := "godot"
	if runtime.GOOS == "windows" {
		name += ".cmd"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("exit 0\n"), 0o755); err != nil {
		t.Fatalf("writing the stub: %v", err)
	}
	// A dev-slot binary alongside it must not be picked up.
	devName := "godot-dev"
	if runtime.GOOS == "windows" {
		devName += ".cmd"
	}
	if err := os.WriteFile(filepath.Join(dir, devName), []byte("exit 0\n"), 0o755); err != nil {
		t.Fatalf("writing the dev stub: %v", err)
	}
	t.Setenv("PATH", dir)

	got, err := resolveGodotBinary("")
	if err != nil {
		t.Fatalf("resolveGodotBinary(\"\") errored: %v", err)
	}
	if filepath.Base(got) != name {
		t.Errorf("resolveGodotBinary(\"\") = %q, want the %s on PATH", got, name)
	}
}

// Nothing on PATH is a clear refusal naming the flag, not a spawn attempt.
func TestResolveGodotBinaryMissing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := resolveGodotBinary("")
	if err == nil {
		t.Fatal("resolveGodotBinary(\"\") succeeded with an empty PATH")
	}
	if !strings.Contains(err.Error(), "--godot") {
		t.Errorf("error = %q, want it to name the --godot flag", err)
	}
}

// The wait's policy: reachable wins, our own child's non-zero exit and a
// project.godot that failed to load end it early, and only the deadline ends it
// otherwise. An exit 0 keeps waiting, since a launcher may hand off and exit.
func TestDecideWait(t *testing.T) {
	cases := []struct {
		name     string
		o        waitObservation
		wantDone bool
		wantEnd  waitEnd
	}{
		{"running", waitObservation{Verdict: client.VerdictRunning, Spawned: true}, true, endRunning},
		{"running beats a failed load", waitObservation{Verdict: client.VerdictRunning, Spawned: true, LoadFailed: true}, true, endRunning},
		{"stale crashed file, child booting", waitObservation{Verdict: client.VerdictCrashed, Spawned: true}, false, ""},
		{"stale crashed file, load failed", waitObservation{Verdict: client.VerdictCrashed, Spawned: true, LoadFailed: true}, true, endLoadFailed},
		{"closed, load failed", waitObservation{Verdict: client.VerdictClosed, Spawned: true, LoadFailed: true}, true, endLoadFailed},
		{"child exited non-zero", waitObservation{Verdict: client.VerdictClosed, Spawned: true, ChildExited: true, ChildExitCode: 1}, true, endExited},
		{"child exited zero keeps waiting", waitObservation{Verdict: client.VerdictClosed, Spawned: true, ChildExited: true}, false, ""},
		{"child exited zero, deadline", waitObservation{Verdict: client.VerdictClosed, Spawned: true, ChildExited: true, Expired: true}, true, endTimeout},
		{"child alive, deadline", waitObservation{Verdict: client.VerdictCrashed, Spawned: true, Expired: true}, true, endTimeout},
		// Without a spawn the log is someone else's and there is no child.
		{"not spawned ignores the log", waitObservation{Verdict: client.VerdictStarting, LoadFailed: true}, false, ""},
		{"not spawned, deadline", waitObservation{Verdict: client.VerdictStarting, Expired: true}, true, endTimeout},
	}
	for _, c := range cases {
		done, end := decideWait(c.o)
		if done != c.wantDone || end != c.wantEnd {
			t.Errorf("%s: decideWait = (%v, %q), want (%v, %q)", c.name, done, end, c.wantDone, c.wantEnd)
		}
	}
}

// Every failed wait with our child still alive stops it; nothing else does.
func TestShouldStopChild(t *testing.T) {
	cases := []struct {
		end             waitEnd
		spawned, exited bool
		want            bool
	}{
		{endRunning, true, false, false},
		{endLoadFailed, true, false, true},
		{endTimeout, true, false, false},
		{endExited, true, false, false},
		{endTimeout, true, true, false},
		{endExited, true, true, false},
		{endTimeout, false, false, false},
	}
	for _, c := range cases {
		if got := shouldStopChild(c.end, c.spawned, c.exited); got != c.want {
			t.Errorf("shouldStopChild(%s, spawned=%v, exited=%v) = %v, want %v", c.end, c.spawned, c.exited, got, c.want)
		}
	}
}

// launchParseErrorLog is what Godot 4.7 wrote to the launch log for an
// unparseable project.godot, verbatim apart from the path.
const launchParseErrorLog = `ERROR: Error parsing 'C:/work/game/project.godot' at line 11: Unexpected EOF while parsing simple tag File might be corrupted.
   at: ProjectSettings::_load_settings_text (core\config\project_settings.cpp:978)
ERROR: Couldn't load file 'C:/work/game/project.godot', error code 43.
   at: ProjectSettings::_load_settings_text_or_binary (core\config\project_settings.cpp:1027)
Godot Engine v4.7.3.rc.custom_build.2ea68c77c (2026-10-20 14:21:38 UTC) - https://godotengine.org
`

func TestProjectLoadFailure(t *testing.T) {
	e, ok := projectLoadFailure(parseEngineLog(strings.NewReader(launchParseErrorLog)))
	if !ok {
		t.Fatal("projectLoadFailure missed Godot's parse error")
	}
	if !strings.Contains(e.Message, "at line 11") {
		t.Errorf("projectLoadFailure picked %q, want the parse error naming the line", e.Message)
	}

	// Ordinary errors, even ones naming project.godot, are not a failed load.
	other := "ERROR: Some addon could not read a setting from project.godot.\nWARNING: Error parsing project.godot is only a warning here\nERROR: Failed loading resource: res://missing.tscn.\n"
	if e, ok := projectLoadFailure(parseEngineLog(strings.NewReader(other))); ok {
		t.Errorf("projectLoadFailure flagged %q, want no failed load", e.Message)
	}
}

// fakeChild is a launchChild whose exit the test scripts by poll count.
type fakeChild struct {
	pid      int
	exitAt   int // poll on which it exits; 0 never
	exitCode int
	polls    int
	stopped  bool
	stopErr  error
}

func (f *fakeChild) PID() int { return f.pid }
func (f *fakeChild) Exited() (bool, int) {
	f.polls++
	if f.stopped || (f.exitAt > 0 && f.polls >= f.exitAt) {
		return true, f.exitCode
	}
	return false, 0
}
func (f *fakeChild) Stop() error {
	if f.stopErr != nil {
		return f.stopErr
	}
	f.stopped = true
	return nil
}

// fakeWaiter runs the real loop on a fake clock that advances by the sleep.
func fakeWaiter(child launchChild, statuses []client.Status, log string, timeout time.Duration) (launchWaiter, *int) {
	now := time.Unix(1000, 0)
	calls := 0
	w := launchWaiter{
		diagnose: func() client.Status {
			st := statuses[min(calls, len(statuses)-1)]
			calls++
			return st
		},
		readLog:  func() []engineLogEntry { return parseEngineLog(strings.NewReader(log)) },
		timeout:  timeout,
		interval: time.Second,
		now:      func() time.Time { return now },
		sleep:    func(d time.Duration) { now = now.Add(d) },
	}
	if child != nil {
		w.child = child
	}
	return w, &calls
}

var staleCrashed = client.Status{Verdict: client.VerdictCrashed, Port: 9087, PID: 999999}

// The reported bug: an unparseable project.godot plus a stale discovery file.
// The stale crashed verdict must not end or color the wait; the log's parse
// error ends it on the first poll and the child is stopped.
func TestLaunchWaiterStopsChildOnLoadFailure(t *testing.T) {
	child := &fakeChild{pid: 4242}
	w, calls := fakeWaiter(child, []client.Status{staleCrashed}, launchParseErrorLog, 90*time.Second)
	got := w.wait()
	if got.End != endLoadFailed {
		t.Fatalf("End = %q, want %q", got.End, endLoadFailed)
	}
	if !child.stopped || !got.Stopped {
		t.Errorf("child stopped = %v, result Stopped = %v; want both true", child.stopped, got.Stopped)
	}
	if *calls != 1 {
		t.Errorf("polled %d times, want 1: a failed load is final", *calls)
	}
	if len(got.Errors) != 2 {
		t.Errorf("Errors = %d entries, want the 2 ERROR lines from the log", len(got.Errors))
	}
}

// A child that stays alive and never binds is stopped at the deadline.
// A timeout alone leaves the child running: a slow first import is not a hang.
func TestLaunchWaiterLeavesUnboundChildAtDeadline(t *testing.T) {
	child := &fakeChild{pid: 4242}
	w, calls := fakeWaiter(child, []client.Status{{Verdict: client.VerdictClosed, Port: 9080}}, "", 5*time.Second)
	got := w.wait()
	if got.End != endTimeout || child.stopped || got.Stopped {
		t.Errorf("End = %q, stopped = %v/%v; want timeout and left running", got.End, child.stopped, got.Stopped)
	}
	if *calls != 6 {
		t.Errorf("polled %d times over a 5s deadline at 1s, want 6", *calls)
	}
}

// Reaching running ends the wait and leaves the editor alone.
func TestLaunchWaiterRunning(t *testing.T) {
	child := &fakeChild{pid: 4242}
	w, _ := fakeWaiter(child, []client.Status{staleCrashed, staleCrashed, {Verdict: client.VerdictRunning, Port: 9084, PID: 777}}, "", 90*time.Second)
	got := w.wait()
	if got.End != endRunning || child.stopped || got.Errors != nil {
		t.Errorf("End = %q, stopped = %v, errors = %v; want running, untouched, no errors", got.End, child.stopped, got.Errors)
	}
}

// A non-zero exit ends the wait with nothing to stop.
func TestLaunchWaiterChildExited(t *testing.T) {
	child := &fakeChild{pid: 4242, exitAt: 2, exitCode: 3}
	w, _ := fakeWaiter(child, []client.Status{staleCrashed}, "", 90*time.Second)
	got := w.wait()
	if got.End != endExited || got.ExitCode != 3 || got.Stopped || child.stopped {
		t.Errorf("got End=%q code=%d stopped=%v/%v; want exited, code 3, not stopped", got.End, got.ExitCode, got.Stopped, child.stopped)
	}
}

// Waiting on someone else's booting editor never reads the log as ours and
// never stops anything.
func TestLaunchWaiterWithoutChild(t *testing.T) {
	w, _ := fakeWaiter(nil, []client.Status{{Verdict: client.VerdictStarting, Port: 9080, PID: 55}}, launchParseErrorLog, 3*time.Second)
	got := w.wait()
	if got.End != endTimeout || got.Stopped || got.Errors != nil {
		t.Errorf("got End=%q stopped=%v errors=%v; want a plain timeout", got.End, got.Stopped, got.Errors)
	}
}

// The result of a failed launch describes the child launch started, not the
// stale discovery file: its pid, crashed once it is gone, the stale verdict kept
// only as what licensed the launch, and the parse error in the line.
func TestLaunchOutcomeReportsTheChildNotTheStaleFile(t *testing.T) {
	base := launchResult{Verdict: client.VerdictCrashed, PID: 4242, Launched: true, PriorVerdict: client.VerdictCrashed, Log: "launch.log"}
	errs, _ := splitEngineLog(parseEngineLog(strings.NewReader(launchParseErrorLog)))
	res, line := launchOutcome(base, launchWait{Status: staleCrashed, End: endLoadFailed, Stopped: true, Errors: errs}, 90*time.Second)
	if res.PID != 4242 {
		t.Errorf("PID = %d, want the child's 4242, not the stale file's 999999", res.PID)
	}
	if res.Verdict != client.VerdictCrashed || res.PriorVerdict != client.VerdictCrashed || !res.Stopped || res.Outcome != endLoadFailed {
		t.Errorf("result = %+v, want crashed, prior crashed, stopped, load_failed", res)
	}
	for _, want := range []string{"project.godot did not load", "stopped", "at line 11", "launch.log"} {
		if !strings.Contains(line, want) {
			t.Errorf("line %q does not mention %q", line, want)
		}
	}

	// A stop that failed leaves the child alive: starting, with the reason.
	res, line = launchOutcome(base, launchWait{Status: staleCrashed, End: endTimeout, StopErr: errors.New("access denied")}, 90*time.Second)
	if res.Verdict != client.VerdictStarting || res.StopError != "access denied" || !strings.Contains(line, "may still be running") {
		t.Errorf("failed stop: verdict %q, stop_error %q, line %q", res.Verdict, res.StopError, line)
	}

	// An exit carries its code.
	res, _ = launchOutcome(base, launchWait{Status: staleCrashed, End: endExited, Exited: true, ExitCode: 3}, 90*time.Second)
	if res.ExitCode == nil || *res.ExitCode != 3 || res.Verdict != client.VerdictCrashed {
		t.Errorf("exit: verdict %q, exit code %v; want crashed and 3", res.Verdict, res.ExitCode)
	}
}

// Running reports the editor's own pid from its discovery file, which on
// Windows is godot.exe rather than the shim launch started.
func TestLaunchOutcomeRunningUsesTheEditorPID(t *testing.T) {
	base := launchResult{Verdict: client.VerdictClosed, PID: 4242, Launched: true, PriorVerdict: client.VerdictClosed}
	res, line := launchOutcome(base, launchWait{Status: client.Status{Verdict: client.VerdictRunning, Port: 9084, PID: 777}, End: endRunning}, time.Minute)
	if res.PID != 777 || res.Port != 9084 || res.Verdict != client.VerdictRunning || !strings.Contains(line, "9084") {
		t.Errorf("result = %+v, line %q; want running on 9084 with pid 777", res, line)
	}
}

// bringUpStarter counts start calls and hands back the given child.
func bringUpStarter(child launchChild, err error) (func() (launchChild, error), *int) {
	calls := 0
	return func() (launchChild, error) {
		calls++
		if err != nil {
			return nil, err
		}
		return child, nil
	}, &calls
}

// The upgrade phases' bug: open and verify spawned and polled without watching
// the child, so a broken project.godot sat out the timeout with the editor left
// running. Through bringUp they get launch's wait: the log's load failure ends
// it on the first poll, the child is stopped, and the result carries the log's
// errors for the phase's report.
func TestBringUpStopsTheChildOnLoadFailure(t *testing.T) {
	child := &fakeChild{pid: 4242}
	start, calls := bringUpStarter(child, nil)
	w, polls := fakeWaiter(nil, []client.Status{staleCrashed}, launchParseErrorLog, 10*time.Minute)
	base := launchResult{Verdict: client.VerdictCrashed, Log: "launch.log", Headless: true}
	res, line, err := bringUp(actionSpawn, staleCrashed, base, start, w)
	if err != nil {
		t.Fatalf("bringUp: %v", err)
	}
	if *calls != 1 || *polls != 1 {
		t.Errorf("start calls = %d, polls = %d; want 1 and 1", *calls, *polls)
	}
	if res.Outcome != endLoadFailed || !res.Stopped || !child.stopped || !res.Launched || res.PID != 4242 {
		t.Errorf("result = %+v, child stopped = %v; want load_failed, stopped, launched, pid 4242", res, child.stopped)
	}
	if res.PriorVerdict != client.VerdictCrashed || len(res.Errors) != 2 {
		t.Errorf("prior verdict %q, %d errors; want crashed and the log's 2 ERROR lines", res.PriorVerdict, len(res.Errors))
	}
	if !strings.Contains(line, "the editor (pid 4242) can never bind") || !strings.Contains(line, "at line 11") {
		t.Errorf("line %q does not name the editor and the parse error", line)
	}
}

// A plain timeout is launch's policy too: the child is left running and
// reported starting, because a first import can outlast the timeout.
func TestBringUpTimeoutLeavesTheChildRunning(t *testing.T) {
	child := &fakeChild{pid: 4242}
	start, _ := bringUpStarter(child, nil)
	w, _ := fakeWaiter(nil, []client.Status{{Verdict: client.VerdictClosed, Port: 9080}}, "", 5*time.Second)
	res, line, err := bringUp(actionSpawn, client.Status{Verdict: client.VerdictClosed}, launchResult{Log: "launch.log"}, start, w)
	if err != nil {
		t.Fatalf("bringUp: %v", err)
	}
	if res.Outcome != endTimeout || res.Stopped || child.stopped || res.Verdict != client.VerdictStarting {
		t.Errorf("result = %+v; want timeout, left running, verdict starting", res)
	}
	if !strings.Contains(line, "left running") {
		t.Errorf("line %q does not say the child was left running", line)
	}
}

// A running editor is used as it is and a booting one is waited on; neither
// starts a child, and without a child the log is never read as ours.
func TestBringUpNeverStartsWithoutASpawnVerdict(t *testing.T) {
	running := client.Status{Verdict: client.VerdictRunning, Port: 9084, PID: 777}
	start, calls := bringUpStarter(&fakeChild{pid: 1}, nil)
	w, _ := fakeWaiter(nil, []client.Status{running}, launchParseErrorLog, time.Minute)
	res, _, err := bringUp(actionRefuse, running, launchResult{Verdict: running.Verdict}, start, w)
	if err != nil || res.Outcome != endRunning || res.Port != 9084 || res.Launched {
		t.Errorf("running: result %+v, err %v; want running on 9084, nothing launched", res, err)
	}

	booting := client.Status{Verdict: client.VerdictStarting, Port: 9080, PID: 55}
	w, _ = fakeWaiter(nil, []client.Status{booting, booting, running}, launchParseErrorLog, time.Minute)
	res, _, err = bringUp(actionWait, booting, launchResult{Verdict: booting.Verdict}, start, w)
	if err != nil || res.Outcome != endRunning || res.Stopped {
		t.Errorf("starting: result %+v, err %v; want running after the wait", res, err)
	}
	if *calls != 0 {
		t.Errorf("start called %d times, want 0", *calls)
	}
}

// A child that cannot be started is an error, not a failed wait.
func TestBringUpStartError(t *testing.T) {
	start, _ := bringUpStarter(nil, errors.New("no such binary"))
	w, polls := fakeWaiter(nil, []client.Status{{Verdict: client.VerdictClosed}}, "", time.Minute)
	if _, _, err := bringUp(actionSpawn, client.Status{Verdict: client.VerdictClosed}, launchResult{}, start, w); err == nil || *polls != 0 {
		t.Errorf("err = %v, polls = %d; want the start error and no wait", err, *polls)
	}
}

// The upgrade drive's game goes through the same wait, and its line names the
// game rather than an editor.
func TestBringUpNamesTheGame(t *testing.T) {
	start, _ := bringUpStarter(&fakeChild{pid: 4242}, nil)
	w, _ := fakeWaiter(nil, []client.Status{{Verdict: client.VerdictClosed}}, launchParseErrorLog, time.Minute)
	res, line, _ := bringUp(actionSpawn, client.Status{Verdict: client.VerdictClosed}, launchResult{Subject: "game", Log: "game.log"}, start, w)
	if res.Outcome != endLoadFailed || !strings.Contains(line, "the game (pid 4242) can never bind") {
		t.Errorf("outcome %q, line %q; want load_failed naming the game", res.Outcome, line)
	}
}
