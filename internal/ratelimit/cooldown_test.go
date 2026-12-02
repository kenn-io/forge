package ratelimit

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/dbtest"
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
	t.Run("survives close and reopen", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		path := filepath.Join(t.TempDir(), "rate.db")
		database := dbtest.OpenAt(t, path)
		rt := NewPlatformRateTracker(database, "forgejo", "example.test", "host", "rest")
		deadline := time.Now().UTC().Add(10 * time.Minute)
		rt.UpdateFromRate(platformpkg.Rate{ThrottleUntil: deadline})
		require.NoError(database.Close())
		d := dbtest.OpenPreparedAt(t, path)
		restored := NewPlatformRateTracker(d, "forgejo", "example.test", "host", "rest")
		assert.True(restored.Throttled())
		require.NotNil(restored.RetryAt())
		assert.Equal(deadline, *restored.RetryAt())
	})
	t.Run("quota updates preserve the later deadline", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		database := dbtest.Open(t)
		rt := NewPlatformRateTracker(database, "forgejo", "example.test", "host", "rest")
		deadline := time.Now().UTC().Add(10 * time.Minute)
		rt.UpdateFromRate(platformpkg.Rate{ThrottleUntil: deadline})
		reset := time.Now().UTC().Add(time.Hour)
		rt.UpdateFromRate(platformpkg.Rate{Limit: 5000, Remaining: 4999, Reset: reset})
		rt.UpdateFromRate(platformpkg.Rate{ThrottleUntil: deadline.Add(-time.Minute)})
		assert.Equal(4999, rt.Remaining())
		assert.Equal(5000, rt.RateLimit())
		assert.True(rt.IsPaused())
		require.NotNil(rt.RetryAt())
		assert.Equal(deadline, *rt.RetryAt())
		rt.Flush()
		restored := NewPlatformRateTracker(database, "forgejo", "example.test", "host", "rest")
		assert.Equal(4999, restored.Remaining())
		assert.Equal(5000, restored.RateLimit())
		assert.Equal(deadline, restored.ThrottleUntil())
	})
	t.Run("ignores an expired persisted deadline", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		database := dbtest.Open(t)
		expiredDeadline := time.Now().UTC().Add(-time.Second)
		require.NoError(database.UpsertPlatformRateLimit(
			"forgejo", "example.test", "host", "rest", 0, time.Now().UTC(), -1, -1, nil,
			&expiredDeadline,
		))
		expired := NewPlatformRateTracker(database, "forgejo", "example.test", "host", "rest")
		assert.False(expired.Throttled())
		assert.True(expired.ThrottleUntil().IsZero())
	})
}

func TestThrottleDeadlineControlsRetry(t *testing.T) {
	rt := NewPlatformRateTracker(openTestDB(t), "forgejo", "example.test", "host", "rest")
	now := time.Now().UTC()
	throttle := now.Add(2 * time.Minute)
	reset := now.Add(5 * time.Minute)
	rt.UpdateFromRate(platformpkg.Rate{Limit: 1000, Remaining: 900, Reset: reset})
	rt.UpdateFromRate(platformpkg.Rate{ThrottleUntil: throttle})
	paused, wait := rt.ShouldBackoff()
	assert.True(t, paused)
	assert.Greater(t, wait, time.Minute)
	rt.UpdateFromRate(platformpkg.Rate{Limit: 1000, Remaining: 100, Reset: reset})
	assert.Equal(t, reset, *rt.RetryAt())
	reset = now.Add(time.Minute)
	rt.UpdateFromRate(platformpkg.Rate{Limit: 1000, Remaining: 100, Reset: reset})
	assert.Equal(t, throttle, *rt.RetryAt())
}

func TestThrottleDeadlineExpires(t *testing.T) {
	rt := NewPlatformRateTracker(openTestDB(t), "forgejo", "example.test", "host", "rest")
	deadline := time.Now().Add(time.Hour)
	rt.UpdateFromRate(platformpkg.Rate{ThrottleUntil: deadline})
	assert.True(t, rt.Throttled())
	assert.True(t, rt.IsPaused())

	rt.mu.Lock()
	rt.throttleUntil = time.Unix(0, 0)
	rt.mu.Unlock()

	assert.False(t, rt.Throttled())
	assert.False(t, rt.IsPaused())
	assert.Nil(t, rt.RetryAt())
}
