package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/platform"
	kataclient "go.kenn.io/kata/pkg/client"
)

func TestCreateAdHocGeneratesBranchWhenUnnamed(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	seedRepo(t, d, "github.com", "acme", "widget")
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
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	seedRepo(t, d, "github.com", "acme", "widget")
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
	require := require.New(t)
	database := openTestDB(t)
	seedRepo(t, database, "github.com", "acme", "widget")
	manager := newWorkspaceTestManager(t, database, t.TempDir())
	ws, err := manager.CreateAdHoc(t.Context(), "github", "github.com", "acme", "widget",
		CreateAdHocOptions{RepoKey: platform.RepositoryIDKey(2002), BranchName: "spike/stale-picker"})
	require.ErrorIs(err, db.ErrRepositoryIdentityChanged)
	require.Nil(ws)

	ws, err = manager.CreateAdHoc(t.Context(), "github", "github.com", "acme", "widget",
		CreateAdHocOptions{RepoKey: platform.RepositoryIDKey(testRepoID("acme", "widget")), BranchName: "spike/stale-picker"})
	require.NoError(err)
	require.Equal("spike/stale-picker", ws.GitHeadRef)
}

func TestCreateAdHocRejectsInvalidBranch(t *testing.T) {
	d := openTestDB(t)
	seedRepo(t, d, "github.com", "acme", "widget")
	mgr := newWorkspaceTestManager(t, d, t.TempDir())

	_, err := mgr.CreateAdHoc(
		t.Context(), "github", "github.com", "acme", "widget",
		CreateAdHocOptions{BranchName: "bad branch..name"},
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid branch name")
}

func TestCreateAdHocRejectsUntrackedRepo(t *testing.T) {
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
	for _, revision := range []string{"", strings.Repeat("a", 40)} {
		t.Run(revision, func(t *testing.T) {
			require := require.New(t)

			d := openTestDB(t)
			seedRepo(t, d, "github.com", "acme", "widget")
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
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	seedRepo(t, d, "github.com", "acme", "widget")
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
	assert := assert.New(t)
	require := require.New(t)

	const branch = "spike/thing"
	localRepo := setupLocalWorktreeBaseForWorkspaceGitTest(t, "feature/other")
	runWorkspaceTestGit(t, localRepo, "branch", branch)

	d := openTestDB(t)
	seedRepo(t, d, "github.com", "acme", "widget")
	mgr := newWorkspaceTestManager(t, d, t.TempDir())
	mgr.SetWorktreeBasePathResolver(staticBaseResolver(localRepo))

	ws, err := mgr.CreateAdHoc(
		t.Context(), "github", "github.com", "acme", "widget",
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
	for _, revision := range []string{"", strings.Repeat("a", 40)} {
		t.Run(revision, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)

			const (
				workspaceID = "0011223344556677"
				requested   = "docs"
			)
			d := openTestDB(t)
			seedRepo(t, d, "github.com", "acme", "widget")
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
	assert := assert.New(t)
	require := require.New(t)

	const branch = "spike/thing"
	localRepo := setupLocalWorktreeBaseForWorkspaceGitTest(t, "feature/other")
	runWorkspaceTestGit(t, localRepo, "branch", branch)

	d := openTestDB(t)
	seedRepo(t, d, "github.com", "acme", "widget")
	mgr := newWorkspaceTestManager(t, d, t.TempDir())
	mgr.SetWorktreeBasePathResolver(staticBaseResolver(localRepo))

	ws, err := mgr.CreateAdHoc(
		t.Context(), "github", "github.com", "acme", "widget",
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
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	localRepo, _, platformHost := setupHTTPWorktreeBaseForWorkspaceGitTest(
		t, "feature/other",
	)
	seedRepo(t, d, platformHost, "acme", "widget")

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
	assert := assert.New(t)
	require := require.New(t)
	d := openTestDB(t)
	localRepo, remote, host := setupHTTPWorktreeBaseForWorkspaceGitTest(t, "feature/other")
	seedRepo(t, d, host, "acme", "widget")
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

func TestSetupAdHocWorkspaceLeavesMatchingRemoteUntracked(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	const branch = "spike/thing"
	d := openTestDB(t)
	localRepo, _, platformHost := setupHTTPWorktreeBaseForWorkspaceGitTest(t, branch)
	seedRepo(t, d, platformHost, "acme", "widget")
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
	require.NoError(err)
	require.Equal(branch, ws.GitHeadRef)
	require.Equal(branch, ws.WorkspaceBranch)
	require.NoError(mgr.Setup(t.Context(), ws))

	assert.Equal(branch, strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "branch", "--show-current"))))
	assert.Equal(headSHA, strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "rev-parse", "HEAD"))))
	assert.Empty(strings.TrimSpace(string(runWorkspaceTestGit(t, ws.WorktreePath, "for-each-ref", "--format=%(upstream)", "refs/heads/"+branch))))
}

func TestSetupAdHocWorkspaceUsesHashedBranchForPrefixConflict(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	localRepo, _, platformHost := setupHTTPWorktreeBaseForWorkspaceGitTest(
		t, "feature/other",
	)
	runWorkspaceTestGit(t, localRepo, "branch", "docs/guide-refresh")
	seedRepo(t, d, platformHost, "acme", "widget")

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
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	localRepo, _, platformHost := setupHTTPWorktreeBaseForWorkspaceGitTest(
		t, "feature/other",
	)
	seedRepo(t, d, platformHost, "acme", "widget")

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
	assert := assert.New(t)
	require := require.New(t)

	d := openTestDB(t)
	localRepo, _, platformHost := setupHTTPWorktreeBaseForWorkspaceGitTest(
		t, "feature/other",
	)
	seedRepo(t, d, platformHost, "acme", "widget")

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
	for _, opts := range []CreateAdHocOptions{{SourceRevision: "main"}, {SourceRevision: strings.Repeat("a", 40), ReuseExistingBranch: true}} {
		mgr := newWorkspaceTestManager(t, openTestDB(t), t.TempDir())
		_, err := mgr.CreateAdHoc(t.Context(), "github", "github.com", "acme", "widget", opts)
		require.ErrorContains(t, err, "full commit ID and a new branch")
	}
}

func TestProjectWorkspaceFromLocalRepository(t *testing.T) {
	require := require.New(t)
	local := gitfixture.ScratchDir(t)
	initFingerprintRepo(t, local)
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
	require.False(workspacePRMonitorEligible(stored))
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

func TestKataLocalWorkspaceBindingSetup(t *testing.T) {
	t.Setenv("KATA_HOME", t.TempDir())
	const selected = "version = 1\n[project]\nname = \"Widget\"\n"
	const other = "version = 1\n[project]\nname = \"Other\"\n"
	for _, tc := range []struct {
		name           string
		committed      bool
		afterSelection string
		remove         bool
		wantError      bool
	}{
		{name: "untracked"},
		{name: "modified", committed: true},
		{name: "changed after selection", committed: true, afterSelection: other, wantError: true},
		{name: "case changed after selection", afterSelection: "version = 1\n[project]\nname = \"widget\"\n", wantError: true},
		{name: "identifier changed after selection", afterSelection: "version = 1\n[project]\nuid = \"other\"\nname = \"Widget\"\n", wantError: true},
		{name: "invalid after selection", afterSelection: "version = 2\n[project]\nname = \"Widget\"\n", wantError: true},
		{name: "removed after selection", committed: true, remove: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := gitfixture.ScratchDir(t)
			initFingerprintRepo(t, local)
			binding := filepath.Join(local, ".kata.toml")
			if tc.committed {
				require.NoError(t, os.WriteFile(binding, []byte(other), 0o644))
				runWorkspaceTestGit(t, local, "add", ".kata.toml")
				runWorkspaceTestGit(t, local, "commit", "-m", "binding")
			}
			require.NoError(t, os.WriteFile(binding, []byte(selected), 0o644))
			database := openTestDB(t)
			project, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Widget", LocalPath: local, DefaultBranch: "main"})
			require.NoError(t, err)
			manager := newTestManager(t, database, t.TempDir())
			tmux, _ := writeRecorderScript(t)
			manager.SetTmuxCommand([]string{tmux})
			ws, err := manager.CreateKataTaskFromProject(t.Context(), project, db.WorkspaceKataMetadata{DaemonID: "desktop", ProjectUID: "project-widget", ProjectName: "Widget", IssueUID: "issue-widget", ShortID: "widget-1", Title: "Fix"})
			require.NoError(t, err)
			if tc.remove {
				require.NoError(t, os.Remove(binding))
			} else if tc.afterSelection != "" {
				require.NoError(t, os.WriteFile(binding, []byte(tc.afterSelection), 0o644))
			}
			err = manager.Setup(t.Context(), ws)
			if tc.wantError {
				require.ErrorContains(t, err, "copy Kata project binding from "+local)
				_, statErr := os.Stat(ws.WorktreePath)
				require.True(t, os.IsNotExist(statErr))
				stored, err := database.GetWorkspace(t.Context(), ws.ID)
				require.NoError(t, err)
				require.Equal(t, "error", stored.Status)
				return
			}
			require.NoError(t, err)
			actual, err := os.ReadFile(filepath.Join(ws.WorktreePath, ".kata.toml"))
			require.NoError(t, err)
			require.Equal(t, selected, string(actual))
			require.NoError(t, os.WriteFile(filepath.Join(ws.WorktreePath, ".kata.toml"), []byte("user edit"), 0o644))
			require.NoError(t, os.WriteFile(binding, []byte(other), 0o644))
			require.NoError(t, manager.Setup(t.Context(), ws))
			actual, err = os.ReadFile(filepath.Join(ws.WorktreePath, ".kata.toml"))
			require.NoError(t, err)
			require.Equal(t, "user edit", string(actual))
		})
	}
}

func TestKataLocalWorkspaceSelectedDaemon(t *testing.T) {
	const catalog = "[[daemon]]\nname = \"local\"\nlocal = true\n\n[[daemon]]\nname = \"team\"\nurl = \"https://team.example.com\"\n"
	const sourceLocal = "version = 1\n[project]\nname = \"Other\"\n[server]\nurl = \"https://other.example.com\"\n"
	tokenFile := filepath.Join(t.TempDir(), "team.token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("team-secret\n"), 0o600))
	for _, tc := range []struct {
		name, config, daemon                        string
		sourceLocal, tracked, wantError, wantRemote bool
		wantPin                                     string
	}{
		{name: "remote ignores source overrides", config: catalog, daemon: "team", sourceLocal: true, wantPin: "team", wantRemote: true},
		{name: "remote with token file", config: strings.Replace(catalog, "url = \"https://team.example.com\"\n", "url = \"https://team.example.com\"\ntoken_file = \""+tokenFile+"\"\n", 1), daemon: "team", wantPin: "team", wantRemote: true},
		{name: "local without catalog", daemon: "local"},
		{name: "local default", config: "active_daemon = \"local\"\n" + catalog, daemon: "local", wantPin: "local"},
		{name: "local with no default", config: catalog, daemon: "local", wantPin: "local"},
		{name: "local with remote default", config: "active_daemon = \"team\"\n" + catalog, daemon: "local", wantPin: "local"},
		{name: "tracked local config", config: catalog, daemon: "team", sourceLocal: true, tracked: true, wantError: true},
		{name: "unknown daemon", config: catalog, daemon: "missing", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("KATA_HOME", home)
			t.Setenv("KATA_SERVER", "")
			if tc.config != "" {
				require.NoError(t, os.WriteFile(filepath.Join(home, "config.toml"), []byte(tc.config), 0o600))
			}
			local := gitfixture.ScratchDir(t)
			initFingerprintRepo(t, local)
			if tc.sourceLocal {
				require.NoError(t, os.WriteFile(filepath.Join(local, ".kata.local.toml"), []byte(sourceLocal), 0o644))
				if tc.tracked {
					runWorkspaceTestGit(t, local, "add", ".kata.local.toml")
					runWorkspaceTestGit(t, local, "commit", "-m", "tracked local config")
				}
			}
			require.NoError(t, os.WriteFile(filepath.Join(local, ".kata.toml"), []byte("version = 1\n[project]\nname = \"Widget\"\n"), 0o644))
			database := openTestDB(t)
			project, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Widget", LocalPath: local, DefaultBranch: "main"})
			require.NoError(t, err)
			manager := newTestManager(t, database, t.TempDir())
			tmux, _ := writeRecorderScript(t)
			manager.SetTmuxCommand([]string{tmux})
			ws, err := manager.CreateKataTaskFromProject(t.Context(), project, db.WorkspaceKataMetadata{DaemonID: tc.daemon, ProjectUID: "project-widget", ProjectName: "Widget", IssueUID: "issue-widget", ShortID: "widget-1", Title: "Fix"})
			require.NoError(t, err)
			err = manager.Setup(t.Context(), ws)
			if tc.wantError {
				require.Error(t, err)
				if !tc.tracked {
					require.ErrorContains(t, err, "daemon")
				}
				_, statErr := os.Stat(ws.WorktreePath)
				require.True(t, os.IsNotExist(statErr))
				require.Empty(t, strings.TrimSpace(string(runWorkspaceTestGit(t, local, "branch", "--list", ws.WorkspaceBranch))))
			} else {
				require.NoError(t, err)
				path := filepath.Join(ws.WorktreePath, ".kata.local.toml")
				data, readErr := os.ReadFile(path)
				if tc.wantPin != "" {
					require.NoError(t, readErr)
					var got map[string]any
					_, err := toml.Decode(string(data), &got)
					require.NoError(t, err)
					require.Equal(t, map[string]any{"version": int64(1), "server": map[string]any{"daemon": tc.wantPin}}, got)
					if tc.wantRemote {
						client, err := kataclient.Discover(t.Context(), kataclient.DiscoverOptions{Workspace: ws.WorktreePath})
						require.NoError(t, err)
						discovered, ok := client.Discovered()
						require.True(t, ok)
						require.True(t, discovered.Remote)
					}
				} else {
					require.True(t, os.IsNotExist(readErr))
				}
			}
			if tc.sourceLocal {
				data, err := os.ReadFile(filepath.Join(local, ".kata.local.toml"))
				require.NoError(t, err)
				require.Equal(t, sourceLocal, string(data))
			}
		})
	}
}

func TestGeneratedKataBindingsDoNotDirtyWorkspace(t *testing.T) {
	for _, kind := range []string{"local", "provider"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("KATA_HOME", home)
			t.Setenv("KATA_SERVER", "")
			require.NoError(t, os.WriteFile(filepath.Join(home, "config.toml"), []byte("[[daemon]]\nname = \"work\"\nurl = \"https://work.example.com\"\n"), 0o600))
			database := openTestDB(t)
			manager := newTestManager(t, database, t.TempDir())
			tmux, _ := writeRecorderScript(t)
			manager.SetTmuxCommand([]string{tmux})
			metadata := db.WorkspaceKataMetadata{DaemonID: "work", ProjectUID: "project-widget", ProjectName: "Widget", IssueUID: "issue-widget", ShortID: "widget-1", Title: "Fix"}
			var ws *Workspace
			var source string
			var err error
			if kind == "local" {
				source = gitfixture.ScratchDir(t)
				initFingerprintRepo(t, source)
				require.NoError(t, os.WriteFile(filepath.Join(source, ".kata.toml"), []byte("version = 1\n[project]\nname = \"Widget\"\n"), 0o644))
				var project *db.Project
				project, err = database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Widget", LocalPath: source, DefaultBranch: "main"})
				require.NoError(t, err)
				ws, err = manager.CreateKataTaskFromProject(t.Context(), project, metadata)
			} else {
				var host string
				source, _, host = setupHTTPWorktreeBaseForWorkspaceGitTest(t, "feature/base")
				seedRepo(t, database, host, "acme", "widget")
				manager.SetWorktreeBasePathResolver(staticBaseResolver(source))
				ws, err = manager.CreateKataTask(t.Context(), "github", host, "acme", "widget", metadata)
			}
			require.NoError(t, err)
			before := runWorkspaceTestGit(t, source, "status", "--porcelain")
			require.NoError(t, manager.Setup(t.Context(), ws))
			assert.FileExists(t, filepath.Join(ws.WorktreePath, ".kata.local.toml"))
			if kind == "local" {
				assert.FileExists(t, filepath.Join(ws.WorktreePath, ".kata.toml"))
			}
			dirty, err := dirtyFiles(t.Context(), ws.WorktreePath, source)
			require.NoError(t, err)
			assert.Empty(t, dirty, "generated bindings must not block workspace actions")
			if kind == "local" {
				path := filepath.Join(ws.WorktreePath, ".kata.toml")
				binding, err := os.ReadFile(path)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(path, append(binding, []byte("# user edit\n")...), 0o644))
				dirty, err := dirtyFiles(t.Context(), ws.WorktreePath, source)
				require.NoError(t, err)
				assert.Contains(t, dirty, ".kata.toml", "changes to the binding must remain visible")
				require.NoError(t, os.WriteFile(path, binding, 0o644))
			}
			require.NoError(t, os.WriteFile(filepath.Join(ws.WorktreePath, "notes.txt"), []byte("user work"), 0o644))
			dirty, err = dirtyFiles(t.Context(), ws.WorktreePath, source)
			require.NoError(t, err)
			assert.Contains(t, dirty, "notes.txt")
			require.NoError(t, os.Remove(filepath.Join(ws.WorktreePath, "notes.txt")))
			dirty, err = manager.Delete(t.Context(), ws.ID, false, nil)
			require.NoError(t, err)
			assert.Empty(t, dirty, "an untouched workspace must be removable without force")
			assert.Equal(t, before, runWorkspaceTestGit(t, source, "status", "--porcelain"))
		})
	}
}

