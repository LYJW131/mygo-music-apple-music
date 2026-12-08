package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/hls"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"github.com/LYJW131/mygo-music-apple-music/helper/internal/widevine"
)

const (
	mutWebPlaybackURL  = "https://play.music.apple.com/WebObjects/MZPlay.woa/wa/webPlayback"
	mutWebLicenseURL   = "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/acquireWebPlaybackLicense"
	mutAACFlavor       = "28:ctrp256"
	mutAACBitRate      = 256000
	mutWidevineSysID   = "edef8ba9-79d6-4ace-a3c8-27dcd51d21ed"
	mutOpenedTTL       = 30 * time.Second
	mutCacheMaxEntries = 512
	mutStreamPrefix    = "/mut-aac/"
)

type mutAACEntry struct {
	Media   string  `json:"m"`
	KeyHex  string  `json:"k"`
	Seconds float64 `json:"s"`
	At      int64   `json:"at"`
}

type mutDiskCache struct {
	Tracks   map[string]mutAACEntry `json:"tracks,omitempty"`
	Widevine map[string]string      `json:"widevine,omitempty"`
}

type mutOpenedMedia struct {
	res    *http.Response
	cancel context.CancelFunc
	timer  *time.Timer
}

func (o *mutOpenedMedia) close() {
	if o == nil {
		return
	}
	if o.timer != nil {
		o.timer.Stop()
	}
	if o.res != nil && o.res.Body != nil {
		_ = o.res.Body.Close()
	}
	if o.cancel != nil {
		o.cancel()
	}
}

type mutAACMedia struct {
	MediaURI string
	KeyURI   string
	KID      string
	Duration float64
}

type mutActiveTrack struct {
	media   string
	key     []byte
	seconds float64
}

// mutAACPlayer provides plugin-only 256 kbps AAC playback for listeners signed
// in with a manual media-user-token (no native Apple ID Store session).
// Decryption uses amcore-hiro-go/mp4.NewCENCDecrypter purely in-process over
// an io.Pipe RoundTripper with zero 127.0.0.1 TCP loopback ports.
type mutAACPlayer struct {
	ctx            context.Context
	httpCli        *http.Client
	mediaHTTPCli   *http.Client
	amp            func() *ampapi.Client
	mediaUserToken func() string

	// Overridable endpoints and key hook for offline unit tests.
	webPlaybackURL string
	webLicenseURL  string
	allowInsecure  bool
	keyOverride    func(ctx context.Context, id string, media mutAACMedia) (string, error)

	rt http.RoundTripper

	mu        sync.Mutex
	cacheDir  string
	cachePath string
	tracks    map[string]mutAACEntry
	wvKeys    map[string]string
	active    map[string]mutActiveTrack
	opened    map[string]*mutOpenedMedia
}

