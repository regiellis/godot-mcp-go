package godotmerge

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The base scene and lane edits below are what three lane editors wrote on
// Godot 4.7.2 in the merge measurement: the same appended blocks, and the same
// generated sub-resource id in every lane.
const baseScene = `[gd_scene format=3 uid="uid://bmcpgomain01"]

[sub_resource type="LabelSettings" id="LabelSettings_1"]
font_size = 48

[node name="Main" type="Node2D" unique_id=39741603]

[node name="Label" type="Label" parent="." unique_id=137853659]
offset_left = 64.0
offset_top = 64.0
offset_right = 1200.0
offset_bottom = 160.0
text = "Godot MCP (Go) test project"
label_settings = SubResource("LabelSettings_1")
`

func laneScene(lane string, x, label string, labelLines string) string {
	return `[gd_scene format=3 uid="uid://bmcpgomain01"]

[ext_resource type="Texture2D" uid="uid://c4pdqsbxf0ems" path="res://verify_b/atlas_2x1.png" id="1_ig7tw"]

[sub_resource type="LabelSettings" id="LabelSettings_1"]
font_size = 48

[sub_resource type="RectangleShape2D" id="RectangleShape2D_0xm2m"]
size = Vector2(32, 32)

[node name="Main" type="Node2D" unique_id=39741603]

[node name="Label" type="Label" parent="." unique_id=137853659]
` + labelLines + `
[node name="Lane` + lane + `_Body" type="StaticBody2D" parent="." unique_id=` + label + `1]
position = Vector2(` + x + `, 300)

[node name="CollisionShape2D" type="CollisionShape2D" parent="Lane` + lane + `_Body" unique_id=` + label + `2]
shape = SubResource("RectangleShape2D_0xm2m")

[node name="Lane` + lane + `_Sprite" type="Sprite2D" parent="." unique_id=` + label + `3]
position = Vector2(` + x + `, 500)
texture = ExtResource("1_ig7tw")
`
}

var (
	laneA = laneScene("A", "400", "11", `offset_left = 64.0
offset_top = 64.0
offset_right = 1200.0
offset_bottom = 160.0
text = "Lane A text"
label_settings = SubResource("LabelSettings_1")
`)
	laneB = laneScene("B", "700", "22", `offset_left = 100.0
offset_top = 64.0
offset_right = 1200.0
offset_bottom = 160.0
text = "Godot MCP (Go) test project"
label_settings = SubResource("LabelSettings_1")
`)
	laneC = laneScene("C", "1000", "33", `modulate = Color(1, 0, 0, 1)
offset_left = 64.0
offset_top = 64.0
offset_right = 1200.0
offset_bottom = 160.0
text = "Godot MCP (Go) test project"
label_settings = SubResource("LabelSettings_1")
`)
)

func mustMerge(t *testing.T, base, ours, theirs, path string) Result {
	t.Helper()
	r, err := Merge(base, ours, theirs, path)
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	return r
}

var refRe = regexp.MustCompile(`(SubResource|ExtResource)\("([^"]+)"\)`)

// valid checks what a scene needs to load as both sides meant it: it parses,
// every reference names a defined resource, and nothing appears twice.
func valid(t *testing.T, text string, k kind) *document {
	t.Helper()
	if strings.Contains(text, "<<<<<<<") {
		t.Fatalf("result carries conflict markers:\n%s", text)
	}
	d, err := parse(text, k)
	if err != nil {
		t.Fatalf("result does not parse: %v\n%s", err, text)
	}
	seen := map[string]bool{}
	for _, s := range d.sections {
		if seen[s.key] {
			t.Errorf("section %s appears twice", s.key)
		}
		seen[s.key] = true
		keys := map[string]bool{}
		for _, e := range s.entries {
			if keys[e.key] {
				t.Errorf("%s sets %s twice", s.key, e.key)
			}
			keys[e.key] = true
		}
	}
	for _, m := range refRe.FindAllStringSubmatch(text, -1) {
		want := "sub:" + m[2]
		if m[1] == "ExtResource" {
			want = "ext:" + m[2]
		}
		if !seen[want] {
			t.Errorf("%s(%q) names no resource", m[1], m[2])
		}
	}
	return d
}

