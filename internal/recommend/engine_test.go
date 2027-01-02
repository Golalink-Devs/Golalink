package recommend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golalink/internal/config"
	"golalink/internal/protocol"
)

type fake struct {
	name, source string
	seeds        int
	offline      error
	calls        atomic.Int64
	answer       func(ctx context.Context, seeds []*protocol.Track) (Batch, error)
}

func (f *fake) Name() string     { return f.name }
func (f *fake) Source() string   { return f.source }
func (f *fake) MaxSeeds() int    { return max(1, f.seeds) }
func (f *fake) Available() error { return f.offline }
func (f *fake) Recommend(ctx context.Context, seeds []*protocol.Track, _ int) (Batch, error) {
	f.calls.Add(1)
	return f.answer(ctx, seeds)
}

func track(t testing.TB, source, id, author, title string) *protocol.Track {
	t.Helper()
	v, err := protocol.Encode(info(source, id, author, title, 200_000))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// songs returns n different songs by different artists.
func songs(t testing.TB, source string, n int) []*protocol.Track {
	out := make([]*protocol.Track, n)
	for i := range out {
		out[i] = track(t, source, fmt.Sprintf("%s-%d", source, i), fmt.Sprintf("%s artist %d", source, i), fmt.Sprintf("%s song %d", source, i))
	}
	return out
}

func returns(tracks ...*protocol.Track) func(context.Context, []*protocol.Track) (Batch, error) {
	return func(context.Context, []*protocol.Track) (Batch, error) {
		return Batch{Tracks: tracks, Strategy: "test"}, nil
	}
}

func fails(err error) func(context.Context, []*protocol.Track) (Batch, error) {
	return func(context.Context, []*protocol.Track) (Batch, error) { return Batch{}, err }
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func engine(t testing.TB, mutate func(*config.Recommendations), providers ...*fake) *Engine {
	t.Helper()
	c := config.Default().Recommendations
	c.Priority = nil // keep the order the test lists them in
	if mutate != nil {
		mutate(&c)
	}
	list := make([]Provider, len(providers))
	for i, p := range providers {
		list[i] = p
	}
	e := New(c, quiet, list...)
	t.Cleanup(e.Close)
	return e
}

func ask(t testing.TB, e *Engine, r Request) Result {
	t.Helper()
	res, err := e.Recommend(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func titles(r Result) (out []string) {
	for _, t := range r.Tracks {
		out = append(out, t.Info.Title)
	}
	return out
}

func statuses(r Result) (out []string) {
	for _, a := range r.Attempts {
		out = append(out, a.Provider+":"+string(a.Status))
	}
	return out
}

func equal(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

func TestTheSeedsOwnSourceIsAskedFirst(t *testing.T) {
	a := &fake{name: "a", source: "sa", answer: returns(songs(t, "sa", 3)...)}
	b := &fake{name: "b", source: "sb", answer: returns(songs(t, "sb", 3)...)}
	e := engine(t, nil, a, b)
	r := ask(t, e, Request{Seeds: []*protocol.Track{track(t, "sb", "seed", "X", "Seed")}, Limit: 2, Fallback: true})
	equal(t, "attempts", statuses(r), []string{"b:ok"})
	equal(t, "tracks", titles(r), []string{"sb song 0", "sb song 1"})
	if r.Provider != "b" || r.Fallback.Used || a.calls.Load() != 0 {
		t.Errorf("result = %+v, a was called %d times", r, a.calls.Load())
	}
	want := protocol.Object{"provider": "b", "strategy": "test", "rank": 2, "fallback": false}
	if got := r.Tracks[1].PluginInfo["recommendation"]; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("metadata = %v, want %v", got, want)
	}
	// A source nobody recommends for starts with the first provider set up.
	a.offline = errors.New("no key")
	r = ask(t, e, Request{Seeds: []*protocol.Track{track(t, "http", "seed", "X", "Seed")}, Limit: 1})
	equal(t, "attempts", statuses(r), []string{"b:ok"})
}

func TestFallback(t *testing.T) {
	seed := []*protocol.Track{track(t, "sa", "seed", "X", "Seed")}
	for _, tc := range []struct {
		name   string
		answer func(context.Context, []*protocol.Track) (Batch, error)
		status string
		reason string
	}{
		{"error", fails(errors.New("boom")), "a:error", "error"},
		{"empty", returns(), "a:empty", "empty"},
		{"no match", fails(fmt.Errorf("%w (404)", ErrNoMatch)), "a:noMatch", "noMatch"},
		{"refused", fails(&UnavailableError{"restricted", time.Minute}), "a:unavailable", "unavailable"},
		{"rate limited", fails(&RateLimitError{time.Minute}), "a:rateLimited", "rateLimited"},
		{"too few", returns(songs(t, "sa", 1)...), "a:ok", "insufficientResults"},
		{"only the seed", returns(seed...), "a:ok", "insufficientResults"},
		{"panic", func(context.Context, []*protocol.Track) (Batch, error) { panic("bad json") }, "a:error", "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &fake{name: "a", source: "sa", answer: tc.answer}
			b := &fake{name: "b", source: "sb", answer: returns(songs(t, "sb", 5)...)}
			e := engine(t, nil, a, b)
			r := ask(t, e, Request{Seeds: seed, Limit: 3, Fallback: true})
			equal(t, "attempts", statuses(r), []string{tc.status, "b:ok"})
			if len(r.Tracks) != 3 || r.Fallback != (Fallback{true, true, "a", tc.reason}) {
				t.Errorf("%d tracks, fallback %+v", len(r.Tracks), r.Fallback)
			}
			r = ask(t, e, Request{Seeds: seed, Limit: 3})
			if len(r.Attempts) != 1 || r.Fallback.Used || r.Tracks == nil {
				t.Errorf("without fallback: %+v", r)
			}
		})
	}
}

func TestPreferredProviders(t *testing.T) {
	a := &fake{name: "a", source: "sa", answer: returns(songs(t, "sa", 1)...)}
	b := &fake{name: "b", source: "sb", answer: returns(songs(t, "sb", 1)...)}
	c := &fake{name: "c", source: "sc", answer: returns(songs(t, "sc", 1)...)}
	e := engine(t, func(c *config.Recommendations) { c.Providers = map[string]bool{"b": false} }, a, b, c)
	seeds := []*protocol.Track{track(t, "sa", "seed", "X", "Seed")}
	r := ask(t, e, Request{Seeds: seeds, Limit: 5, Providers: []string{"C", "b", "c"}})
	equal(t, "attempts", statuses(r), []string{"c:ok", "b:disabled"})
	r = ask(t, e, Request{Seeds: seeds, Limit: 5, Providers: []string{"c"}, Fallback: true})
	equal(t, "attempts", statuses(r), []string{"c:ok", "a:ok"})
	if b.calls.Load() != 0 {
		t.Error("a disabled provider was called")
	}
}

func TestPriorityOrdersFallback(t *testing.T) {
	var list []*fake
	for _, n := range []string{"deezer", "youtube", "spotify"} {
		list = append(list, &fake{name: n, source: n, answer: returns()})
	}
	e := engine(t, func(c *config.Recommendations) { c.Priority = []string{"spotify", "deezer"} }, list...)
	r := ask(t, e, Request{Seeds: []*protocol.Track{track(t, "http", "s", "X", "S")}, Fallback: true})
	equal(t, "attempts", statuses(r), []string{"spotify:empty", "deezer:empty", "youtube:empty"})
}

func TestFilteringKeepsTheProvidersOrder(t *testing.T) {
	seed := track(t, "sa", "seed", "Seed Artist", "Seed Song")
	stream := track(t, "sa", "live", "Radio", "Stream")
	stream.Info.IsStream = true
	a := &fake{name: "a", source: "sa", answer: returns(
		track(t, "sb", "other", "Seed Artist", "Seed Song (Official Video)"), // the seed again
		track(t, "sa", "1", "One", "First"),
		track(t, "sa", "played", "Gone", "Played"),
		track(t, "sb", "2", "One", "First [HD]"), // a repeat within the list
		nil,
		stream,
		track(t, "sa", "3", "One", "Second"),
		track(t, "sa", "4", "One & Friend", "Third"), // the artist's third
		track(t, "sa", "5", "Two", "Fourth"),
	)}
	e := engine(t, nil, a)
	r := ask(t, e, Request{Seeds: []*protocol.Track{seed}, Exclude: []*protocol.Track{track(t, "sc", "x", "Gone", "Played")}, Limit: 10})
	equal(t, "tracks", titles(r), []string{"First", "Second", "Fourth"})
	if a := r.Attempts[0]; a.Received != 9 || a.Accepted != 3 {
		t.Errorf("attempt = %+v", a)
	}
}

// TestSeedsCountTowardsTheArtistLimit is a bot asking for one track at a time of
// a provider that always puts the same artist first.
func TestSeedsCountTowardsTheArtistLimit(t *testing.T) {
	a := &fake{name: "a", source: "sa", answer: returns(
		track(t, "sa", "1", "Same", "First"), track(t, "sa", "2", "Same", "Second"), track(t, "sa", "3", "Other", "Third"))}
	e := engine(t, nil, a)
	seeds := []*protocol.Track{track(t, "sa", "s1", "Same", "Seed")}
	equal(t, "one seed", titles(ask(t, e, Request{Seeds: seeds})), []string{"First", "Third"})
	seeds = append(seeds, track(t, "sb", "s2", "Uploads", "Same - Another Seed"))
	equal(t, "two seeds", titles(ask(t, e, Request{Seeds: seeds, Limit: 1})), []string{"Third"})
}

// TestFollowingRecommendationsNeverRepeats plays the part of a bot on autoplay
// whose providers only know a closed circle of songs.
func TestFollowingRecommendationsNeverRepeats(t *testing.T) {
	circle := songs(t, "sa", 6)
	e := engine(t, nil,
		&fake{name: "a", source: "sa", answer: returns(circle...)},
		&fake{name: "b", source: "sb", answer: returns(circle...)})
	current, history := track(t, "sa", "seed", "X", "Seed"), []*protocol.Track{}
	played := map[string]bool{}
	for range 20 {
		history = append(history, current)
		r := ask(t, e, Request{Seeds: []*protocol.Track{current}, Exclude: history, Limit: 1, Fallback: true})
		if len(r.Tracks) == 0 {
			break
		}
		current = r.Tracks[0]
		if played[current.Info.Identifier] {
			t.Fatalf("%s was recommended twice", current.Info.Title)
		}
		played[current.Info.Identifier] = true
	}
	if len(played) != 6 {
		t.Errorf("played %d of the 6 songs before ending", len(played))
	}
}

func TestSeveralSeedsShareTheResult(t *testing.T) {
	a := &fake{name: "a", source: "sa"}
	a.answer = func(_ context.Context, seeds []*protocol.Track) (Batch, error) {
		if seeds[0].Info.Identifier == "s3" {
			return Batch{}, errors.New("boom")
		}
		return Batch{Strategy: "test", Tracks: songs(t, seeds[0].Info.Identifier, 2)}, nil
	}
	e := engine(t, nil, a)
	seeds := []*protocol.Track{track(t, "sa", "s1", "A", "1"), track(t, "sa", "s2", "B", "2"), track(t, "sa", "s3", "C", "3"), track(t, "sb", "dup", "A", "1")}
	r := ask(t, e, Request{Seeds: seeds, Limit: 10})
	equal(t, "tracks", titles(r), []string{"s1 song 0", "s2 song 0", "s1 song 1", "s2 song 1"})
	if a.calls.Load() != 3 {
		t.Errorf("%d calls, want one for each different seed", a.calls.Load())
	}
	if v := r.Attempts[0]; v.Status != StatusOK || v.Message != "boom" {
		t.Errorf("a partly failed attempt = %+v", v)
	}

	all := &fake{name: "a", source: "sa", seeds: 5, answer: returns(songs(t, "x", 1)...)}
	ask(t, engine(t, nil, all), Request{Seeds: seeds})
	if all.calls.Load() != 1 {
		t.Errorf("%d calls, want one carrying every seed", all.calls.Load())
	}
}

func TestInvalidRequests(t *testing.T) {
	e := engine(t, nil, &fake{name: "a", source: "sa", answer: returns()})
	s := track(t, "sa", "s", "X", "S")
	for name, r := range map[string]Request{
		"no seeds":         {},
		"too many seeds":   {Seeds: slices.Repeat([]*protocol.Track{s}, 6)},
		"limit too high":   {Seeds: []*protocol.Track{s}, Limit: 51},
		"negative limit":   {Seeds: []*protocol.Track{s}, Limit: -1},
		"negative artists": {Seeds: []*protocol.Track{s}, MaxPerArtist: -1},
		"unknown provider": {Seeds: []*protocol.Track{s}, Providers: []string{"napster"}},
	} {
		var bad *RequestError
		if _, err := e.Recommend(t.Context(), r); !errors.As(err, &bad) {
			t.Errorf("%s: err = %v, want a RequestError", name, err)
		}
	}
}

func TestCacheIsKeyedByWhatIsMatched(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &fake{name: "a", source: "sa", answer: returns(songs(t, "sa", 5)...)}
		e := engine(t, func(c *config.Recommendations) { c.CacheEntries = 2 }, a)
		get := func(title string, limit int) Result {
			return ask(t, e, Request{Seeds: []*protocol.Track{track(t, "sa", "s", "X", title)}, Limit: limit})
		}
		get("One", 1)
		r := get("One", 5)
		if !r.Attempts[0].Cached || len(r.Tracks) != 5 || a.calls.Load() != 1 {
			t.Errorf("another limit was not served from the cache: %+v, %d calls", r.Attempts, a.calls.Load())
		}
		get("Forged title", 1)
		if a.calls.Load() != 2 {
			t.Error("the same identifier under another title shared a cache entry")
		}
		get("Third", 1)
		if len(e.cache.items) != 2 || e.cache.order.Len() != 2 {
			t.Errorf("the cache holds %d entries, want 2", len(e.cache.items))
		}
		time.Sleep(301 * time.Second)
		get("Third", 1)
		if a.calls.Load() != 4 {
			t.Errorf("%d calls, want an expired entry to be fetched again", a.calls.Load())
		}
		// Labels are added to copies, never to what the cache holds.
		for el := e.cache.order.Front(); el != nil; el = el.Next() {
			for _, tr := range el.Value.(cached).batch.Tracks {
				if len(tr.PluginInfo) != 0 {
					t.Fatal("a cached track was changed")
				}
			}
		}
	})
}

func TestRateLimitIsHonoured(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &fake{name: "a", source: "sa", answer: fails(&RateLimitError{90 * time.Second})}
		e := engine(t, nil, a)
		req := Request{Seeds: []*protocol.Track{track(t, "sa", "s", "X", "S")}}
		ask(t, e, req)
		time.Sleep(30 * time.Second)
		r := ask(t, e, req)
		if a.calls.Load() != 1 || r.Attempts[0].Status != StatusRateLimited || r.Attempts[0].RetryAfterSeconds != 60 {
			t.Errorf("%d calls, attempt %+v", a.calls.Load(), r.Attempts[0])
		}
		if p := e.Providers()[0]; p.Available || p.Status != StatusRateLimited || p.RetryAfterSeconds != 60 {
			t.Errorf("provider = %+v", p)
		}
		time.Sleep(61 * time.Second)
		ask(t, e, req)
		if a.calls.Load() != 2 {
			t.Error("the provider was not asked again after Retry-After")
		}
	})
}

