package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/activityrelay"
	"go.kenn.io/forge/internal/archive"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitlab"
)

// shortenBackgroundResponseTimeout lets a test reach a silent provider's timeout without a two-minute wait.
func shortenBackgroundResponseTimeout(t *testing.T) {
	t.Helper()
	previous := backgroundResponseTimeout
	backgroundResponseTimeout = 50 * time.Millisecond
	t.Cleanup(func() { backgroundResponseTimeout = previous })
}

func TestWatchedRefreshRetriesAfterSilentGitHub(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	shortenBackgroundResponseTimeout(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	syncer := NewSyncer(map[string]Client{"github.com": client}, openTestDB(t), nil,
		[]RepoRef{{Owner: "acme", Name: "widget", PlatformHost: "github.com"}}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	syncer.SetWatchInterval(time.Nanosecond)
	syncer.SetWatchedMRs([]WatchedMR{{Owner: "acme", Name: "widget", Number: 7}})
	syncer.syncWatchedMRs(t.Context())
	firstCalls := calls.Load()
	require.Positive(t, firstCalls)
	syncer.syncWatchedMRs(t.Context())
	require.Greater(t, calls.Load(), firstCalls)
}

func TestRelayRefreshContinuesAfterSilentGitHub(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	shortenBackgroundResponseTimeout(t)
	entered := make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	database := openTestDB(t)
	_, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1), Owner: "acme", Name: "widget"})
	require.NoError(t, err)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	repo := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(1), Owner: "acme", Name: "widget"}
	syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, []RepoRef{repo}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	ctx, cancel := context.WithCancel(t.Context())
	queue := &relayQueue{signal: make(chan struct{}, 1)}
	done := make(chan struct{})
	go func() { defer close(done); syncer.drainRelayQueue(ctx, queue) }()
	t.Cleanup(func() { cancel(); <-done })
	hint := activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: 1, Target: activityrelay.Repository}
	queue.push(hint)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "first relay request did not start")
	}
	queue.push(hint)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "relay queue did not reach the second request")
	}
}

