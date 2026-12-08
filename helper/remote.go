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

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/activity"
	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/playback"
	player "github.com/SyngUp/amcore-hiro-go/player"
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

// inProcessTransport routes amhelper.InProcessHost requests straight into the
// in-process amhelper http.Handler with zero 127.0.0.1 loopback sockets, and
// forwards all other hosts to base (or http.DefaultTransport).
type inProcessTransport struct {
	srv  *remoteServer
	base http.RoundTripper
}

func (t *inProcessTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req != nil && req.URL != nil && strings.EqualFold(req.URL.Hostname(), amhelper.InProcessHost) {
		if strings.HasPrefix(req.URL.Path, mutStreamPrefix) && t.srv.mut != nil {
			return t.srv.mut.RoundTripper().RoundTrip(req)
		}
		h, err := t.srv.ensureInProcessHelper()
		if err != nil {
			return nil, err
		}
		if rt := h.RoundTripper(); rt != nil {
			return rt.RoundTrip(req)
		}
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(req)
}

// remoteServer implements the --remote JSONL stdio RPC server backed by the
// pure-Go in-process amcore-hiro-go engine.
type remoteServer struct {
	out     io.Writer
	writeMu sync.Mutex

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	engine        *audioEngine
	httpCli       *http.Client
	streamHTTPCli *http.Client
	reporter      *activity.Reporter
	mut           *mutAACPlayer

	ampMu     sync.Mutex
	ampClient *ampapi.Client

	nativeMu  sync.Mutex
	nativeMgr *amcore.Manager
	nativeDir string
	amHelper  *amhelper.Server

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
	listenHistory bool
	resolver      *playback.Resolver

	loginMu       sync.Mutex
	loginSessions map[string]*loginSession

	coverMu       sync.Mutex
	coverSrv      *coverServer
	coverSources  map[string]coverSource
	coverInflight map[string]*coverFlight

	closeOnce sync.Once
}

func newRemoteServer(out io.Writer) (*remoteServer, error) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &remoteServer{
		out:           out,
		ctx:           ctx,
		cancel:        cancel,
		httpCli:       &http.Client{Timeout: 60 * time.Second},
		authMode:      "native",
		audioQuality:  "hires",
		listenHistory: true,
	}
	s.mut = newMUTAACPlayer(ctx, s.httpCli, s.sharedAMPClient, s.currentUserToken)
	s.streamHTTPCli = &http.Client{
		Transport: &inProcessTransport{srv: s},
	}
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
	s.engine.SetHTTPClient(s.streamHTTPCli)
	s.reporter = activity.New(activity.Config{
		HTTPClient: s.httpCli,
		DeveloperToken: func(ctx context.Context) (string, error) {
			s.cfgMu.Lock()
			tok := s.devToken
			s.cfgMu.Unlock()
			if tok != "" {
				return tok, nil
			}
			return s.sharedAMPClient().DeveloperToken(ctx)
		},
		MediaUserToken: func(context.Context) (string, error) {
			return s.currentUserToken(), nil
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
		s.closeAllLoginSessions()
		s.closeCoverServer()
		if s.mut != nil {
			s.mut.Close()
		}
		if s.reporter != nil {
			s.reporter.Flush(2 * time.Second)
		}
		s.engine.Close()
		s.closeNativeLocked()
	})
}

func (s *remoteServer) closeNativeLocked() {
	s.nativeMu.Lock()
	h := s.amHelper
	mgr := s.nativeMgr
	s.amHelper = nil
	s.nativeMgr = nil
	s.nativeDir = ""
	s.nativeMu.Unlock()
	if h != nil {
		_ = h.Close()
	}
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
	s.ampClient = ampapi.NewClient(ampapi.Config{
		HTTPClient: s.httpCli,
		DeveloperTokenProvider: func(_ context.Context, forceRefresh bool) (string, time.Time, error) {
			if forceRefresh {
				return "", time.Time{}, nil
			}
			s.cfgMu.Lock()
			tok := s.devToken
			s.cfgMu.Unlock()
			if tok != "" {
				if exp, ok := ampapi.ParseJWTExpiry(tok); ok && exp.After(time.Now().Add(devTokenLeeway)) {
					return tok, exp, nil
				}
			}
			return "", time.Time{}, nil
		},
	})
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
	if s.nativeMgr != nil && s.nativeDir == dataDir {
		return s.nativeMgr, nil
	}
	if s.amHelper != nil {
		_ = s.amHelper.Close()
		s.amHelper = nil
	}
	if s.nativeMgr != nil {
		_ = s.nativeMgr.Close()
		s.nativeMgr = nil
	}
	mgr, err := amcore.Open(filepath.Join(dataDir, "native"), amcore.ManagerOptions{
		KeyCacheDir: filepath.Join(dataDir, "lossless", "keys"),
		AMPClient:   s.sharedAMPClient(),
	})
	if err != nil {
		return nil, err
	}
	s.nativeMgr = mgr
	s.nativeDir = dataDir
	return mgr, nil
}

func (s *remoteServer) ensureInProcessHelper() (*amhelper.Server, error) {
	dataDir := s.effectiveDataDir()
	appleStandIn := strings.TrimSpace(os.Getenv("AMHELPER_APPLE"))

	s.nativeMu.Lock()
	if s.amHelper != nil && s.nativeDir == dataDir {
		h := s.amHelper
		s.nativeMu.Unlock()
		return h, nil
	}
	s.nativeMu.Unlock()

	var eng amhelper.FairPlayEngine
	if appleStandIn != "" {
		eng = newStandInFairPlayEngine(appleStandIn)
	} else {
		mgr, err := s.ensureNativeManager()
		if err != nil {
			return nil, err
		}
		eng = mgr
	}

	s.nativeMu.Lock()
	defer s.nativeMu.Unlock()
	if s.amHelper != nil && s.nativeDir == dataDir {
		return s.amHelper, nil
	}
	if s.amHelper != nil {
		_ = s.amHelper.Close()
		s.amHelper = nil
	}
	h, err := amhelper.StartInProcess(amhelper.Config{
		Engine:  eng,
		Cache:   filepath.Join(dataDir, "lossless"),
		Uploads: filepath.Join(dataDir, "uploads"),
		Apple:   appleStandIn,
	})
	if err != nil {
		return nil, err
	}
	s.amHelper = h
	s.nativeDir = dataDir
	return h, nil
}

func (s *remoteServer) isMUTMode() bool {
	s.cfgMu.Lock()
	mutMode := s.authMode == "mut"
	s.cfgMu.Unlock()
	return mutMode
}

func (s *remoteServer) currentUserToken() string {
	s.cfgMu.Lock()
	tok := s.userToken
	mutMode := s.authMode == "mut"
	s.cfgMu.Unlock()
	if tok != "" || mutMode {
		return tok
	}
	if mgr, err := s.ensureNativeManager(); err == nil && mgr.Ready() {
		if got, err := mgr.MediaUserToken(s.ctx, "", false); err == nil && strings.TrimSpace(got.MusicToken) != "" {
			s.applySignedInToken(got.MusicToken, got.Region)
			return got.MusicToken
		}
	}
	return ""
}

func (s *remoteServer) applySignedInToken(token, region string) {
	s.cfgMu.Lock()
	if strings.TrimSpace(token) != "" {
		s.userToken = strings.TrimSpace(token)
	}
	if strings.TrimSpace(region) != "" {
		s.storefront = strings.ToLower(strings.TrimSpace(region))
	}
	s.cfgMu.Unlock()
}

func (s *remoteServer) ensurePlaybackLeaseAsync(trackID string) {
	if s.isMUTMode() || !isCatalogTrackID(trackID) || strings.TrimSpace(os.Getenv("AMHELPER_APPLE")) != "" {
		return
	}
	s.nativeMu.Lock()
	mgr := s.nativeMgr
	s.nativeMu.Unlock()
	if mgr == nil || !mgr.Ready() {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ctx, cancel := context.WithTimeout(s.ctx, 15*time.Second)
		defer cancel()
		if _, err := mgr.EnsurePlaybackLease(ctx, "", trackID); err != nil && s.ctx.Err() == nil {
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

func isCatalogTrackID(id string) bool {
	if id == "" || len(id) > 20 {
		return false
	}
	for _, r := range id {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func nativeRPCError(err error) *rpcError {
	if err == nil {
		return nil
	}
	var re *rpcError
	if errors.As(err, &re) {
		return re
	}
	switch {
	case errors.Is(err, amcore.ErrSessionExpired):
		return &rpcError{Code: "signIn", Message: "Your Apple ID session expired. Sign in again."}
	case errors.Is(err, amcore.ErrDeviceLimitReached):
		return &rpcError{Code: "setup", Message: "This Apple ID reached Apple's 10-device limit (3058). Remove an unused device and try again."}
	case errors.Is(err, amcore.ErrSubscriptionInactive):
		return &rpcError{Code: "setup", Message: "An active Apple Music subscription is required."}
	case errors.Is(err, amcore.ErrInvalidTwoStepCode):
		return &rpcError{Code: "signIn", Message: "Invalid verification code. Try again."}
	case errors.Is(err, amcore.ErrLoginSessionNotFound):
		return &rpcError{Code: "signIn", Message: "The verification session expired. Click Sign In to start again."}
	case errors.Is(err, amcore.ErrCredentialsUnusable):
		return &rpcError{Code: "setup", Message: "Enter your Apple ID and password."}
	case errors.Is(err, amcore.ErrNoAccount), errors.Is(err, amcore.ErrAccountNotFound):
		return &rpcError{Code: "signIn", Message: "Sign in with your Apple ID again."}
	case errors.Is(err, amcore.ErrAuthenticationFailed):
		return &rpcError{Code: "signIn", Message: formatNativeAuthError(err)}
	}
	return nil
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
		var pe *playback.Error
		if errors.As(err, &pe) {
			re = &rpcError{Code: pe.Code, Message: pe.Error()}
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
		"state", "devices", "useDevice", "signOut", "nativeLoginStart", "wrapperLoginStart":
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
			"nativeSupported":       signInWindowSupported(),
			"localWrapperSupported": signInWindowSupported(),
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
		s.ensurePlaybackLeaseAsync(trackID)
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
			Refresh bool   `json:"refresh"`
		}
		_ = decodeParams(raw, &p)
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
		s.applySignedInToken(tok.MusicToken, region)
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

	case "nativeStatus", "wrapperStatus":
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

	case "nativeSignIn", "wrapperSignIn":
		var p struct {
			Language string `json:"language"`
		}
		_ = decodeParams(raw, &p)
		return s.showNativeSignIn(s.ctx, p.Language)

	case "nativeLoginStart", "wrapperLoginStart":
		ls, err := s.startLoginSession(s.testAuth)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"loginUrl":  ls.loginURL,
			"sessionId": ls.id,
		}, nil

	case "nativeLoginWait", "wrapperLoginWait":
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
		s.cfgMu.Lock()
		s.userToken = ""
		s.storefront = ""
		s.cfgMu.Unlock()
		if p.Remove && strings.TrimSpace(p.Account) != "" {
			if mgr, err := s.ensureNativeManager(); err == nil {
				_ = mgr.RemoveAccount(strings.TrimSpace(p.Account))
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
		if err := mgr.RemoveAccount(strings.TrimSpace(p.Account)); err != nil {
			return nil, err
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

	default:
		return nil, &rpcError{Code: "unsupported", Message: "unknown method: " + method}
	}
}

func (s *remoteServer) handleConfigure(raw json.RawMessage) (any, error) {
	var p struct {
		DataDir          string `json:"dataDir"`
		AuthMode         string `json:"authMode"`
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
	authMode := strings.ToLower(strings.TrimSpace(p.AuthMode))
	if authMode != "mut" {
		if p.ManualUserToken {
			authMode = "mut"
		} else {
			authMode = "native"
		}
	}
	s.cfgMu.Lock()
	dataDirChanged := strings.TrimSpace(p.DataDir) != "" && s.dataDir != strings.TrimSpace(p.DataDir)
	if strings.TrimSpace(p.DataDir) != "" {
		s.dataDir = strings.TrimSpace(p.DataDir)
		s.coversDir = s.dataDir
	}
	s.authMode = authMode
	if strings.TrimSpace(p.AudioQuality) != "" {
		s.audioQuality = strings.ToLower(strings.TrimSpace(p.AudioQuality))
	}
	if p.DevToken != "" {
		s.devToken = p.DevToken
	}
	if p.Storefront != "" {
		s.storefront = strings.ToLower(strings.TrimSpace(p.Storefront))
	}
	if p.ListeningHistory != nil {
		s.listenHistory = *p.ListeningHistory
	} else {
		s.listenHistory = true
	}
	s.userToken = strings.TrimSpace(p.UserToken)
	dataDir := s.dataDir
	s.cfgMu.Unlock()

	if dataDir != "" {
		useSongCache(s.engine, dataDir, p.SongCacheMB)
		if s.mut != nil {
			s.mut.SetCacheDir(filepath.Join(dataDir, "playback"))
		}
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
	}

	resolver, err := s.newPlaybackResolver(dataDir)
	if err != nil {
		return nil, &rpcError{Code: "internal", Message: err.Error()}
	}
	s.cfgMu.Lock()
	s.resolver = resolver
	s.cfgMu.Unlock()
	return map[string]any{"ok": true}, nil
}

type streamParams struct {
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

func (p *streamParams) effectiveKind() playback.Kind {
	switch strings.ToLower(strings.TrimSpace(p.Kind)) {
	case string(playback.KindUpload):
		return playback.KindUpload
	case string(playback.KindLibrary):
		return playback.KindLibrary
	case string(playback.KindRadio):
		return playback.KindRadio
	default:
		if strings.HasPrefix(p.TrackID, "i.") {
			return playback.KindUpload
		}
		if strings.HasPrefix(p.TrackID, "ra.") {
			return playback.KindRadio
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

func (s *remoteServer) resolvePlayQuality(p streamParams) string {
	kind := p.effectiveKind()
	if s.isMUTMode() && (kind == playback.KindCatalog || kind == playback.KindLibrary) && strings.TrimSpace(os.Getenv("AMHELPER_APPLE")) == "" {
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

	quality := s.resolvePlayQuality(p)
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
	if p.effectiveKind() == playback.KindCatalog {
		s.ensurePlaybackLeaseAsync(p.TrackID)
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
	quality := s.resolvePlayQuality(p)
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
	cacheDir := ""
	if strings.TrimSpace(dataDir) != "" {
		cacheDir = filepath.Join(dataDir, "playback")
	}
	return playback.New(playback.Config{
		HTTPClient: s.streamHTTPCli,
		API:        s.sharedAMPClient(),
		MediaUserToken: func(ctx context.Context, refresh bool) (string, error) {
			if refresh {
				if mgr, err := s.ensureNativeManager(); err == nil && mgr.Ready() {
					if got, err := mgr.MediaUserToken(ctx, "", true); err == nil && strings.TrimSpace(got.MusicToken) != "" {
						s.applySignedInToken(got.MusicToken, got.Region)
						return got.MusicToken, nil
					}
				}
			}
			return s.currentUserToken(), nil
		},
		Storefront: func(ctx context.Context) (string, error) {
			s.cfgMu.Lock()
			sf := s.storefront
			s.cfgMu.Unlock()
			return sf, nil
		},
		HelperBase: func(ctx context.Context) (string, error) {
			h, err := s.ensureInProcessHelper()
			if err != nil {
				return "", err
			}
			return h.BaseURL(), nil
		},
		CacheDir: cacheDir,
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
	kind := p.effectiveKind()
	if s.isMUTMode() && (kind == playback.KindCatalog || kind == playback.KindLibrary) && strings.TrimSpace(os.Getenv("AMHELPER_APPLE")) == "" {
		if err := s.mut.Warm(s.ctx, p.TrackID); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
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
	if err := r.Warm(s.ctx, playback.Request{ID: p.TrackID, Kind: kind, Quality: quality, Ahead: true}); err != nil {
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
	kind := p.effectiveKind()
	useMUT := s.isMUTMode() && (kind == playback.KindCatalog || kind == playback.KindLibrary) && strings.TrimSpace(os.Getenv("AMHELPER_APPLE")) == ""
	cacheQuality := quality
	if useMUT {
		cacheQuality = "high"
	}
	// A cache probe has no URL. A song already decrypted and kept plays without
	// resolving it again.
	probe, probeErr := s.engine.OpenTrack(streamCtx, player.TrackRequest{
		Key:              p.cacheKey(cacheQuality),
		TrackID:          p.TrackID,
		CacheID:          p.TrackID,
		Quality:          cacheQuality,
		ExpectedDuration: time.Duration(p.Duration) * time.Millisecond,
	})
	if probeErr == nil {
		return probe, nil
	}
	if !errors.Is(probeErr, player.ErrCacheMiss) {
		return nil, probeErr
	}

	var (
		st  *playback.Stream
		err error
	)
	if useMUT {
		st, err = s.mut.Resolve(resolveCtx, p.TrackID)
	} else {
		var r *playback.Resolver
		r, err = s.playbackResolver()
		if err == nil {
			st, err = r.Resolve(resolveCtx, playback.Request{ID: p.TrackID, Kind: kind, Quality: quality, Ahead: ahead})
		}
	}
	if err != nil {
		if re := nativeRPCError(err); re != nil {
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
		Key:              p.cacheKey(cacheQuality),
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
