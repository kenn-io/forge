package docs

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
)

func newTestRegistry(t *testing.T) (*Registry, string) {
	t.Helper()
	root := t.TempDir()
	must := func(rel, body string) {
		require := require.New(t)
		full := filepath.Join(root, rel)
		require.NoError(os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(os.WriteFile(full, []byte(body), 0o644))
	}
	must("index.md", "# Home")
	must("notes/daily/2026-05-15.md", "# Today")
	must("notes/daily/2026-05-16.md", "# Tomorrow")
	must("notes/ideas.md", "# Ideas")
	must("README.md", "# Readme")
	// Should be skipped:
	must(".git/HEAD", "ref")
	must("node_modules/foo/bar.md", "# nope")
	must("notes/image.png", "binary")

	return NewRegistry([]config.DocFolder{
		{ID: "notes", Name: "Notes", Path: root},
	}), root
}

func TestTreeListsMarkdownAndSkipsHidden(t *testing.T) {
	assert := assert.New(t)
	r, _ := newTestRegistry(t)
	tree, err := r.Tree("notes")
	require.NoError(t, err)
	assert.Equal("Notes", tree.Name)

	names := walkNames(tree)
	mustHave := []string{"index.md", "README.md", "notes/daily/2026-05-15.md", "notes/ideas.md"}
	for _, want := range mustHave {
		assert.Contains(names, want, "tree names")
	}
	for _, banned := range []string{".git/HEAD", "node_modules/foo/bar.md", "notes/image.png"} {
		assert.NotContains(names, banned, "tree names")
	}
}

func TestTreeAndSearchSkipNonRegularMarkdownEntries(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	targetDir := filepath.Join(root, "notes", "target")
	require.NoError(os.MkdirAll(targetDir, 0o755))
	link := filepath.Join(root, "notes", "directory-link.md")
	if err := os.Symlink(targetDir, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	targetFile := filepath.Join(root, "notes", "target-file.md")
	require.NoError(os.WriteFile(targetFile, []byte("symlinked target\n"), 0o644))
	fileLink := filepath.Join(root, "notes", "regular-link.md")
	require.NoError(os.Symlink(targetFile, fileLink))

	tree, err := r.Tree("notes")
	require.NoError(err)
	assert := assert.New(t)
	names := walkNames(tree)
	assert.NotContains(names, "notes/directory-link.md")
	assert.Contains(names, "notes/regular-link.md")

	hits, err := r.Search("notes", "directory-link", 0)
	require.NoError(err)
	assert.Empty(hits)
	hits, err = r.Search("notes", "regular-link", 0)
	require.NoError(err)
	require.NotEmpty(hits)
	assert.Equal("notes/regular-link.md", hits[0].RelPath)
}

func TestTreeListsServableImagesAtTheRoot(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	write := func(rel string) {
		full := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(os.WriteFile(full, []byte("image"), 0o644))
	}
	write("assets/Logo.WEBP")
	write("assets/diagram.svg")
	write("node_modules/foo/hidden.png")
	outside := filepath.Join(t.TempDir(), "secret.png")
	require.NoError(os.WriteFile(outside, []byte("secret"), 0o644))
	if err := os.Symlink(outside, filepath.Join(root, "escape.png")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	require.NoError(os.Symlink(filepath.Join(root, "assets", "diagram.svg"), filepath.Join(root, "script.png")))
	require.NoError(os.Symlink("loop.png", filepath.Join(root, "loop.png")))

	tree, err := r.Tree("notes")
	require.NoError(err)
	assert := assert.New(t)
	assert.Equal([]string{"assets/Logo.WEBP", "notes/image.png"}, tree.Images)
	assert.NotContains(walkNames(tree), "assets")
	for _, image := range tree.Images {
		_, err := r.ReadBlob("notes", image)
		assert.NoError(err, image)
	}
}

func TestTreeUnknownFolder(t *testing.T) {
	r, _ := newTestRegistry(t)
	_, err := r.Tree("missing")
	assert.ErrorIs(t, err, ErrFolderNotFound)
}

func TestTreeAndSearchSkipLoopingMarkdownSymlinks(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	r, root := newTestRegistry(t)

	loop := filepath.Join(root, "loop.md")
	if err := os.Symlink("loop.md", loop); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	require.NoError(os.Symlink("b.md", filepath.Join(root, "notes", "a.md")))
	require.NoError(os.Symlink("a.md", filepath.Join(root, "notes", "b.md")))

	tree, err := r.Tree("notes")
	require.NoError(err)
	names := walkNames(tree)
	assert.Contains(names, "notes/ideas.md")
	assert.NotContains(names, "loop.md")
	assert.NotContains(names, "notes/a.md")
	assert.NotContains(names, "notes/b.md")

	hits, err := r.Search("notes", "ideas", 0)
	require.NoError(err)
	require.NotEmpty(hits)
	assert.Equal("notes/ideas.md", hits[0].RelPath)

	all, err := r.SearchAll(t.Context(), "Ideas", 10)
	require.NoError(err)
	assert.Empty(all.Warnings)
	require.NotEmpty(all.Hits)
	assert.Equal("notes/ideas.md", all.Hits[0].RelPath)
}

func TestTreeAndSearchSkipUnreadableSubfolder(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod 0o000 does not block directory reads as root or on Windows")
	}
	require := require.New(t)
	assert := assert.New(t)
	r, root := newTestRegistry(t)

	restricted := filepath.Join(root, "lost+found")
	require.NoError(os.MkdirAll(restricted, 0o755))
	require.NoError(os.WriteFile(filepath.Join(restricted, "secret.md"), []byte("# Secret\n"), 0o644))
	require.NoError(os.Chmod(restricted, 0o000))
	t.Cleanup(func() { _ = os.Chmod(restricted, 0o755) })

	tree, err := r.Tree("notes")
	require.NoError(err)
	names := walkNames(tree)
	assert.Contains(names, "notes/ideas.md")
	assert.NotContains(names, "lost+found/secret.md")

	hits, err := r.Search("notes", "ideas", 0)
	require.NoError(err)
	require.NotEmpty(hits)
	assert.Equal("notes/ideas.md", hits[0].RelPath)

	all, err := r.SearchAll(t.Context(), "Ideas", 10)
	require.NoError(err)
	assert.Empty(all.Warnings)
	require.NotEmpty(all.Hits)
	assert.Equal("notes/ideas.md", all.Hits[0].RelPath)
}

func TestTreeFailsWhenRootFolderIsUnreadable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod 0o000 does not block directory reads as root or on Windows")
	}
	require := require.New(t)
	locked := t.TempDir()
	require.NoError(os.WriteFile(filepath.Join(locked, "index.md"), []byte("# Locked\n"), 0o644))
	require.NoError(os.Chmod(locked, 0o000))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	r := NewRegistry([]config.DocFolder{{ID: "locked", Name: "Locked", Path: locked}})
	_, err := r.Tree("locked")
	require.Error(err)

	_, err = r.SearchAll(t.Context(), "Locked", 10)
	require.Error(err)
}