func TestCircuitBreaker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &fake{name: "a", source: "sa", answer: fails(errors.New("boom"))}
		e := engine(t, nil, a)
		req := Request{Seeds: []*protocol.Track{track(t, "sa", "s", "X", "S")}}
		for range 5 {
			ask(t, e, req)
		}
		if a.calls.Load() != 3 {
			t.Fatalf("%d calls, want the breaker to open after 3", a.calls.Load())
		}
		equal(t, "attempts", statuses(ask(t, e, req)), []string{"a:circuitOpen"})

		// One failed probe opens it again at once.
		time.Sleep(61 * time.Second)
		ask(t, e, req)
		ask(t, e, req)
		if a.calls.Load() != 4 {
			t.Fatalf("%d calls, want a single probe", a.calls.Load())
		}
		// While a probe is running nobody else gets through, and its success
		// closes the breaker.
		time.Sleep(61 * time.Second)
		a.answer = func(ctx context.Context, _ []*protocol.Track) (Batch, error) {
			time.Sleep(time.Second)
			return Batch{Tracks: songs(t, "sa", 1)}, nil
		}
		go func() { _, _ = e.Recommend(t.Context(), req) }()
		synctest.Wait()
		other := Request{Seeds: []*protocol.Track{track(t, "sa", "other", "X", "Other")}}
		equal(t, "attempts", statuses(ask(t, e, other)), []string{"a:circuitOpen"})
		time.Sleep(2 * time.Second)
		equal(t, "attempts", statuses(ask(t, e, other)), []string{"a:ok"})
	})
}

