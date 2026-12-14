package gitlayout

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Dirs is the on-disk layout of one checkout: GitDir holds the
// per-worktree files (HEAD, index) and CommonDir holds what every worktree of
// the repository shares (refs, packed-refs, config, worktrees/). They are the
// same directory for a main checkout or a bare repository.
type Dirs struct {
	GitDir    string
	CommonDir string
}

// Resolve locates a checkout's git directories from the filesystem alone.
// It understands a main checkout (.git directory), a linked
// worktree (.git file pointing at <common>/worktrees/<name>), and a bare
// repository (HEAD and objects directly under the path).
func Resolve(path string) (Dirs, error) {
	dotGit := filepath.Join(path, ".git")
	info, err := os.Stat(dotGit)
	switch {
	case err == nil && info.IsDir():
		return withCommonDir(dotGit)
	case err == nil:
		gitDir, err := readGitDirPointer(dotGit, path)
		if err != nil {
			return Dirs{}, err
		}
		return withCommonDir(gitDir)
	case !errors.Is(err, fs.ErrNotExist):
		return Dirs{}, fmt.Errorf("stat %s: %w", dotGit, err)
	}
	if _, err := os.Stat(filepath.Join(path, "HEAD")); err != nil {
		return Dirs{}, fmt.Errorf("%s is not a git checkout", path)
	}
	if info, err := os.Stat(filepath.Join(path, "objects")); err != nil || !info.IsDir() {
		return Dirs{}, fmt.Errorf("%s is not a git checkout", path)
	}
	return withCommonDir(path)
}

// readGitDirPointer parses a .git file ("gitdir: <path>") and resolves a
// relative target against the checkout directory.
func readGitDirPointer(dotGit, base string) (string, error) {
	f, err := os.Open(dotGit)
	if err != nil {
		return "", err
	}
	defer f.Close()
	line, err := bufio.NewReader(io.LimitReader(f, 4096)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read %s: %w", dotGit, err)
	}
	target, ok := strings.CutPrefix(strings.TrimSpace(line), "gitdir:")
	if !ok {
		return "", fmt.Errorf("%s is not a gitdir pointer", dotGit)
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return "", fmt.Errorf("%s has an empty gitdir pointer", dotGit)
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(base, target)
	}
	return filepath.Clean(target), nil
}

// withCommonDir pairs a git directory with its common directory, following
// the optional "commondir" file a linked worktree's git directory carries.
func withCommonDir(gitDir string) (Dirs, error) {
	dirs := Dirs{GitDir: gitDir, CommonDir: gitDir}
	raw, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return dirs, nil
		}
		return Dirs{}, fmt.Errorf("read commondir for %s: %w", gitDir, err)
	}
	common := strings.TrimSpace(string(raw))
	if common == "" {
		return dirs, nil
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(gitDir, common)
	}
	dirs.CommonDir = filepath.Clean(common)
	return dirs, nil
}
