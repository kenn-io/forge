package pullapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	f.seedPendingPR(t, number, state, "feature", "head-sha", "build")
}

func (f *persistenceFixture) seedPendingPR(t *testing.T, number int, state db.MergeRequestState, branch, head, check string) {
	t.Helper()
	_, err := f.database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: f.repoID, PlatformID: int64(7000 + number), Number: number,
		URL:   fmt.Sprintf("https://gitlab.example.com/group/project/-/merge_requests/%d", number),
		Title: "Defer merge", Author: "ada", State: state,
		HeadBranch: branch, BaseBranch: "main", PlatformHeadSHA: head, PlatformBaseSHA: "base-sha",
		CIStatus: "pending",
		CIChecksJSON: mustDeferredMergeChecksJSON(t, []db.CICheck{
			{App: "GitLab CI", Name: check, Status: "in_progress"},
		}),
		CIHadPending: true, CreatedAt: f.now, UpdatedAt: f.now, LastActivityAt: f.now,
	})
	require.NoError(t, err)
}

func (f *persistenceFixture) newHandler(
	t *testing.T, now func() time.Time, pollInterval, maxWait time.Duration,
) (*Handler, chan Event) {
	t.Helper()
	return f.handlerWithProvider(t, now, pollInterval, maxWait, f.provider)
}

