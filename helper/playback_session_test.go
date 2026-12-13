package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/playback"
)

// A manual token or storefront change retires all streams and both cache namespaces.
func TestPlaybackSessionIsolation(t *testing.T) {
	h := newRPCTestHarness(t)
	dir := t.TempDir()
	open := func(token, region string) *accountPlayback {
		t.Helper()
		if r := h.call("configure", map[string]any{"authMode": "mut", "userToken": token, "dataDir": dir, "storefront": region}); !r.OK {
			t.Fatal(r.Error)
		}
		m, err := h.srv.playbackSession()
		if err != nil {
			t.Fatal(err)
		}
		if m.mut == nil || strings.Contains(m.mut.cachePath, token) || strings.Contains(m.session.Scope().AccountID, token) {
			t.Fatal("unscoped manual cache")
		}
		return m
	}
	first := open("first-user-token", "jp")
	if got := open("first-user-token", "jp"); got != first {
		t.Fatal("same session discarded")
	}
	oldURL := "http://" + amhelper.InProcessHost + first.mut.prefix + "123.m4a"
	first.mut.mu.Lock()
	first.mut.tracks["123"] = mutAACEntry{Seconds: 42}
	first.mut.mu.Unlock()
	other := open("second-user-token", "jp")
	if first.mut.cachePath == other.mut.cachePath || first.session.Scope().Key() == other.session.Scope().Key() || len(other.mut.tracks) != 0 {
		t.Fatal("account reused media")
	}
	if first.ctx.Err() == nil {
		t.Fatal("old downloads still active")
	}
	if _, err := first.session.Resolve(t.Context(), playback.Request{ID: "123"}); !errors.Is(err, amsdk.ErrClosed) {
		t.Fatalf("retired session returned %v", err)
	}
	res, err := h.srv.streamHTTPCli.Get(oldURL)
	if err != nil {
		t.Fatal("retired URL did not reach the private host")
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("old route returned %d", res.StatusCode)
	}
	region := open("second-user-token", "us")
	if other.mut.cachePath == region.mut.cachePath || other.session.Scope().Key() == region.session.Scope().Key() {
		t.Fatal("storefront reused media")
	}
	guard, _ := h.srv.guardLogin(nil)
	if r := h.call("signOut", nil); !r.OK {
		t.Fatal(r.Error)
	}
	if h.srv.changeLogin("late-token", "jp", "late", guard) || h.srv.currentUserToken() != "" || h.srv.media.Load() != nil {
		t.Fatal("a delayed login or refresh undid sign-out")
	}
}

// A blocked header belongs to the originating account and cannot activate after a switch.
func TestAccountSwitchCancelsSlowPlay(t *testing.T) {
	h := newRPCTestHarness(t)
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()
	dir := t.TempDir()
	configure := func(token string) {
		if r := h.call("configure", map[string]any{"authMode": "mut", "dataDir": dir, "userToken": token}); !r.OK {
			t.Fatal(r.Error)
		}
	}
	configure("first")
	done := make(chan rpcResponse, 1)
	go func() { done <- h.call("play", map[string]any{"kind": "direct", "trackId": "song", "url": srv.URL}) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request never started")
	}
	configure("second")
	select {
	case r := <-done:
		if r.OK || h.srv.engine.State().TrackID != "" {
			t.Fatal("stale audio activated")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("old request did not stop")
	}
}

// The fixed 256 kbps path must reject incompatible requests before touching the network.
func TestMUTStrictRejectsBeforeResolution(t *testing.T) {
	h := newRPCTestHarness(t)
	for _, policy := range []playback.QualityPolicy{{Mode: playback.Strict}, {MaxBitRate: 64000}} {
		if r := h.call("configure", map[string]any{"dataDir": t.TempDir(), "authMode": "mut", "userToken": "test-mut", "qualityPolicy": policy}); !r.OK {
			t.Fatal(r.Error)
		}
		for _, method := range []string{"resolve", "play", "prefetch"} {
			r := h.call(method, map[string]any{"trackId": "123456", "quality": "hires", "kind": "catalog"})
			if r.OK || r.Error == nil || r.Error.Code != "unavailable" {
				t.Errorf("%s: %v", method, r.Error)
			}
		}
	}
}

// Unrelated configuration changes preserve the active download and do not ask for a new account.
func TestPlaybackSessionSurvivesPreferenceChange(t *testing.T) {
	s, err := newRemoteServer(io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// A session can serve cached media even when the app never asks for native credentials.
	m, err := s.playbackSession()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.handleConfigure([]byte("{\"soundCheck\":true}")); err != nil {
		t.Fatal(err)
	}
	if m.ctx.Err() != nil || m != s.media.Load() || s.nativeMgr != nil {
		t.Fatal("changing preferences reset the login")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.session.Resolve(ctx, playback.Request{ID: "123"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled stream returned %v", err)
	}
}

// A closed or replaced native session is unusable even if the owner stays the same.
func TestPlaybackRebindsAnUnchangedIdentity(t *testing.T) {
	h := newRPCTestHarness(t)
	s := h.srv
	if r := h.call("configure", map[string]any{"authMode": "mut", "dataDir": t.TempDir(), "userToken": "test-token", "storefront": "jp"}); !r.OK {
		t.Fatal(r.Error)
	}
	first, err := s.playbackSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := first.session.Close(); err != nil {
		t.Fatal(err)
	}
	if s.currentPlayback(streamParams{media: first}) {
		t.Fatal("stale download could activate")
	}
	second, err := s.playbackSession()
	if err != nil {
		t.Fatal(err)
	}
	if first == second || first.ctx.Err() == nil || !second.session.Ready() {
		t.Fatal("reused stale session")
	}
	if err := second.session.Close(); err != nil {
		t.Fatal(err)
	}
	guard, _ := s.guardLogin(nil)
	if !s.changeLogin("test-token", "jp", "", guard) || s.media.Load() != nil || second.ctx.Err() == nil {
		t.Fatal("login retained stale playback")
	}
}
