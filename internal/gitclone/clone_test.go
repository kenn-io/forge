//go:build integration

package gitclone

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/process"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
	"go.kenn.io/forge/internal/tokenauth"
	providerplatform "go.kenn.io/forge/platform"
	gitcmd "go.kenn.io/kit/git/cmd"
	"go.kenn.io/kwt/worktree"
)

type blockingRouteResolver struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *blockingRouteResolver) SourceForRepo(_, _, _, _ string) tokenauth.Source {
	r.once.Do(func() {
		close(r.started)
		<-r.release
	})
	return nil
}

func (r *blockingRouteResolver) ReadSourceForRepo(
	platformName, host, owner, name string,
) tokenauth.Source {
	return r.SourceForRepo(platformName, host, owner, name)
}

func (*blockingRouteResolver) FallbackSource(string) tokenauth.Source { return nil }

// setupTestRepo creates a bare "remote" repo with one commit and returns
// both the remote path and the working clone path (for follow-up pushes).
func setupTestRepo(t *testing.T) (remote, work string) {
	t.Helper()
	dir := t.TempDir()
	gitfixture.Copy(t, dir, "setup-test-repo", func(dir string) {
		remote, work := filepath.Join(dir, "remote.git"), filepath.Join(dir, "work")
		run(t, dir, "git", "init", "--bare", "--initial-branch=main", remote)
		run(t, dir, "git", "clone", remote, work)
		run(t, work, "git", "config", "user.email", "test@test.com")
		run(t, work, "git", "config", "user.name", "Test")
		require.NoError(t, os.WriteFile(filepath.Join(work, "hello.go"), []byte("package main\n"), 0o644))
		run(t, work, "git", "add", ".")
		run(t, work, "git", "commit", "-m", "initial")
		run(t, work, "git", "push", "origin", "main")
	})
	return filepath.Join(dir, "remote.git"), filepath.Join(dir, "work")
}

// commitAndPush creates a new commit on main in the given working clone
// and pushes it to origin. Returns the new commit SHA.
func commitAndPush(t *testing.T, work, file, content, msg string) string {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(work, file), []byte(content), 0o644))
	run(t, work, "git", "add", ".")
	run(t, work, "git", "commit", "-m", msg)
	run(t, work, "git", "push", "origin", "main")
	out, err := gitsafe.Runner().Output(t.Context(), work, "rev-parse", "HEAD")
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}

func run(t *testing.T, dir string, name string, args ...string) {
	t.Helper()
	require.Equal(t, "git", name)
	out, stderr, err := gitsafe.Runner().Run(t.Context(), dir, nil, args...)
	require.NoError(t, err, "command %s %v failed: %s%s", name, args, out, stderr)
}

func TestIntegrationEnsureClone(t *testing.T) {
	remote, _ := setupTestRepo(t)
	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)

	ctx := t.Context()
	err := mgr.EnsureClone(ctx, "github", "github.com", "testowner", "testrepo", remote)
	require.NoError(t, err)

	clonePath := filepath.Join(
		clonesDir, "github.com", "testowner", "testrepo.git")
	assert.DirExists(t, clonePath)

	// Second call should be a no-op fetch, not re-clone.
	err = mgr.EnsureClone(ctx, "github", "github.com", "testowner", "testrepo", remote)
	require.NoError(t, err)
}

func TestIntegrationEnsureCloneTemplateRejectsCommit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX pre-commit hook")
	}
	for _, producer := range []string{"hand-written", "pre-commit"} {
		t.Run(producer, func(t *testing.T) {
			require := require.New(t)
			var preCommit string
			if producer == "pre-commit" {
				var err error
				preCommit, err = exec.LookPath("pre-commit")
				if err != nil {
					t.Skip("pre-commit unavailable; real framework template compatibility unverified")
				}
			}
			source := gitfixture.NewRepository(t, false)
			if preCommit != "" {
				source.Write(t, ".pre-commit-config.yaml", "repos:\n- repo: local\n  hooks:\n  - id: reject-fixture\n    name: reject fixture\n    language: system\n    entry: sh -c 'echo template-rejected-commit >&2; exit 1'\n")
				source.Stage(t, ".pre-commit-config.yaml")
				gitfixture.Run(t, source.Dir, "commit", "-m", "configure local check")
			}
			home := gitfixture.ScratchDir(t)
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
			template := filepath.Join(home, "git template")
			if preCommit != "" {
				template = filepath.Join(home, "template")
				t.Setenv("PRE_COMMIT_HOME", filepath.Join(home, "pre-commit-cache"))
			}
			user := gitsafe.UserConfigRunner(t, home, os.Getenv("XDG_CONFIG_HOME"))
			_, _, err := user.Run(t.Context(), home, nil, "config", "--global", "init.templateDir", template)
			require.NoError(err)
			if preCommit != "" {
				cmd := procutil.CommandContext(t.Context(), preCommit, "init-templatedir", template)
				cmd.Dir, cmd.Env = home, user.Env
				out, err := cmd.CombinedOutput()
				require.NoError(err, "%s", out)
			} else {
				require.NoError(os.MkdirAll(filepath.Join(template, "hooks"), 0o755))
				hook := "#!/bin/sh\nif git diff --cached --name-only | grep -qx rejected.txt; then\necho template-rejected-commit >&2\nexit 1\nfi\n"
				require.NoError(os.WriteFile(filepath.Join(template, "hooks", "pre-commit"), []byte(hook), 0o755))
			}
			assertManagedCloneRejectsCommit(t, source.Dir)
		})
	}
}

func assertManagedCloneRejectsCommit(t *testing.T, remote string) {
	t.Helper()
	require := require.New(t)
	assert := assert.New(t)
	mgr := New(gitfixture.ScratchDir(t), nil)
	t.Cleanup(mgr.Wait)
	require.NoError(mgr.EnsureClone(t.Context(), "github", "github.com", "acme", "widgets", remote))
	clone, err := mgr.ClonePath("github", "github.com", "acme", "widgets")
	require.NoError(err)
	checkout := filepath.Join(gitfixture.ScratchDir(t), "workspace")
	gitfixture.Run(t, clone, "worktree", "add", "-b", "workspace", checkout, "main")
	gitfixture.Run(t, checkout, "config", "user.name", "Fixture")
	gitfixture.Run(t, checkout, "config", "user.email", "fixture@example.invalid")
	before := gitfixture.SHA(t, checkout, "HEAD")
	require.NoError(os.WriteFile(filepath.Join(checkout, "rejected.txt"), []byte("reject\n"), 0o644))
	gitfixture.Run(t, checkout, "add", "rejected.txt")
	out, stderr, err := gitsafe.Runner().Run(t.Context(), checkout, nil, "commit", "-m", "rejected fixture")
	require.Error(err, "a newly managed clone must retain the user's pre-commit check: %s%s", out, stderr)
	assert.Contains(string(out)+string(stderr), "template-rejected-commit")
	assert.Equal(before, gitfixture.SHA(t, checkout, "HEAD"))
}

func TestIntegrationCloneFetchWaitsForWorktreeCreation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX reference-transaction hook")
	}
	t.Parallel()
	require := require.New(t)
	remote, work := setupTestRepo(t)
	mgr := New(t.TempDir(), nil)
	require.NoError(mgr.EnsureClone(t.Context(), "github", "github.com", "acme", "widgets", remote))
	clone, err := mgr.ClonePath("github", "github.com", "acme", "widgets")
	require.NoError(err)
	want := commitAndPush(t, work, "new.txt", "new\n", "new remote commit")

	gate := t.TempDir()
	started, release := filepath.Join(gate, "started"), filepath.Join(gate, "release")
	hook := "#!/bin/sh\nif [ \"$1\" = prepared ]; then\n: > '" + started + "'\nwhile [ ! -f '" + release + "' ]; do sleep 0.01; done\nfi\n"
	require.NoError(os.WriteFile(filepath.Join(gate, "reference-transaction"), []byte(hook), 0o700))
	coordinator, err := worktree.NewCoordinator(worktree.LockPolicy{FileName: ".kenn-forge-worktree.lock", BareUsesSuppliedPath: true})
	require.NoError(err)
	repo, err := coordinator.Open(t.Context(), worktree.RepositoryOptions{Path: clone, Runner: gitsafe.Runner()})
	require.NoError(err)
	creation := make(chan struct{})
	var creationErr error
	checkout := filepath.Join(t.TempDir(), "checkout")
	go func() {
		defer close(creation)
		creationErr = repo.WithLock(t.Context(), func(scope *worktree.Scope) error {
			// Git 2.43 writes an all-zero HEAD before this real ref transaction.
			// Fetch must wait until worktree creation publishes the commit.
			_, err := scope.RunGit(t.Context(), "", "-c", "core.hooksPath="+gate, "worktree", "add", "--detach", "--no-checkout", checkout, "HEAD")
			return err
		})
	}()
	t.Cleanup(func() {
		require.NoError(os.WriteFile(release, nil, 0o600))
		<-creation
		mgr.Wait()
	})
	require.Eventually(func() bool { _, err := os.Stat(started); return err == nil }, 10*time.Second, 10*time.Millisecond)

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err = mgr.EnsureClone(ctx, "github", "github.com", "acme", "widgets", remote)
	require.NoError(os.WriteFile(release, nil, 0o600))
	<-creation
	require.NoError(creationErr)
	require.ErrorIs(err, context.DeadlineExceeded)
	require.NoError(mgr.EnsureClone(t.Context(), "github", "github.com", "acme", "widgets", remote))
	got, err := mgr.RevParse(t.Context(), "github", "github.com", "acme", "widgets", "refs/remotes/origin/main")
	require.NoError(err)
	require.Equal(want, got)
}

