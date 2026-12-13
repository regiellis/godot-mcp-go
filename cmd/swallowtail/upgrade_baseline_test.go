package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// writeDrive puts a drive file in a temp dir and returns its path.
func writeDrive(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "drive.json")
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// The reported bug: json.Unmarshal dropped a key baseline does not read, so a
// typo replayed as a default and the run looked fine. Each case names what the
// refusal must carry: the step index, the key, a did-you-mean where one is
// close, and the keys that step type takes.
func TestReadScenarioRefusesWhatBaselineDoesNotRead(t *testing.T) {
	cases := []struct {
		name, drive string
		want        []string
	}{
		{"misspelled key", `[{"type":"wait","seconds":1},{"type":"wait","secnds":2}]`,
			[]string{"step 1", "'secnds'", "did you mean 'seconds'", "takes: seconds"}},
		{"unknown type", `[{"type":"mesure","node_path":"Player","property":"position"}]`,
			[]string{"step 0", "'mesure'", "did you mean 'measure'", "wait, input, assert, measure, screenshot"}},
		{"run_scenario key baseline does not replay", `[{"type":"wait","node_path":"Player","timeout":2}]`,
			[]string{"step 0", "'node_path'", "test.run_scenario", "does not replay", "takes: seconds"}},
		{"screenshot save_path", `[{"type":"screenshot","save_path":"user://a.png"}]`,
			[]string{"step 0", "'save_path'", "names each frame itself"}},
		{"strength on a keycode", `[{"type":"input","keycode":"KEY_A","strength":0.5}]`,
			[]string{"step 0", "'strength'", "only with action"}},
		{"misnamed wrapper key", `{"step":[{"type":"wait","seconds":1}]}`,
			[]string{"'step'", "did you mean 'steps'"}},
		{"empty wrapper", `{"steps":[]}`, []string{"no steps"}},
		{"no type", `[{"seconds":1}]`, []string{"step 0", "no type"}},
		{"assert with no property", `[{"type":"assert","node_path":"Player"}]`,
			[]string{"step 0", "property or properties"}},
		{"input with neither", `[{"type":"input","pressed":true}]`,
			[]string{"step 0", "action or keycode"}},
	}
	for _, c := range cases {
		_, err := readScenario(writeDrive(t, c.drive))
		if err == nil {
			t.Errorf("%s: readScenario accepted %s", c.name, c.drive)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: error %q does not contain %q", c.name, err, w)
			}
		}
	}
}

// Every problem in the file is reported at once, not one per run.
func TestReadScenarioReportsEveryStep(t *testing.T) {
	_, err := readScenario(writeDrive(t, `[{"type":"wait","secnds":1},{"type":"screenshot"},{"type":"input","acton":"jump"}]`))
	if err == nil || !strings.Contains(err.Error(), "step 0") || !strings.Contains(err.Error(), "step 2") {
		t.Errorf("err = %v, want both step 0 and step 2 named", err)
	}
}

// The drive the docs show, and a run_scenario step list written for the hand
// path, both load: assert keeps expected and operator (recorded, not judged).
func TestReadScenarioAcceptsTheDocumentedDrive(t *testing.T) {
	for _, drive := range []string{
		`[
		  {"type":"wait","seconds":1.5},
		  {"type":"input","action":"move_right","pressed":true,"auto_release":false},
		  {"type":"wait","seconds":1.0},
		  {"type":"input","action":"move_right","pressed":false},
		  {"type":"assert","node_path":"Player","properties":["global_position","velocity"]},
		  {"type":"screenshot"}
		]`,
		`{"steps":[
		  {"type":"input","action":"move_right","pressed":true,"auto_release":false,"strength":0.5},
		  {"type":"assert","node_path":"Player","property":"global_position","expected":"Vector2(0, 0)","operator":"neq"},
		  {"type":"measure","node_path":"Player","property":"velocity"},
		  {"type":"input","keycode":"KEY_SPACE","pressed":true,"auto_release":true}
		]}`,
	} {
		steps, err := readScenario(writeDrive(t, drive))
		if err != nil {
			t.Errorf("readScenario refused a valid drive: %v", err)
			continue
		}
		if len(steps) < 4 {
			t.Errorf("got %d steps, want every step back", len(steps))
		}
	}
}

// stepRow is one shape row of test.run_scenario's _step_variants() table.
type stepRow struct {
	typ      string
	required []string
	keys     []string
}

