package docs

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/testutil/gitfixture"
)

// seedFolder writes each entry of files to disk under a fresh tempdir
// and returns a registry rooted at it. Keys are forward-slashed
// relative paths; values are file bodies.
func seedFolder(t *testing.T, files map[string]string) (*Registry, string) {
	t.Helper()
	root := t.TempDir()
	return seedFolderAt(t, root, files), root
}

func seedFolderAt(t *testing.T, root string, files map[string]string) *Registry {
	t.Helper()
	for rel, body := range files {
		require := require.New(t)
		full := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(os.WriteFile(full, []byte(body), 0o644))
	}
	return NewRegistry([]config.DocFolder{
		{ID: "notes", Name: "Notes", Path: root},
	})
}

func TestBaselineHidesVCSAndCachesWithoutUserConfig(t *testing.T) {
	assert := assert.New(t)
	// No .gitignore / .kenn-forgeignore - baseline alone must still
	// drop .git, node_modules, and .DS_Store.
	r, _ := seedFolder(t, map[string]string{
		"kept.md":             "# Kept",
		".git/HEAD":           "ref",
		"node_modules/foo.md": "# nope",
		".DS_Store":           "blob",
		"deep/.git/config":    "ref",
	})
	tree, err := r.Tree("notes")
	require.NoError(t, err)
	names := walkNames(tree)
	assert.Contains(names, "kept.md")
	for _, banned := range []string{".git/HEAD", "node_modules/foo.md", ".DS_Store", "deep/.git/config"} {
		assert.NotContains(names, banned, "baseline should hide %q", banned)
	}
}

func TestRootGitignoreHidesPytestCache(t *testing.T) {
	assert := assert.New(t)
	// The user's specific motivating case: a Python project mixing
	// notes with code, where .pytest_cache pollutes the docs view.
	r, _ := seedFolder(t, map[string]string{
		".gitignore":               ".pytest_cache/\n",
		"kept.md":                  "# Kept",
		".pytest_cache/v/cache.md": "# nope",
	})
	tree, err := r.Tree("notes")
	require.NoError(t, err)
	names := walkNames(tree)
	assert.Contains(names, "kept.md")
	assert.NotContains(names, ".pytest_cache/v/cache.md", ".pytest_cache should be hidden")
}

func TestNestedGitignoreScopesToItsSubtree(t *testing.T) {
	assert := assert.New(t)
	// A nested .gitignore must hide files only under its own dir,
	// not its siblings.
	r, _ := seedFolder(t, map[string]string{
		"notes/.gitignore": "secret.md\n",
		"notes/kept.md":    "# kept",
		"notes/secret.md":  "shh",
		"other/secret.md":  "still here",
	})
	tree, err := r.Tree("notes")
	require.NoError(t, err)
	names := walkNames(tree)
	assert.Contains(names, "notes/kept.md")
	assert.NotContains(names, "notes/secret.md", "nested .gitignore should hide subtree files")
	assert.Contains(names, "other/secret.md", "nested .gitignore should not affect sibling dirs")
}

func TestForgeIgnoreOverlaysOnGitignore(t *testing.T) {
	assert := assert.New(t)
	// .kenn-forgeignore lives next to .gitignore at the root and
	// stacks additively - both layers can hide paths.
	r, _ := seedFolder(t, map[string]string{
		".gitignore":        "logs/\n",
		".kenn-forgeignore": "drafts/\n",
		"kept.md":           "# Kept",
		"drafts/wip.md":     "# wip",
		"logs/build.md":     "# build",
	})
	tree, err := r.Tree("notes")
	require.NoError(t, err)
	names := walkNames(tree)
	assert.Contains(names, "kept.md")
	assert.NotContains(names, "drafts/wip.md", "drafts/ should be hidden by .kenn-forgeignore")
	assert.NotContains(names, "logs/build.md", "logs/ should be hidden by .gitignore")
}

func TestMissingIgnoreFilesAreSilent(t *testing.T) {
	// Folder with no .gitignore and no .kenn-forgeignore should not
	// error - baseline applies and everything else stays visible.
	r, _ := seedFolder(t, map[string]string{
		"kept.md": "# Kept",
	})
	tree, err := r.Tree("notes")
	require.NoError(t, err, "tree without ignore files errored")
	assert.Contains(t, walkNames(tree), "kept.md", "expected kept.md visible without ignore files")
}

