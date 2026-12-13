package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/bynine/godot-mcp-go/internal/client"
	"github.com/bynine/godot-mcp-go/internal/ui"
)

// launchAction is what the discovery verdict licenses. It exists so the launch
// policy the skill teaches in prose (never stack an editor; wait on starting;
// relaunch once after a crash) is one testable decision rather than a chain of
// ifs around a process spawn.
type launchAction int

const (
	actionSpawn  launchAction = iota // nothing serves this project: start one editor
	actionWait                       // an editor of ours is booting: wait, never spawn
	actionRefuse                     // an editor is already running: do nothing
)

// launchResult is the JSON shape of `launch --json` (and of piped output).
//
// When launch started an editor and the wait ended without a bind, Verdict and
// PID describe that child, never a stale discovery file left by the editor
// before it: the stale file is what licensed the launch, and it is reported
// separately as PriorVerdict.
type launchResult struct {
	Verdict      client.Verdict   `json:"verdict"`
	Port         int              `json:"port"`
	PID          int              `json:"pid,omitempty"`
	Launched     bool             `json:"launched"`
	Headless     bool             `json:"headless"`
	Log          string           `json:"log"`
	ProjectPath  string           `json:"project_path"`
	PriorVerdict client.Verdict   `json:"prior_verdict,omitempty"` // the verdict that licensed the launch
	Outcome      waitEnd          `json:"outcome,omitempty"`       // how the wait ended
	ExitCode     *int             `json:"exit_code,omitempty"`     // the child's, when it exited during the wait
	Stopped      bool             `json:"stopped,omitempty"`       // launch stopped the tree it started
	StopError    string           `json:"stop_error,omitempty"`    // why stopping it failed, if it did
	Errors       []engineLogEntry `json:"errors,omitempty"`        // ERROR lines from the launch log
	// Subject names what was launched in the line shown for it: "editor" when
	// empty, "game" for the upgrade drive's standalone run.
	Subject string `json:"-"`
}

func (r launchResult) subject() string {
	if r.Subject == "" {
		return "editor"
	}
	return r.Subject
}