func TestTimeouts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hang := func(ctx context.Context, _ []*protocol.Track) (Batch, error) {
			<-ctx.Done()
			return Batch{}, ctx.Err()
		}
		a := &fake{name: "a", source: "sa", answer: hang}
		b := &fake{name: "b", source: "sb", answer: returns(songs(t, "sb", 1)...)}
		c := &fake{name: "c", source: "sc", answer: hang}
		d := &fake{name: "d", source: "sd", answer: hang}
		// Five seconds each for a and c leave d two of the request's twelve.
		e := engine(t, func(c *config.Recommendations) { c.ProviderTimeoutSeconds = 5 }, a, b, c, d)
		started := time.Now()
		r := ask(t, e, Request{Seeds: []*protocol.Track{track(t, "sa", "s", "X", "S")}, Fallback: true})
		if took := time.Since(started); took != 12*time.Second {
			t.Errorf("took %v, want the request limit of 12s", took)
		}
		// What was found before time ran out is still an answer.
		equal(t, "attempts", statuses(r), []string{"a:timeout", "b:ok", "c:timeout", "d:timeout"})
		if len(r.Tracks) != 1 {
			t.Errorf("%d tracks, want the one that was found", len(r.Tracks))
		}
	})
}

func TestCancellationReachesTheProvider(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stopped := make(chan struct{})
		a := &fake{name: "a", source: "sa", answer: func(ctx context.Context, _ []*protocol.Track) (Batch, error) {
			<-ctx.Done()
			close(stopped)
			return Batch{}, ctx.Err()
		}}
		e := engine(t, func(c *config.Recommendations) { c.FailureThreshold = 1 }, a)
		req := Request{Seeds: []*protocol.Track{track(t, "sa", "s", "X", "S")}}
		first, cancelFirst := context.WithCancel(t.Context())
		second, cancelSecond := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		for _, ctx := range []context.Context{first, second} {
			wg.Go(func() {
				if _, err := e.Recommend(ctx, req); !errors.Is(err, context.Canceled) {
					t.Errorf("err = %v, want the cancellation", err)
				}
			})
		}
		synctest.Wait()
		if a.calls.Load() != 1 {
			t.Fatalf("%d calls, want the two requests to share one", a.calls.Load())
		}
		cancelFirst()
		synctest.Wait()
		select {
		case <-stopped:
			t.Fatal("the call ended while a request was still waiting for it")
		default:
		}
		cancelSecond()
		<-stopped
		wg.Wait()
		if p := e.Providers()[0]; !p.Available {
			t.Errorf("a cancelled request counted against the provider: %+v", p)
		}
	})
}

func TestConcurrencyIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var now, peak atomic.Int64
		a := &fake{name: "a", source: "sa", answer: func(context.Context, []*protocol.Track) (Batch, error) {
			if n := now.Add(1); n > peak.Load() {
				peak.Store(n)
			}
			time.Sleep(100 * time.Millisecond)
			now.Add(-1)
			return Batch{Tracks: songs(t, "sa", 3)}, nil
		}}
		e := engine(t, nil, a)
		var wg sync.WaitGroup
		for i := range 40 {
			wg.Go(func() {
				// Twenty different seeds, each wanted by two requests at once.
				seed := track(t, "sa", fmt.Sprint(i%20), "X", fmt.Sprint("S", i%20))
				if r := ask(t, e, Request{Seeds: []*protocol.Track{seed}, Limit: 3}); len(r.Tracks) != 3 {
					t.Errorf("%d tracks", len(r.Tracks))
				}
			})
		}
		wg.Wait()
		if peak.Load() != 4 || a.calls.Load() != 20 {
			t.Errorf("peak %d, calls %d; want 4 at once and 20 in all", peak.Load(), a.calls.Load())
		}
	})
}

func TestCloseEndsOutstandingCalls(t *testing.T) {
	a := &fake{name: "a", source: "sa"}
	entered := make(chan struct{})
	a.answer = func(ctx context.Context, _ []*protocol.Track) (Batch, error) {
		close(entered)
		<-ctx.Done()
		return Batch{}, ctx.Err()
	}
	e := engine(t, nil, a)
	done := make(chan Result)
	go func() {
		r, _ := e.Recommend(t.Context(), Request{Seeds: []*protocol.Track{track(t, "sa", "s", "X", "S")}})
		done <- r
	}()
	<-entered
	e.Close()
	if r := <-done; len(r.Tracks) != 0 {
		t.Errorf("a closed engine returned %+v", r)
	}
}

