package prmonitor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"go.kenn.io/kwt/worktree"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/worktreegit"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/procutil"
)

// pushedHeadFixture is a bare remote with one clone whose "feature" branch
// tracks origin/feature. Fixture commands run through the kit git runner,
// which strips inherited GIT_* variables and nulls global/system config, and
// every path lives under t.TempDir outside any real repository.
type pushedHeadFixture struct {
	remote string
	clone  string
}

func newPushedHeadFixture(t *testing.T) pushedHeadFixture {
	t.Helper()
	dir := gitfixture.ScratchDir(t)
	gitfixture.Copy(t, dir, "pushed-head", func(dir string) {
		remote, clone := filepath.Join(dir, "remote.git"), filepath.Join(dir, "clone")
		gitfixture.Run(t, dir, "init", "--bare", "--initial-branch=main", remote)
		gitfixture.Run(t, dir, "clone", remote, clone)
		gitfixture.Run(t, clone, "config", "user.email", "test@example.com")
		gitfixture.Run(t, clone, "config", "user.name", "Test")
		require.NoError(t, os.WriteFile(filepath.Join(clone, "base.txt"), []byte("base\n"), 0o644))
		gitfixture.Run(t, clone, "add", ".")
		gitfixture.Run(t, clone, "commit", "-m", "base commit")
		gitfixture.Run(t, clone, "push", "origin", "main")
		gitfixture.Run(t, clone, "checkout", "-b", "feature")
		require.NoError(t, os.WriteFile(filepath.Join(clone, "feature.txt"), []byte("feature\n"), 0o644))
		gitfixture.Run(t, clone, "add", ".")
		gitfixture.Run(t, clone, "commit", "-m", "feature commit")
		gitfixture.Run(t, clone, "push", "-u", "origin", "feature")
	})
	return pushedHeadFixture{remote: filepath.Join(dir, "remote.git"), clone: filepath.Join(dir, "clone")}
}

// pushFeatureCommit adds a commit to the feature branch and pushes it so
// origin/feature moves; it returns the new remote-tracking SHA.
func (f pushedHeadFixture) pushFeatureCommit(t *testing.T, name string) string {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(f.clone, name), []byte(name+"\n"), 0o644))
	gitfixture.Run(t, f.clone, "add", ".")
	gitfixture.Run(t, f.clone, "commit", "-m", name)
	gitfixture.Run(t, f.clone, "push", "origin", "feature")
	return f.revParse(t, "refs/remotes/origin/feature")
}

func (f pushedHeadFixture) revParse(t *testing.T, ref string) string {
	t.Helper()
	return strings.TrimSpace(string(gitfixture.Run(t, f.clone, "rev-parse", "--verify", ref)))
}

func TestGitdirReaderSymbolicHeadWithUpstream(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newPushedHeadFixture(t)
	reader := newGitdirRemoteHeadReader(newTestRepositoryCoordinator(t))
	ctx := t.Context()

	branch, err := reader.BranchName(ctx, fixture.clone)
	require.NoError(err)
	assert.Equal("feature", branch)

	upstream, err := reader.UpstreamState(ctx, fixture.clone, "feature")
	require.NoError(err)
	assert.Equal(worktreegit.UpstreamState{
		BranchName:  "feature",
		RemoteName:  "origin",
		RemoteURL:   fixture.remote,
		HasTracking: true,
	}, upstream)

	sha, ref, ok, err := reader.RemoteTrackingSHA(ctx, fixture.clone, "origin", "feature")
	require.NoError(err)
	assert.True(ok)
	assert.Equal("refs/remotes/origin/feature", ref)
	assert.Equal(fixture.revParse(t, "refs/remotes/origin/feature"), sha)
}

func TestGitdirReaderDetachedHead(t *testing.T) {
	t.Parallel()
	fixture := newPushedHeadFixture(t)
	gitfixture.Run(t, fixture.clone, "checkout", "--detach")
	reader := newGitdirRemoteHeadReader(newTestRepositoryCoordinator(t))

	branch, err := reader.BranchName(t.Context(), fixture.clone)
	require.NoError(t, err)
	assert.Empty(t, branch, "detached HEAD has no current branch")
}

