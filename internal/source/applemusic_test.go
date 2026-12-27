package source

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golalink/internal/config"
	"golalink/internal/protocol"
)

func TestAppleMusicReferences(t *testing.T) {
	for input, want := range map[string]amRef{
		"https://music.apple.com/us/song/song-name/123":            {"song", "us", "123"},
		"https://MUSIC.APPLE.COM/TW/song/123/":                     {"song", "tw", "123"},
		"http://www.music.apple.com/jp/album/%E6%9C%88/42":         {"album", "jp", "42"},
		"https://music.apple.com/gb/album/slug/42?l=en&i=123&ls=1": {"song", "gb", "123"},
		"https://music.apple.com/de/playlist/mix/pl.u-Example_1":   {"playlist", "de", "pl.u-Example_1"},
		"https://music.apple.com/fr/artist/name/987":               {"artist", "fr", "987"},
		"amsearch: Spring & Summer ":                               {"search", "ca", "Spring & Summer"},
	} {
		if got := sourceKind(input); got != "applemusic" {
			t.Errorf("sourceKind(%q) = %q", input, got)
		}
		if got, err := parseAppleMusicRef(input, "CA"); err != nil || got != want {
			t.Errorf("parseAppleMusicRef(%q) = %+v, %v; want %+v", input, got, err, want)
		}
	}
	for _, input := range []string{
		"https://notmusic.apple.com/us/song/123",
		"https://music.apple.com.example.com/us/song/123",
		"https://music.apple.com@example.com/us/song/123",
		"https://itunes.apple.com/us/song/123",
		"ftp://music.apple.com/us/song/123",
	} {
		if sourceKind(input) == "applemusic" {
			t.Errorf("claimed %q as Apple Music", input)
		}
		if _, err := parseAppleMusicRef(input, "US"); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
	for _, path := range []string{
		"/song/123", "/usa/song/123", "/1a/song/123", "/../song/123",
		"/us/song/12%2F34", "/us/song/0", "/us/song/two", "/us/song/slug/123/456",
		"/us/album/bad?i=42", "/us/album/42?i=", "/us/album/42?i=1&i=2",
		"/us/album/42?i=%ZZ", "/us/album/42?i=1%26id=2", "/us/artist/a/-1",
		"/us/playlist/list/123", "/us/playlist/list/pl.", "/us/playlist/list/pl.a..b",
		"/us/music-video/video/123",
	} {
		if _, err := parseAppleMusicRef("https://music.apple.com"+path, "US"); err == nil {
			t.Errorf("accepted invalid path %q", path)
		}
	}
	if _, err := parseAppleMusicRef("amsearch:test", "../"); err == nil {
		t.Error("accepted invalid default storefront")
	}
}

const amTestToken = "fixture.developer.token"

// Send both metadata and the optional YouTube mirror to a loopback fixture.
func appleMusicService(t *testing.T, catalog bool, handler http.HandlerFunc) *Service {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantAuth := ""
		if catalog && strings.HasPrefix(r.URL.Path, "/v1/catalog/") {
			wantAuth = "Bearer " + amTestToken
		}
		if r.Header.Get("Authorization") != wantAuth || strings.Contains(r.RequestURI, amTestToken) {
			t.Errorf("unexpected developer token handling on %s", r.URL.Path)
		}
		handler(w, r)
	}))
	t.Cleanup(ts.Close)
	c := config.Default()
	c.AllowPrivateNetworks = true
	c.YTDLPEnabled = false
	c.YoutubeAutoPoToken = false
	c.YoutubeEndpoint = ts.URL
	c.AppleMusicStorefront = "CA"
	c.SearchResults, c.MaxPlaylistTracks = 2, 3
	wantHost := "https://itunes.apple.com"
	if catalog {
		c.AppleMusicDeveloperToken = amTestToken
		wantHost = "https://api.music.apple.com"
	}
	s := New(c)
	t.Cleanup(s.Close)
	if s.AppleMusic.client != s.HTTP || s.AppleMusic.baseURL != wantHost {
		t.Fatal("wrong Apple Music client or API endpoint")
	}
	s.AppleMusic.baseURL = ts.URL
	return s
}

