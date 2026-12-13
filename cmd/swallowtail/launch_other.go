//go:build !windows

package main

import (
	"errors"
	"syscall"
)

// detachedAttr puts the editor in its own session, so it outlives this CLI and
// no signal sent to the launching shell's job reaches it.
func detachedAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// pinProcess has nothing to do here: kill(-pgid) below is safe without it, since
// a process group's id is never handed to a new process while the group exists.
func pinProcess(int) func() { return func() {} }

// stopProcessTree kills the child's process group. Setsid made the child a
// session leader, so its pgid is its pid, and a shell shim plus the editor it
// started share that group and nothing else does.
func stopProcessTree(pid int) error {
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}
