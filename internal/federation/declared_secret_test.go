package federation

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadDeclaredSecretRejectsReadableFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not restrict access on Windows")
	}
	path := filepath.Join(secretDir(t), "secret")
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("a", MinDeclaredSecretLength)), 0o600))
	require.NoError(t, os.Chmod(path, 0o644))

	_, err := ReadDeclaredSecret(path)
	require.ErrorContains(t, err, "read fleet enrollment secret")
	require.NotContains(t, err.Error(), path)
}

// secretDir is a temp directory that passes the secret parent check under any umask.
func secretDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))
	return dir
}
