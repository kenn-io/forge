package runtimelock

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"go.kenn.io/forge/internal/testutil/secrettest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEnsureAuthTokenConcurrentCallersReuseWinner protects startup callers
// that reach a fresh data directory together. If creation is a read-then-write
// race, callers can retain different tokens from the one left on disk.
func TestEnsureAuthTokenConcurrentCallersReuseWinner(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	const callers = 32
	dir := secrettest.Dir(t)
	gate := make(chan struct{})
	tokens := make(chan string, callers)
	errs := make(chan error, callers)
	var ready sync.WaitGroup
	ready.Add(callers)

	for range callers {
		go func() {
			ready.Done()
			<-gate
			token, err := EnsureAuthToken(dir)
			tokens <- token
			errs <- err
		}()
	}
	ready.Wait()
	close(gate)

	winner := ""
	for range callers {
		require.NoError(<-errs)
		token := <-tokens
		if winner == "" {
			winner = token
		}
		assert.Equal(winner, token)
	}
	onDisk, err := ReadAuthToken(dir)
	require.NoError(err)
	assert.Equal(winner, onDisk)
}

// TestEnsureAuthToken pins the token contract thin clients rely on:
// minted once with user-only permissions, stable across restarts.
func TestEnsureAuthToken(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := secrettest.Dir(t)

	token, err := EnsureAuthToken(dir)
	require.NoError(err)
	assert.Len(token, 64, "32 random bytes hex-encoded")

	info, err := os.Stat(AuthTokenPath(dir))
	require.NoError(err)
	assert.Equal(os.FileMode(0o600), info.Mode().Perm(),
		"file mode is the authorization boundary")

	again, err := EnsureAuthToken(dir)
	require.NoError(err)
	assert.Equal(token, again,
		"restarts must not invalidate connected clients")

	read, err := ReadAuthToken(dir)
	require.NoError(err)
	assert.Equal(token, read)
}

func TestEnsureMCPReadTokenDiffersFromAuthToken(t *testing.T) {
	require := require.New(t)
	dir := secrettest.Dir(t)
	auth, err := EnsureAuthToken(dir)
	require.NoError(err)

	read, err := EnsureMCPReadToken(dir)
	require.NoError(err)
	again, err := EnsureMCPReadToken(dir)
	require.NoError(err)

	require.Len(read, 64)
	require.NotEqual(auth, read, "the read-only token must not grant full access")
	require.Equal(read, again, "restarts must not invalidate connected clients")
	info, err := os.Stat(filepath.Join(dir, "mcp_read_token"))
	require.NoError(err)
	require.Equal(os.FileMode(0o600), info.Mode().Perm())
}

// TestReadAuthTokenAbsent reports empty (not an error) when no token
// was ever minted, so probing clients can distinguish "no auth" from
// failure.
func TestReadAuthTokenAbsent(t *testing.T) {
	token, err := ReadAuthToken(t.TempDir())
	require.NoError(t, err)
	assert.Empty(t, token)
}

// TestEnsureAuthTokenRestrictsExistingMode pins the boundary repair:
// a token file that pre-exists with loose permissions is chmodded
// back to 0600 on reuse.
func TestEnsureAuthTokenRestrictsExistingMode(t *testing.T) {
	require := require.New(t)
	dir := secrettest.Dir(t)
	require.NoError(os.WriteFile(
		AuthTokenPath(dir), []byte("tok\n"), 0o644,
	))

	token, err := EnsureAuthToken(dir)
	require.NoError(err)
	require.Equal("tok", token)
	info, err := os.Stat(AuthTokenPath(dir))
	require.NoError(err)
	require.Equal(os.FileMode(0o600), info.Mode().Perm())
}

// TestEnsureAuthTokenRepairsMaxSizeToken pins that repairing a loose token at
// the size limit leaves it readable.
func TestEnsureAuthTokenRepairsMaxSizeToken(t *testing.T) {
	require := require.New(t)
	dir := secrettest.Dir(t)
	want := string(bytes.Repeat([]byte("a"), maxAuthTokenBytes))
	require.NoError(os.WriteFile(AuthTokenPath(dir), []byte(want), 0o644))
	require.NoError(os.Chmod(AuthTokenPath(dir), 0o644))

	_, err := EnsureAuthToken(dir)
	require.NoError(err)
	got, err := ReadAuthToken(dir)
	require.NoError(err)
	require.Equal(want, got)
}

// TestEnsureAuthTokenReplacesEmptyFile pins that an empty token file
// is replaced by a fresh mint with restricted mode.
func TestEnsureAuthTokenReplacesEmptyFile(t *testing.T) {
	require := require.New(t)
	dir := secrettest.Dir(t)
	require.NoError(os.WriteFile(AuthTokenPath(dir), nil, 0o644))

	token, err := EnsureAuthToken(dir)
	require.NoError(err)
	require.Len(token, 64)
	info, err := os.Stat(AuthTokenPath(dir))
	require.NoError(err)
	require.Equal(os.FileMode(0o600), info.Mode().Perm())
}

