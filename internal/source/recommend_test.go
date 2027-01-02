package source

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golalink/internal/config"
	"golalink/internal/protocol"
	"golalink/internal/recommend"
)

// upstream stands in for every service at once. A route answers with its body,
// or with a status when the body is a number.
type upstream struct {
	mu     sync.Mutex
	routes map[string]string // path, or path?key=value, to body
	header http.Header
	seen   []string
}

func (u *upstream) requests(path string) (n int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, s := range u.seen {
		if strings.HasPrefix(s, path) {
			n++
		}
	}
	return n
}

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	defer u.mu.Unlock()
	u.seen = append(u.seen, r.URL.Path+"?"+r.URL.RawQuery+" "+string(body))
	if r.URL.Path == "/token" {
		fmt.Fprint(w, `{"access_token":"t","expires_in":3600}`)
		return
	}
	for route, reply := range u.routes {
		path, query, _ := strings.Cut(route, "?")
		if path != r.URL.Path {
			continue
		}
		if k, v, ok := strings.Cut(query, "="); ok && r.URL.Query().Get(k) != v {
			continue
		}
		for k, v := range u.header {
			w.Header()[k] = v
		}
		status := 0
		if _, err := fmt.Sscanf(reply, "%d", &status); err == nil {
			w.WriteHeader(status)
			return
		}
		fmt.Fprint(w, reply)
		return
	}
	w.WriteHeader(http.StatusTeapot) // a request the test did not expect
}

func recommendService(t *testing.T, routes map[string]string) (*Service, *upstream) {
	t.Helper()
	u := &upstream{routes: routes, header: http.Header{}}
	ts := httptest.NewServer(u)
	t.Cleanup(ts.Close)
	c := config.Default()
	c.AllowPrivateNetworks = true
	c.YTDLPEnabled = false
	c.YoutubeEndpoint, c.YoutubeMusicEndpoint = ts.URL, ts.URL
	c.SoundCloudAPIEndpoint, c.SoundCloudClientID = ts.URL, "client-id"
	c.SpotifyClientID, c.SpotifyClientSecret, c.SpotifyRefreshToken = "id", "secret", "refresh"
	c.AppleMusicDeveloperToken = amTestToken
	s := New(c)
	t.Cleanup(s.Close)
	s.Spotify.baseURL, s.Spotify.tokenURL = ts.URL, ts.URL+"/token"
	s.Deezer.baseURL, s.AppleMusic.baseURL = ts.URL, ts.URL
	return s, u
}

func provider(t *testing.T, s *Service, name string) recommend.Provider {
	t.Helper()
	for _, p := range s.Recommenders() {
		if p.Name() == name {
			return p
		}
	}
	t.Fatalf("no provider %q", name)
	return nil
}

func seedTrack(source, id, author, title, isrc string) *protocol.Track {
	t, _ := protocol.Encode(protocol.TrackInfo{SourceName: source, Identifier: id, Author: author, Title: title, Length: 200_000, ISRC: protocol.String(isrc)})
	return t
}

func ids(tracks []*protocol.Track) string {
	var out []string
	for _, t := range tracks {
		out = append(out, t.Info.Identifier)
	}
	return strings.Join(out, ",")
}

const (
	spA = "AAAAAAAAAAAAAAAAAAAAAA"
	spB = "BBBBBBBBBBBBBBBBBBBBBB"
	spC = "CCCCCCCCCCCCCCCCCCCCCC"
)

func spJSON(id, name, artist, preview string) string {
	p := "null"
	if preview != "" {
		p = `"` + preview + `"`
	}
	return fmt.Sprintf(`{"id":%q,"name":%q,"duration_ms":200000,"type":"track","artists":[{"name":%q,"external_urls":{"spotify":"https://open.spotify.com/artist/x"}}],"album":{"name":"Album"},"preview_url":%s,"external_ids":{"isrc":"USAAA2600001"}}`, id, name, artist, p)
}

func panelVideo(id, title, byline string) string {
	return fmt.Sprintf(`{"playlistPanelVideoRenderer":{"videoId":%q,"title":{"runs":[{"text":%q}]},"longBylineText":{"runs":[{"text":%q}]},"lengthText":{"runs":[{"text":"3:20"}]}}}`, id, title, byline)
}

