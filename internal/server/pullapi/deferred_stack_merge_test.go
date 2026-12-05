package pullapi

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
)

// nativeStackDeferFixture is a native stack of #6 below #7 on a provider with
// auto-merge. Unless autoMergeAllowed is set, the repository disallows it, so
// Forge's worker runs the merge. #7's CI is pending as stored and passes on
// the provider. A deferred merge of #7 lands #6 with it.
type nativeStackDeferFixture struct {
	*autoMergeFixture
	staged  *stagedCIProvider
	stackID int64
}

// stagedCIProvider reports #6's checks as bottomChecks on the first read, made
// when the merge is queued, and as later on every read after it. With hold
// set, it holds the first read of #7's CI, which the worker makes, until hold
// is closed.
type stagedCIProvider struct {
	*autoMergeTestProvider
	later       []platform.CICheck
	bottomReads atomic.Int32
	hold        chan struct{}
	started     chan struct{}
	holdOnce    sync.Once
}

var _ platform.CIReader = (*stagedCIProvider)(nil)

func (p *stagedCIProvider) ListCIChecks(
	ctx context.Context, ref platform.RepoRef, sha string,
) ([]platform.CICheck, error) {
	if sha == "head-sha" && p.hold != nil {
		first := false
		p.holdOnce.Do(func() {
			first = true
			close(p.started)
		})
		if first {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-p.hold:
			}
		}
	}
	if sha == "bottom-head" && p.later != nil && p.bottomReads.Add(1) > 1 {
		return slices.Clone(p.later), nil
	}
	return p.autoMergeTestProvider.ListCIChecks(ctx, ref, sha)
}

type nativeStackDeferOptions struct {
	// bottom is #6 as stored; its PlatformHeadSHA is "bottom-head".
	bottom db.MergeRequest
	// bottomChecks are the checks the provider reports for #6 when the merge
	// is queued, and bottomChecksLater, when set, the checks it reports after.
	bottomChecks      []platform.CICheck
	bottomChecksLater []platform.CICheck
	// targetChecks replaces the passed checks the provider reports for #7.
	targetChecks []platform.CICheck
	// targetPassed stores #7 with its CI already passed instead of pending.
	targetPassed bool
	// holdCI holds the worker's first read of #7's CI until it is closed.
	holdCI  chan struct{}
	maxWait time.Duration
	// queue gives the stack's base branch a merge queue.
	queue bool
	// targetNoCI stores #7 with no CI, and the provider reports none for it.
	targetNoCI bool
	// autoMergeAllowed lets the repository use the provider's auto-merge.
	autoMergeAllowed bool
	// branchInferred records the stack as inferred from branches, not native.
	branchInferred bool
}

