package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/AMDL-Web/amcore-go/amhelper"
	_ "github.com/egoist/mygo/audio/aac" // Register AAC decoder for mygo/audio/mp4
	"github.com/egoist/mygo/audio/mp4"

	"github.com/LYJW131/mygo-music-apple-music/helper/internal/audio"
)

const (
	soundCheckLKFS = -16.0
	maxPrealloc    = 32 << 20
	playerAgent    = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15"
)

// audioFormat reports the decoded audio stream format.
type audioFormat struct {
	Codec      string `json:"codec"`
	SampleRate int    `json:"sampleRate"`
	BitDepth   int    `json:"bitDepth"`
}

// trackHandle is an opened, ready-to-play decoded stream (used for both the
// active track and the 1-track ahead prefetch slot).
type trackHandle struct {
	key        string
	trackID    string
	player     *audio.Player
	dl         *progressiveDownload
	durationMs int64
	loudness   *amhelper.Loudness
	format     audioFormat
}

func (h *trackHandle) close() {
	if h == nil {
		return
	}
	if h.player != nil {
		h.player.Close()
	}
	if h.dl != nil {
		h.dl.Close()
	}
}

// audioEngine owns active playback, 1-track ahead prefetch, Sound Check gain,
// perceptual volume curve, and natural-EOF reporting.
type audioEngine struct {
	mu              sync.Mutex
	httpClient      *http.Client
	soundCheck      bool
	matchSampleRate bool
	volumePercent   float64 // 0..100

	cur         *trackHandle
	curOffEnd   func()
	curToken    uint64
	playing     bool
	ended       bool
	generation  int64
	ahead       *trackHandle
	aheadCancel context.CancelFunc

	onEnded func(trackID string, positionMs, durationMs int64)
}

func newAudioEngine(onEnded func(trackID string, positionMs, durationMs int64)) *audioEngine {
	audio.SetLatency(audio.LatencyPlayback)
	e := &audioEngine{
		httpClient:    &http.Client{},
		volumePercent: 100,
		onEnded:       onEnded,
	}
	audio.SetVolume(1)
	return e
}

func (e *audioEngine) configure(soundCheck, matchSampleRate bool) {
	e.mu.Lock()
	e.soundCheck = soundCheck
	e.matchSampleRate = matchSampleRate
	cur := e.cur
	e.mu.Unlock()

	audio.SetMatchesDevice(matchSampleRate)
	if cur != nil && cur.player != nil {
		cur.player.SetVolume(soundCheckGain(cur.loudness, soundCheck))
	}
}

func (e *audioEngine) setVolume(percent float64) float64 {
	percent = min(max(percent, 0), 100)
	v := percent / 100.0
	// Perceptual v^2 curve matching Ringo / MyGo Music.
	audio.SetVolume(v * v)
	e.mu.Lock()
	e.volumePercent = percent
	e.mu.Unlock()
	return percent
}

// currentSnapshot returns the current playback state without mutating it.
type playbackSnapshot struct {
	Playing  bool    `json:"playing"`
	TrackID  string  `json:"trackId,omitempty"`
	Position int64   `json:"position"`
	Duration int64   `json:"duration"`
	Volume   float64 `json:"volume"`
	Device   string  `json:"device"`
	Ended    bool    `json:"ended"`
}

func (e *audioEngine) state() playbackSnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	snap := playbackSnapshot{
		Playing: e.playing,
		Volume:  e.volumePercent,
		Device:  "default",
		Ended:   e.ended,
	}
	if e.cur != nil {
		snap.TrackID = e.cur.trackID
		snap.Duration = e.effectiveDurationLocked(e.cur)
		if e.ended {
			snap.Position = snap.Duration
			snap.Playing = false
		} else if e.cur.player != nil {
			snap.Position = e.cur.player.Position().Milliseconds()
			snap.Playing = e.cur.player.Playing()
			e.playing = snap.Playing
		}
	}
	return snap
}

func (e *audioEngine) effectiveDurationLocked(h *trackHandle) int64 {
	if h == nil {
		return 0
	}
	if h.player != nil {
		if d := h.player.Duration().Milliseconds(); d > 0 {
			return d
		}
	}
	return h.durationMs
}

