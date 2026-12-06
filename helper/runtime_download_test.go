//go:build (darwin && arm64) || (linux && amd64) || (windows && amd64)

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	fakeV2ServerScript = "#!/bin/sh\n# --runtime-dir --base-dir --authenticate\necho ok-v2\n"
	fakeV1ServerScript = "#!/bin/sh\n# --runtime-dir --base-dir --login\necho old-v1\n"
)

func platformRuntimeNames() (serverName, sentinel string) {
	serverName = "native-lite-server"
	sentinel = "runtime/wrapper-main"
	switch runtime.GOOS {
	case "linux":
		sentinel = "libdrm_client.so"
	case "windows":
		serverName = "native-lite-server.exe"
		sentinel = "libdrm_client.dll"
	}
	return serverName, sentinel
}

func seedFakeRuntimeDir(t *testing.T, rtDir string, v2Binary bool, protocolMarker *string) {
	t.Helper()
	serverName, sentinel := platformRuntimeNames()
	srvPath := filepath.Join(rtDir, serverName)
	sentinelPath := filepath.Join(rtDir, filepath.FromSlash(sentinel))
	if err := os.MkdirAll(filepath.Dir(srvPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(sentinelPath), 0o755); err != nil {
		t.Fatal(err)
	}
	script := fakeV1ServerScript
	if v2Binary {
		script = fakeV2ServerScript
	}
	if err := os.WriteFile(srvPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sentinelPath, []byte("sentinel"), 0o644); err != nil {
		t.Fatal(err)
	}
	if protocolMarker != nil {
		if err := os.WriteFile(filepath.Join(rtDir, nativeProtocolVersionFile), []byte(*protocolMarker), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func buildFakeRuntimeZipWithContent(t *testing.T, serverContent, versionTxt string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	serverName, sentinel := platformRuntimeNames()

	hdr := &zip.FileHeader{Name: "native-runtime/" + serverName, Method: zip.Deflate}
	hdr.SetMode(0o644) // deliberately non-exec to verify extractor enforces 0755
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte(serverContent))

	w2, err := zw.Create("native-runtime/" + sentinel)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w2.Write([]byte("sentinel"))

	if versionTxt != "" {
		w3, err := zw.Create("native-runtime/VERSION.txt")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w3.Write([]byte(versionTxt))
	}

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func buildFakeRuntimeZip(t *testing.T) ([]byte, string) {
	t.Helper()
	return buildFakeRuntimeZipWithContent(t, fakeV2ServerScript, "commit:  02fec79\n")
}

func TestDownloadAndInstallNativeRuntime(t *testing.T) {
	zipBytes, shaHex := buildFakeRuntimeZip(t)
	badSHA := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			if badSHA {
				_, _ = w.Write([]byte(strings.Repeat("0", 64) + "  native-runtime.zip\n"))
				return
			}
			_, _ = w.Write([]byte(shaHex + "  native-runtime.zip\n"))
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zipBytes)
	}))
	defer srv.Close()

	t.Setenv("AMHELPER_RUNTIME_URL", srv.URL+"/native-runtime.zip")

	dataDir := t.TempDir()
	if nativeRuntimeInstalled(dataDir, "") {
		t.Fatal("expected runtime not installed initially")
	}

	var stages []string
	err := downloadAndInstallNativeRuntime(context.Background(), dataDir, func(p runtimeDownloadProgress) {
		if len(stages) == 0 || stages[len(stages)-1] != p.Stage {
			stages = append(stages, p.Stage)
		}
	})
	if err != nil {
		t.Fatalf("downloadAndInstallNativeRuntime failed: %v", err)
	}
	if !nativeRuntimeInstalled(dataDir, "") {
		t.Fatal("expected runtime installed after download")
	}
	ver, ok := readNativeProtocolVersion(filepath.Join(dataDir, "native-runtime"))
	if !ok || ver != nativeProtocolVersion {
		t.Fatalf("protocol version marker = %q (ok=%v), want %q", ver, ok, nativeProtocolVersion)
	}
	tag, ok := readNativeRuntimeTag(filepath.Join(dataDir, "native-runtime"))
	if !ok || tag != pinnedNativeLiteTag {
		t.Fatalf("runtime tag marker = %q (ok=%v), want %q", tag, ok, pinnedNativeLiteTag)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(filepath.Join(dataDir, "native-runtime", "native-lite-server"))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode()&0o111 == 0 {
			t.Fatalf("expected executable native-lite-server, got %v", st.Mode())
		}
	}
	if len(stages) < 3 || stages[0] != "downloading" || stages[1] != "verifying" || stages[2] != "extracting" {
		t.Fatalf("unexpected progress stages: %v", stages)
	}

	// Checksum mismatch must fail cleanly and not install.
	badSHA = true
	dataDir2 := t.TempDir()
	if err := downloadAndInstallNativeRuntime(context.Background(), dataDir2, nil); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("expected checksum error, got %v", err)
	}
	if nativeRuntimeInstalled(dataDir2, "") {
		t.Fatal("runtime should not be installed after checksum mismatch")
	}
}

