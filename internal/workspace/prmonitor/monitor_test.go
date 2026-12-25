package prmonitor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/worktreegit"
	"go.kenn.io/forge/platform"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
)

type staticPullCandidateSource struct {
	candidates []db.MergeRequest
	err        error
	calls      int
	getCalls   int
}

func (s *staticPullCandidateSource) GetOpenPullCandidate(
	_ context.Context, _ workspace.Workspace, number int,
) (*db.MergeRequest, error) {
	s.getCalls++
	if s.err != nil {
		return nil, s.err
	}
	for _, candidate := range s.candidates {
		if candidate.Number == number {
			return &candidate, nil
		}
	}
	return nil, nil
}

func (s *staticPullCandidateSource) ListOpenPullCandidates(
	context.Context, workspace.Workspace,
) ([]db.MergeRequest, error) {
	s.calls++
	return append([]db.MergeRequest(nil), s.candidates...), s.err
}

func insertMonitorWorkspace(
	t *testing.T,
	d *db.DB,
	worktreePath string,
	associatedPRNumber *int,
) string {
	t.Helper()
	ws := db.Workspace{
		ID:                 "ws-issue",
		PlatformHost:       "github.com",
		RepoOwner:          "acme",
		RepoName:           "widget",
		ItemType:           db.WorkspaceItemTypeIssue,
		ItemNumber:         7,
		GitHeadRef:         "kenn-forge/issue-7",
		AssociatedPRNumber: associatedPRNumber,
		WorktreePath:       worktreePath,
		TmuxSession:        "kenn-forge-ws-issue",
		Status:             "ready",
	}
	require.NoError(t, d.InsertWorkspace(t.Context(), &ws))
	return ws.ID
}

func insertMonitorWorkspaceWithIdentity(
	t *testing.T,
	d *db.DB,
	id, provider, host, owner, name, worktreePath string,
) string {
	t.Helper()
	require.NoError(t, d.InsertWorkspace(t.Context(), &db.Workspace{
		ID:           id,
		Platform:     provider,
		PlatformHost: host,
		RepoOwner:    owner,
		RepoName:     name,
		ItemType:     db.WorkspaceItemTypeIssue,
		ItemNumber:   7,
		GitHeadRef:   "kenn-forge/issue-7",
		WorktreePath: worktreePath,
		TmuxSession:  "kenn-forge-" + id,
		Status:       "ready",
	}))
	return id
}

func replaceMonitorRepoRoute(t *testing.T, d *db.DB) int64 {
	t.Helper()
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	identity.Key = platform.RepositoryIDKey(1012)
	replacement, err := d.ObserveRepository(
		t.Context(), identity,
	)
	require.NoError(t, err)
	require.NotNil(t, replacement)
	return replacement.Repository.ID
}

func TestPRMonitorRunOnceSkipsWorkspaceForInactiveRepository(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := dbtest.Open(t)
	reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	worktreePath := gitfixture.PushedWorktree(t)
	gitfixture.Run(t, worktreePath, "checkout", "-b", "feature/replacement")
	insertMonitorWorkspace(t, d, worktreePath, nil)

	replacementID := replaceMonitorRepoRoute(t, d)
	seedMRWithPlatformHead(
		t, d, replacementID, 42, "feature/replacement",
		gitfixture.SHA(t, worktreePath, "HEAD"), "https://github.com/acme/widget.git",
	)

	updates, err := New(d).RunOnce(t.Context())
	require.NoError(err)
	require.Empty(updates)
	workspace, err := d.GetWorkspace(t.Context(), "ws-issue")
	require.NoError(err)
	require.Nil(workspace.AssociatedPRNumber)
}