func newNativeStackDeferFixture(t *testing.T, opts nativeStackDeferOptions) *nativeStackDeferFixture {
	t.Helper()
	ctx := t.Context()
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	ref := platform.RepoRef{
		Platform:      platform.KindGitLab,
		Host:          "gitlab.example.com",
		Owner:         "group",
		Name:          "project",
		RepoPath:      "group/project",
		Key:           platform.RepositoryIDKey(4242),
		DefaultBranch: "main",
	}
	targetChecks := []platform.CICheck{{App: "GitLab", Name: "pipeline", Status: "completed", Conclusion: "success"}}
	if opts.targetChecks != nil {
		targetChecks = opts.targetChecks
	}
	if opts.targetNoCI {
		targetChecks = []platform.CICheck{}
	}
	inner := &deferredMergeTestProvider{
		ref:        ref,
		mergeQueue: opts.queue,
		enqueueCh:  make(chan int, 1),
		mergeRequests: []platform.MergeRequest{
			{
				Repo: ref, PlatformID: 7001, Number: 7, Title: "Defer merge", Author: "ada", State: "open",
				HeadBranch: "feature", BaseBranch: "main",
				HeadSHA: "head-sha", BaseSHA: "base-sha", CIStatus: "success",
				CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
			},
			{
				Repo: ref, PlatformID: 6001, Number: 6, Title: "Bottom", Author: "ada", State: "open",
				HeadBranch: "bottom", BaseBranch: "main",
				HeadSHA: "bottom-head", BaseSHA: "base-sha",
				CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
			},
		},
		ciChecks: map[string][]platform.CICheck{
			"head-sha":    targetChecks,
			"bottom-head": opts.bottomChecks,
		},
		mergeCh: make(chan deferredMergeTestMergeCall, 1),
	}
	provider := &autoMergeTestProvider{
		deferredMergeTestProvider: inner,
		allowed:                   opts.autoMergeAllowed,
		enableCh:                  make(chan deferredMergeTestMergeCall, 2),
	}
	staged := &stagedCIProvider{
		autoMergeTestProvider: provider, later: opts.bottomChecksLater,
		hold: opts.holdCI, started: make(chan struct{}),
	}
	srv, database, repoID, client := newDeferredMergeRouteServer(
		t, staged, ref, now,
		[]db.CICheck{{App: "GitLab", Name: "pipeline", Status: "in_progress"}},
		deferredMergeTestOptions{deferredMergeMaxWait: opts.maxWait},
	)
	if opts.targetPassed {
		require.NoError(t, database.UpdateMRCIStatus(ctx, repoID, 7, "success", passedChecksJSON(t)))
	}
	if opts.targetNoCI {
		require.NoError(t, database.UpdateMRCIStatus(ctx, repoID, 7, "", "[]"))
	}
	if opts.queue {
		_, err := database.UpsertMergeQueueState(ctx, repoID, db.MergeQueueState{
			Number: 6, BaseBranch: "main", Enabled: true, MergeMethod: "squash", ObservedAt: now,
		})
		require.NoError(t, err)
	}
	bottom := opts.bottom
	bottom.RepoID, bottom.PlatformID, bottom.Number = repoID, 6001, 6
	bottom.Title, bottom.Author = "Bottom", "ada"
	if bottom.State == "" {
		bottom.State = db.MergeRequestStateOpen
	}
	bottom.HeadBranch, bottom.BaseBranch = "bottom", "main"
	bottom.PlatformHeadSHA, bottom.PlatformBaseSHA = "bottom-head", "base-sha"
	bottom.CreatedAt, bottom.UpdatedAt, bottom.LastActivityAt = now, now, now
	bottomID, err := database.UpsertMergeRequest(ctx, &bottom)
	require.NoError(t, err)
	target, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(t, err)
	stackID, err := database.UpsertStack(ctx, repoID, 6, "feature", !opts.branchInferred)
	require.NoError(t, err)
	require.NoError(t, database.ReplaceStackMembers(ctx, stackID, []db.StackMember{
		{StackID: stackID, MergeRequestID: bottomID, Position: 1},
		{StackID: stackID, MergeRequestID: target.ID, Position: 2},
	}))
	return &nativeStackDeferFixture{
		autoMergeFixture: &autoMergeFixture{
			provider: provider, srv: srv, database: database, repoID: repoID, client: client, ref: ref,
		},
		staged:  staged,
		stackID: stackID,
	}
}

func (f *nativeStackDeferFixture) deferTarget(t *testing.T) *generated.DeferMergePullOnHostResp {
	t.Helper()
	head := "head-sha"
	return f.deferMerge(t, generated.MergePRInputBody{Method: "squash", ExpectedHeadSha: &head})
}

// deferTargetPolling queues the same deferred merge with a short poll
// interval, so the worker reads CI several times before maxWait ends it.
func (f *nativeStackDeferFixture) deferTargetPolling(t *testing.T, maxWait time.Duration) {
	t.Helper()
	_, err := f.srv.handler.enqueueDeferredMerge(
		t.Context(), "gitlab", f.ref.Host, f.ref.Owner, f.ref.Name, 7,
		mergePRInputBody{Method: "squash", ExpectedHeadSHA: "head-sha"},
		10*time.Millisecond, maxWait,
	)
	require.NoError(t, err)
}

func (f *nativeStackDeferFixture) assertNoAutoMergeRequest(t *testing.T) {
	t.Helper()
	select {
	case call := <-f.provider.enableCh:
		assert.Failf(t, "provider auto-merge was requested", "call: %+v", call)
	default:
	}
}

func (f *nativeStackDeferFixture) assertNoMerge(t *testing.T) {
	t.Helper()
	select {
	case call := <-f.provider.mergeCh:
		assert.Failf(t, "unexpected merge", "merge call: %+v", call)
	default:
	}
}

