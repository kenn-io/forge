package fleetapi

import (
	"encoding/hex"
	"errors"
	"hash"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"go.kenn.io/forge/internal/gitlayout"
)

// worktreeStatsFingerprint summarizes the git-directory inputs the stats
// sampler's diff and divergence probes depend on: the checked-out commit
// (HEAD), staged content (index), the upstream and remote configuration
// (config), and every ref the merge base or upstream can resolve through
// (loose refs and packed-refs). It is a change hint, not proof: unstaged edits
// to tracked files and new untracked files do not touch the git directory,
// and a same-size rewrite inside the filesystem's timestamp resolution is
// invisible. The sampler bounds that blind spot with a maximum fingerprint
// age, and the on-demand refresh paths measure unconditionally.
func worktreeStatsFingerprint(path string) (string, error) {
	dirs, err := gitlayout.Resolve(path)
	if err != nil {
		return "", err
	}
	h := newGitFingerprintHasher()
	h.file("HEAD", filepath.Join(dirs.GitDir, "HEAD"))
	h.file("index", filepath.Join(dirs.GitDir, "index"))
	h.file("config", filepath.Join(dirs.CommonDir, "config"))
	h.file("packed-refs", filepath.Join(dirs.CommonDir, "packed-refs"))
	h.tree("refs", filepath.Join(dirs.CommonDir, "refs"))
	if dirs.GitDir != dirs.CommonDir {
		h.tree("worktree-refs", filepath.Join(dirs.GitDir, "refs"))
	}
	return h.sum(), nil
}

// projectDiscoveryFingerprint summarizes what discovery reads for a registered
// project: the linked-worktree registry (worktrees/), the refs the default
// branch resolves through, HEAD, and config (init.defaultBranch, remotes).
func projectDiscoveryFingerprint(root string) (string, error) {
	dirs, err := gitlayout.Resolve(root)
	if err != nil {
		return "", err
	}
	h := newGitFingerprintHasher()
	h.file("HEAD", filepath.Join(dirs.GitDir, "HEAD"))
	h.file("config", filepath.Join(dirs.CommonDir, "config"))
	h.file("packed-refs", filepath.Join(dirs.CommonDir, "packed-refs"))
	h.tree("refs", filepath.Join(dirs.CommonDir, "refs"))
	h.tree("worktrees", filepath.Join(dirs.CommonDir, "worktrees"))
	return h.sum(), nil
}

// gitFingerprintHasher folds file metadata into one digest. Only sizes and
// modification times are read, never content, so a fingerprint costs a handful
// of stat calls plus one directory walk per refs tree.
type gitFingerprintHasher struct {
	h hash.Hash
}

func newGitFingerprintHasher() *gitFingerprintHasher {
	return &gitFingerprintHasher{h: fnv.New128a()}
}

func (g *gitFingerprintHasher) file(label, path string) {
	info, err := os.Stat(path)
	if err != nil {
		g.write(label, "missing")
		return
	}
	g.stamp(label, info)
}

func (g *gitFingerprintHasher) tree(label, root string) {
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root && errors.Is(err, fs.ErrNotExist) {
				g.write(label, "missing")
				return filepath.SkipAll
			}
			g.write(label+"/"+path, "error")
			return nil
		}
		info, infoErr := d.Info()
		if infoErr == nil {
			g.stamp(label+"/"+path, info)
			return nil
		}
		g.write(label+"/"+path, "error")
		return nil
	})
	if err != nil {
		g.write(label, "walk-error")
	}
}

func (g *gitFingerprintHasher) stamp(label string, info fs.FileInfo) {
	g.write(label,
		strconv.FormatInt(info.Size(), 10)+":"+
			strconv.FormatInt(info.ModTime().UnixNano(), 10)+":"+
			strconv.FormatBool(info.IsDir()),
	)
}

// write folds one label/value pair into the digest; hash.Hash writers never
// return an error.
func (g *gitFingerprintHasher) write(label, value string) {
	_, _ = io.WriteString(g.h, label)
	_, _ = g.h.Write([]byte{0})
	_, _ = io.WriteString(g.h, value)
	_, _ = g.h.Write([]byte{0})
}

func (g *gitFingerprintHasher) sum() string {
	return hex.EncodeToString(g.h.Sum(nil))
}
