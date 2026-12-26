package gitclone

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
)

func TestDiffCopyDetection(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	repo := gitfixture.NewRepository(t, false)
	repo.Write(t, "keep.txt", "keep\nthis\nunchanged\n")
	repo.Write(t, "source.txt", "one\ntwo\nthree\n")
	repo.Write(t, "old.txt", "rename me\n")
	repo.Stage(t, ".")
	gitfixture.Run(t, repo.Dir, "commit", "-m", "copy sources")
	base := gitfixture.SHA(t, repo.Dir, "HEAD")
	repo.Write(t, "copy.txt", "keep\nthis\nunchanged\n")
	repo.Write(t, "modified-copy.txt", "one\ntwo\nthree\n")
	repo.Write(t, "source.txt", "one\ntwo\nthree\nfour\n")
	gitfixture.Run(t, repo.Dir, "mv", "old.txt", "renamed.txt")
	repo.Stage(t, ".")
	gitfixture.Run(t, repo.Dir, "commit", "-m", "copies and rename")
	head := gitfixture.SHA(t, repo.Dir, "HEAD")
	mgr := New(t.TempDir(), nil)
	t.Cleanup(mgr.Wait)
	require.NoError(t, mgr.EnsureClone(t.Context(), "github", "example.com", "test", "repo", repo.Dir))

	want := []DiffFile{
		{Path: "copy.txt", OldPath: "copy.txt", Status: "added", Additions: 3, Hunks: []Hunk{}},
		{Path: "modified-copy.txt", OldPath: "source.txt", Status: "copied", Hunks: []Hunk{}},
		{Path: "renamed.txt", OldPath: "old.txt", Status: "renamed", Hunks: []Hunk{}},
		{Path: "source.txt", OldPath: "source.txt", Status: "modified", Additions: 1, Hunks: []Hunk{}},
	}
	files, err := mgr.DiffFiles(t.Context(), "github", "example.com", "test", "repo", base, head)
	require.NoError(t, err)
	for i := range files {
		files[i].Raw = RawEntry{}
	}
	assert.Equal(want, files)
	for _, hideWhitespace := range []bool{false, true} {
		result, err := mgr.Diff(t.Context(), "github", "example.com", "test", "repo", base, head, hideWhitespace)
		require.NoError(t, err)
		require.Len(t, result.Files, 4)
		require.Len(t, result.Files[0].Hunks, 1)
		assert.Equal([]Line{
			{Type: "add", Content: "keep", NewNum: 1},
			{Type: "add", Content: "this", NewNum: 2},
			{Type: "add", Content: "unchanged", NewNum: 3},
		}, result.Files[0].Hunks[0].Lines)
		for i := range result.Files {
			result.Files[i].Patch = ""
			result.Files[i].Hunks = []Hunk{}
			result.Files[i].Raw = RawEntry{}
		}
		assert.Equal(want, result.Files)
	}
}

