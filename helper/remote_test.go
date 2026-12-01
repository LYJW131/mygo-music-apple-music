package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AMDL-Web/amcore-go/amhelper"
	engine "github.com/AMDL-Web/amcore-go/player"
	"github.com/Eyevinn/mp4ff/mp4"
)

// makeTestALAC builds a short, valid unencrypted fragmented ALAC MP4 using
// Temari's plaintext packet (4096 frames per packet at 44.1 kHz).
func makeTestALAC(t *testing.T, packets int) []byte {
	t.Helper()
	pt, err := os.ReadFile(filepath.Join("cmd", "fakeapple", "testdata", "track_1720704575_s1.pt"))
	if err != nil {
		t.Fatalf("read alac packet: %v", err)
	}
	const (
		rate   = 44100
		frames = 4096
	)
	init := mp4.CreateEmptyInit()
	trak := init.AddEmptyTrack(rate, "audio", "und")
	alac := &mp4.AlacBox{
		FrameLength:   frames,
		BitDepth:      16,
		Pb:            40,
		Mb:            10,
		Kb:            14,
		NumChannels:   2,
		MaxRun:        255,
		MaxFrameBytes: uint32(len(pt)),
		SampleRate:    rate,
	}
	trak.Mdia.Minf.Stbl.Stsd.AddChild(mp4.CreateAudioSampleEntryBox("alac", 2, 16, rate, alac))

	var buf bytes.Buffer
	if err := init.Encode(&buf); err != nil {
		t.Fatal(err)
	}
	frag, err := mp4.CreateFragment(1, trak.Tkhd.TrackID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range packets {
		frag.AddFullSample(mp4.FullSample{
			Sample:     mp4.NewSample(mp4.SyncSampleFlags, frames, uint32(len(pt)), 0),
			DecodeTime: uint64(i) * frames,
			Data:       pt,
		})
	}
	if err := frag.Encode(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type rpcTestHarness struct {
	t      *testing.T
	srv    *remoteServer
	inW    *io.PipeWriter
	done   chan struct{}
	mu     sync.Mutex
	nextID int64
	waits  map[int64]chan rpcResponse
	events chan map[string]any
}

func newRPCTestHarness(t *testing.T) *rpcTestHarness {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	srv, err := newRemoteServer(outW)
	if err != nil {
		t.Fatalf("newRemoteServer: %v", err)
	}
	h := &rpcTestHarness{
		t:      t,
		srv:    srv,
		inW:    inW,
		done:   make(chan struct{}),
		waits:  map[int64]chan rpcResponse{},
		events: make(chan map[string]any, 32),
	}
	go func() {
		defer close(h.done)
		srv.Serve(inR)
		_ = outW.Close()
	}()
	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 64<<10), maxJSONLLineBytes)
		for sc.Scan() {
			raw := bytes.TrimSpace(sc.Bytes())
			if len(raw) == 0 {
				continue
			}
			var probe map[string]any
			if err := json.Unmarshal(raw, &probe); err != nil {
				continue
			}
			if _, hasEvent := probe["event"]; hasEvent {
				h.events <- probe
				continue
			}
			var resp rpcResponse
			if err := json.Unmarshal(raw, &resp); err == nil && resp.ID != nil {
				h.mu.Lock()
				ch := h.waits[*resp.ID]
				delete(h.waits, *resp.ID)
				h.mu.Unlock()
				if ch != nil {
					ch <- resp
				}
			}
		}
	}()
	t.Cleanup(func() {
		_ = inW.Close()
		<-h.done
	})
	return h
}

func (h *rpcTestHarness) call(method string, params any) rpcResponse {
	h.t.Helper()
	h.mu.Lock()
	h.nextID++
	id := h.nextID
	ch := make(chan rpcResponse, 1)
	h.waits[id] = ch
	h.mu.Unlock()

	req := map[string]any{"id": id, "method": method}
	if params != nil {
		req["params"] = params
	}
	raw, err := json.Marshal(req)
	if err != nil {
		h.t.Fatal(err)
	}
	raw = append(raw, '\n')
	if _, err := h.inW.Write(raw); err != nil {
		h.t.Fatalf("write %s: %v", method, err)
	}
	select {
	case resp := <-ch:
		return resp
	case <-time.After(15 * time.Second):
		h.t.Fatalf("timed out waiting for %s reply", method)
		return rpcResponse{}
	}
}

func mustMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("expected object, got %T (%v)", v, v)
	}
	return m
}

