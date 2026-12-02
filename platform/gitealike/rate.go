package gitealike

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/forge/platform"
)

type responseRateKey struct{}

type responseRate struct {
	rate platform.Rate
	ok   bool
}

// RateFromHeaders returns provider rate state only when the response contains
// the complete tuple required to reason about an active quota window.
func RateFromHeaders(header http.Header) (platform.Rate, bool) {
	limit, ok := rateHeaderInt(header, "RateLimit-Limit", "X-RateLimit-Limit")
	if !ok || limit <= 0 {
		return platform.Rate{}, false
	}
	remaining, ok := rateHeaderInt(header, "RateLimit-Remaining", "X-RateLimit-Remaining")
	if !ok || remaining < 0 {
		return platform.Rate{}, false
	}
	resetUnix, ok := rateHeaderInt64(header, "RateLimit-Reset", "X-RateLimit-Reset")
	if !ok || resetUnix <= 0 {
		return platform.Rate{}, false
	}
	return platform.Rate{
		Limit: limit, Remaining: remaining, Reset: time.Unix(resetUnix, 0).UTC(),
	}, true
}

func rateHeaderInt(header http.Header, names ...string) (int, bool) {
	for _, name := range names {
		value, err := strconv.Atoi(strings.TrimSpace(header.Get(name)))
		if err == nil {
			return value, true
		}
	}
	return 0, false
}

func rateHeaderInt64(header http.Header, names ...string) (int64, bool) {
	for _, name := range names {
		value, err := strconv.ParseInt(strings.TrimSpace(header.Get(name)), 10, 64)
		if err == nil {
			return value, true
		}
	}
	return 0, false
}

// RateFromResponse captures quota and server-directed throttling independently.
func RateFromResponse(resp *http.Response, now time.Time) (platform.Rate, bool) {
	if resp.Request != nil {
		if cached, ok := resp.Request.Context().Value(responseRateKey{}).(responseRate); ok {
			return cached.rate, cached.ok
		}
	}
	rate, ok := rateFromResponse(resp, now)
	if resp.Request != nil {
		resp.Request = resp.Request.WithContext(context.WithValue(
			resp.Request.Context(), responseRateKey{}, responseRate{rate: rate, ok: ok},
		))
	}
	return rate, ok
}

func rateFromResponse(resp *http.Response, now time.Time) (platform.Rate, bool) {
	rate, ok := RateFromHeaders(resp.Header)
	if resp.StatusCode != http.StatusTooManyRequests {
		return rate, ok
	}
	header := resp.Header.Get("Retry-After")
	until, explicit := platform.RetryAfter(header, now)
	seconds, err := strconv.ParseInt(header, 10, 64)
	if !explicit || (err == nil && seconds < 0) {
		until = now.Add(platform.DefaultThrottle)
	}
	rate.ThrottleUntil = until
	return rate, true
}
