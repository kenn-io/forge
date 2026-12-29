package gitfixture

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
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
	require.NoError(outsideRepositories(t.Context(), root))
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
			// Remotes name the directory the template was built in. A copy that
			// kept one would push into the repository every test shares.
			for _, spelling := range []string{template, filepath.ToSlash(template), configValue(template)} {
				data = bytes.ReplaceAll(data, []byte(spelling), []byte(configValue(filepath.ToSlash(root))))
			}
			if bytes.Contains(data, []byte(filepath.Base(template))) {
				return fmt.Errorf("copied Git config %s still names its template", target)
			}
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

// configValue escapes a path the way Git writes it in a config file.
func configValue(path string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(path)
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
	require.NoError(t, outsideRepositories(t.Context(), dir))
	// A failed build ends this test here and leaves the name unset, so the
	// next test reports its own failure.
	build(dir)
	templates.dirs[name] = dir
	return dir
}