func TestIntegrationEnsureCloneForInspectionJoinsColdClone(t *testing.T) {
	require := require.New(t)
	remote, _ := setupTestRepo(t)
	run(t, remote, "git", "update-server-info")
	started, release := make(chan struct{}), make(chan struct{})
	var startOnce, releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	files := http.StripPrefix("/acme/widget.git", http.FileServer(http.Dir(remote)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startOnce.Do(func() { close(started); <-release })
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(unblock)
	host := strings.TrimPrefix(server.URL, "http://")
	remoteURL := server.URL + "/acme/widget.git"
	mgr := New(t.TempDir(), nil)
	ctx := t.Context()
	leaderDone := make(chan error, 1)
	go func() { leaderDone <- mgr.EnsureClone(ctx, "github", host, "acme", "widget", remoteURL) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		require.FailNow("clone did not reach remote")
	}
	clonePath, err := mgr.ClonePath("github", host, "acme", "widget")
	require.NoError(err)
	require.FileExists(filepath.Join(clonePath, "HEAD"))
	inspectionDone := make(chan error, 1)
	go func() {
		inspectionDone <- mgr.EnsureCloneForInspection(ctx, "github", host, "acme", "widget", remoteURL, nil)
	}()
	require.Eventually(func() bool {
		mgr.ensureMu.Lock()
		defer mgr.ensureMu.Unlock()
		flight := mgr.ensureFlights[ensureCloneKey("", host, "acme", "widget")]
		return flight != nil && flight.waiters == 2
	}, 5*time.Second, time.Millisecond, "inspection must wait for the clone's branches")
	unblock()
	require.NoError(<-leaderDone)
	require.NoError(<-inspectionDone)
	run(t, clonePath, "git", "rev-parse", "--verify", "refs/heads/main")
}

func TestIntegrationFetchRecoversFromStalledHTTP(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	remote, work := setupTestRepo(t)
	mgr := New(t.TempDir(), nil)
	mgr.stalledTransferSeconds = 1
	require.NoError(mgr.EnsureClone(t.Context(), "github", "github.com", "acme", "widgets", remote))
	clone, err := mgr.ClonePathForContext(t.Context(), "github", "github.com", "acme", "widgets")
	require.NoError(err)
	want := commitAndPush(t, work, "new.go", "package example\n", "new commit")
	run(t, remote, "git", "update-server-info")

	var requests atomic.Int32
	files := http.FileServer(http.Dir(filepath.Dir(remote)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/info/refs") && requests.Add(1) == 1 {
			w.Header().Set("Content-Length", "1")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	run(t, clone, "git", "remote", "set-url", "origin", server.URL+"/remote.git")
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		server.CloseClientConnections()
		server.Close()
		<-finished
	})
	go func() {
		defer close(finished)
		result <- mgr.fetch(ctx, "github", "github.com", "acme", "widgets", clone)
	}()

	select {
	case err := <-result:
		require.NoError(err)
	case <-time.After(time.Minute):
		require.FailNow("stalled fetch did not recover within a minute")
	}
	got, err := mgr.RevParse(t.Context(), "github", "github.com", "acme", "widgets", "refs/remotes/origin/main")
	require.NoError(err)
	assert.Equal(t, want, got)
}

func TestIntegrationEnsureCloneIsolatesObjectsFromLocalSource(t *testing.T) {
	_, source := setupTestRepo(t)
	commitBytes, err := gitsafe.Runner().Output(t.Context(), source, "rev-parse", "HEAD")
	require.NoError(t, err)
	commit := strings.TrimSpace(string(commitBytes))
	sourceObject := filepath.Join(source, ".git", "objects", commit[:2], commit[2:])
	require.FileExists(t, sourceObject)

	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)
	require.NoError(t, mgr.EnsureClone(
		t.Context(), "github", "github.com", "testowner", "testrepo", source,
	))

	// A local clone may hardlink loose objects from its source. Corrupt the
	// source object to prove the managed clone owns an independent copy.
	require.NoError(t, os.Chmod(sourceObject, 0o600))
	require.NoError(t, os.WriteFile(sourceObject, []byte("corrupt"), 0o600))

	clonePath := filepath.Join(clonesDir, "github.com", "testowner", "testrepo.git")
	_, err = gitsafe.Runner().Output(t.Context(), clonePath, "cat-file", "-p", commit)
	require.NoError(t, err)
}

func TestIntegrationEnsureCloneInNamespacePartitionsStorage(t *testing.T) {
	remote, _ := setupTestRepo(t)
	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)

	ctx := t.Context()
	err := mgr.EnsureCloneInNamespace(
		ctx, "gitlab", "gitlab", "github.com",
		"testowner", "testrepo", remote,
	)
	require.NoError(t, err)

	namespacedPath := filepath.Join(
		clonesDir, "gitlab", "github.com", "testowner", "testrepo.git",
	)
	assert.DirExists(t, namespacedPath)
	defaultPath := filepath.Join(
		clonesDir, "github.com", "testowner", "testrepo.git",
	)
	assert.NoDirExists(t, defaultPath)
}

func TestIntegrationEnsureClonePartitionsConcurrentRouteReuseByProviderIdentity(t *testing.T) {
	remoteA, workA := setupTestRepo(t)
	remoteB, workB := setupTestRepo(t)
	shaABytes, err := gitsafe.Runner().Output(t.Context(), workA, "rev-parse", "HEAD")
	require.NoError(t, err)
	shaA := strings.TrimSpace(string(shaABytes))
	shaB := commitAndPush(t, workB, "replacement.go", "package replacement\n", "replacement")

	mgr := New(t.TempDir(), nil)
	ctxA := WithRepositoryIdentity(t.Context(), providerplatform.RepositoryIdentity{Key: providerplatform.RepositoryIDKey(1001)})
	ctxB := WithRepositoryIdentity(t.Context(), providerplatform.RepositoryIdentity{Key: providerplatform.RepositoryIDKey(1002)})
	start := make(chan struct{})
	errs := make(chan error, 2)
	var ready sync.WaitGroup
	ready.Add(2)
	for _, clone := range []struct {
		ctx    context.Context
		remote string
	}{{ctxA, remoteA}, {ctxB, remoteB}} {
		go func() {
			ready.Done()
			<-start
			errs <- mgr.EnsureClone(
				clone.ctx, "github", "github.com", "acme", "widget", clone.remote,
			)
		}()
	}
	ready.Wait()
	close(start)
	require.NoError(t, <-errs)
	require.NoError(t, <-errs)

	gotA, err := mgr.RevParse(ctxA, "github", "github.com", "acme", "widget", "HEAD")
	require.NoError(t, err)
	gotB, err := mgr.RevParse(ctxB, "github", "github.com", "acme", "widget", "HEAD")
	require.NoError(t, err)
	assert.Equal(t, shaA, gotA)
	assert.Equal(t, shaB, gotB)
}

func TestIntegrationEnsureCloneValidatedRemovesCloneAfterRouteChange(t *testing.T) {
	remote, _ := setupTestRepo(t)
	mgr := New(t.TempDir(), nil)
	ctx := WithRepositoryIdentity(t.Context(), providerplatform.RepositoryIdentity{Key: providerplatform.RepositoryIDKey(1001)})
	validationErr := errors.New("repository route changed")
	var validations atomic.Int64

	err := mgr.EnsureCloneValidated(
		ctx, "github", "github.com", "acme", "widget", remote,
		func(context.Context) error {
			if validations.Add(1) == 1 {
				return nil
			}
			return validationErr
		},
	)
	require.ErrorIs(t, err, validationErr)
	assert.Equal(t, int64(2), validations.Load())
	clonePath, pathErr := mgr.ClonePathForContext(
		ctx, "github", "github.com", "acme", "widget",
	)
	require.NoError(t, pathErr)
	assert.NoDirExists(t, clonePath)
	assert.NoDirExists(t, clonePath+".removing",
		"invalidation must not leave a renamed-aside clone behind")
}

func TestIntegrationEnsureCloneValidatedRestoresExistingCloneAfterRouteChange(
	t *testing.T,
) {
	remote, work := setupTestRepo(t)
	mgr := New(t.TempDir(), nil)
	ctx := WithRepositoryIdentity(t.Context(), providerplatform.RepositoryIdentity{Key: providerplatform.RepositoryIDKey(1001)})
	require.NoError(t, mgr.EnsureClone(
		ctx, "github", "github.com", "acme", "widget", remote,
	))
	clonePath, err := mgr.ClonePathForContext(
		ctx, "github", "github.com", "acme", "widget",
	)
	require.NoError(t, err)
	originalSHABytes, err := gitsafe.Runner().Output(
		t.Context(), clonePath, "rev-parse", "refs/remotes/origin/main",
	)
	require.NoError(t, err)
	originalSHA := strings.TrimSpace(string(originalSHABytes))
	worktreePath := filepath.Join(t.TempDir(), "linked-worktree")
	run(t, clonePath, "git", "worktree", "add", "-b", "workspace-test",
		worktreePath, "refs/remotes/origin/main")
	run(t, clonePath, "git", "config", "--unset-all", "remote.origin.fetch")
	run(t, clonePath, "git", "config", "--add", "remote.origin.fetch", legacyBranchRefspec)

	newSHA := commitAndPush(t, work, "replacement.go", "package replacement\n", "replacement")
	require.NotEqual(t, originalSHA, newSHA)
	validationErr := errors.New("repository route changed")
	var validations atomic.Int64
	err = mgr.EnsureCloneValidated(
		ctx, "github", "github.com", "acme", "widget", remote,
		func(context.Context) error {
			if validations.Add(1) == 1 {
				return nil
			}
			return validationErr
		},
	)

	require.ErrorIs(t, err, validationErr)
	assert.DirExists(t, clonePath)
	assert.NoDirExists(t, clonePath+".removing")
	restoredSHABytes, err := gitsafe.Runner().Output(
		t.Context(), clonePath, "rev-parse", "refs/remotes/origin/main",
	)
	require.NoError(t, err)
	assert.Equal(t, originalSHA, strings.TrimSpace(string(restoredSHABytes)))
	worktreeSHABytes, err := gitsafe.Runner().Output(t.Context(), worktreePath, "rev-parse", "HEAD")
	require.NoError(t, err)
	assert.Equal(t, originalSHA, strings.TrimSpace(string(worktreeSHABytes)))
	refspecBytes, err := gitsafe.Runner().Output(
		t.Context(), clonePath, "config", "--get-all", "remote.origin.fetch",
	)
	require.NoError(t, err)
	assert.Equal(t, legacyBranchRefspec, strings.TrimSpace(string(refspecBytes)))
}

