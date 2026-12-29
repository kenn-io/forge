package workspace

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

func TestProviderPortDirectories(t *testing.T) {
	root := gitfixture.ScratchDir(t)
	repo := workspaceRepoRef{Platform: "gitea", PlatformHost: "git.example.com:3000", Owner: "acme", Name: "widget"}
	ctx := gitclone.WithRepositoryIdentity(t.Context(), platform.RepositoryIdentity{Key: platform.RepositoryIDKey(42)})
	clones := gitclone.New(root, nil)
	t.Cleanup(clones.Wait)
	path, err := clones.ClonePathForContext(ctx, repo.Platform, repo.PlatformHost, repo.Owner, repo.Name)
	require.NoError(t, err)
	hostDir := repo.PlatformHost
	if runtime.GOOS == "windows" {
		hostDir = "git.example.com%3A3000"
	}
	assert.Equal(t, hostDir, filepath.Base(filepath.Dir(filepath.Dir(path))))
	gitfixture.Run(t, root, "init", "--bare", path)
	locations, err := clones.ClonesForContext(ctx, repo.Platform)
	require.NoError(t, err)
	require.Len(t, locations, 1)
	assert.Equal(t, repo.PlatformHost, locations[0].Host)

	mgr := &Manager{worktreeDir: root}
	for _, base := range []string{root, filepath.Join(root, "worker")} {
		mgr.executionWorker.Enabled = base != root
		mgr.executionWorker.WorktreeDir = base
		dir, err := mgr.workspaceRepoDir(ctx, repo)
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(base, repo.Platform, hostDir, repo.Owner, repo.Name), dir)
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}
}

func TestCreateAdHocGeneratesBranchWhenUnnamed(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	mgr := newWorkspaceTestManager(t, d, t.TempDir())

	ws, err := mgr.CreateAdHoc(
		t.Context(), "github", "github.com", "acme", "widget",
		CreateAdHocOptions{},
	)
	require.NoError(err)
	require.NotNil(ws)

	assert.Equal(db.WorkspaceItemTypeAdHoc, ws.ItemType)
	assert.Equal(0, ws.ItemNumber)
	assert.True(strings.HasPrefix(ws.GitHeadRef, "kenn-forge/work-"),
		"generated branch %q should carry the work prefix", ws.GitHeadRef)
	assert.Equal(ws.GitHeadRef, ws.WorkspaceBranch)
	assert.Equal(db.AdHocWorkspaceItemKey(ws.GitHeadRef), ws.ItemKey)
	assert.Contains(ws.WorktreePath, filepath.Join("acme", "widget"))
}

func TestCreateAdHocUsesRequestedBranch(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	mgr := newWorkspaceTestManager(t, d, t.TempDir())

	ws, err := mgr.CreateAdHoc(
		t.Context(), "github", "github.com", "acme", "widget",
		CreateAdHocOptions{BranchName: "  spike/rate-limits  "},
	)
	require.NoError(err)
	require.NotNil(ws)

	assert.Equal("spike/rate-limits", ws.GitHeadRef)
	assert.Equal("adhoc:spike/rate-limits", ws.ItemKey)
	assert.Contains(filepath.Base(ws.WorktreePath), "work-spike-rate-limits-")
}

func TestCreateAdHocRejectsChangedRepositoryIdentity(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	database := openTestDB(t)
	reposeed.GitHubRepo(t, database, "github.com", "acme", "widget")
	manager := newWorkspaceTestManager(t, database, t.TempDir())
	ws, err := manager.CreateAdHoc(t.Context(), "github", "github.com", "acme", "widget",
		CreateAdHocOptions{RepoKey: platform.RepositoryIDKey(2002), BranchName: "spike/stale-picker"})
	require.ErrorIs(err, db.ErrRepositoryIdentityChanged)
	require.Nil(ws)

	ws, err = manager.CreateAdHoc(t.Context(), "github", "github.com", "acme", "widget",
		CreateAdHocOptions{RepoKey: platform.RepositoryIDKey(reposeed.GitHubRepoID("acme", "widget")), BranchName: "spike/stale-picker"})
	require.NoError(err)
	require.Equal("spike/stale-picker", ws.GitHeadRef)
}

func TestCreateAdHocRejectsInvalidBranch(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	mgr := newWorkspaceTestManager(t, d, t.TempDir())

	_, err := mgr.CreateAdHoc(
		t.Context(), "github", "github.com", "acme", "widget",
		CreateAdHocOptions{BranchName: "bad branch..name"},
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid branch name")
}

func TestCreateAdHocRejectsUntrackedRepo(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	mgr := newWorkspaceTestManager(t, d, t.TempDir())

	_, err := mgr.CreateAdHoc(
		t.Context(), "github", "github.com", "acme", "widget",
		CreateAdHocOptions{BranchName: "spike/thing"},
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not tracked")
}

func TestCreateAdHocSameBranchTwiceIsDuplicate(t *testing.T) {
	t.Parallel()
	for _, revision := range []string{"", strings.Repeat("a", 40)} {
		t.Run(revision, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)

			d := openTestDB(t)
			reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
			mgr := newWorkspaceTestManager(t, d, t.TempDir())

			_, err := mgr.CreateAdHoc(
				t.Context(), "github", "github.com", "acme", "widget",
				CreateAdHocOptions{BranchName: "spike/thing", SourceRevision: revision},
			)
			require.NoError(err)

			_, err = mgr.CreateAdHoc(
				t.Context(), "github", "github.com", "acme", "widget",
				CreateAdHocOptions{BranchName: "spike/thing", SourceRevision: revision},
			)
			require.Error(err)
			require.ErrorIs(err, ErrWorkspaceDuplicate)
		})
	}
}

