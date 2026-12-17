package source

import (
	"context"
	"encoding/json"
	"github.com/G74v3Dw31137/potter"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"golalink/internal/config"
)

func TestInnerTubePlayerSendsPoToken(t *testing.T) {
	const token = "MnQ-token_value=="
	const visitor = "CgtWaXNpdG9y%3D%3D"
	const stream = "https://rr1---sn-example.googlevideo.com/videoplayback?itag=18&expire=1"
	transport := bilibiliTestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/youtubei/v1/player" {
			t.Fatalf("unexpected request: %s", r.URL)
		}
		if got := r.Header.Get("X-Goog-Visitor-Id"); got != visitor {
			t.Errorf("X-Goog-Visitor-Id = %q", got)
		}
		var body struct {
			Context struct {
				Client struct {
					VisitorData string `json:"visitorData"`
				} `json:"client"`
			} `json:"context"`
			ServiceIntegrityDimensions struct {
				PoToken string `json:"poToken"`
			} `json:"serviceIntegrityDimensions"`
		}
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &body); err != nil {
			t.Fatal(err)
		}
		if body.Context.Client.VisitorData != visitor || body.ServiceIntegrityDimensions.PoToken != token {
			t.Errorf("unexpected player body: %s", b)
		}
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"playabilityStatus":{"status":"OK"},"videoDetails":{"videoId":"dQw4w9WgXcQ"},"streamingData":{"formats":[{"itag":18,"url":"`+stream+`","mimeType":"video/mp4; codecs=\"avc1.42001E, mp4a.40.2\""}]}}`)
		res := w.Result()
		res.Request = r
		return res, nil
	})
	c := config.Default()
	c.YTDLPEnabled = false
	c.YoutubePoToken = token
	c.YoutubeVisitorData = visitor
	s := New(c)
	t.Cleanup(s.Close)
	s.HTTP.Transport = transport

	raw, _, err := s.itMediaURL(t.Context(), "dQw4w9WgXcQ")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if q := u.Query(); q.Get("pot") != token || q.Get("itag") != "18" || u.Host != "rr1---sn-example.googlevideo.com" {
		t.Fatalf("unexpected stream URL %s", raw)
	}
	if got := s.itWithPoToken(stream + "&pot=existing"); got != stream+"&pot=existing" {
		t.Fatalf("an existing pot was replaced: %s", got)
	}

	arg := s.ytdlpPoTokenArg()
	for _, want := range []string{"youtube:po_token=web.gvs+" + token, "mweb.player+" + token, ";visitor_data=" + visitor, ";player_skip=webpage,configs"} {
		if !strings.Contains(arg, want) {
			t.Fatalf("yt-dlp argument %q lacks %q", arg, want)
		}
	}
}

func TestInnerTubeWithoutPoTokenSendsNothing(t *testing.T) {
	s := New(config.Default())
	t.Cleanup(s.Close)
	if _, ok := s.itContext(itClientDefaults[0], "1")["client"].(map[string]any)["visitorData"]; ok {
		t.Fatal("visitorData sent without configuration")
	}
	const raw = "https://example.googlevideo.com/videoplayback?itag=18"
	if s.itWithPoToken(raw) != raw || s.ytdlpPoTokenArg() != "" {
		t.Fatal("PoToken applied without configuration")
	}
	for _, a := range s.ytdlpArgs() {
		if a == "--extractor-args" {
			t.Fatal("yt-dlp given extractor arguments without configuration")
		}
	}
}

func TestYtdlpAutomaticPoTokenAndCookies(t *testing.T) {
	c := config.Default()
	c.YoutubePoTokenProvider = "http://pot-provider:4416"
	c.YoutubeCookies = "/secrets/youtube cookies.txt"
	s := New(c)
	t.Cleanup(s.Close)
	args := s.ytdlpArgs()
	joined := strings.Join(args, "|")
	for _, want := range []string{"--cookies|/secrets/youtube cookies.txt", "--extractor-args|youtubepot-bgutilhttp:base_url=http://pot-provider:4416", "--extractor-args|youtube:player_client=mweb,tv,web_safari"} {
		if !strings.Contains(joined, want) {
			t.Errorf("arguments %q missing %q", joined, want)
		}
	}
}

type fakePotClient struct{}

func (fakePotClient) Tokens(_ context.Context, id string) (potter.Tokens, error) {
	return potter.Tokens{Player: "player-" + id, GVS: "stream-token", VisitorData: "visitor", ClientVersion: "2.20261201.00.00"}, nil
}
func (fakePotClient) Close() error { return nil }

func TestAutomaticPoTokenPlayerAndStream(t *testing.T) {
	c := config.Default()
	s := New(c)
	_ = s.potClient.Close()
	s.potClient = fakePotClient{}
	t.Cleanup(s.Close)
	s.HTTP.Transport = bilibiliTestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/watch" {
			w := httptest.NewRecorder()
			_, _ = io.WriteString(w, `{"STS":20802001}`)
			res := w.Result()
			res.Request = r
			return res, nil
		}
		if r.Header.Get("X-Goog-Visitor-Id") != "visitor" || r.Header.Get("User-Agent") != potter.UserAgent {
			t.Fatal("incorrect MWEB identity")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		playback := body["playbackContext"].(map[string]any)["contentPlaybackContext"].(map[string]any)
		if playback["signatureTimestamp"] != float64(20802001) {
			t.Fatal("missing signature timestamp")
		}
		token := body["serviceIntegrityDimensions"].(map[string]any)["poToken"]
		if token != "player-dQw4w9WgXcQ" {
			t.Fatalf("player token %v", token)
		}
		w := httptest.NewRecorder()
		_, _ = io.WriteString(w, `{"playabilityStatus":{"status":"OK"},"streamingData":{"formats":[{"url":"https://media.example/audio?x=1","mimeType":"audio/mp4"}]}}`)
		res := w.Result()
		res.Request = r
		return res, nil
	})
	raw, headers, err := s.itAutoPoMediaURL(t.Context(), "dQw4w9WgXcQ")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Query().Get("pot") != "stream-token" || headers["User-Agent"] != potter.UserAgent {
		t.Fatalf("incorrect stream token or identity: %v", err)
	}
}
