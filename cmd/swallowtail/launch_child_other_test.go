//go:build !windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// writeTreeStub writes a shell shim whose sleep runs as a child of the shell
// (the trailing command keeps the shell from exec'ing into it).
func writeTreeStub(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "stubgodot")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nsleep 60\necho done\n"), 0o755); err != nil {
		t.Fatalf("writing the stub: %v", err)
	}
	return path
}

// waitForDescendants gives the shell a moment to fork its sleep. The group, not
// a pid list, is what assertTreeGone checks here.
func waitForDescendants(t *testing.T, pid int) []int {
	t.Helper()
	time.Sleep(300 * time.Millisecond)
	return nil
}

// assertTreeGone checks that the child's process group is empty.
func assertTreeGone(t *testing.T, pid int, _ []int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(-pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("process group %d still has members after Stop", pid)
}
