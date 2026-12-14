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
	"sync/atomic"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/activity"
	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/playback"
	player "github.com/SyngUp/amcore-hiro-go/player"
	"github.com/SyngUp/amcore-hiro-go/player/audio"
)

const (
	remoteProtocolVersion = "2"
	maxJSONLLineBytes     = 4 << 20
	devTokenLeeway        = time.Hour
)

// playPrepareTimeout bounds stream resolution below the TypeScript client's
// 30s default RPC timeout so a timed-out play request can never activate
// playback after the app gave up.
var playPrepareTimeout = 25 * time.Second

// warmTimeout bounds background pre-warming and PrefetchKey warm-up so a
// stalled edge cannot wedge the prewarm queue.
var warmTimeout = 30 * time.Second

// rpcError carries one of the standard plugin error codes.
type rpcError struct {
	Code         string `json:"code"` // "signIn" | "setup" | "unavailable" | "unsupported" | "internal"
	Message      string `json:"message"`
	Category     string `json:"category,omitempty"`
	Status       int    `json:"status,omitempty"`
	Retryable    bool   `json:"retryable,omitempty"`
	RetryAfterMS int64  `json:"retryAfterMs,omitempty"`
	Region       bool   `json:"region,omitempty"`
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

// remoteServer implements the --remote JSONL stdio RPC server backed by the
// pure-Go in-process amcore-hiro-go engine.
type remoteServer struct {
	out     io.Writer
	writeMu sync.Mutex

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	engine         *audioEngine
	edge           *cdnhttp.EdgeTransport
	httpCli        *http.Client
	streamHTTPCli  *http.Client
	reporter       *activity.Reporter
	playMu         sync.Mutex
	media          atomic.Pointer[accountPlayback]
	audioMu        sync.Mutex
	pendingAudio   map[string]pendingAudioHint
	mutCustomize   func(*mutAACPlayer)
	prefetchSeq    uint64
	joinContainer  activity.Container
	transitionMode string

	ampMu        sync.Mutex
	ampClient    *ampapi.Client
	ampCustomize func(*ampapi.Config)

	nativeMu  sync.Mutex
	nativeMgr *amcore.Manager
	nativeDir string

	// testAuth overrides the native auth backend in unit tests.
	testAuth nativeAuthBackend

	cfgMu         sync.Mutex
	authMode      string // "native" (default) | "mut"
	audioQuality  string
	coversDir     string
	dataDir       string
	userToken     string
	devToken      string
	storefront    string
	language      string
	listenHistory bool
	loginRev      uint64
	accountID     string
	signedOut     bool
	policy        playback.QualityPolicy

	loginMu       sync.Mutex
	loginSessions map[string]*loginSession

	coverMu  sync.Mutex
	coverSrv *amhelper.CoverServer
	coverDir string

	closeOnce sync.Once
}

func newRemoteServer(out io.Writer) (*remoteServer, error) {
	ctx, cancel := context.WithCancel(context.Background())
	edge := cdnhttp.NewEdgeTransport(cdnhttp.EdgeTransportOptions{
		DialTimeout:           10 * time.Second,
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
	})
	s := &remoteServer{
		out:           out,
		ctx:           ctx,
		cancel:        cancel,
		edge:          edge,
		httpCli:       &http.Client{Transport: edge, Timeout: 60 * time.Second},
		authMode:      "native",
		audioQuality:  "hires",
		listenHistory: true,
	}
	s.streamHTTPCli = &http.Client{
		Transport: amsdk.RouteTransport(edge, s.routePlayback),
	}
	s.engine = newAudioEngine(player.Events{Ended: s.ended, Transitioned: s.transitioned, Error: s.interrupted})
	s.engine.SetHTTPClient(s.streamHTTPCli)
	return s, nil
}

func (s *remoteServer) Close() {
	s.closeOnce.Do(func() {
		s.cancel()
		s.closeAllLoginSessions()
		s.closeCoverServer()
		s.playMu.Lock()
		s.clearPendingAudio()
		s.retirePlaybackLocked()
		s.playMu.Unlock()
		s.engine.Close()
		s.closeNativeLocked()
		if s.edge != nil {
			s.edge.CloseIdleConnections()
		}
	})
}

func (s *remoteServer) closeNativeLocked() {
	s.nativeMu.Lock()
	mgr := s.nativeMgr
	s.nativeMgr = nil
	s.nativeDir = ""
	s.nativeMu.Unlock()
	if mgr != nil {
		_ = mgr.Close()
	}
}

func (s *remoteServer) sharedAMPClient() *ampapi.Client {
	s.ampMu.Lock()
	defer s.ampMu.Unlock()
	if s.ampClient != nil {
		return s.ampClient
	}
	appleStandIn := strings.TrimSpace(os.Getenv("AMHELPER_APPLE"))
	cfg := ampapi.Config{
		HTTPClient:             s.httpCli,
		DeveloperTokenProvider: standInDevTokenProvider(appleStandIn, s),
	}
	if appleStandIn != "" {
		cfg.APIBase = appleStandIn
		cfg.AllowInsecureHTTP = true
	}
	if s.ampCustomize != nil {
		s.ampCustomize(&cfg)
	}
	s.ampClient = ampapi.NewClient(cfg)
	return s.ampClient
}

func (s *remoteServer) effectiveDataDir() string {
	s.cfgMu.Lock()
	dir := strings.TrimSpace(s.dataDir)
	s.cfgMu.Unlock()
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "amhelper-data")
	}
	return dir
}

