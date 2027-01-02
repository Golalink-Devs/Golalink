// Package recommend finds tracks that follow on from the ones a client names.
//
// It only ever answers a question: nothing in here touches a player or a queue.
// Recommendations come from the services that publish them, through the Provider
// interface; the engine adds the parts every provider needs in the same way,
// which are ordering, fallback, filtering, caching and protection against a
// service that is failing or asking to be left alone.
package recommend

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golalink/internal/protocol"
)

// Provider is one service that can recommend tracks.
//
// An implementation must return only what the service itself recommended. A
// plain search is not a recommendation: when a service has nothing to offer, the
// provider returns ErrEmpty or ErrNoMatch and the engine moves on.
type Provider interface {
	// Name identifies the provider in the configuration and the API.
	Name() string
	// Source is the sourceName of the tracks this provider understands without
	// looking them up, which makes it the natural first choice for them.
	Source() string
	// MaxSeeds is how many seeds one call can use. The engine splits larger
	// requests and interleaves the answers.
	MaxSeeds() int
	// Available returns nil when the provider is configured, or the reason it
	// cannot be used. It must not call the service.
	Available() error
	// Recommend returns up to limit tracks, best first.
	Recommend(ctx context.Context, seeds []*protocol.Track, limit int) (Batch, error)
}

// Batch is one answer from a provider, in the provider's own order.
type Batch struct {
	Tracks []*protocol.Track
	// Strategy names how the service arrived at the tracks, such as
	// "music-radio", so a client can tell a track radio from an artist radio.
	Strategy string
}

var (
	// ErrEmpty means the service answered and had nothing to recommend.
	ErrEmpty = errors.New("the provider has no recommendations for these seeds")
	// ErrNoMatch means no seed could be identified in the provider's catalogue.
	ErrNoMatch = errors.New("no seed track could be identified on this provider")
)

// RateLimitError is a service asking for fewer requests. The provider is not
// called again until RetryAfter has passed.
type RateLimitError struct{ RetryAfter time.Duration }

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("rate limited; retry after %d seconds", seconds(e.RetryAfter))
}

// UnavailableError is an endpoint these credentials may not use. Asking again
// straight away cannot help, so the provider rests for RetryAfter.
type UnavailableError struct {
	Reason     string
	RetryAfter time.Duration
}

func (e *UnavailableError) Error() string { return e.Reason }

const (
	defaultRetryAfter = 30 * time.Second
	maxRetryAfter     = time.Hour
)

// ParseRetryAfter reads a Retry-After header, which holds either seconds or an
// HTTP date. A missing or unusable value gives a cautious default, and an
// extreme one is capped so a bad header cannot switch a provider off for good.
func ParseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	wait := defaultRetryAfter
	if n, err := strconv.ParseInt(value, 10, 64); err == nil && n >= 0 {
		wait = time.Duration(min(n, int64(maxRetryAfter/time.Second))) * time.Second
	} else if at, err := http.ParseTime(value); err == nil {
		wait = at.Sub(now)
	}
	return min(max(wait, time.Second), maxRetryAfter)
}

// seconds rounds up, because a client told to wait zero seconds would ask again
// while the provider is still resting.
func seconds(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return int64((d + time.Second - 1) / time.Second)
}

// safeMessage is the text of an error fit for a log line or a response. A
// transport error quotes the whole URL, and some services take their key in the
// query string, so the URL is removed.
func safeMessage(err error) string {
	msg := err.Error()
	var u *url.Error
	if errors.As(err, &u) && u.Err != nil {
		msg = strings.ReplaceAll(msg, u.Error(), "request failed: "+u.Err.Error())
	}
	if r := []rune(msg); len(r) > 300 {
		msg = string(r[:300]) + "…"
	}
	return msg
}
