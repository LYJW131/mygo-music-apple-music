package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/activity"
	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/playback"
)

const maxPendingAudioTraits = 2048

type pendingAudioHint struct {
	traits []string
	master string
}

func (s *remoteServer) noteAudioTraits(id string, traits []string) {
	s.noteAudioMaster(id, traits, "")
}

func (s *remoteServer) noteAudioMaster(id string, traits []string, masterURL string) {
	if s == nil || id == "" {
		return
	}
	masterURL = strings.TrimSpace(masterURL)
	if m := s.media.Load(); m != nil && m.session.Ready() {
		m.session.NoteAudioMaster(id, traits, masterURL)
		return
	}
	s.audioMu.Lock()
	if m := s.media.Load(); m != nil && m.session.Ready() {
		s.audioMu.Unlock()
		m.session.NoteAudioMaster(id, traits, masterURL)
		return
	}
	if s.pendingAudio == nil {
		s.pendingAudio = make(map[string]pendingAudioHint)
	}
	if prev, ok := s.pendingAudio[id]; ok || len(s.pendingAudio) < maxPendingAudioTraits {
		master := masterURL
		if master == "" {
			master = prev.master
		}
		cloned := slices.Clone(traits)
		if len(cloned) == 0 && len(prev.traits) > 0 {
			cloned = prev.traits
		}
		s.pendingAudio[id] = pendingAudioHint{
			traits: cloned,
			master: master,
		}
	}
	s.audioMu.Unlock()
}

func (s *remoteServer) clearPendingAudio() {
	s.audioMu.Lock()
	clear(s.pendingAudio)
	s.audioMu.Unlock()
}

// A playback identity never follows a mutable default account. A legacy
// sign-in without a stable account selector gets an opaque token fingerprint.
type playbackIdentity struct {
	dir, mode, account, storefront string
	signedOut                      bool
}

func (s *remoteServer) identityLocked() playbackIdentity {
	account := s.accountID
	if s.authMode == "mut" || account == "" {
		account = "guest"
		if s.userToken != "" {
			digest := sha256.Sum256([]byte(s.userToken))
			account = s.authMode + "-" + hex.EncodeToString(digest[:16])
		}
	}
	return playbackIdentity{s.dataDir, s.authMode, account, s.storefront, s.signedOut}
}

type accountPlayback struct {
	identity playbackIdentity
	session  *amsdk.Session
	mut      *mutAACPlayer
	ctx      context.Context
	cancel   context.CancelFunc
}

// The transport serves only the current session. Old private URLs carry
// their original random prefix and cannot open a new owner's audio.
func (s *remoteServer) routePlayback(req *http.Request) (http.RoundTripper, error) {
	m := s.media.Load()
	if m == nil || m.ctx.Err() != nil {
		return nil, amsdk.ErrStaleAccount
	}
	if m.mut != nil && strings.HasPrefix(req.URL.Path, m.mut.prefix) {
		return m.mut.RoundTripper(), nil
	}
	return m.session.HTTPClient().Transport, nil
}

// The engine and reporter are replaced together under playMu. Callers keep
// a pointer to their original session until the final activation check.
func (s *remoteServer) retirePlaybackLocked() {
	m := s.media.Swap(nil)
	if m == nil {
		return
	}
	s.clearPendingAudio()
	s.prefetchSeq++
	s.joinContainer = activity.Container{}
	m.cancel()
	s.engine.ClearAhead()
	s.engine.Stop()
	if m.mut != nil {
		m.mut.Close()
	}
	if err := m.session.Close(); err != nil {
		log.Printf("closing playback: %v", err)
	}
	if s.reporter != nil {
		s.reporter.Flush(2 * time.Second)
		s.reporter = nil
	}
}

