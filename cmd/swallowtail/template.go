package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/bynine/godot-mcp-go/internal/projtemplate"
	"github.com/bynine/godot-mcp-go/internal/ui"
)

// builtinTemplates is the starter, compiled in so a binary copied onto PATH alone
// still has it. all: keeps the dotfiles (.gitignore, .gitattributes).
//
//go:embed all:templates
var builtinTemplates embed.FS

// templatesDir is where named templates live: SWALLOWTAIL_TEMPLATES, else
// ~/.swallowtail/templates.
func templatesDir() (string, error) {
	if d := os.Getenv("SWALLOWTAIL_TEMPLATES"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".swallowtail", "templates"), nil
}

var templateNameRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// isSourceArg reports whether a --template value names a remote source rather
// than a name or a folder.
func isSourceArg(s string) bool {
	for _, p := range []string{"github:", "git+", "https://", "http://"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// resolveTemplate turns a --template value into a loaded template. A name is
// looked up in the templates folder, and the starter is copied there the first
// time "default" is asked for, so the copy a person edits is theirs. work holds
// anything fetched.
func resolveTemplate(arg, work string) (*projtemplate.Template, error) {
	if isSourceArg(arg) {
		src, err := projtemplate.ParseSource(arg)
		if err != nil {
			return nil, err
		}
		got, err := projtemplate.NewFetcher(work).Fetch(context.Background(), src, "", "")
		if err != nil {
			return nil, err
		}
		return projtemplate.Load(got.Dir, src.DefaultName(), false)
	}
	if fi, err := os.Stat(arg); err == nil && fi.IsDir() {
		abs, _ := filepath.Abs(arg)
		return projtemplate.Load(abs, filepath.Base(abs), true)
	}
	if strings.ContainsAny(arg, `/\`) {
		return nil, fmt.Errorf("%s is not a folder", arg)
	}
	if !templateNameRe.MatchString(arg) {
		return nil, fmt.Errorf("%q is not a template name", arg)
	}
	root, err := templatesDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, arg)
	if _, err := os.Stat(filepath.Join(dir, projtemplate.ConfigName)); err != nil {
		if arg != "default" {
			return nil, fmt.Errorf("no template %q in %s (swallowtail template list shows what is there)", arg, root)
		}
		if err := writeBuiltin("default", dir); err != nil {
			return nil, err
		}
		fmt.Fprintf(os.Stderr, "copied the built-in default template to %s; edit it there\n", dir)
	}
	return projtemplate.Load(dir, arg, true)
}

// writeBuiltin copies a compiled-in template into dir.
func writeBuiltin(name, dir string) error {
	root := "templates/" + name
	return fs.WalkDir(builtinTemplates, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(p, root)))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := builtinTemplates.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

func runTemplate(args []string) int {
	if len(args) == 0 {
		templateUsage()
		return 2
	}
	switch args[0] {
	case "help", "--help", "-h":
		templateUsage()
		return 0
	case "list":
		return runTemplateList(args[1:])
	case "new":
		return runTemplateNew(args[1:])
	case "check":
		return runTemplateCheck(args[1:])
	}
	fmt.Fprintf(os.Stderr, "%s unknown template command %q\n", ui.Err.Fail("error:"), args[0])
	templateUsage()
	return 2
}

func templateUsage() {
	p := ui.Err
	w := os.Stderr
	fmt.Fprintln(w, p.Heading("swallowtail template")+": the project templates `create --template` builds from")
	fmt.Fprintln(w)
	fmt.Fprintln(w, p.Heading("Usage:"))
	fmt.Fprintln(w, "  swallowtail template list")
	fmt.Fprintln(w, "  swallowtail template new <name> [--from <template>]")
	fmt.Fprintln(w, "  swallowtail template check <name|folder|source>")
	fmt.Fprintln(w)
	fmt.Fprintln(w, `A template is a folder holding template.toml and an optional files/ tree.
Named templates live in ~/.swallowtail/templates (SWALLOWTAIL_TEMPLATES moves it);
the built-in "default" is copied there the first time it is used. --template
also takes a folder path, or a source: github:owner/repo@ref//subdir,
git+<url>@ref//subdir, or a zip URL.`)
}

func runTemplateList(args []string) int {
	fs := flag.NewFlagSet("template list", flag.ContinueOnError)
	fs.Usage = subHelp(fs, "list the named templates", []string{"swallowtail template list"})
	if _, rc := parseSubPositional(fs, args); rc >= 0 {
		return rc
	}
	root, err := templatesDir()
	if err != nil {
		return templateFail(err)
	}
	type row struct {
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
		Dir         string `json:"dir,omitempty"`
		Builtin     bool   `json:"builtin,omitempty"`
		Error       string `json:"error,omitempty"`
	}
	var rows []row
	have := map[string]bool{}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		if !e.IsDir() || !fileExists(filepath.Join(dir, projtemplate.ConfigName)) {
			continue
		}
		have[e.Name()] = true
		r := row{Name: e.Name(), Dir: dir}
		if t, err := projtemplate.Load(dir, e.Name(), true); err != nil {
			r.Error = err.Error()
		} else {
			r.Description = t.Config.Description
		}
		rows = append(rows, r)
	}
	if !have["default"] {
		data, _ := builtinTemplates.ReadFile("templates/default/template.toml")
		desc := ""
		if m := regexp.MustCompile(`(?m)^description = "(.*)"$`).FindSubmatch(data); m != nil {
			desc = string(m[1])
		}
		rows = append(rows, row{Name: "default", Description: desc, Builtin: true})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	return printTemplateJSON(map[string]any{"templates_dir": root, "templates": rows})
}

func runTemplateNew(args []string) int {
	fs := flag.NewFlagSet("template new", flag.ContinueOnError)
	from := fs.String("from", "", "template to start from (default: the built-in starter)")
	fs.Usage = subHelp(fs, "make a new named template to edit",
		[]string{"swallowtail template new <name> [--from <name|folder|source>]"})
	pos, rc := parseSubPositional(fs, args)
	if rc >= 0 {
		return rc
	}
	if len(pos) != 1 || !templateNameRe.MatchString(pos[0]) {
		fmt.Fprintln(os.Stderr, "template new: give one template name (letters, digits, '.', '_', '-')")
		return 2
	}
	root, err := templatesDir()
	if err != nil {
		return templateFail(err)
	}
	dest := filepath.Join(root, pos[0])
	if pathExists(dest) {
		return templateFail(fmt.Errorf("%s already exists", dest))
	}
	if *from == "" {
		err = writeBuiltin("default", dest)
	} else {
		work, werr := os.MkdirTemp("", "swallowtail-template-")
		if werr != nil {
			return templateFail(werr)
		}
		defer os.RemoveAll(work)
		var t *projtemplate.Template
		if t, err = resolveTemplate(*from, work); err == nil {
			err = projtemplate.CopyTree(t.Dir, dest)
		}
	}
	if err != nil {
		return templateFail(err)
	}
	return printTemplateJSON(map[string]any{"created": dest, "next": "Edit " + filepath.Join(dest, projtemplate.ConfigName) + ", then run swallowtail template check " + pos[0]})
}

func runTemplateCheck(args []string) int {
	fs := flag.NewFlagSet("template check", flag.ContinueOnError)
	fs.Usage = subHelp(fs, "validate a template without creating anything",
		[]string{"swallowtail template check <name|folder|source>"},
		"Reads template.toml, refuses unknown keys and undefined {{vars}}, and parses every addon source. It does not fetch addons.")
	pos, rc := parseSubPositional(fs, args)
	if rc >= 0 {
		return rc
	}
	if len(pos) != 1 {
		fmt.Fprintln(os.Stderr, "template check: give one template")
		return 2
	}
	work, err := os.MkdirTemp("", "swallowtail-template-")
	if err != nil {
		return templateFail(err)
	}
	defer os.RemoveAll(work)
	t, err := resolveTemplate(pos[0], work)
	if err != nil {
		return templateFail(err)
	}
	var addons, runs, folders []string
	for _, a := range t.Config.Addons {
		addons = append(addons, a.Source)
	}
	for _, r := range t.Config.Run {
		runs = append(runs, r.Cmd)
	}
	for _, f := range t.Config.Folders {
		folders = append(folders, f.Path)
	}
	return printTemplateJSON(map[string]any{
		"valid": true, "name": t.Name, "dir": t.Dir, "description": t.Config.Description,
		"folders": folders, "addons": addons, "run": runs, "local": t.Local,
	})
}

func printTemplateJSON(v any) int {
	out, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(out))
	return 0
}

func templateFail(err error) int {
	var joined interface{ Unwrap() []error }
	if errors.As(err, &joined) {
		fmt.Fprintf(os.Stderr, "%s the template has %d problems:\n", ui.Err.Fail("error:"), len(joined.Unwrap()))
		for _, e := range joined.Unwrap() {
			fmt.Fprintf(os.Stderr, "  %v\n", e)
		}
		return 1
	}
	fmt.Fprintf(os.Stderr, "%s %v\n", ui.Err.Fail("error:"), err)
	return 1
}
