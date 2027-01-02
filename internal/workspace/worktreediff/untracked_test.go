package worktreediff

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/testutil/gitfixture"
)

func TestStagingUntrackedFileKeepsDiffAndTotals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		content       string
		attributes    string
		wantBinary    bool
		wantAdditions int
	}{
		{name: "empty file", content: ""},
		{name: "binary file with newlines", content: "\x00" + strings.Repeat("\x01\n", 250), wantBinary: true},
		{name: "NUL is the last byte Git checks", content: strings.Repeat("a", 7999) + "\x00\n", wantBinary: true},
		{name: "NUL is past the bytes Git checks", content: strings.Repeat("a", 8000) + "\x00\n", wantAdditions: 1},
		{name: "text without a final newline", content: "a\nb", wantAdditions: 2},
		{name: "text marked -diff", content: "a\nb\n", attributes: "*.dat -diff\n", wantBinary: true},
		{name: "empty file marked -diff", content: "", attributes: "*.dat -diff\n"},
		{name: "NUL in a file marked diff", content: "a\x00\nb\n", attributes: "*.dat diff\n", wantAdditions: 2},
		{name: "text with a diff driver", content: "a\nb\n", attributes: "*.dat diff=python\n", wantAdditions: 2},
		{name: "binary with a diff driver", content: "a\x00\n", attributes: "*.dat diff=python\n", wantBinary: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			repo := gitfixture.NewRepository(t, false)
			if tt.attributes != "" {
				repo.Write(t, ".gitattributes", tt.attributes)
				repo.Stage(t, ".gitattributes")
				gitfixture.Run(t, repo.Dir, "commit", "-m", "attributes")
			}
			repo.Write(t, "added.dat", tt.content)

			measure := func() (gitclone.DiffFile, int) {
				resolved, ok, err := ResolveSnapshotSpec(t.Context(), SnapshotSpec{WorktreePath: repo.Dir})
				require.NoError(err)
				require.True(ok)
				diff, err := PrepareSnapshot(t.Context(), resolved)
				require.NoError(err)
				require.Len(diff.Files, 1)
				added, _, ok, err := Totals(t.Context(), repo.Dir, "main")
				require.NoError(err)
				require.True(ok)
				return diff.Files[0], added
			}

			untracked, untrackedTotal := measure()
			assert.Equal(tt.wantBinary, untracked.IsBinary)
			assert.Equal(tt.wantAdditions, untracked.Additions)
			assert.Equal(tt.wantAdditions, untrackedTotal)

			// Git itself describes the file once it is in the index.
			repo.Stage(t, "added.dat")
			staged, stagedTotal := measure()
			staged.Raw = gitclone.RawEntry{} // only files Git lists have one
			assert.Equal(staged, untracked)
			assert.Equal(stagedTotal, untrackedTotal)
		})
	}
}

func TestHideWhitespaceKeepsBlankUntrackedFileMarkedBinary(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	repo := gitfixture.NewRepository(t, false)
	repo.Write(t, ".gitattributes", "*.dat -diff\n")
	repo.Stage(t, ".gitattributes")
	gitfixture.Run(t, repo.Dir, "commit", "-m", "attributes")
	repo.Write(t, "blank.dat", " \n\n")
	repo.Write(t, "blank.txt", " \n\n")

	diff, ok, err := Diff(t.Context(), repo.Dir, BaseHead, true)

	require.NoError(err)
	require.True(ok)
	require.Len(diff.Files, 1)
	assert.Equal(t, "blank.dat", diff.Files[0].Path)
	assert.True(t, diff.Files[0].IsBinary)
}

func TestStagingUntrackedSymlinkKeepsPatch(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	repo := gitfixture.NewRepository(t, false)
	// Git reads the diff attribute only for regular files.
	repo.Write(t, ".gitattributes", "link -diff\n")
	repo.Stage(t, ".gitattributes")
	gitfixture.Run(t, repo.Dir, "commit", "-m", "attributes")
	if err := os.Symlink("target.txt", filepath.Join(repo.Dir, "link")); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	const want = "diff --git a/link b/link\nnew file mode 120000\n--- /dev/null\n+++ b/link\n" +
		"@@ -0,0 +1 @@\n+target.txt\n\\ No newline at end of file\n"

	untracked, ok, err := Diff(t.Context(), repo.Dir, BaseHead, false)
	require.NoError(err)
	require.True(ok)
	require.Len(untracked.Files, 1)
	assert.Equal(t, want, untracked.Files[0].Patch)

	repo.Stage(t, "link")
	staged, ok, err := Diff(t.Context(), repo.Dir, BaseHead, false)
	require.NoError(err)
	require.True(ok)
	require.Len(staged.Files, 1)
	assert.Equal(t, want, staged.Files[0].Patch)
}

