package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AMDL-Web/amcore-go/amhelper"
	"github.com/AMDL-Web/amcore-go/widevine"
	wrapperhost "github.com/AMDL-Web/amcore-go/wrapperhost"
)

const (
	remoteProtocolVersion = "2"
	maxJSONLLineBytes     = 4 << 20
	wvSessionTTL          = 5 * time.Minute
)

// rpcError carries one of the standard plugin error codes.
type rpcError struct {
	Code    string `json:"code"` // "signIn" | "setup" | "unavailable" | "unsupported" | "internal"
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Message }

type rpcRequest struct {
	ID     *int64          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type rpcResponse struct {
	ID     *int64    `json:"id,omitempty"`
	OK     bool      `json:"ok"`
	Result any       `json:"result,omitempty"`
	Error  *rpcError `json:"error,omitempty"`
}

type wvSessionEntry struct {
	session *widevine.Session
	kid     []byte
	created time.Time
}

// remoteServer implements the --remote JSONL stdio RPC server.
type remoteServer struct {
	out     io.Writer
	writeMu sync.Mutex

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	engine  *audioEngine
	wrapper *wrapperhost.Host
	httpCli *http.Client

	cfgMu          sync.Mutex
	audioQuality   string
	wrapperAccount string
	coversDir      string
	userToken      string
	devToken       string
	storefront     string

	wvMu       sync.Mutex
	wvSessions map[string]wvSessionEntry

	closeOnce sync.Once
}

func newRemoteServer(out io.Writer) (*remoteServer, error) {
	ctx, cancel := context.WithCancel(context.Background())
	wh, err := wrapperhost.New(wrapperhost.Options{})
	if err != nil {
		cancel()
		return nil, err
	}
	s := &remoteServer{
		out:          out,
		ctx:          ctx,
		cancel:       cancel,
		wrapper:      wh,
		httpCli:      &http.Client{Timeout: 60 * time.Second},
		audioQuality: "lossless",
		wvSessions:   map[string]wvSessionEntry{},
	}
	s.wrapper.Handle("GET /cover/{name}", s.handleCoverGet)
	s.engine = newAudioEngine(func(trackID string, posMs, durMs int64) {
		s.emitEvent(map[string]any{
			"event":    "ended",
			"trackId":  trackID,
			"position": posMs,
			"duration": durMs,
		})
	})
	return s, nil
}

func (s *remoteServer) Close() {
	s.closeOnce.Do(func() {
		s.cancel()
		s.engine.Close()
		s.wrapper.Close()
	})
}

func (s *remoteServer) writeJSONL(v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		log.Printf("marshal jsonl: %v", err)
		return
	}
	raw = append(raw, '\n')
	s.writeMu.Lock()
	_, _ = s.out.Write(raw)
	s.writeMu.Unlock()
}

func (s *remoteServer) emitEvent(ev map[string]any) {
	s.writeJSONL(ev)
}

func (s *remoteServer) replyOK(id *int64, result any) {
	s.writeJSONL(rpcResponse{ID: id, OK: true, Result: result})
}

func (s *remoteServer) replyErr(id *int64, err error) {
	var re *rpcError
	if !errors.As(err, &re) {
		var whe *wrapperhost.Error
		if errors.As(err, &whe) {
			re = &rpcError{Code: whe.Code, Message: whe.Message}
		} else {
			re = &rpcError{Code: "internal", Message: err.Error()}
		}
	}
	s.writeJSONL(rpcResponse{ID: id, OK: false, Error: re})
}

// Serve reads line-framed JSONL requests from in until EOF or shutdown.
func (s *remoteServer) Serve(in io.Reader) {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64<<10), maxJSONLLineBytes)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			s.replyErr(nil, &rpcError{Code: "internal", Message: "invalid JSON request: " + err.Error()})
			continue
		}
		if req.Method == "shutdown" {
			s.Close()
			s.replyOK(req.ID, map[string]any{"ok": true})
			break
		}
		if isSyncMethod(req.Method) {
			res, err := s.dispatch(req.Method, req.Params)
			if err != nil {
				s.replyErr(req.ID, err)
			} else {
				s.replyOK(req.ID, res)
			}
			continue
		}
		s.wg.Add(1)
		go func(r rpcRequest) {
			defer s.wg.Done()
			res, err := s.dispatch(r.Method, r.Params)
			if err != nil {
				s.replyErr(r.ID, err)
				return
			}
			s.replyOK(r.ID, res)
		}(req)
	}
	s.Close()
	s.wg.Wait()
}

