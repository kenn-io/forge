package github

import (
	"context"
	"net/http"
	"net/http/httptest"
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

func TestWatchedRefreshRetriesAfterSilentGitHub(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	previous := backgroundResponseTimeout
	backgroundResponseTimeout = 50 * time.Millisecond //nolint:kennlint // deadlinetest: exercise a silent provider without a two-minute wait.
	t.Cleanup(func() { backgroundResponseTimeout = previous })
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

func TestWatchedRefreshRetriesAfterSilentGitLab(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	previous := backgroundResponseTimeout
	backgroundResponseTimeout = 50 * time.Millisecond //nolint:kennlint // deadlinetest: exercise a silent provider without a two-minute wait.
	t.Cleanup(func() { backgroundResponseTimeout = previous })
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	client, err := gitlab.NewClient("gitlab.example.com", testTokenSource("token"),
		gitlab.WithBaseURLForTesting(server.URL+"/api/v4"), gitlab.WithoutRetriesForTesting(),
		gitlab.WithTransport(WrapSyncBudgetTransport(http.DefaultTransport, nil)))
	require.NoError(t, err)
	registry, err := NewProviderRegistry(nil, client)
	require.NoError(t, err)
	repo := RepoRef{Platform: platform.KindGitLab, PlatformHost: "gitlab.example.com", Owner: "group", Name: "project", RepoPath: "group/project"}
	syncer := NewSyncerWithRegistry(registry, openTestDB(t), nil, []RepoRef{repo}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	syncer.SetWatchInterval(time.Nanosecond)
	syncer.SetWatchedMRs([]WatchedMR{{Platform: platform.KindGitLab, PlatformHost: "gitlab.example.com", Owner: "group", Name: "project", Number: 7}})
	syncer.syncWatchedMRs(t.Context())
	firstCalls := calls.Load()
	require.Positive(t, firstCalls)
	syncer.syncWatchedMRs(t.Context())
	require.Greater(t, calls.Load(), firstCalls)
}

func TestRelayRefreshContinuesAfterSilentGitHub(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	previous := backgroundResponseTimeout
	backgroundResponseTimeout = 50 * time.Millisecond //nolint:kennlint // deadlinetest: exercise a silent provider without a two-minute wait.
	t.Cleanup(func() { backgroundResponseTimeout = previous })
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
	case <-time.After(5 * time.Second): //nolint:kennlint // deadlinetest: fail if the worker does not issue the request.
		t.Fatal("first relay request did not start")
	}
	queue.push(hint)
	select {
	case <-entered:
	case <-time.After(5 * time.Second): //nolint:kennlint // deadlinetest: fail if the first request holds the queue.
		t.Fatal("relay queue did not reach the second request")
	}
}

func TestNotificationSyncRetriesAfterSilentGitHub(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	previous := backgroundResponseTimeout
	backgroundResponseTimeout = 50 * time.Millisecond //nolint:kennlint // deadlinetest: exercise a silent provider without a two-minute wait.
	t.Cleanup(func() { backgroundResponseTimeout = previous })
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

func TestRunOnceRecordsStalledGitHubBody(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	previous := backgroundResponseTimeout
	backgroundResponseTimeout = 50 * time.Millisecond //nolint:kennlint // deadlinetest: exercise a stalled response without a two-minute wait.
	t.Cleanup(func() { backgroundResponseTimeout = previous })
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{`))
		w.(http.Flusher).Flush()
		<-release
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	syncer := NewSyncer(map[string]Client{"github.com": client}, openTestDB(t), nil,
		[]RepoRef{{Owner: "acme", Name: "widget", PlatformHost: "github.com"}}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	syncer.RunOnce(t.Context())
	require.Contains(t, syncer.Status().LastError, "no provider response body data")
}

func TestRunOnceRecordsLaterProviderTimeout(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	previous := backgroundResponseTimeout
	backgroundResponseTimeout = 50 * time.Millisecond //nolint:kennlint // deadlinetest: exercise a stalled response without a two-minute wait.
	t.Cleanup(func() { backgroundResponseTimeout = previous })
	var stall atomic.Bool
	stall.Store(true)
	var silentCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stall.Load() && r.URL.Path != "/api/v3/repos/acme/silent" && len(r.URL.Path) >= len("/api/v3/repos/acme/silent/") && r.URL.Path[:len("/api/v3/repos/acme/silent/")] == "/api/v3/repos/acme/silent/" {
			silentCalls.Add(1)
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/repos/acme/silent", "/api/v3/repositories/1":
			_, _ = w.Write([]byte(`{"id":1,"name":"silent","full_name":"acme/silent","owner":{"login":"acme"}}`))
		case "/api/v3/repos/acme/healthy", "/api/v3/repositories/2":
			_, _ = w.Write([]byte(`{"id":2,"name":"healthy","full_name":"acme/healthy","owner":{"login":"acme"}}`))
		case "/api/v3/repos/acme/silent/pulls/1":
			_, _ = w.Write([]byte(`{"id":11,"number":1,"title":"PR","state":"open","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","head":{"sha":"head","ref":"head"},"base":{"sha":"base","ref":"main"}}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(server.Close)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	database := openTestDB(t)
	repoID, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1), Owner: "acme", Name: "silent"})
	require.NoError(t, err)
	now := time.Now().UTC()
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{RepoID: repoID, Number: 1, PlatformID: 11, State: "open", Title: "PR", CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
	require.NoError(t, err)
	syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil,
		[]RepoRef{{Owner: "acme", Name: "silent", PlatformHost: "github.com"}, {Owner: "acme", Name: "healthy", PlatformHost: "github.com"}}, time.Minute, nil, testBudget(1000))
	t.Cleanup(syncer.Stop)
	syncer.RunOnce(t.Context())
	require.EqualValues(t, 1, silentCalls.Load())
	problems := syncer.Status().RepoErrors
	require.Len(t, problems, 1)
	require.Equal(t, "acme/silent", problems[0].Repository)
	require.Contains(t, problems[0].Error, "no provider response headers")
	for i, name := range []string{"silent", "healthy"} {
		identity := db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(int64(i + 1)), Owner: "acme", Name: name}
		repo, err := database.GetRepoByIdentity(t.Context(), identity)
		require.NoError(t, err)
		require.NotNil(t, repo)
		require.NotNil(t, repo.LastSyncCompletedAt)
		if name == "silent" {
			require.Contains(t, repo.LastSyncError, "no provider response headers")
		} else {
			require.Empty(t, repo.LastSyncError)
		}
	}
	stall.Store(false)
	syncer.RunOnce(t.Context())
	require.Empty(t, syncer.Status().RepoErrors)
}

