package source

// The providers behind the recommendation engine. Each one asks a service for
// what that service itself recommends; a search is only ever used to find a
// seed track in another catalogue, and its result has to be the same recording.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"golalink/internal/protocol"
	"golalink/internal/recommend"
)

// Recommenders returns every provider, whether or not it is configured.
func (s *Service) Recommenders() []recommend.Provider {
	return []recommend.Provider{
		spotifyRecommender{s.Spotify},
		youtubeMusicRecommender{s},
		appleRecommender{s.AppleMusic},
		deezerRecommender{s.Deezer},
		soundcloudRecommender{s},
		youtubeMixRecommender{s},
	}
}

// matchSeed finds a seed in another catalogue. search is asked once for each
// reading of the seed's title, of which there are at most two.
func matchSeed(ctx context.Context, seed *protocol.Track, search func(context.Context, string) ([]*protocol.Track, error)) (*protocol.Track, error) {
	for _, name := range recommend.Names(seed.Info) {
		if name.Artist == "" || name.Title == "" {
			continue
		}
		found, err := search(ctx, name.Artist+" "+name.Title)
		if err != nil {
			return nil, recommendError(err)
		}
		want := &protocol.Track{Info: protocol.TrackInfo{Title: name.Title, Author: name.Artist, Length: seed.Info.Length}}
		for _, t := range found {
			if !t.Info.IsStream && recommend.SameRecording(want.Info, t.Info) {
				return t, nil
			}
		}
		if t := matchTrack(want, found); t != nil {
			return t, nil
		}
	}
	return nil, recommend.ErrNoMatch
}

// searchTracks adapts a source's own search identifier to matchSeed.
func searchTracks(r protocol.LoadResult, err error) ([]*protocol.Track, error) {
	if err != nil {
		return nil, err
	}
	tracks, _ := r.Data.([]*protocol.Track)
	return tracks, nil
}

func without(tracks []*protocol.Track, id string) []*protocol.Track {
	out := make([]*protocol.Track, 0, len(tracks))
	for _, t := range tracks {
		if t.Info.Identifier != id {
			out = append(out, t)
		}
	}
	return out
}

func isrcOf(t *protocol.Track) string {
	if t.Info.ISRC == nil || !spISRC.MatchString(*t.Info.ISRC) {
		return ""
	}
	return strings.ToUpper(strings.ReplaceAll(*t.Info.ISRC, "-", ""))
}

// --- Spotify: the official recommendations endpoint ---

type spotifyRecommender struct{ spotify *Spotify }

func (spotifyRecommender) Name() string   { return "spotify" }
func (spotifyRecommender) Source() string { return "spotify" }
func (spotifyRecommender) MaxSeeds() int  { return spMaxSeeds }
func (p spotifyRecommender) Available() error {
	if p.spotify.clientID == "" || p.spotify.secret == "" {
		return errors.New("needs a Spotify client id and secret")
	}
	return nil
}

func (p spotifyRecommender) seed(ctx context.Context, t *protocol.Track) (string, error) {
	if t.Info.SourceName == "spotify" && spotifyID.MatchString(t.Info.Identifier) {
		return t.Info.Identifier, nil
	}
	if isrc := isrcOf(t); isrc != "" {
		found, err := p.spotify.trackByISRC(ctx, isrc)
		if !errors.Is(err, recommend.ErrNoMatch) {
			return found.ID, recommendError(err)
		}
	}
	found, err := matchSeed(ctx, t, func(ctx context.Context, query string) ([]*protocol.Track, error) {
		list, err := p.spotify.search(ctx, query, 10)
		out := make([]*protocol.Track, 0, len(list))
		for _, t := range list {
			out = append(out, &protocol.Track{Info: spotifyInfo(t)})
		}
		return out, err
	})
	if err != nil {
		return "", err
	}
	return found.Info.Identifier, nil
}