// isSyncMethod reports whether method is fast and should execute inline on the
// JSONL reader loop to preserve strict FIFO ordering (e.g. configure before play,
// pause/resume/seek/volume in exact arrival order).
func isSyncMethod(method string) bool {
	switch method {
	case "hello", "configure", "prefetch", "pause", "resume", "seek", "volume",
		"state", "devices", "useDevice", "widevineChallenge", "widevineKeys", "wrapperLoginStart":
		return true
	default:
		return false
	}
}

func (s *remoteServer) dispatch(method string, raw json.RawMessage) (any, error) {
	switch method {
	case "hello":
		return map[string]any{
			"version":               remoteProtocolVersion,
			"platform":              runtime.GOOS,
			"arch":                  runtime.GOARCH,
			"localWrapperSupported": s.wrapper.LocalSupported(),
			"httpPort":              s.wrapper.LoopbackPort(),
			"httpSecret":            s.wrapper.LoopbackSecret(),
		}, nil

	case "configure":
		return s.handleConfigure(raw)
	case "play":
		return s.handlePlay(raw)
	case "prefetch":
		return s.handlePrefetch(raw)
	case "pause":
		trackID, pos, dur, was := pauseEngine(s.engine)
		return map[string]any{
			"trackId":    trackID,
			"position":   pos,
			"duration":   dur,
			"wasPlaying": was,
		}, nil
	case "resume":
		trackID, pos, dur, err := resumeEngine(s.engine)
		if err != nil {
			return nil, &rpcError{Code: "unavailable", Message: err.Error()}
		}
		return map[string]any{
			"trackId":  trackID,
			"position": pos,
			"duration": dur,
		}, nil
	case "seek":
		var p struct {
			Position int64 `json:"position"`
		}
		if err := decodeParams(raw, &p); err != nil {
			return nil, err
		}
		trackID, from, pos, dur, playing, err := seekEngine(s.engine, p.Position)
		if err != nil {
			return nil, &rpcError{Code: "unavailable", Message: err.Error()}
		}
		return map[string]any{
			"trackId":  trackID,
			"from":     from,
			"position": pos,
			"duration": dur,
			"playing":  playing,
		}, nil
	case "volume":
		var p struct {
			Percent float64 `json:"percent"`
		}
		if err := decodeParams(raw, &p); err != nil {
			return nil, err
		}
		vol := setVolumePercent(s.engine, p.Percent)
		return map[string]any{"volume": vol}, nil
	case "state":
		return playbackState(s.engine), nil
	case "devices":
		return map[string]any{
			"devices": []map[string]any{
				{"id": "default", "name": "System Audio Output", "active": true},
			},
		}, nil
	case "useDevice":
		var p struct {
			DeviceID string `json:"deviceId"`
		}
		_ = decodeParams(raw, &p)
		return map[string]any{"ok": true}, nil
	case "widevineChallenge":
		return s.handleWidevineChallenge(raw)
	case "widevineKeys":
		return s.handleWidevineKeys(raw)
	case "token":
		var p struct {
			Account string `json:"account"`
		}
		_ = decodeParams(raw, &p)
		acct := strings.TrimSpace(p.Account)
		if acct == "" {
			s.cfgMu.Lock()
			acct = s.wrapperAccount
			s.cfgMu.Unlock()
		}
		tok, err := s.wrapper.Token(s.ctx, acct)
		if err != nil {
			return nil, err
		}
		return tok, nil
	case "accounts":
		accts, mode, err := s.wrapper.Accounts(s.ctx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"accounts": accts, "mode": mode}, nil
	case "wrapperStatus":
		st, err := s.wrapper.Status(s.ctx)
		if err != nil {
			return st, nil
		}
		return st, nil
	case "wrapperLoginStart":
		loginURL, sid, err := s.wrapper.StartLogin()
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"loginUrl":  loginURL,
			"sessionId": sid,
		}, nil
	case "wrapperLoginWait":
		var p struct {
			SessionID string `json:"sessionId"`
			TimeoutMs int64  `json:"timeoutMs"`
		}
		if err := decodeParams(raw, &p); err != nil {
			return nil, err
		}
		return s.wrapper.WaitLogin(s.ctx, p.SessionID, time.Duration(p.TimeoutMs)*time.Millisecond)
	case "cover":
		var p struct {
			Name    string `json:"name"`
			URL     string `json:"url"`
			Cookies string `json:"cookies"`
		}
		if err := decodeParams(raw, &p); err != nil {
			return nil, err
		}
		u, err := s.fetchAndStoreCover(s.ctx, p.Name, p.URL, p.Cookies)
		if err != nil {
			return nil, err
		}
		return map[string]any{"url": u}, nil
	case "wake":
		if err := s.wrapper.Wake(s.ctx); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	default:
		return nil, &rpcError{Code: "unsupported", Message: "unknown method: " + method}
	}
}

