// Package projtemplate reads a project template and turns it into a new Godot
// project: folders, project.godot, files, addons from a path, GitHub, a git URL
// or a zip URL, and a lock file naming exactly what was fetched.
//
// A template is a folder holding template.toml and an optional files/ tree.
// Everything in files/ is copied into the project; a file ending in .tmpl has
// its {{var}} values filled in and loses the suffix. The CLI side (create,
// template) owns git, post-create commands and installing Swallowtail itself.
package projtemplate

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// ConfigName is the file a template folder must hold.
const ConfigName = "template.toml"

// Config is template.toml, schema 1.
type Config struct {
	Schema      int               `toml:"schema"`
	Description string            `toml:"description"`
	Vars        map[string]string `toml:"vars"`
	Project     Project           `toml:"project"`
	Autoloads   []Autoload        `toml:"autoload"`
	Folders     []Folder          `toml:"folder"`
	Addons      []Addon           `toml:"addon"`
	Swallowtail Swallowtail       `toml:"swallowtail"`
	Git         Git               `toml:"git"`
	Run         []Run             `toml:"run"`
}

type Project struct {
	Name      string         `toml:"name"`
	Godot     string         `toml:"godot"`
	Renderer  string         `toml:"renderer"`
	MainScene string         `toml:"main_scene"`
	Icon      string         `toml:"icon"`
	Settings  map[string]any `toml:"settings"`
}

type Autoload struct {
	Name string `toml:"name"`
	Path string `toml:"path"`
	// Singleton defaults to true: the script is reachable by its name.
	Singleton *bool `toml:"singleton"`
}

type Folder struct {
	Path     string `toml:"path"`
	GDIgnore bool   `toml:"gdignore"`
	// Keep defaults to true: an empty folder gets a .gitkeep so git tracks it.
	Keep *bool `toml:"keep"`
}

type Addon struct {
	Name   string `toml:"name"`
	Source string `toml:"source"`
	Enable bool   `toml:"enable"`
	SHA256 string `toml:"sha256"`
}

type Swallowtail struct {
	Install   *bool    `toml:"install"`
	Enable    *bool    `toml:"enable"`
	CLI       bool     `toml:"cli"`
	Configure []string `toml:"configure"`
}

type Git struct {
	Init   bool   `toml:"init"`
	Commit string `toml:"commit"`
}

type Run struct {
	Cmd  string `toml:"cmd"`
	Dir  string `toml:"dir"`
	When string `toml:"when"`
}

// Template is a loaded template: where it lives and what it says.
type Template struct {
	Name   string // the name it was asked for by, or its folder name
	Dir    string
	Config Config
	// Local is false for a template fetched from a URL; its commands need consent.
	Local bool
	// Executable fills {{swallowtail}}, the binary running create, so a [[run]]
	// command can call it on any machine.
	Executable string
}

// Load reads dir/template.toml and checks it. Keys the schema does not know are
// an error, so a typo cannot silently do nothing.
func Load(dir, name string, local bool) (*Template, error) {
	data, err := os.ReadFile(filepath.Join(dir, ConfigName))
	if err != nil {
		return nil, err
	}
	var c Config
	meta, err := toml.Decode(string(data), &c)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ConfigName, err)
	}
	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		var keys []string
		for _, k := range undecoded {
			if k[0] == "project" && len(k) > 1 && k[1] == "settings" {
				continue // settings are free-form ProjectSettings keys
			}
			keys = append(keys, k.String())
		}
		if len(keys) > 0 {
			return nil, fmt.Errorf("%s: unknown keys %s", ConfigName, strings.Join(keys, ", "))
		}
	}
	if name == "" {
		name = filepath.Base(dir)
	}
	t := &Template{Name: name, Dir: dir, Config: c, Local: local}
	return t, t.validate()
}

var (
	varRe      = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)
	nameRe     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	addonRe    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	renderers  = map[string]string{"Forward Plus": "", "Mobile": "mobile", "GL Compatibility": "gl_compatibility"}
	builtinVar = []string{"name", "slug", "ident", "date", "year", "template", "swallowtail"}
)

