package source

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"golalink/internal/protocol"
	"golalink/internal/recommend"
)

// fallbackService is a node whose Spotify application is refused, which is most
// of them, with the recommendation engine attached as cmd/golalink does it.
func fallbackService(t *testing.T, routes map[string]string) (*Service, *upstream) {
	t.Helper()
	s, u := recommendService(t, routes)
	c := s.Config.Recommendations
	c.Priority = []string{"deezer"}
	c.Providers = map[string]bool{"youtubemusic": false, "youtube": false, "applemusic": false, "soundcloud": false}
	s.Recommend = recommend.New(c, nil, s.Recommenders()...)
	t.Cleanup(s.Recommend.Close)
	return s, u
}

const dzRadio = `{"data":[{"id":3,"title":"Song","duration":200,"artist":{"name":"Maker"}},{"id":4,"title":"One","duration":200,"artist":{"name":"A"}},{"id":5,"title":"Two","duration":200,"artist":{"name":"B"}}]}`

func TestSprecFallsBackToOtherProviders(t *testing.T) {
	song := spJSON(spA, "Song", "Maker", "")
	for id, routes := range map[string]map[string]string{
		"sprec:mix:track:" + spA:                  {"/tracks/" + spA: song},
		"sprec:mix:artist:" + spB:                 {"/artists/" + spB + "/top-tracks": `{"tracks":[` + song + `]}`},
		"sprec:mix:album:" + spB:                  {"/albums/" + spB + "/tracks": `{"items":[` + song + `]}`},
		"sprec:mix:isrc:USAAA2600001":             {"/search?q=isrc:USAAA2600001": `{"tracks":{"items":[` + song + `]}}`},
		"sprec:mix:isrc:US-AAA-26-00001":          {"/search": `{"tracks":{"items":[]}}`}, // Deezer knows it
		"sprec:" + spA + "," + spC:                {"/tracks/" + spA: song, "/tracks/" + spC: "404"},
		"sprec:seed_tracks=" + spA + "&market=SE": {"/tracks/" + spA: song},
		"sprec:seed_artists=" + spB + "&limit=2":  {"/artists/" + spB + "/top-tracks": "403", "/artists/" + spB: `{"name":"Maker"}`, "/search?q=artist:\"Maker\"": `{"tracks":{"items":[` + spJSON(spC, "Tribute", "Maker", "") + `,` + strings.Replace(song, `"artists":[{`, `"artists":[{"id":"`+spB+`",`, 1) + `]}}`},
	} {
		t.Run(id, func(t *testing.T) {
			routes["/recommendations"] = "403"
			routes["/track/isrc:USAAA2600001"] = `{"id":3,"title":"Song","duration":200,"artist":{"id":27,"name":"Maker"}}`
			routes["/track/3"] = routes["/track/isrc:USAAA2600001"]
			routes["/artist/27/radio"] = dzRadio
			s, u := fallbackService(t, routes)
			r, err := s.Load(t.Context(), id)
			if err != nil {
				t.Fatalf("%v; requests %q", err, u.seen)
			}
			p, ok := r.Data.(protocol.Playlist)
			// The seed heads the radio and must not come back.
			if !ok || r.LoadType != "playlist" || p.Info.Name != "Recommendations" || ids(p.Tracks) != "4,5" {
				t.Fatalf("result = %+v; requests %q", r, u.seen)
			}
			// Without a song Spotify knows, its endpoint has nothing to be asked.
			reason, asked := "unavailable", 1
			if strings.Contains(id, "US-AAA") {
				reason, asked = "empty", 0
			}
			f, _ := p.PluginInfo["fallback"].(map[string]any)
			if p.PluginInfo["type"] != "recommendations" || p.PluginInfo["provider"] != "deezer" || f["used"] != true || f["from"] != "spotify" || f["reason"] != reason {
				t.Errorf("pluginInfo = %v", p.PluginInfo)
			}
			if got := fmt.Sprint(p.Tracks[0].PluginInfo["recommendation"]); got != "map[fallback:true provider:deezer rank:2 strategy:artist-radio]" {
				t.Errorf("track metadata = %s", got)
			}
			if n := u.requests("/recommendations"); n != asked {
				t.Errorf("Spotify was asked %d times", n)
			}
		})
	}
}