func (s *remoteServer) handleConfigure(raw json.RawMessage) (any, error) {
	var p struct {
		DataDir         string `json:"dataDir"`
		PluginDir       string `json:"pluginDir"`
		WrapperMode     string `json:"wrapperMode"`
		WrapperURL      string `json:"wrapperUrl"`
		WrapperKey      string `json:"wrapperKey"`
		WrapperAccount  string `json:"wrapperAccount"`
		AudioQuality    string `json:"audioQuality"`
		SoundCheck      *bool  `json:"soundCheck"`
		MatchSampleRate *bool  `json:"matchSampleRate"`
		UserToken       string `json:"userToken"`
		DevToken        string `json:"devToken"`
		Storefront      string `json:"storefront"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	s.cfgMu.Lock()
	if strings.TrimSpace(p.AudioQuality) != "" {
		s.audioQuality = strings.ToLower(strings.TrimSpace(p.AudioQuality))
	}
	s.wrapperAccount = strings.TrimSpace(p.WrapperAccount)
	if p.UserToken != "" {
		s.userToken = p.UserToken
	}
	if p.DevToken != "" {
		s.devToken = p.DevToken
	}
	if p.Storefront != "" {
		s.storefront = p.Storefront
	}
	s.cfgMu.Unlock()

	if p.DataDir != "" {
		s.cfgMu.Lock()
		s.coversDir = filepath.Join(p.DataDir, "covers")
		s.cfgMu.Unlock()
	}
	sc := false
	if p.SoundCheck != nil {
		sc = *p.SoundCheck
	}
	msr := false
	if p.MatchSampleRate != nil {
		msr = *p.MatchSampleRate
	}
	s.engine.Configure(sc, msr)

	artifactRoots := []string{}
	if strings.TrimSpace(p.PluginDir) != "" {
		artifactRoots = append(artifactRoots, p.PluginDir)
	}
	if err := s.wrapper.Configure(wrapperhost.Config{
		DataDir:       p.DataDir,
		ArtifactRoots: artifactRoots,
		Mode:          p.WrapperMode,
		RemoteURL:     p.WrapperURL,
		RemoteKey:     p.WrapperKey,
	}); err != nil {
		return nil, &rpcError{Code: "setup", Message: err.Error()}
	}
	return map[string]any{"ok": true}, nil
}

type streamParams struct {
	TrackID       string `json:"trackId"`
	AdamID        string `json:"adamId"`
	Position      int64  `json:"position"`
	Generation    int64  `json:"generation"`
	Kind          string `json:"kind"` // "alac" | "aac" | "upload"
	EnhancedHLS   string `json:"enhancedHls"`
	AACURL        string `json:"aacUrl"`
	AACKeyHex     string `json:"aacKeyHex"`
	UploadURL     string `json:"uploadUrl"`
	UploadCookies string `json:"uploadCookies"`
	Duration      int64  `json:"duration"`
	Codec         string `json:"codec"`
	MaxRate       int    `json:"maxRate"`
	MaxBits       int    `json:"maxBits"`
	AudioQuality  string `json:"audioQuality"`
}

func (p *streamParams) effectiveKind() string {
	k := strings.ToLower(strings.TrimSpace(p.Kind))
	if k != "" {
		return k
	}
	switch {
	case strings.TrimSpace(p.UploadURL) != "":
		return "upload"
	case strings.TrimSpace(p.AACURL) != "":
		return "aac"
	default:
		return "alac"
	}
}

func (p *streamParams) effectiveID() string {
	return firstNonEmpty(p.AdamID, p.TrackID)
}

func (p *streamParams) cacheKey(quality string) string {
	return fmt.Sprintf("%s|%s|%s|%s|%d|%d|%s|%s",
		p.TrackID, p.effectiveKind(), quality, p.Codec, p.MaxRate, p.MaxBits, p.AACURL, p.UploadURL)
}

func (s *remoteServer) handlePlay(raw json.RawMessage) (any, error) {
	var p streamParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if p.TrackID == "" {
		return nil, &rpcError{Code: "unavailable", Message: "trackId is required"}
	}
	if !s.engine.BeginGeneration(p.Generation) {
		return nil, &rpcError{Code: "unavailable", Message: "play superseded by newer generation"}
	}

	quality := p.AudioQuality
	if quality == "" {
		s.cfgMu.Lock()
		quality = s.audioQuality
		s.cfgMu.Unlock()
	}
	key := p.cacheKey(quality)

	h := s.engine.ClaimAhead(key)
	if h == nil {
		var err error
		h, err = s.prepareHandle(s.ctx, p, quality, false)
		if err != nil {
			return nil, err
		}
	}
	if !s.engine.IsGenerationCurrent(p.Generation) {
		h.Close()
		return nil, &rpcError{Code: "unavailable", Message: "play superseded by newer generation"}
	}
	prevID, prevPos, wasPlaying, pos, dur, err := activate(s.engine, h, p.Position, p.Generation)
	if err != nil {
		return nil, &rpcError{Code: "unavailable", Message: err.Error()}
	}
	return map[string]any{
		"trackId":      p.TrackID,
		"position":     pos,
		"duration":     dur,
		"prevTrackId":  prevID,
		"prevPosition": prevPos,
		"wasPlaying":   wasPlaying,
		"format":       h.Format,
	}, nil
}

func (s *remoteServer) handlePrefetch(raw json.RawMessage) (any, error) {
	var p streamParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if p.TrackID == "" {
		return map[string]any{"ok": true}, nil
	}
	quality := p.AudioQuality
	if quality == "" {
		s.cfgMu.Lock()
		quality = s.audioQuality
		s.cfgMu.Unlock()
	}
	done := s.engine.Prefetch(s.ctx, func(ctx context.Context) (*trackHandle, error) {
		return s.prepareHandle(ctx, p, quality, true)
	})
	go func() {
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("prefetch %s: %v", p.TrackID, err)
		}
	}()
	return map[string]any{"ok": true}, nil
}

func (s *remoteServer) prepareHandle(ctx context.Context, p streamParams, quality string, ahead bool) (*trackHandle, error) {
	kind := p.effectiveKind()
	key := p.cacheKey(quality)

	switch kind {
	case "alac":
		h, err := s.prepareWrapperTrack(ctx, p, quality, key, ahead)
		if err == nil {
			return h, nil
		}
		// Seamless fallback to AAC-LC if caller also supplied webPlayback AAC params.
		if strings.TrimSpace(p.AACURL) != "" {
			return s.prepareAACTrack(ctx, p, key)
		}
		return nil, err
	case "aac":
		return s.prepareAACTrack(ctx, p, key)
	case "upload":
		return s.prepareUploadTrack(ctx, p, key)
	default:
		return nil, &rpcError{Code: "unsupported", Message: "unsupported stream kind: " + kind}
	}
}

func (s *remoteServer) prepareWrapperTrack(ctx context.Context, p streamParams, quality, key string, ahead bool) (*trackHandle, error) {
	if _, err := s.wrapper.Endpoint(ctx); err != nil {
		return nil, err
	}
	base, err := s.wrapper.AmhelperBase()
	if err != nil {
		return nil, &rpcError{Code: "internal", Message: err.Error()}
	}
	id := p.effectiveID()
	q := url.Values{}
	if p.EnhancedHLS != "" {
		q.Set("master", p.EnhancedHLS)
	}
	if ahead {
		q.Set("ahead", "1")
	}
	codec, maxRate, maxBits, device := p.Codec, p.MaxRate, p.MaxBits, false
	if codec == "" && maxRate == 0 && maxBits == 0 {
		switch quality {
		case "hires":
			maxRate, maxBits, device = 192000, 24, true
		case "lossless":
			maxRate, maxBits = 48000, 24
		case "atmos-headphones":
			codec = "binaural"
		case "atmos-speakers":
			codec = "downmix"
		case "efficient":
			codec = "heaac"
		default:
			maxRate, maxBits = 48000, 24
		}
	}
	if codec != "" {
		q.Set("codec", codec)
	}
	if maxRate > 0 {
		q.Set("maxRate", strconv.Itoa(maxRate))
	}
	if maxBits > 0 {
		q.Set("maxBits", strconv.Itoa(maxBits))
	}
	if device {
		q.Set("device", "1")
	}

	prepURL := base + "/prepare/" + url.PathEscape(id)
	if enc := q.Encode(); enc != "" {
		prepURL += "?" + enc
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, prepURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.httpCli.Do(req)
	if err != nil {
		return nil, &rpcError{Code: "unavailable", Message: err.Error()}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return nil, parseHelperError(resp.StatusCode, body)
	}
	var prep struct {
		Codec      string             `json:"codec"`
		SampleRate int                `json:"sampleRate"`
		BitDepth   int                `json:"bitDepth"`
		Loudness   *amhelper.Loudness `json:"loudness"`
	}
	_ = json.Unmarshal(body, &prep)

	songURL := base + "/song/" + url.PathEscape(id) + ".m4a"
	if enc := q.Encode(); enc != "" {
		songURL += "?" + enc
	}
	fmtInfo := audioFormat{
		Codec:      firstNonEmpty(prep.Codec, "alac"),
		SampleRate: prep.SampleRate,
		BitDepth:   prep.BitDepth,
	}
	return openStream(s.engine, ctx, key, p.TrackID, songURL, nil, p.Duration, prep.Loudness, fmtInfo)
}

func (s *remoteServer) prepareAACTrack(ctx context.Context, p streamParams, key string) (*trackHandle, error) {
	if strings.TrimSpace(p.AACURL) == "" {
		return nil, &rpcError{Code: "unavailable", Message: "aacUrl is required"}
	}
	// If no key is provided, stream the unencrypted .m4a directly (also used in unit tests).
	if strings.TrimSpace(p.AACKeyHex) == "" {
		return openStream(s.engine, ctx, key, p.TrackID, p.AACURL, nil, p.Duration, nil, audioFormat{
			Codec: "aac",
		})
	}
	base, err := s.wrapper.AmhelperBase()
	if err != nil {
		return nil, &rpcError{Code: "internal", Message: err.Error()}
	}
	id := p.effectiveID()
	payload, _ := json.Marshal(map[string]any{
		"media":   p.AACURL,
		"key":     strings.TrimSpace(p.AACKeyHex),
		"seconds": float64(p.Duration) / 1000.0,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/aac/"+url.PathEscape(id), bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpCli.Do(req)
	if err != nil {
		return nil, &rpcError{Code: "unavailable", Message: err.Error()}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return nil, parseHelperError(resp.StatusCode, body)
	}
	var reg struct {
		Loudness *amhelper.Loudness `json:"loudness"`
	}
	_ = json.Unmarshal(body, &reg)

	streamURL := base + "/aac/" + url.PathEscape(id) + ".m4a"
	return openStream(s.engine, ctx, key, p.TrackID, streamURL, nil, p.Duration, reg.Loudness, audioFormat{
		Codec: "aac",
	})
}

func (s *remoteServer) prepareUploadTrack(ctx context.Context, p streamParams, key string) (*trackHandle, error) {
	if strings.TrimSpace(p.UploadURL) == "" {
		return nil, &rpcError{Code: "unavailable", Message: "uploadUrl is required"}
	}
	if strings.TrimSpace(p.UploadCookies) != "" {
		hdr := http.Header{"Cookie": {p.UploadCookies}}
		return openStream(s.engine, ctx, key, p.TrackID, p.UploadURL, hdr, p.Duration, nil, audioFormat{Codec: "aac"})
	}
	base, err := s.wrapper.AmhelperBase()
	if err != nil {
		return nil, &rpcError{Code: "internal", Message: err.Error()}
	}
	id := p.effectiveID()
	payload, _ := json.Marshal(map[string]string{"url": p.UploadURL})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/upload/"+url.PathEscape(id), bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpCli.Do(req)
	if err != nil {
		return nil, &rpcError{Code: "unavailable", Message: err.Error()}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		// Fall back to direct streaming if uploadUrl is a non-blobstore URL (e.g. local test server).
		return openStream(s.engine, ctx, key, p.TrackID, p.UploadURL, nil, p.Duration, nil, audioFormat{Codec: "aac"})
	}
	_ = body
	streamURL := base + "/upload/" + url.PathEscape(id) + ".m4a"
	return openStream(s.engine, ctx, key, p.TrackID, streamURL, nil, p.Duration, nil, audioFormat{Codec: "aac"})
}

func (s *remoteServer) handleWidevineChallenge(raw json.RawMessage) (any, error) {
	var p struct {
		KID  string `json:"kid"`
		PSSH string `json:"pssh"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	var (
		sess *widevine.Session
		kid  []byte
		err  error
	)
	switch {
	case strings.TrimSpace(p.PSSH) != "":
		b, derr := decodeBase64Flexible(p.PSSH)
		if derr != nil {
			return nil, &rpcError{Code: "unavailable", Message: "invalid pssh base64"}
		}
		sess, err = widevine.NewSessionFromPSSH(b)
		if len(b) >= 16 {
			kid = b[len(b)-16:]
		}
	case strings.TrimSpace(p.KID) != "":
		b, derr := decodeKIDOrPSSH(p.KID)
		if derr != nil {
			return nil, &rpcError{Code: "unavailable", Message: derr.Error()}
		}
		if len(b) == 16 {
			kid = b
			sess, err = widevine.NewSession(b)
		} else {
			if len(b) >= 16 {
				kid = b[len(b)-16:]
			}
			sess, err = widevine.NewSessionFromPSSH(b)
		}
	default:
		return nil, &rpcError{Code: "unavailable", Message: "kid or pssh is required"}
	}
	if err != nil {
		return nil, &rpcError{Code: "internal", Message: err.Error()}
	}
	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return nil, err
	}
	sid := hex.EncodeToString(idBytes[:])
	now := time.Now()
	s.wvMu.Lock()
	for k, v := range s.wvSessions {
		if now.Sub(v.created) > wvSessionTTL {
			delete(s.wvSessions, k)
		}
	}
	s.wvSessions[sid] = wvSessionEntry{session: sess, kid: kid, created: now}
	s.wvMu.Unlock()

	return map[string]any{
		"sessionId": sid,
		"challenge": base64.StdEncoding.EncodeToString(sess.Challenge),
	}, nil
}

