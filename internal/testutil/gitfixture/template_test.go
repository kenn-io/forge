package gitfixture

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Copies must not share a remote, whatever characters their paths hold.
func TestCopyGivesEachTestItsOwnRemote(t *testing.T) {
	name := "plain"
	if runtime.GOOS != "windows" {
		name = `with "quotes", spaces and \ backslash`
	}
	builds := 0
	copyInto := func() string {
		root := filepath.Join(t.TempDir(), name)
		require.NoError(t, os.Mkdir(root, 0o755))
		Copy(t, root, t.Name(), func(root string) {
			builds++
			remote, work := filepath.Join(root, "remote.git"), filepath.Join(root, "work")
			Run(t, root, "init", "--bare", remote)
			Run(t, root, "clone", remote, work)
			Run(t, work, "config", "user.email", "user-a@example.com")
			Run(t, work, "config", "user.name", "User A")
			require.NoError(t, os.WriteFile(filepath.Join(work, "file.txt"), []byte("one\n"), 0o600))
			Run(t, work, "add", ".")
			Run(t, work, "commit", "-m", "one")
			Run(t, work, "push", "-u", "origin", "main")
		})
		return root
	}
	first, second := copyInto(), copyInto()
	assert.LessOrEqual(t, builds, 1, "a repeated run reuses the first template")
	assert.Empty(t, Run(t, filepath.Join(first, "work"), "status", "--porcelain"))

	Run(t, filepath.Join(first, "work"), "commit", "--allow-empty", "-m", "two")
	Run(t, filepath.Join(first, "work"), "push")
	third := copyInto()
	pushed := SHA(t, filepath.Join(first, "remote.git"), "main")
	assert.Equal(t, SHA(t, filepath.Join(first, "work"), "HEAD"), pushed)
	for _, other := range []string{second, third} {
		assert.NotEqual(t, pushed, SHA(t, filepath.Join(other, "remote.git"), "main"))
	}
}
