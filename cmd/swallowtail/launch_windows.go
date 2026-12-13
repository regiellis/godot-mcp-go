//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// detachedProcess is CreateProcess's DETACHED_PROCESS flag: the child gets no
// console of its own and does not attach to ours, so nothing the editor prints
// can reach (and corrupt) the caller's terminal. Its output goes to the log file
// the parent hands it.
const detachedProcess = 0x00000008

// detachedAttr severs the child from this process group as well, so a Ctrl+C in
// the launching shell never reaches the editor we just started.
func detachedAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | detachedProcess,
	}
}

// processSynchronize is the SYNCHRONIZE access right. A handle with it is all
// pinProcess needs: Windows never reuses a pid while any handle to that process
// is open.
const processSynchronize = 0x00100000

// pinProcess opens a handle on the child so its pid stays its own until launch
// is done with it. taskkill /T walks the tree by pid, so without the pin a shim
// that exited between the check and the kill could hand its pid to a stranger.
func pinProcess(pid int) func() {
	h, err := syscall.OpenProcess(processSynchronize, false, uint32(pid))
	if err != nil {
		return func() {}
	}
	return func() { _ = syscall.CloseHandle(h) }
}

// stopProcessTree ends the process launch started and every descendant of it.
// On Windows that process is the godot.cmd shim and the editor is its child, so
// killing the shim alone would leave godot.exe running. /T scopes the kill to
// that one tree; nothing is matched by image name.
func stopProcessTree(pid int) error {
	taskkill := "taskkill.exe"
	if root := os.Getenv("SystemRoot"); root != "" {
		taskkill = filepath.Join(root, "System32", "taskkill.exe")
	}
	out, err := exec.Command(taskkill, "/T", "/F", "/PID", strconv.Itoa(pid)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("taskkill /T /F /PID %d: %v: %s", pid, err, strings.TrimSpace(string(out)))
	}
	return nil
}
