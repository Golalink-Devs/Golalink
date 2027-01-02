package recommend

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"golalink/internal/config"
	"golalink/internal/protocol"
)

// Status is how one provider's turn went.
type Status string

const (
	StatusOK          Status = "ok"
	StatusEmpty       Status = "empty"
	StatusNoMatch     Status = "noMatch"
	StatusUnavailable Status = "unavailable"
	StatusDisabled    Status = "disabled"
	StatusRateLimited Status = "rateLimited"
	StatusCircuitOpen Status = "circuitOpen"
	StatusTimeout     Status = "timeout"
	StatusError       Status = "error"
)

// candidates is how many tracks a provider is asked for. It is independent of
// the limit a client sets, so the cached answer serves any limit and there is
// something left after filtering.
const candidates = 50

// Request is one question for the engine.
type Request struct {
	Seeds   []*protocol.Track
	Exclude []*protocol.Track
	Limit   int
	// Providers are tried first, in this order. Empty starts with the providers
	// that share a source with the seeds.
	Providers []string
	// Fallback also tries every other enabled provider, in configured order,
	// until Limit is reached.
	Fallback bool
	// MaxPerArtist counts the seeds as well as the tracks returned.
	MaxPerArtist int
	// Prior is a provider the caller already asked. It is reported as the first
	// attempt and not asked again, so everything found is a fallback from it.
	Prior *Prior
}

// Prior is how a provider asked outside the engine failed.
type Prior struct {
	Provider string
	Err      error
}

// Attempt reports one provider's turn.
type Attempt struct {
	Provider string `json:"provider"`
	Status   Status `json:"status"`
	Strategy string `json:"strategy,omitempty"`
	// Received is what the provider returned, Accepted what survived filtering.
	Received int    `json:"received"`
	Accepted int    `json:"accepted"`
	Cached   bool   `json:"cached"`
	Message  string `json:"message,omitempty"`
	// RetryAfterSeconds is when a resting provider will be asked again.
	RetryAfterSeconds int64 `json:"retryAfterSeconds,omitempty"`
	DurationMs        int64 `json:"durationMs"`
}

