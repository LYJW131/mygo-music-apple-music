package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/ampapi/browse"
	"github.com/SyngUp/amcore-hiro-go/ampapi/library"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/lyrics"
	"github.com/SyngUp/amcore-hiro-go/playback"
)

type ampCommonParams struct {
	MediaUserToken string `json:"mediaUserToken,omitempty"`
	Storefront     string `json:"storefront,omitempty"`
	Language       string `json:"language,omitempty"`
}

type ampTrackDTO struct {
	ID              string `json:"id"`
	LibraryID       string `json:"libraryId,omitempty"`
	Name            string `json:"name"`
	ArtistName      string `json:"artistName"`
	ArtistID        string `json:"artistId,omitempty"`
	AlbumID         string `json:"albumId,omitempty"`
	AlbumName       string `json:"albumName"`
	AlbumArtistName string `json:"albumArtistName,omitempty"`
	ArtworkURL      string `json:"artworkUrl,omitempty"`
	Duration        int64  `json:"duration"`
	URL             string `json:"url,omitempty"`
	Unavailable     bool   `json:"unavailable"`
	Uploaded        bool   `json:"uploaded,omitempty"`
}

type ampAlbumDTO struct {
	ID         string `json:"id"`
	LibraryID  string `json:"libraryId,omitempty"`
	CatalogID  string `json:"catalogId,omitempty"`
	Name       string `json:"name"`
	ArtistName string `json:"artistName,omitempty"`
	ArtistID   string `json:"artistId,omitempty"`
	ArtworkURL string `json:"artworkUrl,omitempty"`
	Released   string `json:"released,omitempty"`
	Saved      bool   `json:"saved,omitempty"`
	TrackCount int    `json:"trackCount,omitempty"`
}

type ampArtistDTO struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ArtworkURL string `json:"artworkUrl,omitempty"`
}

type ampPlaylistDTO struct {
	ID               string        `json:"id"`
	CatalogID        string        `json:"catalogId,omitempty"`
	VersionHash      string        `json:"versionHash,omitempty"`
	Name             string        `json:"name"`
	ArtworkURL       string        `json:"artworkUrl,omitempty"`
	Description      string        `json:"description,omitempty"`
	Owner            string        `json:"owner,omitempty"`
	TrackCount       int           `json:"trackCount,omitempty"`
	Mine             bool          `json:"mine"`
	Saved            bool          `json:"saved"`
	CanEdit          bool          `json:"canEdit"`
	CanDelete        bool          `json:"canDelete"`
	HasCatalog       bool          `json:"hasCatalog"`
	IsFavorites      bool          `json:"isFavorites,omitempty"`
	LastModifiedDate string        `json:"lastModifiedDate,omitempty"`
	Tracks           []ampTrackDTO `json:"tracks,omitempty"`
}

type ampStationDTO struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	ArtworkURL  string `json:"artworkUrl,omitempty"`
	IsLive      bool   `json:"isLive,omitempty"`
}

type ampSectionDTO struct {
	ID        string           `json:"id,omitempty"`
	Title     string           `json:"title"`
	Style     string           `json:"style,omitempty"`
	Tracks    []ampTrackDTO    `json:"tracks,omitempty"`
	Albums    []ampAlbumDTO    `json:"albums,omitempty"`
	Artists   []ampArtistDTO   `json:"artists,omitempty"`
	Playlists []ampPlaylistDTO `json:"playlists,omitempty"`
	Stations  []ampStationDTO  `json:"stations,omitempty"`
	MoreURL   string           `json:"moreUrl,omitempty"`
}

type ampLyricWordDTO struct {
	Start int64  `json:"start"`
	End   int64  `json:"end"`
	Text  string `json:"text"`
}

type ampLyricLineDTO struct {
	Start       int64             `json:"start"`
	End         int64             `json:"end"`
	Text        string            `json:"text"`
	Translation string            `json:"translation,omitempty"`
	Words       []ampLyricWordDTO `json:"words,omitempty"`
}

func (s *remoteServer) resolveMUT(override string) string {
	if tok := strings.TrimSpace(override); tok != "" {
		return tok
	}
	return strings.TrimSpace(s.currentUserToken())
}

// Capture credentials once per RPC. A caller-supplied token must never be
// substituted with the host's active login on a rejected page.
func (s *remoteServer) musicData(sf, token, override string) *amsdk.Data {
	cfg := amsdk.DataConfig{
		API:            s.sharedAMPClient(),
		Hints:          &s.audioHints,
		Scope:          playback.Scope{Storefront: sf},
		MediaUserToken: amsdk.FixedToken(token),
	}
	if strings.TrimSpace(override) != "" {
		return amsdk.NewData(cfg)
	}
	s.cfgMu.Lock()
	rev := s.loginRev
	s.cfgMu.Unlock()
	cfg.Current = func() bool {
		s.cfgMu.Lock()
		defer s.cfgMu.Unlock()
		return s.loginRev == rev && s.userToken == token
	}
	cfg.MediaUserToken = func(ctx context.Context, refresh bool) (string, error) {
		s.cfgMu.Lock()
		current := token
		s.cfgMu.Unlock()
		if !refresh {
			return current, nil
		}
		fresh, err := s.refreshNativeTokenForAMP(ctx, current)
		if err == nil && fresh != "" {
			// changeLogin advanced exactly once for this renewal. A later
			// login or sign-out must still fail the SDK's identity check.
			s.cfgMu.Lock()
			token = fresh
			rev++
			s.cfgMu.Unlock()
		}
		return fresh, err
	}
	return amsdk.NewData(cfg)
}

func (s *remoteServer) personalData(p ampCommonParams) *amsdk.Data {
	sf := strings.ToLower(strings.TrimSpace(p.Storefront))
	if !ampapi.ValidStorefront(sf) {
		if strings.TrimSpace(p.MediaUserToken) == "" {
			sf = s.knownStorefront()
		} else {
			sf = ""
		}
	}
	return s.musicData(sf, s.resolveMUT(p.MediaUserToken), p.MediaUserToken)
}

func (s *remoteServer) resolveLanguage(override string) string {
	if lang := strings.TrimSpace(override); lang != "" {
		return lang
	}
	s.cfgMu.Lock()
	lang := s.language
	s.cfgMu.Unlock()
	return strings.TrimSpace(lang)
}

func (s *remoteServer) resolveStorefront(ctx context.Context, override, mut string) (string, error) {
	if sf := strings.ToLower(strings.TrimSpace(override)); ampapi.ValidStorefront(sf) {
		return sf, nil
	}
	s.cfgMu.Lock()
	sf := s.storefront
	s.cfgMu.Unlock()
	if ampapi.ValidStorefront(sf) {
		return sf, nil
	}
	if mut == "" {
		return "us", nil
	}
	info, err := s.callWithUserTokenRetry(ctx, mut, func(tok string) (ampapi.AccountStorefrontInfo, error) {
		return s.sharedAMPClient().AccountStorefrontInfo(ctx, tok)
	})
	if err != nil {
		return "", err
	}
	if ampapi.ValidStorefront(info.ID) {
		s.cfgMu.Lock()
		if s.storefront == "" {
			s.storefront = info.ID
		}
		s.cfgMu.Unlock()
		return info.ID, nil
	}
	return "us", nil
}

