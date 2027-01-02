package gitstatustest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
	"go.kenn.io/forge/internal/workspace"
)

const agentWorktrees = ".claude/worktrees"

// nestedWorktree adds a worktree in a folder of ws that Git ignores, as coding
// agents do.
func (f localCommitsFixture) nestedWorktree(t *testing.T, ws *workspace.Workspace, args ...string) string {
	t.Helper()
	exclude := filepath.Join(f.repo, ".git", "info", "exclude")
	require.NoError(t, os.MkdirAll(filepath.Dir(exclude), 0o755))
	require.NoError(t, os.WriteFile(exclude, []byte(".claude/\n"), 0o644))
	path := filepath.Join(ws.WorktreePath, filepath.FromSlash(agentWorktrees), "inner")
	gitfixture.Run(t, ws.WorktreePath, append([]string{"worktree", "add", path}, args...)...)
	require.Empty(t, gitfixture.Run(t, ws.WorktreePath, "status", "--porcelain"))
	return path
}

func writeNote(t *testing.T, dir string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "note.txt"), []byte("keep me\n"), 0o644))
}

func TestDeleteChecksWorktreesInsideTheWorkspace(t *testing.T) {
	for _, tt := range []struct {
		name      string
		arrange   func(t *testing.T, f localCommitsFixture, inner string)
		want      []string
		unchecked bool // The bulk count fails instead of leaving the workspace out.
	}{
		{name: "clean", arrange: func(*testing.T, localCommitsFixture, string) {}},
		{
			name: "clean and locked",
			arrange: func(t *testing.T, f localCommitsFixture, inner string) {
				t.Helper()
				gitfixture.Run(t, f.repo, "worktree", "lock", inner)
			},
		},
		{
			name: "folder gone",
			arrange: func(t *testing.T, _ localCommitsFixture, inner string) {
				t.Helper()
				require.NoError(t, os.RemoveAll(inner))
			},
		},
		{
			name: "edited file", want: []string{agentWorktrees + "/inner/base.txt"},
			arrange: func(t *testing.T, _ localCommitsFixture, inner string) {
				t.Helper()
				require.NoError(t, os.WriteFile(filepath.Join(inner, "base.txt"), []byte("edit\n"), 0o644))
				gitfixture.Run(t, inner, "add", "base.txt")
			},
		},
		{
			name: "new file while locked", want: []string{agentWorktrees + "/inner/note.txt"},
			arrange: func(t *testing.T, f localCommitsFixture, inner string) {
				t.Helper()
				gitfixture.Run(t, f.repo, "worktree", "lock", inner)
				writeNote(t, inner)
			},
		},
		{
			// Git run there would answer for the workspace instead.
			name: "no .git file", want: []string{"(" + agentWorktrees + "/inner is a worktree without its .git file, so its changes cannot be checked)"},
			unchecked: true,
			arrange: func(t *testing.T, _ localCommitsFixture, inner string) {
				t.Helper()
				writeNote(t, inner)
				require.NoError(t, os.Remove(filepath.Join(inner, ".git")))
			},
		},
	} {
		for mode, opts := range map[string]workspace.DeleteOptions{
			"confirmed": {}, "after a merge": {KeepCommits: true}, "forced": {Force: true},
		} {
			t.Run(tt.name+" "+mode, func(t *testing.T) {
				require := require.New(t)
				f := newLocalCommitsFixture(t)
				ws := f.workspace(t, "agent")
				inner := f.nestedWorktree(t, ws, "-b", "inner")
				tt.arrange(t, f, inner)
				_, err := f.manager.LocalOnlyCommits(t.Context(), []string{ws.ID}, true)
				require.Equal(tt.unchecked, err != nil, "count error: %v", err)
				stopped := false

				blockers, err := f.manager.DeleteWithOptions(t.Context(), ws.ID, opts, func(context.Context) error {
					stopped = true
					return nil
				})

				require.NoError(err)
				require.NotEmpty(gitfixture.Run(t, f.repo, "branch", "--list", "inner"))
				if opts.Force || tt.want == nil {
					require.Empty(blockers)
					require.NoDirExists(ws.WorktreePath)
					return
				}
				require.Equal(tt.want, blockers)
				require.False(stopped, "a refused delete stops no session")
				require.DirExists(inner)
				stored, err := f.manager.Get(t.Context(), ws.ID)
				require.NoError(err)
				require.NotNil(stored)
			})
		}
	}
}

