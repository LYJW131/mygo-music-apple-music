package main

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/SyngUp/amcore-hiro-go/activity"
	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/player"
)

// An ordinary prefetch is speculative. Only an explicit queue decision from
// the plugin, tied to the current activation, can start another song.
type joinRequest struct {
	After     uint64 `json:"after"`
	OverlapMS int64  `json:"overlapMs"`
}

func (s *remoteServer) ended(ev player.EndedEvent) {
	s.playMu.Lock()
	defer s.playMu.Unlock()
	if st := s.engine.State(); st.Token != ev.Token || !st.Ended {
		return
	}
	if s.reporter != nil {
		s.reporter.End(ev.TrackID, ev.Position, activity.EndNaturalEnd, ev.Duration)
	}
	s.emitEvent(map[string]any{"event": "ended", "activation": ev.Token, "trackId": ev.TrackID,
		"position": ev.Position.Milliseconds(), "duration": ev.Duration.Milliseconds()})
}

// An exhausted transfer is not a natural end. Keep the activation available
// to the host so Play can resolve a fresh stream at the last heard position.
func (s *remoteServer) interrupted(ev player.ErrorEvent) {
	if ev.Token == 0 {
		return // speculative prefetch
	}
	s.playMu.Lock()
	defer s.playMu.Unlock()
	if st := s.engine.State(); st.Token != ev.Token || !st.Failed {
		return
	}
	s.joinContainer = activity.Container{}
	s.prefetchSeq++
	s.engine.ClearAhead()
	if s.reporter != nil {
		s.reporter.End(ev.TrackID, ev.Position, activity.EndOther, ev.Duration)
	}
	d := playback.Diagnose(ev.Err)
	s.emitEvent(map[string]any{"event": "error", "activation": ev.Token, "trackId": ev.TrackID,
		"position": ev.Position.Milliseconds(), "duration": ev.Duration.Milliseconds(),
		"code": d.Code, "message": "Playback was interrupted. Press Play to retry."})
}

func (s *remoteServer) transitioned(ev player.TransitionEvent) {
	s.playMu.Lock()
	defer s.playMu.Unlock()
	if s.engine.State().Token != ev.Token {
		return
	}
	container := s.joinContainer
	s.joinContainer = activity.Container{}
	if s.reporter != nil {
		old := ev.Previous
		s.reporter.End(old.TrackID, old.Position, activity.EndNaturalEnd, old.Duration)
		s.reporter.Start(activity.Song{ID: ev.TrackID, Duration: ev.Duration, Container: container}, ev.Position, false)
	}
	s.ensurePlaybackLeaseAsync(ev.TrackID)
	s.emitEvent(map[string]any{"event": "transitioned", "after": ev.Previous.Token, "activation": ev.Token,
		"trackId": ev.TrackID, "position": ev.Position.Milliseconds(), "duration": ev.Duration.Milliseconds(),
		"overlapMs": ev.Overlap.Milliseconds()})
}

func (s *remoteServer) finishPrefetch(done <-chan error, p streamParams, key string, seq uint64) {
	if err := <-done; err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Printf("prefetch %s: %s", p.TrackID, playback.Diagnose(err).Code)
		}
		return
	}
	if p.Join == nil {
		return
	}
	s.playMu.Lock()
	defer s.playMu.Unlock()
	if s.prefetchSeq != seq || !s.currentPlayback(p) || !s.engine.IsGenerationCurrent(p.Generation) {
		return
	}
	// Falling back to the host's natural end is intentional for an
	// incompatible direct format or a prefetch that finished too late.
	if err := s.engine.QueueAhead(p.Join.After, key, time.Duration(p.Join.OverlapMS)*time.Millisecond); err == nil {
		s.joinContainer = activityContainer(&p)
	} else if !errors.Is(err, context.Canceled) && !errors.Is(err, player.ErrCacheMiss) {
		log.Printf("continuous playback unavailable: %v", err)
	}
}
