package t3code

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWindowsDesktopLauncher(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), "T3 & Tools")
	launcher := filepath.Join(home, "bin", "t3.cmd")
	require.NoError(t, os.MkdirAll(filepath.Dir(launcher), 0o755))
	require.NoError(t, os.WriteFile(launcher, []byte("@echo off\r\necho %*\r\n"), 0o755))

	id := "thread:%PATH% & echo !literal!"
	out, err := CLICommand(t.Context(), launcher, "thread", "show", "--", id).Output()
	require.NoError(t, err)
	assert.Equal(t, `"thread" "show" "--" "`+id+`"`, strings.TrimSpace(string(out)))

	err = CLICommand(t.Context(), launcher, "thread", "show", "--", `bad" & echo`).Run()
	assert.ErrorContains(t, err, "invalid character")
}
