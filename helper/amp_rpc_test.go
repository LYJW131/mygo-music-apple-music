package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/ampapi/library"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
)

func testDevJWT() string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"exp":4000000000}`))
	return "e30." + payload + ".sig"
}

func TestAMPRPCAllEndpoints(t *testing.T) {
	var (
		mu             sync.Mutex
		deletedPaths   []string
		mutatedActions []string
		putOrderIDs    []string
	)
	recordMutation := func(s string) {
		mu.Lock()
		mutatedActions = append(mutatedActions, s)
		mu.Unlock()
	}

	const sampleTTML = `<tt xmlns="http://www.w3.org/ns/ttml" xmlns:itunes="http://music.apple.com/lyric-ttml-internal" xmlns:ttm="http://www.w3.org/ns/ttml#metadata" itunes:timing="Word"><head><metadata><iTunesMetadata><translations><translation type="subtitle" xml:lang="zh-Hans"><text for="L1">你好 世界</text></translation></translations></iTunesMetadata></metadata></head><body><div><p begin="1.5" end="3.000" itunes:key="L1"><span begin="1.5" end="2.0">Hello</span> <span begin="2.0" end="3.0">world</span><span ttm:role="x-bg"><span begin="2.5" end="2.9">(yeah)</span></span></p><p begin="1:02.25" end="1:04">Line &amp; two</p></div></body></tt>`

	appleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path
		q := r.URL.Query()
		switch {
		case p == "/v1/me/storefront":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id":         "jp",
					"attributes": map[string]any{"defaultLanguageTag": "ja"},
				}},
			})
		case p == "/v1/me/social-profile":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id": "soc.1",
					"attributes": map[string]any{
						"name":    "Tomori",
						"handle":  "tomori",
						"artwork": map[string]any{"url": "https://is1-ssl.mzstatic.com/avatar/{size}x{size}.jpg"},
					},
				}},
			})
		case p == "/v1/me/account":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{},
				"meta": map[string]any{"subscription": map[string]any{"active": true}},
			})
		case p == "/v1/catalog/jp/songs/1783644604/syllable-lyrics":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id":         "1783644604",
					"type":       "syllable-lyrics",
					"attributes": map[string]any{"ttmlLocalizations": sampleTTML},
				}},
			})
		case p == "/v1/catalog/jp/songs/40404/syllable-lyrics" || p == "/v1/catalog/jp/songs/40404/lyrics":
			http.NotFound(w, r)
		case p == "/v1/catalog/jp/search":
			if q.Get("types") == "artists" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": map[string]any{
						"artists": map[string]any{
							"data": []map[string]any{
								{"id": "1583908668", "type": "artists", "attributes": map[string]any{"name": "LISA"}},
								{"id": "573943518", "type": "artists", "attributes": map[string]any{"name": "LiSA"}},
							},
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": map[string]any{
					"songs": map[string]any{
						"next": "/v1/catalog/jp/search?offset=25",
						"data": []map[string]any{{
							"id":   "1783644604",
							"type": "songs",
							"attributes": map[string]any{
								"name":             "迷星叫",
								"artistName":       "MyGO!!!!!",
								"albumName":        "迷跡波",
								"durationInMillis": 210000,
								"playParams":       map[string]any{"id": "1783644604", "kind": "song"},
							},
						}},
					},
				},
			})
		case p == "/v1/catalog/jp/search/suggestions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": map[string]any{
					"suggestions": []map[string]any{
						{"displayTerm": "MyGO!!!!!"},
						{"searchTerm": "迷星叫"},
					},
				},
			})
		case p == "/v1/catalog/jp/charts":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": map[string]any{
					"songs": []map[string]any{{
						"chart": "most-played",
						"name":  "Top Songs",
						"data": []map[string]any{{
							"id":   "1001",
							"type": "songs",
							"attributes": map[string]any{
								"name":             "Chart Hit",
								"artistName":       "Artist",
								"durationInMillis": 180000,
								"playParams":       map[string]any{"id": "1001", "kind": "song"},
							},
						}},
					}},
					"albums": []map[string]any{{
						"chart": "most-played",
						"name":  "Top Albums",
						"data": []map[string]any{{
							"id":         "2001",
							"type":       "albums",
							"attributes": map[string]any{"name": "Hit Album", "artistName": "Artist"},
						}},
					}},
					"playlists": []map[string]any{{
						"chart": "most-played",
						"name":  "Top Playlists",
						"data": []map[string]any{{
							"id":         "pl.top1",
							"type":       "playlists",
							"attributes": map[string]any{"name": "Daily Top 100", "curatorName": "Apple Music"},
						}},
					}},
				},
			})
		case p == "/v1/me/recommendations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id":   "rec-1",
					"type": "personal-recommendation",
					"attributes": map[string]any{
						"title":   map[string]any{"stringForDisplay": "Top Picks"},
						"display": map[string]any{"kind": "MusicCoverShelf"},
					},
					"relationships": map[string]any{
						"contents": map[string]any{
							"data": []map[string]any{{
								"id":         "3001",
								"type":       "albums",
								"attributes": map[string]any{"name": "Picked Album", "artistName": "Band"},
							}},
						},
					},
				}},
			})
		case p == "/v1/catalog/jp/albums/2001":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id":   "2001",
					"type": "albums",
					"attributes": map[string]any{
						"name":        "Hit Album",
						"artistName":  "Artist",
						"releaseDate": "2024-01-01",
						"inLibrary":   true,
					},
					"relationships": map[string]any{
						"tracks": map[string]any{
							"data": []map[string]any{{
								"id":   "1001",
								"type": "songs",
								"attributes": map[string]any{
									"name":             "Track One",
									"artistName":       "Artist",
									"durationInMillis": 180000,
									"playParams":       map[string]any{"id": "1001", "kind": "song"},
								},
							}},
						},
					},
				}},
			})
		case p == "/v1/catalog/jp/songs/1783644604/artists":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "573943518", "type": "artists", "attributes": map[string]any{"name": "LiSA"}},
				},
			})
		case p == "/v1/catalog/jp/artists/573943518":
			if strings.Contains(q.Get("views"), "full-albums") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]any{{
						"id":         "573943518",
						"type":       "artists",
						"attributes": map[string]any{"name": "LiSA"},
						"views": map[string]any{
							"full-albums": map[string]any{
								"data": []map[string]any{{
									"id":         "9001",
									"type":       "albums",
									"attributes": map[string]any{"name": "LEO-NiNE", "artistName": "LiSA"},
								}},
							},
						},
					}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id":         "573943518",
					"type":       "artists",
					"attributes": map[string]any{"name": "LiSA"},
					"views": map[string]any{
						"top-songs": map[string]any{
							"data": []map[string]any{{
								"id":   "5001",
								"type": "songs",
								"attributes": map[string]any{
									"name":             "Gurenge",
									"artistName":       "LiSA",
									"durationInMillis": 236000,
									"playParams":       map[string]any{"id": "5001", "kind": "song"},
								},
							}},
						},
					},
				}},
			})
		case p == "/v1/catalog/jp/songs/1783644604":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id":   "1783644604",
					"type": "songs",
					"attributes": map[string]any{
						"name":             "迷星叫",
						"artistName":       "MyGO!!!!!",
						"albumName":        "迷跡波",
						"durationInMillis": 210000,
						"playParams":       map[string]any{"id": "1783644604", "kind": "song"},
					},
				}},
			})
		case p == "/v1/catalog/jp/playlists/pl.u-mine":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id":         "pl.u-mine",
					"type":       "playlists",
					"attributes": map[string]any{"name": "My Shared", "inLibrary": true},
					"relationships": map[string]any{
						"library": map[string]any{
							"data": []map[string]any{{"id": "p.mine", "type": "library-playlists"}},
						},
						"tracks": map[string]any{"data": []map[string]any{}},
					},
				}},
			})
		case p == "/v1/me/library/playlists/p.mine":
			switch r.Method {
			case http.MethodGet:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]any{{
						"id":         "p.mine",
						"type":       "library-playlists",
						"attributes": map[string]any{"name": "My Editable", "canEdit": true},
					}},
				})
			case http.MethodPatch:
				recordMutation("PATCH " + p)
				w.WriteHeader(http.StatusNoContent)
			case http.MethodDelete:
				mu.Lock()
				deletedPaths = append(deletedPaths, p)
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			}
		case p == "/v1/me/library/playlists/p.saved":
			switch r.Method {
			case http.MethodGet:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]any{{
						"id":         "p.saved",
						"type":       "library-playlists",
						"attributes": map[string]any{"name": "Saved Editorial", "canEdit": false},
					}},
				})
			case http.MethodDelete:
				mu.Lock()
				deletedPaths = append(deletedPaths, p)
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			}
		case p == "/v1/me/library/playlists/p.mine/tracks":
			switch r.Method {
			case http.MethodGet:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]any{
						{"id": "i.a", "type": "library-songs", "attributes": map[string]any{"name": "A", "playParams": map[string]any{"id": "i.a", "kind": "song", "catalogId": "100"}}},
						{"id": "i.v", "type": "library-music-videos", "attributes": map[string]any{"name": "Vid"}},
						{"id": "i.b", "type": "library-songs", "attributes": map[string]any{"name": "B", "playParams": map[string]any{"id": "i.b", "kind": "song", "catalogId": "200"}}},
					},
				})
			case http.MethodPost:
				recordMutation("POST " + p)
				w.WriteHeader(http.StatusNoContent)
			case http.MethodDelete:
				recordMutation("DELETE " + p + "?" + r.URL.RawQuery)
				w.WriteHeader(http.StatusNoContent)
			case http.MethodPut:
				var body struct {
					Data []struct {
						ID string `json:"id"`
					} `json:"data"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				putOrderIDs = nil
				for _, d := range body.Data {
					putOrderIDs = append(putOrderIDs, d.ID)
				}
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			}
		case p == "/v1/catalog/jp/stations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id":         "ra.personal",
					"type":       "stations",
					"attributes": map[string]any{"name": "Tomori's Station", "isLive": false},
				}},
			})
		case p == "/v1/me/recent/radio-stations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "ra.live", "type": "stations", "attributes": map[string]any{"name": "Apple Music 1", "isLive": true}},
					{"id": "ra.mix", "type": "stations", "attributes": map[string]any{"name": "Rock Mix", "isLive": false}},
				},
			})
		case p == "/v1/me/stations/next-tracks/ra.personal":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id":   "7001",
					"type": "songs",
					"attributes": map[string]any{
						"name":             "Radio Song",
						"artistName":       "DJ",
						"durationInMillis": 190000,
						"playParams":       map[string]any{"id": "7001", "kind": "song"},
					},
				}},
			})
		case p == "/v1/me/library/albums":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id":         "l.alb1",
					"type":       "library-albums",
					"attributes": map[string]any{"name": "Saved Alb", "artistName": "Band", "playParams": map[string]any{"catalogId": "2001"}},
				}},
			})
		case p == "/v1/me/library/albums/l.alb1/tracks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id":         "i.s1",
					"type":       "library-songs",
					"attributes": map[string]any{"name": "S1", "playParams": map[string]any{"id": "i.s1", "kind": "song", "catalogId": "1001"}},
				}},
			})
		case p == "/v1/me/library/albums/l.alb1" && r.Method == http.MethodDelete:
			mu.Lock()
			deletedPaths = append(deletedPaths, p)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case p == "/v1/me/library/songs/i.s1" && r.Method == http.MethodDelete:
			mu.Lock()
			deletedPaths = append(deletedPaths, p)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case p == "/v1/me/library/songs":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id":         "i.fav1",
					"type":       "library-songs",
					"attributes": map[string]any{"name": "Fav 1", "artistName": "A", "playParams": map[string]any{"id": "i.fav1", "kind": "song", "catalogId": "1001"}},
				}},
			})
		case p == "/v1/me/library/playlists" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "p.fav", "type": "library-playlists", "attributes": map[string]any{"name": "Favorite Songs", "canDelete": false, "hasCatalog": false}},
					{"id": "p.mine", "type": "library-playlists", "attributes": map[string]any{"name": "My Editable", "canEdit": true, "canDelete": true, "lastModifiedDate": "2026-01-01T00:00:00Z"}},
				},
			})
		case p == "/v1/me/library/playlists" && r.Method == http.MethodPost:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id":         "p.created",
					"type":       "library-playlists",
					"attributes": map[string]any{"name": "New List", "canEdit": true},
				}},
			})
		case p == "/v1/me/library/recently-added":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "l.alb1", "type": "library-albums", "attributes": map[string]any{"name": "Recent Alb", "artistName": "Band"}},
					{"id": "p.mine", "type": "library-playlists", "attributes": map[string]any{"name": "Recent PL", "canEdit": true}},
				},
			})
		case p == "/v1/me/recent/played/tracks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id":         "1001",
					"type":       "songs",
					"attributes": map[string]any{"name": "Recent Song", "artistName": "Band", "durationInMillis": 180000, "playParams": map[string]any{"id": "1001", "kind": "song"}},
				}},
			})
		case p == "/v1/me/ratings/songs" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "1001", "type": "ratings", "attributes": map[string]any{"value": 1}},
				},
			})
		case p == "/v1/me/ratings/songs/1001":
			recordMutation(r.Method + " " + p)
			w.WriteHeader(http.StatusOK)
		case p == "/v1/catalog/jp" && q.Get("ids[songs]") != "":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "1001", "type": "songs", "attributes": map[string]any{"inLibrary": true}},
				},
			})
		case p == "/v1/me/library" && r.Method == http.MethodPost:
			recordMutation("POST " + p + "?" + r.URL.RawQuery)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{"id": "l.added", "type": "library-albums"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer appleSrv.Close()

	h := newRPCTestHarness(t)
	h.srv.ampCustomize = func(cfg *ampapi.Config) {
		cfg.APIBase = appleSrv.URL
		cfg.AllowInsecureHTTP = true
		cfg.Gate = ampapi.NewRequestGate(16, 1000, 1000)
	}

	cfgRes := h.call("configure", map[string]any{
		"dataDir":   t.TempDir(),
		"userToken": "test-mut-token-123456",
		"devToken":  testDevJWT(),
		"language":  "zh-Hans-CN",
	})
	if !cfgRes.OK {
		t.Fatalf("configure failed: %+v", cfgRes.Error)
	}

	// 1. ampStorefront & ampProfile & ampParseURL
	sfRes := h.call("ampStorefront", nil)
	if !sfRes.OK || mustMap(t, sfRes.Result)["id"] != "jp" {
		t.Fatalf("ampStorefront: %+v", sfRes)
	}
	profRes := h.call("ampProfile", nil)
	if !profRes.OK || mustMap(t, profRes.Result)["name"] != "Tomori" || mustMap(t, profRes.Result)["subscriptionActive"] != true {
		t.Fatalf("ampProfile: %+v", profRes)
	}
	urlRes := h.call("ampParseURL", map[string]any{"url": "https://music.apple.com/jp/album/x/1783644603?i=1783644604", "mode": "album"})
	um := mustMap(t, urlRes.Result)
	if !urlRes.OK || um["matched"] != true || um["type"] != "album" || um["id"] != "1783644603" || um["trackId"] != "1783644604" {
		t.Fatalf("ampParseURL: %+v", urlRes)
	}
	nonURL := h.call("ampParseURL", map[string]any{"url": "MyGO!!!!!"})
	if !nonURL.OK || mustMap(t, nonURL.Result)["matched"] != false {
		t.Fatalf("ampParseURL non-url: %+v", nonURL)
	}

	// 2. ampLyrics (word-timed TTML + translation + missing song)
	lyRes := h.call("ampLyrics", map[string]any{"id": "1783644604", "language": "zh-Hans-CN"})
	if !lyRes.OK {
		t.Fatalf("ampLyrics failed: %+v", lyRes.Error)
	}
	lines := mustMap(t, lyRes.Result)["lines"].([]any)
	if len(lines) != 2 {
		t.Fatalf("ampLyrics lines = %d, want 2", len(lines))
	}
	l0 := mustMap(t, lines[0])
	if l0["start"].(float64) != 1500 || l0["end"].(float64) != 3000 || l0["translation"] != "你好 世界" {
		t.Fatalf("ampLyrics line 0 = %+v", l0)
	}
	if len(l0["words"].([]any)) != 2 {
		t.Fatalf("ampLyrics line 0 words = %+v", l0["words"])
	}
	noLyRes := h.call("ampLyrics", map[string]any{"id": "40404"})
	if !noLyRes.OK || len(mustMap(t, noLyRes.Result)["lines"].([]any)) != 0 {
		t.Fatalf("ampLyrics missing song = %+v", noLyRes)
	}

	// 3. Search, suggest, charts, recommendations, browseHome
	searchRes := h.call("ampSearch", map[string]any{"term": "MyGO", "kind": "tracks"})
	if !searchRes.OK || mustMap(t, searchRes.Result)["more"] != true || len(mustMap(t, searchRes.Result)["tracks"].([]any)) != 1 {
		t.Fatalf("ampSearch: %+v", searchRes)
	}
	sugRes := h.call("ampSuggest", map[string]any{"term": "MyG"})
	if !sugRes.OK || len(mustMap(t, sugRes.Result)["suggestions"].([]any)) != 2 {
		t.Fatalf("ampSuggest: %+v", sugRes)
	}
	chRes := h.call("ampCharts", map[string]any{"limit": 30})
	if !chRes.OK || len(mustMap(t, chRes.Result)["sections"].([]any)) < 3 {
		t.Fatalf("ampCharts: %+v", chRes)
	}
	recRes := h.call("ampRecommendations", nil)
	if !recRes.OK || len(mustMap(t, recRes.Result)["sections"].([]any)) != 1 {
		t.Fatalf("ampRecommendations: %+v", recRes)
	}
	homeRes := h.call("ampBrowseHome", nil)
	if !homeRes.OK || len(mustMap(t, homeRes.Result)["recent"].([]any)) != 1 {
		t.Fatalf("ampBrowseHome: %+v", homeRes)
	}

	// 4. Album, Artist (by name: and of:songs:), Playlist (pl.u- editable upgrade), Track
	albRes := h.call("ampAlbum", map[string]any{"id": "2001"})
	if !albRes.OK || len(mustMap(t, albRes.Result)["tracks"].([]any)) != 1 {
		t.Fatalf("ampAlbum: %+v", albRes)
	}
	artByName := h.call("ampArtist", map[string]any{"id": "name:LiSA"})
	if !artByName.OK || mustMap(t, mustMap(t, artByName.Result)["artist"])["id"] != "573943518" {
		t.Fatalf("ampArtist name:LiSA: %+v", artByName)
	}
	if len(mustMap(t, artByName.Result)["albums"].([]any)) != 1 {
		t.Fatalf("ampArtist discography fallback albums = %+v", artByName.Result)
	}
	artOfSong := h.call("ampArtist", map[string]any{"id": "of:songs:1783644604:LiSA"})
	if !artOfSong.OK || mustMap(t, mustMap(t, artOfSong.Result)["artist"])["id"] != "573943518" {
		t.Fatalf("ampArtist of:songs: %+v", artOfSong)
	}
	plRes := h.call("ampPlaylist", map[string]any{"id": "pl.u-mine"})
	plObj := mustMap(t, mustMap(t, plRes.Result)["playlist"])
	if !plRes.OK || plObj["id"] != "p.mine" || plObj["mine"] != true {
		t.Fatalf("ampPlaylist editable pl.u- upgrade: %+v", plRes)
	}
	trRes := h.call("ampTrack", map[string]any{"id": "1783644604"})
	if !trRes.OK || mustMap(t, mustMap(t, trRes.Result)["track"])["name"] != "迷星叫" {
		t.Fatalf("ampTrack: %+v", trRes)
	}

	// 5. Stations & StationNext
	stRes := h.call("ampStations", nil)
	if !stRes.OK || len(mustMap(t, stRes.Result)["stations"].([]any)) != 2 {
		t.Fatalf("ampStations (should exclude live): %+v", stRes)
	}
	stNext := h.call("ampStationNext", map[string]any{"id": "ra.personal"})
	if !stNext.OK || len(mustMap(t, stNext.Result)["tracks"].([]any)) != 1 {
		t.Fatalf("ampStationNext: %+v", stNext)
	}

	// 6. Library reads
	if r := h.call("ampLibraryAlbums", nil); !r.OK || len(mustMap(t, r.Result)["albums"].([]any)) != 1 {
		t.Fatalf("ampLibraryAlbums: %+v", r)
	}
	if r := h.call("ampLibrarySongs", nil); !r.OK || len(mustMap(t, r.Result)["tracks"].([]any)) != 1 {
		t.Fatalf("ampLibrarySongs: %+v", r)
	}
	plList := h.call("ampLibraryPlaylists", map[string]any{"all": true})
	if !plList.OK || len(mustMap(t, plList.Result)["playlists"].([]any)) != 2 {
		t.Fatalf("ampLibraryPlaylists: %+v", plList)
	}
	if r := h.call("ampRecentlyAdded", map[string]any{"all": true}); !r.OK || len(mustMap(t, r.Result)["albums"].([]any)) != 1 {
		t.Fatalf("ampRecentlyAdded: %+v", r)
	}
	if r := h.call("ampRecentPlayedTracks", nil); !r.OK || len(mustMap(t, r.Result)["tracks"].([]any)) != 1 {
		t.Fatalf("ampRecentPlayedTracks: %+v", r)
	}

	// 7. Ratings, InLibrary, Add/Remove library
	ratRes := h.call("ampSongRatings", map[string]any{"ids": []string{"1001", "1002"}})
	ratMap := mustMap(t, mustMap(t, ratRes.Result)["ratings"])
	if !ratRes.OK || ratMap["1001"].(float64) != 1 || ratMap["1002"].(float64) != 0 {
		t.Fatalf("ampSongRatings: %+v", ratRes)
	}
	inLibRes := h.call("ampInLibrary", map[string]any{"kind": "songs", "ids": []string{"1001", "1002"}})
	inLibMap := mustMap(t, mustMap(t, inLibRes.Result)["inLibrary"])
	if !inLibRes.OK || inLibMap["1001"] != true || inLibMap["1002"] != false {
		t.Fatalf("ampInLibrary batch: %+v", inLibRes)
	}
	if r := h.call("ampAddToLibrary", map[string]any{"kind": "albums", "id": "2001"}); !r.OK || mustMap(t, r.Result)["libraryId"] != "l.added" {
		t.Fatalf("ampAddToLibrary: %+v", r)
	}
	if r := h.call("ampSetSongRating", map[string]any{"id": "1001", "value": 1, "addToLibrary": true}); !r.OK {
		t.Fatalf("ampSetSongRating: %+v", r)
	}
	if r := h.call("ampRemoveSongRating", map[string]any{"id": "1001"}); !r.OK {
		t.Fatalf("ampRemoveSongRating: %+v", r)
	}
	if r := h.call("ampRemoveLibraryAlbum", map[string]any{"id": "l.alb1"}); !r.OK {
		t.Fatalf("ampRemoveLibraryAlbum: %+v", r)
	}
	// Editable playlist cannot be removed via ampRemoveLibraryPlaylist (returns unsupported).
	if r := h.call("ampRemoveLibraryPlaylist", map[string]any{"id": "p.mine"}); r.OK || r.Error == nil || r.Error.Code != "unsupported" {
		t.Fatalf("ampRemoveLibraryPlaylist editable expected unsupported, got %+v", r)
	}
	if r := h.call("ampRemoveLibraryPlaylist", map[string]any{"id": "p.saved"}); !r.OK {
		t.Fatalf("ampRemoveLibraryPlaylist saved: %+v", r)
	}

	// 8. Playlist CRUD
	if r := h.call("ampCreatePlaylist", map[string]any{"name": "New List"}); !r.OK || mustMap(t, mustMap(t, r.Result)["playlist"])["id"] != "p.created" {
		t.Fatalf("ampCreatePlaylist: %+v", r)
	}
	if r := h.call("ampRenamePlaylist", map[string]any{"id": "p.mine", "name": "Renamed"}); !r.OK {
		t.Fatalf("ampRenamePlaylist: %+v", r)
	}
	if r := h.call("ampAddToPlaylist", map[string]any{"id": "p.mine", "trackIds": []string{"1001", "i.up"}}); !r.OK {
		t.Fatalf("ampAddToPlaylist: %+v", r)
	}
	if r := h.call("ampReorderPlaylist", map[string]any{"id": "p.mine", "from": 1, "to": 0}); !r.OK {
		t.Fatalf("ampReorderPlaylist: %+v", r)
	}
	mu.Lock()
	gotOrder := append([]string(nil), putOrderIDs...)
	mu.Unlock()
	if strings.Join(gotOrder, ",") != "i.b,i.v,i.a" {
		t.Fatalf("ampReorderPlaylist order = %v, want [i.b i.v i.a]", gotOrder)
	}
	if r := h.call("ampReorderPlaylist", map[string]any{"id": "p.mine", "from": 9, "to": 0}); r.OK || r.Error.Code != "unsupported" {
		t.Fatalf("ampReorderPlaylist out-of-range expected unsupported, got %+v", r)
	}
	if r := h.call("ampRemoveFromPlaylist", map[string]any{"id": "p.mine", "trackIds": []string{"100"}}); !r.OK {
		t.Fatalf("ampRemoveFromPlaylist: %+v", r)
	}
	if r := h.call("ampRemoveFromPlaylist", map[string]any{"id": "p.mine", "trackIds": []string{"999"}}); r.OK || r.Error.Code != "unsupported" {
		t.Fatalf("ampRemoveFromPlaylist missing expected unsupported, got %+v", r)
	}
	if r := h.call("ampDeletePlaylist", map[string]any{"id": "p.mine"}); !r.OK {
		t.Fatalf("ampDeletePlaylist: %+v", r)
	}

	mu.Lock()
	gotDeleted := strings.Join(deletedPaths, ",")
	gotMutated := len(mutatedActions)
	mu.Unlock()
	if !strings.Contains(gotDeleted, "/v1/me/library/albums/l.alb1") || !strings.Contains(gotDeleted, "/v1/me/library/playlists/p.saved") {
		t.Fatalf("unexpected deletedPaths = %s", gotDeleted)
	}
	if gotMutated < 4 {
		t.Fatalf("expected >=4 mutations, got %d", gotMutated)
	}
}