// completion waits for the worker's deferred_merge_completed event.
func (f *nativeStackDeferFixture) completion(t *testing.T) DeferredMergeCompletedPayload {
	t.Helper()
	events, _ := f.srv.Hub().Subscribe(t.Context(), false)
	for {
		select {
		case ev := <-events:
			if payload, ok := ev.Event.Data.(DeferredMergeCompletedPayload); ok {
				return payload
			}
		case <-time.After(5 * time.Second):
			require.FailNow(t, "timed out waiting for the deferred merge to finish")
		}
	}
}

func passedChecksJSON(t *testing.T) string {
	t.Helper()
	return mustDeferredMergeChecksJSON(t, []db.CICheck{
		{App: "GitLab", Name: "pipeline", Status: "completed", Conclusion: "success"},
	})
}

var passedChecks = []platform.CICheck{{App: "GitLab", Name: "pipeline", Status: "completed", Conclusion: "success"}}

// The provider's auto-merge of the target covers the stack below it, so
// Forge's worker does not wait beside it.
func TestDeferMergeInNativeStackHandsOffToProviderAutoMerge(t *testing.T) {
	f := newNativeStackDeferFixture(t, nativeStackDeferOptions{
		bottom:           db.MergeRequest{CIStatus: "success", CIChecksJSON: passedChecksJSON(t)},
		bottomChecks:     passedChecks,
		autoMergeAllowed: true,
	})

	resp := f.deferTarget(t)
	require.Equal(t, http.StatusAccepted, resp.StatusCode, string(resp.Body))

	call := f.enableCall(t)
	assert.Equal(t, 7, call.Number)
	assert.Equal(t, "head-sha", call.ExpectedHeadSHA)
	assert.False(t, f.workerQueued(t), "the worker must not run beside the provider's auto-merge")
	assert.True(t, f.pending(t))
	f.assertNoMerge(t)
}

// A retry after a lost answer finds the stack auto-merge on even though CI
// below failed since, as a retry for a single pull request does.
func TestDeferMergeRetryInNativeStackFindsAutoMergeOnAfterCIBelowFails(t *testing.T) {
	f := newNativeStackDeferFixture(t, nativeStackDeferOptions{
		bottom:           db.MergeRequest{CIStatus: "success", CIChecksJSON: passedChecksJSON(t)},
		bottomChecks:     []platform.CICheck{{App: "GitLab", Name: "pipeline", Status: "completed", Conclusion: "failure"}},
		autoMergeAllowed: true,
	})
	f.provider.setAutoMerge(true)

	resp := f.deferTarget(t)
	require.Equal(t, http.StatusAccepted, resp.StatusCode, string(resp.Body))
	assert.False(t, f.workerQueued(t))
	assert.True(t, f.pending(t))
	f.assertNoAutoMergeRequest(t)
}

// The worker runs a stack merge the provider's auto-merge cannot: in a
// repository that disallows auto-merge, and for a stack Forge inferred from
// branches, which GitHub may not merge as a stack.
func TestDeferMergeInStackRunsWorkerWithoutProviderAutoMerge(t *testing.T) {
	for _, tt := range []struct {
		name string
		opts nativeStackDeferOptions
	}{
		{name: "repository disallows auto-merge", opts: nativeStackDeferOptions{}},
		{name: "branch-inferred stack", opts: nativeStackDeferOptions{autoMergeAllowed: true, branchInferred: true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opts := tt.opts
			opts.bottom = db.MergeRequest{CIStatus: "success", CIChecksJSON: passedChecksJSON(t)}
			opts.bottomChecks = passedChecks
			f := newNativeStackDeferFixture(t, opts)
			// A branch-inferred stack refuses a merge above its bottom
			// unless mid-stack merges are on.
			f.srv.handler.ApplyConfig(ConfigSnapshot{AllowMidStackMerges: true})

			resp := f.deferTarget(t)
			require.Equal(t, http.StatusAccepted, resp.StatusCode, string(resp.Body))

			completed := f.completion(t)
			assert.Equal(t, "merged", completed.Status, completed.Error)
			select {
			case call := <-f.provider.mergeCh:
				assert.Equal(t, 7, call.Number)
				assert.Equal(t, "head-sha", call.ExpectedHeadSHA)
			default:
				require.FailNow(t, "the worker did not merge the stack")
			}
			f.assertNoAutoMergeRequest(t)
		})
	}
}

