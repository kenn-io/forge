package github

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/tokenauthtest"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/forgejo"
	"go.kenn.io/forge/platform/gitea"
)

func testGiteaLike429PausesOnlyAffectedHost(t *testing.T) {
	for _, throttledKind := range []platform.Kind{platform.KindForgejo, platform.KindGitea} {
		t.Run(string(throttledKind), func(t *testing.T) {
			database := dbtest.Open(t)

			var throttledRequests atomic.Int32
			throttledServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				throttledRequests.Add(1)
				w.Header().Set("Retry-After", "120")
				http.Error(w, "throttled", http.StatusTooManyRequests)
			}))
			t.Cleanup(throttledServer.Close)

			var healthyRequests atomic.Int32
			healthyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/repos/owner/healthy" {
					http.NotFound(w, r)
					return
				}
				healthyRequests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":1,"name":"healthy","full_name":"owner/healthy","owner":{"id":2,"login":"owner"},"archived":true}`))
			}))
			t.Cleanup(healthyServer.Close)

			throttledHost := "throttled.example"
			healthyHost := "healthy.example"
			tracker := NewPlatformRateTracker(database, string(throttledKind), throttledHost, "host", "rest")
			throttled, err := newGiteaLikeThrottleTestClient(throttledKind, throttledHost, throttledServer, tracker)
			require.NoError(t, err)
			healthyKind := platform.KindGitea
			if throttledKind == platform.KindGitea {
				healthyKind = platform.KindForgejo
			}
			healthy, err := newGiteaLikeThrottleTestClient(healthyKind, healthyHost, healthyServer, nil)
			require.NoError(t, err)

			registry, err := platform.NewRegistry(throttled, healthy)
			require.NoError(t, err)
			repos := []RepoRef{
				{Platform: throttledKind, PlatformHost: throttledHost, Owner: "owner", Name: "first"},
				{Platform: healthyKind, PlatformHost: healthyHost, Owner: "owner", Name: "healthy"},
				{Platform: throttledKind, PlatformHost: throttledHost, Owner: "owner", Name: "second"},
			}
			bucket := RateBucketKey(string(throttledKind), throttledHost, "host")
			syncer := NewSyncerWithRegistry(
				registry, database, nil, repos, time.Minute,
				map[string]*RateTracker{bucket: tracker}, nil,
			)
			t.Cleanup(syncer.Stop)

			work, state := newThrottleTestWork(repos)
			syncer.runWorker(t.Context(), work, state)

			assert.EqualValues(t, 1, throttledRequests.Load(), "later repositories on the throttled host are not requested")
			assert.EqualValues(t, 1, healthyRequests.Load(), "the other provider continues the same pass")
			assert.True(t, tracker.Throttled())
		})
	}
}

func newGiteaLikeThrottleTestClient(
	kind platform.Kind,
	host string,
	server *httptest.Server,
	tracker platform.RateObserver,
) (platform.Provider, error) {
	switch kind {
	case platform.KindForgejo:
		return forgejo.NewClient(host, tokenauthtest.Source("token"),
			forgejo.WithBaseURLForTesting(server.URL),
			forgejo.WithTransport(server.Client().Transport),
			forgejo.WithRateTracker(tracker),
		)
	case platform.KindGitea:
		return gitea.NewClient(host, tokenauthtest.Source("token"),
			gitea.WithBaseURL(server.URL, true),
			gitea.WithTransport(server.Client().Transport),
			gitea.WithRateTracker(tracker),
		)
	default:
		return nil, platform.ErrUnsupportedCapability
	}
}

func newThrottleTestWork(repos []RepoRef) (chan repoWork, *runState) {
	work := make(chan repoWork, len(repos))
	for i, repo := range repos {
		work <- repoWork{index: i, repo: repo}
	}
	close(work)
	var completed, maxShown atomic.Int32
	var canceled atomic.Bool
	var mu sync.Mutex
	var lastErr, ceilingKey, ceilingReset string
	var errorCode SyncErrorCode
	state := &runState{
		completed: &completed, maxShown: &maxShown, canceled: &canceled,
		errMu: &mu, lastErr: &lastErr, lastErrorCode: &errorCode,
		lastErrorCeilingKey: &ceilingKey, lastErrorCeilingResetAt: &ceilingReset,
		total: len(repos), results: make([]RepoSyncResult, len(repos)),
	}
	return work, state
}

func TestGiteaLike429IsRecheckedAfterQuotaWait(t *testing.T) {
	database := dbtest.Open(t)
	const host = "gitea.example"
	tracker := NewPlatformRateTracker(database, string(platform.KindGitea), host, "host", "rest")
	tracker.UpdateFromRate(platform.Rate{Limit: 500, Remaining: 0, Reset: time.Now().Add(2 * time.Second)})

	var repoReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/repos/owner/trigger" {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		repoReads.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)
	provider, err := gitea.NewClient(host, tokenauthtest.Source("token"),
		gitea.WithBaseURL(server.URL, true),
		gitea.WithTransport(server.Client().Transport),
		gitea.WithRateTracker(tracker),
		gitea.WithServerVersion("1.24.0"),
	)
	require.NoError(t, err)
	registry, err := platform.NewRegistry(provider)
	require.NoError(t, err)
	repos := []RepoRef{
		{Platform: platform.KindGitea, PlatformHost: host, Owner: "owner", Name: "one"},
		{Platform: platform.KindGitea, PlatformHost: host, Owner: "owner", Name: "two"},
	}
	bucket := RateBucketKey(string(platform.KindGitea), host, "host")
	syncer := NewSyncerWithRegistry(
		registry, database, nil, repos, time.Minute,
		map[string]*RateTracker{bucket: tracker}, nil,
	)
	t.Cleanup(syncer.Stop)
	waiting := make(chan struct{})
	var waitOnce sync.Once
	syncer.SetOnStatusChange(func(status *SyncStatus) {
		if strings.HasPrefix(status.Progress, "rate limited, waiting ") {
			waitOnce.Do(func() { close(waiting) })
		}
	})
	work, state := newThrottleTestWork(repos)
	done := make(chan struct{})
	go func() {
		defer close(done)
		syncer.runWorker(t.Context(), work, state)
	}()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "worker did not wait for the existing quota reset")
	}
	_, _ = provider.GetRepository(t.Context(), platform.RepoRef{
		Platform: platform.KindGitea, Host: host, Owner: "owner", Name: "trigger",
	})
	require.True(t, tracker.Throttled(), "trigger response should pause the host for 120 seconds")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "worker did not finish after its quota wait")
	}
	assert.Zero(t, repoReads.Load(), "worker must recheck host admission after waiting")
}