// Two ad-hoc workspaces whose branch names slugify identically must not share
// a worktree directory.
func TestCreateAdHocDistinctBranchesGetDistinctWorktrees(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	mgr := newWorkspaceTestManager(t, d, t.TempDir())

	first, err := mgr.CreateAdHoc(
		t.Context(), "github", "github.com", "acme", "widget",
		CreateAdHocOptions{BranchName: "spike/rate-limits"},
	)
	require.NoError(err)
	second, err := mgr.CreateAdHoc(
		t.Context(), "github", "github.com", "acme", "widget",
		CreateAdHocOptions{BranchName: "spike-rate-limits"},
	)
	require.NoError(err)

	assert.NotEqual(first.ItemKey, second.ItemKey)
	assert.NotEqual(first.WorktreePath, second.WorktreePath)
}

func TestCreateAdHocExistingLocalBranchIsUniquified(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)

	const branch = "spike/thing"
	localRepo, _, host := setupHTTPWorktreeBaseForWorkspaceGitTest(t, "feature/other")
	runWorkspaceTestGit(t, localRepo, "branch", branch)

	d := openTestDB(t)
	reposeed.GitHubRepo(t, d, host, "acme", "widget")
	mgr := newWorkspaceTestManager(t, d, t.TempDir())
	mgr.SetWorktreeBasePathResolver(staticBaseResolver(localRepo))

	ws, err := mgr.CreateAdHoc(
		t.Context(), "github", host, "acme", "widget",
		CreateAdHocOptions{BranchName: branch},
	)

	require.NoError(err)
	require.NotNil(ws)
	assert.Regexp(`^spike/thing-[0-9a-f]{4}$`, ws.GitHeadRef)
	assert.Equal(ws.GitHeadRef, ws.WorkspaceBranch)
	assert.Equal(db.AdHocWorkspaceItemKey(ws.GitHeadRef), ws.ItemKey)
}

func TestNextAvailableAdHocBranchNameAvoidsRefNamespaceConflicts(t *testing.T) {
	const workspaceID = "0011223344556677"
	firstHash := adHocBranchHash(workspaceID, 0)
	secondHash := adHocBranchHash(workspaceID, 1)
	tests := []struct {
		name      string
		existing  []string
		requested string
		want      string
		wantNext  int
	}{
		{
			name:      "descendant",
			existing:  []string{"docs/guide-refresh"},
			requested: "docs",
			want:      "docs-" + firstHash,
			wantNext:  1,
		},
		{
			name:      "hash collision",
			existing:  []string{"docs/guide-refresh", "docs-" + firstHash},
			requested: "docs",
			want:      "docs-" + secondHash,
			wantNext:  2,
		},
		{
			name:      "ancestor",
			existing:  []string{"docs"},
			requested: "docs/guide-refresh",
			want:      "docs-" + firstHash + "/guide-refresh",
			wantNext:  1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			localRepo := setupLocalWorktreeBaseForWorkspaceGitTest(t, "feature/other")
			for _, branch := range tt.existing {
				runWorkspaceTestGit(t, localRepo, "branch", branch)
			}

			mgr := newTestManager(t, openTestDB(t), t.TempDir())
			got, nextAttempt, err := mgr.nextAvailableAdHocBranchName(
				t.Context(), localRepo, tt.requested, workspaceID, 0,
			)

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantNext, nextAttempt)
		})
	}
}