// A member below that waiting cannot make ready refuses the merge up front.
func TestDeferMergeInNativeStackRejectsAMemberBelowThatIsNotReady(t *testing.T) {
	for _, tt := range []struct {
		name   string
		bottom db.MergeRequest
		checks []platform.CICheck
		want   string
	}{
		{
			name: "failed CI",
			// The stored copy says passed; the refresh when the merge is
			// queued finds the failure.
			bottom: db.MergeRequest{CIStatus: "success", CIChecksJSON: passedChecksJSON(t)},
			checks: []platform.CICheck{{App: "GitLab", Name: "pipeline", Status: "completed", Conclusion: "failure"}},
			want:   "CI failed on #6",
		},
		{
			name:   "draft",
			bottom: db.MergeRequest{IsDraft: true},
			checks: passedChecks,
			want:   "#6 is a draft",
		},
		{
			name:   "conflicts",
			bottom: db.MergeRequest{MergeableState: "dirty"},
			checks: passedChecks,
			want:   "#6 has merge conflicts",
		},
		{
			// Unknown CI fails closed, as it does for the target.
			name: "no CI status",
			want: "Forge has no CI status for #6",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newNativeStackDeferFixture(t, nativeStackDeferOptions{bottom: tt.bottom, bottomChecks: tt.checks})

			resp := f.deferTarget(t)
			require.Equal(t, http.StatusConflict, resp.StatusCode, string(resp.Body))
			assert.Contains(t, string(resp.Body), `"reason":"stack_member_not_ready"`)
			assert.Contains(t, string(resp.Body), `"blocking_number":6`)
			assert.Contains(t, string(resp.Body), tt.want)
			assert.False(t, f.workerQueued(t))
			f.assertNoAutoMergeRequest(t)
		})
	}
}

// The target's own checks pass at once, so only the member below keeps the
// worker waiting.
func TestDeferMergeInNativeStackWaitsForCIOnAMemberBelow(t *testing.T) {
	running := []platform.CICheck{{App: "GitLab", Name: "pipeline", Status: "in_progress"}}
	f := newNativeStackDeferFixture(t, nativeStackDeferOptions{
		bottom: db.MergeRequest{CIStatus: "pending", CIChecksJSON: mustDeferredMergeChecksJSON(t, []db.CICheck{
			{App: "GitLab", Name: "pipeline", Status: "in_progress"},
		})},
		bottomChecks: running,
		maxWait:      100 * time.Millisecond, //nolint:kennlint // deadlinetest: the member below must still be running when the wait expires
	})

	resp := f.deferTarget(t)
	require.Equal(t, http.StatusAccepted, resp.StatusCode, string(resp.Body))

	completed := f.completion(t)
	assert.Equal(t, "failed", completed.Status)
	assert.Contains(t, completed.Error, "timed out waiting for pending CI checks")
	f.assertNoMerge(t)
}

// A member below that fails while the target still runs ends the wait, as a
// failure on the target does.
func TestDeferMergeInNativeStackFailsWhenAMemberBelowFailsWhileTheTargetRuns(t *testing.T) {
	f := newNativeStackDeferFixture(t, nativeStackDeferOptions{
		targetChecks: []platform.CICheck{{App: "GitLab", Name: "pipeline", Status: "in_progress"}},
		bottomChecks: passedChecks,
		bottomChecksLater: []platform.CICheck{
			{App: "GitLab", Name: "pipeline", Status: "completed", Conclusion: "failure"},
		},
		maxWait: 200 * time.Millisecond, //nolint:kennlint // deadlinetest: without the check below, the wait would end only by timing out
	})

	resp := f.deferTarget(t)
	require.Equal(t, http.StatusAccepted, resp.StatusCode, string(resp.Body))

	completed := f.completion(t)
	assert.Equal(t, "failed", completed.Status)
	assert.Contains(t, completed.Error, "CI failed on #6")
	f.assertNoMerge(t)
}

