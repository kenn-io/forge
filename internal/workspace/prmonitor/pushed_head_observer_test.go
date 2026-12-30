package prmonitor

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/worktreegit"
	"go.kenn.io/forge/platform"
)

type fakeRemoteHeadReader struct {
	branchCalls      int
	upstreamCalls    int
	trackingCalls    int
	branch           string
	upstream         worktreegit.UpstreamState
	trackingSHA      string
	trackingRef      string
	trackingOK       bool
	trackingErr      error
	setUpstreamCalls []fakeSetUpstreamCall
	setUpstreamErr   error
	refs             map[string]string
	refErr           error
}

type fakeSetUpstreamCall struct {
	dir      string
	branch   string
	remote   string
	mergeRef string
}

func (r *fakeRemoteHeadReader) BranchName(context.Context, string) (string, error) {
	r.branchCalls++
	return r.branch, nil
}

func (r *fakeRemoteHeadReader) UpstreamState(context.Context, string, string) (worktreegit.UpstreamState, error) {
	r.upstreamCalls++
	return r.upstream, nil
}

func (r *fakeRemoteHeadReader) RemoteTrackingSHA(context.Context, string, string, string) (string, string, bool, error) {
	r.trackingCalls++
	return r.trackingSHA, r.trackingRef, r.trackingOK, r.trackingErr
}

func (r *fakeRemoteHeadReader) ReferenceSHA(_ context.Context, _ string, ref string) (string, bool, error) {
	if r.refErr != nil {
		return "", false, r.refErr
	}
	sha, ok := r.refs[ref]
	return sha, ok, nil
}

func (r *fakeRemoteHeadReader) SetBranchUpstream(_ context.Context, dir, branch, remote, mergeRef string) error {
	r.setUpstreamCalls = append(r.setUpstreamCalls, fakeSetUpstreamCall{
		dir:      dir,
		branch:   branch,
		remote:   remote,
		mergeRef: mergeRef,
	})
	return r.setUpstreamErr
}

func insertPushedHeadWorkspace(
	t *testing.T,
	d *db.DB,
	id, itemType string,
	itemNumber int,
	associatedPRNumber *int,
) {
	t.Helper()
	require.NoError(t, d.InsertWorkspace(t.Context(), &db.Workspace{
		ID:                 id,
		Platform:           "github",
		PlatformHost:       "github.com",
		RepoOwner:          "acme",
		RepoName:           "widget",
		ItemType:           itemType,
		ItemNumber:         itemNumber,
		AssociatedPRNumber: associatedPRNumber,
		GitHeadRef:         "feature/remote-head",
		WorkspaceBranch:    "feature/remote-head",
		WorktreePath:       t.TempDir(),
		TmuxSession:        "kenn-forge-" + id,
		Status:             "ready",
	}))
}

func seedMRWithPlatformHead(
	t *testing.T,
	d *db.DB,
	repoID int64,
	number int,
	branch, sha, headRepoCloneURL string,
) {
	t.Helper()
	now := time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC)
	_, err := d.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID:           repoID,
		PlatformID:       repoID*10000 + int64(number),
		Number:           number,
		Title:            "Refresh me",
		Author:           "author",
		State:            db.MergeRequestStateOpen,
		HeadBranch:       branch,
		PlatformHeadSHA:  sha,
		HeadRepoCloneURL: headRepoCloneURL,
		BaseBranch:       "main",
		CreatedAt:        now,
		UpdatedAt:        now,
		LastActivityAt:   now,
	})
	require.NoError(t, err)
}

func newPushedHeadObserverForTest(
	t *testing.T,
	d *db.DB,
	reader *fakeRemoteHeadReader,
) *PushedHeadObserver {
	t.Helper()
	observer := NewPushedHeadObserver(d, workspacetest.NewManager(t, d, t.TempDir()))
	observer.setGitReaderForTest(reader)
	observer.setNowForTest(func() time.Time {
		return time.Date(2026, 5, 20, 14, 15, 0, 0, time.UTC)
	})
	return observer
}

func TestPushedHeadObserverSkipsWorkspaceForInactiveRepository(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := dbtest.Open(t)
	reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	insertPushedHeadWorkspace(
		t, d, "ws-pr", db.WorkspaceItemTypePullRequest, 42, nil,
	)
	replacementID := replaceMonitorRepoRoute(t, d)
	seedMRWithPlatformHead(
		t, d, replacementID, 42, "feature/remote-head", "1111111", "",
	)
	reader := &fakeRemoteHeadReader{
		branch:      "feature/remote-head",
		trackingSHA: "2222222",
		trackingRef: "refs/remotes/origin/feature/remote-head",
		trackingOK:  true,
	}
	observer := newPushedHeadObserverForTest(t, d, reader)

	result, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Empty(result.HeadChanges)
	require.Zero(reader.branchCalls)
}

func TestPushedHeadObserverFirstObservationSkipsWhenProviderHeadMatches(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", "2222222", "")
	insertPushedHeadWorkspace(t, d, "ws-pr", db.WorkspaceItemTypePullRequest, 42, nil)
	reader := &fakeRemoteHeadReader{
		branch: "feature/remote-head",
		upstream: worktreegit.UpstreamState{
			HasTracking: true,
			RemoteName:  "origin",
			BranchName:  "feature/remote-head",
		},
		trackingSHA: "2222222",
		trackingRef: "refs/remotes/origin/feature/remote-head",
		trackingOK:  true,
	}
	observer := newPushedHeadObserverForTest(t, d, reader)

	result, err := observer.RunOnce(t.Context())
	require.NoError(err)
	assert.Empty(result.HeadChanges)
	assert.Equal(1, reader.trackingCalls)
}

