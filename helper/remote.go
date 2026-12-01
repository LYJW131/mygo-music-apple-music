package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	activity "github.com/AMDL-Web/amcore-go/activity"
	playback "github.com/AMDL-Web/amcore-go/playback"
	player "github.com/AMDL-Web/amcore-go/player"
	wrapperhost "github.com/AMDL-Web/amcore-go/wrapperhost"
)

const (
	remoteProtocolVersion = "2"
	maxJSONLLineBytes     = 4 << 20
	wvSessionTTL          = 5 * time.Minute
)

// playPrepareTimeout bounds stream resolution (including waiting on a native
// runtime upgrade) below the TypeScript client's 30s default RPC timeout so a
// timed-out play request can never activate playback after the app gave up.
var playPrepareTimeout = 25 * time.Second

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

// remoteServer implements the --remote JSONL stdio RPC server.
type remoteServer struct {
	out     io.Writer
	writeMu sync.Mutex

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	engine   *audioEngine
	wrapper  *wrapperhost.Host
	httpCli  *http.Client
	resolver *playback.Resolver
	reporter *activity.Reporter

	cfgMu               sync.Mutex
	audioQuality        string
	wrapperAccount      string
	manualUserToken     bool
	coversDir           string
	dataDir             string
	pluginDir           string
	localWrapperWanted  bool
	needsRuntimeUpgrade bool
	userToken           string
	devToken            string
	storefront          string
	listenHistory       bool

	rtUpgradeMu sync.Mutex
	rtUpgrade   *runtimeUpgradeFlight

	coverMu       sync.Mutex
	coverSources  map[string]coverSource
	coverInflight map[string]*coverFlight

	closeOnce sync.Once
}

type runtimeUpgradeFlight struct {
	dataDir string
	done    chan struct{}
	err     error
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
	}
	s.wrapper.Handle("GET /cover/{name}", s.handleCoverGet)
	s.engine = newAudioEngine(func(trackID string, posMs, durMs int64) {
		if s.reporter != nil {
			s.reporter.End(trackID, time.Duration(posMs)*time.Millisecond, activity.EndNaturalEnd, time.Duration(durMs)*time.Millisecond)
		}
		s.emitEvent(map[string]any{
			"event":    "ended",
			"trackId":  trackID,
			"position": posMs,
			"duration": durMs,
		})
	})
	s.reporter = activity.New(activity.Config{
		HTTPClient: s.httpCli,
		DeveloperToken: func(context.Context) (string, error) {
			s.cfgMu.Lock()
			tok := s.devToken
			s.cfgMu.Unlock()
			return tok, nil
		},
		MediaUserToken: func(context.Context) (string, error) {
			s.cfgMu.Lock()
			tok := s.userToken
			s.cfgMu.Unlock()
			return tok, nil
		},
		Storefront: func(context.Context) (string, error) {
			s.cfgMu.Lock()
			sf := s.storefront
			s.cfgMu.Unlock()
			return sf, nil
		},
		Enabled: func() bool {
			s.cfgMu.Lock()
			on := s.listenHistory
			s.cfgMu.Unlock()
			return on
		},
		OnError: func(err error) { log.Printf("reporting a play: %v", err) },
	})
	return s, nil
}

