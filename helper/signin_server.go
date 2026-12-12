package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
)

const defaultSignInTimeout = 10 * time.Minute

type nativeAuthBackend interface {
	StartLogin(ctx context.Context, username, password string) (amcore.LoginResult, error)
	SubmitTwoFactor(ctx context.Context, loginID, code string) (amcore.LoginResult, error)
	MediaUserToken(ctx context.Context, selector string, forceRefresh bool) (amcore.Token, error)
	SetDefault(selector string) error
}

type loginOutcome struct {
	SignedIn  bool   `json:"signedIn"`
	Token     string `json:"token,omitempty"`
	Region    string `json:"region,omitempty"`
	Account   string `json:"account,omitempty"`
	AccountID string `json:"accountId,omitempty"`
	Next      int64  `json:"next,omitempty"`
	RefreshAt int64  `json:"refreshAt,omitempty"`
}

type loginSession struct {
	guard    *loginGuard
	id       string
	csrf     string
	loginURL string
	submit   string
	srv      *http.Server
	auth     nativeAuthBackend

	mu             sync.Mutex
	pendingLoginID string
	done           chan struct{}
	result         loginOutcome
	closed         bool
}

func (ls *loginSession) finish(res loginOutcome) {
	ls.mu.Lock()
	if ls.closed {
		ls.mu.Unlock()
		return
	}
	ls.result = res
	ls.closed = true
	close(ls.done)
	ls.mu.Unlock()
}

func (ls *loginSession) closeServer() {
	ls.finish(loginOutcome{SignedIn: false})
	if ls.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = ls.srv.Shutdown(ctx)
	}
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func tokenRefreshAtMs(next time.Time, now time.Time) int64 {
	const (
		minDelay = time.Minute
		maxDelay = time.Hour
	)
	if next.IsZero() {
		return now.Add(maxDelay).UnixMilli()
	}
	wait := next.Sub(now) + 5*time.Second
	if wait < minDelay {
		wait = minDelay
	}
	if wait > maxDelay {
		wait = maxDelay
	}
	return now.Add(wait).UnixMilli()
}

func formatNativeAuthError(err error) string {
	switch {
	case errors.Is(err, amcore.ErrDeviceLimitReached):
		return "This Apple ID reached Apple's 10-device limit (3058). Remove an unused device from your Apple Account and try again."
	case errors.Is(err, amcore.ErrInvalidTwoStepCode):
		return "Invalid verification code. Try again."
	case errors.Is(err, amcore.ErrLoginSessionNotFound):
		return "The verification session expired. Click Sign In to start again."
	case errors.Is(err, amcore.ErrCredentialsUnusable):
		return "Enter a valid Apple ID and password."
	case errors.Is(err, amcore.ErrSessionExpired):
		return "Your Apple ID session expired. Sign in again."
	case errors.Is(err, amcore.ErrAccountLimit):
		return "Maximum number of signed-in accounts reached."
	default:
		msg := strings.TrimSpace(err.Error())
		msg = strings.TrimPrefix(msg, "amcore: authentication failed: ")
		msg = strings.TrimPrefix(msg, "amcore: ")
		return msg
	}
}

func (s *remoteServer) startLoginSession(auth nativeAuthBackend) (*loginSession, error) {
	if auth == nil {
		mgr, err := s.ensureNativeManager()
		if err != nil {
			return nil, err
		}
		auth = mgr
	}
	sid, err := randomHex(16)
	if err != nil {
		return nil, err
	}
	csrf, err := randomHex(16)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	addr := ln.Addr().String()
	base := "http://" + addr + "/" + sid
	guard, _ := s.guardLogin(nil)
	ls := &loginSession{guard: guard,
		id:       sid,
		csrf:     csrf,
		loginURL: base + "/login",
		submit:   base + "/login/submit",
		auth:     auth,
		done:     make(chan struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /"+sid+"/login/info", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"sessionId": ls.id,
			"csrf":      ls.csrf,
			"submitUrl": ls.submit,
		})
	})
	mux.HandleFunc("POST /"+sid+"/login/submit", func(w http.ResponseWriter, r *http.Request) {
		ls.handleSubmit(w, r, s)
	})
	ls.srv = &http.Server{Handler: mux}
	go func() {
		if err := ls.srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			log.Printf("signin server: %v", err)
		}
	}()

	s.loginMu.Lock()
	if s.loginSessions == nil {
		s.loginSessions = make(map[string]*loginSession)
	}
	s.loginSessions[sid] = ls
	s.loginMu.Unlock()

	return ls, nil
}