func TestRemotePlaybackLifecycleAndNaturalEOF(t *testing.T) {
	// 4 ALAC packets ~= 371 ms at 44.1 kHz.
	clip := makeTestALAC(t, 4)
	mediaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mp4")
		_, _ = w.Write(clip)
	}))
	defer mediaSrv.Close()

	h := newRPCTestHarness(t)

	// 1. hello
	hello := h.call("hello", nil)
	if !hello.OK {
		t.Fatalf("hello failed: %+v", hello.Error)
	}
	hm := mustMap(t, hello.Result)
	if hm["version"] != "2" || hm["httpSecret"] == "" || hm["httpPort"].(float64) <= 0 {
		t.Fatalf("unexpected hello: %+v", hm)
	}

	// 2. configure + silent volume (0%) for headless CI/dev testing.
	dataDir := t.TempDir()
	cfgRes := h.call("configure", map[string]any{
		"dataDir":         dataDir,
		"wrapperMode":     "remote",
		"audioQuality":    "lossless",
		"soundCheck":      true,
		"matchSampleRate": false,
	})
	if !cfgRes.OK {
		t.Fatalf("configure failed: %+v", cfgRes.Error)
	}
	if vol := h.call("volume", map[string]any{"percent": 0}); !vol.OK || mustMap(t, vol.Result)["volume"] != float64(0) {
		t.Fatalf("volume failed: %+v", vol)
	}

	// 3. devices + useDevice
	devRes := h.call("devices", nil)
	if !devRes.OK {
		t.Fatalf("devices failed: %+v", devRes.Error)
	}
	if useRes := h.call("useDevice", map[string]any{"deviceId": "default"}); !useRes.OK {
		t.Fatalf("useDevice failed: %+v", useRes.Error)
	}

	// 4. play t1, pause, resume, seek
	play1 := h.call("play", map[string]any{
		"trackId":    "t1",
		"generation": 1,
		"kind":       "direct",
		"url":        mediaSrv.URL + "/t1.m4a",
		"duration":   372,
	})
	if !play1.OK {
		t.Fatalf("play t1 failed: %+v", play1.Error)
	}
	p1m := mustMap(t, play1.Result)
	if p1m["trackId"] != "t1" || p1m["wasPlaying"] != false || p1m["prevTrackId"] != "" {
		t.Fatalf("play t1 unexpected: %+v", p1m)
	}
	fmtMap := mustMap(t, p1m["format"])
	if fmtMap["sampleRate"].(float64) != 44100 {
		t.Fatalf("sampleRate = %v, want 44100", fmtMap["sampleRate"])
	}

	pauseRes := h.call("pause", nil)
	if !pauseRes.OK || mustMap(t, pauseRes.Result)["wasPlaying"] != true {
		t.Fatalf("pause failed: %+v", pauseRes)
	}
	if st := mustMap(t, h.call("state", nil).Result); st["playing"] != false || st["ended"] != false {
		t.Fatalf("state after pause: %+v", st)
	}

	if res := h.call("resume", nil); !res.OK {
		t.Fatalf("resume failed: %+v", res.Error)
	}
	if seekRes := h.call("seek", map[string]any{"position": 50}); !seekRes.OK {
		t.Fatalf("seek failed: %+v", seekRes.Error)
	}

	// 5. prefetch t2, then switch directly from t1 -> t2 (must NOT emit ended for t1)
	if pf := h.call("prefetch", map[string]any{
		"trackId":  "t2",
		"kind":     "direct",
		"url":      mediaSrv.URL + "/t2.m4a",
		"duration": 372,
	}); !pf.OK {
		t.Fatalf("prefetch failed: %+v", pf.Error)
	}
	time.Sleep(60 * time.Millisecond)

	play2 := h.call("play", map[string]any{
		"trackId":    "t2",
		"generation": 2,
		"kind":       "direct",
		"url":        mediaSrv.URL + "/t2.m4a",
		"duration":   372,
	})
	if !play2.OK {
		t.Fatalf("play t2 failed: %+v", play2.Error)
	}
	p2m := mustMap(t, play2.Result)
	if p2m["prevTrackId"] != "t1" {
		t.Fatalf("prevTrackId = %v, want t1", p2m["prevTrackId"])
	}

	// 6. Wait for natural EOF push event of t2 (and verify no ended event arrived for t1).
	select {
	case ev := <-h.events:
		if ev["event"] != "ended" || ev["trackId"] != "t2" {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for natural EOF ended event for t2")
	}

	st := mustMap(t, h.call("state", nil).Result)
	if st["ended"] != true || st["playing"] != false || st["trackId"] != "t2" {
		t.Fatalf("state after natural EOF: %+v", st)
	}

	// 7. shutdown
	if sd := h.call("shutdown", nil); !sd.OK {
		t.Fatalf("shutdown failed: %+v", sd.Error)
	}
}