func TestReadFileRefusesGitignoredPath(t *testing.T) {
	r, _ := seedFolder(t, map[string]string{
		".gitignore":    "drafts/\n",
		"drafts/wip.md": "# wip",
		"kept.md":       "# kept",
	})
	if _, err := r.ReadFile("notes", "drafts/wip.md"); !errors.Is(err, ErrOutsideFolder) {
		assert.ErrorIs(t, err, ErrOutsideFolder)
	}
	// Non-ignored read still works.
	body, err := r.ReadFile("notes", "kept.md")
	require.NoError(t, err, "kept.md should read")
	assert.Equal(t, "# kept", string(body))
}

func TestWriteFileRefusesGitignoredPath(t *testing.T) {
	r, _ := seedFolder(t, map[string]string{
		".gitignore":    "drafts/\n",
		"drafts/wip.md": "old",
	})
	if err := r.WriteFile("notes", "drafts/wip.md", []byte("new"), ""); !errors.Is(err, ErrOutsideFolder) {
		assert.ErrorIs(t, err, ErrOutsideFolder)
	}
}

func TestCreateFileRefusesGitignoredPath(t *testing.T) {
	r, _ := seedFolder(t, map[string]string{
		".gitignore":    "drafts/\n",
		"drafts/wip.md": "x",
	})
	if err := r.CreateFile("notes", "drafts/new.md", []byte("# new")); !errors.Is(err, ErrOutsideFolder) {
		assert.ErrorIs(t, err, ErrOutsideFolder)
	}
}

func TestDeleteFileRefusesGitignoredPath(t *testing.T) {
	r, _ := seedFolder(t, map[string]string{
		".gitignore":    "drafts/\n",
		"drafts/wip.md": "x",
	})
	if err := r.DeleteFile("notes", "drafts/wip.md"); !errors.Is(err, ErrOutsideFolder) {
		assert.ErrorIs(t, err, ErrOutsideFolder)
	}
}

func TestRenameFileRefusesIgnoredSourceOrDest(t *testing.T) {
	r, _ := seedFolder(t, map[string]string{
		".gitignore":    "drafts/\n",
		"kept.md":       "# kept",
		"drafts/wip.md": "wip",
	})
	if err := r.RenameFile("notes", "drafts/wip.md", "moved.md"); !errors.Is(err, ErrOutsideFolder) {
		assert.ErrorIs(t, err, ErrOutsideFolder)
	}
	if err := r.RenameFile("notes", "kept.md", "drafts/kept.md"); !errors.Is(err, ErrOutsideFolder) {
		assert.ErrorIs(t, err, ErrOutsideFolder)
	}
}

func TestReadBlobRefusesGitignoredPath(t *testing.T) {
	require := require.New(t)
	r, root := seedFolder(t, map[string]string{
		".gitignore": "drafts/\n",
	})
	pngData := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	require.NoError(os.MkdirAll(filepath.Join(root, "drafts"), 0o755))
	require.NoError(os.WriteFile(filepath.Join(root, "drafts/icon.png"), pngData, 0o644))
	if _, err := r.ReadBlob("notes", "drafts/icon.png"); !errors.Is(err, ErrOutsideFolder) {
		assert.ErrorIs(t, err, ErrOutsideFolder)
	}
}

func TestReadFileRefusesForgeIgnoredPath(t *testing.T) {
	r, _ := seedFolder(t, map[string]string{
		".kenn-forgeignore": "private/\n",
		"private/diary.md":  "personal",
	})
	if _, err := r.ReadFile("notes", "private/diary.md"); !errors.Is(err, ErrOutsideFolder) {
		assert.ErrorIs(t, err, ErrOutsideFolder)
	}
}

func TestTreeDoesNotDescendIntoIgnoredDir(t *testing.T) {
	// A subtree that's wholly ignored shouldn't even be enumerated -
	// the tree walk skips the directory entirely.
	r, _ := seedFolder(t, map[string]string{
		".gitignore":           "build/\n",
		"build/deep/nested.md": "# nope",
		"kept.md":              "# kept",
	})
	tree, err := r.Tree("notes")
	require.NoError(t, err)
	for _, child := range tree.Children {
		if child.IsDir && child.Name == "build" {
			assert.False(t, child.IsDir && child.Name == "build", "build/ should be entirely absent from tree")
		}
	}
}

func TestBaselineSurvivesUserGitignore(t *testing.T) {
	// Even if a user's .gitignore is empty, baseline still applies.
	r, _ := seedFolder(t, map[string]string{
		".gitignore": "",
		"kept.md":    "# kept",
		".git/HEAD":  "ref",
	})
	tree, err := r.Tree("notes")
	require.NoError(t, err)
	names := walkNames(tree)
	assert := assert.New(t)
	assert.Contains(names, "kept.md")
	assert.NotContains(names, ".git/HEAD", "baseline must apply even with empty .gitignore")
}