func TestRunOnceRetriesAfterSilentGitHub(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	previous := backgroundResponseTimeout
	backgroundResponseTimeout = 50 * time.Millisecond //nolint:kennlint // deadlinetest: exercise a silent provider without a two-minute wait.
	t.Cleanup(func() { backgroundResponseTimeout = previous })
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
		switch r.URL.Path {
		case "/api/v3/repos/acme/widget":
			_, _ = w.Write([]byte(`{"id":1,"name":"widget","full_name":"acme/widget","owner":{"login":"acme"}}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(server.Close)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	syncer := NewSyncer(map[string]Client{"github.com": client}, openTestDB(t), nil,
		[]RepoRef{{Owner: "acme", Name: "widget", PlatformHost: "github.com"}}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	syncer.RunOnce(t.Context())
	require.Contains(t, syncer.Status().LastError, "no provider response headers")
	firstCalls := calls.Load()
	silent.Store(false)
	syncer.RunOnce(t.Context())
	require.Greater(t, calls.Load(), firstCalls)
	require.Empty(t, syncer.Status().LastError)
}

func TestArchiveRetriesSilentProvidersWhileOtherHostsProgress(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	previous := backgroundResponseTimeout
	backgroundResponseTimeout = 50 * time.Millisecond //nolint:kennlint // deadlinetest: exercise a silent provider without a two-minute wait.
	t.Cleanup(func() { backgroundResponseTimeout = previous })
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
				_, _ = w.Write([]byte(`{"id":1,"name":"silent","full_name":"acme/silent","owner":{"login":"acme"},"path":"silent","path_with_namespace":"acme/silent"}`))
			}))
			t.Cleanup(silent.Close)
			t.Cleanup(func() { close(release) })
			healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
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
				client, err := gitlab.NewClient(host, testTokenSource("token"), gitlab.WithBaseURLForTesting(silent.URL+"/api/v4"), gitlab.WithoutRetriesForTesting(), gitlab.WithTransport(WrapSyncBudgetTransport(http.DefaultTransport, nil)))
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
			service, err := archive.NewService(database, registry, syncer, syncer, nil, nil)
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
					require.Empty(t, states[0].IssueInventory.Cursor())
				} else {
					require.True(t, states[0].IssueInventory.Complete())
				}
			}
		})
	}
}

func TestRunOnceRetriesAfterSilentGitLab(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	previous := backgroundResponseTimeout
	backgroundResponseTimeout = 50 * time.Millisecond //nolint:kennlint // deadlinetest: exercise a silent provider without a two-minute wait.
	t.Cleanup(func() { backgroundResponseTimeout = previous })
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
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/group%2Fproject", "/api/v4/projects/42":
			_, _ = w.Write([]byte(`{"id":42,"path":"project","path_with_namespace":"group/project","name":"Project","default_branch":"main","web_url":"https://gitlab.example.com/group/project"}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(server.Close)
	client, err := gitlab.NewClient("gitlab.example.com", testTokenSource("token"),
		gitlab.WithBaseURLForTesting(server.URL+"/api/v4"), gitlab.WithoutRetriesForTesting(),
		gitlab.WithTransport(WrapSyncBudgetTransport(http.DefaultTransport, nil)))
	require.NoError(t, err)
	registry, err := NewProviderRegistry(nil, client)
	require.NoError(t, err)
	repo := RepoRef{Platform: platform.KindGitLab, PlatformHost: "gitlab.example.com", Owner: "group", Name: "project", RepoPath: "group/project"}
	syncer := NewSyncerWithRegistry(registry, openTestDB(t), nil, []RepoRef{repo}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	syncer.RunOnce(t.Context())
	require.Contains(t, syncer.Status().LastError, "no provider response headers")
	firstCalls := calls.Load()
	silent.Store(false)
	syncer.RunOnce(t.Context())
	require.Greater(t, calls.Load(), firstCalls)
	require.Empty(t, syncer.Status().LastError)
}
