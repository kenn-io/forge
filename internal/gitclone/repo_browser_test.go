package gitclone

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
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

func TestRemoveOldRepoBrowserCaches(t *testing.T) {
	require := require.New(t)
	cloneBase := filepath.Join(gitfixture.ScratchDir(t), "clones")
	mgr := New(cloneBase, nil)
	publishedRoot := filepath.Join(cloneBase, "repo-browser-0123456789abcdef")
	require.NoError(os.MkdirAll(publishedRoot, 0o755))
	backupRoot := filepath.Join(cloneBase, "repo-browser-fedcba9876543210")
	require.NoError(os.MkdirAll(backupRoot, 0o755))
	managedRoot := filepath.Join(cloneBase, "repo-0123456789abcdef0123456789abcdef")
	require.NoError(os.MkdirAll(managedRoot, 0o755))

	mgr.RemoveOldRepoBrowserCaches()
	_, err := os.Stat(publishedRoot)
	require.ErrorIs(err, os.ErrNotExist)
	_, err = os.Stat(backupRoot)
	require.ErrorIs(err, os.ErrNotExist)
	_, err = os.Stat(managedRoot)
	require.NoError(err)
}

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
	const limit = 5
	refs := make([]RepoBrowserRef, limit+1)
	for i := range refs {
		refs[i] = RepoBrowserRef{Type: RepoBrowserRefBranch, Name: fmt.Sprintf("branch-%04d", i), SHA: fmt.Sprintf("%040d", i)}
	}

	capped, truncated := mergeRepoBrowserRefs(refs, nil, limit)

	assert.True(truncated)
	require.Len(capped, limit)
	assert.Equal("branch-0000", capped[0].Name)
	assert.Equal(fmt.Sprintf("branch-%04d", limit-1), capped[len(capped)-1].Name)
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
	assert.Equal(defaultRefspecs(), strings.Fields(string(fetchOut)))

	// A subsequent browser refresh picks up new branches and tags without fetching refs/pull/*.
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

	// A normal EnsureClone later fetches refs/pull/* into the same bare clone.
	require.NoError(mgr.EnsureClone(t.Context(), repo.Provider, repo.Host, repo.Owner, repo.Name, repo.RemoteURL))
	pullRefsOut, err = mgr.git(t.Context(), clonePath, "for-each-ref", "--format=%(refname)", "refs/pull")
	require.NoError(err)
	assert.Contains(string(pullRefsOut), "refs/pull/1/head")
	assert.Contains(string(pullRefsOut), "refs/pull/2/head")
}

