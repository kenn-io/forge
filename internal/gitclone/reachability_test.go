package gitclone

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	providerplatform "go.kenn.io/forge/platform"
)

func TestCommitsReachableFrom(t *testing.T) {
	ctx := t.Context()
	mgr, shas := setupAncestryClone(t)
	assert := assert.New(t)

	absent := strings.Repeat("d", 40)
	result, err := mgr.CommitsReachableFrom(
		ctx, "github", "example.com", "acme", "widgets", shas["c2"],
		[]string{shas["c1"], shas["c2"], shas["c3"], absent, "not-a-sha"},
	)
	require.NoError(t, err)
	assert.True(result.HeadVerified)
	assert.True(result.Live[shas["c1"]], "ancestor of head is live")
	assert.True(result.Live[shas["c2"]], "head itself is live")
	assert.False(result.Live[shas["c3"]], "side branch is dead")
	assert.False(result.Live[absent], "commit absent from a head-complete clone is dead")
	_, evaluated := result.Live["not-a-sha"]
	assert.False(evaluated, "unrepresentable candidates are omitted, not judged")
}

func TestCommitsReachableFromUsesRepositoryIdentityNamespace(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	mgr, shas := setupAncestryClone(t)
	ctx := WithRepositoryIdentity(t.Context(), providerplatform.RepositoryIdentity{Key: providerplatform.RepositoryIDKey(1001)})
	legacyPath, err := mgr.ClonePath(
		"github", "example.com", "acme", "widgets",
	)
	require.NoError(err)
	identityPath, err := mgr.ClonePathForContext(
		ctx, "github", "example.com", "acme", "widgets",
	)
	require.NoError(err)
	require.NoError(os.MkdirAll(filepath.Dir(identityPath), 0o755))
	require.NoError(os.Rename(legacyPath, identityPath))

	result, err := mgr.CommitsReachableFrom(
		ctx, "github", "example.com", "acme", "widgets", shas["c2"],
		[]string{shas["c1"], shas["c3"]},
	)
	require.NoError(err)
	assert.True(result.HeadVerified)
	assert.True(result.Live[shas["c1"]])
	assert.False(result.Live[shas["c3"]])
}

func TestCommitsReachableFromMissingHead(t *testing.T) {
	ctx := t.Context()
	mgr, shas := setupAncestryClone(t)

	result, err := mgr.CommitsReachableFrom(
		ctx, "github", "example.com", "acme", "widgets", strings.Repeat("e", 40),
		[]string{shas["c1"]},
	)
	require.NoError(t, err)
	assert.False(t, result.HeadVerified)
	assert.Empty(t, result.Live)
}

func TestCommitsReachableFromMissingClone(t *testing.T) {
	ctx := t.Context()
	mgr := New(t.TempDir(), nil)

	result, err := mgr.CommitsReachableFrom(
		ctx, "github", "example.com", "acme", "widgets", strings.Repeat("a", 40),
		[]string{strings.Repeat("b", 40)},
	)
	require.NoError(t, err)
	assert.False(t, result.HeadVerified)
}

func TestCommitsReachableFromVisitBudget(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	mgr, shas := setupAncestryClone(t)
	mgr.ancestryVisitBudget = 1

	// The absent candidate can never be found, so the walk would traverse the
	// whole history; the budget stops it and reports the head unverifiable
	// instead of returning partial verdicts.
	result, err := mgr.CommitsReachableFrom(
		ctx, "github", "example.com", "acme", "widgets", shas["c2"],
		[]string{strings.Repeat("d", 40)},
	)
	require.NoError(err)
	assert.False(result.HeadVerified)
	assert.Empty(result.Live)

	// A budget that covers the history still verifies normally.
	mgr.ancestryVisitBudget = 100
	result, err = mgr.CommitsReachableFrom(
		ctx, "github", "example.com", "acme", "widgets", shas["c2"],
		[]string{shas["c1"], strings.Repeat("d", 40)},
	)
	require.NoError(err)
	assert.True(result.HeadVerified)
	assert.True(result.Live[shas["c1"]])
	assert.False(result.Live[strings.Repeat("d", 40)])
}