func amLoad(t *testing.T, s *Service, input, kind string) protocol.LoadResult {
	t.Helper()
	got, err := s.Load(t.Context(), input)
	if err != nil || got.LoadType != kind {
		t.Fatalf("load %q: %s, %v; want %s", input, got.LoadType, err, kind)
	}
	return got
}

func amCheckList(t *testing.T, result protocol.LoadResult, kind, name string, truncated bool, ids string) {
	t.Helper()
	list := result.Data.(protocol.Playlist)
	if list.Info.Name != name || list.Info.SelectedTrack != -1 || list.PluginInfo["type"] != kind || list.PluginInfo["truncated"] != truncated {
		t.Fatalf("unexpected list: %+v, %+v", list.Info, list.PluginInfo)
	}
	var got []string
	for _, track := range list.Tracks {
		if track.Info.SourceName != "applemusic" || track.PluginInfo["playbackSource"] != "youtube-search-match" || track.PluginInfo["appleMusicType"] != kind {
			t.Errorf("unexpected track metadata: %+v, %+v", track.Info, track.PluginInfo)
		}
		got = append(got, track.Info.Identifier)
	}
	if strings.Join(got, ",") != ids {
		t.Errorf("song IDs = %v, want %s", got, ids)
	}
}

const amPublicSong = `{"wrapperType":"track","kind":"song","trackId":123,"trackName":"Sunrise","artistName":"Night Birds","collectionName":"Dawn","trackTimeMillis":180250,"trackViewUrl":"https://music.apple.com/tw/album/dawn/42?i=123","artworkUrl100":"https://img.example/100x100bb.jpg"}`

func TestAppleMusicITunes(t *testing.T) {
	s := appleMusicService(t, false, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/lookup" || q.Get("country") != "TW" || r.Method != http.MethodGet {
			t.Errorf("unexpected lookup %s", r.URL)
		}
		if q.Get("id") != "123" && q.Get("entity") != "song" {
			t.Error("missing song entity")
		}
		switch q.Get("id") {
		case "123":
			fmt.Fprint(w, `{"results":[`+amPublicSong+`]}`)
		case "42":
			fmt.Fprint(w, `{"results":[{"wrapperType":"collection","collectionName":"Dawn","artworkUrl100":"https://img.example/cover.jpg"},`+amPublicSong+`,
				{"wrapperType":"track","kind":"music-video","trackId":124,"trackName":"Video"},
				{"wrapperType":"track","kind":"song","trackId":125,"trackName":"Noon","artistName":"Night Birds","trackTimeMillis":100000}]}`)
		case "88":
			fmt.Fprint(w, `{"results":[{"wrapperType":"artist","artistName":"Night Birds"},`+amPublicSong+`,
				{"kind":"song","trackId":2,"trackName":"Two"},{"kind":"song","trackId":3,"trackName":"Three"},{"kind":"song","trackId":4,"trackName":"Four"}]}`)
		default:
			t.Error("unexpected Apple Music request")
			http.NotFound(w, r)
		}
	})
	for _, input := range []string{"https://music.apple.com/tw/song/123", "https://music.apple.com/tw/album/dawn/42?i=123"} {
		track := amLoad(t, s, input, "track").Data.(*protocol.Track)
		info := track.Info
		if info.Identifier != "123" || info.Title != "Sunrise" || info.Author != "Night Birds" || info.Length != 180250 || info.SourceName != "applemusic" || !info.IsSeekable || info.IsStream ||
			info.URI == nil || *info.URI != "https://music.apple.com/tw/album/dawn/42?i=123" || info.ArtworkURL == nil || *info.ArtworkURL != "https://img.example/100x100bb.jpg" || info.ISRC != nil ||
			track.PluginInfo["albumName"] != "Dawn" || track.PluginInfo["playbackSource"] != "youtube-search-match" {
			t.Fatalf("unexpected song: %+v, %+v", info, track.PluginInfo)
		}
	}
	album := amLoad(t, s, "https://music.apple.com/tw/album/dawn/42", "playlist")
	amCheckList(t, album, "album", "Dawn", false, "123,125")
	last := album.Data.(protocol.Playlist).Tracks[1]
	if last.PluginInfo["albumName"] != "Dawn" || last.Info.URI == nil || *last.Info.URI != "https://music.apple.com/tw/song/125" || last.Info.ArtworkURL == nil || *last.Info.ArtworkURL != "https://img.example/cover.jpg" {
		t.Error("missing album metadata or canonical URL fallback")
	}
	artist := amLoad(t, s, "https://music.apple.com/tw/artist/night-birds/88", "playlist")
	amCheckList(t, artist, "artist", "Night Birds top tracks", true, "123,2,3")
	if _, err := s.Load(t.Context(), "https://music.apple.com/tw/playlist/list/pl.example"); err == nil || !strings.Contains(err.Error(), "developer token") {
		t.Errorf("playlist without credentials: %v", err)
	}
}