func TestEnsureCloneWaitsForConcurrentColdRepoBrowserClone(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	commitTestRun(t, dir, "git", "init", "--bare", "--initial-branch=main", remote)

	work := filepath.Join(dir, "work")
	commitTestRun(t, dir, "git", "clone", remote, work)
	commitTestRun(t, work, "git", "config", "user.email", "alice@example.com")
	commitTestRun(t, work, "git", "config", "user.name", "Alice")
	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Base\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "initial")
	mainSHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "push", "origin", "main")

	// Push a commit reachable only from refs/pull/1/head so the cold browser
	// clone omits both the pull ref and its objects.
	commitTestRun(t, work, "git", "checkout", "--detach", mainSHA)
	require.NoError(os.WriteFile(filepath.Join(work, "pr_only.txt"), []byte("from pr\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "pr only commit")
	prOnlySHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "push", "origin", prOnlySHA+":refs/pull/1/head")

	routes := &blockingRepoBrowserRouteResolver{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	mgr := New(filepath.Join(dir, "clones"), routes)
	repo := RepoBrowserRepoRef{
		Provider:  "github",
		Host:      "github.com",
		Owner:     "acme",
		Name:      "widgets",
		RepoPath:  "acme/widgets",
		RemoteURL: remote,
	}
	namespace := cloneNamespaceForContext(t.Context(), repo.Provider)
	key := ensureCloneKey(namespace, repo.Host, repo.Owner, repo.Name)

	browserDone := make(chan error, 1)
	go func() {
		browserDone <- mgr.EnsureRepoBrowserClone(t.Context(), repo)
	}()
	<-routes.started

	ensureDone := make(chan error, 1)
	go func() {
		ensureDone <- mgr.EnsureClone(t.Context(), repo.Provider, repo.Host, repo.Owner, repo.Name, repo.RemoteURL)
	}()

	require.Eventually(func() bool {
		mgr.ensureMu.Lock()
		defer mgr.ensureMu.Unlock()
		flight := mgr.ensureFlights[key]
		return flight != nil && flight.branchesOnly && flight.waiters == 2
	}, 5*time.Second, 10*time.Millisecond)

	select {
	case err := <-ensureDone:
		require.Failf("EnsureClone returned while cold browser clone was still blocked", "err=%v", err)
	default:
	}

	close(routes.release)
	require.NoError(<-browserDone)
	require.NoError(<-ensureDone)

	clonePath, err := mgr.repoBrowserClonePath(repo)
	require.NoError(err)
	pullSHAOut, err := mgr.git(t.Context(), clonePath, "show-ref", "--verify", "--hash", "refs/pull/1/head")
	require.NoError(err)
	assert.Equal(prOnlySHA, strings.TrimSpace(string(pullSHAOut)))

	prBlobOut, err := mgr.git(t.Context(), clonePath, "show", prOnlySHA+":pr_only.txt")
	require.NoError(err)
	assert.Equal("from pr\n", string(prBlobOut))
}

func TestEnsureCloneWaitsAcrossBackToBackBranchesOnlyFlights(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	commitTestRun(t, dir, "git", "init", "--bare", "--initial-branch=main", remote)

	work := filepath.Join(dir, "work")
	commitTestRun(t, dir, "git", "clone", remote, work)
	commitTestRun(t, work, "git", "config", "user.email", "alice@example.com")
	commitTestRun(t, work, "git", "config", "user.name", "Alice")
	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Base\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "initial")
	mainSHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "push", "origin", "main")

	commitTestRun(t, work, "git", "checkout", "--detach", mainSHA)
	require.NoError(os.WriteFile(filepath.Join(work, "pr_only.txt"), []byte("from pr\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "pr only commit")
	prOnlySHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "push", "origin", prOnlySHA+":refs/pull/1/head")

	routes := &blockingRepoBrowserRouteResolver{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	mgr := New(filepath.Join(dir, "clones"), routes)
	repo := RepoBrowserRepoRef{
		Provider:  "github",
		Host:      "github.com",
		Owner:     "acme",
		Name:      "widgets",
		RepoPath:  "acme/widgets",
		RemoteURL: remote,
	}
	namespace := cloneNamespaceForContext(t.Context(), repo.Provider)
	key := ensureCloneKey(namespace, repo.Host, repo.Owner, repo.Name)

	browserDone := make(chan error, 1)
	go func() {
		browserDone <- mgr.EnsureRepoBrowserClone(t.Context(), repo)
	}()
	<-routes.started

	flight2Started := make(chan struct{})
	flight2Release := make(chan struct{})
	flight2Done := make(chan error, 1)
	var validateCalls atomic.Int64

	ensureDone := make(chan error, 1)
	go func() {
		ensureDone <- mgr.EnsureCloneValidated(
			t.Context(), repo.Provider, repo.Host, repo.Owner, repo.Name, repo.RemoteURL,
			func(context.Context) error {
				// Call 1 runs before joining flight 1; call 2 runs at flight 1
				// completion before release; call 3 runs right after flight 1
				// releases and before the retry enters the next flight.
				if validateCalls.Add(1) == 3 {
					go func() {
						_, _, err := mgr.awaitEnsureCloneFlight(t.Context(), key, func() error {
							close(flight2Started)
							<-flight2Release
							return nil
						}, nil, true)
						flight2Done <- err
					}()
					<-flight2Started
				}
				return nil
			},
		)
	}()

	require.Eventually(func() bool {
		mgr.ensureMu.Lock()
		defer mgr.ensureMu.Unlock()
		flight := mgr.ensureFlights[key]
		return flight != nil && flight.branchesOnly && flight.waiters == 2
	}, 5*time.Second, 10*time.Millisecond)

	close(routes.release)
	require.NoError(<-browserDone)

	// EnsureCloneValidated now joins the second branchesOnly flight.
	<-flight2Started
	require.Eventually(func() bool {
		mgr.ensureMu.Lock()
		defer mgr.ensureMu.Unlock()
		flight := mgr.ensureFlights[key]
		return flight != nil && flight.branchesOnly && flight.waiters == 2
	}, 5*time.Second, 10*time.Millisecond)

	select {
	case err := <-ensureDone:
		require.Failf("EnsureCloneValidated returned while second branchesOnly flight was still active", "err=%v", err)
	default:
	}

	close(flight2Release)
	require.NoError(<-flight2Done)
	require.NoError(<-ensureDone)

	clonePath, err := mgr.repoBrowserClonePath(repo)
	require.NoError(err)
	pullSHAOut, err := mgr.git(t.Context(), clonePath, "show-ref", "--verify", "--hash", "refs/pull/1/head")
	require.NoError(err)
	assert.Equal(prOnlySHA, strings.TrimSpace(string(pullSHAOut)))

	prBlobOut, err := mgr.git(t.Context(), clonePath, "show", prOnlySHA+":pr_only.txt")
	require.NoError(err)
	assert.Equal("from pr\n", string(prBlobOut))
}

func TestEnsureRepoBrowserCloneReusesExistingMainClone(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	commitTestRun(t, dir, "git", "init", "--bare", "--initial-branch=main", remote)

	work := filepath.Join(dir, "work")
	commitTestRun(t, dir, "git", "clone", remote, work)
	commitTestRun(t, work, "git", "config", "user.email", "alice@example.com")
	commitTestRun(t, work, "git", "config", "user.name", "Alice")
	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Existing\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "initial")
	mainSHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "push", "origin", "main")

	clonesDir := filepath.Join(dir, "clones")
	key := providerplatform.RepositoryIDKey(4242)
	idCtx := WithRepositoryIdentity(t.Context(), providerplatform.RepositoryIdentity{
		Provider:     "github",
		PlatformHost: "github.com",
		Key:          key,
	})
	seedMgr := New(clonesDir, nil)
	require.NoError(seedMgr.EnsureClone(idCtx, "github", "github.com", "acme", "widgets", remote))
	mainPath, err := seedMgr.ClonePathForContext(idCtx, "github", "github.com", "acme", "widgets")
	require.NoError(err)

	routes := &callbackRepoBrowserRouteResolver{}
	mgr := New(clonesDir, routes)
	repo := RepoBrowserRepoRef{
		Provider:  "github",
		Host:      "github.com",
		Owner:     "acme",
		Name:      "widgets",
		RepoPath:  "acme/widgets",
		Key:       key,
		RemoteURL: remote,
	}

	// An unvisited main clone is not registered for scheduled browser tag refreshes.
	registered, err := mgr.RegisterExistingRepoBrowserClone(t.Context(), repo)
	require.NoError(err)
	assert.False(registered)

	// Opening the repo browser reuses the existing main clone with zero networked Git calls.
	require.NoError(mgr.EnsureRepoBrowserClone(t.Context(), repo))
	assert.Equal(int64(0), routes.calls.Load())

	browserPath, err := mgr.repoBrowserClonePath(repo)
	require.NoError(err)
	assert.Equal(mainPath, browserPath)

	blob, err := mgr.ReadRepoBrowserBlob(
		t.Context(), repo,
		RepoBrowserRef{Type: RepoBrowserRefCommit, SHA: mainSHA},
		"README.md",
	)
	require.NoError(err)
	assert.Equal("# Existing\n", blob.Content)

	// Once visited in the browser, startup seeding registers it for refresh.
	restarted := New(clonesDir, nil)
	registered, err = restarted.RegisterExistingRepoBrowserClone(t.Context(), repo)
	require.NoError(err)
	assert.True(registered)
}

func TestEnsureRepoBrowserCloneMaterializesMissingOriginRefs(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	commitTestRun(t, dir, "git", "init", "--bare", "--initial-branch=main", remote)

	work := filepath.Join(dir, "work")
	commitTestRun(t, dir, "git", "clone", remote, work)
	commitTestRun(t, work, "git", "config", "user.email", "alice@example.com")
	commitTestRun(t, work, "git", "config", "user.name", "Alice")
	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Bare\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "initial")
	mainSHA := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "push", "origin", "main")

	clonesDir := filepath.Join(dir, "clones")
	routes := &callbackRepoBrowserRouteResolver{}
	mgr := New(clonesDir, routes)
	repo := RepoBrowserRepoRef{
		Provider:  "github",
		Host:      "github.com",
		Owner:     "acme",
		Name:      "widgets",
		RepoPath:  "acme/widgets",
		RemoteURL: remote,
	}
	clonePath, err := mgr.repoBrowserClonePath(repo)
	require.NoError(err)
	require.NoError(os.MkdirAll(filepath.Dir(clonePath), 0o755))
	// Seed a plain bare clone with only refs/heads/* (no refs/remotes/origin/*).
	commitTestRun(t, dir, "git", "clone", "--bare", remote, clonePath)

	require.NoError(mgr.EnsureRepoBrowserClone(t.Context(), repo))
	assert.Equal(int64(0), routes.calls.Load())

	refs, defRef, truncated, err := mgr.ListRepoBrowserRefs(t.Context(), repo, "")
	require.NoError(err)
	assert.False(truncated)
	assert.Equal(RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main", SHA: mainSHA}, defRef)
	assert.Contains(refs, defRef)

	// Advance refs/remotes/origin/main to a newer commit while leaving the
	// stale local refs/heads/main behind, then delete refs/remotes/origin/HEAD
	// (as if remote set-head failed transiently). Repair must restore
	// refs/remotes/origin/HEAD without overwriting the newer tracked branch
	// and without network calls.
	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("# Updated\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "second commit")
	secondSHA := gitSHA(t, work, "HEAD")
	require.NotEqual(mainSHA, secondSHA)
	commitTestRun(t, work, "git", "push", "origin", "main")
	commitTestRun(t, clonePath, "git", "fetch", "--no-tags", "origin", "+refs/heads/main:refs/remotes/origin/main")
	commitTestRun(t, clonePath, "git", "symbolic-ref", "-d", "refs/remotes/origin/HEAD")

	require.NoError(mgr.EnsureRepoBrowserClone(t.Context(), repo))
	assert.Equal(int64(0), routes.calls.Load())

	_, defRef, _, err = mgr.ListRepoBrowserRefs(t.Context(), repo, "")
	require.NoError(err)
	assert.Equal(RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main", SHA: secondSHA}, defRef)

	localHeadOut, err := mgr.git(t.Context(), clonePath, "show-ref", "--verify", "--hash", "refs/heads/main")
	require.NoError(err)
	assert.Equal(mainSHA, strings.TrimSpace(string(localHeadOut)))
}

func TestRepoBrowserRefreshPreservesLocalWorkspaceTags(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	initialSHA := gitSHA(t, work, "main")

	// Simulate a maintainer creating a local workspace tag on the shared bare
	// clone before remote moves or introduces the same tag name.
	clonePath, err := mgr.repoBrowserClonePath(repo)
	require.NoError(err)
	commitTestRun(t, clonePath, "git", "update-ref", "refs/tags/v1.0.0", initialSHA)

	require.NoError(os.WriteFile(filepath.Join(work, "release.txt"), []byte("v1\n"), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "release commit")
	remoteSHA := gitSHA(t, work, "HEAD")
	require.NotEqual(initialSHA, remoteSHA)
	commitTestRun(t, work, "git", "tag", "v1.0.0", remoteSHA)
	commitTestRun(t, work, "git", "tag", "-a", "v2.0.0", "-m", "annotated release", remoteSHA)
	commitTestRun(t, work, "git", "push", "origin", "main", "refs/tags/v1.0.0", "refs/tags/v2.0.0")

	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))

	// Browser sees remote tag targets for both lightweight and annotated tags.
	refs, _, truncated, err := mgr.ListRepoBrowserRefs(t.Context(), repo, "main")
	require.NoError(err)
	assert.False(truncated)
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "v1.0.0", SHA: remoteSHA})
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "v2.0.0", SHA: remoteSHA})

	resolved, err := mgr.ResolveRepoBrowserRef(t.Context(), repo, RepoBrowserRef{
		Type: RepoBrowserRefTag,
		Name: "v1.0.0",
	})
	require.NoError(err)
	assert.Equal(remoteSHA, resolved.SHA)

	// Shared workspace refs/tags/* remain untouched by browser refreshes.
	localTagOut, err := mgr.git(t.Context(), clonePath, "show-ref", "--verify", "--hash", "refs/tags/v1.0.0")
	require.NoError(err)
	assert.Equal(initialSHA, strings.TrimSpace(string(localTagOut)))

	_, err = mgr.git(t.Context(), clonePath, "show-ref", "--verify", "--quiet", "refs/tags/v2.0.0")
	require.Error(err, "browser tag refresh must not write remote-only tags into refs/tags/*")
}