func TestPRMonitorRetiresWorkspaceWithoutRepositoryIdentity(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	database := dbtest.Open(t)
	workspaceID := insertMonitorWorkspaceWithIdentity(
		t, database, "ws-unresolved", "github", "github.com",
		"acme", "widget", t.TempDir(),
	)
	replacementID := reposeed.GitHubRepo(t, database, "github.com", "acme", "widget")
	reposeed.PullRequestFrom(
		t, database, replacementID, 42,
		"feature/replacement", "https://github.com/acme/widget.git",
	)
	source := &staticPullCandidateSource{}
	var retired []string
	monitor := New(database, Options{
		PullCandidates: source,
		RetireUnresolvedWorkspace: func(_ context.Context, id string) error {
			retired = append(retired, id)
			return nil
		},
	})

	updates, err := monitor.RunOnce(t.Context())

	require.NoError(err)
	assert.Empty(updates)
	assert.Equal([]string{workspaceID}, retired)
	assert.Zero(source.calls)
}

func TestPRMonitorRunOnceUsesUpstreamBranchMatch(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	ctx := t.Context()

	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	reposeed.Issue(t, d, repoID, 7, "Track workspace association")
	reposeed.PullRequestFrom(
		t, d, repoID, 42,
		"feature/issue-7", "https://github.com/acme/widget.git",
	)

	worktreePath := gitfixture.PushedWorktree(t)
	gitfixture.Run(t, worktreePath, "checkout", "-b", "feature/issue-7")
	require.NoError(os.WriteFile(
		filepath.Join(worktreePath, "feature.txt"), []byte("feature\n"), 0o644,
	))
	gitfixture.Run(t, worktreePath, "add", ".")
	gitfixture.Run(t, worktreePath, "commit", "-m", "feature commit")
	gitfixture.Run(t, worktreePath, "push", "-u", "origin", "feature/issue-7")
	gitfixture.Run(
		t, worktreePath,
		"remote", "set-url", "origin", "git@github.com:acme/widget.git",
	)
	insertMonitorWorkspace(t, d, worktreePath, nil)

	monitor := New(d)
	updates, err := monitor.RunOnce(ctx)
	require.NoError(err)
	require.Len(updates, 1)
	assert.Equal("ws-issue", updates[0].WorkspaceID)
	assert.Equal(42, updates[0].PRNumber)

	ws, err := d.GetWorkspace(ctx, "ws-issue")
	require.NoError(err)
	require.NotNil(ws)
	require.NotNil(ws.AssociatedPRNumber)
	assert.Equal(42, *ws.AssociatedPRNumber)
}

func TestLaunchSpecMonitorUsesHubCandidatesWithoutProviderItemRows(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	database := dbtest.Open(t)
	reposeed.GitHubRepo(t, database, "github.com", "acme", "widget")
	worktreePath := gitfixture.PushedWorktree(t)
	gitfixture.Run(t, worktreePath, "checkout", "-b", "feature/issue-7")
	require.NoError(os.WriteFile(
		filepath.Join(worktreePath, "feature.txt"), []byte("feature\n"), 0o644,
	))
	gitfixture.Run(t, worktreePath, "add", ".")
	gitfixture.Run(t, worktreePath, "commit", "-m", "feature commit")
	gitfixture.Run(t, worktreePath, "push", "-u", "origin", "feature/issue-7")
	gitfixture.Run(
		t, worktreePath, "remote", "set-url", "origin",
		"git@github.com:acme/widget.git",
	)
	workspaceID := insertMonitorWorkspace(t, database, worktreePath, nil)
	workspaceRow, err := database.GetWorkspace(t.Context(), workspaceID)
	require.NoError(err)
	require.NotNil(workspaceRow)
	issuedAt := time.Now().UTC()
	require.NoError(database.PutWorkspaceLaunchSpec(
		t.Context(), workspaceID, workspace.WorkspaceLaunchSpec{
			Version: workspace.WorkspaceLaunchSpecVersion,
			Repository: workspace.WorkspaceLaunchRepository{
				Provider: "github", PlatformHost: "github.com",
				Key: platform.RepositoryIDKey(reposeed.GitHubRepoID("acme", "widget")), Owner: "acme", Name: "widget",
				CloneURL: "https://github.com/acme/widget.git", DefaultBranch: "main",
			},
			ItemType: db.WorkspaceItemTypeIssue, ItemNumber: 7,
			ItemKey: "7", GitHeadRef: workspaceRow.GitHeadRef,
			SourceVisible: true, IssuedAt: issuedAt,
			SourceVisibleUntil: issuedAt.Add(workspace.WorkspaceLaunchSpecVisibilityLease),
		},
	))
	manager := workspacetest.NewManager(t, database, t.TempDir())
	source := &staticPullCandidateSource{candidates: []db.MergeRequest{{
		Number: 42, State: db.MergeRequestStateOpen,
		HeadBranch:       "feature/issue-7",
		HeadRepoCloneURL: "https://github.com/acme/widget.git",
	}}}

	monitor := New(database, Options{
		LaunchSpecs: manager, PullCandidates: source,
	})
	updates, err := monitor.RunOnce(t.Context())
	require.NoError(err)
	require.Len(updates, 1)
	assert.Equal(workspaceID, updates[0].WorkspaceID)
	assert.Equal(42, updates[0].PRNumber)
	assert.Equal(1, source.calls)
}

