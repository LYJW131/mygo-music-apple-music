package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	loginSessionTTL = 5 * time.Minute
	maxCoverBytes   = 16 << 20
)

var safeCoverName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

type loginOutcome struct {
	SignedIn bool   `json:"signedIn"`
	Token    string `json:"token,omitempty"`
	Region   string `json:"region,omitempty"`
	Account  string `json:"account,omitempty"`
}

type loginSession struct {
	id        string
	csrf      string
	createdAt time.Time
	done      chan loginOutcome
	doneOnce  sync.Once
	release   func()
}

func (s *loginSession) finish(o loginOutcome) {
	s.doneOnce.Do(func() {
		s.done <- o
		close(s.done)
		if s.release != nil {
			s.release()
		}
	})
}

// loopbackHTTP serves the ephemeral 127.0.0.1 2FA sign-in UI and cached cover
// images under a random 128-bit secret prefix.
type loopbackHTTP struct {
	ln      net.Listener
	srv     *http.Server
	port    int
	secret  string
	wrapper *wrapperHost
	client  *http.Client

	mu        sync.Mutex
	coversDir string
	sessions  map[string]*loginSession
}

func newLoopbackHTTP(w *wrapperHost) (*loopbackHTTP, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	var sec [16]byte
	if _, err := rand.Read(sec[:]); err != nil {
		_ = ln.Close()
		return nil, err
	}
	h := &loopbackHTTP{
		ln:       ln,
		port:     ln.Addr().(*net.TCPAddr).Port,
		secret:   hex.EncodeToString(sec[:]),
		wrapper:  w,
		client:   &http.Client{Timeout: 30 * time.Second},
		sessions: map[string]*loginSession{},
	}
	prefix := "/" + h.secret
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+prefix+"/login", h.handleLoginPage)
	mux.HandleFunc("POST "+prefix+"/login/submit", h.handleLoginSubmit)
	mux.HandleFunc("GET "+prefix+"/cover/{name}", h.handleCoverGet)

	h.srv = &http.Server{
		Handler:      h.securityHeaders(mux),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 120 * time.Second,
	}
	go func() {
		_ = h.srv.Serve(ln)
	}()
	return h, nil
}

func (h *loopbackHTTP) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

func (h *loopbackHTTP) setCoversDir(dir string) {
	h.mu.Lock()
	h.coversDir = dir
	h.mu.Unlock()
}

func (h *loopbackHTTP) close() {
	h.mu.Lock()
	for id, s := range h.sessions {
		s.finish(loginOutcome{SignedIn: false})
		delete(h.sessions, id)
	}
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = h.srv.Shutdown(ctx)
}

func (h *loopbackHTTP) startLoginSession() (loginURL, sessionID string, err error) {
	var idBytes, csrfBytes [16]byte
	if _, err = rand.Read(idBytes[:]); err != nil {
		return "", "", err
	}
	if _, err = rand.Read(csrfBytes[:]); err != nil {
		return "", "", err
	}
	sid := hex.EncodeToString(idBytes[:])
	sess := &loginSession{
		id:        sid,
		csrf:      hex.EncodeToString(csrfBytes[:]),
		createdAt: time.Now(),
		done:      make(chan loginOutcome, 1),
		release:   h.wrapper.holdBusy(),
	}

	h.mu.Lock()
	h.pruneSessionsLocked()
	h.sessions[sid] = sess
	h.mu.Unlock()

	time.AfterFunc(loginSessionTTL, func() {
		h.mu.Lock()
		if cur, ok := h.sessions[sid]; ok && cur == sess {
			delete(h.sessions, sid)
		}
		h.mu.Unlock()
		sess.finish(loginOutcome{SignedIn: false})
	})

	loginURL = fmt.Sprintf("http://127.0.0.1:%d/%s/login?session=%s", h.port, h.secret, sid)
	return loginURL, sid, nil
}