func TestListRepoBrowserRefsKeepsBranchesWhenTagsExceedLimit(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	mainSHA := gitSHA(t, work, "main")

	clonePath, err := mgr.repoBrowserClonePath(repo)
	require.NoError(err)

	const refLimit = 6
	mgr.SetRepoBrowserRefLimitForTesting(refLimit)

	// Add a second branch plus more than refLimit browser tags so
	// tags outnumber the shared cap.
	var stdin strings.Builder
	fmt.Fprintf(&stdin, "update refs/remotes/origin/release\x00%s\x00\x00", mainSHA)
	for i := range refLimit + 5 {
		fmt.Fprintf(&stdin, "update %sv%04d\x00%s\x00\x00", repoBrowserTagRefPrefix, i, mainSHA)
	}
	_, err = mgr.gitWithInput(t.Context(), clonePath, []byte(stdin.String()), "update-ref", "-z", "--stdin")
	require.NoError(err)

	refs, defRef, truncated, err := mgr.ListRepoBrowserRefs(t.Context(), repo, "main")
	require.NoError(err)
	assert.True(truncated)
	assert.Len(refs, refLimit)
	assert.Equal(RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main", SHA: mainSHA}, defRef)
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main", SHA: mainSHA})
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "release", SHA: mainSHA})

	var branchCount, tagCount int
	for _, ref := range refs {
		switch ref.Type {
		case RepoBrowserRefBranch:
			branchCount++
		case RepoBrowserRefTag:
			tagCount++
		case RepoBrowserRefCommit:
			require.Failf("unexpected commit ref", "ref=%+v", ref)
		}
	}
	assert.Equal(2, branchCount)
	assert.Equal(refLimit-2, tagCount)
}

