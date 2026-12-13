package projtemplate

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSource(t *testing.T) {
	for raw, want := range map[string]Source{
		"path:../addons/x": {Kind: SourcePath, Path: "../addons/x"},
		"github:someone/tweenkit@v0.9.0//project/addons/tweenkit": {Kind: SourceGitHub, Owner: "someone", Repo: "tweenkit", Ref: "v0.9.0", Subdir: "project/addons/tweenkit"},
		"git+https://gitea.local/me/tool.git@abc123//addons/tool": {Kind: SourceGit, URL: "https://gitea.local/me/tool.git", Ref: "abc123", Subdir: "addons/tool"},
		"git+ssh://git@host/me/tool.git@v2":                       {Kind: SourceGit, URL: "ssh://git@host/me/tool.git", Ref: "v2"},
		"https://example.com/dl/thing-1.0.zip//addons/thing":      {Kind: SourceURL, URL: "https://example.com/dl/thing-1.0.zip", Subdir: "addons/thing"},
	} {
		got, err := ParseSource(raw)
		if err != nil {
			t.Errorf("%s: %v", raw, err)
			continue
		}
		want.Raw = raw
		if got != want {
			t.Errorf("%s:\n got %+v\nwant %+v", raw, got, want)
		}
	}
	for raw, wantErr := range map[string]string{
		"github:someone/tweenkit":            "pin a tag or commit",
		"git+https://host/me/tool.git":       "pin a tag or commit",
		"ftp://host/x.zip":                   "unknown source",
		"github:someone/tweenkit@v1//../../": "inside the project",
		"tweenkit":                           "unknown source",
	} {
		if _, err := ParseSource(raw); err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("%s: err = %v, want %q", raw, err, wantErr)
		}
	}
	if n := (Source{Kind: SourceGitHub, Repo: "tweenkit", Subdir: "project/addons/tweenkit"}).DefaultName(); n != "tweenkit" {
		t.Errorf("DefaultName = %q", n)
	}
	if n := (Source{Kind: SourceURL, URL: "https://x/dl/thing.zip"}).DefaultName(); n != "thing" {
		t.Errorf("DefaultName = %q", n)
	}
}