func TestLaunchSpecPushedHeadObserverUsesHubCandidatesWithoutProviderItemRows(
	t *testing.T,
) {
	for _, tc := range []struct {
		name               string
		itemType           string
		itemNumber         int
		associatedPRNumber *int
	}{
		{name: "pull request", itemType: db.WorkspaceItemTypePullRequest, itemNumber: 42},
		{name: "associated issue", itemType: db.WorkspaceItemTypeIssue, itemNumber: 7, associatedPRNumber: new(42)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			database := dbtest.Open(t)
			reposeed.GitHubRepo(t, database, "github.com", "acme", "widget")
			insertPushedHeadWorkspace(
				t, database, "ws-spoke-pr", tc.itemType, tc.itemNumber, tc.associatedPRNumber,
			)
			workspaceRow, err := database.GetWorkspace(t.Context(), "ws-spoke-pr")
			require.NoError(err)
			require.NotNil(workspaceRow)
			spec := reposeed.PullLaunchSpec(workspaceRow, "same_repo", "")
			spec.Repository.Key = platform.RepositoryIDKey(reposeed.GitHubRepoID("acme", "widget"))
			if tc.itemType == db.WorkspaceItemTypeIssue {
				spec.Pull = nil
			}
			require.NoError(database.PutWorkspaceLaunchSpec(t.Context(), workspaceRow.ID, *spec))
			source := &staticPullCandidateSource{candidates: []db.MergeRequest{{
				Number: 42, State: db.MergeRequestStateOpen,
				HeadBranch:       workspaceRow.GitHeadRef,
				HeadRepoCloneURL: "https://github.com/acme/widget.git",
				PlatformHeadSHA:  "1111111",
			}}}
			reader := &fakeRemoteHeadReader{
				branch: workspaceRow.GitHeadRef,
				upstream: worktreegit.UpstreamState{
					HasTracking: true, RemoteName: "origin",
					BranchName: workspaceRow.GitHeadRef,
				},
				trackingSHA: "2222222",
				trackingRef: "refs/remotes/origin/" + workspaceRow.GitHeadRef,
				trackingOK:  true,
			}
			manager := workspacetest.NewManager(t, database, t.TempDir())
			observer := NewPushedHeadObserver(database, manager, Options{
				LaunchSpecs: manager, PullCandidates: source,
			})
			observer.setGitReaderForTest(reader)

			result, err := observer.RunOnce(t.Context())
			require.NoError(err)
			require.Len(result.HeadChanges, 1)
			assert.Equal("ws-spoke-pr", result.HeadChanges[0].WorkspaceID)
			assert.Equal("1111111", result.HeadChanges[0].OldSHA)
			assert.Equal("2222222", result.HeadChanges[0].NewSHA)
			assert.Zero(source.calls)
			assert.Equal(1, source.getCalls)
		})
	}
}

func TestPushedHeadObserverFirstObservationEnqueuesWhenProviderHeadDiffers(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", "1111111", "")
	insertPushedHeadWorkspace(t, d, "ws-pr", db.WorkspaceItemTypePullRequest, 42, nil)
	reader := &fakeRemoteHeadReader{
		branch: "feature/remote-head",
		upstream: worktreegit.UpstreamState{
			HasTracking: true,
			RemoteName:  "origin",
			BranchName:  "feature/remote-head",
		},
		trackingSHA: "2222222",
		trackingRef: "refs/remotes/origin/feature/remote-head",
		trackingOK:  true,
	}
	observer := newPushedHeadObserverForTest(t, d, reader)

	result, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Len(result.HeadChanges, 1)
	change := result.HeadChanges[0]
	assert.Equal("ws-pr", change.WorkspaceID)
	assert.Equal(repoID, change.RepoID)
	assert.Equal("github", string(change.Provider))
	assert.Equal("github.com", change.PlatformHost)
	assert.Equal("acme/widget", change.RepoPath)
	assert.Equal(42, change.Number)
	assert.Equal("1111111", change.OldSHA)
	assert.Equal("2222222", change.NewSHA)
	assert.Equal("origin", change.RemoteName)
	assert.Equal("feature/remote-head", change.BranchName)
	assert.Equal("refs/remotes/origin/feature/remote-head", change.TrackingRef)
}

func TestPushedHeadObserverRetriesObservedSHAUntilProviderHeadMatches(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", "1111111", "")
	insertPushedHeadWorkspace(t, d, "ws-pr", db.WorkspaceItemTypePullRequest, 42, nil)
	reader := &fakeRemoteHeadReader{
		branch:      "feature/remote-head",
		upstream:    worktreegit.UpstreamState{HasTracking: true, RemoteName: "origin", BranchName: "feature/remote-head"},
		trackingSHA: "2222222",
		trackingRef: "refs/remotes/origin/feature/remote-head",
		trackingOK:  true,
	}
	now := time.Date(2026, 5, 20, 14, 15, 0, 0, time.UTC)
	observer := NewPushedHeadObserver(d, workspacetest.NewManager(t, d, t.TempDir()))
	observer.setGitReaderForTest(reader)
	observer.setNowForTest(func() time.Time { return now })

	first, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Len(first.HeadChanges, 1)
	observer.MarkRefreshEnqueued(first.HeadChanges[0], now)

	suppressed, err := observer.RunOnce(t.Context())
	require.NoError(err)
	assert.Empty(suppressed.HeadChanges)

	now = now.Add(pushedHeadRefreshRetryInterval + time.Second)
	retry, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Len(retry.HeadChanges, 1)
	assert.Equal("1111111", retry.HeadChanges[0].OldSHA)
	assert.Equal("2222222", retry.HeadChanges[0].NewSHA)
}

