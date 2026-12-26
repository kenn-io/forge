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

type persistenceFixture struct {
	database *db.DB
	provider *deferredMergeTestProvider
	ref      platform.RepoRef
	repoID   int64
	now      time.Time
}

func newPersistenceFixture(t *testing.T, repoKey int64, seedOpenPR bool) *persistenceFixture {
	t.Helper()
	ctx := t.Context()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ref := platform.RepoRef{
		Platform:      platform.KindGitLab,
		Host:          "gitlab.example.com",
		Owner:         "group",
		Name:          "project",
		RepoPath:      "group/project",
		Key:           platform.RepositoryIDKey(repoKey),
		DefaultBranch: "main",
	}
	provider := &deferredMergeTestProvider{
		ref:     ref,
		mergeCh: make(chan deferredMergeTestMergeCall, 2),
	}
	database := dbtest.Open(t)
	repoID, err := reposeed.Seed(ctx, database, platformdb.DBRepoIdentity(ref))
	require.NoError(t, err)
	f := &persistenceFixture{database: database, provider: provider, ref: ref, repoID: repoID, now: now}
	if seedOpenPR {
		f.seedPR(t, 7, db.MergeRequestStateOpen)
		provider.mergeRequests = []platform.MergeRequest{{
			Repo: ref, PlatformID: 7007, Number: 7,
			URL:   "https://gitlab.example.com/group/project/-/merge_requests/7",
			Title: "Defer merge", Author: "ada", State: "open",
			HeadBranch: "feature", BaseBranch: "main", HeadSHA: "head-sha", BaseSHA: "base-sha",
			CIStatus: "pending", MergeableState: "clean",
			CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
		}}
		provider.ciChecks = map[string][]platform.CICheck{
			"head-sha": {{App: "GitLab CI", Name: "build", Status: "in_progress"}},
		}
	}
	return f
}

func (f *persistenceFixture) seedPR(t *testing.T, number int, state db.MergeRequestState) {
	t.Helper()
	_, err := f.database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: f.repoID, PlatformID: int64(7000 + number), Number: number,
		URL:   "https://gitlab.example.com/group/project/-/merge_requests/7",
		Title: "Defer merge", Author: "ada", State: state,
		HeadBranch: "feature", BaseBranch: "main", PlatformHeadSHA: "head-sha", PlatformBaseSHA: "base-sha",
		CIStatus: "pending",
		CIChecksJSON: mustDeferredMergeChecksJSON(t, []db.CICheck{
			{App: "GitLab CI", Name: "build", Status: "in_progress"},
		}),
		CIHadPending: true, CreatedAt: f.now, UpdatedAt: f.now, LastActivityAt: f.now,
	})
	require.NoError(t, err)
}

