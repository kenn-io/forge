package worktreediff

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/workspace/worktreegit"
)

func TestResolveDiffSnapshotSpec(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	work := gitfixture.DivergenceWorktree(t)

	resolved, ok, err := ResolveSnapshotSpec(t.Context(), SnapshotSpec{
		WorktreePath: work,
		Base:         BaseHead,
	})

	require.NoError(err)
	require.True(ok)
	assert.Equal(BaseHead, resolved.Base)
	assert.Equal("HEAD", resolved.BaseRef)
	assert.Len(resolved.BaseOID, 40)
	assert.Len(resolved.HeadOID, 40)
	assert.True(resolved.IncludeUntracked)
	assert.Equal(filepath.Clean(work), resolved.WorktreePath)
}

func TestFingerprintDiffSnapshotDetectsSameCommitCheckout(t *testing.T) {
	t.Parallel()
	work := gitfixture.DivergenceWorktree(t)
	resolved, ok, err := ResolveSnapshotSpec(t.Context(), SnapshotSpec{
		WorktreePath: work,
		Base:         BaseHead,
	})
	require.NoError(t, err)
	require.True(t, ok)
	first, err := FingerprintSnapshot(t.Context(), resolved)
	require.NoError(t, err)

	gitfixture.Run(t, work, "checkout", "-b", "other")
	second, err := FingerprintSnapshot(t.Context(), resolved)
	require.NoError(t, err)
	assert.NotEqual(t, first, second)

	gitfixture.Run(t, work, "checkout", "--detach")
	detached, err := FingerprintSnapshot(t.Context(), resolved)
	require.NoError(t, err)
	assert.NotEqual(t, second, detached)
}

func TestFingerprintDiffSnapshotDetectsDirtyContentWithoutSizeChange(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	path := filepath.Join(work, "f.txt")

	require.NoError(os.WriteFile(path, []byte("a1\n"), 0o644))
	resolved, ok, err := ResolveSnapshotSpec(t.Context(), SnapshotSpec{
		WorktreePath: work,
		Base:         BaseHead,
	})
	require.NoError(err)
	require.True(ok)
	first, err := FingerprintSnapshot(t.Context(), resolved)
	require.NoError(err)

	require.NoError(os.WriteFile(path, []byte("b1\n"), 0o644))
	second, err := FingerprintSnapshot(t.Context(), resolved)
	require.NoError(err)
	assert.NotEqual(t, first, second)
}

func TestDiffContentDigestHonorsCancellation(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "large.txt")
	require.NoError(t, os.WriteFile(path, make([]byte, 1<<20), 0o600))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, _, err := diffContentDigest(ctx, path)

	require.ErrorIs(t, err, context.Canceled)
}

func TestFingerprintDiffSnapshotDetectsUntrackedContentChange(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	path := filepath.Join(work, "new.txt")

	require.NoError(os.WriteFile(path, []byte("a1\n"), 0o644))
	resolved, ok, err := ResolveSnapshotSpec(t.Context(), SnapshotSpec{
		WorktreePath: work,
		Base:         BaseHead,
	})
	require.NoError(err)
	require.True(ok)
	first, err := FingerprintSnapshot(t.Context(), resolved)
	require.NoError(err)

	require.NoError(os.WriteFile(path, []byte("b1\n"), 0o644))
	second, err := FingerprintSnapshot(t.Context(), resolved)
	require.NoError(err)
	assert.NotEqual(t, first, second)
}