func (p spotifyRecommender) Recommend(ctx context.Context, seeds []*protocol.Track, limit int) (recommend.Batch, error) {
	// Identifying seeds costs requests, so it is skipped while the endpoint they
	// are for would not be asked.
	if err := p.spotify.blocked(); err != nil {
		return recommend.Batch{}, err
	}
	var ids []string
	failure := error(recommend.ErrNoMatch)
	for _, t := range seeds {
		id, err := p.seed(ctx, t)
		if err != nil {
			if !errors.Is(err, recommend.ErrNoMatch) {
				failure = err
			}
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return recommend.Batch{}, failure
	}
	found, err := p.spotify.recommendations(ctx, url.Values{"seed_tracks": {strings.Join(ids, ",")}, "limit": {strconv.Itoa(limit)}})
	if err != nil {
		return recommend.Batch{}, recommendError(err)
	}
	batch := recommend.Batch{Strategy: "seed-tracks"}
	for _, t := range found {
		if v, err := spotifyTrack(t); err == nil {
			batch.Tracks = append(batch.Tracks, v)
		}
	}
	return batch, nil
}

// --- YouTube Music radio and YouTube Mix ---
//
// Both are the queue YouTube itself builds from one video, read from the
// InnerTube "next" endpoint the players use. Verified 2027-01-02 without an
// account: RDAMVM<id> on YouTube Music and RD<id> on YouTube each answer with
// about fifty playlistPanelVideoRenderer entries, the seed first.

// itNextTracks reads the queue of a "next" response.
func itNextTracks(b []byte) ([]*protocol.Track, error) {
	var raw any
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	var videos []ytMedia
	itCollectPanel(raw, &videos)
	tracks := make([]*protocol.Track, 0, len(videos))
	for _, m := range itDedupeVideos(videos) {
		t, err := mediaTrack(m, "youtube")
		if err != nil {
			return nil, err
		}
		tracks = append(tracks, t)
	}
	return tracks, nil
}

func itCollectPanel(v any, out *[]ytMedia) {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			// The counterpart is the same song again, as a video or as audio.
			if k == "counterpart" {
				continue
			}
			if m, ok := child.(map[string]any); ok && k == "playlistPanelVideoRenderer" {
				// An entry without a length is live, and one with this text cannot
				// be played.
				if video, ok := itVideoFromRenderer(m); ok && m["unplayableText"] == nil {
					video.Uploader = itMusicByline(video.Uploader)
					*out = append(*out, video)
				}
				continue
			}
			itCollectPanel(child, out)
		}
	case []any:
		for _, child := range t {
			itCollectPanel(child, out)
		}
	}
}

// youtubeRadio reads the queue of one seed from either host.
func (s *Service) youtubeRadio(ctx context.Context, seed *protocol.Track, base, prefix string, client itClient, search func(context.Context, string) ([]ytMedia, error)) ([]*protocol.Track, error) {
	id := seed.Info.Identifier
	if seed.Info.SourceName != "youtube" || !youtubeID.MatchString(id) {
		found, err := matchSeed(ctx, seed, func(ctx context.Context, query string) ([]*protocol.Track, error) {
			list, err := search(ctx, query)
			if errors.Is(err, errNoSongs) || errors.Is(err, errNoVideos) {
				return nil, nil
			}
			out := make([]*protocol.Track, 0, len(list))
			for _, m := range list {
				if t, err := mediaTrack(m, "youtube"); err == nil {
					out = append(out, t)
				}
			}
			return out, err
		})
		if err != nil {
			return nil, err
		}
		id = found.Info.Identifier
	}
	b, err := s.itCallHost(ctx, base, client, client.Version, "next", map[string]any{
		"context":    s.itContext(client, client.Version),
		"videoId":    id,
		"playlistId": prefix + id,
	})
	if err != nil {
		return nil, recommendError(err)
	}
	tracks, err := itNextTracks(b)
	return without(tracks, id), err
}

var errYouTubeNativeOff = errors.New("needs youtubeNative")

type youtubeMusicRecommender struct{ service *Service }