func TestGitdirReaderBranchWithoutUpstream(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newPushedHeadFixture(t)
	gitfixture.Run(t, fixture.clone, "checkout", "-b", "scratch")
	reader := newGitdirRemoteHeadReader(newTestRepositoryCoordinator(t))
	ctx := t.Context()

	upstream, err := reader.UpstreamState(ctx, fixture.clone, "scratch")
	require.NoError(err)
	assert.Equal(worktreegit.UpstreamState{}, upstream)

	sha, ref, ok, err := reader.RemoteTrackingSHA(ctx, fixture.clone, "origin", "scratch")
	require.NoError(err)
	assert.False(ok)
	assert.Empty(sha)
	assert.Equal("refs/remotes/origin/scratch", ref)
}

func TestGitdirReaderPackedAndLooseRefs(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newPushedHeadFixture(t)
	reader := newGitdirRemoteHeadReader(newTestRepositoryCoordinator(t))
	ctx := t.Context()
	gitDir := filepath.Join(fixture.clone, ".git")
	looseRef := filepath.Join(gitDir, "refs", "remotes", "origin", "feature")

	// Force the tracking ref into packed-refs only.
	gitfixture.Run(t, fixture.clone, "pack-refs", "--all")
	_, statErr := os.Stat(looseRef)
	require.ErrorIs(statErr, os.ErrNotExist, "pack-refs must leave no loose ref")
	packed := fixture.revParse(t, "refs/remotes/origin/feature")
	sha, _, ok, err := reader.RemoteTrackingSHA(ctx, fixture.clone, "origin", "feature")
	require.NoError(err)
	assert.True(ok)
	assert.Equal(packed, sha)

	// A push updates the loose ref, which must win over the stale packed entry.
	pushed := fixture.pushFeatureCommit(t, "second.txt")
	_, statErr = os.Stat(looseRef)
	require.NoError(statErr, "push must write a loose tracking ref")
	assert.NotEqual(packed, pushed)
	sha, _, ok, err = reader.RemoteTrackingSHA(ctx, fixture.clone, "origin", "feature")
	require.NoError(err)
	assert.True(ok)
	assert.Equal(pushed, sha)
}

func TestGitdirReaderLinkedWorktree(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newPushedHeadFixture(t)
	worktree := filepath.Join(filepath.Dir(fixture.clone), "linked")
	gitfixture.Run(t, fixture.clone, "worktree", "add", "-b", "topic", worktree, "main")
	gitfixture.Run(t, worktree, "push", "-u", "origin", "topic")
	reader := newGitdirRemoteHeadReader(newTestRepositoryCoordinator(t))
	ctx := t.Context()

	branch, err := reader.BranchName(ctx, worktree)
	require.NoError(err)
	assert.Equal("topic", branch)

	upstream, err := reader.UpstreamState(ctx, worktree, "topic")
	require.NoError(err)
	assert.Equal(worktreegit.UpstreamState{
		BranchName:  "topic",
		RemoteName:  "origin",
		RemoteURL:   fixture.remote,
		HasTracking: true,
	}, upstream)

	sha, ref, ok, err := reader.RemoteTrackingSHA(ctx, worktree, "origin", "topic")
	require.NoError(err)
	assert.True(ok)
	assert.Equal("refs/remotes/origin/topic", ref)
	assert.Equal(fixture.revParse(t, "refs/remotes/origin/topic"), sha)
}

func TestGitdirReaderSkipsConfigIncludes(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newPushedHeadFixture(t)
	included := filepath.Join(filepath.Dir(fixture.clone), "included.gitconfig")
	require.NoError(os.WriteFile(included, []byte("[branch \"feature\"]\n\tremote = origin\n\tmerge = refs/heads/feature\n"), 0o600))
	gitfixture.Run(t, fixture.clone, "config", "include.path", included)
	reader := newGitdirRemoteHeadReader(newTestRepositoryCoordinator(t))
	ctx := t.Context()

	// go-git does not expand includes, so the effective config is unknowable
	// in process; the observer treats the workspace as unobservable rather
	// than guessing from the partial file or spawning git.
	branch, err := reader.BranchName(ctx, fixture.clone)
	require.NoError(err)
	assert.Empty(branch)
	upstream, err := reader.UpstreamState(ctx, fixture.clone, "feature")
	require.NoError(err)
	assert.Equal(worktreegit.UpstreamState{}, upstream)
	// A missing ref prompts a fetch, so this one read reports the layout
	// instead of passing it off as an absent ref.
	_, ok, err := reader.ReferenceSHA(ctx, fixture.clone, "refs/pull/42/head")
	require.ErrorIs(err, worktreegit.ErrLayoutUnsupported)
	assert.False(ok)
}