func TestIntegrationEnsureCloneValidatedRejectsStaleCallerBeforeUnvalidatedFetch(t *testing.T) {
	remote, _ := setupTestRepo(t)
	routes := &blockingRouteResolver{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	mgr := New(t.TempDir(), routes)
	ctx := WithRepositoryIdentity(t.Context(), providerplatform.RepositoryIdentity{Key: providerplatform.RepositoryIDKey(1001)})
	leaderDone := make(chan error, 1)
	go func() {
		leaderDone <- mgr.EnsureClone(
			ctx, "github", "github.com", "acme", "widget", remote,
		)
	}()
	<-routes.started

	validationErr := errors.New("repository route changed")
	validatedDone := make(chan error, 1)
	go func() {
		validatedDone <- mgr.EnsureCloneValidated(
			ctx, "github", "github.com", "acme", "widget", remote,
			func(context.Context) error { return validationErr },
		)
	}()
	select {
	case err := <-validatedDone:
		require.ErrorIs(t, err, validationErr)
	case <-time.After(5 * time.Second):
		require.Fail(t, "stale caller was not rejected before joining clone work")
	}
	close(routes.release)

	require.NoError(t, <-leaderDone)
	// The stale caller never joins or mutates the unvalidated leader's flight.
	clonePath, err := mgr.ClonePathForContext(
		ctx, "github", "github.com", "acme", "widget",
	)
	require.NoError(t, err)
	assert.DirExists(t, clonePath)
}

func TestIntegrationEnsureCloneValidatedStaleFollowerKeepsValidatedClone(t *testing.T) {
	remote, _ := setupTestRepo(t)
	mgr := New(t.TempDir(), nil)
	ctx := WithRepositoryIdentity(t.Context(), providerplatform.RepositoryIdentity{Key: providerplatform.RepositoryIDKey(1001)})

	leaderValidationStarted := make(chan struct{})
	releaseLeaderValidation := make(chan struct{})
	var releaseOnce sync.Once
	releaseLeader := func() {
		releaseOnce.Do(func() { close(releaseLeaderValidation) })
	}
	t.Cleanup(releaseLeader)
	var leaderValidations atomic.Int64
	leaderDone := make(chan error, 1)
	go func() {
		leaderDone <- mgr.EnsureCloneValidated(
			ctx, "github", "github.com", "acme", "widget", remote,
			func(context.Context) error {
				if leaderValidations.Add(1) == 2 {
					close(leaderValidationStarted)
					<-releaseLeaderValidation
				}
				return nil
			},
		)
	}()
	select {
	case <-leaderValidationStarted:
	case <-time.After(5 * time.Second):
		require.Fail(t, "leader did not reach post-fetch validation")
	}
	key := ensureCloneKey(
		cloneNamespaceForContext(ctx, "github"), "github.com", "acme", "widget",
	)

	staleErr := errors.New("repository route changed")
	followerDone := make(chan error, 1)
	go func() {
		followerDone <- mgr.EnsureCloneValidated(
			ctx, "github", "github.com", "acme", "widget", remote,
			func(context.Context) error { return staleErr },
		)
	}()
	select {
	case err := <-followerDone:
		require.ErrorIs(t, err, staleErr)
	case <-time.After(5 * time.Second):
		require.Fail(t, "stale follower was not rejected before joining")
	}
	mgr.ensureMu.Lock()
	flight := mgr.ensureFlights[key]
	waiters := 0
	if flight != nil {
		waiters = flight.waiters
	}
	mgr.ensureMu.Unlock()
	assert.Equal(t, 1, waiters, "stale follower must not join the current flight")
	releaseLeader()

	require.NoError(t, <-leaderDone,
		"the caller whose route still owns the clone must keep using it")
	clonePath, err := mgr.ClonePathForContext(
		ctx, "github", "github.com", "acme", "widget",
	)
	require.NoError(t, err)
	assert.DirExists(t, clonePath,
		"a stale follower must not remove a clone the current route still owns")
	require.Eventually(t, func() bool {
		mgr.ensureMu.Lock()
		defer mgr.ensureMu.Unlock()
		return mgr.ensureFlights[key] == nil
	}, 5*time.Second, time.Millisecond)
}

func TestIntegrationEnsureCloneValidatedRejectsStaleCallerWhileCurrentCallerValidates(t *testing.T) {
	remote, _ := setupTestRepo(t)
	mgr := New(t.TempDir(), nil)
	ctx := WithRepositoryIdentity(t.Context(), providerplatform.RepositoryIdentity{Key: providerplatform.RepositoryIDKey(1001)})
	require.NoError(t, mgr.EnsureClone(
		ctx, "github", "github.com", "acme", "widget", remote,
	))
	key := ensureCloneKey(
		cloneNamespaceForContext(ctx, "github"), "github.com", "acme", "widget",
	)
	clonePath, err := mgr.ClonePathForContext(
		ctx, "github", "github.com", "acme", "widget",
	)
	require.NoError(t, err)

	currentValidationStarted := make(chan struct{})
	releaseCurrentValidation := make(chan struct{})
	var releaseOnce sync.Once
	releaseCurrent := func() {
		releaseOnce.Do(func() { close(releaseCurrentValidation) })
	}
	t.Cleanup(releaseCurrent)
	currentDone := make(chan error, 1)
	go func() {
		currentDone <- mgr.EnsureCloneValidated(
			ctx, "github", "github.com", "acme", "widget", remote,
			func(context.Context) error {
				mgr.ensureMu.Lock()
				flight := mgr.ensureFlights[key]
				validatingJoinedCaller := flight != nil && flight.complete
				mgr.ensureMu.Unlock()
				if validatingJoinedCaller {
					close(currentValidationStarted)
					<-releaseCurrentValidation
				}
				return nil
			},
		)
	}()

	select {
	case <-currentValidationStarted:
	case <-time.After(5 * time.Second):
		require.Fail(t, "current caller validation ran after its flight was released")
	}

	staleErr := errors.New("repository route changed")
	var staleValidations atomic.Int64
	staleDone := make(chan error, 1)
	go func() {
		staleDone <- mgr.EnsureCloneValidated(
			ctx, "github", "github.com", "acme", "widget", remote,
			func(context.Context) error {
				staleValidations.Add(1)
				return staleErr
			},
		)
	}()
	select {
	case err := <-staleDone:
		require.ErrorIs(t, err, staleErr)
	case <-time.After(5 * time.Second):
		require.Fail(t, "stale caller was not rejected before joining clone work")
	}
	assert.Equal(t, int64(1), staleValidations.Load())
	assert.DirExists(t, clonePath,
		"a stale caller must not remove the current caller's validated clone")
	select {
	case err := <-currentDone:
		require.Fail(t, "current caller returned before validation was released", "%v", err)
	default:
	}

	releaseCurrent()
	require.NoError(t, <-currentDone)
}

func TestIntegrationEnsureCloneUnlessStaleRefetchesOnce(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	remote, work := setupTestRepo(t)
	mgr := New(t.TempDir(), nil)
	ctx := t.Context()

	fetched, release := make(chan struct{}), make(chan struct{})
	var validations atomic.Int64
	starterDone := make(chan error, 1)
	go func() {
		starterDone <- mgr.EnsureCloneValidated(
			ctx, "github", "github.com", "acme", "widget", remote,
			func(context.Context) error {
				// The second validation runs after the fetch, inside the shared slot.
				if validations.Add(1) == 2 {
					close(fetched)
					<-release
				}
				return nil
			},
		)
	}()
	select {
	case <-fetched:
	case err := <-starterDone:
		require.FailNow("starter returned before its fetch was held", "%v", err)
	}
	pushed := commitAndPush(t, work, "late.go", "package example\n", "pushed after the fetch")

	// Followers that are never satisfied must still settle for one newer fetch.
	const followers = 3
	var staleCalls atomic.Int64
	followerDone := make(chan error, followers)
	for range followers {
		go func() {
			followerDone <- mgr.EnsureCloneUnlessStale(ctx, "github", "github.com", "acme", "widget", remote,
				func() bool { staleCalls.Add(1); return true })
		}()
	}
	key := ensureCloneKey(cloneNamespaceForContext(ctx, "github"), "github.com", "acme", "widget")
	require.Eventually(func() bool {
		mgr.ensureMu.Lock()
		defer mgr.ensureMu.Unlock()
		flight := mgr.ensureFlights[key]
		return flight != nil && flight.waiters == followers+1
	}, 5*time.Second, time.Millisecond)
	close(release)
	require.NoError(<-starterDone)
	for range followers {
		require.NoError(<-followerDone)
	}
	require.Equal(int64(followers), staleCalls.Load())
	resolved, err := mgr.ResolveCommit(ctx, "github", "github.com", "acme", "widget", pushed)
	require.NoError(err)
	require.Equal(pushed, resolved)
}

func TestIntegrationEnsureCloneValidatedFollowerRetriesAfterStarterInvalidation(t *testing.T) {
	remote, _ := setupTestRepo(t)
	mgr := New(t.TempDir(), nil)
	ctx := WithRepositoryIdentity(t.Context(), providerplatform.RepositoryIdentity{Key: providerplatform.RepositoryIDKey(1001)})

	followerJoined := make(chan struct{})
	staleErr := errors.New("repository route changed")
	var starterValidations atomic.Int64
	starterDone := make(chan error, 1)
	go func() {
		starterDone <- mgr.EnsureCloneValidated(
			ctx, "github", "github.com", "acme", "widget", remote,
			func(context.Context) error {
				if starterValidations.Add(1) == 2 {
					<-followerJoined
					return staleErr
				}
				return nil
			},
		)
	}()
	key := ensureCloneKey(
		cloneNamespaceForContext(ctx, "github"), "github.com", "acme", "widget",
	)
	require.Eventually(t, func() bool {
		mgr.ensureMu.Lock()
		defer mgr.ensureMu.Unlock()
		return mgr.ensureFlights[key] != nil
	}, 5*time.Second, time.Millisecond)

	var followerValidations atomic.Int64
	followerDone := make(chan error, 1)
	go func() {
		followerDone <- mgr.EnsureCloneValidated(
			ctx, "github", "github.com", "acme", "widget", remote,
			func(context.Context) error {
				followerValidations.Add(1)
				return nil
			},
		)
	}()
	require.Eventually(t, func() bool {
		mgr.ensureMu.Lock()
		defer mgr.ensureMu.Unlock()
		flight := mgr.ensureFlights[key]
		return flight != nil && flight.waiters == 2
	}, 5*time.Second, time.Millisecond)
	close(followerJoined)

	require.ErrorIs(t, <-starterDone, staleErr)
	// A follower whose own route still owns the path must not be rejected
	// because the starter's route lost ownership: it refetches the clone the
	// starter's failed validation removed.
	require.NoError(t, <-followerDone)
	assert.Greater(t, followerValidations.Load(), int64(1),
		"a follower retries and validates the freshly fetched clone")
	clonePath, err := mgr.ClonePathForContext(
		ctx, "github", "github.com", "acme", "widget",
	)
	require.NoError(t, err)
	assert.DirExists(t, clonePath)
}

func TestIntegrationEnsureCloneValidatedCleanupFailureIsNotRetryable(t *testing.T) {
	remote, _ := setupTestRepo(t)
	mgr := New(t.TempDir(), nil)
	ctx := WithRepositoryIdentity(t.Context(), providerplatform.RepositoryIdentity{Key: providerplatform.RepositoryIDKey(1001)})

	cleanupErr := errors.New("remove invalidated clone failed")
	var cleanupCalls atomic.Int64
	mgr.removeCloneAsideForTest = func(string) error {
		cleanupCalls.Add(1)
		return cleanupErr
	}

	followerJoined := make(chan struct{})
	staleErr := errors.New("repository route changed")
	var starterValidations atomic.Int64
	starterDone := make(chan error, 1)
	go func() {
		starterDone <- mgr.EnsureCloneValidated(
			ctx, "github", "github.com", "acme", "widget", remote,
			func(context.Context) error {
				if starterValidations.Add(1) == 2 {
					<-followerJoined
					return staleErr
				}
				return nil
			},
		)
	}()
	key := ensureCloneKey(
		cloneNamespaceForContext(ctx, "github"), "github.com", "acme", "widget",
	)
	require.Eventually(t, func() bool {
		mgr.ensureMu.Lock()
		defer mgr.ensureMu.Unlock()
		return mgr.ensureFlights[key] != nil
	}, 5*time.Second, time.Millisecond)

	var followerValidations atomic.Int64
	followerDone := make(chan error, 1)
	go func() {
		followerDone <- mgr.EnsureCloneValidated(
			ctx, "github", "github.com", "acme", "widget", remote,
			func(context.Context) error {
				followerValidations.Add(1)
				return nil
			},
		)
	}()
	require.Eventually(t, func() bool {
		mgr.ensureMu.Lock()
		defer mgr.ensureMu.Unlock()
		flight := mgr.ensureFlights[key]
		return flight != nil && flight.waiters == 2
	}, 5*time.Second, time.Millisecond)
	close(followerJoined)

	for _, err := range []error{<-starterDone, <-followerDone} {
		require.ErrorIs(t, err, staleErr)
		require.ErrorIs(t, err, cleanupErr)
		var invalidated *cloneValidationError
		require.NotErrorAs(t, err, &invalidated)
	}
	assert.Equal(t, int64(1), cleanupCalls.Load())
	assert.Equal(t, int64(1), followerValidations.Load(),
		"a follower must preflight once but not retry after failed quarantine")
	clonePath, err := mgr.ClonePathForContext(
		ctx, "github", "github.com", "acme", "widget",
	)
	require.NoError(t, err)
	assert.DirExists(t, clonePath,
		"a failed cleanup leaves the possibly contaminated clone in place")
}

func TestWaitEnsureCloneFlightReleasedRejectsMissingFlight(t *testing.T) {
	err := waitEnsureCloneFlightReleased(t.Context(), nil)
	require.EqualError(t, err, "wait for clone flight release: missing flight")
}

// TestEnsureCloneShortCircuitsCanceledContext verifies that a caller
// with an already-canceled context does not start any clone work. The
// pre-check exists so a canceled caller cannot trigger background
// fetches that outlive the request it abandoned.
func TestIntegrationEnsureCloneShortCircuitsCanceledContext(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	remote, _ := setupTestRepo(t)
	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := mgr.EnsureClone(ctx, "github", "github.com", "testowner", "testrepo", remote)
	require.ErrorIs(err, context.Canceled)

	clonePath := filepath.Join(
		clonesDir, "github.com", "testowner", "testrepo.git")
	_, statErr := os.Stat(clonePath)
	assert.True(os.IsNotExist(statErr),
		"no clone directory should be created when ctx is already canceled")
}

// TestEnsureCloneSweepsPartialClone verifies that a previously aborted
// clone attempt — manifesting as a non-empty directory at the clone
// path that lacks the HEAD file — is cleaned out before the retry runs
// git clone --bare. Without the sweep, git refuses to write into the
// non-empty destination and every retry would fail with "destination
// path already exists and is not an empty directory."
func TestIntegrationEnsureCloneSweepsPartialClone(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	remote, _ := setupTestRepo(t)
	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)

	// Simulate a partial clone left behind by a failed attempt: the
	// target directory exists with stray files but no HEAD.
	clonePath := filepath.Join(
		clonesDir, "github.com", "testowner", "testrepo.git")
	require.NoError(os.MkdirAll(clonePath, 0o755))
	require.NoError(os.WriteFile(
		filepath.Join(clonePath, "stray"), []byte("junk"), 0o644))

	require.NoError(mgr.EnsureClone(
		t.Context(), "github", "github.com", "testowner", "testrepo", remote))

	// Verify the partial state was cleaned out and replaced with a
	// real bare clone.
	_, err := os.Stat(filepath.Join(clonePath, "HEAD"))
	require.NoError(err, "real bare clone should exist after sweep")
	_, err = os.Stat(filepath.Join(clonePath, "stray"))
	assert.True(os.IsNotExist(err), "stray file from partial clone should be gone")
}