func TestDeletedThenRecreatedUntrackedFileMergesIntoSingleModifiedEntry(t *testing.T) {
	t.Parallel()
	t.Run("deleted in commit then recreated untracked", func(t *testing.T) {
		t.Parallel()
		require := require.New(t)
		assert := assert.New(t)
		repo := gitfixture.NewRepository(t, false)
		repo.Write(t, "app.txt", "line1\nold\n")
		repo.Stage(t, "app.txt")
		gitfixture.Run(t, repo.Dir, "commit", "-m", "base")
		gitfixture.Run(t, repo.Dir, "update-ref", "refs/remotes/origin/main", "HEAD")
		gitfixture.Run(t, repo.Dir, "checkout", "-b", "feature")

		gitfixture.Run(t, repo.Dir, "rm", "app.txt")
		gitfixture.Run(t, repo.Dir, "commit", "-m", "remove app")
		repo.Write(t, "app.txt", "line1\nnew\n")

		baseRef, ok, err := worktreeMergeTargetBaseRef(t.Context(), repo.Dir, "main")
		require.NoError(err)
		require.True(ok)
		files, ok, err := worktreeDiffFilesFromRef(t.Context(), repo.Dir, baseRef, false)
		require.NoError(err)
		require.True(ok)
		require.Len(files, 1)
		assert.Equal("app.txt", files[0].Path)
		assert.Equal("modified", files[0].Status)
		assert.Equal(1, files[0].Additions)
		assert.Equal(1, files[0].Deletions)

		diff, ok, err := AgainstMergeTarget(t.Context(), repo.Dir, "main", false)
		require.NoError(err)
		require.True(ok)
		require.Len(diff.Files, 1)
		assert.Equal("app.txt", diff.Files[0].Path)
		assert.Equal("modified", diff.Files[0].Status)
		assert.Equal(1, diff.Files[0].Additions)
		assert.Equal(1, diff.Files[0].Deletions)
		require.Len(diff.Files[0].Hunks, 1)
	})

	t.Run("git rm --cached against HEAD", func(t *testing.T) {
		t.Parallel()
		require := require.New(t)
		assert := assert.New(t)
		repo := gitfixture.NewRepository(t, false)
		repo.Write(t, "cached.txt", "alpha\nbeta\n")
		repo.Stage(t, "cached.txt")
		gitfixture.Run(t, repo.Dir, "commit", "-m", "add cached")

		gitfixture.Run(t, repo.Dir, "rm", "--cached", "cached.txt")

		// Identical content on disk produces no duplicate entries.
		identical, ok, err := Diff(t.Context(), repo.Dir, BaseHead, false)
		require.NoError(err)
		require.True(ok)
		assert.Empty(identical.Files)

		// Editing the untracked file produces a single modified entry.
		repo.Write(t, "cached.txt", "alpha\ngamma\n")
		edited, ok, err := Diff(t.Context(), repo.Dir, BaseHead, false)
		require.NoError(err)
		require.True(ok)
		require.Len(edited.Files, 1)
		assert.Equal("cached.txt", edited.Files[0].Path)
		assert.Equal("modified", edited.Files[0].Status)
		assert.Equal(1, edited.Files[0].Additions)
		assert.Equal(1, edited.Files[0].Deletions)
	})
}

func TestHideWhitespacePreservesRemovedLastLineWithoutTrailingNewline(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	repo := gitfixture.NewRepository(t, false)
	repo.Write(t, "check.sh", "fi\nverify_checksums\n")
	repo.Stage(t, "check.sh")
	gitfixture.Run(t, repo.Dir, "commit", "-m", "add script")

	// Remove the last line and the newline after "fi".
	repo.Write(t, "check.sh", "fi")

	diff, ok, err := Diff(t.Context(), repo.Dir, BaseHead, true)
	require.NoError(err)
	require.True(ok)
	require.Len(diff.Files, 1)
	require.Len(diff.Files[0].Hunks, 1)
	lines := diff.Files[0].Hunks[0].Lines
	require.Len(lines, 2)
	assert.Equal("context", lines[0].Type)
	assert.Equal("fi", lines[0].Content)
	assert.True(lines[0].NoNewline)
	assert.Equal("delete", lines[1].Type)
	assert.Equal("verify_checksums", lines[1].Content)
	assert.Equal(1, diff.Files[0].Deletions)
}

func TestDiffAttributesDoesNotRunFsmonitor(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	repo := gitfixture.NewRepository(t, false)
	repo.Write(t, ".gitattributes", "*.dat -diff\n")
	repo.Stage(t, ".gitattributes")
	hookDir := t.TempDir()
	marker := filepath.Join(hookDir, "ran")
	hook := filepath.Join(hookDir, "fsmonitor")
	require.NoError(gitfixture.WriteExecutable(hook, []byte("#!/bin/sh\necho ran > \""+marker+"\"\nexit 1\n")))
	gitfixture.Run(t, repo.Dir, "config", "core.fsmonitor", hook)

	attributes, err := diffAttributes(t.Context(), repo.Dir, []string{"added.dat"})

	require.NoError(err)
	assert.Equal(t, map[string]string{"added.dat": "unset"}, attributes)
	assert.NoFileExists(t, marker)
}