func (s *remoteServer) refreshNativeTokenForAMP(ctx context.Context, rejected string) (string, error) {
	if s.isMUTMode() || strings.TrimSpace(os.Getenv("AMHELPER_APPLE")) != "" {
		return "", nil
	}
	guard, selector := s.guardLogin(&rejected)
	if s.testAuth != nil {
		tok, err := s.testAuth.MediaUserToken(ctx, selector, true)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(tok.MusicToken) != "" && tok.MusicToken != rejected {
			if !s.changeLogin(tok.MusicToken, tok.Region, tok.AccountID, guard) {
				return "", nil
			}
			s.emitTokenRefreshed(tok)
			return tok.MusicToken, nil
		}
		return "", nil
	}
	mgr, err := s.ensureNativeManager()
	if err != nil || !mgr.Ready() {
		return "", nil
	}
	tok, err := mgr.MediaUserToken(ctx, selector, true)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(tok.MusicToken) != "" && tok.MusicToken != rejected {
		if !s.changeLogin(tok.MusicToken, tok.Region, tok.AccountID, guard) {
			return "", nil
		}
		s.emitTokenRefreshed(tok)
		return tok.MusicToken, nil
	}
	return "", nil
}

func (s *remoteServer) emitTokenRefreshed(tok amcore.Token) {
	s.emitEvent(map[string]any{
		"event":     "tokenRefreshed",
		"token":     tok.MusicToken,
		"region":    strings.ToLower(strings.TrimSpace(tok.Region)),
		"account":   firstNonEmpty(tok.AccountName, tok.AccountID),
		"accountId": tok.AccountID,
		"next":      tok.NextRefreshAt.Unix(),
		"refreshAt": tokenRefreshAtMs(tok.NextRefreshAt, time.Now()),
	})
}

func (s *remoteServer) callWithUserTokenRetry(ctx context.Context, explicitMUT string, fn func(tok string) (ampapi.AccountStorefrontInfo, error)) (ampapi.AccountStorefrontInfo, error) {
	return withUserTokenRetry(ctx, s, explicitMUT, fn)
}

func withUserTokenRetry[T any](ctx context.Context, s *remoteServer, explicitMUT string, fn func(tok string) (T, error)) (T, error) {
	mut := s.resolveMUT(explicitMUT)
	res, err := fn(mut)
	if err == nil || mut == "" || !ampapi.IsUserTokenRejected(err) || strings.TrimSpace(explicitMUT) != "" {
		return res, err
	}
	fresh, rerr := s.refreshNativeTokenForAMP(ctx, mut)
	if rerr != nil || fresh == "" || fresh == mut {
		return res, err
	}
	return fn(fresh)
}

func mapAMPError(err error) error {
	if err == nil {
		return nil
	}
	if re := nativeRPCError(err); re != nil {
		return re
	}
	switch {
	case ampapi.IsUserTokenRejected(err), errors.Is(err, library.ErrMediaUserTokenRequired):
		return &rpcError{Code: "signIn", Message: "Apple Music didn't accept the sign-in. Sign in again."}
	case ampapi.IsNotFound(err):
		return &rpcError{Code: "unavailable", Message: "Apple Music doesn't have this"}
	case errors.Is(err, library.ErrCannotUnfavoriteEditablePlaylist),
		errors.Is(err, library.ErrContainsUploadedTracks):
		return &rpcError{Code: "unsupported", Message: err.Error()}
	case errors.Is(err, library.ErrTrackNotFound),
		errors.Is(err, library.ErrInvalidPosition):
		return &rpcError{Code: "unsupported", Message: "The playlist changed elsewhere. Try again in a moment."}
	default:
		return &rpcError{Code: "internal", Message: err.Error()}
	}
}

func (s *remoteServer) songToDTO(song ampapi.Song) ampTrackDTO {
	return s.songToDTOIn("", song)
}

func (s *remoteServer) songToDTOIn(sf string, song ampapi.Song) ampTrackDTO {
	if cs := amsdk.CatalogSong(song); !cs.Uploaded && cs.CatalogID != "" {
		s.noteAudioHints(sf, cs.CatalogID, cs.Hints)
	}
	uploaded := ampapi.IsLibrarySongID(song.ID)
	artURL, _ := song.DisplayArtwork()
	return ampTrackDTO{
		ID:              song.ID,
		Name:            song.Name,
		ArtistName:      song.ArtistName,
		ArtistID:        song.ArtistID,
		AlbumID:         song.AlbumID,
		AlbumName:       song.AlbumName,
		AlbumArtistName: song.AlbumArtist,
		ArtworkURL:      artURL,
		Duration:        int64(song.DurationInMillis),
		URL:             song.URL,
		Unavailable:     !uploaded && !ampapi.IsCatalogID(song.ID),
		Uploaded:        uploaded,
	}
}

func (s *remoteServer) browseItemToTrackDTO(it browse.Item) ampTrackDTO {
	return s.browseItemToTrackDTOIn("", it)
}

func (s *remoteServer) browseItemToTrackDTOIn(sf string, it browse.Item) ampTrackDTO {
	if bs, ok := amsdk.BrowseSong(it); ok && !bs.Uploaded && bs.CatalogID != "" {
		s.noteAudioHints(sf, bs.CatalogID, bs.Hints)
	}
	return ampTrackDTO{
		ID:          it.ID,
		Name:        it.Title,
		ArtistName:  it.Subtitle,
		ArtistID:    it.ArtistID,
		AlbumID:     it.AlbumID,
		AlbumName:   it.AlbumName,
		ArtworkURL:  it.ImageURL,
		Duration:    it.DurationMS,
		URL:         it.URL,
		Unavailable: !it.Uploaded && !ampapi.IsCatalogID(it.ID),
		Uploaded:    it.Uploaded,
	}
}

func browseItemToAlbumDTO(it browse.Item) ampAlbumDTO {
	return ampAlbumDTO{
		ID:         it.ID,
		CatalogID:  it.CatalogID,
		Name:       it.Title,
		ArtistName: it.Subtitle,
		ArtistID:   it.ArtistID,
		ArtworkURL: it.ImageURL,
		Released:   it.ReleaseDate,
		Saved:      it.InLibrary,
		TrackCount: it.TrackCount,
	}
}

func browseItemToArtistDTO(it browse.Item) ampArtistDTO {
	return ampArtistDTO{
		ID:         it.ID,
		Name:       it.Title,
		ArtworkURL: it.ImageURL,
	}
}

func browseItemToPlaylistDTO(it browse.Item) ampPlaylistDTO {
	isLib := strings.HasPrefix(it.ID, "p.") || it.RawType == "library-playlists"
	return ampPlaylistDTO{
		ID:          it.ID,
		CatalogID:   it.CatalogID,
		Name:        it.Title,
		ArtworkURL:  it.ImageURL,
		Description: it.Note,
		Owner:       it.Subtitle,
		TrackCount:  it.TrackCount,
		Saved:       it.InLibrary && !isLib,
	}
}

func browseItemToStationDTO(it browse.Item) ampStationDTO {
	return ampStationDTO{
		ID:          it.ID,
		Name:        it.Title,
		Description: firstNonEmpty(it.Subtitle, it.Note),
		ArtworkURL:  it.ImageURL,
		IsLive:      it.IsLive,
	}
}

func (s *remoteServer) browseSectionToDTOIn(sf string, sec browse.Section) ampSectionDTO {
	out := ampSectionDTO{
		ID:      sec.ID,
		Title:   sec.Title,
		Style:   string(sec.Style),
		MoreURL: sec.MoreURL,
	}
	for _, it := range sec.Items {
		switch it.Kind {
		case browse.ItemSong:
			out.Tracks = append(out.Tracks, s.browseItemToTrackDTOIn(sf, it))
		case browse.ItemAlbum:
			out.Albums = append(out.Albums, browseItemToAlbumDTO(it))
		case browse.ItemArtist:
			out.Artists = append(out.Artists, browseItemToArtistDTO(it))
		case browse.ItemPlaylist:
			out.Playlists = append(out.Playlists, browseItemToPlaylistDTO(it))
		case browse.ItemStation:
			out.Stations = append(out.Stations, browseItemToStationDTO(it))
		}
	}
	return out
}