func TestPushedHeadObserverDoesNotRetryAfterRefreshSucceeds(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", "1111111", "")
	insertPushedHeadWorkspace(t, d, "ws-pr", db.WorkspaceItemTypePullRequest, 42, nil)
	reader := &fakeRemoteHeadReader{
		branch:      "feature/remote-head",
		upstream:    worktreegit.UpstreamState{HasTracking: true, RemoteName: "origin", BranchName: "feature/remote-head"},
		trackingSHA: "2222222",
		trackingRef: "refs/remotes/origin/feature/remote-head",
		trackingOK:  true,
	}
	observer := newPushedHeadObserverForTest(t, d, reader)

	first, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Len(first.HeadChanges, 1)
	now := time.Date(2026, 5, 20, 14, 15, 0, 0, time.UTC)
	observer.MarkRefreshSucceeded(first.HeadChanges[0], now)
	seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", "2222222", "")

	retry, err := observer.RunOnce(t.Context())
	require.NoError(err)
	assert.Empty(retry.HeadChanges)
}

func TestPushedHeadObserverStopsRetryingAfterSuccessfulRefreshStillDiffers(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", "1111111", "")
	insertPushedHeadWorkspace(t, d, "ws-pr", db.WorkspaceItemTypePullRequest, 42, nil)
	reader := &fakeRemoteHeadReader{
		branch:      "feature/remote-head",
		upstream:    worktreegit.UpstreamState{HasTracking: true, RemoteName: "origin", BranchName: "feature/remote-head"},
		trackingSHA: "2222222",
		trackingRef: "refs/remotes/origin/feature/remote-head",
		trackingOK:  true,
	}
	now := time.Date(2026, 5, 20, 14, 15, 0, 0, time.UTC)
	observer := NewPushedHeadObserver(d, workspacetest.NewManager(t, d, t.TempDir()))
	observer.setGitReaderForTest(reader)
	observer.setNowForTest(func() time.Time { return now })

	first, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Len(first.HeadChanges, 1)
	observer.MarkRefreshEnqueued(first.HeadChanges[0], now)
	// The enqueued provider sync completed and authoritatively reported a
	// head that still differs from the local tracking ref: the local ref
	// is stale, so another sync cannot converge.
	observer.MarkRefreshSucceeded(first.HeadChanges[0], now.Add(2*time.Second))

	now = now.Add(pushedHeadRefreshRetryInterval + time.Second)
	steady, err := observer.RunOnce(t.Context())
	require.NoError(err)
	assert.Empty(steady.HeadChanges)

	now = now.Add(pushedHeadRefreshRetryInterval + time.Second)
	later, err := observer.RunOnce(t.Context())
	require.NoError(err)
	assert.Empty(later.HeadChanges)

	// A real local push moves the tracking ref and restarts the cycle.
	reader.trackingSHA = "3333333"
	pushed, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Len(pushed.HeadChanges, 1)
	assert.Equal("2222222", pushed.HeadChanges[0].OldSHA)
	assert.Equal("3333333", pushed.HeadChanges[0].NewSHA)
}

func TestPushedHeadObserverRetriesNewSHAWhenEnqueueWasDropped(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", "1111111", "")
	insertPushedHeadWorkspace(t, d, "ws-pr", db.WorkspaceItemTypePullRequest, 42, nil)
	reader := &fakeRemoteHeadReader{
		branch:      "feature/remote-head",
		upstream:    worktreegit.UpstreamState{HasTracking: true, RemoteName: "origin", BranchName: "feature/remote-head"},
		trackingSHA: "2222222",
		trackingRef: "refs/remotes/origin/feature/remote-head",
		trackingOK:  true,
	}
	now := time.Date(2026, 5, 20, 14, 15, 0, 0, time.UTC)
	observer := NewPushedHeadObserver(d, workspacetest.NewManager(t, d, t.TempDir()))
	observer.setGitReaderForTest(reader)
	observer.setNowForTest(func() time.Time { return now })

	// Suppressed steady state for the first SHA: refresh enqueued and
	// succeeded, provider still reports a different head.
	first, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Len(first.HeadChanges, 1)
	observer.MarkRefreshEnqueued(first.HeadChanges[0], now)
	observer.MarkRefreshSucceeded(first.HeadChanges[0], now.Add(2*time.Second))

	// A push moves the tracking ref, but the server drops the enqueue
	// (same-key detail sync already in flight), so neither marker runs.
	reader.trackingSHA = "3333333"
	now = now.Add(time.Minute)
	moved, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Len(moved.HeadChanges, 1)

	// The new SHA must keep retrying: the old SHA's refresh stamps do not
	// belong to it and must not satisfy the stop-retrying gate.
	now = now.Add(time.Minute)
	retry, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Len(retry.HeadChanges, 1)
	assert.Equal("3333333", retry.HeadChanges[0].NewSHA)
}

