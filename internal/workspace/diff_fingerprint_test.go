package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/testutil/gitfixture"
)

func TestFingerprintDiffSnapshotTracksDiffInputs(t *testing.T) {
	t.Parallel()
	commit := func(t *testing.T, dir string) {
		t.Helper()
		gitfixture.Run(t, dir, "add", "-A")
		gitfixture.Run(t, dir, "commit", "-m", "change")
	}
	// moveSubmodule commits one more change inside the submodule at lib.
	moveSubmodule := func(t *testing.T, repo *gitfixture.Repository, body string) {
		t.Helper()
		repo.Write(t, "lib/lib.txt", body)
		commit(t, filepath.Join(repo.Dir, "lib"))
	}
	addSubmodule := func(t *testing.T, repo *gitfixture.Repository) {
		t.Helper()
		gitfixture.Run(t, repo.Dir, "init", "lib")
		gitfixture.Run(t, repo.Dir, "-C", "lib", "config", "user.email", "user-a@example.com")
		gitfixture.Run(t, repo.Dir, "-C", "lib", "config", "user.name", "User A")
		moveSubmodule(t, repo, "a\n")
		commit(t, repo.Dir)
		moveSubmodule(t, repo, "b\n")
	}
	tests := []struct {
		name string
		// lastCommit compares the last commit with its parent, not the worktree.
		lastCommit bool
		setup      func(*testing.T, *gitfixture.Repository)
		change     func(*testing.T, *gitfixture.Repository)
		wantSame   bool
	}{
		{
			name:  "submodule moves to another commit",
			setup: addSubmodule,
			change: func(t *testing.T, repo *gitfixture.Repository) {
				t.Helper()
				moveSubmodule(t, repo, "c\n")
			},
		},
		{
			name:  "submodule gets uncommitted changes",
			setup: addSubmodule,
			change: func(t *testing.T, repo *gitfixture.Repository) {
				t.Helper()
				repo.Write(t, "lib/lib.txt", "dirty\n")
			},
		},
		{
			name: "rename limit",
			setup: func(t *testing.T, repo *gitfixture.Repository) {
				t.Helper()
				bodies := map[string]string{}
				for _, name := range []string{"a", "b", "c"} {
					for _, line := range []string{"1", "2", "3", "4", "5", "6", "7", "8"} {
						bodies[name] += name + " line " + line + "\n"
					}
					repo.Write(t, name+".txt", bodies[name])
				}
				commit(t, repo.Dir)
				for name, body := range bodies {
					gitfixture.Run(t, repo.Dir, "mv", name+".txt", "new-"+name+".txt")
					repo.Write(t, "new-"+name+".txt", body+"more\n")
				}
				repo.Stage(t, ".")
			},
			change: func(t *testing.T, repo *gitfixture.Repository) {
				t.Helper()
				gitfixture.Run(t, repo.Dir, "config", "diff.renameLimit", "1")
			},
		},
		{
			name: "diff driver config",
			setup: func(t *testing.T, repo *gitfixture.Repository) {
				t.Helper()
				repo.Write(t, ".gitattributes", "*.txt diff=custom\n")
				commit(t, repo.Dir)
				repo.Write(t, "note.txt", "text\n")
				repo.Stage(t, ".")
			},
			change: func(t *testing.T, repo *gitfixture.Repository) {
				t.Helper()
				gitfixture.Run(t, repo.Dir, "config", "diff.custom.binary", "true")
			},
		},
		{
			name: "attributes file outside the repository",
			setup: func(t *testing.T, repo *gitfixture.Repository) {
				t.Helper()
				path := filepath.Join(gitfixture.ScratchDir(t), "attributes")
				require.NoError(t, os.WriteFile(path, []byte("*.txt diff\n"), 0o600))
				gitfixture.Run(t, repo.Dir, "config", "core.attributesFile", path)
				repo.Write(t, "note.txt", "text\n")
				repo.Stage(t, ".")
			},
			change: func(t *testing.T, repo *gitfixture.Repository) {
				t.Helper()
				path := string(gitfixture.Run(t, repo.Dir, "config", "-z", "core.attributesFile"))
				require.NoError(t, os.WriteFile(path[:len(path)-1], []byte("*.txt -diff\n"), 0o600))
			},
		},
		{
			name:       "worktree attributes in a commit range",
			lastCommit: true,
			setup: func(t *testing.T, repo *gitfixture.Repository) {
				t.Helper()
				repo.Write(t, ".gitattributes", "*.txt diff\n")
				commit(t, repo.Dir)
				repo.Write(t, "note.txt", "text\n")
				commit(t, repo.Dir)
			},
			change: func(t *testing.T, repo *gitfixture.Repository) {
				t.Helper()
				repo.Write(t, ".gitattributes", "*.txt -diff\n")
			},
		},
		{
			name:       "attributes and config the range does not use",
			lastCommit: true,
			setup: func(t *testing.T, repo *gitfixture.Repository) {
				t.Helper()
				repo.Write(t, "note.txt", "text\n")
				commit(t, repo.Dir)
			},
			change: func(t *testing.T, repo *gitfixture.Repository) {
				t.Helper()
				repo.Write(t, ".gitattributes", "*.blob -diff\n")
				gitfixture.Run(t, repo.Dir, "config", "branch.topic.remote", "origin")
			},
			wantSame: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			repo := gitfixture.NewRepository(t, false)
			tt.setup(t, repo)
			spec := DiffSnapshotSpec{WorktreePath: repo.Dir}
			if tt.lastCommit {
				spec.FromSHA = gitfixture.SHA(t, repo.Dir, "HEAD^")
				spec.ToSHA = gitfixture.SHA(t, repo.Dir, "HEAD")
			}
			before, beforeDiff := readDiffSnapshot(t, spec)
			unchanged, _ := readDiffSnapshot(t, spec)
			assert.Equal(t, before, unchanged)

			tt.change(t, repo)

			after, afterDiff := readDiffSnapshot(t, spec)
			if tt.wantSame {
				assert.Equal(t, beforeDiff, afterDiff)
				assert.Equal(t, before, after)
				return
			}
			assert.NotEqual(t, beforeDiff, afterDiff)
			assert.NotEqual(t, before, after)
		})
	}
}