func TestPersistAdHocWorkspaceRetriesReservedHashedBranch(t *testing.T) {
	t.Parallel()
	for _, revision := range []string{"", strings.Repeat("a", 40)} {
		t.Run(revision, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)

			const (
				workspaceID = "0011223344556677"
				requested   = "docs"
			)
			d := openTestDB(t)
			reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
			localRepo := setupLocalWorktreeBaseForWorkspaceGitTest(t, "feature/other")
			runWorkspaceTestGit(t, localRepo, "branch", "docs/guide-refresh")
			mgr := newWorkspaceTestManager(t, d, t.TempDir())

			firstBranch, nextAttempt, err := mgr.nextAvailableAdHocBranchName(
				t.Context(), localRepo, requested, workspaceID, 0,
			)
			require.NoError(err)
			require.NoError(d.InsertWorkspace(t.Context(), &Workspace{
				ID:              "reserved-workspace",
				Platform:        "github",
				PlatformHost:    "github.com",
				RepoOwner:       "acme",
				RepoName:        "widget",
				ItemType:        db.WorkspaceItemTypeAdHoc,
				ItemKey:         db.AdHocWorkspaceItemKey(firstBranch),
				GitHeadRef:      firstBranch,
				WorkspaceBranch: firstBranch,
				WorktreePath:    filepath.Join(t.TempDir(), "reserved-worktree"),
				TmuxSession:     "forge-reserved-workspace",
				TerminalBackend: "tmux",
				Status:          "creating",
			}))

			ws := &Workspace{
				ID:              workspaceID,
				Platform:        "github",
				PlatformHost:    "github.com",
				RepoOwner:       "acme",
				RepoName:        "widget",
				ItemType:        db.WorkspaceItemTypeAdHoc,
				TmuxSession:     "forge-" + workspaceID,
				TerminalBackend: "tmux",
				Status:          "creating",
			}
			repoDir, err := mgr.workspaceRepoDir(t.Context(), workspaceRepoRef{
				Platform: ws.Platform, PlatformHost: ws.PlatformHost,
				Owner: ws.RepoOwner, Name: ws.RepoName,
			})
			require.NoError(err)
			setAdHocWorkspaceIdentity(ws, repoDir, firstBranch, firstBranch)

			var spec *WorkspaceLaunchSpec
			if revision != "" {
				repo, err := mgr.workspaceRepo(t.Context(), "github", "github.com", "acme", "widget")
				require.NoError(err)
				spec = &WorkspaceLaunchSpec{
					Version: WorkspaceLaunchSpecVersion, SourceRevision: revision,
					Repository: WorkspaceLaunchRepository{Provider: "github", PlatformHost: "github.com", Key: repo.Key, Owner: "acme", Name: "widget", CloneURL: "https://github.com/acme/widget.git", DefaultBranch: "main"},
					ItemType:   ws.ItemType, ItemKey: ws.ItemKey, GitHeadRef: ws.GitHeadRef, IssuedAt: mgr.launchSpecNow(),
				}
			}
			require.NoError(mgr.persistAdHocWorkspace(
				t.Context(), ws, repoDir, localRepo, requested, nextAttempt, spec,
			))
			assert.NotEqual(firstBranch, ws.GitHeadRef)
			assert.Regexp(`^docs-[0-9a-f]{4}$`, ws.GitHeadRef)
			assert.Equal(ws.GitHeadRef, ws.WorkspaceBranch)
			assert.Equal(db.AdHocWorkspaceItemKey(ws.GitHeadRef), ws.ItemKey)

			stored, err := d.GetWorkspace(t.Context(), workspaceID)
			require.NoError(err)
			require.NotNil(stored)
			assert.Equal(ws.GitHeadRef, stored.GitHeadRef)
			if spec != nil {
				saved, err := d.GetWorkspaceLaunchSpec(t.Context(), ws.ID)
				require.NoError(err)
				require.NotNil(saved)
				assert.Equal(revision, saved.SourceRevision)
				assert.Equal(ws.ItemKey, saved.ItemKey)
			}
		})
	}
}

func TestCreateAdHocReuseExistingLocalBranch(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)

	const branch = "spike/thing"
	localRepo, _, host := setupHTTPWorktreeBaseForWorkspaceGitTest(t, "feature/other")
	runWorkspaceTestGit(t, localRepo, "branch", branch)

	d := openTestDB(t)
	reposeed.GitHubRepo(t, d, host, "acme", "widget")
	mgr := newWorkspaceTestManager(t, d, t.TempDir())
	mgr.SetWorktreeBasePathResolver(staticBaseResolver(localRepo))

	ws, err := mgr.CreateAdHoc(
		t.Context(), "github", host, "acme", "widget",
		CreateAdHocOptions{BranchName: branch, ReuseExistingBranch: true},
	)
	require.NoError(err)
	require.NotNil(ws)

	// An empty workspace branch means kenn-forge did not create the branch, so
	// rollback and delete leave the user's pre-existing branch alone.
	assert.Empty(ws.WorkspaceBranch)
	assert.Equal(branch, ws.GitHeadRef)
}