func TestEnsureRepoBrowserCloneUnshallowsShallowMainClone(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	commitTestRun(t, dir, "git", "init", "--bare", "--initial-branch=main", remote)

	work := filepath.Join(dir, "work")
	commitTestRun(t, dir, "git", "clone", remote, work)
	commitTestRun(t, work, "git", "config", "user.email", "alice@example.com")
	commitTestRun(t, work, "git", "config", "user.name", "Alice")
	for i := 1; i <= 4; i++ {
		require.NoError(os.WriteFile(filepath.Join(work, "README.md"), fmt.Appendf(nil, "v%d\n", i), 0o644))
		commitTestRun(t, work, "git", "add", ".")
		commitTestRun(t, work, "git", "commit", "-m", fmt.Sprintf("commit %d", i))
	}
	commitTestRun(t, work, "git", "push", "origin", "main")

	routes := &callbackRepoBrowserRouteResolver{}
	mgr := New(filepath.Join(dir, "clones"), routes)
	repo := RepoBrowserRepoRef{
		Provider:  "github",
		Host:      "github.com",
		Owner:     "acme",
		Name:      "widgets",
		RepoPath:  "acme/widgets",
		Key:       providerplatform.RepositoryIDKey(5151),
		RemoteURL: remote,
	}
	clonePath, err := mgr.repoBrowserClonePath(repo)
	require.NoError(err)
	require.NoError(os.MkdirAll(filepath.Dir(clonePath), 0o755))
	commitTestRun(t, dir, "git", "clone", "--bare", "--depth=1", "--no-local", remote, clonePath)
	commitTestRun(t, clonePath, "git", "update-ref", "refs/remotes/origin/main", "refs/heads/main")
	require.FileExists(filepath.Join(clonePath, "shallow"))

	require.NoError(mgr.EnsureRepoBrowserClone(t.Context(), repo))
	assert.NoFileExists(filepath.Join(clonePath, "shallow"))

	history, hasMore, err := mgr.RepoBrowserFileHistory(
		t.Context(), repo,
		RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main"},
		"README.md",
		0,
	)
	require.NoError(err)
	assert.False(hasMore)
	assert.Len(history, 4)

	callsAfterUnshallow := routes.calls.Load()
	require.NoError(mgr.EnsureRepoBrowserClone(t.Context(), repo))
	assert.Equal(callsAfterUnshallow, routes.calls.Load())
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

func TestRepoBrowserReadContinuesWhileRefreshFetches(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, initialSHA, _ := setupRepoBrowserPendingUpdateTest(t)
	started, release := make(chan struct{}), make(chan struct{})
	routes := &callbackRepoBrowserRouteResolver{onCall: func(call int64) {
		if call == 2 {
			close(started)
			<-release
		}
	}}
	restarted := New(mgr.baseDir, routes)
	registered, err := restarted.RegisterExistingRepoBrowserClone(t.Context(), repo)
	require.NoError(err)
	require.True(registered)

	refreshDone := make(chan error, 1)
	go func() {
		refreshDone <- restarted.RefreshRepoBrowserClone(t.Context(), repo)
	}()
	<-started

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

	close(release)
	require.NoError(<-refreshDone)
	resolved, err := restarted.ResolveRepoBrowserRef(t.Context(), repo, RepoBrowserRef{
		Type: RepoBrowserRefBranch,
		Name: "main",
	})
	require.NoError(err)
	assert.NotEqual(initialSHA, resolved.SHA)
}

func TestRepoBrowserFetchErrorsLeaveExistingCloneReadable(t *testing.T) {
	for _, tc := range []struct {
		name              string
		offlineCall       int64
		branchesUntouched bool
	}{
		{name: "probe", offlineCall: 1, branchesUntouched: true},
		{name: "branch fetch", offlineCall: 2, branchesUntouched: true},
		{name: "tag fetch", offlineCall: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			mgr, repo, work := setupRepoBrowserTestRepo(t)
			repo.Key = providerplatform.RepositoryIDKey(1001)
			require.NoError(mgr.EnsureRepoBrowserClone(t.Context(), repo))

			require.NoError(os.WriteFile(filepath.Join(work, "ONLY_B.md"), []byte("only repository B\n"), 0o644))
			commitTestRun(t, work, "git", "add", ".")
			commitTestRun(t, work, "git", "commit", "-m", "replace route with repository B")
			commitTestRun(t, work, "git", "push", "origin", "main")
			commitTestRun(t, work, "git", "tag", "v2.0.0", "HEAD")
			commitTestRun(t, work, "git", "push", "origin", "refs/tags/v2.0.0")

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
			blob, err := restarted.ReadRepoBrowserBlob(
				t.Context(), repo,
				RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main"},
				"README.md",
			)
			require.NoError(err)
			assert.Equal("# Widgets\n", blob.Content)
			if tc.branchesUntouched {
				_, err = restarted.ReadRepoBrowserBlob(
					t.Context(), repo,
					RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main"},
					"ONLY_B.md",
				)
				require.ErrorIs(err, ErrNotFound)
			} else {
				refs, _, _, err := restarted.ListRepoBrowserRefs(t.Context(), repo, "main")
				require.NoError(err)
				for _, ref := range refs {
					assert.NotEqual("v2.0.0", ref.Name)
				}
			}
		})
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

func repoBrowserFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	require.NoError(t, filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[strings.TrimPrefix(path, dir)] = fmt.Sprintf("%d %d %x", info.Size(), info.ModTime().UnixNano(), sha256.Sum256(data))
		return nil
	}))
	return files
}

