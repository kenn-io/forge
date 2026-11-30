package gitclone

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/tokenauth"
	providerplatform "go.kenn.io/forge/platform"
)

type blockingRepoBrowserRouteResolver struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *blockingRepoBrowserRouteResolver) SourceForRepo(_, _, _, _ string) tokenauth.Source {
	r.once.Do(func() {
		close(r.started)
		<-r.release
	})
	return nil
}

func (r *blockingRepoBrowserRouteResolver) ReadSourceForRepo(
	platformName, host, owner, name string,
) tokenauth.Source {
	return r.SourceForRepo(platformName, host, owner, name)
}

func (*blockingRepoBrowserRouteResolver) FallbackSource(string) tokenauth.Source { return nil }

type callbackRepoBrowserRouteResolver struct {
	calls  atomic.Int64
	onCall func(int64)
}

func (r *callbackRepoBrowserRouteResolver) SourceForRepo(_, _, _, _ string) tokenauth.Source {
	call := r.calls.Add(1)
	if r.onCall != nil {
		r.onCall(call)
	}
	return nil
}

func (r *callbackRepoBrowserRouteResolver) ReadSourceForRepo(
	platformName, host, owner, name string,
) tokenauth.Source {
	return r.SourceForRepo(platformName, host, owner, name)
}

func (*callbackRepoBrowserRouteResolver) FallbackSource(string) tokenauth.Source { return nil }

func TestRepoBrowserListRefsDisambiguatesBranchAndTag(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)

	mainSHA := gitSHA(t, work, "main")
	commitTestRun(t, work, "git", "checkout", "-b", "release")
	require.NoError(os.WriteFile(filepath.Join(work, "release.txt"), []byte("release\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "release branch")
	branchSHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "push", "origin", "HEAD:refs/heads/release")
	commitTestRun(t, work, "git", "checkout", "main")
	commitTestRun(t, work, "git", "tag", "release", mainSHA)
	commitTestRun(t, work, "git", "push", "origin", "refs/tags/release")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))

	refs, defaultRef, truncated, err := mgr.ListRepoBrowserRefs(t.Context(), repo, "main")
	require.NoError(err)

	assert.Equal(RepoBrowserRefBranch, defaultRef.Type)
	assert.Equal("main", defaultRef.Name)
	assert.Equal(mainSHA, defaultRef.SHA)
	assert.False(truncated)
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "release", SHA: branchSHA})
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "release", SHA: mainSHA})
}

func TestRepoBrowserListRefsCapsLargeRefSets(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	refs := make([]RepoBrowserRef, RepoBrowserRefLimit+1)
	for i := range refs {
		refs[i] = RepoBrowserRef{Type: RepoBrowserRefBranch, Name: fmt.Sprintf("branch-%04d", i), SHA: fmt.Sprintf("%040d", i)}
	}

	capped, truncated := capRepoBrowserRefs(refs)

	assert.True(truncated)
	require.Len(capped, RepoBrowserRefLimit)
	assert.Equal("branch-0000", capped[0].Name)
	assert.Equal(fmt.Sprintf("branch-%04d", RepoBrowserRefLimit-1), capped[len(capped)-1].Name)
}

func TestEnsureRepoBrowserCloneDoesNotFetchTagsForExistingClone(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	mainSHA := gitSHA(t, work, "main")

	commitTestRun(t, work, "git", "tag", "v1.0.0", mainSHA)
	commitTestRun(t, work, "git", "push", "origin", "refs/tags/v1.0.0")
	require.NoError(mgr.EnsureRepoBrowserClone(t.Context(), repo))

	refs, _, truncated, err := mgr.ListRepoBrowserRefs(t.Context(), repo, "main")
	require.NoError(err)
	assert.False(truncated)
	assert.NotContains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "v1.0.0", SHA: mainSHA})
}