func panel(items ...string) string {
	return `{"contents":{"playlistPanelRenderer":{"contents":[` + strings.Join(items, ",") + `]}}}`
}

// TestProvidersReadTheirService covers a seed each provider knows and one it has
// to find first, against responses shaped like the ones recorded live.
func TestProvidersReadTheirService(t *testing.T) {
	music := func(id, title, artist string) string {
		return fmt.Sprintf(`{"musicResponsiveListItemRenderer":{"playlistItemData":{"videoId":%q},"flexColumns":[{"musicResponsiveListItemFlexColumnRenderer":{"text":{"runs":[{"text":%q}]}}},{"musicResponsiveListItemFlexColumnRenderer":{"text":{"runs":[{"text":%q}]}}}]}}`, id, title, artist+" • Album • 3:20")
	}
	wrapped := `{"playlistPanelVideoWrapperRenderer":{"primaryRenderer":` + panelVideo("ccccccccccc", "Two", "Band Two") + `,"counterpart":[{"counterpartRenderer":` + panelVideo("ddddddddddd", "Two", "Band Two") + `}]}}`
	unplayable := strings.Replace(panelVideo("eeeeeeeeeee", "Gone", "Nobody"), `"videoId"`, `"unplayableText":{"simpleText":"no"},"videoId"`, 1)
	live := strings.Replace(panelVideo("fffffffffff", "Live", "Nobody"), `"lengthText"`, `"other"`, 1)
	radio := panel(panelVideo("aaaaaaaaaaa", "Seed", "Seeder"), panelVideo("bbbbbbbbbbb", "One", "Band One • 5M views • 1K likes"), wrapped, unplayable, live)
	amSong := func(id, name string) string {
		return fmt.Sprintf(`{"id":%q,"type":"songs","attributes":{"name":%q,"artistName":"Band","durationInMillis":200000,"url":"https://music.apple.com/us/song/%s"}}`, id, name, id)
	}
	amSeed := `{"data":[{"id":"11","type":"songs","attributes":{"name":"Song","artistName":"Maker","durationInMillis":200000},"relationships":{"artists":{"data":[{"id":"5","type":"artists"}]}}}]}`

	for _, tc := range []struct {
		name, provider string
		seed           *protocol.Track
		routes         map[string]string
		want, strategy string
		sent           string
	}{
		{
			"spotify, own track", "spotify", seedTrack("spotify", spA, "Maker", "Song", ""),
			map[string]string{"/recommendations": `{"tracks":[` + spJSON(spB, "One", "X", "") + `,{"id":null,"is_local":true},` + spJSON(spC, "Two", "Y", "") + `]}`},
			spB + "," + spC, "seed-tracks", "/recommendations?limit=50&market=US&seed_tracks=" + spA,
		},
		{
			"spotify, by isrc", "spotify", seedTrack("deezer", "9", "Maker", "Song", "US-AAA-26-00001"),
			map[string]string{"/search?q=isrc:USAAA2600001": `{"tracks":{"items":[` + spJSON(spA, "Song", "Maker", "") + `]}}`, "/recommendations": `{"tracks":[` + spJSON(spB, "One", "X", "") + `]}`},
			spB, "seed-tracks", "/recommendations?limit=50&market=US&seed_tracks=" + spA,
		},
		{
			"spotify, by title", "spotify", seedTrack("youtube", "aaaaaaaaaaa", "Lyrics Channel", "Maker - Song (Official Video)", ""),
			map[string]string{"/search?q=lyrics channel maker song": `{"tracks":{"items":[]}}`, "/search?q=maker song": `{"tracks":{"items":[` + spJSON(spC, "Other", "Maker", "") + `,` + spJSON(spA, "Song", "Maker", "") + `]}}`, "/recommendations": `{"tracks":[` + spJSON(spB, "One", "X", "") + `]}`},
			spB, "seed-tracks", "/recommendations?limit=50&market=US&seed_tracks=" + spA,
		},
		{
			"youtube music, own track", "youtubemusic", seedTrack("youtube", "aaaaaaaaaaa", "Seeder", "Seed", ""),
			map[string]string{"/youtubei/v1/next": radio}, "bbbbbbbbbbb,ccccccccccc", "music-radio", `"playlistId":"RDAMVMaaaaaaaaaaa"`,
		},
		{
			"youtube music, by title", "youtubemusic", seedTrack("spotify", spA, "Seeder", "Seed", ""),
			map[string]string{"/youtubei/v1/search": `{"contents":[` + music("zzzzzzzzzzz", "Something Else", "Nobody") + `,` + music("aaaaaaaaaaa", "Seed", "Seeder") + `]}`, "/youtubei/v1/next": radio},
			"bbbbbbbbbbb,ccccccccccc", "music-radio", `"playlistId":"RDAMVMaaaaaaaaaaa"`,
		},
		{
			"youtube mix", "youtube", seedTrack("youtube", "aaaaaaaaaaa", "Seeder", "Seed", ""),
			map[string]string{"/youtubei/v1/next": radio}, "bbbbbbbbbbb,ccccccccccc", "video-mix", `"playlistId":"RDaaaaaaaaaaa"`,
		},
		{
			"soundcloud, own track", "soundcloud", seedTrack("soundcloud", "7", "Maker", "Song", ""),
			map[string]string{"/tracks/7/related": `{"collection":[{"id":7,"title":"Song"},{"id":8,"title":"One","policy":"ALLOW"},{"id":9,"title":"Two","policy":"BLOCK"},{"id":10,"title":"Three"}]}`},
			"8,10", "related-tracks", "/tracks/7/related?client_id=client-id&limit=50&offset=0",
		},
		{
			"soundcloud, by title", "soundcloud", seedTrack("spotify", spA, "Maker", "Song", ""),
			map[string]string{"/search/tracks?q=maker song": `{"collection":[{"id":6,"title":"Song (Remix)","user":{"username":"Else"},"duration":200000},{"id":7,"title":"Maker - Song","user":{"username":"Uploads"},"duration":200000}]}`, "/tracks/7/related": `{"collection":[{"id":8,"title":"One"}]}`},
			"8", "related-tracks", "/tracks/7/related",
		},
		{
			"deezer, own track", "deezer", seedTrack("deezer", "3", "Maker", "Song", ""),
			map[string]string{"/track/3": `{"id":3,"title":"Song","artist":{"id":27,"name":"Maker"}}`, "/artist/27/radio": `{"data":[{"id":4,"title":"One","duration":200,"artist":{"id":1,"name":"A"}},{"id":0},{"id":5,"title":"Two","duration":200,"artist":{"id":2,"name":"B"}}]}`},
			"4,5", "artist-radio", "/artist/27/radio?limit=50",
		},
		{
			"deezer, by isrc", "deezer", seedTrack("spotify", spA, "Maker", "Song", "USAAA2600001"),
			map[string]string{"/track/isrc:USAAA2600001": `{"id":3,"title":"Song","artist":{"id":27}}`, "/artist/27/radio": `{"data":[{"id":4,"title":"One"}]}`},
			"4", "artist-radio", "/artist/27/radio",
		},
		{
			"deezer, by artist", "deezer", seedTrack("youtube", "aaaaaaaaaaa", "The Maker", "Song", "USAAA2600002"),
			map[string]string{"/track/isrc:USAAA2600002": `{"error":{"type":"DataException","message":"no data","code":800}}`, "/search/artist?q=maker": `{"data":[{"id":1,"name":"Maker Tribute"},{"id":27,"name":"MAKER"}]}`, "/artist/27/radio": `{"data":[{"id":4,"title":"One"}]}`},
			"4", "artist-radio", "/artist/27/radio",
		},
		{
			"apple music, own track", "applemusic", seedTrack("applemusic", "11", "Maker", "Song", ""),
			map[string]string{
				"/v1/catalog/us/songs/11":                       amSeed,
				"/v1/catalog/us/artists/5/view/similar-artists": `{"data":[{"id":"6","type":"artists"},{"id":"7","type":"artists"},{"id":"8","type":"artists"}]}`,
				"/v1/catalog/us/artists/6/view/top-songs":       `{"data":[` + amSong("61", "A") + `,` + amSong("62", "B") + `]}`,
				"/v1/catalog/us/artists/7/view/top-songs":       "500",
				"/v1/catalog/us/artists/8/view/top-songs":       `{"data":[` + amSong("81", "C") + `]}`,
			},
			"61,81,62", "similar-artists-top-songs", "/v1/catalog/us/artists/5/view/similar-artists?limit=8",
		},
		{
			"apple music, by isrc", "applemusic", seedTrack("spotify", spA, "Maker", "Song", "USAAA2600001"),
			map[string]string{
				"/v1/catalog/us/songs?filter[isrc]=USAAA2600001": amSeed,
				"/v1/catalog/us/artists/5/view/similar-artists":  `{"data":[{"id":"6","type":"artists"}]}`,
				"/v1/catalog/us/artists/6/view/top-songs":        `{"data":[` + amSong("61", "A") + `]}`,
			},
			"61", "similar-artists-top-songs", "/v1/catalog/us/artists/6/view/top-songs?limit=5",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, u := recommendService(t, tc.routes)
			p := provider(t, s, tc.provider)
			if err := p.Available(); err != nil {
				t.Fatal(err)
			}
			b, err := p.Recommend(t.Context(), []*protocol.Track{tc.seed}, 50)
			if err != nil {
				t.Fatalf("%v; requests %q", err, u.seen)
			}
			if got := ids(b.Tracks); got != tc.want || b.Strategy != tc.strategy {
				t.Errorf("got %s by %s, want %s by %s", got, b.Strategy, tc.want, tc.strategy)
			}
			if !slices.ContainsFunc(u.seen, func(v string) bool { return strings.Contains(v, tc.sent) }) {
				t.Errorf("no request holds %q: %q", tc.sent, u.seen)
			}
			for _, v := range b.Tracks {
				if back, err := protocol.Decode(v.Encoded); err != nil || back.Info.Identifier != v.Info.Identifier || v.Info.SourceName != p.Source() {
					t.Errorf("%+v is not playable: %v", v.Info, err)
				}
			}
		})
	}
}

