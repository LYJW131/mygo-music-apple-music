package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/ampapi/browse"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/playback"
	engine "github.com/SyngUp/amcore-hiro-go/player"
)

func TestEdgeTransportWired(t *testing.T) {
	s, err := newRemoteServer(io.Discard)
	if err != nil {
		t.Fatalf("newRemoteServer: %v", err)
	}
	defer s.Close()

	if s.edge == nil {
		t.Fatal("expected remoteServer to initialize cdnhttp.EdgeTransport")
	}
	if _, ok := s.httpCli.Transport.(*cdnhttp.EdgeTransport); !ok {
		t.Fatalf("httpCli.Transport = %T, want *cdnhttp.EdgeTransport", s.httpCli.Transport)
	}
	if s.httpCli.Transport != s.edge {
		t.Fatal("expected httpCli.Transport to share s.edge")
	}
}

// Audio traits and extendedAssetUrls.enhancedHls observed before the playback
// session lazily opens must be shared via playback.HintStore so uncached
// lossless plays skip both catalog SongMetadata lookups and subPlaybackDispatch.
func TestSharedHintStoreAvoidsCatalogLookupAndClearsOnSwitch(t *testing.T) {
	var catalogCalls atomic.Int32
	var m3u8Calls atomic.Int32
	var mu sync.Mutex
	masterHits := map[string]int{}

	alac := makeTestALAC(t, 2)
	// Find the end of the init segment (moov) in makeTestALAC.
	moofIdx := bytes.Index(alac, []byte("moof")) - 4
	if moofIdx <= 0 {
		t.Fatal("failed to locate moof box in test ALAC")
	}
	mediaM3U8 := fmt.Sprintf("#EXTM3U\n#EXT-X-TARGETDURATION:15\n"+
		"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://itunes.apple.com/P000000000/s1/e1\",KEYFORMAT=\"com.apple.streamingkeydelivery\"\n"+
		"#EXT-X-MAP:URI=\"https://aod-ssl.itunes.apple.com/hls/song.mp4\",BYTERANGE=\"%d@0\"\n"+
		"#EXTINF:1.67,\n"+
		"#EXT-X-BYTERANGE:%d@%d\n"+
		"https://aod-ssl.itunes.apple.com/hls/song.mp4\n#EXT-X-ENDLIST\n",
		moofIdx, len(alac)-moofIdx, moofIdx)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/catalog/jp/search":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":{"songs":{"data":[{"id":"1005","type":"songs","attributes":{"name":"SDK Search Song","audioTraits":["lossless"],"extendedAssetUrls":{"enhancedHls":"https://aod-ssl.itunes.apple.com/hls/1005/master.m3u8"}}}]}}}`))
		case strings.Contains(r.URL.Path, "/v1/catalog/") && strings.Contains(r.URL.Path, "/songs/"):
			catalogCalls.Add(1)
			http.Error(w, `{"errors":[]}`, http.StatusNotFound)
		case r.URL.Path == "/m3u8":
			m3u8Calls.Add(1)
			http.Error(w, `{"code":1,"msg":"unexpected subPlaybackDispatch"}`, http.StatusInternalServerError)
		case r.URL.Path == "/key":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"keyHex":"00112233445566778899aabbccddeeff","ivHex":"00112233445566778899aabbccddeeff"}}`))
		case strings.HasPrefix(r.URL.Path, "/hls/") && strings.HasSuffix(r.URL.Path, "/master.m3u8"):
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/hls/"), "/")
			id := parts[0]
			mu.Lock()
			masterHits[id]++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprintf(w, "#EXTM3U\n"+
				"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio-alac-stereo-48000-24\",NAME=\"ALAC48\",SAMPLE-RATE=48000,BIT-DEPTH=24\n"+
				"#EXT-X-STREAM-INF:AVERAGE-BANDWIDTH=1500000,BANDWIDTH=1600000,AUDIO=\"audio-alac-stereo-48000-24\"\n"+
				"https://aod-ssl.itunes.apple.com/hls/%s/audio.m3u8\n",
				id)
		case strings.HasPrefix(r.URL.Path, "/hls/") && strings.HasSuffix(r.URL.Path, "/audio.m3u8"):
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte(mediaM3U8))
		case r.URL.Path == "/hls/song.mp4":
			w.Header().Set("Content-Type", "audio/mp4")
			_, _ = w.Write(alac)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("AMHELPER_APPLE", srv.URL)

	h := newRPCTestHarness(t)
	s := h.srv
	dir := t.TempDir()
	if r := h.call("configure", map[string]any{
		"authMode":   "native",
		"dataDir":    dir,
		"userToken":  "tok-1",
		"storefront": "jp",
		"accountId":  "acct-1",
	}); !r.OK {
		t.Fatalf("configure: %v", r.Error)
	}
	if s.media.Load() != nil {
		t.Fatal("expected playback session to stay lazily uninitialized")
	}

	// 1. Feed audioTraits + enhancedHls across catalog browse item, library browse
	// item with catalog relationship, ampapi.Song, and amsdk.Data while session is nil.
	s.browseItemToTrackDTO(browse.Item{
		Kind:                   browse.ItemSong,
		ID:                     "1001",
		RawType:                "songs",
		Title:                  "Catalog Song",
		AudioTraits:            []string{"lossless"},
		EnhancedHLS:            "https://aod-ssl.itunes.apple.com/hls/1001/master.m3u8",
		ExtendedAssetURLsKnown: true,
	})
	s.browseItemToTrackDTO(browse.Item{
		Kind:                   browse.ItemSong,
		ID:                     "1002",
		RawType:                "library-songs",
		Title:                  "Library Song With Catalog",
		AudioTraits:            []string{"lossless"},
		EnhancedHLS:            "https://aod-ssl.itunes.apple.com/hls/1002/master.m3u8",
		ExtendedAssetURLsKnown: true,
	})
	s.songToDTO(ampapi.Song{
		ID:                     "1003",
		Name:                   "Station Song",
		AudioTraits:            []string{"lossless"},
		EnhancedHLS:            "https://aod-ssl.itunes.apple.com/hls/1003/master.m3u8",
		ExtendedAssetURLsKnown: true,
	})
	if _, err := s.musicData("jp", "tok-1", "").Catalog().Search(t.Context(), "faststart", browse.SearchOptions{Types: []string{"songs"}}); err != nil {
		t.Fatalf("amsdk.Data Catalog.Search: %v", err)
	}

	// Library song without catalog audio hints and stub catalog song without
	// expanded fields must not poison HintStore.
	s.browseItemToTrackDTO(browse.Item{
		Kind:    browse.ItemSong,
		ID:      "1004",
		RawType: "library-songs",
		Title:   "Library Song Without Traits",
	})
	s.songToDTO(ampapi.Song{
		ID:   "1006",
		Name: "Unexpanded Catalog Stub",
	})
	// Traits-only observation must not mark MasterKnown true when extendedAssetUrls was omitted.
	s.songToDTO(ampapi.Song{
		ID:          "1007",
		Name:        "Traits Only Song",
		AudioTraits: []string{"lossless"},
	})
	// Confirmed-empty fields must preserve tri-state presence.
	s.browseItemToTrackDTO(browse.Item{
		Kind:                   browse.ItemSong,
		ID:                     "1008",
		RawType:                "songs",
		Title:                  "Confirmed Empty Song",
		AudioTraits:            []string{},
		ExtendedAssetURLsKnown: true,
	})

	for _, id := range []string{"1004", "1006"} {
		if _, poisoned := s.audioHints.Lookup("jp", id); poisoned {
			t.Fatalf("song %s without audioTraits/extendedAssetUrls should not be cached in HintStore", id)
		}
	}
	if got, ok := s.audioHints.Lookup("jp", "1007"); !ok || !got.TraitsKnown || got.MasterKnown {
		t.Fatalf("traits-only hint = %+v (ok=%v), want TraitsKnown=true MasterKnown=false", got, ok)
	}
	if got, ok := s.audioHints.Lookup("jp", "1008"); !ok || !got.TraitsKnown || len(got.Traits) != 0 || !got.MasterKnown || got.MasterURL != "" {
		t.Fatalf("confirmed-empty hint = %+v (ok=%v), want empty known traits and master", got, ok)
	}
	for _, id := range []string{"1001", "1002", "1003", "1005"} {
		if _, ok := s.audioHints.Lookup("jp", id); !ok {
			t.Fatalf("expected HintStore to contain jp/%s", id)
		}
		if _, leaked := s.audioHints.Lookup("us", id); leaked {
			t.Fatalf("expected jp/%s hint not to leak into us storefront", id)
		}
	}

	// 2. Opening playbackSession shares s.audioHints with the resolver so Resolve
	// hits enhancedHls directly with zero catalog or /m3u8 round-trips.
	m, err := s.playbackSession()
	if err != nil {
		t.Fatalf("playbackSession: %v", err)
	}

	for _, id := range []string{"1001", "1002", "1003", "1005"} {
		st, err := m.session.Resolve(t.Context(), playback.Request{ID: id, Quality: "hires"})
		if err != nil {
			t.Fatalf("Resolve(%s, hires): %v", id, err)
		}
		if st.Codec != "alac" || st.SampleRate != 48000 {
			t.Fatalf("Resolve(%s) = %+v, want 48kHz ALAC", id, st)
		}
	}
	if catalogCalls.Load() != 0 {
		t.Fatalf("expected 0 catalog SongMetadata lookups, got %d", catalogCalls.Load())
	}
	if m3u8Calls.Load() != 0 {
		t.Fatalf("expected 0 /m3u8 (subPlaybackDispatch) calls on enhancedHls fast path, got %d", m3u8Calls.Load())
	}
	mu.Lock()
	for _, id := range []string{"1001", "1002", "1003", "1005"} {
		if masterHits[id] == 0 {
			mu.Unlock()
			t.Fatalf("expected enhancedHls master %s to be fetched directly", id)
		}
	}
	mu.Unlock()

	// 2b. Fresh HintStore observations must supersede older stereo traits cached
	// in playback.json on disk: retire the live session (leaving playback.json
	// with ["lossless"] for 1005), browse 1005 with newly added "atmos", and
	// verify hires+headphones attempts binaural Atmos (/m3u8) instead of skipping it.
	s.playMu.Lock()
	s.retirePlaybackLocked()
	s.playMu.Unlock()
	s.browseItemToTrackDTO(browse.Item{
		Kind:                   browse.ItemSong,
		ID:                     "1001",
		RawType:                "songs",
		Title:                  "Catalog Song",
		AudioTraits:            []string{"lossless"},
		EnhancedHLS:            "https://aod-ssl.itunes.apple.com/hls/1001/master.m3u8",
		ExtendedAssetURLsKnown: true,
	})
	s.browseItemToTrackDTO(browse.Item{
		Kind:                   browse.ItemSong,
		ID:                     "1005",
		RawType:                "songs",
		Title:                  "SDK Search Song (Atmos Added)",
		AudioTraits:            []string{"lossless", "atmos"},
		EnhancedHLS:            "https://aod-ssl.itunes.apple.com/hls/1005/master.m3u8",
		ExtendedAssetURLsKnown: true,
	})
	m, err = s.playbackSession()
	if err != nil {
		t.Fatalf("reopen playbackSession: %v", err)
	}
	_, _ = m.session.Resolve(t.Context(), playback.Request{ID: "1005", Quality: "hires+headphones"})
	if m3u8Calls.Load() == 0 {
		t.Fatalf("expected fresh Atmos hint to override disk stereo playback.json and probe /m3u8, got 0 /m3u8 calls")
	}

	// 3. Signing out and switching accounts clear audioHints even when playbackSession
	// is nil, and HintStore enforces its 4096-entry LRU capacity.
	if r := h.call("signOut", nil); !r.OK {
		t.Fatalf("signOut: %v", r.Error)
	}
	if _, ok := s.audioHints.Lookup("jp", "1001"); ok {
		t.Fatal("expected signOut to clear audioHints")
	}

	const hintStoreCap = 4096
	const overflow = 10
	for i := range hintStoreCap + overflow {
		s.noteAudioHints("", strconv.Itoa(20000+i), playback.AudioHints{
			TraitsKnown: true,
			Traits:      []string{"lossless"},
		})
	}
	sf := s.currentStorefront()
	surviving := 0
	for i := range hintStoreCap + overflow {
		id := strconv.Itoa(20000 + i)
		_, ok := s.audioHints.Lookup(sf, id)
		if ok {
			surviving++
		}
		if i < overflow && ok {
			t.Fatalf("expected oldest entry %s to be evicted by %d cap", id, hintStoreCap)
		}
		if i >= overflow && !ok {
			t.Fatalf("expected recent entry %s to remain within %d cap", id, hintStoreCap)
		}
	}
	if surviving != hintStoreCap {
		t.Fatalf("HintStore surviving entries = %d, want %d", surviving, hintStoreCap)
	}

	if r := h.call("configure", map[string]any{
		"authMode":   "native",
		"dataDir":    dir,
		"userToken":  "tok-2",
		"storefront": "us",
		"accountId":  "acct-2",
	}); !r.OK {
		t.Fatalf("configure acct-2: %v", r.Error)
	}
	for i := overflow; i < hintStoreCap+overflow; i++ {
		if _, ok := s.audioHints.Lookup(sf, strconv.Itoa(20000+i)); ok {
			t.Fatalf("expected account switch to clear audioHints, entry %d still present", 20000+i)
		}
	}
}

