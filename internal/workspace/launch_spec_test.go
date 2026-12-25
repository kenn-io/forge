package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/providerplane"
)

type unavailableLaunchSpecResolver struct{}

type staticLaunchSpecResolver struct {
	spec         db.WorkspaceLaunchSpec
	refreshCalls int
}

func (r *staticLaunchSpecResolver) ResolveWorkspaceLaunchSpec(
	context.Context, providerplane.WorkspaceLaunchRequest,
) (db.WorkspaceLaunchSpec, error) {
	return r.spec, nil
}

func (r *staticLaunchSpecResolver) RefreshWorkspaceLaunchSpec(
	context.Context, db.WorkspaceLaunchSpec,
) (db.WorkspaceLaunchSpec, error) {
	r.refreshCalls++
	return r.spec, nil
}

func (unavailableLaunchSpecResolver) ResolveWorkspaceLaunchSpec(
	context.Context, providerplane.WorkspaceLaunchRequest,
) (db.WorkspaceLaunchSpec, error) {
	return db.WorkspaceLaunchSpec{}, providerplane.ErrHubUnavailable
}

func (unavailableLaunchSpecResolver) RefreshWorkspaceLaunchSpec(
	context.Context, db.WorkspaceLaunchSpec,
) (db.WorkspaceLaunchSpec, error) {
	return db.WorkspaceLaunchSpec{}, providerplane.ErrHubUnavailable
}

func launchSpecForTest() WorkspaceLaunchSpec {
	issuedAt := time.Date(2026, 8, 22, 12, 0, 0, 0, time.UTC)
	return WorkspaceLaunchSpec{
		Version: WorkspaceLaunchSpecVersion,
		Repository: WorkspaceLaunchRepository{
			Provider: "github", PlatformHost: "github.com",
			Key: platform.RepositoryIDKey(1009), Owner: "acme", Name: "widget",
			CloneURL: "https://github.com/acme/widget.git", DefaultBranch: "main",
		},
		ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 7,
		ItemKey: "7", GitHeadRef: "feature/seven",
		Pull: &WorkspaceLaunchPull{
			HeadBranch: "feature/seven", HeadRepoKind: "same_repo",
			SnapshotRevision: 3,
		},
		SourceVisible: true, IssuedAt: issuedAt,
		SourceVisibleUntil: issuedAt.Add(WorkspaceLaunchSpecVisibilityLease),
	}
}

func seedLaunchSpecRepository(
	t *testing.T, database *db.DB, spec WorkspaceLaunchSpec,
) int64 {
	t.Helper()
	repoID, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{
		Platform: spec.Repository.Provider, PlatformHost: spec.Repository.PlatformHost,
		Key:   spec.Repository.Key,
		Owner: spec.Repository.Owner, Name: spec.Repository.Name,
	})
	require.NoError(t, err)
	return repoID
}

func TestWorkspaceLaunchSpecVisibilityLeaseBoundary(t *testing.T) {
	t.Parallel()
	spec := launchSpecForTest()
	require.NoError(t, spec.Validate())
	assert.NoError(t, spec.RequireVisible(spec.SourceVisibleUntil.Add(-time.Nanosecond)))
	assert.ErrorIs(t, spec.RequireVisible(spec.SourceVisibleUntil), ErrLaunchSpecRefreshRequired)
}

func TestWorkspaceLaunchSpecValidatesHeadRepositorySemantics(t *testing.T) {
	tests := []struct {
		name string
		edit func(*WorkspaceLaunchSpec)
	}{
		{name: "wrong version", edit: func(spec *WorkspaceLaunchSpec) { spec.Version++ }},
		{name: "missing stable repository id", edit: func(spec *WorkspaceLaunchSpec) { spec.Repository.Key = platform.RepositoryKey{} }},
		{name: "fork without clone url", edit: func(spec *WorkspaceLaunchSpec) { spec.Pull.HeadRepoKind = "fork" }},
		{name: "same repository with clone url", edit: func(spec *WorkspaceLaunchSpec) { spec.Pull.HeadRepoCloneURL = "https://example.test/fork.git" }},
		{name: "wrong lease", edit: func(spec *WorkspaceLaunchSpec) { spec.SourceVisibleUntil = spec.SourceVisibleUntil.Add(time.Second) }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := launchSpecForTest()
			test.edit(&spec)
			assert.Error(t, spec.Validate())
		})
	}

	fork := launchSpecForTest()
	fork.Pull.HeadRepoKind = "fork"
	fork.Pull.HeadRepoCloneURL = "https://github.com/contributor/widget.git"
	require.NoError(t, fork.Validate())

	unknown := launchSpecForTest()
	unknown.Pull.HeadRepoKind = "unknown"
	require.NoError(t, unknown.Validate())
}