func libraryItemToTrackDTO(it library.Item) ampTrackDTO {
	id := firstNonEmpty(it.CatalogID, it.ID)
	return ampTrackDTO{
		ID:          id,
		LibraryID:   it.ID,
		Name:        it.Name,
		ArtistName:  it.ArtistName,
		AlbumName:   it.AlbumName,
		ArtworkURL:  it.ArtworkURL,
		Duration:    it.DurationMS,
		URL:         it.CatalogURL,
		Unavailable: !it.Uploaded && !ampapi.IsCatalogID(id),
		Uploaded:    it.Uploaded,
	}
}

func libraryItemToAlbumDTO(it library.Item) ampAlbumDTO {
	id := firstNonEmpty(it.CatalogID, it.ID)
	return ampAlbumDTO{
		ID:         id,
		LibraryID:  it.ID,
		CatalogID:  it.CatalogID,
		Name:       it.Name,
		ArtistName: it.ArtistName,
		ArtworkURL: it.ArtworkURL,
		Released:   it.ReleaseDate,
		Saved:      true,
		TrackCount: it.TrackCount,
	}
}

func libraryItemToPlaylistDTO(it library.Item) ampPlaylistDTO {
	return ampPlaylistDTO{
		ID:               it.ID,
		CatalogID:        it.CatalogID,
		VersionHash:      it.VersionHash,
		Name:             it.Name,
		ArtworkURL:       it.ArtworkURL,
		Description:      it.Description,
		Owner:            it.ArtistName,
		TrackCount:       it.TrackCount,
		Mine:             it.CanEdit,
		Saved:            !it.CanEdit,
		CanEdit:          it.CanEdit,
		CanDelete:        it.CanDelete,
		HasCatalog:       it.HasCatalog,
		IsFavorites:      library.IsFavoriteSongsPlaylist(it),
		LastModifiedDate: it.LastModified,
	}
}

func libraryStationToDTO(st library.Station) ampStationDTO {
	return ampStationDTO{
		ID:          st.ID,
		Name:        st.Name,
		Description: firstNonEmpty(st.Description, st.Subtitle),
		ArtworkURL:  st.ArtworkURL,
		IsLive:      st.IsLive,
	}
}

func (s *remoteServer) dispatchAMP(method string, raw json.RawMessage) (any, bool, error) {
	switch method {
	case "ampStorefront":
		res, err := s.handleAMPStorefront(raw)
		return res, true, mapAMPError(err)
	case "ampProfile":
		res, err := s.handleAMPProfile(raw)
		return res, true, mapAMPError(err)
	case "ampParseURL":
		res, err := s.handleAMPParseURL(raw)
		return res, true, mapAMPError(err)
	case "ampLyrics":
		res, err := s.handleAMPLyrics(raw)
		return res, true, mapAMPError(err)
	case "ampSearch":
		res, err := s.handleAMPSearch(raw)
		return res, true, mapAMPError(err)
	case "ampSuggest":
		res, err := s.handleAMPSuggest(raw)
		return res, true, mapAMPError(err)
	case "ampCharts":
		res, err := s.handleAMPCharts(raw)
		return res, true, mapAMPError(err)
	case "ampRecommendations":
		res, err := s.handleAMPRecommendations(raw)
		return res, true, mapAMPError(err)
	case "ampBrowseHome":
		res, err := s.handleAMPBrowseHome(raw)
		return res, true, mapAMPError(err)
	case "ampAlbum":
		res, err := s.handleAMPAlbum(raw)
		return res, true, mapAMPError(err)
	case "ampArtist":
		res, err := s.handleAMPArtist(raw)
		return res, true, mapAMPError(err)
	case "ampPlaylist":
		res, err := s.handleAMPPlaylist(raw)
		return res, true, mapAMPError(err)
	case "ampTrack":
		res, err := s.handleAMPTrack(raw)
		return res, true, mapAMPError(err)
	case "ampStations":
		res, err := s.handleAMPStations(raw)
		return res, true, mapAMPError(err)
	case "ampStationNext":
		res, err := s.handleAMPStationNext(raw)
		return res, true, mapAMPError(err)
	case "ampLibraryAlbums":
		res, err := s.handleAMPLibraryAlbums(raw)
		return res, true, mapAMPError(err)
	case "ampLibrarySongs":
		res, err := s.handleAMPLibrarySongs(raw)
		return res, true, mapAMPError(err)
	case "ampLibraryPlaylists":
		res, err := s.handleAMPLibraryPlaylists(raw)
		return res, true, mapAMPError(err)
	case "ampRecentlyAdded":
		res, err := s.handleAMPRecentlyAdded(raw)
		return res, true, mapAMPError(err)
	case "ampRecentPlayedTracks":
		res, err := s.handleAMPRecentPlayedTracks(raw)
		return res, true, mapAMPError(err)
	case "ampSongRatings":
		res, err := s.handleAMPSongRatings(raw)
		return res, true, mapAMPError(err)
	case "ampInLibrary":
		res, err := s.handleAMPInLibrary(raw)
		return res, true, mapAMPError(err)
	case "ampAddToLibrary":
		res, err := s.handleAMPAddToLibrary(raw)
		return res, true, mapAMPError(err)
	case "ampRemoveLibraryAlbum":
		res, err := s.handleAMPRemoveLibraryAlbum(raw)
		return res, true, mapAMPError(err)
	case "ampRemoveLibraryPlaylist":
		res, err := s.handleAMPRemoveLibraryPlaylist(raw)
		return res, true, mapAMPError(err)
	case "ampSetSongRating":
		res, err := s.handleAMPSetSongRating(raw)
		return res, true, mapAMPError(err)
	case "ampRemoveSongRating":
		res, err := s.handleAMPRemoveSongRating(raw)
		return res, true, mapAMPError(err)
	case "ampCreatePlaylist":
		res, err := s.handleAMPCreatePlaylist(raw)
		return res, true, mapAMPError(err)
	case "ampRenamePlaylist":
		res, err := s.handleAMPRenamePlaylist(raw)
		return res, true, mapAMPError(err)
	case "ampDeletePlaylist":
		res, err := s.handleAMPDeletePlaylist(raw)
		return res, true, mapAMPError(err)
	case "ampAddToPlaylist":
		res, err := s.handleAMPAddToPlaylist(raw)
		return res, true, mapAMPError(err)
	case "ampRemoveFromPlaylist":
		res, err := s.handleAMPRemoveFromPlaylist(raw)
		return res, true, mapAMPError(err)
	case "ampReorderPlaylist":
		res, err := s.handleAMPReorderPlaylist(raw)
		return res, true, mapAMPError(err)
	default:
		return nil, false, nil
	}
}

func (s *remoteServer) handleAMPStorefront(raw json.RawMessage) (any, error) {
	var p ampCommonParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	mut := s.resolveMUT(p.MediaUserToken)
	if mut == "" {
		return map[string]any{"id": "us", "defaultLanguageTag": "en-US"}, nil
	}
	info, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (ampapi.AccountStorefrontInfo, error) {
		return s.sharedAMPClient().AccountStorefrontInfo(s.ctx, tok)
	})
	if err != nil {
		return nil, err
	}
	if ampapi.ValidStorefront(info.ID) {
		s.cfgMu.Lock()
		s.storefront = info.ID
		s.cfgMu.Unlock()
	}
	return map[string]any{
		"id":                 info.ID,
		"defaultLanguageTag": info.DefaultLanguageTag,
	}, nil
}

