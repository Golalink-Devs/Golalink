package recommend

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// health decides whether a provider may be called. Three things can stop it: a
// rate limit, an endpoint that refused these credentials, and a run of failures.
// The first two name when to come back; the third opens a circuit breaker, which
// lets a single probe through once its cooldown has passed.
type health struct {
	threshold int
	cooldown  time.Duration

	mu       sync.Mutex
	failures int
	until    time.Time
	status   Status
	message  string
	tripped  bool
	probing  bool
}

// blockedError is a call that was not made.
type blockedError struct {
	status  Status
	message string
	wait    time.Duration
}

func (e *blockedError) Error() string { return e.message }

// check reports whether a call would be refused now. With claim set, a call that
// is allowed through an open breaker takes the single probe.
func (h *health) check(now time.Time, claim bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if wait := h.until.Sub(now); wait > 0 {
		return &blockedError{h.status, h.message, wait}
	}
	if h.tripped {
		if h.probing {
			return &blockedError{StatusCircuitOpen, h.message, time.Second}
		}
		h.probing = claim
	}
	return nil
}

// release gives back a probe whose call was abandoned, which says nothing about
// the provider.
func (h *health) release() {
	h.mu.Lock()
	h.probing = false
	h.mu.Unlock()
}

func (h *health) record(now time.Time, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.probing = false
	var limited *RateLimitError
	var refused *UnavailableError
	switch {
	case err == nil || errors.Is(err, ErrEmpty) || errors.Is(err, ErrNoMatch):
		// A late success must not lift a rate limit another call ran into.
		if h.tripped {
			h.until = time.Time{}
		}
		h.failures, h.tripped = 0, false
	case errors.As(err, &limited):
		h.block(now, limited.RetryAfter, StatusRateLimited, err)
	case errors.As(err, &refused):
		h.block(now, refused.RetryAfter, StatusUnavailable, err)
	default:
		h.failures++
		if h.tripped || h.failures >= h.threshold {
			h.block(now, h.cooldown, StatusCircuitOpen, fmt.Errorf("paused after repeated failures; last error: %w", err))
			h.tripped = true
		}
	}
}

func (h *health) block(now time.Time, wait time.Duration, status Status, err error) {
	h.failures, h.tripped = 0, false
	h.until, h.status, h.message = now.Add(wait), status, safeMessage(err)
}

// cache is a bounded, short-lived store of provider answers. "Nothing found" is
// an answer too, and worth not asking twice.
type cache struct {
	max int
	ttl time.Duration

	mu    sync.Mutex
	order *list.List
	items map[string]*list.Element
}

type cached struct {
	key     string
	batch   Batch
	err     error
	expires time.Time
}

func newCache(max int, ttl time.Duration) *cache {
	return &cache{max: max, ttl: ttl, order: list.New(), items: map[string]*list.Element{}}
}

func (c *cache) get(key string, now time.Time) (Batch, error, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.items[key]
	if e == nil {
		return Batch{}, nil, false
	}
	v := e.Value.(cached)
	if !now.Before(v.expires) {
		c.order.Remove(e)
		delete(c.items, key)
		return Batch{}, nil, false
	}
	c.order.MoveToFront(e)
	return v.batch, v.err, true
}

func (c *cache) put(key string, batch Batch, err error, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old := c.items[key]; old != nil {
		c.order.Remove(old)
	}
	c.items[key] = c.order.PushFront(cached{key, batch, err, now.Add(c.ttl)})
	for c.order.Len() > c.max {
		last := c.order.Back()
		delete(c.items, last.Value.(cached).key)
		c.order.Remove(last)
	}
}

// flights shares one provider call between the requests that want the same
// answer. Unlike singleflight, the call is cancelled once every request waiting
// for it has gone away, so an abandoned request costs the provider nothing more.
type flights struct {
	base context.Context
	stop context.CancelFunc

	mu    sync.Mutex
	calls map[string]*flight
	wg    sync.WaitGroup
}

type flight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiting int
	batch   Batch
	err     error
}

func newFlights() *flights {
	ctx, cancel := context.WithCancel(context.Background())
	return &flights{base: ctx, stop: cancel, calls: map[string]*flight{}}
}

func (f *flights) do(ctx context.Context, key string, fn func(context.Context) (Batch, error)) (Batch, error) {
	if err := ctx.Err(); err != nil {
		return Batch{}, err
	}
	f.mu.Lock()
	if err := f.base.Err(); err != nil {
		f.mu.Unlock()
		return Batch{}, err
	}
	c := f.calls[key]
	if c == nil {
		work, cancel := context.WithCancel(f.base)
		c = &flight{done: make(chan struct{}), cancel: cancel}
		f.calls[key] = c
		f.wg.Add(1)
		go func() {
			defer f.wg.Done()
			defer cancel()
			batch, err := protect(work, fn)
			f.mu.Lock()
			c.batch, c.err = batch, err
			f.forget(key, c)
			f.mu.Unlock()
			close(c.done)
		}()
	}
	c.waiting++
	f.mu.Unlock()
	select {
	case <-c.done:
		return c.batch, c.err
	case <-ctx.Done():
		f.mu.Lock()
		if c.waiting--; c.waiting == 0 {
			c.cancel()
			f.forget(key, c)
		}
		f.mu.Unlock()
		return Batch{}, ctx.Err()
	}
}

// forget lets the next request start a fresh call. The caller holds the lock.
func (f *flights) forget(key string, c *flight) {
	if f.calls[key] == c {
		delete(f.calls, key)
	}
}

func (f *flights) close() {
	f.mu.Lock()
	f.stop()
	f.mu.Unlock()
	f.wg.Wait()
}

// protect keeps a provider that trips over an unexpected response from taking
// the node, and everything it is playing, down with it.
func protect(ctx context.Context, fn func(context.Context) (Batch, error)) (batch Batch, err error) {
	defer func() {
		if r := recover(); r != nil {
			batch, err = Batch{}, fmt.Errorf("provider panicked: %v", r)
		}
	}()
	return fn(ctx)
}