func entryOf(d *document, section, key string) string {
	s := d.find(section)
	if s == nil {
		return ""
	}
	for _, e := range s.entries {
		if e.key == key {
			return strings.TrimSpace(e.raw)
		}
	}
	return ""
}

// The measured case: three lanes merged in order, where a line merge
// conflicted twice and a keep-both resolution lost two textures and a property.
func TestThreeLanesMergeWithoutConflict(t *testing.T) {
	ab := mustMerge(t, baseScene, laneA, laneB, "main.tscn")
	abc := mustMerge(t, baseScene, ab.Text, laneC, "main.tscn")
	if ab.Conflicts+abc.Conflicts != 0 {
		t.Fatalf("conflicts: %d then %d\n%s", ab.Conflicts, abc.Conflicts, abc.Text)
	}
	d := valid(t, abc.Text, kindResource)
	if got := len(ab.Renamed) + len(abc.Renamed); got != 2 {
		t.Errorf("renamed %d shared shape ids, want 2 (lane B's and lane C's)", got)
	}
	shapes := map[string]bool{}
	for _, lane := range []string{"A", "B", "C"} {
		if got := entryOf(d, "node:./Lane"+lane+"_Sprite", "texture"); got != `texture = ExtResource("1_ig7tw")` {
			t.Errorf("Lane%s_Sprite texture = %q", lane, got)
		}
		shapes[entryOf(d, "node:Lane"+lane+"_Body/CollisionShape2D", "shape")] = true
	}
	if len(shapes) != 3 {
		t.Errorf("three bodies should keep three shapes, got %v", shapes)
	}
	for key, want := range map[string]string{
		"text":        `text = "Lane A text"`,
		"offset_left": "offset_left = 100.0",
		"modulate":    "modulate = Color(1, 0, 0, 1)",
	} {
		if got := entryOf(d, "node:./Label", key); got != want {
			t.Errorf("Label %s = %q, want %q", key, got, want)
		}
	}
	if n := strings.Count(abc.Text, `path="res://verify_b/atlas_2x1.png"`); n != 1 {
		t.Errorf("the shared texture is listed %d times, want 1", n)
	}
	// Sibling order is draw order: each lane's nodes follow the earlier lanes'.
	a, b, c := strings.Index(abc.Text, `name="LaneA_Body"`), strings.Index(abc.Text, `name="LaneB_Body"`), strings.Index(abc.Text, `name="LaneC_Body"`)
	if !(a < b && b < c) {
		t.Errorf("lane nodes out of merge order: A at %d, B at %d, C at %d", a, b, c)
	}
}

// With the addon stamping ids, each lane gives the shared texture and its new
// shape an id of its own, as the live three-lane run did.
func TestStampedLanesShareOneTexture(t *testing.T) {
	stamp := func(s, ext, sub string) string {
		return strings.ReplaceAll(strings.ReplaceAll(s, "1_ig7tw", ext), "RectangleShape2D_0xm2m", sub)
	}
	ab := mustMerge(t, baseScene, stamp(laneA, "1_8kgzv", "RectangleShape2D_vc48w"), stamp(laneB, "1_yncxr", "RectangleShape2D_vtxxw"), "main.tscn")
	abc := mustMerge(t, baseScene, ab.Text, stamp(laneC, "1_5wbwp", "RectangleShape2D_snyfp"), "main.tscn")
	d := valid(t, abc.Text, kindResource)
	if ab.Conflicts+abc.Conflicts != 0 {
		t.Fatalf("conflicts:\n%s", abc.Text)
	}
	if n := strings.Count(abc.Text, "[ext_resource"); n != 1 {
		t.Errorf("one file should be listed once, got %d ext_resource lines:\n%s", n, abc.Text)
	}
	for _, lane := range []string{"A", "B", "C"} {
		if got := entryOf(d, "node:./Lane"+lane+"_Sprite", "texture"); got != `texture = ExtResource("1_8kgzv")` {
			t.Errorf("Lane%s_Sprite texture = %q", lane, got)
		}
	}
	for _, r := range append(ab.Renamed, abc.Renamed...) {
		if strings.HasPrefix(r, "RectangleShape2D") {
			t.Errorf("stamped shapes need no rename, got %s", r)
		}
	}
}

