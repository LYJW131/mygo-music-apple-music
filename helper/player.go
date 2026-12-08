package main

import (
	"path/filepath"
	"time"

	engine "github.com/SyngUp/amcore-hiro-go/player"
)

const playerAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15"

// songCacheBytes follows Ringo's default song cache: two gibibytes, with the
// least recently played songs dropped first.
const songCacheBytes = 2048 << 20

// The playback engine is amcore-hiro-go's shared player. What remains here is
// the remote protocol's unit conversion: milliseconds and 0–100 volume on the
// TypeScript side, time.Duration and 0–1 in the engine.
type audioFormat = engine.Format
type trackHandle = engine.TrackHandle
type audioEngine = engine.Engine

func newAudioEngine(onEnded func(trackID string, positionMs, durationMs int64)) *audioEngine {
	e := engine.NewEngine(engine.Events{
		Ended: func(ev engine.EndedEvent) {
			if onEnded != nil {
				onEnded(ev.TrackID, ev.Position.Milliseconds(), ev.Duration.Milliseconds())
			}
		},
	}, engine.WithFades())
	e.SetUserAgent(playerAgent)
	return e
}

// useSongCache makes the engine keep the songs it downloads in the plugin's
// data directory. megabytes zero follows Ringo's default size; negative turns
// the cache off.
func useSongCache(e *audioEngine, dataDir string, megabytes int) {
	if dataDir == "" {
		return
	}
	if megabytes < 0 {
		e.SetCache(nil)
		return
	}
	limit := int64(songCacheBytes)
	if megabytes > 0 {
		limit = int64(megabytes) << 20
	}
	cache := engine.NewCache(filepath.Join(dataDir, "songs"), limit)
	cache.UserAgent = playerAgent
	e.SetCache(cache)
}

// playbackSnapshot is the RPC playback state.
type playbackSnapshot struct {
	Playing  bool    `json:"playing"`
	TrackID  string  `json:"trackId,omitempty"`
	Position int64   `json:"position"`
	Duration int64   `json:"duration"`
	Volume   float64 `json:"volume"`
	Device   string  `json:"device"`
	Ended    bool    `json:"ended"`
}

func playbackState(e *audioEngine) playbackSnapshot {
	s := e.State()
	return playbackSnapshot{
		Playing:  s.Playing,
		TrackID:  s.TrackID,
		Position: s.Position.Milliseconds(),
		Duration: s.Duration.Milliseconds(),
		Volume:   s.Volume * 100,
		Device:   s.Device,
		Ended:    s.Ended,
	}
}

func pauseEngine(e *audioEngine) (trackID string, position, duration int64, wasPlaying bool) {
	st := e.Pause()
	return st.TrackID, st.Position.Milliseconds(), st.Duration.Milliseconds(), st.WasPlaying
}

func resumeEngine(e *audioEngine) (trackID string, position, duration int64, err error) {
	st, err := e.Resume()
	if err != nil {
		return "", 0, 0, err
	}
	return st.TrackID, st.Position.Milliseconds(), st.Duration.Milliseconds(), nil
}

func seekEngine(e *audioEngine, positionMs int64) (trackID string, fromMs, toMs, durationMs int64, playing bool, err error) {
	st, err := e.Seek(time.Duration(positionMs) * time.Millisecond)
	if err != nil {
		return "", 0, 0, 0, false, err
	}
	return st.TrackID, st.From.Milliseconds(), st.Position.Milliseconds(), st.Duration.Milliseconds(), st.Playing, nil
}

func setVolumePercent(e *audioEngine, percent float64) float64 {
	percent = min(max(percent, 0), 100)
	e.SetVolume(percent / 100)
	return percent
}