func (t *Template) validate() error {
	c := &t.Config
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if c.Schema != 1 {
		bad("schema = %d; this Swallowtail reads schema 1", c.Schema)
	}
	for k := range c.Vars {
		if !nameRe.MatchString(k) {
			bad("vars.%s: a variable name is letters, digits and underscores", k)
		}
		for _, b := range builtinVar {
			if k == b {
				bad("vars.%s: %q is built in and cannot be set here", k, k)
			}
		}
	}
	if c.Project.Renderer != "" {
		if _, ok := renderers[c.Project.Renderer]; !ok {
			bad("project.renderer = %q; use \"Forward Plus\", \"Mobile\" or \"GL Compatibility\"", c.Project.Renderer)
		}
	}
	for _, p := range []struct{ key, val string }{{"main_scene", c.Project.MainScene}, {"icon", c.Project.Icon}} {
		if p.val != "" && !strings.HasPrefix(p.val, "res://") {
			bad("project.%s = %q; it must be a res:// path", p.key, p.val)
		}
	}
	for k, v := range c.Project.Settings {
		if !strings.Contains(k, "/") {
			bad("project.settings %q: a setting is section/key, as in display/window/size/viewport_width", k)
		}
		if _, err := godotValue(v); err != nil {
			bad("project.settings %q: %v", k, err)
		}
	}
	seen := map[string]bool{}
	for i, a := range c.Autoloads {
		if !nameRe.MatchString(a.Name) {
			bad("autoload[%d].name = %q; it must be a valid identifier", i, a.Name)
		}
		if seen[a.Name] {
			bad("autoload %q is listed twice", a.Name)
		}
		seen[a.Name] = true
		if !strings.HasPrefix(a.Path, "res://") {
			bad("autoload %q: path %q must be a res:// path", a.Name, a.Path)
		}
	}
	for i, f := range c.Folders {
		if err := relPath(f.Path); err != nil {
			bad("folder[%d]: %v", i, err)
		}
	}
	names := map[string]bool{}
	for i, a := range c.Addons {
		src, err := ParseSource(a.Source)
		if err != nil {
			bad("addon[%d] %q: %v", i, a.Name, err)
			continue
		}
		name := a.Name
		if name == "" {
			name = src.DefaultName()
		}
		if !addonRe.MatchString(name) {
			bad("addon[%d]: name %q is not a folder name", i, name)
		}
		if name == "swallowtail" {
			bad("addon %q: Swallowtail itself comes from the [swallowtail] table", name)
		}
		if names[name] {
			bad("addon %q is listed twice", name)
		}
		names[name] = true
		if a.SHA256 != "" && src.Kind != SourceURL {
			bad("addon %q: sha256 applies to zip URL sources only", name)
		}
	}
	for i, r := range c.Run {
		if strings.TrimSpace(r.Cmd) == "" {
			bad("run[%d]: cmd is empty", i)
		}
		if r.When != "" && r.When != "before-commit" && r.When != "after-commit" {
			bad("run[%d]: when = %q; use \"before-commit\" or \"after-commit\"", i, r.When)
		}
		if r.Dir != "" {
			if err := relPath(r.Dir); err != nil {
				bad("run[%d]: %v", i, err)
			}
		}
	}
	if err := filesSafe(t.Dir); err != nil {
		errs = append(errs, err)
	}
	// Every {{var}} the template uses must be defined somewhere.
	known := map[string]bool{}
	for _, b := range builtinVar {
		known[b] = true
	}
	for k := range c.Vars {
		known[k] = true
	}
	strs, where := t.strings()
	for i, s := range strs {
		for _, m := range varRe.FindAllStringSubmatch(s, -1) {
			if !known[m[1]] {
				bad("%s uses {{%s}}, which [vars] does not define", where[i], m[1])
			}
		}
	}
	return errors.Join(errs...)
}

