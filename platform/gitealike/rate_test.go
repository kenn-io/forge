package gitealike

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRateFromHeadersRequiresCompleteProviderTuple(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	reset := time.Now().UTC().Add(30 * time.Minute).Unix()
	complete := http.Header{
		"X-Ratelimit-Limit":     []string{"5000"},
		"X-Ratelimit-Remaining": []string{"4999"},
		"X-Ratelimit-Reset":     []string{strconv.FormatInt(reset, 10)},
	}

	rate, ok := RateFromHeaders(complete)
	require.True(ok)
	assert.Equal(5000, rate.Limit)
	assert.Equal(4999, rate.Remaining)
	assert.Equal(reset, rate.Reset.Unix())

	complete.Del("X-Ratelimit-Reset")
	_, ok = RateFromHeaders(complete)
	assert.False(ok)
}

func TestRateFromResponse(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		status  int
		headers http.Header
		ok      bool
		limit   int
		until   time.Time
	}{
		{"ordinary", http.StatusOK, http.Header{}, false, 0, time.Time{}},
		{"bare", http.StatusTooManyRequests, http.Header{}, true, 0, now.Add(time.Minute)},
		{"negative", http.StatusTooManyRequests, http.Header{"Retry-After": {"-1"}}, true, 0, now.Add(time.Minute)},
		{"zero", http.StatusTooManyRequests, http.Header{"Retry-After": {"0"}}, true, 0, now},
		{"past date", http.StatusTooManyRequests, http.Header{"Retry-After": {now.Add(-time.Minute).Format(http.TimeFormat)}}, true, 0, now.Add(-time.Minute)},
		{"quota", http.StatusTooManyRequests, http.Header{"Retry-After": {"120"}, "X-Ratelimit-Limit": {"5000"}, "X-Ratelimit-Remaining": {"23"}, "X-Ratelimit-Reset": {"1800000000"}}, true, 5000, now.Add(2 * time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rate, ok := RateFromResponse(&http.Response{StatusCode: tc.status, Header: tc.headers}, now)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.limit, rate.Limit)
			assert.Equal(t, tc.until, rate.ThrottleUntil)
		})
	}
}
