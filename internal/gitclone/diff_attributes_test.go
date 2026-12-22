package gitclone

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
)

func TestDiffUsesHeadAttributes(t *testing.T) {
	t.Parallel()
	var major, minor int
	version := gitfixture.Run(t, t.TempDir(), "version")
	_, err := fmt.Sscanf(string(version), "git version %d.%d", &major, &minor)
	require.NoError(t, err)
	if major == 2 && minor < 43 {
		t.Skip("attr.tree needs Git 2.43 or newer")
	}
	repo := gitfixture.NewRepository(t, false)
	repo.Write(t, ".gitattributes", "*.blob -diff\n*.records diff\n")
	repo.Write(t, "space.blob", "a b\n")
	repo.Stage(t, ".")
	gitfixture.Run(t, repo.Dir, "commit", "-m", "attributes")
	base := gitfixture.SHA(t, repo.Dir, "HEAD")
	repo.Write(t, "a.blob", "one\ntwo\n")
	repo.Write(t, "a.records", "one\x00\ntwo\n")
	repo.Write(t, "a.txt", "one\ntwo\n")
	repo.Write(t, "b.txt", "one\x00\ntwo\n")
	repo.Write(t, "space.blob", "a  b\n")
	// The head's own rules apply, not the base's.
	repo.Write(t, "sub/.gitattributes", "*.txt -diff\n")
	repo.Write(t, "sub/c.txt", "one\n")
	repo.Stage(t, ".")
	gitfixture.Run(t, repo.Dir, "commit", "-m", "files")
	head := gitfixture.SHA(t, repo.Dir, "HEAD")
	mgr := New(t.TempDir(), nil)
	t.Cleanup(mgr.Wait)
	require.NoError(t, mgr.EnsureClone(t.Context(), "github", "example.com", "test", "repo", repo.Dir))

	type summary struct {
		path      string
		binary    bool
		additions int
		hunks     int
	}
	summarize := func(files []DiffFile) []summary {
		var out []summary
		for _, file := range files {
			assert.False(t, file.IsWhitespaceOnly, file.Path)
			out = append(out, summary{file.Path, file.IsBinary, file.Additions, len(file.Hunks)})
		}
		return out
	}

	files, err := mgr.DiffFiles(t.Context(), "github", "example.com", "test", "repo", base, head)
	require.NoError(t, err)
	assert.Equal(t, []summary{
		{path: "sub/.gitattributes", additions: 1},
		{path: "sub/c.txt", binary: true},
		{path: "a.blob", binary: true},
		{path: "a.records", additions: 2},
		{path: "a.txt", additions: 2},
		{path: "b.txt", binary: true},
		{path: "space.blob", binary: true},
	}, summarize(files))
	for _, hideWhitespace := range []bool{false, true} {
		result, err := mgr.Diff(t.Context(), "github", "example.com", "test", "repo", base, head, hideWhitespace)
		require.NoError(t, err)
		assert.Zero(t, result.WhitespaceOnlyCount)
		assert.Equal(t, []summary{
			{path: "sub/.gitattributes", additions: 1, hunks: 1},
			{path: "sub/c.txt", binary: true},
			{path: "a.blob", binary: true},
			{path: "a.records", additions: 2, hunks: 1},
			{path: "a.txt", additions: 2, hunks: 1},
			{path: "b.txt", binary: true},
			{path: "space.blob", binary: true},
		}, summarize(result.Files))
	}
}