func (f *persistenceFixture) handlerWithProvider(t *testing.T, now func() time.Time, pollInterval, maxWait time.Duration, provider platform.Provider) (*Handler, chan Event) {
	t.Helper()
	registry, err := platform.NewRegistry(provider)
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

var (
	_ platform.CIReader           = (*retryMergeProvider)(nil)
	_ platform.MergeRequestReader = (*retryMergeProvider)(nil)
)

type retryMergeProvider struct {
	*deferredMergeTestProvider
	failCI      map[int]bool
	failFinalAt int
	missingAt   map[int]bool
	pendingAt   int
	heads       []string
	onFailure   func()
}

func (p *retryMergeProvider) ListCIChecks(ctx context.Context, ref platform.RepoRef, sha string) ([]platform.CICheck, error) {
	p.heads = append(p.heads, sha)
	read := len(p.heads)
	if p.missingAt[read] {
		return []platform.CICheck{{App: "GitLab CI", Name: "lint", Status: "completed", Conclusion: "success"}}, nil
	}
	if read == p.pendingAt {
		return []platform.CICheck{{App: "GitLab CI", Name: "build", Status: "in_progress"}}, nil
	}
	if p.failCI[read] {
		if p.onFailure != nil {
			p.onFailure()
		}
		return nil, errors.New("CI unavailable")
	}
	return p.deferredMergeTestProvider.ListCIChecks(ctx, ref, sha)
}

func (p *retryMergeProvider) GetMergeRequest(ctx context.Context, ref platform.RepoRef, number int) (platform.MergeRequest, error) {
	if len(p.heads) == p.failFinalAt && p.failFinalAt != 0 {
		return platform.MergeRequest{}, errors.New("pull request unavailable")
	}
	return p.deferredMergeTestProvider.GetMergeRequest(ctx, ref, number)
}

func TestRestoredDeferredMergeRetriesProviderReads(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		lowerState           db.MergeRequestState
		unconfigured         bool
		failFinalAt          int
		missingAt            map[int]bool
		failCI               map[int]bool
		pendingAt, wantReads int
		wantFailure          string
		changeTarget         bool
	}{
		{name: "lower member", lowerState: db.MergeRequestStateOpen, failCI: map[int]bool{2: true}, wantReads: 4},
		{name: "failed read breaks missing check streak", missingAt: map[int]bool{1: true, 2: true, 3: true, 4: true, 6: true}, failFinalAt: 5, wantReads: 7},
		{name: "provider not configured at restart", unconfigured: true, wantReads: 1},
		{name: "pending CI resets failures", failCI: map[int]bool{1: true, 2: true, 3: true, 4: true, 6: true}, pendingAt: 5, wantReads: 7},
		{name: "target changes during failed refresh", changeTarget: true, failCI: map[int]bool{1: true}, wantReads: 1, wantFailure: "target changed"},
		{name: "failed target read with closed lower member", lowerState: db.MergeRequestStateClosed, failCI: map[int]bool{1: true}, wantReads: 1, wantFailure: "#6 is closed"},
		{name: "five failures", wantFailure: "could not refresh CI checks", failCI: map[int]bool{1: true, 2: true, 3: true, 4: true, 5: true}, wantReads: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPersistenceFixture(t, 303, true)
			f.provider.ciChecks["head-sha"] = []platform.CICheck{{App: "GitLab CI", Name: "build", Status: "completed", Conclusion: "success"}}
			p := &retryMergeProvider{deferredMergeTestProvider: f.provider, failCI: tc.failCI, failFinalAt: tc.failFinalAt, missingAt: tc.missingAt, pendingAt: tc.pendingAt}
			var below []nativeStackWait
			if tc.lowerState != "" {
				f.seedPendingPR(t, 6, tc.lowerState, "foundation", "lower-sha", "unit")
				f.provider.ciChecks["lower-sha"] = []platform.CICheck{{App: "GitLab CI", Name: "unit", Status: "completed", Conclusion: "success"}}
				below = []nativeStackWait{{number: 6, keys: []deferredMergeCheckKey{{App: "GitLab CI", Name: "unit"}}}}
			}
			keys, stack, err := encodeDeferredMergeWaits([]deferredMergeCheckKey{{App: "GitLab CI", Name: "build"}}, below)
			require.NoError(t, err)
			require.NoError(t, f.database.SaveDeferredMerge(t.Context(), db.DeferredMerge{
				RepoID: f.repoID, Number: 7, ID: "retry", Method: "squash", HeadSHA: "head-sha", BaseBranch: "main", BaseSHA: "base-sha",
				PendingKeysJSON: keys, BelowJSON: stack, QueuedAt: f.now, ExpiresAt: f.now.Add(time.Hour),
			}))
			if tc.changeTarget {
				mr, err := f.database.GetMergeRequestByRepoIDAndNumber(t.Context(), f.repoID, 7)
				require.NoError(t, err)
				require.NotNil(t, mr)
				mr.UpdatedAt = f.now.Add(time.Minute)
				mr.PlatformHeadSHA = "new-head"
				p.onFailure = func() {
					_, err := f.database.UpsertMergeRequest(t.Context(), mr)
					assert.NoError(t, err)
				}
			}
			h, events := f.handlerWithProvider(t, func() time.Time { return f.now }, time.Millisecond, time.Hour, p)
			unconfigured := tc.unconfigured
			if unconfigured {
				registry := h.syncer.SyncRegistry()
				*registry = *registry.WithProviderGate(func() error {
					if unconfigured {
						unconfigured = false
						return platform.ProviderNotConfigured(f.ref.Platform, f.ref.Host)
					}
					return nil
				})
			}
			h.RestoreDeferredMerges(t.Context())
			completed := waitForDeferredMergeEvent(t, events)
			require.NoError(t, h.Shutdown(t.Context()))
			assert := assert.New(t)
			assert.False(unconfigured)
			if tc.lowerState == db.MergeRequestStateOpen {
				assert.Equal(slices.Repeat([]string{"head-sha", "lower-sha"}, tc.wantReads/2), p.heads)
			} else {
				assert.Equal(slices.Repeat([]string{"head-sha"}, tc.wantReads), p.heads)
			}
			if tc.wantFailure != "" {
				assert.Contains(completed.Error, tc.wantFailure)
				assert.Equal("failed", completed.Status)
				assert.Equal(f.now.UTC().Format(time.RFC3339), completed.CompletedAt)
				assert.Empty(p.mergeCh)
			} else {
				assert.Equal("merged", completed.Status)
				assert.Len(p.mergeCh, 1)
			}
		})
	}
}
