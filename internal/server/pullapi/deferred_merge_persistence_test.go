package pullapi

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

func newRestartableDeferredMergeHandler(
	t *testing.T,
	database *db.DB,
	provider platform.Provider,
	ref platform.RepoRef,
	now func() time.Time,
	pollInterval time.Duration,
	maxWait time.Duration,
) (*Handler, chan Event) {
	t.Helper()
	registry, err := platform.NewRegistry(provider)
	require.NoError(t, err)
	syncer := ghclient.NewSyncerWithRegistry(
		registry,
		database,
		nil,
		[]ghclient.RepoRef{{
			Platform:     ref.Platform,
			PlatformHost: ref.Host,
			Owner:        ref.Owner,
			Name:         ref.Name,
			RepoPath:     ref.RepoPath,
			Key:          ref.Key,
		}},
		time.Hour,
		nil,
		nil,
	)
	resolver := httpapi.NewRepositoryResolver(httpapi.RepositoryResolverDeps{
		DB: database,
		ProviderCapabilities: func(kind platform.Kind, host string) (platform.Capabilities, error) {
			return syncer.ProviderCapabilities(kind, host)
		},
	})
	events := make(chan Event, 32)
	handler := New(Deps{
		DB:                        database,
		Resolver:                  resolver,
		Syncer:                    syncer,
		Now:                       now,
		DeferredMergePollInterval: pollInterval,
		DeferredMergeMaxWait:      maxWait,
		FilterRepos:               func(repos []db.Repo) []db.Repo { return repos },
		Broadcast: func(event Event) uint64 {
			select {
			case events <- event:
			default:
			}
			return 0
		},
	})
	t.Cleanup(func() {
		require.NoError(t, handler.Shutdown(context.WithoutCancel(t.Context())))
	})
	return handler, events
}

func waitForDeferredMergeEvent(t *testing.T, events <-chan Event) DeferredMergeCompletedPayload {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case evt := <-events:
			if evt.Type != "deferred_merge_completed" {
				continue
			}
			payload, ok := evt.Data.(DeferredMergeCompletedPayload)
			require.True(t, ok, "unexpected deferred_merge_completed payload type %T", evt.Data)
			return payload
		case <-deadline:
			require.FailNow(t, "timed out waiting for deferred_merge_completed event")
		}
	}
}

