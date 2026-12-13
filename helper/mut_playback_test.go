package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eyevinn/mp4ff/aac"
	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

func makeTestCENCAAC(t *testing.T, key, iv []byte, packets int) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("cmd", "fakeapple", "testdata", "tone.aac"))
	if err != nil {
		t.Fatalf("read tone.aac: %v", err)
	}
	var frames [][]byte
	for len(raw) >= 7 {
		if raw[0] != 0xff || raw[1]&0xf0 != 0xf0 {
			t.Fatal("tone.aac: not ADTS")
		}
		header := 7
		if raw[1]&1 == 0 {
			header = 9
		}
		n := int(raw[3]&3)<<11 | int(raw[4])<<3 | int(raw[5])>>5
		frames = append(frames, raw[header:n])
		raw = raw[n:]
	}

	init := mp4.CreateEmptyInit()
	init.AddEmptyTrack(44100, "audio", "und")
	trak := init.Moov.Trak
	if err := trak.SetAACDescriptor(aac.AAClc, 44100); err != nil {
		t.Fatal(err)
	}
	kid, err := mp4.NewUUIDFromString("00112233-4455-6677-8899-aabbccddeeff")
	if err != nil {
		t.Fatal(err)
	}
	ipd, err := mp4.InitProtect(init, key, iv, "cenc", kid, nil)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := init.Encode(&buf); err != nil {
		t.Fatal(err)
	}
	frag, err := mp4.CreateFragment(1, trak.Tkhd.TrackID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range packets {
		data := bytes.Clone(frames[i%len(frames)])
		frag.AddFullSample(mp4.FullSample{
			Sample:     mp4.NewSample(mp4.SyncSampleFlags, 1024, uint32(len(data)), 0),
			DecodeTime: uint64(i) * 1024,
			Data:       data,
		})
	}
	if _, err := mp4.EncryptFragment(frag, key, iv, ipd); err != nil {
		t.Fatal(err)
	}
	if err := frag.Encode(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMUTModeCENCPlaybackInProcess(t *testing.T) {
	key := []byte("muttest-aackey16")
	iv := []byte("mutiv008")
	cencMP4 := makeTestCENCAAC(t, key, iv, 20)
	keyHex := hex.EncodeToString(key)

	var srv *httptest.Server
	var mutSeen string
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/webPlayback":
			mutSeen = r.Header.Get("X-Apple-Music-User-Token")
			var req struct {
				SalableAdamID string `json:"salableAdamId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			if req.SalableAdamID == "999002" {
				_ = json.NewEncoder(w).Encode(map[string]any{"failureType": "2002"})
				return
			}
			if req.SalableAdamID == "999076" {
				_ = json.NewEncoder(w).Encode(map[string]any{"failureType": "3076"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"songList": []map[string]any{{
					"assets": []map[string]any{{
						"flavor": "28:ctrp256",
						"URL":    srv.URL + "/aac.m3u8",
					}},
				}},
			})
		case "/aac.m3u8":
			kidB64 := base64.StdEncoding.EncodeToString([]byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff})
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES-CTR,KEYFORMAT=\"urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed\",URI=\"data:text/plain;base64,%s\"\n#EXT-X-MAP:URI=\"aac.mp4\"\n#EXTINF:0.46440,\naac.mp4\n#EXT-X-ENDLIST\n", kidB64)
		case "/aac.mp4":
			w.Header().Set("Content-Type", "audio/mp4")
			_, _ = w.Write(cencMP4)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h := newRPCTestHarness(t)
	h.srv.ampCustomize = func(cfg *ampapi.Config) {
		cfg.WebPlaybackURL = srv.URL + "/webPlayback"
		cfg.AllowInsecureHTTP = true
	}
	h.srv.mutCustomize = func(m *mutAACPlayer) {
		m.webPlaybackURL = srv.URL + "/webPlayback"
		m.allowInsecure = true
		m.keyOverride = func(context.Context, string, mutAACMedia) (string, error) {
			return keyHex, nil
		}

	}
	// Build a valid far-future dev JWT so ampapi does not scrape music.apple.com.
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"exp":4000000000}`))
	devJWT := "e30." + payload + ".sig"

	cfgRes := h.call("configure", map[string]any{
		"dataDir":          t.TempDir(),
		"authMode":         "mut",
		"audioQuality":     "hires",
		"userToken":        "my-mut-token",
		"devToken":         devJWT,
		"listeningHistory": false,
		"songCacheMB":      16,
	})
	if !cfgRes.OK {
		t.Fatalf("configure failed: %+v", cfgRes.Error)
	}
	if vol := h.call("volume", map[string]any{"percent": 0}); !vol.OK {
		t.Fatalf("volume failed: %+v", vol.Error)
	}

	// Play catalog track via MUT CENC AAC purely in-process (zero native manager or loopback TCP).
	playRes := h.call("play", map[string]any{
		"trackId":    "1783644604",
		"kind":       "catalog",
		"quality":    "hires",
		"generation": 1,
	})
	if !playRes.OK {
		t.Fatalf("MUT play failed: %+v", playRes.Error)
	}
	if mutSeen != "my-mut-token" {
		t.Fatalf("webPlayback user token = %q, want my-mut-token", mutSeen)
	}
	pm := mustMap(t, playRes.Result)
	if pm["trackId"] != "1783644604" {
		t.Fatalf("unexpected play result: %+v", pm)
	}
	if h.srv.nativeMgr != nil {
		t.Fatal("MUT mode should not initialize native amcore.Manager")
	}

	// Wait briefly for natural EOF of the short AAC clip.
	select {
	case ev := <-h.events:
		if ev["event"] != "ended" || ev["trackId"] != "1783644604" {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for MUT AAC ended event")
	}

	// The file is stored once as AAC. Each play reports its own requested
	// tier, including a later request that needs no fallback.
	for _, ask := range []string{"hires", "high"} {
		replay := h.call("play", map[string]any{"trackId": "1783644604", "generation": 2, "kind": "catalog", "quality": ask})
		if !replay.OK {
			t.Fatal(replay.Error)
		}
		path := mustMap(t, h.call("signalPath", nil).Result)
		if path["cached"] != true || path["requestedQuality"] != ask || path["quality"] != "high" || (path["fallbackReason"] == "fixed") != (ask != "high") {
			t.Fatalf("cached selection %+v", path)
		}
	}
	// Verify failureType 2002 -> signIn and 3076 -> unavailable.
	badTok := h.call("play", map[string]any{"trackId": "999002", "kind": "catalog", "generation": 2})
	if badTok.OK || badTok.Error == nil || badTok.Error.Code != "signIn" {
		t.Fatalf("failureType 2002 expected signIn, got %+v", badTok)
	}
	badReg := h.call("play", map[string]any{"trackId": "999076", "kind": "catalog", "generation": 3})
	if badReg.OK || badReg.Error == nil || badReg.Error.Code != "unavailable" || !badReg.Error.Region {
		t.Fatalf("failureType 3076 expected unavailable, got %+v", badReg)
	}
	if h.srv.media.Load().mut.mediaHTTPCli == nil || h.srv.media.Load().mut.mediaHTTPCli.Timeout != 0 {
		t.Fatalf("MUT media HTTP client must not set overall Timeout, got %+v", h.srv.media.Load().mut.mediaHTTPCli)
	}
}

func TestMUTPipeCancelReturnsErrorNotEOF(t *testing.T) {
	started := make(chan struct{})
	rt := amhelper.NewInProcessRoundTripper(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mp4")
		_, _ = w.Write([]byte("partial-aac"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(started)
		<-r.Context().Done()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://amhelper.internal/mut-aac/1.m4a", nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}
	resp, err := (&http.Client{Transport: rt}).Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()

	first := make([]byte, len("partial-aac"))
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatalf("ReadFull: %v", err)
	}
	<-started

	cancel()

	var buf [32]byte
	_, err = resp.Body.Read(buf[:])
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Read after cancel returned err = %v, want context.Canceled", err)
	}
}

// Playlist and audio failures must not copy a signed URL into a host error.
func TestManualPlaybackDiagnostics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "private response body", http.StatusTooManyRequests)
	}))
	defer srv.Close()
	p := newMUTAACPlayer(t.Context(), srv.Client(), nil, func() string { return "" })
	defer p.Close()
	p.allowInsecure = true
	signed := srv.URL + "/private/part?signature=hidden"
	p.tracks["42"] = mutAACEntry{Media: signed, KeyHex: "not-used", Seconds: 60}
	for _, which := range []string{"playlist", "media"} {
		for _, cancelled := range []bool{false, true} {
			ctx, cancel := context.WithCancel(t.Context())
			if cancelled {
				cancel()
			}
			var err error
			if which == "playlist" {
				_, err = p.fetchAACPlaylist(ctx, signed)
			} else {
				_, err = p.Resolve(ctx, "42")
			}
			cancel()
			var re *rpcError
			if !errors.As(err, &re) || re.Code != "unavailable" {
				t.Fatalf("%s: missing RPC failure", which)
			}
			b, e := json.Marshal(re)
			if e != nil || bytes.Contains(b, []byte("private")) || bytes.Contains(b, []byte("hidden")) {
				t.Errorf("%s: private media details in RPC error", which)
			}
			if cancelled {
				if re.Category != "canceled" || re.Retryable {
					t.Errorf("%s: cancellation lost", which)
				}
			} else if re.Status != 429 || re.Category != "rateLimited" || !re.Retryable || re.RetryAfterMS != 60000 {
				t.Errorf("%s: lost HTTP status or cooldown", which)
			}
		}
	}
	// A CDN refusal can renew the URL, but never ahead of the server's cooldown.
	resp := &http.Response{StatusCode: http.StatusForbidden, Header: make(http.Header)}
	if re := mutStatusError(resp); !isExpiredMediaErr(re) || re.Category == "signIn" {
		t.Error("a refused media URL must not trigger a fresh account login")
	}
	resp.Header.Set("Retry-After", "60")
	if isExpiredMediaErr(mutStatusError(resp)) {
		t.Error("URL renewal bypassed the server cooldown")
	}
	// A decoder retry reopens the same media from the in-process URL.
	p.active["42"] = mutActiveTrack{media: signed, key: make([]byte, 16)}
	req := httptest.NewRequest(http.MethodGet, "http://example.test/42.m4a", nil)
	req.SetPathValue("file", "42.m4a")
	w := httptest.NewRecorder()
	p.handleStream(w, req)
	if w.Code != 429 || w.Header().Get("Retry-After") != "60" || bytes.Contains(w.Body.Bytes(), []byte("private")) {
		t.Error("reopening the media lost the cooldown or exposed private details")
	}
}
