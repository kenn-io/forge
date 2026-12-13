package runtimelock

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/gofrs/flock"
	"go.kenn.io/kit/atomicfile"
	"go.kenn.io/kit/safefileio"
)

// authTokenFileName is the well-known name of the API auth token under
// data_dir. Thin clients (the CLI api verb, supervising apps) read it
// to authenticate against the running daemon; its 0600 mode is the
// authorization boundary — only the daemon's user can read it.
const authTokenFileName = "auth_token"

// AuthTokenEnv names the variable MCP client configuration expands to
// the API auth token. Forge sets it for the terminal agents it launches.
const AuthTokenEnv = "KENN_FORGE_API_TOKEN"

// maxAuthTokenBytes bounds how much of an existing token file is read.
const maxAuthTokenBytes = 64 << 10

// AuthTokenPath returns the well-known token location under dataDir.
func AuthTokenPath(dataDir string) string {
	return filepath.Join(dataDir, authTokenFileName)
}

// EnsureAuthToken returns the API auth token under dataDir, minting a
// new random token (0600) when none exists. An existing token is
// reused so restarts do not invalidate connected clients.
func EnsureAuthToken(dataDir string) (token string, returnErr error) {
	creationLock := flock.New(authTokenLockPath(dataDir))
	if err := creationLock.Lock(); err != nil {
		return "", fmt.Errorf("lock auth token creation: %w", withoutPath(err))
	}
	defer func() {
		if err := creationLock.Unlock(); err != nil && returnErr == nil {
			returnErr = fmt.Errorf("unlock auth token creation: %w", withoutPath(err))
		}
	}()

	return ensureAuthTokenLocked(dataDir)
}

func ensureAuthTokenLocked(dataDir string) (string, error) {
	path := AuthTokenPath(dataDir)
	token, err := readTokenFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read auth token: %w", err)
	}
	if token != "" && isPrivateFile(path) {
		return token, nil
	}
	if token == "" {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return "", fmt.Errorf("generate auth token: %w", err)
		}
		token = hex.EncodeToString(raw)
	}
	// ErrPublished means the token is in place and only a later step failed.
	err = atomicfile.WriteFile(path, []byte(token+"\n"),
		atomicfile.WithPrivate(), atomicfile.WithFollowLink())
	if err == nil || errors.Is(err, atomicfile.ErrPublished) {
		return token, nil
	}
	return "", fmt.Errorf("publish auth token: %w", withoutPath(err))
}

// readTokenFile returns the trimmed token stored at path. It rejects files
// that are too large or hold NUL bytes, since neither can be a token.
func readTokenFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", withoutPath(err)
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxAuthTokenBytes+1))
	if err != nil {
		return "", withoutPath(err)
	}
	if len(data) > maxAuthTokenBytes {
		return "", fmt.Errorf("token file is larger than %d bytes", maxAuthTokenBytes)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return "", errors.New("token file contains a NUL byte")
	}
	return strings.TrimSpace(string(data)), nil
}

// withoutPath reduces a file error to its cause, because callers log these
// errors and the token file location must not reach those logs. errors.Is
// still matches fs.ErrNotExist and fs.ErrPermission.
func withoutPath(err error) error {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return errno
	}
	for _, cause := range []error{fs.ErrNotExist, fs.ErrPermission} {
		if errors.Is(err, cause) {
			return cause
		}
	}
	return errors.New("file operation failed")
}

// isPrivateFile reports whether only the current user can access path.
func isPrivateFile(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	if runtime.GOOS == "windows" {
		return safefileio.ValidatePrivateCurrentUserFile(file) == nil
	}
	info, err := file.Stat()
	return err == nil && info.Mode().Perm()&0o077 == 0
}

// ReadAuthToken returns the token under dataDir, or "" when absent. It
// refuses a token others can access.
func ReadAuthToken(dataDir string) (string, error) {
	path := AuthTokenPath(dataDir)
	token, err := readTokenFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read auth token: %w", err)
	}
	if token != "" && !isPrivateFile(path) {
		return "", fmt.Errorf("read auth token: file is not private: %w", fs.ErrPermission)
	}
	return token, nil
}
