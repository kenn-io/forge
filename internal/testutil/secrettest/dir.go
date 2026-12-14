// Package secrettest holds fixtures for tests that read secret files.
package secrettest

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// Dir is a temp directory that passes the secret parent check under any umask.
func Dir(tb testing.TB) string {
	tb.Helper()
	dir := tb.TempDir()
	require.NoError(tb, os.Chmod(dir, 0o700))
	return dir
}
