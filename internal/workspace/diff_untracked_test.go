package workspace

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
				resolved, ok, err := ResolveDiffSnapshotSpec(t.Context(), DiffSnapshotSpec{WorktreePath: repo.Dir})
				require.NoError(err)
				require.True(ok)
				diff, err := PrepareDiffSnapshot(t.Context(), resolved)
				require.NoError(err)
				require.Len(diff.Files, 1)
				added, _, ok, err := WorktreeDiffTotals(t.Context(), repo.Dir, "main")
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

	diff, ok, err := WorktreeDiff(t.Context(), repo.Dir, WorktreeDiffBaseHead, true)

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

	untracked, ok, err := WorktreeDiff(t.Context(), repo.Dir, WorktreeDiffBaseHead, false)
	require.NoError(err)
	require.True(ok)
	require.Len(untracked.Files, 1)
	assert.Equal(t, want, untracked.Files[0].Patch)

	repo.Stage(t, "link")
	staged, ok, err := WorktreeDiff(t.Context(), repo.Dir, WorktreeDiffBaseHead, false)
	require.NoError(err)
	require.True(ok)
	require.Len(staged.Files, 1)
	assert.Equal(t, want, staged.Files[0].Patch)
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
	require.NoError(os.WriteFile(hook, []byte("#!/bin/sh\necho ran > \""+marker+"\"\nexit 1\n"), 0o755))
	gitfixture.Run(t, repo.Dir, "config", "core.fsmonitor", hook)

	attributes, err := diffAttributes(t.Context(), repo.Dir, []string{"added.dat"})

	require.NoError(err)
	assert.Equal(t, map[string]string{"added.dat": "unset"}, attributes)
	assert.NoFileExists(t, marker)
}
