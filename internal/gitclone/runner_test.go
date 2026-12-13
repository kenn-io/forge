package gitclone

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGitRunnerReadsCurrentTrustSettings(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, file := range []string{"first", "second"} {
		path := filepath.Join(dir, file)
		t.Setenv("GIT_CONFIG_GLOBAL", path)
		for _, suffix := range []string{"one", "two"} {
			value := file + "-" + suffix
			require.NoError(t, os.WriteFile(path, []byte("[safe]\n\tdirectory = "+value+"\n"), 0o600))
			out, err := newGitRunner().Output(t.Context(), dir, "config", "--get-all", "safe.directory")
			require.NoError(t, err)
			require.Equal(t, value, strings.TrimSpace(string(out)))
		}
	}
}

// Measure preparation separately from the Git command's own work.
func BenchmarkGitCommandSetup(b *testing.B) {
	dir := b.TempDir()
	for b.Loop() {
		_ = newGitRunner().Command(b.Context(), dir, "rev-parse", "HEAD")
	}
}
