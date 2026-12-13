package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/bynine/godot-mcp-go/internal/godotmerge"
	"github.com/bynine/godot-mcp-go/internal/ui"
)

// mergeDriverAttributes are the .gitattributes lines install writes. A pattern
// without a slash matches at any depth, so a project in a subfolder is covered.
var mergeDriverAttributes = []string{
	"*.tscn merge=swallowtail",
	"*.tres merge=swallowtail",
	"project.godot merge=swallowtail",
}

// runMergeDriver is git's merge driver for Godot text files (`run`, which git
// invokes) and its one-time setup (`install`). Local only; it never dials the
// addon.
func runMergeDriver(args []string) int {
	if len(args) == 0 {
		mergeDriverUsage()
		return 2
	}
	switch args[0] {
	case "help", "--help", "-h":
		mergeDriverUsage()
		return 0
	case "install":
		return runMergeDriverInstall(args[1:])
	case "run":
		return runMergeDriverRun(args[1:])
	}
	fmt.Fprintf(os.Stderr, "%s unknown merge-driver command %q\n", ui.Err.Fail("error:"), args[0])
	mergeDriverUsage()
	return 2
}

func mergeDriverUsage() {
	p := ui.Err
	w := os.Stderr
	fmt.Fprintln(w, p.Heading("swallowtail merge-driver")+": merge Godot scenes, resources and project.godot by section")
	fmt.Fprintln(w)
	fmt.Fprintln(w, p.Heading("Usage:"))
	fmt.Fprintln(w, "  swallowtail merge-driver install [--repo DIR]")
	fmt.Fprintln(w, "  swallowtail merge-driver run <base> <ours> <theirs> <path>   (git calls this)")
	fmt.Fprintln(w)
	fmt.Fprintln(w, `install registers the driver in the repository's git config and adds three lines
to its .gitattributes (*.tscn, *.tres, project.godot). Commit .gitattributes so
every clone uses it; each clone runs install once for the config, which worktrees
of one clone share. A merge keeps both sides' new nodes, resources and settings,
gives a sub-resource id both sides added a fresh id on theirs, and marks a
conflict around whole sections only. A file it cannot parse falls back to git's
own line merge.`)
}

func runMergeDriverInstall(args []string) int {
	fs := flag.NewFlagSet("merge-driver install", flag.ContinueOnError)
	repo := fs.String("repo", "", "repository to install into (default: the one containing the current directory)")
	fs.Usage = subHelp(fs, "register the Godot merge driver in a git repository",
		[]string{"swallowtail merge-driver install [--repo DIR]"},
		"Writes merge.swallowtail.* to the repository's git config and adds the driver's lines to .gitattributes.")
	if _, rc := parseSubPositional(fs, args); rc >= 0 {
		return rc
	}
	dir := *repo
	if dir == "" {
		dir = cliWorkingDirectory()
	}
	top, err := gitOutput(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s %s is not inside a git repository: %v\n", ui.Err.Fail("error:"), dir, err)
		return 1
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s cannot locate this executable: %v\n", ui.Err.Fail("error:"), err)
		return 1
	}
	// Git runs the driver through sh, which reads backslashes as escapes.
	driver := fmt.Sprintf(`"%s" merge-driver run %%O %%A %%B %%P`, filepath.ToSlash(exe))
	for _, kv := range [][2]string{
		{"merge.swallowtail.name", "Swallowtail Godot scene and project merge"},
		{"merge.swallowtail.driver", driver},
	} {
		if _, err := gitOutput(top, "config", kv[0], kv[1]); err != nil {
			fmt.Fprintf(os.Stderr, "%s git config %s: %v\n", ui.Err.Fail("error:"), kv[0], err)
			return 1
		}
	}
	added, err := ensureAttributes(filepath.Join(top, ".gitattributes"), mergeDriverAttributes)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s .gitattributes: %v\n", ui.Err.Fail("error:"), err)
		return 1
	}
	out, _ := json.MarshalIndent(map[string]any{
		"repository":          top,
		"driver":              driver,
		"gitattributes":       filepath.Join(top, ".gitattributes"),
		"gitattributes_added": added,
		"next":                "Commit .gitattributes so every clone merges Godot files with the driver.",
	}, "", "  ")
	fmt.Println(string(out))
	return 0
}

// ensureAttributes appends whichever lines the file lacks, keeping its line
// endings, and returns the lines it added.
func ensureAttributes(path string, lines []string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	text := string(data)
	have := map[string]bool{}
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		have[strings.Join(strings.Fields(l), " ")] = true
	}
	nl := "\n"
	if strings.Contains(text, "\r\n") {
		nl = "\r\n"
	}
	added := []string{}
	for _, l := range lines {
		if !have[l] {
			added = append(added, l)
		}
	}
	if len(added) == 0 {
		return added, nil
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += nl
	}
	text += strings.Join(added, nl) + nl
	return added, os.WriteFile(path, []byte(text), 0o644)
}

// runMergeDriverRun is what git invokes: %O %A %B %P. The result goes into the
// ours file, and the exit code tells git whether it is clean.
func runMergeDriverRun(args []string) int {
	if len(args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: swallowtail merge-driver run <base> <ours> <theirs> <path>")
		return 2
	}
	basePath, oursPath, theirsPath, path := args[0], args[1], args[2], args[3]
	read := func(p string) (string, error) {
		b, err := os.ReadFile(p)
		return string(b), err
	}
	base, err1 := read(basePath)
	ours, err2 := read(oursPath)
	theirs, err3 := read(theirsPath)
	if err := errors.Join(err1, err2, err3); err != nil {
		fmt.Fprintf(os.Stderr, "swallowtail merge-driver: %v\n", err)
		return 2
	}
	res, err := godotmerge.Merge(base, ours, theirs, path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "swallowtail merge-driver: %s: %v; falling back to a line merge\n", path, err)
		return lineMerge(oursPath, basePath, theirsPath)
	}
	if err := os.WriteFile(oursPath, []byte(res.Text), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "swallowtail merge-driver: %v\n", err)
		return 2
	}
	for _, r := range res.Renamed {
		fmt.Fprintf(os.Stderr, "swallowtail merge-driver: %s: theirs' new resource renamed %s\n", path, r)
	}
	if res.Conflicts > 0 {
		fmt.Fprintf(os.Stderr, "swallowtail merge-driver: %s: %d conflicting section(s), marked whole\n", path, res.Conflicts)
		return 1
	}
	return 0
}

// lineMerge is git's own three-way line merge, for a file the driver cannot read.
func lineMerge(ours, base, theirs string) int {
	cmd := exec.Command("git", "merge-file", "-L", "ours", "-L", "base", "-L", "theirs", ours, base, theirs)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() > 0 {
			return 1 // conflicts were written into ours
		}
		fmt.Fprintf(os.Stderr, "swallowtail merge-driver: git merge-file: %v\n", err)
		return 2
	}
	return 0
}

func gitOutput(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}