func setupRepoBrowserLocalOnlyTag(t *testing.T) (*Manager, RepoBrowserRepoRef, string) {
	t.Helper()
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	commitTestRun(t, work, "git", "tag", "old")
	commitTestRun(t, work, "git", "push", "origin", "refs/tags/old")
	require.NoError(t, mgr.RefreshRepoBrowserClone(t.Context(), repo))
	commitTestRun(t, work, "git", "push", "origin", ":refs/tags/old")
	require.NoError(t, mgr.RefreshRepoBrowserClone(t.Context(), repo))
	return mgr, repo, work
}

func TestRepoBrowserRefreshSkipsUnchangedAdvertisedRefs(t *testing.T) {
	mgr, repo, _ := setupRepoBrowserLocalOnlyTag(t)
	dir, err := mgr.repoBrowserClonePath(repo)
	require.NoError(t, err)
	before := repoBrowserFiles(t, dir)
	require.NoError(t, mgr.RefreshRepoBrowserClone(t.Context(), repo))
	assert.Equal(t, before, repoBrowserFiles(t, dir))
}

func TestRepoBrowserRefreshFetchesChangedAdvertisedRefs(t *testing.T) {
	for _, name := range []string{"branch deleted", "default branch"} {
		t.Run(name, func(t *testing.T) {
			mgr, repo, work := setupRepoBrowserLocalOnlyTag(t)
			commitTestRun(t, work, "git", "push", "origin", "main:refs/heads/release")
			require.NoError(t, mgr.RefreshRepoBrowserClone(t.Context(), repo))
			switch name {
			case "branch deleted":
				commitTestRun(t, work, "git", "push", "origin", ":refs/heads/release")
			case "default branch":
				commitTestRun(t, repo.RemoteURL, "git", "symbolic-ref", "HEAD", "refs/heads/release")
			}
			require.NoError(t, mgr.RefreshRepoBrowserClone(t.Context(), repo))
			switch name {
			case "branch deleted":
				_, err := mgr.ResolveRepoBrowserRef(t.Context(), repo, RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "release"})
				require.ErrorIs(t, err, ErrNotFound)
			case "default branch":
				dir, err := mgr.repoBrowserClonePath(repo)
				require.NoError(t, err)
				refs, err := mgr.snapshotCloneRefs(t.Context(), dir, "refs/remotes/origin")
				require.NoError(t, err)
				assert.Equal(t, "refs/remotes/origin/release", refs["refs/remotes/origin/HEAD"].symref)
			}
		})
	}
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
	const entryLimit = 5
	var input strings.Builder
	for i := range entryLimit + 1 {
		_, err := fmt.Fprintf(&input, "100644 blob %040d %d\tfile-%05d.txt\x00", i, i, i)
		require.NoError(err)
	}
	canceled := false

	entries, truncated, err := readRepoBrowserTreeEntries(strings.NewReader(input.String()), entryLimit, func() {
		canceled = true
	})

	require.NoError(err)
	assert.True(truncated)
	assert.True(canceled)
	assert.Len(entries, entryLimit)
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

func TestRepoBrowserLastChangedFindsMergesThatEditFiles(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	write := func(name, body string) {
		require.NoError(os.WriteFile(filepath.Join(work, name), []byte(body), 0o644))
	}
	commit := func(message string) string {
		commitTestRun(t, work, "git", "add", "--all")
		commitTestRun(t, work, "git", "commit", "-m", message)
		return gitSHA(t, work, "HEAD")
	}
	// Each line is far enough from the other for both sides to merge cleanly.
	body := func(first, last string) string {
		return first + strings.Repeat("\nsame", 10) + "\n" + last + "\n"
	}

	write("both-sides.txt", body("one", "one"))
	write("deleted.txt", "deleted\n")
	write("edited-in-merge.txt", "one\n")
	write("edited-in-octopus.txt", "one\n")
	write("old-name.txt", "renamed in the merge\n")
	write("untouched.txt", "one\n")
	base := commit("base")
	commitTestRun(t, work, "git", "checkout", "-b", "topic")
	write("both-sides.txt", body("one", "topic"))
	write("topic.txt", "topic\n")
	topic := commit("topic")
	commitTestRun(t, work, "git", "checkout", "main")
	write("both-sides.txt", body("main", "one"))
	write("main.txt", "main\n")
	main := commit("main")
	commitTestRun(t, work, "git", "merge", "--no-ff", "--no-commit", "topic")
	write("added-in-merge.txt", "added\n")
	write("edited-in-merge.txt", "two\n")
	require.NoError(os.Remove(filepath.Join(work, "deleted.txt")))
	require.NoError(os.Rename(filepath.Join(work, "old-name.txt"), filepath.Join(work, "new-name.txt")))
	merge := commit("merge with edits")

	commitTestRun(t, work, "git", "checkout", "-b", "left")
	write("left.txt", "left\n")
	left := commit("left")
	commitTestRun(t, work, "git", "checkout", "-b", "right", "main")
	write("right.txt", "right\n")
	right := commit("right")
	commitTestRun(t, work, "git", "checkout", "main")
	commitTestRun(t, work, "git", "merge", "--no-ff", "--no-commit", "left", "right")
	write("edited-in-octopus.txt", "two\n")
	octopus := commit("octopus with an edit")
	require.Len(strings.Fields(string(gitfixture.Run(t, work, "rev-list", "--parents", "-1", "HEAD"))), 4)

	commitTestRun(t, work, "git", "checkout", "-b", "clean")
	write("clean.txt", "clean\n")
	clean := commit("clean")
	commitTestRun(t, work, "git", "checkout", "main")
	commitTestRun(t, work, "git", "merge", "--no-ff", "-m", "clean merge", "clean")
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))

	want := map[string]string{
		"added-in-merge.txt":    merge,
		"both-sides.txt":        merge,
		"clean.txt":             clean,
		"deleted.txt":           merge,
		"edited-in-merge.txt":   merge,
		"edited-in-octopus.txt": octopus,
		"left.txt":              left,
		"main.txt":              main,
		"new-name.txt":          merge,
		"old-name.txt":          merge,
		"right.txt":             right,
		"topic.txt":             topic,
		"untouched.txt":         base,
	}
	changed, err := mgr.RepoBrowserLastChanged(
		t.Context(), repo, repoBrowserMainRef(t, mgr, repo), slices.Collect(maps.Keys(want)),
	)
	require.NoError(err)
	for name, sha := range want {
		assert.Equal(sha, changed[name].SHA, name)
		gitLog := gitfixture.Run(t, work, "log", "-1", "--format=%H", "main", "--", name)
		assert.Equal(sha, strings.TrimSpace(string(gitLog)), "git log %s", name)
	}
}