// Real Git decides which notes each rule set shows. Listing, both searches and
// opening must all give that answer, in a repository and in a plain folder.
func TestIgnoreRulesAgreeWithGit(t *testing.T) {
	notes := []string{
		"a/b/c/plan.md", "a/plan.md", "drafts/plan.md", "guide+.md", "guide.md",
		"guide/drafts/plan.md", "guide/drafts/x.md", "guide/plan.md", "guidee.md",
		"manual.md", "note.md", "note1.md", "note12.md", "plan.md",
	}
	for _, tc := range []struct {
		name  string
		rules map[string]string
		// hidden pins what Git reports, so a fixture that stops
		// exercising its rule fails.
		hidden []string
	}{
		{name: "no rules"},
		{name: "directory rule and a file of that name", rules: map[string]string{".gitignore": "manual.md/\n"}},
		{name: "UTF-8 byte order mark", rules: map[string]string{".gitignore": "\ufeffmanual.md\n"}, hidden: []string{"manual.md"}},
		{name: "file rule", rules: map[string]string{".gitignore": "manual.md\n"}, hidden: []string{"manual.md"}},
		{name: "slash in brackets", rules: map[string]string{".gitignore": "guide/drafts/[p/]lan.md\n"}, hidden: []string{"guide/drafts/plan.md"}},
		{name: "escaped slash", rules: map[string]string{".gitignore": "guide/drafts\\/plan.md\n"}, hidden: []string{"guide/drafts/plan.md"}},
		{
			name: "slash in brackets in an exception", rules: map[string]string{".gitignore": "*.md\n!guide/drafts/[p/]lan.md\n"},
			hidden: slices.DeleteFunc(slices.Clone(notes), func(note string) bool { return note == "guide/drafts/plan.md" }),
		},
		{name: "inner slash anchors", rules: map[string]string{".gitignore": "drafts/plan.md\n"}, hidden: []string{"drafts/plan.md"}},
		{name: "leading slash anchors", rules: map[string]string{".gitignore": "/plan.md\n"}, hidden: []string{"plan.md"}},
		{
			name: "no slash matches at any depth", rules: map[string]string{".gitignore": "plan.md\n"},
			hidden: []string{"a/b/c/plan.md", "a/plan.md", "drafts/plan.md", "guide/drafts/plan.md", "guide/plan.md", "plan.md"},
		},
		{
			name: "directory rule at any depth", rules: map[string]string{".gitignore": "drafts/\n"},
			hidden: []string{"drafts/plan.md", "guide/drafts/plan.md", "guide/drafts/x.md"},
		},
		{name: "directory exception", rules: map[string]string{".gitignore": "guide\n!guide/\n"}},
		{
			name: "directory exception does not cover its files", rules: map[string]string{".gitignore": "*\n!guide/\n"},
			hidden: notes,
		},
		{
			name: "directory and file exceptions", rules: map[string]string{".gitignore": "*\n!guide/\n!plan.md\n"},
			hidden: []string{
				"a/b/c/plan.md", "a/plan.md", "drafts/plan.md", "guide+.md", "guide.md", "guide/drafts/plan.md",
				"guide/drafts/x.md", "guidee.md", "manual.md", "note.md", "note1.md", "note12.md",
			},
		},
		{
			name: "exception inside a hidden directory", rules: map[string]string{".gitignore": "drafts/\n!drafts/plan.md\n"},
			hidden: []string{"drafts/plan.md", "guide/drafts/plan.md", "guide/drafts/x.md"},
		},
		{name: "question mark", rules: map[string]string{".gitignore": "note?.md\n"}, hidden: []string{"note1.md"}},
		{name: "brackets", rules: map[string]string{".gitignore": "note[12].md\n"}, hidden: []string{"note1.md"}},
		{name: "literal plus", rules: map[string]string{".gitignore": "guide+.md\n"}, hidden: []string{"guide+.md"}},
		{
			name: "leading double star", rules: map[string]string{".gitignore": "**/drafts/plan.md\n"},
			hidden: []string{"drafts/plan.md", "guide/drafts/plan.md"},
		},
		{
			name: "inner double star", rules: map[string]string{".gitignore": "a/**/plan.md\n"},
			hidden: []string{"a/b/c/plan.md", "a/plan.md"},
		},
		{
			name: "trailing double star spares the directory", rules: map[string]string{".gitignore": "guide/**\n!guide/plan.md\n"},
			hidden: []string{"guide/drafts/plan.md", "guide/drafts/x.md"},
		},
		{
			name: "star exception after a rule", rules: map[string]string{".gitignore": "**/plan.md\n!*\n"},
		},
		{
			name: "nested file is anchored to its directory", rules: map[string]string{"guide/.gitignore": "/plan.md\ndrafts/x.md\n"},
			hidden: []string{"guide/drafts/x.md", "guide/plan.md"},
		},
		{
			name:   "nested file undoes a parent rule",
			rules:  map[string]string{".gitignore": "plan.md\n", "guide/.gitignore": "!plan.md\n"},
			hidden: []string{"a/b/c/plan.md", "a/plan.md", "drafts/plan.md", "plan.md"},
		},
		{
			name:   "nested file in a hidden directory undoes nothing",
			rules:  map[string]string{".gitignore": "guide/\n", "guide/.gitignore": "!plan.md\n"},
			hidden: []string{"guide/drafts/plan.md", "guide/drafts/x.md", "guide/plan.md"},
		},
		{
			name:   "comments, blanks, trailing spaces and CRLF",
			rules:  map[string]string{".gitignore": "# note.md\r\n\r\nmanual.md  \r\n/plan.md\r\n"},
			hidden: []string{"manual.md", "plan.md"},
		},
		{name: "unclosed bracket", rules: map[string]string{".gitignore": "note[1.md\nmanual.md\n"}, hidden: []string{"manual.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			root := gitfixture.ScratchDir(t)
			files := make(map[string]string)
			for _, note := range notes {
				files[note] = "roadmap"
			}
			maps.Copy(files, tc.rules)
			registry := seedFolderAt(t, root, files)
			check := func(want []string) {
				t.Helper()
				tree, err := registry.Tree("notes")
				require.NoError(err)
				assert.ElementsMatch(t, want, walkNames(tree), "tree")

				byName, err := registry.Search("notes", ".md", 0)
				require.NoError(err)
				byBody, err := registry.SearchAll(t.Context(), "roadmap", 100)
				require.NoError(err)
				var names, bodies, opened []string
				for _, hit := range byName {
					names = append(names, hit.RelPath)
				}
				for _, hit := range byBody.Hits {
					bodies = append(bodies, hit.RelPath)
				}
				for _, note := range notes {
					if _, err := registry.ReadFile("notes", note); err == nil {
						opened = append(opened, note)
					} else {
						require.ErrorIs(err, ErrOutsideFolder, note)
					}
				}
				assert.ElementsMatch(t, want, names, "filename search")
				assert.ElementsMatch(t, want, bodies, "body search")
				assert.ElementsMatch(t, want, opened, "open")
			}

			var visible []string
			for _, note := range notes {
				if !slices.Contains(tc.hidden, note) {
					visible = append(visible, note)
				}
			}
			check(visible)

			gitfixture.Run(t, root, "init")
			out := string(gitfixture.Run(t, root, "ls-files", "--others", "--exclude-standard", "-z", "--", "*.md"))
			var listed []string
			for name := range strings.SplitSeq(strings.TrimSuffix(out, "\x00"), "\x00") {
				if name != "" {
					listed = append(listed, name)
				}
			}
			assert.ElementsMatch(t, visible, listed, "git")
			check(listed)
		})
	}
}

