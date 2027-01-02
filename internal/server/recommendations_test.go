package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golalink/internal/config"
	"golalink/internal/protocol"
	"golalink/internal/recommend"
)

type stubProvider struct {
	answer func(context.Context) (recommend.Batch, error)
}

func (stubProvider) Name() string     { return "deezer" }
func (stubProvider) Source() string   { return "deezer" }
func (stubProvider) MaxSeeds() int    { return 1 }
func (stubProvider) Available() error { return nil }
func (p stubProvider) Recommend(ctx context.Context, _ []*protocol.Track, _ int) (recommend.Batch, error) {
	return p.answer(ctx)
}

func encodedTrack(t *testing.T, id, author, title string) string {
	t.Helper()
	v, err := protocol.Encode(protocol.TrackInfo{SourceName: "deezer", Identifier: id, Author: author, Title: title, Length: 200_000})
	if err != nil {
		t.Fatal(err)
	}
	return v.Encoded
}

func recommendServer(t *testing.T, answer func(context.Context) (recommend.Batch, error)) *Server {
	t.Helper()
	srv := newTestServer(t, nil)
	engine := recommend.New(config.Default().Recommendations, slog.New(slog.NewTextHandler(io.Discard, nil)), stubProvider{answer})
	t.Cleanup(engine.Close)
	srv.deps.Recommend = engine
	return srv
}

