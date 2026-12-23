package landedwork

import (
	"testing"

	gitdiff "github.com/sourcegraph/go-diff/diff"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEditHunkBytes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		body           string
		mark           int32
		removed, added string
	}{
		{"-old\n+new", 0, "old\n", "new"},
		{"-old\n+new\n", 5, "old", "new\n"},
		{"-\xff\r\n+\xfe\r\n", 0, "\xff\r\n", "\xfe\r\n"},
	} {
		run, err := editHunk(&gitdiff.Hunk{Body: []byte(tc.body), OrigNoNewlineAt: tc.mark, OrigLines: 1, NewLines: 1})
		require.NoError(t, err)
		assert.Equal(t, editRun{removed: tc.removed, added: tc.added}, run)
	}
}

func TestEditMetadataRejectsTruncation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ raw, reason string }{
		{":100644 100644\x00name\x00", "diff_metadata_invalid"},
		{":100644 100644 a b M\x00name", "diff_metadata_invalid"},
		{"garbage", "diff_metadata_truncated"},
	} {
		_, err := parseEditFiles([]byte(tc.raw))
		require.ErrorIs(t, err, errEdits)
		assert.Equal(t, tc.reason, editReason(err))
	}
}
