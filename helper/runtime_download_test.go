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
	"testing"
)

func buildFakeRuntimeZip(t *testing.T) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	serverName := "native-lite-server"
	sentinel := "runtime/wrapper-main"
	switch runtime.GOOS {
	case "linux":
		sentinel = "libdrm_client.so"
	case "windows":
		serverName = "native-lite-server.exe"
		sentinel = "libdrm_client.dll"
	}

	hdr := &zip.FileHeader{Name: "native-runtime/" + serverName, Method: zip.Deflate}
	hdr.SetMode(0o644) // deliberately non-exec to verify extractor enforces 0755
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("#!/bin/sh\necho ok\n"))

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