func TestReadFileRoundTrip(t *testing.T) {
	r, _ := newTestRegistry(t)
	body, err := r.ReadFile("notes", "notes/ideas.md")
	require.NoError(t, err)
	assert.Equal(t, "# Ideas", string(body))
}

func TestReadFileRefusesTraversal(t *testing.T) {
	r, _ := newTestRegistry(t)
	cases := []string{
		"../../../etc/passwd",
		"notes/../../escape.md",
		"/etc/passwd",
	}
	for _, p := range cases {
		t.Run(p, func(t *testing.T) {
			_, err := r.ReadFile("notes", p)
			assert.ErrorIs(t, err, ErrOutsideFolder)
		})
	}
}

func TestReadFileRefusesEscapingSymlink(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	outside := filepath.Join(t.TempDir(), "secret.md")
	require.NoError(os.WriteFile(outside, []byte("hidden"), 0o600))
	link := filepath.Join(root, "escape.md")
	require.NoError(os.Symlink(outside, link))
	_, err := r.ReadFile("notes", "escape.md")
	assert.ErrorIs(t, err, ErrOutsideFolder, "symlink escape should be refused")
}

func TestWriteFileAtomic(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	require.NoError(r.WriteFile("notes", "notes/ideas.md", []byte("new body"), FileDigest([]byte("# Ideas"))))
	body, err := os.ReadFile(filepath.Join(root, "notes/ideas.md"))
	require.NoError(err)
	assert.Equal(t, "new body", string(body))
}