func TestPushedHeadObserverLateSuccessForOldSHADoesNotDisturbNewCycle(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", "1111111", "")
	insertPushedHeadWorkspace(t, d, "ws-pr", db.WorkspaceItemTypePullRequest, 42, nil)
	reader := &fakeRemoteHeadReader{
		branch:      "feature/remote-head",
		upstream:    worktreegit.UpstreamState{HasTracking: true, RemoteName: "origin", BranchName: "feature/remote-head"},
		trackingSHA: "2222222",
		trackingRef: "refs/remotes/origin/feature/remote-head",
		trackingOK:  true,
	}
	now := time.Date(2026, 5, 20, 14, 15, 0, 0, time.UTC)
	observer := NewPushedHeadObserver(d, workspacetest.NewManager(t, d, t.TempDir()))
	observer.setGitReaderForTest(reader)
	observer.setNowForTest(func() time.Time { return now })

	first, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Len(first.HeadChanges, 1)
	observer.MarkRefreshEnqueued(first.HeadChanges[0], now)

	// Push moves the ref; the new SHA's refresh is enqueued normally.
	reader.trackingSHA = "3333333"
	now = now.Add(time.Minute)
	moved, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Len(moved.HeadChanges, 1)
	observer.MarkRefreshEnqueued(moved.HeadChanges[0], now)

	// The first SHA's refresh completes only now. It must not rebind the
	// observation to the old SHA: doing so re-routed the next pass through
	// the SHA-changed branch and re-emitted the same head change inside
	// the new refresh's retry window.
	observer.MarkRefreshSucceeded(first.HeadChanges[0], now.Add(time.Second))

	now = now.Add(5 * time.Second)
	within, err := observer.RunOnce(t.Context())
	require.NoError(err)
	assert.Empty(within.HeadChanges)
}

func TestPushedHeadObserverDetectsSubsequentTrackingRefMove(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", "1111111", "")
	insertPushedHeadWorkspace(t, d, "ws-pr", db.WorkspaceItemTypePullRequest, 42, nil)
	reader := &fakeRemoteHeadReader{
		branch: "feature/remote-head",
		upstream: worktreegit.UpstreamState{
			HasTracking: true,
			RemoteName:  "origin",
			BranchName:  "feature/remote-head",
		},
		trackingSHA: "1111111",
		trackingRef: "refs/remotes/origin/feature/remote-head",
		trackingOK:  true,
	}
	observer := newPushedHeadObserverForTest(t, d, reader)
	first, err := observer.RunOnce(t.Context())
	require.NoError(err)
	assert.Empty(first.HeadChanges)

	reader.trackingSHA = "2222222"
	second, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Len(second.HeadChanges, 1)
	assert.Equal("1111111", second.HeadChanges[0].OldSHA)
	assert.Equal("2222222", second.HeadChanges[0].NewSHA)
}

func TestWaitingWorkspacePRDiscoveryUsesMonitor(t *testing.T) {
	t.Parallel()
	for _, itemType := range []string{db.WorkspaceItemTypeIssue, db.WorkspaceItemTypeAdHoc} {
		t.Run(itemType, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			assert := assert.New(t)
			d := dbtest.Open(t)
			reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
			worktreePath := gitfixture.PushedWorktree(t)
			gitfixture.Run(t, worktreePath, "checkout", "-b", "feature/remote-head")
			gitfixture.Run(t, worktreePath, "push", "-u", "origin", "feature/remote-head")
			gitfixture.Run(t, worktreePath, "remote", "set-url", "origin", "git@github.com:acme/widget.git")
			ws := &db.Workspace{ID: "ws-waiting", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget", ItemType: itemType, ItemNumber: 7, WorktreePath: worktreePath, Status: "ready"}
			if itemType == db.WorkspaceItemTypeAdHoc {
				ws.ItemNumber = 0
				ws.ItemKey = db.AdHocWorkspaceItemKey("feature/remote-head")
			}
			require.NoError(d.InsertWorkspace(t.Context(), ws))
			source := &staticPullCandidateSource{}
			options := Options{PullCandidates: source}
			monitor := New(d, options)
			observer := NewPushedHeadObserver(d, workspacetest.NewManager(t, d, t.TempDir()), options)
			for range 10 {
				for range 12 {
					_, err := observer.RunOnce(t.Context())
					require.NoError(err)
				}
				updates, err := monitor.RunOnce(t.Context())
				require.NoError(err)
				assert.Empty(updates)
			}
			assert.Equal(10, source.calls)
			source.candidates = []db.MergeRequest{{Number: 42, HeadBranch: "feature/remote-head", HeadRepoCloneURL: "https://github.com/acme/widget.git"}}
			_, err := observer.RunOnce(t.Context())
			require.NoError(err)
			waiting, err := d.GetWorkspace(t.Context(), ws.ID)
			require.NoError(err)
			assert.Nil(waiting.AssociatedPRNumber)
			updates, err := monitor.RunOnce(t.Context())
			require.NoError(err)
			require.Len(updates, 1)
			assert.Equal(ws.ID, updates[0].WorkspaceID)
			assert.Equal(42, updates[0].PRNumber)
			waiting, err = d.GetWorkspace(t.Context(), ws.ID)
			require.NoError(err)
			require.NotNil(waiting.AssociatedPRNumber)
			assert.Equal(42, *waiting.AssociatedPRNumber)
			_, err = observer.RunOnce(t.Context())
			require.NoError(err)
			assert.Equal(11, source.calls)
			assert.Equal(1, source.getCalls)
		})
	}
}