func TestLaunchSpecLeaseExpiredHubUnavailableIsRetryable(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)
	spec := launchSpecForTest()
	seedLaunchSpecRepository(t, database, spec)
	workspace := &db.Workspace{
		ID: "ws-expired-launch", Platform: spec.Repository.Provider,
		PlatformHost: spec.Repository.PlatformHost,
		RepoOwner:    spec.Repository.Owner, RepoName: spec.Repository.Name,
		ItemType: spec.ItemType, ItemNumber: spec.ItemNumber,
		ItemKey: spec.ItemKey, GitHeadRef: spec.GitHeadRef,
		WorkspaceBranch: "kenn-forge/pr-7", WorktreePath: t.TempDir(),
		TmuxSession: "forge-ws-expired-launch", Status: "creating",
	}
	require.NoError(database.InsertWorkspace(t.Context(), workspace))
	require.NoError(database.PutWorkspaceLaunchSpec(t.Context(), workspace.ID, spec))

	manager := newWorkspaceTestManager(t, database, t.TempDir())
	manager.SetNow(func() time.Time {
		return spec.SourceVisibleUntil.Add(-time.Nanosecond)
	})
	resolved, err := manager.RequireWorkspaceLaunchSpec(t.Context(), workspace)
	require.NoError(err)
	assert.Equal(spec, *resolved)

	manager.SetNow(func() time.Time { return spec.SourceVisibleUntil })
	manager.SetLaunchSpecResolver(unavailableLaunchSpecResolver{})
	_, err = manager.RequireWorkspaceLaunchSpec(t.Context(), workspace)
	require.Error(err)
	require.ErrorIs(err, ErrLaunchSpecRefreshRequired)
	require.ErrorIs(err, providerplane.ErrHubUnavailable)
	assert.True(LaunchSpecErrorRetryable(err))

	adHoc := &db.Workspace{ItemType: db.WorkspaceItemTypeAdHoc}
	resolved, err = manager.RequireWorkspaceLaunchSpec(t.Context(), adHoc)
	require.NoError(err)
	assert.Nil(resolved)
}

func TestMissingWorkspaceLaunchSpecIsResolvedAndPersisted(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	database := openTestDB(t)
	spec := launchSpecForTest()
	seedLaunchSpecRepository(t, database, spec)
	workspace := &db.Workspace{
		ID: "ws-missing-launch", Platform: spec.Repository.Provider,
		PlatformHost: spec.Repository.PlatformHost,
		RepoOwner:    spec.Repository.Owner, RepoName: spec.Repository.Name,
		ItemType: spec.ItemType, ItemNumber: spec.ItemNumber,
		ItemKey: spec.ItemKey, GitHeadRef: spec.GitHeadRef,
		WorkspaceBranch: "kenn-forge/pr-7", WorktreePath: t.TempDir(),
		TmuxSession: "forge-ws-missing-launch", Status: "creating",
	}
	require.NoError(database.InsertWorkspace(t.Context(), workspace))
	resolver := &staticLaunchSpecResolver{spec: spec}
	manager := newWorkspaceTestManager(t, database, t.TempDir())
	manager.SetLaunchSpecResolver(resolver)
	manager.SetNow(func() time.Time { return spec.IssuedAt })

	resolved, err := manager.RequireWorkspaceLaunchSpec(t.Context(), workspace)
	require.NoError(err)
	assert.Equal(t, spec, *resolved)
	assert.Equal(t, 1, resolver.refreshCalls)
	persisted, err := database.GetWorkspaceLaunchSpec(t.Context(), workspace.ID)
	require.NoError(err)
	require.NotNil(persisted)
	assert.Equal(t, spec, *persisted)
}

