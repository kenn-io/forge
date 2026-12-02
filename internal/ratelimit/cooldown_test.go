package ratelimit

import (
	"database/sql"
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
	for _, knownQuota := range []bool{false, true} {
		name := "unknown quota"
		if knownQuota {
			name = "known quota"
		}
		t.Run(name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			path := filepath.Join(t.TempDir(), "rate.db")
			database := dbtest.OpenAt(t, path)
			rt := NewPlatformRateTracker(database, "forgejo", "example.test", "host", "rest")
			deadline := time.Now().UTC().Add(10 * time.Minute)
			rt.UpdateFromRate(platformpkg.Rate{ThrottleUntil: deadline})
			if knownQuota {
				rt.UpdateFromRate(platformpkg.Rate{Limit: 5000, Remaining: 4999, Reset: time.Now().UTC().Add(time.Hour)})
			}
			rt.UpdateFromRate(platformpkg.Rate{ThrottleUntil: deadline.Add(-time.Minute)})
			assert.True(rt.Throttled())
			require.NoError(database.Close())
			d := dbtest.OpenPreparedAt(t, path)
			restored := NewPlatformRateTracker(d, "forgejo", "example.test", "host", "rest")
			assert.True(restored.Throttled())
			assert.Equal(deadline, restored.throttleUntil)
			if knownQuota {
				assert.Equal(4999, restored.Remaining())
				assert.Equal(5000, restored.RateLimit())
			}
		})
	}
	t.Run("ignores an expired persisted deadline", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		path := filepath.Join(t.TempDir(), "rate.db")
		database := dbtest.OpenAt(t, path)
		require.NoError(database.UpsertPlatformRateLimit("forgejo", "example.test", "host", "rest", 0, time.Now().UTC(), -1, -1, nil))
		require.NoError(database.Close())
		raw, err := sql.Open("sqlite", path)
		require.NoError(err)
		_, err = raw.ExecContext(t.Context(), "UPDATE forge_rate_limits SET throttle_retry_at = ?", time.Now().UTC().Add(-time.Second))
		require.NoError(err)
		require.NoError(raw.Close())
		database = dbtest.OpenPreparedAt(t, path)
		expired := NewPlatformRateTracker(database, "forgejo", "example.test", "host", "rest")
		assert.False(expired.Throttled())
		assert.True(expired.throttleUntil.IsZero())
	})
}

func TestAbandonedTrackerDoesNotOverwriteDeadline(t *testing.T) {
	database := dbtest.Open(t)
	abandoned := NewPlatformRateTracker(database, "forgejo", "example.test", "host", "rest")
	live := NewPlatformRateTracker(database, "forgejo", "example.test", "host", "rest")
	abandoned.RecordRequest()
	deadline := time.Now().UTC().Add(time.Hour)
	live.UpdateFromRate(platformpkg.Rate{ThrottleUntil: deadline})
	live.Flush()
	abandoned.Flush()
	restored := NewPlatformRateTracker(database, "forgejo", "example.test", "host", "rest")
	assert.Equal(t, deadline, restored.throttleUntil)
}