func TestPushedHeadObserverRunOnceHealsAssociatedKataWorkspace(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	d := dbtest.Open(t)
	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	worktreePath := gitfixture.PushedWorktree(t)
	gitfixture.Run(t, worktreePath, "checkout", "-b", "feature/kata-task")
	gitfixture.Run(t, worktreePath, "push", "origin", "feature/kata-task")
	headSHA, err := worktreegit.HeadSHA(ctx, worktreePath)
	require.NoError(err)
	seedMRWithPlatformHead(
		t, d, repoID, 42, "feature/kata-task", headSHA,
		"https://github.com/acme/widget.git",
	)
	associatedPRNumber := 42
	kataMetadata := db.WorkspaceKataMetadata{
		DaemonID:   "local",
		ProjectUID: "project-1",
		IssueUID:   "issue-1",
	}
	require.NoError(d.InsertWorkspace(ctx, &db.Workspace{
		ID:                 "ws-kata",
		Platform:           "github",
		PlatformHost:       "github.com",
		RepoOwner:          "acme",
		RepoName:           "widget",
		ItemType:           db.WorkspaceItemTypeKataTask,
		ItemKey:            db.KataWorkspaceItemKey(kataMetadata),
		AssociatedPRNumber: &associatedPRNumber,
		GitHeadRef:         "feature/kata-task",
		WorkspaceBranch:    "feature/kata-task",
		WorktreePath:       worktreePath,
		TmuxSession:        "kenn-forge-ws-kata",
		Status:             "ready",
		KataMetadata:       &kataMetadata,
	}))

	before, err := worktreegit.ReadUpstreamState(ctx, worktreePath, "feature/kata-task")
	require.NoError(err)
	assert.False(before.HasTracking)

	observer := NewPushedHeadObserver(d, workspacetest.NewManager(t, d, t.TempDir()))
	result, err := observer.RunOnce(ctx)
	require.NoError(err)
	assert.Empty(result.HeadChanges)

	after, err := worktreegit.ReadUpstreamState(ctx, worktreePath, "feature/kata-task")
	require.NoError(err)
	assert.True(after.HasTracking)
	assert.Equal("origin", after.RemoteName)
	assert.Equal("feature/kata-task", after.BranchName)
}

func TestPushedHeadObserverMissingRefAndTransientErrorKeepObservationState(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", "1111111", "")
	insertPushedHeadWorkspace(t, d, "ws-pr", db.WorkspaceItemTypePullRequest, 42, nil)
	reader := &fakeRemoteHeadReader{
		branch:      "feature/remote-head",
		upstream:    worktreegit.UpstreamState{HasTracking: true, RemoteName: "origin", BranchName: "feature/remote-head"},
		trackingSHA: "1111111",
		trackingRef: "refs/remotes/origin/feature/remote-head",
		trackingOK:  true,
	}
	observer := newPushedHeadObserverForTest(t, d, reader)
	_, err := observer.RunOnce(t.Context())
	require.NoError(err)

	reader.trackingSHA = ""
	reader.trackingOK = false
	missing, err := observer.RunOnce(t.Context())
	require.NoError(err)
	assert.Empty(missing.HeadChanges)

	reader.trackingOK = true
	reader.trackingErr = errors.New("transient git failure")
	failed, err := observer.RunOnce(t.Context())
	require.NoError(err)
	assert.Empty(failed.HeadChanges)

	reader.trackingErr = nil
	reader.trackingSHA = "2222222"
	recovered, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Len(recovered.HeadChanges, 1)
	assert.Equal("1111111", recovered.HeadChanges[0].OldSHA)
	assert.Equal("2222222", recovered.HeadChanges[0].NewSHA)
}