func (h *loopbackHTTP) waitLoginSession(ctx context.Context, sessionID string, timeout time.Duration) (loginOutcome, error) {
	h.mu.Lock()
	sess := h.sessions[sessionID]
	h.mu.Unlock()
	if sess == nil {
		return loginOutcome{}, &rpcError{Code: "unavailable", Message: "login session not found or expired"}
	}
	if timeout <= 0 || timeout > loginSessionTTL {
		timeout = loginSessionTTL
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case out := <-sess.done:
		return out, nil
	case <-timer.C:
		h.mu.Lock()
		if cur, ok := h.sessions[sessionID]; ok && cur == sess {
			delete(h.sessions, sessionID)
		}
		h.mu.Unlock()
		sess.finish(loginOutcome{SignedIn: false})
		return loginOutcome{SignedIn: false}, nil
	case <-ctx.Done():
		return loginOutcome{}, ctx.Err()
	}
}

func (h *loopbackHTTP) pruneSessionsLocked() {
	now := time.Now()
	for id, s := range h.sessions {
		if now.Sub(s.createdAt) > loginSessionTTL {
			s.finish(loginOutcome{SignedIn: false})
			delete(h.sessions, id)
		}
	}
}

func (h *loopbackHTTP) activeSession(sid string) *loginSession {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneSessionsLocked()
	if sid != "" {
		return h.sessions[sid]
	}
	// If no query param was given, return the most recently created session.
	var latest *loginSession
	for _, s := range h.sessions {
		if latest == nil || s.createdAt.After(latest.createdAt) {
			latest = s
		}
	}
	return latest
}

func (h *loopbackHTTP) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	sess := h.activeSession(strings.TrimSpace(r.URL.Query().Get("session")))
	if sess == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusGone)
		_, _ = io.WriteString(w, `<!doctype html><html><body style="font-family:-apple-system,sans-serif;padding:40px;text-align:center"><h2>登录会话已过期 / Login session expired</h2><p>请返回 MyGo Music 重新发起登录。<br>Please return to MyGo Music and start sign-in again.</p></body></html>`)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	page := strings.NewReplacer(
		"{{SESSION_ID}}", html.EscapeString(sess.id),
		"{{CSRF_TOKEN}}", html.EscapeString(sess.csrf),
		"{{SUBMIT_URL}}", "/"+h.secret+"/login/submit",
	).Replace(loginPageHTML)
	_, _ = io.WriteString(w, page)
}

