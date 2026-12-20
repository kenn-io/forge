package db

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkspaceLookupItem(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	d := openTestDB(t)
	repoID := insertTestRepo(t, d, "acme", "widget")
	_, err := seedTestRepo(ctx, d, GitHubRepoIdentity("git.example.com", "acme", "widget"))
	require.NoError(err)
	insert := func(id, host, kind string, number int, associated *int) {
		t.Helper()
		require.NoError(d.InsertWorkspace(ctx, &Workspace{
			ID: id, Platform: "github", PlatformHost: host, RepoOwner: "acme", RepoName: "widget",
			ItemType: kind, ItemNumber: number, AssociatedPRNumber: associated,
			GitHeadRef: "feature", WorkspaceBranch: "feature", Status: "ready", ExternalWorktree: id == "b",
			WorktreePath: t.TempDir(), TmuxSession: id,
		}))
	}
	insert("other", "git.example.com", WorkspaceItemTypePullRequest, 42, nil)
	insert("hidden", "github.com", WorkspaceItemTypeIssue, 7, new(42))
	insert("c", "git.example.com", WorkspaceItemTypeIssue, 42, new(42))
	insert("b", "github.com", WorkspaceItemTypeIssue, 42, new(42))
	insert("a", "github.com", WorkspaceItemTypePullRequest, 42, new(42))
	key := WorkspaceSubjectKey{RepoID: repoID, ItemType: WorkspaceItemTypePullRequest, ItemNumber: 42}
	for _, id := range []string{"b", "hidden", "c"} {
		_, err := d.AddWorkspaceTarget(ctx, WorkspaceTarget{
			WorkspaceID: id, RepoID: repoID, ItemType: key.ItemType, ItemNumber: 42, Hidden: id == "hidden",
		})
		require.NoError(err)
	}
	got, err := d.WorkspacesForItem(ctx, key)
	require.NoError(err)
	assert.Equal([]WorkspaceMatch{
		{WorkspaceID: "a", Status: "ready", Roles: []string{"owner"}},
		{WorkspaceID: "b", Status: "ready", ExternalWorktree: true, Roles: []string{"branch", "tracked"}},
		{WorkspaceID: "c", Status: "ready", Roles: []string{"tracked"}},
	}, got)
	_, err = d.AddWorkspaceTarget(ctx, WorkspaceTarget{WorkspaceID: "a", RepoID: repoID, ItemType: key.ItemType, ItemNumber: 42})
	require.NoError(err)
	got, err = d.WorkspacesForItem(ctx, key)
	require.NoError(err)
	require.Len(got, 3)
	assert.Equal([]string{"owner", "tracked"}, got[0].Roles)

	key.ItemType = WorkspaceItemTypeIssue
	got, err = d.WorkspacesForItem(ctx, key)
	require.NoError(err)
	assert.Equal([]WorkspaceMatch{{WorkspaceID: "b", Status: "ready", ExternalWorktree: true, Roles: []string{"owner"}}}, got)
	key.ItemNumber = 8
	got, err = d.WorkspacesForItem(ctx, key)
	require.NoError(err)
	assert.Equal([]WorkspaceMatch{}, got)
}