func (s *remoteServer) handleWidevineKeys(raw json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"sessionId"`
		License   string `json:"license"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	lic, err := decodeBase64Flexible(p.License)
	if err != nil || len(lic) == 0 {
		return nil, &rpcError{Code: "unavailable", Message: "invalid license base64"}
	}
	s.wvMu.Lock()
	ent, ok := s.wvSessions[p.SessionID]
	delete(s.wvSessions, p.SessionID)
	s.wvMu.Unlock()
	if !ok || time.Since(ent.created) > wvSessionTTL {
		return nil, &rpcError{Code: "unavailable", Message: "widevine session not found or expired"}
	}
	keys, err := ent.session.Keys(lic)
	if err != nil {
		return nil, &rpcError{Code: "unavailable", Message: err.Error()}
	}
	var content []widevine.Key
	for _, k := range keys {
		if k.Type == 2 {
			content = append(content, k)
		}
	}
	if len(content) == 0 {
		return nil, &rpcError{Code: "unavailable", Message: "license contained no content key"}
	}
	chosen := content[0]
	if len(ent.kid) == 16 {
		for _, k := range content {
			if bytes.Equal(k.KID, ent.kid) {
				chosen = k
				break
			}
		}
	}
	return map[string]any{
		"keyHex": hex.EncodeToString(chosen.Key),
	}, nil
}