func TestPRMonitorRunOnceFallsBackToLocalBranchNameAndHeadSHA(t *testing.T) {
	t.Parallel()
	t.Run("no upstream", func(t *testing.T) {
		t.Parallel()
		testLocalBranchAssociation(t, "--no-track")
	})
	t.Run("local upstream", func(t *testing.T) {
		t.Parallel()
		testLocalBranchAssociation(t, "--track")
	})
}

func testLocalBranchAssociation(t *testing.T, tracking string) {
	t.Helper()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	ctx := t.Context()

	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	reposeed.Issue(t, d, repoID, 7, "Track workspace association")
	worktreePath := gitfixture.PushedWorktree(t)
	gitfixture.Run(t, worktreePath, "checkout", "-b", "feature/local-only", tracking, "main")
	headSHA, err := worktreegit.HeadSHA(ctx, worktreePath)
	require.NoError(err)
	now := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	_, err = d.UpsertMergeRequest(ctx, &db.MergeRequest{
		RepoID:          repoID,
		PlatformID:      repoID*10000 + 42,
		Number:          42,
		Title:           "Test PR",
		Author:          "author",
		State:           "open",
		HeadBranch:      "feature/local-only",
		PlatformHeadSHA: headSHA,
		BaseBranch:      "main",
		CreatedAt:       now,
		UpdatedAt:       now,
		LastActivityAt:  now,
	})
	require.NoError(err)
	insertMonitorWorkspace(t, d, worktreePath, nil)

	monitor := New(d)
	updates, err := monitor.RunOnce(ctx)
	require.NoError(err)
	require.Len(updates, 1)
	assert.Equal("ws-issue", updates[0].WorkspaceID)
	assert.Equal(42, updates[0].PRNumber)

	ws, err := d.GetWorkspace(ctx, "ws-issue")
	require.NoError(err)
	require.NotNil(ws)
	require.NotNil(ws.AssociatedPRNumber)
	assert.Equal(42, *ws.AssociatedPRNumber)
}

func TestPRMonitorRefreshWorkspaceAssociationAssociatesKataTask(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	ctx := t.Context()

	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	worktreePath := gitfixture.PushedWorktree(t)
	gitfixture.Run(t, worktreePath, "checkout", "-b", "feature/kata-task")
	headSHA, err := worktreegit.HeadSHA(ctx, worktreePath)
	require.NoError(err)
	seedMRWithPlatformHead(t, d, repoID, 42, "feature/kata-task", headSHA, "")
	kataMetadata := db.WorkspaceKataMetadata{
		DaemonID:   "local",
		ProjectUID: "project-1",
		IssueUID:   "issue-1",
	}
	require.NoError(d.InsertWorkspace(ctx, &db.Workspace{
		ID:           "ws-kata",
		Platform:     "github",
		PlatformHost: "github.com",
		RepoOwner:    "acme",
		RepoName:     "widget",
		ItemType:     db.WorkspaceItemTypeKataTask,
		ItemKey:      db.KataWorkspaceItemKey(kataMetadata),
		GitHeadRef:   "feature/kata-task",
		WorktreePath: worktreePath,
		TmuxSession:  "kenn-forge-ws-kata",
		Status:       "ready",
		KataMetadata: &kataMetadata,
	}))

	monitor := New(d)
	update, changed, err := monitor.RefreshWorkspaceAssociation(ctx, "ws-kata")
	require.NoError(err)
	assert.True(changed)
	assert.False(update.AssociatedAt.IsZero())
	assert.Equal(Association{
		WorkspaceID: "ws-kata", Provider: platform.Kind("github"), PlatformHost: "github.com",
		RepoPath: "acme/widget", Owner: "acme", Name: "widget", PRNumber: 42,
		AssociatedAt: update.AssociatedAt,
	}, update)

	ws, err := d.GetWorkspace(ctx, "ws-kata")
	require.NoError(err)
	require.NotNil(ws)
	require.NotNil(ws.AssociatedPRNumber)
	assert.Equal(42, *ws.AssociatedPRNumber)
}

