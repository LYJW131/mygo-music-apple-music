package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eyevinn/mp4ff/mp4"
	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/amhelper"
	engine "github.com/SyngUp/amcore-hiro-go/player"
)

// makeTestALAC builds a short, valid unencrypted fragmented ALAC MP4 using
// the plaintext ALAC packet (4096 frames per packet at 44.1 kHz).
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

type fakeNativeAuth struct {
	mu       sync.Mutex
	loggedIn bool
	tokenErr error
}

func (f *fakeNativeAuth) StartLogin(_ context.Context, username, password string) (amcore.LoginResult, error) {
	if username == "limit@example.com" {
		return amcore.LoginResult{}, amcore.ErrDeviceLimitReached
	}
	return amcore.LoginResult{
		Status:  amcore.LoginStatusNeedsTwoStep,
		LoginID: amcore.AccountID(username),
	}, nil
}

func (f *fakeNativeAuth) SubmitTwoFactor(_ context.Context, loginID, code string) (amcore.LoginResult, error) {
	if code != "123456" {
		return amcore.LoginResult{}, amcore.ErrInvalidTwoStepCode
	}
	f.mu.Lock()
	f.loggedIn = true
	f.mu.Unlock()
	return amcore.LoginResult{
		Status:  amcore.LoginStatusLoggedIn,
		LoginID: loginID,
		Account: &amcore.AccountInfo{ID: loginID, Name: "u@example.com", Region: "jp", Ready: true},
	}, nil
}

func (f *fakeNativeAuth) MediaUserToken(_ context.Context, selector string, _ bool) (amcore.Token, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tokenErr != nil {
		return amcore.Token{}, f.tokenErr
	}
	if !f.loggedIn {
		return amcore.Token{}, amcore.ErrNoAccount
	}
	return amcore.Token{
		MusicToken:    "fake-media-user-token",
		Region:        "jp",
		AccountID:     firstNonEmpty(selector, "acct-1"),
		AccountName:   "u@example.com",
		RefreshedAt:   time.Now(),
		NextRefreshAt: time.Now().Add(30 * time.Minute),
	}, nil
}

func (f *fakeNativeAuth) SetDefault(string) error { return nil }

