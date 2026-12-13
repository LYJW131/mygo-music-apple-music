package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Device selection reports real errors, leaving the selected endpoint unchanged.
func TestOutputSelectionRollsBack(t *testing.T) {
	h := newRPCTestHarness(t)
	r := h.call("devices", nil)
	if !r.OK {
		t.Fatal(r.Error)
	}
	devices := mustMap(t, r.Result)["devices"].([]any)
	var active string
	for _, dev := range devices {
		d := mustMap(t, dev)
		if d["active"] == true {
			if active != "" {
				t.Fatal("multiple active routes")
			}
			active = d["id"].(string)
		}
	}
	if active == "" {
		t.Fatal("missing current route")
	}
	if r := h.call("useDevice", map[string]any{"deviceId": "unsupported:nonexistent"}); r.OK {
		t.Fatal("accepted unknown device")
	}
	if got := mustMap(t, h.call("state", nil).Result)["device"]; got != active {
		t.Fatalf("changed route to %s", got)
	}
	if r := h.call("useDevice", map[string]any{"deviceId": "default", "bitPerfect": true}); r.OK || r.Error.Code != "unsupported" {
		t.Fatal("silently accepted shared output")
	}
}

// Signal-path diagnostics show verified decoder properties and never expose signed media URLs.
func TestSignalPathAndEqualizer(t *testing.T) {
	b := makeTestALAC(t, 18)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(b) }))
	defer srv.Close()
	h := newRPCTestHarness(t)
	cfg := map[string]any{"dataDir": t.TempDir(), "equalizer": map[string]any{"preampDb": -3}, "listeningHistory": false}
	if r := h.call("configure", cfg); !r.OK {
		t.Fatal(r.Error)
	}
	h.call("volume", map[string]any{"percent": 0})
	if r := h.call("play", map[string]any{"kind": "direct", "url": srv.URL + "/private.m4a?signature=temp", "trackId": "local", "quality": "lossless"}); !r.OK {
		t.Fatal(r.Error)
	}
	path := mustMap(t, h.call("signalPath", nil).Result)
	data, _ := json.Marshal(path)
	if strings.Contains(string(data), "private") || strings.Contains(string(data), "signature") || path["verified"] != true || path["dsp"] != true || path["bitPerfect"] != false || mustMap(t, path["decoded"])["codec"] != "alac" {
		t.Fatal("unexpected or private path data")
	}
	cfg["equalizer"] = map[string]any{"preampDb": 200}
	if r := h.call("configure", cfg); r.OK {
		t.Fatal("out of range preamp accepted")
	}
	if mustMap(t, h.call("signalPath", nil).Result)["dsp"] != true {
		t.Fatal("failed EQ change discarded previous config")
	}
}