// Forge's own rules hide clutter whatever a .gitignore says.
func TestGitignoreCannotUndoForgeRules(t *testing.T) {
	registry, _ := seedFolder(t, map[string]string{
		".kenn-forgeignore":        "private/\ndraft.md\n!node_modules/\n",
		".gitignore":               "!private/\n!draft.md\n!node_modules/\n!*.md\n",
		"guide/.gitignore":         "!private/\n!draft.md\n!node_modules/\n",
		"kept.md":                  "x",
		"draft.md":                 "x",
		"private/diary.md":         "x",
		"node_modules/readme.md":   "x",
		"guide/draft.md":           "x",
		"guide/private/diary.md":   "x",
		"guide/node_modules/a.md":  "x",
		"private/.gitignore":       "!diary.md\n",
		"node_modules/.gitignore":  "!readme.md\n",
		"guide/private/.gitignore": "!diary.md\n",
	})
	tree, err := registry.Tree("notes")
	require.NoError(t, err)
	assert.Equal(t, []string{"kept.md"}, walkNames(tree))
	for _, hidden := range []string{
		"draft.md", "private/diary.md", "node_modules/readme.md",
		"guide/draft.md", "guide/private/diary.md", "guide/node_modules/a.md",
	} {
		_, err := registry.ReadFile("notes", hidden)
		require.ErrorIs(t, err, ErrOutsideFolder, hidden)
	}
}