func TestRepoBrowserLastChangedIgnoresMergeEditThatALaterMergeDropped(t *testing.T) {
	require := require.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	run := func(at string, args ...string) {
		runner := gitsafe.Runner()
		_, stderr, err := runner.
			WithEnv(append(runner.Env, "GIT_COMMITTER_DATE="+at)).
			Run(t.Context(), work, nil, args...)
		require.NoError(err, string(stderr))
	}
	write := func(name, body string) {
		require.NoError(os.WriteFile(filepath.Join(work, name), []byte(body), 0o644))
	}

	write("kept.txt", "base\n")
	write("combined.txt", "base\n")
	run("2026-01-01T00:00:00Z", "add", "--all")
	run("2026-01-01T00:00:00Z", "commit", "-m", "base")
	run("2026-01-02T00:00:00Z", "checkout", "-b", "nested")
	run("2026-01-02T00:00:00Z", "commit", "--allow-empty", "-m", "nested")
	run("2026-01-02T00:00:00Z", "checkout", "-b", "side", "main")
	run("2026-01-02T00:00:00Z", "commit", "--allow-empty", "-m", "side")

	run("2026-01-03T00:00:00Z", "checkout", "main")
	write("kept.txt", "main\n")
	run("2026-01-03T00:00:00Z", "commit", "--all", "-m", "main")
	want := gitSHA(t, work, "HEAD")

	// The side branch edits both files in a merge that is newer than main's edit.
	run("2026-01-04T00:00:00Z", "checkout", "side")
	run("2026-01-04T00:00:00Z", "merge", "--no-ff", "--no-commit", "nested")
	write("kept.txt", "side\n")
	write("combined.txt", "side\n")
	run("2026-01-04T00:00:00Z", "commit", "--all", "-m", "merge with edits")

	// The last merge keeps main's kept.txt, so the side branch's edit is not in it.
	run("2026-01-05T00:00:00Z", "checkout", "main")
	run("2026-01-05T00:00:00Z", "merge", "--no-ff", "--no-commit", "-s", "ours", "side")
	write("combined.txt", "both\n")
	run("2026-01-05T00:00:00Z", "commit", "--all", "-m", "keep main")
	merge := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))

	changed, err := mgr.RepoBrowserLastChanged(
		t.Context(), repo, repoBrowserMainRef(t, mgr, repo), []string{"combined.txt", "kept.txt"},
	)
	require.NoError(err)
	assert.Equal(t, merge, changed["combined.txt"].SHA)
	assert.Equal(t, want, changed["kept.txt"].SHA)
	assert.Equal(t, want, strings.TrimSpace(string(gitfixture.Run(t, work, "log", "-1", "--format=%H", "main", "--", "kept.txt"))))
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

	history, hasMore, err := mgr.RepoBrowserFileHistory(
		t.Context(),
		repo,
		RepoBrowserRef{Type: RepoBrowserRefCommit, SHA: selectedSHA},
		"README.md",
		0,
	)
	require.NoError(err)
	assert.False(hasMore)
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

	_, _, err := mgr.RepoBrowserFileHistory(t.Context(), repo, ref, "later.md", 0)
	require.ErrorIs(err, ErrNotFound)
}