func TestProviderBackedSetupDoesNotFallBackToAnonymousGit(t *testing.T) {
	require := require.New(t)
	database := openTestDB(t)
	spec := launchSpecForTest()
	seedLaunchSpecRepository(t, database, spec)
	workspace := &db.Workspace{
		ID: "ws-required-setup-credential", Platform: spec.Repository.Provider,
		PlatformHost: spec.Repository.PlatformHost,
		RepoOwner:    spec.Repository.Owner, RepoName: spec.Repository.Name,
		ItemType: spec.ItemType, ItemNumber: spec.ItemNumber,
		ItemKey: spec.ItemKey, GitHeadRef: spec.GitHeadRef,
		WorktreePath: filepath.Join(t.TempDir(), "workspace"),
		TmuxSession:  "forge-ws-required-setup-credential", Status: "creating",
	}
	require.NoError(database.InsertWorkspace(t.Context(), workspace))
	require.NoError(database.PutWorkspaceLaunchSpec(t.Context(), workspace.ID, spec))
	fakeGitDir := t.TempDir()
	require.NoError(gitfixture.WriteExecutable(
		filepath.Join(fakeGitDir, "git"), []byte("#!/bin/sh\nexit 1\n"),
	))
	t.Setenv("PATH", fakeGitDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	manager := newWorkspaceTestManager(t, database, t.TempDir())
	manager.SetNow(func() time.Time { return spec.IssuedAt })
	manager.SetClones(gitclone.New(t.TempDir(), nil))
	manager.SetRequireProviderCredential(true)

	err := manager.Setup(t.Context(), workspace)

	require.ErrorIs(err, gitclone.ErrCredentialUnavailable)
}

func TestRefreshWorkspaceLaunchSpecRenewsFreshProjection(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	database := openTestDB(t)
	current := launchSpecForTest()
	seedLaunchSpecRepository(t, database, current)
	workspace := &db.Workspace{
		ID: "ws-manual-refresh", Platform: current.Repository.Provider,
		PlatformHost: current.Repository.PlatformHost,
		RepoOwner:    current.Repository.Owner, RepoName: current.Repository.Name,
		ItemType: current.ItemType, ItemNumber: current.ItemNumber,
		ItemKey: current.ItemKey, GitHeadRef: current.GitHeadRef,
		WorkspaceBranch: "kenn-forge/pr-7", WorktreePath: t.TempDir(),
		TmuxSession: "forge-ws-manual-refresh", Status: "ready",
	}
	require.NoError(database.InsertWorkspace(t.Context(), workspace))
	require.NoError(database.PutWorkspaceLaunchSpec(t.Context(), workspace.ID, current))

	refreshed := current
	refreshed.SourceTitle = "Updated title"
	refreshed.IssuedAt = current.IssuedAt.Add(time.Minute)
	refreshed.SourceVisibleUntil = refreshed.IssuedAt.Add(WorkspaceLaunchSpecVisibilityLease)
	resolver := &staticLaunchSpecResolver{spec: refreshed}
	manager := newWorkspaceTestManager(t, database, t.TempDir())
	manager.SetLaunchSpecResolver(resolver)
	manager.SetNow(func() time.Time { return refreshed.IssuedAt })

	got, err := manager.RefreshWorkspaceLaunchSpec(t.Context(), workspace)
	require.NoError(err)
	assert.Equal(t, refreshed, *got)
	assert.Equal(t, 1, resolver.refreshCalls)
	persisted, err := database.GetWorkspaceLaunchSpec(t.Context(), workspace.ID)
	require.NoError(err)
	require.NotNil(persisted)
	assert.Equal(t, refreshed, *persisted)
}

func TestRefreshWorkspaceLaunchSpecAdoptsVerifiedRepositoryRename(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	database := openTestDB(t)
	current := launchSpecForTest()
	_, err := database.ObserveRepository(
		t.Context(), db.RepoIdentity{
			Platform: current.Repository.Provider, PlatformHost: current.Repository.PlatformHost,
			Key:   current.Repository.Key,
			Owner: current.Repository.Owner, Name: current.Repository.Name,
		},
	)
	require.NoError(err)

	workspace := &db.Workspace{
		ID: "ws-renamed-launch", Platform: current.Repository.Provider,
		PlatformHost: current.Repository.PlatformHost,
		RepoOwner:    current.Repository.Owner, RepoName: current.Repository.Name,
		ItemType: current.ItemType, ItemNumber: current.ItemNumber,
		ItemKey: current.ItemKey, GitHeadRef: current.GitHeadRef,
		WorkspaceBranch: "kenn-forge/pr-7", WorktreePath: t.TempDir(),
		TmuxSession: "forge-ws-renamed-launch", Status: "ready",
	}
	require.NoError(database.InsertWorkspace(t.Context(), workspace))
	require.NoError(database.PutWorkspaceLaunchSpec(t.Context(), workspace.ID, current))

	refreshed := current
	refreshed.Repository.Owner = "acme-renamed"
	refreshed.Repository.Name = "widget-renamed"
	refreshed.Repository.CloneURL = "https://github.com/acme-renamed/widget-renamed.git"
	refreshed.IssuedAt = current.IssuedAt.Add(time.Minute)
	refreshed.SourceVisibleUntil = refreshed.IssuedAt.Add(WorkspaceLaunchSpecVisibilityLease)
	_, err = database.ObserveRepository(
		t.Context(), db.RepoIdentity{
			Platform: refreshed.Repository.Provider, PlatformHost: refreshed.Repository.PlatformHost,
			Key:   refreshed.Repository.Key,
			Owner: refreshed.Repository.Owner, Name: refreshed.Repository.Name,
		},
	)
	require.NoError(err)

	manager := newWorkspaceTestManager(t, database, t.TempDir())
	manager.SetLaunchSpecResolver(&staticLaunchSpecResolver{spec: refreshed})
	manager.SetNow(func() time.Time { return refreshed.IssuedAt })

	got, err := manager.RefreshWorkspaceLaunchSpec(t.Context(), workspace)
	require.NoError(err)
	assert.Equal(refreshed, *got)
	assert.Equal("acme-renamed", workspace.RepoOwner)
	assert.Equal("widget-renamed", workspace.RepoName)

	persistedWorkspace, err := database.GetWorkspace(t.Context(), workspace.ID)
	require.NoError(err)
	require.NotNil(persistedWorkspace)
	assert.Equal("acme-renamed", persistedWorkspace.RepoOwner)
	assert.Equal("widget-renamed", persistedWorkspace.RepoName)
	persistedSpec, err := database.GetWorkspaceLaunchSpec(t.Context(), workspace.ID)
	require.NoError(err)
	require.NotNil(persistedSpec)
	assert.Equal(refreshed, *persistedSpec)
}

func TestRequireWorkspaceLaunchSpecRefreshesVerifiedRepositoryRename(t *testing.T) {
	for _, expired := range []bool{false, true} {
		name := "valid lease"
		workspaceID := "ws-require-rename-valid"
		if expired {
			name = "expired lease"
			workspaceID = "ws-require-rename-expired"
		}
		t.Run(name, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			database := openTestDB(t)
			current := launchSpecForTest()
			_, err := database.ObserveRepository(
				t.Context(), db.RepoIdentity{
					Platform: current.Repository.Provider, PlatformHost: current.Repository.PlatformHost,
					Key:   current.Repository.Key,
					Owner: current.Repository.Owner, Name: current.Repository.Name,
				},
			)
			require.NoError(err)

			workspace := &db.Workspace{
				ID: workspaceID, Platform: current.Repository.Provider,
				PlatformHost: current.Repository.PlatformHost,
				RepoOwner:    current.Repository.Owner, RepoName: current.Repository.Name,
				ItemType: current.ItemType, ItemNumber: current.ItemNumber,
				ItemKey: current.ItemKey, GitHeadRef: current.GitHeadRef,
				WorkspaceBranch: "kenn-forge/pr-7", WorktreePath: t.TempDir(),
				TmuxSession: "forge-ws-require-rename", Status: "ready",
			}
			require.NoError(database.InsertWorkspace(t.Context(), workspace))
			require.NoError(database.PutWorkspaceLaunchSpec(t.Context(), workspace.ID, current))

			now := current.IssuedAt.Add(time.Minute)
			if expired {
				now = current.SourceVisibleUntil
			}
			refreshed := current
			refreshed.Repository.Owner = "acme-renamed"
			refreshed.Repository.Name = "widget-renamed"
			refreshed.Repository.CloneURL = "https://github.com/acme-renamed/widget-renamed.git"
			refreshed.IssuedAt = now
			refreshed.SourceVisibleUntil = now.Add(WorkspaceLaunchSpecVisibilityLease)
			_, err = database.ObserveRepository(
				t.Context(), db.RepoIdentity{
					Platform: refreshed.Repository.Provider, PlatformHost: refreshed.Repository.PlatformHost,
					Key:   refreshed.Repository.Key,
					Owner: refreshed.Repository.Owner, Name: refreshed.Repository.Name,
				},
			)
			require.NoError(err)

			resolver := &staticLaunchSpecResolver{spec: refreshed}
			manager := newWorkspaceTestManager(t, database, t.TempDir())
			manager.SetLaunchSpecResolver(resolver)
			manager.SetNow(func() time.Time { return now })

			got, err := manager.RequireWorkspaceLaunchSpec(t.Context(), workspace)
			require.NoError(err)
			assert.Equal(refreshed, *got)
			assert.Equal(1, resolver.refreshCalls)
			assert.Equal(refreshed.Repository.Owner, workspace.RepoOwner)
			assert.Equal(refreshed.Repository.Name, workspace.RepoName)
			persisted, err := database.GetWorkspaceLaunchSpec(t.Context(), workspace.ID)
			require.NoError(err)
			require.NotNil(persisted)
			assert.Equal(refreshed, *persisted)
		})
	}
}