func TestPRMonitorRunOnceFallsBackToLocalHeadSHAWhenUpstreamRepoMetadataMissing(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	ctx := t.Context()

	repoID, err := reposeed.Seed(ctx, d, db.RepoIdentity{
		Platform:     "gitlab",
		PlatformHost: "gitlab.com",
		Key:          platform.RepositoryIDKey(1002),
		Owner:        "Group/SubGroup",
		Name:         "Project",
		RepoPath:     "Group/SubGroup/Project",
	})
	require.NoError(err)
	reposeed.Issue(t, d, repoID, 7, "Track workspace association")

	worktreePath := gitfixture.PushedWorktree(t)
	gitfixture.Run(t, worktreePath, "checkout", "-b", "feature/gitlab")
	require.NoError(os.WriteFile(
		filepath.Join(worktreePath, "feature.txt"), []byte("feature\n"), 0o644,
	))
	gitfixture.Run(t, worktreePath, "add", ".")
	gitfixture.Run(t, worktreePath, "commit", "-m", "feature commit")
	gitfixture.Run(t, worktreePath, "push", "-u", "origin", "feature/gitlab")
	gitfixture.Run(
		t, worktreePath,
		"remote", "set-url", "origin",
		"git@gitlab.com:Group/SubGroup/Project.git",
	)
	headSHA, err := worktreegit.HeadSHA(ctx, worktreePath)
	require.NoError(err)
	seedMRWithPlatformHead(t, d, repoID, 42, "feature/gitlab", headSHA, "")
	workspaceID := insertMonitorWorkspaceWithIdentity(
		t, d, "ws-gitlab", "gitlab", "gitlab.com",
		"Group/SubGroup", "Project", worktreePath,
	)

	monitor := New(d)
	updates, err := monitor.RunOnce(ctx)
	require.NoError(err)
	require.Len(updates, 1)
	assert.Equal(workspaceID, updates[0].WorkspaceID)
	assert.Equal(42, updates[0].PRNumber)

	ws, err := d.GetWorkspace(ctx, workspaceID)
	require.NoError(err)
	require.NotNil(ws)
	require.NotNil(ws.AssociatedPRNumber)
	assert.Equal(42, *ws.AssociatedPRNumber)
}

func TestPRMonitorRunOnceRejectsLocalBranchWithMismatchedHeadSHA(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	ctx := t.Context()

	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	reposeed.Issue(t, d, repoID, 7, "Track workspace association")
	now := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	_, err := d.UpsertMergeRequest(ctx, &db.MergeRequest{
		RepoID:          repoID,
		PlatformID:      repoID*10000 + 42,
		Number:          42,
		Title:           "Test PR",
		Author:          "author",
		State:           "open",
		HeadBranch:      "feature/local-only",
		PlatformHeadSHA: "different-head",
		BaseBranch:      "main",
		CreatedAt:       now,
		UpdatedAt:       now,
		LastActivityAt:  now,
	})
	require.NoError(err)

	worktreePath := gitfixture.PushedWorktree(t)
	gitfixture.Run(t, worktreePath, "checkout", "-b", "feature/local-only")
	insertMonitorWorkspace(t, d, worktreePath, nil)

	monitor := New(d)
	updates, err := monitor.RunOnce(ctx)
	require.NoError(err)
	assert.Empty(updates)

	ws, err := d.GetWorkspace(ctx, "ws-issue")
	require.NoError(err)
	require.NotNil(ws)
	assert.Nil(ws.AssociatedPRNumber)
}