func TestDiffSnapshotWhenDirectoryIsReplaced(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "options"), []byte("outside\n"), 0o600))
	tests := []struct {
		name    string
		replace func(path string) error
	}{
		{name: "by a file", replace: func(path string) error { return os.WriteFile(path, []byte("text\n"), 0o600) }},
		{name: "by a symlink", replace: func(path string) error { return os.Symlink(outside, path) }},
	}
	for _, tt := range tests {
		for _, staged := range []bool{false, true} {
			name := tt.name
			if staged {
				name += " and staged"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				repo := gitfixture.NewRepository(t, false)
				repo.Write(t, "config/options", "inside\n")
				repo.Stage(t, ".")
				gitfixture.Run(t, repo.Dir, "commit", "-m", "options")
				require.NoError(t, os.RemoveAll(filepath.Join(repo.Dir, "config")))
				require.NoError(t, tt.replace(filepath.Join(repo.Dir, "config")))
				if staged {
					repo.Stage(t, ".")
				}

				_, diff := readDiffSnapshot(t, DiffSnapshotSpec{WorktreePath: repo.Dir})

				require.Len(t, diff.Files, 2)
				assert.Equal(t, "config", diff.Files[0].Path)
				assert.Equal(t, "added", diff.Files[0].Status)
				assert.Equal(t, "config/options", diff.Files[1].Path)
				assert.Equal(t, "deleted", diff.Files[1].Status)
			})
		}
	}
}

func readDiffSnapshot(t *testing.T, spec DiffSnapshotSpec) (DiffFingerprint, *gitclone.DiffResult) {
	t.Helper()
	resolved, ok, err := ResolveDiffSnapshotSpec(t.Context(), spec)
	require.NoError(t, err)
	require.True(t, ok)
	fingerprint, err := FingerprintDiffSnapshot(t.Context(), resolved)
	require.NoError(t, err)
	diff, err := PrepareDiffSnapshot(t.Context(), resolved)
	require.NoError(t, err)
	return fingerprint, diff
}