func (h *loopbackHTTP) handleLoginSubmit(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SessionID string `json:"sessionId"`
		CSRF      string `json:"csrf"`
		Username  string `json:"username"`
		Password  string `json:"password"`
		Code      string `json:"code"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
		writeLoopbackJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "invalid request body"})
		return
	}
	sess := h.activeSession(strings.TrimSpace(body.SessionID))
	if sess == nil {
		writeLoopbackJSON(w, http.StatusGone, map[string]any{"status": "error", "message": "会话已过期 / Session expired"})
		return
	}
	if subtle.ConstantTimeCompare([]byte(body.CSRF), []byte(sess.csrf)) != 1 {
		writeLoopbackJSON(w, http.StatusForbidden, map[string]any{"status": "error", "message": "安全校验失败 / Invalid CSRF token"})
		return
	}
	username := strings.TrimSpace(body.Username)
	if username == "" || body.Password == "" {
		writeLoopbackJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请输入 Apple ID 和密码 / Enter Apple ID and password"})
		return
	}

	reply, baseURL, apiKey, mode, err := h.wrapper.login(r.Context(), username, body.Password, body.Code)
	if err != nil {
		writeLoopbackJSON(w, http.StatusBadGateway, map[string]any{"status": "error", "message": err.Error()})
		return
	}
	switch reply.Code {
	case 2:
		writeLoopbackJSON(w, http.StatusOK, map[string]any{
			"status":  "2fa",
			"message": "请输入设备收到的 6 位双重认证验证码 / Enter the 6-digit verification code sent to your device",
		})
		return
	case 0:
		// Fetch token from the wrapper (with brief retries while the newly registered lite instance warms).
		var tok wrapperTokenInfo
		var lastErr error
		acct := firstNonEmpty(reply.Data.LoginID, username)
		for range 12 {
			tok, lastErr = h.wrapper.fetchTokenFrom(r.Context(), baseURL, apiKey, mode, acct)
			if lastErr == nil && tok.Token != "" {
				break
			}
			select {
			case <-r.Context().Done():
				lastErr = r.Context().Err()
				break
			case <-time.After(350 * time.Millisecond):
			}
		}
		if lastErr != nil || tok.Token == "" {
			msg := "已登录但获取令牌失败 / Signed in, but fetching token failed"
			if lastErr != nil {
				msg += ": " + lastErr.Error()
			}
			writeLoopbackJSON(w, http.StatusBadGateway, map[string]any{"status": "error", "message": msg})
			return
		}
		h.mu.Lock()
		delete(h.sessions, sess.id)
		h.mu.Unlock()
		sess.finish(loginOutcome{
			SignedIn: true,
			Token:    tok.Token,
			Region:   tok.Region,
			Account:  firstNonEmpty(tok.Account, acct),
		})
		writeLoopbackJSON(w, http.StatusOK, map[string]any{
			"status":  "ok",
			"message": "登录成功，可以关闭此页面 / Signed in, you may close this tab",
		})
	default:
		msg := reply.Msg
		if msg == "" {
			msg = fmt.Sprintf("登录失败 (code %d) / Sign-in failed", reply.Code)
		}
		writeLoopbackJSON(w, http.StatusOK, map[string]any{"status": "error", "message": msg})
	}
}

func (h *loopbackHTTP) fetchAndStoreCover(ctx context.Context, name, rawURL, cookies string) (string, error) {
	name = strings.TrimSpace(name)
	if !safeCoverName.MatchString(name) || strings.Contains(name, "..") {
		return "", &rpcError{Code: "unavailable", Message: "invalid cover name"}
	}
	h.mu.Lock()
	dir := h.coversDir
	h.mu.Unlock()
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "amhelper-covers")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, name)
	if !isRegularFile(dst) {
		if strings.TrimSpace(rawURL) == "" {
			return "", &rpcError{Code: "unavailable", Message: "cover url is required"}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", playerAgent)
		req.Header.Set("Referer", "https://music.apple.com/")
		if strings.TrimSpace(cookies) != "" {
			req.Header.Set("Cookie", cookies)
		}
		resp, err := h.client.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("cover HTTP %d", resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxCoverBytes+1))
		if err != nil {
			return "", err
		}
		if int64(len(data)) > maxCoverBytes {
			return "", errors.New("cover exceeds 16 MiB limit")
		}
		tmp, err := os.CreateTemp(dir, ".cover-*.part")
		if err != nil {
			return "", err
		}
		tmpPath := tmp.Name()
		if _, err := tmp.Write(data); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
			return "", err
		}
		if err := tmp.Close(); err != nil {
			_ = os.Remove(tmpPath)
			return "", err
		}
		if err := os.Rename(tmpPath, dst); err != nil {
			_ = os.Remove(tmpPath)
			return "", err
		}
	}
	return fmt.Sprintf("http://127.0.0.1:%d/%s/cover/%s", h.port, h.secret, name), nil
}

func (h *loopbackHTTP) handleCoverGet(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if !safeCoverName.MatchString(name) || strings.Contains(name, "..") {
		http.Error(w, "invalid cover name", http.StatusBadRequest)
		return
	}
	h.mu.Lock()
	dir := h.coversDir
	h.mu.Unlock()
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "amhelper-covers")
	}
	full := filepath.Join(dir, name)
	if !isRegularFile(full) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, full)
}

func writeLoopbackJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

const loginPageHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Apple Music 登录 / Sign In</title>
<style>
:root{color-scheme:light dark;--bg:#f5f5f7;--card:#ffffff;--text:#1d1d1f;--muted:#6e6e73;--border:#d2d2d7;--accent:#fa233b;--accent-hover:#d91b31;--ok:#1f883d;--err:#cf222e}
@media (prefers-color-scheme:dark){:root{--bg:#141416;--card:#1f1f23;--text:#f5f5f7;--muted:#a1a1a6;--border:#38383d}}
*{box-sizing:border-box}
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;background:var(--bg);color:var(--text);font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;padding:24px}
.card{width:100%;max-width:400px;background:var(--card);border:1px solid var(--border);border-radius:16px;padding:28px;box-shadow:0 8px 30px rgba(0,0,0,.08)}
h1{margin:0 0 6px;font-size:20px;font-weight:650}
.sub{margin:0 0 20px;font-size:13px;color:var(--muted);line-height:1.5}
label{display:block;font-size:13px;font-weight:500;margin:12px 0 6px}
input{width:100%;padding:10px 12px;border-radius:10px;border:1px solid var(--border);background:transparent;color:var(--text);font-size:15px}
input:focus{outline:2px solid var(--accent);border-color:transparent}
button{width:100%;margin-top:18px;padding:11px 14px;border:0;border-radius:10px;background:var(--accent);color:#fff;font-size:15px;font-weight:600;cursor:pointer}
button:hover:not(:disabled){background:var(--accent-hover)}
button:disabled{opacity:.6;cursor:default}
.msg{margin-top:14px;font-size:13px;line-height:1.5;min-height:20px}
.msg.err{color:var(--err)}
.msg.ok{color:var(--ok);font-weight:600}
.hidden{display:none}
.foot{margin-top:16px;font-size:12px;color:var(--muted);line-height:1.4}
</style>
</head>
<body>
<div class="card">
  <h1>Apple Music 登录 / Sign In</h1>
  <p class="sub">仅通过本机回环地址 (127.0.0.1) 提交至本地无损解码环境，密码不会被写入日志。<br>Credentials stay on localhost (127.0.0.1) for your local lossless session.</p>
  <form id="f" autocomplete="on">
    <label for="u">Apple ID / 邮箱</label>
    <input id="u" name="username" type="email" required autocomplete="username" placeholder="name@example.com">
    <label for="p">密码 / Password</label>
    <input id="p" name="password" type="password" required autocomplete="current-password">
    <div id="codeWrap" class="hidden">
      <label for="c">双重认证验证码 / 6-Digit 2FA Code</label>
      <input id="c" name="code" type="text" inputmode="numeric" pattern="[0-9]{6}" maxlength="6" autocomplete="one-time-code" placeholder="123456">
    </div>
    <button id="btn" type="submit">继续 / Continue</button>
    <div id="msg" class="msg"></div>
  </form>
  <p class="foot">此一次性页面将在 5 分钟后自动失效。/ This one-time page expires in 5 minutes.</p>
</div>
<script>
const sessionId = "{{SESSION_ID}}";
const csrf = "{{CSRF_TOKEN}}";
const submitUrl = "{{SUBMIT_URL}}";
const form = document.getElementById("f");
const btn = document.getElementById("btn");
const msg = document.getElementById("msg");
const codeWrap = document.getElementById("codeWrap");
const codeInput = document.getElementById("c");
let need2fa = false;

form.addEventListener("submit", async (e) => {
  e.preventDefault();
  btn.disabled = true;
  msg.className = "msg";
  msg.textContent = need2fa ? "正在验证双重认证码… / Verifying 2FA code…" : "正在连接本地服务并登录… / Signing in…";
  try {
    const res = await fetch(submitUrl, {
      method: "POST",
      headers: {"Content-Type": "application/json"},
      body: JSON.stringify({
        sessionId,
        csrf,
        username: document.getElementById("u").value.trim(),
        password: document.getElementById("p").value,
        code: need2fa ? codeInput.value.trim() : ""
      })
    });
    const data = await res.json();
    if (data.status === "2fa") {
      need2fa = true;
      codeWrap.classList.remove("hidden");
      codeInput.required = true;
      codeInput.focus();
      msg.className = "msg";
      msg.textContent = data.message || "请输入 6 位验证码 / Enter 6-digit code";
      btn.textContent = "提交验证码 / Verify";
      btn.disabled = false;
      return;
    }
    if (data.status === "ok") {
      msg.className = "msg ok";
      msg.textContent = data.message || "登录成功，可以关闭此页面 / Signed in, you may close this tab";
      btn.textContent = "已完成 / Done";
      return;
    }
    msg.className = "msg err";
    msg.textContent = data.message || "登录失败 / Sign-in failed";
    btn.disabled = false;
  } catch (err) {
    msg.className = "msg err";
    msg.textContent = "请求失败 / Request failed: " + err.message;
    btn.disabled = false;
  }
});
</script>
</body>
</html>`