// Ignore rules never widen the folder: a path that leaves it is refused even
// when a rule names it as an exception, and ignore files above it are unused.
func TestIgnoreExceptionsCannotReachOutsideFolder(t *testing.T) {
	require := require.New(t)
	outer := t.TempDir()
	root := filepath.Join(outer, "notes")
	other := filepath.Join(outer, "other")
	for _, dir := range []string{root, other} {
		require.NoError(os.MkdirAll(dir, 0o755))
		require.NoError(os.WriteFile(filepath.Join(dir, "plan.md"), []byte("x"), 0o644))
	}
	require.NoError(os.WriteFile(filepath.Join(outer, ".gitignore"), []byte("notes/plan.md\nplan.md\n"), 0o644))
	require.NoError(os.WriteFile(filepath.Join(root, ".gitignore"), []byte("!*\n!link/\n!link/plan.md\n!/link.md\n"), 0o644))
	require.NoError(os.Symlink(other, filepath.Join(root, "link")))
	require.NoError(os.Symlink(filepath.Join(other, "plan.md"), filepath.Join(root, "link.md")))
	registry := NewRegistry([]config.DocFolder{{ID: "notes", Name: "Notes", Path: root}})

	tree, err := registry.Tree("notes")
	require.NoError(err)
	require.Equal([]string{"plan.md"}, walkNames(tree))
	_, err = registry.ReadFile("notes", "plan.md")
	require.NoError(err)
	for _, outside := range []string{"../other/plan.md", "link/plan.md", "link.md", filepath.Join(other, "plan.md")} {
		_, err := registry.ReadFile("notes", outside)
		require.ErrorIs(err, ErrOutsideFolder, outside)
	}
}

// A root ignore file that cannot be read closes the folder. A nested one is
// skipped, so one bad file does not hide every note. A directory in its place
// fails to read on every platform and for every user.
func TestUnreadableIgnoreFiles(t *testing.T) {
	for _, tc := range []struct {
		path   string
		closed bool
	}{
		{path: ".gitignore", closed: true},
		{path: ".kenn-forgeignore", closed: true},
		{path: "guide/.gitignore"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			registry, root := seedFolder(t, map[string]string{"guide/plan.md": "x"})
			require.NoError(t, os.Mkdir(filepath.Join(root, filepath.FromSlash(tc.path)), 0o755))
			tree, treeErr := registry.Tree("notes")
			_, readErr := registry.ReadFile("notes", "guide/plan.md")
			if tc.closed {
				require.Error(t, treeErr)
				require.Error(t, readErr)
				return
			}
			require.NoError(t, treeErr)
			assert.Equal(t, []string{"guide/plan.md"}, walkNames(tree))
			require.NoError(t, readErr)
		})
	}
}

// Windows does not consider a rooted path like /logo.png absolute.
func TestRootedPathsAreOutsideTheFolder(t *testing.T) {
	registry, _ := seedFolder(t, map[string]string{"plan.md": "x", "logo.png": "x"})
	for _, rooted := range []string{"/logo.png", "/", "//plan.md", "/guide/../plan.md"} {
		_, err := registry.ReadFile("notes", rooted)
		require.ErrorIs(t, err, ErrOutsideFolder, rooted)
		_, err = registry.ReadBlob("notes", rooted)
		require.ErrorIs(t, err, ErrOutsideFolder, rooted)
	}
}

// linkedFolder returns a folder whose "out" link leaves it. In the outside
// directory, "back" links to the folder's own "real" directory, so the notes
// under out/back are inside the folder but the path to them is not.
func linkedFolder(t *testing.T, outsideRules string) (*Registry, string) {
	t.Helper()
	require := require.New(t)
	base := t.TempDir()
	root, outside := filepath.Join(base, "notes"), filepath.Join(base, "outside")
	inside := filepath.Join(root, "real")
	require.NoError(os.MkdirAll(inside, 0o755))
	require.NoError(os.MkdirAll(outside, 0o755))
	require.NoError(os.WriteFile(filepath.Join(outside, ".gitignore"), []byte(outsideRules), 0o644))
	require.NoError(os.WriteFile(filepath.Join(inside, "plan.md"), []byte("plan"), 0o644))
	require.NoError(os.WriteFile(filepath.Join(inside, "logo.png"), []byte("logo"), 0o644))
	require.NoError(os.Symlink(outside, filepath.Join(root, "out")))
	require.NoError(os.Symlink(inside, filepath.Join(outside, "back")))
	return NewRegistry([]config.DocFolder{{ID: "notes", Name: "Notes", Path: root}}), root
}

