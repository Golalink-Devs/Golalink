package source

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"golalink/internal/config"
	"golalink/internal/protocol"
)

// AppleMusic reads song metadata only. Service.Open finds the audio on YouTube.
type AppleMusic struct {
	client                     *http.Client
	baseURL, token, storefront string
}

func newAppleMusic(client *http.Client, c config.Config) *AppleMusic {
	base := "https://itunes.apple.com"
	if c.AppleMusicDeveloperToken != "" {
		base = "https://api.music.apple.com"
	}
	return &AppleMusic{client: client, baseURL: base, token: c.AppleMusicDeveloperToken, storefront: c.AppleMusicStorefront}
}

var (
	amID         = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	amPlaylistID = regexp.MustCompile(`^pl\.[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
)

func appleMusicHost(host string) bool {
	return host == "music.apple.com" || strings.HasSuffix(host, ".music.apple.com")
}

type amRef struct {
	kind, storefront, id string
}

func parseAppleMusicRef(input, storefront string) (amRef, error) {
	if term, ok := strings.CutPrefix(input, "amsearch:"); ok {
		if !config.ValidAppleMusicStorefront(storefront) {
			return amRef{}, errors.New("invalid Apple Music storefront")
		}
		term = strings.TrimSpace(term)
		if term == "" {
			return amRef{}, errors.New("Apple Music search query is empty")
		}
		return amRef{"search", strings.ToLower(storefront), term}, nil
	}
	u, err := url.Parse(input)
	if err != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || !appleMusicHost(strings.ToLower(u.Hostname())) {
		return amRef{}, errors.New("invalid Apple Music URL")
	}
	// The optional slug is descriptive, never part of the API request.
	parts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	if (len(parts) != 3 && len(parts) != 4) || !config.ValidAppleMusicStorefront(parts[0]) || parts[2] == "" {
		return amRef{}, errors.New("expected an Apple Music storefront and song, album, playlist or artist link")
	}
	ref := amRef{parts[1], strings.ToLower(parts[0]), parts[len(parts)-1]}
	switch ref.kind {
	case "playlist":
		if !amPlaylistID.MatchString(ref.id) {
			return amRef{}, errors.New("invalid Apple Music playlist ID")
		}
	case "song", "album", "artist":
		if !amID.MatchString(ref.id) {
			return amRef{}, errors.New("invalid Apple Music ID")
		}
	default:
		return amRef{}, errors.New("unsupported Apple Music link")
	}
	if ref.kind == "album" {
		query, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			return amRef{}, errors.New("invalid Apple Music album query")
		}
		if ids, ok := query["i"]; ok {
			if len(ids) != 1 || !amID.MatchString(ids[0]) {
				return amRef{}, errors.New("invalid Apple Music song ID")
			}
			ref.kind, ref.id = "song", ids[0]
		}
	}
	return ref, nil
}

func (a *AppleMusic) get(ctx context.Context, raw string, dest any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return errors.New("invalid Apple Music request")
	}
	req.Header.Set("Accept", "application/json")
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	// Keep netguard's transport, but never redirect the bearer header, even
	// to a subdomain. Only explicit, same-origin pagination links are followed.
	client := *a.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		// Transport errors can quote a malformed Location or a paging URL.
		if a.token != "" && strings.Contains(err.Error(), a.token) {
			return errors.New("Apple Music metadata request failed")
		}
		return err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return newAPIError(res, "Apple Music resource not found (HTTP 404)")
	case http.StatusUnauthorized, http.StatusForbidden:
		if a.token != "" {
			return newAPIError(res, fmt.Sprintf("Apple Music returned HTTP %d (check developer token and permissions)", res.StatusCode))
		}
		return newAPIError(res, fmt.Sprintf("iTunes returned HTTP %d", res.StatusCode))
	case http.StatusTooManyRequests:
		return newAPIError(res, "Apple Music rate limited (HTTP 429)")
	default:
		return newAPIError(res, fmt.Sprintf("Apple Music returned HTTP %d", res.StatusCode))
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(dest); err != nil {
		return errors.New("invalid Apple Music metadata response")
	}
	return nil
}

type amAttributes struct {
	Name     string `json:"name"`
	Artist   string `json:"artistName"`
	Album    string `json:"albumName"`
	Duration int64  `json:"durationInMillis"`
	URL      string `json:"url"`
	ISRC     string `json:"isrc"`
	Artwork  struct {
		URL string `json:"url"`
	} `json:"artwork"`
}

type amList struct {
	name, cover string
	tracks      []*protocol.Track
	truncated   bool
}

// Both APIs report milliseconds. Count only usable songs towards the limit.
func (l *amList) add(ref amRef, limit int, id string, song amAttributes) {
	if !amID.MatchString(id) || (ref.kind == "song" && id != ref.id) || song.Name == "" || song.Duration < 0 {
		return
	}
	if len(l.tracks) >= limit {
		l.truncated = true
		return
	}
	if ref.kind == "album" {
		song.Album = cmp.Or(song.Album, l.name)
		song.Artwork.URL = cmp.Or(song.Artwork.URL, l.cover)
	}
	uri := cmp.Or(song.URL, "https://music.apple.com/"+ref.storefront+"/song/"+id)
	art := strings.ReplaceAll(song.Artwork.URL, "{w}x{h}", "600x600")
	track, err := protocol.Encode(protocol.TrackInfo{
		Identifier: id,
		Title:      song.Name,
		Author:     cmp.Or(song.Artist, "Unknown artist"),
		Length:     song.Duration,
		IsSeekable: true,
		SourceName: "applemusic",
		URI:        protocol.String(uri),
		ArtworkURL: protocol.String(art),
		ISRC:       protocol.String(song.ISRC),
	})
	if err != nil {
		return
	}
	track.PluginInfo["playbackSource"] = "youtube-search-match"
	if song.Album != "" {
		track.PluginInfo["albumName"] = song.Album
	}
	if ref.kind != "song" && ref.kind != "search" {
		track.PluginInfo["appleMusicType"] = ref.kind
	}
	l.tracks = append(l.tracks, track)
}

// iTunes returns a single, unpaged results array. Album and artist lookups
// include the parent object before the songs, in the store's own order.
func (a *AppleMusic) itunes(ctx context.Context, ref amRef, limit int) (amList, error) {
	const maxResults = 200
	path := "/lookup"
	q := url.Values{"country": {strings.ToUpper(ref.storefront)}}
	switch ref.kind {
	case "playlist":
		return amList{}, errors.New("Apple Music catalog playlists require an Apple Music API developer token (set appleMusicDeveloperToken or GOLALINK_APPLE_MUSIC_DEVELOPER_TOKEN)")
	case "search":
		path = "/search"
		q.Set("media", "music")
		q.Set("entity", "song")
		q.Set("term", ref.id)
		q.Set("limit", strconv.Itoa(min(limit, maxResults)))
	case "song":
		q.Set("id", ref.id)
	default:
		q.Set("id", ref.id)
		q.Set("entity", "song")
		// Request one extra song, where possible, to detect truncation.
		q.Set("limit", strconv.Itoa(min(limit+1, maxResults)))
	}
	var reply struct {
		Error string `json:"errorMessage"`
		Items []struct {
			Wrapper  string      `json:"wrapperType"`
			Kind     string      `json:"kind"`
			ID       json.Number `json:"trackId"`
			Name     string      `json:"trackName"`
			Artist   string      `json:"artistName"`
			Album    string      `json:"collectionName"`
			Count    int         `json:"trackCount"`
			Duration int64       `json:"trackTimeMillis"`
			URL      string      `json:"trackViewUrl"`
			Cover    string      `json:"artworkUrl100"`
			Small    string      `json:"artworkUrl60"`
			ISRC     string      `json:"isrc"`
		} `json:"results"`
	}
	if err := a.get(ctx, a.baseURL+path+"?"+q.Encode(), &reply); err != nil {
		return amList{}, err
	}
	if reply.Error != "" || reply.Items == nil {
		return amList{}, errors.New("iTunes metadata request failed")
	}
	var list amList
	for _, item := range reply.Items {
		switch {
		case item.Wrapper == "collection" && ref.kind == "album":
			list.name, list.cover = item.Album, cmp.Or(item.Cover, item.Small)
			// At the public API cap we can't ask for a lookahead song.
			if item.Count > maxResults && len(reply.Items)-1 == maxResults {
				list.truncated = true
			}
		case item.Wrapper == "artist" && ref.kind == "artist":
			list.name = item.Artist
		case item.Kind == "song":
			song := amAttributes{Name: item.Name, Artist: item.Artist, Album: item.Album, Duration: item.Duration, URL: item.URL, ISRC: item.ISRC}
			song.Artwork.URL = cmp.Or(item.Cover, item.Small)
			list.add(ref, limit, item.ID.String(), song)
		}
	}
	return list, nil
}

// The catalog embeds the first track page in a relationship (albums and
// playlists), a view (artists), or results.songs (search). Subsequent
// relationship and view requests return a page directly.
type amPage struct {
	Next string `json:"next"`
	Data []struct {
		ID            string       `json:"id"`
		Type          string       `json:"type"`
		Attributes    amAttributes `json:"attributes"`
		Relationships struct {
			Tracks amPage `json:"tracks"`
		} `json:"relationships"`
		Views struct {
			TopSongs amPage `json:"top-songs"`
		} `json:"views"`
	} `json:"data"`
}

func (a *AppleMusic) catalog(ctx context.Context, ref amRef, limit int) (amList, error) {
	path := "/v1/catalog/" + ref.storefront + "/"
	switch ref.kind {
	case "search":
		path += "search?types=songs&limit=" + strconv.Itoa(min(limit, 25)) + "&term=" + url.QueryEscape(ref.id)
	case "artist":
		path += "artists/" + ref.id + "?views=top-songs"
	case "song":
		path += "songs/" + ref.id
	default:
		path += ref.kind + "s/" + ref.id + "?include=tracks"
	}
	endpoint, err := url.Parse(a.baseURL + path)
	if err != nil {
		return amList{}, err
	}
	var list amList
	seen := make(map[string]bool)
	for {
		raw := endpoint.String()
		if seen[raw] {
			return amList{}, errors.New("repeated Apple Music paging link")
		}
		seen[raw] = true
		var reply struct {
			amPage
			Results *struct {
				Songs amPage `json:"songs"`
			} `json:"results"`
			Errors []json.RawMessage `json:"errors"`
		}
		if err := a.get(ctx, raw, &reply); err != nil {
			return amList{}, err
		}
		if len(reply.Errors) != 0 {
			return amList{}, errors.New("Apple Music catalog request failed")
		}
		page := reply.amPage
		if ref.kind == "search" {
			if reply.Results != nil {
				page = reply.Results.Songs
			} else if page.Data == nil {
				return amList{}, errors.New("invalid Apple Music search response")
			}
		} else if len(seen) == 1 && ref.kind != "song" {
			if len(page.Data) == 0 {
				return amList{}, errors.New("Apple Music resource not found")
			}
			parent := page.Data[0]
			list.name, list.cover = parent.Attributes.Name, parent.Attributes.Artwork.URL
			page = parent.Relationships.Tracks
			if ref.kind == "artist" {
				page = parent.Views.TopSongs
			}
		}
		for _, item := range page.Data {
			if item.Type == "songs" {
				list.add(ref, limit, item.ID, item.Attributes)
			}
		}
		if page.Next == "" || ref.kind == "song" {
			break
		}
		if len(list.tracks) >= limit {
			list.truncated = true
			break
		}
		next, err := endpoint.Parse(page.Next)
		if err != nil || next.User != nil || next.Scheme != endpoint.Scheme || !strings.EqualFold(next.Host, endpoint.Host) {
			return amList{}, errors.New("unexpected Apple Music paging origin")
		}
		endpoint = next
	}
	return list, nil
}

func (a *AppleMusic) Load(ctx context.Context, input string, searchLimit, maxTracks int) (protocol.LoadResult, error) {
	ref, err := parseAppleMusicRef(input, a.storefront)
	if err != nil {
		return protocol.LoadResult{}, err
	}
	limit := maxTracks
	if ref.kind == "search" {
		limit = searchLimit
	} else if ref.kind == "song" {
		limit = 1
	}
	var list amList
	if a.token == "" {
		list, err = a.itunes(ctx, ref, limit)
	} else {
		list, err = a.catalog(ctx, ref, limit)
	}
	if err != nil {
		return protocol.LoadResult{}, err
	}
	if len(list.tracks) == 0 {
		if ref.kind == "search" {
			return protocol.LoadResult{LoadType: "empty"}, nil
		}
		return protocol.LoadResult{}, fmt.Errorf("Apple Music %s has no usable songs in this storefront", ref.kind)
	}
	switch ref.kind {
	case "song":
		return protocol.LoadResult{LoadType: "track", Data: list.tracks[0]}, nil
	case "search":
		return protocol.LoadResult{LoadType: "search", Data: list.tracks}, nil
	case "artist":
		list.name = cmp.Or(list.name, list.tracks[0].Info.Author) + " top tracks"
	}
	return protocol.LoadResult{LoadType: "playlist", Data: protocol.Playlist{
		Info:       protocol.PlaylistInfo{Name: cmp.Or(list.name, "Apple Music "+ref.kind), SelectedTrack: -1},
		PluginInfo: protocol.Object{"type": ref.kind, "truncated": list.truncated},
		Tracks:     list.tracks,
	}}, nil
}
