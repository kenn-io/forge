//go:build darwin || linux

package runtimelock

import (
	"os"
	"testing"

	"go.kenn.io/forge/internal/testutil/secrettest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAuthTokenRepairsACL pins that a token with private mode bits but an ACL
// is refused by clients and repaired at startup without changing its value.
func TestAuthTokenRepairsACL(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := secrettest.Dir(t)
	path := AuthTokenPath(dir)
	require.NoError(os.WriteFile(path, []byte("tok\n"), 0o600))
	grantACL(t, path)
	info, err := os.Stat(path)
	require.NoError(err)
	require.Equal(os.FileMode(0o600), info.Mode().Perm())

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