func TestEnsureRepoBrowserCloneSkipsPullRefsAndFetchesOnce(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	commitTestRun(t, dir, "git", "init", "--bare", "--initial-branch=main", remote)

	work := filepath.Join(dir, "work")
	commitTestRun(t, dir, "git", "clone", remote, work)
	commitTestRun(t, work, "git", "config", "user.email", "alice@example.com")
	commitTestRun(t, work, "git", "config", "user.name", "Alice")
	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Widgets\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "initial")
	mainSHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "push", "origin", "main")

	commitTestRun(t, work, "git", "checkout", "-b", "release")
	require.NoError(os.WriteFile(filepath.Join(work, "release.txt"), []byte("release\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "release branch")
	releaseSHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "push", "origin", "HEAD:refs/heads/release")

	// Lightweight tag on main and annotated tag on an unbranched commit.
	commitTestRun(t, work, "git", "tag", "v1.0.0", mainSHA)
	commitTestRun(t, work, "git", "checkout", "--detach", mainSHA)
	require.NoError(os.WriteFile(filepath.Join(work, "tagged-only.txt"), []byte("tagged\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "tagged only")
	taggedOnlySHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "tag", "-a", "v1.1.0", "-m", "annotated release", taggedOnlySHA)
	commitTestRun(t, work, "git", "push", "origin", "refs/tags/v1.0.0", "refs/tags/v1.1.0")

	// PR-only commit that is not reachable from any branch or tag.
	commitTestRun(t, work, "git", "checkout", "--detach", mainSHA)
	require.NoError(os.WriteFile(filepath.Join(work, "pr-only.txt"), []byte("pr only\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "pr only")
	prOnlySHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "push", "origin", "HEAD:refs/pull/1/head")

	routes := &callbackRepoBrowserRouteResolver{}
	mgr := New(filepath.Join(dir, "clones"), routes)
	repo := RepoBrowserRepoRef{
		Provider:  "github",
		Host:      "github.com",
		Owner:     "acme",
		Name:      "widgets",
		RepoPath:  "acme/widgets",
		RemoteURL: remote,
	}

	require.NoError(mgr.EnsureRepoBrowserClone(t.Context(), repo))
	assert.Equal(int64(1), routes.calls.Load(), "initial browser clone should run a single networked git clone")

	refs, defaultRef, truncated, err := mgr.ListRepoBrowserRefs(t.Context(), repo, "")
	require.NoError(err)
	assert.False(truncated)
	assert.Equal(RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main", SHA: mainSHA}, defaultRef)
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main", SHA: mainSHA})
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "release", SHA: releaseSHA})
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "v1.0.0", SHA: mainSHA})
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "v1.1.0", SHA: taggedOnlySHA})

	resolvedTagCommit, err := mgr.ResolveRepoBrowserRef(t.Context(), repo, RepoBrowserRef{
		Type: RepoBrowserRefCommit,
		SHA:  taggedOnlySHA,
	})
	require.NoError(err)
	assert.Equal(taggedOnlySHA, resolvedTagCommit.SHA)

	clonePath, err := mgr.repoBrowserClonePath(repo)
	require.NoError(err)
	pullRefsOut, err := mgr.git(t.Context(), clonePath, "for-each-ref", "refs/pull")
	require.NoError(err)
	assert.Empty(strings.TrimSpace(string(pullRefsOut)))
	_, err = mgr.ResolveRepoBrowserRef(t.Context(), repo, RepoBrowserRef{
		Type: RepoBrowserRefCommit,
		SHA:  prOnlySHA,
	})
	require.ErrorIs(err, ErrNotFound)

	fetchOut, err := mgr.git(t.Context(), clonePath, "config", "--get-all", "remote.origin.fetch")
	require.NoError(err)
	assert.Equal([]string{remoteTrackingRefspec}, strings.Fields(string(fetchOut)))

	// A subsequent refresh picks up new branches and tags without fetching refs/pull/*.
	commitTestRun(t, work, "git", "checkout", "-b", "next", mainSHA)
	require.NoError(os.WriteFile(filepath.Join(work, "next.txt"), []byte("next\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "next branch")
	nextSHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "tag", "v2.0.0", nextSHA)
	commitTestRun(t, work, "git", "push", "origin", "HEAD:refs/heads/next", "refs/tags/v2.0.0")
	commitTestRun(t, work, "git", "push", "origin", prOnlySHA+":refs/pull/2/head")

	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	refs, _, _, err = mgr.ListRepoBrowserRefs(t.Context(), repo, "main")
	require.NoError(err)
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "next", SHA: nextSHA})
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "v2.0.0", SHA: nextSHA})

	pullRefsOut, err = mgr.git(t.Context(), clonePath, "for-each-ref", "refs/pull")
	require.NoError(err)
	assert.Empty(strings.TrimSpace(string(pullRefsOut)))
}

func TestRefreshRepoBrowserClonePrunesLegacyPullRefs(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	mainSHA := gitSHA(t, work, "main")

	clonePath, err := mgr.repoBrowserClonePath(repo)
	require.NoError(err)
	_, err = mgr.git(t.Context(), clonePath, "config", "--add", "remote.origin.fetch", pullRefspec)
	require.NoError(err)
	_, err = mgr.git(t.Context(), clonePath, "update-ref", "refs/pull/42/head", mainSHA)
	require.NoError(err)

	require.NoError(mgr.EnsureRepoBrowserClone(t.Context(), repo))
	fetchOut, err := mgr.git(t.Context(), clonePath, "config", "--get-all", "remote.origin.fetch")
	require.NoError(err)
	assert.Equal([]string{remoteTrackingRefspec}, strings.Fields(string(fetchOut)))

	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	pullRefsOut, err := mgr.git(t.Context(), clonePath, "for-each-ref", "refs/pull")
	require.NoError(err)
	assert.Empty(strings.TrimSpace(string(pullRefsOut)))
	fetchOut, err = mgr.git(t.Context(), clonePath, "config", "--get-all", "remote.origin.fetch")
	require.NoError(err)
	assert.Equal([]string{remoteTrackingRefspec}, strings.Fields(string(fetchOut)))
}