func post(ctx context.Context, srv *Server, password string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	if s, ok := body.(string); ok {
		b = []byte(s)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v4/recommendations", strings.NewReader(string(b)))
	req.Header.Set("Authorization", password)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestRecommendationsRoute(t *testing.T) {
	batch := func(context.Context) (recommend.Batch, error) {
		out := recommend.Batch{Strategy: "artist-radio"}
		for _, n := range []string{"One", "Two", "Three"} {
			v, err := protocol.Decode(encodedTrack(t, n, "Artist "+n, n))
			if err != nil {
				return out, err
			}
			out.Tracks = append(out.Tracks, v)
		}
		return out, nil
	}
	srv := recommendServer(t, batch)
	rec := post(t.Context(), srv, "secret", protocol.Object{
		"seedTracks":    []string{encodedTrack(t, "s", "Seeder", "Seed")},
		"excludeTracks": []string{encodedTrack(t, "elsewhere", "Artist Two", "Two (Official Video)")},
		"limit":         5, "providers": []string{"deezer"}, "fallback": false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var got struct {
		Tracks   []protocol.Track `json:"tracks"`
		Provider string           `json:"provider"`
		Fallback map[string]any   `json:"fallback"`
		Attempts []map[string]any `json:"attempts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Tracks) != 2 || got.Tracks[1].Info.Title != "Three" || got.Provider != "deezer" || got.Fallback["used"] != false || got.Attempts[0]["status"] != "ok" {
		t.Errorf("body = %s", rec.Body)
	}
	// A track has everything a Lavalink client builds its own track from.
	v := got.Tracks[0]
	if back, err := protocol.Decode(v.Encoded); err != nil || back.Info.Title != "One" || v.UserData == nil || v.PluginInfo["recommendation"] == nil {
		t.Errorf("track = %+v, %v", v, err)
	}
	// Nothing may have been started on the client's behalf.
	if srv.playerCount.Load() != 0 || len(srv.sessions) != 0 {
		t.Error("a recommendation request touched playback state")
	}

	rec = do(srv, http.MethodGet, "/v4/recommendations/providers", "secret")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"name":"deezer","sourceName":"deezer","enabled":true,"available":true`) {
		t.Errorf("providers: %d %s", rec.Code, rec.Body)
	}
}

func TestRecommendationsWithNothingFound(t *testing.T) {
	srv := recommendServer(t, func(context.Context) (recommend.Batch, error) { return recommend.Batch{}, errors.New("boom") })
	rec := post(t.Context(), srv, "secret", protocol.Object{"seedTracks": []string{encodedTrack(t, "s", "Seeder", "Seed")}})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"tracks":[],"provider":""`) || !strings.Contains(rec.Body.String(), `"message":"boom"`) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestRecommendationsRejectBadRequests(t *testing.T) {
	srv := recommendServer(t, func(context.Context) (recommend.Batch, error) { return recommend.Batch{}, nil })
	seed := encodedTrack(t, "s", "Seeder", "Seed")
	with := func(k string, v any) protocol.Object {
		return protocol.Object{"seedTracks": []string{seed}, k: v}
	}
	many := make([]string, maxExcluded+1)
	for _, tc := range []struct {
		body any
		want string
	}{
		{"{", "invalid JSON"},
		{protocol.Object{}, "seedTracks must hold 1..5"},
		{with("seedTracks", []string{seed, seed, seed, seed, seed, seed}), "seedTracks must hold 1..5"},
		{with("seedTracks", []string{seed, "nope"}), "seedTracks[1]: invalid encoded track"},
		{with("excludeTracks", []string{"nope"}), "excludeTracks[0]: invalid encoded track"},
		{with("excludeTracks", many), "at most 500"},
		{with("limit", 0), "limit must be 1..50"},
		{with("limit", 51), "limit must be 1..50"},
		{with("maxPerArtist", 0), "maxPerArtist"},
		{with("providers", []string{"napster"}), "unknown recommendation provider"},
	} {
		rec := post(t.Context(), srv, "secret", tc.body)
		if got := decodeError(t, rec); rec.Code != 400 || !strings.Contains(got.Message, tc.want) {
			t.Errorf("%v: %d %q, want %q", tc.body, rec.Code, got.Message, tc.want)
		}
	}
	if rec := post(t.Context(), srv, "wrong", with("limit", 1)); rec.Code != 401 {
		t.Errorf("status %d without the password", rec.Code)
	}
}

func TestRecommendationsEndWithTheClient(t *testing.T) {
	entered, stopped := make(chan struct{}), make(chan struct{})
	srv := recommendServer(t, func(ctx context.Context) (recommend.Batch, error) {
		close(entered)
		<-ctx.Done()
		close(stopped)
		return recommend.Batch{}, ctx.Err()
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan *httptest.ResponseRecorder)
	go func() {
		done <- post(ctx, srv, "secret", protocol.Object{"seedTracks": []string{encodedTrack(t, "s", "Seeder", "Seed")}})
	}()
	<-entered
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the provider kept running after the client left")
	}
	if rec := <-done; rec.Body.Len() != 0 {
		t.Errorf("answered a client that had left: %s", rec.Body)
	}
}

func TestRecommendationsCanBeSwitchedOff(t *testing.T) {
	srv := newTestServer(t, nil)
	if rec := post(t.Context(), srv, "secret", "{}"); rec.Code != http.StatusNotImplemented {
		t.Errorf("status = %d, want 501", rec.Code)
	}
	if rec := do(srv, http.MethodGet, "/v4/recommendations/providers", "secret"); rec.Code != http.StatusNotImplemented {
		t.Errorf("status = %d, want 501", rec.Code)
	}
}

// loadStub answers every load with the identifier it was given.
type loadStub struct{}

func (loadStub) Load(_ context.Context, id string) (protocol.LoadResult, error) {
	if id == "fail" {
		return protocol.LoadResult{}, errors.New("nope")
	}
	v, err := protocol.Encode(protocol.TrackInfo{SourceName: "http", Identifier: id, Title: "T", Author: "A"})
	return protocol.LoadResult{LoadType: "track", Data: v}, err
}

// TestLoadTracksIsUnchanged pins the bytes of the route existing clients use.
func TestLoadTracksIsUnchanged(t *testing.T) {
	srv := recommendServer(t, nil)
	srv.deps.Loader = loadStub{}
	v, _ := loadStub{}.Load(t.Context(), "sprec:x")
	encoded := v.Data.(*protocol.Track).Encoded
	for path, want := range map[string]string{
		"/v4/loadtracks?identifier=sprec:x": `{"loadType":"track","data":{"encoded":"` + encoded + `","info":{"identifier":"sprec:x","isSeekable":false,"author":"A","length":0,"isStream":false,"position":0,"title":"T","uri":null,"artworkUrl":null,"isrc":null,"sourceName":"http"},"pluginInfo":{},"userData":{}}}`,
		"/v4/loadtracks?identifier=fail":    `{"loadType":"error","data":{"message":"nope","severity":"common","cause":"golalink.source","causeStackTrace":""}}`,
	} {
		if rec := do(srv, http.MethodGet, path, "secret"); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("%s: %d\n got %s\nwant %s", path, rec.Code, rec.Body, want)
		}
	}
}
