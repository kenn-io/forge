package ratelimit

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	platformpkg "go.kenn.io/forge/platform"
)

func TestUnknownQuotaCooldownBacksOffAndExpires(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	rt := NewPlatformRateTracker(openTestDB(t), "bitbucket", "bitbucket.org", "host", "rest")
	rt.UpdateFromRate(platformpkg.Rate{Remaining: 0, Limit: -1})
	paused, wait := rt.ShouldBackoff()
	assert.True(paused)
	assert.Positive(wait)
	assert.True(rt.IsPaused())
	require.NotNil(rt.RetryAt())
	assert.WithinDuration(time.Now().Add(time.Minute), *rt.RetryAt(), time.Second)
	assert.Nil(rt.ResetAt(), "local cooldown is not provider reset data")

	rt.UpdateFromRate(platformpkg.Rate{Remaining: 0, Limit: -1})
	assert.WithinDuration(time.Now().Add(2*time.Minute), *rt.RetryAt(), time.Second)
	for range 4 {
		rt.UpdateFromRate(platformpkg.Rate{Remaining: 0, Limit: -1})
	}
	assert.WithinDuration(time.Now().Add(5*time.Minute), *rt.RetryAt(), time.Second)

	rt.mu.Lock()
	rt.localRetryAt = time.Now().Add(-time.Second)
	rt.mu.Unlock()
	paused, wait = rt.ShouldBackoff()
	assert.False(paused)
	assert.Zero(wait)
	assert.False(rt.IsPaused())
	assert.Nil(rt.RetryAt())
	assert.Zero(rt.Remaining(), "cooldown expiry does not invent remaining quota")

	rt.UpdateFromRate(platformpkg.Rate{Remaining: -1, Limit: -1})
	assert.False(rt.IsPaused())
	rt.UpdateFromRate(platformpkg.Rate{Remaining: 0, Limit: -1})
	require.NotNil(rt.RetryAt())
	assert.WithinDuration(time.Now().Add(time.Minute), *rt.RetryAt(), time.Second, "successful unknown response resets the schedule")
}

func TestUnknownQuotaCooldownClearsOnKnownObservation(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	rt := NewPlatformRateTracker(openTestDB(t), "bitbucket", "bitbucket.org", "host", "rest")
	rt.UpdateFromRate(platformpkg.Rate{Remaining: 0, Limit: -1})
	reset := time.Now().UTC().Add(time.Hour)
	rt.UpdateFromRate(platformpkg.Rate{Remaining: 500, Limit: 1000, Reset: reset})
	paused, wait := rt.ShouldBackoff()
	assert.False(paused)
	assert.Zero(wait)
	assert.False(rt.IsPaused())
	require.NotNil(rt.RetryAt())
	assert.Equal(reset, *rt.RetryAt())
	rt.UpdateFromRate(platformpkg.Rate{Remaining: 0, Limit: -1})
	require.NotNil(rt.RetryAt())
	assert.WithinDuration(time.Now().Add(time.Minute), *rt.RetryAt(), time.Second)
}

func TestHydratedUnknownQuotaGetsOneBoundedCooldown(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	original := NewPlatformRateTracker(d, "bitbucket", "bitbucket.org", "host", "rest")
	original.UpdateFromRate(platformpkg.Rate{Remaining: 0, Limit: -1})
	original.UpdateFromRate(platformpkg.Rate{Remaining: 0, Limit: -1})
	original.Flush()
	reopened := NewPlatformRateTracker(d, "bitbucket", "bitbucket.org", "host", "rest")
	paused, wait := reopened.ShouldBackoff()
	assert.True(paused)
	assert.Positive(wait)
	require.NotNil(reopened.RetryAt())
	assert.WithinDuration(time.Now().Add(time.Minute), *reopened.RetryAt(), time.Second, "retry schedule is local, not persisted quota data")
	assert.True(reopened.IsPaused())
	assert.Nil(reopened.ResetAt())
	reopened.mu.Lock()
	reopened.localRetryAt = time.Now().Add(-time.Second)
	reopened.mu.Unlock()
	paused, wait = reopened.ShouldBackoff()
	assert.False(paused)
	assert.Zero(wait)
	assert.False(reopened.IsPaused())
}