// The target's own CI has passed, so only CI below it gives the merge
// something to wait for.
func TestDeferMergeInNativeStackWaitsForCIBelowATargetWhoseCIPassed(t *testing.T) {
	f := newNativeStackDeferFixture(t, nativeStackDeferOptions{
		targetPassed:      true,
		bottomChecks:      []platform.CICheck{{App: "GitLab", Name: "pipeline", Status: "in_progress"}},
		bottomChecksLater: passedChecks,
	})

	resp := f.deferTarget(t)
	require.Equal(t, http.StatusAccepted, resp.StatusCode, string(resp.Body))

	completed := f.completion(t)
	assert.Equal(t, "merged", completed.Status, completed.Error)
}

// CI that a refresh no longer reports on a pull request below fails closed,
// as it does for the target, instead of counting as no CI.
func TestDeferMergeInNativeStackFailsWhenCIBelowDisappears(t *testing.T) {
	f := newNativeStackDeferFixture(t, nativeStackDeferOptions{
		bottomChecks:      []platform.CICheck{{App: "GitLab", Name: "pipeline", Status: "in_progress"}},
		bottomChecksLater: []platform.CICheck{},
	})

	resp := f.deferTarget(t)
	require.Equal(t, http.StatusAccepted, resp.StatusCode, string(resp.Body))

	completed := f.completion(t)
	assert.Equal(t, "failed", completed.Status)
	assert.Contains(t, completed.Error, "CI status of #6 is unavailable")
	f.assertNoMerge(t)
}

// A check pending below when the merge was queued must pass, as the target's
// must; a refresh that drops it keeps the worker waiting.
func TestDeferMergeInNativeStackWaitsForACheckBelowThatARefreshDrops(t *testing.T) {
	f := newNativeStackDeferFixture(t, nativeStackDeferOptions{
		// The stored copy says passed; the provider has two checks running
		// when the merge is queued, and later reports only one, passed.
		bottom: db.MergeRequest{CIStatus: "success", CIChecksJSON: passedChecksJSON(t)},
		bottomChecks: []platform.CICheck{
			{App: "GitLab", Name: "pipeline", Status: "in_progress"},
			{App: "GitLab", Name: "lint", Status: "in_progress"},
		},
		bottomChecksLater: passedChecks,
	})

	f.deferTargetPolling(t, 300*time.Millisecond) //nolint:kennlint // deadlinetest: the dropped check must still be outstanding after several worker passes

	completed := f.completion(t)
	assert.Equal(t, "failed", completed.Status)
	assert.Contains(t, completed.Error, "timed out waiting for pending CI checks")
	assert.Greater(t, f.staged.bottomReads.Load(), int32(2), "the worker read CI below more than once")
	f.assertNoMerge(t)
}

// A member below that was ready when the merge was queued is checked again
// before the stack merge lands it.
func TestDeferMergeInNativeStackFailsWhenAMemberBelowFailsBeforeTheMerge(t *testing.T) {
	f := newNativeStackDeferFixture(t, nativeStackDeferOptions{
		bottomChecks: passedChecks,
		bottomChecksLater: []platform.CICheck{
			{App: "GitLab", Name: "pipeline", Status: "completed", Conclusion: "failure"},
		},
	})

	resp := f.deferTarget(t)
	require.Equal(t, http.StatusAccepted, resp.StatusCode, string(resp.Body))

	completed := f.completion(t)
	assert.Equal(t, "failed", completed.Status)
	assert.Contains(t, completed.Error, "CI failed on #6")
	f.assertNoMerge(t)
}

// The members checked before the merge are the ones recorded when it was
// queued, so a stack that Forge stops recording as native still has them
// checked.
func TestDeferMergeInNativeStackChecksTheQueuedMembersWhenTheStackStopsBeingNative(t *testing.T) {
	hold := make(chan struct{})
	f := newNativeStackDeferFixture(t, nativeStackDeferOptions{
		bottomChecks: passedChecks,
		bottomChecksLater: []platform.CICheck{
			{App: "GitLab", Name: "pipeline", Status: "completed", Conclusion: "failure"},
		},
		holdCI: hold,
	})

	resp := f.deferTarget(t)
	require.Equal(t, http.StatusAccepted, resp.StatusCode, string(resp.Body))
	select {
	case <-f.staged.started:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the worker did not read CI")
	}
	_, err := f.database.UpsertStack(t.Context(), f.repoID, 6, "feature", false)
	require.NoError(t, err)
	close(hold)

	completed := f.completion(t)
	assert.Equal(t, "failed", completed.Status)
	assert.Contains(t, completed.Error, "CI failed on #6")
	f.assertNoMerge(t)
}