func TestSetupAdHocWorkspaceBranchesFromOriginHead(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	localRepo, _, platformHost := setupHTTPWorktreeBaseForWorkspaceGitTest(
		t, "feature/other",
	)
	reposeed.GitHubRepo(t, d, platformHost, "acme", "widget")

	tmuxScript, _ := writeRecorderScript(t)
	mgr := newWorkspaceTestManager(t, d, t.TempDir())
	mgr.SetTmuxCommand([]string{tmuxScript})
	mgr.SetWorktreeBasePathResolver(staticBaseResolver(localRepo))

	ws, err := mgr.CreateAdHoc(
		t.Context(), "github", platformHost, "acme", "widget",
		CreateAdHocOptions{BranchName: "spike/thing"},
	)
	require.NoError(err)
	require.NoError(mgr.Setup(t.Context(), ws))

	got, err := d.GetWorkspace(t.Context(), ws.ID)
	require.NoError(err)
	require.NotNil(got)
	assert.Equal("ready", got.Status)
	assert.Equal("spike/thing", got.WorkspaceBranch)

	head := strings.TrimSpace(string(runWorkspaceTestGit(
		t, got.WorktreePath, "rev-parse", "--abbrev-ref", "HEAD",
	)))
	assert.Equal("spike/thing", head)
	originHead := strings.TrimSpace(string(runWorkspaceTestGit(
		t, localRepo, "rev-parse", "refs/remotes/origin/HEAD",
	)))
	worktreeHead := strings.TrimSpace(string(runWorkspaceTestGit(
		t, got.WorktreePath, "rev-parse", "HEAD",
	)))
	assert.Equal(originHead, worktreeHead)
}

func TestPinnedAdHocWorkspaceUsesCapturedCommitAfterReload(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	localRepo, remote, host := setupHTTPWorktreeBaseForWorkspaceGitTest(t, "feature/other")
	reposeed.GitHubRepo(t, d, host, "acme", "widget")
	oldHead := strings.TrimSpace(string(runWorkspaceTestGit(t, localRepo, "rev-parse", "HEAD")))
	runWorkspaceTestGit(t, localRepo, "commit", "--allow-empty", "-m", "Advance main")
	runWorkspaceTestGit(t, localRepo, "push", remote, "HEAD:refs/heads/main")
	runWorkspaceTestGit(t, remote, "update-server-info")
	tmuxScript, _ := writeRecorderScript(t)
	mgr := newWorkspaceTestManager(t, d, t.TempDir())
	mgr.SetTmuxCommand([]string{tmuxScript})
	mgr.SetWorktreeBasePathResolver(staticBaseResolver(localRepo))
	ws, err := mgr.CreateAdHoc(t.Context(), "github", host, "acme", "widget", CreateAdHocOptions{BranchName: "review/captured", SourceRevision: oldHead})
	require.NoError(err)
	// Setup resumes from the database, not the creation request's in-memory fields.
	ws, err = d.GetWorkspace(t.Context(), ws.ID)
	require.NoError(err)
	require.NoError(mgr.Setup(t.Context(), ws))
	assert.Equal(oldHead, strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "rev-parse", "HEAD"))))
	assert.Empty(strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "status", "--porcelain"))))
	state, err := mgr.SourceState(t.Context(), ws.ID)
	require.NoError(err)
	assert.Equal(oldHead, state.RequestedRevision)
	assert.Equal(oldHead, state.Head)
	assert.True(state.Clean)
	require.NoError(os.WriteFile(filepath.Join(ws.WorktreePath, "base.txt"), []byte("changed"), 0o600))
	state, err = mgr.SourceState(t.Context(), ws.ID)
	require.NoError(err)
	assert.False(state.Clean)
	runWorkspaceTestGit(t, ws.WorktreePath, "restore", "base.txt")
	runWorkspaceTestGit(t, ws.WorktreePath, "-c", "protocol.file.allow=always", "submodule", "add", localRepo, "nested")
	runWorkspaceTestGit(t, ws.WorktreePath, "commit", "-am", "Add nested fixture")
	runWorkspaceTestGit(t, ws.WorktreePath, "config", "submodule.nested.ignore", "all")
	state, err = mgr.SourceState(t.Context(), ws.ID)
	require.NoError(err)
	assert.True(state.Clean)
	require.NoError(os.WriteFile(filepath.Join(ws.WorktreePath, "nested", "base.txt"), []byte("changed nested source"), 0o600))
	state, err = mgr.SourceState(t.Context(), ws.ID)
	require.NoError(err)
	assert.False(state.Clean, "ignored submodule changes still invalidate a reproducible checkout")
}

func TestSetupAdHocWorkspaceTracksMatchingRemoteOnlyAfterReuse(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)

	const branch = "spike/thing"
	d := openTestDB(t)
	localRepo, _, platformHost := setupHTTPWorktreeBaseForWorkspaceGitTest(t, branch)
	reposeed.GitHubRepo(t, d, platformHost, "acme", "widget")
	headSHA := strings.TrimSpace(string(runWorkspaceTestGit(
		t, localRepo, "rev-parse", "refs/remotes/origin/"+branch,
	)))
	tmuxScript, _ := writeRecorderScript(t)
	mgr := newWorkspaceTestManager(t, d, t.TempDir())
	mgr.SetTmuxCommand([]string{tmuxScript})
	mgr.SetWorktreeBasePathResolver(staticBaseResolver(localRepo))
	ws, err := mgr.CreateAdHoc(
		t.Context(), "github", platformHost, "acme", "widget",
		CreateAdHocOptions{BranchName: branch},
	)
	var conflict *WorkspaceBranchConflictError
	require.ErrorAs(err, &conflict)
	require.True(conflict.Remote)
	require.Nil(ws)
	ws, err = mgr.CreateAdHoc(t.Context(), "github", platformHost, "acme", "widget", CreateAdHocOptions{BranchName: branch, ReuseExistingBranch: true})
	require.NoError(err)
	require.Equal(branch, ws.GitHeadRef)
	require.Empty(ws.WorkspaceBranch)
	require.NoError(mgr.Setup(t.Context(), ws))

	assert.Equal(branch, strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "branch", "--show-current"))))
	assert.Equal(headSHA, strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "rev-parse", "HEAD"))))
	assert.Equal("refs/remotes/origin/"+branch, strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "for-each-ref", "--format=%(upstream)", "refs/heads/"+branch))))
}

