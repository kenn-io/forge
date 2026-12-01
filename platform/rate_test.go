package platform

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, header string
		want         time.Time
		ok           bool
	}{
		{"seconds", "120", now.Add(2 * time.Minute), true},
		{"date", now.Add(time.Hour).Format(http.TimeFormat), now.Add(time.Hour), true},
		{"empty", "", time.Time{}, false},
		{"malformed", "later", time.Time{}, false},
		{"negative", "-1", time.Time{}, false},
		{"duration overflow", "9223372037", time.Time{}, false},
		{"integer overflow", "9223372036854775808", time.Time{}, false},
		{"zero", "0", now, true},
		{"past", now.Add(-time.Hour).Format(http.TimeFormat), now.Add(-time.Hour), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := RetryAfter(tc.header, now)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}