func TestCreateFromLaunchSpecDedupesRenamedRepositoryByStableIdentity(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	database := openTestDB(t)
	original := launchSpecForTest()
	_, err := database.ObserveRepository(
		t.Context(), db.RepoIdentity{
			Platform: original.Repository.Provider, PlatformHost: original.Repository.PlatformHost,
			Key:   original.Repository.Key,
			Owner: original.Repository.Owner, Name: original.Repository.Name,
		},
	)
	require.NoError(err)

	now := original.IssuedAt
	manager := newWorkspaceTestManager(t, database, t.TempDir())
	manager.SetNow(func() time.Time { return now })
	created, err := manager.CreateFromLaunchSpec(t.Context(), original)
	require.NoError(err)

	renamed := original
	renamed.Repository.Owner = "acme-renamed"
	renamed.Repository.Name = "widget-renamed"
	renamed.Repository.CloneURL = "https://github.com/acme-renamed/widget-renamed.git"
	renamed.IssuedAt = original.IssuedAt.Add(time.Minute)
	renamed.SourceVisibleUntil = renamed.IssuedAt.Add(WorkspaceLaunchSpecVisibilityLease)
	now = renamed.IssuedAt
	_, err = database.ObserveRepository(
		t.Context(), db.RepoIdentity{
			Platform: renamed.Repository.Provider, PlatformHost: renamed.Repository.PlatformHost,
			Key:   renamed.Repository.Key,
			Owner: renamed.Repository.Owner, Name: renamed.Repository.Name,
		},
	)
	require.NoError(err)

	_, err = manager.CreateFromLaunchSpec(t.Context(), renamed)
	require.ErrorIs(err, ErrWorkspaceDuplicate)
	persisted, err := database.GetWorkspace(t.Context(), created.ID)
	require.NoError(err)
	require.NotNil(persisted)
	assert.Equal(renamed.Repository.Owner, persisted.RepoOwner)
	assert.Equal(renamed.Repository.Name, persisted.RepoName)
	summaries, err := database.ListWorkspaceSummaries(t.Context())
	require.NoError(err)
	assert.Len(summaries, 1)
}

