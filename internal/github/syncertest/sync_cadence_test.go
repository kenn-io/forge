package syncertest

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ghclient "go.kenn.io/forge/internal/github"
)

func startCadenceSyncer(t *testing.T, onSecondList func()) (*ghclient.Syncer, <-chan time.Time) {
	t.Helper()
	d := openTestDB(t)
	started := make(chan time.Time, 4)
	calls := 0
	client := &mockClient{listOpenPRsFn: func(context.Context, string, string) ([]*gh.PullRequest, error) {
		started <- time.Now()
		calls++
		if calls == 2 && onSecondList != nil {
			onSecondList()
		}
		return nil, nil
	}}
	syncer := ghclient.NewSyncer(
		map[string]ghclient.Client{"github.com": client}, d, nil,
		[]ghclient.RepoRef{{Owner: "acme", Name: "widget", PlatformHost: "github.com"}},
		5*time.Minute,
		map[string]*ghclient.RateTracker{"github.com": ghclient.NewRateTracker(d, "github.com", "host", "rest")}, nil,
	)
	syncer.Start(t.Context())
	t.Cleanup(syncer.Stop)
	return syncer, started
}

func TestScheduledSyncFollowsManualSyncByOneInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		syncer, started := startCadenceSyncer(t, func() { time.Sleep(time.Second) })
		<-started
		time.Sleep(80 * time.Second)
		require.True(t, syncer.TriggerRun(t.Context()))
		manual := <-started
		assert.Equal(t, manual.Add(5*time.Minute), <-started)
	})
}

func TestScheduledSyncKeepsCadenceAfterScopedRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		syncer, started := startCadenceSyncer(t, nil)
		first := <-started
		time.Sleep(80 * time.Second)
		require.True(t, syncer.TriggerRunForRepos(t.Context(), syncer.TrackedRepos()))
		require.Equal(t, first.Add(80*time.Second), <-started)
		assert.Equal(t, first.Add(5*time.Minute), <-started)
	})
}

func TestAutomaticSyncResumesAfterLongPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, started := startCadenceSyncer(t, func() { time.Sleep(11 * time.Minute) })
		first := <-started
		second := <-started
		require.Equal(t, first.Add(5*time.Minute), second)
		third := <-started
		assert.Equal(t, first.Add(16*time.Minute), third,
			"the pending tick must refresh repositories when the long pass ends")
		assert.Equal(t, first.Add(21*time.Minute), <-started,
			"the next refresh must follow the delayed pass by one interval")
	})
}

func TestLongSyncStillHonorsProviderThrottle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		assert := assert.New(t)
		d := openTestDB(t)
		tracker := ghclient.NewRateTracker(d, "github.com", "host", "rest")
		tracker.UpdateFromRate(ghclient.Rate{Limit: 5000, Remaining: 2000, Reset: time.Now().Add(time.Hour)})
		calls := 0
		client := &mockClient{listOpenPRsFn: func(context.Context, string, string) ([]*gh.PullRequest, error) {
			calls++
			if calls == 1 {
				time.Sleep(6 * time.Minute)
			}
			return nil, nil
		}}
		syncer := ghclient.NewSyncer(
			map[string]ghclient.Client{"github.com": client}, d, nil,
			[]ghclient.RepoRef{{Owner: "acme", Name: "widget", PlatformHost: "github.com"}},
			5*time.Minute, map[string]*ghclient.RateTracker{"github.com": tracker}, nil,
		)

		syncer.RunOnce(t.Context())
		assert.Equal(1, calls)
		syncer.RunOnce(t.Context())
		assert.Equal(1, calls, "half-full provider quota still requires a ten-minute cadence")
		time.Sleep(4 * time.Minute)
		syncer.RunOnce(t.Context())
		assert.Equal(2, calls, "elapsed sync work counts toward the throttled cadence")
	})
}