func TestPushedHeadObserverUpstreamHeal(t *testing.T) {
	forkHeadRepo := "https://github.com/contributor/widget.git"
	sameRepoURL := "https://github.com/acme/widget.git"
	unknownHeadRepo := ""
	cases := []struct {
		name             string
		branch           string
		mrHeadRepo       *string
		headRepoCloneURL string
		trackingOK       bool
		wantHeal         bool
	}{
		{
			name:             "synthetic PR branch is rewired to the PR head",
			branch:           "kenn-forge/pr-42",
			headRepoCloneURL: sameRepoURL,
			trackingOK:       true,
			wantHeal:         true,
		},
		{
			name:             "head-branch checkout is rewired to itself",
			branch:           "feature/remote-head",
			headRepoCloneURL: sameRepoURL,
			trackingOK:       true,
			wantHeal:         true,
		},
		{
			name:             "legacy unknown snapshot heals from current same-repo metadata",
			branch:           "feature/remote-head",
			mrHeadRepo:       &unknownHeadRepo,
			headRepoCloneURL: sameRepoURL,
			trackingOK:       true,
			wantHeal:         true,
		},
		{
			name:             "unrelated branch is left alone",
			branch:           "scratch/unrelated",
			headRepoCloneURL: sameRepoURL,
			trackingOK:       true,
		},
		{
			name:             "fork PR head cannot be tracked by origin",
			branch:           "feature/remote-head",
			mrHeadRepo:       &forkHeadRepo,
			headRepoCloneURL: forkHeadRepo,
			trackingOK:       true,
		},
		{
			name:             "MR row without head-repo metadata is not trusted",
			branch:           "feature/remote-head",
			headRepoCloneURL: "",
			trackingOK:       true,
		},
		{
			name:             "fork-backed MR row blocks heal even with nil workspace head repo",
			branch:           "feature/remote-head",
			headRepoCloneURL: forkHeadRepo,
			trackingOK:       true,
		},
		{
			name:             "missing remote-tracking ref blocks heal",
			branch:           "kenn-forge/pr-42",
			headRepoCloneURL: sameRepoURL,
			trackingOK:       false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			d := dbtest.Open(t)
			repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
			seedMRWithPlatformHead(
				t, d, repoID, 42, "feature/remote-head", "2222222",
				tc.headRepoCloneURL,
			)
			worktreePath := t.TempDir()
			require.NoError(d.InsertWorkspace(t.Context(), &db.Workspace{
				ID:              "ws-pr",
				Platform:        "github",
				PlatformHost:    "github.com",
				RepoOwner:       "acme",
				RepoName:        "widget",
				ItemType:        db.WorkspaceItemTypePullRequest,
				ItemNumber:      42,
				GitHeadRef:      "feature/remote-head",
				MRHeadRepo:      tc.mrHeadRepo,
				WorkspaceBranch: tc.branch,
				WorktreePath:    worktreePath,
				TmuxSession:     "kenn-forge-ws-pr",
				Status:          "ready",
			}))
			reader := &fakeRemoteHeadReader{
				branch:      tc.branch,
				upstream:    worktreegit.UpstreamState{},
				trackingSHA: "2222222",
				trackingRef: "refs/remotes/origin/feature/remote-head",
				trackingOK:  tc.trackingOK,
			}
			if !tc.trackingOK {
				reader.trackingSHA = ""
			}
			observer := newPushedHeadObserverForTest(t, d, reader)

			result, err := observer.RunOnce(t.Context())
			require.NoError(err)
			assert.Empty(result.HeadChanges)
			if !tc.wantHeal {
				assert.Empty(reader.setUpstreamCalls,
					"branch must not be rewired without positive same-repo evidence")
				return
			}
			require.Len(reader.setUpstreamCalls, 1,
				"missing upstream must be configured")
			call := reader.setUpstreamCalls[0]
			assert.Equal(worktreePath, call.dir)
			assert.Equal(tc.branch, call.branch)
			assert.Equal("origin", call.remote)
			assert.Equal("refs/heads/feature/remote-head", call.mergeRef)
			assert.Equal(1, reader.trackingCalls,
				"heal probe and observation must share one tracking lookup")
		})
	}
}

func TestConfigureMissingUpstreamForRefreshMappedWorkspaces(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		platform     string
		platformHost string
		owner        string
		repoName     string
		itemType     string
		cloneURL     string
	}{
		{
			name:         "provider issue associated during refresh",
			platform:     "github",
			platformHost: "github.com",
			owner:        "acme",
			repoName:     "widget",
			itemType:     db.WorkspaceItemTypeIssue,
			cloneURL:     "https://github.com/acme/widget.git",
		},
		{
			name:         "Kata task associated during refresh",
			platform:     "github",
			platformHost: "github.com",
			owner:        "acme",
			repoName:     "widget",
			itemType:     db.WorkspaceItemTypeKataTask,
			cloneURL:     "https://github.com/acme/widget.git",
		},
		{
			name:         "GitLab nested group",
			platform:     "gitlab",
			platformHost: "gitlab.com",
			owner:        "group/subgroup",
			repoName:     "project",
			itemType:     db.WorkspaceItemTypePullRequest,
			cloneURL:     "https://gitlab.com/group/subgroup/project.git",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			reader := &fakeRemoteHeadReader{
				branch:      "feature/remote-head",
				trackingSHA: "2222222",
				trackingRef: "refs/remotes/origin/feature/remote-head",
				trackingOK:  true,
			}
			observer := newPushedHeadObserverForTest(t, dbtest.Open(t), reader)
			ws := &workspace.Workspace{
				ID:           "ws-refresh-mapped",
				Platform:     tt.platform,
				PlatformHost: tt.platformHost,
				RepoOwner:    tt.owner,
				RepoName:     tt.repoName,
				ItemType:     tt.itemType,
				ItemNumber:   42,
				WorktreePath: "/tmp/worktree",
			}
			mr := db.MergeRequest{
				Number:           42,
				HeadBranch:       "feature/remote-head",
				HeadRepoCloneURL: tt.cloneURL,
			}

			healed, err := observer.configureMissingUpstream(
				t.Context(), ws, mr, "feature/remote-head",
				map[string]trackingLookup{},
			)

			require.NoError(err)
			assert.True(healed)
			require.Len(reader.setUpstreamCalls, 1)
			assert.Equal("origin", reader.setUpstreamCalls[0].remote)
			assert.Equal("refs/heads/feature/remote-head", reader.setUpstreamCalls[0].mergeRef)
		})
	}
}

type fakeHeadRefFetcher struct {
	calls  []string
	err    error
	reader *fakeRemoteHeadReader
	// fetchedSHA is what the merge-request head ref holds after a successful
	// fetch; empty leaves the ref unchanged.
	fetchedSHA string
}

func (f *fakeHeadRefFetcher) RefreshWorkspaceMergeRequestHeadRef(_ context.Context, ws *workspace.Workspace, _ string) error {
	f.calls = append(f.calls, ws.ID)
	if f.err != nil {
		return f.err
	}
	if f.fetchedSHA != "" {
		f.reader.refs["refs/pull/42/head"] = f.fetchedSHA
	}
	return nil
}