const amCatalogSong = `{"type":"songs","id":"123","attributes":{"name":"Sunrise","artistName":"Night Birds","albumName":"Dawn","durationInMillis":180250,"url":"https://music.apple.com/gb/song/123","isrc":"GBXYZ2612345","artwork":{"url":"https://img.example/{w}x{h}bb.jpg"},"previews":[{"url":"https://invalid.example/preview"}]}}`

func TestAppleMusicSearch(t *testing.T) {
	for _, catalog := range []bool{false, true} {
		t.Run(fmt.Sprintf("catalog=%t", catalog), func(t *testing.T) {
			s := appleMusicService(t, catalog, func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if q.Get("term") == "absent" {
					if catalog {
						fmt.Fprint(w, `{"results":{}}`)
					} else {
						fmt.Fprint(w, `{"resultCount":0,"results":[]}`)
					}
					return
				}
				if q.Get("term") != "A & B + 夜" || q.Get("limit") != "2" {
					t.Errorf("wrong query or search cap: %s", r.URL)
				}
				if !catalog {
					if r.URL.Path != "/search" || q.Get("country") != "CA" || q.Get("media") != "music" || q.Get("entity") != "song" {
						t.Errorf("wrong public search: %s", r.URL)
					}
					fmt.Fprint(w, `{"results":[{"kind":"music-video","trackId":8,"trackName":"Video"},`+amPublicSong+`,
						{"kind":"song","trackId":2,"trackName":"Two"},{"kind":"song","trackId":3,"trackName":"Three"}]}`)
					return
				}
				if r.URL.Path != "/v1/catalog/ca/search" || q.Get("types") != "songs" {
					t.Errorf("wrong catalog search: %s", r.URL)
				}
				if q.Get("offset") == "" {
					q.Set("offset", "1")
					fmt.Fprintf(w, `{"results":{"songs":{"data":[%s],"next":%q}}}`, amCatalogSong, r.URL.Path+"?"+q.Encode())
				} else {
					fmt.Fprint(w, `{"results":{"songs":{"data":[{"type":"songs","id":"2","attributes":{"name":"Two"}}],"next":"/must-not-fetch"}}}`)
				}
			})
			tracks := amLoad(t, s, "amsearch:A & B + 夜", "search").Data.([]*protocol.Track)
			if len(tracks) != 2 || tracks[0].Info.Identifier != "123" || tracks[1].Info.Identifier != "2" {
				t.Errorf("unexpected search results: %+v", tracks)
			}
			if amLoad(t, s, "amsearch:absent", "empty").Data != nil {
				t.Error("empty search data must be null")
			}
		})
	}
}

func TestAppleMusicAPILimits(t *testing.T) {
	s := appleMusicService(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("limit") != "200" {
			t.Error("iTunes request exceeded the public limit")
		}
		if r.URL.Path == "/search" {
			fmt.Fprint(w, `{"results":[]}`)
			return
		}
		fmt.Fprint(w, `{"results":[{"wrapperType":"collection","collectionName":"Box","trackCount":250}`)
		for i := 1; i <= 200; i++ {
			fmt.Fprintf(w, `,{"kind":"song","trackId":%d,"trackName":"Song"}`, i)
		}
		fmt.Fprint(w, `]}`)
	})
	s.Config.SearchResults, s.Config.MaxPlaylistTracks = 300, 300
	amLoad(t, s, "amsearch:songs", "empty")
	list := amLoad(t, s, "https://music.apple.com/us/album/box/12", "playlist").Data.(protocol.Playlist)
	if len(list.Tracks) != 200 || list.PluginInfo["truncated"] != true {
		t.Error("large iTunes album not marked as truncated")
	}
	catalog := appleMusicService(t, true, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("limit") != "25" {
			t.Error("catalog request exceeded the search page limit")
		}
		fmt.Fprint(w, `{"results":{"songs":{"data":[`+amCatalogSong+`]}}}`)
	})
	catalog.Config.SearchResults = 300
	amLoad(t, catalog, "amsearch:songs", "search")
}

