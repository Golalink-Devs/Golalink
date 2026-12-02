package source

import (
	"cmp"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golalink/internal/netguard"
	"golalink/internal/protocol"
)

const (
	bilibiliAPI       = "https://api.bilibili.com"
	bilibiliWeb       = "https://www.bilibili.com/"
	bilibiliUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

var (
	bilibiliBVID      = regexp.MustCompile(`^BV[0-9A-Za-z]{10}$`)
	bilibiliAVID      = regexp.MustCompile(`^av[0-9]+$`)
	bilibiliShortCode = regexp.MustCompile(`^[0-9A-Za-z]+$`)
)

type bilibiliSource struct {
	client   *http.Client
	sessdata string

	mu        sync.Mutex
	wbiKey    string
	wbiExpiry time.Time
}

type bilibiliPage struct {
	CID      int64  `json:"cid"`
	Number   int    `json:"page"`
	Title    string `json:"part"`
	Duration int64  `json:"duration"`
}

type bilibiliVideo struct {
	BVID     string `json:"bvid"`
	Title    string `json:"title"`
	Artwork  string `json:"pic"`
	Uploader struct {
		Name string `json:"name"`
	} `json:"owner"`
	Pages []bilibiliPage `json:"pages"`
}

func bilibiliVideoHost(host string) bool {
	switch host {
	case "bilibili.com", "www.bilibili.com", "m.bilibili.com":
		return true
	default:
		return false
	}
}

func (b *bilibiliSource) doWithoutRedirects(req *http.Request) (*http.Response, error) {
	client := *b.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client.Do(req)
}

// expandShortLink reads the redirect and lets the video parser validate its
// destination. Metadata always comes from the API, so no video page is fetched.
func (b *bilibiliSource) expandShortLink(ctx context.Context, u *url.URL) (*url.URL, error) {
	code := strings.Trim(u.Path, "/")
	if !bilibiliShortCode.MatchString(code) {
		return nil, errors.New("invalid Bilibili short link")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://b23.tv/"+code, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", bilibiliUserAgent)
	res, err := b.doWithoutRedirects(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode < 300 || res.StatusCode >= 400 {
		return nil, fmt.Errorf("Bilibili short link returned HTTP %d", res.StatusCode)
	}
	return res.Location()
}

func (b *bilibiliSource) videoQuery(ctx context.Context, identifier string) (url.Values, int, error) {
	if bilibiliBVID.MatchString(identifier) {
		return url.Values{"bvid": {identifier}}, 1, nil
	}
	u, err := url.Parse(identifier)
	if err != nil || u.User != nil {
		return nil, 0, errors.New("invalid Bilibili video URL")
	}
	if strings.EqualFold(u.Hostname(), "b23.tv") {
		u, err = b.expandShortLink(ctx, u)
		if err != nil {
			return nil, 0, err
		}
	}
	if !bilibiliVideoHost(strings.ToLower(u.Hostname())) || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, 0, errors.New("invalid Bilibili video URL")
	}
	id, ok := strings.CutPrefix(strings.TrimSuffix(u.Path, "/"), "/video/")
	if !ok {
		return nil, 0, errors.New("Bilibili source requires a /video/ link")
	}
	var query url.Values
	switch {
	case bilibiliBVID.MatchString(id):
		query = url.Values{"bvid": {id}}
	case bilibiliAVID.MatchString(id):
		query = url.Values{"aid": {id[2:]}}
	default:
		return nil, 0, errors.New("invalid Bilibili video ID")
	}
	part := 1
	if pages, ok := u.Query()["p"]; ok {
		part, err = strconv.Atoi(pages[0])
		if err != nil || part < 1 {
			return nil, 0, errors.New("Bilibili video part must be a positive integer")
		}
	}
	return query, part, nil
}

func (b *bilibiliSource) load(ctx context.Context, identifier string) (protocol.LoadResult, error) {
	query, part, err := b.videoQuery(ctx, identifier)
	if err != nil {
		return protocol.LoadResult{}, err
	}
	var video bilibiliVideo
	if err := b.getWBI(ctx, "/x/web-interface/wbi/view", query, &video); err != nil {
		return protocol.LoadResult{}, err
	}
	if !bilibiliBVID.MatchString(video.BVID) {
		return protocol.LoadResult{}, errors.New("Bilibili did not return a valid video ID")
	}
	idx := slices.IndexFunc(video.Pages, func(page bilibiliPage) bool { return page.Number == part })
	if idx < 0 || video.Pages[idx].CID <= 0 {
		return protocol.LoadResult{}, fmt.Errorf("Bilibili video has no playable part %d", part)
	}
	page := video.Pages[idx]
	if page.Duration <= 0 {
		return protocol.LoadResult{}, fmt.Errorf("Bilibili video part %d has no duration", part)
	}
	uri := bilibiliWeb + "video/" + video.BVID + "/"
	title := video.Title
	if len(video.Pages) > 1 {
		uri += "?p=" + strconv.Itoa(part)
		if page.Title != "" {
			title += " - " + page.Title
		}
	}
	track, err := protocol.Encode(protocol.TrackInfo{
		Identifier: video.BVID + ":" + strconv.FormatInt(page.CID, 10),
		Title:      title,
		Author:     video.Uploader.Name,
		Length:     page.Duration * 1000,
		IsSeekable: true,
		URI:        &uri,
		ArtworkURL: protocol.String(video.Artwork),
		SourceName: "bilibili",
	})
	return protocol.LoadResult{LoadType: "track", Data: track}, err
}

func (b *bilibiliSource) get(ctx context.Context, endpoint, query string, dst any) error {
	raw := bilibiliAPI + endpoint
	if query != "" {
		raw += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", bilibiliUserAgent)
	req.Header.Set("Referer", bilibiliWeb)
	var res *http.Response
	if b.sessdata == "" {
		res, err = b.client.Do(req)
	} else {
		req.AddCookie(&http.Cookie{Name: "SESSDATA", Value: b.sessdata})
		// Keep the login cookie on the exact HTTPS API origin across redirects.
		res, err = b.doWithoutRedirects(req)
	}
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("Bilibili %s returned HTTP %d", endpoint, res.StatusCode)
	}
	var reply struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&reply); err != nil {
		return fmt.Errorf("decode Bilibili %s response: %w", endpoint, err)
	}
	if reply.Code == -101 && b.sessdata != "" {
		return errors.New("Bilibili rejected the configured SESSDATA session")
	}
	// Anonymous nav requests still return the web signing keys with code -101.
	if reply.Code != 0 && !(endpoint == "/x/web-interface/nav" && reply.Code == -101) {
		return fmt.Errorf("Bilibili %s returned code %d: %s", endpoint, reply.Code, reply.Message)
	}
	return json.Unmarshal(reply.Data, dst)
}

// The WBI permutation and query signature are part of Bilibili's web API.
var bilibiliWBIOrder = [...]int{
	46, 47, 18, 2, 53, 8, 23, 32, 15, 50, 10, 31, 58, 3, 45, 35,
	27, 43, 5, 49, 33, 9, 42, 19, 29, 28, 14, 39, 12, 38, 41, 13,
}

func (b *bilibiliSource) signingKey(ctx context.Context) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if time.Now().Before(b.wbiExpiry) {
		return b.wbiKey, nil
	}
	var nav struct {
		WBI struct {
			Image string `json:"img_url"`
			Sub   string `json:"sub_url"`
		} `json:"wbi_img"`
	}
	if err := b.get(ctx, "/x/web-interface/nav", "", &nav); err != nil {
		return "", err
	}
	image, _ := strings.CutSuffix(path.Base(nav.WBI.Image), ".png")
	sub, _ := strings.CutSuffix(path.Base(nav.WBI.Sub), ".png")
	if len(image) != 32 || len(sub) != 32 {
		return "", errors.New("Bilibili did not return valid WBI keys")
	}
	key := image + sub
	var mixed [len(bilibiliWBIOrder)]byte
	for i, index := range bilibiliWBIOrder {
		mixed[i] = key[index]
	}
	b.wbiKey, b.wbiExpiry = string(mixed[:]), time.Now().Add(time.Hour)
	return b.wbiKey, nil
}

