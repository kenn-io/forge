package prmonitor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
)

func widgetIdentity(remote string) *db.PlatformIdentity {
	if !strings.Contains(remote, "acme/widget") {
		return nil
	}
	return &db.PlatformIdentity{Platform: "github", Host: "github.com", Owner: "acme", Name: "widget"}
}

func TestFindExternalWorktreePR(t *testing.T) {
	setup := func(t *testing.T) (string, string) {
		t.Helper()
		worktree := gitfixture.PushedWorktree(t)
		gitfixture.Run(t, worktree, "checkout", "-b", "feature/login")
		head := gitfixture.CommitFile(t, worktree, "login.txt")
		gitfixture.Run(t, worktree, "push", "-u", "origin", "feature/login")
		gitfixture.Run(t, worktree, "remote", "set-url", "origin", "git@github.com:acme/widget.git")
		return worktree, head
	}
	find := func(t *testing.T, cwd string, candidates ...db.MergeRequest) *ExternalWorktreePR {
		t.Helper()
		monitor := New(dbtest.Open(t), Options{
			PullCandidates: &staticPullCandidateSource{candidates: candidates},
		})
		match, err := monitor.FindExternalWorktreePR(t.Context(), cwd, widgetIdentity)
		require.NoError(t, err)
		return match
	}
	pull := func(head string) db.MergeRequest {
		return db.MergeRequest{
			Number: 42, State: db.MergeRequestStateOpen, HeadBranch: "feature/login",
			HeadRepoCloneURL: "https://github.com/acme/widget.git", PlatformHeadSHA: head,
		}
	}

	t.Run("a worktree holding the pull request's head matches", func(t *testing.T) {
		worktree, head := setup(t)
		root, err := filepath.EvalSymlinks(worktree)
		require.NoError(t, err)
		match := find(t, worktree, pull(head))
		require.NotNil(t, match)
		assert.Equal(t, 42, match.Number)
		assert.Equal(t, root, match.WorktreePath)
		assert.Equal(t, "feature/login", match.Branch)
		assert.Equal(t, "acme", match.Identity.Owner)
	})
	t.Run("an agent working in a subdirectory matches its worktree", func(t *testing.T) {
		worktree, head := setup(t)
		sub := filepath.Join(worktree, "nested")
		require.NoError(t, os.Mkdir(sub, 0o755))
		root, err := filepath.EvalSymlinks(worktree)
		require.NoError(t, err)
		match := find(t, sub, pull(head))
		require.NotNil(t, match)
		assert.Equal(t, root, match.WorktreePath)
	})
	t.Run("commits past the pushed head still match", func(t *testing.T) {
		worktree, head := setup(t)
		gitfixture.CommitFile(t, worktree, "more.txt")
		assert.NotNil(t, find(t, worktree, pull(head)))
	})
	t.Run("commits past the pushed head match without an upstream", func(t *testing.T) {
		worktree, head := setup(t)
		gitfixture.Run(t, worktree, "branch", "--unset-upstream")
		gitfixture.CommitFile(t, worktree, "more.txt")
		assert.NotNil(t, find(t, worktree, pull(head)))
	})
	t.Run("a reused branch name without the head commit does not match", func(t *testing.T) {
		worktree, _ := setup(t)
		assert.Nil(t, find(t, worktree, pull(strings.Repeat("a", 40))))
	})
	t.Run("a branch with no open pull request does not match", func(t *testing.T) {
		worktree, head := setup(t)
		other := pull(head)
		other.HeadBranch = "feature/other"
		assert.Nil(t, find(t, worktree, other))
	})
	t.Run("a detached checkout does not match", func(t *testing.T) {
		worktree, head := setup(t)
		gitfixture.Run(t, worktree, "checkout", "--detach")
		assert.Nil(t, find(t, worktree, pull(head)))
	})
	t.Run("a remote for another repository does not match", func(t *testing.T) {
		worktree, head := setup(t)
		gitfixture.Run(t, worktree, "remote", "set-url", "origin", "git@github.com:other/project.git")
		assert.Nil(t, find(t, worktree, pull(head)))
	})
	t.Run("a directory outside any checkout does not match", func(t *testing.T) {
		assert.Nil(t, find(t, t.TempDir(), pull("")))
	})
}