func TestPRMonitorRunOnceRejectsLocalBranchWithMismatchedUpstreamRemote(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	ctx := t.Context()

	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	reposeed.Issue(t, d, repoID, 7, "Track workspace association")
	worktreePath := gitfixture.PushedWorktree(t)
	gitfixture.Run(t, worktreePath, "checkout", "-b", "feature/shared")
	require.NoError(os.WriteFile(
		filepath.Join(worktreePath, "feature.txt"), []byte("feature\n"), 0o644,
	))
	gitfixture.Run(t, worktreePath, "add", ".")
	gitfixture.Run(t, worktreePath, "commit", "-m", "feature commit")
	gitfixture.Run(
		t, worktreePath,
		"remote", "set-url", "origin", "git@github.com:acme/widget.git",
	)
	gitfixture.Run(
		t, worktreePath,
		"config", "branch.feature/shared.remote", "origin",
	)
	gitfixture.Run(
		t, worktreePath,
		"config", "branch.feature/shared.merge", "refs/heads/feature/shared",
	)
	headSHA, err := worktreegit.HeadSHA(ctx, worktreePath)
	require.NoError(err)
	now := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	_, err = d.UpsertMergeRequest(ctx, &db.MergeRequest{
		RepoID:           repoID,
		PlatformID:       repoID*10000 + 42,
		Number:           42,
		Title:            "Test PR",
		Author:           "author",
		State:            "open",
		HeadBranch:       "feature/shared",
		HeadRepoCloneURL: "https://github.com/fork/widget.git",
		PlatformHeadSHA:  headSHA,
		BaseBranch:       "main",
		CreatedAt:        now,
		UpdatedAt:        now,
		LastActivityAt:   now,
	})
	require.NoError(err)
	insertMonitorWorkspace(t, d, worktreePath, nil)

	monitor := New(d)
	updates, err := monitor.RunOnce(ctx)
	require.NoError(err)
	assert.Empty(updates)

	ws, err := d.GetWorkspace(ctx, "ws-issue")
	require.NoError(err)
	require.NotNil(ws)
	assert.Nil(ws.AssociatedPRNumber)
}

func TestPRMonitorRunOnceSkipsSyntheticIssueBranch(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	ctx := t.Context()

	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	reposeed.Issue(t, d, repoID, 7, "Track workspace association")
	reposeed.PullRequest(t, d, repoID, 42, "kenn-forge/issue-7")

	worktreePath := gitfixture.PushedWorktree(t)
	gitfixture.Run(t, worktreePath, "checkout", "-b", "kenn-forge/issue-7")
	insertMonitorWorkspace(t, d, worktreePath, nil)

	monitor := New(d)
	updates, err := monitor.RunOnce(ctx)
	require.NoError(err)
	assert.Empty(updates)

	ws, err := d.GetWorkspace(ctx, "ws-issue")
	require.NoError(err)
	require.NotNil(ws)
	assert.Nil(ws.AssociatedPRNumber)
}

func TestPRMonitorRunOnceAssociatesPRFromManagedIssueBranch(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	ctx := t.Context()

	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	reposeed.Issue(t, d, repoID, 7, "Track workspace association")
	reposeed.PullRequestFrom(
		t, d, repoID, 42,
		"kenn-forge/issue-7", "https://github.com/acme/widget.git",
	)

	worktreePath := gitfixture.PushedWorktree(t)
	gitfixture.Run(t, worktreePath, "checkout", "-b", "kenn-forge/issue-7")
	require.NoError(os.WriteFile(
		filepath.Join(worktreePath, "feature.txt"), []byte("feature\n"), 0o644,
	))
	gitfixture.Run(t, worktreePath, "add", ".")
	gitfixture.Run(t, worktreePath, "commit", "-m", "feature commit")
	gitfixture.Run(t, worktreePath, "push", "-u", "origin", "kenn-forge/issue-7")
	gitfixture.Run(
		t, worktreePath,
		"remote", "set-url", "origin", "git@github.com:acme/widget.git",
	)
	insertMonitorWorkspace(t, d, worktreePath, nil)

	monitor := New(d)
	updates, err := monitor.RunOnce(ctx)
	require.NoError(err)
	require.Len(updates, 1)
	assert.Equal("ws-issue", updates[0].WorkspaceID)
	assert.Equal(42, updates[0].PRNumber)

	ws, err := d.GetWorkspace(ctx, "ws-issue")
	require.NoError(err)
	require.NotNil(ws)
	require.NotNil(ws.AssociatedPRNumber)
	assert.Equal(42, *ws.AssociatedPRNumber)
}

