//go:build applemusic_e2e

package player

// The plugin end to end, without an Apple account: MyGo Music's own plugin
// host loads the built plugin, which starts amhelper in --remote mode, and
// drives remote playback (play, state, seek, volume, pause, resume) against
// cmd/fakeapple standing in for Apple's FairPlay key/playlist endpoints and
// CDN. scripts/e2e.ts copies this file into a checkout of MyGo Music and runs
// it against both minAppVersion and the newest release.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"mygo-music/internal/plugin"
)

const (
	alacID      = "1440000002"
	hiresID     = "1440000003"
	hiresRate   = 96000
	songSeconds = 40
)

type fake struct {
	Apple   string `json:"apple"`
	Wrapper string `json:"wrapper"`
}

func TestAppleMusicEndToEnd(t *testing.T) {
	dir, fakeapple, testdata := os.Getenv("AM_E2E_PLUGIN"), os.Getenv("AM_E2E_FAKEAPPLE"), os.Getenv("AM_E2E_TESTDATA")
	if dir == "" || fakeapple == "" || testdata == "" {
		t.Skip("AM_E2E_PLUGIN, AM_E2E_FAKEAPPLE and AM_E2E_TESTDATA are set by scripts/e2e.ts")
	}
	if v := os.Getenv("AM_E2E_APP_VERSION"); v != "" {
		plugin.SetAppVersion(v)
	}

	cmd := exec.Command(fakeapple, "-seconds", fmt.Sprint(songSeconds), "-hires", fmt.Sprint(hiresRate), "-testdata", testdata)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("fakeapple: %v", err)
	}
	var f fake
	if err := json.Unmarshal([]byte(line), &f); err != nil {
		t.Fatalf("fakeapple said %q: %v", line, err)
	}
	appleBase := f.Apple
	if appleBase == "" {
		appleBase = f.Wrapper
	}
	t.Setenv("AMHELPER_APPLE", appleBase)

	// Not t.TempDir: on Windows amhelper, which keeps files here, may not have
	// exited yet when the test ends, and the folder can't go until it has.
	data, err := os.MkdirTemp("", "applemusic-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(data) })
	keep := filepath.Join(data, "apple-music")
	write := func(name string, v any) {
		b, _ := json.Marshal(v)
		if err := os.MkdirAll(keep, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(keep, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("storage.json", map[string]any{
		"mediaUserToken": "e2e",
		"storefront":     "us",
	})
	write("granted.json", true)

	p, err := plugin.Load(dir, data)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	for _, kv := range [][2]string{
		{"listeningHistory", "off"},
		{"soundCheck", "off"},
		{"matchSampleRate", "off"},
		{"songCache", "off"},
	} {
		if err := p.SetSetting(kv[0], kv[1]); err != nil {
			t.Fatalf("set %s: %v", kv[0], err)
		}
	}

	if err := p.RemoteVolume(0); err != nil {
		t.Fatal(err)
	}
	t.Run("devices", func(t *testing.T) {
		devices, err := p.RemoteDevices()
		if err != nil || len(devices) == 0 || devices[0].ID != "default" {
			t.Fatalf("remote devices: %v (%d)", err, len(devices))
		}
		if err := p.RemoteUse("default"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("alac", func(t *testing.T) {
		if err := p.SetSetting("audioQuality", "lossless"); err != nil {
			t.Fatal(err)
		}
		playAndCheck(t, p, alacID)
	})

	t.Run("hires", func(t *testing.T) {
		if err := p.SetSetting("audioQuality", ""); err != nil {
			t.Fatal(err)
		}
		playAndCheck(t, p, hiresID)
	})

	for _, mode := range []string{"gapless", "3"} {
		t.Run(mode, func(t *testing.T) {
			if err := p.SetSetting("transitions", mode); err != nil {
				t.Fatal(err)
			}
			if err := p.RemoteVolume(0); err != nil {
				t.Fatal(err)
			}
			if err := p.RemotePlay([]string{alacID, hiresID}, 0, (songSeconds-2)*1000); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(8 * time.Second)
			for {
				st, err := p.RemoteState()
				if err != nil || st == nil {
					t.Fatalf("lost the queue between songs: %+v %v", st, err)
				}
				if st.TrackID == hiresID {
					if !st.Playing || mode == "3" && st.Position < 500 {
						t.Fatalf("missing handoff or overlap: %+v", st)
					}
					if err := p.RemotePause(); err != nil {
						t.Fatal(err)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("no handoff: %+v", st)
				}
				time.Sleep(60 * time.Millisecond)
			}
		})
	}
}

func playAndCheck(t *testing.T, p *plugin.Plugin, id string) {
	t.Helper()
	t0 := time.Now()
	if err := p.RemotePlay([]string{id}, 0, 0); err != nil {
		t.Fatalf("remotePlay %s: %v", id, err)
	}
	st, err := p.RemoteState()
	if err != nil {
		t.Fatalf("remoteState after play: %v", err)
	}
	if st == nil || !st.Playing || st.TrackID != id {
		t.Fatalf("state after play = %+v, want playing track %s", st, id)
	}
	wantDur := int64(songSeconds * 1000)
	if st.Duration < wantDur-1500 || st.Duration > wantDur+1500 {
		t.Errorf("duration = %d ms, want ~%d ms", st.Duration, wantDur)
	}

	if err := p.RemoteSeek(30_000); err != nil {
		t.Fatalf("remoteSeek: %v", err)
	}
	st, err = p.RemoteState()
	if err != nil {
		t.Fatalf("remoteState after seek: %v", err)
	}
	if st == nil || st.Position < 28_500 || st.Position > 33_000 {
		t.Errorf("position after seek = %+v, want ~30000 ms", st)
	}

	if err := p.RemoteVolume(45); err != nil {
		t.Fatalf("remoteVolume: %v", err)
	}
	st, err = p.RemoteState()
	if err != nil {
		t.Fatalf("remoteState after volume: %v", err)
	}
	if st == nil || st.Volume != 45 {
		t.Errorf("volume = %+v, want 45", st)
	}

	if err := p.RemotePause(); err != nil {
		t.Fatalf("remotePause: %v", err)
	}
	st, err = p.RemoteState()
	if err != nil {
		t.Fatalf("remoteState after pause: %v", err)
	}
	if st == nil || st.Playing {
		t.Errorf("state after pause = %+v, want playing=false", st)
	}

	if err := p.RemoteResume(); err != nil {
		t.Fatalf("remoteResume: %v", err)
	}
	st, err = p.RemoteState()
	if err != nil {
		t.Fatalf("remoteState after resume: %v", err)
	}
	if st == nil || !st.Playing {
		t.Errorf("state after resume = %+v, want playing=true", st)
	}

	if err := p.RemotePause(); err != nil {
		t.Fatalf("final pause: %v", err)
	}
	t.Logf("%s: played, sought, paused & resumed in %v (duration %d ms)", id, time.Since(t0).Round(time.Millisecond), st.Duration)
}
