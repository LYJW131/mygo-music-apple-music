package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AMDL-Web/amcore-go/amhelper"
)

const (
	localGuestPort    = 12340
	localReadyTimeout = 45 * time.Second
	localIdleTimeout  = 5 * time.Minute
)

// wrapperAccountInfo describes one Apple Music account registered on a wrapper.
type wrapperAccountInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	Region string `json:"region,omitempty"`
	Ready  bool   `json:"ready"`
}

// wrapperStatusInfo describes the active wrapper's state.
type wrapperStatusInfo struct {
	Mode     string               `json:"mode"` // "local" | "remote" | "none"
	Ready    bool                 `json:"ready"`
	Regions  []string             `json:"regions"`
	Accounts []wrapperAccountInfo `json:"accounts"`
}

// wrapperTokenInfo describes a fetched media-user-token from a wrapper.
type wrapperTokenInfo struct {
	Token   string `json:"token"`
	Region  string `json:"region"`
	Account string `json:"account"`
	Source  string `json:"source"` // "local" | "remote"
}

// wrapperLoginReply mirrors wrapper-manager's POST /login JSON envelope.
type wrapperLoginReply struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		LoginID string `json:"loginId"`
	} `json:"data"`
}

// wrapperHost coordinates remote vs local (amdl-vz) wrapper backends and keeps
// the embedded amcore-go/amhelper.Server synchronized with the active wrapper.
type wrapperHost struct {
	mu           sync.Mutex
	client       *http.Client
	dataDir      string
	pluginDir    string
	modePref     string // "auto" | "local" | "remote"
	remoteURL    string
	remoteKey    string
	appleTestURL string

	// Embedded amcore-go/amhelper HTTP server (used for FairPlay/AAC/upload decryption).
	amSrv *amhelper.Server

	// Local amdl-vz child state.
	localCmd   *exec.Cmd
	localStdin io.WriteCloser
	localURL   string
	localKey   string
	localDone  chan struct{}
	idleTimer  *time.Timer
	busyCount  int
	closed     bool

	// Test hooks.
	localIdleDuration time.Duration
}

func newWrapperHost() *wrapperHost {
	return &wrapperHost{
		client:            &http.Client{Timeout: 30 * time.Second},
		modePref:          "auto",
		appleTestURL:      os.Getenv("AMHELPER_APPLE"),
		localIdleDuration: localIdleTimeout,
	}
}

func (w *wrapperHost) configure(dataDir, pluginDir, mode, remoteURL, remoteKey string) error {
	w.mu.Lock()
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "auto"
	}
	remoteURL = strings.TrimRight(strings.TrimSpace(remoteURL), "/")
	remoteKey = strings.TrimSpace(remoteKey)

	dirChanged := dataDir != w.dataDir
	w.dataDir = dataDir
	w.pluginDir = pluginDir
	w.modePref = mode
	w.remoteURL = remoteURL
	w.remoteKey = remoteKey
	activeMode := w.resolvedModeLocked()
	var activeURL, activeKey string
	switch activeMode {
	case "remote":
		activeURL, activeKey = w.remoteURL, w.remoteKey
	case "local":
		activeURL, activeKey = w.localURL, w.localKey
	}
	oldSrv := w.amSrv
	if dirChanged && oldSrv != nil {
		w.amSrv = nil
	}
	w.mu.Unlock()

	if dirChanged && oldSrv != nil {
		_ = oldSrv.Close()
	}
	if activeMode != "local" {
		w.stopLocal()
	}
	return w.syncAmhelper(activeURL, activeKey)
}

func (w *wrapperHost) resolvedModeLocked() string {
	switch w.modePref {
	case "remote":
		if w.remoteURL != "" {
			return "remote"
		}
		return "none"
	case "local":
		if w.localArtifactsPresentLocked() {
			return "local"
		}
		return "none"
	default: // "auto"
		if w.remoteURL != "" {
			return "remote"
		}
		if w.localArtifactsPresentLocked() {
			return "local"
		}
		return "none"
	}
}

func (w *wrapperHost) mode() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.resolvedModeLocked()
}

// localSupported reports whether local amdl-vz virtualization is available on
// this machine and the required runner + guest runtime artifacts are present.
func (w *wrapperHost) localSupported() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.localArtifactsPresentLocked()
}