// beginGeneration records a new play generation; returns false if superseded.
func (e *audioEngine) beginGeneration(gen int64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if gen > 0 && gen < e.generation {
		return false
	}
	if gen > 0 {
		e.generation = gen
	}
	return true
}

func (e *audioEngine) isGenerationCurrent(gen int64) bool {
	if gen <= 0 {
		return true
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return gen >= e.generation
}

// claimAhead returns a pre-warmed trackHandle matching key, removing it from the ahead slot.
func (e *audioEngine) claimAhead(key string) *trackHandle {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ahead != nil && e.ahead.key == key {
		h := e.ahead
		e.ahead = nil
		return h
	}
	return nil
}

func (e *audioEngine) storeAhead(h *trackHandle) {
	e.mu.Lock()
	old := e.ahead
	e.ahead = h
	e.mu.Unlock()
	if old != nil && old != h {
		old.close()
	}
}

func (e *audioEngine) resetAheadCancel(cancel context.CancelFunc) {
	e.mu.Lock()
	prev := e.aheadCancel
	e.aheadCancel = cancel
	e.mu.Unlock()
	if prev != nil {
		prev()
	}
}

// openStream starts progressively downloading streamURL and opens an audio.Player
// via mygo/audio/mp4 as soon as the MP4 init headers arrive.
func (e *audioEngine) openStream(ctx context.Context, key, trackID, streamURL string, headers http.Header, expectedDurationMs int64, loudness *amhelper.Loudness, fmtInfo audioFormat) (*trackHandle, error) {
	dl := startProgressiveDownload(ctx, e.httpClient, streamURL, headers)
	dec, err := mp4.NewDecoder(&downloadFile{dl: dl})
	if err != nil {
		dl.Close()
		return nil, fmt.Errorf("decode mp4: %w", err)
	}
	if dec.Channels() < 1 || dec.Channels() > 2 {
		dl.Close()
		return nil, fmt.Errorf("unsupported channel count: %d", dec.Channels())
	}
	p := audio.NewPlayer(&closingDecoder{Decoder: dec, closeFn: dl.Close})
	if fmtInfo.SampleRate == 0 {
		fmtInfo.SampleRate = dec.SampleRate()
	}
	durMs := expectedDurationMs
	if d := p.Duration().Milliseconds(); d > 0 {
		durMs = d
	}
	return &trackHandle{
		key:        key,
		trackID:    trackID,
		player:     p,
		dl:         dl,
		durationMs: durMs,
		loudness:   loudness,
		format:     fmtInfo,
	}, nil
}

// activate swaps h in as the active track, seeks to positionMs if > 0, applies
// Sound Check gain, and starts playback. Returns previous track info so the
// plugin can flush exact activity end telemetry.
func (e *audioEngine) activate(h *trackHandle, positionMs int64, gen int64) (prevTrackID string, prevPosition int64, wasPlaying bool, activePos int64, activeDur int64, err error) {
	e.mu.Lock()
	if gen > 0 && gen < e.generation {
		e.mu.Unlock()
		h.close()
		return "", 0, false, 0, 0, context.Canceled
	}
	old := e.cur
	oldOff := e.curOffEnd
	if old != nil {
		prevTrackID = old.trackID
		wasPlaying = e.playing && !e.ended
		if old.player != nil {
			prevPosition = old.player.Position().Milliseconds()
		}
	}
	e.curToken++
	token := e.curToken
	e.cur = h
	e.ended = false
	e.playing = true
	sc := e.soundCheck
	e.curOffEnd = h.player.OnEnd(func() {
		e.handleNaturalEnd(token)
	})
	e.mu.Unlock()

	if oldOff != nil {
		oldOff()
	}
	if old != nil {
		if old.player != nil && !old.player.PauseAtOnce() {
			old.player.Pause()
		}
		old.close()
	}

	h.player.SetVolume(soundCheckGain(h.loudness, sc))
	if positionMs > 0 {
		h.player.Seek(time.Duration(positionMs) * time.Millisecond)
	}
	h.player.Play()

	e.mu.Lock()
	activeDur = e.effectiveDurationLocked(h)
	e.mu.Unlock()
	activePos = h.player.Position().Milliseconds()
	return prevTrackID, prevPosition, wasPlaying, activePos, activeDur, nil
}

func (e *audioEngine) handleNaturalEnd(token uint64) {
	e.mu.Lock()
	if e.curToken != token || e.cur == nil {
		e.mu.Unlock()
		return
	}
	trackID := e.cur.trackID
	dur := e.effectiveDurationLocked(e.cur)
	pos := dur
	if e.cur.player != nil {
		if p := e.cur.player.Position().Milliseconds(); p > 0 {
			pos = p
		}
	}
	e.playing = false
	e.ended = true
	cb := e.onEnded
	e.mu.Unlock()

	if cb != nil {
		cb(trackID, pos, dur)
	}
}

func (e *audioEngine) pause() (trackID string, position, duration int64, wasPlaying bool) {
	e.mu.Lock()
	cur := e.cur
	wasPlaying = e.playing && !e.ended
	e.playing = false
	if cur != nil {
		trackID = cur.trackID
		duration = e.effectiveDurationLocked(cur)
	}
	e.mu.Unlock()

	if cur != nil && cur.player != nil {
		if !cur.player.PauseAtOnce() {
			cur.player.Pause()
		}
		position = cur.player.Position().Milliseconds()
	}
	return trackID, position, duration, wasPlaying
}

func (e *audioEngine) resume() (trackID string, position, duration int64, err error) {
	e.mu.Lock()
	cur := e.cur
	if cur == nil || cur.player == nil {
		e.mu.Unlock()
		return "", 0, 0, errors.New("nothing loaded to resume")
	}
	e.playing = true
	e.ended = false
	trackID = cur.trackID
	duration = e.effectiveDurationLocked(cur)
	e.mu.Unlock()

	cur.player.Play()
	position = cur.player.Position().Milliseconds()
	return trackID, position, duration, nil
}

func (e *audioEngine) seek(positionMs int64) (trackID string, fromMs, toMs, durationMs int64, playing bool, err error) {
	e.mu.Lock()
	cur := e.cur
	if cur == nil || cur.player == nil {
		e.mu.Unlock()
		return "", 0, 0, 0, false, errors.New("nothing loaded to seek")
	}
	trackID = cur.trackID
	durationMs = e.effectiveDurationLocked(cur)
	playing = e.playing && !e.ended
	e.ended = false
	e.mu.Unlock()

	fromMs = cur.player.Position().Milliseconds()
	target := max(positionMs, 0)
	if durationMs > 0 && target > durationMs {
		target = durationMs
	}
	cur.player.Seek(time.Duration(target) * time.Millisecond)
	toMs = cur.player.Position().Milliseconds()
	return trackID, fromMs, toMs, durationMs, playing, nil
}

func (e *audioEngine) close() {
	e.mu.Lock()
	e.curToken++
	cur := e.cur
	off := e.curOffEnd
	ahead := e.ahead
	aheadCancel := e.aheadCancel
	e.cur = nil
	e.curOffEnd = nil
	e.ahead = nil
	e.aheadCancel = nil
	e.playing = false
	e.ended = false
	e.mu.Unlock()

	if aheadCancel != nil {
		aheadCancel()
	}
	if off != nil {
		off()
	}
	if cur != nil {
		if cur.player != nil && !cur.player.PauseAtOnce() {
			cur.player.Pause()
		}
		cur.close()
	}
	if ahead != nil {
		ahead.close()
	}
}

// soundCheckGain computes the linear volume multiplier matching Ringo's Sound Check:
// target -16 LKFS with true-peak limiting so loud masters aren't clipped.
func soundCheckGain(l *amhelper.Loudness, enabled bool) float64 {
	if !enabled || l == nil || l.LKFS == 0 {
		return 1
	}
	gainDB := soundCheckLKFS - l.LKFS
	g := math.Pow(10, gainDB/20)
	if l.Peak > 0 {
		g = min(g, max(1, 1/l.Peak))
	}
	return g
}

type closingDecoder struct {
	audio.Decoder
	closeFn func()
	once    sync.Once
}

func (c *closingDecoder) Close() error {
	c.once.Do(func() {
		if c.closeFn != nil {
			c.closeFn()
		}
	})
	return nil
}

// progressiveDownload streams an audio URL into memory while letting mp4.NewDecoder
// read/seek over bytes as soon as they arrive (ported from ringo/internal/player/stream.go).
type progressiveDownload struct {
	mu     sync.Mutex
	cond   sync.Cond
	data   []byte
	n      int64
	size   int64
	done   bool
	err    error
	cancel context.CancelFunc
	closed bool
}

func startProgressiveDownload(parent context.Context, client *http.Client, rawURL string, headers http.Header) *progressiveDownload {
	ctx, cancel := context.WithCancel(parent)
	d := &progressiveDownload{cancel: cancel}
	d.cond.L = &d.mu
	go d.run(ctx, client, rawURL, headers)
	return d
}

func (d *progressiveDownload) run(ctx context.Context, client *http.Client, rawURL string, headers http.Header) {
	finish := func(err error) {
		d.mu.Lock()
		d.done = true
		if d.err == nil {
			d.err = err
		}
		d.cond.Broadcast()
		d.mu.Unlock()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		finish(err)
		return
	}
	req.Header.Set("User-Agent", playerAgent)
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	res, err := client.Do(req)
	if err != nil {
		finish(err)
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusPartialContent {
		finish(fmt.Errorf("stream HTTP %d", res.StatusCode))
		return
	}
	if res.ContentLength > 0 {
		d.mu.Lock()
		d.size = res.ContentLength
		d.data = make([]byte, 0, min(res.ContentLength, maxPrealloc))
		d.mu.Unlock()
	}
	buf := make([]byte, 64<<10)
	for {
		n, rerr := res.Body.Read(buf)
		if n > 0 {
			d.mu.Lock()
			if !d.closed {
				d.data = append(d.data, buf[:n]...)
				d.n += int64(n)
				d.cond.Broadcast()
			}
			d.mu.Unlock()
		}
		if rerr == io.EOF {
			finish(nil)
			return
		}
		if rerr != nil {
			finish(rerr)
			return
		}
	}
}

func (d *progressiveDownload) Close() {
	d.cancel()
	d.mu.Lock()
	d.closed = true
	if !d.done {
		d.done = true
		d.err = context.Canceled
	}
	d.cond.Broadcast()
	d.mu.Unlock()
}

func (d *progressiveDownload) waitFor(n int64) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	for d.n < n && !d.done {
		d.cond.Wait()
	}
	return d.n
}

// downloadFile implements io.ReadSeeker and io.ReaderAt over progressiveDownload.
type downloadFile struct {
	dl  *progressiveDownload
	pos int64
}

func (f *downloadFile) ReadAt(b []byte, off int64) (int, error) {
	f.dl.waitFor(off + int64(len(b)))
	f.dl.mu.Lock()
	defer f.dl.mu.Unlock()
	if off >= f.dl.n {
		if f.dl.err != nil {
			return 0, f.dl.err
		}
		return 0, io.EOF
	}
	n := copy(b, f.dl.data[off:f.dl.n])
	if n < len(b) {
		if f.dl.err != nil {
			return n, f.dl.err
		}
		return n, io.ErrUnexpectedEOF
	}
	return n, nil
}

func (f *downloadFile) Read(p []byte) (int, error) {
	d := f.dl
	d.mu.Lock()
	defer d.mu.Unlock()
	for d.n <= f.pos && !d.done {
		d.cond.Wait()
	}
	if d.n <= f.pos {
		if d.err != nil {
			return 0, d.err
		}
		return 0, io.EOF
	}
	n := copy(p, d.data[f.pos:d.n])
	if n == 0 {
		return 0, cmp.Or(d.err, io.ErrUnexpectedEOF)
	}
	f.pos += int64(n)
	return n, nil
}

func (f *downloadFile) Seek(off int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		off += f.pos
	case io.SeekEnd:
		f.dl.mu.Lock()
		size := f.dl.size
		if f.dl.done {
			size = f.dl.n
		}
		f.dl.mu.Unlock()
		if size <= 0 {
			size = math.MaxInt64
		}
		off += size
	}
	if off < 0 {
		return 0, errors.New("player: seek before the start")
	}
	f.pos = off
	return off, nil
}