func (s *remoteServer) ensureNativeManager() (*amcore.Manager, error) {
	dataDir := s.effectiveDataDir()
	s.nativeMu.Lock()
	defer s.nativeMu.Unlock()
	if s.ctx.Err() != nil {
		return nil, s.ctx.Err()
	}
	if s.nativeMgr != nil && s.nativeDir == dataDir {
		return s.nativeMgr, nil
	}
	if s.nativeMgr != nil {
		_ = s.nativeMgr.Close()
		s.nativeMgr = nil
	}
	mgr, err := amcore.Open(filepath.Join(dataDir, "native"), amcore.ManagerOptions{
		KeyCacheDir:     filepath.Join(dataDir, "lossless", "keys"),
		AMPClient:       s.sharedAMPClient(),
		CrossRegionMode: amcore.CrossRegionOff,
	})
	if err != nil {
		return nil, err
	}
	s.nativeMgr = mgr
	s.nativeDir = dataDir
	return mgr, nil
}

func (s *remoteServer) isMUTMode() bool {
	s.cfgMu.Lock()
	mutMode := s.authMode == "mut"
	s.cfgMu.Unlock()
	return mutMode
}

func (s *remoteServer) currentUserToken() string {
	s.cfgMu.Lock()
	tok, selector := s.userToken, s.accountID
	if s.signedOut {
		s.cfgMu.Unlock()
		return ""
	}
	guard := &loginGuard{rev: s.loginRev, rejected: &tok}
	mutMode := s.authMode == "mut"
	s.cfgMu.Unlock()
	if tok != "" || mutMode {
		return tok
	}
	if mgr, err := s.ensureNativeManager(); err == nil && mgr.Ready() {
		if got, err := mgr.MediaUserToken(s.ctx, selector, false); err == nil && strings.TrimSpace(got.MusicToken) != "" {
			if s.changeLogin(got.MusicToken, got.Region, got.AccountID, guard) {
				return got.MusicToken
			}
		}
	}
	return ""
}

func (s *remoteServer) ensurePlaybackLeaseAsync(trackID string) {
	if s.isMUTMode() || !ampapi.IsCatalogID(trackID) || strings.TrimSpace(os.Getenv("AMHELPER_APPLE")) != "" {
		return
	}
	s.nativeMu.Lock()
	mgr := s.nativeMgr
	s.nativeMu.Unlock()
	if mgr == nil || !mgr.Ready() {
		return
	}
	s.cfgMu.Lock()
	selector := s.accountID
	s.cfgMu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
		defer cancel()
		if _, err := mgr.EnsurePlaybackLease(ctx, selector, trackID); err != nil && s.ctx.Err() == nil {
			log.Printf("playback lease keepalive: %v", err)
		}
	}()
}

func (s *remoteServer) stopLease(selector string) {
	s.nativeMu.Lock()
	mgr := s.nativeMgr
	s.nativeMu.Unlock()
	if mgr != nil {
		mgr.StopLease(strings.TrimSpace(selector))
	}
}