func TestRefreshRepoBrowserCloneRequiresGiteaHTTPAcknowledgement(t *testing.T) {
	require := require.New(t)
	root := t.TempDir()
	remote := filepath.Join(root, "acme", "widgets.git")
	require.NoError(os.MkdirAll(filepath.Dir(remote), 0o755))
	commitTestRun(t, root, "git", "init", "--bare", "--initial-branch=main", remote)

	work := filepath.Join(root, "work")
	commitTestRun(t, root, "git", "clone", remote, work)
	commitTestRun(t, work, "git", "config", "user.email", "maintainer@example.test")
	commitTestRun(t, work, "git", "config", "user.name", "Maintainer")
	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Widgets\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "initial")
	commitTestRun(t, work, "git", "push", "origin", "main")
	commitTestRun(t, remote, "git", "update-server-info")

	server := httptest.NewServer(http.FileServer(http.Dir(root)))
	t.Cleanup(server.Close)
	host := strings.TrimPrefix(server.URL, "http://")
	repo := RepoBrowserRepoRef{
		Provider:  "gitea",
		Host:      host,
		Owner:     "acme",
		Name:      "widgets",
		RepoPath:  "acme/widgets",
		RemoteURL: server.URL + "/acme/widgets.git",
	}
	mgr := New(filepath.Join(root, "clones"), nil)

	err := mgr.RefreshRepoBrowserClone(t.Context(), repo)
	require.Error(err)
	require.Contains(err.Error(), "allow_insecure = true")

	mgr.SetAllowInsecureHTTP("gitea", host, true)
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
}

func TestRefreshRepoBrowserClonesRefreshesRegisteredRepos(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	mainSHA := gitSHA(t, work, "main")

	commitTestRun(t, work, "git", "tag", "v1.0.0", mainSHA)
	commitTestRun(t, work, "git", "push", "origin", "refs/tags/v1.0.0")
	mgr.RefreshRepoBrowserClones(t.Context())

	refs, _, truncated, err := mgr.ListRepoBrowserRefs(t.Context(), repo, "main")
	require.NoError(err)
	assert.False(truncated)
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "v1.0.0", SHA: mainSHA})
}

func TestRefreshRepoBrowserClonesUsesSeededExistingClones(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	restarted := New(mgr.baseDir, nil)

	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Updated\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "update readme")
	updatedSHA := gitSHA(t, work, "main")
	commitTestRun(t, work, "git", "push", "origin", "main")

	registered, err := restarted.RegisterExistingRepoBrowserClone(t.Context(), repo)
	require.NoError(err)
	require.True(registered)
	restarted.RefreshRepoBrowserClones(t.Context())

	resolved, err := restarted.ResolveRepoBrowserRef(t.Context(), repo, RepoBrowserRef{
		Type: RepoBrowserRefBranch,
		Name: "main",
	})
	require.NoError(err)
	assert.Equal(updatedSHA, resolved.SHA)
}

func TestRepoBrowserReadContinuesWhileStagingRefreshFetches(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, initialSHA, _ := setupRepoBrowserPendingUpdateTest(t)
	routes := &blockingRepoBrowserRouteResolver{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	restarted := New(mgr.baseDir, routes)
	registered, err := restarted.RegisterExistingRepoBrowserClone(t.Context(), repo)
	require.NoError(err)
	require.True(registered)

	refreshDone := make(chan error, 1)
	go func() {
		refreshDone <- restarted.RefreshRepoBrowserClone(t.Context(), repo)
	}()
	<-routes.started

	readWaiting := make(chan struct{})
	var waitingOnce sync.Once
	restarted.repoBrowserReadWaitingForTest = func(string) {
		waitingOnce.Do(func() { close(readWaiting) })
	}
	type readResult struct {
		blob RepoBrowserBlob
		err  error
	}
	readDone := make(chan readResult, 1)
	go func() {
		blob, err := restarted.ReadRepoBrowserBlob(
			t.Context(), repo,
			RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main"},
			"README.md",
		)
		readDone <- readResult{blob: blob, err: err}
	}()
	select {
	case result := <-readDone:
		require.NoError(result.err)
		assert.Equal("# Widgets\n", result.blob.Content)
	case <-readWaiting:
		require.Fail("read waited for unpublished staging refresh")
	}
	_, err = restarted.ReadRepoBrowserBlob(
		t.Context(), repo,
		RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main"},
		"ONLY_B.md",
	)
	require.ErrorIs(err, ErrNotFound)

	close(routes.release)
	require.NoError(<-refreshDone)
	resolved, err := restarted.ResolveRepoBrowserRef(t.Context(), repo, RepoBrowserRef{
		Type: RepoBrowserRefBranch,
		Name: "main",
	})
	require.NoError(err)
	assert.NotEqual(initialSHA, resolved.SHA)
}

func TestRepoBrowserPublicationWaitsForAdmittedReader(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)

	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Updated\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "update readme")
	commitTestRun(t, work, "git", "push", "origin", "main")

	readAdmitted := make(chan struct{})
	releaseRead := make(chan struct{})
	// Only the first admitted reader parks; sync.Once would also block the
	// refresh's own staging read until the parked reader returns.
	var admitted atomic.Bool
	mgr.repoBrowserAfterReadLockForTest = func(string) {
		if admitted.CompareAndSwap(false, true) {
			close(readAdmitted)
			<-releaseRead
		}
	}
	type readResult struct {
		blob RepoBrowserBlob
		err  error
	}
	readDone := make(chan readResult, 1)
	go func() {
		blob, err := mgr.ReadRepoBrowserBlob(
			t.Context(), repo,
			RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main"},
			"README.md",
		)
		readDone <- readResult{blob: blob, err: err}
	}()
	<-readAdmitted

	refreshDone := make(chan error, 1)
	go func() {
		refreshDone <- mgr.RefreshRepoBrowserClone(t.Context(), repo)
	}()
	barrier := mgr.repoBrowserCloneBarrier(repo)
	require.Eventually(func() bool {
		barrier.mu.Lock()
		defer barrier.mu.Unlock()
		return barrier.waitingWriters > 0
	}, 10*time.Second, 5*time.Millisecond, "publication never queued behind the admitted reader")
	close(releaseRead)

	oldRead := <-readDone
	require.NoError(oldRead.err)
	assert.Equal("# Widgets\n", oldRead.blob.Content)
	require.NoError(<-refreshDone)

	newRead, err := mgr.ReadRepoBrowserBlob(
		t.Context(), repo,
		RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main"},
		"README.md",
	)
	require.NoError(err)
	assert.Equal("# Updated\n", newRead.Content)
}

