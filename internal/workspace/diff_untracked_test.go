package workspace

import (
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
		wantBinary    bool
		wantAdditions int
	}{
		{name: "empty file", content: ""},
		{name: "binary file with newlines", content: "\x00" + strings.Repeat("\x01\n", 250), wantBinary: true},
		{name: "NUL is the last byte Git checks", content: strings.Repeat("a", 7999) + "\x00\n", wantBinary: true},
		{name: "NUL is past the bytes Git checks", content: strings.Repeat("a", 8000) + "\x00\n", wantAdditions: 1},
		{name: "text without a final newline", content: "a\nb", wantAdditions: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			repo := gitfixture.NewRepository(t, false)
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