func TestWorkspaceLookupBranch(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	require := require.New(t)
	assert := assert.New(t)
	repoID := insertTestRepo(t, d, "acme", "widget")
	_, err := seedTestRepo(ctx, d, GitHubRepoIdentity("git.example.com", "acme", "widget"))
	require.NoError(err)
	for _, ws := range []Workspace{
		{ID: "active", PlatformHost: "github.com", ItemType: WorkspaceItemTypeAdHoc, WorkspaceBranch: "fix/A", Status: "ready"},
		{ID: "pending", PlatformHost: "github.com", ItemType: WorkspaceItemTypeIssue, ItemNumber: 8, WorkspaceBranch: "fix/A", Status: "creating"},
		{ID: "other", PlatformHost: "git.example.com", ItemType: WorkspaceItemTypeAdHoc, WorkspaceBranch: "fix/A", Status: "ready"},
		{ID: "unknown", PlatformHost: "github.com", ItemType: WorkspaceItemTypeAdHoc, WorkspaceBranch: "__kenn_forge_unknown__", Status: "ready"},
		{ID: "fork", PlatformHost: "github.com", ItemType: WorkspaceItemTypePullRequest, ItemNumber: 7, GitHeadRef: "fix/A", MRHeadRepo: new("https://git.example.com/fork/widget.git"), WorkspaceBranch: "local", Status: "ready"},
	} {
		ws.Platform, ws.RepoOwner, ws.RepoName = "github", "acme", "widget"
		ws.WorktreePath, ws.TmuxSession, ws.ItemKey = t.TempDir(), ws.ID, ws.ID
		require.NoError(d.InsertWorkspace(ctx, &ws))
	}
	insertTestIssue(t, d, repoID, 8, "issue", baseTime())
	insertTestMR(t, d, repoID, 7, "fork", baseTime())
	got, err := d.WorkspacesForBranch(ctx, repoID, "fix/A")
	require.NoError(err)
	assert.Equal([]WorkspaceMatch{
		{WorkspaceID: "active", Status: "ready", Roles: []string{"checkout"}},
		{WorkspaceID: "pending", Status: "creating", Roles: []string{"requested"}},
	}, got)
	for _, branch := range []string{"fix/a", "__kenn_forge_unknown__", ""} {
		got, err = d.WorkspacesForBranch(ctx, repoID, branch)
		require.NoError(err)
		assert.Empty(got)
	}
	_, err = d.AddWorkspaceTarget(ctx, WorkspaceTarget{WorkspaceID: "pending", RepoID: repoID, ItemType: WorkspaceItemTypeIssue, ItemNumber: 8, Hidden: true})
	require.NoError(err)
	got, err = d.WorkspacesForBranch(ctx, repoID, "fix/A")
	require.NoError(err)
	require.Len(got, 1)
	assert.Equal("active", got[0].WorkspaceID)
}

func TestWorkspaceLookupKata(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	require := require.New(t)
	assert := assert.New(t)
	repoID := insertTestRepo(t, d, "acme", "widget")
	pull := testMR(repoID, 42)
	pull.PlatformExternalID = "stable"
	insertTestMRWithOptions(t, d, pull)
	issue := testIssue(repoID, 42)
	issue.PlatformExternalID = "issue-stable"
	insertTestIssueWithOptions(t, d, issue)
	metadata := WorkspaceKataMetadata{DaemonID: "primary", ProjectUID: "original", IssueUID: "task"}
	for _, ws := range []Workspace{
		{ID: "kata", ItemType: WorkspaceItemTypeKataTask, ItemKey: KataWorkspaceItemKey(metadata), KataMetadata: &metadata, AssociatedPRNumber: new(42)},
		{ID: "hidden", ItemType: WorkspaceItemTypeIssue, ItemNumber: 7, AssociatedPRNumber: new(42)},
		{ID: "tracker", ItemType: WorkspaceItemTypeIssue, ItemNumber: 8},
		{ID: "pull", ItemType: WorkspaceItemTypePullRequest, ItemNumber: 42},
		{ID: "issue", ItemType: WorkspaceItemTypeIssue, ItemNumber: 42},
	} {
		ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName = "github", "github.com", "acme", "widget"
		ws.WorktreePath, ws.TmuxSession, ws.Status = t.TempDir(), ws.ID, "ready"
		require.NoError(d.InsertWorkspace(ctx, &ws))
	}
	for _, id := range []string{"tracker", "hidden"} {
		_, err := d.AddWorkspaceTarget(ctx, WorkspaceTarget{WorkspaceID: id, RepoID: repoID, ItemType: WorkspaceItemTypePullRequest, ItemNumber: 42, Hidden: id == "hidden"})
		require.NoError(err)
	}
	for _, subject := range []KataLinkSubject{
		{Kind: KataLinkSubjectWorkspace, WorkspaceID: "kata"},
		{Kind: KataLinkSubjectPullRequest, RepoID: repoID, ProviderItemExternalID: "stable"},
		{Kind: KataLinkSubjectIssue, RepoID: repoID, ProviderItemExternalID: "issue-stable"},
	} {
		_, err := d.CreateKataIssueLink(ctx, KataIssueLink{Subject: subject, DaemonID: "primary", ProjectUID: "moved", IssueUID: "task"})
		require.NoError(err)
	}
	got, err := d.WorkspacesForKata(ctx, "primary", "task")
	require.NoError(err)
	assert.Equal([]WorkspaceMatch{
		{WorkspaceID: "issue", Status: "ready", Roles: []string{"inherited"}},
		{WorkspaceID: "kata", Status: "ready", Roles: []string{"owner", "tracked", "inherited"}},
		{WorkspaceID: "pull", Status: "ready", Roles: []string{"inherited"}},
	}, got)
	got, err = d.WorkspacesForKata(ctx, "other", "task")
	require.NoError(err)
	assert.Empty(got)
	_, err = d.WriteDB().ExecContext(ctx, `
		INSERT INTO forge_archive_items (repo_id, item_type, item_number, provider_item_id,
			provider_created_at, provider_updated_at, lifecycle_state)
		VALUES (?, 'issue', 42, 'issue-stable', ?, ?, 'removed_upstream')`, repoID, baseTime(), baseTime())
	require.NoError(err)
	_, err = d.WriteDB().ExecContext(ctx, `UPDATE forge_merge_requests SET platform_external_id = 'replacement' WHERE repo_id = ? AND number=42`, repoID)
	require.NoError(err)
	got, err = d.WorkspacesForKata(ctx, "primary", "task")
	require.NoError(err)
	assert.Equal([]WorkspaceMatch{{WorkspaceID: "kata", Status: "ready", Roles: []string{"owner", "tracked"}}}, got)
}

