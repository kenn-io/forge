package github

import (
	"fmt"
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
	var targetCalls, silentCalls, healthyRequests, fullDetailCalls atomic.Int32
	updated := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.Contains(p, "/healthy") || p == "/api/v3/repositories/2" {
			healthyRequests.Add(1)
		}
		if strings.HasSuffix(p, "/silent/pulls/1") {
			fullDetailCalls.Add(1)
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
			if mode == "archived" {
				_, _ = w.Write([]byte(`{"id":1,"name":"silent","full_name":"acme/silent","owner":{"login":"acme"},"archived":true}`))
			} else {
				_, _ = w.Write([]byte(`{"id":1,"name":"silent","full_name":"acme/silent","owner":{"login":"acme"}}`))
			}
		case "/api/v3/repos/acme/healthy", "/api/v3/repositories/2":
			_, _ = w.Write([]byte(`{"id":2,"name":"healthy","full_name":"acme/healthy","owner":{"login":"acme"}}`))
		case "/api/v3/repos/acme/silent/pulls/1":
			_, _ = w.Write([]byte(`{"id":11,"number":1,"title":"PR","state":"open","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","head":{"sha":"head","ref":"head"},"base":{"sha":"base","ref":"main"}}`))
		case "/api/v3/repos/acme/silent/pulls":
			_, _ = fmt.Fprintf(w, `[{"id":11,"number":1,"title":"PR","state":"open","created_at":"%s","updated_at":"%s","head":{"sha":"head","ref":"head"},"base":{"sha":"base","ref":"main"}}]`, updated.Format(time.RFC3339), updated.Format(time.RFC3339))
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
			pr.UpdatedAt = updated
			pr.LastActivityAt = updated
			pr.HeadBranch = "head"
			pr.BaseBranch = "main"
			pr.PlatformHeadSHA = "head"
			pr.PlatformBaseSHA = "base"
			pr.MergeableState = "clean"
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
	if mode == "detail" || mode == "comment" {
		require.Len(t, results, 2)
		require.Contains(t, results[0].Error, message)
	}
	if mode == "comment" {
		require.Zero(t, fullDetailCalls.Load())
	}
	if mode == "optional" {
		require.Contains(t, syncer.Status().RepoErrors[0].Error, "list open PRs")
	}
	healthy, err := database.GetRepoByIdentity(t.Context(), db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(2), Owner: "acme", Name: "healthy"})
	require.NoError(t, err)
	require.NotNil(t, healthy)
	require.NotNil(t, healthy.LastSyncCompletedAt)
	require.Empty(t, healthy.LastSyncError)
	if mode != "identity" {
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
		require.Len(t, syncer.Status().RepoErrors, 1)
		require.Equal(t, "group/project", syncer.Status().RepoErrors[0].Repository)
	})
}

func TestManualSyncReleasesSlotAfterProviderTimeout(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	shortenBackgroundResponseTimeout(t)
	for _, provider := range []string{"github", "gitlab"} {
		for _, scoped := range []bool{false, true} {
			name := provider + "/full"
			if scoped {
				name = provider + "/scoped"
			}
			t.Run(name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
				t.Cleanup(server.Close)
				repo := RepoRef{Owner: "acme", Name: "project", PlatformHost: "github.com"}
				var syncer *Syncer
				if provider == "github" {
					client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
					require.NoError(t, err)
					syncer = NewSyncer(map[string]Client{"github.com": client}, openTestDB(t), nil, []RepoRef{repo}, time.Minute, nil, nil)
				} else {
					client, err := gitlab.NewClient("gitlab.example.com", testTokenSource("token"), gitlab.WithBaseURLForTesting(server.URL+"/api/v4"), gitlab.WithTransport(WrapSyncBudgetTransport(http.DefaultTransport, nil)))
					require.NoError(t, err)
					registry, err := NewProviderRegistry(nil, client)
					require.NoError(t, err)
					repo = RepoRef{Platform: platform.KindGitLab, PlatformHost: "gitlab.example.com", Owner: "acme", Name: "project", RepoPath: "acme/project"}
					syncer = NewSyncerWithRegistry(registry, openTestDB(t), nil, []RepoRef{repo}, time.Minute, nil, nil)
				}
				t.Cleanup(syncer.Stop)
				done := make(chan []RepoSyncResult, 2)
				syncer.SetOnSyncCompleted(func(results []RepoSyncResult) { done <- results })
				var accepted bool
				if scoped {
					accepted = syncer.TriggerRunForRepos(t.Context(), []RepoRef{repo})
				} else {
					accepted = syncer.TriggerRun(t.Context())
				}
				require.True(t, accepted)
				select {
				case results := <-done:
					require.Contains(t, results[0].Error, "no provider response headers")
				case <-time.After(5 * time.Second):
					require.FailNow(t, "manual sync did not release its slot")
				}
				require.Eventually(t, func() bool { return !syncer.Status().Running }, 5*time.Second, time.Millisecond)
				syncer.RunOnce(t.Context())
				select {
				case results := <-done:
					require.Contains(t, results[0].Error, "no provider response headers")
				case <-time.After(5 * time.Second):
					require.FailNow(t, "scheduled sync did not finish")
				}
			})
		}
	}
}

func TestProviderClientsCompleteSlowStreamingPages(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	shortenBackgroundResponseTimeout(t)
	for _, provider := range []string{"github", "gitlab"} {
		t.Run(provider, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				for _, part := range []string{"[", " ", " ", "]"} {
					if _, err := w.Write([]byte(part)); err != nil {
						return
					}
					w.(http.Flusher).Flush()
					select {
					case <-time.After(time.Second):
					case <-r.Context().Done():
						return
					}
				}
			}))
			t.Cleanup(server.Close)
			ctx := withBackgroundResponseTimeout(t.Context())
			start := time.Now()
			if provider == "github" {
				client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
				require.NoError(t, err)
				items, err := client.ListOpenPullRequests(ctx, "acme", "project")
				require.NoError(t, err)
				require.Empty(t, items)
			} else {
				client, err := gitlab.NewClient("gitlab.example.com", testTokenSource("token"), gitlab.WithBaseURLForTesting(server.URL+"/api/v4"), gitlab.WithTransport(WrapSyncBudgetTransport(http.DefaultTransport, nil)))
				require.NoError(t, err)
				items, err := client.ListOpenMergeRequests(ctx, platform.RepoRef{Key: platform.RepositoryIDKey(1), Owner: "acme", Name: "project"})
				require.NoError(t, err)
				require.Empty(t, items)
			}
			require.Greater(t, time.Since(start), backgroundResponseTimeout)
		})
	}
}
