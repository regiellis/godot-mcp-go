// Package protocol defines the JSON-RPC 2.0 envelope spoken between the Go
// client and the Godot editor addon over WebSocket. See CLAUDE.md "Protocol".
package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/coder/websocket"
)

// Version is the only JSON-RPC version we speak.
const Version = "2.0"

// Request is a host -> addon call. Method is dotted: "<group>.<command>".
type Request struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      int            `json:"id"`
	Method  string         `json:"method"`
	Params  map[string]any `json:"params,omitempty"`
}

// NewRequest builds a Request with the protocol version pre-filled.
func NewRequest(id int, method string, params map[string]any) Request {
	return Request{JSONRPC: Version, ID: id, Method: method, Params: params}
}

// Response is an addon -> host reply. Exactly one of Result/Error is set.
// ID is a json.Number because Godot's JSON.stringify re-emits integer ids as
// floats ("1.0"); comparing as a Number tolerates either form.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.Number     `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// IDEquals reports whether the response id matches the given integer request
// id, accepting both "1" and "1.0" encodings.
func (r Response) IDEquals(id int) bool {
	if f, err := r.ID.Float64(); err == nil {
		return f == float64(id)
	}
	return false
}

// Error is the JSON-RPC error object. Codes mirror the addon's base_command
// (e.g. -32601 method not found, -32602 invalid params, -32000 no scene).
type Error struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// ErrBadFrame marks a message that arrived whole but is not the JSON expected.
var ErrBadFrame = errors.New("undecodable frame")

// ReadFrame reads one WebSocket text message and decodes it into v. Addons
// before json_wire.gd wrote control characters other than \t, \n and \r raw
// inside strings (Godot's JSON.stringify leaves U+0001-U+001F alone), which
// encoding/json rightly refuses; one such character in any call's params broke
// every reader of stats.snapshot and of the events/calls notification. When the
// strict decode fails, ReadFrame escapes those bytes and tries once more, so an
// older editor still answers. A read error ends the connection; a frame that
// still does not decode is returned wrapping ErrBadFrame, with the connection
// intact, so a long-lived reader can skip it.
func ReadFrame(ctx context.Context, conn *websocket.Conn, v any) error {
	_, data, err := conn.Read(ctx)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		var syntax *json.SyntaxError
		if !errors.As(err, &syntax) {
			return fmt.Errorf("%w: %w", ErrBadFrame, err)
		}
		if err2 := json.Unmarshal(EscapeControl(data), v); err2 != nil {
			return fmt.Errorf("%w: %w", ErrBadFrame, err)
		}
	}
	return nil
}

// EscapeControl rewrites raw control bytes (0x00-0x1F except tab, newline and
// carriage return) as \u00XX. A valid JSON document holds none outside strings,
// so inside a string they become the escape the encoder should have written.
func EscapeControl(data []byte) []byte {
	n := 0
	for _, b := range data {
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' {
			n++
		}
	}
	if n == 0 {
		return data
	}
	out := make([]byte, 0, len(data)+5*n)
	for _, b := range data {
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' {
			out = append(out, fmt.Sprintf(`\u%04x`, b)...)
			continue
		}
		out = append(out, b)
	}
	return out
}
