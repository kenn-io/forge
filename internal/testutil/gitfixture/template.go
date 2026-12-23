package gitfixture

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitsafe"
)

var templates = struct {
	sync.Mutex
	dirs map[string]string
}{dirs: map[string]string{}}

// Copy fills root with the repositories that build creates. It runs build once
// per test process for each name and copies the result for every test, because
// building a small history takes a dozen Git commands. build must create
// everything under the directory it is given.
func Copy(t *testing.T, root, name string, build func(root string)) {
	t.Helper()
	require := require.New(t)
	template := templateDir(t, name, build)
	var worktrees []string
	require.NoError(filepath.WalkDir(template, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(template, path)
		if err != nil {
			return err
		}
		target := filepath.Join(root, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		switch entry.Name() {
		case "config":
			// Remotes name the directory the template was built in.
			data = bytes.ReplaceAll(data, []byte(template), []byte(root))
		case "index":
			worktrees = append(worktrees, filepath.Dir(filepath.Dir(target)))
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	}))
	for _, worktree := range worktrees {
		// The index records file times and inodes, which the copy changed.
		Run(t, worktree, "update-index", "--refresh")
	}
}

func templateDir(t *testing.T, name string, build func(root string)) string {
	t.Helper()
	templates.Lock()
	defer templates.Unlock()
	if dir, ok := templates.dirs[name]; ok {
		return dir
	}
	dir, err := os.MkdirTemp(gitsafe.TestRoot(), "git-template-*")
	require.NoError(t, err)
	// A failed build ends this test here and leaves the name unset, so the
	// next test reports its own failure.
	build(dir)
	templates.dirs[name] = dir
	return dir
}