// A merge queue tests what it merges, so a pull request with no CI, as a
// workflow limited to the default branch leaves a stacked one, does not stop a
// stack going to a queue, and the other members' CI still holds it back.
func TestDeferMergeIntoQueueDoesNotWaitForAMemberWithNoCI(t *testing.T) {
	running := []platform.CICheck{{App: "GitLab", Name: "pipeline", Status: "in_progress"}}
	for _, tt := range []struct {
		name string
		opts nativeStackDeferOptions
	}{
		{
			name: "target has no CI and CI runs below",
			opts: nativeStackDeferOptions{targetNoCI: true, bottomChecks: running, bottomChecksLater: passedChecks},
		},
		{
			name: "CI runs on the target and the member below has none",
			opts: nativeStackDeferOptions{bottomChecks: []platform.CICheck{}},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opts := tt.opts
			opts.queue = true
			f := newNativeStackDeferFixture(t, opts)

			resp := f.deferTarget(t)
			require.Equal(t, http.StatusAccepted, resp.StatusCode, string(resp.Body))

			completed := f.completion(t)
			assert.Equal(t, "queued", completed.Status, completed.Error)
			assert.Equal(t, 7, <-f.provider.enqueueCh)
			f.assertNoMerge(t)
		})
	}
}

// Without a queue nothing tests a pull request with no CI before it merges, so
// a target with no CI cannot wait on the members below.
func TestDeferMergeWithoutQueueRefusesATargetWithNoCI(t *testing.T) {
	f := newNativeStackDeferFixture(t, nativeStackDeferOptions{
		targetNoCI:   true,
		bottomChecks: []platform.CICheck{{App: "GitLab", Name: "pipeline", Status: "in_progress"}},
	})

	resp := f.deferTarget(t)

	require.Equal(t, http.StatusConflict, resp.StatusCode, string(resp.Body))
	assert.Contains(t, string(resp.Body), `"reason":"no_pending_checks"`)
	assert.False(t, f.workerQueued(t))
}

// CI that starts on a member after the merge was queued counts from then on.
func TestDeferMergeIntoQueueFailsWhenAMemberWithNoCILaterFails(t *testing.T) {
	f := newNativeStackDeferFixture(t, nativeStackDeferOptions{
		queue:        true,
		bottomChecks: []platform.CICheck{},
		bottomChecksLater: []platform.CICheck{
			{App: "GitLab", Name: "pipeline", Status: "completed", Conclusion: "failure"},
		},
	})

	resp := f.deferTarget(t)
	require.Equal(t, http.StatusAccepted, resp.StatusCode, string(resp.Body))

	completed := f.completion(t)
	assert.Equal(t, "failed", completed.Status)
	assert.Contains(t, completed.Error, "CI failed on #6")
	assert.Empty(t, f.provider.enqueueCh)
	f.assertNoMerge(t)
}

// Only a pull request with no CI when the merge was queued counts as having
// nothing to wait for. CI Forge saw that a refresh no longer reports fails
// closed, as it does without a queue.
func TestDeferMergeIntoQueueFailsWhenCIDisappears(t *testing.T) {
	running := []platform.CICheck{{App: "GitLab", Name: "pipeline", Status: "in_progress"}}
	for _, tt := range []struct {
		name string
		opts nativeStackDeferOptions
		want string
	}{
		{
			name: "pending on the target",
			opts: nativeStackDeferOptions{targetChecks: []platform.CICheck{}, bottomChecks: passedChecks},
			want: "aggregate CI status is unavailable",
		},
		{
			name: "pending on the member below",
			opts: nativeStackDeferOptions{bottomChecks: running, bottomChecksLater: []platform.CICheck{}},
			want: "CI status of #6 is unavailable",
		},
		{
			name: "passed on the member below",
			opts: nativeStackDeferOptions{bottomChecks: passedChecks, bottomChecksLater: []platform.CICheck{}},
			want: "CI status of #6 is unavailable",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opts := tt.opts
			opts.queue = true
			f := newNativeStackDeferFixture(t, opts)

			resp := f.deferTarget(t)
			require.Equal(t, http.StatusAccepted, resp.StatusCode, string(resp.Body))

			completed := f.completion(t)
			assert.Equal(t, "failed", completed.Status)
			assert.Contains(t, completed.Error, tt.want)
			assert.Empty(t, f.provider.enqueueCh)
			f.assertNoMerge(t)
		})
	}
}