// TestPushedHeadObserverPassSpawnsNoGitWhenUnchanged runs the real observer
// against a fixture worktree with a git shim first on PATH that logs every
// invocation, proving idle passes and pushed-head detection need no
// subprocess at all.
func TestPushedHeadObserverPassSpawnsNoGitWhenUnchanged(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PATH shim requires a POSIX shell")
	}
	assert := assert.New(t)
	require := require.New(t)
	fixture := newPushedHeadFixture(t)
	oldHead := fixture.revParse(t, "refs/remotes/origin/feature")

	d := dbtest.Open(t)
	repoID := reposeed.GitHubRepo(t, d, "github.com", "acme", "widget")
	seedMRWithPlatformHead(t, d, repoID, 42, "feature", oldHead, "https://github.com/acme/widget.git")
	require.NoError(d.InsertWorkspace(t.Context(), &db.Workspace{
		ID:              "ws-pr",
		Platform:        "github",
		PlatformHost:    "github.com",
		RepoOwner:       "acme",
		RepoName:        "widget",
		ItemType:        db.WorkspaceItemTypePullRequest,
		ItemNumber:      42,
		GitHeadRef:      "feature",
		WorkspaceBranch: "feature",
		WorktreePath:    fixture.clone,
		TmuxSession:     "kenn-forge-ws-pr",
		Status:          "ready",
	}))
	observer := NewPushedHeadObserver(d, workspacetest.NewManager(t, d, t.TempDir()))
	observer.setNowForTest(func() time.Time {
		return time.Date(2026, 5, 20, 14, 15, 0, 0, time.UTC)
	})

	realGit, err := exec.LookPath("git")
	require.NoError(err)
	shimDir := t.TempDir()
	logPath := filepath.Join(shimDir, "invocations.log")
	shim := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + logPath + "'\nexec '" + realGit + "' \"$@\"\n"
	require.NoError(gitfixture.WriteExecutable(filepath.Join(shimDir, "git"), []byte(shim)))
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	gitInvocations := func() string {
		data, readErr := os.ReadFile(logPath)
		if os.IsNotExist(readErr) {
			return ""
		}
		require.NoError(readErr)
		return string(data)
	}

	result, err := observer.RunOnce(t.Context())
	require.NoError(err)
	assert.Empty(result.HeadChanges, "first observation matches the provider head")
	assert.Empty(gitInvocations(), "first pass must not spawn git")

	result, err = observer.RunOnce(t.Context())
	require.NoError(err)
	assert.Empty(result.HeadChanges)
	assert.Empty(gitInvocations(), "unchanged pass must not spawn git")

	newHead := fixture.pushFeatureCommit(t, "second.txt")
	require.NoError(os.Remove(logPath))

	result, err = observer.RunOnce(t.Context())
	require.NoError(err)
	require.Len(result.HeadChanges, 1)
	assert.Equal(oldHead, result.HeadChanges[0].OldSHA)
	assert.Equal(newHead, result.HeadChanges[0].NewSHA)
	assert.Equal("refs/remotes/origin/feature", result.HeadChanges[0].TrackingRef)
	assert.Empty(gitInvocations(), "detecting a pushed head must not spawn git")
}

// TestGitdirReaderDoesNotLeakDescriptorsOnLinkedWorktree guards the storage
// construction in openWorktreeRepository: go-git's EnableDotGitCommonDir
// option opens the linked worktree's commondir file without closing it, and
// the observer opens every workspace several times a minute, so a leak there
// exhausts the daemon's descriptors and keeps worktrees undeletable on
// Windows.
func TestGitdirReaderDoesNotLeakDescriptorsOnLinkedWorktree(t *testing.T) {
	// Not parallel: it counts the whole process's open descriptors.
	if runtime.GOOS == "windows" {
		t.Skip("descriptor table is read through /dev/fd")
	}
	assert := assert.New(t)
	require := require.New(t)
	fixture := newPushedHeadFixture(t)
	worktree := filepath.Join(filepath.Dir(fixture.clone), "linked")
	gitfixture.Run(t, fixture.clone, "worktree", "add", "-b", "topic", worktree, "main")
	gitfixture.Run(t, worktree, "push", "-u", "origin", "topic")
	coordinator := newTestRepositoryCoordinator(t)
	ctx := t.Context()

	openDescriptors := func() int {
		entries, err := os.ReadDir("/dev/fd")
		require.NoError(err)
		return len(entries)
	}
	// Each read uses a fresh reader so it builds a new handle; a cached handle
	// would skip the construction this test guards.
	read := func() {
		reader := newGitdirRemoteHeadReader(coordinator)
		_, err := reader.BranchName(ctx, worktree)
		require.NoError(err)
		_, err = reader.UpstreamState(ctx, worktree, "topic")
		require.NoError(err)
		_, _, _, err = reader.RemoteTrackingSHA(ctx, worktree, "origin", "topic")
		require.NoError(err)
	}
	read()
	before := openDescriptors()
	for range 20 {
		read()
	}
	assert.Equal(before, openDescriptors(), "reading a linked worktree must not leave descriptors open")
}