func TestSetupAdHocWorkspaceUsesHashedBranchForPrefixConflict(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	localRepo, _, platformHost := setupHTTPWorktreeBaseForWorkspaceGitTest(
		t, "feature/other",
	)
	runWorkspaceTestGit(t, localRepo, "branch", "docs/guide-refresh")
	reposeed.GitHubRepo(t, d, platformHost, "acme", "widget")

	tmuxScript, _ := writeRecorderScript(t)
	mgr := newWorkspaceTestManager(t, d, t.TempDir())
	mgr.SetTmuxCommand([]string{tmuxScript})
	mgr.SetWorktreeBasePathResolver(staticBaseResolver(localRepo))

	ws, err := mgr.CreateAdHoc(
		t.Context(), "github", platformHost, "acme", "widget",
		CreateAdHocOptions{BranchName: "docs"},
	)
	require.NoError(err)
	require.NoError(mgr.Setup(t.Context(), ws))

	got, err := d.GetWorkspace(t.Context(), ws.ID)
	require.NoError(err)
	require.NotNil(got)
	assert.Equal("ready", got.Status)
	assert.Regexp(`^docs-[0-9a-f]{4}$`, got.GitHeadRef)
	assert.Equal(got.GitHeadRef, got.WorkspaceBranch)
	assert.Equal(db.AdHocWorkspaceItemKey(got.GitHeadRef), got.ItemKey)

	head := strings.TrimSpace(string(runWorkspaceTestGit(
		t, got.WorktreePath, "rev-parse", "--abbrev-ref", "HEAD",
	)))
	assert.Equal(got.GitHeadRef, head)
}

func TestSetupAdHocWorkspaceLateBranchConflictFailsWithoutChangingIdentity(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	localRepo, _, platformHost := setupHTTPWorktreeBaseForWorkspaceGitTest(
		t, "feature/other",
	)
	reposeed.GitHubRepo(t, d, platformHost, "acme", "widget")

	tmuxScript, _ := writeRecorderScript(t)
	mgr := newWorkspaceTestManager(t, d, t.TempDir())
	mgr.SetTmuxCommand([]string{tmuxScript})
	mgr.SetWorktreeBasePathResolver(staticBaseResolver(localRepo))

	ws, err := mgr.CreateAdHoc(
		t.Context(), "github", platformHost, "acme", "widget",
		CreateAdHocOptions{BranchName: "docs"},
	)
	require.NoError(err)
	runWorkspaceTestGit(t, localRepo, "branch", "docs")

	require.Error(mgr.Setup(t.Context(), ws))
	got, err := d.GetWorkspace(t.Context(), ws.ID)
	require.NoError(err)
	require.NotNil(got)
	assert.Equal("error", got.Status)
	assert.Equal("docs", got.GitHeadRef)
	assert.Equal("docs", got.WorkspaceBranch)
	assert.Equal(db.AdHocWorkspaceItemKey("docs"), got.ItemKey)
}

func TestAgentContextForAdHocWorkspace(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)

	summary := WorkspaceSummary{
		ID:              "ws-adhoc",
		Platform:        "github",
		PlatformHost:    "github.com",
		RepoOwner:       "acme",
		RepoName:        "widget",
		ItemType:        db.WorkspaceItemTypeAdHoc,
		GitHeadRef:      "spike/thing",
		WorkspaceBranch: "spike/thing",
	}

	rendered := RenderAgentContext(BuildAgentContext(summary))

	assert.Contains(rendered, "Source kind: "+AgentSourceKindAdHoc)
	assert.Contains(rendered, "Working branch: spike/thing")
	assert.Contains(rendered, "No linked pull request, issue, or task")
	assert.NotContains(rendered, "- PR:")
	assert.NotContains(rendered, "- Issue:")
}

func TestAgentContextForAdHocWorkspaceWithDetectedPR(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)

	prNumber := 41
	summary := WorkspaceSummary{
		ID:                  "ws-adhoc",
		Platform:            "github",
		PlatformHost:        "github.com",
		RepoOwner:           "acme",
		RepoName:            "widget",
		ItemType:            db.WorkspaceItemTypeAdHoc,
		GitHeadRef:          "spike/thing",
		WorkspaceBranch:     "spike/thing",
		AssociatedPRNumber:  &prNumber,
		AssociatedPRVisible: true,
	}

	rendered := RenderAgentContext(BuildAgentContext(summary))

	assert.Contains(rendered, "Associated PR: #41")
	assert.NotContains(rendered, "No linked pull request")
}

