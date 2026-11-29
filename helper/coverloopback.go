package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const maxCoverBytes = 16 << 20

var safeCoverName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func (s *remoteServer) coversDirectory() string {
	s.cfgMu.Lock()
	dir := s.coversDir
	s.cfgMu.Unlock()
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "amhelper-covers")
	}
	return dir
}

func (s *remoteServer) fetchAndStoreCover(ctx context.Context, name, rawURL, cookies string) (string, error) {
	name = strings.TrimSpace(name)
	if !safeCoverName.MatchString(name) || strings.Contains(name, "..") {
		return "", &rpcError{Code: "unavailable", Message: "invalid cover name"}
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
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", playerAgent)
		req.Header.Set("Referer", "https://music.apple.com/")
		if strings.TrimSpace(cookies) != "" {
			req.Header.Set("Cookie", cookies)
		}
		resp, err := s.httpCli.Do(req)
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
	return s.wrapper.LoopbackURL("/cover/" + name), nil
}

func (s *remoteServer) handleCoverGet(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if !safeCoverName.MatchString(name) || strings.Contains(name, "..") {
		http.Error(w, "invalid cover name", http.StatusBadRequest)
		return
	}
	full := filepath.Join(s.coversDirectory(), name)
	if !coverFileExists(full) {
		http.NotFound(w, r)
		return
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
