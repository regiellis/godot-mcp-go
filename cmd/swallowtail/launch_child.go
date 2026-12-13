package main

import (
	"context"
	"errors"
	"os/exec"
	"sync"
	"time"
)

// launchChild is the editor process `launch` started and keeps watching while it
// waits for a bind. The interface is what the wait loop needs, and it exists so
// that loop can be driven by a fake in tests without spawning Godot.
type launchChild interface {
	// PID is the process launch started. On Windows that is the godot.cmd shim,
	// with the real godot.exe running under it.
	PID() int
	// Exited reports whether that process has ended, and its exit code if so.
	Exited() (bool, int)
	// Stop ends the whole process tree launch started (the shim and the editor
	// under it), and nothing outside that tree.
	Stop() error
}

// trackedChild is the real launchChild: a detached Godot child whose exit a
// goroutine records. The CLI may exit with that goroutine still blocked, which
// leaves the detached editor running, as it should after a successful launch.
type trackedChild struct {
	pid   int
	done  chan struct{}
	mu    sync.Mutex
	code  int
	unpin func()
}

// startTrackedGodot starts a detached editor like spawnGodot does, but keeps
// watching it instead of releasing it, so the wait can tell "still booting"
// from "exited" and can stop a child that will never bind. On Windows the pid
// is pinned with an open handle before anything else can happen to it, so a
// later tree kill can never land on a reused pid.
func startTrackedGodot(bin, root, logPath string, args []string) (*trackedChild, error) {
	cmd, logFile, err := startGodot(context.Background(), bin, root, logPath, args, true)
	if err != nil {
		return nil, err
	}
	// The child holds its own handle on the log; this process needs none.
	_ = logFile.Close()
	c := &trackedChild{pid: cmd.Process.Pid, done: make(chan struct{}), unpin: pinProcess(cmd.Process.Pid)}
	go func() {
		werr := cmd.Wait()
		code := 0
		if werr != nil {
			code = -1
			var ee *exec.ExitError
			if errors.As(werr, &ee) {
				code = ee.ExitCode()
			}
		}
		c.mu.Lock()
		c.code = code
		c.mu.Unlock()
		close(c.done)
	}()
	return c, nil
}

func (c *trackedChild) PID() int { return c.pid }

func (c *trackedChild) Exited() (bool, int) {
	select {
	case <-c.done:
		c.mu.Lock()
		defer c.mu.Unlock()
		return true, c.code
	default:
		return false, 0
	}
}

// Stop kills the tree and waits briefly for the child to be reaped, so the
// result can say the child is gone rather than that a kill was requested.
func (c *trackedChild) Stop() error {
	if exited, _ := c.Exited(); exited {
		return nil
	}
	if err := stopProcessTree(c.pid); err != nil {
		return err
	}
	select {
	case <-c.done:
		return nil
	case <-time.After(10 * time.Second):
		return errors.New("the process tree was signalled but had not exited after 10s")
	}
}

// release drops the pin. Only needed when the CLI goes on running after the
// launch; process exit closes the handle anyway.
func (c *trackedChild) release() {
	if c.unpin != nil {
		c.unpin()
		c.unpin = nil
	}
}
