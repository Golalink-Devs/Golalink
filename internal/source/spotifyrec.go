package source

// The sprec: and spprev: prefixes of LavaSrc, and Spotify's recommendations
// endpoint they and the recommendation engine share.
//
// Checked against LavaSrc master on 2027-01-02:
//
//   - sprec: takes either the query string of the recommendations endpoint, as
//     its README documents, or bare track ids, which is what its code sends.
//     Both forms are accepted here.
//   - sprec:mix:{track|artist|album|isrc}:{seed} is answered upstream by a
//     private client endpoint (inspiredby-mix) that needs a token taken from
//     Spotify's own web player. This node does not use private endpoints, so the
//     seed goes to the official recommendations endpoint instead, and from there
//     to the recommendation engine when Spotify has no answer.
//   - spprev: is not about playlists. It goes in front of any other Spotify
//     identifier and turns the result into 30 second previews.
//
// Spotify restricted the recommendations endpoint on 2024-11-27: applications
// registered since, and older ones without extended access, are refused. A user
// refresh token does not change that, so nothing here assumes access. The
// endpoint is asked, and a refusal is reported as one.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golalink/internal/protocol"
	"golalink/internal/recommend"
)

const (
	// spMaxSeeds is Spotify's limit across tracks, artists and genres together.
	spMaxSeeds = 5
	// spDefaultRecommendations is the endpoint's default and what LavaSrc asks for.
	spDefaultRecommendations = 20
	spPreviewLength          = 30_000
)

var (
	spTunable = regexp.MustCompile(`^(min|max|target)_(acousticness|danceability|duration_ms|energy|instrumentalness|key|liveness|loudness|mode|popularity|speechiness|tempo|time_signature|valence)$`)
	spGenre   = regexp.MustCompile(`^[A-Za-z0-9-]{1,40}$`)
	spISRC    = regexp.MustCompile(`^[A-Za-z]{2}-?[A-Za-z0-9]{3}-?[0-9]{2}-?[0-9]{5}$`)
)

// spRecommendationQuery reads the part after sprec: that is not a mix.
func spRecommendationQuery(query string) (url.Values, error) {
	q := url.Values{}
	if !strings.Contains(query, "=") {
		q.Set("seed_tracks", query)
	} else {
		var err error
		if q, err = url.ParseQuery(query); err != nil {
			return nil, errors.New("sprec: query is not a valid query string")
		}
	}
	seeds := 0
	for key, values := range q {
		if len(values) != 1 {
			return nil, fmt.Errorf("sprec: %s is given more than once", key)
		}
		switch {
		case key == "seed_tracks" || key == "seed_artists" || key == "seed_genres":
			valid := spotifyID
			if key == "seed_genres" {
				valid = spGenre
			}
			list := strings.Split(values[0], ",")
			for i, v := range list {
				if list[i] = strings.TrimSpace(v); !valid.MatchString(list[i]) {
					return nil, fmt.Errorf("sprec: %s holds an invalid value", key)
				}
			}
			seeds += len(list)
			q.Set(key, strings.Join(list, ","))
		case key == "limit":
			if n, err := strconv.Atoi(values[0]); err != nil || n < 1 || n > 100 {
				return nil, errors.New("sprec: limit must be 1..100")
			}
		case key == "market" || spTunable.MatchString(key):
		default:
			return nil, fmt.Errorf("sprec: unsupported parameter %q", key)
		}
	}
	if seeds < 1 || seeds > spMaxSeeds {
		return nil, fmt.Errorf("sprec: needs 1..%d seed tracks, artists and genres in total", spMaxSeeds)
	}
	return q, nil
}

func parseMix(mix string) (kind, seed string, err error) {
	kind, seed, _ = strings.Cut(mix, ":")
	valid := spotifyID
	switch kind {
	case "track", "artist", "album":
	case "isrc":
		valid = spISRC
	default:
		valid = nil
	}
	if valid == nil || !valid.MatchString(seed) {
		return "", "", errors.New("sprec:mix: expects track, artist, album or isrc followed by its id")
	}
	return kind, seed, nil
}

