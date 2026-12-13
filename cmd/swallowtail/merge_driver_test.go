package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const driverBase = `[gd_scene format=3]

[node name="Main" type="Node2D"]

[node name="Label" type="Label" parent="."]
text = "base"
`

func writeTriple(t *testing.T, base, ours, theirs string) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	paths := []string{filepath.Join(dir, "base"), filepath.Join(dir, "ours"), filepath.Join(dir, "theirs")}
	for i, text := range []string{base, ours, theirs} {
		if err := os.WriteFile(paths[i], []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return paths[0], paths[1], paths[2]
}

// Git hands the driver temp files and the real path; the result goes into ours.
func TestMergeDriverRunMergesIntoOurs(t *testing.T) {
	ours := driverBase + "\n[node name=\"A\" type=\"Node2D\" parent=\".\"]\n"
	theirs := driverBase + "\n[node name=\"B\" type=\"Node2D\" parent=\".\"]\n"
	b, o, th := writeTriple(t, driverBase, ours, theirs)
	if rc := runMergeDriverRun([]string{b, o, th, "scenes/main.tscn"}); rc != 0 {
		t.Fatalf("exit %d, want 0", rc)
	}
	got, _ := os.ReadFile(o)
	if !strings.Contains(string(got), `name="A"`) || !strings.Contains(string(got), `name="B"`) {
		t.Fatalf("both nodes should be in ours:\n%s", got)
	}
}

func TestMergeDriverRunReportsConflict(t *testing.T) {
	b, o, th := writeTriple(t, driverBase,
		strings.Replace(driverBase, `"base"`, `"ours"`, 1),
		strings.Replace(driverBase, `"base"`, `"theirs"`, 1))
	if rc := runMergeDriverRun([]string{b, o, th, "main.tscn"}); rc != 1 {
		t.Fatalf("exit %d, want 1", rc)
	}
	got, _ := os.ReadFile(o)
	if !strings.Contains(string(got), "<<<<<<< ours") {
		t.Fatalf("conflict markers missing:\n%s", got)
	}
}

// A file the driver cannot read goes to git's own line merge instead of failing.
func TestMergeDriverFallsBackToLineMerge(t *testing.T) {
	broken := "[node name=\"x\"]\nvalue = [1,\n"
	b, o, th := writeTriple(t, broken, broken+"a = 1\n", broken)
	if rc := runMergeDriverRun([]string{b, o, th, "main.tscn"}); rc != 0 {
		t.Fatalf("exit %d, want 0 from git merge-file", rc)
	}
	got, _ := os.ReadFile(o)
	if !strings.Contains(string(got), "a = 1") {
		t.Fatalf("line merge result lost ours:\n%s", got)
	}
}

func TestEnsureAttributesIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".gitattributes")
	if err := os.WriteFile(path, []byte("*.png binary\r\n*.tscn   merge=swallowtail\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	added, err := ensureAttributes(path, mergeDriverAttributes)
	if err != nil || len(added) != 2 {
		t.Fatalf("added %v, %v; want the two missing lines", added, err)
	}
	if again, _ := ensureAttributes(path, mergeDriverAttributes); len(again) != 0 {
		t.Fatalf("second run added %v", again)
	}
	data, _ := os.ReadFile(path)
	if strings.Count(string(data), "\r\n") != 4 || !strings.HasPrefix(string(data), "*.png binary") {
		t.Fatalf("line endings or existing lines not kept:\n%q", data)
	}
}