// runHeadRefPass runs one observer pass and then its reserved fetches, the
// way the workspace handler does, and returns the workspaces whose ref was
// fetched.
func runHeadRefPass(t *testing.T, observer *PushedHeadObserver) []string {
	t.Helper()
	result, err := observer.RunOnce(t.Context())
	require.NoError(t, err)
	var fetched []string
	for _, fetch := range result.HeadRefFetches {
		if observer.FetchHeadRef(t.Context(), fetch) {
			fetched = append(fetched, fetch.WorkspaceID)
		}
	}
	return fetched
}

// A fork PR workspace has no upstream, so its counts come from the fetched
// pull ref. When the synced provider head moves past that ref, the observer
// must fetch it rather than leave pushed commits reading as unpushed.
func TestPushedHeadObserverRefreshesStaleMergeRequestHeadRef(t *testing.T) {
	forkHeadRepo := "https://github.com/contributor/widget.git"
	newHarness := func(t *testing.T, localRef string) (
		*PushedHeadObserver, *fakeRemoteHeadReader, *fakeHeadRefFetcher, *time.Time,
	) {
		t.Helper()
		d := dbtest.Open(t)
		repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
		seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", "2222222", forkHeadRepo)
		insertPushedHeadWorkspace(t, d, "ws-fork", db.WorkspaceItemTypePullRequest, 42, nil)
		reader := &fakeRemoteHeadReader{
			branch: "feature/remote-head",
			refs:   map[string]string{},
		}
		if localRef != "" {
			reader.refs["refs/pull/42/head"] = localRef
		}
		fetcher := &fakeHeadRefFetcher{reader: reader}
		observer := newPushedHeadObserverForTest(t, d, reader)
		observer.setHeadRefFetcherForTest(fetcher)
		now := time.Date(2026, 5, 20, 14, 15, 0, 0, time.UTC)
		observer.setNowForTest(func() time.Time { return now })
		return observer, reader, fetcher, &now
	}

	t.Run("fetches once when the ref lags the provider head", func(t *testing.T) {
		assert := assert.New(t)
		observer, reader, fetcher, _ := newHarness(t, "1111111")
		fetcher.fetchedSHA = "2222222"

		assert.Equal([]string{"ws-fork"}, runHeadRefPass(t, observer))
		assert.Equal([]string{"ws-fork"}, fetcher.calls)
		assert.Equal("2222222", reader.refs["refs/pull/42/head"])

		assert.Empty(runHeadRefPass(t, observer))
		assert.Len(fetcher.calls, 1, "a current ref needs no fetch")
	})

	t.Run("the pass reserves a fetch without running it", func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		observer, _, fetcher, now := newHarness(t, "1111111")

		result, err := observer.RunOnce(t.Context())
		require.NoError(err)
		assert.Len(result.HeadRefFetches, 1)
		assert.Empty(fetcher.calls, "a slow remote must not stall the serial pass")

		*now = now.Add(2 * mergeRequestHeadFetchTimeout)
		result, err = observer.RunOnce(t.Context())
		require.NoError(err)
		assert.Empty(result.HeadRefFetches, "an in-flight fetch is not reserved twice")
	})

	t.Run("fetches a missing ref", func(t *testing.T) {
		observer, _, fetcher, _ := newHarness(t, "")

		runHeadRefPass(t, observer)
		require.Equal(t, []string{"ws-fork"}, fetcher.calls)
	})

	t.Run("leaves a current ref alone", func(t *testing.T) {
		observer, _, fetcher, _ := newHarness(t, "2222222")

		require.Empty(t, runHeadRefPass(t, observer))
		require.Empty(t, fetcher.calls)
	})

	t.Run("skips a layout the observer cannot read", func(t *testing.T) {
		observer, reader, fetcher, _ := newHarness(t, "")
		reader.refErr = fmt.Errorf("%w: ref storage %q", worktreegit.ErrLayoutUnsupported, "reftable")

		require.Empty(t, runHeadRefPass(t, observer))
		require.Empty(t, fetcher.calls)
		require.Empty(t, observer.failures, "an unreadable layout is skipped, not a failure")
	})

	t.Run("retries a fetch that did not converge after a cooldown", func(t *testing.T) {
		assert := assert.New(t)
		observer, reader, fetcher, now := newHarness(t, "1111111")

		// The provider's pull ref still lags the push the sync recorded.
		assert.Equal([]string{"ws-fork"}, runHeadRefPass(t, observer))
		*now = now.Add(pushedHeadRefreshRetryInterval)
		runHeadRefPass(t, observer)
		assert.Len(fetcher.calls, 1, "a lagging provider ref is not refetched every interval")

		fetcher.fetchedSHA = "2222222"
		*now = now.Add(mergeRequestHeadNonconvergedRetryInterval)
		assert.Equal([]string{"ws-fork"}, runHeadRefPass(t, observer))
		assert.Len(fetcher.calls, 2)
		assert.Equal("2222222", reader.refs["refs/pull/42/head"])
	})

	t.Run("retries a failed fetch after the retry interval", func(t *testing.T) {
		assert := assert.New(t)
		observer, _, fetcher, now := newHarness(t, "1111111")
		fetcher.err = errors.New("network down")

		assert.Empty(runHeadRefPass(t, observer))
		*now = now.Add(pushedHeadRefreshRetryInterval / 2)
		runHeadRefPass(t, observer)
		assert.Len(fetcher.calls, 1, "retry waits for the interval")

		fetcher.err = nil
		fetcher.fetchedSHA = "2222222"
		*now = now.Add(pushedHeadRefreshRetryInterval)
		assert.Equal([]string{"ws-fork"}, runHeadRefPass(t, observer))
		assert.Len(fetcher.calls, 2)
	})
}