func (s *remoteServer) handleAMPProfile(raw json.RawMessage) (any, error) {
	var p ampCommonParams
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if s.resolveMUT(p.MediaUserToken) == "" {
		return nil, library.ErrMediaUserTokenRequired
	}
	profile, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (ampapi.UserProfile, error) {
		return s.sharedAMPClient().UserProfile(s.ctx, tok)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"id":                 profile.ID,
		"socialId":           profile.SocialID,
		"name":               profile.Name,
		"handle":             profile.Handle,
		"avatarUrl":          profile.AvatarURL,
		"subscriptionActive": profile.SubscriptionActive,
	}, nil
}

func (s *remoteServer) handleAMPParseURL(raw json.RawMessage) (any, error) {
	var p struct {
		URL  string `json:"url"`
		Mode string `json:"mode,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	parsed, err := ampapi.ParseURL(p.URL, p.Mode)
	if err != nil {
		return map[string]any{"matched": false}, nil
	}
	return map[string]any{
		"matched":    true,
		"raw":        parsed.Raw,
		"storefront": parsed.Storefront,
		"type":       string(parsed.Type),
		"id":         parsed.ID,
		"trackId":    parsed.TrackID,
	}, nil
}

func (s *remoteServer) handleAMPLyrics(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		ID        string `json:"id"`
		Script    string `json:"script,omitempty"`
		PlainOnly bool   `json:"plainOnly,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if !ampapi.IsCatalogID(strings.TrimSpace(p.ID)) {
		return map[string]any{"lines": []ampLyricLineDTO{}}, nil
	}
	mut := s.resolveMUT(p.MediaUserToken)
	if mut == "" {
		return map[string]any{"lines": []ampLyricLineDTO{}}, nil
	}
	sf, err := s.resolveStorefront(s.ctx, p.Storefront, mut)
	if err != nil {
		return nil, err
	}
	lang := s.resolveLanguage(p.Language)
	if lang == "" {
		lang = "en-US"
	}
	script := strings.TrimSpace(p.Script)
	if script == "" {
		script = ampapi.DefaultLyricsScript
	}
	ttml, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (string, error) {
		return s.sharedAMPClient().SongLyrics(s.ctx, tok, sf, strings.TrimSpace(p.ID), ampapi.LyricsOptions{
			Language:  lang,
			Script:    script,
			PlainOnly: p.PlainOnly,
		})
	})
	if err != nil {
		if errors.Is(err, ampapi.ErrNoLyrics) || ampapi.IsNotFound(err) {
			return map[string]any{"lines": []ampLyricLineDTO{}}, nil
		}
		return nil, err
	}
	doc, err := lyrics.ParseTTML(ttml)
	if err != nil || doc == nil || doc.PlainText {
		return map[string]any{"lines": []ampLyricLineDTO{}}, nil
	}
	resolved := lyrics.ResolveLines(doc, lang)
	if len(resolved) == 0 || lyrics.IsStill(resolved) {
		return map[string]any{"lines": []ampLyricLineDTO{}}, nil
	}
	lines := make([]ampLyricLineDTO, 0, len(resolved))
	for _, rl := range resolved {
		line := ampLyricLineDTO{
			Start:       rl.At.Milliseconds(),
			End:         rl.End.Milliseconds(),
			Text:        rl.Text,
			Translation: rl.Translation,
		}
		if rl.Sung && len(rl.Words) > 0 {
			line.Words = make([]ampLyricWordDTO, len(rl.Words))
			for i, w := range rl.Words {
				line.Words[i] = ampLyricWordDTO{
					Start: w.Start.Milliseconds(),
					End:   w.End.Milliseconds(),
					Text:  w.Text,
				}
			}
		}
		lines = append(lines, line)
	}
	return map[string]any{
		"timing": string(doc.Timing),
		"lines":  lines,
	}, nil
}