// Git and Forge can name the same folder differently when a parent is a link.
func TestDeleteChecksNestedWorktreeThroughLinkedParent(t *testing.T) {
	require := require.New(t)
	f := newLocalCommitsFixture(t)
	ws := f.workspace(t, "agent")
	writeNote(t, f.nestedWorktree(t, ws, "-b", "inner"))
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Dir(ws.WorktreePath), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	linked := *ws
	linked.ID, linked.ItemKey = "linked", linked.ItemKey+"-linked"
	linked.WorktreePath = filepath.Join(link, filepath.Base(ws.WorktreePath))
	require.NoError(f.database.InsertWorkspace(t.Context(), &linked))

	blockers, err := f.manager.Delete(t.Context(), linked.ID, false, nil)

	require.NoError(err)
	require.Equal([]string{agentWorktrees + "/inner/note.txt"}, blockers)
}

// Removing the workspace removes the link, not the folder it points to.
func TestDeleteIgnoresWorktreeLinkedFromTheWorkspace(t *testing.T) {
	require := require.New(t)
	f := newLocalCommitsFixture(t)
	ws := f.workspace(t, "agent")
	outside := t.TempDir()
	require.NoError(os.Mkdir(filepath.Join(ws.WorktreePath, ".claude"), 0o755))
	if err := os.Symlink(outside, filepath.Join(ws.WorktreePath, filepath.FromSlash(agentWorktrees))); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	writeNote(t, f.nestedWorktree(t, ws, "-b", "inner"))

	blockers, err := f.manager.Delete(t.Context(), ws.ID, false, nil)

	require.NoError(err)
	require.Empty(blockers)
	require.NoDirExists(ws.WorktreePath)
	require.FileExists(filepath.Join(outside, "inner", "note.txt"))
}

func TestDeleteKeepsNestedWorkMadeDuringShutdown(t *testing.T) {
	for name, tt := range map[string]struct {
		late              func(t *testing.T, inner string)
		want              string
		expectLocalCommit bool
	}{
		"saved file":      {late: writeNote, want: agentWorktrees + "/inner/note.txt"},
		"detached commit": {late: func(t *testing.T, inner string) { t.Helper(); commitFiles(t, inner, "late") }, expectLocalCommit: true},
	} {
		t.Run(name, func(t *testing.T) {
			require := require.New(t)
			f := newLocalCommitsFixture(t)
			ws := f.workspace(t, "agent")
			inner := f.nestedWorktree(t, ws, "--detach")

			blockers, err := f.manager.Delete(t.Context(), ws.ID, false, func(context.Context) error {
				tt.late(t, inner)
				return nil
			})

			if tt.expectLocalCommit {
				localErr, ok := errors.AsType[*workspace.LocalOnlyCommitsError](err)
				require.True(ok, "want *LocalOnlyCommitsError, got %T (%v)", err, err)
				require.Equal(1, localErr.Count)
				require.NotEmpty(localErr.DiscardToken)
				require.Empty(blockers)
				require.DirExists(inner)
				return
			}
			require.NoError(err)
			require.Len(blockers, 1)
			require.Contains(blockers[0], tt.want)
			require.DirExists(inner)
		})
	}
}

func TestLocalOnlyCommitsCountsNestedWorktrees(t *testing.T) {
	f := newLocalCommitsFixture(t)
	ws := f.workspace(t, "agent")
	commitFiles(t, ws.WorktreePath, "one")
	inner := f.nestedWorktree(t, ws, "--detach")
	assert.Equal(t, 1, f.count(t, false, ws.ID), "the delete removes the nested checkout too")

	commitFiles(t, inner, "two")
	assert.Equal(t, 2, f.count(t, false, ws.ID))

	gitfixture.Run(t, inner, "switch", "-c", "inner")
	assert.Equal(t, 0, f.count(t, false, ws.ID), "the nested worktree's branch stays")
}

