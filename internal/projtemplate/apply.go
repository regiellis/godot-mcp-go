package projtemplate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// LockName is the file a created project records its fetched addons in.
const LockName = "addons.lock.json"

// Lock records what create fetched, so the same addon trees can be fetched again
// and checked: the resolved commit for a GitHub or git source, the archive hash
// for a download, and a content hash of the tree that was copied in.
type Lock struct {
	Schema   int           `json:"schema"`
	Template string        `json:"template"`
	Created  string        `json:"created"`
	Addons   []LockedAddon `json:"addons"`
}

type LockedAddon struct {
	Name          string `json:"name"`
	Path          string `json:"path"`
	Source        string `json:"source"`
	Commit        string `json:"commit,omitempty"`
	ArchiveSHA256 string `json:"archive_sha256,omitempty"`
	TreeSHA256    string `json:"tree_sha256"`
}

// Prepared is an addon fetched and checked, ready to copy.
type Prepared struct {
	Addon   Addon
	Name    string
	Fetched Fetched
}

// FetchAddons fetches every addon before anything is written, so a bad pin or
// an unreachable source stops create with the target untouched.
func (t *Template) FetchAddons(ctx context.Context, f *Fetcher) ([]Prepared, error) {
	var out []Prepared
	for _, a := range t.Config.Addons {
		src, err := ParseSource(a.Source)
		if err != nil {
			return nil, err
		}
		if src.Kind == SourcePath && !t.Local {
			// A fetched template could otherwise copy any folder on this machine into
			// the new project, which then gets committed.
			if err := relPath(src.Path); err != nil {
				return nil, fmt.Errorf("addon %q: a template fetched from a URL can only use path: sources inside itself: %v", a.Name, err)
			}
		}
		name := a.Name
		if name == "" {
			name = src.DefaultName()
		}
		got, err := f.Fetch(ctx, src, t.Dir, a.SHA256)
		if err != nil {
			return nil, fmt.Errorf("addon %q: %w", name, err)
		}
		if a.Enable {
			if _, err := os.Stat(filepath.Join(got.Dir, "plugin.cfg")); err != nil {
				return nil, fmt.Errorf("addon %q %w (enable = true); point the source at the folder holding it", name, ErrNoPluginCfg)
			}
		}
		out = append(out, Prepared{Addon: a, Name: name, Fetched: got})
	}
	return out, nil
}

// Written is what Write put on disk.
type Written struct {
	Files   []string      `json:"files"`
	Folders []string      `json:"folders"`
	Addons  []LockedAddon `json:"addons,omitempty"`
	Lock    string        `json:"lock,omitempty"`
}

// Write lays the project down in dir, which must hold no project.godot:
// project.godot, files/, the folders, the addons and the lock file. defaultIcon
// is written to res://icon.svg when the template points there and ships none.
func (t *Template) Write(dir string, values map[string]string, addons []Prepared, defaultIcon []byte) (Written, error) {
	var w Written
	if _, err := os.Stat(filepath.Join(dir, "project.godot")); err == nil {
		return w, fmt.Errorf("%s already holds a project.godot", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return w, err
	}
	var plugins []string
	for _, a := range addons {
		if a.Addon.Enable {
			plugins = append(plugins, "res://addons/"+a.Name+"/plugin.cfg")
		}
	}
	pg, err := t.ProjectGodot(values, plugins)
	if err != nil {
		return w, err
	}
	if err := writeFile(dir, "project.godot", []byte(pg), &w); err != nil {
		return w, err
	}

	files := filepath.Join(t.Dir, "files")
	err = filepath.WalkDir(files, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) && p == files {
				return nil
			}
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(files, p)
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.HasSuffix(rel, ".tmpl") {
			rel = strings.TrimSuffix(rel, ".tmpl")
			data = []byte(Expand(string(data), values))
		}
		return writeFile(dir, filepath.ToSlash(rel), data, &w)
	})
	if err != nil {
		return w, err
	}

	icon := t.Config.Project.Icon
	if icon == "" {
		icon = "res://icon.svg"
	}
	if icon == "res://icon.svg" && defaultIcon != nil {
		if _, err := os.Stat(filepath.Join(dir, "icon.svg")); os.IsNotExist(err) {
			if err := writeFile(dir, "icon.svg", defaultIcon, &w); err != nil {
				return w, err
			}
		}
	}

	for _, a := range addons {
		dst := filepath.Join(dir, "addons", a.Name)
		if err := CopyTree(a.Fetched.Dir, dst); err != nil {
			return w, fmt.Errorf("addon %q: %w", a.Name, err)
		}
		tree, err := TreeSHA256(dst)
		if err != nil {
			return w, err
		}
		w.Addons = append(w.Addons, LockedAddon{
			Name: a.Name, Path: "addons/" + a.Name, Source: a.Addon.Source,
			Commit: a.Fetched.Commit, ArchiveSHA256: a.Fetched.ArchiveSHA256, TreeSHA256: tree,
		})
	}
	if len(w.Addons) > 0 {
		lock := Lock{Schema: 1, Template: t.Name, Created: time.Now().UTC().Format(time.RFC3339), Addons: w.Addons}
		data, _ := json.MarshalIndent(lock, "", "  ")
		if err := writeFile(dir, LockName, append(data, '\n'), &w); err != nil {
			return w, err
		}
		w.Lock = LockName
	}

	// Folders last, so .gitkeep goes only where nothing else landed.
	for _, f := range t.Config.Folders {
		rel := filepath.FromSlash(f.Path)
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(full, 0o755); err != nil {
			return w, err
		}
		w.Folders = append(w.Folders, f.Path)
		if f.GDIgnore {
			if err := writeFile(dir, f.Path+"/.gdignore", nil, &w); err != nil {
				return w, err
			}
		}
		if entries, _ := os.ReadDir(full); len(entries) == 0 && f.KeepEmpty() {
			if err := writeFile(dir, f.Path+"/.gitkeep", nil, &w); err != nil {
				return w, err
			}
		}
	}
	return w, nil
}

func writeFile(dir, rel string, data []byte, w *Written) error {
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		return err
	}
	w.Files = append(w.Files, rel)
	return nil
}