// A song the cache kept plays without resolving it again: no webPlayback,
// license server or wrapper is asked, and a local wrapper VM is not woken.
func TestCachedSongSkipsResolutionAndWrapper(t *testing.T) {
	clip := makeTestALAC(t, 4)
	mediaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mp4")
		_, _ = w.Write(clip)
	}))
	defer mediaSrv.Close()

	h := newRPCTestHarness(t)
	dataDir := t.TempDir()
	cfgRes := h.call("configure", map[string]any{
		"dataDir":         dataDir,
		"wrapperMode":     "local",
		"audioQuality":    "lossless",
		"soundCheck":      false,
		"matchSampleRate": false,
		"songCacheMB":     512,
	})
	if !cfgRes.OK {
		t.Fatalf("configure failed: %+v", cfgRes.Error)
	}
	if vol := h.call("volume", map[string]any{"percent": 0}); !vol.OK {
		t.Fatalf("volume failed: %+v", vol.Error)
	}
	play1 := h.call("play", map[string]any{
		"trackId":    "cached-song",
		"generation": 1,
		"kind":       "direct",
		"url":        mediaSrv.URL + "/song.m4a",
		"duration":   372,
	})
	if !play1.OK {
		t.Fatalf("first play failed: %+v", play1.Error)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		metas, _ := filepath.Glob(filepath.Join(dataDir, "songs", "*.json"))
		if len(metas) != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first download was not kept in the song cache")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// With no resolver at all, only a cache hit can play the production kind.
	h.srv.cfgMu.Lock()
	h.srv.resolver = nil
	h.srv.cfgMu.Unlock()
	play2 := h.call("play", map[string]any{
		"trackId":    "cached-song",
		"generation": 2,
		"kind":       "catalog",
		"duration":   372,
	})
	if !play2.OK {
		t.Fatalf("cache hit did not play without resolution: %+v", play2.Error)
	}
	if got := mustMap(t, play2.Result)["trackId"]; got != "cached-song" {
		t.Fatalf("cache-hit play result %+v", play2.Result)
	}
}