func TestWriteFilePreservesInvalidUTF8(t *testing.T) {
	r, root := newTestRegistry(t)
	target := filepath.Join(root, "notes/ideas.md")
	original := []byte("Caf\xe9")
	require.NoError(t, os.WriteFile(target, original, 0o644))

	err := r.WriteFile("notes", "notes/ideas.md", []byte("Caf� draft"), FileDigest(original))
	require.ErrorIs(t, err, ErrInvalidUTF8)
	body, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, original, body)
}

func TestWriteFileConcurrentSavesFromOneVersion(t *testing.T) {
	r, root := newTestRegistry(t)
	base := FileDigest([]byte("# Ideas"))

	// One race can pass by luck when the check and the write are split.
	for range 25 {
		require.NoError(t, os.WriteFile(filepath.Join(root, "notes/ideas.md"), []byte("# Ideas"), 0o644))
		start := make(chan struct{})
		results := make(chan error, 8)
		for i := range cap(results) {
			go func() {
				<-start
				results <- r.WriteFile("notes", "notes/ideas.md", fmt.Appendf(nil, "save %d", i), base)
			}()
		}
		close(start)

		saved := 0
		for range cap(results) {
			if err := <-results; err == nil {
				saved++
			} else {
				require.ErrorIs(t, err, ErrFileChanged)
			}
		}
		require.Equal(t, 1, saved)
	}
}

func TestWriteFilePreservesMode(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	target := filepath.Join(root, "notes/ideas.md")
	require.NoError(os.Chmod(target, 0o664))

	require.NoError(r.WriteFile("notes", "notes/ideas.md", []byte("new body"), FileDigest([]byte("# Ideas"))))

	info, err := os.Stat(target)
	require.NoError(err)
	assert.Equal(t, fs.FileMode(0o664), info.Mode().Perm())
}

func TestWriteFileRefusesNonMarkdown(t *testing.T) {
	r, _ := newTestRegistry(t)
	err := r.WriteFile("notes", "notes/foo.bin", []byte("x"), "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "only .md")
}

func TestWriteFileRefusesToSaveMissingNote(t *testing.T) {
	r, root := newTestRegistry(t)
	path := filepath.Join(root, "notes/ideas.md")
	require.NoError(t, os.Remove(path))

	err := r.WriteFile("notes", "notes/ideas.md", []byte("draft"), FileDigest([]byte("# Ideas")))
	require.ErrorIs(t, err, ErrFileChanged)
	require.NoFileExists(t, path)
}

func TestReadBlobServesImageWithMime(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	pngData := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00}
	require.NoError(os.WriteFile(filepath.Join(root, "notes/avatar.png"), pngData, 0o644))
	blob, err := r.ReadBlob("notes", "notes/avatar.png")
	require.NoError(err)
	assert := assert.New(t)
	assert.Equal("image/png", blob.ContentType)
	assert.True(bytes.Equal(blob.Body, pngData), "body mismatch")
}

func TestReadBlobRefusesNonImage(t *testing.T) {
	r, _ := newTestRegistry(t)
	_, err := r.ReadBlob("notes", "notes/ideas.md")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported extension")
}

func TestReadBlobRefusesTraversal(t *testing.T) {
	r, _ := newTestRegistry(t)
	_, err := r.ReadBlob("notes", "../escape.png")
	assert.ErrorIs(t, err, ErrOutsideFolder)
}

func TestReadBlobRefusesSVG(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	require.NoError(os.WriteFile(filepath.Join(root, "notes/icon.svg"), []byte("<svg/>"), 0o644))
	_, err := r.ReadBlob("notes", "notes/icon.svg")
	require.Error(err)
	assert.ErrorIs(t, err, ErrUnsupportedExtension)
}