// Before setup materializes the worktree the workspace branch is the unknown
// sentinel, which must never leak into the generated context.
func TestAgentContextForAdHocWorkspaceBeforeSetup(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)

	summary := WorkspaceSummary{
		ID:              "ws-adhoc",
		Platform:        "github",
		PlatformHost:    "github.com",
		RepoOwner:       "acme",
		RepoName:        "widget",
		ItemType:        db.WorkspaceItemTypeAdHoc,
		GitHeadRef:      "spike/thing",
		WorkspaceBranch: workspaceBranchUnknown,
	}

	rendered := RenderAgentContext(BuildAgentContext(summary))

	assert.Contains(rendered, "Working branch: spike/thing")
	assert.NotContains(rendered, workspaceBranchUnknown)
}

// TestSetupFailsClosedWhenRouteReplacedMidSetup interleaves a route
// replacement between setup's initial collision check and its final
// persist, verifying the re-validation catches replacements that land
// while the clone and worktree work is in flight.
func TestSetupFailsClosedWhenRouteReplacedMidSetup(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	localRepo, _, platformHost := setupHTTPWorktreeBaseForWorkspaceGitTest(
		t, "feature/other",
	)
	reposeed.GitHubRepo(t, d, platformHost, "acme", "widget")

	tmuxScript, _ := writeRecorderScript(t)
	mgr := newWorkspaceTestManager(t, d, t.TempDir())
	mgr.SetTmuxCommand([]string{tmuxScript})
	mgr.SetWorktreeBasePathResolver(staticBaseResolver(localRepo))

	ws, err := mgr.CreateAdHoc(
		t.Context(), "github", platformHost, "acme", "widget",
		CreateAdHocOptions{BranchName: "spike/replaced"},
	)
	require.NoError(err)

	mgr.beforeSetupRouteRevalidation = func() {
		_, replaceErr := d.ObserveRepository(
			t.Context(), db.RepoIdentity{
				Platform:     "github",
				PlatformHost: platformHost,
				Key:          platform.RepositoryIDKey(1012),
				Owner:        "acme",
				Name:         "widget",
			},
		)
		require.NoError(replaceErr)
	}

	err = mgr.Setup(t.Context(), ws)
	require.ErrorIs(err, db.ErrRepositoryIdentityChanged)
	stored, getErr := d.GetWorkspace(t.Context(), ws.ID)
	require.NoError(getErr)
	require.NotNil(stored)
	assert.Equal("error", stored.Status)
}

func TestSetupUsesCurrentRepositoryAfterRouteReuse(t *testing.T) {
	t.Parallel()
	require := require.New(t)

	d := openTestDB(t)
	localRepo, _, platformHost := setupHTTPWorktreeBaseForWorkspaceGitTest(
		t, "feature/other",
	)
	_, err := d.ObserveRepository(t.Context(), db.RepoIdentity{
		Platform:     "github",
		PlatformHost: platformHost,
		Key:          platform.RepositoryIDKey(1020),
		Owner:        "acme",
		Name:         "widget",
	})
	require.NoError(err)
	current, err := d.ObserveRepository(t.Context(), db.RepoIdentity{
		Platform:     "github",
		PlatformHost: platformHost,
		Key:          platform.RepositoryIDKey(1013),
		Owner:        "acme",
		Name:         "widget",
	})
	require.NoError(err)
	require.NotNil(current)

	tmuxScript, _ := writeRecorderScript(t)
	mgr := newWorkspaceTestManager(t, d, t.TempDir())
	mgr.SetTmuxCommand([]string{tmuxScript})
	mgr.SetWorktreeBasePathResolver(staticBaseResolver(localRepo))

	ws, err := mgr.CreateAdHoc(
		t.Context(), "github", platformHost, "acme", "widget",
		CreateAdHocOptions{BranchName: "spike/current-repository"},
	)
	require.NoError(err)
	require.Equal(current.Repository.ID, ws.RepoID)

	require.NoError(mgr.Setup(t.Context(), ws))
	require.Equal("ready", ws.Status)
}

func TestPinnedAdHocWorkspaceRejectsSymbolicRevisionAndBranchReuse(t *testing.T) {
	t.Parallel()
	for _, opts := range []CreateAdHocOptions{{SourceRevision: "main"}, {SourceRevision: strings.Repeat("a", 40), ReuseExistingBranch: true}} {
		mgr := newWorkspaceTestManager(t, openTestDB(t), t.TempDir())
		_, err := mgr.CreateAdHoc(t.Context(), "github", "github.com", "acme", "widget", opts)
		require.ErrorContains(t, err, "full commit ID and a new branch")
	}
}