func (s *remoteServer) handleAMPSearch(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		Term          string   `json:"term"`
		Kind          string   `json:"kind,omitempty"`
		Types         []string `json:"types,omitempty"`
		Limit         int      `json:"limit,omitempty"`
		Offset        int      `json:"offset,omitempty"`
		ServerBubbles bool     `json:"serverBubbles,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	mut := s.resolveMUT(p.MediaUserToken)
	sf, err := s.resolveStorefront(s.ctx, p.Storefront, mut)
	if err != nil {
		return nil, err
	}
	types := p.Types
	if len(types) == 0 && p.Kind != "" {
		switch p.Kind {
		case "tracks", "songs":
			types = []string{"songs"}
		case "albums":
			types = []string{"albums"}
		case "artists":
			types = []string{"artists"}
		case "playlists":
			types = []string{"playlists"}
		}
	}
	res, err := s.musicData(sf, mut, p.MediaUserToken).Catalog().Search(s.ctx, p.Term, browse.SearchOptions{
		Types:         types,
		Limit:         p.Limit,
		Offset:        p.Offset,
		Language:      s.resolveLanguage(p.Language),
		ServerBubbles: p.ServerBubbles,
	})
	if err != nil {
		return nil, err
	}
	var (
		tracks    []ampTrackDTO
		albums    []ampAlbumDTO
		artists   []ampArtistDTO
		playlists []ampPlaylistDTO
		more      bool
	)
	groups := make([]map[string]any, 0, len(res.Groups))
	for _, g := range res.Groups {
		sec := s.browseSectionToDTOIn(sf, browse.Section{ID: g.Key, Title: g.Name, Style: g.Style, Items: g.Items})
		tracks = append(tracks, sec.Tracks...)
		albums = append(albums, sec.Albums...)
		artists = append(artists, sec.Artists...)
		playlists = append(playlists, sec.Playlists...)
		if g.Next != "" {
			more = true
		}
		groups = append(groups, map[string]any{
			"key":        g.Key,
			"name":       g.Name,
			"style":      string(g.Style),
			"next":       g.Next,
			"nextOffset": g.NextOffset,
			"tracks":     sec.Tracks,
			"albums":     sec.Albums,
			"artists":    sec.Artists,
			"playlists":  sec.Playlists,
		})
	}
	return map[string]any{
		"term":       res.Term,
		"groups":     groups,
		"tracks":     tracks,
		"albums":     albums,
		"artists":    artists,
		"playlists":  playlists,
		"more":       more,
		"nextOffset": res.NextOffset,
	}, nil
}

func (s *remoteServer) handleAMPSuggest(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		Term  string `json:"term"`
		Limit int    `json:"limit,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	mut := s.resolveMUT(p.MediaUserToken)
	sf, err := s.resolveStorefront(s.ctx, p.Storefront, mut)
	if err != nil {
		return nil, err
	}
	suggestions, err := browse.New(s.sharedAMPClient()).SearchSuggestions(s.ctx, sf, p.Term, browse.SearchOptions{
		Limit:          p.Limit,
		Language:       s.resolveLanguage(p.Language),
		MediaUserToken: mut,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"suggestions": suggestions}, nil
}

func (s *remoteServer) handleAMPCharts(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		Genre string `json:"genre,omitempty"`
		Limit int    `json:"limit,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	mut := s.resolveMUT(p.MediaUserToken)
	sf, err := s.resolveStorefront(s.ctx, p.Storefront, mut)
	if err != nil {
		return nil, err
	}
	page, err := s.musicData(sf, mut, p.MediaUserToken).Catalog().Charts(s.ctx, browse.ChartsOptions{
		Genre:    p.Genre,
		Limit:    p.Limit,
		Language: s.resolveLanguage(p.Language),
	})
	if err != nil {
		return nil, err
	}
	sections := make([]ampSectionDTO, 0, len(page.Sections))
	for _, sec := range page.Sections {
		sections = append(sections, s.browseSectionToDTOIn(sf, sec))
	}
	return map[string]any{
		"title":      page.Title,
		"storefront": sf,
		"sections":   sections,
	}, nil
}

func (s *remoteServer) handleAMPRecommendations(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		Timezone string `json:"timezone,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	data := s.personalData(p.ampCommonParams)
	page, err := data.Home(s.ctx, browse.ListenNowOptions{
		Timezone: p.Timezone,
		Language: s.resolveLanguage(p.Language),
	})
	if err != nil {
		return nil, err
	}
	sections := make([]ampSectionDTO, 0, len(page.Sections))
	for _, sec := range page.Sections {
		sections = append(sections, s.browseSectionToDTOIn(p.Storefront, sec))
	}
	return map[string]any{
		"title":    page.Title,
		"sections": sections,
	}, nil
}

func (s *remoteServer) handleAMPBrowseHome(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		Timezone    string `json:"timezone,omitempty"`
		ChartLimit  int    `json:"chartLimit,omitempty"`
		RecentLimit int    `json:"recentLimit,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	mut := s.resolveMUT(p.MediaUserToken)
	sf, err := s.resolveStorefront(s.ctx, p.Storefront, mut)
	if err != nil {
		return nil, err
	}
	lang := s.resolveLanguage(p.Language)
	chartLimit := p.ChartLimit
	if chartLimit <= 0 {
		chartLimit = 30
	}
	recentLimit := p.RecentLimit
	if recentLimit <= 0 {
		recentLimit = 30
	}

	amp := s.sharedAMPClient()
	b := browse.New(amp)
	l := library.New(amp)

	var (
		wg            sync.WaitGroup
		chartSections []ampSectionDTO
		recSections   []ampSectionDTO
		recentTracks  []ampTrackDTO
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		if page, err := b.Charts(s.ctx, sf, browse.ChartsOptions{
			Limit:          chartLimit,
			Language:       lang,
			MediaUserToken: mut,
		}); err == nil && page != nil {
			chartSections = make([]ampSectionDTO, 0, len(page.Sections))
			for _, sec := range page.Sections {
				chartSections = append(chartSections, s.browseSectionToDTOIn(sf, sec))
			}
		}
	}()
	if mut != "" {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if page, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (*browse.Page, error) {
				return b.ListenNow(s.ctx, tok, browse.ListenNowOptions{
					Timezone: p.Timezone,
					Language: lang,
				})
			}); err == nil && page != nil {
				recSections = make([]ampSectionDTO, 0, len(page.Sections))
				for _, sec := range page.Sections {
					recSections = append(recSections, s.browseSectionToDTOIn(sf, sec))
				}
			}
		}()
		go func() {
			defer wg.Done()
			if tracks, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) ([]ampapi.Song, error) {
				return l.RecentPlayedTracks(s.ctx, tok, recentLimit)
			}); err == nil {
				recentTracks = make([]ampTrackDTO, 0, len(tracks))
				for _, tr := range tracks {
					recentTracks = append(recentTracks, s.songToDTOIn(sf, tr))
				}
			}
		}()
	}
	wg.Wait()

	return map[string]any{
		"storefront":      sf,
		"charts":          chartSections,
		"recommendations": recSections,
		"recent":          recentTracks,
	}, nil
}

func (s *remoteServer) handleAMPAlbum(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		ID string `json:"id"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	if id == "" {
		return nil, &rpcError{Code: "unavailable", Message: "Apple Music doesn't have this"}
	}
	mut := s.resolveMUT(p.MediaUserToken)
	if strings.HasPrefix(id, "l.") && mut == "" {
		return nil, library.ErrMediaUserTokenRequired
	}
	sf, err := s.resolveStorefront(s.ctx, p.Storefront, mut)
	if err != nil {
		return nil, err
	}
	lang := s.resolveLanguage(p.Language)
	page, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (*browse.RichAlbumPage, error) {
		return browse.New(s.sharedAMPClient()).RichAlbum(s.ctx, sf, id, browse.DetailOptions{
			Language:       lang,
			MediaUserToken: tok,
		})
	})
	if err != nil {
		return nil, err
	}
	alb := browseItemToAlbumDTO(page.Album)
	if strings.HasPrefix(id, "l.") {
		alb.ID = id
		alb.LibraryID = id
		alb.Saved = true
	}
	if alb.Released == "" {
		alb.Released = page.ReleaseDate
	}
	tracks := make([]ampTrackDTO, 0, len(page.Tracks))
	for _, tr := range page.Tracks {
		tracks = append(tracks, s.browseItemToTrackDTOIn(sf, tr))
	}
	return map[string]any{
		"album":  alb,
		"tracks": tracks,
	}, nil
}

func parseArtistOfID(id string) (resType, ofID, name string, ok bool) {
	if !strings.HasPrefix(id, "of:") {
		return "", "", "", false
	}
	rest := strings.TrimPrefix(id, "of:")
	resType, rest, found := strings.Cut(rest, ":")
	if !found || (resType != "songs" && resType != "albums") {
		return "", "", "", false
	}
	ofID, name, found = strings.Cut(rest, ":")
	if !found || !ampapi.IsCatalogID(ofID) {
		return "", "", "", false
	}
	return resType, ofID, name, true
}

func (s *remoteServer) resolveArtistID(ctx context.Context, sf, id, mut, lang string) (string, error) {
	amp := s.sharedAMPClient()
	if resType, ofID, name, ok := parseArtistOfID(id); ok {
		var doc ampapi.Document
		err := amp.DoJSON(ctx, ampapi.RequestOptions{
			Method:                 http.MethodGet,
			PathOrURL:              fmt.Sprintf("/v1/catalog/%s/%s/%s/artists", sf, resType, ofID),
			Query:                  url.Values{"limit": {"10"}},
			MediaUserToken:         mut,
			AllowAnonymousFallback: mut != "",
		}, &doc)
		if err == nil {
			if found := browse.MatchArtistByName(doc.All(doc.Data), name); found != nil && found.ID != "" {
				return found.ID, nil
			}
		}
		id = "name:" + name
	}
	if strings.HasPrefix(id, "name:") {
		name := strings.TrimPrefix(id, "name:")
		q := url.Values{
			"term":  {name},
			"types": {"artists"},
			"limit": {"10"},
		}
		if lang != "" {
			q.Set("l", lang)
		}
		var resp struct {
			Results struct {
				Artists struct {
					Data []*ampapi.Resource `json:"data"`
				} `json:"artists"`
			} `json:"results"`
		}
		err := amp.DoJSON(ctx, ampapi.RequestOptions{
			Method:                 http.MethodGet,
			PathOrURL:              fmt.Sprintf("/v1/catalog/%s/search", sf),
			Query:                  q,
			MediaUserToken:         mut,
			AllowAnonymousFallback: mut != "",
		}, &resp)
		if err != nil {
			return "", err
		}
		found := browse.MatchArtistByName(resp.Results.Artists.Data, name)
		if found == nil || found.ID == "" {
			return "", &ampapi.RequestError{StatusCode: http.StatusNotFound, Path: "/v1/catalog/" + sf + "/search"}
		}
		return found.ID, nil
	}
	return id, nil
}