func TestRepoBrowserFetchErrorsLeavePublishedCloneUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name        string
		offlineCall int64
	}{
		{name: "branch fetch", offlineCall: 1},
		{name: "tag fetch", offlineCall: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			mgr, repo, work := setupRepoBrowserTestRepo(t)
			repo.Key = providerplatform.RepositoryIDKey(1001)
			require.NoError(mgr.EnsureRepoBrowserClone(t.Context(), repo))
			clonePath, err := mgr.repoBrowserClonePath(repo)
			require.NoError(err)
			before := repoBrowserCloneSnapshot(t, clonePath)

			require.NoError(os.WriteFile(filepath.Join(work, "ONLY_B.md"), []byte("only repository B\n"), 0o644))
			commitTestRun(t, work, "git", "add", ".")
			commitTestRun(t, work, "git", "commit", "-m", "replace route with repository B")
			commitTestRun(t, work, "git", "push", "origin", "main")

			remoteOffline := repo.RemoteURL + ".offline"
			var offlineOnce sync.Once
			routes := &callbackRepoBrowserRouteResolver{onCall: func(call int64) {
				if call == tc.offlineCall {
					offlineOnce.Do(func() {
						require.NoError(os.Rename(repo.RemoteURL, remoteOffline))
					})
				}
			}}
			restarted := New(mgr.baseDir, routes)

			require.Error(restarted.RefreshRepoBrowserClone(t.Context(), repo))
			assert.Equal(before, repoBrowserCloneSnapshot(t, clonePath))
			blob, err := restarted.ReadRepoBrowserBlob(
				t.Context(), repo,
				RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main"},
				"README.md",
			)
			require.NoError(err)
			assert.Equal("# Widgets\n", blob.Content)
			_, err = restarted.ReadRepoBrowserBlob(
				t.Context(), repo,
				RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main"},
				"ONLY_B.md",
			)
			require.ErrorIs(err, ErrNotFound)
		})
	}
}

func TestRepoBrowserPublicationFailureRestoresPublishedClone(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, initialSHA, _ := setupRepoBrowserPendingUpdateTest(t)
	clonePath, err := mgr.repoBrowserClonePath(repo)
	require.NoError(err)
	before := repoBrowserCloneSnapshot(t, clonePath)
	publishErr := errors.New("publish staging failed")
	mgr.publishRepoBrowserStagingForTest = func(string, string) error { return publishErr }

	require.ErrorIs(mgr.RefreshRepoBrowserClone(t.Context(), repo), publishErr)
	assert.Equal(before, repoBrowserCloneSnapshot(t, clonePath))
	resolved, err := mgr.ResolveRepoBrowserRef(t.Context(), repo, RepoBrowserRef{
		Type: RepoBrowserRefBranch,
		Name: "main",
	})
	require.NoError(err)
	assert.Equal(initialSHA, resolved.SHA)
}

func TestRepoBrowserBarrierReadAdmissionHonorsContextCancellation(t *testing.T) {
	barrier := newRepoBrowserBarrier()
	require.NoError(t, barrier.lockWrite(t.Context()))
	t.Cleanup(barrier.unlockWrite)
	ctx, cancel := context.WithCancel(t.Context())
	waiting := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		err := barrier.lockRead(ctx, func() { close(waiting) })
		if err == nil {
			barrier.unlockRead()
		}
		done <- err
	}()
	<-waiting
	cancel()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "repo browser read did not abandon blocked barrier admission")
	}
}