// TestEnsureCloneInstallsDefaultRefspecs verifies that a fresh clone gets the
// bounded ref families workspace setup needs during background refresh.
func TestIntegrationEnsureCloneInstallsDefaultRefspecs(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	remote, _ := setupTestRepo(t)
	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)

	require.NoError(mgr.EnsureClone(
		t.Context(), "github", "github.com", "testowner", "testrepo", remote))

	clonePath, err := mgr.ClonePath("github", "github.com", "testowner", "testrepo")
	require.NoError(err)
	refspecs := getFetchRefspecs(t, clonePath)
	assert.Contains(refspecs, remoteTrackingRefspec)
	assert.Contains(refspecs, pullRefspec)
	assert.NotContains(refspecs, gitlabMergeRequestRefspec)
	assert.NotContains(refspecs, legacyBranchRefspec)
}

// TestEnsureCloneFetchesNewBranchCommits is the regression test for the bug
// where a merged PR's merge commit was never fetched into the bare clone
// because git clone --bare sets no default fetch refspec.
func TestIntegrationEnsureCloneFetchesNewBranchCommits(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	remote, work := setupTestRepo(t)
	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)

	ctx := t.Context()
	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))

	// Push a new commit to the remote after the initial clone.
	newSHA := commitAndPush(t, work, "second.go", "package main\n", "second")

	// Re-run EnsureClone and verify the new commit is now reachable.
	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))

	got, err := mgr.RevParse(ctx, "github", "github.com", "testowner", "testrepo", newSHA)
	require.NoError(err)
	assert.Equal(newSHA, got)
}

func TestIntegrationEnsureCloneDoesNotRefreshMovedRemoteTags(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	remote, work := setupTestRepo(t)
	initialSHA := gitSHA(t, work, "HEAD")
	run(t, work, "git", "tag", "v1.0.0", initialSHA)
	run(t, work, "git", "push", "origin", "refs/tags/v1.0.0")
	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)

	ctx := t.Context()
	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))

	movedSHA := commitAndPush(t, work, "retag.go", "package main\n", "retag target")
	run(t, work, "git", "tag", "-f", "v1.0.0", movedSHA)
	run(t, work, "git", "push", "--force", "origin", "refs/tags/v1.0.0")

	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))

	got, err := mgr.RevParse(ctx, "github", "github.com", "testowner", "testrepo", "refs/tags/v1.0.0")
	require.NoError(err)
	assert.Equal(initialSHA, got)
	_, err = mgr.RevParse(ctx, "github", "github.com", "testowner", "testrepo", movedSHA)
	require.NoError(err)
}

func TestIntegrationEnsureCloneDoesNotFetchGitLabMergeRequestHeadsByDefault(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	remote, work := setupTestRepo(t)
	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)

	ctx := t.Context()
	require.NoError(mgr.EnsureClone(
		ctx, "gitlab", "gitlab.com", "testowner", "testrepo", remote))

	require.NoError(os.WriteFile(
		filepath.Join(work, "gitlab-mr.go"), []byte("package main\n"), 0o644,
	))
	run(t, work, "git", "add", ".")
	run(t, work, "git", "commit", "-m", "gitlab mr head")
	out, err := gitsafe.Runner().Output(t.Context(), work, "rev-parse", "HEAD")
	require.NoError(err)
	headSHA := strings.TrimSpace(string(out))
	run(t, work, "git", "push", "origin", "HEAD:refs/merge-requests/17/head")

	require.NoError(mgr.EnsureClone(
		ctx, "gitlab", "gitlab.com", "testowner", "testrepo", remote))

	clonePath, err := mgr.ClonePath("gitlab", "gitlab.com", "testowner", "testrepo")
	require.NoError(err)
	got, err := gitsafe.Runner().Output(
		t.Context(), clonePath, "rev-parse", "refs/merge-requests/17/head",
	)
	require.Error(err)
	assert.NotContains(strings.TrimSpace(string(got)), headSHA)
}

