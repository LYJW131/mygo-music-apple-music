package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const maxCoverBytes = 16 << 20

var safeCoverName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

type coverSource struct {
	url     string
	cookies string
}

type coverFlight struct {
	done chan struct{}
	err  error
}

type coverRegisterItem struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Cookies string `json:"cookies,omitempty"`
}

// coverServer lazily binds a minimal 127.0.0.1 HTTP server solely for private
// blobstore playlist covers requested by MyGo Music's UI. Audio playback never
// uses this listener; it stays closed until coverRegister or cover is called.
type coverServer struct {
	srv    *http.Server
	base   string
	port   int
	secret string
}

func (s *remoteServer) ensureCoverServer() (string, error) {
	s.coverMu.Lock()
	if s.coverSrv != nil {
		base := s.coverSrv.base
		s.coverMu.Unlock()
		return base, nil
	}
	var secretBytes [16]byte
	if _, err := rand.Read(secretBytes[:]); err != nil {
		s.coverMu.Unlock()
		return "", err
	}
	secret := hex.EncodeToString(secretBytes[:])
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		s.coverMu.Unlock()
		return "", err
	}
	prefix := "/" + secret
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+prefix+"/cover/{name}", s.handleCoverGet)
	httpSrv := &http.Server{Handler: mux}
	go func() {
		if err := httpSrv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			log.Printf("cover server: %v", err)
		}
	}()
	tcpAddr := ln.Addr().(*net.TCPAddr)
	base := fmt.Sprintf("http://127.0.0.1:%d%s/cover/", tcpAddr.Port, prefix)
	s.coverSrv = &coverServer{
		srv:    httpSrv,
		base:   base,
		port:   tcpAddr.Port,
		secret: secret,
	}
	s.coverMu.Unlock()
	return base, nil
}

func (s *remoteServer) closeCoverServer() {
	s.coverMu.Lock()
	cs := s.coverSrv
	s.coverSrv = nil
	s.coverMu.Unlock()
	if cs != nil && cs.srv != nil {
		_ = cs.srv.Close()
	}
}

func (s *remoteServer) coversDirectory() string {
	s.cfgMu.Lock()
	dir := s.coversDir
	s.cfgMu.Unlock()
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "amhelper-covers")
	}
	return dir
}

func (s *remoteServer) registerCovers(items []coverRegisterItem) (string, error) {
	base, err := s.ensureCoverServer()
	if err != nil {
		return "", err
	}
	s.coverMu.Lock()
	if s.coverSources == nil {
		s.coverSources = make(map[string]coverSource)
	}
	for _, it := range items {
		name := strings.TrimSpace(it.Name)
		rawURL := strings.TrimSpace(it.URL)
		if name == "" || rawURL == "" || !safeCoverName.MatchString(name) || strings.Contains(name, "..") {
			continue
		}
		s.coverSources[name] = coverSource{url: rawURL, cookies: strings.TrimSpace(it.Cookies)}
	}
	s.coverMu.Unlock()
	return base, nil
}

func (s *remoteServer) lookupCoverSource(name string) (coverSource, bool) {
	s.coverMu.Lock()
	src, ok := s.coverSources[name]
	s.coverMu.Unlock()
	return src, ok
}

func (s *remoteServer) fetchAndStoreCover(ctx context.Context, name, rawURL, cookies string) (string, error) {
	name = strings.TrimSpace(name)
	if !safeCoverName.MatchString(name) || strings.Contains(name, "..") {
		return "", &rpcError{Code: "unavailable", Message: "invalid cover name"}
	}
	base, err := s.ensureCoverServer()
	if err != nil {
		return "", err
	}
	dir := s.coversDirectory()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, name)
	if !coverFileExists(dst) {
		if strings.TrimSpace(rawURL) == "" {
			return "", &rpcError{Code: "unavailable", Message: "cover url is required"}
		}
		if err := s.downloadCoverOnce(ctx, dir, dst, name, rawURL, cookies); err != nil {
			return "", err
		}
	}
	return base + name, nil
}

func (s *remoteServer) downloadCoverOnce(ctx context.Context, dir, dst, name, rawURL, cookies string) error {
	s.coverMu.Lock()
	if s.coverInflight == nil {
		s.coverInflight = make(map[string]*coverFlight)
	}
	if fl, ok := s.coverInflight[name]; ok {
		s.coverMu.Unlock()
		select {
		case <-fl.done:
			return fl.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	fl := &coverFlight{done: make(chan struct{})}
	s.coverInflight[name] = fl
	s.coverMu.Unlock()

	// Detach from a single caller's cancellation so sibling waiters still finish.
	dlCtx, cancel := context.WithTimeout(s.ctx, 60*time.Second)
	err := s.downloadCoverFile(dlCtx, dir, dst, rawURL, cookies)
	cancel()

	fl.err = err
	close(fl.done)
	s.coverMu.Lock()
	delete(s.coverInflight, name)
	s.coverMu.Unlock()
	return err
}

func (s *remoteServer) downloadCoverFile(ctx context.Context, dir, dst, rawURL, cookies string) error {
	if coverFileExists(dst) {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", playerAgent)
	req.Header.Set("Referer", "https://music.apple.com/")
	if strings.TrimSpace(cookies) != "" {
		req.Header.Set("Cookie", cookies)
	}
	resp, err := s.httpCli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("cover HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCoverBytes+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > maxCoverBytes {
		return errors.New("cover exceeds 16 MiB limit")
	}
	tmp, err := os.CreateTemp(dir, ".cover-*.part")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func (s *remoteServer) handleCoverGet(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if !safeCoverName.MatchString(name) || strings.Contains(name, "..") {
		http.Error(w, "invalid cover name", http.StatusBadRequest)
		return
	}
	full := filepath.Join(s.coversDirectory(), name)
	if !coverFileExists(full) {
		src, ok := s.lookupCoverSource(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		if _, err := s.fetchAndStoreCover(r.Context(), name, src.url, src.cookies); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, full)
}

func coverFileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