func (w *wrapperHost) localPathsLocked() (vzBin, kernelPath, initrdPath string) {
	var exeDir, exeParent string
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
		exeParent = filepath.Dir(exeDir)
	}
	if envBin := strings.TrimSpace(os.Getenv("AMHELPER_VZ_BIN")); envBin != "" {
		vzBin = envBin
	} else {
		cands := []string{}
		for _, dir := range []string{w.pluginDir, w.dataDir, exeParent} {
			if dir != "" {
				cands = append(cands, filepath.Join(dir, "bin", "amdl-vz"))
			}
		}
		if exeDir != "" {
			cands = append(cands, filepath.Join(exeDir, "amdl-vz"))
		}
		for _, cand := range cands {
			if isExecutableFile(cand) {
				vzBin = cand
				break
			}
		}
	}

	runtimeDirs := []string{}
	if envRT := strings.TrimSpace(os.Getenv("AMHELPER_VZ_RUNTIME")); envRT != "" {
		runtimeDirs = append(runtimeDirs, envRT)
	}
	for _, dir := range []string{w.pluginDir, w.dataDir, exeParent} {
		if dir != "" {
			runtimeDirs = append(runtimeDirs, filepath.Join(dir, "vz-runtime"))
		}
	}
	for _, rt := range runtimeDirs {
		k := filepath.Join(rt, "Image")
		i := filepath.Join(rt, "amdl-vz-initramfs.cpio.gz")
		if isRegularFile(k) && isRegularFile(i) {
			kernelPath, initrdPath = k, i
			break
		}
	}
	return vzBin, kernelPath, initrdPath
}

func (w *wrapperHost) localArtifactsPresentLocked() bool {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return false
	}
	vzBin, kernelPath, initrdPath := w.localPathsLocked()
	return vzBin != "" && kernelPath != "" && initrdPath != ""
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func isExecutableFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular() && (st.Mode()&0o111) != 0
}