func TestStaleV1CacheTriggersRedownloadAndPreservesAccounts(t *testing.T) {
	zipBytes, shaHex := buildFakeRuntimeZip(t)
	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			_, _ = w.Write([]byte(shaHex + "  native-runtime.zip\n"))
			return
		}
		downloads.Add(1)
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zipBytes)
	}))
	defer srv.Close()

	t.Setenv("AMHELPER_RUNTIME_URL", srv.URL+"/native-runtime.zip")

	dataDir := t.TempDir()
	rtDir := filepath.Join(dataDir, "native-runtime")

	// Simulate an existing v0.4.3 (protocol v1) cached runtime with no marker.
	seedFakeRuntimeDir(t, rtDir, false, nil)
	legacyFile := filepath.Join(rtDir, "v1-only-file")
	if err := os.WriteFile(legacyFile, []byte("legacy"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Simulate a signed-in local account that must survive runtime upgrade.
	acctDir := filepath.Join(dataDir, "wrapper-accounts", "instances", "11111111-1111-1111-1111-111111111111")
	if err := os.MkdirAll(acctDir, 0o700); err != nil {
		t.Fatal(err)
	}
	acctMarker := filepath.Join(acctDir, "APPLE_ID")
	if err := os.WriteFile(acctMarker, []byte("listener@example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if isValidNativeRuntimeDir(rtDir) {
		t.Fatal("expected v1 cache without protocol marker to be rejected")
	}
	if nativeRuntimeInstalled(dataDir, "") {
		t.Fatal("expected nativeRuntimeInstalled=false for v1 cache without protocol marker")
	}

	// Explicit v1 protocol marker must also be rejected.
	v1 := "1\n"
	if err := os.WriteFile(filepath.Join(rtDir, nativeProtocolVersionFile), []byte(v1), 0o644); err != nil {
		t.Fatal(err)
	}
	if isValidNativeRuntimeDir(rtDir) || nativeRuntimeInstalled(dataDir, "") {
		t.Fatal("expected v1 cache with protocol marker 1 to be rejected")
	}

	// Re-download must replace the stale v1 directory atomically with v2.
	if err := downloadAndInstallNativeRuntime(context.Background(), dataDir, nil); err != nil {
		t.Fatalf("upgrade download failed: %v", err)
	}
	if downloads.Load() != 1 {
		t.Fatalf("download count = %d, want 1", downloads.Load())
	}
	if !isValidNativeRuntimeDir(rtDir) || !nativeRuntimeInstalled(dataDir, "") {
		t.Fatal("expected upgraded v2 runtime to be valid and installed")
	}
	if _, err := os.Stat(legacyFile); !os.IsNotExist(err) {
		t.Fatalf("expected legacy v1 file to be replaced, stat err=%v", err)
	}
	ver, ok := readNativeProtocolVersion(rtDir)
	if !ok || ver != nativeProtocolVersion {
		t.Fatalf("protocol version after upgrade = %q (ok=%v), want %q", ver, ok, nativeProtocolVersion)
	}
	tag, ok := readNativeRuntimeTag(rtDir)
	if !ok || tag != pinnedNativeLiteTag {
		t.Fatalf("runtime tag after upgrade = %q (ok=%v), want %q", tag, ok, pinnedNativeLiteTag)
	}

	// Signed-in account session data must remain untouched.
	gotAcct, err := os.ReadFile(acctMarker)
	if err != nil {
		t.Fatalf("account session lost during runtime upgrade: %v", err)
	}
	if strings.TrimSpace(string(gotAcct)) != "listener@example.com" {
		t.Fatalf("unexpected account data after upgrade: %q", string(gotAcct))
	}
}

func TestBundledPluginDirValidationPolicy(t *testing.T) {
	pluginDir := t.TempDir()
	rtDir := filepath.Join(pluginDir, "native-runtime")

	// Offline/dev v2 bundle shipped with this plugin build without a marker is accepted.
	seedFakeRuntimeDir(t, rtDir, true, nil)
	if !nativeRuntimeInstalled("", pluginDir) {
		t.Fatal("expected bundled pluginDir native-runtime without marker to be accepted")
	}

	// An explicit older protocol marker in pluginDir is rejected.
	v1 := "1\n"
	if err := os.WriteFile(filepath.Join(rtDir, nativeProtocolVersionFile), []byte(v1), 0o644); err != nil {
		t.Fatal(err)
	}
	if nativeRuntimeInstalled("", pluginDir) {
		t.Fatal("expected bundled pluginDir native-runtime with marker 1 to be rejected")
	}

	// Matching v2 marker in pluginDir is accepted.
	v2 := "2\n"
	if err := os.WriteFile(filepath.Join(rtDir, nativeProtocolVersionFile), []byte(v2), 0o644); err != nil {
		t.Fatal(err)
	}
	if !nativeRuntimeInstalled("", pluginDir) {
		t.Fatal("expected bundled pluginDir native-runtime with marker 2 to be accepted")
	}

	// A bundled pluginDir with a v1 binary (missing --authenticate) is rejected even without a marker.
	pluginDirV1 := t.TempDir()
	seedFakeRuntimeDir(t, filepath.Join(pluginDirV1, "native-runtime"), false, nil)
	if nativeRuntimeInstalled("", pluginDirV1) {
		t.Fatal("expected bundled pluginDir with v1 binary to be rejected")
	}
	if !hasRejectedBundledNativeRuntime(pluginDirV1) {
		t.Fatal("expected hasRejectedBundledNativeRuntime=true for v1 pluginDir")
	}
}

func TestDownloadRejectsLegacyV1Archives(t *testing.T) {
	cases := []struct {
		name    string
		server  string
		version string
	}{
		{name: "missing authenticate flag", server: fakeV1ServerScript, version: ""},
		{name: "legacy commit ea6afb5", server: fakeV2ServerScript, version: "native-lite macOS arm64\ncommit:  ea6afb5\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			zipBytes, shaHex := buildFakeRuntimeZipWithContent(t, tc.server, tc.version)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, ".sha256") {
					_, _ = w.Write([]byte(shaHex + "  native-runtime.zip\n"))
					return
				}
				w.Header().Set("Content-Type", "application/zip")
				_, _ = w.Write(zipBytes)
			}))
			defer srv.Close()

			t.Setenv("AMHELPER_RUNTIME_URL", srv.URL+"/native-runtime.zip")
			dataDir := t.TempDir()
			err := downloadAndInstallNativeRuntime(context.Background(), dataDir, nil)
			if err == nil {
				t.Fatalf("expected v1 archive (%s) to be rejected", tc.name)
			}
			if nativeRuntimeInstalled(dataDir, "") {
				t.Fatalf("v1 archive (%s) must not be marked installed", tc.name)
			}
		})
	}
}

