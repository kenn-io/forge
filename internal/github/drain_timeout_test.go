package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitlab"
)

func TestDrainFreshnessProbeRecordsTimeout(t *testing.T) { //nolint:paralleltest // Changes the background timeout.
	shortenBackgroundResponseTimeout(t)
	for _, tc := range []struct {
		name       string
		firstOwner string
		split      bool
	}{
		{name: "same batch", firstOwner: "beta"},
		{name: "separate batches", firstOwner: "alpha", split: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 && tc.split {
					_, _ = w.Write([]byte(`{"data":{"pr0":{"pullRequest":{"updatedAt":"2026-01-01T00:00:00Z","state":"OPEN"}}}}`))
					return
				}
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}))
			t.Cleanup(server.Close)
			t.Cleanup(func() { close(release) })
			first := RepoRef{Owner: tc.firstOwner, Name: "app", PlatformHost: "github.com"}
			second := RepoRef{Owner: "beta", Name: "other", PlatformHost: "github.com"}
			syncer := NewSyncer(nil, openTestDB(t), nil, []RepoRef{first, second}, time.Minute, nil, nil)
			t.Cleanup(syncer.Stop)
			syncer.SetFetchers(map[string]*GraphQLFetcher{"github.com": NewGraphQLFetcher(testTokenSource("token"), "github.com", nil, nil, WithGraphQLEndpointForTesting(server.URL))})
			ctx := withDrainTimeouts(withBackgroundResponseTimeout(t.Context()))
			results := syncer.probeFreshness(ctx, []freshnessTarget{
				{repo: first, key: "first", ref: PullRequestFreshnessRef{Owner: first.Owner, Name: first.Name, Number: 1}},
				{repo: second, ref: PullRequestFreshnessRef{Owner: second.Owner, Name: second.Name, Number: 2}},
			}, prCompleteFreshnessFields, true)
			timeouts := ctx.Value(drainTimeoutsKey{}).(*sync.Map)
			firstTimeout, found := timeouts.LoadOrStore(repoFailKey(first), &drainTimeout{repo: first})
			if tc.split {
				require.EqualValues(t, 2, calls.Load())
				require.Contains(t, results, "first")
				require.Nil(t, firstTimeout.(*drainTimeout).first.Load())
			} else {
				require.EqualValues(t, 1, calls.Load())
				require.True(t, found)
				timeout := firstTimeout.(*drainTimeout).first.Load()
				require.NotNil(t, timeout)
				require.ErrorIs(t, *timeout, context.DeadlineExceeded)
			}
			secondTimeout, found := timeouts.Load(repoFailKey(second))
			require.True(t, found)
			timeout := secondTimeout.(*drainTimeout).first.Load()
			require.NotNil(t, timeout)
			require.ErrorIs(t, *timeout, context.DeadlineExceeded)
		})
	}
}