func TestReadFileRefusesNonMarkdown(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	require.NoError(os.WriteFile(filepath.Join(root, "notes/secret.bin"), []byte("x"), 0o644))
	_, err := r.ReadFile("notes", "notes/secret.bin")
	require.Error(err)
	assert.Contains(t, err.Error(), "only .md")
}

func TestReadFileRefusesNonRegularMarkdownTarget(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	require.NoError(os.Mkdir(filepath.Join(root, "notes", "folder.md"), 0o755))

	_, err := r.ReadFile("notes", "notes/folder.md")
	require.ErrorIs(err, ErrInvalidFolder)
}

func TestReadBlobRefusesNonRegularImageTarget(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	require.NoError(os.Mkdir(filepath.Join(root, "notes", "avatar-dir.png"), 0o755))

	_, err := r.ReadBlob("notes", "notes/avatar-dir.png")
	require.ErrorIs(err, ErrInvalidFolder)
}

func TestReadFileRefusesIgnoredDir(t *testing.T) {
	r, _ := newTestRegistry(t)
	// .git/HEAD exists in the fixture; reading it would expose repo state.
	_, err := r.ReadFile("notes", ".git/HEAD")
	assert.ErrorIs(t, err, ErrOutsideFolder)
}

func TestCreateFileFailsOnExisting(t *testing.T) {
	r, _ := newTestRegistry(t)
	err := r.CreateFile("notes", "README.md", []byte("clobber"))
	require.ErrorIs(t, err, ErrAlreadyExists)
}

func TestCreateFileWritesNewFile(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	require.NoError(r.CreateFile("notes", "notes/new.md", []byte("# Fresh")))
	body, err := os.ReadFile(filepath.Join(root, "notes/new.md"))
	require.NoError(err)
	assert.Equal(t, "# Fresh", string(body))
}

func TestFileMutationsRefuseExistingNonRegularTargets(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	r, root := newTestRegistry(t)

	writeTarget := filepath.Join(root, "notes", "write-dir.md")
	createTarget := filepath.Join(root, "notes", "create-dir.md")
	deleteTarget := filepath.Join(root, "notes", "delete-dir.md")
	renameSource := filepath.Join(root, "notes", "rename-source.md")
	renameDest := filepath.Join(root, "notes", "rename-dest.md")
	for _, path := range []string{writeTarget, createTarget, deleteTarget, renameSource, renameDest} {
		require.NoError(os.Mkdir(path, 0o755))
	}

	err := r.WriteFile("notes", "notes/write-dir.md", []byte("x"), "")
	require.ErrorIs(err, ErrInvalidFolder)
	err = r.CreateFile("notes", "notes/create-dir.md", []byte("x"))
	require.ErrorIs(err, ErrInvalidFolder)
	err = r.DeleteFile("notes", "notes/delete-dir.md")
	require.ErrorIs(err, ErrInvalidFolder)
	err = r.RenameFile("notes", "notes/rename-source.md", "notes/new-name.md")
	require.ErrorIs(err, ErrInvalidFolder)
	err = r.RenameFile("notes", "README.md", "notes/rename-dest.md")
	require.ErrorIs(err, ErrInvalidFolder)

	for _, path := range []string{writeTarget, createTarget, deleteTarget, renameSource, renameDest} {
		info, statErr := os.Stat(path)
		require.NoError(statErr)
		assert.True(info.IsDir(), "%s should remain a directory", path)
	}
}

func TestDeleteFileRemovesAndRefuses(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	require.NoError(r.DeleteFile("notes", "notes/ideas.md"))
	if _, err := os.Stat(filepath.Join(root, "notes/ideas.md")); !errors.Is(err, os.ErrNotExist) {
		require.ErrorIs(err, os.ErrNotExist, "file should be gone")
	}
	// Refuses non-markdown.
	require.NoError(os.WriteFile(filepath.Join(root, "notes/image.png"), []byte{0}, 0o644))
	if err := r.DeleteFile("notes", "notes/image.png"); err == nil || !strings.Contains(err.Error(), "only .md") {
		require.Error(err)
		assert.Contains(t, err.Error(), "only .md")
	}
}

