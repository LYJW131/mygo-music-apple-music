package main

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A scheduled overlap replaces the first natural end and keeps the second one.
func TestRemoteHandoffEvents(t *testing.T) {
	h := newRPCTestHarness(t)
	if r := h.call("configure", map[string]any{"dataDir": t.TempDir(), "songCacheMB": -1, "listeningHistory": false}); !r.OK {
		t.Fatal(r.Error)
	}
	h.call("volume", map[string]any{"percent": 0})
	audio := makeTestALAC(t, 6)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(audio) }))
	defer srv.Close()
	play := h.call("play", map[string]any{"kind": "direct", "trackId": "a", "url": srv.URL, "generation": 5})
	if !play.OK {
		t.Fatal(play.Error)
	}
	activation := mustMap(t, play.Result)["activation"].(float64)
	params := map[string]any{"kind": "direct", "trackId": "b", "url": srv.URL, "generation": 5,
		"join": map[string]any{"after": activation, "overlapMs": 100}}
	if r := h.call("prefetch", params); !r.OK {
		t.Fatal(r.Error)
	}
	params["join"] = map[string]any{"after": activation + 77, "overlapMs": 100}
	if r := h.call("prefetch", params); r.OK {
		t.Fatal("stale prefetch displaced next song")
	}
	next := func() map[string]any {
		t.Helper()
		select {
		case m := <-h.events:
			return m
		case <-time.After(4 * time.Second):
			t.Fatal("no event")
		}
		return nil
	}
	event := next()
	if event["event"] != "transitioned" || event["trackId"] != "b" || event["after"] != activation || event["activation"] != activation+1 || event["overlapMs"] != float64(100) {
		t.Fatalf("handoff: %+v", event)
	}
	event = next()
	if event["event"] != "ended" || event["trackId"] != "b" || event["activation"] != activation+1 {
		t.Fatalf("end: %+v", event)
	}
}

// Interrupted playback must keep the host on the same song and omit the signed URL.
func TestRemoteInterruptionPreservesState(t *testing.T) {
	h := newRPCTestHarness(t)
	if r := h.call("configure", map[string]any{"dataDir": t.TempDir(), "songCacheMB": -1, "listeningHistory": false}); !r.OK {
		t.Fatal(r.Error)
	}
	h.call("volume", map[string]any{"percent": 0})
	audio := makeTestALAC(t, 7)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(audio)*2))
		_, _ = w.Write(audio)
	}))
	defer srv.Close()
	play := h.call("play", map[string]any{"kind": "direct", "trackId": "broken", "url": srv.URL + "?secret=never", "generation": 1})
	if !play.OK {
		t.Fatal(play.Error)
	}
	token := mustMap(t, play.Result)["activation"]
	select {
	case ev := <-h.events:
		if strings.Contains(ev["message"].(string), "never") || ev["event"] != "error" || ev["activation"] != token || ev["trackId"] != "broken" || ev["code"] != "network" || ev["position"].(float64) <= 0 {
			t.Fatalf("error %+v", ev)
		}
		state := mustMap(t, h.call("state", nil).Result)
		if state["playing"] != false || state["failed"] != true || state["ended"] != false || state["activation"] != token || state["trackId"] != "broken" {
			t.Fatalf("state %+v", state)
		}
		if r := h.call("resume", nil); r.OK {
			t.Fatal("resumed broken stream")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no failure event")
	}
}