func TestRemotePlaybackLifecycleAndNaturalEOF(t *testing.T) {
	// 4 ALAC packets ~= 371 ms at 44.1 kHz.
	clip := makeTestALAC(t, 4)
	mediaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mp4")
		_, _ = w.Write(clip)
	}))
	defer mediaSrv.Close()

	h := newRPCTestHarness(t)

	// 1. hello (zero loopback listener bound on startup)
	hello := h.call("hello", nil)
	if !hello.OK {
		t.Fatalf("hello failed: %+v", hello.Error)
	}
	hm := mustMap(t, hello.Result)
	if hm["version"] != "2" || hm["nativeSupported"] != true {
		t.Fatalf("unexpected hello: %+v", hm)
	}
	if h.srv.coverSrv != nil {
		t.Fatal("cover loopback server should remain closed until needed")
	}

	// 2. configure + silent volume (0%) for headless CI/dev testing.
	dataDir := t.TempDir()
	cfgRes := h.call("configure", map[string]any{
		"dataDir":         dataDir,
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

	// Verify in-process amhelper binds zero TCP ports.
	media, err := h.srv.playbackSession()
	if err != nil {
		t.Fatalf("playbackSession: %v", err)
	}
	if !strings.HasPrefix(media.session.BaseURL(), "http://"+amhelper.InProcessHost+"/") {
		t.Fatal("expected a private, portless amhelper URL")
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

// A song the cache kept plays without resolving it again.
func TestCachedSongSkipsResolution(t *testing.T) {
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
	if err := h.srv.media.Load().session.Close(); err != nil {
		t.Fatal(err)
	}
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

type rewriteTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt *rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	clone.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

func makeTestCoverPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 96, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestNativeLogin2FAErrorClassificationAndCoverProxy(t *testing.T) {
	pngBytes := makeTestCoverPNG(t, 800, 800)
	coverSrc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer coverSrc.Close()

	h := newRPCTestHarness(t)
	targetURL, _ := url.Parse(coverSrc.URL)
	h.srv.httpCli.Transport = &rewriteTransport{target: targetURL, base: coverSrc.Client().Transport}
	auth := &fakeNativeAuth{}
	h.srv.testAuth = auth

	cfgRes := h.call("configure", map[string]any{
		"dataDir": t.TempDir(),
	})
	if !cfgRes.OK {
		t.Fatalf("configure failed: %+v", cfgRes.Error)
	}

	// nativeStatus reports native mode.
	stRes := h.call("nativeStatus", nil)
	if !stRes.OK || mustMap(t, stRes.Result)["mode"] != "native" {
		t.Fatalf("nativeStatus: %+v", stRes)
	}

	// Start 2FA login session.
	startRes := h.call("nativeLoginStart", nil)
	if !startRes.OK {
		t.Fatalf("nativeLoginStart failed: %+v", startRes.Error)
	}
	sm := mustMap(t, startRes.Result)
	loginURL := sm["loginUrl"].(string)
	sessionID := sm["sessionId"].(string)

	waitCh := make(chan rpcResponse, 1)
	go func() {
		waitCh <- h.call("nativeLoginWait", map[string]any{"sessionId": sessionID, "timeoutMs": 10000})
	}()

	// Fetch session info metadata as signin_window.go does.
	info, err := fetchSignInInfo(context.Background(), loginURL)
	if err != nil {
		t.Fatalf("fetchSignInInfo: %v", err)
	}
	if info.SessionID != sessionID || info.CSRF == "" || info.SubmitURL == "" {
		t.Fatalf("unexpected info: %+v", info)
	}

	// Bad CSRF must be rejected with 403.
	badBody, _ := json.Marshal(map[string]string{
		"sessionId": sessionID, "csrf": "wrong", "username": "u@example.com", "password": "pw",
	})
	badResp, err := http.Post(info.SubmitURL, "application/json", bytes.NewReader(badBody))
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad CSRF status = %d, want 403", badResp.StatusCode)
	}

	// 3058 device limit error surfaces friendly guidance.
	limBody, _ := json.Marshal(map[string]string{
		"sessionId": sessionID, "csrf": info.CSRF, "username": "limit@example.com", "password": "pw",
	})
	rLim, err := http.Post(info.SubmitURL, "application/json", bytes.NewReader(limBody))
	if err != nil {
		t.Fatal(err)
	}
	var mLim map[string]any
	_ = json.NewDecoder(rLim.Body).Decode(&mLim)
	_ = rLim.Body.Close()
	if mLim["status"] != "error" || !strings.Contains(fmt.Sprint(mLim["message"]), "3058") {
		t.Fatalf("3058 reply = %+v", mLim)
	}

	// Step 1: Apple ID + password -> prompts 2FA.
	step1Body, _ := json.Marshal(map[string]string{
		"sessionId": sessionID, "csrf": info.CSRF, "username": "u@example.com", "password": "pw",
	})
	r1, err := http.Post(info.SubmitURL, "application/json", bytes.NewReader(step1Body))
	if err != nil {
		t.Fatal(err)
	}
	var m1 map[string]any
	_ = json.NewDecoder(r1.Body).Decode(&m1)
	_ = r1.Body.Close()
	if m1["status"] != "2fa" {
		t.Fatalf("step1 status = %v, want 2fa", m1)
	}

	// Step 2: wrong 2FA code -> error.
	badCodeBody, _ := json.Marshal(map[string]string{
		"sessionId": sessionID, "csrf": info.CSRF, "username": "u@example.com", "password": "pw", "code": "000000",
	})
	rBad, err := http.Post(info.SubmitURL, "application/json", bytes.NewReader(badCodeBody))
	if err != nil {
		t.Fatal(err)
	}
	var mBad map[string]any
	_ = json.NewDecoder(rBad.Body).Decode(&mBad)
	_ = rBad.Body.Close()
	if mBad["status"] != "error" {
		t.Fatalf("wrong 2fa status = %v, want error", mBad)
	}

	// Step 3: valid 6-digit 2FA code -> ok + unblocks nativeLoginWait.
	step2Body, _ := json.Marshal(map[string]string{
		"sessionId": sessionID, "csrf": info.CSRF, "username": "u@example.com", "password": "pw", "code": "123456",
	})
	r2, err := http.Post(info.SubmitURL, "application/json", bytes.NewReader(step2Body))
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
		t.Fatalf("nativeLoginWait failed: %+v", waitRes.Error)
	}
	wm := mustMap(t, waitRes.Result)
	if wm["signedIn"] != true || wm["token"] != "fake-media-user-token" || wm["region"] != "jp" {
		t.Fatalf("unexpected wait result: %+v", wm)
	}

	// token RPC returns the signed-in token.
	tokRes := h.call("token", nil)
	if !tokRes.OK || mustMap(t, tokRes.Result)["token"] != "fake-media-user-token" {
		t.Fatalf("token RPC failed: %+v", tokRes)
	}

	// Session expiry maps to signIn error code; 3058 maps to setup.
	auth.mu.Lock()
	auth.tokenErr = amcore.ErrSessionExpired
	auth.mu.Unlock()
	expRes := h.call("token", map[string]any{"refresh": true})
	if expRes.OK || expRes.Error == nil || expRes.Error.Code != "signIn" {
		t.Fatalf("expected signIn error on ErrSessionExpired, got %+v", expRes)
	}

	auth.mu.Lock()
	auth.tokenErr = amcore.ErrDeviceLimitReached
	auth.mu.Unlock()
	devLimRes := h.call("token", map[string]any{"refresh": true})
	if devLimRes.OK || devLimRes.Error == nil || devLimRes.Error.Code != "setup" || !strings.Contains(devLimRes.Error.Message, "3058") {
		t.Fatalf("expected setup 3058 error on ErrDeviceLimitReached, got %+v", devLimRes)
	}

	// signOut succeeds and clears active token.
	if so := h.call("signOut", nil); !so.OK {
		t.Fatalf("signOut failed: %+v", so.Error)
	}

	// Cover RPC lazily starts loopback cover server, downscales to 600px JPEG,
	// enforces Apple blobstore SSRF whitelist, and rejects path traversal.
	const (
		blobUUID1 = "5194ccf7-8d6a-655b-b9e2-00ef5180ed89"
		blobUUID2 = "aaaaaaaa-1111-2222-3333-444444444444"
	)
	blobURL1 := "https://store-030.blobstore.apple.com/sq/51/94/cc/" + blobUUID1 + "/image?sig=1"
	blobURL2 := "https://store-031.blobstore.apple.com/sq/aa/bb/cc/" + blobUUID2 + "/image?sig=2"

	covRes := h.call("cover", map[string]any{
		"name": "cover-" + blobUUID1 + ".jpg",
		"url":  blobURL1,
	})
	if !covRes.OK {
		t.Fatalf("cover failed: %+v", covRes.Error)
	}
	covURL := mustMap(t, covRes.Result)["url"].(string)
	cResp, err := http.Get(covURL)
	if err != nil {
		t.Fatal(err)
	}
	img1, err := jpeg.Decode(cResp.Body)
	_ = cResp.Body.Close()
	if cResp.StatusCode != http.StatusOK || err != nil || img1.Bounds().Dx() != 600 || img1.Bounds().Dy() != 600 {
		t.Fatalf("GET cover = status %d err=%v bounds=%v, want 600x600 JPEG", cResp.StatusCode, err, img1)
	}
	if badCov := h.call("cover", map[string]any{"name": "../evil.jpg", "url": blobURL1}); badCov.OK {
		t.Fatalf("expected path traversal rejection, got %+v", badCov)
	}
	if ssrfCov := h.call("cover", map[string]any{"name": "ssrf.jpg", "url": "https://evil.example.com/pic.jpg"}); ssrfCov.OK {
		t.Fatalf("expected SSRF whitelist rejection, got %+v", ssrfCov)
	}

	// coverRegister RPC + lazy on-demand GET.
	regRes := h.call("coverRegister", map[string]any{
		"items": []map[string]any{
			{"name": "cover-" + blobUUID2 + ".jpg", "url": blobURL2},
		},
	})
	if !regRes.OK {
		t.Fatalf("coverRegister failed: %+v", regRes.Error)
	}
	baseURL := mustMap(t, regRes.Result)["baseUrl"].(string)
	lazyResp, err := http.Get(baseURL + "cover-" + blobUUID2 + ".jpg")
	if err != nil {
		t.Fatal(err)
	}
	img2, err := jpeg.Decode(lazyResp.Body)
	_ = lazyResp.Body.Close()
	if lazyResp.StatusCode != http.StatusOK || err != nil || img2.Bounds().Dx() != 600 || img2.Bounds().Dy() != 600 {
		t.Fatalf("GET lazy cover = status %d err=%v, want 600x600 JPEG", lazyResp.StatusCode, err)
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

func TestRadioAvoidsSongTierAndPrefetch(t *testing.T) {
	s := &remoteServer{audioQuality: "hires"}
	for _, p := range []streamParams{{TrackID: "ra.978194965", Quality: "hires"}, {Kind: "radio", TrackID: "978194965"}} {
		if got := s.resolvePlayQuality(p); got != "live" {
			t.Fatal(got)
		}
		raw, _ := json.Marshal(p)
		if _, err := s.handlePrefetch(raw); err != nil {
			t.Fatal(err)
		}
	}
}