// albumTracks returns the opening tracks of an album, which stand for it where
// an album is not a seed of its own.
func (s *Spotify) albumTracks(ctx context.Context, id string) ([]spTrack, error) {
	var page struct {
		Items []spTrack `json:"items"`
	}
	if err := s.get(ctx, "/albums/"+id+"/tracks?limit="+strconv.Itoa(spMaxSeeds)+"&market="+url.QueryEscape(s.market), &page); err != nil {
		return nil, err
	}
	var out []spTrack
	for _, t := range page.Items {
		if spotifyID.MatchString(t.ID) && len(out) < spMaxSeeds {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return nil, recommend.ErrNoMatch
	}
	return out, nil
}

// mixQuery turns a mix seed into seeds the official endpoint accepts.
func (s *Spotify) mixQuery(ctx context.Context, mix string) (url.Values, error) {
	kind, seed, err := parseMix(mix)
	if err != nil {
		return nil, err
	}
	if err := s.blocked(); err != nil {
		return nil, err // before spending requests on seeds for it
	}
	switch kind {
	case "track":
		return url.Values{"seed_tracks": {seed}}, nil
	case "artist":
		return url.Values{"seed_artists": {seed}}, nil
	case "isrc":
		t, err := s.trackByISRC(ctx, seed)
		if err != nil {
			return nil, err
		}
		return url.Values{"seed_tracks": {t.ID}}, nil
	default:
		tracks, err := s.albumTracks(ctx, seed)
		if err != nil {
			return nil, err
		}
		var ids []string
		for _, t := range tracks {
			ids = append(ids, t.ID)
		}
		return url.Values{"seed_tracks": {strings.Join(ids, ",")}}, nil
	}
}

func (s *Spotify) search(ctx context.Context, query string, limit int) ([]spTrack, error) {
	var data struct {
		Tracks struct {
			Items []spTrack `json:"items"`
		} `json:"tracks"`
	}
	err := s.get(ctx, "/search?type=track&limit="+strconv.Itoa(limit)+"&market="+url.QueryEscape(s.market)+"&q="+url.QueryEscape(query), &data)
	return data.Tracks.Items, err
}

func (s *Spotify) trackByISRC(ctx context.Context, isrc string) (spTrack, error) {
	found, err := s.search(ctx, "isrc:"+strings.ToUpper(strings.ReplaceAll(isrc, "-", "")), 1)
	if err != nil {
		return spTrack{}, err
	}
	if len(found) == 0 || !spotifyID.MatchString(found[0].ID) {
		return spTrack{}, recommend.ErrNoMatch
	}
	return found[0], nil
}

// blocked returns why the recommendations endpoint is being left alone.
func (s *Spotify) blocked() error {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	wait := time.Until(s.recBlocked)
	if wait <= 0 {
		return nil
	}
	var refused *recommend.UnavailableError
	if errors.As(s.recReason, &refused) {
		return &recommend.UnavailableError{Reason: refused.Reason, RetryAfter: wait}
	}
	return &recommend.RateLimitError{RetryAfter: wait}
}

func (s *Spotify) block(err error, wait time.Duration) error {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	s.recBlocked, s.recReason = time.Now().Add(wait), err
	return err
}

// recommendations asks the official endpoint.
func (s *Spotify) recommendations(ctx context.Context, q url.Values) ([]spTrack, error) {
	if err := s.blocked(); err != nil {
		return nil, err
	}
	if q.Get("market") == "" {
		q.Set("market", s.market)
	}
	var data struct {
		Tracks []spTrack `json:"tracks"`
	}
	err := s.get(ctx, "/recommendations?"+q.Encode(), &data)
	var api *apiError
	if errors.As(err, &api) {
		switch api.Status {
		// A restricted application is answered with 404 as well as 403, so here
		// "not found" means the endpoint and not one of the seeds.
		case http.StatusForbidden, http.StatusNotFound:
			return nil, s.block(&recommend.UnavailableError{
				Reason:     fmt.Sprintf("Spotify does not allow this application to use its recommendations endpoint (HTTP %d); it is restricted to applications with extended access, and a refresh token does not grant it", api.Status),
				RetryAfter: refusedRetry,
			}, refusedRetry)
		case http.StatusTooManyRequests:
			wait := recommend.ParseRetryAfter(api.RetryAfter, time.Now())
			return nil, s.block(&recommend.RateLimitError{RetryAfter: wait}, wait)
		case http.StatusBadRequest:
			return nil, fmt.Errorf("%w (Spotify rejected the seeds)", recommend.ErrNoMatch)
		}
	}
	if err != nil {
		return nil, err
	}
	out := data.Tracks[:0]
	for _, t := range data.Tracks {
		if spotifyID.MatchString(t.ID) && !t.IsLocal {
			out = append(out, t)
		}
	}
	return out, nil
}

// loadRecommendations answers sprec: from Spotify alone. Service.loadSprec adds
// the fallback, which a spprev:sprec: load goes without: only Spotify has its
// previews.
func (s *Spotify) loadRecommendations(ctx context.Context, query string, maxTracks int, encode func(spTrack) (*protocol.Track, error)) (protocol.LoadResult, error) {
	empty := protocol.LoadResult{LoadType: "empty"}
	var q url.Values
	var err error
	if mix, ok := strings.CutPrefix(query, "mix:"); ok {
		q, err = s.mixQuery(ctx, mix)
	} else {
		q, err = spRecommendationQuery(query)
	}
	if errors.Is(err, recommend.ErrNoMatch) {
		return empty, nil
	}
	if err != nil {
		return protocol.LoadResult{}, err
	}
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil {
		limit = spDefaultRecommendations
	}
	q.Set("limit", strconv.Itoa(min(limit, maxTracks)))
	found, err := s.recommendations(ctx, q)
	if errors.Is(err, recommend.ErrNoMatch) {
		return empty, nil
	}
	var limited *recommend.RateLimitError
	if errors.As(err, &limited) {
		return protocol.LoadResult{}, fmt.Errorf("Spotify recommendations are %w", err)
	}
	if err != nil {
		return protocol.LoadResult{}, err
	}
	tracks := make([]*protocol.Track, 0, len(found))
	for _, t := range found {
		v, err := encode(t)
		if err != nil {
			return protocol.LoadResult{}, err
		}
		tracks = append(tracks, v)
	}
	if len(tracks) == 0 {
		return empty, nil
	}
	return protocol.LoadResult{LoadType: "playlist", Data: protocol.Playlist{
		Info:       protocol.PlaylistInfo{Name: "Spotify Recommendations", SelectedTrack: -1},
		PluginInfo: protocol.Object{"type": "recommendations", "totalTracks": len(tracks)},
		Tracks:     tracks,
	}}, nil
}

// spotifyPreview encodes a track as its preview. The clip address is carried in
// the encoded track the way LavaSrc carries it, because a client may play the
// track long after this load and Spotify would have to be asked again.
func spotifyPreview(t spTrack) (*protocol.Track, error) {
	info := spotifyInfo(t)
	info.Length = spPreviewLength
	ext := protocol.Extension{AlbumName: t.Album.Name, AlbumURL: t.Album.ExternalURLs.Spotify, PreviewURL: t.PreviewURL, IsPreview: true}
	if len(t.Artists) > 0 {
		ext.ArtistURL = t.Artists[0].ExternalURLs.Spotify
	}
	r, err := protocol.EncodeExtended(info, ext)
	if err != nil {
		return nil, err
	}
	r.PluginInfo["playbackSource"] = "spotify-preview"
	r.PluginInfo["albumName"] = t.Album.Name
	r.PluginInfo["previewUrl"] = t.PreviewURL
	r.PluginInfo["isPreview"] = true
	return r, nil
}

var errNoPreview = errors.New("Spotify offers no preview for this application or track")

// loadPreviews serves spprev:. Spotify withholds previews from many
// applications, so a track without one is left out instead of failing later.
func (s *Spotify) loadPreviews(ctx context.Context, id string, searchLimit, maxTracks int) (protocol.LoadResult, error) {
	if strings.HasPrefix(id, "spprev:") {
		return protocol.LoadResult{}, errors.New("spprev: cannot be repeated")
	}
	r, err := s.load(ctx, id, searchLimit, maxTracks, spotifyPreview)
	if err != nil {
		return r, err
	}
	playable := func(tracks []*protocol.Track) []*protocol.Track {
		out := make([]*protocol.Track, 0, len(tracks))
		for _, t := range tracks {
			if t.PluginInfo["previewUrl"] != "" {
				out = append(out, t)
			}
		}
		return out
	}
	kept := 0
	switch data := r.Data.(type) {
	case nil:
		return r, nil
	case *protocol.Track:
		kept = len(playable([]*protocol.Track{data}))
	case []*protocol.Track:
		data = playable(data)
		r.Data, kept = data, len(data)
	case protocol.Playlist:
		total := len(data.Tracks)
		data.Tracks = playable(data.Tracks)
		kept = len(data.Tracks)
		data.PluginInfo["withoutPreview"] = total - kept
		r.Data = data
	}
	if kept == 0 {
		return protocol.LoadResult{}, errNoPreview
	}
	return r, nil
}

// openSpotifyPreview plays the clip itself. The address comes from an encoded
// track, which a client can write, so only Spotify's own CDN is accepted.
func (s *Service) openSpotifyPreview(ctx context.Context, raw string) (io.ReadCloser, error) {
	if raw == "" {
		return nil, errNoPreview
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !strings.HasSuffix(strings.ToLower(u.Hostname()), ".scdn.co") {
		return nil, errors.New("the preview address is not one of Spotify's")
	}
	body, err := s.openSeekable(ctx, raw, nil)
	if err != nil {
		return nil, err
	}
	return body, nil
}
