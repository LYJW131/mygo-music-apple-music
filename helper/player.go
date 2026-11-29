package main

import (
	"context"
	"net/http"
	"time"

	"github.com/AMDL-Web/amcore-go/amhelper"
	engine "github.com/AMDL-Web/amcore-go/player"
)

const playerAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15"

// The playback engine is amcore-go's shared player. What remains here is the
// remote protocol's unit conversion: milliseconds and 0–100 volume on the
// TypeScript side, time.Duration and 0–1 in the engine.
type audioFormat = engine.Format
type trackHandle = engine.TrackHandle
type audioEngine = engine.Engine

func newAudioEngine(onEnded func(trackID string, positionMs, durationMs int64)) *audioEngine {
	e := engine.NewEngine(func(ev engine.EndedEvent) {
		if onEnded != nil {
			onEnded(ev.TrackID, ev.Position.Milliseconds(), ev.Duration.Milliseconds())
		}
	})
	e.SetUserAgent(playerAgent)
	return e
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

func openStream(e *audioEngine, ctx context.Context, key, trackID, streamURL string, headers http.Header, expectedDurationMs int64, loudness *amhelper.Loudness, fmtInfo audioFormat) (*trackHandle, error) {
	return e.OpenStream(ctx, key, trackID, streamURL, headers, time.Duration(expectedDurationMs)*time.Millisecond, engine.LoudnessInfo(loudness), fmtInfo)
}

func activate(e *audioEngine, h *trackHandle, positionMs int64, gen int64) (prevTrackID string, prevPosition int64, wasPlaying bool, activePos int64, activeDur int64, err error) {
	act, err := e.Activate(h, time.Duration(positionMs)*time.Millisecond, gen)
	if err != nil {
		return "", 0, false, 0, 0, err
	}
	return act.PreviousTrackID, act.PreviousPosition.Milliseconds(), act.WasPlaying, act.Position.Milliseconds(), act.Duration.Milliseconds(), nil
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