func TestPRMonitorRunOnceAssociatesPRWhenSlugWorkspaceCheckedOutToBareBranch(t *testing.T) {
	t.Parallel()
	// Regression: a slug-style workspace (GitHeadRef = the slugged
	// branch) checked out to the legacy bare-form branch
	// `kenn-forge/issue-<n>` is NOT on its managed branch and should
	// not suppress PR detection. The bare-form fallback only applies
	// to pre-feature workspaces with an empty GitHeadRef.
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	ctx := t.Context()

	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	reposeed.Issue(t, d, repoID, 7, "Track workspace association")

	worktreePath := gitfixture.PushedWorktree(t)
	gitfixture.Run(t, worktreePath, "checkout", "-b", "kenn-forge/issue-7")
	require.NoError(os.WriteFile(
		filepath.Join(worktreePath, "feature.txt"), []byte("feature\n"), 0o644,
	))
	gitfixture.Run(t, worktreePath, "add", ".")
	gitfixture.Run(t, worktreePath, "commit", "-m", "feature commit")
	headSHA, err := worktreegit.HeadSHA(ctx, worktreePath)
	require.NoError(err)

	now := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	_, err = d.UpsertMergeRequest(ctx, &db.MergeRequest{
		RepoID:          repoID,
		PlatformID:      repoID*10000 + 42,
		Number:          42,
		Title:           "Test PR",
		Author:          "author",
		State:           "open",
		HeadBranch:      "kenn-forge/issue-7",
		PlatformHeadSHA: headSHA,
		BaseBranch:      "main",
		CreatedAt:       now,
		UpdatedAt:       now,
		LastActivityAt:  now,
	})
	require.NoError(err)

	require.NoError(d.InsertWorkspace(ctx, &db.Workspace{
		ID:           "ws-issue-slug",
		PlatformHost: "github.com",
		RepoOwner:    "acme",
		RepoName:     "widget",
		ItemType:     db.WorkspaceItemTypeIssue,
		ItemNumber:   7,
		GitHeadRef:   "kenn-forge/issue-7-track-workspace-association",
		WorktreePath: worktreePath,
		TmuxSession:  "kenn-forge-ws-issue-slug",
		Status:       "ready",
	}))

	monitor := New(d)
	updates, err := monitor.RunOnce(ctx)
	require.NoError(err)
	require.Len(updates, 1)
	assert.Equal("ws-issue-slug", updates[0].WorkspaceID)
	assert.Equal(42, updates[0].PRNumber)

	ws, err := d.GetWorkspace(ctx, "ws-issue-slug")
	require.NoError(err)
	require.NotNil(ws)
	require.NotNil(ws.AssociatedPRNumber)
	assert.Equal(42, *ws.AssociatedPRNumber)
}

func TestPRMonitorRunOnceUsesUpstreamRemoteIdentity(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	ctx := t.Context()

	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	reposeed.Issue(t, d, repoID, 7, "Track workspace association")
	reposeed.PullRequestFrom(
		t, d, repoID, 41,
		"shared-branch", "https://github.com/Fork-One/Widget.git",
	)
	reposeed.PullRequestFrom(
		t, d, repoID, 42,
		"shared-branch", "https://github.com/fork-two/widget.git",
	)

	worktreePath := gitfixture.PushedWorktree(t)
	gitfixture.Run(t, worktreePath, "checkout", "-b", "shared-branch")
	gitfixture.Run(
		t, worktreePath,
		"remote", "set-url", "origin", "git@github.com:Fork-Two/Widget.git",
	)
	gitfixture.Run(
		t, worktreePath,
		"config", "branch.shared-branch.remote", "origin",
	)
	gitfixture.Run(
		t, worktreePath,
		"config", "branch.shared-branch.merge", "refs/heads/shared-branch",
	)
	insertMonitorWorkspace(t, d, worktreePath, nil)

	monitor := New(d)
	updates, err := monitor.RunOnce(ctx)
	require.NoError(err)
	require.Len(updates, 1)
	assert.Equal("ws-issue", updates[0].WorkspaceID)
	assert.Equal(42, updates[0].PRNumber)
}

