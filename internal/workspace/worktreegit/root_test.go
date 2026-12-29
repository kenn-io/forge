package worktreegit

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
)

func TestLinkedWorktreeRoot(t *testing.T) {
	main := gitfixture.PushedWorktree(t)
	linked := filepath.Join(gitfixture.ScratchDir(t), "linked")
	gitfixture.Run(t, main, "worktree", "add", "-q", "-b", "feature/linked", linked)
	linkedRoot, err := filepath.EvalSymlinks(linked)
	require.NoError(t, err)
	frontend := filepath.Join(linked, "frontend")
	require.NoError(t, os.MkdirAll(frontend, 0o755))
	broken := filepath.Join(gitfixture.ScratchDir(t), "broken")
	require.NoError(t, os.MkdirAll(broken, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(broken, ".git"), []byte("gitdir: "+filepath.Join(broken, "missing")+"\n"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(broken, "sub"), 0o755))
	brokenLink := filepath.Join(gitfixture.ScratchDir(t), "sub-link")
	require.NoError(t, os.Symlink(filepath.Join(broken, "sub"), brokenLink))

	for name, test := range map[string]struct {
		dir     string
		root    string
		wantErr bool
	}{
		"a folder inside a linked worktree": {dir: frontend, root: linkedRoot},
		"a main checkout":                   {dir: main},
		"a folder in no checkout":           {dir: gitfixture.ScratchDir(t)},
		"a folder that is gone":             {dir: filepath.Join(gitfixture.ScratchDir(t), "gone")},
		// Git refuses it, so it says so rather than passing for no checkout.
		"a checkout git cannot read":                {dir: broken, wantErr: true},
		"a symlink into a checkout git cannot read": {dir: brokenLink, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			root, err := LinkedRoot(t.Context(), test.dir)
			if test.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.root, root)
		})
	}
}

func TestLinkedWorktreeRootReportsAFolderItCannotOpen(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs Unix folder permissions that bind the test user")
	}
	locked := filepath.Join(gitfixture.ScratchDir(t), "locked")
	inner := filepath.Join(locked, "inner")
	require.NoError(t, os.MkdirAll(inner, 0o755))
	require.NoError(t, os.Chmod(locked, 0))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	_, err := LinkedRoot(t.Context(), inner)
	require.Error(t, err)
}