// runLaunch is a local subcommand (it never dials a command through the addon;
// its only network work is the same liveness probe `status` runs) that brings up
// exactly one editor for this project, applying the discovery verdict rather
// than launching blindly. Exit 0 when an editor is running (or already was),
// non-zero when the wait failed or nothing could be started.
func runLaunch(args []string) int {
	fs := flag.NewFlagSet("launch", flag.ContinueOnError)
	project := fs.String("project", "", "Godot project dir (default: the project containing the cwd)")
	headless := fs.Bool("headless", false, "launch the editor with --headless (no window)")
	wait := fs.Bool("wait", true, "wait for the editor to accept connections before returning")
	timeout := fs.Duration("timeout", 90*time.Second, "how long to wait for the editor to come up")
	godot := fs.String("godot", "", "path to the Godot binary (default: godot on PATH)")
	asJSON := fs.Bool("json", false, "emit the result as JSON instead of a human summary")
	fs.Usage = subHelp(fs, "launch one editor for this project",
		[]string{"swallowtail launch [--project DIR] [--headless] [--wait=false] [--timeout 90s] [--godot PATH] [--json]"},
		`Applies the discovery verdict instead of launching blindly: running refuses
(a second editor stacks and breaks discovery), starting waits, crashed and
closed each start one. The editor is detached and its stdout/stderr go to
<project>/.godot/swallowtail-launch.log, never to this terminal.

While waiting, launch watches the process it started. If the launch log shows
that project.godot failed to load, launch stops the process tree it started and
exits 1 with the log's ERROR lines. If the process exits non-zero first, launch
exits 1 with the same lines. A timeout with the process still alive leaves it
running (a first import of a large project can outlast --timeout), reports its
pid with verdict starting, and exits 1.

With --wait=false none of that happens: the verdict reported is the one that
licensed the launch, the pid is the process this CLI started (on Windows the
launcher shim rather than the editor itself), and nothing is stopped. Run
status afterwards for the editor's own pid.`)
	if rc := parseSub(fs, args); rc >= 0 {
		return rc
	}

	root, err := projectRootFor(*project)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %v\n", ui.Err.Fail("error:"), err)
		return 2
	}
	logPath := godotLogPath(root, "launch")

	// The verdict already accounts for a stranger's editor answering on a guessed
	// port: Diagnose re-derives closed/crashed on a project mismatch, because as
	// far as this project is concerned nothing is serving it.
	st := client.Diagnose(root, 0)
	if st.Verdict == client.VerdictConfigError {
		fmt.Fprintln(os.Stderr, "error:", st.Message)
		return 2
	}
	action, reason := decideLaunch(st)
	base := launchResult{Verdict: st.Verdict, Port: st.Port, PID: st.PID, Headless: *headless, Log: logPath, ProjectPath: root}

	var child launchChild
	switch action {
	case actionRefuse:
		emitLaunch(base, *asJSON, reason)
		return 0
	case actionWait:
		if !*wait {
			emitLaunch(base, *asJSON, reason)
			return 0
		}
	case actionSpawn:
		bin, berr := resolveGodotBinary(*godot)
		if berr != nil {
			fmt.Fprintf(os.Stderr, "%s %v\n", ui.Err.Fail("error:"), berr)
			return 2
		}
		if !*wait {
			pid, serr := spawnGodot(bin, root, logPath, editorArgs(root, *headless))
			if serr != nil {
				fmt.Fprintf(os.Stderr, "%s could not launch %s: %v\n", ui.Err.Fail("error:"), bin, serr)
				return 2
			}
			base.PID, base.Launched = pid, true
			emitLaunch(base, *asJSON, fmt.Sprintf("launched %s (pid %d); not waiting", bin, pid))
			return 0
		}
		tc, serr := startTrackedGodot(bin, root, logPath, editorArgs(root, *headless))
		if serr != nil {
			fmt.Fprintf(os.Stderr, "%s could not launch %s: %v\n", ui.Err.Fail("error:"), bin, serr)
			return 2
		}
		defer tc.release()
		child = tc
		base.PriorVerdict, base.PID, base.Launched = st.Verdict, tc.PID(), true
	}

	w := newLaunchWaiter(func() client.Status { return client.Diagnose(root, 0) }, logPath, *timeout)
	w.child = child
	res, line := launchOutcome(base, w.wait(), *timeout)
	emitLaunch(res, *asJSON, line)
	if res.Outcome == endRunning {
		return 0
	}
	return 1
}

// waitEnd names how a launch wait finished. It is the result's outcome field.
type waitEnd string

const (
	endRunning    waitEnd = "running"     // the editor accepts connections
	endExited     waitEnd = "exited"      // the child launch started exited non-zero before binding
	endLoadFailed waitEnd = "load_failed" // the launch log shows project.godot failed to load
	endTimeout    waitEnd = "timeout"     // the deadline passed with nothing bound
)

// waitObservation is what one poll of a launch wait sees.
type waitObservation struct {
	Verdict       client.Verdict // Diagnose's verdict for the project
	Spawned       bool           // launch started a child (false when it waits on someone else's editor)
	ChildExited   bool
	ChildExitCode int
	LoadFailed    bool // the launch log, truncated by this run's spawn, shows project.godot failed to load
	Expired       bool // the deadline has passed
}

// decideWait is the wait loop's policy as a pure function: whether to stop
// polling, and why. Reachable wins over everything. A non-zero exit of our own
// child is final, since nothing of ours is left to bind; an exit 0 is not,
// because a launcher may hand the editor off to another process and exit
// cleanly. A project.godot that failed to load is final as well: Godot's editor
// then falls back to the project manager, which never loads the addon, so the
// old wait sat out the whole timeout reading a stale discovery file.
func decideWait(o waitObservation) (bool, waitEnd) {
	switch {
	case o.Verdict == client.VerdictRunning:
		return true, endRunning
	case o.Spawned && o.ChildExited && o.ChildExitCode != 0:
		return true, endExited
	case o.Spawned && o.LoadFailed:
		return true, endLoadFailed
	case o.Expired:
		return true, endTimeout
	}
	return false, ""
}