func TestSameIdDifferentContentKeepsBoth(t *testing.T) {
	ours := strings.Replace(laneA, "size = Vector2(32, 32)", "size = Vector2(64, 64)", 1)
	r := mustMerge(t, baseScene, ours, laneB, "main.tscn")
	d := valid(t, r.Text, kindResource)
	if r.Conflicts != 0 || len(r.Renamed) != 1 {
		t.Fatalf("conflicts %d, renamed %v", r.Conflicts, r.Renamed)
	}
	if !strings.Contains(r.Text, "size = Vector2(64, 64)") || !strings.Contains(r.Text, "size = Vector2(32, 32)") {
		t.Errorf("both sizes should survive:\n%s", r.Text)
	}
	a := entryOf(d, "node:LaneA_Body/CollisionShape2D", "shape")
	b := entryOf(d, "node:LaneB_Body/CollisionShape2D", "shape")
	if a == b {
		t.Errorf("both bodies point at %s", a)
	}
}

func TestExtResourceSameIdDifferentPathIsRenamed(t *testing.T) {
	theirs := strings.Replace(laneB, "res://verify_b/atlas_2x1.png", "res://other.png", 1)
	r := mustMerge(t, baseScene, laneA, theirs, "main.tscn")
	d := valid(t, r.Text, kindResource)
	if len(r.Renamed) != 2 { // the texture and the shape
		t.Fatalf("renamed %v", r.Renamed)
	}
	if entryOf(d, "node:./LaneA_Sprite", "texture") == entryOf(d, "node:./LaneB_Sprite", "texture") {
		t.Errorf("two different textures share one id")
	}
}

func TestSamePropertyChangedBothWaysConflicts(t *testing.T) {
	ours := strings.Replace(baseScene, `text = "Godot MCP (Go) test project"`, `text = "ours"`, 1)
	theirs := strings.Replace(baseScene, `text = "Godot MCP (Go) test project"`, `text = "theirs"`, 1)
	r := mustMerge(t, baseScene, ours, theirs, "main.tscn")
	if r.Conflicts != 1 {
		t.Fatalf("conflicts = %d, want 1", r.Conflicts)
	}
	for _, want := range []string{"<<<<<<< ours", `text = "ours"`, "=======", `text = "theirs"`, ">>>>>>> theirs", `[node name="Main"`} {
		if !strings.Contains(r.Text, want) {
			t.Errorf("result lacks %q:\n%s", want, r.Text)
		}
	}
}

func TestDeleteAgainstEditConflicts(t *testing.T) {
	ours := strings.Replace(baseScene, "offset_top = 64.0", "offset_top = 80.0", 1)
	cut := baseScene[strings.Index(baseScene, `[node name="Label"`):]
	theirs := strings.Replace(baseScene, cut, "", 1)
	r := mustMerge(t, baseScene, ours, theirs, "main.tscn")
	if r.Conflicts != 1 {
		t.Fatalf("conflicts = %d, want 1\n%s", r.Conflicts, r.Text)
	}
	// An untouched node the other side deleted just goes.
	r = mustMerge(t, baseScene, baseScene, theirs, "main.tscn")
	if r.Conflicts != 0 || strings.Contains(r.Text, `name="Label"`) {
		t.Fatalf("clean delete: conflicts %d\n%s", r.Conflicts, r.Text)
	}
}

