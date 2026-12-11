package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/amhelper"
)

type coverRegisterItem struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

func (s *remoteServer) ensureCoverServer() (*amhelper.CoverServer, error) {
	dir := s.coversDirectory()
	s.coverMu.Lock()
	if s.coverSrv != nil && s.coverDir == dir {
		cs := s.coverSrv
		s.coverMu.Unlock()
		return cs, nil
	}
	old := s.coverSrv
	s.coverSrv = nil
	s.coverDir = ""
	s.coverMu.Unlock()
	if old != nil {
		_ = old.Close()
	}

	cs, err := amhelper.StartCoverServer(dir, s.httpCli)
	if err != nil {
		return nil, err
	}
	s.coverMu.Lock()
	if s.coverSrv != nil && s.coverDir == dir {
		existing := s.coverSrv
		s.coverMu.Unlock()
		_ = cs.Close()
		return existing, nil
	}
	s.coverSrv = cs
	s.coverDir = dir
	s.coverMu.Unlock()
	return cs, nil
}

func (s *remoteServer) closeCoverServer() {
	s.coverMu.Lock()
	cs := s.coverSrv
	s.coverSrv = nil
	s.coverDir = ""
	s.coverMu.Unlock()
	if cs != nil {
		_ = cs.Close()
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

func resolveCoverName(name, rawURL string) string {
	name = strings.TrimSpace(name)
	if name != "" {
		return name
	}
	if extracted, ok := amhelper.BlobstoreCoverName(rawURL); ok {
		return extracted
	}
	return ""
}

func (s *remoteServer) registerCovers(items []coverRegisterItem) (string, error) {
	cs, err := s.ensureCoverServer()
	if err != nil {
		return "", err
	}
	entries := make(map[string]string, len(items))
	for _, it := range items {
		name := resolveCoverName(it.Name, it.URL)
		rawURL := strings.TrimSpace(it.URL)
		if name == "" || rawURL == "" {
			continue
		}
		entries[name] = rawURL
	}
	cs.RegisterCovers(entries)
	return cs.BaseURL() + "/cover/", nil
}

func (s *remoteServer) fetchAndStoreCover(ctx context.Context, name, rawURL string) (string, error) {
	cs, err := s.ensureCoverServer()
	if err != nil {
		return "", err
	}
	name = resolveCoverName(name, rawURL)
	if !cs.RegisterCover(name, rawURL) {
		return "", &rpcError{Code: "unavailable", Message: "invalid cover name or url"}
	}
	coverURL := cs.CoverURL(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, coverURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := amhelper.NewInProcessRoundTripper(cs.Handler()).RoundTrip(req)
	if err != nil {
		return "", &rpcError{Code: "unavailable", Message: err.Error()}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", &rpcError{Code: "unavailable", Message: fmt.Sprintf("cover HTTP %d", resp.StatusCode)}
	}
	return coverURL, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