func TestEnsureRepoBrowserCloneDoesNotRefreshExistingClone(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	initial := repoBrowserMainRef(t, mgr, repo)

	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Updated\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "update readme")
	updatedSHA := gitSHA(t, work, "main")
	commitTestRun(t, work, "git", "push", "origin", "main")

	require.NoError(mgr.EnsureRepoBrowserClone(t.Context(), repo))
	stale := repoBrowserMainRef(t, mgr, repo)
	assert.Equal(initial.SHA, stale.SHA)

	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	refreshed := repoBrowserMainRef(t, mgr, repo)
	assert.Equal(updatedSHA, refreshed.SHA)
}

func TestRepoBrowserScheduledRefreshContextStaysCancelable(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	_, repo, _ := setupRepoBrowserTestRepo(t)
	mgr := New(filepath.Join(t.TempDir(), "clones-canceled"), nil)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := mgr.RefreshRepoBrowserClone(ctx, repo)
	require.ErrorIs(err, context.Canceled)
	repos := mgr.repoBrowserReposSnapshot()
	assert.Empty(repos)
}

func TestRepoBrowserRequestRefreshWorkDetachesCallerCancellation(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	ctx, cancel := context.WithCancel(t.Context())
	requestWork := repoBrowserRefreshWorkParent(ctx, repoBrowserRefreshDetachCaller)
	scheduledWork := repoBrowserRefreshWorkParent(ctx, repoBrowserRefreshRespectCaller)

	cancel()

	require.NoError(requestWork.Err())
	assert.ErrorIs(scheduledWork.Err(), context.Canceled)
}

func TestRepoBrowserRefreshFetchesTagsWithoutPruning(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	mainSHA := gitSHA(t, work, "main")

	commitTestRun(t, work, "git", "tag", "v1.0.0", mainSHA)
	commitTestRun(t, work, "git", "push", "origin", "refs/tags/v1.0.0")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	refs, _, truncated, err := mgr.ListRepoBrowserRefs(t.Context(), repo, "main")
	require.NoError(err)
	assert.False(truncated)
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "v1.0.0", SHA: mainSHA})

	commitTestRun(t, work, "git", "tag", "-d", "v1.0.0")
	commitTestRun(t, work, "git", "push", "origin", ":refs/tags/v1.0.0")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))

	refs, _, truncated, err = mgr.ListRepoBrowserRefs(t.Context(), repo, "main")
	require.NoError(err)
	assert.False(truncated)
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "v1.0.0", SHA: mainSHA})

	commitTestRun(t, work, "git", "tag", "v1.0.1", mainSHA)
	commitTestRun(t, work, "git", "push", "origin", "refs/tags/v1.0.1")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))

	refs, _, truncated, err = mgr.ListRepoBrowserRefs(t.Context(), repo, "main")
	require.NoError(err)
	assert.False(truncated)
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "v1.0.0", SHA: mainSHA})
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "v1.0.1", SHA: mainSHA})

	require.NoError(os.WriteFile(filepath.Join(work, "retag.txt"), []byte("retag\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "retag target")
	movedSHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "tag", "-f", "v1.0.1", movedSHA)
	commitTestRun(t, work, "git", "push", "origin", "main")
	commitTestRun(t, work, "git", "push", "--force", "origin", "refs/tags/v1.0.1")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))

	refs, _, truncated, err = mgr.ListRepoBrowserRefs(t.Context(), repo, "main")
	require.NoError(err)
	assert.False(truncated)
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "v1.0.0", SHA: mainSHA})
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "v1.0.1", SHA: movedSHA})
}

func TestRepoBrowserRefNamesResolveAsExactRefs(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)

	initialSHA := gitSHA(t, work, "main")
	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("updated\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "move main")
	mainSHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "tag", "release", mainSHA)
	commitTestRun(t, work, "git", "push", "origin", "main", "refs/tags/release")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))

	ref, err := mgr.ResolveRepoBrowserRef(t.Context(), repo, RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main"})
	require.NoError(err)
	assert.Equal(mainSHA, ref.SHA)

	_, err = mgr.ResolveRepoBrowserRef(t.Context(), repo, RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main~1"})
	require.ErrorIs(err, ErrNotFound)

	_, err = mgr.ResolveRepoBrowserRef(t.Context(), repo, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "release^{}"})
	require.ErrorIs(err, ErrNotFound)

	_, err = mgr.ResolveRepoBrowserRef(t.Context(), repo, RepoBrowserRef{Type: RepoBrowserRefCommit, SHA: initialSHA})
	assert.NoError(err)
}

func TestRepoBrowserListTreeReaderStopsAtEntryLimit(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	var input strings.Builder
	for i := range RepoBrowserTreeEntryLimit + 1 {
		_, err := fmt.Fprintf(&input, "100644 blob %040d %d\tfile-%05d.txt\x00", i, i, i)
		require.NoError(err)
	}
	canceled := false

	entries, truncated, err := readRepoBrowserTreeEntries(strings.NewReader(input.String()), func() {
		canceled = true
	})

	require.NoError(err)
	assert.True(truncated)
	assert.True(canceled)
	assert.Len(entries, RepoBrowserTreeEntryLimit)
}