func (s *remoteServer) handleAMPArtist(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		ID string `json:"id"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	if id == "" {
		return nil, &rpcError{Code: "unavailable", Message: "Apple Music doesn't have this"}
	}
	mut := s.resolveMUT(p.MediaUserToken)
	sf, err := s.resolveStorefront(s.ctx, p.Storefront, mut)
	if err != nil {
		return nil, err
	}
	lang := s.resolveLanguage(p.Language)
	artistID, err := s.resolveArtistID(s.ctx, sf, id, mut, lang)
	if err != nil {
		return nil, err
	}
	amp := s.sharedAMPClient()
	page, err := browse.New(amp).RichArtist(s.ctx, sf, artistID, browse.DetailOptions{
		Language:       lang,
		MediaUserToken: mut,
	})
	if err != nil {
		return nil, err
	}
	tracks := make([]ampTrackDTO, 0, len(page.TopSongs))
	for _, tr := range page.TopSongs {
		tracks = append(tracks, s.browseItemToTrackDTOIn(sf, tr))
	}
	albums := make([]ampAlbumDTO, 0, len(page.Albums))
	for _, al := range page.Albums {
		albums = append(albums, browseItemToAlbumDTO(al))
	}
	if len(albums) == 0 {
		if disc, derr := amp.ArtistDiscography(s.ctx, sf, artistID, ampapi.ArtistViewFullAlbums, ampapi.ArtistViewSingles); derr == nil {
			for _, col := range disc.AlbumsFor("all") {
				albums = append(albums, ampAlbumDTO{
					ID:         col.ID,
					CatalogID:  col.ID,
					Name:       col.Name,
					ArtistName: col.Artist,
					ArtistID:   col.ArtistID,
					ArtworkURL: col.ArtworkURL,
					Released:   col.ReleaseDate,
					TrackCount: col.TrackCount,
				})
			}
		}
	}
	return map[string]any{
		"artist": browseItemToArtistDTO(page.Artist),
		"tracks": tracks,
		"albums": albums,
	}, nil
}

func (s *remoteServer) handleAMPPlaylist(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		ID string `json:"id"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	if id == "" {
		return nil, &rpcError{Code: "unavailable", Message: "Apple Music doesn't have this"}
	}
	mut := s.resolveMUT(p.MediaUserToken)
	if strings.HasPrefix(id, "p.") && mut == "" {
		return nil, library.ErrMediaUserTokenRequired
	}
	sf, err := s.resolveStorefront(s.ctx, p.Storefront, mut)
	if err != nil {
		return nil, err
	}
	lang := s.resolveLanguage(p.Language)
	amp := s.sharedAMPClient()
	b := browse.New(amp)

	// A user-owned playlist referenced by its shared catalog ID (pl.u-...) is
	// opened as the user's editable library playlist so the UI offers editing
	// rather than unsaving (which would permanently delete it).
	if strings.HasPrefix(id, "pl.u-") && mut != "" {
		if st, serr := library.New(amp).ResourcePersonalState(s.ctx, sf, mut, "playlists", id); serr == nil && st.LibraryID != "" {
			if libPage, lerr := b.RichPlaylist(s.ctx, sf, st.LibraryID, browse.DetailOptions{
				Language:       lang,
				MediaUserToken: mut,
			}); lerr == nil && libPage != nil && libPage.CanEdit {
				return s.richPlaylistPageToDTO(sf, libPage, true), nil
			}
		}
	}

	page, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (*browse.RichPlaylistPage, error) {
		return b.RichPlaylist(s.ctx, sf, id, browse.DetailOptions{
			Language:       lang,
			MediaUserToken: tok,
		})
	})
	if err != nil {
		return nil, err
	}
	return s.richPlaylistPageToDTO(sf, page, strings.HasPrefix(id, "p.")), nil
}

func (s *remoteServer) richPlaylistPageToDTO(sf string, page *browse.RichPlaylistPage, isLibrary bool) map[string]any {
	tracks := make([]ampTrackDTO, 0, len(page.Tracks))
	for _, tr := range page.Tracks {
		tracks = append(tracks, s.browseItemToTrackDTOIn(sf, tr))
	}
	pl := ampPlaylistDTO{
		ID:          page.Playlist.ID,
		CatalogID:   page.Playlist.CatalogID,
		VersionHash: page.VersionHash,
		Name:        page.Playlist.Title,
		ArtworkURL:  page.Playlist.ImageURL,
		Description: page.Description,
		Owner:       firstNonEmpty(page.CuratorName, page.Playlist.Subtitle),
		TrackCount:  len(tracks),
		Mine:        isLibrary && page.CanEdit,
		Saved:       (isLibrary && !page.CanEdit) || (!isLibrary && page.Playlist.InLibrary),
		CanEdit:     page.CanEdit,
		Tracks:      tracks,
	}
	return map[string]any{"playlist": pl}
}

func (s *remoteServer) handleAMPTrack(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		ID string `json:"id"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(p.ID)
	if id == "" {
		return nil, &rpcError{Code: "unavailable", Message: "Apple Music doesn't have this"}
	}
	mut := s.resolveMUT(p.MediaUserToken)
	sf, err := s.resolveStorefront(s.ctx, p.Storefront, mut)
	if err != nil {
		return nil, err
	}
	song, err := s.sharedAMPClient().Song(s.ctx, sf, id)
	if err != nil {
		return nil, err
	}
	return map[string]any{"track": s.songToDTOIn(sf, song)}, nil
}

func (s *remoteServer) handleAMPStations(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		Limit int `json:"limit,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	mut := s.resolveMUT(p.MediaUserToken)
	if mut == "" {
		return map[string]any{"personal": []ampStationDTO{}, "recent": []ampStationDTO{}, "stations": []ampStationDTO{}}, nil
	}
	sf, err := s.resolveStorefront(s.ctx, p.Storefront, mut)
	if err != nil {
		return nil, err
	}
	l := library.New(s.sharedAMPClient())
	limit := p.Limit
	if limit <= 0 {
		limit = 10
	}

	personalRaw, _ := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) ([]library.Station, error) {
		return l.PersonalStations(s.ctx, sf, tok)
	})
	recentRaw, _ := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) ([]library.Station, error) {
		return l.RecentRadioStations(s.ctx, tok, limit)
	})

	personal := make([]ampStationDTO, 0, len(personalRaw))
	seen := make(map[string]struct{}, len(personalRaw)+len(recentRaw))
	combined := make([]ampStationDTO, 0, len(personalRaw)+len(recentRaw))
	for _, st := range personalRaw {
		dto := libraryStationToDTO(st)
		personal = append(personal, dto)
		if _, dup := seen[dto.ID]; !dup {
			seen[dto.ID] = struct{}{}
			combined = append(combined, dto)
		}
	}
	recent := make([]ampStationDTO, 0, len(recentRaw))
	for _, st := range recentRaw {
		dto := libraryStationToDTO(st)
		recent = append(recent, dto)
		if !dto.IsLive {
			if _, dup := seen[dto.ID]; !dup {
				seen[dto.ID] = struct{}{}
				combined = append(combined, dto)
			}
		}
	}
	return map[string]any{
		"personal": personal,
		"recent":   recent,
		"stations": combined,
	}, nil
}

