//go:build (darwin && arm64) || (linux && amd64) || (windows && amd64)

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/netproxy"
)

const (
	// nativeProtocolVersionFile records the native-lite CLI protocol version
	// written when amhelper installs a cached runtime under dataDir.
	nativeProtocolVersionFile = ".protocol-version"
	// nativeProtocolVersion is the CLI protocol version required by wrapperhost v0.2+.
	nativeProtocolVersion = "2"
	// nativeRuntimeTagFile records the pinned AMDL-Web/native-lite release tag
	// written when amhelper installs a cached runtime under dataDir so plugin
	// upgrades invalidate older protocol v2 caches automatically.
	nativeRuntimeTagFile = ".runtime-tag"
	// pinnedNativeLiteTag is the verified upstream AMDL-Web/native-lite protocol v2
	// release pinned for this plugin version (and used as the cache tag marker).
	pinnedNativeLiteTag = "runtime-02fec7928808"
)

// runtimeReleaseTag is overridden at build time via -ldflags
// "-X main.runtimeReleaseTag=v0.4.5" so prereleases and releases download the
// matching native-runtime archive.
var runtimeReleaseTag = "v0.4.5"

type runtimeDownloadProgress struct {
	Stage       string // "downloading" | "verifying" | "extracting"
	Downloaded  int64
	Total       int64
	BytesPerSec float64
}

func nativeRuntimeDownloadSupported() bool {
	return true
}

func nativeRuntimeInstalled(dataDir, pluginDir string) bool {
	if strings.TrimSpace(pluginDir) != "" && isValidBundledNativeRuntimeDir(filepath.Join(pluginDir, "native-runtime")) {
		return true
	}
	if strings.TrimSpace(dataDir) != "" && isValidNativeRuntimeDir(filepath.Join(dataDir, "native-runtime")) {
		return true
	}
	return false
}

func nativeRuntimeServerName() string {
	if runtime.GOOS == "windows" {
		return "native-lite-server.exe"
	}
	return "native-lite-server"
}

func hasNativeRuntimeFiles(rtDir string) bool {
	serverName := nativeRuntimeServerName()
	sentinel := "runtime/wrapper-main"
	switch runtime.GOOS {
	case "linux":
		sentinel = "libdrm_client.so"
	case "windows":
		sentinel = "libdrm_client.dll"
	}
	srvPath := filepath.Join(rtDir, serverName)
	st, err := os.Stat(srvPath)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	if runtime.GOOS != "windows" && st.Mode()&0o111 == 0 {
		return false
	}
	if _, err := os.Stat(filepath.Join(rtDir, filepath.FromSlash(sentinel))); err != nil {
		return false
	}
	return true
}

func verifyNativeRuntimeProtocolV2(rtDir string) error {
	if !hasNativeRuntimeFiles(rtDir) {
		return errors.New("downloaded runtime archive is incomplete")
	}
	raw, err := os.ReadFile(filepath.Join(rtDir, nativeRuntimeServerName()))
	if err != nil {
		return fmt.Errorf("read %s: %w", nativeRuntimeServerName(), err)
	}
	for _, flag := range [][]byte{[]byte("--runtime-dir"), []byte("--base-dir"), []byte("--authenticate")} {
		if !bytes.Contains(raw, flag) {
			return fmt.Errorf("native runtime does not support protocol v%s (missing %s)", nativeProtocolVersion, string(flag))
		}
	}
	if verRaw, err := os.ReadFile(filepath.Join(rtDir, "VERSION.txt")); err == nil {
		for _, line := range strings.Split(string(verRaw), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && strings.EqualFold(fields[0], "commit:") && strings.EqualFold(fields[1], "ea6afb5") {
				return fmt.Errorf("native runtime is legacy protocol v1 build (%s)", fields[1])
			}
		}
	}
	return nil
}

func readNativeProtocolVersion(rtDir string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(rtDir, nativeProtocolVersionFile))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(raw)), true
}

func readNativeRuntimeTag(rtDir string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(rtDir, nativeRuntimeTagFile))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(raw)), true
}

// isValidNativeRuntimeDir validates a downloaded/cached native-runtime
// directory under dataDir. It requires the platform runtime files, the matching
// protocol version marker, and the pinned runtime tag marker so both v1 caches
// and older v2 runtime builds are invalidated on plugin upgrade.
func isValidNativeRuntimeDir(rtDir string) bool {
	if !hasNativeRuntimeFiles(rtDir) {
		return false
	}
	ver, ok := readNativeProtocolVersion(rtDir)
	if !ok || ver != nativeProtocolVersion {
		return false
	}
	tag, ok := readNativeRuntimeTag(rtDir)
	return ok && tag == pinnedNativeLiteTag
}