// TestEnsureCloneMigratesBrokenClone simulates a clone created by the
// previous version of cloneBare (only pull refspec, no remote-tracking
// refspec) and verifies ensureRefspecs migrates it so branch fetches
// work again.
func TestIntegrationEnsureCloneMigratesBrokenClone(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	remote, work := setupTestRepo(t)
	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)

	ctx := t.Context()
	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))

	// Simulate a pre-fix clone: unset all fetch refspecs, then add only
	// the pull refspec back. This matches the state created by the old
	// cloneBare which never installed a branch refspec.
	clonePath, err := mgr.ClonePath("github", "github.com", "testowner", "testrepo")
	require.NoError(err)
	run(t, clonePath, "git", "config", "--unset-all", "remote.origin.fetch")
	run(t, clonePath, "git", "config", "--add",
		"remote.origin.fetch", "+refs/pull/*/head:refs/pull/*/head")
	refspecs := getFetchRefspecs(t, clonePath)
	require.NotContains(refspecs, remoteTrackingRefspec)
	require.Contains(refspecs, pullRefspec)

	// Push a new commit that would be invisible without the remote-tracking
	// refspec.
	newSHA := commitAndPush(t, work, "third.go", "package main\n", "third")

	// Next EnsureClone should re-add the remote-tracking refspec and fetch
	// the commit.
	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))

	refspecs = getFetchRefspecs(t, clonePath)
	assert.Contains(refspecs, remoteTrackingRefspec)
	assert.Contains(refspecs, pullRefspec)
	assert.NotContains(refspecs, gitlabMergeRequestRefspec)
	assert.NotContains(refspecs, legacyBranchRefspec)

	got, err := mgr.RevParse(ctx, "github", "github.com", "testowner", "testrepo", newSHA)
	require.NoError(err)
	assert.Equal(newSHA, got)
}

// TestEnsureCloneRemovesLegacyBranchRefspec verifies that legacy clones stop
// fetching origin branches into refs/heads/*, which would collide with a
// workspace checking out the PR branch name locally.
func TestIntegrationEnsureCloneRemovesLegacyBranchRefspec(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	remote, _ := setupTestRepo(t)
	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)

	ctx := t.Context()
	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))

	clonePath, err := mgr.ClonePath("github", "github.com", "testowner", "testrepo")
	require.NoError(err)
	run(t, clonePath, "git", "config", "--add",
		"remote.origin.fetch", legacyBranchRefspec)
	run(t, clonePath, "git", "config", "--add",
		"remote.origin.fetch", gitlabMergeRequestRefspec)
	refspecs := getFetchRefspecs(t, clonePath)
	require.Contains(refspecs, legacyBranchRefspec)
	require.Contains(refspecs, gitlabMergeRequestRefspec)

	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))

	refspecs = getFetchRefspecs(t, clonePath)
	assert.Contains(refspecs, remoteTrackingRefspec)
	assert.Contains(refspecs, pullRefspec)
	assert.NotContains(refspecs, gitlabMergeRequestRefspec)
	assert.NotContains(refspecs, legacyBranchRefspec)
}

// TestEnsureCloneMigratesCloneWithNoRefspec covers a clone that has no
// fetch refspec at all (the state left by a vanilla `git clone --bare`
// before any kenn-forge-specific refspec was added). In that case
// `git config --get-all remote.origin.fetch` exits 1, which must not
// short-circuit ensureRefspecs.
func TestIntegrationEnsureCloneMigratesCloneWithNoRefspec(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	remote, work := setupTestRepo(t)
	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)

	ctx := t.Context()
	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))

	// Remove every fetch refspec so the key is entirely unset, matching
	// the state of a clone that was created by an older code path which
	// did not install any refspec.
	clonePath, err := mgr.ClonePath("github", "github.com", "testowner", "testrepo")
	require.NoError(err)
	run(t, clonePath, "git", "config", "--unset-all", "remote.origin.fetch")
	refspecs := getFetchRefspecs(t, clonePath)
	require.Empty(refspecs)

	// Push a new commit that would be invisible without the remote-tracking
	// refspec.
	newSHA := commitAndPush(t, work, "fourth.go", "package main\n", "fourth")

	// Next EnsureClone should install both refspecs and fetch the commit.
	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))

	refspecs = getFetchRefspecs(t, clonePath)
	assert.Contains(refspecs, remoteTrackingRefspec)
	assert.Contains(refspecs, pullRefspec)
	assert.NotContains(refspecs, gitlabMergeRequestRefspec)
	assert.NotContains(refspecs, legacyBranchRefspec)

	got, err := mgr.RevParse(ctx, "github", "github.com", "testowner", "testrepo", newSHA)
	require.NoError(err)
	assert.Equal(newSHA, got)
}

// TestEnsureCloneRestoresOriginHead verifies that EnsureClone leaves the
// remote default-branch symref available as refs/remotes/origin/HEAD.
// Issue workspaces start from origin/HEAD, so older clones that lack that
// symref would otherwise fail to create a worktree.
func TestIntegrationEnsureCloneRestoresOriginHead(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	remote, _ := setupTestRepo(t)
	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)

	ctx := t.Context()
	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))

	clonePath, err := mgr.ClonePath("github", "github.com", "testowner", "testrepo")
	require.NoError(err)
	run(t, clonePath, "git", "symbolic-ref", "--delete", "refs/remotes/origin/HEAD")
	_, err = gitsafe.Runner().Output(t.Context(), clonePath, "symbolic-ref", "refs/remotes/origin/HEAD")
	require.Error(err)

	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))

	headRef := gitSymbolicRef(
		t, clonePath, "refs/remotes/origin/HEAD",
	)
	assert.Equal("refs/remotes/origin/main", headRef)
}

func TestIntegrationEnsureCloneRepairsStaleOriginHead(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	remote, _ := setupTestRepo(t)
	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)

	ctx := t.Context()
	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))

	clonePath, err := mgr.ClonePath("github", "github.com", "testowner", "testrepo")
	require.NoError(err)
	run(t, clonePath, "git", "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/master")
	assert.Equal("refs/remotes/origin/master", gitSymbolicRef(
		t, clonePath, "refs/remotes/origin/HEAD",
	))

	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))

	headRef := gitSymbolicRef(
		t, clonePath, "refs/remotes/origin/HEAD",
	)
	assert.Equal("refs/remotes/origin/main", headRef)
}

func TestIntegrationEnsureCloneToleratesUnresolvedRemoteHead(t *testing.T) {
	require := require.New(t)

	remote, _ := setupTestRepo(t)
	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)

	ctx := t.Context()
	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))

	run(t, remote, "git", "symbolic-ref", "HEAD", "refs/heads/missing")

	require.NoError(mgr.EnsureClone(
		ctx, "github", "github.com", "testowner", "testrepo", remote))
}

// getFetchRefspecs returns the current fetch refspecs configured for the
// "origin" remote in a bare clone. Returns an empty slice when the key
// is unset; `git config --get-all` signals that with exit code 1.
func getFetchRefspecs(t *testing.T, clonePath string) []string {
	t.Helper()
	out, err := gitsafe.Runner().Output(t.Context(), clonePath,
		"config", "--get-all", "remote.origin.fetch")
	if err != nil {
		if gitcmd.IsExitCode(err, 1) {
			return nil // key unset
		}
		require.NoError(t, err)
	}
	var result []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			result = append(result, line)
		}
	}
	return result
}

func gitSymbolicRef(t *testing.T, dir, ref string) string {
	t.Helper()
	out, err := gitsafe.Runner().Output(t.Context(), dir, "symbolic-ref", ref)
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}

func TestIntegrationEnsureCloneIgnoresInheritedGitEnv(t *testing.T) {
	remote, _ := setupTestRepo(t)
	clonesDir := t.TempDir()
	mgr := New(clonesDir, nil)

	// Worktree/index vars
	t.Setenv("GIT_WORK_TREE", t.TempDir())
	t.Setenv("GIT_DIR", "")
	t.Setenv("GIT_INDEX_FILE", filepath.Join(t.TempDir(), "index"))
	t.Setenv("GIT_OBJECT_DIRECTORY", t.TempDir())
	t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", t.TempDir())
	// Config injection vars
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "http.extraHeader")
	t.Setenv("GIT_CONFIG_VALUE_0", "X-Bad: injected")
	t.Setenv("GIT_CONFIG_PARAMETERS", "'http.extraHeader=X-Bad: injected'")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	// Credential/interactive helpers
	t.Setenv("GIT_ASKPASS", "/bin/false")
	t.Setenv("GIT_SSH_COMMAND", "/bin/false")
	t.Setenv("SSH_ASKPASS", "/bin/false")

	err := mgr.EnsureClone(t.Context(), "github", "github.com", "testowner", "testrepo", remote)
	require.NoError(t, err)
}