func TestLoadStepsRecomputed(t *testing.T) {
	old := func(s string) string {
		return strings.Replace(s, `[gd_scene format=3`, `[gd_scene load_steps=2 format=3`, 1)
	}
	ours := strings.Replace(old(laneA), "load_steps=2", "load_steps=4", 1)
	theirs := strings.Replace(old(laneB), "load_steps=2", "load_steps=4", 1)
	r := mustMerge(t, old(baseScene), ours, theirs, "main.tscn")
	if r.Conflicts != 0 || !strings.Contains(r.Text, "[gd_scene load_steps=5 format=3") {
		t.Fatalf("conflicts %d, head %q", r.Conflicts, strings.SplitN(r.Text, "\n", 2)[0])
	}
}

const baseProject = `; Engine configuration file.
; It's best edited using the editor UI and not directly,
; since the parameters that go here are not all obvious.
;
; Format:
;   [section] ; section goes between []
;   param=value ; assign values to parameters

config_version=5

[application]

config/name="Swallowtail Test"

[autoload]

MCPGameInspector="*res://addons/swallowtail/services/game_inspector.gd"

[input]

jump={
"deadzone": 0.5,
"events": [Object(InputEventKey,"keycode":32,"script":null)
]
}
`

func laneProject(lane, key string) string {
	return strings.Replace(strings.Replace(baseProject,
		`MCPGameInspector="*res://addons/swallowtail/services/game_inspector.gd"
`, `MCPGameInspector="*res://addons/swallowtail/services/game_inspector.gd"
Lane`+strings.ToUpper(lane)+`="*res://lanes/lane_`+lane+`.gd"
`, 1),
		"]\n}\n", "]\n}\nlane_"+lane+"_fire={\n\"deadzone\": 0.5,\n\"events\": [Object(InputEventKey,\"keycode\":"+key+",\"script\":null)\n]\n}\n", 1)
}

func TestProjectGodotThreeLanes(t *testing.T) {
	ab := mustMerge(t, baseProject, laneProject("a", "70"), laneProject("b", "71"), "project.godot")
	abc := mustMerge(t, baseProject, ab.Text, laneProject("c", "72"), "project.godot")
	if ab.Conflicts+abc.Conflicts != 0 {
		t.Fatalf("conflicts:\n%s", abc.Text)
	}
	d := valid(t, abc.Text, kindConfig)
	for _, lane := range []string{"a", "b", "c"} {
		if entryOf(d, "section:autoload", "Lane"+strings.ToUpper(lane)) == "" {
			t.Errorf("autoload Lane%s missing", strings.ToUpper(lane))
		}
		action := entryOf(d, "section:input", "lane_"+lane+"_fire")
		if !strings.HasSuffix(action, "]\n}") {
			t.Errorf("lane_%s_fire is not a whole value: %q", lane, action)
		}
	}
	if !strings.HasPrefix(abc.Text, "; Engine configuration file.") {
		t.Errorf("header comment lost")
	}
	// Autoloads initialize in listed order, so lanes keep merge order.
	for _, pair := range [][2]string{{"LaneA=", "LaneB="}, {"LaneB=", "LaneC="}, {"lane_a_fire", "lane_b_fire"}, {"lane_b_fire", "lane_c_fire"}} {
		if strings.Index(abc.Text, pair[0]) > strings.Index(abc.Text, pair[1]) {
			t.Errorf("%s should precede %s", pair[0], pair[1])
		}
	}
}

func TestCRLFPreserved(t *testing.T) {
	crlf := func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }
	r := mustMerge(t, crlf(baseScene), crlf(laneA), crlf(laneB), "main.tscn")
	if r.Conflicts != 0 || strings.Count(r.Text, "\r\n") != strings.Count(r.Text, "\n") {
		t.Fatalf("CRLF lost or conflicts %d", r.Conflicts)
	}
}