func newMUTStreamClient(base *http.Client) *http.Client {
	if base != nil && base.Transport != nil {
		return &http.Client{Transport: base.Transport}
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = dialer.DialContext
	tr.TLSHandshakeTimeout = 15 * time.Second
	tr.ResponseHeaderTimeout = 30 * time.Second
	tr.IdleConnTimeout = 90 * time.Second
	return &http.Client{Transport: tr}
}

func newMUTAACPlayer(
	ctx context.Context,
	httpCli *http.Client,
	amp func() *ampapi.Client,
	mediaUserToken func() string,
) *mutAACPlayer {
	p := &mutAACPlayer{
		ctx:            ctx,
		httpCli:        httpCli,
		mediaHTTPCli:   newMUTStreamClient(httpCli),
		amp:            amp,
		mediaUserToken: mediaUserToken,
		webPlaybackURL: mutWebPlaybackURL,
		webLicenseURL:  mutWebLicenseURL,
		tracks:         map[string]mutAACEntry{},
		wvKeys:         map[string]string{},
		active:         map[string]mutActiveTrack{},
		opened:         map[string]*mutOpenedMedia{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+mutStreamPrefix+"{file}", p.handleStream)
	p.rt = &pipeHandlerRoundTripper{handler: mux}
	return p
}

func (p *mutAACPlayer) RoundTripper() http.RoundTripper { return p.rt }

func (p *mutAACPlayer) SetCacheDir(dir string) {
	dir = strings.TrimSpace(dir)
	p.mu.Lock()
	if p.cacheDir == dir {
		p.mu.Unlock()
		return
	}
	p.cacheDir = dir
	p.cachePath = ""
	if dir != "" {
		p.cachePath = filepath.Join(dir, "mut_aac.json")
	}
	path := p.cachePath
	p.mu.Unlock()

	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var doc mutDiskCache
	if json.Unmarshal(raw, &doc) != nil {
		return
	}
	p.mu.Lock()
	for k, v := range doc.Tracks {
		if _, exists := p.tracks[k]; !exists && v.Media != "" && v.KeyHex != "" {
			p.tracks[k] = v
		}
	}
	for k, v := range doc.Widevine {
		if _, exists := p.wvKeys[k]; !exists && v != "" {
			p.wvKeys[k] = v
		}
	}
	p.mu.Unlock()
}

func (p *mutAACPlayer) Close() {
	p.mu.Lock()
	all := make([]*mutOpenedMedia, 0, len(p.opened))
	for k, v := range p.opened {
		all = append(all, v)
		delete(p.opened, k)
	}
	p.mu.Unlock()
	for _, o := range all {
		o.close()
	}
}

func (p *mutAACPlayer) saveCacheLocked() {
	if p.cachePath == "" {
		return
	}
	if len(p.tracks) > mutCacheMaxEntries {
		// Evict oldest entries to keep disk cache bounded.
		type pair struct {
			k  string
			at int64
		}
		list := make([]pair, 0, len(p.tracks))
		for k, v := range p.tracks {
			list = append(list, pair{k, v.At})
		}
		// Simple partial eviction: drop entries older than median/oldest quarter.
		for len(p.tracks) > mutCacheMaxEntries {
			var oldest string
			var oldestAt int64 = 1<<63 - 1
			for k, v := range p.tracks {
				if v.At < oldestAt {
					oldestAt = v.At
					oldest = k
				}
			}
			if oldest == "" {
				break
			}
			delete(p.tracks, oldest)
		}
	}
	doc := mutDiskCache{
		Tracks:   p.tracks,
		Widevine: p.wvKeys,
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return
	}
	path := p.cachePath
	go func() {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return
		}
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, raw, 0o600); err == nil {
			_ = os.Rename(tmp, path)
		}
	}()
}

// Warm resolves and caches the Widevine key and media URL for adamID without
// opening the media stream.
func (p *mutAACPlayer) Warm(ctx context.Context, adamID string) error {
	_, err := p.resolveEntry(ctx, adamID, false)
	return err
}