func TestLocalOnlyCommitsCountsCommitInNestedWorktreeBeingDeleted(t *testing.T) {
	f := newLocalCommitsFixture(t)
	leaving := f.workspace(t, "leaving")
	commitFiles(t, leaving.WorktreePath, "shared")
	ws := f.workspace(t, "agent")
	gitfixture.Run(t, ws.WorktreePath, "reset", "--hard", "leaving")
	inner := f.nestedWorktree(t, leaving, "--detach")
	started, err := f.database.BeginWorkspaceDeletion(t.Context(), leaving.ID)
	require.NoError(t, err)
	require.True(t, started)
	assert.Equal(t, 1, f.count(t, false, ws.ID), "the nested checkout goes with the other workspace")

	gitfixture.Run(t, inner, "switch", "-c", "inner")
	assert.Equal(t, 0, f.count(t, false, ws.ID), "the nested worktree's branch stays")
}

func TestDeleteProtectsSubmodulesOfNestedWorktrees(t *testing.T) {
	require := require.New(t)
	f := newLocalCommitsFixture(t)
	f.addSubmodule(t, submoduleOrigin(t), "lib")
	ws := f.workspace(t, "agent")
	inner := f.nestedWorktree(t, ws, "--detach")
	initWorkspaceSubmodules(t, inner)
	sub := filepath.Join(inner, "lib")
	gitfixture.Run(t, sub, "switch", "-c", "wip")
	commitFiles(t, sub, "one")
	gitfixture.Run(t, inner, "submodule", "update")
	require.Equal(1, f.count(t, false, ws.ID))

	_, err := f.manager.DeleteWithOptions(t.Context(), ws.ID, workspace.DeleteOptions{KeepCommits: true}, nil)
	require.ErrorContains(err, "submodule "+agentWorktrees+"/inner/lib has 1 unpushed commit")
	require.DirExists(sub)

	blockers, err := f.manager.DeleteWithOptions(t.Context(), ws.ID, workspace.DeleteOptions{DiscardCommits: true}, func(context.Context) error {
		gitfixture.Run(t, sub, "switch", "wip")
		commitFiles(t, sub, "late")
		gitfixture.Run(t, inner, "submodule", "update")
		return nil
	})
	require.NoError(err)
	require.Len(blockers, 1)
	require.Contains(blockers[0], "submodule "+agentWorktrees+"/inner/lib:refs/heads/wip moved to ")
	require.DirExists(sub)
}

func TestDeleteKeepingCommitsChecksNestedWorktrees(t *testing.T) {
	for name, tt := range map[string]struct {
		arrange func(t *testing.T, inner string)
		refusal string
	}{
		"commit on a detached HEAD": {
			arrange: func(t *testing.T, inner string) { t.Helper(); commitFiles(t, inner, "one") },
			refusal: "a detached HEAD in this workspace has commits that no branch holds",
		},
		"paused rebase holding an autostash": {
			arrange: func(t *testing.T, inner string) {
				t.Helper()
				gitfixture.Run(t, inner, "switch", "-c", "inner")
				commitFiles(t, inner, "one")
				require.NoError(t, os.WriteFile(filepath.Join(inner, trackedFile(t, inner)), []byte("edit\n"), 0o644))
				_, _, err := gitsafe.Runner().Run(t.Context(), inner, nil,
					"rebase", "--autostash", "--exec", "false", "HEAD~1")
				require.Error(t, err)
				require.Empty(t, gitfixture.Run(t, inner, "status", "--porcelain"))
			},
			refusal: "worktree " + agentWorktrees + "/inner: a rebase is in progress",
		},
	} {
		t.Run(name, func(t *testing.T) {
			require := require.New(t)
			f := newLocalCommitsFixture(t)
			ws := f.workspace(t, "agent")
			inner := f.nestedWorktree(t, ws, "--detach")
			tt.arrange(t, inner)

			blockers, err := f.manager.DeleteWithOptions(t.Context(), ws.ID, workspace.DeleteOptions{KeepCommits: true}, nil)

			require.ErrorContains(err, tt.refusal)
			require.Empty(blockers)
			require.DirExists(inner)
		})
	}
}