// Every scene, resource and project file in the repo must come back byte for
// byte when nothing changed: the parser and the renderer agree with Godot's own
// writer on every file it has produced here.
func TestRoundTripRepoFiles(t *testing.T) {
	n := 0
	for _, root := range []string{"../../project", "../../samples"} {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() && (d.Name() == ".godot" || d.Name() == "assets" || d.Name() == "godot_mcp") {
				return filepath.SkipDir
			}
			if d.IsDir() || !Supported(path) {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return nil
			}
			text := string(data)
			r, err := Merge(text, text, text, path)
			if err != nil {
				t.Errorf("%s: %v", path, err)
				return nil
			}
			if r.Text != text {
				t.Errorf("%s does not round-trip", path)
			}
			n++
			return nil
		})
	}
	if n < 10 {
		t.Fatalf("only %d files found; the walk is not reaching the repo", n)
	}
	t.Logf("%d files round-trip", n)
}

func TestUnparseableIsAnError(t *testing.T) {
	if _, err := Merge(baseScene, "[node name=\"x\"]\nvalue = [1, 2\n", baseScene, "main.tscn"); err == nil {
		t.Fatal("an unbalanced value should not merge")
	}
}

// Found by the 1.3.0 gate: theirs' new node landed after the connections ours had
// added, and the next editor save moved the block. The wanted text is the order
// and spacing Godot writes, from either side of the merge.
func TestSectionsKeepGodotBlockOrder(t *testing.T) {
	const base = `[gd_scene format=3]

[ext_resource type="Script" path="res://main.gd" id="1_m"]

[node name="Main" type="Node2D"]
script = ExtResource("1_m")

[node name="Hud" type="CanvasLayer" parent="."]
`
	const coins = `[gd_scene format=3]

[ext_resource type="Script" path="res://main.gd" id="1_m"]

[sub_resource type="CircleShape2D" id="CircleShape2D_a"]

[node name="Main" type="Node2D"]
script = ExtResource("1_m")

[node name="Hud" type="CanvasLayer" parent="."]

[node name="Coin" type="Area2D" parent="."]

[node name="Shape" type="CollisionShape2D" parent="Coin"]
shape = SubResource("CircleShape2D_a")

[connection signal="body_entered" from="Coin" to="." method="add_score"]
`
	const hazard = `[gd_scene format=3]

[ext_resource type="Script" path="res://main.gd" id="1_m"]
[ext_resource type="PackedScene" path="res://hazard.tscn" id="2_h"]

[node name="Main" type="Node2D"]
script = ExtResource("1_m")

[node name="Hud" type="CanvasLayer" parent="."]

[node name="Hazard" parent="." instance=ExtResource("2_h")]

[connection signal="hit" from="Hazard" to="." method="reset"]
`
	const head = `[gd_scene format=3]

[ext_resource type="Script" path="res://main.gd" id="1_m"]
[ext_resource type="PackedScene" path="res://hazard.tscn" id="2_h"]

[sub_resource type="CircleShape2D" id="CircleShape2D_a"]

[node name="Main" type="Node2D"]
script = ExtResource("1_m")

[node name="Hud" type="CanvasLayer" parent="."]

`
	const coinNodes = `[node name="Coin" type="Area2D" parent="."]

[node name="Shape" type="CollisionShape2D" parent="Coin"]
shape = SubResource("CircleShape2D_a")

`
	const hazardNode = `[node name="Hazard" parent="." instance=ExtResource("2_h")]

`
	const coinLink = "[connection signal=\"body_entered\" from=\"Coin\" to=\".\" method=\"add_score\"]\n"
	const hazardLink = "[connection signal=\"hit\" from=\"Hazard\" to=\".\" method=\"reset\"]\n"
	for name, tc := range map[string]struct{ ours, theirs, want string }{
		"hazard into coins": {coins, hazard, head + coinNodes + hazardNode + coinLink + hazardLink},
		"coins into hazard": {hazard, coins, head + hazardNode + coinNodes + hazardLink + coinLink},
	} {
		r := mustMerge(t, base, tc.ours, tc.theirs, "main.tscn")
		if r.Conflicts != 0 || r.Text != tc.want {
			t.Errorf("%s: %d conflicts, got:\n%s\nwant:\n%s", name, r.Conflicts, r.Text, tc.want)
		}
	}
}