func (ls *loginSession) handleSubmit(w http.ResponseWriter, r *http.Request, s *remoteServer) {
	var body struct {
		SessionID string `json:"sessionId"`
		CSRF      string `json:"csrf"`
		Username  string `json:"username"`
		Password  string `json:"password"`
		Code      string `json:"code"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "error", "message": "invalid JSON request"})
		return
	}
	if subtle.ConstantTimeCompare([]byte(body.SessionID), []byte(ls.id)) != 1 ||
		subtle.ConstantTimeCompare([]byte(body.CSRF), []byte(ls.csrf)) != 1 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "error", "message": "invalid sign-in session"})
		return
	}

	username := strings.TrimSpace(body.Username)
	password := body.Password
	code := strings.TrimSpace(body.Code)
	if username == "" || password == "" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "error", "message": "Enter your Apple ID and password."})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()

	var (
		res amcore.LoginResult
		err error
	)
	if code != "" {
		ls.mu.Lock()
		loginID := ls.pendingLoginID
		ls.mu.Unlock()
		if loginID == "" {
			loginID = amcore.AccountID(username)
		}
		res, err = ls.auth.SubmitTwoFactor(ctx, loginID, code)
	} else {
		res, err = ls.auth.StartLogin(ctx, username, password)
	}
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status":  "error",
			"message": formatNativeAuthError(err),
		})
		return
	}

	if res.Status == amcore.LoginStatusNeedsTwoStep {
		ls.mu.Lock()
		ls.pendingLoginID = firstNonEmpty(res.LoginID, amcore.AccountID(username))
		ls.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "2fa"})
		return
	}

	selector := res.LoginID
	if res.Account != nil && res.Account.ID != "" {
		selector = res.Account.ID
	}
	if selector == "" {
		selector = username
	}
	_ = ls.auth.SetDefault(selector)

	tok, err := ls.auth.MediaUserToken(ctx, selector, false)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status":  "error",
			"message": formatNativeAuthError(err),
		})
		return
	}

	region := strings.ToLower(strings.TrimSpace(tok.Region))
	now := time.Now()
	outcome := loginOutcome{
		SignedIn:  true,
		Token:     tok.MusicToken,
		Region:    region,
		Account:   firstNonEmpty(tok.AccountName, username),
		AccountID: firstNonEmpty(tok.AccountID, selector),
		Next:      tok.NextRefreshAt.Unix(),
		RefreshAt: tokenRefreshAtMs(tok.NextRefreshAt, now),
	}
	if !s.changeLogin(outcome.Token, region, outcome.AccountID, ls.guard) {
		ls.finish(loginOutcome{SignedIn: false})
		http.Error(w, "sign-in expired", http.StatusConflict)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
	ls.finish(outcome)
}

func (s *remoteServer) removeLoginSession(sid string) *loginSession {
	s.loginMu.Lock()
	ls := s.loginSessions[sid]
	delete(s.loginSessions, sid)
	s.loginMu.Unlock()
	return ls
}

func (s *remoteServer) closeAllLoginSessions() {
	s.loginMu.Lock()
	all := make([]*loginSession, 0, len(s.loginSessions))
	for id, ls := range s.loginSessions {
		all = append(all, ls)
		delete(s.loginSessions, id)
	}
	s.loginMu.Unlock()
	for _, ls := range all {
		ls.closeServer()
	}
}

func (s *remoteServer) waitLoginSession(ctx context.Context, sid string, timeout time.Duration) (loginOutcome, error) {
	s.loginMu.Lock()
	ls := s.loginSessions[sid]
	s.loginMu.Unlock()
	if ls == nil {
		return loginOutcome{}, &rpcError{Code: "unavailable", Message: "unknown sign-in session"}
	}
	if timeout <= 0 {
		timeout = defaultSignInTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	defer func() {
		if removed := s.removeLoginSession(sid); removed != nil {
			removed.closeServer()
		}
	}()

	select {
	case <-ls.done:
		ls.mu.Lock()
		res := ls.result
		ls.mu.Unlock()
		return res, nil
	case <-timer.C:
		return loginOutcome{SignedIn: false}, nil
	case <-ctx.Done():
		return loginOutcome{}, ctx.Err()
	}
}

func (s *remoteServer) showNativeSignIn(ctx context.Context, lang string) (loginOutcome, error) {
	if !signInWindowSupported() {
		return loginOutcome{}, &rpcError{Code: "unsupported", Message: "built-in sign-in window is not supported on this platform"}
	}
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		return loginOutcome{}, &rpcError{Code: "internal", Message: "cannot locate amhelper executable"}
	}
	ls, err := s.startLoginSession(nil)
	if err != nil {
		return loginOutcome{}, err
	}
	defer func() {
		if removed := s.removeLoginSession(ls.id); removed != nil {
			removed.closeServer()
		}
	}()

	args := []string{"--signin-window", ls.loginURL}
	if strings.TrimSpace(lang) != "" {
		args = append(args, "--lang", strings.TrimSpace(lang))
	}
	cmdCtx, cancelCmd := context.WithTimeout(ctx, defaultSignInTimeout)
	defer cancelCmd()

	cmd := exec.CommandContext(cmdCtx, exe, args...)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return loginOutcome{}, &rpcError{Code: "internal", Message: fmt.Sprintf("start sign-in window: %v", err)}
	}
	cmdDone := make(chan error, 1)
	go func() {
		cmdDone <- cmd.Wait()
	}()

	select {
	case <-ls.done:
		// Give the sign-in window a brief moment to display "Signed in" and exit cleanly.
		select {
		case <-cmdDone:
		case <-time.After(2 * time.Second):
			cancelCmd()
			<-cmdDone
		}
		ls.mu.Lock()
		res := ls.result
		ls.mu.Unlock()
		return res, nil
	case waitErr := <-cmdDone:
		ls.mu.Lock()
		res := ls.result
		ls.mu.Unlock()
		if res.SignedIn {
			return res, nil
		}
		if waitErr != nil && cmdCtx.Err() == nil {
			log.Printf("signin window exited: %v", waitErr)
		}
		return loginOutcome{SignedIn: false}, nil
	case <-cmdCtx.Done():
		<-cmdDone
		if errors.Is(cmdCtx.Err(), context.DeadlineExceeded) {
			return loginOutcome{SignedIn: false}, nil
		}
		return loginOutcome{}, cmdCtx.Err()
	}
}