// The outside rules would hide everything, so each success shows that they were
// not read.
func TestIgnoreFilesOutsideTheFolderAreNotRead(t *testing.T) {
	require := require.New(t)
	registry, root := linkedFolder(t, "*\n")

	body, err := registry.ReadFile("notes", "out/back/plan.md")
	require.NoError(err)
	require.Equal("plan", string(body))
	blob, err := registry.ReadBlob("notes", "out/back/logo.png")
	require.NoError(err)
	require.Equal("logo", string(blob.Body))

	require.NoError(registry.WriteFile("notes", "out/back/plan.md", []byte("saved"), FileDigest(body)))
	require.NoError(registry.CreateFile("notes", "out/back/new.md", []byte("new")))
	require.NoError(registry.RenameFile("notes", "out/back/plan.md", "out/back/moved.md"))
	body, err = os.ReadFile(filepath.Join(root, "real", "moved.md"))
	require.NoError(err)
	require.Equal("saved", string(body))
	require.NoError(registry.DeleteFile("notes", "out/back/moved.md"))
	require.NoFileExists(filepath.Join(root, "real", "moved.md"))

	// With a directory missing, containment is checked by name only.
	err = registry.CreateFile("notes", "out/missing/new.md", []byte("new"))
	require.ErrorIs(err, fs.ErrNotExist)
	require.NotErrorIs(err, ErrOutsideFolder)
}

func TestIgnoreFileLinks(t *testing.T) {
	for _, tc := range []struct {
		name, link, target string
		absolute           bool // target is joined to the folder root
		wantTree           []string
		wantErr            bool
	}{
		{name: "nested link inside the folder", link: "real/.gitignore", target: "../rules", wantTree: []string{"kept.md", "real/plan.md"}},
		{name: "nested link outside the folder", link: "real/.gitignore", target: "../../outside/.gitignore", wantTree: []string{"kept.md", "real/plan.md"}},
		{name: "root link inside the folder", link: ".gitignore", target: "rules", wantTree: []string{"kept.md", "real/plan.md"}},
		{name: "absolute root link inside the folder", link: ".gitignore", target: "rules", absolute: true, wantTree: []string{"kept.md", "real/plan.md"}},
		{name: "root link outside the folder", link: ".gitignore", target: "../outside/.gitignore", wantTree: []string{"kept.md", "real/plan.md"}},
		{name: "root forge link inside the folder", link: ".kenn-forgeignore", target: "rules", wantTree: []string{"kept.md"}},
		{name: "root forge link outside the folder", link: ".kenn-forgeignore", target: "../outside/.gitignore", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			registry, root := linkedFolder(t, "plan.md\n")
			require.NoError(os.WriteFile(filepath.Join(root, "kept.md"), []byte("x"), 0o644))
			require.NoError(os.WriteFile(filepath.Join(root, "rules"), []byte("plan.md\n"), 0o644))
			target := filepath.FromSlash(tc.target)
			if tc.absolute {
				target = filepath.Join(root, target)
			}
			require.NoError(os.Symlink(target, filepath.Join(root, filepath.FromSlash(tc.link))))

			tree, treeErr := registry.Tree("notes")
			_, openErr := registry.ReadFile("notes", "real/plan.md")
			if tc.wantErr {
				require.Error(treeErr)
				require.Error(openErr)
				return
			}
			require.NoError(treeErr)
			require.ElementsMatch(tc.wantTree, walkNames(tree))
			if slices.Contains(tc.wantTree, "real/plan.md") {
				require.NoError(openErr)
			} else {
				require.ErrorIs(openErr, ErrOutsideFolder)
			}
		})
	}
}

func TestRepeatedDoubleStar(t *testing.T) {
	p := newEntryPattern(strings.Repeat("**/a/", 24)+"plan.md", 0)
	entry := strings.Split(strings.Repeat("a/", 48)+"other.md", "/")
	assert.False(t, matchSegments(p.segments, entry))
	entry[len(entry)-1] = "plan.md"
	assert.True(t, matchSegments(p.segments, entry))
}