// amhelperBase ensures the embedded amcore-go/amhelper.Server is running and
// returns its secret-prefixed localhost base URL.
func (w *wrapperHost) amhelperBase() (string, error) {
	w.mu.Lock()
	if w.amSrv != nil {
		base := w.amSrv.Base()
		w.mu.Unlock()
		return base, nil
	}
	activeURL, activeKey := w.activeEndpointLocked()
	w.mu.Unlock()

	if err := w.syncAmhelper(activeURL, activeKey); err != nil {
		return "", err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.amSrv == nil {
		return "", errors.New("amhelper server unavailable")
	}
	return w.amSrv.Base(), nil
}

func (w *wrapperHost) activeEndpointLocked() (baseURL, apiKey string) {
	switch w.resolvedModeLocked() {
	case "remote":
		return w.remoteURL, w.remoteKey
	case "local":
		return w.localURL, w.localKey
	default:
		return "", ""
	}
}

func (w *wrapperHost) syncAmhelper(wrapperURL, wrapperKey string) error {
	w.mu.Lock()
	srv := w.amSrv
	dataDir := w.dataDir
	appleURL := w.appleTestURL
	w.mu.Unlock()

	if srv != nil {
		return srv.SetWrapper(wrapperURL, wrapperKey)
	}
	var cacheDir, coversDir, uploadsDir string
	if dataDir != "" {
		cacheDir = filepath.Join(dataDir, "lossless")
		coversDir = dataDir
		uploadsDir = filepath.Join(dataDir, "uploads")
	}
	started, err := amhelper.Start(amhelper.Config{
		Wrapper: wrapperURL,
		Token:   wrapperKey,
		Cache:   cacheDir,
		Covers:  coversDir,
		Uploads: uploadsDir,
		Apple:   appleURL,
	})
	if err != nil {
		return err
	}
	w.mu.Lock()
	if w.amSrv != nil {
		w.mu.Unlock()
		_ = started.Close()
		return w.amSrv.SetWrapper(wrapperURL, wrapperKey)
	}
	w.amSrv = started
	w.mu.Unlock()
	return nil
}

// ensureEndpoint returns the active wrapper base URL, API key, and mode,
// starting local amdl-vz on demand when in local mode.
func (w *wrapperHost) ensureEndpoint(ctx context.Context) (baseURL, apiKey, mode string, err error) {
	w.mu.Lock()
	mode = w.resolvedModeLocked()
	switch mode {
	case "remote":
		baseURL, apiKey = w.remoteURL, w.remoteKey
		w.mu.Unlock()
		return baseURL, apiKey, mode, nil
	case "local":
		if w.localURL != "" && w.localCmd != nil {
			baseURL, apiKey = w.localURL, w.localKey
			w.resetIdleTimerLocked()
			w.mu.Unlock()
			return baseURL, apiKey, "local", nil
		}
		w.mu.Unlock()
		baseURL, apiKey, err = w.startLocal(ctx)
		if err != nil {
			return "", "", "local", err
		}
		return baseURL, apiKey, "local", nil
	default:
		w.mu.Unlock()
		return "", "", "none", &rpcError{Code: "setup", Message: "no wrapper configured and local virtualization is unavailable"}
	}
}

func (w *wrapperHost) startLocal(ctx context.Context) (string, string, error) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return "", "", errors.New("wrapper host closed")
	}
	if w.localURL != "" && w.localCmd != nil {
		u, k := w.localURL, w.localKey
		w.resetIdleTimerLocked()
		w.mu.Unlock()
		return u, k, nil
	}
	vzBin, kernelPath, initrdPath := w.localPathsLocked()
	if vzBin == "" || kernelPath == "" || initrdPath == "" {
		w.mu.Unlock()
		return "", "", &rpcError{Code: "unsupported", Message: "local amdl-vz binary or vz-runtime artifacts not found"}
	}
	accountsDir := filepath.Join(w.dataDir, "wrapper-accounts")
	if w.dataDir == "" {
		accountsDir = filepath.Join(os.TempDir(), "amhelper-wrapper-accounts")
	}
	w.mu.Unlock()

	if err := os.MkdirAll(accountsDir, 0o700); err != nil {
		return "", "", fmt.Errorf("create wrapper accounts dir: %w", err)
	}
	port, err := pickFreePort()
	if err != nil {
		return "", "", err
	}
	var keyRaw [32]byte
	if _, err := rand.Read(keyRaw[:]); err != nil {
		return "", "", fmt.Errorf("generate local wrapper key: %w", err)
	}
	localKey := base64.RawURLEncoding.EncodeToString(keyRaw[:])

	args := []string{
		"-kernel", kernelPath,
		"-initrd", initrdPath,
		"-accounts-dir", accountsDir,
		"-host-port", strconv.Itoa(port),
		"-guest-port", strconv.Itoa(localGuestPort),
		"-rosetta",
	}
	cmd := exec.Command(vzBin, args...)
	cmd.Env = append(os.Environ(), "AMDL_VZ_API_KEY="+localKey)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", "", fmt.Errorf("amdl-vz stdin pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return "", "", fmt.Errorf("start amdl-vz: %w", err)
	}

	done := make(chan struct{})
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	go func() {
		_ = cmd.Wait()
		close(done)
		w.mu.Lock()
		if w.localCmd == cmd {
			w.localCmd = nil
			w.localStdin = nil
			w.localURL = ""
			w.localKey = ""
			w.localDone = nil
		}
		w.mu.Unlock()
	}()

	// Poll GET /status until wrapper-manager inside the VM responds.
	waitCtx, cancel := context.WithTimeout(ctx, localReadyTimeout)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	ready := false
	for !ready {
		select {
		case <-done:
			return "", "", fmt.Errorf("amdl-vz exited before becoming ready")
		case <-waitCtx.Done():
			_ = stdin.Close()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			return "", "", fmt.Errorf("timed out waiting for local wrapper: %w", waitCtx.Err())
		case <-ticker.C:
			req, _ := http.NewRequestWithContext(waitCtx, http.MethodGet, baseURL+"/status", nil)
			req.Header.Set("Authorization", "Bearer "+localKey)
			if resp, rerr := w.client.Do(req); rerr == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					ready = true
				}
			}
		}
	}

	w.mu.Lock()
	w.localCmd = cmd
	w.localStdin = stdin
	w.localURL = baseURL
	w.localKey = localKey
	w.localDone = done
	w.resetIdleTimerLocked()
	w.mu.Unlock()

	if err := w.syncAmhelper(baseURL, localKey); err != nil {
		log.Printf("sync amhelper with local wrapper: %v", err)
	}
	return baseURL, localKey, nil
}

func (w *wrapperHost) holdBusy() func() {
	w.mu.Lock()
	w.busyCount++
	if w.idleTimer != nil {
		w.idleTimer.Stop()
	}
	w.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			w.mu.Lock()
			w.busyCount--
			if w.busyCount < 0 {
				w.busyCount = 0
			}
			if w.busyCount == 0 && w.localCmd != nil {
				w.resetIdleTimerLocked()
			}
			w.mu.Unlock()
		})
	}
}

