package runtimelock

import (
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
)

// grantACL lets Everyone read path, keeping the owner's access.
func grantACL(t *testing.T, path string) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "icacls", path, "/grant", "*S-1-1-0:R").CombinedOutput()
	require.NoError(t, err, string(out))
}
