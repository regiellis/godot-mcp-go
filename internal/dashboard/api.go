package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/bynine/godot-mcp-go/internal/protocol"
)

// callTimeout bounds one editor call made for the browser. Runtime calls hop to
// the game and editor.run_script may wait 20 s on an await, so this sits above
// both, below a browser's patience.
const callTimeout = 45 * time.Second

// callError is the JSON shape of a failed call, whether the addon refused it
// (its own code, message and data) or the editor was unreachable (code -1).
type callError struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data,omitempty"`
}

func asCallError(err error) *callError {
	var pe *protocol.Error
	if errors.As(err, &pe) {
		return &callError{Code: pe.Code, Message: pe.Message, Data: pe.Data}
	}
	return &callError{Code: -1, Message: err.Error()}
}

// call runs one editor command for a handler with Studio's timeout.
func (s *server) call(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return s.caller.Call(cctx, method, params)
}

// callInto runs one command and decodes its result into out.
func (s *server) callInto(ctx context.Context, method string, params map[string]any, out any) error {
	raw, err := s.call(ctx, method, params)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s: unexpected result: %w", method, err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// handleCall is the generic bridge for panel scripts:
// POST /api/call {"method": "...", "params": {...}} answers {"result": ...} or
// {"error": {"code", "message", "data"}}. An addon refusal is a 200 carrying
// the error (the call reached the editor); an unreachable editor is a 502.
func (s *server) handleCall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Method == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": callError{Code: -32700, Message: "body must be {\"method\": \"group.command\", \"params\": {...}}"}})
		return
	}
	if req.Params == nil {
		req.Params = map[string]any{}
	}
	start := time.Now()
	raw, err := s.call(r.Context(), req.Method, req.Params)
	ms := time.Since(start).Milliseconds()
	if err != nil {
		ce := asCallError(err)
		status := http.StatusOK
		if ce.Code == -1 {
			status = http.StatusBadGateway
		}
		writeJSON(w, status, map[string]any{"error": ce, "ms": ms})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": json.RawMessage(raw), "ms": ms})
}

// handleState reports the connection for scripts that need it at load.
func (s *server) handleState(w http.ResponseWriter, r *http.Request) {
	snap, connected, lastErr := s.read()
	push := false
	if s.bridge != nil {
		_, push, _ = s.bridge.state()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"connected": connected, "push": push, "playing": snap.Playing, "last_error": lastErr,
		"project_dir": s.opts.ProjectDir,
	})
}

// handleEvents streams Studio events as server-sent events: one
// "event: <topic>" frame per Event, plus a comment heartbeat so proxies and
// the browser notice a dead stream.
func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	ch, cancel := s.hub.subscribe()
	defer cancel()

	// Open with the current connection state, so a fresh page needs no poll.
	connected, push := false, false
	if s.bridge != nil {
		connected, push, _ = s.bridge.state()
	}
	hello, _ := json.Marshal(map[string]bool{"connected": connected, "push": push})
	fmt.Fprintf(w, "event: connection\ndata: %s\n\n", hello)
	flusher.Flush()

	beat := time.NewTicker(15 * time.Second)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-beat.C:
			fmt.Fprint(w, ": beat\n\n")
			flusher.Flush()
		case e, ok := <-ch:
			if !ok {
				return
			}
			var buf bytes.Buffer
			if json.Compact(&buf, e.Data) != nil { // one SSE data line holds no newline
				continue
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Topic, buf.Bytes())
			flusher.Flush()
		}
	}
}
