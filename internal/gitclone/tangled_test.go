//go:build integration

package gitclone

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationFetchTangledPullRequestHeadByCommit(t *testing.T) {
	remote, work := setupTestRepo(t)
	base := gitSHA(t, work, "HEAD")
	run(t, work, "git", "checkout", "-b", "gears")
	require.NoError(t, os.WriteFile(filepath.Join(work, "gears.txt"), []byte("gears\n"), 0o644))
	run(t, work, "git", "add", "gears.txt")
	run(t, work, "git", "commit", "-m", "add gears")
	head := gitSHA(t, work, "HEAD")
	// A knot keeps submitted heads outside every advertised branch and serves
	// them by commit ID.
	run(t, work, "git", "push", "origin", head+":refs/hidden/7")
	run(t, remote, "git", "config", "transfer.hideRefs", "refs/hidden")
	run(t, remote, "git", "config", "uploadpack.allowAnySHA1InWant", "true")

	manager := New(t.TempDir(), nil)
	const host, owner, name = "tangled.org", "owner.example", "widgets"
	require.NoError(t, manager.EnsureClone(t.Context(), "tangled", host, owner, name, remote))
	_, err := manager.MergeBase(t.Context(), "tangled", host, owner, name, base, head)
	require.Error(t, err, "an ordinary clone must not already hold the head")

	require.NoError(t, manager.FetchTangledPullRequestHead(t.Context(), host, owner, name, 7, head))

	mergeBase, err := manager.MergeBase(t.Context(), "tangled", host, owner, name, base, head)
	require.NoError(t, err)
	assert.Equal(t, base, mergeBase)
}