func TestAMPRPCUserTokenRefreshOn401(t *testing.T) {
	appleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Media-User-Token") != "fake-media-user-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{
				"id":         "jp",
				"attributes": map[string]any{"defaultLanguageTag": "ja"},
			}},
		})
	}))
	defer appleSrv.Close()

	h := newRPCTestHarness(t)
	h.srv.ampCustomize = func(cfg *ampapi.Config) {
		cfg.APIBase = appleSrv.URL
		cfg.AllowInsecureHTTP = true
		cfg.Gate = ampapi.NewRequestGate(16, 1000, 1000)
	}
	auth := &fakeNativeAuth{loggedIn: true}
	h.srv.testAuth = auth

	cfgRes := h.call("configure", map[string]any{
		"dataDir":   t.TempDir(),
		"authMode":  "native",
		"userToken": "stale-token",
		"devToken":  testDevJWT(),
	})
	if !cfgRes.OK {
		t.Fatalf("configure failed: %+v", cfgRes.Error)
	}

	sfRes := h.call("ampStorefront", nil)
	if !sfRes.OK || mustMap(t, sfRes.Result)["id"] != "jp" {
		t.Fatalf("ampStorefront after 401 refresh: %+v", sfRes)
	}
	ev := <-h.events
	if ev["event"] != "tokenRefreshed" || ev["token"] != "fake-media-user-token" {
		t.Fatalf("expected tokenRefreshed event, got %+v", ev)
	}
}