func (s *remoteServer) Close() {
	s.closeOnce.Do(func() {
		s.cancel()
		if s.reporter != nil {
			s.reporter.Flush(2 * time.Second)
		}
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

// remoteWrapperError makes a network failure of the configured remote wrapper
// a setup error. In particular it never falls through to the local wrapper:
// the TypeScript side configures exactly one effective mode.
func (s *remoteServer) remoteWrapperError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	if s.wrapper.Mode() != "remote" {
		return err
	}
	var coded *wrapperhost.Error
	if errors.As(err, &coded) {
		return err
	}
	return &rpcError{Code: "setup", Message: "can't reach the wrapper; check the wrapper address and key"}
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
		"state", "devices", "useDevice", "wrapperLoginStart":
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
			"localWrapperSupported": s.wrapper.LocalSupported() || nativeRuntimeDownloadSupported(),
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
		if was && s.reporter != nil {
			s.reporter.Pause(trackID, time.Duration(pos)*time.Millisecond, time.Duration(dur)*time.Millisecond)
		}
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
		if s.reporter != nil {
			s.reporter.Resume(activity.Song{ID: trackID, Duration: time.Duration(dur) * time.Millisecond}, time.Duration(pos)*time.Millisecond)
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
		if playing && s.reporter != nil {
			s.reporter.Seek(trackID, time.Duration(from)*time.Millisecond, time.Duration(pos)*time.Millisecond, time.Duration(dur)*time.Millisecond)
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
	case "resolve":
		return s.handleResolve(raw)
	case "token":
		var p struct {
			Account string `json:"account"`
		}
		_ = decodeParams(raw, &p)
		if err := s.ensureNativeRuntimeForLocal(s.ctx); err != nil {
			return nil, &rpcError{Code: "unavailable", Message: err.Error()}
		}
		acct := strings.TrimSpace(p.Account)
		if acct == "" {
			s.cfgMu.Lock()
			acct = s.wrapperAccount
			s.cfgMu.Unlock()
		}
		tok, err := s.wrapper.Token(s.ctx, acct)
		if err != nil {
			return nil, s.remoteWrapperError(err)
		}
		return map[string]any{
			"token":     tok.Token,
			"region":    tok.Region,
			"account":   tok.Account,
			"source":    tok.Source,
			"next":      tok.Next,
			"refreshAt": time.Now().Add(wrapperhost.TokenRefreshDelay(tok.Next, time.Now())).UnixMilli(),
		}, nil
	case "accounts":
		if err := s.ensureNativeRuntimeForLocal(s.ctx); err != nil {
			return nil, &rpcError{Code: "unavailable", Message: err.Error()}
		}
		accts, mode, err := s.wrapper.Accounts(s.ctx)
		if err != nil {
			return nil, s.remoteWrapperError(err)
		}
		return map[string]any{"accounts": accts, "mode": mode}, nil
	case "wrapperStatus":
		st, err := s.wrapper.Status(s.ctx)
		if err != nil {
			return st, nil
		}
		return st, nil
	case "wrapperSignIn":
		var p struct {
			Language string `json:"language"`
		}
		_ = decodeParams(raw, &p)
		out, err := s.wrapper.ShowSignIn(s.ctx, p.Language)
		if err != nil {
			return nil, err
		}
		return out, nil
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
	case "coverRegister":
		var p struct {
			Items []coverRegisterItem `json:"items"`
		}
		if err := decodeParams(raw, &p); err != nil {
			return nil, err
		}
		return map[string]any{"baseUrl": s.registerCovers(p.Items)}, nil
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
		if err := s.ensureNativeRuntimeForLocal(s.ctx); err != nil {
			return nil, &rpcError{Code: "unavailable", Message: err.Error()}
		}
		if err := s.wrapper.Wake(s.ctx); err != nil {
			return nil, s.remoteWrapperError(err)
		}
		return map[string]any{"ok": true}, nil
	default:
		return nil, &rpcError{Code: "unsupported", Message: "unknown method: " + method}
	}
}

func (s *remoteServer) handleConfigure(raw json.RawMessage) (any, error) {
	var p struct {
		DataDir          string `json:"dataDir"`
		PluginDir        string `json:"pluginDir"`
		WrapperMode      string `json:"wrapperMode"`
		WrapperURL       string `json:"wrapperUrl"`
		WrapperKey       string `json:"wrapperKey"`
		WrapperAccount   string `json:"wrapperAccount"`
		ManualUserToken  bool   `json:"manualUserToken"`
		AudioQuality     string `json:"audioQuality"`
		SoundCheck       *bool  `json:"soundCheck"`
		MatchSampleRate  *bool  `json:"matchSampleRate"`
		UserToken        string `json:"userToken"`
		DevToken         string `json:"devToken"`
		Storefront       string `json:"storefront"`
		ListeningHistory *bool  `json:"listeningHistory"`
		SongCacheMB      int    `json:"songCacheMB"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	s.cfgMu.Lock()
	if strings.TrimSpace(p.AudioQuality) != "" {
		s.audioQuality = strings.ToLower(strings.TrimSpace(p.AudioQuality))
	}
	s.wrapperAccount = strings.TrimSpace(p.WrapperAccount)
	s.manualUserToken = p.ManualUserToken
	if p.UserToken != "" {
		s.userToken = p.UserToken
	}
	if p.DevToken != "" {
		s.devToken = p.DevToken
	}
	if p.Storefront != "" {
		s.storefront = p.Storefront
	}
	if p.ListeningHistory != nil {
		s.listenHistory = *p.ListeningHistory
	} else {
		s.listenHistory = true
	}
	if strings.TrimSpace(p.UserToken) == "" {
		s.userToken = ""
	}
	s.cfgMu.Unlock()

	if p.DataDir != "" {
		s.cfgMu.Lock()
		s.coversDir = p.DataDir
		s.cfgMu.Unlock()
		useSongCache(s.engine, p.DataDir, p.SongCacheMB)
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
	if strings.TrimSpace(p.PluginDir) != "" && !hasRejectedBundledNativeRuntime(p.PluginDir) {
		artifactRoots = append(artifactRoots, p.PluginDir)
	}
	var signInCmd []string
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		signInCmd = []string{exe, "--signin-window"}
		if strings.TrimSpace(p.DataDir) != "" {
			signInCmd = append(signInCmd, "--data-dir", p.DataDir)
		}
		if strings.TrimSpace(p.PluginDir) != "" {
			signInCmd = append(signInCmd, "--plugin-dir", p.PluginDir)
		}
	}
	mode := strings.ToLower(strings.TrimSpace(p.WrapperMode))
	localWanted := mode != "remote" && mode != "none" && strings.TrimSpace(p.WrapperURL) == ""
	removedStale := false
	if localWanted && p.DataDir != "" && nativeRuntimeDownloadSupported() {
		// Remove any outdated v1 native-runtime cache before wrapperhost scans
		// DataDir so wrapperhost v0.2 never launches a v1 binary with CLI v2 flags.
		removedStale = invalidateStaleNativeRuntimeCache(p.DataDir)
	}
	s.cfgMu.Lock()
	dataDirChanged := s.dataDir != p.DataDir
	s.dataDir = p.DataDir
	s.pluginDir = p.PluginDir
	s.localWrapperWanted = localWanted
	if !localWanted || p.DataDir == "" {
		s.needsRuntimeUpgrade = false
	} else if dataDirChanged {
		s.needsRuntimeUpgrade = removedStale
	} else if removedStale {
		s.needsRuntimeUpgrade = true
	}
	s.cfgMu.Unlock()

	if err := s.wrapper.Configure(wrapperhost.Config{
		DataDir:             p.DataDir,
		ArtifactRoots:       artifactRoots,
		SignInWindowCommand: signInCmd,
		Mode:                p.WrapperMode,
		RemoteURL:           p.WrapperURL,
		RemoteKey:           p.WrapperKey,
	}); err != nil {
		return nil, &rpcError{Code: "setup", Message: err.Error()}
	}
	resolver, err := s.newPlaybackResolver(p.DataDir)
	if err != nil {
		return nil, &rpcError{Code: "internal", Message: err.Error()}
	}
	s.cfgMu.Lock()
	s.resolver = resolver
	s.cfgMu.Unlock()
	return map[string]any{"ok": true}, nil
}

// ensureNativeRuntimeForLocal seamlessly downloads the protocol v2 native
// runtime for existing local-wrapper listeners upgrading from v1 (who either
// had a stale v1 cache pruned or already have signed-in local accounts), while
// leaving fresh sign-ins to the interactive sign-in window's progress UI.
func (s *remoteServer) ensureNativeRuntimeForLocal(ctx context.Context) error {
	if !nativeRuntimeDownloadSupported() {
		return nil
	}
	s.cfgMu.Lock()
	dataDir := s.dataDir
	pluginDir := s.pluginDir
	localWanted := s.localWrapperWanted
	needsUpgrade := s.needsRuntimeUpgrade
	s.cfgMu.Unlock()

	if !localWanted || dataDir == "" {
		return nil
	}
	if nativeRuntimeInstalled(dataDir, pluginDir) {
		if needsUpgrade {
			s.cfgMu.Lock()
			if s.dataDir == dataDir {
				s.needsRuntimeUpgrade = false
			}
			s.cfgMu.Unlock()
		}
		return nil
	}
	if !needsUpgrade && !hasLocalWrapperAccounts(dataDir) {
		return nil
	}

	s.rtUpgradeMu.Lock()
	flight := s.rtUpgrade
	if flight == nil || flight.dataDir != dataDir {
		flight = &runtimeUpgradeFlight{
			dataDir: dataDir,
			done:    make(chan struct{}),
		}
		s.rtUpgrade = flight
		s.wg.Add(1)
		go func(f *runtimeUpgradeFlight) {
			defer s.wg.Done()
			err := upgradeCachedNativeRuntime(s.ctx, f.dataDir)
			f.err = err
			s.rtUpgradeMu.Lock()
			if s.rtUpgrade == f {
				s.rtUpgrade = nil
			}
			s.rtUpgradeMu.Unlock()
			if err == nil {
				s.cfgMu.Lock()
				if s.dataDir == f.dataDir {
					s.needsRuntimeUpgrade = false
				}
				s.cfgMu.Unlock()
			} else if !errors.Is(err, context.Canceled) {
				log.Printf("auto-upgrade native runtime: %v", err)
			}
			close(f.done)
		}(flight)
	}
	s.rtUpgradeMu.Unlock()

	select {
	case <-flight.done:
		return flight.err
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return &rpcError{Code: "unavailable", Message: "updating built-in lossless runtime in background; try again shortly"}
		}
		return ctx.Err()
	}
}

type streamParams struct {
	TrackID      string `json:"trackId"`
	Kind         string `json:"kind"` // "catalog" | "library" | "upload"
	Quality      string `json:"quality"`
	Position     int64  `json:"position"`
	Generation   int64  `json:"generation"`
	AudioQuality string `json:"audioQuality"`
	Ahead        bool   `json:"ahead"`
	Activity     *struct {
		Type    int            `json:"type"`
		IDs     map[string]any `json:"ids"`
		Feature string         `json:"feature"`
	} `json:"activity,omitempty"`
	PrevEndReason int `json:"prevEndReason,omitempty"`
	// URL and Duration are the direct-stream test hook used by the helper's
	// engine tests; production resolution never sends them.
	URL      string `json:"url,omitempty"`
	Duration int64  `json:"duration,omitempty"`
}

func (p *streamParams) effectiveKind() playback.Kind {
	switch strings.ToLower(strings.TrimSpace(p.Kind)) {
	case string(playback.KindUpload):
		return playback.KindUpload
	case string(playback.KindLibrary):
		return playback.KindLibrary
	default:
		if strings.HasPrefix(p.TrackID, "i.") {
			return playback.KindUpload
		}
		return playback.KindCatalog
	}
}

func (p *streamParams) cacheKey(quality string) string {
	return fmt.Sprintf("%s|%s|%s", p.TrackID, p.effectiveKind(), quality)
}

func activityContainer(p *streamParams) activity.Container {
	if p.Activity == nil {
		return activity.Container{}
	}
	return activity.Container{Type: p.Activity.Type, IDs: p.Activity.IDs, Feature: p.Activity.Feature}
}

func endReasonOrDefault(code int) int {
	switch code {
	case activity.EndSkippedForward, activity.EndSkippedBackward, activity.EndChangedItem, activity.EndNaturalEnd, activity.EndPaused, activity.EndExited:
		return code
	default:
		return activity.EndOther
	}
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

	resolveCtx, cancelResolve := context.WithTimeout(s.ctx, playPrepareTimeout)
	defer cancelResolve()

	h := s.engine.ClaimAhead(s.ctx, key)
	if h == nil {
		var err error
		h, err = s.prepareHandle(s.ctx, resolveCtx, p, quality, false)
		if err != nil {
			return nil, err
		}
	}
	if resolveCtx.Err() != nil {
		h.Close()
		return nil, &rpcError{Code: "unavailable", Message: "play preparation timed out"}
	}
	if !s.engine.IsGenerationCurrent(p.Generation) {
		h.Close()
		return nil, &rpcError{Code: "unavailable", Message: "play superseded by newer generation"}
	}
	act, err := s.engine.Activate(h, player.ActivationRequest{
		Position:   time.Duration(p.Position) * time.Millisecond,
		Generation: p.Generation,
	})
	if err != nil {
		return nil, &rpcError{Code: "unavailable", Message: err.Error()}
	}
	if s.reporter != nil {
		if act.PreviousTrackID != "" && act.WasPlaying && act.PreviousTrackID != p.TrackID {
			s.reporter.End(act.PreviousTrackID, act.PreviousPosition, endReasonOrDefault(p.PrevEndReason), 0)
		}
		s.reporter.Start(activity.Song{ID: p.TrackID, Duration: act.Duration, Container: activityContainer(&p)}, act.Position, false)
	}
	return map[string]any{
		"trackId":      p.TrackID,
		"position":     act.Position.Milliseconds(),
		"duration":     act.Duration.Milliseconds(),
		"prevTrackId":  act.PreviousTrackID,
		"prevPosition": act.PreviousPosition.Milliseconds(),
		"wasPlaying":   act.WasPlaying,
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
	key := p.cacheKey(quality)
	done := s.engine.Prefetch(s.ctx, key, func(ctx context.Context) (*trackHandle, error) {
		return s.prepareHandle(ctx, ctx, p, quality, true)
	})
	go func() {
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("prefetch %s: %v", p.TrackID, err)
		}
	}()
	return map[string]any{"ok": true}, nil
}

func (s *remoteServer) playbackResolver() (*playback.Resolver, error) {
	s.cfgMu.Lock()
	r := s.resolver
	s.cfgMu.Unlock()
	if r == nil {
		return nil, &rpcError{Code: "setup", Message: "amhelper is not configured yet"}
	}
	return r, nil
}

func (s *remoteServer) newPlaybackResolver(dataDir string) (*playback.Resolver, error) {
	return playback.New(playback.Config{
		HTTPClient: s.httpCli,
		DeveloperTokenProvider: func(ctx context.Context, forceRefresh bool) (string, time.Time, error) {
			s.cfgMu.Lock()
			tok := s.devToken
			s.cfgMu.Unlock()
			return tok, time.Time{}, nil
		},
		MediaUserToken: func(ctx context.Context, refresh bool) (string, error) {
			s.cfgMu.Lock()
			tok, account, manual := s.userToken, s.wrapperAccount, s.manualUserToken
			s.cfgMu.Unlock()
			if refresh && !manual {
				_ = s.ensureNativeRuntimeForLocal(ctx)
				if got, err := s.wrapper.Token(ctx, account); err == nil && strings.TrimSpace(got.Token) != "" {
					tok = strings.TrimSpace(got.Token)
					s.cfgMu.Lock()
					s.userToken = tok
					s.cfgMu.Unlock()
				}
			}
			return tok, nil
		},
		Storefront: func(ctx context.Context) (string, error) {
			s.cfgMu.Lock()
			sf := s.storefront
			s.cfgMu.Unlock()
			return sf, nil
		},
		WrapperEndpoint: func(ctx context.Context) (playback.Endpoint, error) {
			if err := s.ensureNativeRuntimeForLocal(ctx); err != nil {
				return playback.Endpoint{}, err
			}
			if s.wrapper.Mode() == "none" {
				return playback.Endpoint{}, playback.ErrNoWrapper
			}
			ep, err := s.wrapper.Endpoint(ctx)
			if err != nil {
				return playback.Endpoint{}, err
			}
			return playback.Endpoint{URL: ep.URL, Key: ep.Key, Mode: ep.Mode}, nil
		},
		HelperBase: func(ctx context.Context) (string, error) {
			return s.wrapper.AmhelperBase()
		},
		CacheDir: filepath.Join(dataDir, "playback"),
	})
}

func (s *remoteServer) handleResolve(raw json.RawMessage) (any, error) {
	var p streamParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if p.TrackID == "" {
		return nil, &rpcError{Code: "unavailable", Message: "trackId is required"}
	}
	r, err := s.playbackResolver()
	if err != nil {
		return nil, err
	}
	quality := p.Quality
	if quality == "" {
		quality = p.AudioQuality
	}
	if quality == "" {
		s.cfgMu.Lock()
		quality = s.audioQuality
		s.cfgMu.Unlock()
	}
	if err := r.Warm(s.ctx, playback.Request{ID: p.TrackID, Kind: p.effectiveKind(), Quality: quality, Ahead: true}); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (s *remoteServer) prepareHandle(streamCtx, resolveCtx context.Context, p streamParams, quality string, ahead bool) (*trackHandle, error) {
	if strings.EqualFold(p.Kind, "direct") {
		if p.URL == "" {
			return nil, &rpcError{Code: "unavailable", Message: "url is required"}
		}
		return s.engine.OpenTrack(streamCtx, player.TrackRequest{
			Key:              p.cacheKey(quality),
			TrackID:          p.TrackID,
			CacheID:          p.TrackID,
			Quality:          quality,
			URL:              p.URL,
			ExpectedDuration: time.Duration(p.Duration) * time.Millisecond,
			Info:             &player.StreamInfo{Type: "m4a", Quality: quality},
			Format:           player.Format{Codec: "aac"},
		})
	}
	// A cache probe has no URL. A song already decrypted and kept plays without
	// resolving it again: no webPlayback, license request, wrapper round-trip,
	// or local VM boot.
	probe, probeErr := s.engine.OpenTrack(streamCtx, player.TrackRequest{
		Key:              p.cacheKey(quality),
		TrackID:          p.TrackID,
		CacheID:          p.TrackID,
		Quality:          quality,
		ExpectedDuration: time.Duration(p.Duration) * time.Millisecond,
	})
	if probeErr == nil {
		return probe, nil
	}
	if !errors.Is(probeErr, player.ErrCacheMiss) {
		return nil, probeErr
	}
	r, err := s.playbackResolver()
	if err != nil {
		return nil, err
	}
	st, err := r.Resolve(resolveCtx, playback.Request{ID: p.TrackID, Kind: p.effectiveKind(), Quality: quality, Ahead: ahead})
	if err != nil {
		var re *rpcError
		if errors.As(err, &re) {
			return nil, re
		}
		var pe *playback.Error
		if errors.As(err, &pe) {
			return nil, &rpcError{Code: pe.Code, Message: pe.Error()}
		}
		return nil, err
	}
	if resolveCtx.Err() != nil {
		return nil, &rpcError{Code: "unavailable", Message: "play preparation timed out"}
	}
	info := player.LoudnessInfo(st.Loudness)
	if info == nil {
		info = &player.StreamInfo{}
	}
	info.Type = st.Type
	info.Quality = st.Quality
	info.NoAtmos = st.NoAtmos
	info.BitRate = st.BitRate
	info.SampleRate = st.SampleRate
	info.BitDepth = st.BitDepth
	info.Size = st.Size
	return s.engine.OpenTrack(streamCtx, player.TrackRequest{
		Key:              p.cacheKey(quality),
		TrackID:          p.TrackID,
		CacheID:          p.TrackID,
		Quality:          st.Quality,
		URL:              st.URL,
		Headers:          st.Headers,
		ExpectedDuration: st.Duration,
		Info:             info,
		Format: player.Format{
			Codec:      st.Codec,
			SampleRate: st.SampleRate,
			BitDepth:   st.BitDepth,
		},
	})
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
