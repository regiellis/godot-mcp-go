package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Both ways of creating a project write what Godot's New Project dialog does.
func TestCreateWritesGodotNewProjectSettings(t *testing.T) {
	gitIdentity(t)
	want := map[string][]string{
		"display":       {`window/stretch/mode="canvas_items"`, `window/stretch/aspect="expand"`},
		"gui":           {`common/auto_focus_strategy=1`},
		"input_devices": {`joypads/ignore_joypad_on_unfocused_application=true`},
		"physics":       {`3d/physics_engine="Jolt Physics"`},
		"rendering": {
			`rendering_device/driver.windows="d3d12"`,
			`lights_and_shadows/multi_bounce_occlusion/enabled=true`,
		},
		"application": {`config/features=PackedStringArray("4.8", "Forward Plus")`},
	}
	for label, extra := range map[string][]string{"plain": nil, "template": {"--template", starterCopy(t)}} {
		t.Run(label, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "game")
			if rc := runCreate(append([]string{"--path", dir, "--name", "Game"}, extra...)); rc != 0 {
				t.Fatalf("create exited %d", rc)
			}
			body, err := os.ReadFile(filepath.Join(dir, "project.godot"))
			if err != nil {
				t.Fatal(err)
			}
			section, got := "", map[string]bool{}
			for _, line := range strings.Split(string(body), "\n") {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(line, "[") {
					section = strings.Trim(line, "[]")
				} else if line != "" {
					got[section+"|"+line] = true
				}
			}
			for sec, lines := range want {
				for _, l := range lines {
					if !got[sec+"|"+l] {
						t.Errorf("[%s] is missing %s", sec, l)
					}
				}
			}
		})
	}
}