// TestProvidersReportFailures checks that each way a service can refuse reaches
// the engine as what it is, and that no search result stands in for a
// recommendation.
func TestProvidersReportFailures(t *testing.T) {
	own := map[string]struct {
		seed *protocol.Track
		path string
	}{
		"spotify":      {seedTrack("spotify", spA, "Maker", "Song", ""), "/recommendations"},
		"youtubemusic": {seedTrack("youtube", "aaaaaaaaaaa", "Maker", "Song", ""), "/youtubei/v1/next"},
		"youtube":      {seedTrack("youtube", "aaaaaaaaaaa", "Maker", "Song", ""), "/youtubei/v1/next"},
		"soundcloud":   {seedTrack("soundcloud", "7", "Maker", "Song", ""), "/tracks/7/related"},
		"deezer":       {seedTrack("deezer", "3", "Maker", "Song", ""), "/track/3"},
		"applemusic":   {seedTrack("applemusic", "11", "Maker", "Song", ""), "/v1/catalog/us/songs/11"},
	}
	for name, v := range own {
		t.Run(name, func(t *testing.T) {
			s, u := recommendService(t, map[string]string{v.path: "429"})
			u.header.Set("Retry-After", "77")
			_, err := provider(t, s, name).Recommend(t.Context(), []*protocol.Track{v.seed}, 50)
			var limited *recommend.RateLimitError
			if !errors.As(err, &limited) || limited.RetryAfter != 77*time.Second {
				t.Errorf("429: err = %v", err)
			}
			for _, status := range []string{"401", "503"} {
				s, _ = recommendService(t, map[string]string{v.path: status})
				_, err = provider(t, s, name).Recommend(t.Context(), []*protocol.Track{v.seed}, 50)
				var refused *recommend.UnavailableError
				if err == nil || errors.Is(err, recommend.ErrNoMatch) || errors.Is(err, recommend.ErrEmpty) || errors.As(err, &limited) || errors.As(err, &refused) {
					t.Errorf("%s: err = %v, want an ordinary failure", status, err)
				}
			}
			s, _ = recommendService(t, map[string]string{v.path: "<html>"})
			if b, err := provider(t, s, name).Recommend(t.Context(), []*protocol.Track{v.seed}, 50); err == nil {
				t.Errorf("a malformed response gave %+v", b)
			}
		})
		t.Run(name+" finds nothing", func(t *testing.T) {
			s, _ := recommendService(t, map[string]string{
				"/search":                   `{"tracks":{"items":[` + spJSON(spB, "Unrelated", "Nobody", "") + `]}}`,
				"/youtubei/v1/search":       `{"contents":[]}`,
				"/search/tracks":            `{"collection":[{"id":8,"title":"Unrelated","user":{"username":"Nobody"},"duration":200000}]}`,
				"/search/artist":            `{"data":[{"id":1,"name":"Nobody"}]}`,
				"/v1/catalog/us/search":     `{"results":{"songs":{"data":[{"id":"9","type":"songs","attributes":{"name":"Unrelated","artistName":"Nobody","durationInMillis":200000}}]}}}`,
				"/recommendations":          `{"tracks":[` + spJSON(spB, "One", "X", "") + `]}`,
				"/youtubei/v1/next":         panel(panelVideo("bbbbbbbbbbb", "One", "X")),
				"/v1/catalog/us/songs/9":    "500",
				"/v1/catalog/us/artists/5/": "500",
			})
			b, err := provider(t, s, name).Recommend(t.Context(), []*protocol.Track{seedTrack("http", "x", "Maker", "Song", "")}, 50)
			if !errors.Is(err, recommend.ErrNoMatch) {
				t.Errorf("got %s, %v; want ErrNoMatch", ids(b.Tracks), err)
			}
		})
	}
}