func TestGitdirReaderOverlaysWorktreeConfig(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newPushedHeadFixture(t)
	worktree := filepath.Join(filepath.Dir(fixture.clone), "linked")
	gitfixture.Run(t, fixture.clone, "worktree", "add", "-b", "topic", worktree, "main")
	// Shared config says topic tracks origin/topic; the worktree's own
	// config.worktree overrides that to origin/feature, which is what git
	// reports once extensions.worktreeConfig is on. Git accepts any nonzero
	// integer as true for that extension.
	gitfixture.Run(t, fixture.clone, "config", "branch.topic.remote", "origin")
	gitfixture.Run(t, fixture.clone, "config", "branch.topic.merge", "refs/heads/topic")
	gitfixture.Run(t, fixture.clone, "config", "extensions.worktreeConfig", "2")
	gitfixture.Run(t, worktree, "config", "--worktree", "branch.topic.merge", "refs/heads/feature")
	reader := newGitdirRemoteHeadReader(newTestRepositoryCoordinator(t))
	ctx := t.Context()

	upstream, err := reader.UpstreamState(ctx, worktree, "topic")
	require.NoError(err)
	assert.Equal(worktreegit.UpstreamState{
		BranchName:  "feature",
		RemoteName:  "origin",
		RemoteURL:   fixture.remote,
		HasTracking: true,
	}, upstream, "config.worktree must override the shared config")

	shared, err := reader.UpstreamState(ctx, fixture.clone, "topic")
	require.NoError(err)
	assert.Equal("topic", shared.BranchName, "the main worktree keeps the shared value")
}

// TestGitdirReaderRepairsUpstreamWithOneLimiterSlot proves upstream
// repair holds one subprocess slot per git command rather than nesting an
// outer acquisition around guarded commands, which stalls until the git
// timeout whenever the limiter is at capacity.
func TestGitdirReaderRepairsUpstreamWithOneLimiterSlot(t *testing.T) {
	// Not parallel: it replaces the subprocess limit of the whole process.
	require := require.New(t)
	fixture := newPushedHeadFixture(t)
	gitfixture.Run(t, fixture.clone, "checkout", "-b", "scratch")
	restore := procutil.SetDefaultLimiterForTest(
		procutil.NewLimiterWithAcquireTimeout(1, time.Second),
	)
	defer restore()

	err := newGitdirRemoteHeadReader(newTestRepositoryCoordinator(t)).SetBranchUpstream(
		t.Context(), fixture.clone, "scratch", "origin", "refs/heads/feature",
	)
	require.NoError(err)
	restore()
	merge := strings.TrimSpace(string(gitfixture.Run(t, fixture.clone, "config", "--get", "branch.scratch.merge")))
	assert.Equal(t, "refs/heads/feature", merge)
}

func TestGitdirReaderSeesConfigChangesAfterCaching(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newPushedHeadFixture(t)
	reader := newGitdirRemoteHeadReader(newTestRepositoryCoordinator(t))
	ctx := t.Context()

	first, err := reader.UpstreamState(ctx, fixture.clone, "feature")
	require.NoError(err)
	assert.Equal("feature", first.BranchName)

	// Rewrite the upstream through git; the cached parse must be replaced
	// because the config file's stamp changed.
	gitfixture.Run(t, fixture.clone, "config", "branch.feature.merge", "refs/heads/main")
	second, err := reader.UpstreamState(ctx, fixture.clone, "feature")
	require.NoError(err)
	assert.Equal("main", second.BranchName)

	// A deleted worktree must not be answered from the cached handle.
	require.NoError(os.RemoveAll(fixture.clone))
	_, err = reader.BranchName(ctx, fixture.clone)
	assert.Error(err)
}