func TestDeleteFileRemovesSymlinkNotTarget(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	target := filepath.Join(root, "notes", "target.md")
	link := filepath.Join(root, "notes", "linked.md")
	require.NoError(os.WriteFile(target, []byte("target"), 0o644))
	require.NoError(os.Symlink(target, link))

	require.NoError(r.DeleteFile("notes", "notes/linked.md"))

	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
		require.ErrorIs(err, os.ErrNotExist)
	}
	body, err := os.ReadFile(target)
	require.NoError(err)
	assert.Equal(t, "target", string(body))
}

func TestRenameFileMovesAndRefusesCollision(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	require.NoError(r.RenameFile("notes", "notes/ideas.md", "notes/ideas-renamed.md"))
	if _, err := os.Stat(filepath.Join(root, "notes/ideas-renamed.md")); err != nil {
		require.NoError(err, "dest missing")
	}
	// Refuses to clobber an existing destination.
	err := r.RenameFile("notes", "README.md", "notes/ideas-renamed.md")
	assert.ErrorIs(t, err, ErrAlreadyExists)
}

func TestRenameFileMovesSymlinkNotTarget(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	target := filepath.Join(root, "notes", "target.md")
	link := filepath.Join(root, "notes", "linked.md")
	renamed := filepath.Join(root, "notes", "linked-renamed.md")
	require.NoError(os.WriteFile(target, []byte("target"), 0o644))
	require.NoError(os.Symlink(target, link))

	require.NoError(r.RenameFile("notes", "notes/linked.md", "notes/linked-renamed.md"))

	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
		require.ErrorIs(err, os.ErrNotExist)
	}
	info, err := os.Lstat(renamed)
	require.NoError(err)
	assert.Equal(t, fs.ModeSymlink, info.Mode()&fs.ModeSymlink)
	body, err := os.ReadFile(target)
	require.NoError(err)
	assert.Equal(t, "target", string(body))
}

func TestWriteFileRefusesSymlinkParentEscape(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)
	outside := t.TempDir()
	escape := filepath.Join(root, "escape-dir")
	require.NoError(os.Symlink(outside, escape))
	err := r.WriteFile("notes", "escape-dir/new.md", []byte("hello"), "")
	require.ErrorIs(err, ErrOutsideFolder, "expected ErrOutsideFolder for symlinked parent")
	if _, statErr := os.Stat(filepath.Join(outside, "new.md")); statErr == nil {
		require.Error(statErr, "write should not have created file outside folder")
	}
}

func TestWriteFileAllowsLeadingDotDotFilename(t *testing.T) {
	require := require.New(t)
	r, root := newTestRegistry(t)

	require.NoError(r.CreateFile("notes", "..notes.md", nil))
	require.NoError(r.WriteFile("notes", "..notes.md", []byte("ok"), FileDigest(nil)))

	got, err := os.ReadFile(filepath.Join(root, "..notes.md"))
	require.NoError(err)
	assert.Equal(t, "ok", string(got))
}

func TestSearchScoresExactBeforeSubstring(t *testing.T) {
	require := require.New(t)
	r, _ := newTestRegistry(t)
	hits, err := r.Search("notes", "ideas", 0)
	require.NoError(err)
	require.NotEmpty(hits, "expected hits for 'ideas'")
	assert.Equal(t, "ideas.md", hits[0].Name)
}

func TestSearchRespectsLimit(t *testing.T) {
	r, _ := newTestRegistry(t)
	hits, err := r.Search("notes", "2026", 1)
	require.NoError(t, err)
	assert.Len(t, hits, 1, "limit ignored")
}

// helpers --------------------------------------------------------------

func walkNames(n Node) []string {
	var out []string
	var walk func(Node)
	walk = func(node Node) {
		for _, child := range node.Children {
			if child.IsDir {
				walk(child)
				continue
			}
			out = append(out, child.RelPath)
		}
	}
	walk(n)
	return out
}

func TestRegistryAdd(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	r := NewRegistry(nil)
	dir := t.TempDir()
	require.NoError(r.Add(config.DocFolder{ID: "notes", Path: dir}))
	v, err := r.Lookup("notes")
	require.NoError(err)
	// EvalSymlinks resolves /var -> /private/var on macOS; compare against
	// whatever the resolver produced rather than the literal temp dir.
	want, _ := filepath.EvalSymlinks(dir)
	assert.Equal(want, v.Path)
	assert.Equal(filepath.Base(dir), v.Name)
	assert.Len(r.Folders(), 1)
}