func TestNotificationSyncRetriesAfterSilentGitHub(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	shortenBackgroundResponseTimeout(t)
	var silent atomic.Bool
	silent.Store(true)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if silent.Load() {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(server.Close)
	database := openTestDB(t)
	_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(t, err)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil,
		[]RepoRef{{Owner: "acme", Name: "widget", PlatformHost: "github.com"}}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	err = syncer.RunNotificationSync(t.Context())
	require.ErrorContains(t, err, "no provider response headers")
	status := syncer.NotificationSyncStatus()
	require.False(t, status.Running)
	require.Contains(t, status.LastError, "no provider response headers")
	firstCalls := calls.Load()
	silent.Store(false)
	_ = syncer.RunNotificationSync(t.Context())
	require.Greater(t, calls.Load(), firstCalls)
	require.False(t, syncer.NotificationSyncStatus().Running)
}

func TestArchiveRetriesSilentProvidersWhileOtherHostsProgress(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	shortenBackgroundResponseTimeout(t)
	for _, kind := range []platform.Kind{platform.KindGitHub, platform.KindGitLab} {
		t.Run(string(kind), func(t *testing.T) {
			var stall atomic.Bool
			release := make(chan struct{})
			silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if stall.Load() {
					select {
					case <-r.Context().Done():
					case <-release:
					}
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/issues") || strings.HasSuffix(r.URL.Path, "/merge_requests") || strings.HasSuffix(r.URL.Path, "/pulls") {
					_, _ = w.Write([]byte(`[]`))
					return
				}
				if r.URL.Path == "/api/graphql" {
					_, _ = w.Write([]byte(`{"data":{"repository":{"issues":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}`))
					return
				}
				_, _ = w.Write([]byte(`{"id":1,"name":"silent","full_name":"acme/silent","owner":{"login":"acme"},"path":"silent","path_with_namespace":"acme/silent"}`))
			}))
			t.Cleanup(silent.Close)
			t.Cleanup(func() { close(release) })
			healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/pulls") {
					_, _ = w.Write([]byte(`[]`))
					return
				}
				if r.URL.Path != "/api/graphql" {
					_, _ = w.Write([]byte(`{"id":2,"name":"healthy","full_name":"acme/healthy","owner":{"login":"acme"}}`))
					return
				}
				_, _ = w.Write([]byte(`{"data":{"repository":{"issues":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}`))
			}))
			t.Cleanup(healthy.Close)
			var failingProvider platform.Provider
			host := "github.com"
			if kind == platform.KindGitHub {
				failingProvider = newArchiveTestGitHubProvider(t, silent.URL)
			} else {
				host = "gitlab.example.com"
				client, err := gitlab.NewClient(host, testTokenSource("token"), gitlab.WithBaseURLForTesting(silent.URL+"/api/v4"), gitlab.WithTransport(WrapSyncBudgetTransport(http.DefaultTransport, nil)))
				require.NoError(t, err)
				failingProvider = client
			}
			healthyClient, err := NewClient(testTokenSource("token"), "github.example.com", nil, nil, WithBaseURLForTesting(healthy.URL))
			require.NoError(t, err)
			healthyProvider := newTestGitHubProvider(t, "github.example.com", healthyClient)
			registry, err := platform.NewRegistry(failingProvider, healthyProvider)
			require.NoError(t, err)
			refs := []platform.RepoRef{
				{Platform: kind, Host: host, Owner: "acme", Name: "silent", RepoPath: "acme/silent", Key: platform.RepositoryIDKey(1)},
				{Platform: platform.KindGitHub, Host: "github.example.com", Owner: "acme", Name: "healthy", RepoPath: "acme/healthy", Key: platform.RepositoryIDKey(2)},
			}
			database := dbtest.Open(t)
			configured := make([]RepoRef, 0, len(refs))
			for _, ref := range refs {
				configured = append(configured, RepoRef{Platform: ref.Platform, PlatformHost: ref.Host, Owner: ref.Owner, Name: ref.Name, RepoPath: ref.RepoPath, Key: ref.Key})
			}
			trackers := map[string]*RateTracker{}
			budgets := map[string]*SyncBudget{}
			for _, ref := range refs {
				key := RateBucketKey(string(ref.Platform), ref.Host, "host")
				tracker := NewPlatformRateTracker(database, string(ref.Platform), ref.Host, "host", "rest")
				tracker.UpdateFromRate(Rate{Limit: 5000, Remaining: 5000, Reset: time.Now().Add(time.Minute)})
				trackers[key] = tracker
				budgets[key] = NewSyncBudget(5000)
			}
			syncer := NewSyncerWithRegistry(registry, database, nil, configured, time.Minute, trackers, budgets)
			now := time.Now().UTC()
			service, err := archive.NewService(database, registry, syncer, syncer, nil, archiveLifecycleClock{now: func() time.Time { return now }})
			require.NoError(t, err)
			requireEnsureConfigured(t, service, refs)
			_, err = service.Start(t.Context(), refs)
			require.NoError(t, err)
			stall.Store(true)
			err = service.RunEligible(t.Context())
			require.ErrorContains(t, err, "no provider response headers")
			for i, ref := range refs {
				repo, err := database.GetRepoByIdentity(t.Context(), platformdb.DBRepoIdentity(ref))
				require.NoError(t, err)
				require.NotNil(t, repo)
				states, err := database.ListArchiveRepoStates(t.Context(), []int64{repo.ID})
				require.NoError(t, err)
				require.Len(t, states, 1)
				if i == 0 {
					require.Equal(t, string(db.ArchiveErrorCodeTransient), *states[0].LastErrorCode)
					require.NotNil(t, states[0].NextRetryAt)
					now = states[0].NextRetryAt.Add(time.Second)
					require.Empty(t, states[0].IssueInventory.Cursor())
				} else {
					require.True(t, states[0].IssueInventory.Complete())
				}
			}
			stall.Store(false)
			require.NoError(t, service.RunEligible(t.Context()))
			repo, err := database.GetRepoByIdentity(t.Context(), platformdb.DBRepoIdentity(refs[0]))
			require.NoError(t, err)
			states, err := database.ListArchiveRepoStates(t.Context(), []int64{repo.ID})
			require.NoError(t, err)
			require.Len(t, states, 1)
			require.True(t, states[0].IssueInventory.Complete())
			require.Nil(t, states[0].LastErrorCode)
		})
	}
}