func TestProjectWorkspaceFromLocalRepository(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	local := gitfixture.ScratchDir(t)
	gitfixture.InitRepository(t, local)
	d := openTestDB(t)
	project, err := d.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Example", LocalPath: local, DefaultBranch: "main"})
	require.NoError(err)
	manager := newTestManager(t, d, t.TempDir())
	tmux, _ := writeRecorderScript(t)
	manager.SetTmuxCommand([]string{tmux})
	ws, err := manager.CreateAdHocFromProject(t.Context(), project, CreateAdHocOptions{BranchName: "feature/test"})
	require.NoError(err)
	require.NoError(manager.Setup(t.Context(), ws))
	stored, err := d.GetWorkspace(t.Context(), ws.ID)
	require.NoError(err)
	require.Equal(project.ID, stored.ProjectID)
	require.Empty(stored.Platform)
	require.Empty(stored.PlatformHost)
	require.Empty(stored.RepoOwner)
	summary, err := manager.GetSummary(t.Context(), ws.ID)
	require.NoError(err)
	require.Equal(project.ID, summary.ProjectID)
	require.Equal("Example", summary.RepoName)
	all, err := d.ListWorkspaces(t.Context())
	require.NoError(err)
	require.Equal("Example", all[0].RepoName)
	require.Equal("ready", stored.Status)
	require.Equal(strings.TrimSpace(string(runWorkspaceTestGit(t, local, "rev-parse", "main"))), strings.TrimSpace(string(runWorkspaceTestGit(t, stored.WorktreePath, "rev-parse", "HEAD"))))
	require.False(PRMonitorEligible(stored))
	require.NoError(manager.WarmWorktrees(t.Context()))
	require.NoError(manager.Setup(t.Context(), stored))
	require.ErrorIs(d.DeleteProject(t.Context(), project.ID), db.ErrProjectHasWorkspaces)
	require.NoError(os.WriteFile(filepath.Join(stored.WorktreePath, "tracked.txt"), []byte("modified"), 0o644))
	dirty, err := manager.Delete(t.Context(), ws.ID, false, nil)
	require.NoError(err)
	require.NotEmpty(dirty)
	runWorkspaceTestGit(t, stored.WorktreePath, "checkout", "--", "tracked.txt")
	dirty, err = manager.Delete(t.Context(), ws.ID, false, nil)
	require.NoError(err)
	require.Empty(dirty)
	_, err = os.Stat(local)
	require.NoError(err)
	require.NoError(d.DeleteProject(t.Context(), project.ID))
}

func TestProjectWorkspaceBranchIdentityIsScopedToProject(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	database := openTestDB(t)
	first := gitfixture.ScratchDir(t)
	second := gitfixture.ScratchDir(t)
	gitfixture.InitRepository(t, first)
	gitfixture.InitRepository(t, second)
	p1, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "site", LocalPath: first})
	require.NoError(err)
	p2, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "site", LocalPath: second})
	require.NoError(err)
	manager := newTestManager(t, database, t.TempDir())
	_, err = manager.CreateAdHocFromProject(t.Context(), p1, CreateAdHocOptions{BranchName: "feature/shared"})
	require.NoError(err)
	_, err = manager.CreateAdHocFromProject(t.Context(), p1, CreateAdHocOptions{BranchName: "feature/shared"})
	require.ErrorIs(err, ErrWorkspaceDuplicate)
	_, err = manager.CreateAdHocFromProject(t.Context(), p2, CreateAdHocOptions{BranchName: "feature/shared"})
	require.NoError(err)
}

func TestProjectWorkspaceStartsFromCheckoutHead(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	local := gitfixture.ScratchDir(t)
	gitfixture.InitRepository(t, local)
	runWorkspaceTestGit(t, local, "update-ref", "refs/remotes/origin/release/stable", "HEAD")
	runWorkspaceTestGit(t, local, "checkout", "-b", "other")
	runWorkspaceTestGit(t, local, "branch", "-D", "main")
	runWorkspaceTestGit(t, local, "commit", "--allow-empty", "-m", "checkout commit")
	database := openTestDB(t)
	project, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "example", LocalPath: local, DefaultBranch: "release/stable"})
	require.NoError(err)
	manager := newTestManager(t, database, t.TempDir())
	tmux, _ := writeRecorderScript(t)
	manager.SetTmuxCommand([]string{tmux})
	ws, err := manager.CreateAdHocFromProject(t.Context(), project, CreateAdHocOptions{BranchName: "feature/test"})
	require.NoError(err)
	require.NoError(manager.Setup(t.Context(), ws))
	require.Equal(strings.TrimSpace(string(runWorkspaceTestGit(t, local, "rev-parse", "HEAD"))), strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "rev-parse", "HEAD"))))
}

func TestAdHocForTakenBranchFindsALaterSuffix(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := openTestDB(t)
	reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	mgr := newWorkspaceTestManager(t, d, t.TempDir())
	ws, err := mgr.CreateAdHoc(t.Context(), "github", "github.com", "acme", "widget", CreateAdHocOptions{BranchName: "topic"})
	require.NoError(err)
	// The first suffix was taken as well.
	_, err = d.WriteDB().ExecContext(t.Context(), `UPDATE forge_workspaces SET item_key = ? WHERE id = ?`,
		db.AdHocWorkspaceItemKey("topic-"+adHocBranchHash(ws.ID, 1)), ws.ID)
	require.NoError(err)

	found, err := mgr.AdHocForTakenBranch(t.Context(), "", ws.RepoID, db.AdHocWorkspaceItemKey("topic"))

	require.NoError(err)
	require.NotNil(found)
	require.Equal(ws.ID, found.ID)
}

