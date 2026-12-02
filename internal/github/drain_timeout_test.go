package github

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitlab"
)

func testProviderTimeout(t *testing.T, mode string) {
	t.Helper()
	var stall atomic.Bool
	stall.Store(true)
	var targetCalls, silentCalls, healthyRequests atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.Contains(p, "/healthy") || p == "/api/v3/repositories/2" {
			healthyRequests.Add(1)
		}
		shouldStall := (mode == "identity" || mode == "archived") && strings.HasSuffix(p, "/repos/acme/silent") ||
			mode == "optional" && strings.HasSuffix(p, "/silent/releases") ||
			mode == "detail" && strings.HasSuffix(p, "/silent/pulls/1") ||
			mode == "comment" && strings.HasSuffix(p, "/silent/issues/1/comments")
		if shouldStall {
			targetCalls.Add(1)
		}
		if stall.Load() && shouldStall {
			silentCalls.Add(1)
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch p {
		case "/api/v3/repos/acme/silent", "/api/v3/repositories/1":
			_, _ = w.Write([]byte(`{"id":1,"name":"silent","full_name":"acme/silent","owner":{"login":"acme"}}`))
		case "/api/v3/repos/acme/healthy", "/api/v3/repositories/2":
			_, _ = w.Write([]byte(`{"id":2,"name":"healthy","full_name":"acme/healthy","owner":{"login":"acme"}}`))
		case "/api/v3/repos/acme/silent/pulls/1":
			_, _ = w.Write([]byte(`{"id":11,"number":1,"title":"PR","state":"open","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","head":{"sha":"head","ref":"head"},"base":{"sha":"base","ref":"main"}}`))
		case "/api/v3/repos/acme/silent/pulls":
			_, _ = w.Write([]byte(`[{"id":11,"number":1,"title":"PR","state":"open","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","head":{"sha":"head","ref":"head"},"base":{"sha":"base","ref":"main"}}]`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	database := openTestDB(t)
	repoID, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1), Owner: "acme", Name: "silent"})
	require.NoError(t, err)
	now := time.Now().UTC()
	if mode == "detail" || mode == "comment" {
		pr := &db.MergeRequest{RepoID: repoID, Number: 1, PlatformID: 11, State: "open", Title: "PR", CreatedAt: now, UpdatedAt: now, LastActivityAt: now}
		if mode == "comment" {
			pr.UpdatedAt = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			pr.DetailFetchedAt = &now
		}
		_, err = database.UpsertMergeRequest(t.Context(), pr)
		require.NoError(t, err)
	}
	repos := []RepoRef{{Owner: "acme", Name: "silent", PlatformHost: "github.com"}, {Owner: "acme", Name: "healthy", PlatformHost: "github.com"}}
	if mode == "archived" {
		repos[0].Archived = true
	}
	syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, repos, time.Minute, nil, testBudget(1000))
	syncer.SetParallelism(2)
	var results []RepoSyncResult
	syncer.SetOnSyncCompleted(func(got []RepoSyncResult) { results = got })
	t.Cleanup(syncer.Stop)
	syncer.RunOnce(t.Context())
	require.EqualValues(t, 1, silentCalls.Load())
	require.Positive(t, healthyRequests.Load())
	require.Len(t, syncer.Status().RepoErrors, 1)
	require.Equal(t, "acme/silent", syncer.Status().RepoErrors[0].Repository)
	message := "no provider response headers"
	require.Contains(t, syncer.Status().LastError, message)
	if mode == "archived" {
		require.Len(t, results, 2)
		require.Contains(t, results[0].Error, message)
	}
	if mode == "optional" {
		require.Contains(t, syncer.Status().RepoErrors[0].Error, "list open PRs")
	}
	healthy, err := database.GetRepoByIdentity(t.Context(), db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(2), Owner: "acme", Name: "healthy"})
	require.NoError(t, err)
	require.NotNil(t, healthy)
	require.NotNil(t, healthy.LastSyncCompletedAt)
	require.Empty(t, healthy.LastSyncError)
	if mode != "identity" && mode != "archived" {
		stall.Store(false)
		syncer.RunOnce(t.Context())
		require.Empty(t, syncer.Status().RepoErrors)
		require.Greater(t, targetCalls.Load(), int32(1))
	}
}

func TestRunOnceReportsProviderTimeouts(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	shortenBackgroundResponseTimeout(t)
	for _, mode := range []string{"identity", "optional", "detail", "comment", "archived"} {
		t.Run(mode, func(t *testing.T) {
			testProviderTimeout(t, mode)
		})
	}
	t.Run("gitlab", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		t.Cleanup(server.Close)
		client, err := gitlab.NewClient("gitlab.example.com", testTokenSource("token"),
			gitlab.WithBaseURLForTesting(server.URL+"/api/v4"),
			gitlab.WithTransport(WrapSyncBudgetTransport(http.DefaultTransport, nil)))
		require.NoError(t, err)
		registry, err := NewProviderRegistry(nil, client)
		require.NoError(t, err)
		repo := RepoRef{Platform: platform.KindGitLab, PlatformHost: "gitlab.example.com", Owner: "group", Name: "project", RepoPath: "group/project"}
		syncer := NewSyncerWithRegistry(registry, openTestDB(t), nil, []RepoRef{repo}, time.Minute, nil, nil)
		t.Cleanup(syncer.Stop)
		syncer.RunOnce(t.Context())
		require.Contains(t, syncer.Status().LastError, "no provider response headers")
	})
}

func TestRunOnceSilentHostDoesNotBlockHealthyHost(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	shortenBackgroundResponseTimeout(t)
	var silentCalls, healthyCalls atomic.Int32
	silent := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		silentCalls.Add(1)
		<-r.Context().Done()
	}))
	t.Cleanup(silent.Close)
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		healthyCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/repos/acme/healthy") {
			_, _ = w.Write([]byte(`{"id":1,"name":"healthy","full_name":"acme/healthy","owner":{"login":"acme"}}`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(healthy.Close)
	silentClient, err := NewClient(testTokenSource("token"), "silent.example.com", nil, nil, WithBaseURLForTesting(silent.URL))
	require.NoError(t, err)
	healthyClient, err := NewClient(testTokenSource("token"), "healthy.example.com", nil, nil, WithBaseURLForTesting(healthy.URL))
	require.NoError(t, err)
	repos := []RepoRef{
		{Owner: "acme", Name: "one", PlatformHost: "silent.example.com"},
		{Owner: "acme", Name: "two", PlatformHost: "silent.example.com"},
		{Owner: "acme", Name: "three", PlatformHost: "silent.example.com"},
		{Owner: "acme", Name: "four", PlatformHost: "silent.example.com"},
		{Owner: "acme", Name: "healthy", PlatformHost: "healthy.example.com"},
	}
	database := openTestDB(t)
	syncer := NewSyncer(map[string]Client{"silent.example.com": silentClient, "healthy.example.com": healthyClient}, database, nil, repos, time.Minute, nil, nil)
	syncer.SetParallelism(1)
	t.Cleanup(syncer.Stop)
	syncer.RunOnce(t.Context())
	require.EqualValues(t, 1, silentCalls.Load())
	require.Positive(t, healthyCalls.Load())
	repo, err := database.GetRepoByIdentity(t.Context(), db.RepoIdentity{Platform: "github", PlatformHost: "healthy.example.com", Key: platform.RepositoryIDKey(1), Owner: "acme", Name: "healthy"})
	require.NoError(t, err)
	require.NotNil(t, repo)
	require.NotNil(t, repo.LastSyncCompletedAt)
	require.Empty(t, repo.LastSyncError)
}