func TestProviderAvailabilityFollowsTheConfiguration(t *testing.T) {
	c := config.Default()
	c.YoutubeNative, c.SoundCloudNative = false, false
	s := New(c)
	defer s.Close()
	var names []string
	for _, p := range s.Recommenders() {
		names = append(names, p.Name())
		if err := p.Available(); (err == nil) != (p.Name() == "deezer") {
			t.Errorf("%s: %v", p.Name(), err)
		}
	}
	if !slices.Equal(slices.Sorted(slices.Values(names)), slices.Sorted(slices.Values(config.RecommendationProviders))) {
		t.Errorf("providers %v do not match the names the configuration accepts", names)
	}
}

// --- sprec: and spprev: ---

func TestSprecIdentifiers(t *testing.T) {
	seedB, seedC := spB, spC
	for id, want := range map[string]string{
		"sprec:" + spA:                "limit=20&market=US&seed_tracks=" + spA,
		"sprec:" + spA + ", " + seedB: "limit=20&market=US&seed_tracks=" + spA + "%2C" + seedB,
		"sprec:seed_artists=" + spA + "," + seedB + "&seed_genres=metalcore&seed_tracks=" + seedC + "&limit=7&market=SE&min_tempo=120.5": "limit=7&market=SE&min_tempo=120.5&seed_artists=" + spA + "%2C" + seedB + "&seed_genres=metalcore&seed_tracks=" + seedC,
		"sprec:seed_tracks=" + spA + "&limit=100": "limit=50&market=US&seed_tracks=" + spA,
		"sprec:mix:track:" + spA:                  "limit=20&market=US&seed_tracks=" + spA,
		"sprec:mix:artist:" + spA:                 "limit=20&market=US&seed_artists=" + spA,
		"sprec:mix:isrc:GBARL9300135":             "limit=20&market=US&seed_tracks=" + seedC,
		"sprec:mix:album:" + spA:                  "limit=20&market=US&seed_tracks=" + spA + "%2C" + seedB,
	} {
		t.Run(id, func(t *testing.T) {
			s, u := recommendService(t, map[string]string{
				"/recommendations":            `{"tracks":[` + spJSON(spB, "One", "X", "") + `]}`,
				"/search?q=isrc:GBARL9300135": `{"tracks":{"items":[` + spJSON(seedC, "S", "M", "") + `]}}`,
				"/albums/" + spA + "/tracks":  `{"items":[{"id":"` + spA + `"},{"id":"` + seedB + `"}]}`,
			})
			s.Config.MaxPlaylistTracks = 50
			r, err := s.Load(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			p, ok := r.Data.(protocol.Playlist)
			if r.LoadType != "playlist" || !ok || p.Info.Name != "Spotify Recommendations" || p.Info.SelectedTrack != -1 || p.PluginInfo["type"] != "recommendations" || ids(p.Tracks) != spB {
				t.Errorf("result = %+v", r)
			}
			if !slices.Contains(u.seen, "/recommendations?"+want+" ") {
				t.Errorf("requests %q, want %s", u.seen, want)
			}
		})
	}
	for _, id := range []string{
		"sprec:", "sprec:short", "sprec:seed_tracks=", "sprec:limit=5", "sprec:seed_tracks=" + spA + "&limit=0",
		"sprec:seed_tracks=" + spA + "&foo=1", "sprec:seed_tracks=" + spA + "&seed_tracks=" + spB,
		"sprec:" + strings.Repeat(spA+",", 5) + spA, "sprec:seed_genres=a%26b",
		"sprec:mix:playlist:" + spA, "sprec:mix:track:x", "sprec:mix:isrc:nope", "spprev:spprev:spotify:track:" + spA,
		"spprev:https://www.youtube.com/watch?v=aaaaaaaaaaa", "spprev:",
	} {
		s, u := recommendService(t, nil)
		if r, err := s.Load(t.Context(), id); err == nil {
			t.Errorf("%s was accepted: %+v", id, r)
		}
		if len(u.seen) != 0 {
			t.Errorf("%s caused requests: %q", id, u.seen)
		}
	}
}

// TestSprecWithoutAccess is the case of almost every application: the endpoint
// refuses, refresh token or not. It must be reported, remembered, and not
// affect any other Spotify request.
func TestSprecWithoutAccess(t *testing.T) {
	for _, status := range []string{"403", "404"} {
		s, u := recommendService(t, map[string]string{"/recommendations": status, "/tracks/" + spA: spJSON(spA, "Song", "Maker", "")})
		_, err := s.Load(t.Context(), "sprec:"+spA)
		if err == nil || !strings.Contains(err.Error(), "does not allow") {
			t.Errorf("%s: err = %v", status, err)
		}
		var refused *recommend.UnavailableError
		_, err = provider(t, s, "spotify").Recommend(t.Context(), []*protocol.Track{seedTrack("http", "x", "Maker", "Song", "")}, 50)
		if !errors.As(err, &refused) || refused.RetryAfter <= 0 {
			t.Errorf("%s: the provider said %v", status, err)
		}
		if u.requests("/recommendations") != 1 || u.requests("/search") != 0 {
			t.Errorf("%s: a refused endpoint was asked again: %q", status, u.seen)
		}
		if r, err := s.Load(t.Context(), "spotify:track:"+spA); err != nil || r.LoadType != "track" {
			t.Errorf("%s: an ordinary load failed: %v", status, err)
		}
	}
}

func TestSprecRateLimitAndEmpty(t *testing.T) {
	s, u := recommendService(t, map[string]string{"/recommendations": "429"})
	u.header.Set("Retry-After", "30")
	for range 2 {
		if _, err := s.Load(t.Context(), "sprec:"+spA); err == nil || !strings.Contains(err.Error(), "retry after 30 seconds") {
			t.Errorf("err = %v", err)
		}
	}
	if u.requests("/recommendations") != 1 {
		t.Error("the endpoint was asked again before Retry-After")
	}
	for _, reply := range []string{`{"tracks":[]}`, "400"} {
		s, _ = recommendService(t, map[string]string{"/recommendations": reply})
		if r, err := s.Load(t.Context(), "sprec:"+spA); err != nil || r.LoadType != "empty" || r.Data != nil {
			t.Errorf("%s: %+v, %v; want empty", reply, r, err)
		}
	}
}

const clip = "https://p.scdn.co/mp3-preview/abc"

func TestSpprev(t *testing.T) {
	s, _ := recommendService(t, map[string]string{
		"/tracks/" + spA:   spJSON(spA, "Song", "Maker", clip),
		"/tracks/" + spB:   spJSON(spB, "Silent", "Maker", ""),
		"/search":          `{"tracks":{"items":[` + spJSON(spA, "Song", "Maker", clip) + `,` + spJSON(spB, "Silent", "Maker", "") + `]}}`,
		"/recommendations": `{"tracks":[` + spJSON(spB, "Silent", "Maker", "") + `,` + spJSON(spA, "Song", "Maker", clip) + `]}`,
	})
	load := func(id string) protocol.LoadResult {
		t.Helper()
		r, err := s.Load(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	track := load("spprev:https://open.spotify.com/track/" + spA).Data.(*protocol.Track)
	if track.Info.Length != 30_000 || track.PluginInfo["isPreview"] != true || track.PluginInfo["previewUrl"] != clip {
		t.Errorf("preview = %+v", track)
	}
	ext, ok := protocol.DecodeExtension(track.Encoded)
	if !ok || ext != (protocol.Extension{AlbumName: "Album", ArtistURL: "https://open.spotify.com/artist/x", PreviewURL: clip, IsPreview: true}) {
		t.Errorf("extension = %+v, %v", ext, ok)
	}
	if found := load("spprev:spsearch:song").Data.([]*protocol.Track); ids(found) != spA {
		t.Errorf("search = %s", ids(found))
	}
	list := load("spprev:sprec:" + spC).Data.(protocol.Playlist)
	if ids(list.Tracks) != spA || fmt.Sprint(list.PluginInfo["withoutPreview"]) != "1" {
		t.Errorf("recommendations = %+v", list)
	}
	if _, err := s.Load(t.Context(), "spprev:spotify:track:"+spB); !errors.Is(err, errNoPreview) {
		t.Errorf("a track without a clip: %v", err)
	}
	// The same track loaded normally is untouched by any of this.
	plain := load("spotify:track:" + spA).Data.(*protocol.Track)
	if _, ok := protocol.DecodeExtension(plain.Encoded); ok || plain.Info.Length != 200_000 || plain.PluginInfo["isPreview"] != nil {
		t.Errorf("plain track = %+v", plain)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPreviewPlaysTheClipItself(t *testing.T) {
	s, _ := recommendService(t, nil)
	var asked []string
	s.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		asked = append(asked, r.URL.String())
		return &http.Response{StatusCode: 200, Header: http.Header{}, ContentLength: 3, Body: io.NopCloser(strings.NewReader("mp3")), Request: r}, nil
	})}
	open := func(address string) (string, error) {
		v, err := protocol.EncodeExtended(protocol.TrackInfo{SourceName: "spotify", Identifier: spA, Title: "Song", Author: "Maker", Length: 30_000}, protocol.Extension{PreviewURL: address, IsPreview: true})
		if err != nil {
			t.Fatal(err)
		}
		// Played the way a client sends it, from the encoded form alone.
		if v, err = protocol.Decode(v.Encoded); err != nil {
			t.Fatal(err)
		}
		body, err := s.Open(t.Context(), v)
		if err != nil {
			return "", err
		}
		defer body.Close()
		b, err := io.ReadAll(body)
		return string(b), err
	}
	if got, err := open(clip); err != nil || got != "mp3" {
		t.Errorf("clip = %q, %v", got, err)
	}
	for _, address := range []string{"", "http://p.scdn.co/x", "https://scdn.co.example.com/x", "https://example.com/p.scdn.co", "https://p.scdn.co@example.com/x", "file:///etc/passwd"} {
		if _, err := open(address); err == nil {
			t.Errorf("%q was played", address)
		}
	}
	if len(asked) != 1 || asked[0] != clip {
		t.Errorf("requests = %q", asked)
	}
}

// TestEngineOverRealProviders runs the engine on the providers as the node does:
// Spotify refuses, and another service answers for its track.
func TestEngineOverRealProviders(t *testing.T) {
	s, u := recommendService(t, map[string]string{
		"/recommendations":         "403",
		"/youtubei/v1/search":      "500",
		"/track/isrc:USAAA2600001": `{"id":3,"title":"Song","artist":{"id":27}}`,
		"/artist/27/radio":         `{"data":[{"id":3,"title":"Song","duration":200,"artist":{"name":"Maker"}},{"id":4,"title":"One","duration":200,"artist":{"name":"A"}},{"id":5,"title":"Two","duration":200,"artist":{"name":"B"}}]}`,
	})
	c := s.Config.Recommendations
	c.Providers = map[string]bool{"applemusic": false}
	e := recommend.New(c, nil, s.Recommenders()...)
	defer e.Close()
	r, err := e.Recommend(t.Context(), recommend.Request{Seeds: []*protocol.Track{seedTrack("spotify", spA, "Maker", "Song", "USAAA2600001")}, Limit: 2, Fallback: true})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	if ids(r.Tracks) != "4,5" || r.Provider != "deezer" || r.Fallback.From != "spotify" || r.Fallback.Reason != "unavailable" || len(r.Attempts) != 3 {
		t.Errorf("result = %s\nrequests = %q", b, u.seen)
	}
	if strings.Contains(string(b), "client-id") || strings.Contains(string(b), url.QueryEscape(amTestToken)) {
		t.Errorf("the result leaks a credential: %s", b)
	}
}