func TestPRMonitorRunOnceScopesCandidatesByWorkspaceProvider(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	ctx := t.Context()

	githubRepoID, err := reposeed.Seed(ctx, d, db.RepoIdentity{
		Platform:     "github",
		PlatformHost: "git.example.com",
		Key:          platform.RepositoryIDKey(1015),
		Owner:        "acme",
		Name:         "widget",
	})
	require.NoError(err)
	gitlabRepoID, err := reposeed.Seed(ctx, d, db.RepoIdentity{
		Platform:     "gitlab",
		PlatformHost: "git.example.com",
		Key:          platform.RepositoryIDKey(1017),
		Owner:        "acme",
		Name:         "widget",
	})
	require.NoError(err)
	reposeed.Issue(t, d, gitlabRepoID, 7, "Track workspace association")

	worktreePath := gitfixture.PushedWorktree(t)
	gitfixture.Run(t, worktreePath, "checkout", "-b", "feature/provider-scope")
	require.NoError(os.WriteFile(
		filepath.Join(worktreePath, "feature.txt"), []byte("feature\n"), 0o644,
	))
	gitfixture.Run(t, worktreePath, "add", ".")
	gitfixture.Run(t, worktreePath, "commit", "-m", "feature commit")
	headSHA, err := worktreegit.HeadSHA(ctx, worktreePath)
	require.NoError(err)
	seedMRWithPlatformHead(
		t, d, githubRepoID, 42, "feature/provider-scope", headSHA, "",
	)
	workspaceID := insertMonitorWorkspaceWithIdentity(
		t, d, "ws-gitlab-provider-scope", "gitlab", "git.example.com",
		"acme", "widget", worktreePath,
	)

	monitor := New(d)
	updates, err := monitor.RunOnce(ctx)
	require.NoError(err)
	assert.Empty(updates)

	ws, err := d.GetWorkspace(ctx, workspaceID)
	require.NoError(err)
	require.NotNil(ws)
	assert.Nil(ws.AssociatedPRNumber)
}

func TestPRMonitorRefreshWorkspaceAssociationReturnsInspectionError(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := dbtest.Open(t)
	ctx := t.Context()

	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	reposeed.Issue(t, d, repoID, 7, "Track workspace association")
	workspaceID := insertMonitorWorkspace(
		t, d, filepath.Join(t.TempDir(), "missing-worktree"), nil,
	)

	monitor := New(d)
	update, changed, err := monitor.RefreshWorkspaceAssociation(ctx, workspaceID)
	require.Error(err)
	require.ErrorContains(err, "detect associated PR")
	assert.False(changed)
	assert.Equal(Association{}, update)

	updates, err := monitor.RunOnce(ctx)
	require.NoError(err)
	assert.Empty(updates)
}

func TestSelectPRByUpstream(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	candidates := []db.MergeRequest{
		{
			Number:           41,
			HeadBranch:       "shared-branch",
			HeadRepoCloneURL: "https://github.com/fork-one/widget.git",
		},
		{
			Number:           42,
			HeadBranch:       "shared-branch",
			HeadRepoCloneURL: "https://github.com/fork-two/widget.git",
		},
		{
			Number:           43,
			HeadBranch:       "other-branch",
			HeadRepoCloneURL: "https://github.com/fork-two/widget.git",
		},
	}

	number, ok := selectPRByUpstream("github", "", candidates, worktreegit.UpstreamState{
		BranchName: "shared-branch",
		RemoteURL:  "git@github.com:Fork-Two/Widget.git",
	})
	assert.True(ok)
	assert.Equal(42, number)

	number, ok = selectPRByUpstream("github", "", []db.MergeRequest{{
		Number:           44,
		HeadBranch:       "shared-branch",
		HeadRepoCloneURL: "https://ghe.example.com/fork-two/widget.git",
	}}, worktreegit.UpstreamState{
		BranchName: "shared-branch",
		RemoteURL:  "git@github.com:Fork-Two/Widget.git",
	})
	assert.False(ok)
	assert.Zero(number)

	for _, upstream := range []worktreegit.UpstreamState{
		{BranchName: "shared-branch", RemoteURL: "not a clone url"},
		{BranchName: "missing", RemoteURL: "git@github.com:Fork-Two/Widget.git"},
		{BranchName: ""},
	} {
		number, ok = selectPRByUpstream("github", "", candidates, upstream)
		assert.False(ok)
		assert.Zero(number)
	}
}

