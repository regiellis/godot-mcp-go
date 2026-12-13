//go:build !windows

package main

import "os/exec"

// shellCommand runs a template's [[run]] command through sh.
func shellCommand(command string) *exec.Cmd {
	return exec.Command("sh", "-c", command)
}
