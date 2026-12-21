package gitclone

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
)

func TestDiffKeepsSpacesAtTheEndsOfPaths(t *testing.T) {
	t.Parallel()
	require := require.New(t)

	// Windows cannot check these names out, so write them straight to Git objects.
	var stream strings.Builder
	commit := func() {
		stream.WriteString("commit refs/heads/main\ncommitter Test <test@example.test> 1700000000 +0000\ndata 0\n")
	}
	write := func(path, content string) {
		fmt.Fprintf(&stream, "M 100644 inline %q\ndata %d\n%s\n", path, len(content), content)
	}
	remove := func(path string) { fmt.Fprintf(&stream, "D %q\n", path) }

	const moved = "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\n"
	const renamed = "alpha\nbravo\ncharlie\ndelta\necho\nfoxtrot\ngolf\nhotel\n"
	const named = "red\norange\nyellow\ngreen\nblue\nindigo\nviolet\nblack\n"
	commit()
	write("notes.md", "plain before\n")
	write("notes.md ", "trailing before\n")
	write(" notes.md", "leading before\n")
	write("solo.md ", "solo before\n")
	write(" ", "blank before\n")
	write("gone.md ", "removed file\n")
	write("moved.md ", moved)
	write("renamed.md", renamed)
	write("  ", named)
	write("café.md", "accent before\n")
	write("café.md ", "accent trailing before\n")
	write("image.bin", "same\x00")
	write("image.bin ", "before\x00")
	commit()
	write("notes.md", "plain after\n")
	write("notes.md ", "trailing after\n")
	write(" notes.md", "leading after\n")
	write("solo.md ", "solo after\n")
	write(" ", "blank after\n")
	remove("gone.md ")
	write("gone.md", "unrelated words here\n")
	write("added.md ", "brand new text\n")
	remove("moved.md ")
	write("target.md", moved+"nine\n")
	remove("renamed.md")
	write("renamed.md ", renamed+"india\n")
	remove("  ")
	write("named.md", named+"white\n")
	write("café.md", "accent after\n")
	write("café.md ", "accent trailing after\n")
	write("image.bin ", "after\x00")

	remote := gitfixture.ScratchDir(t)
	gitfixture.Run(t, remote, "init", "--bare")
	// Git for Windows refuses names that end in a space while this is on.
	runner := gitsafe.Runner().WithConfig("core.protectNTFS", "false")
	_, stderr, err := runner.Run(
		t.Context(), remote, strings.NewReader(stream.String()), "fast-import", "--quiet",
	)
	require.NoError(err, string(stderr))
	base := gitfixture.SHA(t, remote, "main~1")
	head := gitfixture.SHA(t, remote, "main")

	mgr := New(t.TempDir(), nil)
	t.Cleanup(mgr.Wait)
	require.NoError(mgr.EnsureClone(t.Context(), "github", "example.com", "test", "repo", remote))
	result, err := mgr.Diff(t.Context(), "github", "example.com", "test", "repo", base, head, false)
	require.NoError(err)

	type fileChange struct {
		oldPath, status string
		binary          bool
		changes         []string
	}
	got := make(map[string]fileChange, len(result.Files))
	for _, file := range result.Files {
		change := fileChange{oldPath: file.OldPath, status: file.Status, binary: file.IsBinary}
		for _, hunk := range file.Hunks {
			for _, line := range hunk.Lines {
				if line.Type != "context" {
					change.changes = append(change.changes, line.Type+" "+line.Content)
				}
			}
		}
		got[file.Path] = change
	}
	assert.Equal(t, map[string]fileChange{
		"notes.md": {
			oldPath: "notes.md", status: "modified",
			changes: []string{"delete plain before", "add plain after"},
		},
		"notes.md ": {
			oldPath: "notes.md ", status: "modified",
			changes: []string{"delete trailing before", "add trailing after"},
		},
		" notes.md": {
			oldPath: " notes.md", status: "modified",
			changes: []string{"delete leading before", "add leading after"},
		},
		"solo.md ": {
			oldPath: "solo.md ", status: "modified",
			changes: []string{"delete solo before", "add solo after"},
		},
		" ": {
			oldPath: " ", status: "modified",
			changes: []string{"delete blank before", "add blank after"},
		},
		"gone.md ": {
			oldPath: "gone.md ", status: "deleted",
			changes: []string{"delete removed file"},
		},
		"gone.md": {
			oldPath: "gone.md", status: "added",
			changes: []string{"add unrelated words here"},
		},
		"added.md ": {
			oldPath: "added.md ", status: "added",
			changes: []string{"add brand new text"},
		},
		"target.md": {
			oldPath: "moved.md ", status: "renamed",
			changes: []string{"add nine"},
		},
		"renamed.md ": {
			oldPath: "renamed.md", status: "renamed",
			changes: []string{"add india"},
		},
		"named.md": {
			oldPath: "  ", status: "renamed",
			changes: []string{"add white"},
		},
		"café.md": {
			oldPath: "café.md", status: "modified",
			changes: []string{"delete accent before", "add accent after"},
		},
		"café.md ": {
			oldPath: "café.md ", status: "modified",
			changes: []string{"delete accent trailing before", "add accent trailing after"},
		},
		"image.bin ": {oldPath: "image.bin ", status: "modified", binary: true},
	}, got)
}
