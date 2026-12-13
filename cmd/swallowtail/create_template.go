package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/bynine/godot-mcp-go/internal/projtemplate"
)

// templateVars collects repeated --var KEY=VALUE flags.
type templateVars map[string]string

func (v templateVars) String() string { return "" }

func (v templateVars) Set(s string) error {
	k, val, ok := strings.Cut(s, "=")
	if !ok || k == "" {
		return fmt.Errorf("--var wants KEY=VALUE, got %q", s)
	}
	v[k] = val
	return nil
}

// runCreateFromTemplate builds a project from a template. Everything that can
// fail before a file is written does: the template is resolved and checked, the
// variables are set, every addon is fetched, and a fetched template's commands
// are refused without --allow-run. Then the project is written, Swallowtail is
// installed, git is initialized, the commands run, and the first commit is made.
// A failure after writing starts leaves the project as far as it got and says
// which step stopped.
func runCreateFromTemplate(dir, name, templateArg string, overrides templateVars, allowRun, force bool) int {
	fail := func(step string, err error) int {
		fmt.Fprintf(os.Stderr, "create: %s: %v\n", step, err)
		return 1
	}
	if pathExists(filepath.Join(dir, "project.godot")) {
		fmt.Fprintf(os.Stderr, "create: %q already contains a project.godot. Refusing to overwrite an existing project.\n", dir)
		return 1
	}
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 && !force {
		fmt.Fprintf(os.Stderr, "create: %q exists and is not empty (use --force to proceed)\n", dir)
		return 1
	}
	if name == "" {
		name = filepath.Base(filepath.Clean(dir))
	}

	work, err := os.MkdirTemp("", "swallowtail-template-")
	if err != nil {
		return fail("scratch folder", err)
	}
	defer os.RemoveAll(work)

	t, err := resolveTemplate(templateArg, work)
	if err != nil {
		return templateFail(err)
	}
	t.Executable, _ = os.Executable()
	values, err := t.Values(name, overrides)
	if err != nil {
		return fail("variables", err)
	}
	c := t.Config
	if len(c.Run) > 0 && !t.Local && !allowRun {
		fmt.Fprintf(os.Stderr, "create: %s was fetched from a URL and wants to run %d command(s):\n", templateArg, len(c.Run))
		for _, r := range c.Run {
			fmt.Fprintf(os.Stderr, "  %s\n", projtemplate.Expand(r.Cmd, values))
		}
		fmt.Fprintln(os.Stderr, "Read them, then pass --allow-run to let them run. Nothing has been written.")
		return 1
	}
	addons, err := t.FetchAddons(context.Background(), projtemplate.NewFetcher(work))
	if err != nil {
		return fail("fetching addons (nothing has been written)", err)
	}

	written, err := t.Write(dir, values, addons, []byte(placeholderIconSVG))
	if err != nil {
		return fail("writing the project", err)
	}
	abs, _ := filepath.Abs(dir)
	fmt.Printf("created          -> %s (template %s, %d files, %d folders)\n", abs, t.Name, len(written.Files), len(written.Folders))
	for _, a := range written.Addons {
		pin := a.Commit
		if pin == "" {
			pin = a.TreeSHA256
		}
		if len(pin) > 12 {
			pin = pin[:12]
		}
		fmt.Printf("added addon      -> %s (%s)\n", a.Path, pin)
	}
	if written.Lock != "" {
		fmt.Printf("locked addons    -> %s\n", filepath.Join(abs, written.Lock))
	}

	sw := c.Swallowtail
	if sw.Installs() {
		installArgs := []string{"--project", abs}
		if sw.Enables() {
			installArgs = append(installArgs, "--enable")
		}
		if code := runInstall(installArgs); code != 0 {
			return fail("installing Swallowtail", fmt.Errorf("install exited %d", code))
		}
	}
	if sw.CLI {
		exe, err := os.Executable()
		if err != nil {
			return fail("copying the CLI", err)
		}
		// Named swallowtail whatever this binary is called (godot-mcp included),
		// since that is the name the starter's .gitignore leaves out.
		target := filepath.Join(abs, "swallowtail")
		if runtime.GOOS == "windows" {
			target += ".exe"
		}
		if err := copyFile(exe, target); err != nil {
			return fail("copying the CLI", err)
		}
		_ = os.Chmod(target, 0o755)
		fmt.Printf("copied CLI       -> %s\n", target)
	}
	for _, client := range sw.Configure {
		if code := runConfigure([]string{client, "--project", abs}); code != 0 {
			return fail("configuring "+client, fmt.Errorf("configure exited %d", code))
		}
	}

	if c.Git.Init {
		if _, err := gitOutput(abs, "init", "-q", "-b", "main"); err != nil {
			return fail("git init", err)
		}
		fmt.Printf("initialized git  -> %s\n", abs)
	}
	if err := runTemplateCommands(t, values, abs, false); err != nil {
		return fail("running the template's commands", err)
	}
	if c.Git.Init && c.Git.Commit != "" {
		msg := projtemplate.Expand(c.Git.Commit, values)
		if _, err := gitOutput(abs, "add", "-A"); err != nil {
			return fail("git add", err)
		}
		if _, err := gitOutput(abs, "commit", "-q", "-m", msg); err != nil {
			return fail("the first commit (is git's user.name and user.email set?)", err)
		}
		sha, _ := gitOutput(abs, "rev-parse", "--short", "HEAD")
		fmt.Printf("first commit     -> %s %s\n", sha, msg)
	}
	if err := runTemplateCommands(t, values, abs, true); err != nil {
		return fail("running the template's after-commit commands", err)
	}

	fmt.Printf("Next: swallowtail launch --project %s\n", abs)
	return 0
}

// runTemplateCommands runs the [[run]] entries for one phase, in order, in the
// project (or the entry's dir inside it). A failing command stops the rest.
func runTemplateCommands(t *projtemplate.Template, values map[string]string, project string, afterCommit bool) error {
	exe, _ := os.Executable()
	for _, r := range t.Config.Run {
		if r.AfterCommit() != afterCommit {
			continue
		}
		command := projtemplate.Expand(r.Cmd, values)
		dir := project
		if r.Dir != "" {
			dir = filepath.Join(project, filepath.FromSlash(projtemplate.Expand(r.Dir, values)))
		}
		fmt.Printf("running          -> %s\n", command)
		cmd := shellCommand(command)
		cmd.Dir = dir
		// stdin passes through, so a person running create can answer a command's
		// prompt; an agent's create has no terminal, and the command reads EOF.
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		cmd.Env = append(os.Environ(),
			"SWALLOWTAIL_PROJECT="+project,
			"SWALLOWTAIL_TEMPLATE="+t.Dir,
			"SWALLOWTAIL_BIN="+exe,
		)
		if err := cmd.Run(); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return fmt.Errorf("%q exited %d", command, exit.ExitCode())
			}
			return fmt.Errorf("%q: %w", command, err)
		}
	}
	return nil
}