// Resolve resolves adamID via Apple's WebPlayback + Widevine L3 endpoints,
// probes MP4 loudness, and returns an in-process playback.Stream backed by
// amcore-hiro-go/mp4's CENC decrypter.
func (p *mutAACPlayer) Resolve(ctx context.Context, adamID string) (*playback.Stream, error) {
	if !isCatalogTrackID(adamID) {
		return nil, &rpcError{Code: "unavailable", Message: "Apple Music won't play this song"}
	}
	var (
		ent mutAACEntry
		res *http.Response
		err error
	)
	for attempt := 0; attempt < 2; attempt++ {
		ent, err = p.resolveEntry(ctx, adamID, attempt > 0)
		if err != nil {
			return nil, err
		}
		openCtx, cancel := context.WithCancel(p.ctx)
		res, err = p.openMedia(openCtx, ent.Media)
		if err != nil {
			cancel()
			if attempt == 0 && isExpiredMediaErr(err) {
				p.forgetTrack(adamID)
				continue
			}
			return nil, &rpcError{Code: "unavailable", Message: err.Error()}
		}
		head, herr := ammp4.ReadHeader(res.Body)
		if herr != nil {
			_ = res.Body.Close()
			cancel()
			return nil, &rpcError{Code: "unavailable", Message: fmt.Sprintf("read AAC header: %v", herr)}
		}
		loudness, _ := ammp4.ReadLoudness(head)
		res.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(head), res.Body), res.Body}

		keyBytes, kerr := hex.DecodeString(ent.KeyHex)
		if kerr != nil || len(keyBytes) != 16 {
			_ = res.Body.Close()
			cancel()
			p.forgetTrack(adamID)
			return nil, &rpcError{Code: "unavailable", Message: "invalid cached AAC key"}
		}

		opened := &mutOpenedMedia{res: res, cancel: cancel}
		p.mu.Lock()
		p.active[adamID] = mutActiveTrack{media: ent.Media, key: keyBytes, seconds: ent.Seconds}
		if old := p.opened[adamID]; old != nil {
			old.close()
		}
		p.opened[adamID] = opened
		opened.timer = time.AfterFunc(mutOpenedTTL, func() {
			p.expireOpened(adamID, opened)
		})
		p.mu.Unlock()

		var loudPtr *amhelper.Loudness
		if loudness.LKFS != 0 || loudness.Peak != 0 {
			lc := loudness
			loudPtr = &lc
		}
		var dur time.Duration
		if ent.Seconds > 0 {
			dur = time.Duration(ent.Seconds * float64(time.Second))
		}
		return &playback.Stream{
			URL:      "http://" + amhelper.InProcessHost + mutStreamPrefix + url.PathEscape(adamID) + ".m4a",
			Type:     "m4a",
			Duration: dur,
			Codec:    "aac",
			BitRate:  mutAACBitRate,
			Quality:  "high",
			Loudness: loudPtr,
		}, nil
	}
	return nil, &rpcError{Code: "unavailable", Message: "Apple Music won't play this song"}
}

func (p *mutAACPlayer) expireOpened(id string, opened *mutOpenedMedia) {
	p.mu.Lock()
	unclaimed := p.opened[id] == opened
	if unclaimed {
		delete(p.opened, id)
	}
	p.mu.Unlock()
	if unclaimed {
		opened.close()
	}
}

func (p *mutAACPlayer) forgetTrack(id string) {
	p.mu.Lock()
	delete(p.tracks, id)
	p.mu.Unlock()
}

func (p *mutAACPlayer) resolveEntry(ctx context.Context, adamID string, force bool) (mutAACEntry, error) {
	if !force {
		p.mu.Lock()
		ent, ok := p.tracks[adamID]
		p.mu.Unlock()
		if ok && ent.Media != "" && ent.KeyHex != "" && ent.Seconds > 0 {
			return ent, nil
		}
	}
	mut := strings.TrimSpace(p.mediaUserToken())
	if mut == "" {
		return mutAACEntry{}, &rpcError{Code: "signIn", Message: "Sign in first."}
	}
	playlistURL, err := p.fetchWebPlayback(ctx, mut, adamID)
	if err != nil {
		return mutAACEntry{}, err
	}
	media, err := p.fetchAACPlaylist(ctx, playlistURL)
	if err != nil {
		return mutAACEntry{}, err
	}
	p.mu.Lock()
	cached := p.tracks[adamID]
	p.mu.Unlock()

	keyHex := cached.KeyHex
	if cached.Media != media.MediaURI || keyHex == "" {
		if p.keyOverride != nil {
			keyHex, err = p.keyOverride(ctx, adamID, media)
		} else {
			keyHex, err = p.acquireContentKey(ctx, mut, adamID, media)
		}
		if err != nil {
			return mutAACEntry{}, err
		}
	}
	ent := mutAACEntry{
		Media:   media.MediaURI,
		KeyHex:  keyHex,
		Seconds: media.Duration,
		At:      time.Now().UnixMilli(),
	}
	p.mu.Lock()
	p.tracks[adamID] = ent
	p.saveCacheLocked()
	p.mu.Unlock()
	return ent, nil
}

