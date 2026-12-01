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

func seedFakeRuntimeDir(t *testing.T, rtDir string, protocolMarker *string) {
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
	if err := os.WriteFile(srvPath, []byte("#!/bin/sh\necho old-v1\n"), 0o755); err != nil {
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

func buildFakeRuntimeZip(t *testing.T) ([]byte, string) {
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
	_, _ = w.Write([]byte("#!/bin/sh\necho ok-v2\n"))

	w2, err := zw.Create("native-runtime/" + sentinel)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w2.Write([]byte("sentinel"))

	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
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
	seedFakeRuntimeDir(t, rtDir, nil)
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

	// Offline/dev bundle shipped with this plugin build without a marker is accepted.
	seedFakeRuntimeDir(t, rtDir, nil)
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
	seedFakeRuntimeDir(t, rtDir, nil)

	acctDir := filepath.Join(dataDir, "wrapper-accounts", "instances", "22222222-2222-2222-2222-222222222222")
	if err := os.MkdirAll(acctDir, 0o700); err != nil {
		t.Fatal(err)
	}
	acctMarker := filepath.Join(acctDir, "APPLE_ID")
	if err := os.WriteFile(acctMarker, []byte("upgraded@example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	h := newRPCTestHarness(t)
	cfgRes := h.call("configure", map[string]any{
		"dataDir":     dataDir,
		"wrapperMode": "local",
	})
	if !cfgRes.OK {
		t.Fatalf("configure failed: %+v", cfgRes.Error)
	}

	// configure must have removed the stale v1 cache synchronously without network I/O.
	if _, err := os.Stat(rtDir); !os.IsNotExist(err) {
		t.Fatalf("expected stale v1 cache to be removed during configure, stat err=%v", err)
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
	if !nativeRuntimeInstalled(dataDir, "") {
		t.Fatal("expected v2 runtime installed after auto-upgrade")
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