func writeTemplate(t *testing.T, config string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ConfigName), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	for rel, body := range files {
		p := filepath.Join(dir, "files", filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLoadRefusesMistakes(t *testing.T) {
	for name, c := range map[string]struct {
		config string
		files  map[string]string
		want   string
	}{
		"unknown key":        {"schema = 1\n[project]\nnmae = \"x\"\n", nil, "unknown keys project.nmae"},
		"wrong schema":       {"schema = 2\n", nil, "schema = 2"},
		"undefined var":      {"schema = 1\n[git]\ncommit = \"{{who}}\"\n", nil, "git.commit uses {{who}}"},
		"undefined in tmpl":  {"schema = 1\n", map[string]string{"README.md.tmpl": "# {{title}}"}, "files/README.md.tmpl uses {{title}}"},
		"project.godot file": {"schema = 1\n", map[string]string{"project.godot": "x"}, "project.godot is generated"},
		"bad renderer":       {"schema = 1\n[project]\nrenderer = \"Vulkan\"\n", nil, "project.renderer"},
		"bad table value":    {"schema = 1\n[project.settings]\n\"a/b\" = { x = 1 }\n", nil, "{ godot ="},
		"builtin var":        {"schema = 1\n[vars]\nname = \"x\"\n", nil, "built in"},
		"escaping folder":    {"schema = 1\n[[folder]]\npath = \"../out\"\n", nil, "inside the project"},
		"swallowtail addon":  {"schema = 1\n[[addon]]\nsource = \"path:x/swallowtail\"\n", nil, "[swallowtail] table"},
	} {
		dir := writeTemplate(t, c.config, c.files)
		if _, err := Load(dir, "t", true); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}

const fullConfig = `schema = 1
description = "test"

[vars]
version = "0.1.0"
tag = "{{slug}}-{{version}}"

[project]
name = "{{name}}"
renderer = "GL Compatibility"
main_scene = "res://scenes/boot/boot.tscn"

[project.settings]
"application/config/version" = "{{version}}"
"display/window/size/viewport_width" = 2560
"display/window/stretch/mode" = "canvas_items"
"physics/common/physics_jitter_fix" = 0.5
"rendering/textures/canvas_textures/default_texture_filter" = { godot = "0" }
"application/config/tags" = ["dice", "strategy"]

[[autoload]]
name = "Session"
path = "res://scripts/session.gd"

[[autoload]]
name = "Plain"
path = "res://scripts/plain.gd"
singleton = false

[[folder]]
path = "scenes"

[[folder]]
path = "design"
gdignore = true

[[folder]]
path = "scripts"
`

func TestProjectGodotRendering(t *testing.T) {
	tpl, err := Load(writeTemplate(t, fullConfig, nil), "house", true)
	if err != nil {
		t.Fatal(err)
	}
	values, err := tpl.Values("Test Game", map[string]string{"version": "1.2.3"})
	if err != nil {
		t.Fatal(err)
	}
	if values["ident"] != "testgame" || values["slug"] != "test-game" || values["swallowtail"] != "swallowtail" {
		t.Errorf("built-ins: ident %q slug %q swallowtail %q", values["ident"], values["slug"], values["swallowtail"])
	}
	tpl.Executable = `C:\bin\swallowtail.exe`
	if v, _ := tpl.Values("x", nil); v["swallowtail"] != "C:/bin/swallowtail.exe" {
		t.Errorf("{{swallowtail}} = %q, want the binary's path with forward slashes", v["swallowtail"])
	}
	// A [vars] value built from another var follows that var's override.
	if values["tag"] != "test-game-1.2.3" {
		t.Errorf("tag = %q, want test-game-1.2.3", values["tag"])
	}
	pg, err := tpl.ProjectGodot(values, []string{"res://addons/tweenkit/plugin.cfg"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"config_version=5",
		"[application]\n\nconfig/name=\"Test Game\"",
		`run/main_scene="res://scenes/boot/boot.tscn"`,
		`config/features=PackedStringArray("4.8", "GL Compatibility")`,
		`config/version="1.2.3"`,
		`config/tags=PackedStringArray("dice", "strategy")`,
		"[autoload]\n\nSession=\"*res://scripts/session.gd\"\nPlain=\"res://scripts/plain.gd\"",
		"window/size/viewport_width=2560",
		`window/stretch/mode="canvas_items"`,
		"common/physics_jitter_fix=0.5",
		"textures/canvas_textures/default_texture_filter=0",
		`renderer/rendering_method="gl_compatibility"`,
		`renderer/rendering_method.mobile="gl_compatibility"`,
		`[editor_plugins]` + "\n\n" + `enabled=PackedStringArray("res://addons/tweenkit/plugin.cfg")`,
	} {
		if !strings.Contains(pg, want) {
			t.Errorf("project.godot lacks %q:\n%s", want, pg)
		}
	}
	if !strings.Contains(pg, "\n[application]") || strings.Index(pg, "[application]") > strings.Index(pg, "[autoload]") {
		t.Errorf("[application] should come first:\n%s", pg)
	}
	if _, err := tpl.Values("x", map[string]string{"nope": "1"}); err == nil {
		t.Error("an unknown --var should be refused")
	}
}

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	zw.Close()
	return buf.Bytes()
}

const commit = "0123456789abcdef0123456789abcdef01234567"

func testFetcher(t *testing.T, mux *http.ServeMux) *Fetcher {
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	f := NewFetcher(t.TempDir())
	f.GitHubAPI, f.GitHubZip, f.Token = srv.URL, srv.URL, ""
	return f
}

func TestFetchGitHubAndURL(t *testing.T) {
	addon := zipOf(t, map[string]string{
		"tweenkit-" + commit + "/project/addons/tweenkit/plugin.cfg": "[plugin]\nname=\"Tweenkit\"\n",
		"tweenkit-" + commit + "/project/addons/tweenkit/k.gd":       "extends Node\n",
		"tweenkit-" + commit + "/README.md":                          "readme",
	})
	plain := zipOf(t, map[string]string{"thing-1.0/plugin.cfg": "[plugin]\n", "thing-1.0/t.gd": "x"})
	evil := zipOf(t, map[string]string{"../../escape.txt": "x"})
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/someone/tweenkit/commits/v0.9.0", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/vnd.github.sha" {
			http.Error(w, "accept", 400)
			return
		}
		w.Write([]byte(commit))
	})
	mux.HandleFunc("/repos/someone/tweenkit/commits/nope", func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	mux.HandleFunc("/someone/tweenkit/zip/"+commit, func(w http.ResponseWriter, r *http.Request) { w.Write(addon) })
	mux.HandleFunc("/dl/thing.zip", func(w http.ResponseWriter, r *http.Request) { w.Write(plain) })
	mux.HandleFunc("/dl/evil.zip", func(w http.ResponseWriter, r *http.Request) { w.Write(evil) })
	f := testFetcher(t, mux)
	ctx := context.Background()

	src, _ := ParseSource("github:someone/tweenkit@v0.9.0//project/addons/tweenkit")
	got, err := f.Fetch(ctx, src, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Commit != commit || got.ArchiveSHA256 == "" || !fileThere(got.Dir, "plugin.cfg") || fileThere(got.Dir, "README.md") {
		t.Fatalf("github fetch: %+v", got)
	}
	if _, err := f.Fetch(ctx, Source{Kind: SourceGitHub, Owner: "someone", Repo: "tweenkit", Ref: "nope", Raw: "x"}, "", ""); err == nil || !strings.Contains(err.Error(), `no ref "nope"`) {
		t.Errorf("missing ref: %v", err)
	}

	base := strings.TrimSuffix(f.GitHubAPI, "/")
	src, _ = ParseSource(base + "/dl/thing.zip")
	got, err = f.Fetch(ctx, src, "", "")
	if err != nil || !fileThere(got.Dir, "plugin.cfg") {
		t.Fatalf("url fetch descends into the archive's one folder: %+v %v", got, err)
	}
	if _, err := f.Fetch(ctx, src, "", strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "sha256 is") {
		t.Errorf("sha256 mismatch: %v", err)
	}
	if _, err := f.Fetch(ctx, src, "", got.ArchiveSHA256); err != nil {
		t.Errorf("matching sha256: %v", err)
	}
	src, _ = ParseSource(base + "/dl/evil.zip")
	if _, err := f.Fetch(ctx, src, "", ""); err == nil || !strings.Contains(err.Error(), "outside the archive") {
		t.Errorf("zip slip: %v", err)
	}
}

func TestFetchGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	repo := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	os.MkdirAll(filepath.Join(repo, "addons", "tool"), 0o755)
	os.WriteFile(filepath.Join(repo, "addons", "tool", "plugin.cfg"), []byte("[plugin]\n"), 0o644)
	run("add", "-A")
	run("commit", "-q", "-m", "one")
	run("tag", "v1")
	want := run("rev-parse", "HEAD")
	os.WriteFile(filepath.Join(repo, "addons", "tool", "later.gd"), []byte("x"), 0o644)
	run("add", "-A")
	run("commit", "-q", "-m", "two")

	src, err := ParseSource("git+" + filepath.ToSlash(repo) + "@v1//addons/tool")
	if err != nil {
		t.Fatal(err)
	}
	got, err := NewFetcher(t.TempDir()).Fetch(context.Background(), src, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Commit != want || !fileThere(got.Dir, "plugin.cfg") || fileThere(got.Dir, "later.gd") {
		t.Fatalf("git fetch at v1: %+v (want commit %s)", got, want)
	}
}

func fileThere(dir, name string) bool {
	_, err := os.Stat(filepath.Join(dir, name))
	return err == nil
}

func TestWriteProject(t *testing.T) {
	addonDir := t.TempDir()
	os.WriteFile(filepath.Join(addonDir, "plugin.cfg"), []byte("[plugin]\nname=\"Local\"\n"), 0o644)
	os.MkdirAll(filepath.Join(addonDir, ".git"), 0o755)
	os.WriteFile(filepath.Join(addonDir, ".git", "HEAD"), []byte("ref"), 0o644)
	config := fullConfig + "\n[[addon]]\nname = \"local\"\nsource = \"path:" + filepath.ToSlash(addonDir) + "\"\nenable = true\n"
	tdir := writeTemplate(t, config, map[string]string{
		".gitignore":            ".godot/\n",
		"README.md.tmpl":        "# {{name}} {{version}}\n",
		"scenes/boot/boot.tscn": "[gd_scene format=3]\n\n[node name=\"Boot\" type=\"Node\"]\n",
	})
	tpl, err := Load(tdir, "house", true)
	if err != nil {
		t.Fatal(err)
	}
	addons, err := tpl.FetchAddons(context.Background(), NewFetcher(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	values, _ := tpl.Values("Test Game", nil)
	dest := filepath.Join(t.TempDir(), "game")
	w, err := tpl.Write(dest, values, addons, []byte("<svg/>"))
	if err != nil {
		t.Fatal(err)
	}
	read := func(rel string) string {
		data, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(rel)))
		if err != nil {
			t.Errorf("%s: %v", rel, err)
		}
		return string(data)
	}
	if got := read("README.md"); got != "# Test Game 0.1.0\n" {
		t.Errorf("README.md = %q", got)
	}
	if fileThere(dest, "README.md.tmpl") {
		t.Error(".tmpl suffix should be stripped")
	}
	read(".gitignore")
	read("design/.gdignore")
	read("scripts/.gitkeep") // empty folder
	if fileThere(filepath.Join(dest, "scenes"), ".gitkeep") {
		t.Error("scenes holds boot/, so it needs no .gitkeep")
	}
	if read("icon.svg") != "<svg/>" {
		t.Error("placeholder icon missing")
	}
	if !strings.Contains(read("project.godot"), `enabled=PackedStringArray("res://addons/local/plugin.cfg")`) {
		t.Error("enabled addon missing from editor_plugins")
	}
	read("addons/local/plugin.cfg")
	if fileThere(filepath.Join(dest, "addons", "local"), ".git") {
		t.Error(".git copied into the addon")
	}
	var lock Lock
	if err := json.Unmarshal([]byte(read(LockName)), &lock); err != nil {
		t.Fatal(err)
	}
	tree, _ := TreeSHA256(filepath.Join(dest, "addons", "local"))
	if len(lock.Addons) != 1 || lock.Addons[0].TreeSHA256 != tree || lock.Template != "house" || w.Lock != LockName {
		t.Errorf("lock = %+v", lock)
	}
	if _, err := tpl.Write(dest, values, nil, nil); err == nil {
		t.Error("a second write over an existing project.godot must refuse")
	}
}

func TestEnableNeedsPluginCfg(t *testing.T) {
	addonDir := t.TempDir()
	config := "schema = 1\n[[addon]]\nname = \"lib\"\nsource = \"path:" + filepath.ToSlash(addonDir) + "\"\nenable = true\n"
	tpl, err := Load(writeTemplate(t, config, nil), "t", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tpl.FetchAddons(context.Background(), NewFetcher(t.TempDir())); err == nil || !strings.Contains(err.Error(), "plugin.cfg") {
		t.Errorf("err = %v", err)
	}
}

// A template fetched from a URL must not copy arbitrary local folders in.
func TestRemoteTemplateCannotReadLocalPaths(t *testing.T) {
	config := "schema = 1\n[[addon]]\nname = \"x\"\nsource = \"path:C:/Users\"\n"
	tpl, err := Load(writeTemplate(t, config, nil), "remote", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tpl.FetchAddons(context.Background(), NewFetcher(t.TempDir())); err == nil || !strings.Contains(err.Error(), "inside itself") {
		t.Errorf("err = %v", err)
	}
}