func TestWorkspaceLookupBranchRequests(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	require := require.New(t)
	assert := assert.New(t)
	ws, spec := workspaceLaunchFixture(t, d, "worker")
	require.NoError(d.CreateWorkspaceWithLaunchSpec(ctx, ws, spec))
	got, err := d.WorkspacesForBranch(ctx, ws.RepoID, "feature/seven")
	require.NoError(err)
	assert.Equal([]WorkspaceMatch{{WorkspaceID: "worker", Status: "ready", Roles: []string{"checkout"}}}, got)
	for _, w := range []Workspace{
		{ID: "adopted", ItemType: WorkspaceItemTypeAdHoc, WorkspaceBranch: "", Status: "ready"},
		{ID: "failed", ItemType: WorkspaceItemTypeAdHoc, WorkspaceBranch: "fix", Status: "error"},
		{ID: "kata", ItemType: WorkspaceItemTypeKataTask, WorkspaceBranch: "__kenn_forge_unknown__", Status: "creating"},
		{ID: "recovering", ItemType: WorkspaceItemTypeIssue, ItemNumber: 6, WorkspaceBranch: "__kenn_forge_recovery_pending__..state", Status: "creating"},
		{ID: "pending-pr", ItemType: WorkspaceItemTypePullRequest, ItemNumber: 8, WorkspaceBranch: "__kenn_forge_unknown__", Status: "creating"},
	} {
		w.Platform, w.PlatformHost, w.RepoOwner, w.RepoName = "github", "github.com", "acme", "widget"
		w.WorktreePath, w.TmuxSession, w.ItemKey, w.GitHeadRef = t.TempDir(), w.ID, w.ID, "fix"
		require.NoError(d.InsertWorkspace(ctx, &w))
	}
	insertTestIssue(t, d, ws.RepoID, 6, "issue", baseTime())
	insertTestMR(t, d, ws.RepoID, 8, "pull", baseTime())
	got, err = d.WorkspacesForBranch(ctx, ws.RepoID, "fix")
	require.NoError(err)
	assert.Equal([]WorkspaceMatch{
		{WorkspaceID: "adopted", Status: "ready", Roles: []string{"requested"}},
		{WorkspaceID: "failed", Status: "error", Roles: []string{"requested"}},
		{WorkspaceID: "kata", Status: "creating", Roles: []string{"requested"}},
		{WorkspaceID: "recovering", Status: "creating", Roles: []string{"requested"}},
	}, got)
	got, err = d.WorkspacesForBranch(ctx, ws.RepoID, "__kenn_forge_recovery_pending__..state")
	require.NoError(err)
	assert.Empty(got)
}