func (youtubeMusicRecommender) Name() string   { return "youtubemusic" }
func (youtubeMusicRecommender) Source() string { return "youtube" }
func (youtubeMusicRecommender) MaxSeeds() int  { return 1 }
func (p youtubeMusicRecommender) Available() error {
	if !p.service.Config.YoutubeNative {
		return errYouTubeNativeOff
	}
	return nil
}
func (p youtubeMusicRecommender) Recommend(ctx context.Context, seeds []*protocol.Track, limit int) (recommend.Batch, error) {
	tracks, err := p.service.youtubeRadio(ctx, seeds[0], p.service.Config.YoutubeMusicEndpoint, "RDAMVM", itMusicClient, func(ctx context.Context, query string) ([]ytMedia, error) {
		return p.service.itMusicSearchQuery(ctx, query, 10)
	})
	return recommend.Batch{Tracks: tracks[:min(len(tracks), limit)], Strategy: "music-radio"}, err
}

type youtubeMixRecommender struct{ service *Service }

func (youtubeMixRecommender) Name() string   { return "youtube" }
func (youtubeMixRecommender) Source() string { return "youtube" }
func (youtubeMixRecommender) MaxSeeds() int  { return 1 }
func (p youtubeMixRecommender) Available() error {
	return youtubeMusicRecommender(p).Available()
}
func (p youtubeMixRecommender) Recommend(ctx context.Context, seeds []*protocol.Track, limit int) (recommend.Batch, error) {
	// Always the anonymous ANDROID client: the signed-in one would mix the
	// account's own listening into everybody's recommendations.
	client := itClientDefaults[0]
	if v := strings.TrimSpace(p.service.Config.YoutubeClientVersion); v != "" {
		client.Version = v
	}
	tracks, err := p.service.youtubeRadio(ctx, seeds[0], p.service.Config.YoutubeEndpoint, "RD", client, func(ctx context.Context, query string) ([]ytMedia, error) {
		return p.service.itSearchQuery(ctx, query, 10)
	})
	return recommend.Batch{Tracks: tracks[:min(len(tracks), limit)], Strategy: "video-mix"}, err
}

// --- SoundCloud: related tracks ---
//
// Verified 2027-01-02: /tracks/{id}/related answers the native client's
// anonymous client id with a collection of full track objects.

type soundcloudRecommender struct{ service *Service }

func (soundcloudRecommender) Name() string   { return "soundcloud" }
func (soundcloudRecommender) Source() string { return "soundcloud" }
func (soundcloudRecommender) MaxSeeds() int  { return 1 }
func (p soundcloudRecommender) Available() error {
	if !p.service.Config.SoundCloudNative {
		return errors.New("needs soundcloudNative")
	}
	return nil
}
func (p soundcloudRecommender) Recommend(ctx context.Context, seeds []*protocol.Track, limit int) (recommend.Batch, error) {
	client, id := p.service.SoundCloud, seeds[0].Info.Identifier
	if seeds[0].Info.SourceName != "soundcloud" || !scNumericID.MatchString(id) {
		found, err := matchSeed(ctx, seeds[0], func(ctx context.Context, query string) ([]*protocol.Track, error) {
			return searchTracks(client.Load(ctx, "scsearch:"+query, 10, 10))
		})
		if err != nil {
			return recommend.Batch{}, err
		}
		id = found.Info.Identifier
	}
	var page struct {
		Collection []scTrack `json:"collection"`
	}
	if err := client.fetch(ctx, client.api("/tracks/"+id+"/related", url.Values{"limit": {strconv.Itoa(limit)}, "offset": {"0"}}), &page); err != nil {
		return recommend.Batch{}, recommendError(err)
	}
	batch := recommend.Batch{Strategy: "related-tracks"}
	for _, t := range page.Collection {
		if t.Policy == "BLOCK" {
			continue // not streamable from this node at all
		}
		if v, err := scEncode(t); err == nil {
			batch.Tracks = append(batch.Tracks, v)
		}
	}
	batch.Tracks = without(batch.Tracks, id)
	return batch, nil
}