func TestAdHocSetupRefusesBranchPushedAfterCreation(t *testing.T) {
	t.Parallel()
	repo, remote, host := setupHTTPWorktreeBaseForWorkspaceGitTest(t, "other")
	d := openTestDB(t)
	reposeed.GitHubRepo(t, d, host, "acme", "widget")
	mgr := newWorkspaceTestManager(t, d, t.TempDir())
	mgr.SetWorktreeBasePathResolver(staticBaseResolver(repo))
	script, _ := writeRecorderScript(t)
	mgr.SetTmuxCommand([]string{script})
	ws, err := mgr.CreateAdHoc(t.Context(), "github", host, "acme", "widget", CreateAdHocOptions{BranchName: "topic/work"})
	require.NoError(t, err)

	runWorkspaceTestGit(t, remote, "branch", "topic/work", "main")
	runWorkspaceTestGit(t, remote, "update-server-info")
	require.ErrorContains(t, mgr.Setup(t.Context(), ws), `branch "topic/work" already exists on origin`)
	require.NoDirExists(t, ws.WorktreePath)
}

func TestCreateAdHocReusePushedBranch(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"checked out", "blocked", "ahead"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			const branch = "topic/work"
			d := openTestDB(t)
			repo, _, host := setupHTTPWorktreeBaseForWorkspaceGitTest(t, branch)
			reposeed.GitHubRepo(t, d, host, "acme", "widget")
			mgr := newWorkspaceTestManager(t, d, t.TempDir())
			mgr.SetWorktreeBasePathResolver(staticBaseResolver(repo))
			if state == "blocked" {
				runWorkspaceTestGit(t, repo, "branch", "topic")
			} else {
				runWorkspaceTestGit(t, repo, "switch", "-c", branch)
				if state == "ahead" {
					runWorkspaceTestGit(t, repo, "commit", "--allow-empty", "-m", "local work")
					runWorkspaceTestGit(t, repo, "switch", "main")
				}
			}
			ws, err := mgr.CreateAdHoc(t.Context(), "github", host, "acme", "widget", CreateAdHocOptions{BranchName: branch, ReuseExistingBranch: true})
			if state != "ahead" {
				var conflict *WorkspaceBranchConflictError
				require.ErrorAs(t, err, &conflict)
				require.False(t, conflict.Remote)
				return
			}
			require.NoError(t, err)
			head := gitfixture.SHA(t, repo, branch)
			script, _ := writeRecorderScript(t)
			mgr.SetTmuxCommand([]string{script})
			require.NoError(t, mgr.Setup(t.Context(), ws))
			require.Equal(t, head, gitfixture.SHA(t, ws.WorktreePath, "HEAD"))
		})
	}
}

func TestCreateAdHocReusePushedKataBranch(t *testing.T) {
	t.Parallel()
	meta := db.WorkspaceKataMetadata{DaemonID: "daemon-a", ProjectUID: "project-a", IssueUID: "task-a", ShortID: "task-1", Title: "Fix widget"}
	branch := kataWorkspaceBranch(kataTaskBranchID(meta), meta.Title)
	repo, remote, host := setupHTTPWorktreeBaseForWorkspaceGitTest(t, branch)
	d := openTestDB(t)
	reposeed.GitHubRepo(t, d, host, "acme", "widget")
	mgr := newWorkspaceTestManager(t, d, t.TempDir())
	mgr.SetWorktreeBasePathResolver(staticBaseResolver(repo))
	script, _ := writeRecorderScript(t)
	mgr.SetTmuxCommand([]string{script})
	task, err := mgr.CreateKataTask(t.Context(), "github", host, "acme", "widget", meta)
	require.NoError(t, err)
	err = mgr.Setup(t.Context(), task)
	require.ErrorContains(t, err, branch)
	require.NotContains(t, err.Error(), "New workspace")

	opts := CreateAdHocOptions{BranchName: task.GitHeadRef}
	_, err = mgr.CreateAdHoc(t.Context(), "github", host, "acme", "widget", opts)
	var conflict *WorkspaceBranchConflictError
	require.ErrorAs(t, err, &conflict)
	require.True(t, conflict.Remote)
	opts.ReuseExistingBranch = true
	ws, err := mgr.CreateAdHoc(t.Context(), "github", host, "acme", "widget", opts)
	require.NoError(t, err)
	require.NoError(t, mgr.Setup(t.Context(), ws))
	require.Equal(t, gitfixture.SHA(t, remote, "refs/heads/"+branch), gitfixture.SHA(t, ws.WorktreePath, "HEAD"))
}
