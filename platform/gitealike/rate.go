package gitealike

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/forge/platform"
)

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
	rate, ok := RateFromHeaders(resp.Header)
	if resp.StatusCode != http.StatusTooManyRequests {
		return rate, ok
	}
	header := resp.Header.Get("Retry-After")
	if seconds, err := strconv.ParseInt(header, 10, 64); err == nil && seconds >= 0 {
		rate.ThrottleUntil = now.Add(time.Duration(seconds) * time.Second)
	} else if at, err := http.ParseTime(header); err == nil {
		rate.ThrottleUntil = at
	} else {
		rate.ThrottleUntil = now.Add(time.Minute)
	}
	return rate, true
}
