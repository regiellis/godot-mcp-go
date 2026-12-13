package projtemplate

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// ProjectGodot renders project.godot from [project], its settings, the
// autoloads, and the plugins to enable. Godot rewrites the file in its own order
// on the first save, so the order here only has to be valid.
func (t *Template) ProjectGodot(values map[string]string, plugins []string) (string, error) {
	p := t.Config.Project
	sections := map[string][]string{}
	var order []string
	add := func(section, line string) {
		if _, ok := sections[section]; !ok {
			order = append(order, section)
		}
		sections[section] = append(sections[section], line)
	}

	name := p.Name
	if name == "" {
		name = "{{name}}"
	}
	add("application", "config/name="+quote(Expand(name, values)))
	if p.MainScene != "" {
		add("application", "run/main_scene="+quote(Expand(p.MainScene, values)))
	}
	godot := p.Godot
	if godot == "" {
		godot = "4.8"
	}
	renderer := p.Renderer
	if renderer == "" {
		renderer = "Forward Plus"
	}
	add("application", fmt.Sprintf("config/features=PackedStringArray(%s, %s)", quote(godot), quote(renderer)))
	icon := p.Icon
	if icon == "" {
		icon = "res://icon.svg"
	}
	add("application", "config/icon="+quote(Expand(icon, values)))

	for _, a := range t.Config.Autoloads {
		star := ""
		if a.IsSingleton() {
			star = "*"
		}
		add("autoload", a.Name+"="+quote(star+a.Path))
	}

	if method := renderers[renderer]; method != "" {
		add("rendering", "renderer/rendering_method="+quote(method))
		if method == "gl_compatibility" {
			add("rendering", "renderer/rendering_method.mobile="+quote(method))
		}
	}

	keys := make([]string, 0, len(p.Settings))
	for k := range p.Settings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		section, key, _ := strings.Cut(k, "/")
		v := p.Settings[k]
		if s, ok := v.(string); ok {
			v = Expand(s, values)
		}
		lit, err := godotValue(v)
		if err != nil {
			return "", fmt.Errorf("project.settings %q: %w", k, err)
		}
		add(section, key+"="+lit)
	}

	if len(plugins) > 0 {
		quoted := make([]string, len(plugins))
		for i, pl := range plugins {
			quoted[i] = quote(pl)
		}
		add("editor_plugins", "enabled=PackedStringArray("+strings.Join(quoted, ", ")+")")
	}

	var b strings.Builder
	b.WriteString("; Engine configuration file.\n; It's best edited using the editor UI and not directly,\n; since the parameters that go here are not all obvious.\n;\n; Format:\n;   [section] ; section goes between []\n;   param=value ; assign values to parameters\n\nconfig_version=5\n")
	// application first, as Godot writes it; the rest in first-use order.
	sort.SliceStable(order, func(i, j int) bool { return order[i] == "application" && order[j] != "application" })
	for _, s := range order {
		b.WriteString("\n[" + s + "]\n\n")
		for _, line := range sections[s] {
			b.WriteString(line + "\n")
		}
	}
	return b.String(), nil
}

// godotValue writes a TOML value as a Godot ConfigFile literal. An inline table
// { godot = "..." } is passed through verbatim for anything TOML has no form
// for, such as Vector2i(1, 1) or Color(0, 0, 0, 1).
func godotValue(v any) (string, error) {
	switch x := v.(type) {
	case string:
		return quote(x), nil
	case bool:
		return strconv.FormatBool(x), nil
	case int64:
		return strconv.FormatInt(x, 10), nil
	case float64:
		if math.Trunc(x) == x && math.Abs(x) < 1e15 {
			return strconv.FormatFloat(x, 'f', 1, 64), nil
		}
		return strconv.FormatFloat(x, 'g', -1, 64), nil
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			s, ok := e.(string)
			if !ok {
				return "", fmt.Errorf("only arrays of strings convert (to PackedStringArray); write anything else as { godot = \"...\" }")
			}
			parts[i] = quote(s)
		}
		return "PackedStringArray(" + strings.Join(parts, ", ") + ")", nil
	case map[string]any:
		raw, ok := x["godot"].(string)
		if !ok || len(x) != 1 {
			return "", fmt.Errorf("a table value must be exactly { godot = \"<Godot literal>\" }")
		}
		return raw, nil
	}
	return "", fmt.Errorf("unsupported value type %T", v)
}

// quote writes a Godot string literal: backslash and double quote escaped.
func quote(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}