func (s *remoteServer) handleAMPStationNext(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		ID    string `json:"id"`
		Limit int    `json:"limit,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if s.resolveMUT(p.MediaUserToken) == "" {
		return nil, library.ErrMediaUserTokenRequired
	}
	limit := p.Limit
	if limit <= 0 {
		limit = 10
	}
	songs, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) ([]ampapi.Song, error) {
		return s.sharedAMPClient().StationNextTracks(s.ctx, strings.TrimSpace(p.ID), tok, limit)
	})
	if err != nil {
		return nil, err
	}
	tracks := make([]ampTrackDTO, 0, len(songs))
	for _, song := range songs {
		tracks = append(tracks, s.songToDTOIn(p.Storefront, song))
	}
	return map[string]any{"tracks": tracks}, nil
}

func (s *remoteServer) handleAMPLibraryAlbums(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		Offset        int    `json:"offset,omitempty"`
		Limit         int    `json:"limit,omitempty"`
		Sort          string `json:"sort,omitempty"`
		NewestFirst   bool   `json:"newestFirst,omitempty"`
		FavoritesOnly bool   `json:"favoritesOnly,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	opts := library.ItemsOptions{
		Sort:          p.Sort,
		NewestFirst:   p.NewestFirst,
		FavoritesOnly: p.FavoritesOnly,
		Offset:        p.Offset,
		Limit:         p.Limit,
		Language:      s.resolveLanguage(p.Language),
	}
	data := s.personalData(p.ampCommonParams)
	page, err := data.Library().Items(s.ctx, library.KindAlbums, opts)
	if err != nil {
		return nil, err
	}
	albums := make([]ampAlbumDTO, 0, len(page.Items))
	for _, it := range page.Items {
		albums = append(albums, libraryItemToAlbumDTO(it))
	}
	return map[string]any{
		"albums": albums,
		"total":  page.Total,
		"more":   page.HasMore,
		"next":   page.Next,
	}, nil
}

func (s *remoteServer) handleAMPLibrarySongs(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		PlaylistID    string `json:"playlistId,omitempty"`
		Offset        int    `json:"offset,omitempty"`
		Limit         int    `json:"limit,omitempty"`
		Sort          string `json:"sort,omitempty"`
		NewestFirst   bool   `json:"newestFirst,omitempty"`
		FavoritesOnly bool   `json:"favoritesOnly,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	data := s.personalData(p.ampCommonParams)
	var (
		page library.Page
		err  error
	)
	if pid := strings.TrimSpace(p.PlaylistID); pid != "" {
		page, err = data.Playlists().Tracks(s.ctx, pid, p.Offset, p.Limit)
	} else {
		opts := library.ItemsOptions{
			Sort:          p.Sort,
			NewestFirst:   p.NewestFirst,
			FavoritesOnly: p.FavoritesOnly,
			Offset:        p.Offset,
			Limit:         p.Limit,
			Language:      s.resolveLanguage(p.Language),
		}
		page, err = data.Library().Items(s.ctx, library.KindSongs, opts)
	}
	if err != nil && ampapi.IsNotFound(err) {
		return map[string]any{"tracks": []ampTrackDTO{}, "total": 0, "more": false, "next": ""}, nil
	}
	if err != nil {
		return nil, err
	}
	tracks := make([]ampTrackDTO, 0, len(page.Items))
	for _, it := range page.Items {
		if it.IsVideo {
			continue
		}
		tracks = append(tracks, libraryItemToTrackDTO(it))
	}
	return map[string]any{
		"tracks": tracks,
		"total":  page.Total,
		"more":   page.HasMore,
		"next":   page.Next,
	}, nil
}

func (s *remoteServer) handleAMPLibraryPlaylists(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		Offset int  `json:"offset,omitempty"`
		Limit  int  `json:"limit,omitempty"`
		All    bool `json:"all,omitempty"`
		Max    int  `json:"max,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	l := s.personalData(p.ampCommonParams).Library()
	lang := s.resolveLanguage(p.Language)
	limit := p.Limit
	if limit <= 0 {
		limit = 100
	}
	if !p.All {
		page, err := l.Items(s.ctx, library.KindPlaylists, library.ItemsOptions{
			Offset: p.Offset, Limit: limit, Language: lang,
		})
		if err != nil {
			return nil, err
		}
		out := make([]ampPlaylistDTO, 0, len(page.Items))
		for _, it := range page.Items {
			out = append(out, libraryItemToPlaylistDTO(it))
		}
		return map[string]any{
			"playlists": out,
			"total":     page.Total,
			"more":      page.HasMore,
			"next":      page.Next,
		}, nil
	}

	maxItems := p.Max
	if maxItems <= 0 {
		maxItems = 500
	}
	var all []ampPlaylistDTO
	offset := p.Offset
	total := 0
	for len(all) < maxItems {
		page, err := l.Items(s.ctx, library.KindPlaylists, library.ItemsOptions{
			Offset: offset, Limit: limit, Language: lang,
		})
		if err != nil {
			return nil, err
		}
		if page.Total > 0 {
			total = page.Total
		}
		for _, it := range page.Items {
			all = append(all, libraryItemToPlaylistDTO(it))
			if len(all) >= maxItems {
				break
			}
		}
		if !page.HasMore || len(page.Items) == 0 {
			break
		}
		offset += len(page.Items)
	}
	return map[string]any{
		"playlists": all,
		"total":     max(total, len(all)),
		"more":      false,
		"next":      "",
	}, nil
}

func (s *remoteServer) handleAMPRecentlyAdded(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		Offset int  `json:"offset,omitempty"`
		Limit  int  `json:"limit,omitempty"`
		All    bool `json:"all,omitempty"`
		Max    int  `json:"max,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if s.resolveMUT(p.MediaUserToken) == "" {
		return nil, library.ErrMediaUserTokenRequired
	}
	l := library.New(s.sharedAMPClient())
	limit := p.Limit
	if limit <= 0 {
		limit = 25
	}
	maxItems := p.Max
	if maxItems <= 0 {
		maxItems = 100
	}

	var (
		albums    []ampAlbumDTO
		playlists []ampPlaylistDTO
		total     int
		hasMore   bool
		next      string
		count     int
	)
	offset := p.Offset
	for {
		page, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (library.Page, error) {
			return l.RecentlyAdded(s.ctx, tok, offset, limit)
		})
		if err != nil {
			return nil, err
		}
		if page.Total > 0 {
			total = page.Total
		}
		hasMore = page.HasMore
		next = page.Next
		for _, it := range page.Items {
			count++
			switch {
			case strings.HasSuffix(it.Type, "albums"):
				albums = append(albums, libraryItemToAlbumDTO(it))
			case strings.HasSuffix(it.Type, "playlists"):
				playlists = append(playlists, libraryItemToPlaylistDTO(it))
			}
		}
		if !p.All || !page.HasMore || len(page.Items) == 0 || count >= maxItems {
			break
		}
		offset += len(page.Items)
	}
	return map[string]any{
		"albums":    albums,
		"playlists": playlists,
		"total":     total,
		"more":      hasMore && !p.All,
		"next":      next,
	}, nil
}

func (s *remoteServer) handleAMPRecentPlayedTracks(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		Limit int `json:"limit,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if s.resolveMUT(p.MediaUserToken) == "" {
		return nil, library.ErrMediaUserTokenRequired
	}
	songs, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) ([]ampapi.Song, error) {
		return library.New(s.sharedAMPClient()).RecentPlayedTracks(s.ctx, tok, p.Limit)
	})
	if err != nil {
		return nil, err
	}
	tracks := make([]ampTrackDTO, 0, len(songs))
	for _, song := range songs {
		tracks = append(tracks, s.songToDTOIn(p.Storefront, song))
	}
	return map[string]any{"tracks": tracks}, nil
}

