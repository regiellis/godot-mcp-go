package main

import (
	"os/exec"
	"syscall"
)

// shellCommand runs a template's [[run]] command through cmd.exe. The command
// line is passed raw: Go's argument quoting would wrap the whole command in
// escaped quotes that cmd /C then reads literally.
func shellCommand(command string) *exec.Cmd {
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /S /C "` + command + `"`}
	return cmd
}