func TestRuntimeArchiveURLsFallbackForLegacyTags(t *testing.T) {
	t.Setenv("AMHELPER_RUNTIME_URL", "")
	orig := runtimeReleaseTag
	t.Cleanup(func() { runtimeReleaseTag = orig })

	for _, tag := range []string{"", "v0.4.1", "v0.4.2", "v0.4.3", "v0.4.3-rc.1"} {
		runtimeReleaseTag = tag
		zipURL, _ := runtimeArchiveURLs()
		wantPrefix := "https://github.com/AMDL-Web/native-lite/releases/download/" + pinnedNativeLiteTag + "/"
		if !strings.HasPrefix(zipURL, wantPrefix) {
			t.Fatalf("tag %q: got %q, want prefix %q", tag, zipURL, wantPrefix)
		}
	}

	for _, tag := range []string{"v0.4.4", "v0.4.5", "v0.4.6"} {
		runtimeReleaseTag = tag
		zipURL, _ := runtimeArchiveURLs()
		wantPrefix := "https://github.com/LYJW131/mygo-music-apple-music/releases/download/" + tag + "/"
		if !strings.HasPrefix(zipURL, wantPrefix) {
			t.Fatalf("tag %s: got %q, want prefix %q", tag, zipURL, wantPrefix)
		}
	}
}