// --- Deezer: artist radio ---
//
// The public API has no radio for a track: /track/{id}/radio answers "Unknown
// path components". It does have one for an artist, /artist/{id}/radio, which
// mixes the artist with similar ones. Verified 2027-01-02 without credentials,
// together with /track/isrc:{isrc} and /search/artist, which unlike the track
// search does return results.

type deezerRecommender struct{ deezer *Deezer }

func (deezerRecommender) Name() string     { return "deezer" }
func (deezerRecommender) Source() string   { return "deezer" }
func (deezerRecommender) MaxSeeds() int    { return 1 }
func (deezerRecommender) Available() error { return nil }

func (p deezerRecommender) artist(ctx context.Context, seed *protocol.Track) (int64, error) {
	path := ""
	if seed.Info.SourceName == "deezer" && dzID.MatchString(seed.Info.Identifier) {
		path = "/track/" + seed.Info.Identifier
	} else if isrc := isrcOf(seed); isrc != "" {
		path = "/track/isrc:" + isrc
	}
	if path != "" {
		var t dzTrack
		err := recommendError(p.deezer.dzGet(ctx, path, &t))
		if err == nil && t.Artist.ID != 0 {
			return t.Artist.ID, nil
		}
		if err != nil && !errors.Is(err, recommend.ErrNoMatch) {
			return 0, err
		}
	}
	// Only an artist of exactly this name will do. The radio is the artist's, so
	// the track itself does not have to be in the catalogue.
	for _, name := range recommend.Names(seed.Info) {
		if name.Artist == "" {
			continue
		}
		var page struct {
			Data []dzArtist `json:"data"`
		}
		if err := p.deezer.dzGet(ctx, "/search/artist?limit=5&q="+url.QueryEscape(name.Artist), &page); err != nil {
			return 0, recommendError(err)
		}
		for _, a := range page.Data {
			if a.ID != 0 && recommend.ArtistKey(a.Name) == recommend.ArtistKey(name.Artist) {
				return a.ID, nil
			}
		}
	}
	return 0, recommend.ErrNoMatch
}

func (p deezerRecommender) Recommend(ctx context.Context, seeds []*protocol.Track, limit int) (recommend.Batch, error) {
	id, err := p.artist(ctx, seeds[0])
	if err != nil {
		return recommend.Batch{}, err
	}
	var page dzPage
	if err := p.deezer.dzGet(ctx, fmt.Sprintf("/artist/%d/radio?limit=%d", id, limit), &page); err != nil {
		return recommend.Batch{}, recommendError(err)
	}
	batch := recommend.Batch{Strategy: "artist-radio"}
	for _, t := range page.Data {
		if v, err := dzEncode(t, "", ""); err == nil {
			batch.Tracks = append(batch.Tracks, v)
		}
	}
	return batch, nil
}

// --- Apple Music: top songs of similar artists ---
//
// The Apple Music API has no recommendations for a catalog song. The station
// relationship of a song names a station but not its tracks, and
// /v1/me/recommendations is about one listener and needs their user token. What
// a developer token can read is the similar-artists view of the song's artist
// and the top-songs view of each of those, so that is what is offered, under a
// strategy name that says so. iTunes, used without a token, has neither.

const (
	amSimilarArtists = 8
	amConcurrency    = 3
)

type appleRecommender struct{ apple *AppleMusic }

func (appleRecommender) Name() string   { return "applemusic" }
func (appleRecommender) Source() string { return "applemusic" }
func (appleRecommender) MaxSeeds() int  { return 1 }
func (p appleRecommender) Available() error {
	if p.apple.token == "" {
		return errors.New("needs an Apple Music API developer token; the public iTunes API has no recommendations")
	}
	return nil
}

// amResource is the part of a catalog resource needed to get from a song to its
// artist, and from one artist to others.
type amResource struct {
	ID            string       `json:"id"`
	Type          string       `json:"type"`
	Attributes    amAttributes `json:"attributes"`
	Relationships struct {
		Artists struct {
			Data []amResource `json:"data"`
		} `json:"artists"`
	} `json:"relationships"`
}