// shouldStopChild says whether a finished wait must stop the tree launch
// started: only when Godot itself said project.godot did not load, because that
// editor sits in the project manager and can never bind. A timeout alone is not
// proof of a hang (a first import of a large project can outlast it, and the old
// launch left that editor running to bind later), so a timed-out child is left
// alive and reported as starting, with its pid.
func shouldStopChild(end waitEnd, spawned, exited bool) bool {
	return end == endLoadFailed && spawned && !exited
}

// projectLoadFailure finds Godot's own report that project.godot did not load,
// which is how an unparseable file shows up in the launch log. Godot is the only
// reliable parser of its config format, so launch reads its verdict instead of
// guessing at the syntax up front.
func projectLoadFailure(entries []engineLogEntry) (engineLogEntry, bool) {
	for _, e := range entries {
		if !strings.Contains(e.Level, "ERROR") || !strings.Contains(e.Message, "project.godot") {
			continue
		}
		if strings.HasPrefix(e.Message, "Error parsing") || strings.HasPrefix(e.Message, "Couldn't load file") {
			return e, true
		}
	}
	return engineLogEntry{}, false
}

// launchWaiter polls until the editor binds or the wait fails. Every effect is
// a field, so the loop runs in tests against a fake child and a fake clock.
type launchWaiter struct {
	diagnose func() client.Status
	child    launchChild // nil when launch started nothing and only waits
	readLog  func() []engineLogEntry
	timeout  time.Duration
	interval time.Duration
	now      func() time.Time
	sleep    func(time.Duration)
}

// launchWait is what a finished wait observed and did.
type launchWait struct {
	Status   client.Status // the last diagnosis
	End      waitEnd
	Exited   bool
	ExitCode int
	Stopped  bool
	StopErr  error
	Errors   []engineLogEntry // ERROR entries from the launch log, read when the wait failed
}

// newLaunchWaiter is the real wait: the real clock, a one-second poll, and the
// log the child was started with. The caller sets child when it started one.
func newLaunchWaiter(diagnose func() client.Status, logPath string, timeout time.Duration) launchWaiter {
	return launchWaiter{
		diagnose: diagnose,
		readLog:  func() []engineLogEntry { return readEngineLog(logPath) },
		timeout:  timeout,
		interval: time.Second,
		now:      time.Now,
		sleep:    time.Sleep,
	}
}

// bringUp is launch's wait for a caller that goes on to use what it brought up:
// upgrade open and verify for the editor, the upgrade drive for the game. The
// action comes from decideLaunch, so a running one is used as it is, a booting
// one is waited on, and only crashed or closed calls start. The wait is
// launch's own, so the same rule holds: only Godot's own project.godot load
// failure stops the child, and a timeout leaves it running. A failed wait comes
// back as a result whose Outcome is not endRunning, with the line to show; err
// is only for a child that could not be started at all.
func bringUp(action launchAction, st client.Status, base launchResult, start func() (launchChild, error), w launchWaiter) (launchResult, string, error) {
	if action == actionSpawn {
		child, err := start()
		if err != nil {
			return base, "", err
		}
		w.child = child
		base.PriorVerdict, base.PID, base.Launched = st.Verdict, child.PID(), true
	}
	res, line := launchOutcome(base, w.wait(), w.timeout)
	return res, line, nil
}

// bringUpEditor applies the launch policy for a phase that needs a headless
// editor on this project and then drives it. It prints the verdict's reason to
// stderr, as launch does, and leaves a bound editor running.
func bringUpEditor(root, bin, logPath string, timeout time.Duration) (launchResult, string, error) {
	st := client.Diagnose(root, 0)
	if st.Verdict == client.VerdictConfigError {
		return launchResult{Verdict: st.Verdict, Log: logPath, ProjectPath: root}, "", errors.New(st.Message)
	}
	action, reason := decideLaunch(st)
	fmt.Fprintln(os.Stderr, ui.Err.Dim(reason))
	base := launchResult{Verdict: st.Verdict, Port: st.Port, PID: st.PID, Headless: true, Log: logPath, ProjectPath: root}
	var tc *trackedChild
	defer func() {
		if tc != nil {
			tc.release()
		}
	}()
	start := func() (launchChild, error) {
		c, err := startTrackedGodot(bin, root, logPath, editorArgs(root, true))
		if err != nil {
			return nil, fmt.Errorf("could not launch %s: %w", bin, err)
		}
		tc = c
		return c, nil
	}
	w := newLaunchWaiter(func() client.Status { return client.Diagnose(root, 0) }, logPath, timeout)
	return bringUp(action, st, base, start, w)
}

