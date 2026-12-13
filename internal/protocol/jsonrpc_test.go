package protocol

import (
	"encoding/json"
	"testing"
)

func TestRequestRoundTrip(t *testing.T) {
	req := NewRequest(1, "project.info", map[string]any{"path": "res://"})
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var got Request
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.JSONRPC != Version || got.ID != 1 || got.Method != "project.info" {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}

func TestResponseError(t *testing.T) {
	raw := `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"Method not found: x"}}`
	var resp Response
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Error == nil || resp.Error.Code != -32601 {
		t.Fatalf("expected error -32601, got %+v", resp.Error)
	}
	if resp.Result != nil {
		t.Fatalf("expected nil result, got %s", resp.Result)
	}
}

func TestEscapeControlRepairsGodotStrings(t *testing.T) {
	// Godot writes char(1) and char(31) raw but escapes \t; keep real whitespace.
	raw := []byte("{\"k\":\"a\x01b\x1fc" + `\t` + "d\"}\n")
	var v map[string]string
	if err := json.Unmarshal(raw, &v); err == nil {
		t.Fatal("the raw frame should not decode: the test lost its point")
	}
	if err := json.Unmarshal(EscapeControl(raw), &v); err != nil {
		t.Fatalf("escaped frame: %v", err)
	}
	if v["k"] != "a\x01b\x1fc\td" {
		t.Fatalf("value %q", v["k"])
	}
	clean := []byte(`{"k":"plain"}`)
	if got := EscapeControl(clean); &got[0] != &clean[0] {
		t.Fatal("a clean frame must come back without a copy")
	}
}