func TestProviderWorkspaceCreationKeepsDisplacedRouteOwner(t *testing.T) {
	t.Parallel()
	for _, itemType := range []string{
		db.WorkspaceItemTypePullRequest,
		db.WorkspaceItemTypeIssue,
	} {
		t.Run(itemType, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			database := openTestDB(t)
			original := launchSpecForTest()
			original.ItemType = itemType
			if itemType == db.WorkspaceItemTypeIssue {
				original.Pull = nil
				original.GitHeadRef = "kenn-forge/issue-7"
			}
			originalEntry, err := database.ObserveRepository(
				t.Context(), db.RepoIdentity{
					Platform: original.Repository.Provider, PlatformHost: original.Repository.PlatformHost,
					Key:   original.Repository.Key,
					Owner: original.Repository.Owner, Name: original.Repository.Name,
				},
			)
			require.NoError(err)
			require.NotNil(originalEntry)

			manager := newWorkspaceTestManager(t, database, t.TempDir())
			manager.SetNow(func() time.Time { return original.IssuedAt })
			var originalWorkspace *Workspace
			if itemType == db.WorkspaceItemTypePullRequest {
				originalWorkspace, err = manager.CreateFromLaunchSpec(t.Context(), original)
			} else {
				originalWorkspace, err = manager.CreateIssueFromLaunchSpec(
					t.Context(), original, CreateIssueOptions{},
				)
			}
			require.NoError(err)

			_, err = database.ObserveRepository(
				t.Context(), db.RepoIdentity{
					Platform: original.Repository.Provider, PlatformHost: original.Repository.PlatformHost,
					Key:   original.Repository.Key,
					Owner: original.Repository.Owner, Name: "moved-away",
				},
			)
			require.NoError(err)
			replacement := original
			replacement.Repository.Key = platform.RepositoryIDKey(1022)
			replacement.IssuedAt = original.IssuedAt.Add(time.Minute)
			replacement.SourceVisibleUntil = replacement.IssuedAt.Add(WorkspaceLaunchSpecVisibilityLease)
			replacementEntry, err := database.ObserveRepository(
				t.Context(), db.RepoIdentity{
					Platform: replacement.Repository.Provider, PlatformHost: replacement.Repository.PlatformHost,
					Key:   replacement.Repository.Key,
					Owner: replacement.Repository.Owner, Name: replacement.Repository.Name,
				},
			)
			require.NoError(err)
			require.NotNil(replacementEntry)
			manager.SetNow(func() time.Time { return replacement.IssuedAt })

			var replacementWorkspace *Workspace
			if itemType == db.WorkspaceItemTypePullRequest {
				replacementWorkspace, err = manager.CreateFromLaunchSpec(t.Context(), replacement)
			} else {
				replacementWorkspace, err = manager.CreateIssueFromLaunchSpec(
					t.Context(), replacement, CreateIssueOptions{},
				)
			}
			require.NoError(err)
			require.NotNil(replacementWorkspace)
			require.Equal(
				original.Repository.Name,
				filepath.Base(filepath.Dir(originalWorkspace.WorktreePath)),
				"the first owner of a route keeps the plain owner/name directory",
			)
			require.Equal(
				fmt.Sprintf(
					"%s-%d", replacement.Repository.Name, replacementEntry.Repository.ID,
				),
				filepath.Base(filepath.Dir(replacementWorkspace.WorktreePath)),
				"a later occupant of a reused route gets a name-id directory",
			)
			require.NotEqual(originalWorkspace.WorktreePath, replacementWorkspace.WorktreePath)

			persistedOriginal, err := database.GetWorkspace(t.Context(), originalWorkspace.ID)
			require.NoError(err)
			require.Equal(originalWorkspace.WorktreePath, persistedOriginal.WorktreePath)
		})
	}
}