func (w launchWaiter) wait() launchWait {
	deadline := w.now().Add(w.timeout)
	for {
		st := w.diagnose()
		o := waitObservation{Verdict: st.Verdict, Spawned: w.child != nil, Expired: !w.now().Before(deadline)}
		if w.child != nil {
			o.ChildExited, o.ChildExitCode = w.child.Exited()
			_, o.LoadFailed = projectLoadFailure(w.readLog())
		}
		done, end := decideWait(o)
		if !done {
			w.sleep(w.interval)
			continue
		}
		out := launchWait{Status: st, End: end, Exited: o.ChildExited, ExitCode: o.ChildExitCode}
		if end == endRunning {
			return out
		}
		if shouldStopChild(end, o.Spawned, o.ChildExited) {
			out.StopErr = w.child.Stop()
			out.Stopped = out.StopErr == nil
		}
		if w.child != nil {
			out.Errors, _ = splitEngineLog(w.readLog())
		}
		return out
	}
}

// launchOutcome turns a finished wait into the result and the line to show.
// The verdict and pid of a failed wait describe the child launch started: one
// that is gone (exited, or stopped by launch) is crashed, and one still alive
// because the stop failed is starting. A discovery file the child wrote itself outranks the shim's pid, since it names
// the editor; a stale one from before the launch is never reported as current.
func launchOutcome(base launchResult, w launchWait, timeout time.Duration) (launchResult, string) {
	st := w.Status
	res := base
	res.Outcome, res.Errors, res.Stopped = w.End, w.Errors, w.Stopped
	res.Verdict, res.Port = st.Verdict, st.Port
	if w.StopErr != nil {
		res.StopError = w.StopErr.Error()
	}
	// A live discovery pid is the editor's own. Without a launch it is also the
	// only pid there is, whatever the verdict.
	livePID := st.PID != 0 && (st.Verdict == client.VerdictRunning || st.Verdict == client.VerdictStarting)
	if livePID || (!base.Launched && st.PID != 0) {
		res.PID = st.PID
	}
	what := base.subject()
	if w.End == endRunning {
		return res, fmt.Sprintf("%s running on port %d", what, st.Port)
	}
	if !base.Launched {
		return res, fmt.Sprintf("%s did not come up within %s (verdict %s); see %s", what, timeout, st.Verdict, base.Log)
	}

	// Gone without binding is crashed, whether it exited or launch stopped it;
	// starting would tell the caller to wait on a process that no longer exists.
	// Only a child that is still alive because the stop failed is starting.
	res.Verdict = client.VerdictCrashed
	if !w.Exited && !w.Stopped {
		res.Verdict = client.VerdictStarting
	}
	if w.Exited {
		code := w.ExitCode
		res.ExitCode = &code
	}
	var line string
	switch {
	case w.End == endLoadFailed:
		line = fmt.Sprintf("project.godot did not load, so the %s (pid %d) can never bind", what, base.PID)
	case w.End == endExited:
		line = fmt.Sprintf("the %s launch started (pid %d) exited with code %d before binding a port", what, base.PID, w.ExitCode)
	case w.Exited:
		line = fmt.Sprintf("the process launch started (pid %d) exited with code %d and nothing bound within %s; "+
			"if it handed the %s to another process, launch did not stop that one", base.PID, w.ExitCode, timeout, what)
	default:
		line = fmt.Sprintf("the %s launch started (pid %d) was still running after %s without binding a port; "+
			"left running, since a first import can outlast the timeout: rerun with a longer --timeout, or stop pid %d if it is stuck", what, base.PID, timeout, base.PID)
	}
	switch {
	case w.Stopped:
		line += "; stopped the process tree launch started"
	case w.StopErr != nil:
		line += "; stopping it failed (" + w.StopErr.Error() + "), so it may still be running"
	}
	if first, ok := projectLoadFailure(w.Errors); ok {
		line += ": " + first.Message
	} else if len(w.Errors) > 0 {
		line += ": " + w.Errors[0].String()
	}
	return res, line + "; see " + base.Log
}

