package workspaceapi

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

func TestWorkspaceSubjectSnapshotKeepsReferenceAndCachedActivity(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	h := newEnrichmentTestHandler(t, "")
	now := time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	repoID, err := reposeed.Seed(t.Context(), h.db, identity)
	require.NoError(err)
	_, err = h.db.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 41, Number: 41,
		URL: "https://github.com/acme/widget/pull/41", Title: "Live work",
		Author: "alice", State: "open", CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	require.NoError(h.db.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "ws-41", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypePullRequest,
		ItemNumber: 41, GitHeadRef: "feature", WorkspaceBranch: "feature",
		WorktreePath: t.TempDir(), TmuxSession: "ws-41", Status: "ready",
	}))
	activityAt := now.Add(time.Minute).Format(time.RFC3339)
	h.workspaceEnrichmentCache["ws-41"] = workspaceEnrichmentCacheEntry{
		response: workspaceResponse{TmuxLastOutputAt: &activityAt},
		hasTmux:  true, tmuxRefreshedAt: now, tmuxAttemptAt: now,
	}

	snapshot, err := h.WorkspaceSubjectSnapshot(t.Context())
	require.NoError(err)
	key := db.WorkspaceSubjectKey{RepoID: repoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 41}
	assert.Equal(WorkspaceRef{ID: "ws-41", Status: "ready"}, snapshot.OwnReferences[key])
	require.Contains(snapshot.Subjects, key)
	require.NotNil(snapshot.Subjects[key].ActivityAt)
	assert.Equal(now.Add(time.Minute), *snapshot.Subjects[key].ActivityAt)
	assert.Equal("Live work", snapshot.Subjects[key].Subject.Title)
}

// A pull request workspace records whether the pull request comes from a fork, so a pull
// request with only workspace output can still match From fork.
func TestWorkspaceSubjectSnapshotCarriesPullWorkspaceHeadRepository(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	h := newEnrichmentTestHandler(t, "")
	now := time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	repoID, err := reposeed.Seed(t.Context(), h.db, db.GitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	forkURL := "https://github.com/contributor/widget.git"
	unknown := ""
	associated := 44
	for _, number := range []int{41, 42, 43, 44} {
		_, err = h.db.UpsertMergeRequest(t.Context(), &db.MergeRequest{
			RepoID: repoID, PlatformID: int64(number), Number: number,
			URL: "https://github.com/acme/widget/pull/" + strconv.Itoa(number), Title: "Change",
			Author: "alice", State: "open", CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
		})
		require.NoError(err)
	}
	for _, workspace := range []db.Workspace{
		{ID: "ws-fork", ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 41, MRHeadRepo: &forkURL},
		{ID: "ws-same", ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42},
		{ID: "ws-unknown", ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 43, MRHeadRepo: &unknown},
		{ID: "ws-adhoc", ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: "adhoc:work", AssociatedPRNumber: &associated},
	} {
		workspace.Platform, workspace.PlatformHost = "github", "github.com"
		workspace.RepoOwner, workspace.RepoName = "acme", "widget"
		workspace.GitHeadRef, workspace.WorkspaceBranch = "feature", "feature"
		workspace.WorktreePath, workspace.TmuxSession, workspace.Status = t.TempDir(), workspace.ID, "ready"
		require.NoError(h.db.InsertWorkspace(t.Context(), &workspace))
	}

	snapshot, err := h.WorkspaceSubjectSnapshot(t.Context())
	require.NoError(err)
	kinds := map[int]string{}
	for key, activity := range snapshot.Subjects {
		kinds[key.ItemNumber] = activity.HeadRepoKind
	}
	assert.Equal(map[int]string{41: "fork", 42: "same_repo", 43: "unknown", 44: ""}, kinds,
		"an ad-hoc workspace records no head repository for the pull request it pushed")
}

func TestWorkspaceSubjectSnapshotResolvesAdHocAssociationAsPullReference(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	h := newEnrichmentTestHandler(t, "")
	now := time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	repoID, err := reposeed.Seed(t.Context(), h.db, identity)
	require.NoError(err)
	_, err = h.db.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 42, Number: 42,
		URL: "https://github.com/acme/widget/pull/42", Title: "Associated work",
		Author: "alice", State: "open", CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	associatedPR := 42
	require.NoError(h.db.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "ws-adhoc", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc,
		ItemKey: "adhoc:associated-work", AssociatedPRNumber: &associatedPR,
		GitHeadRef: "feature", WorkspaceBranch: "feature",
		WorktreePath: t.TempDir(), TmuxSession: "ws-adhoc", Status: "ready",
	}))

	snapshot, err := h.WorkspaceSubjectSnapshot(t.Context())
	require.NoError(err)
	key := db.WorkspaceSubjectKey{RepoID: repoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42}
	assert.Equal(snapshot.Subjects[key].Subject.RepoKey, snapshot.Repositories[repoID].Key)
	assert.Empty(snapshot.OwnReferences, "ad-hoc identity must not masquerade as a direct PR workspace")
	require.Contains(snapshot.Subjects, key)
	assert.Equal(WorkspaceRef{ID: "ws-adhoc", Status: "ready"}, snapshot.Subjects[key].Workspace)
}