func TestDeferredMergeSurvivesRestartAndMergesWhenCIPasses(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ref := platform.RepoRef{
		Platform:      platform.KindGitLab,
		Host:          "gitlab.example.com",
		Owner:         "group",
		Name:          "project",
		RepoPath:      "group/project",
		Key:           platform.RepositoryIDKey(101),
		DefaultBranch: "main",
	}
	provider := &deferredMergeTestProvider{
		ref: ref,
		mergeRequests: []platform.MergeRequest{{
			Repo:           ref,
			PlatformID:     7001,
			Number:         7,
			URL:            "https://gitlab.example.com/group/project/-/merge_requests/7",
			Title:          "Defer merge",
			Author:         "ada",
			State:          "open",
			HeadBranch:     "feature",
			BaseBranch:     "main",
			HeadSHA:        "head-sha",
			BaseSHA:        "base-sha",
			CIStatus:       "pending",
			MergeableState: "clean",
			CreatedAt:      now,
			UpdatedAt:      now,
			LastActivityAt: now,
		}},
		ciChecks: map[string][]platform.CICheck{
			"head-sha": {{App: "GitLab CI", Name: "build", Status: "in_progress"}},
		},
		mergeCh: make(chan deferredMergeTestMergeCall, 2),
	}

	database := dbtest.Open(t)
	repoID, err := reposeed.Seed(ctx, database, platformdb.DBRepoIdentity(ref))
	require.NoError(err)
	_, err = database.UpsertMergeRequest(ctx, &db.MergeRequest{
		RepoID:          repoID,
		PlatformID:      7001,
		Number:          7,
		URL:             "https://gitlab.example.com/group/project/-/merge_requests/7",
		Title:           "Defer merge",
		Author:          "ada",
		State:           db.MergeRequestStateOpen,
		HeadBranch:      "feature",
		BaseBranch:      "main",
		PlatformHeadSHA: "head-sha",
		PlatformBaseSHA: "base-sha",
		CIStatus:        "pending",
		CIChecksJSON:    mustDeferredMergeChecksJSON(t, []db.CICheck{{App: "GitLab CI", Name: "build", Status: "in_progress"}}),
		CIHadPending:    true,
		CreatedAt:       now,
		UpdatedAt:       now,
		LastActivityAt:  now,
	})
	require.NoError(err)

	var clockMu sync.Mutex
	currentTime := now
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return currentTime
	}

	first, firstEvents := newRestartableDeferredMergeHandler(t, database, provider, ref, clock, 20*time.Millisecond, time.Hour)
	_, err = first.enqueueDeferredMerge(ctx, "gitlab", "gitlab.example.com", "group", "project", 7, mergePRInputBody{
		Method:          "squash",
		CommitTitle:     "Squash #7",
		ExpectedHeadSHA: "head-sha",
	}, 20*time.Millisecond, time.Hour)
	require.NoError(err)

	// Row is persisted while worker waits.
	persisted, err := database.ListDeferredMerges(ctx)
	require.NoError(err)
	require.Len(persisted, 1)
	assert.Equal(7, persisted[0].Number)
	assert.Equal("squash", persisted[0].Method)

	// Graceful shutdown drops the in-memory worker without failing or deleting the persisted row.
	require.NoError(first.Shutdown(ctx))
	persisted, err = database.ListDeferredMerges(ctx)
	require.NoError(err)
	require.Len(persisted, 1, "shutdown must keep persisted deferred merges for restart recovery")
	for len(firstEvents) > 0 {
		evt := <-firstEvents
		assert.NotEqual("deferred_merge_completed", evt.Type, "shutdown must not broadcast a deferred-merge failure")
	}

	// Simulate restart 5 minutes later; CI is still pending at restore time.
	clockMu.Lock()
	currentTime = now.Add(5 * time.Minute)
	clockMu.Unlock()

	restarted, restartedEvents := newRestartableDeferredMergeHandler(t, database, provider, ref, clock, 20*time.Millisecond, time.Hour)
	restarted.RestoreDeferredMerges(ctx)

	repo, err := database.GetRepoByID(ctx, repoID)
	require.NoError(err)
	require.NotNil(repo)
	assert.True(restarted.DeferredMergeInFlight(*repo, 7), "restored worker must immediately report in-flight")

	// CI finishes after restart -> restored worker merges and cleans up the persisted row.
	provider.mu.Lock()
	provider.mergeRequests[0].CIStatus = "success"
	provider.mergeRequests[0].UpdatedAt = now.Add(6 * time.Minute)
	provider.mergeRequests[0].LastActivityAt = now.Add(6 * time.Minute)
	provider.ciChecks["head-sha"] = []platform.CICheck{{App: "GitLab CI", Name: "build", Status: "completed", Conclusion: "success"}}
	provider.mu.Unlock()

	select {
	case call := <-provider.mergeCh:
		assert.Equal(7, call.Number)
		assert.Equal("squash", call.Method)
		assert.Equal("Squash #7", call.CommitTitle)
		assert.Equal("head-sha", call.ExpectedHeadSHA)
	case <-time.After(5 * time.Second):
		require.FailNow("timed out waiting for restored deferred merge worker to call MergeMergeRequest")
	}

	completed := waitForDeferredMergeEvent(t, restartedEvents)
	assert.Equal("merged", completed.Status)
	assert.True(completed.Merged)
	assert.False(restarted.DeferredMergeInFlight(*repo, 7))

	persisted, err = database.ListDeferredMerges(ctx)
	require.NoError(err)
	assert.Empty(persisted, "completed deferred merge must be deleted from persistence")
}

func TestRestoreDeferredMergesHandlesExpiredClosedAndCancelledRows(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ref := platform.RepoRef{
		Platform:      platform.KindGitLab,
		Host:          "gitlab.example.com",
		Owner:         "group",
		Name:          "project",
		RepoPath:      "group/project",
		Key:           platform.RepositoryIDKey(202),
		DefaultBranch: "main",
	}
	provider := &deferredMergeTestProvider{
		ref:     ref,
		mergeCh: make(chan deferredMergeTestMergeCall, 2),
	}
	database := dbtest.Open(t)
	repoID, err := reposeed.Seed(ctx, database, platformdb.DBRepoIdentity(ref))
	require.NoError(err)

	seedMR := func(number int, state db.MergeRequestState) {
		_, err := database.UpsertMergeRequest(ctx, &db.MergeRequest{
			RepoID:          repoID,
			PlatformID:      int64(7000 + number),
			Number:          number,
			URL:             "https://gitlab.example.com/group/project/-/merge_requests/1",
			Title:           "PR",
			Author:          "ada",
			State:           state,
			HeadBranch:      "feature",
			BaseBranch:      "main",
			PlatformHeadSHA: "head-sha",
			PlatformBaseSHA: "base-sha",
			CIStatus:        "pending",
			CreatedAt:       now,
			UpdatedAt:       now,
			LastActivityAt:  now,
		})
		require.NoError(err)
	}

	// #1: open but already expired across downtime.
	seedMR(1, db.MergeRequestStateOpen)
	require.NoError(database.SaveDeferredMerge(ctx, db.DeferredMerge{
		RepoID: repoID, Number: 1, ID: "expired-1",
		Method: "squash", HeadSHA: "head-sha", BaseBranch: "main", BaseSHA: "base-sha",
		QueuedAt: now.Add(-25 * time.Hour), ExpiresAt: now.Add(-time.Hour),
	}))
	// #2: merged while server was stopped -> deleted silently.
	seedMR(2, db.MergeRequestStateMerged)
	require.NoError(database.SaveDeferredMerge(ctx, db.DeferredMerge{
		RepoID: repoID, Number: 2, ID: "merged-2",
		Method: "squash", HeadSHA: "head-sha", BaseBranch: "main", BaseSHA: "base-sha",
		QueuedAt: now.Add(-time.Hour), ExpiresAt: now.Add(23 * time.Hour),
	}))
	// #3: closed while server was stopped -> deleted and failure published.
	seedMR(3, db.MergeRequestStateClosed)
	require.NoError(database.SaveDeferredMerge(ctx, db.DeferredMerge{
		RepoID: repoID, Number: 3, ID: "closed-3",
		Method: "squash", HeadSHA: "head-sha", BaseBranch: "main", BaseSHA: "base-sha",
		QueuedAt: now.Add(-time.Hour), ExpiresAt: now.Add(23 * time.Hour),
	}))

	handler, events := newRestartableDeferredMergeHandler(t, database, provider, ref, func() time.Time { return now }, 20*time.Millisecond, time.Hour)
	handler.RestoreDeferredMerges(ctx)

	persisted, err := database.ListDeferredMerges(ctx)
	require.NoError(err)
	assert.Empty(persisted)

	failures := map[int]string{}
	for len(events) > 0 {
		evt := <-events
		if evt.Type == "deferred_merge_completed" {
			payload := evt.Data.(DeferredMergeCompletedPayload)
			failures[payload.Number] = payload.Error
		}
	}
	assert.Contains(failures[1], "timed out")
	assert.NotContains(failures, 2, "merged PR stands down silently")
	assert.Contains(failures[3], "no longer open")
}