func TestSelectPRByBranchRejectsAmbiguousMatches(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	candidates := []db.MergeRequest{
		{Number: 41, HeadBranch: "shared-local", PlatformHeadSHA: "abc123"},
		{Number: 42, HeadBranch: "shared-local", PlatformHeadSHA: "abc123"},
		{Number: 43, HeadBranch: "single-local", PlatformHeadSHA: "abc123"},
		{Number: 44, HeadBranch: "wrong-head", PlatformHeadSHA: "def456"},
	}

	number, ok := selectPRByLocalBranch(
		"github", "", candidates, "single-local", "abc123", worktreegit.UpstreamState{},
	)
	assert.True(ok)
	assert.Equal(43, number)

	number, ok = selectPRByLocalBranch(
		"github", "", candidates, "shared-local", "abc123", worktreegit.UpstreamState{},
	)
	assert.False(ok)
	assert.Zero(number)

	number, ok = selectPRByLocalBranch(
		"github", "", candidates, "wrong-head", "abc123", worktreegit.UpstreamState{},
	)
	assert.False(ok)
	assert.Zero(number)
}

func TestBitbucketDataCenterHeadAndUpstreamIdentity(t *testing.T) {
	t.Parallel()
	require.Nil(t, platform.HeadRepo("bitbucket", "code.example.test:8443", "PROJECT", "repo", "https://code.example.test:8443/scm/PROJECT/repo.git"))
	require.Nil(t, platform.HeadRepo("bitbucket", "code.example.test:8443", "PROJECT", "repo", "ssh://git@code.example.test:7999/PROJECT/repo.git"))
	number, ok := selectPRByUpstream("bitbucket", "code.example.test:8443", []db.MergeRequest{{Number: 7, HeadBranch: "topic", HeadRepoCloneURL: "https://code.example.test:8443/scm/PROJECT/repo.git"}}, worktreegit.UpstreamState{BranchName: "topic", RemoteURL: "ssh://git@code.example.test:7999/PROJECT/repo.git"})
	require.True(t, ok)
	require.Equal(t, 7, number)
}

func TestPRMonitorOpenPullCandidateFollowsOpenListFilter(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"closed", "locked", "removed"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			assert := assert.New(t)
			d := dbtest.Open(t)
			repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
			seedMRWithPlatformHead(t, d, repoID, 42, "feature/remote-head", "1111111", "")
			mr, err := d.GetMergeRequestByRepoIDAndNumber(t.Context(), repoID, 42)
			require.NoError(err)
			require.NotNil(mr)
			if name == "closed" {
				mr.State = db.MergeRequestStateClosed
			}
			mr.IsLocked = name == "locked"
			_, err = d.UpsertMergeRequest(t.Context(), mr)
			require.NoError(err)
			if name == "removed" {
				_, err = d.WriteDB().ExecContext(t.Context(), `
					INSERT INTO forge_archive_items (repo_id, item_type, item_number, provider_item_id,
					provider_created_at, provider_updated_at, lifecycle_state)
					VALUES (?, 'merge_request', 42, 'pull-42', ?, ?, 'removed_upstream')`, repoID, mr.CreatedAt, mr.UpdatedAt)
				require.NoError(err)
			}
			candidate, err := New(d).openPullCandidate(t.Context(), &workspace.Workspace{}, repoID, 42)
			require.NoError(err)
			assert.Nil(candidate)
		})
	}
}