func (w *wrapperHost) resetIdleTimerLocked() {
	if w.localCmd == nil || w.busyCount > 0 {
		return
	}
	d := w.localIdleDuration
	if d <= 0 {
		d = localIdleTimeout
	}
	if w.idleTimer != nil {
		w.idleTimer.Reset(d)
		return
	}
	w.idleTimer = time.AfterFunc(d, func() {
		w.mu.Lock()
		busy := w.busyCount > 0 || w.localCmd == nil
		w.mu.Unlock()
		if !busy {
			log.Print("local amdl-vz idle for 5m; shutting down")
			w.stopLocal()
		}
	})
}

func (w *wrapperHost) stopLocal() {
	w.mu.Lock()
	cmd := w.localCmd
	stdin := w.localStdin
	baseURL := w.localURL
	apiKey := w.localKey
	done := w.localDone
	if w.idleTimer != nil {
		w.idleTimer.Stop()
		w.idleTimer = nil
	}
	w.localCmd = nil
	w.localStdin = nil
	w.localURL = ""
	w.localKey = ""
	w.localDone = nil
	w.mu.Unlock()

	if cmd == nil {
		return
	}
	// Graceful guest flush first (~100 ms).
	if baseURL != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/shutdown", nil)
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		if resp, err := w.client.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		cancel()
	}
	if stdin != nil {
		_ = stdin.Close()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		}
	}
}

func (w *wrapperHost) close() {
	w.mu.Lock()
	w.closed = true
	srv := w.amSrv
	w.amSrv = nil
	w.mu.Unlock()

	w.stopLocal()
	if srv != nil {
		_ = srv.Close()
	}
}

func (w *wrapperHost) doWrapperJSON(ctx context.Context, method, baseURL, apiKey, path string, reqBody any, out any) (int, []byte, error) {
	var rd io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(baseURL, "/")+path, rd)
	if err != nil {
		return 0, nil, err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if out != nil && len(body) > 0 {
		_ = json.Unmarshal(body, out)
	}
	return resp.StatusCode, body, nil
}

func (w *wrapperHost) status(ctx context.Context) (wrapperStatusInfo, error) {
	mode := w.mode()
	if mode == "none" {
		return wrapperStatusInfo{Mode: "none", Ready: false, Regions: []string{}, Accounts: []wrapperAccountInfo{}}, nil
	}
	w.mu.Lock()
	var baseURL, apiKey string
	switch mode {
	case "remote":
		baseURL, apiKey = w.remoteURL, w.remoteKey
	case "local":
		baseURL, apiKey = w.localURL, w.localKey
	}
	w.mu.Unlock()

	// Do not force-boot local VM just for passive status probe if it isn't running yet,
	// unless accounts already exist on disk or caller explicitly starts it.
	if mode == "local" && baseURL == "" {
		return wrapperStatusInfo{Mode: "local", Ready: false, Regions: []string{}, Accounts: []wrapperAccountInfo{}}, nil
	}

	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Ready     bool                 `json:"ready"`
			Regions   []string             `json:"regions"`
			Instances []wrapperAccountInfo `json:"instances"`
		} `json:"data"`
	}
	code, _, err := w.doWrapperJSON(ctx, http.MethodGet, baseURL, apiKey, "/status", nil, &env)
	if err != nil || code >= 400 {
		return wrapperStatusInfo{Mode: mode, Ready: false, Regions: []string{}, Accounts: []wrapperAccountInfo{}}, err
	}
	regions := env.Data.Regions
	if regions == nil {
		regions = []string{}
	}
	accts := env.Data.Instances
	if accts == nil {
		accts = []wrapperAccountInfo{}
	}
	return wrapperStatusInfo{
		Mode:     mode,
		Ready:    env.Data.Ready,
		Regions:  regions,
		Accounts: accts,
	}, nil
}

func (w *wrapperHost) accounts(ctx context.Context) ([]wrapperAccountInfo, string, error) {
	mode := w.mode()
	if mode == "none" {
		return []wrapperAccountInfo{}, "none", nil
	}
	baseURL, apiKey, mode, err := w.ensureEndpoint(ctx)
	if err != nil {
		return nil, mode, err
	}
	var env struct {
		Code int `json:"code"`
		Data struct {
			Instances []wrapperAccountInfo `json:"instances"`
		} `json:"data"`
	}
	if _, _, err := w.doWrapperJSON(ctx, http.MethodGet, baseURL, apiKey, "/status", nil, &env); err != nil {
		return nil, mode, err
	}
	accts := env.Data.Instances
	if accts == nil {
		accts = []wrapperAccountInfo{}
	}
	return accts, mode, nil
}