func (p *mutAACPlayer) postWebPlaybackJSON(ctx context.Context, endpoint, mut string, payload any, out any) error {
	rawBody, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	amp := p.amp()
	devTok, err := amp.DeveloperToken(ctx)
	if err != nil {
		return &rpcError{Code: "unavailable", Message: fmt.Sprintf("developer token: %v", err)}
	}
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+devTok)
		req.Header.Set("X-Apple-Music-User-Token", mut)
		req.Header.Set("Origin", "https://music.apple.com")
		req.Header.Set("Referer", "https://music.apple.com/")
		req.Header.Set("User-Agent", playerAgent)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Content-Type", "application/json")

		resp, err := p.httpCli.Do(req)
		if err != nil {
			return &rpcError{Code: "unavailable", Message: err.Error()}
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		_ = resp.Body.Close()
		if rerr != nil {
			return &rpcError{Code: "unavailable", Message: rerr.Error()}
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			if fresh, ferr := amp.RefreshDeveloperToken(ctx, devTok); ferr == nil && fresh != "" {
				devTok = fresh
				continue
			}
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return &rpcError{Code: "signIn", Message: "Apple Music didn't accept the sign-in."}
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return &rpcError{Code: "unavailable", Message: fmt.Sprintf("Apple Music HTTP %d", resp.StatusCode)}
		}
		if err := json.Unmarshal(body, out); err != nil {
			return &rpcError{Code: "unavailable", Message: fmt.Sprintf("decode Apple Music reply: %v", err)}
		}
		return nil
	}
	return &rpcError{Code: "signIn", Message: "Apple Music didn't accept the sign-in."}
}

func (p *mutAACPlayer) fetchWebPlayback(ctx context.Context, mut, adamID string) (string, error) {
	var out struct {
		FailureType     json.RawMessage `json:"failureType"`
		CustomerMessage string          `json:"customerMessage"`
		SongList        []struct {
			HLSPlaylistURL string `json:"hls-playlist-url"`
			Assets         []struct {
				Flavor string `json:"flavor"`
				URL    string `json:"URL"`
			} `json:"assets"`
		} `json:"songList"`
	}
	if err := p.postWebPlaybackJSON(ctx, p.webPlaybackURL, mut, map[string]string{
		"salableAdamId": adamID,
		"language":      "en-US",
	}, &out); err != nil {
		return "", err
	}
	if err := classifyPlaybackFailure(out.FailureType, out.CustomerMessage); err != nil {
		return "", err
	}
	if len(out.SongList) == 0 {
		return "", &rpcError{Code: "unavailable", Message: "Apple Music has no AAC of this song"}
	}
	song := out.SongList[0]
	if song.HLSPlaylistURL != "" {
		return song.HLSPlaylistURL, nil
	}
	for _, asset := range song.Assets {
		if asset.Flavor == mutAACFlavor && asset.URL != "" {
			return asset.URL, nil
		}
	}
	return "", &rpcError{Code: "unavailable", Message: "Apple Music has no AAC of this song"}
}

func classifyPlaybackFailure(rawFT json.RawMessage, customerMsg string) error {
	ft := strings.Trim(strings.TrimSpace(string(rawFT)), `"`)
	if ft == "" || ft == "null" {
		return nil
	}
	switch ft {
	case "2002":
		return &rpcError{Code: "signIn", Message: "Apple Music didn't accept the Media User Token."}
	case "3076", "3077":
		return &rpcError{Code: "unavailable", Message: "This song isn't available in your country or region"}
	default:
		msg := strings.TrimSpace(customerMsg)
		if msg == "" {
			msg = fmt.Sprintf("Apple Music rejected playback (failureType %s)", ft)
		}
		return &rpcError{Code: "unavailable", Message: msg}
	}
}

func (p *mutAACPlayer) fetchAACPlaylist(ctx context.Context, playlistURL string) (mutAACMedia, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, playlistURL, nil)
	if err != nil {
		return mutAACMedia{}, &rpcError{Code: "unavailable", Message: err.Error()}
	}
	req.Header.Set("User-Agent", playerAgent)
	client := p.mediaHTTPCli
	if client == nil {
		client = newMUTStreamClient(p.httpCli)
	}
	resp, err := client.Do(req)
	if err != nil {
		return mutAACMedia{}, &rpcError{Code: "unavailable", Message: err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return mutAACMedia{}, &rpcError{Code: "unavailable", Message: fmt.Sprintf("playlist HTTP %d", resp.StatusCode)}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return mutAACMedia{}, &rpcError{Code: "unavailable", Message: err.Error()}
	}
	return parseAACLCMedia(string(raw), playlistURL)
}