func (s *remoteServer) handleAMPSongRatings(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		IDs []string `json:"ids"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if len(p.IDs) == 0 || s.resolveMUT(p.MediaUserToken) == "" {
		return map[string]any{"ratings": map[string]int{}}, nil
	}
	ratings, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (map[string]int, error) {
		return library.New(s.sharedAMPClient()).SongRatingsBatch(s.ctx, tok, p.IDs)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"ratings": ratings}, nil
}

func (s *remoteServer) handleAMPInLibrary(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		Kind string   `json:"kind"`
		ID   string   `json:"id,omitempty"`
		IDs  []string `json:"ids,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	mut := s.resolveMUT(p.MediaUserToken)
	if mut == "" {
		if len(p.IDs) > 0 {
			return map[string]any{"inLibrary": map[string]bool{}}, nil
		}
		return map[string]any{"inLibrary": false, "inFavorites": false, "libraryId": "", "libraryType": ""}, nil
	}
	sf, err := s.resolveStorefront(s.ctx, p.Storefront, mut)
	if err != nil {
		return nil, err
	}
	l := library.New(s.sharedAMPClient())
	if len(p.IDs) > 0 {
		res, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (map[string]bool, error) {
			return l.InLibraryBatch(s.ctx, sf, tok, p.Kind, p.IDs)
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"inLibrary": res}, nil
	}
	st, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (library.PersonalState, error) {
		return l.ResourcePersonalState(s.ctx, sf, tok, p.Kind, strings.TrimSpace(p.ID))
	})
	if err != nil {
		if ampapi.IsNotFound(err) {
			return map[string]any{"inLibrary": false, "inFavorites": false, "libraryId": "", "libraryType": ""}, nil
		}
		return nil, err
	}
	return map[string]any{
		"inLibrary":   st.InLibrary,
		"inFavorites": st.InFavorites,
		"libraryId":   st.LibraryID,
		"libraryType": st.LibraryType,
	}, nil
}

func (s *remoteServer) handleAMPAddToLibrary(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if s.resolveMUT(p.MediaUserToken) == "" {
		return nil, library.ErrMediaUserTokenRequired
	}
	libID, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (string, error) {
		return library.New(s.sharedAMPClient()).AddToLibrary(s.ctx, tok, p.Kind, p.ID)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "libraryId": libID}, nil
}

func (s *remoteServer) handleAMPRemoveLibraryAlbum(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		ID string `json:"id"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	mut := s.resolveMUT(p.MediaUserToken)
	if mut == "" {
		return nil, library.ErrMediaUserTokenRequired
	}
	libID := strings.TrimSpace(p.ID)
	l := library.New(s.sharedAMPClient())
	if !strings.HasPrefix(libID, "l.") {
		sf, err := s.resolveStorefront(s.ctx, p.Storefront, mut)
		if err != nil {
			return nil, err
		}
		st, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (library.PersonalState, error) {
			return l.ResourcePersonalState(s.ctx, sf, tok, "albums", libID)
		})
		if err != nil {
			if ampapi.IsNotFound(err) {
				return map[string]any{"ok": true}, nil
			}
			return nil, err
		}
		if st.LibraryID == "" {
			return map[string]any{"ok": true}, nil
		}
		libID = st.LibraryID
	}
	_, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (struct{}, error) {
		return struct{}{}, l.RemoveLibraryAlbum(s.ctx, tok, libID)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (s *remoteServer) handleAMPRemoveLibraryPlaylist(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		ID string `json:"id"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	mut := s.resolveMUT(p.MediaUserToken)
	if mut == "" {
		return nil, library.ErrMediaUserTokenRequired
	}
	libID := strings.TrimSpace(p.ID)
	l := library.New(s.sharedAMPClient())
	if !strings.HasPrefix(libID, "p.") {
		sf, err := s.resolveStorefront(s.ctx, p.Storefront, mut)
		if err != nil {
			return nil, err
		}
		st, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (library.PersonalState, error) {
			return l.ResourcePersonalState(s.ctx, sf, tok, "playlists", libID)
		})
		if err != nil {
			if ampapi.IsNotFound(err) {
				return map[string]any{"ok": true}, nil
			}
			return nil, err
		}
		if st.LibraryID == "" {
			return map[string]any{"ok": true}, nil
		}
		libID = st.LibraryID
	}
	_, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (struct{}, error) {
		return struct{}{}, l.RemoveLibraryPlaylist(s.ctx, tok, libID)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (s *remoteServer) handleAMPSetSongRating(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		ID           string `json:"id"`
		Value        int    `json:"value"`
		AddToLibrary bool   `json:"addToLibrary,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if s.resolveMUT(p.MediaUserToken) == "" {
		return nil, library.ErrMediaUserTokenRequired
	}
	if p.Value == 0 {
		p.Value = 1
	}
	libID, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (string, error) {
		return library.New(s.sharedAMPClient()).SetSongRating(s.ctx, tok, strings.TrimSpace(p.ID), p.Value, p.AddToLibrary)
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "libraryId": libID}, nil
}

func (s *remoteServer) handleAMPRemoveSongRating(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		ID string `json:"id"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if s.resolveMUT(p.MediaUserToken) == "" {
		return nil, library.ErrMediaUserTokenRequired
	}
	_, err := withUserTokenRetry(s.ctx, s, p.MediaUserToken, func(tok string) (struct{}, error) {
		return struct{}{}, library.New(s.sharedAMPClient()).RemoveSongRating(s.ctx, tok, strings.TrimSpace(p.ID))
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (s *remoteServer) handleAMPCreatePlaylist(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	item, err := s.personalData(p.ampCommonParams).Playlists().Create(s.ctx, p.Name, p.Description)
	if err != nil {
		return nil, err
	}
	dto := libraryItemToPlaylistDTO(item)
	dto.Mine = true
	dto.Saved = false
	dto.Tracks = []ampTrackDTO{}
	return map[string]any{"playlist": dto}, nil
}

func (s *remoteServer) handleAMPRenamePlaylist(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	err := s.personalData(p.ampCommonParams).Playlists().Rename(s.ctx, p.ID, p.Name)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (s *remoteServer) handleAMPDeletePlaylist(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		ID string `json:"id"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	err := s.personalData(p.ampCommonParams).Playlists().Delete(s.ctx, p.ID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func playlistSongs(ids []string) []amsdk.Song {
	songs := make([]amsdk.Song, len(ids))
	for i, id := range ids {
		songs[i] = amsdk.SongFromID(id)
	}
	return songs
}

func (s *remoteServer) handleAMPAddToPlaylist(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		ID       string   `json:"id"`
		TrackIDs []string `json:"trackIds"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	err := s.personalData(p.ampCommonParams).Playlists().Add(s.ctx, p.ID, playlistSongs(p.TrackIDs)...)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (s *remoteServer) handleAMPRemoveFromPlaylist(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		ID       string   `json:"id"`
		TrackIDs []string `json:"trackIds"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	err := s.personalData(p.ampCommonParams).Playlists().Remove(s.ctx, p.ID, playlistSongs(p.TrackIDs)...)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (s *remoteServer) handleAMPReorderPlaylist(raw json.RawMessage) (any, error) {
	var p struct {
		ampCommonParams
		ID   string `json:"id"`
		From int    `json:"from"`
		To   int    `json:"to"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	err := s.personalData(p.ampCommonParams).Playlists().Move(s.ctx, p.ID, p.From, p.To)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func standInDevTokenProvider(appleStandIn string, s *remoteServer) ampapi.DeveloperTokenProvider {
	return func(_ context.Context, forceRefresh bool) (string, time.Time, error) {
		if forceRefresh {
			if appleStandIn != "" {
				return "standin-dev-token", time.Now().Add(24 * time.Hour), nil
			}
			return "", time.Time{}, nil
		}
		s.cfgMu.Lock()
		tok := s.devToken
		s.cfgMu.Unlock()
		if tok != "" {
			if exp, ok := ampapi.ParseJWTExpiry(tok); ok && exp.After(time.Now().Add(devTokenLeeway)) {
				return tok, exp, nil
			}
		}
		if appleStandIn != "" {
			return "standin-dev-token", time.Now().Add(24 * time.Hour), nil
		}
		return "", time.Time{}, nil
	}
}