func nativeRPCError(err error) *rpcError {
	if err == nil {
		return nil
	}
	var re *rpcError
	if errors.As(err, &re) {
		return re
	}
	cat := amcore.ErrorCategory(err)
	if cat == "" {
		return nil
	}
	switch {
	case errors.Is(err, amcore.ErrSessionExpired):
		return &rpcError{Code: cat, Message: "Your Apple ID session expired. Sign in again."}
	case errors.Is(err, amcore.ErrDeviceLimitReached):
		return &rpcError{Code: cat, Message: "This Apple ID reached Apple's 10-device limit (3058). Remove an unused device and try again."}
	case errors.Is(err, amcore.ErrSubscriptionInactive):
		return &rpcError{Code: cat, Message: "An active Apple Music subscription is required."}
	case errors.Is(err, amcore.ErrInvalidTwoStepCode):
		return &rpcError{Code: cat, Message: "Invalid verification code. Try again."}
	case errors.Is(err, amcore.ErrLoginSessionNotFound):
		return &rpcError{Code: cat, Message: "The verification session expired. Click Sign In to start again."}
	case errors.Is(err, amcore.ErrCredentialsUnusable):
		return &rpcError{Code: cat, Message: "Enter your Apple ID and password."}
	case errors.Is(err, amcore.ErrNoAccount), errors.Is(err, amcore.ErrAccountNotFound):
		return &rpcError{Code: cat, Message: "Sign in with your Apple ID again."}
	default:
		return &rpcError{Code: cat, Message: formatNativeAuthError(err)}
	}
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
	re := nativeRPCError(err)
	if re == nil {
		d := playback.Diagnose(err)
		re = &rpcError{Code: "internal", Message: err.Error(), Category: d.Code, Status: d.Status, Retryable: d.Retryable, RetryAfterMS: d.RetryAfter.Milliseconds(), Region: d.Region}
		switch d.Code {
		case "signIn", "setup", "unsupported", "unavailable":
			re.Code = d.Code
		case "quality":
			re.Code, re.Message = "unavailable", "The requested audio quality is unavailable."
		case "network", "timeout", "rateLimited":
			re.Code, re.Message = "unavailable", "The audio service is temporarily unavailable."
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
		"state", "devices", "useDevice", "signalPath", "signOut", "nativeLoginStart", "ampParseURL":
		return true
	default:
		return false
	}
}

func (s *remoteServer) dispatch(method string, raw json.RawMessage) (any, error) {
	switch method {
	case "hello":
		return map[string]any{
			"version":         remoteProtocolVersion,
			"platform":        runtime.GOOS,
			"arch":            runtime.GOARCH,
			"nativeSupported": signInWindowSupported(),
		}, nil

	case "configure":
		return s.handleConfigure(raw)
	case "play":
		return s.handlePlay(raw)
	case "prefetch":
		return s.handlePrefetch(raw)
	case "pause":
		s.playMu.Lock()
		defer s.playMu.Unlock()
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
		s.playMu.Lock()
		defer s.playMu.Unlock()
		trackID, pos, dur, err := resumeEngine(s.engine)
		if err != nil {
			return nil, &rpcError{Code: "unavailable", Message: err.Error()}
		}
		if s.reporter != nil {
			s.reporter.Resume(activity.Song{ID: trackID, Duration: time.Duration(dur) * time.Millisecond}, time.Duration(pos)*time.Millisecond)
		}
		s.ensurePlaybackLeaseAsync(trackID)
		return map[string]any{
			"trackId":  trackID,
			"position": pos,
			"duration": dur,
		}, nil
	case "seek":
		s.playMu.Lock()
		defer s.playMu.Unlock()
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
		return s.outputDevices()
	case "useDevice":
		return s.useDevice(raw)
	case "signalPath":
		return s.engine.SignalPath(), nil
	case "resolve":
		return s.handleResolve(raw)

	case "token":
		var p struct {
			Account string `json:"account"`
			Refresh bool   `json:"refresh"`
		}
		if err := decodeParams(raw, &p); err != nil {
			return nil, err
		}
		guard, selector := s.guardLogin(nil)
		if p.Account == "" {
			p.Account = selector
		}
		var (
			tok amcore.Token
			err error
		)
		if s.testAuth != nil {
			tok, err = s.testAuth.MediaUserToken(s.ctx, strings.TrimSpace(p.Account), p.Refresh)
		} else {
			mgr, merr := s.ensureNativeManager()
			if merr != nil {
				return nil, merr
			}
			tok, err = mgr.MediaUserToken(s.ctx, strings.TrimSpace(p.Account), p.Refresh)
		}
		if err != nil {
			return nil, err
		}
		region := strings.ToLower(strings.TrimSpace(tok.Region))
		if !s.changeLogin(tok.MusicToken, region, tok.AccountID, guard) {
			return nil, amsdk.ErrStaleAccount
		}
		return map[string]any{
			"token":     tok.MusicToken,
			"region":    region,
			"account":   firstNonEmpty(tok.AccountName, tok.AccountID),
			"accountId": tok.AccountID,
			"source":    "native",
			"next":      tok.NextRefreshAt.Unix(),
			"refreshAt": tokenRefreshAtMs(tok.NextRefreshAt, time.Now()),
		}, nil

	case "accounts":
		mgr, err := s.ensureNativeManager()
		if err != nil {
			return nil, err
		}
		return map[string]any{"accounts": mgr.Accounts(), "mode": "native"}, nil

	case "nativeStatus":
		mgr, err := s.ensureNativeManager()
		if err != nil {
			return map[string]any{"mode": "native", "ready": false, "regions": []string{}, "accounts": []amcore.AccountInfo{}}, nil
		}
		return map[string]any{
			"mode":     "native",
			"ready":    mgr.Ready(),
			"regions":  mgr.Regions(),
			"accounts": mgr.Accounts(),
		}, nil

	case "nativeSignIn":
		var p struct {
			Language string `json:"language"`
		}
		_ = decodeParams(raw, &p)
		return s.showNativeSignIn(s.ctx, p.Language)

	case "nativeLoginStart":
		ls, err := s.startLoginSession(s.testAuth)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"loginUrl":  ls.loginURL,
			"sessionId": ls.id,
		}, nil

	case "nativeLoginWait":
		var p struct {
			SessionID string `json:"sessionId"`
			TimeoutMs int64  `json:"timeoutMs"`
		}
		if err := decodeParams(raw, &p); err != nil {
			return nil, err
		}
		return s.waitLoginSession(s.ctx, p.SessionID, time.Duration(p.TimeoutMs)*time.Millisecond)

	case "signOut":
		var p struct {
			Account string `json:"account"`
			Remove  bool   `json:"remove"`
		}
		_ = decodeParams(raw, &p)
		s.stopLease(p.Account)
		s.changeLogin("", "", "", nil)
		if p.Remove && strings.TrimSpace(p.Account) != "" {
			mgr, err := s.ensureNativeManager()
			if err != nil {
				return nil, err
			}
			if err := mgr.RemoveAccount(strings.TrimSpace(p.Account)); err != nil {
				return nil, err
			}
		}
		return map[string]any{"ok": true}, nil

	case "removeAccount":
		var p struct {
			Account string `json:"account"`
		}
		if err := decodeParams(raw, &p); err != nil {
			return nil, err
		}
		if strings.TrimSpace(p.Account) == "" {
			return nil, &rpcError{Code: "setup", Message: "account selector is required"}
		}
		s.stopLease(p.Account)
		mgr, err := s.ensureNativeManager()
		if err != nil {
			return nil, err
		}
		_, account, _ := mgr.Account(strings.TrimSpace(p.Account))
		if err := mgr.RemoveAccount(strings.TrimSpace(p.Account)); err != nil {
			return nil, err
		}
		s.cfgMu.Lock()
		removed := s.accountID == "" || s.accountID == account.ID
		s.cfgMu.Unlock()
		if removed {
			s.changeLogin("", "", "", nil)
		}
		return map[string]any{"ok": true}, nil

	case "subscriptionStatus":
		var p struct {
			Account string `json:"account"`
		}
		_ = decodeParams(raw, &p)
		mgr, err := s.ensureNativeManager()
		if err != nil {
			return nil, err
		}
		st, err := mgr.SubscriptionStatus(s.ctx, strings.TrimSpace(p.Account))
		if err != nil {
			return nil, err
		}
		return st, nil

	case "deviceSlots":
		var p struct {
			Account string `json:"account"`
		}
		_ = decodeParams(raw, &p)
		mgr, err := s.ensureNativeManager()
		if err != nil {
			return nil, err
		}
		list, err := mgr.ListDeviceSlots(s.ctx, strings.TrimSpace(p.Account))
		if err != nil {
			return nil, err
		}
		return list, nil

	case "removeDeviceSlot":
		var p struct {
			Account string `json:"account"`
			GUID    string `json:"guid"`
		}
		if err := decodeParams(raw, &p); err != nil {
			return nil, err
		}
		if strings.TrimSpace(p.GUID) == "" {
			return nil, &rpcError{Code: "setup", Message: "guid is required"}
		}
		mgr, err := s.ensureNativeManager()
		if err != nil {
			return nil, err
		}
		if err := mgr.RemoveDeviceSlot(s.ctx, strings.TrimSpace(p.Account), strings.TrimSpace(p.GUID)); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil

	case "coverRegister":
		var p struct {
			Items []coverRegisterItem `json:"items"`
		}
		if err := decodeParams(raw, &p); err != nil {
			return nil, err
		}
		baseURL, err := s.registerCovers(p.Items)
		if err != nil {
			return nil, err
		}
		return map[string]any{"baseUrl": baseURL}, nil

	case "cover":
		var p struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		}
		if err := decodeParams(raw, &p); err != nil {
			return nil, err
		}
		u, err := s.fetchAndStoreCover(s.ctx, p.Name, p.URL)
		if err != nil {
			return nil, err
		}
		return map[string]any{"url": u}, nil

	default:
		if res, ok, err := s.dispatchAMP(method, raw); ok {
			return res, err
		}
		return nil, &rpcError{Code: "unsupported", Message: "unknown method: " + method}
	}
}