func TestWorkspaceSubjectSnapshotFallsBackFromRemovedAssociatedPullRequest(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	h := newEnrichmentTestHandler(t, "")
	now := time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC)
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	repoID, err := reposeed.Seed(t.Context(), h.db, identity)
	require.NoError(err)
	_, err = h.db.UpsertIssue(t.Context(), &db.Issue{
		RepoID: repoID, PlatformID: 7, Number: 7,
		URL: "https://github.com/acme/widget/issues/7", Title: "Visible issue",
		Author: "alice", State: "open", CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	_, err = h.db.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 42, Number: 42,
		URL: "https://github.com/acme/widget/pull/42", Title: "Removed pull",
		Author: "alice", State: "open", CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	associatedPR := 42
	require.NoError(h.db.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "ws-issue", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeIssue,
		ItemNumber: 7, AssociatedPRNumber: &associatedPR,
		GitHeadRef: "issue-7", WorktreePath: t.TempDir(), Status: "ready",
	}))
	_, err = h.db.WriteDB().ExecContext(t.Context(), `
		INSERT INTO forge_archive_items (
			repo_id, item_type, item_number, provider_item_id,
			provider_created_at, provider_updated_at, lifecycle_state
		) VALUES (?, 'merge_request', 42, 'pull-42', ?, ?, 'removed_upstream')`,
		repoID, now, now,
	)
	require.NoError(err)

	snapshot, err := h.WorkspaceSubjectSnapshot(t.Context())
	require.NoError(err)
	issueKey := db.WorkspaceSubjectKey{
		RepoID: repoID, ItemType: db.WorkspaceItemTypeIssue, ItemNumber: 7,
	}
	removedPRKey := db.WorkspaceSubjectKey{
		RepoID: repoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 42,
	}
	require.Contains(snapshot.Subjects, issueKey)
	assert.Equal("Visible issue", snapshot.Subjects[issueKey].Subject.Title)
	assert.Equal(WorkspaceRef{ID: "ws-issue", Status: "ready"}, snapshot.Subjects[issueKey].Workspace)
	assert.NotContains(snapshot.Subjects, removedPRKey)
}

func TestWorkspaceSubjectSnapshotUsesStableRepositoryIdentityAfterRename(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	h := newEnrichmentTestHandler(t, "")
	now := time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	identity.Key = platform.RepositoryIDKey(1001)
	repository, err := h.db.ObserveRepository(t.Context(), identity)
	require.NoError(err)
	repoID := repository.Repository.ID
	_, err = h.db.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 43, Number: 43,
		URL: "https://github.com/acme/gadget/pull/43", Title: "Renamed work",
		Author: "alice", State: "open", CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	require.NoError(h.db.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "ws-renamed", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypePullRequest,
		ItemNumber: 43, GitHeadRef: "feature", WorkspaceBranch: "feature",
		WorktreePath: t.TempDir(), TmuxSession: "ws-renamed", Status: "ready",
	}))
	renamedIdentity := db.GitHubRepoIdentity("github.com", "acme", "gadget")
	renamedIdentity.Key = identity.Key
	_, err = h.db.ObserveRepository(
		t.Context(), renamedIdentity,
	)
	require.NoError(err)

	snapshot, err := h.WorkspaceSubjectSnapshot(t.Context())
	require.NoError(err)
	key := db.WorkspaceSubjectKey{RepoID: repoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 43}
	require.Contains(snapshot.Subjects, key)
	assert.Equal("gadget", snapshot.Subjects[key].Subject.RepoName)
	assert.Equal(WorkspaceRef{ID: "ws-renamed", Status: "ready"}, snapshot.Subjects[key].Workspace)
}