func TestRequireWorkspaceLaunchSpecRefreshesCurrentRouteAfterRepositoryRename(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	database := openTestDB(t)
	original := launchSpecForTest()
	entry, err := database.ObserveRepository(
		t.Context(), db.RepoIdentity{
			Platform: original.Repository.Provider, PlatformHost: original.Repository.PlatformHost,
			Key:   original.Repository.Key,
			Owner: original.Repository.Owner, Name: original.Repository.Name,
		},
	)
	require.NoError(err)
	require.NotNil(entry)

	manager := newWorkspaceTestManager(t, database, t.TempDir())
	manager.SetNow(func() time.Time { return original.IssuedAt })
	workspace, err := manager.CreateFromLaunchSpec(t.Context(), original)
	require.NoError(err)

	renamed := original
	renamed.Repository.Owner = "acme-renamed"
	renamed.Repository.Name = "widget-renamed"
	renamed.Repository.CloneURL = "https://github.com/acme-renamed/widget-renamed.git"
	renamed.IssuedAt = original.IssuedAt.Add(time.Minute)
	renamed.SourceVisibleUntil = renamed.IssuedAt.Add(WorkspaceLaunchSpecVisibilityLease)
	_, err = database.ObserveRepository(
		t.Context(), db.RepoIdentity{
			Platform: renamed.Repository.Provider, PlatformHost: renamed.Repository.PlatformHost,
			Key:   renamed.Repository.Key,
			Owner: renamed.Repository.Owner, Name: renamed.Repository.Name,
		},
	)
	require.NoError(err)

	workspace, err = database.GetWorkspace(t.Context(), workspace.ID)
	require.NoError(err)
	require.Equal(renamed.Repository.Owner, workspace.RepoOwner)
	require.Equal(renamed.Repository.Name, workspace.RepoName)
	manager.SetLaunchSpecResolver(&staticLaunchSpecResolver{spec: renamed})
	manager.SetNow(func() time.Time { return renamed.IssuedAt })

	resolved, err := manager.RequireWorkspaceLaunchSpec(t.Context(), workspace)
	require.NoError(err)
	require.Equal(renamed, *resolved)
	persisted, err := database.GetWorkspaceLaunchSpec(t.Context(), workspace.ID)
	require.NoError(err)
	require.Equal(renamed, *persisted)
}

