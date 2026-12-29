package ptyowner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"go.kenn.io/kit/atomicfile"
)

type SessionPaths struct {
	Root      string
	Session   string
	Dir       string
	Socket    string
	SocketDir string
	StatePath string
}

type ownerState struct {
	Session   string    `json:"session"`
	Addr      string    `json:"addr"`
	Token     string    `json:"token"`
	Cwd       string    `json:"cwd"`
	PID       int       `json:"pid"`
	CreatedAt time.Time `json:"created_at"`
}

func NewSessionPaths(root, session string) (SessionPaths, error) {
	if err := validateSessionName(session); err != nil {
		return SessionPaths{}, err
	}
	dir := filepath.Join(root, sessionDirName(session))
	socket := filepath.Join(root, "sock-"+sessionSocketHash(session))
	socketDir := ""
	if len(socket) > maxUnixSocketPathLen {
		socketDir = fallbackSocketDir(root, session, os.TempDir())
		socket = filepath.Join(socketDir, "sock")
	}
	return SessionPaths{
		Root:      root,
		Session:   session,
		Dir:       dir,
		Socket:    socket,
		SocketDir: socketDir,
		StatePath: filepath.Join(dir, "owner.json"),
	}, nil
}

const maxUnixSocketPathLen = 100

func fallbackSocketDir(root, session, primaryTempDir string) string {
	return fallbackSocketDirForOS(root, session, primaryTempDir, runtime.GOOS)
}

func fallbackSocketDirForOS(root, session, primaryTempDir, goos string) string {
	bases := []string{primaryTempDir}
	if goos == "darwin" {
		bases = append(bases, "/private/tmp")
	}
	bases = append(bases, "/tmp")
	for _, base := range bases {
		candidate := filepath.Join(base, "kenn-forge-pty-"+sessionSocketHash(root+"-"+session))
		if len(filepath.Join(candidate, "sock")) <= maxUnixSocketPathLen {
			return candidate
		}
	}
	return filepath.Join("/tmp", "kenn-forge-pty-"+sessionSocketHash(root+"-"+session))
}

func sessionDirName(session string) string {
	if strings.ContainsAny(session, `<>:"|?*`) {
		return "session-" + sessionSocketHash(session)
	}
	return session
}

func sessionSocketHash(session string) string {
	sum := sha256.Sum256([]byte(session))
	return hex.EncodeToString(sum[:])[:16]
}

func validateSessionName(session string) error {
	if session == "" {
		return errors.New("pty owner session name is empty")
	}
	if strings.Contains(session, "..") ||
		strings.ContainsAny(session, `/\`) ||
		strings.ContainsRune(session, 0) {
		return fmt.Errorf("unsafe pty owner session name %q", session)
	}
	return nil
}

func readState(paths SessionPaths) (ownerState, error) {
	data, err := readStateFile(paths.StatePath)
	if err != nil {
		return ownerState{}, err
	}
	var state ownerState
	if err := json.Unmarshal(data, &state); err != nil {
		return ownerState{}, err
	}
	if state.Addr == "" || state.Token == "" {
		return ownerState{}, errors.New("pty owner state is incomplete")
	}
	return state, nil
}

func readStateFile(path string) (data []byte, err error) {
	file, err := openStateFile(path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	return io.ReadAll(file)
}

func writeState(paths SessionPaths, state ownerState) error {
	if err := createPrivateDir(paths.Dir); err != nil {
		return err
	}
	data, err := json.Marshal(state, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	// Owner state is runtime-only, so skip fsync as before. ErrPublished
	// means the state is already visible.
	err = atomicfile.WriteFile(paths.StatePath, data, atomicfile.WithoutSync())
	if err != nil && !errors.Is(err, atomicfile.ErrPublished) {
		return err
	}
	return nil
}

func removeOwnerState(paths SessionPaths) error {
	if err := os.RemoveAll(paths.Dir); err != nil {
		return fmt.Errorf("remove pty owner state: %w", err)
	}
	return nil
}

func createPrivateDir(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", path)
	}
	return nil
}

// RemoveSocketDirs removes the short socket directories of the sessions under
// root. They sit outside root, in the system temporary directory, and an owner
// that ends without its own cleanup leaves its directory behind. Call it only
// once no owner under root can still start. It finds sessions by their
// directory names, so it misses a session whose name sessionDirName hashes.
func RemoveSocketDirs(root string) {
	entries, _ := os.ReadDir(root)
	for _, entry := range entries {
		if paths, err := NewSessionPaths(root, entry.Name()); err == nil {
			removeSocketDir(paths)
		}
	}
}

func removeSocketDir(paths SessionPaths) {
	if paths.SocketDir != "" {
		_ = os.RemoveAll(paths.SocketDir)
	}
}