func TestSprecFallbackReasons(t *testing.T) {
	for reply, want := range map[string]string{"429": "rateLimited", "500": "error", `{"tracks":[]}`: "empty"} {
		s, _ := fallbackService(t, map[string]string{"/recommendations": reply, "/tracks/" + spA: spJSON(spA, "Song", "Maker", ""), "/track/isrc:USAAA2600001": `{"id":3,"title":"Song","artist":{"id":27}}`, "/artist/27/radio": dzRadio})
		r, err := s.Load(t.Context(), "sprec:mix:track:"+spA)
		if err != nil {
			t.Fatal(err)
		}
		if f, _ := r.Data.(protocol.Playlist).PluginInfo["fallback"].(map[string]any); f["reason"] != want {
			t.Errorf("%s: fallback = %v, want %s", reply, f, want)
		}
	}
}

// TestSprecKeepsSpotifysAnswer covers the loads no other service may answer.
func TestSprecKeepsSpotifysAnswer(t *testing.T) {
	routes := func(reply string) map[string]string {
		return map[string]string{"/recommendations": reply, "/tracks/" + spA: spJSON(spA, "Song", "Maker", ""), "/track/isrc:USAAA2600001": `{"id":3,"title":"Song","artist":{"id":27}}`, "/artist/27/radio": dzRadio}
	}
	s, u := fallbackService(t, routes(`{"tracks":[`+spJSON(spB, "One", "X", "")+`]}`))
	if r, err := s.Load(t.Context(), "sprec:mix:track:"+spA); err != nil || ids(r.Data.(protocol.Playlist).Tracks) != spB || u.requests("/artist/") != 0 {
		t.Errorf("a working endpoint: %+v, %v", r, err)
	}
	for _, id := range []string{
		"sprec:seed_tracks=" + spA + "&target_energy=0.9", "sprec:seed_tracks=" + spA + "&seed_genres=metalcore",
		"spprev:sprec:mix:track:" + spA, "sprec:mix:playlist:" + spA, "sprec:mix:track:x", "sprec:x",
	} {
		s, u := fallbackService(t, routes("403"))
		if r, err := s.Load(t.Context(), id); err == nil {
			t.Errorf("%s gave %+v", id, r)
		}
		if u.requests("/artist/") != 0 {
			t.Errorf("%s reached another service: %q", id, u.seen)
		}
	}
	// When nobody has an answer, Spotify's reason is the one worth reading.
	v := routes("403")
	v["/artist/27/radio"] = `{"data":[]}`
	s, _ = fallbackService(t, v)
	var refused *recommend.UnavailableError
	if _, err := s.Load(t.Context(), "sprec:mix:track:"+spA); !errors.As(err, &refused) {
		t.Errorf("err = %v", err)
	}
}

// TestSeedIsNotMatchedToAnotherVersion: a search that only turns up a remix, a
// cover or a live take has not found the seed.
func TestSeedIsNotMatchedToAnotherVersion(t *testing.T) {
	item := func(title, user string) string {
		return fmt.Sprintf(`{"id":7,"title":%q,"user":{"username":%q},"duration":200000}`, title, user)
	}
	for _, v := range []string{
		item("Song (Kai Remix)", "Maker"), item("Maker - Song feat. Kai (Remix)", "Uploads"), item("Song - Live at Wembley", "Maker"),
		item("Song (Maker Cover)", "Kai"), item("Song", "Kai"), item("Song Sped Up", "Maker"), item("Maker - Song (Acoustic Version)", "Maker"),
	} {
		s, u := recommendService(t, map[string]string{"/search/tracks": `{"collection":[` + v + `]}`})
		_, err := provider(t, s, "soundcloud").Recommend(t.Context(), []*protocol.Track{seedTrack("spotify", spA, "Maker", "Song", "")}, 50)
		if !errors.Is(err, recommend.ErrNoMatch) || u.requests("/tracks/") != 0 {
			t.Errorf("%s was taken for the seed: %v", v, err)
		}
	}
}