func TestAppleMusicCatalogCollections(t *testing.T) {
	s := appleMusicService(t, true, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/catalog/gb/albums/42":
			fmt.Fprint(w, `{"data":[{"type":"albums","attributes":{"name":"Dawn"},"relationships":{"tracks":{"data":[`+amCatalogSong+`]}}}]}`)
		case "/v1/catalog/gb/artists/88":
			if r.URL.Query().Get("views") != "top-songs" {
				t.Error("artist lookup must request top songs")
			}
			fmt.Fprint(w, `{"data":[{"type":"artists","attributes":{"name":"Night Birds"},"views":{"top-songs":{"data":[`+amCatalogSong+`],"next":"/v1/catalog/gb/artists/88/view/top-songs?offset=1"}}}]}`)
		case "/v1/catalog/gb/artists/88/view/top-songs":
			fmt.Fprint(w, `{"data":[{"type":"songs","id":"11","attributes":{"name":"Eleven"}}]}`)
		case "/v1/catalog/gb/playlists/pl.example":
			fmt.Fprintf(w, `{"data":[{"type":"playlists","attributes":{"name":"Weekend"},"relationships":{"tracks":{"data":[`+amCatalogSong+`],"next":"http://%s/v1/catalog/gb/playlists/pl.example/tracks?offset=1"}}}]}`, r.Host)
		case "/v1/catalog/gb/playlists/pl.example/tracks":
			switch r.URL.Query().Get("offset") {
			case "1":
				fmt.Fprint(w, `{"data":[{"type":"music-videos","id":"99","attributes":{"name":"Video"}},{"type":"songs","id":"6"}],"next":"?offset=3"}`)
			case "3":
				fmt.Fprint(w, `{"data":[{"type":"songs","id":"2","attributes":{"name":"Two"}},{"type":"songs","id":"3","attributes":{"name":"Three"}}],"next":"/must-not-fetch"}`)
			default:
				t.Error("wrong playlist offset")
			}
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	album := amLoad(t, s, "https://music.apple.com/gb/album/dawn/42", "playlist")
	amCheckList(t, album, "album", "Dawn", false, "123")
	artist := amLoad(t, s, "https://music.apple.com/gb/artist/night-birds/88", "playlist")
	amCheckList(t, artist, "artist", "Night Birds top tracks", false, "123,11")
	playlist := amLoad(t, s, "https://music.apple.com/gb/playlist/weekend/pl.example", "playlist")
	amCheckList(t, playlist, "playlist", "Weekend", true, "123,2,3")
}

func TestAppleMusicMirrorsDecodedSongToYouTube(t *testing.T) {
	s := appleMusicService(t, true, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/catalog/gb/songs/123":
			fmt.Fprint(w, `{"data":[`+amCatalogSong+`]}`)
		case "/youtubei/v1/search":
			var body struct{ Query string }
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Query != "Night Birds - Sunrise audio" {
				t.Errorf("wrong mirror query %q", body.Query)
			}
			fmt.Fprint(w, `{"contents":[
				{"videoRenderer":{"videoId":"badlength01","title":{"simpleText":"Sunrise"},"ownerText":{"simpleText":"Night Birds"},"lengthText":{"simpleText":"7:00"}}},
				{"videoRenderer":{"videoId":"goodmatch01","title":{"simpleText":"Sunrise"},"ownerText":{"simpleText":"Night Birds"},"lengthText":{"simpleText":"3:00"}}}
			]}`)
		case "/youtubei/v1/player":
			var body struct{ VideoID string }
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.VideoID != "goodmatch01" {
				t.Errorf("wrong YouTube match %q", body.VideoID)
			}
			fmt.Fprintf(w, `{"playabilityStatus":{"status":"OK"},"streamingData":{"formats":[{"url":"http://%s/mirror","mimeType":"audio/mp4"}]}}`, r.Host)
		case "/mirror":
			fmt.Fprint(w, "YouTube fixture")
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	result := amLoad(t, s, "https://music.apple.com/gb/album/dawn/42?i=123", "track")
	track, err := protocol.Decode(result.Data.(*protocol.Track).Encoded)
	if err != nil {
		t.Fatal(err)
	}
	info := track.Info
	if info.SourceName != "applemusic" || info.Length != 180250 || info.Identifier != "123" ||
		info.ISRC == nil || *info.ISRC != "GBXYZ2612345" || info.ArtworkURL == nil || *info.ArtworkURL != "https://img.example/600x600bb.jpg" ||
		info.URI == nil || *info.URI != "https://music.apple.com/gb/song/123" {
		t.Fatalf("unexpected encoded song: %+v", info)
	}
	body, err := s.Open(t.Context(), track)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	if got, err := io.ReadAll(body); err != nil || string(got) != "YouTube fixture" {
		t.Errorf("mirror = %q, %v", got, err)
	}
}

func TestAppleMusicRejectsUnsafePagingAndRedirects(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("contacted another origin")
	}))
	t.Cleanup(other.Close)
	for _, tc := range []struct{ name, next, want string }{
		{"other port", other.URL + "/songs", "paging origin"},
		{"scheme relative", strings.TrimPrefix(other.URL, "http:") + "/songs", "paging origin"},
		{"redirect", other.URL, "HTTP 302"},
		{"cycle", "/v1/catalog/us/playlists/pl.loop?include=tracks", "repeated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := appleMusicService(t, true, func(w http.ResponseWriter, r *http.Request) {
				if tc.name == "redirect" {
					http.Redirect(w, r, tc.next, http.StatusFound)
					return
				}
				fmt.Fprintf(w, `{"data":[{"relationships":{"tracks":{"next":%q,"data":[%s]}}}]}`, tc.next, amCatalogSong)
			})
			_, err := s.Load(t.Context(), "https://music.apple.com/us/playlist/loop/pl.loop")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAppleMusicUsesNetguard(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("Apple Music bypassed the private network policy")
	}))
	t.Cleanup(ts.Close)
	s := New(config.Default())
	t.Cleanup(s.Close)
	s.AppleMusic.baseURL = ts.URL
	if _, err := s.Load(t.Context(), "amsearch: "); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Error("empty query wasn't rejected before the request")
	}
	if _, err := s.Load(t.Context(), "amsearch:music"); err == nil || !strings.Contains(err.Error(), "private or special-use") {
		t.Errorf("expected netguard refusal, got %v", err)
	}
}

func TestAppleMusicErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		catalog bool
		status  int
		body    string
		want    string
	}{
		{"missing song", false, 200, `{"results":[]}`, "no usable"},
		{"video", false, 200, `{"results":[{"kind":"music-video","trackId":123,"trackName":"Video"}]}`, "no usable"},
		{"itunes error", false, 200, `{"errorMessage":"invalid request"}`, "iTunes"},
		{"catalog error", true, 200, `{"errors":[{"detail":"` + amTestToken + `"}]}`, "catalog"},
		{"wrong ID", true, 200, `{"data":[{"type":"songs","id":"321","attributes":{"name":"Other"}}]}`, "no usable"},
		{"bad JSON", true, 200, `{`, "invalid"},
		{"expired", true, 401, amTestToken, "401"},
		{"forbidden", true, 403, amTestToken, "403"},
		{"forbidden by iTunes", false, 403, "", "iTunes"},
		{"not found", true, 404, "", "not found"},
		{"limited", false, 429, "", "429"},
		{"server error", true, 503, "", "503"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := appleMusicService(t, tc.catalog, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			var logs bytes.Buffer
			s.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			_, err := s.Load(t.Context(), "https://music.apple.com/us/song/123")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected an error containing %q", tc.want)
			}
			if (err != nil && strings.Contains(err.Error(), amTestToken)) || strings.Contains(logs.String(), amTestToken) {
				t.Fatal("developer token leaked into the error or log")
			}
		})
	}
}