func TestDrainTimeoutFollowsRenamedRepository(t *testing.T) {
	for _, pinned := range []bool{false, true} {
		t.Run(fmt.Sprintf("pinned=%t", pinned), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/repos/acme/old") || strings.HasSuffix(r.URL.Path, "/repositories/1") {
					_, _ = w.Write([]byte(`{"id":1,"name":"new","full_name":"acme/new","owner":{"login":"acme"}}`))
				} else {
					_, _ = w.Write([]byte(`[]`))
				}
			}))
			t.Cleanup(server.Close)
			client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
			require.NoError(t, err)
			database := openTestDB(t)
			_, err = reposeed.Seed(t.Context(), database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1), Owner: "acme", Name: "old"})
			require.NoError(t, err)
			repo := RepoRef{Owner: "acme", Name: "old", PlatformHost: "github.com"}
			if pinned {
				repo.Key = platform.RepositoryIDKey(1)
			}
			syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, []RepoRef{repo}, time.Minute, nil, testBudget(1000))
			t.Cleanup(syncer.Stop)
			ctx := withDrainTimeouts(withBackgroundResponseTimeout(WithSyncBudget(t.Context())))
			repoCtx := withDrainRepoTimeout(ctx, repo)
			resolved, _, _, err := syncer.reconcileRepoIdentityObservation(repoCtx, repo, true)
			require.NoError(t, err)
			require.Equal(t, "new", resolved.Name)
			err = fmt.Errorf("no provider response headers: %w", context.DeadlineExceeded)
			recordRepoResponseTimeout(withDrainRepoTimeout(ctx, resolved), err)
			results := []RepoSyncResult{repoResult(repo)}
			var message, ceilingKey, ceilingReset string
			var code SyncErrorCode
			state := &runState{errMu: &sync.Mutex{}, lastErr: &message, lastErrorCode: &code, lastErrorCeilingKey: &ceilingKey, lastErrorCeilingResetAt: &ceilingReset}
			syncer.recordDrainTimeouts(ctx, state, results)
			problems := syncer.Status().RepoErrors
			require.Len(t, problems, 1)
			require.Equal(t, "acme/new", problems[0].Repository)
			require.Contains(t, problems[0].Error, "context deadline exceeded")
			require.Contains(t, results[0].Error, "context deadline exceeded")
		})
	}
}

func testProviderTimeout(t *testing.T, mode string) {
	t.Helper()
	var stall atomic.Bool
	stall.Store(true)
	var silentCalls atomic.Int32
	updated := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		shouldStall := mode == "identity" && strings.HasSuffix(p, "/repos/acme/silent") ||
			mode == "optional" && strings.HasSuffix(p, "/silent/releases") ||
			mode == "detail" && strings.HasSuffix(p, "/silent/pulls/1") ||
			mode == "comment" && strings.HasSuffix(p, "/silent/issues/1/comments")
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
	syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, repos, time.Minute, nil, testBudget(1000))
	syncer.SetParallelism(2)
	var results []RepoSyncResult
	syncer.SetOnSyncCompleted(func(got []RepoSyncResult) { results = got })
	t.Cleanup(syncer.Stop)
	syncer.RunOnce(t.Context())
	require.EqualValues(t, 1, silentCalls.Load())
	require.Len(t, results, 2)
	require.Contains(t, results[0].Error, "no provider response headers")
	require.Empty(t, results[1].Error)
	require.Len(t, syncer.Status().RepoErrors, 1)
	require.Equal(t, "acme/silent", syncer.Status().RepoErrors[0].Repository)
	require.Contains(t, syncer.Status().LastError, "no provider response headers")
	if mode == "optional" {
		require.Contains(t, syncer.Status().RepoErrors[0].Error, "list open PRs")
	}
	healthy, err := database.GetRepoByIdentity(t.Context(), db.RepoIdentity{Platform: "github", PlatformHost: repos[1].PlatformHost, Key: platform.RepositoryIDKey(2), Owner: "acme", Name: "healthy"})
	require.NoError(t, err)
	require.NotNil(t, healthy)
	require.NotNil(t, healthy.LastSyncCompletedAt)
	require.Empty(t, healthy.LastSyncError)
	if mode == "identity" {
		stall.Store(false)
		syncer.RunOnce(t.Context())
		require.Empty(t, syncer.Status().RepoErrors)
	}
}

func TestRunOnceReportsProviderTimeouts(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	shortenBackgroundResponseTimeout(t)
	for _, mode := range []string{"identity", "optional", "detail", "comment"} {
		t.Run(mode, func(t *testing.T) {
			testProviderTimeout(t, mode)
		})
	}
	t.Run("swallowed optional timeout", func(t *testing.T) {
		database := openTestDB(t)
		repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
		client := &mockClient{
			listReleasesFn: func(ctx context.Context, _, _ string, _ int) ([]*gh.RepositoryRelease, error) {
				recordRepoResponseTimeout(ctx, context.DeadlineExceeded)
				return nil, context.DeadlineExceeded
			},
		}
		syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, []RepoRef{repo}, time.Minute, nil, testBudget(1000))
		t.Cleanup(syncer.Stop)
		ctx := withDrainRepoTimeout(withDrainTimeouts(t.Context()), repo)
		err := syncer.syncRepo(ctx, repo)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Len(t, syncer.Status().RepoErrors, 1)
	})
}