func TestRemoteConfigureInvalidatesStaleV1CacheAndAutoUpgrades(t *testing.T) {
	zipBytes, shaHex := buildFakeRuntimeZip(t)
	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			_, _ = w.Write([]byte(shaHex + "  native-runtime.zip\n"))
			return
		}
		downloads.Add(1)
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zipBytes)
	}))
	defer srv.Close()

	t.Setenv("AMHELPER_RUNTIME_URL", srv.URL+"/native-runtime.zip")

	dataDir := t.TempDir()
	rtDir := filepath.Join(dataDir, "native-runtime")
	seedFakeRuntimeDir(t, rtDir, false, nil)

	acctDir := filepath.Join(dataDir, "wrapper-accounts", "instances", "22222222-2222-2222-2222-222222222222")
	if err := os.MkdirAll(acctDir, 0o700); err != nil {
		t.Fatal(err)
	}
	acctMarker := filepath.Join(acctDir, "APPLE_ID")
	if err := os.WriteFile(acctMarker, []byte("upgraded@example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Also supply a rejected v1 pluginDir to verify it does not shadow the downloaded v2 cache.
	pluginDir := t.TempDir()
	v1 := "1\n"
	seedFakeRuntimeDir(t, filepath.Join(pluginDir, "native-runtime"), true, &v1)

	h := newRPCTestHarness(t)
	cfgRes := h.call("configure", map[string]any{
		"dataDir":     dataDir,
		"pluginDir":   pluginDir,
		"wrapperMode": "local",
	})
	if !cfgRes.OK {
		t.Fatalf("configure failed: %+v", cfgRes.Error)
	}

	// configure must have removed the stale v1 cache synchronously without network I/O,
	// and must not have selected the rejected pluginDir bundle.
	if _, err := os.Stat(rtDir); !os.IsNotExist(err) {
		t.Fatalf("expected stale v1 cache to be removed during configure, stat err=%v", err)
	}
	if h.srv.wrapper.LocalSupported() {
		t.Fatal("expected rejected pluginDir not to satisfy wrapperhost before v2 download")
	}
	if downloads.Load() != 0 {
		t.Fatalf("configure should not download synchronously, got %d downloads", downloads.Load())
	}

	// When local wrapper is needed, ensureNativeRuntimeForLocal auto-downloads v2 once.
	if err := h.srv.ensureNativeRuntimeForLocal(context.Background()); err != nil {
		t.Fatalf("ensureNativeRuntimeForLocal failed: %v", err)
	}
	if downloads.Load() != 1 {
		t.Fatalf("download count = %d, want 1", downloads.Load())
	}
	if !nativeRuntimeInstalled(dataDir, pluginDir) {
		t.Fatal("expected v2 runtime installed after auto-upgrade")
	}
	if !h.srv.wrapper.LocalSupported() {
		t.Fatal("expected wrapperhost to detect downloaded v2 runtime under dataDir")
	}

	// Subsequent calls are no-ops once v2 is installed.
	if err := h.srv.ensureNativeRuntimeForLocal(context.Background()); err != nil {
		t.Fatalf("second ensureNativeRuntimeForLocal failed: %v", err)
	}
	if downloads.Load() != 1 {
		t.Fatalf("expected cached v2 runtime to skip re-download, got %d downloads", downloads.Load())
	}

	// Account session remains intact.
	gotAcct, err := os.ReadFile(acctMarker)
	if err != nil {
		t.Fatalf("account session lost: %v", err)
	}
	if strings.TrimSpace(string(gotAcct)) != "upgraded@example.com" {
		t.Fatalf("unexpected account marker: %q", string(gotAcct))
	}
}

func TestSlowRuntimeUpgradeRespectsDeadlineWithoutLatePlayback(t *testing.T) {
	zipBytes, shaHex := buildFakeRuntimeZip(t)
	releaseDownload := make(chan struct{})
	downloadStarted := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			_, _ = w.Write([]byte(shaHex + "  native-runtime.zip\n"))
			return
		}
		select {
		case downloadStarted <- struct{}{}:
		default:
		}
		<-releaseDownload
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zipBytes)
	}))
	defer srv.Close()

	t.Setenv("AMHELPER_RUNTIME_URL", srv.URL+"/native-runtime.zip")

	origTimeout := playPrepareTimeout
	playPrepareTimeout = 100 * time.Millisecond
	t.Cleanup(func() { playPrepareTimeout = origTimeout })

	dataDir := t.TempDir()
	seedFakeRuntimeDir(t, filepath.Join(dataDir, "native-runtime"), false, nil)
	acctDir := filepath.Join(dataDir, "wrapper-accounts", "instances", "33333333-3333-3333-3333-333333333333")
	if err := os.MkdirAll(acctDir, 0o700); err != nil {
		t.Fatal(err)
	}

	h := newRPCTestHarness(t)
	if cfg := h.call("configure", map[string]any{"dataDir": dataDir, "wrapperMode": "local"}); !cfg.OK {
		t.Fatalf("configure failed: %+v", cfg.Error)
	}

	// Simulate a play preparation waiting on the slow runtime upgrade with a bounded deadline.
	waitCtx, cancel := context.WithTimeout(context.Background(), playPrepareTimeout)
	defer cancel()
	err := h.srv.ensureNativeRuntimeForLocal(waitCtx)
	if err == nil {
		t.Fatal("expected bounded wait to fail when runtime upgrade outlives play deadline")
	}
	if !strings.Contains(err.Error(), "updating built-in lossless runtime") {
		t.Fatalf("unexpected error: %v", err)
	}

	select {
	case <-downloadStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("background runtime upgrade did not start")
	}

	// Release the slow download and verify it completes cleanly in the background
	// without activating any playback.
	close(releaseDownload)
	deadline := time.Now().Add(3 * time.Second)
	for !nativeRuntimeInstalled(dataDir, "") {
		if time.Now().After(deadline) {
			t.Fatal("background runtime upgrade did not finish installing v2")
		}
		time.Sleep(15 * time.Millisecond)
	}

	st := mustMap(t, h.call("state", nil).Result)
	if st["playing"] != false || st["trackId"] != nil && st["trackId"] != "" {
		t.Fatalf("expected no late playback activation after timeout, got state %+v", st)
	}
}