func parseAACLCMedia(body, baseURL string) (mutAACMedia, error) {
	sc := bufio.NewScanner(strings.NewReader(body))
	sc.Buffer(make([]byte, 64<<10), 1<<20)

	var out mutAACMedia
	var hasExplicitWidevine bool
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "#EXT-X-KEY:"):
			attrs := hls.ParseAttrs(strings.TrimPrefix(line, "#EXT-X-KEY:"))
			uri := attrs["URI"]
			if uri == "" {
				continue
			}
			format := strings.ToLower(attrs["KEYFORMAT"])
			isWV := strings.Contains(format, mutWidevineSysID)
			isFallback := format == "" && !strings.HasPrefix(uri, "skd://") && strings.Contains(uri, ",")
			if isWV || (!hasExplicitWidevine && isFallback) {
				if _, kid, ok := strings.Cut(uri, ","); ok && kid != "" {
					out.KeyURI = uri
					out.KID = kid
					if isWV {
						hasExplicitWidevine = true
					}
				}
			}
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			attrs := hls.ParseAttrs(strings.TrimPrefix(line, "#EXT-X-MAP:"))
			if u := attrs["URI"]; u != "" && out.MediaURI == "" {
				out.MediaURI = hls.ResolveURL(baseURL, u)
			}
		case strings.HasPrefix(line, "#EXTINF:"):
			raw := strings.TrimPrefix(line, "#EXTINF:")
			raw, _, _ = strings.Cut(raw, ",")
			if f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil && f > 0 {
				out.Duration += f
			}
		}
	}
	if err := sc.Err(); err != nil {
		return mutAACMedia{}, &rpcError{Code: "unavailable", Message: err.Error()}
	}
	if out.MediaURI == "" {
		return mutAACMedia{}, &rpcError{Code: "unavailable", Message: "AAC playlist has no media URI"}
	}
	if out.KeyURI == "" || out.KID == "" {
		return mutAACMedia{}, &rpcError{Code: "unavailable", Message: "AAC playlist has no Widevine key"}
	}
	return out, nil
}

func decodeBase64Flexible(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("invalid base64 key id")
}

func (p *mutAACPlayer) acquireContentKey(ctx context.Context, mut, adamID string, media mutAACMedia) (string, error) {
	kid, err := decodeBase64Flexible(media.KID)
	if err != nil || len(kid) == 0 {
		return "", &rpcError{Code: "unavailable", Message: "invalid Widevine key ID"}
	}
	kid16 := kid
	if len(kid16) > 16 {
		kid16 = kid16[len(kid16)-16:]
	}
	kidKey := hex.EncodeToString(kid16)

	p.mu.Lock()
	if cached, ok := p.wvKeys[kidKey]; ok && cached != "" {
		p.mu.Unlock()
		return cached, nil
	}
	p.mu.Unlock()

	session, err := widevine.NewSession(kid)
	if err != nil {
		return "", &rpcError{Code: "unavailable", Message: fmt.Sprintf("widevine challenge: %v", err)}
	}
	var out struct {
		FailureType     json.RawMessage `json:"failureType"`
		CustomerMessage string          `json:"customerMessage"`
		Status          int             `json:"status"`
		License         string          `json:"license"`
	}
	if err := p.postWebPlaybackJSON(ctx, p.webLicenseURL, mut, map[string]any{
		"challenge":      base64.StdEncoding.EncodeToString(session.Challenge),
		"uri":            media.KeyURI,
		"key-system":     "com.widevine.alpha",
		"adamId":         adamID,
		"isLibrary":      false,
		"user-initiated": true,
	}, &out); err != nil {
		return "", err
	}
	if err := classifyPlaybackFailure(out.FailureType, out.CustomerMessage); err != nil {
		return "", err
	}
	if strings.TrimSpace(out.License) == "" {
		return "", &rpcError{Code: "unavailable", Message: fmt.Sprintf("Apple Music sent no license (status %d)", out.Status)}
	}
	lic, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out.License))
	if err != nil {
		return "", &rpcError{Code: "unavailable", Message: fmt.Sprintf("decode license: %v", err)}
	}
	keys, err := session.Keys(lic)
	if err != nil {
		return "", &rpcError{Code: "unavailable", Message: fmt.Sprintf("parse license keys: %v", err)}
	}
	var chosen []byte
	for _, k := range keys {
		if k.Type != widevine.KeyTypeContent || len(k.Key) != 16 {
			continue
		}
		if chosen == nil {
			chosen = k.Key
		}
		if len(kid16) == 16 && bytes.Equal(k.KID, kid16) {
			chosen = k.Key
			break
		}
	}
	if len(chosen) != 16 {
		return "", &rpcError{Code: "unavailable", Message: "Apple Music sent no key for this song"}
	}
	keyHex := hex.EncodeToString(chosen)
	p.mu.Lock()
	p.wvKeys[kidKey] = keyHex
	p.saveCacheLocked()
	p.mu.Unlock()
	return keyHex, nil
}

