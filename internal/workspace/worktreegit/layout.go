package worktreegit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// CommonDir returns the directory that every worktree of the repository shares.
func CommonDir(
	ctx context.Context, worktreePath string,
) (string, error) {
	out, err := CombinedOutput(
		ctx, worktreePath,
		"rev-parse", "--path-format=absolute", "--git-common-dir",
	)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// ErrLayoutUnsupported marks repository layouts go-git cannot interpret
// faithfully. Callers skip them.
var ErrLayoutUnsupported = errors.New("repository layout not readable in process")

// FileStamp tells whether a file changed without reading it.
type FileStamp struct {
	modTime time.Time
	size    int64
	exists  bool
}

// StampFile returns the zero stamp for a file that does not exist.
func StampFile(path string) (FileStamp, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return FileStamp{}, nil
	}
	if err != nil {
		return FileStamp{}, err
	}
	return FileStamp{modTime: info.ModTime(), size: info.Size(), exists: true}, nil
}

// ResolveDirs locates the worktree's private git directory (a
// `.git` directory, or the target of the `.git` file written by
// `git worktree add`) and the common directory holding refs, packed-refs,
// and config for every worktree of the repository.
func ResolveDirs(worktree string) (gitDir, commonDir string, err error) {
	dotGit := filepath.Join(worktree, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		return "", "", err
	}
	gitDir = dotGit
	if !info.IsDir() {
		data, err := os.ReadFile(dotGit)
		if err != nil {
			return "", "", err
		}
		line, _, _ := strings.Cut(string(data), "\n")
		target, ok := strings.CutPrefix(line, "gitdir:")
		if !ok {
			return "", "", fmt.Errorf("%w: %s is neither a directory nor a gitdir file", ErrLayoutUnsupported, dotGit)
		}
		gitDir = strings.TrimSpace(target)
		if !filepath.IsAbs(gitDir) {
			gitDir = filepath.Join(worktree, gitDir)
		}
	}
	commonDir = gitDir
	data, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	switch {
	case err == nil:
		commonDir = strings.TrimSpace(string(data))
		if !filepath.IsAbs(commonDir) {
			commonDir = filepath.Join(gitDir, commonDir)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return "", "", err
	}
	return filepath.Clean(gitDir), filepath.Clean(commonDir), nil
}

// Fingerprint summarizes the git metadata whose change can move a
// workspace's divergence or index state: HEAD, ORIG_HEAD, the index, the
// repository config (including a linked worktree's config.worktree), packed
// refs, and every loose ref of the worktree and its common git directory. It
// only stats files and never spawns git, so background enrichment can skip a
// re-probe when nothing changed. Worktree file edits that do not touch the
// index are invisible to it by design.
func Fingerprint(worktree string) (string, error) {
	if worktree == "" {
		return "", errors.New("fingerprint worktree: empty path")
	}
	gitDir, commonDir, err := ResolveDirs(worktree)
	if err != nil {
		return "", fmt.Errorf("fingerprint worktree: %w", err)
	}

	hash := sha256.New()
	record := func(label string, stamp FileStamp) {
		fmt.Fprintf(hash, "%s\x00%v\x00%d\x00%d\n", label, stamp.exists, stamp.size, stamp.modTime.UnixNano())
	}
	stat := func(dir, name string) {
		path := filepath.Join(dir, name)
		stamp, stampErr := StampFile(path)
		if stampErr != nil {
			stamp = FileStamp{}
		}
		record(path, stamp)
	}
	walkRefs := func(dir string) {
		_ = filepath.WalkDir(filepath.Join(dir, "refs"), func(path string, entry fs.DirEntry, walkErr error) error {
			if entry != nil && !entry.IsDir() && walkErr == nil {
				if info, infoErr := entry.Info(); infoErr == nil {
					record(path, FileStamp{modTime: info.ModTime(), size: info.Size(), exists: true})
				}
			}
			return nil
		})
	}

	for _, name := range []string{"HEAD", "ORIG_HEAD", "index", "config", "config.worktree", "packed-refs"} {
		stat(gitDir, name)
	}
	walkRefs(gitDir)
	if commonDir != gitDir {
		stat(commonDir, "config")
		stat(commonDir, "packed-refs")
		walkRefs(commonDir)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