func TestRemoteWrapperLogin2FAAndCoverProxy(t *testing.T) {
	var (
		mu       sync.Mutex
		loggedIn bool
	)
	fakeWrapper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-wrapper-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/status":
			mu.Lock()
			ok := loggedIn
			mu.Unlock()
			accts := []map[string]any{}
			regions := []string{}
			if ok {
				accts = append(accts, map[string]any{"id": "11111111-1111-1111-1111-111111111111", "name": "user@example.com", "region": "jp", "ready": true})
				regions = append(regions, "jp")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"msg":  "SUCCESS",
				"data": map[string]any{"ready": ok, "regions": regions, "instances": accts},
			})
		case "/login":
			var body struct {
				Username string `json:"username"`
				Password string `json:"password"`
				Code     string `json:"code"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Code == "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 2,
					"msg":  "2fa code require",
					"data": map[string]any{"loginId": "11111111-1111-1111-1111-111111111111"},
				})
				return
			}
			if body.Code != "123456" {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": -1, "msg": "wrong 2fa code"})
				return
			}
			mu.Lock()
			loggedIn = true
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"msg":  "SUCCESS",
				"data": map[string]any{"loginId": "11111111-1111-1111-1111-111111111111"},
			})
		case "/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"msg":  "SUCCESS",
				"data": map[string]any{
					"token":   "fake-media-user-token",
					"region":  "jp",
					"account": "11111111-1111-1111-1111-111111111111",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer fakeWrapper.Close()

	var gotCookie string
	coverSrc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCookie = r.Header.Get("Cookie")
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("\xff\xd8\xff\xe0test-jpeg-bytes"))
	}))
	defer coverSrc.Close()

	h := newRPCTestHarness(t)
	cfgRes := h.call("configure", map[string]any{
		"dataDir":     t.TempDir(),
		"wrapperMode": "remote",
		"wrapperUrl":  fakeWrapper.URL,
		"wrapperKey":  "test-wrapper-key",
	})
	if !cfgRes.OK {
		t.Fatalf("configure failed: %+v", cfgRes.Error)
	}

	// Check wrapperStatus + wake
	stRes := h.call("wrapperStatus", nil)
	if !stRes.OK || mustMap(t, stRes.Result)["mode"] != "remote" {
		t.Fatalf("wrapperStatus: %+v", stRes)
	}
	if wk := h.call("wake", nil); !wk.OK {
		t.Fatalf("wake failed: %+v", wk.Error)
	}

	// Start 2FA login UI session
	startRes := h.call("wrapperLoginStart", nil)
	if !startRes.OK {
		t.Fatalf("wrapperLoginStart failed: %+v", startRes.Error)
	}
	sm := mustMap(t, startRes.Result)
	loginURL := sm["loginUrl"].(string)
	sessionID := sm["sessionId"].(string)

	// Start wrapperLoginWait concurrently while simulating browser form submission.
	waitCh := make(chan rpcResponse, 1)
	go func() {
		waitCh <- h.call("wrapperLoginWait", map[string]any{"sessionId": sessionID, "timeoutMs": 10000})
	}()

	// GET login HTML page and extract CSRF token + submit URL.
	pageResp, err := http.Get(loginURL)
	if err != nil {
		t.Fatalf("GET login page: %v", err)
	}
	pageBytes, _ := io.ReadAll(pageResp.Body)
	_ = pageResp.Body.Close()
	if pageResp.StatusCode != http.StatusOK {
		t.Fatalf("login page status = %d", pageResp.StatusCode)
	}
	csrfMatch := regexp.MustCompile(`const csrf = "([0-9a-f]+)"`).FindSubmatch(pageBytes)
	submitMatch := regexp.MustCompile(`const submitUrl = "([^"]+)"`).FindSubmatch(pageBytes)
	if csrfMatch == nil || submitMatch == nil {
		t.Fatalf("failed to parse csrf/submitUrl from login page")
	}
	csrf := string(csrfMatch[1])
	submitURL := strings.Split(loginURL, "/")[0] + "//" + strings.Split(loginURL, "/")[2] + string(submitMatch[1])

	// Bad CSRF must be rejected with 403.
	badBody, _ := json.Marshal(map[string]string{
		"sessionId": sessionID, "csrf": "wrong", "username": "u@example.com", "password": "pw",
	})
	badResp, err := http.Post(submitURL, "application/json", bytes.NewReader(badBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad CSRF status = %d, want 403", badResp.StatusCode)
	}

	// Step 1: Apple ID + password -> prompts 2FA.
	step1Body, _ := json.Marshal(map[string]string{
		"sessionId": sessionID, "csrf": csrf, "username": "u@example.com", "password": "pw",
	})
	r1, err := http.Post(submitURL, "application/json", bytes.NewReader(step1Body))
	if err != nil {
		t.Fatal(err)
	}
	var m1 map[string]any
	_ = json.NewDecoder(r1.Body).Decode(&m1)
	_ = r1.Body.Close()
	if m1["status"] != "2fa" {
		t.Fatalf("step1 status = %v, want 2fa", m1)
	}

	// Step 2: submit 6-digit 2FA code -> ok + unblocks wrapperLoginWait!
	step2Body, _ := json.Marshal(map[string]string{
		"sessionId": sessionID, "csrf": csrf, "username": "u@example.com", "password": "pw", "code": "123456",
	})
	r2, err := http.Post(submitURL, "application/json", bytes.NewReader(step2Body))
	if err != nil {
		t.Fatal(err)
	}
	var m2 map[string]any
	_ = json.NewDecoder(r2.Body).Decode(&m2)
	_ = r2.Body.Close()
	if m2["status"] != "ok" {
		t.Fatalf("step2 status = %v, want ok", m2)
	}

	waitRes := <-waitCh
	if !waitRes.OK {
		t.Fatalf("wrapperLoginWait failed: %+v", waitRes.Error)
	}
	wm := mustMap(t, waitRes.Result)
	if wm["signedIn"] != true || wm["token"] != "fake-media-user-token" || wm["region"] != "jp" {
		t.Fatalf("unexpected wait result: %+v", wm)
	}

	// Check accounts + token RPCs
	accRes := h.call("accounts", nil)
	if !accRes.OK {
		t.Fatalf("accounts failed: %+v", accRes.Error)
	}
	tokRes := h.call("token", map[string]any{"account": "11111111-1111-1111-1111-111111111111"})
	if !tokRes.OK || mustMap(t, tokRes.Result)["token"] != "fake-media-user-token" {
		t.Fatalf("token RPC failed: %+v", tokRes)
	}

	// Cover RPC + loopback GET + path traversal rejection
	covRes := h.call("cover", map[string]any{
		"name":    "pl-cover.jpg",
		"url":     coverSrc.URL + "/c.jpg",
		"cookies": "media-user-token=abc",
	})
	if !covRes.OK {
		t.Fatalf("cover failed: %+v", covRes.Error)
	}
	if gotCookie != "media-user-token=abc" {
		t.Fatalf("cover cookie = %q", gotCookie)
	}
	covURL := mustMap(t, covRes.Result)["url"].(string)
	cResp, err := http.Get(covURL)
	if err != nil {
		t.Fatal(err)
	}
	cData, _ := io.ReadAll(cResp.Body)
	_ = cResp.Body.Close()
	if cResp.StatusCode != http.StatusOK || !bytes.Contains(cData, []byte("test-jpeg-bytes")) {
		t.Fatalf("GET cover = %d %q", cResp.StatusCode, cData)
	}
	if badCov := h.call("cover", map[string]any{"name": "../evil.jpg", "url": coverSrc.URL}); badCov.OK {
		t.Fatalf("expected path traversal rejection, got %+v", badCov)
	}

	// coverRegister RPC + on-demand loopback GET (fetches lazily and caches on disk)
	regRes := h.call("coverRegister", map[string]any{
		"items": []map[string]any{
			{"name": "lazy-cover.jpg", "url": coverSrc.URL + "/lazy.jpg", "cookies": "media-user-token=lazy"},
		},
	})
	if !regRes.OK {
		t.Fatalf("coverRegister failed: %+v", regRes.Error)
	}
	baseURL := mustMap(t, regRes.Result)["baseUrl"].(string)
	lazyResp, err := http.Get(baseURL + "lazy-cover.jpg")
	if err != nil {
		t.Fatal(err)
	}
	lazyData, _ := io.ReadAll(lazyResp.Body)
	_ = lazyResp.Body.Close()
	if lazyResp.StatusCode != http.StatusOK || !bytes.Contains(lazyData, []byte("test-jpeg-bytes")) {
		t.Fatalf("GET lazy cover = %d %q", lazyResp.StatusCode, lazyData)
	}
	if gotCookie != "media-user-token=lazy" {
		t.Fatalf("lazy cover cookie = %q", gotCookie)
	}
}

