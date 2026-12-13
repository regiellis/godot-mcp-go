package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestCommandSuggestions(t *testing.T) {
	got := commandSuggestions("scene.tre", []string{"node.add", "scene.tree", "scene.create", "scene.stop"})
	if len(got) == 0 || got[0] != "swallowtail scene tree" || len(got) > 3 {
		t.Fatal(got)
	}
	if got := commandSuggestions("zzzzzzzzzzzz", []string{"scene.tree"}); len(got) != 0 {
		t.Fatal(got)
	}
	if !reflect.DeepEqual(commandSuggestions("node.gt", []string{"node.set", "node.get"}), commandSuggestions("node.gt", []string{"node.get", "node.set"})) {
		t.Fatal("unstable ordering")
	}
}

func TestCLIFlagHintsSkipNestedStepRefusals(t *testing.T) {
	top := map[string]any{"unknown_params": []any{"timeout", "nodepath"}}
	if got := cliFlagHints(top); len(got) != 1 || !strings.Contains(got[0], "--timeout is also a CLI flag") {
		t.Fatalf("top-level refusal: %q", got)
	}
	step := map[string]any{"step": 2.0, "unknown_params": []any{"timeout"}}
	if got := cliFlagHints(step); len(got) != 0 {
		t.Fatalf("a scenario step key is not a misplaced CLI flag: %q", got)
	}
}

func TestAddonFlagsAreNotReserved(t *testing.T) {
	p, err := parseParams([]string{"--format", "png", "--port", "7777"})
	if err != nil || p["format"] != "png" || p["port"] != "7777" {
		t.Fatal(p, err)
	}
}