func TestFingerprintDiffSnapshotIgnoresFilesBehindIntermediateSymlink(t *testing.T) {
	t.Parallel()
	for _, lastCommit := range []bool{false, true} {
		t.Run(fmt.Sprintf("last commit %t", lastCommit), func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			repo := gitfixture.NewRepository(t, false)
			for _, body := range []string{"inside\n", "changed inside\n"} {
				repo.Write(t, "nested/deep/tracked.txt", body)
				repo.Stage(t, ".")
				gitfixture.Run(t, repo.Dir, "commit", "-m", "fixture")
			}
			outside := t.TempDir()
			require.NoError(os.MkdirAll(filepath.Join(outside, "deep"), 0o755))
			require.NoError(os.RemoveAll(filepath.Join(repo.Dir, "nested")))
			require.NoError(os.Symlink(outside, filepath.Join(repo.Dir, "nested")))
			spec := SnapshotSpec{WorktreePath: repo.Dir}
			if lastCommit {
				spec.FromSHA = gitfixture.SHA(t, repo.Dir, "HEAD^")
				spec.ToSHA = gitfixture.SHA(t, repo.Dir, "HEAD")
			}
			first, _ := readDiffSnapshot(t, spec)

			for _, name := range []string{"deep/tracked.txt", "deep/.gitattributes", ".gitattributes"} {
				require.NoError(os.WriteFile(filepath.Join(outside, name), []byte("*.txt -diff\n"), 0o600))
				after, _ := readDiffSnapshot(t, spec)
				assert.Equal(t, first, after, name)
			}
		})
	}
}

func TestFingerprintDiffSnapshotDetectsRepositoryAttributeChange(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	require.NoError(os.WriteFile(filepath.Join(work, "f.txt"), []byte("dirty\n"), 0o644))

	resolved, ok, err := ResolveSnapshotSpec(t.Context(), SnapshotSpec{
		WorktreePath: work,
		Base:         BaseHead,
	})
	require.NoError(err)
	require.True(ok)
	first, err := FingerprintSnapshot(t.Context(), resolved)
	require.NoError(err)

	gitDir := strings.TrimSpace(string(gitfixture.Run(t, work, "rev-parse", "--git-dir")))
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(work, gitDir)
	}
	require.NoError(os.MkdirAll(filepath.Join(gitDir, "info"), 0o755))
	require.NoError(os.WriteFile(
		filepath.Join(gitDir, "info", "attributes"),
		[]byte("*.txt linguist-generated\n"),
		0o644,
	))
	second, err := FingerprintSnapshot(t.Context(), resolved)
	require.NoError(err)
	assert.NotEqual(t, first, second)
}

func TestFingerprintDiffSnapshotRangeIgnoresWorktree(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	from := strings.TrimSpace(string(gitfixture.Run(t, work, "rev-parse", "HEAD^")))
	to := strings.TrimSpace(string(gitfixture.Run(t, work, "rev-parse", "HEAD")))

	resolved, ok, err := ResolveSnapshotSpec(t.Context(), SnapshotSpec{
		WorktreePath: work,
		FromSHA:      from,
		ToSHA:        to,
	})
	require.NoError(err)
	require.True(ok)
	first, err := FingerprintSnapshot(t.Context(), resolved)
	require.NoError(err)

	require.NoError(os.WriteFile(filepath.Join(work, "unrelated.txt"), []byte("dirty\n"), 0o644))
	second, err := FingerprintSnapshot(t.Context(), resolved)
	require.NoError(err)
	assert.Equal(t, first, second)
}

func TestFingerprintDiffSnapshotRangeDetectsRepositoryAttributeChange(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	work := gitfixture.DivergenceWorktree(t)
	from := strings.TrimSpace(string(gitfixture.Run(t, work, "rev-parse", "HEAD^")))
	to := strings.TrimSpace(string(gitfixture.Run(t, work, "rev-parse", "HEAD")))

	resolved, ok, err := ResolveSnapshotSpec(t.Context(), SnapshotSpec{
		WorktreePath: work,
		FromSHA:      from,
		ToSHA:        to,
	})
	require.NoError(err)
	require.True(ok)
	first, err := FingerprintSnapshot(t.Context(), resolved)
	require.NoError(err)

	gitDir := strings.TrimSpace(string(gitfixture.Run(t, work, "rev-parse", "--git-dir")))
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(work, gitDir)
	}
	require.NoError(os.MkdirAll(filepath.Join(gitDir, "info"), 0o755))
	require.NoError(os.WriteFile(filepath.Join(gitDir, "info", "attributes"), []byte("*.txt linguist-generated\n"), 0o644))
	second, err := FingerprintSnapshot(t.Context(), resolved)
	require.NoError(err)
	assert.NotEqual(first, second)
}

