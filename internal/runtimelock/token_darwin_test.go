package runtimelock

import (
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
)

func grantACL(t *testing.T, path string) {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), "chmod", "+a", "everyone allow read", path).CombinedOutput()
	require.NoError(t, err, string(output))
}
