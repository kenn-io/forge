//go:build unix

package runtimelock

import (
	"syscall"
	"testing"

	"go.kenn.io/forge/internal/testutil/secrettest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAuthTokenRejectsFIFO pins that a FIFO with no writer at the token path
// is refused instead of blocking the caller.
func TestAuthTokenRejectsFIFO(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	dir := secrettest.Dir(t)
	require.NoError(syscall.Mkfifo(AuthTokenPath(dir), 0o600))

	for _, read := range []func(string) (string, error){ReadAuthToken, EnsureAuthToken} {
		_, err := read(dir)
		require.ErrorContains(err, "not a regular file")
		assert.NotContains(err.Error(), dir)
	}
}
