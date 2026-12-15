package githubapp

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"go.kenn.io/forge/internal/testutil/secrettest"

	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/secretref"
)

func TestLoadPrivateKeyRejectsReadableFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not restrict access on Windows")
	}
	path := filepath.Join(secrettest.Dir(t), "app.pem")
	require.NoError(t, os.WriteFile(path, []byte("not-a-key"), 0o600))
	require.NoError(t, os.Chmod(path, 0o644))

	_, err := LoadPrivateKey(secretref.Ref{File: path})
	require.ErrorContains(t, err, "reading app private key")
	require.NotContains(t, err.Error(), path)
}
