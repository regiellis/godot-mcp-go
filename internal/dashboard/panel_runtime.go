package dashboard

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The RUNTIME panel is the running game's workspace: its live tree and an
// inspector over runtime.get/set/call, the viewport through runtime.screenshot,
// input buttons, an eval console, the runtime error feed and a playtest
// recorder. Most of it talks to the editor through the generic /api/call from
// assets/panels/runtime.js. The handlers here are the three places where the
// server does real work for the page:
//
//   - POST /panel/runtime/screenshot decodes runtime.screenshot's base64 PNG and
//     answers the bytes, so the browser polls a binary image rather than parsing
//     a megabyte of JSON string every second. It is a POST so the session-token
//     gate covers it: a capture makes the game do work, and a foreign page's
//     <img src> must not be able to trigger it.
//   - GET /panel/runtime/actions turns input_map.get_actions' name-keyed map into
//     a sorted list with a readable binding label per event.
//   - GET /panel/runtime/scenes lists the project's scenes for the PLAY mode select.
//
// Failures answer {"error": {code, message, data}}, as /api/call does: 200 for
// an addon refusal (the editor answered), 502 when the editor is unreachable.

func (s *server) runtimeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /panel/runtime", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, "panel-runtime", nil)
	})
	mux.HandleFunc("POST /panel/runtime/screenshot", s.handleRuntimeScreenshot)
	mux.HandleFunc("GET /panel/runtime/actions", s.handleRuntimeActions)
	mux.HandleFunc("GET /panel/runtime/scenes", s.handleRuntimeScenes)
}

// runtimeWriteErr answers a failed editor call the way /api/call does.
func runtimeWriteErr(w http.ResponseWriter, err error, ms int64) {
	ce := asCallError(err)
	status := http.StatusOK
	if ce.Code == -1 {
		status = http.StatusBadGateway
	}
	writeJSON(w, status, map[string]any{"error": ce, "ms": ms})
}

// runtimeShot is the part of runtime.screenshot's result the panel uses.
type runtimeShot struct {
	ImageBase64 string  `json:"image_base64"`
	Width       float64 `json:"width"`
	Height      float64 `json:"height"`
	BlackFrame  bool    `json:"black_frame"`
}

// handleRuntimeScreenshot answers the running game's viewport as image/png.
// ?half=1 asks the game for a half-resolution capture. The capture's size,
// black-frame verdict and round trip ride in X-Runtime-* headers.
func (s *server) handleRuntimeScreenshot(w http.ResponseWriter, r *http.Request) {
	half := r.URL.Query().Get("half")
	params := map[string]any{"half_resolution": half == "1" || half == "true"}
	start := time.Now()
	var shot runtimeShot
	err := s.callInto(r.Context(), "runtime.screenshot", params, &shot)
	ms := time.Since(start).Milliseconds()
	if err != nil {
		runtimeWriteErr(w, err, ms)
		return
	}
	png, derr := base64.StdEncoding.DecodeString(shot.ImageBase64)
	if derr != nil || len(png) == 0 {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ms": ms, "error": callError{
			Code: -32603, Message: "runtime.screenshot answered without a decodable image_base64",
		}})
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/png")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Runtime-Width", strconv.Itoa(int(shot.Width)))
	h.Set("X-Runtime-Height", strconv.Itoa(int(shot.Height)))
	h.Set("X-Runtime-Black-Frame", strconv.FormatBool(shot.BlackFrame))
	h.Set("X-Runtime-Ms", strconv.FormatInt(ms, 10))
	_, _ = w.Write(png)
}

// runtimeAction is one input-map action as the panel lists it.
type runtimeAction struct {
	Name     string   `json:"name"`
	Deadzone float64  `json:"deadzone"`
	Bindings []string `json:"bindings"`
}

// runtimeEvent is one serialized InputEvent from input_map.get_actions.
type runtimeEvent struct {
	Type            string  `json:"type"`
	Keycode         string  `json:"keycode"`
	PhysicalKeycode string  `json:"physical_keycode"`
	Ctrl            bool    `json:"ctrl"`
	Shift           bool    `json:"shift"`
	Alt             bool    `json:"alt"`
	Meta            bool    `json:"meta"`
	ButtonIndex     float64 `json:"button_index"`
	Axis            float64 `json:"axis"`
	AxisValue       float64 `json:"axis_value"`
}

// runtimeBindingLabel renders one event as a short label: "Space", "Ctrl+S",
// "mouse 1", "joy button 0", "joy axis 1-".
func runtimeBindingLabel(e runtimeEvent) string {
	switch e.Type {
	case "key":
		key := e.Keycode
		if key == "" {
			key = e.PhysicalKeycode
		}
		if key == "" {
			key = "key"
		}
		var mods []string
		for _, m := range []struct {
			on   bool
			name string
		}{{e.Ctrl, "Ctrl"}, {e.Shift, "Shift"}, {e.Alt, "Alt"}, {e.Meta, "Meta"}} {
			if m.on {
				mods = append(mods, m.name)
			}
		}
		return strings.Join(append(mods, key), "+")
	case "mouse_button":
		return fmt.Sprintf("mouse %d", int(e.ButtonIndex))
	case "joypad_button":
		return fmt.Sprintf("joy button %d", int(e.ButtonIndex))
	case "joypad_motion":
		sign := "+"
		if e.AxisValue < 0 {
			sign = "-"
		}
		return fmt.Sprintf("joy axis %d%s", int(e.Axis), sign)
	case "":
		return "event"
	default:
		return e.Type
	}
}

func (s *server) handleRuntimeActions(w http.ResponseWriter, r *http.Request) {
	params := map[string]any{}
	if r.URL.Query().Get("builtin") == "1" {
		params["include_builtin"] = true
	}
	start := time.Now()
	var res struct {
		Actions map[string]struct {
			Deadzone float64        `json:"deadzone"`
			Events   []runtimeEvent `json:"events"`
		} `json:"actions"`
		Source string `json:"source"`
	}
	err := s.callInto(r.Context(), "input_map.get_actions", params, &res)
	ms := time.Since(start).Milliseconds()
	if err != nil {
		runtimeWriteErr(w, err, ms)
		return
	}
	out := make([]runtimeAction, 0, len(res.Actions))
	for name, a := range res.Actions {
		act := runtimeAction{Name: name, Deadzone: a.Deadzone, Bindings: []string{}}
		for _, e := range a.Events {
			act.Bindings = append(act.Bindings, runtimeBindingLabel(e))
		}
		out = append(out, act)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, map[string]any{"actions": out, "source": res.Source, "ms": ms})
}

// runtimeSceneCap bounds the PLAY select's scene list.
const runtimeSceneCap = 500

func (s *server) handleRuntimeScenes(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	var res struct {
		Matches []string `json:"matches"`
	}
	err := s.callInto(r.Context(), "project.search", map[string]any{
		"query": "*.tscn", "file_type": "tscn", "max_results": runtimeSceneCap,
	}, &res)
	ms := time.Since(start).Milliseconds()
	if err != nil {
		runtimeWriteErr(w, err, ms)
		return
	}
	scenes := make([]string, 0, len(res.Matches))
	for _, p := range res.Matches {
		// The addon's own fixtures are not the project's scenes.
		if strings.HasPrefix(p, "res://addons/") {
			continue
		}
		scenes = append(scenes, p)
	}
	sort.Strings(scenes)
	writeJSON(w, http.StatusOK, map[string]any{
		"scenes": scenes, "truncated": len(res.Matches) >= runtimeSceneCap, "ms": ms,
	})
}