func TestIntegrationRepoBrowserClonePartitionsRouteReuseByProviderIdentity(t *testing.T) {
	remoteA, workA := setupTestRepo(t)
	remoteB, workB := setupTestRepo(t)
	shaABytes, err := gitsafe.Runner().Output(t.Context(), workA, "rev-parse", "HEAD")
	require.NoError(t, err)
	shaA := strings.TrimSpace(string(shaABytes))
	shaB := commitAndPush(t, workB, "replacement.go", "package replacement\n", "replacement")

	mgr := New(t.TempDir(), nil)
	refA := RepoBrowserRepoRef{
		Provider: "github", Host: "github.com",
		Owner: "acme", Name: "widget", RepoPath: "acme/widget",
		Key: providerplatform.RepositoryIDKey(1001), RemoteURL: remoteA,
	}
	refB := RepoBrowserRepoRef{
		Provider: "github", Host: "github.com",
		Owner: "acme", Name: "widget", RepoPath: "acme/widget",
		Key: providerplatform.RepositoryIDKey(1002), RemoteURL: remoteB,
	}
	require.NoError(t, mgr.EnsureRepoBrowserClone(t.Context(), refA))
	require.NoError(t, mgr.EnsureRepoBrowserClone(t.Context(), refB))

	pathA, err := mgr.repoBrowserClonePath(refA)
	require.NoError(t, err)
	pathB, err := mgr.repoBrowserClonePath(refB)
	require.NoError(t, err)
	require.NotEqual(t, pathA, pathB,
		"distinct repository identities sharing a path must not share browser clone storage")
	gotA, err := gitsafe.Runner().Output(t.Context(), pathA, "rev-parse", "HEAD")
	require.NoError(t, err)
	gotB, err := gitsafe.Runner().Output(t.Context(), pathB, "rev-parse", "HEAD")
	require.NoError(t, err)
	assert.Equal(t, shaA, strings.TrimSpace(string(gotA)))
	assert.Equal(t, shaB, strings.TrimSpace(string(gotB)))
}

func TestIntegrationClonesForContextListsEveryRouteOfOneIdentity(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	remote, _ := setupTestRepo(t)
	mgr := New(t.TempDir(), nil)
	ctx := WithRepositoryIdentity(t.Context(), providerplatform.RepositoryIdentity{Key: providerplatform.RepositoryIDKey(1001)})
	otherCtx := WithRepositoryIdentity(t.Context(), providerplatform.RepositoryIdentity{Key: providerplatform.RepositoryIDKey(1002)})

	require.NoError(mgr.EnsureClone(
		ctx, "gitlab", "gitlab.example.com", "platform/tools", "widget", remote,
	))
	require.NoError(mgr.EnsureClone(
		ctx, "gitlab", "gitlab.example.com", "platform", "widget-old", remote,
	))
	require.NoError(mgr.EnsureClone(
		otherCtx, "gitlab", "gitlab.example.com", "platform", "gadget", remote,
	))
	require.NoError(mgr.EnsureClone(
		t.Context(), "gitlab", "gitlab.example.com", "platform", "unscoped", remote,
	))
	notClone, err := mgr.ClonePathForContext(
		ctx, "gitlab", "gitlab.example.com", "platform", "empty",
	)
	require.NoError(err)
	require.NoError(os.MkdirAll(notClone, 0o755))

	currentPath, err := mgr.ClonePathForContext(
		ctx, "gitlab", "gitlab.example.com", "platform/tools", "widget",
	)
	require.NoError(err)
	oldPath, err := mgr.ClonePathForContext(
		ctx, "gitlab", "gitlab.example.com", "platform", "widget-old",
	)
	require.NoError(err)

	clones, err := mgr.ClonesForContext(ctx, "gitlab")
	require.NoError(err)
	assert.ElementsMatch([]CloneLocation{
		{Host: "gitlab.example.com", Owner: "platform/tools", Name: "widget", Path: currentPath},
		{Host: "gitlab.example.com", Owner: "platform", Name: "widget-old", Path: oldPath},
	}, clones)

	unscoped, err := mgr.ClonesForContext(t.Context(), "gitlab")
	require.NoError(err)
	assert.Nil(unscoped, "route-keyed storage cannot be enumerated per repository")

	missing, err := mgr.ClonesForContext(WithRepositoryIdentity(t.Context(), providerplatform.RepositoryIdentity{Key: providerplatform.RepositoryIDKey(1003)}), "gitlab")
	require.NoError(err)
	assert.Empty(missing)
}

func TestIntegrationUserTemplateDir(t *testing.T) {
	source := gitfixture.NewRepository(t, false)
	gitfixture.Run(t, source.Dir, "config", "init.templateDir", "repository-local")
	t.Chdir(source.Dir)
	for _, tc := range []struct {
		name, value                      string
		present, include, xdg, malformed bool
	}{
		{name: "absent"},
		{name: "empty", present: true},
		{name: "spaces", value: "~/git template", present: true},
		{name: "path bytes", value: "~/git template \n", present: true},
		{name: "include", value: "~/included template", present: true, include: true},
		{name: "xdg", value: "~/xdg template", present: true, xdg: true},
		{name: "malformed", malformed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			home := gitfixture.ScratchDir(t)
			xdg := filepath.Join(home, "xdg")
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", xdg)
			user := gitsafe.UserConfigRunner(t, home, xdg)
			configPath := filepath.Join(home, ".gitconfig")
			if tc.xdg {
				configPath = filepath.Join(xdg, "git", "config")
				require.NoError(os.MkdirAll(filepath.Dir(configPath), 0o755))
			}
			if tc.include {
				_, _, err := user.Run(t.Context(), home, nil, "config", "--global", "include.path", "included.config")
				require.NoError(err)
				configPath = filepath.Join(home, "included.config")
			}
			if tc.present {
				_, _, err := user.Run(t.Context(), home, nil, "config", "--file", configPath, "init.templateDir", tc.value)
				require.NoError(err)
			}
			if tc.malformed {
				require.NoError(os.WriteFile(configPath, []byte("[invalid\n"), 0o600))
			}
			// Neither inherited overrides nor repository-local settings select the template.
			t.Setenv("GIT_TEMPLATE_DIR", filepath.Join(home, "injected"))
			t.Setenv("GIT_CONFIG_COUNT", "1")
			t.Setenv("GIT_CONFIG_KEY_0", "init.templateDir")
			t.Setenv("GIT_CONFIG_VALUE_0", "injected")
			t.Setenv("GIT_CONFIG_PARAMETERS", "'init.templateDir=injected'")
			t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
			got, err := userTemplateDir(t.Context())
			if tc.malformed {
				require.ErrorContains(err, "read user Git template directory")
				return
			}
			require.NoError(err)
			if !tc.present {
				assert.Nil(t, got)
				return
			}
			require.NotNil(got)
			want := tc.value
			if relative, ok := strings.CutPrefix(want, "~/"); ok {
				want = filepath.Join(home, relative)
			}
			assert.Equal(t, want, *got)
		})
	}
}

func TestIntegrationEnsureCloneTemplateBoundaries(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	source := gitfixture.NewRepository(t, false)
	home := gitfixture.ScratchDir(t)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	user := gitsafe.UserConfigRunner(t, home, os.Getenv("XDG_CONFIG_HOME"))
	template := filepath.Join(home, "template")
	require.NoError(os.MkdirAll(filepath.Join(template, "hooks"), 0o755))
	hookPath := filepath.Join(template, "hooks", "pre-commit")
	require.NoError(os.WriteFile(hookPath, []byte("original template"), 0o644))
	for key, value := range map[string]string{
		"init.templateDir":    template,
		"core.hooksPath":      filepath.Join(home, "other-hooks"),
		"protocol.file.allow": "never",
	} {
		_, _, err := user.Run(t.Context(), home, nil, "config", "--global", key, value)
		require.NoError(err)
	}
	mgr := New(gitfixture.ScratchDir(t), nil)
	t.Cleanup(mgr.Wait)
	require.NoError(mgr.EnsureClone(t.Context(), "github", "github.com", "acme", "widgets", source.Dir))
	clone, err := mgr.ClonePath("github", "github.com", "acme", "widgets")
	require.NoError(err)
	_, _, err = gitsafe.Runner().Run(t.Context(), clone, nil, "config", "--local", "--get", "core.hooksPath")
	assert.True(gitcmd.IsExitCode(err, 1), "unrelated global config must not be copied")
	require.NoError(os.WriteFile(hookPath, []byte("changed template"), 0o644))
	require.NoError(mgr.EnsureClone(t.Context(), "github", "github.com", "acme", "widgets", source.Dir))
	got, err := os.ReadFile(filepath.Join(clone, "hooks", "pre-commit"))
	require.NoError(err)
	assert.Equal("original template", string(got))
	repo := RepoBrowserRepoRef{Provider: "github", Host: "github.com", Owner: "acme", Name: "widgets", RepoPath: "acme/widgets", RemoteURL: source.Dir}
	require.NoError(mgr.EnsureRepoBrowserClone(t.Context(), repo))
	browser, err := mgr.repoBrowserClonePath(repo)
	require.NoError(err)
	assert.Equal(clone, browser)
	// Neither existing managed clones nor browser refreshes read the template again.
	require.NoError(os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[invalid\n"), 0o600))
	require.NoError(mgr.EnsureClone(t.Context(), "github", "github.com", "acme", "widgets", source.Dir))
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	got, err = os.ReadFile(filepath.Join(browser, "hooks", "pre-commit"))
	require.NoError(err)
	assert.Equal("original template", string(got))
	err = mgr.EnsureClone(t.Context(), "github", "github.com", "acme", "new-clone", source.Dir)
	require.ErrorContains(err, "read user Git template directory")
}

func TestIntegrationRecoveryWithLiveGitProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX reference-transaction hook")
	}
	for _, tc := range []struct {
		name                 string
		lockBeforeStart      bool
		lockCreatedByProcess bool
		fetchFails           bool
		checkActiveLock      bool
		start                func(*testing.T, context.Context, string, string) (heldGitProcess, string)
	}{
		{
			name:                 "managed workspace fetch owns the reported lock",
			lockCreatedByProcess: true,
			fetchFails:           true,
			checkActiveLock:      true,
			start: func(t *testing.T, ctx context.Context, clone, lock string) (heldGitProcess, string) {
				t.Helper()
				return holdWorkspaceFetch(t, ctx, clone, lock, "fetch", "origin")
			},
		},
		{
			name:            "Git started after the lock",
			lockBeforeStart: true,
			start: func(t *testing.T, ctx context.Context, clone, lock string) (heldGitProcess, string) {
				t.Helper()
				otherLock := filepath.Join(filepath.Dir(filepath.Dir(lock)), "other", "main.lock")
				return holdWorkspaceFetch(t, ctx, clone, otherLock, "fetch", "--refmap=", "origin", "+refs/heads/main:refs/remotes/other/main")
			},
		},
		{
			name: "Git in another repository",
			start: func(t *testing.T, ctx context.Context, clone, _ string) (heldGitProcess, string) {
				t.Helper()
				otherRemote, otherSource := setupTestRepo(t)
				other := filepath.Join(t.TempDir(), "other")
				run(t, filepath.Dir(other), "git", "clone", otherRemote, other)
				commitAndPush(t, otherSource, "other.txt", "other\n", "other")
				return holdGitCommand(t, ctx, gitsafe.Runner(), other, "-c", "custom.option=value", "fetch", "origin"), ""
			},
		},
		{
			name: "clone to another destination",
			start: func(t *testing.T, ctx context.Context, clone, _ string) (heldGitProcess, string) {
				t.Helper()
				otherRemote, _ := setupTestRepo(t)
				dest := filepath.Join(t.TempDir(), "other.git")
				return holdGitCommand(t, ctx, gitsafe.Runner(), t.TempDir(), "clone", "--depth=1", otherRemote, dest), ""
			},
		},
		{
			name: "live object reader",
			start: func(t *testing.T, ctx context.Context, clone, _ string) (heldGitProcess, string) {
				t.Helper()
				return holdGitObjectReader(t, ctx, clone), ""
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote, work := setupTestRepo(t)
			mgr := New(t.TempDir(), nil)
			t.Cleanup(mgr.Wait)
			ctx := t.Context()
			require.NoError(t, mgr.EnsureClone(ctx, "github", "github.com", "acme", "widget", remote))
			clone, err := mgr.ClonePath("github", "github.com", "acme", "widget")
			require.NoError(t, err)
			commitAndPush(t, work, "new.txt", "new\n", "new")
			lock := filepath.Join(clone, "refs/remotes/origin/main.lock")
			if tc.lockBeforeStart {
				require.NoError(t, os.WriteFile(lock, nil, 0o644))
				old := time.Now().Add(-time.Minute)
				require.NoError(t, os.Chtimes(lock, old, old))
			}
			live, activeLock := tc.start(t, ctx, clone, lock)
			inspectOnlyProcess(t, live.pid)
			if !tc.lockBeforeStart && !tc.lockCreatedByProcess {
				require.NoError(t, os.WriteFile(lock, nil, 0o644))
			}
			fetchErr := mgr.EnsureClone(ctx, "github", "github.com", "acme", "widget", remote)
			if tc.fetchFails {
				require.Error(t, fetchErr)
			} else {
				require.NoError(t, fetchErr)
			}
			if tc.checkActiveLock {
				_, err := os.Stat(activeLock)
				require.NoError(t, err)
			}
			live.release()
			require.NoError(t, live.wait())
		})
	}
}

