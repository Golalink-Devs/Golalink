package source

// sprec: when Spotify does not answer. Most applications may not use Spotify's
// recommendations endpoint, and a client that speaks LavaSrc's identifiers has
// no other way to ask. So the seeds are looked up as the songs they are and
// handed to the recommendation engine, and the result says where it came from.

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"golalink/internal/protocol"
	"golalink/internal/recommend"
)

func (s *Service) loadSprec(ctx context.Context, id, query string) (protocol.LoadResult, error) {
	result, err := s.Spotify.Load(ctx, id, s.Config.SearchResults, s.Config.MaxPlaylistTracks)
	if s.Recommend == nil || (err == nil && result.LoadType != "empty") {
		return result, err
	}
	seeds, limit := s.sprecSeeds(ctx, query)
	if len(seeds) == 0 {
		return result, err
	}
	failure := recommendError(err)
	if failure == nil {
		failure = recommend.ErrEmpty
	}
	limits := s.Recommend.Config()
	found, engineErr := s.Recommend.Recommend(ctx, recommend.Request{
		Seeds:    seeds[:min(len(seeds), limits.MaxSeeds)],
		Limit:    min(limit, limits.MaxLimit, s.Config.MaxPlaylistTracks),
		Fallback: true,
		Prior:    &recommend.Prior{Provider: "spotify", Err: failure},
	})
	// Nothing to add, so what Spotify said stands.
	if engineErr != nil || len(found.Tracks) == 0 {
		return result, err
	}
	return protocol.LoadResult{LoadType: "playlist", Data: protocol.Playlist{
		Info: protocol.PlaylistInfo{Name: "Recommendations", SelectedTrack: -1},
		PluginInfo: protocol.Object{
			"type":        "recommendations",
			"totalTracks": len(found.Tracks),
			"provider":    found.Provider,
			"fallback":    found.Fallback,
		},
		Tracks: found.Tracks,
	}}, nil
}

// sprecSeeds looks up the songs a sprec: identifier names, leaving out those it
// cannot find. It returns none for an identifier that is not valid, and none for
// one with genres or audio attributes: no other service can honour those, and
// ignoring them would not be an answer to what was asked.
func (s *Service) sprecSeeds(ctx context.Context, query string) ([]*protocol.Track, int) {
	limit := spDefaultRecommendations
	var lookups []func() (spTrack, error)
	track := func(id string) {
		lookups = append(lookups, func() (spTrack, error) { return s.Spotify.track(ctx, id) })
	}
	artist := func(id string) {
		lookups = append(lookups, func() (spTrack, error) { return s.Spotify.artistTrack(ctx, id) })
	}
	if mix, ok := strings.CutPrefix(query, "mix:"); ok {
		kind, seed, err := parseMix(mix)
		if err != nil {
			return nil, 0
		}
		switch kind {
		case "track":
			track(seed)
		case "artist":
			artist(seed)
		case "isrc":
			if t, err := s.Spotify.trackByISRC(ctx, seed); err == nil {
				return encodeSeeds([]spTrack{t}), limit
			}
			// An ISRC names the song outside Spotify too, so this works even on a
			// node without Spotify credentials.
			if t, err := s.Deezer.trackByISRC(ctx, seed); err == nil {
				return []*protocol.Track{t}, limit
			}
			return nil, 0
		case "album":
			tracks, _ := s.Spotify.albumTracks(ctx, seed)
			return encodeSeeds(tracks), limit
		}
	} else {
		q, err := spRecommendationQuery(query)
		if err != nil {
			return nil, 0
		}
		for key := range q {
			if key != "seed_tracks" && key != "seed_artists" && key != "limit" && key != "market" {
				return nil, 0
			}
		}
		if v := q.Get("limit"); v != "" {
			limit, _ = strconv.Atoi(v) // checked with the query
		}
		if v := q.Get("seed_tracks"); v != "" {
			for _, id := range strings.Split(v, ",") {
				track(id)
			}
		}
		if v := q.Get("seed_artists"); v != "" {
			for _, id := range strings.Split(v, ",") {
				artist(id)
			}
		}
	}
	tracks := make([]spTrack, len(lookups)) // at most spMaxSeeds
	var wg sync.WaitGroup
	for i, lookup := range lookups {
		wg.Go(func() {
			if t, err := lookup(); err == nil {
				tracks[i] = t
			}
		})
	}
	wg.Wait()
	return encodeSeeds(tracks), limit
}

func encodeSeeds(tracks []spTrack) []*protocol.Track {
	var out []*protocol.Track
	for _, t := range tracks {
		if t.ID == "" || t.Name == "" {
			continue
		}
		if v, err := spotifyTrack(t); err == nil {
			out = append(out, v)
		}
	}
	return out
}

func (s *Spotify) track(ctx context.Context, id string) (t spTrack, err error) {
	err = s.get(ctx, "/tracks/"+id+"?market="+url.QueryEscape(s.market), &t)
	return t, err
}

// artistTrack finds a song to stand for an artist: the first of their top
// tracks, or for an application that may not read those, the first search result
// credited to exactly this artist.
func (s *Spotify) artistTrack(ctx context.Context, id string) (spTrack, error) {
	var top struct {
		Tracks []spTrack `json:"tracks"`
	}
	if err := s.get(ctx, "/artists/"+id+"/top-tracks?market="+url.QueryEscape(s.market), &top); err == nil && len(top.Tracks) > 0 {
		return top.Tracks[0], nil
	}
	var artist struct {
		Name string `json:"name"`
	}
	if err := s.get(ctx, "/artists/"+id, &artist); err != nil {
		return spTrack{}, err
	}
	found, err := s.search(ctx, `artist:"`+artist.Name+`"`, 10)
	if err != nil {
		return spTrack{}, err
	}
	for _, t := range found {
		if len(t.Artists) > 0 && t.Artists[0].ID == id {
			return t, nil
		}
	}
	return spTrack{}, recommend.ErrNoMatch
}

func (d *Deezer) trackByISRC(ctx context.Context, isrc string) (*protocol.Track, error) {
	var t dzTrack
	if err := d.dzGet(ctx, "/track/isrc:"+strings.ToUpper(strings.ReplaceAll(isrc, "-", "")), &t); err != nil {
		return nil, err
	}
	if t.Title == "" {
		return nil, errors.New("Deezer does not know this ISRC")
	}
	return dzEncode(t, "", "")
}