func (s *remoteServer) playbackSession() (*accountPlayback, error) {
	s.playMu.Lock()
	defer s.playMu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	s.cfgMu.Lock()
	owner, token, selector := s.identityLocked(), s.userToken, s.accountID
	s.cfgMu.Unlock()
	if m := s.media.Load(); m != nil && m.identity == owner && m.session.Ready() {
		return m, nil
	}
	s.retirePlaybackLocked()
	if owner.signedOut {
		return nil, &rpcError{Code: "signIn", Message: "Sign in to Apple Music."}
	}
	apple := strings.TrimSpace(os.Getenv("AMHELPER_APPLE"))
	var eng amhelper.FairPlayEngine
	scope := playback.Scope{AccountID: owner.account, Storefront: owner.storefront}
	if apple != "" {
		eng = newStandInFairPlayEngine(apple)
		scope.AccountID = "stand-in-" + scope.AccountID
	} else if owner.mode != "mut" && (selector != "" || token != "") {
		mgr, err := s.ensureNativeManager()
		if err != nil {
			return nil, err
		}
		if selector != "" || mgr.Ready() {
			bound, err := mgr.BindPlayback(selector)
			if err != nil {
				return nil, err
			}
			info, err := bound.Info()
			if err != nil {
				return nil, err
			}
			scope.AccountID = info.ID
			if scope.Storefront == "" {
				scope.Storefront = info.Region
			}
			eng = bound
		}
	}
	subdir := func(name string) string {
		if owner.dir == "" {
			return ""
		}
		return filepath.Join(owner.dir, name)
	}
	cfg := playback.Config{
		Scope: scope, CacheDir: subdir("playback"), HTTPClient: &http.Client{Transport: s.httpCli.Transport}, API: s.sharedAMPClient(),
		Storefront: func(context.Context) (string, error) { return scope.Storefront, nil },
	}
	if eng == nil {
		cfg.MediaUserToken = func(context.Context, bool) (string, error) { return token, nil }
	}
	session, err := amsdk.NewSession(amsdk.SessionConfig{
		Playback: cfg, Helper: amhelper.Config{
			Engine:       eng,
			Cache:        subdir("lossless"),
			Uploads:      subdir("uploads"),
			Apple:        apple,
			CDNTransport: s.edge,
		},
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(s.ctx)
	m := &accountPlayback{identity: owner, ctx: ctx, cancel: cancel, session: session}
	if owner.mode == "mut" && apple == "" {
		m.mut = newMUTAACPlayer(ctx, s.httpCli, s.sharedAMPClient, func() string { return token })
		if s.mutCustomize != nil {
			s.mutCustomize(m.mut)
		}
		m.mut.SetCacheDir(scope.Dir(cfg.CacheDir))
	}
	s.reporter = s.newReporter(owner, scope.Storefront)
	s.audioMu.Lock()
	for id, hint := range s.pendingAudio {
		session.NoteAudioMaster(id, hint.traits, hint.master)
	}
	clear(s.pendingAudio)
	s.media.Store(m)
	s.audioMu.Unlock()
	// Warm the global FairPlay prefetch key (and play.itunes.apple.com HTTP/2 TLS
	// + FPS certificate) once per native session so the first uncached play can
	// stream moof #0 without blocking on /music/fps.
	if eng != nil && apple == "" {
		warmEng := eng
		sessionCtx := m.ctx
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			warmCtx, cancel := context.WithTimeout(ampapi.WithPriority(sessionCtx, ampapi.BackgroundPriority), warmTimeout)
			defer cancel()
			_, _ = warmEng.Key(warmCtx, amcore.PrefetchAdamID, hls.PrefetchKey)
		}()
	}
	return m, nil
}

func (s *remoteServer) newReporter(owner playbackIdentity, region string) *activity.Reporter {
	return activity.New(activity.Config{
		HTTPClient: s.httpCli,
		DeveloperToken: func(ctx context.Context) (string, error) {
			s.cfgMu.Lock()
			tok := s.devToken
			s.cfgMu.Unlock()
			if tok != "" {
				return tok, nil
			}
			return s.sharedAMPClient().DeveloperToken(ctx)
		},
		MediaUserToken: func(context.Context) (string, error) {
			s.cfgMu.Lock()
			defer s.cfgMu.Unlock()
			if owner != s.identityLocked() {
				return "", amsdk.ErrStaleAccount
			}
			return s.userToken, nil
		},
		Storefront: func(context.Context) (string, error) { return region, nil },
		Enabled: func() bool {
			s.cfgMu.Lock()
			defer s.cfgMu.Unlock()
			return s.listenHistory && owner == s.identityLocked()
		},
		OnError: func(err error) {
			if !errors.Is(err, amsdk.ErrStaleAccount) {
				log.Printf("reporting a play: %v", err)
			}
		},
	})
}

type loginGuard struct {
	rev      uint64
	rejected *string
}

func (s *remoteServer) guardLogin(rejected *string) (*loginGuard, string) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return &loginGuard{rev: s.loginRev, rejected: rejected}, s.accountID
}

// changeLogin serializes token updates with activation. A late refresh for
// a rejected token must not reinstate an account after sign-out.
func (s *remoteServer) changeLogin(token, region, account string, guard *loginGuard) bool {
	s.playMu.Lock()
	defer s.playMu.Unlock()
	s.cfgMu.Lock()
	if s.ctx.Err() != nil || guard != nil && (s.loginRev != guard.rev || guard.rejected != nil && (s.signedOut || s.userToken != *guard.rejected || s.authMode == "mut")) {
		s.cfgMu.Unlock()
		return false
	}
	s.loginRev++
	old := s.identityLocked()
	s.userToken = strings.TrimSpace(token)
	s.storefront = strings.ToLower(strings.TrimSpace(region))
	s.accountID = strings.TrimSpace(account)
	s.signedOut = s.userToken == ""
	changed := old != s.identityLocked()
	s.cfgMu.Unlock()
	// A fresh login can replace the native binding without changing ID or region.
	if changed {
		s.clearPendingAudio()
	}
	if m := s.media.Load(); m != nil && (changed || !m.session.Ready()) {
		s.retirePlaybackLocked()
	}
	return true
}

func (p *streamParams) scope(quality string) string {
	return p.media.session.Scope().AudioKey(p.policy, quality)
}

func (s *remoteServer) bindPlayback(p *streamParams) error {
	media, err := s.playbackSession()
	if err != nil {
		return err
	}
	s.cfgMu.Lock()
	p.media, p.policy = media, s.policy
	if p.Quality == "" {
		p.Quality = firstNonEmpty(p.AudioQuality, s.audioQuality)
	}
	s.cfgMu.Unlock()
	if s.useMUTForTrack(*p) {
		p.fixed, err = p.policy.FixedAAC(p.Quality, mutAACBitRate)
	}
	return err
}

func (s *remoteServer) currentPlayback(p streamParams) bool {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return p.media == s.media.Load() && p.media.ctx.Err() == nil && p.media.session.Ready() && p.policy == s.policy && p.media.identity == s.identityLocked()
}