func TestRepoBrowserHistoryIgnoresLogFollow(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	initial := gitSHA(t, work, "HEAD")
	manual := filepath.Join(work, "manual.md")
	commit := func(message string) string {
		commitTestRun(t, work, "git", "add", "--all")
		commitTestRun(t, work, "git", "commit", "-m", message)
		return gitSHA(t, work, "HEAD")
	}

	require.NoError(os.WriteFile(filepath.Join(work, "guide.md"), []byte("one\ntwo\nthree\n"), 0o644))
	commit("add guide")
	require.NoError(os.Rename(filepath.Join(work, "guide.md"), manual))
	rename := commit("rename guide")
	commitTestRun(t, work, "git", "checkout", "-b", "topic")
	require.NoError(os.WriteFile(filepath.Join(work, "topic.txt"), []byte("topic\n"), 0o644))
	commit("topic")
	commitTestRun(t, work, "git", "checkout", "main")
	commitTestRun(t, work, "git", "merge", "--no-ff", "--no-commit", "topic")
	require.NoError(os.WriteFile(manual, []byte("one\ntwo\nthree\nfour\n"), 0o644))
	merge := commit("merge that edits the manual")
	commitTestRun(t, work, "git", "checkout", "-b", "abandoned")
	require.NoError(os.WriteFile(filepath.Join(work, "README.md"), []byte("abandoned\n"), 0o644))
	commit("edit that the next merge drops")
	commitTestRun(t, work, "git", "checkout", "main")
	commitTestRun(t, work, "git", "merge", "--strategy=ours", "-m", "drop the edit", "abandoned")
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	clonePath, err := mgr.repoBrowserClonePath(repo)
	require.NoError(err)
	commitTestRun(t, clonePath, "git", "config", "log.follow", "true")
	ref := repoBrowserMainRef(t, mgr, repo)

	history, hasMore, err := mgr.RepoBrowserFileHistory(t.Context(), repo, ref, "manual.md", 0)
	require.NoError(err)
	assert.False(hasMore)
	var listed []string
	for _, entry := range history {
		listed = append(listed, entry.SHA)
	}
	assert.Equal([]string{merge, rename}, listed)
	for _, entry := range history {
		_, err := mgr.RepoBrowserCommitDetail(t.Context(), repo, ref, "manual.md", entry.SHA)
		require.NoError(err, entry.Subject)
	}

	// Git applies log.follow to a log of one path only.
	for name, want := range map[string]string{"manual.md": merge, "README.md": initial} {
		changed, err := mgr.RepoBrowserLastChanged(t.Context(), repo, ref, []string{name})
		require.NoError(err)
		assert.Equal(want, changed[name].SHA, name)
	}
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

	history, hasMore, err := mgr.RepoBrowserFileHistory(t.Context(), repo, ref, magicPath, 0)
	require.NoError(err)
	assert.False(hasMore)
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

func TestListRepoBrowserRefsReservesTagSlotsWhenBranchesExceedLimit(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	mainSHA := gitSHA(t, work, "main")

	clonePath, err := mgr.repoBrowserClonePath(repo)
	require.NoError(err)

	const refLimit = 6
	mgr.SetRepoBrowserRefLimitForTesting(refLimit)

	var stdin strings.Builder
	for i := range refLimit + 4 {
		fmt.Fprintf(&stdin, "update refs/remotes/origin/branch-%02d\x00%s\x00\x00", i, mainSHA)
	}
	fmt.Fprintf(&stdin, "update %sv1.0.0\x00%s\x00\x00", repoBrowserTagRefPrefix, mainSHA)
	fmt.Fprintf(&stdin, "update %sv2.0.0\x00%s\x00\x00", repoBrowserTagRefPrefix, mainSHA)
	_, err = mgr.gitWithInput(t.Context(), clonePath, []byte(stdin.String()), "update-ref", "-z", "--stdin")
	require.NoError(err)

	refs, _, truncated, err := mgr.ListRepoBrowserRefs(t.Context(), repo, "main")
	require.NoError(err)
	assert.True(truncated)
	assert.Len(refs, refLimit)
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "v1.0.0", SHA: mainSHA})
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: "v2.0.0", SHA: mainSHA})

	var branchCount, tagCount int
	for _, ref := range refs {
		switch ref.Type {
		case RepoBrowserRefBranch:
			branchCount++
		case RepoBrowserRefTag:
			tagCount++
		case RepoBrowserRefCommit:
			require.Failf("unexpected commit ref", "ref=%+v", ref)
		}
	}
	assert.Equal(refLimit-2, branchCount)
	assert.Equal(2, tagCount)
	assert.Contains(refs, RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main", SHA: mainSHA})

	// When both branches and tags exceed half the cap, each kind keeps half,
	// and the resolved default branch remains selectable even when it sorts past the branch quota.
	var moreTags strings.Builder
	for i := range refLimit {
		fmt.Fprintf(&moreTags, "update %sv3.%02d.0\x00%s\x00\x00", repoBrowserTagRefPrefix, i, mainSHA)
	}
	_, err = mgr.gitWithInput(t.Context(), clonePath, []byte(moreTags.String()), "update-ref", "-z", "--stdin")
	require.NoError(err)

	refs, defaultRef, truncated, err := mgr.ListRepoBrowserRefs(t.Context(), repo, "main")
	require.NoError(err)
	assert.True(truncated)
	assert.Len(refs, refLimit)
	assert.Equal(RepoBrowserRef{Type: RepoBrowserRefBranch, Name: "main", SHA: mainSHA}, defaultRef)
	assert.Contains(refs, defaultRef)
	branchCount, tagCount = 0, 0
	for _, ref := range refs {
		switch ref.Type {
		case RepoBrowserRefBranch:
			branchCount++
		case RepoBrowserRefTag:
			tagCount++
		case RepoBrowserRefCommit:
			require.Failf("unexpected commit ref", "ref=%+v", ref)
		}
	}
	assert.Equal(refLimit/2, branchCount)
	assert.Equal(refLimit/2, tagCount)
}

func TestHasRepoBrowserOriginRefsIgnoresOriginHeadWithoutExclude(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	mainSHA := gitSHA(t, work, "main")
	clonePath, err := mgr.repoBrowserClonePath(repo)
	require.NoError(err)

	// Remove all refs under refs/remotes/origin except a symbolic HEAD.
	out, err := mgr.git(t.Context(), clonePath, "for-each-ref", "--format=%(refname)", "refs/remotes/origin")
	require.NoError(err)
	for ref := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if ref == "" || ref == "refs/remotes/origin/HEAD" {
			continue
		}
		_, err = mgr.git(t.Context(), clonePath, "update-ref", "-d", ref)
		require.NoError(err)
	}
	_, err = mgr.git(t.Context(), clonePath, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	require.NoError(err)

	hasOrigin, err := mgr.hasRepoBrowserOriginRefs(t.Context(), clonePath)
	require.NoError(err)
	assert.False(hasOrigin)

	_, err = mgr.git(t.Context(), clonePath, "update-ref", "refs/remotes/origin/main", mainSHA)
	require.NoError(err)

	hasOrigin, err = mgr.hasRepoBrowserOriginRefs(t.Context(), clonePath)
	require.NoError(err)
	assert.True(hasOrigin)
}