// Fallback says whether the answer came from somewhere other than the first
// choice, and why.
type Fallback struct {
	Enabled bool   `json:"enabled"`
	Used    bool   `json:"used"`
	From    string `json:"from,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// Result is the answer. Tracks is empty, never nil, when nothing was found.
type Result struct {
	Tracks []*protocol.Track `json:"tracks"`
	// Provider supplied the first track, and is empty when there are none.
	Provider string    `json:"provider"`
	Fallback Fallback  `json:"fallback"`
	Attempts []Attempt `json:"attempts"`
}

// ProviderInfo describes a provider to a client choosing between them.
type ProviderInfo struct {
	Name              string `json:"name"`
	Source            string `json:"sourceName"`
	Enabled           bool   `json:"enabled"`
	Available         bool   `json:"available"`
	Status            Status `json:"status"`
	Message           string `json:"message,omitempty"`
	RetryAfterSeconds int64  `json:"retryAfterSeconds,omitempty"`
}

// RequestError is a request that can never succeed as it was sent.
type RequestError struct{ msg string }

func (e *RequestError) Error() string { return e.msg }

type entry struct {
	Provider
	enabled bool
	health  *health
}

// Engine answers requests from its providers. It is safe for concurrent use.
type Engine struct {
	config  config.Recommendations
	entries []*entry // in priority order
	cache   *cache
	flights *flights
	slots   chan struct{}
	log     *slog.Logger
}

// New builds an engine. Providers the priority list leaves out follow the listed
// ones in the order given here.
func New(c config.Recommendations, logger *slog.Logger, providers ...Provider) *Engine {
	if logger == nil {
		logger = slog.Default()
	}
	e := &Engine{
		config:  c,
		cache:   newCache(c.CacheEntries, time.Duration(c.CacheTTLSeconds)*time.Second),
		flights: newFlights(),
		slots:   make(chan struct{}, c.MaxConcurrent),
		log:     logger,
	}
	for _, p := range providers {
		enabled, listed := c.Providers[p.Name()]
		e.entries = append(e.entries, &entry{p, enabled || !listed, &health{
			threshold: c.FailureThreshold,
			cooldown:  time.Duration(c.CooldownSeconds) * time.Second,
		}})
	}
	rank := func(v *entry) int {
		if i := slices.Index(c.Priority, v.Name()); i >= 0 {
			return i
		}
		return len(c.Priority)
	}
	slices.SortStableFunc(e.entries, func(a, b *entry) int { return rank(a) - rank(b) })
	return e
}

// Close cancels outstanding calls and waits for them to end.
func (e *Engine) Close() { e.flights.close() }

// Config returns the limits the engine was built with.
func (e *Engine) Config() config.Recommendations { return e.config }

// Providers reports every provider in priority order, without calling any.
func (e *Engine) Providers() []ProviderInfo {
	out := make([]ProviderInfo, 0, len(e.entries))
	for _, p := range e.entries {
		v := ProviderInfo{Name: p.Name(), Source: p.Source(), Enabled: p.enabled, Status: StatusOK}
		if err := e.usable(p); err != nil {
			v.Status, v.Message, v.RetryAfterSeconds = describe(err)
		}
		v.Available = v.Status == StatusOK
		out = append(out, v)
	}
	return out
}

func (e *Engine) usable(p *entry) error {
	if !p.enabled {
		return &blockedError{status: StatusDisabled, message: "disabled in the configuration"}
	}
	if err := p.Available(); err != nil {
		return &blockedError{status: StatusUnavailable, message: safeMessage(err)}
	}
	return p.health.check(time.Now(), false)
}

// plan orders the providers for a request and returns how many of them may be
// used without fallback.
func (e *Engine) plan(r Request) ([]*entry, int, error) {
	var order []*entry
	add := func(p *entry) {
		if !slices.Contains(order, p) {
			order = append(order, p)
		}
	}
	for _, name := range r.Providers {
		i := slices.IndexFunc(e.entries, func(p *entry) bool { return strings.EqualFold(p.Name(), name) })
		if i < 0 {
			return nil, 0, &RequestError{fmt.Sprintf("unknown recommendation provider %q", name)}
		}
		add(e.entries[i])
	}
	if len(r.Providers) == 0 {
		for _, t := range r.Seeds {
			for _, p := range e.entries {
				if p.enabled && p.Source() == t.Info.SourceName {
					add(p)
				}
			}
		}
		// Nothing recommends for a plain HTTP stream or a Bilibili video, so the
		// first provider that is set up takes its place.
		for _, p := range e.entries {
			if len(order) == 0 && p.enabled && p.Available() == nil {
				add(p)
			}
		}
	}
	first := len(order)
	for _, p := range e.entries {
		if p.enabled {
			add(p)
		}
	}
	return order, first, nil
}

// Recommend answers a request. Providers that fail are reported in the result
// rather than as an error, so an error means the request itself was unusable or
// its context ended. Each provider is asked at most once per request.
func (e *Engine) Recommend(ctx context.Context, r Request) (Result, error) {
	if r.Limit == 0 {
		r.Limit = e.config.DefaultLimit
	}
	if r.MaxPerArtist == 0 {
		r.MaxPerArtist = e.config.MaxPerArtist
	}
	switch {
	case len(r.Seeds) == 0:
		return Result{}, &RequestError{"at least one seed track is required"}
	case len(r.Seeds) > e.config.MaxSeeds:
		return Result{}, &RequestError{fmt.Sprintf("at most %d seed tracks are accepted", e.config.MaxSeeds)}
	case r.Limit < 1 || r.Limit > e.config.MaxLimit:
		return Result{}, &RequestError{fmt.Sprintf("limit must be 1..%d", e.config.MaxLimit)}
	case r.MaxPerArtist < 1:
		return Result{}, &RequestError{"maxPerArtist must be at least 1"}
	}
	order, first, err := e.plan(r)
	if err != nil {
		return Result{}, err
	}
	attempts := []Attempt{}
	if r.Prior != nil {
		order = slices.DeleteFunc(order, func(p *entry) bool { return p.Name() == r.Prior.Provider })
		a := Attempt{Provider: r.Prior.Provider}
		a.Status, a.Message, a.RetryAfterSeconds = describe(r.Prior.Err)
		attempts = append(attempts, a)
	}
	started := time.Now()
	work, cancel := context.WithTimeout(ctx, time.Duration(e.config.RequestTimeoutSeconds)*time.Second)
	defer cancel()

	seeds := distinct(r.Seeds)
	picks := newPicker(r.Limit, r.MaxPerArtist, seeds, r.Exclude)
	res := Result{Fallback: Fallback{Enabled: r.Fallback}, Attempts: attempts}
	for i, p := range order {
		if picks.full() || (i >= first && !r.Fallback) || work.Err() != nil {
			break
		}
		fallback := len(res.Attempts) > 0
		attempt, tracks := e.ask(work, p, seeds)
		for rank, t := range tracks {
			if picks.full() {
				break
			}
			// The cached track is shared between requests, so a copy is labelled.
			if t != nil {
				t = protocol.Clone(t)
				if t.PluginInfo == nil {
					t.PluginInfo = protocol.Object{}
				}
				t.PluginInfo["recommendation"] = protocol.Object{
					"provider": p.Name(),
					"strategy": attempt.Strategy,
					"rank":     rank + 1,
					"fallback": fallback,
				}
			}
			if picks.accept(t) {
				attempt.Accepted++
			}
		}
		if attempt.Accepted > 0 {
			if res.Provider == "" {
				res.Provider = p.Name()
			}
			if fallback && !res.Fallback.Used {
				res.Fallback.Used = true
				res.Fallback.From = res.Attempts[0].Provider
				res.Fallback.Reason = reason(res.Attempts[0])
			}
		}
		res.Attempts = append(res.Attempts, attempt)
	}
	res.Tracks = picks.tracks
	// A client that went away gets no answer; one whose request merely ran out
	// of time still gets whatever was found.
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	e.log.Info("recommendations resolved",
		"seeds", len(seeds),
		"limit", r.Limit,
		"tracks", len(res.Tracks),
		"provider", res.Provider,
		"fallback", res.Fallback.Used,
		"attempts", len(res.Attempts),
		"durationMs", time.Since(started).Milliseconds(),
	)
	return res, nil
}

func reason(a Attempt) string {
	if a.Status != StatusOK {
		return string(a.Status)
	}
	// It answered, but not with enough tracks that were new to the listener.
	return "insufficientResults"
}

func distinct(tracks []*protocol.Track) []*protocol.Track {
	var out []*protocol.Track
	for _, t := range tracks {
		if !slices.ContainsFunc(out, func(o *protocol.Track) bool { return SameRecording(o.Info, t.Info) }) {
			out = append(out, t)
		}
	}
	return out
}

// ask gives one provider its turn. Seeds beyond what one call can use go into
// calls of their own, whose answers are interleaved so that every seed has a
// say while the provider's ranking is kept within each.
func (e *Engine) ask(ctx context.Context, p *entry, seeds []*protocol.Track) (Attempt, []*protocol.Track) {
	started := time.Now()
	a := Attempt{Provider: p.Name()}
	if err := e.usable(p); err != nil {
		a.Status, a.Message, a.RetryAfterSeconds = describe(err)
		return a, nil
	}
	type answer struct {
		batch  Batch
		cached bool
		err    error
	}
	var chunks [][]*protocol.Track
	for c := range slices.Chunk(seeds, max(1, p.MaxSeeds())) {
		chunks = append(chunks, c)
	}
	answers := make([]answer, len(chunks))
	done := make(chan struct{})
	for i, c := range chunks {
		go func() {
			answers[i].batch, answers[i].cached, answers[i].err = e.call(ctx, p, c)
			done <- struct{}{}
		}()
	}
	for range chunks {
		<-done
	}

	var lists [][]*protocol.Track
	var failure error
	a.Cached = true
	for _, v := range answers {
		a.Cached = a.Cached && v.cached
		if v.err != nil {
			if failure == nil || severity(v.err) > severity(failure) {
				failure = v.err
			}
			continue
		}
		if a.Strategy == "" {
			a.Strategy = v.batch.Strategy
		}
		lists = append(lists, v.batch.Tracks)
	}
	tracks := interleave(lists)
	a.Status, a.Received = StatusOK, len(tracks)
	if failure != nil {
		status, message, retry := describe(failure)
		a.Message, a.RetryAfterSeconds = message, retry
		if len(tracks) == 0 {
			a.Status = status
		}
	}
	a.DurationMs = time.Since(started).Milliseconds()
	e.report(a)
	return a, tracks
}

func (e *Engine) report(a Attempt) {
	level := slog.LevelDebug
	switch a.Status {
	case StatusRateLimited, StatusCircuitOpen, StatusTimeout, StatusError:
		level = slog.LevelWarn
	}
	e.log.Log(context.Background(), level, "recommendation provider answered",
		"provider", a.Provider,
		"status", string(a.Status),
		"strategy", a.Strategy,
		"received", a.Received,
		"cached", a.Cached,
		"durationMs", a.DurationMs,
		"message", a.Message,
	)
}

// interleave takes the first of every list, then the second of every list.
func interleave(lists [][]*protocol.Track) []*protocol.Track {
	var out []*protocol.Track
	for i := 0; ; i++ {
		found := false
		for _, l := range lists {
			if i < len(l) {
				found = true
				out = append(out, l[i])
			}
		}
		if !found {
			return out
		}
	}
}

// call makes one provider call, or takes its answer from the cache or from an
// identical call already running.
func (e *Engine) call(ctx context.Context, p *entry, seeds []*protocol.Track) (Batch, bool, error) {
	key := cacheKey(p.Name(), seeds)
	if batch, err, ok := e.cache.get(key, time.Now()); ok {
		return batch, true, err
	}
	batch, err := e.flights.do(ctx, key, func(ctx context.Context) (Batch, error) {
		select {
		case e.slots <- struct{}{}:
			defer func() { <-e.slots }()
		case <-ctx.Done():
			return Batch{}, ctx.Err()
		}
		// Checked only once there is room to call, because the provider may have
		// asked for a rest while this call was waiting its turn.
		if err := p.health.check(time.Now(), true); err != nil {
			return Batch{}, err
		}
		work, cancel := context.WithTimeout(ctx, time.Duration(e.config.ProviderTimeoutSeconds)*time.Second)
		defer cancel()
		batch, err := protect(work, func(ctx context.Context) (Batch, error) {
			return p.Recommend(ctx, seeds, candidates)
		})
		if ctx.Err() != nil {
			p.health.release()
			return Batch{}, ctx.Err()
		}
		if err == nil && len(batch.Tracks) == 0 {
			err = ErrEmpty
		}
		p.health.record(time.Now(), err)
		if err == nil || errors.Is(err, ErrEmpty) || errors.Is(err, ErrNoMatch) {
			e.cache.put(key, batch, err, time.Now())
		}
		return batch, err
	})
	return batch, false, err
}

// cacheKey covers everything a provider may match a seed on, not only its id:
// an encoded track is written by the client, and one with a real id and someone
// else's title must not decide what other clients are told.
func cacheKey(provider string, seeds []*protocol.Track) string {
	var b strings.Builder
	b.WriteString(provider)
	for _, t := range seeds {
		isrc, uri := "", ""
		if t.Info.ISRC != nil {
			isrc = *t.Info.ISRC
		}
		if t.Info.URI != nil {
			uri = *t.Info.URI
		}
		for _, v := range []string{t.Info.SourceName, t.Info.Identifier, t.Info.Title, t.Info.Author, isrc, uri, strconv.FormatInt(t.Info.Length, 10)} {
			b.WriteString(strconv.Quote(v))
		}
	}
	return b.String()
}

func describe(err error) (Status, string, int64) {
	var blocked *blockedError
	var limited *RateLimitError
	var refused *UnavailableError
	switch {
	case errors.As(err, &blocked):
		return blocked.status, blocked.message, seconds(blocked.wait)
	case errors.As(err, &limited):
		return StatusRateLimited, safeMessage(err), seconds(limited.RetryAfter)
	case errors.As(err, &refused):
		return StatusUnavailable, safeMessage(err), seconds(refused.RetryAfter)
	case errors.Is(err, ErrEmpty):
		return StatusEmpty, err.Error(), 0
	case errors.Is(err, ErrNoMatch):
		return StatusNoMatch, err.Error(), 0
	case errors.Is(err, context.DeadlineExceeded):
		return StatusTimeout, "the provider did not answer in time", 0
	default:
		return StatusError, safeMessage(err), 0
	}
}

// severity orders the failures of one provider's calls, so the one reported is
// the one worth acting on.
func severity(err error) int {
	status, _, _ := describe(err)
	return slices.Index([]Status{StatusEmpty, StatusNoMatch, StatusTimeout, StatusError, StatusCircuitOpen, StatusUnavailable, StatusRateLimited}, status)
}