func TestPushedHeadRepairWaitsForRepositoryLock(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	fixture := newPushedHeadFixture(t)
	gitfixture.Run(t, fixture.clone, "branch", "--unset-upstream")
	manager := workspacetest.NewManager(t, nil, t.TempDir())
	reader := newGitdirRemoteHeadReader(manager.RepositoryWorktrees())
	repo, err := worktreegit.OpenRepository(t.Context(), manager.RepositoryWorktrees(), filepath.Join(fixture.clone, ".git"))
	require.NoError(err)
	require.NoError(repo.WithLock(t.Context(), func(_ *worktree.Scope) error {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		err := reader.SetBranchUpstream(ctx, fixture.clone, "feature", "origin", "refs/heads/main")
		require.ErrorIs(err, context.DeadlineExceeded)
		upstream, err := reader.UpstreamState(t.Context(), fixture.clone, "feature")
		require.NoError(err)
		require.False(upstream.HasTracking)
		return nil
	}))
	require.NoError(reader.SetBranchUpstream(t.Context(), fixture.clone, "feature", "origin", "refs/heads/main"))
	require.Equal("refs/heads/main", strings.TrimSpace(string(gitfixture.Run(t, fixture.clone, "config", "--get", "branch.feature.merge"))))
}

// Repair waits for the repository lock. A branch switch during that wait must
// stop the repair instead of retargeting whichever branch is now checked out.
func TestPushedHeadRepairRejectsBranchSwitchedWhileWaiting(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	fixture := newPushedHeadFixture(t)
	manager := workspacetest.NewManager(t, nil, t.TempDir())
	repo, err := worktreegit.OpenRepository(t.Context(), manager.RepositoryWorktrees(), filepath.Join(fixture.clone, ".git"))
	require.NoError(err)
	repaired := make(chan error, 1)
	require.NoError(repo.WithLock(t.Context(), func(_ *worktree.Scope) error {
		go func() {
			repaired <- newGitdirRemoteHeadReader(manager.RepositoryWorktrees()).SetBranchUpstream(t.Context(), fixture.clone, "feature", "origin", "refs/heads/feature")
		}()
		gitfixture.Run(t, fixture.clone, "checkout", "main")
		return nil
	}))

	err = <-repaired

	require.ErrorContains(err, "workspace branch changed before upstream repair")
	require.Equal("refs/heads/feature", strings.TrimSpace(string(gitfixture.Run(t, fixture.clone, "config", "--get", "branch.feature.merge"))))
	require.Equal("refs/heads/main", strings.TrimSpace(string(gitfixture.Run(t, fixture.clone, "config", "--get", "branch.main.merge"))))
}

func TestPushedHeadRepairPreservesUpstreamConfiguredAfterObservation(t *testing.T) {
	t.Parallel()
	for _, configScope := range []string{"--local", "--worktree"} {
		t.Run(configScope, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			fixture := newPushedHeadFixture(t)
			gitfixture.Run(t, fixture.clone, "branch", "--unset-upstream")
			gitfixture.Run(t, fixture.clone, "config", "extensions.worktreeConfig", "true")
			manager := workspacetest.NewManager(t, nil, t.TempDir())
			reader := newGitdirRemoteHeadReader(manager.RepositoryWorktrees())
			before, err := reader.UpstreamState(t.Context(), fixture.clone, "feature")
			require.NoError(err)
			require.False(before.HasTracking)
			repo, err := worktreegit.OpenRepository(t.Context(), manager.RepositoryWorktrees(), filepath.Join(fixture.clone, ".git"))
			require.NoError(err)
			repairCtx, cancel := context.WithCancel(t.Context())
			var workers sync.WaitGroup
			t.Cleanup(func() { cancel(); workers.Wait() })
			repaired := make(chan error, 1)
			require.NoError(repo.WithLock(t.Context(), func(_ *worktree.Scope) error {
				workers.Go(func() {
					repaired <- reader.SetBranchUpstream(repairCtx, fixture.clone, "feature", "origin", "refs/heads/feature")
				})
				// Another repository operation supplies tracking after the observer's
				// missing-upstream probe and before repair can acquire the lock.
				gitfixture.Run(t, fixture.clone, "config", configScope, "branch.feature.remote", "origin")
				gitfixture.Run(t, fixture.clone, "config", configScope, "branch.feature.merge", "refs/heads/main")
				return nil
			}))
			err = <-repaired
			require.Equal("origin/main", strings.TrimSpace(string(gitfixture.Run(t, fixture.clone, "rev-parse", "--abbrev-ref", "@{upstream}"))))
			require.ErrorContains(err, "workspace upstream changed before repair")
		})
	}
}

func newTestRepositoryCoordinator(tb testing.TB) *worktree.Coordinator {
	tb.Helper()
	coordinator, err := workspace.NewRepositoryCoordinator(tb.TempDir())
	require.NoError(tb, err)
	return coordinator
}