func TestDiffFileAgreesWithTheWholeDiff(t *testing.T) {
	t.Parallel()
	// Windows cannot check out some of these names, or the link, so write them straight to Git objects.
	var stream strings.Builder
	commit := func() {
		stream.WriteString("commit refs/heads/main\ncommitter Test <test@example.test> 1700000000 +0000\ndata 0\n")
	}
	write := func(mode, path, content string) {
		fmt.Fprintf(&stream, "M %s inline %q\ndata %d\n%s\n", mode, path, len(content), content)
	}
	remove := func(path string) { fmt.Fprintf(&stream, "D %q\n", path) }
	commit()
	for _, path := range []string{"dir/edited.txt", "dir/[a]*.txt", "dir/aa.txt", "gone.txt", "link.txt", "same.txt", "source.txt"} {
		write("100644", path, path+"\ntwo\nthree\n")
	}
	write("100644", "old.txt", "rename me\n")
	commit()
	for _, path := range []string{"dir/edited.txt", "dir/[a]*.txt", "source.txt"} {
		write("100644", path, path+"\ntwo\nthree\nfour\n")
	}
	write("100644", "added.txt", "nothing like the others\n")
	write("100644", "copy.txt", "source.txt\ntwo\nthree\n")
	remove("old.txt")
	write("100644", "renamed.txt", "rename me\n")
	remove("gone.txt")
	write("120000", "link.txt", "same.txt")
	remote := gitfixture.ScratchDir(t)
	gitfixture.Run(t, remote, "init", "--bare")
	_, stderr, err := gitsafe.Runner().WithConfig("core.protectNTFS", "false").Run(
		t.Context(), remote, strings.NewReader(stream.String()), "fast-import", "--quiet",
	)
	require.NoError(t, err, string(stderr))
	base := gitfixture.SHA(t, remote, "main~1")
	head := gitfixture.SHA(t, remote, "main")
	mgr := New(t.TempDir(), nil)
	t.Cleanup(mgr.Wait)
	require.NoError(t, mgr.EnsureClone(t.Context(), "github", "example.com", "test", "repo", remote))

	files, err := mgr.DiffFiles(t.Context(), "github", "example.com", "test", "repo", base, head)
	require.NoError(t, err)
	want := map[string]string{}
	for _, file := range files {
		want[file.Path] = file.Status + " " + file.OldPath
	}
	require.Equal(t, map[string]string{
		"added.txt": "added added.txt", "copy.txt": "copied source.txt", "renamed.txt": "renamed old.txt",
		"gone.txt": "deleted gone.txt", "link.txt": "modified link.txt", "source.txt": "modified source.txt",
		"dir/edited.txt": "modified dir/edited.txt", "dir/[a]*.txt": "modified dir/[a]*.txt",
	}, want)

	paths := append(slices.Collect(maps.Keys(want)), "dir/aa.txt", "same.txt", "old.txt", "missing.txt", "dir", "dir/", ".", "../x", ":(top)source.txt")
	for _, path := range paths {
		file, found, err := mgr.DiffFile(t.Context(), "github", "example.com", "test", "repo", base, head, path)
		require.NoError(t, err, path)
		listed, isListed := want[path]
		assert.Equal(t, isListed, found, path)
		if found {
			assert.Equal(t, listed, file.Status+" "+file.OldPath, path)
		}
	}

	_, _, err = mgr.DiffFile(t.Context(), "github", "example.com", "test", "absent", base, head, "source.txt")
	require.ErrorIs(t, err, ErrNotFound)
	_, _, err = mgr.DiffFile(t.Context(), "github", "example.com", "test", "repo", base, strings.Repeat("1", 40), "source.txt")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestDiffIgnoresDisplayConfig(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	repo := gitfixture.NewRepository(t, false)
	repo.Write(t, "a/plan.md", "before\n")
	repo.Stage(t, ".")
	gitfixture.Run(t, repo.Dir, "commit", "-m", "add plan")
	base := gitfixture.SHA(t, repo.Dir, "HEAD")
	repo.Write(t, "a/plan.md", "after\n")
	repo.Stage(t, ".")
	gitfixture.Run(t, repo.Dir, "commit", "-m", "change plan")
	head := gitfixture.SHA(t, repo.Dir, "HEAD")
	mgr := New(t.TempDir(), nil)
	t.Cleanup(mgr.Wait)
	require.NoError(mgr.EnsureClone(t.Context(), "github", "example.com", "test", "repo", repo.Dir))
	clone, err := mgr.ClonePath("github", "example.com", "test", "repo")
	require.NoError(err)
	// A linked worktree shares the clone's config, so a user can set this there.
	worktree := filepath.Join(gitfixture.ScratchDir(t), "worktree")
	gitfixture.Run(t, clone, "worktree", "add", "--detach", worktree, head)
	gitfixture.Run(t, worktree, "config", "--local", "diff.noprefix", "true")

	result, err := mgr.Diff(t.Context(), "github", "example.com", "test", "repo", base, head, false)

	require.NoError(err)
	require.Len(result.Files, 1)
	assert.Equal(t, `diff --git a/a/plan.md b/a/plan.md
--- a/a/plan.md
+++ b/a/plan.md
@@ -1 +1 @@
-before
+after
`, result.Files[0].Patch)
}

func TestDiffFilesReportsAMissingCloneAsNotFound(t *testing.T) {
	t.Parallel()
	mgr := New(t.TempDir(), nil)
	t.Cleanup(mgr.Wait)

	_, err := mgr.DiffFiles(
		t.Context(), "github", "example.com", "test", "repo",
		"1111111111111111111111111111111111111111",
		"2222222222222222222222222222222222222222",
	)

	require.ErrorIs(t, err, ErrNotFound)
}
