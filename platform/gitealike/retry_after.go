package gitealike

import (
	"net/http"
	"strconv"
	"time"
)

const (
	retryAfterMaxWait    = time.Minute
	retryAfterMaxRetries = 3
)

// RetryAfterTransport retries idempotent requests that receive a 429 with a
// Retry-After the server asks for. A missing, invalid, or longer-than-a-minute
// Retry-After, or one past the request deadline, returns the 429 unchanged.
type RetryAfterTransport struct {
	Base http.RoundTripper
}

func (t *RetryAfterTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	for attempt := 0; ; attempt++ {
		resp, err := base.RoundTrip(req)
		if err != nil || resp.StatusCode != http.StatusTooManyRequests ||
			attempt == retryAfterMaxRetries ||
			(req.Method != http.MethodGet && req.Method != http.MethodHead) {
			return resp, err
		}
		wait, ok := retryAfterDelay(resp.Header.Get("Retry-After"), time.Now())
		// A wait that outlasts the request deadline (the clients' foreground
		// timeout) could never retry, so the caller gets the 429 now.
		if deadline, set := req.Context().Deadline(); !ok || set && time.Now().Add(wait).After(deadline) {
			return resp, nil
		}
		// Close without draining: a stalled 429 body must not eat the wait.
		_ = resp.Body.Close()
		timer := time.NewTimer(wait)
		select {
		case <-req.Context().Done():
			timer.Stop()
			return nil, req.Context().Err()
		case <-timer.C:
		}
	}
}

// retryAfterDelay parses Retry-After as delay-seconds or an HTTP date and
// reports whether the delay is within retryAfterMaxWait.
func retryAfterDelay(value string, now time.Time) (time.Duration, bool) {
	var wait time.Duration
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds < 0 || seconds > int(retryAfterMaxWait/time.Second) {
			return 0, false
		}
		wait = time.Duration(seconds) * time.Second
	} else if at, err := http.ParseTime(value); err == nil {
		wait = max(at.Sub(now), 0)
	} else {
		return 0, false
	}
	return wait, wait <= retryAfterMaxWait
}