func (f *persistenceFixture) newHandler(
	t *testing.T, now func() time.Time, pollInterval, maxWait time.Duration,
) (*Handler, chan Event) {
	t.Helper()
	registry, err := platform.NewRegistry(f.provider)
	require.NoError(t, err)
	syncer := ghclient.NewSyncerWithRegistry(
		registry, f.database, nil,
		[]ghclient.RepoRef{{
			Platform: f.ref.Platform, PlatformHost: f.ref.Host,
			Owner: f.ref.Owner, Name: f.ref.Name, RepoPath: f.ref.RepoPath, Key: f.ref.Key,
		}},
		time.Hour, nil, nil,
	)
	resolver := httpapi.NewRepositoryResolver(httpapi.RepositoryResolverDeps{
		DB:                   f.database,
		ProviderCapabilities: syncer.ProviderCapabilities,
	})
	events := make(chan Event, 32)
	handler := New(Deps{
		DB: f.database, Resolver: resolver, Syncer: syncer, Now: now,
		DeferredMergePollInterval: pollInterval, DeferredMergeMaxWait: maxWait,
		FilterRepos: func(repos []db.Repo) []db.Repo { return repos },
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
			require.True(t, ok, "unexpected payload type %T", evt.Data)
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

	f := newPersistenceFixture(t, 101, true)
	var clockMu sync.Mutex
	currentTime := f.now
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return currentTime
	}

	first, firstEvents := f.newHandler(t, clock, 20*time.Millisecond, time.Hour)
	_, err := first.enqueueDeferredMerge(ctx, "gitlab", "gitlab.example.com", "group", "project", 7, mergePRInputBody{
		Method: "squash", CommitTitle: "Squash #7", ExpectedHeadSHA: "head-sha",
	}, 20*time.Millisecond, time.Hour)
	require.NoError(err)

	persisted, err := f.database.ListDeferredMerges(ctx)
	require.NoError(err)
	require.Len(persisted, 1)

	// Graceful shutdown keeps persisted rows intact without broadcasting failure.
	require.NoError(first.Shutdown(ctx))
	persisted, err = f.database.ListDeferredMerges(ctx)
	require.NoError(err)
	require.Len(persisted, 1)
	for len(firstEvents) > 0 {
		assert.NotEqual("deferred_merge_completed", (<-firstEvents).Type)
	}

	// Simulate restart 5 minutes later; restored worker immediately reports in-flight.
	clockMu.Lock()
	currentTime = f.now.Add(5 * time.Minute)
	clockMu.Unlock()

	restarted, restartedEvents := f.newHandler(t, clock, 20*time.Millisecond, time.Hour)
	restarted.RestoreDeferredMerges(ctx)

	repo, err := f.database.GetRepoByID(ctx, f.repoID)
	require.NoError(err)
	require.NotNil(repo)
	assert.True(restarted.DeferredMergeInFlight(*repo, 7))

	// CI passes after restart -> restored worker merges and deletes persisted row.
	f.provider.mu.Lock()
	f.provider.mergeRequests[0].CIStatus = "success"
	f.provider.mergeRequests[0].UpdatedAt = f.now.Add(6 * time.Minute)
	f.provider.mergeRequests[0].LastActivityAt = f.now.Add(6 * time.Minute)
	f.provider.ciChecks["head-sha"] = []platform.CICheck{{App: "GitLab CI", Name: "build", Status: "completed", Conclusion: "success"}}
	f.provider.mu.Unlock()

	select {
	case call := <-f.provider.mergeCh:
		assert.Equal(7, call.Number)
		assert.Equal("squash", call.Method)
		assert.Equal("Squash #7", call.CommitTitle)
		assert.Equal("head-sha", call.ExpectedHeadSHA)
	case <-time.After(5 * time.Second):
		require.FailNow("timed out waiting for restored deferred merge worker")
	}

	completed := waitForDeferredMergeEvent(t, restartedEvents)
	assert.Equal("merged", completed.Status)
	assert.True(completed.Merged)
	assert.False(restarted.DeferredMergeInFlight(*repo, 7))

	persisted, err = f.database.ListDeferredMerges(ctx)
	require.NoError(err)
	assert.Empty(persisted)
}

func TestRestoreDeferredMergesHandlesExpiredTerminalAndReopenedRows(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()

	f := newPersistenceFixture(t, 202, false)
	saveRow := func(number int, id string, queuedAt, expiresAt time.Time) {
		require.NoError(f.database.SaveDeferredMerge(ctx, db.DeferredMerge{
			RepoID: f.repoID, Number: number, ID: id,
			Method: "squash", HeadSHA: "head-sha", BaseBranch: "main", BaseSHA: "base-sha",
			QueuedAt: queuedAt, ExpiresAt: expiresAt,
		}))
	}

	// #1: open but expired across downtime -> retain the timeout reason.
	f.seedPR(t, 1, db.MergeRequestStateOpen)
	saveRow(1, "expired-1", f.now.Add(-25*time.Hour), f.now.Add(-time.Hour))
	// #2: merged while stopped -> deleted silently.
	f.seedPR(t, 2, db.MergeRequestStateMerged)
	saveRow(2, "merged-2", f.now.Add(-time.Hour), f.now.Add(23*time.Hour))
	// #3: closed while stopped -> deleted with closed failure.
	f.seedPR(t, 3, db.MergeRequestStateClosed)
	saveRow(3, "closed-3", f.now.Add(-time.Hour), f.now.Add(23*time.Hour))
	// #4: closed then reopened before restart -> UpsertMergeRequest dropped the row at close.
	f.seedPR(t, 4, db.MergeRequestStateOpen)
	saveRow(4, "reopened-4", f.now.Add(-time.Hour), f.now.Add(23*time.Hour))
	f.now = f.now.Add(time.Minute)
	f.seedPR(t, 4, db.MergeRequestStateClosed)
	f.now = f.now.Add(time.Minute)
	f.seedPR(t, 4, db.MergeRequestStateOpen)

	handler, events := f.newHandler(t, func() time.Time { return f.now }, 20*time.Millisecond, time.Hour)
	handler.RestoreDeferredMerges(ctx)

	persisted, err := f.database.ListDeferredMerges(ctx)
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
	failure, err := f.database.GetDeferredMergeFailure(ctx, f.repoID, 1)
	require.NoError(err)
	assert.Equal(&db.DeferredMergeFailure{HeadSHA: "head-sha", Message: failures[1]}, failure)
	assert.NotContains(failures, 2, "merged PR stands down silently")
	assert.Contains(failures[3], "no longer open")
	assert.NotContains(failures, 4, "close before reopen already dropped the persisted deferral")
}

func TestCancelDeferredMergeDeletesPersistedRow(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()

	f := newPersistenceFixture(t, 303, true)
	handler, _ := f.newHandler(t, func() time.Time { return f.now }, time.Hour, time.Hour)
	_, err := handler.enqueueDeferredMerge(ctx, "gitlab", "gitlab.example.com", "group", "project", 7, mergePRInputBody{
		Method: "squash", ExpectedHeadSHA: "head-sha",
	}, time.Hour, time.Hour)
	require.NoError(err)

	out, err := handler.cancelDeferredMergePR(ctx, &repoNumberInput{
		Provider: "gitlab", PlatformHost: "gitlab.example.com", Owner: "group", Name: "project", Number: 7,
	})
	require.NoError(err)
	assert.Equal("cancelled", out.Body.Status)

	persisted, err := f.database.ListDeferredMerges(ctx)
	require.NoError(err)
	assert.Empty(persisted)
}