func TestProviderWorkspaceCreationAllowsCurrentRepositoryOnReusedRoute(t *testing.T) {
	t.Parallel()
	for _, itemType := range []string{
		db.WorkspaceItemTypePullRequest,
		db.WorkspaceItemTypeIssue,
	} {
		t.Run(itemType, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			database := openTestDB(t)
			spec := launchSpecForTest()
			spec.ItemType = itemType
			if itemType == db.WorkspaceItemTypeIssue {
				spec.Pull = nil
				spec.GitHeadRef = "kenn-forge/issue-7"
			}
			_, err := database.ObserveRepository(
				t.Context(), db.RepoIdentity{
					Platform: spec.Repository.Provider, PlatformHost: spec.Repository.PlatformHost,
					Key: platform.RepositoryIDKey(1001), Owner: spec.Repository.Owner,
					Name: spec.Repository.Name,
				},
			)
			require.NoError(err)
			_, err = database.ObserveRepository(
				t.Context(), db.RepoIdentity{
					Platform: spec.Repository.Provider, PlatformHost: spec.Repository.PlatformHost,
					Key: platform.RepositoryIDKey(1001), Owner: "acme",
					Name: "moved-away",
				},
			)
			require.NoError(err)
			current, err := database.ObserveRepository(
				t.Context(), db.RepoIdentity{
					Platform: spec.Repository.Provider, PlatformHost: spec.Repository.PlatformHost,
					Key: spec.Repository.Key, Owner: spec.Repository.Owner,
					Name: spec.Repository.Name,
				},
			)
			require.NoError(err)
			require.NotNil(current)

			manager := newWorkspaceTestManager(t, database, t.TempDir())
			manager.SetNow(func() time.Time { return spec.IssuedAt })
			var workspace *Workspace
			if itemType == db.WorkspaceItemTypePullRequest {
				workspace, err = manager.CreateFromLaunchSpec(t.Context(), spec)
			} else {
				workspace, err = manager.CreateIssueFromLaunchSpec(
					t.Context(), spec, CreateIssueOptions{},
				)
			}

			require.NoError(err)
			require.NotNil(workspace)
			require.Equal(current.Repository.ID, workspace.RepoID)
		})
	}
}