func TestMusicDataFollowsOwnRenewalButNotAnotherLogin(t *testing.T) {
	h := newRPCTestHarness(t)
	apple := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Media-User-Token") {
		case "fake-media-user-token":
			_, _ = w.Write([]byte(`{"data":[]}`))
		case "old", "explicit":
			w.WriteHeader(http.StatusForbidden)
		default:
			t.Error("unexpected credentials")
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer apple.Close()
	h.srv.ampCustomize = func(cfg *ampapi.Config) {
		cfg.APIBase, cfg.AllowInsecureHTTP = apple.URL, true
	}
	h.srv.testAuth = &fakeNativeAuth{loggedIn: true}
	if res := h.call("configure", map[string]any{
		"dataDir": t.TempDir(), "userToken": "old", "accountId": "acct-1", "devToken": testDevJWT(),
	}); !res.OK {
		t.Fatal(res.Error)
	}
	list := h.srv.personalData(ampCommonParams{}).Library()
	for range 2 {
		if _, err := list.Songs(t.Context(), library.ItemsOptions{}); err != nil {
			t.Fatalf("renewed identity: %v", err)
		}
	}
	if !h.srv.changeLogin("other", "us", "acct-2", nil) {
		t.Fatal("change login")
	}
	if _, err := list.Songs(t.Context(), library.ItemsOptions{}); !errors.Is(err, amsdk.ErrStaleAccount) {
		t.Fatalf("retired page source: %v", err)
	}
	explicit := h.srv.personalData(ampCommonParams{MediaUserToken: "explicit"})
	if _, err := explicit.Library().Songs(t.Context(), library.ItemsOptions{}); !ampapi.IsUserTokenRejected(err) {
		t.Fatalf("explicit credential was replaced: %v", err)
	}
}