func TestStaleV044CacheWithoutRuntimeTagInvalidatesAndRedownloads(t *testing.T) {
	zipBytes, shaHex := buildFakeRuntimeZip(t)
	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			_, _ = w.Write([]byte(shaHex + "  native-runtime.zip\n"))
			return
		}
		downloads.Add(1)
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zipBytes)
	}))
	defer srv.Close()

	t.Setenv("AMHELPER_RUNTIME_URL", srv.URL+"/native-runtime.zip")

	dataDir := t.TempDir()
	rtDir := filepath.Join(dataDir, "native-runtime")

	// Simulate an existing v0.4.4 cache: valid protocol v2 marker, no .runtime-tag.
	v2 := nativeProtocolVersion + "\n"
	seedFakeRuntimeDir(t, rtDir, true, &v2)
	staleMarker := filepath.Join(rtDir, "v044-only-file")
	if err := os.WriteFile(staleMarker, []byte("old-v044"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Signed-in local account under wrapper-accounts must remain untouched.
	acctDir := filepath.Join(dataDir, "wrapper-accounts", "instances", "44444444-4444-4444-4444-444444444444")
	if err := os.MkdirAll(acctDir, 0o700); err != nil {
		t.Fatal(err)
	}
	acctMarker := filepath.Join(acctDir, "APPLE_ID")
	if err := os.WriteFile(acctMarker, []byte("v044-user@example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if isValidNativeRuntimeDir(rtDir) || nativeRuntimeInstalled(dataDir, "") {
		t.Fatal("expected v0.4.4 cache without .runtime-tag to be rejected")
	}

	// configure must invalidate the stale v0.4.4 cache without touching wrapper-accounts.
	h := newRPCTestHarness(t)
	if cfg := h.call("configure", map[string]any{"dataDir": dataDir, "wrapperMode": "local"}); !cfg.OK {
		t.Fatalf("configure failed: %+v", cfg.Error)
	}
	if _, err := os.Stat(rtDir); !os.IsNotExist(err) {
		t.Fatalf("expected stale v0.4.4 cache to be removed during configure, stat err=%v", err)
	}
	if downloads.Load() != 0 {
		t.Fatalf("configure should not download synchronously, got %d downloads", downloads.Load())
	}

	// ensureNativeRuntimeForLocal re-downloads the pinned runtime once and writes .runtime-tag.
	if err := h.srv.ensureNativeRuntimeForLocal(context.Background()); err != nil {
		t.Fatalf("ensureNativeRuntimeForLocal failed: %v", err)
	}
	if downloads.Load() != 1 {
		t.Fatalf("download count = %d, want 1", downloads.Load())
	}
	if !isValidNativeRuntimeDir(rtDir) || !nativeRuntimeInstalled(dataDir, "") {
		t.Fatal("expected refreshed runtime with matching .runtime-tag to be valid")
	}
	if _, err := os.Stat(staleMarker); !os.IsNotExist(err) {
		t.Fatalf("expected old v0.4.4 file to be replaced, stat err=%v", err)
	}
	tag, ok := readNativeRuntimeTag(rtDir)
	if !ok || tag != pinnedNativeLiteTag {
		t.Fatalf("runtime tag = %q (ok=%v), want %q", tag, ok, pinnedNativeLiteTag)
	}

	// Matching .runtime-tag must be preserved across configure and not re-downloaded.
	if invalidateStaleNativeRuntimeCache(dataDir) {
		t.Fatal("expected matching .runtime-tag cache to be preserved")
	}
	if cfg := h.call("configure", map[string]any{"dataDir": dataDir, "wrapperMode": "local"}); !cfg.OK {
		t.Fatalf("second configure failed: %+v", cfg.Error)
	}
	if err := h.srv.ensureNativeRuntimeForLocal(context.Background()); err != nil {
		t.Fatalf("second ensureNativeRuntimeForLocal failed: %v", err)
	}
	if downloads.Load() != 1 {
		t.Fatalf("expected matching .runtime-tag cache to skip re-download, got %d downloads", downloads.Load())
	}

	// Signed-in account session data must remain untouched throughout.
	gotAcct, err := os.ReadFile(acctMarker)
	if err != nil {
		t.Fatalf("account session lost during v0.4.4 cache invalidation: %v", err)
	}
	if strings.TrimSpace(string(gotAcct)) != "v044-user@example.com" {
		t.Fatalf("unexpected account marker: %q", string(gotAcct))
	}
}

func TestMismatchedRuntimeTagInvalidatesWithoutTouchingAccounts(t *testing.T) {
	dataDir := t.TempDir()
	rtDir := filepath.Join(dataDir, "native-runtime")
	v2 := nativeProtocolVersion + "\n"
	seedFakeRuntimeDir(t, rtDir, true, &v2)
	if err := os.WriteFile(filepath.Join(rtDir, nativeRuntimeTagFile), []byte("runtime-3320bd6aa8a7\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	acctDir := filepath.Join(dataDir, "wrapper-accounts", "instances", "55555555-5555-5555-5555-555555555555")
	if err := os.MkdirAll(acctDir, 0o700); err != nil {
		t.Fatal(err)
	}
	acctMarker := filepath.Join(acctDir, "APPLE_ID")
	if err := os.WriteFile(acctMarker, []byte("keep-me@example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if isValidNativeRuntimeDir(rtDir) {
		t.Fatal("expected mismatched .runtime-tag cache to be rejected")
	}
	if !invalidateStaleNativeRuntimeCache(dataDir) {
		t.Fatal("expected invalidateStaleNativeRuntimeCache to remove mismatched .runtime-tag cache")
	}
	if _, err := os.Stat(rtDir); !os.IsNotExist(err) {
		t.Fatalf("expected stale cache dir to be removed, stat err=%v", err)
	}
	gotAcct, err := os.ReadFile(acctMarker)
	if err != nil || strings.TrimSpace(string(gotAcct)) != "keep-me@example.com" {
		t.Fatalf("wrapper-accounts corrupted: err=%v got=%q", err, string(gotAcct))
	}
}