type mutMediaStatusError struct{ code int }

func (e *mutMediaStatusError) Error() string { return fmt.Sprintf("AAC media HTTP %d", e.code) }

func isExpiredMediaErr(err error) bool {
	var se *mutMediaStatusError
	return errors.As(err, &se) && (se.code == http.StatusForbidden || se.code == http.StatusNotFound || se.code == http.StatusGone)
}

func (p *mutAACPlayer) allowedMediaURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	if p.allowInsecure && (u.Scheme == "http" || u.Scheme == "https") {
		return true
	}
	host := strings.ToLower(u.Hostname())
	return u.Scheme == "https" && (host == "apple.com" || strings.HasSuffix(host, ".apple.com"))
}

func (p *mutAACPlayer) openMedia(ctx context.Context, mediaURL string) (*http.Response, error) {
	if !p.allowedMediaURL(mediaURL) {
		return nil, errors.New("unexpected AAC media host")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", playerAgent)
	client := p.mediaHTTPCli
	if client == nil {
		client = newMUTStreamClient(p.httpCli)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, &mutMediaStatusError{code: resp.StatusCode}
	}
	return resp, nil
}

func (p *mutAACPlayer) handleStream(w http.ResponseWriter, r *http.Request) {
	id, ok := strings.CutSuffix(r.PathValue("file"), ".m4a")
	if !ok || !isCatalogTrackID(id) {
		http.Error(w, "invalid song", http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	song, hasSong := p.active[id]
	opened := p.opened[id]
	delete(p.opened, id)
	p.mu.Unlock()
	if !hasSong {
		http.Error(w, "unknown song", http.StatusNotFound)
		return
	}
	dec, err := ammp4.NewCENCDecrypter(song.key)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	ctx := r.Context()
	var resp *http.Response
	if opened != nil {
		if opened.timer != nil {
			opened.timer.Stop()
		}
		defer opened.cancel()
		stop := context.AfterFunc(ctx, opened.cancel)
		defer stop()
		resp = opened.res
	} else {
		resp, err = p.openMedia(ctx, song.media)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
	}
	defer resp.Body.Close()

	w.Header().Set("Content-Type", "audio/mp4")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)

	var prime uint64
	if song.seconds > 0 {
		prime = ammp4.AACPrimingSamples
	}
	err = ammp4.DecryptStream(
		ctx,
		bufio.NewReaderSize(resp.Body, 1<<20),
		w,
		func(int, bool) (ammp4.SampleDecrypter, error) { return dec, nil },
		ammp4.StreamOptions{
			Mode:            ammp4.OutputRefragment,
			DurationSeconds: song.seconds,
			PrimingSamples:  prime,
			OnFlush: func() {
				if flusher != nil {
					flusher.Flush()
				}
			},
		},
	)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("mut aac %s: %v", id, err)
		}
		panic(http.ErrAbortHandler)
	}
}

