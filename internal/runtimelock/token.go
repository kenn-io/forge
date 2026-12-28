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
	"strings"
	"syscall"

	"github.com/gofrs/flock"
	"go.kenn.io/kit/atomicfile"
)

// authTokenFileName is the well-known name of the API auth token under
// data_dir. Thin clients (the CLI api verb, supervising apps) read it
// to authenticate against the running daemon; its 0600 mode is the
// authorization boundary — only the daemon's user can read it.
const authTokenFileName = "auth_token"

// mcpReadTokenFileName names the token that opens only the read-only MCP
// tools. Whoever runs Forge hands its contents to agents that must not act.
const mcpReadTokenFileName = "mcp_read_token"

// AuthTokenEnv names the variable MCP client configuration expands to
// the API auth token. Forge sets it for the terminal agents it launches.
const AuthTokenEnv = "KENN_FORGE_API_TOKEN"

// maxAuthTokenBytes bounds how much of an existing token file is read.
const maxAuthTokenBytes = 64 << 10

// ErrAuthTokenExposed reports a token file that other users can access.
var ErrAuthTokenExposed = fmt.Errorf("file is not private: %w", fs.ErrPermission)

// AuthTokenPath returns the well-known token location under dataDir.
func AuthTokenPath(dataDir string) string {
	return filepath.Join(dataDir, authTokenFileName)
}

// EnsureAuthToken returns the API auth token under dataDir, minting a
// new random token (0600) when none exists. An existing token is
// reused so restarts do not invalidate connected clients.
func EnsureAuthToken(dataDir string) (string, error) {
	return ensureToken(dataDir, AuthTokenPath(dataDir))
}

// EnsureMCPReadToken is EnsureAuthToken for the read-only MCP token.
func EnsureMCPReadToken(dataDir string) (string, error) {
	return ensureToken(dataDir, filepath.Join(dataDir, mcpReadTokenFileName))
}

func ensureToken(dataDir, path string) (token string, returnErr error) {
	creationLock := flock.New(authTokenLockPath(dataDir))
	if err := creationLock.Lock(); err != nil {
		return "", fmt.Errorf("lock auth token creation: %w", withoutPath(err))
	}
	defer func() {
		if err := creationLock.Unlock(); err != nil && returnErr == nil {
			returnErr = fmt.Errorf("unlock auth token creation: %w", withoutPath(err))
		}
	}()

	return ensureTokenLocked(path)
}

func ensureTokenLocked(path string) (string, error) {
	token, private, err := readTokenFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read auth token: %w", err)
	}
	if token != "" && private {
		return token, nil
	}
	if token == "" {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return "", fmt.Errorf("generate auth token: %w", err)
		}
		token = hex.EncodeToString(raw)
	}
	content := token
	if len(content) < maxAuthTokenBytes {
		content += "\n"
	}
	// ErrPublished means the token is in place and only a later step failed.
	err = atomicfile.WriteFile(path, []byte(content),
		atomicfile.WithPrivate(), atomicfile.WithFollowLink())
	if err == nil || errors.Is(err, atomicfile.ErrPublished) {
		return token, nil
	}
	return "", fmt.Errorf("publish auth token: %w", withoutPath(err))
}

// readTokenFile returns the trimmed token stored at path and whether only the
// current user can access the file. It rejects anything but a regular file
// owned by the current user or root, and files that are too large or hold NUL
// bytes, since none can be a token. All checks use the handle it reads from.
func readTokenFile(path string) (token string, private bool, err error) {
	file, err := os.OpenFile(path, os.O_RDONLY|openNonblock, 0)
	if err != nil {
		return "", false, withoutPath(err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return "", false, withoutPath(err)
	}
	if !info.Mode().IsRegular() {
		return "", false, errors.New("token file is not a regular file")
	}
	if !ownedByTrustedUser(info) {
		return "", false, fmt.Errorf("token file has an untrusted owner: %w", fs.ErrPermission)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxAuthTokenBytes+1))
	if err != nil {
		return "", false, withoutPath(err)
	}
	if len(data) > maxAuthTokenBytes {
		return "", false, fmt.Errorf("token file is larger than %d bytes", maxAuthTokenBytes)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return "", false, errors.New("token file contains a NUL byte")
	}
	return strings.TrimSpace(string(data)), isPrivateFile(file, info), nil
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

// ReadAuthToken returns the token under dataDir, or "" when absent. It
// refuses a token others can access.
func ReadAuthToken(dataDir string) (string, error) {
	token, err := ReadAuthTokenFile(AuthTokenPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return token, err
}

// ReadAuthTokenFile is ReadAuthToken for a published token path. A missing
// file is an error matching fs.ErrNotExist.
func ReadAuthTokenFile(path string) (string, error) {
	token, private, err := readTokenFile(path)
	if err != nil {
		return "", fmt.Errorf("read auth token: %w", err)
	}
	if token != "" && !private {
		return "", fmt.Errorf("read auth token: %w", ErrAuthTokenExposed)
	}
	return token, nil
}