// isValidBundledNativeRuntimeDir validates a native-runtime directory bundled
// alongside the plugin (offline bundle or local dev layout). A missing marker is
// accepted when the binary passes protocol v2 checks, while an explicit older
// marker or incompatible binary is rejected.
func isValidBundledNativeRuntimeDir(rtDir string) bool {
	if verifyNativeRuntimeProtocolV2(rtDir) != nil {
		return false
	}
	if ver, ok := readNativeProtocolVersion(rtDir); ok {
		return ver == nativeProtocolVersion
	}
	return true
}

// hasRejectedBundledNativeRuntime reports whether pluginDir contains a
// native-runtime directory that fails bundled v2 validation, so remoteServer
// can omit pluginDir from wrapperhost ArtifactRoots and keep it from shadowing
// a downloaded v2 cache under dataDir.
func hasRejectedBundledNativeRuntime(pluginDir string) bool {
	if strings.TrimSpace(pluginDir) == "" {
		return false
	}
	rtDir := filepath.Join(pluginDir, "native-runtime")
	if _, err := os.Stat(rtDir); err != nil {
		return false
	}
	return !isValidBundledNativeRuntimeDir(rtDir)
}

// invalidateStaleNativeRuntimeCache removes an outdated cached native-runtime
// directory under dataDir (such as a v1 cache or an older protocol v2 cache
// missing or mismatching the pinned runtime tag) so wrapperhost never launches
// an outdated runtime binary. Account sessions under dataDir/wrapper-accounts
// are never touched.
func invalidateStaleNativeRuntimeCache(dataDir string) bool {
	if strings.TrimSpace(dataDir) == "" {
		return false
	}
	rtDir := filepath.Join(dataDir, "native-runtime")
	if _, err := os.Stat(rtDir); err != nil {
		return false
	}
	if isValidNativeRuntimeDir(rtDir) {
		return false
	}
	if err := os.RemoveAll(rtDir); err != nil {
		log.Printf("remove stale native-runtime cache %s: %v", rtDir, err)
		return false
	}
	log.Printf("removed outdated native-runtime cache (requires protocol v%s, tag %s)", nativeProtocolVersion, pinnedNativeLiteTag)
	return true
}

// hasLocalWrapperAccounts reports whether dataDir already stores at least one
// signed-in local built-in wrapper account under wrapper-accounts/instances.
func hasLocalWrapperAccounts(dataDir string) bool {
	if strings.TrimSpace(dataDir) == "" {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, "wrapper-accounts", "instances"))
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() && !strings.HasSuffix(e.Name(), ".login") {
			return true
		}
	}
	return false
}

func upgradeCachedNativeRuntime(ctx context.Context, dataDir string) error {
	return downloadAndInstallNativeRuntime(ctx, dataDir, nil)
}

// isLegacyProtocolV1ReleaseTag reports whether tag is empty or refers to a
// plugin release <= v0.4.3 that published protocol v1 native-runtime archives.
func isLegacyProtocolV1ReleaseTag(tag string) bool {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return true
	}
	core := strings.TrimPrefix(tag, "v")
	if idx := strings.IndexByte(core, '-'); idx >= 0 {
		core = core[:idx]
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	patch, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return false
	}
	return major == 0 && (minor < 4 || (minor == 4 && patch <= 3))
}

func runtimeArchiveURLs() (zipURL, shaURL string) {
	if override := strings.TrimSpace(os.Getenv("AMHELPER_RUNTIME_URL")); override != "" {
		return override, override + ".sha256"
	}
	name := fmt.Sprintf("native-runtime-%s-%s.zip", runtime.GOOS, runtime.GOARCH)
	tag := strings.TrimSpace(runtimeReleaseTag)
	if isLegacyProtocolV1ReleaseTag(tag) {
		base := fmt.Sprintf("https://github.com/AMDL-Web/native-lite/releases/download/%s/%s", pinnedNativeLiteTag, name)
		return base, base + ".sha256"
	}
	base := fmt.Sprintf("https://github.com/LYJW131/mygo-music-apple-music/releases/download/%s/%s", tag, name)
	return base, base + ".sha256"
}