func signBilibiliQuery(query url.Values, key string, now time.Time) string {
	query.Set("wts", strconv.FormatInt(now.Unix(), 10))
	// The caller supplies only IDs, numbers and fixed API parameter values.
	encoded := query.Encode()
	sum := md5.Sum([]byte(encoded + key))
	return encoded + "&w_rid=" + hex.EncodeToString(sum[:])
}

func (b *bilibiliSource) getWBI(ctx context.Context, endpoint string, query url.Values, dst any) error {
	key, err := b.signingKey(ctx)
	if err != nil {
		return err
	}
	return b.get(ctx, endpoint, signBilibiliQuery(query, key, time.Now()), dst)
}

type bilibiliDASHAudio struct {
	Bandwidth   int      `json:"bandwidth"`
	BaseURL     string   `json:"baseUrl"`
	BaseSnake   string   `json:"base_url"`
	BackupURL   []string `json:"backupUrl"`
	BackupSnake []string `json:"backup_url"`
}

func (b *bilibiliSource) audioURLs(ctx context.Context, bvid, cid string) ([]string, error) {
	query := url.Values{"bvid": {bvid}, "cid": {cid}, "fnval": {"16"}, "fnver": {"0"}}
	if b.sessdata == "" {
		query.Set("gaia_source", "view-card")
	}
	var media struct {
		DASH struct {
			Audio []bilibiliDASHAudio `json:"audio"`
		} `json:"dash"`
	}
	if err := b.getWBI(ctx, "/x/player/wbi/playurl", query, &media); err != nil {
		return nil, err
	}
	slices.SortStableFunc(media.DASH.Audio, func(a, b bilibiliDASHAudio) int {
		return cmp.Compare(b.Bandwidth, a.Bandwidth)
	})
	for _, audio := range media.DASH.Audio {
		var urls []string
		candidates := slices.Concat([]string{audio.BaseURL, audio.BaseSnake}, audio.BackupURL, audio.BackupSnake)
		for _, raw := range candidates {
			if strings.HasPrefix(raw, "https://") && netguard.ValidateURL(raw) == nil && !slices.Contains(urls, raw) {
				urls = append(urls, raw)
			}
		}
		if len(urls) > 0 {
			return urls, nil
		}
	}
	return nil, errors.New("Bilibili did not return a DASH audio stream")
}

func (s *Service) openBilibili(ctx context.Context, identifier string) (io.ReadCloser, error) {
	bvid, cid, _ := strings.Cut(identifier, ":")
	if n, err := strconv.ParseInt(cid, 10, 64); !bilibiliBVID.MatchString(bvid) || err != nil || n <= 0 {
		return nil, errors.New("invalid Bilibili track identifier")
	}
	headers := map[string]string{"User-Agent": bilibiliUserAgent, "Referer": bilibiliWeb + "video/" + bvid + "/"}
	var urls []string
	return s.openTrackMedia(ctx, func(resolveCtx context.Context) (string, map[string]string, error) {
		if len(urls) == 0 {
			var err error
			urls, err = s.bilibili.audioURLs(resolveCtx, bvid, cid)
			if err != nil {
				return "", nil, err
			}
		}
		raw := urls[0]
		urls = urls[1:]
		return raw, headers, nil
	})
}