func TestKataWorkspaceFromLinkedCheckoutUsesItsOwnBinding(t *testing.T) {
	for _, tc := range []struct {
		name, primaryBinding string
	}{
		{name: "primary has no binding"},
		{name: "primary has another binding", primaryBinding: "version = 1\n[project]\nname = \"Other\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KATA_HOME", t.TempDir())
			t.Setenv("KATA_SERVER", "")
			primary := gitfixture.ScratchDir(t)
			initFingerprintRepo(t, primary)
			linked := filepath.Join(t.TempDir(), "linked")
			runWorkspaceTestGit(t, primary, "worktree", "add", "-b", "linked", linked, "HEAD")
			if tc.primaryBinding != "" {
				require.NoError(t, os.WriteFile(filepath.Join(primary, ".kata.toml"), []byte(tc.primaryBinding), 0o644))
			}
			const binding = "version = 1\n[project]\nname = \"Widget\"\n"
			require.NoError(t, os.WriteFile(filepath.Join(linked, ".kata.toml"), []byte(binding), 0o644))
			database := openTestDB(t)
			project, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Widget", LocalPath: linked, DefaultBranch: "main"})
			require.NoError(t, err)
			manager := newTestManager(t, database, t.TempDir())
			tmux, _ := writeRecorderScript(t)
			manager.SetTmuxCommand([]string{tmux})
			ws, err := manager.CreateKataTaskFromProject(t.Context(), project, db.WorkspaceKataMetadata{DaemonID: "local", ProjectUID: "project-widget", ProjectName: "Widget", IssueUID: "issue-widget", ShortID: "widget-1", Title: "Fix"})
			require.NoError(t, err)
			require.NoError(t, manager.Setup(t.Context(), ws))
			copied := filepath.Join(ws.WorktreePath, ".kata.toml")
			contents, err := os.ReadFile(copied)
			require.NoError(t, err)
			require.Equal(t, binding, string(contents))
			err = manager.PullWorktreeBranch(t.Context(), ws.ID, "", "", "", "", "")
			require.ErrorIs(t, err, ErrWorktreeNoUpstream, "the generated binding must not block branch sync")
			require.NoError(t, os.WriteFile(copied, []byte(binding+"# user change\n"), 0o644))
			err = manager.PullWorktreeBranch(t.Context(), ws.ID, "", "", "", "", "")
			require.ErrorIs(t, err, ErrWorktreeDirty, "edits to the copied binding must remain visible")
			dirty, err := manager.Delete(t.Context(), ws.ID, false, nil)
			require.NoError(t, err)
			assert.Contains(t, dirty, ".kata.toml")
			require.NoError(t, os.WriteFile(copied, []byte(binding), 0o644))
			dirty, err = manager.Delete(t.Context(), ws.ID, false, nil)
			require.NoError(t, err)
			assert.Empty(t, dirty, "an unchanged copy must not block deletion")
			contents, err = os.ReadFile(filepath.Join(linked, ".kata.toml"))
			require.NoError(t, err)
			assert.Equal(t, binding, string(contents))
		})
	}
}

func TestProjectWorkspaceBranchIdentityIsScopedToProject(t *testing.T) {
	require := require.New(t)
	database := openTestDB(t)
	first := gitfixture.ScratchDir(t)
	second := gitfixture.ScratchDir(t)
	initFingerprintRepo(t, first)
	initFingerprintRepo(t, second)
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
	require := require.New(t)
	local := gitfixture.ScratchDir(t)
	initFingerprintRepo(t, local)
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