func TestThrottleDeadlinePersistsAndPreservesQuota(t *testing.T) {
	check := assert.New(t)
	t.Run("unknown quota survives close", func(t *testing.T) {
		assert := assert.New(t)
		path := filepath.Join(t.TempDir(), "rate.db")
		var database *db.DB
		t.Cleanup(func() {
			if database != nil {
				_ = database.Close()
			}
		})
		var err error
		database, err = db.Open(path)
		require.NoError(t, err)
		tracker := NewPlatformRateTracker(database, "forgejo", "example.test", "host", "rest")
		deadline := time.Now().UTC().Add(2 * time.Minute)
		tracker.UpdateFromRate(platformpkg.Rate{ThrottleUntil: deadline})
		require.NoError(t, database.Close())
		database = nil
		database, err = db.Open(path)
		require.NoError(t, err)
		restored := NewPlatformRateTracker(database, "forgejo", "example.test", "host", "rest")
		assert.True(restored.IsPaused())
		require.NotNil(t, restored.RetryAt())
		assert.Equal(deadline, *restored.RetryAt())
	})

	d := openTestDB(t)
	rt := NewPlatformRateTracker(d, "forgejo", "example.test", "host", "rest")
	reset := time.Now().UTC().Add(time.Hour)
	rt.UpdateFromRate(platformpkg.Rate{Limit: 100, Remaining: 50, Reset: reset})
	deadline := time.Now().UTC().Add(10 * time.Minute)
	rt.UpdateFromRate(platformpkg.Rate{ThrottleUntil: deadline})
	rt.UpdateFromRate(platformpkg.Rate{ThrottleUntil: deadline.Add(-time.Minute)})
	rt.UpdateFromRate(platformpkg.Rate{Limit: 100, Remaining: 49, Reset: reset})
	check.Equal(49, rt.Remaining())
	check.Equal(100, rt.RateLimit())
	check.True(rt.Throttled())
	check.True(rt.IsPaused())
	rt.Flush()
	restored := NewPlatformRateTracker(d, "forgejo", "example.test", "host", "rest")
	check.True(restored.Throttled())
	check.Equal(deadline, restored.ThrottleUntil())
	row, err := d.GetPlatformRateLimit("forgejo", "example.test", "host", "rest")
	require.NoError(t, err)
	require.NotNil(t, row)
	expiredDeadline := time.Now().UTC().Add(-time.Second)
	require.NoError(t, d.UpsertPlatformRateLimit(
		"forgejo", "example.test", "host", "rest", row.RequestsHour, row.HourStart,
		row.RateRemaining, row.RateLimit, row.RateResetAt, &expiredDeadline,
	))
	expired := NewPlatformRateTracker(d, "forgejo", "example.test", "host", "rest")
	check.False(expired.Throttled())
	check.True(expired.ThrottleUntil().IsZero())
}

func TestThrottleDeadlineControlsRetry(t *testing.T) {
	rt := NewPlatformRateTracker(openTestDB(t), "forgejo", "example.test", "host", "rest")
	now := time.Now().UTC()
	throttle := now.Add(2 * time.Minute)
	reset := now.Add(5 * time.Minute)
	rt.UpdateFromRate(platformpkg.Rate{Limit: 1000, Remaining: 900, Reset: reset})
	rt.UpdateFromRate(platformpkg.Rate{ThrottleUntil: throttle})
	rt.UpdateFromRate(platformpkg.Rate{Limit: 1000, Remaining: 900, Reset: reset})
	assert.True(t, rt.IsPaused())
	require.NotNil(t, rt.RetryAt())
	assert.Equal(t, throttle, *rt.RetryAt())
	rt.UpdateFromRate(platformpkg.Rate{Limit: 1000, Remaining: 100, Reset: reset})
	assert.Equal(t, reset, *rt.RetryAt())
	reset = now.Add(time.Minute)
	rt.UpdateFromRate(platformpkg.Rate{Limit: 1000, Remaining: 100, Reset: reset})
	assert.Equal(t, throttle, *rt.RetryAt())
}