func (s *remoteServer) handleConfigure(raw json.RawMessage) (any, error) {
	var p struct {
		DataDir          string                 `json:"dataDir"`
		AuthMode         string                 `json:"authMode"`
		ManualUserToken  bool                   `json:"manualUserToken"`
		AudioQuality     string                 `json:"audioQuality"`
		SoundCheck       *bool                  `json:"soundCheck"`
		MatchSampleRate  *bool                  `json:"matchSampleRate"`
		UserToken        string                 `json:"userToken"`
		DevToken         string                 `json:"devToken"`
		Storefront       string                 `json:"storefront"`
		Language         string                 `json:"language"`
		ListeningHistory *bool                  `json:"listeningHistory"`
		SongCacheMB      int                    `json:"songCacheMB"`
		AccountID        string                 `json:"accountId"`
		SignedOut        bool                   `json:"signedOut"`
		Equalizer        audio.Equalizer        `json:"equalizer"`
		TransitionMode   string                 `json:"transitionMode"`
		QualityPolicy    playback.QualityPolicy `json:"qualityPolicy"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	authMode := strings.ToLower(strings.TrimSpace(p.AuthMode))
	if authMode != "mut" {
		if p.ManualUserToken {
			authMode = "mut"
		} else {
			authMode = "native"
		}
	}
	s.playMu.Lock()
	defer s.playMu.Unlock()
	if err := s.engine.SetDSP(player.DSPConfig{Equalizer: p.Equalizer}); err != nil {
		return nil, &rpcError{Code: "unsupported", Message: err.Error()}
	}
	s.cfgMu.Lock()
	old, oldPolicy, oldQuality, oldMode := s.identityLocked(), s.policy, s.audioQuality, s.transitionMode
	s.transitionMode = p.TransitionMode
	dataDirChanged := strings.TrimSpace(p.DataDir) != "" && s.dataDir != strings.TrimSpace(p.DataDir)
	if strings.TrimSpace(p.DataDir) != "" {
		s.dataDir = strings.TrimSpace(p.DataDir)
		s.coversDir = s.dataDir
	}
	s.authMode = authMode
	s.accountID = strings.TrimSpace(p.AccountID)
	s.signedOut = p.SignedOut && authMode != "mut"
	s.policy = p.QualityPolicy
	if strings.TrimSpace(p.AudioQuality) != "" {
		s.audioQuality = strings.ToLower(strings.TrimSpace(p.AudioQuality))
	}
	if p.DevToken != "" {
		s.devToken = p.DevToken
	}
	s.storefront = strings.ToLower(strings.TrimSpace(p.Storefront))
	if p.Language != "" {
		s.language = strings.TrimSpace(p.Language)
	}
	if p.ListeningHistory != nil {
		s.listenHistory = *p.ListeningHistory
	} else {
		s.listenHistory = true
	}
	s.userToken = strings.TrimSpace(p.UserToken)
	if s.signedOut {
		s.userToken = ""
	}
	dataDir := s.dataDir
	changed := old != s.identityLocked()
	drop := oldPolicy != p.QualityPolicy || oldQuality != s.audioQuality || oldMode != s.transitionMode
	if changed {
		s.loginRev++
	}
	s.cfgMu.Unlock()
	if changed {
		s.clearPendingAudio()
		s.retirePlaybackLocked()
	} else if drop {
		s.prefetchSeq++
		s.engine.ClearAhead()
	}
	if dataDir != "" {
		useSongCache(s.engine, dataDir, p.SongCacheMB)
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

	if dataDirChanged {
		s.closeNativeLocked()
		s.closeCoverServer()
	}

	return map[string]any{"ok": true}, nil
}

type streamParams struct {
	Join         *joinRequest `json:"join,omitempty"`
	media        *accountPlayback
	policy       playback.QualityPolicy
	fixed        playback.SelectionResult
	TrackID      string `json:"trackId"`
	Kind         string `json:"kind"` // "catalog" | "library" | "upload" | "radio" | "direct"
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

func (p *streamParams) cacheKey(quality string) string {
	return playback.ScopedID(p.scope(quality), fmt.Sprintf("%s|%s", p.TrackID, quality))
}

func (s *remoteServer) useMUTForTrack(p streamParams) bool {
	if p.media == nil || p.media.mut == nil {
		return false
	}
	kind := strings.ToLower(strings.TrimSpace(p.Kind))
	if kind == "direct" || kind == string(playback.KindUpload) || kind == string(playback.KindRadio) {
		return false
	}
	return ampapi.IsCatalogID(p.TrackID)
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

func (p streamParams) isRadio() bool {
	return strings.EqualFold(strings.TrimSpace(p.Kind), string(playback.KindRadio)) || strings.HasPrefix(p.TrackID, "ra.")
}

func (s *remoteServer) resolvePlayQuality(p streamParams) string {
	if p.isRadio() {
		return "live"
	}
	if s.useMUTForTrack(p) {
		return "high"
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
	return quality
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

	if err := s.bindPlayback(&p); err != nil {
		return nil, err
	}
	quality := s.resolvePlayQuality(p)
	key := p.cacheKey(quality)

	s.playMu.Lock()
	if !s.currentPlayback(p) || !s.engine.IsGenerationCurrent(p.Generation) {
		s.playMu.Unlock()
		return nil, context.Canceled
	}
	s.prefetchSeq++
	if s.engine.AheadKey() != key {
		s.engine.ClearAhead()
	}
	s.playMu.Unlock()
	resolveCtx, cancelResolve := context.WithTimeout(p.media.ctx, playPrepareTimeout)
	defer cancelResolve()

	h := s.engine.ClaimAhead(resolveCtx, key)
	if h == nil && resolveCtx.Err() == nil {
		var err error
		h, err = s.prepareHandle(p.media.ctx, resolveCtx, p, quality, false)
		if err != nil {
			return nil, err
		}
	}
	if resolveCtx.Err() != nil {
		h.Close()
		return nil, &rpcError{Code: "unavailable", Message: "play preparation timed out"}
	}
	s.playMu.Lock()
	defer s.playMu.Unlock()
	if !s.currentPlayback(p) || !s.engine.IsGenerationCurrent(p.Generation) {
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
	s.ensurePlaybackLeaseAsync(p.TrackID)
	return map[string]any{
		"trackId":      p.TrackID,
		"activation":   act.Token,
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
	if p.TrackID == "" || p.isRadio() {
		return map[string]any{"ok": true}, nil
	}
	if err := s.bindPlayback(&p); err != nil {
		return nil, err
	}
	quality := s.resolvePlayQuality(p)
	key := p.cacheKey(quality)
	s.playMu.Lock()
	defer s.playMu.Unlock()
	if !s.currentPlayback(p) {
		return nil, amsdk.ErrStaleAccount
	}
	if p.Join != nil && (p.Join.OverlapMS < 0 || p.Join.OverlapMS > 12000 || p.Join.After == 0) {
		return nil, &rpcError{Code: "unsupported", Message: "Invalid song transition."}
	}
	if !s.engine.IsGenerationCurrent(p.Generation) || p.Join != nil && p.Join.After != s.engine.State().Token {
		return nil, context.Canceled
	}
	s.prefetchSeq++
	done := s.engine.Prefetch(p.media.ctx, key, func(ctx context.Context) (*trackHandle, error) {
		return s.prepareHandle(ctx, ctx, p, quality, true)
	})
	go s.finishPrefetch(done, p, key, s.prefetchSeq)
	return map[string]any{"ok": true}, nil
}

func (s *remoteServer) handleResolve(raw json.RawMessage) (any, error) {
	var p streamParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if p.TrackID == "" {
		return nil, &rpcError{Code: "unavailable", Message: "trackId is required"}
	}
	if err := s.bindPlayback(&p); err != nil {
		return nil, err
	}
	warmCtx, cancel := context.WithTimeout(p.media.ctx, warmTimeout)
	defer cancel()
	if s.useMUTForTrack(p) {
		if err := p.media.mut.Warm(warmCtx, p.TrackID); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	}
	r := p.media.session
	quality := s.resolvePlayQuality(p)
	if err := r.Warm(warmCtx, playback.Request{Policy: p.policy, ID: p.TrackID, Kind: playback.Kind(strings.ToLower(strings.TrimSpace(p.Kind))), Quality: quality, Ahead: true}); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (s *remoteServer) prepareHandle(streamCtx, resolveCtx context.Context, p streamParams, quality string, ahead bool) (*trackHandle, error) {
	if strings.EqualFold(p.Kind, "direct") {
		if p.URL == "" {
			return nil, &rpcError{Code: "unavailable", Message: "url is required"}
		}
		return s.engine.PrepareTrack(resolveCtx, streamCtx, player.TrackRequest{
			Key:              p.cacheKey(quality),
			TrackID:          p.TrackID,
			CacheID:          playback.ScopedID(p.scope(quality), p.TrackID),
			Quality:          quality,
			URL:              p.URL,
			ExpectedDuration: time.Duration(p.Duration) * time.Millisecond,
			Info:             &player.StreamInfo{Type: "m4a", Quality: quality},
			Format:           player.Format{Codec: "aac"},
		})
	}
	if !s.useMUTForTrack(p) {
		req := playback.Request{ID: p.TrackID, Kind: playback.Kind(strings.ToLower(strings.TrimSpace(p.Kind))), Quality: quality, Ahead: ahead, Policy: p.policy}
		return s.engine.PrepareSong(resolveCtx, streamCtx, p.media.session, p.cacheKey(quality), req)
	}
	// Manual-token playback has its own fixed-AAC resolver and renewal.
	const cacheQuality = "high"
	probe, probeErr := s.engine.PrepareTrack(resolveCtx, streamCtx, player.TrackRequest{
		Key:              p.cacheKey(cacheQuality),
		TrackID:          p.TrackID,
		CacheID:          playback.ScopedID(p.scope(quality), p.TrackID),
		Quality:          cacheQuality,
		Info:             &player.StreamInfo{Quality: p.fixed.ActualQuality, RequestedQuality: p.fixed.RequestedQuality, FallbackReason: p.fixed.FallbackReason},
		ExpectedDuration: time.Duration(p.Duration) * time.Millisecond,
	})
	if probeErr == nil {
		return probe, nil
	}
	if !errors.Is(probeErr, player.ErrCacheMiss) {
		return nil, probeErr
	}

	st, err := p.media.mut.Resolve(resolveCtx, p.TrackID)
	if err != nil {
		return nil, err
	}
	if resolveCtx.Err() != nil {
		return nil, &rpcError{Code: "unavailable", Message: "play preparation timed out"}
	}
	st.CacheScope = p.scope(quality)
	st.RequestedQuality = p.fixed.RequestedQuality
	st.FallbackReason = p.fixed.FallbackReason
	track := player.TrackRequestFromStream(p.cacheKey(quality), p.TrackID, st)
	track.Quality = cacheQuality
	track.Recovery.Refresh = func(ctx context.Context) (*playback.Stream, error) {
		p.media.mut.forgetTrack(p.TrackID)
		return p.media.mut.Resolve(ctx, p.TrackID)
	}
	return s.engine.PrepareTrack(resolveCtx, streamCtx, track)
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