func TestPrepareDiffSnapshotRangeUsesCommittedAttributes(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	from := strings.TrimSpace(string(gitfixture.Run(t, work, "rev-parse", "HEAD^")))
	to := strings.TrimSpace(string(gitfixture.Run(t, work, "rev-parse", "HEAD")))
	require.NoError(os.WriteFile(
		filepath.Join(work, ".gitattributes"),
		[]byte("*.txt linguist-generated\n"),
		0o644,
	))

	resolved, ok, err := ResolveSnapshotSpec(t.Context(), SnapshotSpec{
		WorktreePath: work,
		FromSHA:      from,
		ToSHA:        to,
	})
	require.NoError(err)
	require.True(ok)
	diff, err := PrepareSnapshot(t.Context(), resolved)
	require.NoError(err)
	require.Len(diff.Files, 1)
	assert.False(t, diff.Files[0].IsGenerated)
}

func TestReadDiffSnapshotFileRejectsIntermediateSymlink(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	worktree := t.TempDir()
	outside := t.TempDir()
	require.NoError(os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret\n"), 0o600))
	require.NoError(os.Symlink(outside, filepath.Join(worktree, "nested")))
	resolved := ResolvedSnapshotSpec{
		WorktreePath:     worktree,
		IncludeUntracked: true,
	}

	content, err := ReadSnapshotFile(
		t.Context(), resolved, gitclone.DiffFile{Path: "nested/secret.txt", Status: "modified"}, "new", 1024,
	)

	require.Error(err)
	assert.Nil(t, content)
}

func TestPrepareDiffSnapshotUsesResolvedInputs(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	work := gitfixture.DivergenceWorktree(t)
	require.NoError(os.WriteFile(filepath.Join(work, "f.txt"), []byte("f1  \n"), 0o644))

	resolved, ok, err := ResolveSnapshotSpec(t.Context(), SnapshotSpec{
		WorktreePath: work,
		Base:         BaseHead,
	})
	require.NoError(err)
	require.True(ok)
	diff, err := PrepareSnapshot(t.Context(), resolved)
	require.NoError(err)
	require.Len(diff.Files, 1)
	assert.Equal("f.txt", diff.Files[0].Path)
	assert.True(diff.Files[0].IsWhitespaceOnly)
	assert.Equal(1, diff.WhitespaceOnlyCount)
}

// Branch sync keeps the tracking ref of a branch that the saved fetch
// configuration does not cover, where Git cannot resolve @{upstream}.
func TestPushedDiffAndUnpushedCommitsUseStoredRefOutsideFetchMapping(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	work := gitfixture.DivergenceWorktree(t)
	gitfixture.Run(t, work, "config", "branch.feature.remote", "origin")
	gitfixture.Run(t, work, "config", "branch.feature.merge", "refs/heads/feature")
	gitfixture.Run(t, work, "config", "remote.origin.fetch", "+refs/heads/main:refs/remotes/origin/main")
	gitfixture.Run(
		t, work, "-c", "user.name=Test", "-c", "user.email=test@example.com",
		"commit", "--allow-empty", "-m", "feature change",
	)
	stored := gitfixture.SHA(t, work, "HEAD~1")
	gitfixture.Run(t, work, "update-ref", "refs/remotes/origin/feature", stored)

	snapshot, ok, err := ResolveSnapshotSpec(t.Context(), SnapshotSpec{WorktreePath: work, Base: BasePushed})
	require.NoError(err)
	require.True(ok)
	require.Equal(stored, snapshot.BaseOID)

	unpushed, ok, err := worktreegit.UnpushedSHAs(t.Context(), work)
	require.NoError(err)
	require.True(ok)
	require.Equal(map[string]struct{}{gitfixture.SHA(t, work, "HEAD"): {}}, unpushed)
}
