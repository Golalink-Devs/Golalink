package source

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golalink/internal/config"
	"golalink/internal/protocol"
)

type bilibiliTestTransport func(*http.Request) (*http.Response, error)

func (f bilibiliTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBilibiliLoadsPartAndOpensDASHAudio(t *testing.T) {
	const bvid = "BV1rp4y1e745"
	const videoURL = bilibiliWeb + "video/" + bvid + "/"
	const audio = "example DASH audio bytes"
	var views, navs, playURLs, primaryRequests int
	transport := bilibiliTestTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.URL.Host + r.URL.Path {
		case "b23.tv/example":
			w.Header().Set("Location", videoURL+"?p=2&share_source=copy_web")
			w.WriteHeader(http.StatusFound)
		case "api.bilibili.com/x/web-interface/wbi/view":
			views++
			q := r.URL.Query()
			if (q.Get("bvid") != bvid && q.Get("aid") != "1234") || len(q.Get("w_rid")) != 32 {
				t.Errorf("unexpected view query: %s", r.URL.RawQuery)
			}
			fmt.Fprintf(w, `{"code":0,"data":{"bvid":%q,"title":"Video","owner":{"name":"Uploader"},"pic":"https://i0.hdslb.com/image.jpg","pages":[{"page":1,"cid":11,"part":"Intro","duration":7},{"page":2,"cid":42,"part":"Main","duration":82}]}}`, bvid)
		case "api.bilibili.com/x/web-interface/nav":
			navs++
			fmt.Fprint(w, `{"code":-101,"data":{"wbi_img":{"img_url":"https://i0.hdslb.com/bfs/wbi/7cd084941338484aae1ad9425b84077c.png","sub_url":"https://i0.hdslb.com/bfs/wbi/4932caff0ff746eab6f01bf08b70ac45.png"}}}`)
		case "api.bilibili.com/x/player/wbi/playurl":
			playURLs++
			q := r.URL.Query()
			if q.Get("bvid") != bvid || q.Get("cid") != "42" || q.Get("fnval") != "16" || q.Get("wts") == "" || len(q.Get("w_rid")) != 32 {
				t.Errorf("unexpected playurl query: %s", r.URL.RawQuery)
			}
			if playURLs == 1 {
				fmt.Fprint(w, `{"code":0,"data":{"dash":{"video":[{"bandwidth":9999,"baseUrl":"https://cdn.bilivideo.com/video.m4s"}],"audio":[{"bandwidth":64000,"baseUrl":"https://cdn.bilivideo.com/low.m4s"},{"bandwidth":192000,"base_url":"https://cdn.bilivideo.com/primary.m4s","backup_url":["https://cdn.bilivideo.com/backup.m4s"]}]}}}`)
			} else {
				fmt.Fprint(w, `{"code":0,"data":{"dash":{"audio":[{"bandwidth":192000,"baseUrl":"https://cdn.bilivideo.com/fresh.m4s"}]}}}`)
			}
		case "cdn.bilivideo.com/primary.m4s":
			primaryRequests++
			w.WriteHeader(http.StatusForbidden)
		case "cdn.bilivideo.com/backup.m4s", "cdn.bilivideo.com/fresh.m4s":
			if r.Header.Get("Referer") != videoURL || r.Header.Get("User-Agent") != bilibiliUserAgent || r.Header.Get("Range") == "" {
				t.Errorf("unexpected media headers: %v", r.Header)
			}
			http.ServeContent(w, r, "audio.m4s", time.Time{}, strings.NewReader(audio))
		default:
			return nil, fmt.Errorf("unexpected request: %s", r.URL)
		}
		res := w.Result()
		res.Request = r
		return res, nil
	})
	c := config.Default()
	c.YTDLPEnabled = false
	s := New(c)
	t.Cleanup(s.Close)
	s.HTTP.Transport = transport

	for _, input := range []string{bvid, "http://m.bilibili.com/video/av1234", videoURL + "?p=1"} {
		result, err := s.Load(t.Context(), input)
		if err != nil {
			t.Fatal(err)
		}
		if track, ok := result.Data.(*protocol.Track); !ok || track.Info.Identifier != bvid+":11" {
			t.Fatalf("load %q: unexpected result %+v", input, result)
		}
	}
	if _, err := s.Load(t.Context(), videoURL+"?p=3"); err == nil {
		t.Fatal("loading a missing part succeeded")
	}
	result, err := s.Load(t.Context(), "https://b23.tv/example")
	if err != nil {
		t.Fatal(err)
	}
	track, ok := result.Data.(*protocol.Track)
	if result.LoadType != "track" || !ok {
		t.Fatalf("unexpected load result: %+v", result)
	}
	if playURLs != 0 {
		t.Fatalf("load fetched media: playurl=%d", playURLs)
	}
	track, err = protocol.Decode(track.Encoded)
	if err != nil {
		t.Fatal(err)
	}
	info := track.Info
	if info.SourceName != "bilibili" || info.Identifier != bvid+":42" || info.Title != "Video - Main" || info.Author != "Uploader" || info.Length != 82000 || !info.IsSeekable || info.URI == nil || *info.URI != videoURL+"?p=2" {
		t.Fatalf("unexpected encoded track: %+v", info)
	}

	for range 2 {
		body, err := s.Open(t.Context(), track)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := body.(io.Seeker).Seek(8, io.SeekStart); err != nil {
			body.Close()
			t.Fatal(err)
		}
		got, err := io.ReadAll(body)
		body.Close()
		if err != nil || string(got) != audio[8:] {
			t.Fatalf("audio = %q, error = %v", got, err)
		}
	}
	if views != 5 || playURLs != 2 || navs != 1 || primaryRequests != 1 {
		t.Fatalf("unexpected requests: view=%d playurl=%d nav=%d primary=%d", views, playURLs, navs, primaryRequests)
	}
}

func TestBilibiliWBISignature(t *testing.T) {
	query := url.Values{"foo": {"114"}, "bar": {"514"}, "zab": {"1919810"}}
	got := signBilibiliQuery(query, "ea1db124af3c7062474693fa704f4ff8", time.Unix(1702204169, 0))
	const want = "bar=514&foo=114&wts=1702204169&zab=1919810&w_rid=8f6f2b5b3d485fe1886cec6a0be8c5d4"
	if got != want {
		t.Fatalf("signed query = %q, want %q", got, want)
	}
}