func decodeBase64Flexible(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, ","); strings.HasPrefix(s, "data:") && idx >= 0 {
		s = s[idx+1:]
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawURLEncoding.DecodeString(s)
}

func decodeKIDOrPSSH(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if len(s) == 32 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == 16 {
			return b, nil
		}
	}
	b, err := decodeBase64Flexible(s)
	if err != nil || len(b) < 16 {
		return nil, errors.New("invalid kid/pssh encoding")
	}
	return b, nil
}

func decodeParams(raw json.RawMessage, out any) error {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return &rpcError{Code: "internal", Message: "invalid params: " + err.Error()}
	}
	return nil
}

func parseHelperError(status int, body []byte) *rpcError {
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &e)
	msg := e.Message
	if msg == "" {
		msg = fmt.Sprintf("amhelper HTTP %d", status)
	}
	switch e.Code {
	case "account":
		return &rpcError{Code: "signIn", Message: msg}
	case "wrapper":
		return &rpcError{Code: "setup", Message: msg}
	case "media":
		return &rpcError{Code: "media", Message: msg}
	case "noALAC":
		return &rpcError{Code: "unavailable", Message: msg}
	default:
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return &rpcError{Code: "signIn", Message: msg}
		}
		return &rpcError{Code: "unavailable", Message: msg}
	}
}