func TestCancelDeferredMergeDeletesPersistedRow(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ref := platform.RepoRef{
		Platform:      platform.KindGitLab,
		Host:          "gitlab.example.com",
		Owner:         "group",
		Name:          "project",
		RepoPath:      "group/project",
		Key:           platform.RepositoryIDKey(303),
		DefaultBranch: "main",
	}
	provider := &deferredMergeTestProvider{
		ref: ref,
		mergeRequests: []platform.MergeRequest{{
			Repo:           ref,
			PlatformID:     7007,
			Number:         7,
			URL:            "https://gitlab.example.com/group/project/-/merge_requests/7",
			Title:          "Defer merge",
			Author:         "ada",
			State:          "open",
			HeadBranch:     "feature",
			BaseBranch:     "main",
			HeadSHA:        "head-sha",
			BaseSHA:        "base-sha",
			CIStatus:       "pending",
			MergeableState: "clean",
			CreatedAt:      now,
			UpdatedAt:      now,
			LastActivityAt: now,
		}},
		ciChecks: map[string][]platform.CICheck{
			"head-sha": {{App: "GitLab CI", Name: "build", Status: "in_progress"}},
		},
		mergeCh: make(chan deferredMergeTestMergeCall, 1),
	}
	database := dbtest.Open(t)
	repoID, err := reposeed.Seed(ctx, database, platformdb.DBRepoIdentity(ref))
	require.NoError(err)
	_, err = database.UpsertMergeRequest(ctx, &db.MergeRequest{
		RepoID:          repoID,
		PlatformID:      7007,
		Number:          7,
		URL:             "https://gitlab.example.com/group/project/-/merge_requests/7",
		Title:           "Defer merge",
		Author:          "ada",
		State:           db.MergeRequestStateOpen,
		HeadBranch:      "feature",
		BaseBranch:      "main",
		PlatformHeadSHA: "head-sha",
		PlatformBaseSHA: "base-sha",
		CIStatus:        "pending",
		CIChecksJSON:    mustDeferredMergeChecksJSON(t, []db.CICheck{{App: "GitLab CI", Name: "build", Status: "in_progress"}}),
		CIHadPending:    true,
		CreatedAt:       now,
		UpdatedAt:       now,
		LastActivityAt:  now,
	})
	require.NoError(err)

	handler, _ := newRestartableDeferredMergeHandler(t, database, provider, ref, func() time.Time { return now }, time.Hour, time.Hour)
	_, err = handler.enqueueDeferredMerge(ctx, "gitlab", "gitlab.example.com", "group", "project", 7, mergePRInputBody{
		Method:          "squash",
		ExpectedHeadSHA: "head-sha",
	}, time.Hour, time.Hour)
	require.NoError(err)

	persisted, err := database.ListDeferredMerges(ctx)
	require.NoError(err)
	require.Len(persisted, 1)

	out, err := handler.cancelDeferredMergePR(ctx, &repoNumberInput{
		Provider:     "gitlab",
		PlatformHost: "gitlab.example.com",
		Owner:        "group",
		Name:         "project",
		Number:       7,
	})
	require.NoError(err)
	assert.Equal("cancelled", out.Body.Status)

	persisted, err = database.ListDeferredMerges(ctx)
	require.NoError(err)
	assert.Empty(persisted, "cancelling a deferred merge must remove the persisted row so restart does not resurrect it")
}