func TestUnreachableRemoteWrapperIsSetupError(t *testing.T) {
	h := newRPCTestHarness(t)
	cfgRes := h.call("configure", map[string]any{
		"dataDir":         t.TempDir(),
		"wrapperMode":     "remote",
		"wrapperUrl":      "http://127.0.0.1:1",
		"manualUserToken": true,
	})
	if !cfgRes.OK {
		t.Fatalf("configure failed: %+v", cfgRes.Error)
	}
	if !h.srv.manualUserToken {
		t.Fatal("configure did not keep manualUserToken")
	}
	res := h.call("token", nil)
	if res.OK {
		t.Fatalf("token unexpectedly succeeded: %+v", res.Result)
	}
	if res.Error.Code != "setup" || !strings.Contains(res.Error.Message, "can't reach the wrapper") {
		t.Fatalf("unreachable remote wrapper error = %+v", res.Error)
	}
	if got := h.srv.wrapper.Mode(); got != "remote" {
		t.Fatalf("wrapper mode fell back to %q, want remote", got)
	}
}

func TestSoundCheckGain(t *testing.T) {
	if g := engine.SoundCheckGain(&amhelper.Loudness{LKFS: -10, Peak: 0.8}, false); g != 1 {
		t.Fatalf("disabled gain = %v, want 1", g)
	}
	// -10 LKFS -> -6 dB (~0.501)
	if g := engine.SoundCheckGain(&amhelper.Loudness{LKFS: -10, Peak: 0.8}, true); math.Abs(g-math.Pow(10, -6.0/20)) > 1e-6 {
		t.Fatalf("loud track gain = %v", g)
	}
	// -22 LKFS (+6 dB = 1.995x) clamped by peak 0.9 -> 1/0.9 (~1.111)
	if g := engine.SoundCheckGain(&amhelper.Loudness{LKFS: -22, Peak: 0.9}, true); math.Abs(g-1.0/0.9) > 1e-6 {
		t.Fatalf("peak-limited gain = %v, want %v", g, 1.0/0.9)
	}
}