func (w *wrapperHost) token(ctx context.Context, account string) (wrapperTokenInfo, error) {
	baseURL, apiKey, mode, err := w.ensureEndpoint(ctx)
	if err != nil {
		return wrapperTokenInfo{}, err
	}
	return w.fetchTokenFrom(ctx, baseURL, apiKey, mode, account)
}

func (w *wrapperHost) fetchTokenFrom(ctx context.Context, baseURL, apiKey, source, account string) (wrapperTokenInfo, error) {
	q := ""
	account = strings.TrimSpace(account)
	if account != "" {
		// Match wrapper-manager's /token?instance= (UUID) or /token?region=
		if len(account) == 36 && strings.Count(account, "-") == 4 {
			q = "?instance=" + url.QueryEscape(account)
		} else if len(account) == 2 {
			q = "?region=" + url.QueryEscape(account)
		} else {
			q = "?instance=" + url.QueryEscape(account)
		}
	}
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Token        string `json:"token"`
			MusicToken   string `json:"music_token"`
			MediaUserTok string `json:"media_user_token"`
			Region       string `json:"region"`
			Storefront   string `json:"storefront"`
			StorefrontID string `json:"storefront_id"`
			Account      string `json:"account"`
			Instance     string `json:"instance"`
			ID           string `json:"id"`
		} `json:"data"`
	}
	status, _, err := w.doWrapperJSON(ctx, http.MethodGet, baseURL, apiKey, "/token"+q, nil, &env)
	if err != nil {
		return wrapperTokenInfo{}, err
	}
	if status >= 400 || env.Code != 0 {
		msg := env.Msg
		if msg == "" {
			msg = fmt.Sprintf("wrapper token HTTP %d", status)
		}
		return wrapperTokenInfo{}, &rpcError{Code: "signIn", Message: msg}
	}
	tok := firstNonEmpty(env.Data.Token, env.Data.MusicToken, env.Data.MediaUserTok)
	reg := firstNonEmpty(env.Data.Region, env.Data.Storefront, env.Data.StorefrontID)
	acct := firstNonEmpty(env.Data.Account, env.Data.Instance, env.Data.ID, account)
	if tok == "" {
		return wrapperTokenInfo{}, &rpcError{Code: "signIn", Message: "wrapper returned empty token"}
	}
	return wrapperTokenInfo{
		Token:   tok,
		Region:  reg,
		Account: acct,
		Source:  source,
	}, nil
}

func (w *wrapperHost) wake(ctx context.Context) error {
	baseURL, apiKey, _, err := w.ensureEndpoint(ctx)
	if err != nil {
		return err
	}
	_, _, err = w.doWrapperJSON(ctx, http.MethodGet, baseURL, apiKey, "/status", nil, nil)
	return err
}

func (w *wrapperHost) login(ctx context.Context, username, password, code string) (wrapperLoginReply, string, string, string, error) {
	baseURL, apiKey, mode, err := w.ensureEndpoint(ctx)
	if err != nil {
		return wrapperLoginReply{}, "", "", "", err
	}
	payload := map[string]string{
		"username": username,
		"password": password,
	}
	if strings.TrimSpace(code) != "" {
		payload["code"] = strings.TrimSpace(code)
	}
	// Use a dedicated client with 120s timeout since wrapper-manager login waits up to 90s.
	loginClient := &http.Client{Timeout: 120 * time.Second}
	raw, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/login", bytes.NewReader(raw))
	if err != nil {
		return wrapperLoginReply{}, baseURL, apiKey, mode, err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := loginClient.Do(req)
	if err != nil {
		return wrapperLoginReply{}, baseURL, apiKey, mode, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return wrapperLoginReply{}, baseURL, apiKey, mode, err
	}
	var out wrapperLoginReply
	if err := json.Unmarshal(body, &out); err != nil {
		return wrapperLoginReply{}, baseURL, apiKey, mode, fmt.Errorf("decode login reply: %w", err)
	}
	return out, baseURL, apiKey, mode, nil
}

func pickFreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