// inspectOnlyProcess hides every other process on the machine from lock
// recovery. Recovery keeps a lock when it cannot identify a running Git
// process, and other tests run Git at the same time.
func inspectOnlyProcess(t *testing.T, pid int32) {
	t.Helper()
	list := listProcesses
	t.Cleanup(func() { listProcesses = list })
	listProcesses = func(ctx context.Context) ([]int32, error) {
		pids, err := list(ctx)
		return slices.DeleteFunc(pids, func(other int32) bool { return other != pid }), err
	}
}

type heldGitProcess struct {
	pid     int32
	release func()
	wait    func() error
}

func holdWorkspaceFetch(t *testing.T, ctx context.Context, clone, lock string, args ...string) (heldGitProcess, string) {
	t.Helper()
	workspace := filepath.Join(t.TempDir(), "workspace")
	run(t, clone, "git", "worktree", "add", "-b", "workspace", workspace, "refs/remotes/origin/main")
	return holdGitCommand(t, ctx, gitsafe.Runner(), workspace, args...), lock
}

func holdGitCommand(t *testing.T, ctx context.Context, runner gitcmd.Runner, cwd string, args ...string) heldGitProcess {
	t.Helper()
	gate := t.TempDir()
	started, release := filepath.Join(gate, "started"), filepath.Join(gate, "release")
	hook := "#!/bin/sh\nif [ \"$1\" = prepared ]; then\n: > '" + started + "'\nwhile [ ! -f '" + release + "' ]; do sleep 0.01; done\nfi\n"
	require.NoError(t, os.WriteFile(filepath.Join(gate, "reference-transaction"), []byte(hook), 0o700))
	args = append([]string{"-c", "core.hooksPath=" + gate}, args...)
	cmd := runner.Command(ctx, cwd, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Start())
	done := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		if err != nil {
			err = fmt.Errorf("git process: %w: %s", err, stderr.String())
		}
		done <- err
	}()
	var once sync.Once
	unblock := func() { once.Do(func() { _ = os.WriteFile(release, nil, 0o600) }) }
	var joined sync.Once
	var processErr error
	wait := func() error { joined.Do(func() { processErr = <-done }); return processErr }
	t.Cleanup(func() { unblock(); _ = wait() })
	require.Eventually(t, func() bool { _, err := os.Stat(started); return err == nil }, 10*time.Second, 10*time.Millisecond)
	return heldGitProcess{pid: int32(cmd.Process.Pid), release: unblock, wait: wait}
}

func holdGitObjectReader(t *testing.T, ctx context.Context, clone string) heldGitProcess {
	t.Helper()
	cmd := gitsafe.Runner().Command(ctx, clone, "cat-file", "--batch")
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var once sync.Once
	stop := func() { once.Do(func() { _ = stdin.Close() }) }
	var joined sync.Once
	var processErr error
	wait := func() error { joined.Do(func() { processErr = <-done }); return processErr }
	t.Cleanup(func() { stop(); _ = wait() })
	_, err = fmt.Fprintln(stdin, "HEAD")
	require.NoError(t, err)
	_, err = bufio.NewReader(stdout).ReadString('\n')
	require.NoError(t, err)
	return heldGitProcess{pid: int32(cmd.Process.Pid), release: stop, wait: wait}
}

func TestIntegrationFetchDiagnosticLocaleIsCommandScoped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX reference-transaction hook")
	}
	t.Setenv("LC_ALL", "C.UTF-8")
	remote, work := setupTestRepo(t)
	mgr := New(t.TempDir(), nil)
	t.Cleanup(mgr.Wait)
	ctx := t.Context()
	require.NoError(t, mgr.EnsureClone(ctx, "github", "github.com", "acme", "widget", remote))
	clone, err := mgr.ClonePath("github", "github.com", "acme", "widget")
	require.NoError(t, err)
	marker := filepath.Join(t.TempDir(), "locale")
	hook := "#!/bin/sh\nif [ \"$1\" = prepared ]; then printf '%s\\n' \"$LC_ALL\" >> '" + marker + "'; fi\n"
	require.NoError(t, os.WriteFile(filepath.Join(clone, "hooks", "reference-transaction"), []byte(hook), 0o755))
	commitAndPush(t, work, "new.txt", "new\n", "new")
	require.NoError(t, mgr.EnsureClone(ctx, "github", "github.com", "acme", "widget", remote))
	value, err := os.ReadFile(marker)
	require.NoError(t, err)
	assert.Equal(t, "C", strings.Split(strings.TrimSpace(string(value)), "\n")[0])
	out, err := mgr.gitNetworked(ctx, nil, "github", "github.com", clone, nil, "-c", "alias.check-locale=!printf %s \"$LC_ALL\"; :", "check-locale", "fetch")
	require.NoError(t, err)
	assert.Equal(t, "C.UTF-8", string(out))
}

func TestIntegrationGitProcessRepositoryLocation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX reference-transaction hook")
	}
	for _, mode := range []string{"relative change directory", "git directory", "git directory environment"} {
		t.Run(mode, func(t *testing.T) {
			_, work := setupTestRepo(t)
			gitDir := filepath.Join(work, ".git")
			head := gitSHA(t, work, "HEAD")
			cwd := work
			args := []string{"-c", "user.name=Fixture"}
			runner := gitsafe.Runner()
			switch mode {
			case "relative change directory":
				cwd = filepath.Dir(work)
				args = append(args, "-C", filepath.Base(work))
			case "git directory":
				cwd = t.TempDir()
				args = append(args, "--git-dir="+gitDir)
			case "git directory environment":
				cwd = t.TempDir()
				runner.Env = append(runner.Env, "GIT_DIR="+gitDir)
			}
			args = append(args, "update-ref", "refs/heads/location-test", head)
			live := holdGitCommand(t, t.Context(), runner, cwd, args...)
			p, err := process.NewProcessWithContext(t.Context(), live.pid)
			require.NoError(t, err)
			globalArgs, _, err := gitRepositoryOptions(args)
			require.NoError(t, err)
			other, err := gitProcessUsesOtherRepository(t.Context(), p, gitDir, globalArgs)
			require.NoError(t, err)
			assert.False(t, other)
			other, err = gitProcessUsesOtherRepository(t.Context(), p, t.TempDir(), globalArgs)
			require.NoError(t, err)
			assert.True(t, other)
			live.release()
			require.NoError(t, live.wait())
		})
	}
}

