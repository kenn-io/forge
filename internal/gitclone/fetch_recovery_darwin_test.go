//go:build darwin

package gitclone

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDarwinShortProcessNameReadsCurrentProcess(t *testing.T) {
	name, ok := shortProcessName(int32(os.Getpid()))
	require.True(t, ok)
	require.NotEmpty(t, name)

	exe, err := os.Executable()
	require.NoError(t, err)
	base := filepath.Base(exe)
	assert.True(t, strings.HasPrefix(base, name), "expected p_comm %q to be a prefix of %q", name, base)
}