func TestRepoBrowserListTreeIncludesTrackedDotfiles(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	ref := repoBrowserMainRef(t, mgr, repo)

	entries, truncated, err := mgr.ListRepoBrowserTree(t.Context(), repo, ref)
	require.NoError(err)

	var paths []string
	for _, entry := range entries {
		paths = append(paths, entry.Path)
	}
	assert.False(truncated)
	assert.Contains(paths, ".github/workflows/ci.yml")
	assert.Contains(paths, ".gitignore")
	assert.Contains(paths, "README.md")
	assert.Contains(paths, "src/main.go")
	assert.NotContains(paths, ".git")
	assert.Equal(gitSHA(t, work, "main"), ref.SHA)
}

func TestRepoBrowserReadBlobRejectsTraversalAndLargeFiles(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)

	largePath := filepath.Join(work, "large.txt")
	require.NoError(os.WriteFile(largePath, []byte(string(make([]byte, RepoBrowserBlobSizeLimit+1))), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "large file")
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	ref := repoBrowserMainRef(t, mgr, repo)

	_, err := mgr.ReadRepoBrowserBlob(t.Context(), repo, ref, "../secret.txt")
	require.ErrorIs(err, ErrUnsafePath)

	blob, err := mgr.ReadRepoBrowserBlob(t.Context(), repo, ref, "large.txt")
	require.NoError(err)
	assert.True(blob.TooLarge)
	assert.Equal(int64(RepoBrowserBlobSizeLimit+1), blob.Size)
	assert.Empty(blob.Content)
}

func TestRepoBrowserLastChangedBatchCapsPaths(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, _ := setupRepoBrowserTestRepo(t)
	ref := repoBrowserMainRef(t, mgr, repo)
	paths := make([]string, RepoBrowserLastChangedBatchMax+1)
	for i := range paths {
		paths[i] = "README.md"
	}

	_, err := mgr.RepoBrowserLastChanged(t.Context(), repo, ref, paths)

	require.Error(err)
	assert.ErrorIs(err, ErrTooManyPaths)
}

func TestRepoBrowserLastChangedFallsBackPastBatchLogLimit(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	readmeSHA := gitSHA(t, work, "HEAD")

	gitfixture.AppendFileCommits(t, work, "main", "churn.txt", RepoBrowserLastChangedLogLimit+1)
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	ref := repoBrowserMainRef(t, mgr, repo)

	changed, err := mgr.RepoBrowserLastChanged(t.Context(), repo, ref, []string{"README.md", "churn.txt"})

	require.NoError(err)
	assert.Equal(readmeSHA, changed["README.md"].SHA)
	assert.Equal(gitSHA(t, work, "HEAD"), changed["churn.txt"].SHA)
}