func TestRefreshWorkspaceLaunchSpecAcceptsVerifiedIdentityAtReusedRoute(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	database := openTestDB(t)
	current := launchSpecForTest()
	for _, identity := range []db.RepoIdentity{
		{
			Platform: current.Repository.Provider, PlatformHost: current.Repository.PlatformHost,
			Key:   current.Repository.Key,
			Owner: current.Repository.Owner, Name: current.Repository.Name,
		},
		{
			Platform: current.Repository.Provider, PlatformHost: current.Repository.PlatformHost,
			Key:   platform.RepositoryIDKey(1021),
			Owner: "acme", Name: "renamed-target",
		},
	} {
		_, err := database.ObserveRepository(
			t.Context(), identity,
		)
		require.NoError(err)
	}
	workspace := &db.Workspace{
		ID: "ws-reused-route", Platform: current.Repository.Provider,
		PlatformHost: current.Repository.PlatformHost,
		RepoOwner:    current.Repository.Owner, RepoName: current.Repository.Name,
		ItemType: current.ItemType, ItemNumber: current.ItemNumber,
		ItemKey: current.ItemKey, GitHeadRef: current.GitHeadRef,
		WorkspaceBranch: "kenn-forge/pr-7", WorktreePath: t.TempDir(),
		TmuxSession: "forge-ws-reused-route", Status: "ready",
	}
	require.NoError(database.InsertWorkspace(t.Context(), workspace))
	require.NoError(database.PutWorkspaceLaunchSpec(t.Context(), workspace.ID, current))

	_, err := database.ObserveRepository(
		t.Context(), db.RepoIdentity{
			Platform: current.Repository.Provider, PlatformHost: current.Repository.PlatformHost,
			Key:   platform.RepositoryIDKey(1021),
			Owner: "acme", Name: "moved-away",
		},
	)
	require.NoError(err)
	refreshed := current
	refreshed.Repository.Owner = "acme"
	refreshed.Repository.Name = "renamed-target"
	refreshed.Repository.CloneURL = "https://github.com/acme/renamed-target.git"
	refreshed.IssuedAt = current.IssuedAt.Add(time.Minute)
	refreshed.SourceVisibleUntil = refreshed.IssuedAt.Add(WorkspaceLaunchSpecVisibilityLease)
	_, err = database.ObserveRepository(
		t.Context(), db.RepoIdentity{
			Platform: refreshed.Repository.Provider, PlatformHost: refreshed.Repository.PlatformHost,
			Key:   refreshed.Repository.Key,
			Owner: refreshed.Repository.Owner, Name: refreshed.Repository.Name,
		},
	)
	require.NoError(err)
	manager := newWorkspaceTestManager(t, database, t.TempDir())
	manager.SetLaunchSpecResolver(&staticLaunchSpecResolver{spec: refreshed})
	manager.SetNow(func() time.Time { return refreshed.IssuedAt })

	got, err := manager.RefreshWorkspaceLaunchSpec(t.Context(), workspace)
	require.NoError(err)
	require.NotNil(got)
	assert.Equal(refreshed.Repository.Name, got.Repository.Name)
	persistedWorkspace, readErr := database.GetWorkspace(t.Context(), workspace.ID)
	require.NoError(readErr)
	require.NotNil(persistedWorkspace)
	assert.Equal(refreshed.Repository.Name, persistedWorkspace.RepoName)
	persistedSpec, readErr := database.GetWorkspaceLaunchSpec(t.Context(), workspace.ID)
	require.NoError(readErr)
	require.NotNil(persistedSpec)
	assert.Equal(refreshed, *persistedSpec)
}

func TestLaunchSpecSummaryPreservesSourceIdentity(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	title := "Fix widget refresh"
	url := "https://github.com/acme/widget/pull/7"
	spec := launchSpecForTest()
	spec.SourceTitle = title
	spec.SourceURL = url

	summary := launchSpecSummary(db.Workspace{
		ID: "ws-source", Platform: spec.Repository.Provider,
		PlatformHost: spec.Repository.PlatformHost,
		RepoOwner:    spec.Repository.Owner, RepoName: spec.Repository.Name,
		ItemType: spec.ItemType, ItemNumber: spec.ItemNumber,
		GitHeadRef: spec.GitHeadRef,
	}, spec)
	require.NotNil(summary.SourceTitle)
	require.NotNil(summary.SourceURL)
	require.NotNil(summary.MRTitle)
	assert.Equal(title, *summary.SourceTitle)
	assert.Equal(title, *summary.MRTitle)
	assert.Equal(url, *summary.SourceURL)
}

func TestWorkspacePRMonitorEligible(t *testing.T) {
	existing := 42
	tests := []struct {
		name string
		ws   *db.Workspace
		want bool
	}{
		{
			name: "ready issue workspace without association",
			ws: &db.Workspace{
				ItemType:     db.WorkspaceItemTypeIssue,
				Status:       "ready",
				WorktreePath: "/tmp/work",
			},
			want: true,
		},
		{
			name: "ready kata task workspace without association",
			ws: &db.Workspace{
				ItemType:     db.WorkspaceItemTypeKataTask,
				Status:       "ready",
				WorktreePath: "/tmp/work",
			},
			want: true,
		},
		{
			name: "pull request workspace",
			ws: &db.Workspace{
				ItemType:     db.WorkspaceItemTypePullRequest,
				Status:       "ready",
				WorktreePath: "/tmp/work",
			},
		},
		{
			name: "already associated",
			ws: &db.Workspace{
				ItemType:           db.WorkspaceItemTypeIssue,
				Status:             "ready",
				WorktreePath:       "/tmp/work",
				AssociatedPRNumber: &existing,
			},
		},
		{
			name: "not ready",
			ws: &db.Workspace{
				ItemType:     db.WorkspaceItemTypeIssue,
				Status:       "creating",
				WorktreePath: "/tmp/work",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, PRMonitorEligible(tt.ws))
		})
	}
}