func TestRegistryAddResolvesSymlinkRoot(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	parent := t.TempDir()
	target := filepath.Join(parent, "target")
	link := filepath.Join(parent, "link")
	require.NoError(os.Mkdir(target, 0o755))
	require.NoError(os.Symlink(target, link))
	r := NewRegistry(nil)

	require.NoError(r.Add(config.DocFolder{ID: "notes", Path: link}))

	got, err := r.Lookup("notes")
	require.NoError(err)
	want, err := filepath.EvalSymlinks(target)
	require.NoError(err)
	assert.Equal(want, got.Path)
}

func TestRegistryAddRejectsDuplicateID(t *testing.T) {
	r := NewRegistry(nil)
	dir := t.TempDir()
	require.NoError(t, r.Add(config.DocFolder{ID: "notes", Path: dir}))
	err := r.Add(config.DocFolder{ID: "notes", Path: dir})
	assert.ErrorIs(t, err, ErrDuplicateFolderID)
}

func TestRegistryAddRejectsMissingPath(t *testing.T) {
	r := NewRegistry(nil)
	err := r.Add(config.DocFolder{ID: "ghost", Path: "/nope/definitely-not-here"})
	require.Error(t, err, "expected error for missing path")
}

func TestRegistryAddRejectsFilePath(t *testing.T) {
	require := require.New(t)
	r := NewRegistry(nil)
	dir := t.TempDir()
	file := filepath.Join(dir, "not-a-dir.md")
	require.NoError(os.WriteFile(file, []byte("hi"), 0o644))
	err := r.Add(config.DocFolder{ID: "bad", Path: file})
	require.Error(err)
	assert.Contains(t, err.Error(), "not a directory")
}

func TestRegistryAddRequiresIDAndPath(t *testing.T) {
	r := NewRegistry(nil)
	require.Error(t, r.Add(config.DocFolder{Path: t.TempDir()}), "expected error when id is empty")
	require.Error(t, r.Add(config.DocFolder{ID: "x"}), "expected error when path is empty")
}

func TestRegistryAddRejectsNonSegmentSafeID(t *testing.T) {
	assert := assert.New(t)
	dir := t.TempDir()
	for _, id := range []string{"a/b", "with space", "..", ".", "tab\tid", "weird?id", "emoji😀"} {
		err := NewRegistry(nil).Add(config.DocFolder{ID: id, Path: dir})
		assert.ErrorIs(err, ErrInvalidFolder, "id %q should be rejected", id)
	}
}

func TestRegistryAddAcceptsSegmentSafeID(t *testing.T) {
	assert := assert.New(t)
	for _, id := range []string{"notes", "My_Docs", "team.docs", "a-b-2"} {
		err := NewRegistry(nil).Add(config.DocFolder{ID: id, Path: t.TempDir()})
		assert.NoError(err, "id %q should be accepted", id)
	}
}

func TestValidateFolderID(t *testing.T) {
	require := require.New(t)
	require.NoError(ValidateFolderID("notes"))
	require.NoError(ValidateFolderID("a.b_c-2"))
	require.ErrorIs(ValidateFolderID(""), ErrInvalidFolder)
	require.ErrorIs(ValidateFolderID("a/b"), ErrInvalidFolder)
	require.ErrorIs(ValidateFolderID(".."), ErrInvalidFolder)
}

// Duplicate ID must trump a bogus path so the error surface stays
// predictable when someone retries an "already registered" id against a
// path that's since been moved or deleted.
func TestRegistryAddDuplicateIDBeatsBadPath(t *testing.T) {
	r := NewRegistry(nil)
	dir := t.TempDir()
	require.NoError(t, r.Add(config.DocFolder{ID: "notes", Path: dir}))
	err := r.Add(config.DocFolder{ID: "notes", Path: "/nope/missing"})
	assert.ErrorIs(t, err, ErrDuplicateFolderID, "duplicate ID must beat path error")
}