// decideLaunch turns a liveness verdict into the one move the launch policy
// allows, with the line to show for it. Refusing on running is what keeps a
// second editor off the port, and nothing overrides it: stacking breaks
// discovery for every client on the machine, not just this caller.
func decideLaunch(st client.Status) (launchAction, string) {
	switch st.Verdict {
	case client.VerdictRunning:
		return actionRefuse, fmt.Sprintf("editor already running on port %d; not launching another", st.Port)
	case client.VerdictStarting:
		return actionWait, fmt.Sprintf("editor already booting on port %d (pid %d); waiting rather than launching", st.Port, st.PID)
	case client.VerdictCrashed:
		return actionSpawn, fmt.Sprintf("previous editor crashed (pid %d is gone); launching one", st.PID)
	case client.VerdictClosed:
		return actionSpawn, "no editor is serving this project; launching one"
	default:
		return actionRefuse, fmt.Sprintf("unknown verdict %q; not launching", st.Verdict)
	}
}

// editorArgs builds the child's argv. --path anchors the editor on this
// project's root, which is what makes the addon bind for THIS project rather
// than whatever the binary last opened.
func editorArgs(root string, headless bool) []string {
	args := []string{"--path", root, "--editor"}
	if headless {
		args = append(args, "--headless")
	}
	return args
}

// resolveGodotBinary finds the Godot launcher: an explicit path wins, else
// "godot" on PATH, else the Windows shim name. It deliberately never resolves
// "godot-dev": that slot tracks engine master, and work here targets the stable
// build. Shared with doctor's binary check so both report the same binary.
func resolveGodotBinary(override string) (string, error) {
	if override != "" {
		path, err := exec.LookPath(override)
		if err != nil {
			return "", fmt.Errorf("--godot %s is not runnable: %w", override, err)
		}
		return path, nil
	}
	path, err := exec.LookPath("godot")
	if err != nil {
		path, err = exec.LookPath("godot.cmd")
	}
	if err != nil {
		return "", fmt.Errorf("godot not found on PATH (pass --godot PATH)")
	}
	return path, nil
}

// emitLaunch renders the outcome through the shared local-subcommand emitter:
// JSON when asked for or when piped, the key/value summary on a terminal.
func emitLaunch(res launchResult, asJSON bool, line string) {
	rows := [][2]string{
		{"project", res.ProjectPath},
		{"verdict", string(res.Verdict)},
		{"port", fmt.Sprint(res.Port)},
	}
	if res.PID > 0 {
		rows = append(rows, [2]string{"pid", fmt.Sprint(res.PID)})
	}
	rows = append(rows,
		[2]string{"launched", fmt.Sprint(res.Launched)},
		[2]string{"headless", fmt.Sprint(res.Headless)},
		[2]string{"log", res.Log})
	if res.PriorVerdict != "" {
		rows = append(rows, [2]string{"prior verdict", string(res.PriorVerdict)})
	}
	if res.Outcome != "" && res.Outcome != endRunning {
		rows = append(rows, [2]string{"outcome", string(res.Outcome)}, [2]string{"stopped", fmt.Sprint(res.Stopped)})
	}
	if res.ExitCode != nil {
		rows = append(rows, [2]string{"exit code", fmt.Sprint(*res.ExitCode)})
	}
	for _, e := range res.Errors {
		rows = append(rows, [2]string{"error", e.String()})
	}
	emitResult("launch", res, asJSON, line, rows)
}