func TestCommitsReachableFromRejectsOversizedCommit(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	mgr, shas := setupAncestryClone(t)

	// Rebuild the clone with a head whose commit message exceeds the object
	// size cap: the walk must refuse to read it and report the head
	// unverifiable instead of decoding contributor-controlled bulk.
	clonePath, err := mgr.ClonePath("github", "example.com", "acme", "widgets")
	require.NoError(err)
	work := t.TempDir()
	commitTestRun(t, work, "git", "clone", clonePath, work)
	commitTestRun(t, work, "git", "config", "user.email", "alice@test.com")
	commitTestRun(t, work, "git", "config", "user.name", "Alice")
	messagePath := filepath.Join(t.TempDir(), "message.txt")
	require.NoError(os.WriteFile(
		messagePath, bytes.Repeat([]byte("padding padding\n"), (1<<20)/16+64), 0o644,
	))
	require.NoError(os.WriteFile(filepath.Join(work, "huge.txt"), []byte("huge\n"), 0o644))
	commitTestRun(t, work, "git", "add", "huge.txt")
	commitTestRun(t, work, "git", "commit", "-F", messagePath)
	hugeHead := gitSHA(t, work, "HEAD")
	commitTestRun(t, work, "git", "push", "origin", "HEAD:refs/heads/huge")

	result, err := mgr.CommitsReachableFrom(
		ctx, "github", "example.com", "acme", "widgets", hugeHead,
		[]string{shas["c1"]},
	)
	require.NoError(err)
	assert.False(result.HeadVerified, "oversized commit objects must not be decoded")
	assert.Empty(result.Live)
}

func TestCommitsReachableFromNoCandidates(t *testing.T) {
	ctx := t.Context()
	mgr, shas := setupAncestryClone(t)

	result, err := mgr.CommitsReachableFrom(
		ctx, "github", "example.com", "acme", "widgets", shas["c1"], nil,
	)
	require.NoError(t, err)
	assert.True(t, result.HeadVerified)
	assert.Empty(t, result.Live)
}

func TestCommitsReachableFromReleasesPackDescriptors(t *testing.T) {
	require := require.New(t)
	ctx := t.Context()
	mgr, shas := setupAncestryClone(t)

	clonePath, err := mgr.ClonePath("github", "example.com", "acme", "widgets")
	require.NoError(err)

	// Pack all loose objects so go-git must open .pack/.idx descriptors during
	// the ancestry walk.
	commitTestRun(t, clonePath, "git", "repack", "-a", "-d")
	require.GreaterOrEqual(countPackFilesInClone(t, clonePath), 1)

	openFDsBefore := 0
	if runtime.GOOS == "darwin" {
		entries, err := os.ReadDir("/dev/fd")
		require.NoError(err)
		openFDsBefore = len(entries)
	}

	for range 5 {
		result, err := mgr.CommitsReachableFrom(
			ctx, "github", "example.com", "acme", "widgets", shas["c2"],
			[]string{shas["c1"], shas["c3"]},
		)
		require.NoError(err)
		require.True(result.HeadVerified)
		require.True(result.Live[shas["c1"]])
		require.False(result.Live[shas["c3"]])
	}

	switch runtime.GOOS {
	case "windows":
		// On Windows, unclosed packfile handles block removal immediately.
		require.NoError(os.RemoveAll(clonePath))
	case "linux":
		resolvedPackDir, err := filepath.EvalSymlinks(filepath.Join(clonePath, "objects", "pack"))
		require.NoError(err)
		entries, err := os.ReadDir("/proc/self/fd")
		require.NoError(err)
		prefix := resolvedPackDir + string(filepath.Separator)
		var leaked []string
		for _, entry := range entries {
			target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
			if err != nil {
				continue
			}
			resolved, evalErr := filepath.EvalSymlinks(target)
			if evalErr != nil {
				resolved = target
			}
			if strings.HasPrefix(resolved, prefix) {
				leaked = append(leaked, target)
			}
		}
		assert.Empty(t, leaked, "CommitsReachableFrom must close go-git pack/index descriptors before returning")
	case "darwin":
		entries, err := os.ReadDir("/dev/fd")
		require.NoError(err)
		assert.LessOrEqual(t, len(entries), openFDsBefore,
			"CommitsReachableFrom must close go-git pack/index descriptors before returning")
	}
}