func TestMessagesAndLogsHoldNoCredentials(t *testing.T) {
	leak := &url.Error{Op: "Get", URL: "https://api.example/related?client_id=SECRET", Err: errors.New("connection reset")}
	a := &fake{name: "a", source: "sa", answer: fails(fmt.Errorf("lookup: %w", leak))}
	var log bytes.Buffer
	c := config.Default().Recommendations
	c.FailureThreshold = 1
	e := New(c, slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})), a)
	defer e.Close()
	seed := track(t, "sa", "s", "X", "S")
	seed.Encoded = "ENCODED"
	r := ask(t, e, Request{Seeds: []*protocol.Track{seed}})
	all := log.String() + fmt.Sprint(r.Attempts, e.Providers())
	if strings.Contains(all, "SECRET") || !strings.Contains(all, "connection reset") {
		t.Errorf("messages and logs: %s", all)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	for in, want := range map[string]time.Duration{
		"12": 12 * time.Second, " 7 ": 7 * time.Second, "0": time.Second,
		"": defaultRetryAfter, "soon": defaultRetryAfter, "-5": defaultRetryAfter,
		"999999999999":                  time.Hour,
		"Sat, 02 Jan 2027 03:05:05 GMT": time.Minute,
		"Sat, 02 Jan 2027 03:00:00 GMT": time.Second,
	} {
		if got := ParseRetryAfter(in, now); got != want {
			t.Errorf("ParseRetryAfter(%q) = %v, want %v", in, got, want)
		}
	}
}
