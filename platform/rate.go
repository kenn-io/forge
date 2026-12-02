package platform

import (
	"math"
	"net/http"
	"strconv"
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
	if seconds, err := strconv.ParseInt(header, 10, 64); err == nil {
		if seconds < math.MinInt64/int64(time.Second) || seconds > math.MaxInt64/int64(time.Second) {
			return time.Time{}, false
		}
		return now.Add(time.Duration(seconds) * time.Second), true
	}
	at, err := http.ParseTime(header)
	return at, err == nil
}