// Background pre-warming (resolve) must enforce warmTimeout so a stalled edge
// cannot wedge the prewarm queue indefinitely.
func TestHandleResolveBoundsWarmTimeout(t *testing.T) {
	orig := warmTimeout
	warmTimeout = 80 * time.Millisecond
	t.Cleanup(func() { warmTimeout = orig })

	release := make(chan struct{})
	stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer func() {
		close(release)
		stalled.Close()
	}()

	h := newRPCTestHarness(t)
	h.srv.ampCustomize = func(cfg *ampapi.Config) {
		cfg.WebPlaybackURL = stalled.URL + "/webPlayback"
		cfg.AllowInsecureHTTP = true
	}
	h.srv.mutCustomize = func(m *mutAACPlayer) {
		m.webPlaybackURL = stalled.URL + "/webPlayback"
		m.allowInsecure = true
	}
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"exp":4000000000}`))
	devJWT := "e30." + payload + ".sig"
	if r := h.call("configure", map[string]any{
		"authMode":   "mut",
		"dataDir":    t.TempDir(),
		"userToken":  "test-mut",
		"devToken":   devJWT,
		"storefront": "jp",
	}); !r.OK {
		t.Fatalf("configure: %v", r.Error)
	}

	start := time.Now()
	r := h.call("resolve", map[string]any{"trackId": "1720704575", "kind": "catalog", "quality": "high"})
	elapsed := time.Since(start)
	if r.OK {
		t.Fatal("expected resolve against stalled server to time out")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("resolve took %v, expected prompt warmTimeout failure", elapsed)
	}
}

type losslessFallbackSession struct {
	scope       playback.Scope
	streamURL   string
	client      *http.Client
	done        chan struct{}
	resolveHits atomic.Int32
}

func (s *losslessFallbackSession) Resolve(_ context.Context, req playback.Request) (*playback.Stream, error) {
	s.resolveHits.Add(1)
	st := &playback.Stream{
		URL:              s.streamURL,
		Type:             "m4a",
		Quality:          "lossless",
		RequestedQuality: req.Quality,
		Codec:            "alac",
		SampleRate:       48000,
		BitDepth:         24,
		Duration:         2 * time.Second,
		CacheScope:       s.scope.AudioKey(req.Policy, req.Quality),
	}
	if req.Quality == "hires" {
		st.FallbackReason = playback.FallbackUnavailable
	}
	return st, nil
}

func (s *losslessFallbackSession) Invalidate(playback.Request) {}
func (s *losslessFallbackSession) HTTPClient() *http.Client    { return s.client }
func (s *losslessFallbackSession) Scope() playback.Scope       { return s.scope }
func (s *losslessFallbackSession) Ready() bool                 { return true }
func (s *losslessFallbackSession) Done() <-chan struct{}       { return s.done }

// Replaying a 44.1/48 kHz lossless track when Hi-Res Lossless is preferred
// must reuse the cached lossless file without re-resolving or re-downloading.
func TestHiResReusesCachedLosslessWithoutRedownload(t *testing.T) {
	alac := makeTestALAC(t, 4)
	var fetchHits atomic.Int32
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchHits.Add(1)
		w.Header().Set("Content-Type", "audio/mp4")
		_, _ = w.Write(alac)
	}))
	defer cdn.Close()

	e := newAudioEngine(engine.Events{})
	defer e.Close()
	dir := t.TempDir()
	cache := engine.NewCache(filepath.Join(dir, "songs"), 4<<20)
	e.SetCache(cache)
	e.SetHTTPClient(cdn.Client())

	sess := &losslessFallbackSession{
		scope:     playback.Scope{AccountID: "acct-1", Storefront: "jp"},
		streamURL: cdn.URL + "/track-48k.m4a",
		client:    cdn.Client(),
		done:      make(chan struct{}),
	}
	defer close(sess.done)

	req := playback.Request{ID: "48k-track", Quality: "hires"}
	cacheID := playback.ScopedID(sess.scope.AudioKey(req.Policy, req.Quality), req.ID)

	for round := range 2 {
		h, err := e.PrepareSong(t.Context(), t.Context(), sess, fmt.Sprintf("48k-round-%d", round), req)
		if err != nil {
			t.Fatalf("round %d PrepareSong: %v", round, err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for !cache.Has(cacheID, "hires") {
			if time.Now().After(deadline) {
				h.Close()
				t.Fatalf("round %d: cached lossless file never appeared for hires key", round)
			}
			time.Sleep(15 * time.Millisecond)
		}
		h.Close()
		if sess.resolveHits.Load() != 1 || fetchHits.Load() != 1 {
			t.Fatalf("round %d re-resolved (%d) or re-downloaded (%d) a cached 48kHz lossless track",
				round, sess.resolveHits.Load(), fetchHits.Load())
		}
	}
}