// pipeHandlerRoundTripper streams responses from an in-process http.Handler
// over an io.Pipe without binding a loopback TCP socket.
type pipeHandlerRoundTripper struct {
	handler http.Handler
}

func (rt *pipeHandlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, errors.New("nil request")
	}
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(req.Context())
	hreq := req.Clone(ctx)
	if hreq.URL != nil && hreq.RequestURI == "" {
		hreq.RequestURI = hreq.URL.RequestURI()
	}
	rw := &mutPipeResponseWriter{
		header: make(http.Header),
		pw:     pw,
		ready:  make(chan struct{}),
		isHead: hreq.Method == http.MethodHead,
	}
	stopCancel := context.AfterFunc(ctx, func() {
		err := ctx.Err()
		if err == nil {
			err = context.Canceled
		}
		_ = pw.CloseWithError(err)
	})
	go func() {
		defer func() {
			stopCancel()
			if rec := recover(); rec != nil {
				rw.finish(fmt.Errorf("mut aac panic: %v", rec))
				return
			}
			if err := ctx.Err(); err != nil {
				rw.finish(err)
				return
			}
			rw.finish(nil)
		}()
		rt.handler.ServeHTTP(rw, hreq)
	}()

	select {
	case <-rw.ready:
	case <-ctx.Done():
		cancel()
		_ = pr.Close()
		return nil, ctx.Err()
	}

	statusCode := rw.statusCode
	if statusCode == 0 {
		statusCode = http.StatusOK
	}
	hdr := rw.committedHeader
	contentLength := int64(-1)
	if cl := hdr.Get("Content-Length"); cl != "" {
		if n, err := strconv.ParseInt(cl, 10, 64); err == nil && n >= 0 {
			contentLength = n
		}
	}
	if rw.isHead {
		contentLength = 0
		_ = pr.Close()
	}
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", statusCode, http.StatusText(statusCode)),
		StatusCode:    statusCode,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        hdr,
		Body:          &mutCancelOnClose{ReadCloser: pr, cancel: cancel},
		ContentLength: contentLength,
		Request:       req,
	}, nil
}

type mutPipeResponseWriter struct {
	mu              sync.Mutex
	header          http.Header
	committedHeader http.Header
	statusCode      int
	wroteHeader     bool
	isHead          bool
	pw              *io.PipeWriter
	ready           chan struct{}
	readyOnce       sync.Once
}

func (w *mutPipeResponseWriter) Header() http.Header { return w.header }

func (w *mutPipeResponseWriter) WriteHeader(code int) {
	w.mu.Lock()
	if w.wroteHeader {
		w.mu.Unlock()
		return
	}
	w.wroteHeader = true
	w.statusCode = code
	w.committedHeader = w.header.Clone()
	w.mu.Unlock()
	w.readyOnce.Do(func() { close(w.ready) })
}

func (w *mutPipeResponseWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	if !w.wroteHeader {
		if w.header.Get("Content-Type") == "" && len(p) > 0 {
			w.header.Set("Content-Type", http.DetectContentType(p))
		}
		w.wroteHeader = true
		w.statusCode = http.StatusOK
		w.committedHeader = w.header.Clone()
		w.mu.Unlock()
		w.readyOnce.Do(func() { close(w.ready) })
	} else {
		w.mu.Unlock()
	}
	if w.isHead {
		return len(p), nil
	}
	return w.pw.Write(p)
}

func (w *mutPipeResponseWriter) Flush() { w.WriteHeader(http.StatusOK) }

func (w *mutPipeResponseWriter) finish(err error) {
	w.WriteHeader(http.StatusOK)
	if err != nil {
		_ = w.pw.CloseWithError(err)
		return
	}
	_ = w.pw.Close()
}

type mutCancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (r *mutCancelOnClose) Close() error {
	r.once.Do(r.cancel)
	return r.ReadCloser.Close()
}