func TestRunOnceSilentHostDoesNotHoldWorkersFromHealthyHost(t *testing.T) { //nolint:paralleltest // Changes the background timeout.
	shortenBackgroundResponseTimeout(t)
	var exited, atHealthy, healthySame atomic.Int32
	atHealthy.Store(-1)
	var calls [6]atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		for i := range calls {
			if p == fmt.Sprintf("/api/v3/repos/acme/silent%d", i) {
				calls[i].Add(1)
				select {
				case <-r.Context().Done():
				case <-release:
				}
				exited.Add(1)
				return
			}
		}
		switch p {
		case "/api/v3/repos/acme/other", "/api/v3/repositories/2":
			atHealthy.CompareAndSwap(-1, exited.Load())
			_, _ = w.Write([]byte(`{"id":2,"name":"other","owner":{"login":"acme"}}`))
		case "/api/v3/repos/acme/healthy", "/api/v3/repositories/3":
			healthySame.Add(1)
			_, _ = w.Write([]byte(`{"id":3,"name":"healthy","owner":{"login":"acme"}}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	otherClient, err := NewClient(testTokenSource("token"), "other.example.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	var repos []RepoRef
	for i := range calls {
		repos = append(repos, RepoRef{Owner: "acme", Name: fmt.Sprintf("silent%d", i), PlatformHost: "github.com"})
	}
	repos = append(repos, RepoRef{Owner: "acme", Name: "other", PlatformHost: "other.example.com"}, RepoRef{Owner: "acme", Name: "healthy", PlatformHost: "github.com"})
	syncer := NewSyncer(map[string]Client{"github.com": client, "other.example.com": otherClient}, openTestDB(t), nil, repos, time.Minute, nil, testBudget(1000))
	syncer.SetParallelism(2)
	var results []RepoSyncResult
	syncer.SetOnSyncCompleted(func(got []RepoSyncResult) { results = got })
	t.Cleanup(syncer.Stop)
	syncer.RunOnce(t.Context())
	require.GreaterOrEqual(t, atHealthy.Load(), int32(0))
	require.LessOrEqual(t, atHealthy.Load(), int32(2))
	require.Positive(t, healthySame.Load())
	require.Empty(t, results[len(results)-1].Error)
	require.Len(t, syncer.Status().RepoErrors, 6)
	for i := range calls {
		require.Positive(t, calls[i].Load())
	}
}

func TestRunOnceArchivedSilentHostRetriesEachRepository(t *testing.T) { //nolint:paralleltest // Changes the background timeout.
	shortenBackgroundResponseTimeout(t)
	var stall atomic.Bool
	stall.Store(true)
	var calls [3]atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := range calls {
			if r.URL.Path == fmt.Sprintf("/api/v3/repos/acme/silent%d", i) {
				calls[i].Add(1)
				if stall.Load() {
					select {
					case <-r.Context().Done():
					case <-release:
					}
					return
				}
				_, _ = fmt.Fprintf(w, `{"id":%d,"name":"silent%d","owner":{"login":"acme"},"archived":true}`, i+10, i)
				return
			}
		}
		if r.URL.Path == "/api/v3/repos/acme/healthy" || r.URL.Path == "/api/v3/repositories/2" {
			_, _ = w.Write([]byte(`{"id":2,"name":"healthy","owner":{"login":"acme"}}`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	otherClient, err := NewClient(testTokenSource("token"), "other.example.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	var repos []RepoRef
	for i := range calls {
		repos = append(repos, RepoRef{Owner: "acme", Name: fmt.Sprintf("silent%d", i), PlatformHost: "github.com", Archived: true})
	}
	repos = append(repos, RepoRef{Owner: "acme", Name: "healthy", PlatformHost: "other.example.com"})
	syncer := NewSyncer(map[string]Client{"github.com": client, "other.example.com": otherClient}, openTestDB(t), nil, repos, time.Minute, nil, testBudget(1000))
	syncer.SetParallelism(2)
	var results []RepoSyncResult
	syncer.SetOnSyncCompleted(func(got []RepoSyncResult) { results = got })
	t.Cleanup(syncer.Stop)
	syncer.RunOnce(t.Context())
	for i := range calls {
		require.EqualValues(t, 1, calls[i].Load())
	}
	require.Len(t, syncer.Status().RepoErrors, 3)
	for _, problem := range syncer.Status().RepoErrors {
		require.Contains(t, problem.Error, "no provider response headers")
	}
	require.Len(t, results, 1)
	require.Empty(t, results[0].Error)
	stall.Store(false)
	syncer.RunOnce(t.Context())
	require.Empty(t, syncer.Status().RepoErrors)
	for i := range calls {
		require.Greater(t, calls[i].Load(), int32(1))
	}
}

func TestRunOnceArchivedTimeoutDoesNotSkipOtherRepos(t *testing.T) { //nolint:paralleltest // Changes the background timeout.
	shortenBackgroundResponseTimeout(t)
	var stall atomic.Bool
	stall.Store(true)
	var calls [3]atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for i := range calls {
			if r.URL.Path == fmt.Sprintf("/api/v3/repos/acme/silent%d", i) {
				calls[i].Add(1)
				if stall.Load() && i == 0 {
					select {
					case <-r.Context().Done():
					case <-release:
					}
					return
				}
				_, _ = fmt.Fprintf(w, `{"id":%d,"name":"silent%d","owner":{"login":"acme"},"archived":%t}`, i+10, i, i != 1)
				return
			}
		}
		if r.URL.Path == "/api/v3/repositories/11" {
			_, _ = w.Write([]byte(`{"id":11,"name":"silent1","owner":{"login":"acme"},"archived":false}`))
			return
		}
		if r.URL.Path == "/api/v3/repos/acme/healthy" || r.URL.Path == "/api/v3/repositories/2" {
			_, _ = w.Write([]byte(`{"id":2,"name":"healthy","owner":{"login":"acme"}}`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	otherClient, err := NewClient(testTokenSource("token"), "other.example.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	var repos []RepoRef
	for i := range calls {
		repos = append(repos, RepoRef{Owner: "acme", Name: fmt.Sprintf("silent%d", i), PlatformHost: "github.com", Archived: true})
	}
	repos = append(repos, RepoRef{Owner: "acme", Name: "healthy", PlatformHost: "other.example.com"})
	syncer := NewSyncer(map[string]Client{"github.com": client, "other.example.com": otherClient}, openTestDB(t), nil, repos, time.Minute, nil, testBudget(1000))
	syncer.SetParallelism(2)
	var results []RepoSyncResult
	syncer.SetOnSyncCompleted(func(got []RepoSyncResult) { results = got })
	t.Cleanup(syncer.Stop)
	syncer.RunOnce(t.Context())
	for i := range calls {
		require.Positive(t, calls[i].Load())
	}
	require.Len(t, syncer.Status().RepoErrors, 1)
	require.Contains(t, syncer.Status().RepoErrors[0].Error, "no provider response headers")
	require.Len(t, results, 2)
	for _, result := range results {
		require.Empty(t, result.Error)
	}
	stall.Store(false)
	syncer.RunOnce(t.Context())
	require.Empty(t, syncer.Status().RepoErrors)
	for i := range calls {
		require.Positive(t, calls[i].Load())
	}
}

func TestRunOnceReportsSilentGitLabHost(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	shortenBackgroundResponseTimeout(t)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(server.Close)
	client, err := gitlab.NewClient("gitlab.example.com", testTokenSource("token"), gitlab.WithBaseURLForTesting(server.URL+"/api/v4"), gitlab.WithTransport(WrapSyncBudgetTransport(http.DefaultTransport, nil)))
	require.NoError(t, err)
	registry, err := NewProviderRegistry(nil, client)
	require.NoError(t, err)
	repo := RepoRef{Platform: platform.KindGitLab, PlatformHost: "gitlab.example.com", Owner: "acme", Name: "project", RepoPath: "acme/project"}
	syncer := NewSyncerWithRegistry(registry, openTestDB(t), nil, []RepoRef{repo}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	var results []RepoSyncResult
	syncer.SetOnSyncCompleted(func(got []RepoSyncResult) { results = got })
	syncer.RunOnce(t.Context())
	require.Len(t, results, 1)
	require.Contains(t, results[0].Error, "no provider response headers")
}

func TestQueuedRefreshUnarchivesGitLabRepoDuringPause(t *testing.T) {
	database := openTestDB(t)
	tracker := NewRateTracker(database, "gitlab.example.com", "host", "rest")
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	var selectedReads, selectedLists, otherReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/projects/acme/starter") {
			select {
			case <-entered:
			default:
				close(entered)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
		}
		if strings.HasSuffix(r.URL.Path, "/projects/acme/selected") || strings.HasSuffix(r.URL.Path, "/projects/42") {
			selectedReads.Add(1)
			_, _ = w.Write([]byte(`{"id":42,"path":"selected","path_with_namespace":"acme/selected","name":"selected","archived":false}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/projects/acme/other") {
			otherReads.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/projects/acme/selected/merge_requests") || strings.HasSuffix(r.URL.Path, "/projects/42/merge_requests") {
			selectedLists.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/projects/acme/starter") {
			_, _ = w.Write([]byte(`{"id":41,"path":"starter","path_with_namespace":"acme/starter","name":"starter","archived":false}`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(server.Close)
	client, err := gitlab.NewClient("gitlab.example.com", testTokenSource("token"), gitlab.WithBaseURLForTesting(server.URL+"/api/v4"), gitlab.WithTransport(WrapGitLabSyncBudgetTransport(http.DefaultTransport, nil, tracker)))
	require.NoError(t, err)
	registry, err := NewProviderRegistry(nil, client)
	require.NoError(t, err)
	repos := []RepoRef{
		{Platform: platform.KindGitLab, PlatformHost: "gitlab.example.com", Owner: "acme", Name: "starter", RepoPath: "acme/starter"},
		{Platform: platform.KindGitLab, PlatformHost: "gitlab.example.com", Owner: "acme", Name: "selected", RepoPath: "acme/selected", Archived: true},
		{Platform: platform.KindGitLab, PlatformHost: "gitlab.example.com", Owner: "acme", Name: "other", RepoPath: "acme/other", Archived: true},
	}
	bucket := RateBucketKey("gitlab", "gitlab.example.com", "host")
	syncer := NewSyncerWithRegistry(registry, database, nil, repos, time.Hour, map[string]*RateTracker{bucket: tracker}, nil)
	completions := make(chan struct{}, 2)
	syncer.SetOnSyncCompleted(func([]RepoSyncResult) { completions <- struct{}{} })
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }); syncer.Stop() })
	require.True(t, syncer.TriggerRunForRepos(t.Context(), repos[:1]))
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "initial sync did not reach GitLab")
	}
	tracker.Pause(time.Now().Add(time.Hour))
	syncer.RunOnce(t.Context())
	require.True(t, syncer.TriggerRunForRepos(t.Context(), repos[1:2]))
	releaseOnce.Do(func() { close(release) })
	for range 2 {
		select {
		case <-completions:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "queued sync did not finish")
		}
	}
	syncer.Stop()
	require.Positive(t, selectedReads.Load())
	require.Positive(t, selectedLists.Load())
	require.Zero(t, otherReads.Load())
	require.False(t, syncer.TrackedRepos()[1].Archived)
}
