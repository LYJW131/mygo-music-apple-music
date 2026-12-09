package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
)

// standInFairPlayEngine is an offline test-only amhelper.FairPlayEngine wired
// exclusively when AMHELPER_APPLE is set (e.g. e2e/mygo_test.go with
// cmd/fakeapple). Production runs never set AMHELPER_APPLE and always use
// *amcore.Manager directly in-process.
type standInFairPlayEngine struct {
	base   string
	client *http.Client
}

var _ amhelper.FairPlayEngine = (*standInFairPlayEngine)(nil)

func newStandInFairPlayEngine(baseURL string) *standInFairPlayEngine {
	return &standInFairPlayEngine{
		base:   strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		client: &http.Client{Timeout: 15 * time.Second},
	}
}

func (e *standInFairPlayEngine) Ready() bool       { return true }
func (e *standInFairPlayEngine) Regions() []string { return []string{"us"} }
func (e *standInFairPlayEngine) Accounts() []amcore.AccountInfo {
	return []amcore.AccountInfo{{ID: "standin", Name: "e2e@example.com", Region: "us", Ready: true, Default: true}}
}

func (e *standInFairPlayEngine) MediaUserToken(context.Context, string, bool) (amcore.Token, error) {
	return amcore.Token{
		MusicToken:    "e2e",
		Region:        "us",
		AccountID:     "standin",
		AccountName:   "e2e@example.com",
		RefreshedAt:   time.Now(),
		NextRefreshAt: time.Now().Add(time.Hour),
	}, nil
}

func (e *standInFairPlayEngine) M3U8(ctx context.Context, adamID string) (string, error) {
	reqURL := fmt.Sprintf("%s/m3u8?adamId=%s", e.base, url.QueryEscape(adamID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("stand-in /m3u8 HTTP %d", resp.StatusCode)
	}
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			M3U8 string `json:"m3u8"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		return "", err
	}
	if env.Code != 0 || env.Data.M3U8 == "" {
		return "", fmt.Errorf("stand-in /m3u8 failed: %s", env.Msg)
	}
	return env.Data.M3U8, nil
}

func (e *standInFairPlayEngine) Key(ctx context.Context, adamID, keyURI string) (*fairplay.Key, error) {
	reqURL := fmt.Sprintf("%s/key?adamId=%s&uri=%s", e.base, url.QueryEscape(adamID), url.QueryEscape(keyURI))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("stand-in /key HTTP %d", resp.StatusCode)
	}
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			KeyHex string `json:"keyHex"`
			IVHex  string `json:"ivHex"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		return nil, err
	}
	if env.Code != 0 {
		return nil, fmt.Errorf("stand-in /key failed: %s", env.Msg)
	}
	keyBytes, err := hex.DecodeString(strings.TrimSpace(env.Data.KeyHex))
	if err != nil {
		return nil, fmt.Errorf("stand-in keyHex: %w", err)
	}
	ivBytes, err := hex.DecodeString(strings.TrimSpace(env.Data.IVHex))
	if err != nil {
		return nil, fmt.Errorf("stand-in ivHex: %w", err)
	}
	return fairplay.NewKey(keyBytes, ivBytes)
}

func (e *standInFairPlayEngine) InvalidateKey(string) {}
