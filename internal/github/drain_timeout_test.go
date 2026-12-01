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
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitlab"
)

func testProviderTimeout(t *testing.T, mode string) {
	t.Helper()
	var stall atomic.Bool
	stall.Store(true)
	var silentCalls, healthyRequests atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.Contains(p, "/healthy") || p == "/api/v3/repositories/2" {
			healthyRequests.Add(1)
		}
		shouldStall := mode == "identity" && strings.HasSuffix(p, "/repos/acme/silent") ||
			mode == "overview" && strings.HasSuffix(p, "/silent/releases") ||
			mode == "detail" && strings.HasSuffix(p, "/silent/pulls/1") ||
			strings.HasPrefix(mode, "comment") && strings.HasSuffix(p, "/silent/issues/1/comments")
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
	if mode == "identity" {
		require.NoError(t, database.UpdateRepoSyncCompleted(t.Context(), repoID, time.Now().Add(-time.Hour), ""))
	}
	now := time.Now().UTC()
	fetched := now.Add(-time.Hour)
	pr := &db.MergeRequest{RepoID: repoID, Number: 1, PlatformID: 11, State: "open", Title: "PR", CreatedAt: now, UpdatedAt: now, LastActivityAt: now}
	if strings.HasPrefix(mode, "comment") {
		pr.DetailFetchedAt = &fetched
	}
	_, err = database.UpsertMergeRequest(t.Context(), pr)
	require.NoError(t, err)
	if mode == "comment issue" {
		_, err = database.UpsertIssue(t.Context(), &db.Issue{RepoID: repoID, Number: 1, PlatformID: 12, State: "open", Title: "Issue", CreatedAt: now, UpdatedAt: now, LastActivityAt: now, DetailFetchedAt: &fetched})
		require.NoError(t, err)
	}
	repos := []RepoRef{{Owner: "acme", Name: "silent", PlatformHost: "github.com"}, {Owner: "acme", Name: "healthy", PlatformHost: "github.com"}}
	syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, repos, time.Minute, nil, testBudget(1000))
	t.Cleanup(syncer.Stop)
	if strings.HasPrefix(mode, "comment") {
		ctx, timeouts := withDrainTimeouts(withBackgroundResponseTimeout(t.Context()))
		if mode == "comment issue" {
			syncer.queueIssueCommentSync(repos[0], repoID, 1, &fetched)
		} else {
			syncer.queuePRCommentSync(repos[0], repoID, 1, &fetched)
		}
		syncer.drainPendingCommentSyncs(ctx, map[string]bool{"github.com": true})
		require.EqualValues(t, 1, silentCalls.Load())
		entry, ok := timeouts.Load(repoFailKey(repos[0]))
		require.True(t, ok)
		first := entry.(*drainTimeout).first.Load()
		require.NotNil(t, first)
		require.ErrorIs(t, *first, context.DeadlineExceeded)
		return
	}
	syncer.RunOnce(t.Context())
	require.EqualValues(t, 1, silentCalls.Load())
	require.Positive(t, healthyRequests.Load())
	require.Len(t, syncer.Status().RepoErrors, 1)
	require.Equal(t, "acme/silent", syncer.Status().RepoErrors[0].Repository)
	message := "no provider response headers"
	require.Contains(t, syncer.Status().LastError, message)
	repo, err := database.GetRepoByIdentity(t.Context(), db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1), Owner: "acme", Name: "silent"})
	require.NoError(t, err)
	require.NotNil(t, repo.LastSyncCompletedAt)
	require.Contains(t, repo.LastSyncError, message)
	if mode == "identity" {
		require.Contains(t, repo.LastSyncError, "resolve repo identity acme/silent")
	}
	if mode == "overview" {
		require.Contains(t, repo.LastSyncError, "list open PRs")
		require.Contains(t, syncer.Status().RepoErrors[0].Error, "list open PRs")
	}
	healthy, err := database.GetRepoByIdentity(t.Context(), db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(2), Owner: "acme", Name: "healthy"})
	require.NoError(t, err)
	require.NotNil(t, healthy)
	require.NotNil(t, healthy.LastSyncCompletedAt)
	require.Empty(t, healthy.LastSyncError)
	stall.Store(false)
	syncer.RunOnce(t.Context())
	require.Empty(t, syncer.Status().RepoErrors)
}

func TestRunOnceReportsProviderTimeouts(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	shortenBackgroundResponseTimeout(t)
	for _, mode := range []string{"identity", "overview", "detail"} {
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

func TestCommentDrainRecordsProviderTimeouts(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	shortenBackgroundResponseTimeout(t)
	for _, mode := range []string{"comment PR", "comment issue"} {
		t.Run(mode, func(t *testing.T) {
			testProviderTimeout(t, mode)
		})
	}
}
