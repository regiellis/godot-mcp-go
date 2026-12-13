package main

import (
	"path/filepath"
	"testing"
)

// The tree launch stops is the shim plus everything under it. A stub shim that
// starts a long-lived grandchild stands in for godot.cmd and godot.exe, so this
// runs without Godot: after Stop, neither the shim nor the grandchild survives.
func TestTrackedChildStopsTheWholeTree(t *testing.T) {
	dir := t.TempDir()
	bin := writeTreeStub(t, dir)
	c, err := startTrackedGodot(bin, dir, filepath.Join(dir, ".godot", "swallowtail-launch.log"), nil)
	if err != nil {
		t.Fatalf("startTrackedGodot: %v", err)
	}
	defer c.release()

	kids := waitForDescendants(t, c.PID())
	if exited, _ := c.Exited(); exited {
		t.Fatal("the stub shim exited on its own; the test needs it alive")
	}
	if err := c.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if exited, _ := c.Exited(); !exited {
		t.Error("the shim is still running after Stop")
	}
	assertTreeGone(t, c.PID(), kids)

	// Stopping again is a no-op, not an error and not a kill of a reused pid.
	if err := c.Stop(); err != nil {
		t.Errorf("second Stop: %v", err)
	}
}
