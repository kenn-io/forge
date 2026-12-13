package runtimelock

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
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
		return "", fmt.Errorf("lock auth token creation: %w", err)
	}
	defer func() {
		if err := creationLock.Unlock(); err != nil && returnErr == nil {
			returnErr = fmt.Errorf("unlock auth token creation: %w", err)
		}
	}()

	return ensureAuthTokenLocked(dataDir)
}

func ensureAuthTokenLocked(dataDir string) (string, error) {
	path := AuthTokenPath(dataDir)
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read auth token: %w", err)
	}
	token := strings.TrimSpace(string(existing))
	if token != "" && isPrivateFile(path) {
		return token, nil
	}
	kept := token != ""
	if !kept {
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
	// A linked token in a read-only directory belongs to whoever publishes
	// it, so keep reading it as it is.
	readOnly := errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS)
	if kept && readOnly && isSymlink(path) {
		return token, nil
	}
	return "", fmt.Errorf("publish auth token: %w", err)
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

func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// ReadAuthToken returns the token under dataDir, or "" when absent.
func ReadAuthToken(dataDir string) (string, error) {
	raw, err := os.ReadFile(AuthTokenPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read auth token: %w", err)
	}
	return strings.TrimSpace(string(raw)), nil
}
