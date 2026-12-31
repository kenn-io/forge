//go:build !windows

package tangledcli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform/tangled"
)

func installFakeCLI(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tangled"), []byte("#!/bin/sh\n"+script), 0o700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin:/bin")
}

func TestRunPassesTheBodyOnStdinAndIgnoresAPinnedRepository(t *testing.T) {
	t.Setenv("TANGLED_REPO", "other.example/widgets")
	installFakeCLI(t, `printf '%s|%s|%s|' "$*" "$TANGLED_REPO" "$TANGLED_INTERACTIVE"; cat`)

	out, err := Run(t.Context(), "--hello $HOME", "comment", "create")

	require.NoError(t, err)
	assert.Equal(t, "comment create||never|--hello $HOME", string(out))
}

func TestRunReturnsTheReasonAndTheOutputOfARefusal(t *testing.T) {
	installFakeCLI(t, `echo '[]'; echo 'Warning: slow' >&2; echo 'Error: Not logged in' >&2; echo 'Hint: log in' >&2; exit 1`)

	out, err := Run(t.Context(), "", "auth", "status")

	var refused *tangled.CLIError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, "Not logged in", refused.Message)
	assert.Equal(t, "[]\n", string(out))
}

func TestRunReportsAMissingCLI(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	_, err := Run(t.Context(), "", "auth", "status")

	require.ErrorIs(t, err, tangled.ErrCLINotInstalled)
}