// TestEnsureAuthTokenKeepsLinkedFile pins that a token published through a
// link keeps its value and the link, and only its target is rewritten.
func TestEnsureAuthTokenKeepsLinkedFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks needs elevation on Windows")
	}
	require := require.New(t)
	assert := assert.New(t)
	dir := secrettest.Dir(t)
	target := filepath.Join(secrettest.Dir(t), "token")
	require.NoError(os.WriteFile(target, []byte("tok\n"), 0o644))
	require.NoError(os.Symlink(target, AuthTokenPath(dir)))

	token, err := EnsureAuthToken(dir)
	require.NoError(err)
	assert.Equal("tok", token)
	info, err := os.Lstat(AuthTokenPath(dir))
	require.NoError(err)
	assert.NotZero(info.Mode()&os.ModeSymlink, "the link must survive")
	info, err = os.Stat(target)
	require.NoError(err)
	assert.Equal(os.FileMode(0o600), info.Mode().Perm())
}

// TestEnsureAuthTokenStartsUnderGroupWritableDataDir pins that data
// directories created under umask 002 keep starting.
func TestEnsureAuthTokenStartsUnderGroupWritableDataDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not restrict access on Windows")
	}
	require := require.New(t)
	assert := assert.New(t)
	dir := secrettest.Dir(t)
	require.NoError(os.Chmod(dir, 0o775))

	token, err := EnsureAuthToken(dir)
	require.NoError(err)
	again, err := EnsureAuthToken(dir)
	require.NoError(err)
	assert.Equal(token, again)
}

// TestEnsureAuthTokenLinkInReadOnlyDir pins that a token mounted read-only
// is used only when others cannot read it.
func TestEnsureAuthTokenLinkInReadOnlyDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks needs elevation on Windows")
	}
	for _, tc := range []struct {
		mode     os.FileMode
		accepted bool
	}{{0o400, true}, {0o600, true}, {0o644, false}} {
		t.Run(tc.mode.String(), func(t *testing.T) {
			if !tc.accepted && os.Geteuid() == 0 {
				t.Skip("root can write into a read-only directory")
			}
			require := require.New(t)
			assert := assert.New(t)
			dir := secrettest.Dir(t)
			mounted := secrettest.Dir(t)
			target := filepath.Join(mounted, "token")
			require.NoError(os.WriteFile(target, []byte("tok\n"), 0o600))
			require.NoError(os.Chmod(target, tc.mode))
			require.NoError(os.Chmod(mounted, 0o500))
			t.Cleanup(func() { assert.NoError(os.Chmod(mounted, 0o700)) })
			require.NoError(os.Symlink(target, AuthTokenPath(dir)))

			token, err := EnsureAuthToken(dir)
			if tc.accepted {
				require.NoError(err)
				assert.Equal("tok", token)
			} else {
				require.ErrorIs(err, fs.ErrPermission)
				assert.Empty(token)
			}
			info, err := os.Stat(target)
			require.NoError(err)
			assert.Equal(tc.mode, info.Mode().Perm())
		})
	}
}

// TestAuthTokenErrorsOmitPath pins that token errors, which reach logs, never
// name the token file, and that a malformed file is left in place.
func TestAuthTokenErrorsOmitPath(t *testing.T) {
	writeToken := func(content []byte, mode os.FileMode) func(*testing.T, string) {
		return func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, os.WriteFile(path, content, 0o600))
			require.NoError(t, os.Chmod(path, mode))
		}
	}
	oversized := bytes.Repeat([]byte("a"), 64<<10+1)
	nulByte := []byte("to\x00k\n")
	// Contents that must survive the failed call.
	kept := map[string][]byte{"oversized": oversized, "nul byte": nulByte}
	for name, setup := range map[string]func(*testing.T, string){
		"oversized": writeToken(oversized, 0o600),
		"nul byte":  writeToken(nulByte, 0o600),
		"unreadable": func(t *testing.T, path string) {
			t.Helper()
			if runtime.GOOS == "windows" || os.Geteuid() == 0 {
				t.Skip("mode bits do not block reads here")
			}
			writeToken([]byte("tok\n"), 0o000)(t, path)
		},
		"directory": func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, os.Mkdir(path, 0o700))
		},
		"missing data dir": func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, os.Remove(filepath.Dir(path)))
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert := assert.New(t)
			dir := secrettest.Dir(t)
			path := AuthTokenPath(dir)
			setup(t, path)

			_, err := EnsureAuthToken(dir)
			require.Error(t, err)
			assert.NotContains(err.Error(), path)
			if content, ok := kept[name]; ok {
				onDisk, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(content, onDisk)
			}

			// A missing data dir reads as an absent token.
			if _, err := ReadAuthToken(dir); err != nil {
				assert.NotContains(err.Error(), path)
			} else {
				assert.Equal("missing data dir", name)
			}
		})
	}
}

// TestReadAuthTokenRejectsExposedFile pins that a client does not use a
// token others can read.
func TestReadAuthTokenRejectsExposedFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not restrict access on Windows")
	}
	require := require.New(t)
	assert := assert.New(t)
	dir := secrettest.Dir(t)
	require.NoError(os.WriteFile(AuthTokenPath(dir), []byte("tok\n"), 0o600))
	require.NoError(os.Chmod(AuthTokenPath(dir), 0o644))

	token, err := ReadAuthToken(dir)
	require.ErrorIs(err, fs.ErrPermission)
	assert.Empty(token)
	assert.NotContains(err.Error(), dir)
}