// strings returns every string that is expanded, config values and .tmpl file
// contents alike, each with where it came from, for the var check.
func (t *Template) strings() ([]string, []string) {
	c := &t.Config
	var out, where []string
	put := func(w, s string) { out, where = append(out, s), append(where, w) }
	put("project.name", c.Project.Name)
	put("project.main_scene", c.Project.MainScene)
	put("project.icon", c.Project.Icon)
	put("git.commit", c.Git.Commit)
	for k, v := range c.Vars {
		put("vars."+k, v)
	}
	for k, v := range c.Project.Settings {
		if s, ok := v.(string); ok {
			put("project.settings "+k, s)
		}
	}
	for i, r := range c.Run {
		put(fmt.Sprintf("run[%d].cmd", i), r.Cmd)
		put(fmt.Sprintf("run[%d].dir", i), r.Dir)
	}
	root := filepath.Join(t.Dir, "files")
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".tmpl") {
			if data, err := os.ReadFile(p); err == nil {
				rel, _ := filepath.Rel(root, p)
				put("files/"+filepath.ToSlash(rel), string(data))
			}
		}
		return nil
	})
	return out, where
}

// filesSafe refuses a files/ tree that would write project.godot, which the
// template generates, or anything under .godot/, the editor's own cache.
func filesSafe(dir string) error {
	root := filepath.Join(dir, "files")
	return filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) && p == root {
			return nil
		}
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(strings.TrimSuffix(rel, ".tmpl"))
		switch {
		case rel == "project.godot":
			return fmt.Errorf("files/project.godot: project.godot is generated from [project]; set values there")
		case rel == ".godot" || strings.HasPrefix(rel, ".godot/"):
			return fmt.Errorf("files/%s: .godot/ is the editor's cache and is never part of a template", rel)
		}
		return nil
	})
}

func relPath(p string) error {
	clean := path.Clean(filepath.ToSlash(p))
	if p == "" || path.IsAbs(clean) || filepath.IsAbs(p) || clean == ".." || strings.HasPrefix(clean, "../") || filepath.VolumeName(p) != "" {
		return fmt.Errorf("path %q must be relative and inside the project", p)
	}
	return nil
}

// Values are the variables a template expands: the built-ins, then [vars], then
// the caller's overrides. A [vars] value may use the built-ins and other vars,
// and is expanded after the overrides, so tag = "{{slug}}-{{version}}" follows
// --var version=1.2.3.
func (t *Template) Values(projectName string, overrides map[string]string) (map[string]string, error) {
	now := time.Now()
	exe := t.Executable
	if exe == "" {
		exe = "swallowtail"
	}
	v := map[string]string{
		"name":        projectName,
		"slug":        Slug(projectName),
		"ident":       strings.ReplaceAll(Slug(projectName), "-", ""),
		"date":        now.Format("2006-01-02"),
		"year":        now.Format("2006"),
		"template":    t.Name,
		"swallowtail": filepath.ToSlash(exe),
	}
	keys := make([]string, 0, len(t.Config.Vars))
	for k := range t.Config.Vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v[k] = t.Config.Vars[k]
	}
	for k, val := range overrides {
		if _, ok := v[k]; !ok {
			return nil, fmt.Errorf("--var %s: the template defines no such variable", k)
		}
		v[k] = val
	}
	for _, k := range keys {
		if _, overridden := overrides[k]; !overridden {
			v[k] = Expand(v[k], v)
		}
	}
	return v, nil
}

// Expand fills {{var}} references from values; Load has already rejected any
// name that is not defined.
func Expand(s string, values map[string]string) string {
	return varRe.ReplaceAllStringFunc(s, func(m string) string {
		return values[varRe.FindStringSubmatch(m)[1]]
	})
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

// Slug is a lowercase, dash-separated form of a name, for file names.
func Slug(name string) string {
	s := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if s == "" {
		return "project"
	}
	return s
}

// Defaults resolve the optional booleans.
func (a Autoload) IsSingleton() bool { return a.Singleton == nil || *a.Singleton }
func (f Folder) KeepEmpty() bool     { return f.Keep == nil || *f.Keep }
func (s Swallowtail) Installs() bool { return s.Install == nil || *s.Install }
func (s Swallowtail) Enables() bool  { return s.Enable == nil || *s.Enable }
func (r Run) AfterCommit() bool      { return r.When == "after-commit" }