// A queue that goes away while the worker waits must not turn the wait into a
// direct merge of a pull request nothing has tested.
func TestDeferMergeFailsWhenTheQueueGoesAwayDuringTheWait(t *testing.T) {
	hold := make(chan struct{})
	f := newNativeStackDeferFixture(t, nativeStackDeferOptions{
		queue:        true,
		bottomChecks: []platform.CICheck{},
		holdCI:       hold,
	})

	resp := f.deferTarget(t)
	require.Equal(t, http.StatusAccepted, resp.StatusCode, string(resp.Body))
	select {
	case <-f.staged.started:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "timed out waiting for the worker's first CI read")
	}
	_, err := f.database.UpsertMergeQueueState(t.Context(), f.repoID, db.MergeQueueState{
		Number: 6, BaseBranch: "main", Enabled: false, MergeMethod: "squash",
		ObservedAt: time.Date(2026, 11, 4, 12, 1, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	close(hold)

	completed := f.completion(t)
	assert.Equal(t, "failed", completed.Status)
	assert.Contains(t, completed.Error, "no longer has a merge queue")
	assert.Empty(t, f.provider.enqueueCh)
	f.assertNoMerge(t)
}

// The stack lands on the bottom member's base, so that branch's queue exempts
// the merge from the rules, not the queue state of the target's own base.
func TestDeferredMergeRulesUseTheBottomMembersQueueInANativeStack(t *testing.T) {
	f := newNativeStackDeferFixture(t, nativeStackDeferOptions{})
	ctx := t.Context()
	_, err := f.database.UpsertMergeQueueState(ctx, f.repoID, db.MergeQueueState{
		Number: 6, BaseBranch: "main", Enabled: true, MergeMethod: "squash",
		ObservedAt: time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	repo, err := f.database.GetRepoByID(ctx, f.repoID)
	require.NoError(t, err)

	rules, queue := f.srv.handler.deferredMergeRules(ctx, *repo, platform.MergeRequest{
		Number: 7, BaseBranch: "bottom", MergeableState: "blocked",
	})

	assert.Equal(t, "blocked", rules)
	assert.True(t, queue, "the queue on the bottom member's base exempts the stack merge")
}

// A stack member's reviewed head is what a merge of it from another member's
// detail pins. It comes through the stack query and the detail response only
// while that member's synced diff matches its current head and base.
func TestPullDetailStackMembersCarryTheirReviewedHead(t *testing.T) {
	for _, tt := range []struct {
		name               string
		diffHead, diffBase string
		want               string
	}{
		{name: "current diff", diffHead: "bottom-head", diffBase: "base-sha", want: "bottom-head"},
		{name: "no diff", want: ""},
		{name: "stale head", diffHead: "older-head", diffBase: "base-sha", want: ""},
		{name: "stale base", diffHead: "bottom-head", diffBase: "older-base", want: ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newNativeStackDeferFixture(t, nativeStackDeferOptions{})
			if tt.diffHead != "" {
				require.NoError(t, f.database.UpdateDiffSHAs(t.Context(), f.repoID, 6, tt.diffHead, tt.diffBase, tt.diffBase))
			}

			resp, err := f.client.HTTP.GetPullOnHostWithResponse(t.Context(), &generated.GetPullOnHostRequestOptions{
				PathParams: &generated.GetPullOnHostPath{
					PlatformHost: f.ref.Host, Provider: "gitlab", Owner: f.ref.Owner, Name: f.ref.Name, Number: 7,
				},
			})
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(resp.Body))
			require.NotNil(t, resp.JSON200.Stack)
			require.True(t, resp.JSON200.Stack.Native)
			idx := slices.IndexFunc(resp.JSON200.Stack.Members, func(m generated.StackMemberResponse) bool {
				return m.Number == 6
			})
			require.GreaterOrEqual(t, idx, 0, "the stack lists #6")
			assert.Equal(t, tt.want, resp.JSON200.Stack.Members[idx].ReviewedHeadSha)
		})
	}
}