func TestRepoBrowserLastChangedHandlesCommitPrefixedPathsAndUTCTimes(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)

	pathName := "commit:notes.md"
	require.NoError(os.WriteFile(filepath.Join(work, pathName), []byte("notes\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "--date=2026-06-01T12:34:56-07:00", "-m", "commit-prefixed path")
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	ref := repoBrowserMainRef(t, mgr, repo)

	changed, err := mgr.RepoBrowserLastChanged(t.Context(), repo, ref, []string{pathName})
	require.NoError(err)

	require.Contains(changed, pathName)
	assert.Equal(gitSHA(t, work, "HEAD"), changed[pathName].SHA)
	assert.Equal(time.Date(2026, 6, 1, 19, 34, 56, 0, time.UTC), changed[pathName].AuthoredAt)
}

func TestRepoBrowserLastChangedTreatsCommitFormatShapedPathAsPath(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)

	commitShapedPath := strings.Join([]string{
		strings.Repeat("a", 40),
		"Fake Author",
		"fake@example.com",
		"2026-06-01T12:34:56Z",
		"fake subject",
	}, "\x1f")
	secondPath := "zz-after.md"
	require.NoError(os.WriteFile(filepath.Join(work, commitShapedPath), []byte("literal\n"), 0o644))
	require.NoError(os.WriteFile(filepath.Join(work, secondPath), []byte("after\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "commit-shaped path")
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	ref := repoBrowserMainRef(t, mgr, repo)
	wantSHA := gitSHA(t, work, "HEAD")

	changed, err := mgr.RepoBrowserLastChanged(t.Context(), repo, ref, []string{commitShapedPath, secondPath})
	require.NoError(err)

	require.Contains(changed, commitShapedPath)
	require.Contains(changed, secondPath)
	assert.Equal(wantSHA, changed[commitShapedPath].SHA)
	assert.Equal(wantSHA, changed[secondPath].SHA)
	assert.Equal("commit-shaped path", changed[secondPath].Subject)
}

func TestRepoBrowserFileHistoryIsBoundedAtSelectedSHA(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)

	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("two\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "readme two")
	selectedSHA := gitSHA(t, work, "HEAD")
	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("three\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "readme three")
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))

	history, err := mgr.RepoBrowserFileHistory(
		t.Context(),
		repo,
		RepoBrowserRef{Type: RepoBrowserRefCommit, SHA: selectedSHA},
		"README.md",
	)
	require.NoError(err)
	require.NotEmpty(history)
	assert.Equal(selectedSHA, history[0].SHA)
	assert.Equal("readme two", history[0].Subject)
	for _, commit := range history {
		assert.NotEqual("readme three", commit.Subject)
	}
}

func TestRepoBrowserFileHistoryRequiresSelectedTreePath(t *testing.T) {
	require := require.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)

	require.NoError(os.WriteFile(filepath.Join(work, "later.md"), []byte("later\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "later file")
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	ref := RepoBrowserRef{Type: RepoBrowserRefCommit, SHA: gitSHA(t, work, "HEAD~1")}

	_, err := mgr.RepoBrowserFileHistory(t.Context(), repo, ref, "later.md")
	require.ErrorIs(err, ErrNotFound)
}

func TestRepoBrowserCommitDetailRequiresSelectedFileHistory(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)

	require.NoError(os.WriteFile(filepath.Join(work, "other.txt"), []byte("other\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "other file", "-m", "Explain the file change.\n\nKeep the body visible.")
	otherSHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	ref := repoBrowserMainRef(t, mgr, repo)

	_, err := mgr.RepoBrowserCommitDetail(t.Context(), repo, ref, "README.md", otherSHA)
	require.ErrorIs(err, ErrCommitOutOfScope)

	commit, err := mgr.RepoBrowserCommitDetail(t.Context(), repo, ref, "other.txt", otherSHA)
	require.NoError(err)
	assert.Equal(otherSHA, commit.SHA)
	assert.Equal("other file", commit.Subject)
	assert.Equal("Explain the file change.\n\nKeep the body visible.", commit.Body)
}

func TestRepoBrowserCommitDetailRejectsUnknownFullSHA(t *testing.T) {
	require := require.New(t)
	mgr, repo, _ := setupRepoBrowserTestRepo(t)
	ref := repoBrowserMainRef(t, mgr, repo)

	_, err := mgr.RepoBrowserCommitDetail(t.Context(), repo, ref, "README.md", strings.Repeat("a", 40))

	require.ErrorIs(err, ErrNotFound)
}

func TestRepoBrowserCommitDetailAcceptsOlderFileHistory(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	readmeSHA := gitSHA(t, work, "HEAD")

	for i := range RepoBrowserHistoryLimit + 1 {
		require.NoError(os.WriteFile(
			filepath.Join(work, fmt.Sprintf("later-%02d.txt", i)),
			[]byte("later\n"),
			0o644,
		))
		commitTestRun(t, work, "git", "add", ".")
		commitTestRun(t, work, "git", "commit", "-m", fmt.Sprintf("later %02d", i))
	}
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	ref := repoBrowserMainRef(t, mgr, repo)

	commit, err := mgr.RepoBrowserCommitDetail(t.Context(), repo, ref, "README.md", readmeSHA)
	require.NoError(err)
	assert.Equal(readmeSHA, commit.SHA)
	assert.Equal("initial", commit.Subject)
}

func TestRepoBrowserCommitDetailAcceptsMergeCommitTouchingPath(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)

	commitTestRun(t, work, "git", "checkout", "-b", "feature")
	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Widgets\n\nFeature\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "feature readme")
	commitTestRun(t, work, "git", "checkout", "main")
	require.NoError(os.WriteFile(filepath.Join(work, "main.txt"), []byte("main\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "main work")
	commitTestRun(t, work, "git", "merge", "--no-ff", "feature", "-m", "merge feature")
	mergeSHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	ref := repoBrowserMainRef(t, mgr, repo)

	commit, err := mgr.RepoBrowserCommitDetail(t.Context(), repo, ref, "README.md", mergeSHA)
	require.NoError(err)
	assert.Equal(mergeSHA, commit.SHA)
	assert.Equal("merge feature", commit.Subject)
}

func TestRepoBrowserHistoryTreatsPathspecMagicAsLiteral(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)

	magicPath := ":(glob)*.md"
	require.NoError(os.WriteFile(filepath.Join(work, magicPath), []byte("literal\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "literal pathspec file")
	literalSHA := gitSHA(t, work, "HEAD")

	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Widgets\n\nUpdated\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "readme update")
	readmeSHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	ref := repoBrowserMainRef(t, mgr, repo)

	blob, err := mgr.ReadRepoBrowserBlob(t.Context(), repo, ref, magicPath)
	require.NoError(err)
	assert.Equal("literal\n", blob.Content)

	changed, err := mgr.RepoBrowserLastChanged(t.Context(), repo, ref, []string{magicPath})
	require.NoError(err)
	assert.Equal(literalSHA, changed[magicPath].SHA)

	history, err := mgr.RepoBrowserFileHistory(t.Context(), repo, ref, magicPath)
	require.NoError(err)
	require.NotEmpty(history)
	assert.Equal(literalSHA, history[0].SHA)
	for _, commit := range history {
		assert.NotEqual(readmeSHA, commit.SHA)
	}

	_, err = mgr.RepoBrowserCommitDetail(t.Context(), repo, ref, magicPath, readmeSHA)
	require.ErrorIs(err, ErrCommitOutOfScope)
}

func TestRepoBrowserMarkdownAssetRejectsUnsafeAndOversizedPaths(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)

	require.NoError(os.WriteFile(filepath.Join(work, "image.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), 0o644))
	require.NoError(os.WriteFile(filepath.Join(work, "page.html"), []byte(`<script>alert(1)</script>`), 0o644))
	require.NoError(os.WriteFile(filepath.Join(work, "script.js"), []byte(`alert(1)`), 0o644))
	require.NoError(os.WriteFile(filepath.Join(work, "image.png"), []byte{0x89, 0x50, 0x4e, 0x47}, 0o644))
	require.NoError(os.WriteFile(filepath.Join(work, "huge.png"), []byte(string(make([]byte, RepoBrowserBlobSizeLimit+1))), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "assets")
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	ref := repoBrowserMainRef(t, mgr, repo)

	_, err := mgr.ReadRepoBrowserAsset(t.Context(), repo, ref, "/etc/passwd")
	require.ErrorIs(err, ErrUnsafePath)

	for _, path := range []string{"image.svg", "page.html", "script.js"} {
		_, err = mgr.ReadRepoBrowserAsset(t.Context(), repo, ref, path)
		require.ErrorIs(err, ErrUnsupportedAsset, path)
	}

	asset, err := mgr.ReadRepoBrowserAsset(t.Context(), repo, ref, "image.png")
	require.NoError(err)
	assert.Equal("image/png", asset.MediaType)

	_, err = mgr.ReadRepoBrowserAsset(t.Context(), repo, ref, "huge.png")
	assert.True(errors.Is(err, ErrTooLarge) || errors.Is(err, ErrTooLargeAsset))
}

func setupRepoBrowserTestRepo(t *testing.T) (*Manager, RepoBrowserRepoRef, string) {
	t.Helper()
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	commitTestRun(t, dir, "git", "init", "--bare", "--initial-branch=main", remote)

	work := filepath.Join(dir, "work")
	commitTestRun(t, dir, "git", "clone", remote, work)
	commitTestRun(t, work, "git", "config", "user.email", "alice@example.com")
	commitTestRun(t, work, "git", "config", "user.name", "Alice")
	require.NoError(t, os.MkdirAll(filepath.Join(work, ".github", "workflows"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(work, "src"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(work, ".github", "workflows", "ci.yml"), []byte("name: ci\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(work, ".gitignore"), []byte("tmp\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(work, "README.md"), []byte("# Widgets\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(work, "src", "main.go"), []byte("package main\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "initial")
	commitTestRun(t, work, "git", "push", "origin", "main")

	mgr := New(filepath.Join(dir, "clones"), nil)
	repo := RepoBrowserRepoRef{
		Provider:  "github",
		Host:      "github.com",
		Owner:     "acme",
		Name:      "widgets",
		RepoPath:  "acme/widgets",
		RemoteURL: remote,
	}
	require.NoError(t, mgr.EnsureRepoBrowserClone(t.Context(), repo))
	return mgr, repo, work
}

// setupRepoBrowserPendingUpdateTest publishes a browser clone and then pushes
// an upstream commit the clone has not fetched yet.
func setupRepoBrowserPendingUpdateTest(
	t *testing.T,
) (*Manager, RepoBrowserRepoRef, string, string) {
	t.Helper()
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	repo.Key = providerplatform.RepositoryIDKey(1001)
	require.NoError(t, mgr.EnsureRepoBrowserClone(t.Context(), repo))
	initialSHA := gitSHA(t, work, "main")
	require.NoError(t, os.WriteFile(
		filepath.Join(work, "README.md"), []byte("repository B\n"), 0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(work, "ONLY_B.md"), []byte("only repository B\n"), 0o644,
	))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "replace route with repository B")
	commitTestRun(t, work, "git", "push", "origin", "main")
	return mgr, repo, initialSHA, work
}

func repoBrowserMainRef(t *testing.T, mgr *Manager, repo RepoBrowserRepoRef) RepoBrowserRef {
	t.Helper()
	_, ref, err := mgr.resolveRepoBrowserDefaultBranch(t.Context(), repo, "main")
	require.NoError(t, err)
	return RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main", SHA: ref}
}

func repoBrowserCloneSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	snapshot := make(map[string]string)
	require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			snapshot[rel] = "dir:" + info.Mode().String()
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			snapshot[rel] = "link:" + target
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			snapshot[rel] = fmt.Sprintf("file:%s:%x", info.Mode(), sha256.Sum256(data))
		}
		return nil
	}))
	return snapshot
}