func TestWorkspaceSubjectSnapshotKeepsStableIdentityAcrossReusedRoute(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	h := newEnrichmentTestHandler(t, "")
	now := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	oldIdentity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	oldIdentity.Key = platform.RepositoryIDKey(1002)
	oldRepo, err := h.db.ObserveRepository(t.Context(), oldIdentity)
	require.NoError(err)
	_, err = h.db.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: oldRepo.Repository.ID, PlatformID: 45, Number: 45,
		URL: "https://github.com/acme/widget/pull/45", Title: "Old routed work",
		Author: "alice", State: "open", CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	require.NoError(h.db.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "ws-old-route", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypePullRequest,
		ItemNumber: 45, GitHeadRef: "feature", WorkspaceBranch: "feature",
		WorktreePath: t.TempDir(), TmuxSession: "ws-old-route", Status: "ready",
	}))

	renamedIdentity := db.GitHubRepoIdentity("github.com", "acme", "gadget")
	renamedIdentity.Key = oldIdentity.Key
	_, err = h.db.ObserveRepository(t.Context(), renamedIdentity)
	require.NoError(err)
	replacementIdentity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	replacementIdentity.Key = platform.RepositoryIDKey(1003)
	replacement, err := h.db.ObserveRepository(
		t.Context(), replacementIdentity,
	)
	require.NoError(err)
	_, err = h.db.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: replacement.Repository.ID, PlatformID: 145, Number: 45,
		URL: "https://github.com/acme/widget/pull/45", Title: "Replacement work",
		Author: "bob", State: "open", CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)

	snapshot, err := h.WorkspaceSubjectSnapshot(t.Context())
	require.NoError(err)
	key := db.WorkspaceSubjectKey{
		RepoID: oldRepo.Repository.ID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 45,
	}
	assert.Equal(WorkspaceRef{ID: "ws-old-route", Status: "ready"}, snapshot.OwnReferences[key])
	require.Contains(snapshot.Subjects, key)
	assert.Equal("gadget", snapshot.Subjects[key].Subject.RepoName)
}

func TestWorkspaceSubjectSnapshotKeepsNonReadyReferenceWithoutCachedActivity(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	h := newEnrichmentTestHandler(t, "")
	now := time.Date(2026, 8, 9, 12, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	repoID, err := reposeed.Seed(t.Context(), h.db, identity)
	require.NoError(err)
	_, err = h.db.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: repoID, PlatformID: 44, Number: 44,
		URL: "https://github.com/acme/widget/pull/44", Title: "Stopped work",
		Author: "alice", State: "open", CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(err)
	require.NoError(h.db.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "ws-stopped", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypePullRequest,
		ItemNumber: 44, GitHeadRef: "feature", WorkspaceBranch: "feature",
		WorktreePath: t.TempDir(), TmuxSession: "ws-stopped", Status: "ready",
	}))
	activityAt := now.Add(time.Minute).Format(time.RFC3339)
	h.workspaceEnrichmentCache["ws-stopped"] = workspaceEnrichmentCacheEntry{
		response: workspaceResponse{TmuxLastOutputAt: &activityAt},
		hasTmux:  true, tmuxRefreshedAt: now, tmuxAttemptAt: now,
	}
	errorMessage := "tmux session no longer exists"
	require.NoError(h.db.UpdateWorkspaceStatus(
		t.Context(), "ws-stopped", "error", &errorMessage,
	))

	snapshot, err := h.WorkspaceSubjectSnapshot(t.Context())
	require.NoError(err)
	key := db.WorkspaceSubjectKey{RepoID: repoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 44}
	assert.Equal(WorkspaceRef{ID: "ws-stopped", Status: "error"}, snapshot.OwnReferences[key])
	require.Contains(snapshot.Subjects, key)
	assert.Equal(WorkspaceRef{ID: "ws-stopped", Status: "error"}, snapshot.Subjects[key].Workspace)
	assert.Nil(snapshot.Subjects[key].ActivityAt)
}