func (a *AppleMusic) resources(ctx context.Context, storefront, path string) ([]amResource, error) {
	var reply struct {
		Data []amResource `json:"data"`
	}
	err := a.get(ctx, a.baseURL+"/v1/catalog/"+storefront+path, &reply)
	return reply.Data, recommendError(err)
}

func (p appleRecommender) artist(ctx context.Context, seed *protocol.Track, storefront *string) (string, error) {
	first := func(songs []amResource, err error) (string, error) {
		if err != nil {
			return "", err
		}
		for _, s := range songs {
			for _, a := range s.Relationships.Artists.Data {
				if s.Type == "songs" && a.Type == "artists" && amID.MatchString(a.ID) {
					return a.ID, nil
				}
			}
		}
		return "", recommend.ErrNoMatch
	}
	if seed.Info.SourceName == "applemusic" && amID.MatchString(seed.Info.Identifier) {
		// The id belongs to the storefront its link names.
		if seed.Info.URI != nil {
			if ref, err := parseAppleMusicRef(*seed.Info.URI, *storefront); err == nil {
				*storefront = ref.storefront
			}
		}
		return first(p.apple.resources(ctx, *storefront, "/songs/"+seed.Info.Identifier+"?include=artists"))
	}
	if isrc := isrcOf(seed); isrc != "" {
		id, err := first(p.apple.resources(ctx, *storefront, "/songs?include=artists&filter%5Bisrc%5D="+isrc))
		if !errors.Is(err, recommend.ErrNoMatch) {
			return id, err
		}
	}
	found, err := matchSeed(ctx, seed, func(ctx context.Context, query string) ([]*protocol.Track, error) {
		return searchTracks(p.apple.Load(ctx, "amsearch:"+query, 10, 10))
	})
	if err != nil {
		return "", err
	}
	return first(p.apple.resources(ctx, *storefront, "/songs/"+found.Info.Identifier+"?include=artists"))
}

func (p appleRecommender) Recommend(ctx context.Context, seeds []*protocol.Track, limit int) (recommend.Batch, error) {
	storefront := strings.ToLower(p.apple.storefront)
	artist, err := p.artist(ctx, seeds[0], &storefront)
	if err != nil {
		return recommend.Batch{}, err
	}
	similar, err := p.apple.resources(ctx, storefront, "/artists/"+artist+"/view/similar-artists?limit="+strconv.Itoa(amSimilarArtists))
	if errors.Is(err, recommend.ErrNoMatch) {
		return recommend.Batch{}, recommend.ErrEmpty // the artist has no such view
	}
	if err != nil {
		return recommend.Batch{}, err
	}
	similar = similar[:min(len(similar), amSimilarArtists)]
	lists, errs := make([]amList, len(similar)), make([]error, len(similar))
	slots := make(chan struct{}, amConcurrency)
	var wg sync.WaitGroup
	for i, a := range similar {
		if a.Type != "artists" || !amID.MatchString(a.ID) {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			songs, err := p.apple.resources(ctx, storefront, "/artists/"+a.ID+"/view/top-songs?limit=5")
			if errs[i] = err; err != nil {
				return
			}
			for _, s := range songs {
				if s.Type == "songs" {
					lists[i].add(amRef{kind: "search", storefront: storefront}, 5, s.ID, s.Attributes)
				}
			}
		})
	}
	wg.Wait()
	batch := recommend.Batch{Strategy: "similar-artists-top-songs"}
	// Every artist's first song before any artist's second keeps Apple's order of
	// artists without one of them filling the list.
	for rank := range 5 {
		for _, l := range lists {
			if rank < len(l.tracks) && len(batch.Tracks) < limit {
				batch.Tracks = append(batch.Tracks, l.tracks[rank])
			}
		}
	}
	if len(batch.Tracks) == 0 {
		for _, err := range errs {
			if err != nil && !errors.Is(err, recommend.ErrNoMatch) {
				return recommend.Batch{}, err
			}
		}
	}
	return batch, nil
}