func TestIntegrationEnsureCloneRecoversReportedLocks(t *testing.T) {
	for _, kind := range []string{"multiple refs", "packed refs apostrophe", "unrelated lock"} {
		t.Run(kind, func(t *testing.T) {
			remote, work := setupTestRepo(t)
			if kind == "packed refs apostrophe" {
				run(t, work, "git", "push", "origin", "main:refs/heads/obsolete")
			}
			root := t.TempDir()
			if kind == "packed refs apostrophe" {
				root = filepath.Join(root, "user's clones")
			}
			mgr := New(root, nil)
			t.Cleanup(mgr.Wait)
			ctx := t.Context()
			require.NoError(t, mgr.EnsureClone(ctx, "github", "github.com", "acme", "widget", remote))
			clone, err := mgr.ClonePath("github", "github.com", "acme", "widget")
			require.NoError(t, err)
			if kind == "unrelated lock" {
				if runtime.GOOS == "windows" {
					t.Skip("fixture uses a POSIX reference-transaction hook")
				}
				commitAndPush(t, work, "new.txt", "new\n", "new")
				counter := filepath.Join(t.TempDir(), "attempts")
				hook := "#!/bin/sh\nif [ \"$1\" = prepared ]; then\n echo attempt >> '" + counter + "'\n exit 1\nfi\n"
				require.NoError(t, os.WriteFile(filepath.Join(clone, "hooks", "reference-transaction"), []byte(hook), 0o755))
				lock := filepath.Join(clone, "refs/pull/123/head.lock")
				require.NoError(t, os.MkdirAll(filepath.Dir(lock), 0o755))
				require.NoError(t, os.WriteFile(lock, nil, 0o644))
				require.Error(t, mgr.EnsureClone(ctx, "github", "github.com", "acme", "widget", remote))
				assert.FileExists(t, lock)
				data, err := os.ReadFile(counter)
				require.NoError(t, err)
				assert.Equal(t, 1, strings.Count(string(data), "attempt\n"))
				return
			}
			old := time.Now().Add(-time.Minute)
			if kind == "packed refs apostrophe" {
				run(t, clone, "git", "pack-refs", "--all")
				run(t, work, "git", "push", "origin", ":refs/heads/obsolete")
				lock := filepath.Join(clone, "packed-refs.lock")
				require.NoError(t, os.WriteFile(lock, nil, 0o644))
				require.NoError(t, os.Chtimes(lock, old, old))
				require.NoError(t, mgr.EnsureClone(ctx, "github", "github.com", "acme", "widget", remote))
				_, err = gitsafe.Runner().Output(ctx, clone, "show-ref", "--verify", "refs/remotes/origin/obsolete")
				require.Error(t, err)
				assert.NoFileExists(t, lock)
				return
			}
			want := commitAndPush(t, work, "new.txt", "new\n", "new")
			run(t, work, "git", "push", "origin", "HEAD:refs/heads/feature")
			for _, branch := range []string{"main", "feature"} {
				lock := filepath.Join(clone, "refs/remotes/origin", branch+".lock")
				require.NoError(t, os.WriteFile(lock, nil, 0o644))
				require.NoError(t, os.Chtimes(lock, old, old))
			}
			require.NoError(t, mgr.EnsureClone(ctx, "github", "github.com", "acme", "widget", remote))
			for _, branch := range []string{"main", "feature"} {
				assert.NoFileExists(t, filepath.Join(clone, "refs/remotes/origin", branch+".lock"))
				assert.Equal(t, want, gitSHA(t, clone, "refs/remotes/origin/"+branch))
			}
		})
	}
}

func TestIntegrationEnsureCloneSkipPullRefspecs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("fresh clone skips pull refspec and refs/pull", func(t *testing.T) {
		t.Parallel()
		assert, require := assert.New(t), require.New(t)
		remote, work := setupTestRepo(t)
		run(t, work, "git", "push", "origin", "HEAD:refs/pull/42/head")

		mgr := New(t.TempDir(), nil)
		mgr.SetSkipPullRefspecs(true)
		require.NoError(mgr.EnsureClone(ctx, "github", "github.com", "testowner", "testrepo", remote))

		clonePath, err := mgr.ClonePath("github", "github.com", "testowner", "testrepo")
		require.NoError(err)
		refspecs := getFetchRefspecs(t, clonePath)
		assert.Equal([]string{remoteTrackingRefspec}, refspecs)
		_, err = gitsafe.Runner().Output(ctx, clonePath, "show-ref", "--verify", "refs/pull/42/head")
		require.Error(err, "skip-pull-refspecs must not fetch refs/pull/*")
	})

	t.Run("migrates existing clone by removing pull refspec and pruning stale pull refs", func(t *testing.T) {
		t.Parallel()
		assert, require := assert.New(t), require.New(t)
		remote, work := setupTestRepo(t)
		run(t, work, "git", "push", "origin", "HEAD:refs/pull/42/head")

		clonesDir := t.TempDir()
		defaultMgr := New(clonesDir, nil)
		require.NoError(defaultMgr.EnsureClone(ctx, "github", "github.com", "testowner", "testrepo", remote))
		clonePath, err := defaultMgr.ClonePath("github", "github.com", "testowner", "testrepo")
		require.NoError(err)
		require.Contains(getFetchRefspecs(t, clonePath), pullRefspec)
		_, err = gitsafe.Runner().Output(ctx, clonePath, "show-ref", "--verify", "refs/pull/42/head")
		require.NoError(err)

		workerMgr := New(clonesDir, nil)
		workerMgr.SetSkipPullRefspecs(true)
		run(t, work, "git", "push", "origin", "HEAD:refs/pull/43/head")
		require.NoError(workerMgr.EnsureClone(ctx, "github", "github.com", "testowner", "testrepo", remote))

		assert.Equal([]string{remoteTrackingRefspec}, getFetchRefspecs(t, clonePath))
		for _, ref := range []string{"refs/pull/42/head", "refs/pull/43/head"} {
			_, err = gitsafe.Runner().Output(ctx, clonePath, "show-ref", "--verify", ref)
			require.Error(err, "stale or new %s must not exist after migration", ref)
		}

		// After migration, an explicitly fetched PR head ref is preserved across EnsureClone.
		run(t, work, "git", "push", "origin", "HEAD:refs/pull/99/head")
		require.NoError(workerMgr.FetchMergeRequestHead(ctx, "github", "github.com", "testowner", "testrepo", 99))
		require.NoError(workerMgr.EnsureClone(ctx, "github", "github.com", "testowner", "testrepo", remote))
		_, err = gitsafe.Runner().Output(ctx, clonePath, "show-ref", "--verify", "refs/pull/99/head")
		require.NoError(err)
	})

	t.Run("migration fails closed on lock and retries pruning before unsetting pull refspec", func(t *testing.T) {
		t.Parallel()
		assert, require := assert.New(t), require.New(t)
		remote, work := setupTestRepo(t)
		run(t, work, "git", "push", "origin", "HEAD:refs/pull/42/head")

		clonesDir := t.TempDir()
		defaultMgr := New(clonesDir, nil)
		require.NoError(defaultMgr.EnsureClone(ctx, "github", "github.com", "testowner", "testrepo", remote))
		clonePath, err := defaultMgr.ClonePath("github", "github.com", "testowner", "testrepo")
		require.NoError(err)
		run(t, clonePath, "git", "pack-refs", "--all")

		// Push a new remote PR ref that must not be fetched while migration is blocked.
		run(t, work, "git", "push", "origin", "HEAD:refs/pull/43/head")

		workerMgr := New(clonesDir, nil)
		workerMgr.SetSkipPullRefspecs(true)

		// Lock packed-refs so prunePullRefs fails: EnsureClone must fail before fetching
		// and retain pullRefspec so cleanup retries on the next run.
		packedLock := filepath.Join(clonePath, "packed-refs.lock")
		require.NoError(os.WriteFile(packedLock, nil, 0o600))
		require.ErrorContains(workerMgr.EnsureClone(ctx, "github", "github.com", "testowner", "testrepo", remote), "delete pull refs")
		assert.Contains(getFetchRefspecs(t, clonePath), pullRefspec, "pullRefspec stays until pruning succeeds")
		_, err = gitsafe.Runner().Output(ctx, clonePath, "show-ref", "--verify", "refs/pull/43/head")
		require.Error(err, "blocked migration must not fetch new refs/pull/*")
		require.NoError(os.Remove(packedLock))

		// Lock config so unsetting pullRefspec fails: EnsureClone must still fail closed before fetching.
		configLock := filepath.Join(clonePath, "config.lock")
		require.NoError(os.WriteFile(configLock, nil, 0o600))
		require.ErrorContains(workerMgr.EnsureClone(ctx, "github", "github.com", "testowner", "testrepo", remote), "remove pull refspec")
		_, err = gitsafe.Runner().Output(ctx, clonePath, "show-ref", "--verify", "refs/pull/43/head")
		require.Error(err, "config lock failure must abort before fetching refs/pull/*")
		require.NoError(os.Remove(configLock))

		// Once locks clear, migration finishes cleanly and fetches only branch refs.
		require.NoError(workerMgr.EnsureClone(ctx, "github", "github.com", "testowner", "testrepo", remote))
		assert.Equal([]string{remoteTrackingRefspec}, getFetchRefspecs(t, clonePath))
		for _, ref := range []string{"refs/pull/42/head", "refs/pull/43/head"} {
			_, err = gitsafe.Runner().Output(ctx, clonePath, "show-ref", "--verify", ref)
			require.Error(err, "%s must not exist after retry completes", ref)
		}
	})

	t.Run("migrates vanilla bare clone with no fetch refspec", func(t *testing.T) {
		t.Parallel()
		assert, require := assert.New(t), require.New(t)
		remote, work := setupTestRepo(t)
		run(t, work, "git", "push", "origin", "HEAD:refs/pull/42/head")

		clonesDir := t.TempDir()
		mgr := New(clonesDir, nil)
		mgr.SetSkipPullRefspecs(true)
		clonePath, err := mgr.ClonePath("github", "github.com", "testowner", "testrepo")
		require.NoError(err)
		require.NoError(os.MkdirAll(filepath.Dir(clonePath), 0o755))
		run(t, clonesDir, "git", "clone", "--bare", remote, clonePath)
		require.Empty(getFetchRefspecs(t, clonePath))

		require.NoError(mgr.EnsureClone(ctx, "github", "github.com", "testowner", "testrepo", remote))
		assert.Equal([]string{remoteTrackingRefspec}, getFetchRefspecs(t, clonePath))
		_, err = gitsafe.Runner().Output(ctx, clonePath, "show-ref", "--verify", "refs/pull/42/head")
		require.Error(err)
	})
}
