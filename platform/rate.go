package platform

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Rate is observed provider quota data. Storage and admission belong to callers.
type Rate struct {
	Limit         int
	Remaining     int
	Reset         time.Time
	ThrottleUntil time.Time
}

// RateObserver receives wire observations without coupling clients to an
// application's counters, persistence or admission policy.
type RateObserver interface {
	RecordRequest()
	UpdateFromRate(Rate)
}

// DefaultThrottle is the wait used when a 429 has no valid Retry-After.
const DefaultThrottle = time.Minute

// RetryAfter parses a Retry-After header as a duration or HTTP date.
func RetryAfter(header string, now time.Time) (time.Time, bool) {
	value := strings.TrimSpace(header)
	if value == "" {
		return time.Time{}, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds < 0 || seconds > math.MaxInt64/int64(time.Second) {
			return time.Time{}, false
		}
		return now.Add(time.Duration(seconds) * time.Second), true
	}
	at, err := http.ParseTime(value)
	return at, err == nil
}