func TestRepoBrowserLastChangedIgnoresUnkeptSideBranchEditAcrossMerge(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)
	run := func(at string, args ...string) {
		runner := gitsafe.Runner()
		_, stderr, err := runner.
			WithEnv(append(runner.Env, "GIT_COMMITTER_DATE="+at, "GIT_AUTHOR_DATE="+at)).
			Run(t.Context(), work, nil, args...)
		require.NoError(err, string(stderr))
	}
	write := func(name, body string) {
		require.NoError(os.WriteFile(filepath.Join(work, name), []byte(body), 0o644))
	}

	write("VERSION", "1.0.0\n")
	write("fix.go", "package main\n")
	run("2026-01-01T00:00:00Z", "add", "--all")
	run("2026-01-01T00:00:00Z", "commit", "-m", "init")

	run("2026-01-02T00:00:00Z", "checkout", "-b", "v1")
	write("VERSION", "1.0.1\n")
	write("fix.go", "package main // fix\n")
	run("2026-01-03T00:00:00Z", "commit", "--all", "-m", "Release 1.0.1")
	releaseSHA := gitSHA(t, work, "HEAD")

	run("2026-01-02T00:00:00Z", "checkout", "main")
	write("VERSION", "2.0-dev\n")
	run("2026-01-02T00:00:00Z", "commit", "--all", "-m", "Start 2.0")
	start20SHA := gitSHA(t, work, "HEAD")

	// Merge v1 into main, taking v1's fix.go while keeping main's VERSION.
	runner := gitsafe.Runner()
	_, _, _ = runner.Run(t.Context(), work, nil, "merge", "--no-ff", "--no-commit", "v1")
	write("VERSION", "2.0-dev\n")
	write("fix.go", "package main // fix\n")
	run("2026-01-04T00:00:00Z", "add", "--all")
	run("2026-01-04T00:00:00Z", "commit", "-m", "Merge v1")
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))

	changed, err := mgr.RepoBrowserLastChanged(
		t.Context(), repo, repoBrowserMainRef(t, mgr, repo), []string{"VERSION", "fix.go"},
	)
	require.NoError(err)
	assert.Equal(start20SHA, changed["VERSION"].SHA)
	assert.Equal(releaseSHA, changed["fix.go"].SHA)
	assert.Equal(start20SHA, strings.TrimSpace(string(gitfixture.Run(t, work, "log", "-1", "--format=%H", "main", "--", "VERSION"))))
	assert.Equal(releaseSHA, strings.TrimSpace(string(gitfixture.Run(t, work, "log", "-1", "--format=%H", "main", "--", "fix.go"))))
}

func TestRepoBrowserReadBlobDecodesNonUTF8TextFiles(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)

	// "Grüße aus Köln\n" encoded in Latin-1 / Windows-1252.
	latin1 := []byte{0x47, 0x72, 0xfc, 0xdf, 0x65, 0x20, 0x61, 0x75, 0x73, 0x20, 0x4b, 0xf6, 0x6c, 0x6e, 0x0a}
	// UTF-16LE with BOM for "Hi\n".
	utf16LE := []byte{0xff, 0xfe, 'H', 0x00, 'i', 0x00, '\n', 0x00}
	require.NoError(os.WriteFile(filepath.Join(work, "latin1.txt"), latin1, 0o644))
	require.NoError(os.WriteFile(filepath.Join(work, "utf16.txt"), utf16LE, 0o644))
	require.NoError(os.WriteFile(filepath.Join(work, "binary.bin"), []byte{0x00, 0x01, 0x02, 0xff}, 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "non-utf8 text files")
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	ref := repoBrowserMainRef(t, mgr, repo)

	latinBlob, err := mgr.ReadRepoBrowserBlob(t.Context(), repo, ref, "latin1.txt")
	require.NoError(err)
	assert.False(latinBlob.Binary)
	assert.Equal("windows-1252", latinBlob.Encoding)
	assert.Equal("Grüße aus Köln\n", latinBlob.Content)

	utf16Blob, err := mgr.ReadRepoBrowserBlob(t.Context(), repo, ref, "utf16.txt")
	require.NoError(err)
	assert.False(utf16Blob.Binary)
	assert.Equal("utf-16", utf16Blob.Encoding)
	assert.Equal("Hi\n", utf16Blob.Content)

	binBlob, err := mgr.ReadRepoBrowserBlob(t.Context(), repo, ref, "binary.bin")
	require.NoError(err)
	assert.True(binBlob.Binary)
	assert.Empty(binBlob.Content)
}

func TestRepoBrowserDetectsGitLFSPointerInBlobAndAsset(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)

	pointer := "version https://git-lfs.github.com/spec/v1\n" +
		"oid sha256:4d7a214614ab2935c943f9e0ff69d22eadbb8f32b1258daaa5e2ca24d17e2393\n" +
		"size 12345\n"
	require.NoError(os.WriteFile(filepath.Join(work, "screen.png"), []byte(pointer), 0o644))
	commitTestRun(t, work, "git", "add", ".")
	commitTestRun(t, work, "git", "commit", "-m", "lfs pointer")
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	ref := repoBrowserMainRef(t, mgr, repo)

	blob, err := mgr.ReadRepoBrowserBlob(t.Context(), repo, ref, "screen.png")
	require.NoError(err)
	assert.True(blob.GitLFS)
	assert.False(blob.Binary)
	assert.Equal("text/plain; charset=utf-8", blob.MediaType)

	_, err = mgr.ReadRepoBrowserAsset(t.Context(), repo, ref, "screen.png")
	require.ErrorIs(err, ErrGitLFSAsset)
}

func TestRepoBrowserFileHistoryPaginatesAndReportsHasMore(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	mgr, repo, work := setupRepoBrowserTestRepo(t)

	const totalCommits = RepoBrowserHistoryLimit + 5
	gitfixture.AppendFileCommits(t, work, "main", "changelog.txt", totalCommits)
	commitTestRun(t, work, "git", "push", "origin", "main")
	require.NoError(mgr.RefreshRepoBrowserClone(t.Context(), repo))
	ref := repoBrowserMainRef(t, mgr, repo)

	firstPage, hasMore, err := mgr.RepoBrowserFileHistory(t.Context(), repo, ref, "changelog.txt", 0)
	require.NoError(err)
	assert.True(hasMore)
	require.Len(firstPage, RepoBrowserHistoryLimit)

	secondPage, hasMore, err := mgr.RepoBrowserFileHistory(t.Context(), repo, ref, "changelog.txt", RepoBrowserHistoryLimit)
	require.NoError(err)
	assert.False(hasMore)
	require.Len(secondPage, 5)

	seen := make(map[string]bool, totalCommits)
	for _, commit := range append(firstPage, secondPage...) {
		assert.False(seen[commit.SHA], "duplicate commit %s", commit.SHA)
		seen[commit.SHA] = true
	}
	assert.Len(seen, totalCommits)

	_, _, err = mgr.RepoBrowserFileHistory(t.Context(), repo, ref, "changelog.txt", -1)
	require.ErrorIs(err, ErrInvalidHistoryOffset)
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
