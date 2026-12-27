package workspace

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
)

func TestExecutionWorkerLocalProjectPreservesCredentials(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	local := gitfixture.ScratchDir(t)
	gitfixture.InitRepository(t, local)
	runWorkspaceTestGit(t, local, "config", "credential.helper", "!f() { echo username=example; echo password=secret; }; f")
	database := openTestDB(t)
	project, err := database.CreateProject(t.Context(), db.CreateProjectInput{DisplayName: "Example", LocalPath: local, DefaultBranch: "main"})
	require.NoError(err)
	manager := newTestManager(t, database, t.TempDir())
	tmux, _ := writeRecorderScript(t)
	manager.SetTmuxCommand([]string{tmux})
	manager.SetExecutionWorker(config.ExecutionWorker{Enabled: true, CommitName: "Worker", CommitEmail: "worker@example.com"}, "/opt/example/bin/forge")
	ws, err := manager.CreateAdHocFromProject(t.Context(), project, CreateAdHocOptions{BranchName: "feature/test"})
	require.NoError(err)
	require.NoError(manager.Setup(t.Context(), ws))
	checkCredentials := func(dir string) {
		out, stderr, err := gitsafe.Runner().Run(t.Context(), dir, strings.NewReader("protocol=https\nhost=gitlab.example.com\n\n"), "credential", "fill")
		require.NoError(err, "%s", stderr)
		require.Contains(string(out), "password=secret")
	}
	checkCredentials(local)
	checkCredentials(ws.WorktreePath)
	require.NoError(manager.ValidateExecutionIdentity(t.Context(), ws.ID, ws.WorktreePath))
	require.Equal("Worker\n", string(runWorkspaceTestGit(t, ws.WorktreePath, "config", "user.name")))
	runWorkspaceTestGit(t, ws.WorktreePath, "config", "user.email", "wrong@example.com")
	require.ErrorIs(manager.ValidateExecutionIdentity(t.Context(), ws.ID, ws.WorktreePath), ErrExecutionIdentity)
	runWorkspaceTestGit(t, ws.WorktreePath, "config", "user.email", "worker@example.com")
	runWorkspaceTestGit(t, ws.WorktreePath, "config", "core.fsmonitor", "example-hook")
	require.ErrorContains(manager.ValidateExecutionIdentity(t.Context(), ws.ID, ws.WorktreePath), "core.fsmonitor")
	runWorkspaceTestGit(t, ws.WorktreePath, "config", "--unset", "core.fsmonitor")
	_, err = manager.Delete(t.Context(), ws.ID, false, nil)
	require.NoError(err)
	checkCredentials(local)
}

func TestExecutionWorkerSeparatesNewWorktreesFromRuntimeData(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	database := openTestDB(t)
	manager := newWorkspaceTestManager(t, database, t.TempDir())
	spec := launchSpecForTest()
	seedLaunchSpecRepository(t, database, spec)
	manager.SetNow(func() time.Time { return spec.IssuedAt })
	existing, err := manager.CreateFromLaunchSpec(t.Context(), spec)
	require.NoError(t, err)
	root := t.TempDir()
	manager.SetExecutionWorker(config.ExecutionWorker{Enabled: true, WorktreeDir: root}, "/opt/example/forge")
	spec.ItemNumber++
	spec.ItemKey = "8"
	created, err := manager.CreateFromLaunchSpec(t.Context(), spec)
	require.NoError(t, err)
	assert.Equal(filepath.Join(root, spec.Repository.Owner, spec.Repository.Name), filepath.Dir(created.WorktreePath))
	persisted, err := database.GetWorkspace(t.Context(), existing.ID)
	require.NoError(t, err)
	assert.Equal(existing.WorktreePath, persisted.WorktreePath)
}

func TestExecutionWorkerConfiguresRealCommitIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, email, identity string
	}{
		{
			"Developer A", "42+developer-a@users.noreply.github.com",
			"Developer A|42+developer-a@users.noreply.github.com|Developer A|42+developer-a@users.noreply.github.com",
		},
		{
			"Example App", "42+example-app[bot]@users.noreply.github.com",
			"Example App|42+example-app[bot]@users.noreply.github.com|Example App|42+example-app[bot]@users.noreply.github.com",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			work := gitfixture.DivergenceWorktree(t)
			m := newWorkspaceTestManager(t, nil, t.TempDir())
			m.SetExecutionWorker(config.ExecutionWorker{
				Enabled: true, UID: 1001, GitHubUserID: 42, BrokerSocket: "/run/example/broker.sock",
				CommitName: tc.name, CommitEmail: tc.email,
			}, "/opt/example/bin/forge")
			runWorkspaceTestGit(t, work, "config", "--add", "credential.helper", "unwanted-helper")
			require.NoError(t, m.configureExecutionWorktree(t.Context(), work, originRemoteName, false))
			runWorkspaceTestGit(t, work, "commit", "--allow-empty", "-m", "worker attribution")
			identity := string(runWorkspaceTestGit(t, work, "show", "-s", "--format=%an|%ae|%cn|%ce"))
			assert.Equal(tc.identity, strings.TrimSpace(identity))
			helpers := string(runWorkspaceTestGit(t, work, "config", "--get-all", "credential.helper"))
			assert.True(strings.HasPrefix(helpers, "\n!"), "the empty helper resets inherited credentials")
			assert.NotContains(helpers, "unwanted-helper")
			runWorkspaceTestGit(t, work, "config", "user.email", "wrong@example.org")
			assert.ErrorIs(m.validateExecutionIdentity(t.Context(), work, false), ErrExecutionIdentity)
		})
	}
}

// A local worktree base may name its remote something other than origin.
// A new branch then tracks that remote instead of failing setup.
func TestExecutionWorkerTracksTheWorkspaceRemote(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	repo := gitfixture.NewRepository(t, false)
	runWorkspaceTestGit(t, repo.Dir, "remote", "add", "upstream", "https://example.com/acme/widget.git")
	work := filepath.Join(t.TempDir(), "work")
	runWorkspaceTestGit(t, repo.Dir, "worktree", "add", "-b", "feature/topic", work)
	m := newWorkspaceTestManager(t, nil, t.TempDir())
	m.SetExecutionWorker(config.ExecutionWorker{
		Enabled: true, CommitName: "Developer A", CommitEmail: "developer-a@example.com",
	}, "/opt/example/bin/forge")

	require.NoError(m.configureExecutionWorktree(t.Context(), work, "upstream", false))

	require.Equal("upstream", strings.TrimSpace(string(runWorkspaceTestGit(t, work, "config", "branch.feature/topic.remote"))))
	require.Equal("refs/heads/feature/topic", strings.TrimSpace(string(runWorkspaceTestGit(t, work, "config", "branch.feature/topic.merge"))))
}

// Push state reports a branch only when every fetch and push URL of the
// remote it tracks is the workspace's own repository, whatever the remote's
// name. Otherwise a push to another repository would be attributed to it.
func TestExecutionPushStateAcceptsTheWorkspaceRemote(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, remote, url, pushURL string
		reported                   bool
	}{
		{name: "workspace repository", remote: "upstream", url: "https://github.com/acme/widget.git", reported: true},
		{name: "other repository", remote: "upstream", url: "https://github.com/someone-else/widget.git"},
		{name: "pushes to a fork", remote: "upstream", url: "https://github.com/acme/widget.git", pushURL: "https://github.com/someone-else/widget.git"},
		{name: "origin is the workspace repository", remote: "origin", url: "https://github.com/acme/widget.git", reported: true},
		{name: "origin is another repository", remote: "origin", url: "https://github.com/someone-else/widget.git"},
		{name: "origin pushes to a fork", remote: "origin", url: "https://github.com/acme/widget.git", pushURL: "https://github.com/someone-else/widget.git"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			repo := gitfixture.NewRepository(t, false)
			runWorkspaceTestGit(t, repo.Dir, "remote", "add", tt.remote, tt.url)
			if tt.pushURL != "" {
				runWorkspaceTestGit(t, repo.Dir, "remote", "set-url", "--push", tt.remote, tt.pushURL)
			}
			work := filepath.Join(t.TempDir(), "work")
			runWorkspaceTestGit(t, repo.Dir, "worktree", "add", "-b", "feature/topic", work)
			runWorkspaceTestGit(t, work, "update-ref", "refs/remotes/"+tt.remote+"/feature/topic", "HEAD")
			runWorkspaceTestGit(t, work, "branch", "--set-upstream-to="+tt.remote+"/feature/topic")
			m := newWorkspaceTestManager(t, nil, t.TempDir())
			m.SetExecutionWorker(config.ExecutionWorker{Enabled: true}, "/opt/example/bin/forge")
			summary := &WorkspaceSummary{
				Status: "ready", WorktreePath: work, Platform: "github", PlatformHost: "github.com",
				RepoOwner: "acme", RepoName: "widget",
			}

			state := m.ExecutionPushState(t.Context(), summary)

			if !tt.reported {
				require.Nil(state)
				return
			}
			require.NotNil(state)
			require.Equal("acme/widget", state.Repository)
			require.Equal("feature/topic", state.Branch)
			require.True(state.Pushed)
		})
	}
}
