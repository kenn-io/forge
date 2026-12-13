//go:build darwin || linux || windows

package runtimelock

import (
	"os"
	"runtime"
	"testing"

	"go.kenn.io/forge/internal/testutil/secrettest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/atomicfile"
)

// TestAuthTokenRepairsACL pins that a private token with an added ACL grant
// is refused by clients and repaired at startup without changing its value.
func TestAuthTokenRepairsACL(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := secrettest.Dir(t)
	path := AuthTokenPath(dir)
	require.NoError(atomicfile.WriteFile(path, []byte("tok\n"), atomicfile.WithPrivate()))
	grantACL(t, path)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		require.NoError(err)
		require.Equal(os.FileMode(0o600), info.Mode().Perm())
	}

	token, err := ReadAuthToken(dir)
	require.ErrorIs(err, ErrAuthTokenExposed)
	assert.Empty(token)

	token, err = EnsureAuthToken(dir)
	require.NoError(err)
	assert.Equal("tok", token)
	token, err = ReadAuthToken(dir)
	require.NoError(err)
	assert.Equal("tok", token)
}