func downloadAndInstallNativeRuntime(ctx context.Context, dataDir string, onProgress func(runtimeDownloadProgress)) error {
	if strings.TrimSpace(dataDir) == "" {
		return errors.New("missing plugin data directory")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("prepare data dir: %w", err)
	}
	zipURL, shaURL := runtimeArchiveURLs()
	client := &http.Client{Transport: netproxy.Transport()}

	report := func(p runtimeDownloadProgress) {
		if onProgress != nil {
			onProgress(p)
		}
	}
	report(runtimeDownloadProgress{Stage: "downloading"})

	expectedSHA, err := fetchExpectedSHA256(ctx, client, shaURL)
	if err != nil {
		return err
	}

	partFile, err := os.CreateTemp(dataDir, ".native-runtime-*.zip.part")
	if err != nil {
		return fmt.Errorf("create temp archive: %w", err)
	}
	partPath := partFile.Name()
	defer func() {
		_ = partFile.Close()
		_ = os.Remove(partPath)
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, zipURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "mygo-music-apple-music/"+runtimeReleaseTag)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download runtime: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download runtime: HTTP %d", resp.StatusCode)
	}

	total := resp.ContentLength
	hasher := sha256.New()
	buf := make([]byte, 64*1024)
	var downloaded int64
	started := time.Now()
	lastEmit := time.Time{}

	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := partFile.Write(buf[:n]); werr != nil {
				return fmt.Errorf("write archive: %w", werr)
			}
			_, _ = hasher.Write(buf[:n])
			downloaded += int64(n)
			now := time.Now()
			if now.Sub(lastEmit) >= 80*time.Millisecond || rerr == io.EOF {
				elapsed := now.Sub(started).Seconds()
				var bps float64
				if elapsed > 0.05 {
					bps = float64(downloaded) / elapsed
				}
				report(runtimeDownloadProgress{
					Stage:       "downloading",
					Downloaded:  downloaded,
					Total:       total,
					BytesPerSec: bps,
				})
				lastEmit = now
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fmt.Errorf("download runtime: %w", rerr)
		}
	}
	if err := partFile.Close(); err != nil {
		return fmt.Errorf("close archive: %w", err)
	}

	report(runtimeDownloadProgress{Stage: "verifying", Downloaded: downloaded, Total: total})
	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actualSHA, expectedSHA) {
		return fmt.Errorf("checksum mismatch: expected %s, got %s", expectedSHA[:12], actualSHA[:12])
	}

	report(runtimeDownloadProgress{Stage: "extracting", Downloaded: downloaded, Total: total})
	if err := extractNativeRuntimeZip(partPath, dataDir); err != nil {
		return err
	}
	return nil
}

func fetchExpectedSHA256(ctx context.Context, client *http.Client, shaURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, shaURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "mygo-music-apple-music/"+runtimeReleaseTag)
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch checksum: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fetch checksum: HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", fmt.Errorf("read checksum: %w", err)
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 || len(fields[0]) != 64 {
		return "", errors.New("invalid checksum file")
	}
	if _, err := hex.DecodeString(fields[0]); err != nil {
		return "", errors.New("invalid hex checksum")
	}
	return strings.ToLower(fields[0]), nil
}

func extractNativeRuntimeZip(zipPath, dataDir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer zr.Close()

	stageDir, err := os.MkdirTemp(dataDir, ".native-runtime-stage-*")
	if err != nil {
		return fmt.Errorf("create staging dir: %w", err)
	}
	defer os.RemoveAll(stageDir)

	cleanStage := filepath.Clean(stageDir) + string(os.PathSeparator)
	for _, f := range zr.File {
		rel := strings.TrimPrefix(filepath.ToSlash(f.Name), "/")
		rel = strings.TrimPrefix(rel, "native-runtime/")
		if rel == "" || strings.HasPrefix(rel, "../") || strings.Contains(rel, "/../") || rel == ".." {
			continue
		}
		dst := filepath.Join(stageDir, filepath.FromSlash(rel))
		if !strings.HasPrefix(filepath.Clean(dst), cleanStage) {
			return fmt.Errorf("unsafe archive path: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		mode := f.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		if rel == "native-lite-server" {
			mode = 0o755
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			_ = rc.Close()
			return err
		}
		_, copyErr := io.Copy(out, rc)
		closeErr := out.Close()
		_ = rc.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if runtime.GOOS != "windows" {
			_ = os.Chmod(dst, mode)
		}
	}

	if err := verifyNativeRuntimeProtocolV2(stageDir); err != nil {
		return err
	}
	markerPath := filepath.Join(stageDir, nativeProtocolVersionFile)
	if err := os.WriteFile(markerPath, []byte(nativeProtocolVersion+"\n"), 0o644); err != nil {
		return fmt.Errorf("write protocol version marker: %w", err)
	}
	tagPath := filepath.Join(stageDir, nativeRuntimeTagFile)
	if err := os.WriteFile(tagPath, []byte(pinnedNativeLiteTag+"\n"), 0o644); err != nil {
		return fmt.Errorf("write runtime tag marker: %w", err)
	}
	if !isValidNativeRuntimeDir(stageDir) {
		return errors.New("downloaded runtime archive is incomplete")
	}

	targetDir := filepath.Join(dataDir, "native-runtime")
	backupDir := ""
	if _, err := os.Stat(targetDir); err == nil {
		backupDir = filepath.Join(dataDir, fmt.Sprintf(".native-runtime-old-%d", time.Now().UnixNano()))
		if err := os.Rename(targetDir, backupDir); err != nil {
			return fmt.Errorf("replace old runtime: %w", err)
		}
	}
	if err := os.Rename(stageDir, targetDir); err != nil {
		if backupDir != "" {
			_ = os.Rename(backupDir, targetDir)
		}
		return fmt.Errorf("install runtime: %w", err)
	}
	if backupDir != "" {
		_ = os.RemoveAll(backupDir)
	}
	return nil
}