// runScenarioStepRows parses _step_variants() in test_commands.gd the way
// scripts/lib/audit_params.py does: each ["type", [required...], {key: rule}]
// row, keeping the dict literal's top-level keys.
func runScenarioStepRows(t *testing.T) []stepRow {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "project", "addons", "swallowtail", "commands", "test_commands.gd"))
	if err != nil {
		t.Fatalf("reading the addon's step table: %v", err)
	}
	src := string(b)
	start := strings.Index(src, "func _step_variants()")
	if start < 0 {
		t.Fatal("test_commands.gd has no _step_variants(); update this test with the restructure, never leave it passing blind")
	}
	body := src[start:]
	if end := strings.Index(body[1:], "\nfunc "); end > 0 {
		body = body[:end+1]
	}
	row := regexp.MustCompile(`\[\s*"(\w+)"\s*,\s*\[([^\]]*)\]\s*,\s*\{`)
	quoted := regexp.MustCompile(`"(\w+)"`)
	keyAt := regexp.MustCompile(`^"(\w+)"\s*:`)
	var rows []stepRow
	for _, m := range row.FindAllStringSubmatchIndex(body, -1) {
		r := stepRow{typ: body[m[2]:m[3]]}
		for _, q := range quoted.FindAllStringSubmatch(body[m[4]:m[5]], -1) {
			r.required = append(r.required, q[1])
		}
		depth := 0
		for i := m[1] - 1; i < len(body); i++ {
			switch body[i] {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			case '"':
				if depth == 1 {
					if k := keyAt.FindStringSubmatch(body[i:]); k != nil {
						r.keys = append(r.keys, k[1])
					}
				}
			}
			if depth == 0 {
				break
			}
		}
		rows = append(rows, r)
	}
	if len(rows) == 0 {
		t.Fatal("parsed no rows from _step_variants(); update this test with the restructure")
	}
	return rows
}

func sortedSet(keys ...[]string) []string {
	var out []string
	for _, ks := range keys {
		for _, k := range ks {
			if !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
	}
	sort.Strings(out)
	return out
}

// The two formats share step types and keys, and they must not drift: a key
// run_scenario renames or adds shows up here, as does a baseline extension that
// run_scenario has since grown with a different meaning. For every type both
// take, baseline's shared keys plus the keys it refuses must be exactly the
// addon's keys; each variant's shared keys must sit in the matching addon row
// and its extras must not; and baseline's own types must not exist there.
func TestDriveSchemaMatchesRunScenario(t *testing.T) {
	rows := runScenarioStepRows(t)
	addonKeys := map[string][]string{}
	for _, r := range rows {
		addonKeys[r.typ] = sortedSet(addonKeys[r.typ], r.keys)
	}
	for k, v := range addonKeys {
		addonKeys[k] = slices.DeleteFunc(v, func(s string) bool { return s == "type" })
	}

	for _, typ := range driveStepTypes() {
		var shared, extra []string
		for _, v := range driveVariants {
			if v.Type == typ {
				shared, extra = sortedSet(shared, v.Shared), sortedSet(extra, v.Extra)
			}
		}
		want, inAddon := addonKeys[typ]
		if !inAddon {
			if len(shared) > 0 || len(driveNotReplayed[typ]) > 0 {
				t.Errorf("%s: not a test.run_scenario step type, so it can have no shared or refused run_scenario keys", typ)
			}
			continue
		}
		if got := sortedSet(shared, driveNotReplayed[typ]); !slices.Equal(got, want) {
			t.Errorf("%s: baseline's shared plus refused keys %v, test.run_scenario's %v", typ, got, want)
		}
		for _, k := range driveNotReplayed[typ] {
			if slices.Contains(shared, k) || slices.Contains(extra, k) {
				t.Errorf("%s: %q is both refused and accepted", typ, k)
			}
		}
	}
	for typ := range addonKeys {
		if !slices.Contains(driveStepTypes(), typ) {
			t.Errorf("test.run_scenario has a %s step baseline does not know; replay it or list it as refused", typ)
		}
	}

	for _, v := range driveVariants {
		if _, inAddon := addonKeys[v.Type]; !inAddon {
			continue
		}
		var match []stepRow
		for _, r := range rows {
			if r.typ == v.Type && ((v.Key == "" && len(r.required) == 0) || (v.Key != "" && slices.Contains(r.required, v.Key))) {
				match = append(match, r)
			}
		}
		if len(match) != 1 {
			t.Errorf("%s/%s: matched %d test.run_scenario rows, want 1", v.Type, v.Key, len(match))
			continue
		}
		for _, k := range v.Shared {
			if !slices.Contains(match[0].keys, k) {
				t.Errorf("%s/%s: shared key %q is not in test.run_scenario's row %v", v.Type, v.Key, k, match[0].keys)
			}
		}
		for _, k := range v.Extra {
			if slices.Contains(match[0].keys, k) {
				t.Errorf("%s/%s: %q is listed as baseline's own but test.run_scenario's row takes it; make it shared", v.Type, v.Key, k)
			}
		}
	}
}

// The hint matches the addon's: Godot's String.similarity at 0.4.
func TestStringSimilarity(t *testing.T) {
	cases := []struct {
		a, b string
		want float64
	}{
		{"seconds", "seconds", 1},
		{"a", "ab", 0},
		{"secnds", "seconds", 8.0 / 11.0},
		{"night", "nacht", 0.25},
	}
	for _, c := range cases {
		if got := stringSimilarity(c.a, c.b); got < c.want-1e-9 || got > c.want+1e-9 {
			t.Errorf("stringSimilarity(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
	if got := didYouMean("xyz", []string{"seconds"}); got != "" {
		t.Errorf("didYouMean with nothing close = %q, want empty", got)
	}
}
