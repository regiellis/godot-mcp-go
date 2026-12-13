//go:build windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/bynine/godot-mcp-go/internal/client"
)

// writeTreeStub writes a batch shim shaped like godot.cmd: cmd.exe runs it and
// waits on the program it starts, here ping.exe for about a minute.
func writeTreeStub(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "stubgodot.cmd")
	if err := os.WriteFile(path, []byte("@echo off\r\nping -n 60 127.0.0.1 >nul\r\n"), 0o755); err != nil {
		t.Fatalf("writing the stub: %v", err)
	}
	return path
}

// childPIDs lists the processes whose parent is pid.
func childPIDs(t *testing.T, pid int) []int {
	t.Helper()
	snap, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatalf("process snapshot: %v", err)
	}
	defer syscall.CloseHandle(snap)
	var e syscall.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	var kids []int
	for err = syscall.Process32First(snap, &e); err == nil; err = syscall.Process32Next(snap, &e) {
		if int(e.ParentProcessID) == pid {
			kids = append(kids, int(e.ProcessID))
		}
	}
	return kids
}

// waitForDescendants waits for the shim to start its grandchild.
func waitForDescendants(t *testing.T, pid int) []int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if kids := childPIDs(t, pid); len(kids) > 0 {
			return kids
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the stub shim (pid %d) started no child within 10s", pid)
	return nil
}

func assertTreeGone(t *testing.T, pid int, kids []int) {
	t.Helper()
	for _, k := range kids {
		if client.PIDAlive(k) {
			t.Errorf("grandchild pid %d survived Stop", k)
		}
	}
}