// A branch with an upstream reports counts against its tracking ref, so the
// pull ref is irrelevant and must not cost a fetch.
// Forge did not create an external worktree, so it changes nothing in its Git
// configuration or refs.
func TestPushedHeadObserverLeavesAnExternalWorktreeUnchanged(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", "2222222", "https://github.com/contributor/widget.git")
	require.NoError(d.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "ws-external", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42, GitHeadRef: "feature/remote-head",
		WorkspaceBranch: "feature/remote-head", WorktreePath: t.TempDir(), Status: "ready", ExternalWorktree: true,
	}))
	reader := &fakeRemoteHeadReader{
		branch: "feature/remote-head", refs: map[string]string{"refs/pull/42/head": "1111111"},
		trackingSHA: "2222222", trackingRef: "refs/remotes/origin/feature/remote-head", trackingOK: true,
	}
	fetcher := &fakeHeadRefFetcher{reader: reader}
	observer := newPushedHeadObserverForTest(t, d, reader)
	observer.setHeadRefFetcherForTest(fetcher)

	assert.Empty(runHeadRefPass(t, observer))
	assert.Empty(fetcher.calls)

	healed, err := observer.configureMissingUpstream(t.Context(), &workspace.Workspace{
		ID: "ws-external", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42, WorktreePath: "/tmp/worktree", ExternalWorktree: true,
	}, db.MergeRequest{Number: 42, HeadBranch: "feature/remote-head", HeadRepoCloneURL: "https://github.com/acme/widget.git"},
		"feature/remote-head", map[string]trackingLookup{})
	require.NoError(err)
	assert.False(healed)
	assert.Empty(reader.setUpstreamCalls)
}

// A same-repository Tangled head has a tracking ref that forks lack. It must not
// become the upstream, or later rounds would stop being fetched.
func TestPushedHeadObserverLeavesTangledBranchWithoutUpstream(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	const branch = "feature/remote-head"
	reader := &fakeRemoteHeadReader{
		branch: branch, trackingSHA: "2222222",
		trackingRef: "refs/remotes/origin/" + branch, trackingOK: true,
	}
	observer := newPushedHeadObserverForTest(t, dbtest.Open(t), reader)
	for _, provider := range []string{"tangled", "forgejo"} {
		configured, err := observer.configureMissingUpstream(t.Context(), &workspace.Workspace{
			Platform: provider, PlatformHost: "tangled.org", RepoOwner: "owner.example", RepoName: "widgets",
			ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 7, WorktreePath: t.TempDir(),
		}, db.MergeRequest{
			HeadBranch: branch, HeadRepoCloneURL: "https://tangled.org/owner.example/widgets",
		}, branch, map[string]trackingLookup{})
		require.NoError(err)
		require.Equal(provider != "tangled", configured, provider)
	}
}

func TestPushedHeadObserverSkipsHeadRefFetchWithUpstream(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := dbtest.Open(t)
	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", "2222222", "")
	insertPushedHeadWorkspace(t, d, "ws-pr", db.WorkspaceItemTypePullRequest, 42, nil)
	reader := &fakeRemoteHeadReader{
		branch: "feature/remote-head",
		upstream: worktreegit.UpstreamState{
			HasTracking: true,
			RemoteName:  "origin",
			BranchName:  "feature/remote-head",
		},
		trackingSHA: "2222222",
		trackingRef: "refs/remotes/origin/feature/remote-head",
		trackingOK:  true,
		refs:        map[string]string{"refs/pull/42/head": "1111111"},
	}
	fetcher := &fakeHeadRefFetcher{reader: reader}
	observer := newPushedHeadObserverForTest(t, d, reader)
	observer.setHeadRefFetcherForTest(fetcher)

	result, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Empty(result.HeadRefFetches)
	require.Empty(fetcher.calls)
}

func TestPushedHeadObserverKnownPullFollowsOpenListFilter(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	d := dbtest.Open(t)
	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", "1111111", "")
	// An unreadable unrelated PR makes a full open-list scan fail.
	// The workspace must still observe its own known PR.
	seedMRWithPlatformHead(t, d, repoID, 43, "feature/unrelated", "3333333", "")
	_, err := d.WriteDB().ExecContext(t.Context(), `
		UPDATE forge_merge_requests SET additions = 'unreadable'
		WHERE repo_id = ? AND number = 43`, repoID)
	require.NoError(err)
	insertPushedHeadWorkspace(t, d, "ws-pr", db.WorkspaceItemTypePullRequest, 42, nil)
	observer := newPushedHeadObserverForTest(t, d, &fakeRemoteHeadReader{
		branch:      "feature/remote-head",
		upstream:    worktreegit.UpstreamState{HasTracking: true, RemoteName: "origin", BranchName: "feature/remote-head"},
		trackingSHA: "2222222", trackingRef: "refs/remotes/origin/feature/remote-head", trackingOK: true,
	})
	result, err := observer.RunOnce(t.Context())
	require.NoError(err)
	require.Len(result.HeadChanges, 1)
	assert.Equal("2222222", result.HeadChanges[0].NewSHA)
	assert.Empty(observer.failures)
}
