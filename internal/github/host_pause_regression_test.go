package github

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/platform"
)

func TestArchiveRequestBlockedByHostPauseCarriesDeadline(t *testing.T) {
	tracker := NewPlatformRateTracker(dbtest.Open(t), "gitea", "forge.example", "host", "rest")
	deadline := time.Now().UTC().Add(time.Minute)
	tracker.UpdateFromRate(platform.Rate{ThrottleUntil: deadline})
	called := false
	transport := WrapHostThrottleTransport(platform.RoundTripFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return nil, nil
	}), tracker)
	request, err := http.NewRequestWithContext(WithArchiveSyncBudget(t.Context()), http.MethodGet, "https://forge.example/archive", nil)
	require.NoError(t, err)
	response, err := transport.RoundTrip(request)
	if response != nil {
		defer response.Body.Close()
	}
	require.ErrorIs(t, err, platform.ErrRateLimited)
	var rateErr *platform.Error
	require.ErrorAs(t, err, &rateErr)
	require.NotNil(t, rateErr.ResetAt)
	assert.Equal(t, deadline, *rateErr.ResetAt)
	assert.False(t, called)
}
