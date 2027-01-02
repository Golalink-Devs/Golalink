package source

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"golalink/internal/recommend"
)

// apiError is a metadata request a service refused. It keeps the status next to
// the message, so a caller can tell a rate limit from a missing resource.
type apiError struct {
	Status     int
	RetryAfter string
	message    string
}

func newAPIError(r *http.Response, message string) *apiError {
	return &apiError{r.StatusCode, r.Header.Get("Retry-After"), message}
}

func (e *apiError) Error() string { return e.message }

// refusedRetry is how long a provider rests after refusing its credentials.
// Access does get granted while a node runs, so it is asked again eventually.
const refusedRetry = 10 * time.Minute

// recommendError translates a refused request into the terms the engine acts on.
// Anything else, such as a network failure or a 5xx, passes through and counts
// against the provider's circuit breaker.
func recommendError(err error) error {
	status, retry := 0, ""
	var api *apiError
	var media *mediaError
	switch {
	case errors.As(err, &api):
		status, retry = api.Status, api.RetryAfter
	case errors.As(err, &media):
		status, retry = media.Status, media.RetryAfter
	}
	switch status {
	case http.StatusTooManyRequests:
		return &recommend.RateLimitError{RetryAfter: recommend.ParseRetryAfter(retry, time.Now())}
	// Not 401: an access token that expired early is replaced on the next call.
	case http.StatusForbidden:
		return &recommend.UnavailableError{Reason: err.Error(), RetryAfter: refusedRetry}
	case http.StatusNotFound:
		return fmt.Errorf("%w (%v)", recommend.ErrNoMatch, err)
	}
	return err
}
