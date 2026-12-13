package main

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bynine/godot-mcp-go/internal/projtemplate"
)

func TestBuiltinTemplateIsValid(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "default")
	if err := writeBuiltin("default", dir); err != nil {
		t.Fatal(err)
	}
	tpl, err := projtemplate.Load(dir, "default", true)
	if err != nil {
		t.Fatalf("the shipped starter does not validate: %v", err)
	}
	for _, f := range []string{".gitignore", ".gitattributes", ".editorconfig", "scenes/boot/boot.tscn", "export_presets.cfg.tmpl"} {
		if !fileExists(filepath.Join(dir, "files", filepath.FromSlash(f))) {
			t.Errorf("starter lacks files/%s", f)
		}
	}
	if tpl.Config.Project.MainScene != "res://scenes/boot/boot.tscn" {
		t.Errorf("main scene = %q", tpl.Config.Project.MainScene)
	}
}

// gitIdentity lets the first commit run on a machine with no git identity.
func gitIdentity(t *testing.T) {
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
}

// starterCopy is the built-in starter with Swallowtail's own install switched
// off (a test binary has no addon bundle beside it) and one command added.
func starterCopy(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "house")
	if err := writeBuiltin("default", dir); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, projtemplate.ConfigName)
	data, _ := os.ReadFile(p)
	text := strings.Replace(string(data), "install = true ", "install = false", 1)
	text += "\n[[run]]\ncmd = \"echo {{slug}} > ran.txt\"\n"
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCreateFromTemplate(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	gitIdentity(t)
	game := filepath.Join(t.TempDir(), "My Game")
	if rc := runCreate([]string{"--path", game, "--template", starterCopy(t), "--var", "version=2.0.0"}); rc != 0 {
		t.Fatalf("create exited %d", rc)
	}
	read := func(rel string) string {
		data, err := os.ReadFile(filepath.Join(game, filepath.FromSlash(rel)))
		if err != nil {
			t.Errorf("%s: %v", rel, err)
		}
		return string(data)
	}
	pg := read("project.godot")
	for _, want := range []string{`config/name="My Game"`, `config/version="2.0.0"`, `run/main_scene="res://scenes/boot/boot.tscn"`, `window/stretch/mode="canvas_items"`} {
		if !strings.Contains(pg, want) {
			t.Errorf("project.godot lacks %s", want)
		}
	}
	if !strings.Contains(read("export_presets.cfg"), `export_path="output/export/windows/my-game.exe"`) {
		t.Error("export presets did not get the slug")
	}
	read("design/.gdignore")
	read("web/.gdignore")
	read("scripts/.gitkeep")
	read("scenes/boot/boot.tscn")
	read("icon.svg")
	if strings.TrimSpace(read("ran.txt")) != "my-game" {
		t.Errorf("run command output = %q", read("ran.txt"))
	}
	if fileExists(filepath.Join(game, "output", ".gitkeep")) {
		t.Error("output/ is keep = false")
	}
	log, err := gitOutput(game, "log", "--format=%s")
	if err != nil || log != "Start My Game from the house template" {
		t.Errorf("first commit: %q %v", log, err)
	}
	tracked, _ := gitOutput(game, "ls-files")
	if !strings.Contains(tracked, "ran.txt") || !strings.Contains(tracked, "scripts/.gitkeep") {
		t.Errorf("before-commit output should be committed:\n%s", tracked)
	}
	if rc := runCreate([]string{"--path", game, "--template", starterCopy(t), "--force"}); rc == 0 {
		t.Error("create over an existing project.godot must refuse")
	}
}

func TestDefaultTemplateIsCopiedOnFirstUse(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SWALLOWTAIL_TEMPLATES", root)
	tpl, err := resolveTemplate("default", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if tpl.Dir != filepath.Join(root, "default") || !fileExists(filepath.Join(root, "default", "template.toml")) {
		t.Fatalf("default resolved to %s", tpl.Dir)
	}
	if _, err := resolveTemplate("nope", t.TempDir()); err == nil || !strings.Contains(err.Error(), "template list") {
		t.Errorf("missing name: %v", err)
	}
}

func TestFetchedTemplateNeedsAllowRun(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("remote/template.toml")
	w.Write([]byte("schema = 1\n[swallowtail]\ninstall = false\n[[run]]\ncmd = \"echo hi\"\n"))
	zw.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { rw.Write(buf.Bytes()) }))
	defer srv.Close()

	game := filepath.Join(t.TempDir(), "game")
	if rc := runCreate([]string{"--path", game, "--template", srv.URL + "/t.zip"}); rc != 1 {
		t.Fatalf("exit %d, want 1", rc)
	}
	if pathExists(game) {
		t.Error("nothing should be written before consent")
	}
}

func TestTemplateVarsFlag(t *testing.T) {
	v := templateVars{}
	if err := v.Set("version=1.0=x"); err != nil || v["version"] != "1.0=x" {
		t.Errorf("Set: %v %v", v, err)
	}
	if err := v.Set("novalue"); err == nil {
		t.Error("KEY without =VALUE should fail")
	}
}
