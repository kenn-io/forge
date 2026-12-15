package federation

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.kenn.io/forge/internal/testutil/secrettest"

	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/secretref"
)

func TestReadDeclaredSecretRejectsReadableFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not restrict access on Windows")
	}
	path := filepath.Join(secrettest.Dir(t), "secret")
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("a", MinDeclaredSecretLength)), 0o600))
	require.NoError(t, os.Chmod(path, 0o644))

	_, err := ReadDeclaredSecret(secretref.Ref{File: path})
	require.ErrorContains(t, err, "read fleet enrollment secret")
	require.NotContains(t, err.Error(), path)
}