func TestRegistryAddExpandsTilde(t *testing.T) {
	require := require.New(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	sub := filepath.Join(home, "Notes")
	require.NoError(os.MkdirAll(sub, 0o755))
	r := NewRegistry(nil)
	require.NoError(r.Add(config.DocFolder{ID: "notes", Path: "~/Notes"}))
	got, err := r.Lookup("notes")
	require.NoError(err)
	assert := assert.New(t)
	assert.True(strings.HasSuffix(got.Path, "Notes"), "stored path = %q, want path ending in 'Notes'", got.Path)
	assert.True(filepath.IsAbs(got.Path), "stored path = %q, want absolute", got.Path)
}

func TestRegistryAddResolvesRelative(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	t.Chdir(dir)
	require.NoError(os.Mkdir("Notes", 0o755))
	r := NewRegistry(nil)
	require.NoError(r.Add(config.DocFolder{ID: "notes", Path: "Notes"}))
	got, err := r.Lookup("notes")
	require.NoError(err)
	assert.True(t, filepath.IsAbs(got.Path), "stored path = %q, want absolute", got.Path)
}

func TestRegistryRemove(t *testing.T) {
	require := require.New(t)
	r := NewRegistry(nil)
	dir := t.TempDir()
	require.NoError(r.Add(config.DocFolder{ID: "notes", Path: dir}))
	require.NoError(r.Remove("notes"))
	if _, err := r.Lookup("notes"); !errors.Is(err, ErrFolderNotFound) {
		assert.ErrorIs(t, err, ErrFolderNotFound)
	}
	assert.Empty(t, r.Folders())
}

func TestRegistryRemoveUnknown(t *testing.T) {
	r := NewRegistry(nil)
	if err := r.Remove("ghost"); !errors.Is(err, ErrFolderNotFound) {
		assert.ErrorIs(t, err, ErrFolderNotFound)
	}
}

func TestRegistryRemovePreservesOthers(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	r := NewRegistry(nil)
	a := t.TempDir()
	b := t.TempDir()

	require.NoError(r.Add(config.DocFolder{ID: "a", Path: a}))
	require.NoError(r.Add(config.DocFolder{ID: "b", Path: b}))
	require.NoError(r.Remove("a"))
	got := r.Folders()
	require.Len(got, 1)
	assert.Equal("b", got[0].ID)
}

func TestRegistryRename(t *testing.T) {
	r := NewRegistry(nil)
	dir := t.TempDir()
	require := require.New(t)
	require.NoError(r.Add(config.DocFolder{ID: "notes", Path: dir}))
	require.NoError(r.Rename("notes", "My Notes"))
	v, _ := r.Lookup("notes")
	assert := assert.New(t)
	assert.Equal("My Notes", v.Name)
	assert.Equal("My Notes", r.Folders()[0].Name)
}

func TestRegistryRenameRejectsEmpty(t *testing.T) {
	r := NewRegistry(nil)
	dir := t.TempDir()
	require.NoError(t, r.Add(config.DocFolder{ID: "notes", Path: dir}))
	if err := r.Rename("notes", ""); err == nil {
		assert.Error(t, err, "expected error for empty name")
	}
}

func TestRegistryRenameUnknown(t *testing.T) {
	r := NewRegistry(nil)
	if err := r.Rename("ghost", "anything"); !errors.Is(err, ErrFolderNotFound) {
		assert.ErrorIs(t, err, ErrFolderNotFound)
	}
}

func TestDeriveFolderIDSanitizes(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"/tmp/My Notes!", "my-notes"},
		{"/tmp/research_papers", "research-papers"},
		{"/tmp/Notes 2026", "notes-2026"},
		{"/tmp/...", "folder"},
	}
	for _, tc := range cases {
		got := DeriveFolderID(tc.in, nil)
		assert.Equal(t, tc.want, got, "DeriveFolderID(%q)", tc.in)
	}
}

func TestDeriveFolderIDAvoidsCollisions(t *testing.T) {
	existing := []config.DocFolder{{ID: "notes"}, {ID: "notes-2"}}
	assert.Equal(t, "notes-3", DeriveFolderID("/tmp/notes", existing))
}
