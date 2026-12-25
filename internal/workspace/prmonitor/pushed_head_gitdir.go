package prmonitor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/go-git/go-billy/v6/osfs"
	"github.com/go-git/go-git/v6/config"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/cache"
	"github.com/go-git/go-git/v6/plumbing/storer"
	"github.com/go-git/go-git/v6/storage/filesystem"
	"github.com/go-git/go-git/v6/storage/filesystem/dotgit"
	lru "github.com/hashicorp/golang-lru/v2"
	"go.kenn.io/forge/internal/workspace/worktreegit"
	managed "go.kenn.io/kit/git/managed"
	"go.kenn.io/kwt/worktree"
)

// gitdirRemoteHeadReader answers the pushed-head observer's read-only
// questions in process through go-git instead of spawning git. The observer
// polls every ready workspace every few seconds, so its steady state must
// cost a few small file reads rather than several forks of a large daemon
// image per workspace.
//
// go-git reads the worktree's HEAD, loose and packed refs (through the
// linked-worktree common directory), and the repository config, with
// config.worktree layered on top when extensions.worktreeConfig is on.
// Layouts it cannot answer faithfully (config include/includeIf, which go-git
// does not expand, or reftable ref storage) are skipped like a detached HEAD:
// no kenn-forge workspace uses them, and spawning git for them would restore
// the churn this reader exists to remove. Upstream repair is the one git
// write, guarded per command by procutil.
//
// remoteURL is the configured remote.<name>.url; url.<base>.insteadOf
// rewriting is not applied. The observer does not consume the URL.
type gitdirRemoteHeadReader struct {
	handles     *lru.Cache[string, *worktreeGitHandle]
	coordinator *worktree.Coordinator
}

// gitdirHandleCacheSize bounds cached worktrees; a daemon polls tens of
// workspaces, and eviction only costs one re-open.
const gitdirHandleCacheSize = 256

func newGitdirRemoteHeadReader(coordinator *worktree.Coordinator) gitdirRemoteHeadReader {
	handles, err := lru.New[string, *worktreeGitHandle](gitdirHandleCacheSize)
	if err != nil {
		panic(err) // only for a non-positive size
	}
	return gitdirRemoteHeadReader{handles: handles, coordinator: coordinator}
}

func (r gitdirRemoteHeadReader) BranchName(_ context.Context, dir string) (string, error) {
	refs, _, err := r.open(dir)
	if err != nil {
		return "", skipUnsupportedGitdir(dir, "branch", err)
	}
	head, err := refs.Reference(plumbing.HEAD)
	if err != nil {
		return "", fmt.Errorf("read HEAD: %w", err)
	}
	// Mirrors `git branch --show-current`: the branch name for a symbolic
	// HEAD under refs/heads, empty when detached.
	if head.Type() == plumbing.SymbolicReference && head.Target().IsBranch() {
		return head.Target().Short(), nil
	}
	return "", nil
}

func (r gitdirRemoteHeadReader) UpstreamState(_ context.Context, dir, branch string) (worktreegit.UpstreamState, error) {
	_, cfg, err := r.open(dir)
	if err != nil {
		return worktreegit.UpstreamState{}, skipUnsupportedGitdir(dir, "upstream", err)
	}
	tracked := cfg.Branches[branch]
	if tracked == nil || tracked.Remote == "" || tracked.Merge == "" {
		return worktreegit.UpstreamState{}, nil
	}
	state := worktreegit.UpstreamState{
		HasTracking: true,
		RemoteName:  tracked.Remote,
		BranchName:  strings.TrimPrefix(tracked.Merge.String(), "refs/heads/"),
	}
	if remote := cfg.Remotes[tracked.Remote]; remote != nil && len(remote.URLs) > 0 {
		state.RemoteURL = remote.URLs[0]
	}
	return state, nil
}

func (r gitdirRemoteHeadReader) RemoteTrackingSHA(_ context.Context, dir, remote, branch string) (string, string, bool, error) {
	trackingRef := "refs/remotes/" + remote + "/" + branch
	refs, _, err := r.open(dir)
	if err != nil {
		return "", trackingRef, false, skipUnsupportedGitdir(dir, "tracking ref", err)
	}
	ref, err := storer.ResolveReference(refs, plumbing.ReferenceName(trackingRef))
	switch {
	case err == nil:
		return ref.Hash().String(), trackingRef, true, nil
	case errors.Is(err, plumbing.ErrReferenceNotFound):
		return "", trackingRef, false, nil
	default:
		return "", trackingRef, false, fmt.Errorf("resolve %s: %w", trackingRef, err)
	}
}

// ReferenceSHA resolves a fully qualified local ref, such as a fetched
// merge-request head ref, without spawning git. Unlike the other reads, an
// unsupported layout returns errGitdirUnsupported: a missing ref prompts a
// fetch, so the caller must be able to tell the two apart.
func (r gitdirRemoteHeadReader) ReferenceSHA(_ context.Context, dir, refName string) (string, bool, error) {
	refs, _, err := r.open(dir)
	if err != nil {
		return "", false, err
	}
	ref, err := storer.ResolveReference(refs, plumbing.ReferenceName(refName))
	switch {
	case err == nil:
		return ref.Hash().String(), true, nil
	case errors.Is(err, plumbing.ErrReferenceNotFound):
		return "", false, nil
	default:
		return "", false, fmt.Errorf("resolve %s: %w", refName, err)
	}
}

// SetBranchUpstream repairs only a still-untracked branch under the repository lock.
// Each Git command takes one procutil slot; the enclosing scope takes none.
func (r gitdirRemoteHeadReader) SetBranchUpstream(ctx context.Context, dir, branch, remote, mergeRef string) error {
	gitCtx, cancel := context.WithTimeout(ctx, pushedHeadGitTimeout)
	defer cancel()
	common, err := worktreegit.CommonDir(gitCtx, dir)
	if err != nil {
		return err
	}
	repo, err := worktreegit.OpenRepository(gitCtx, r.coordinator, common)
	if err != nil {
		return err
	}
	return repo.WithLock(gitCtx, func(scope *worktree.Scope) error {
		current, err := scope.RunGit(gitCtx, dir, "branch", "--show-current")
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(current)) != branch {
			return errors.New("workspace branch changed before upstream repair")
		}
		_, cfg, err := r.open(dir)
		if err != nil {
			return err
		}
		if tracked := cfg.Branches[branch]; tracked != nil && tracked.Remote != "" && tracked.Merge != "" {
			return errors.New("workspace upstream changed before repair")
		}
		return scope.SetUpstream(gitCtx, managed.WorktreeUpstreamOptions{Path: dir, Policy: managed.UpstreamPolicy{
			Action: managed.UpstreamTrack, Remote: remote, Ref: mergeRef, Scope: managed.UpstreamRepository,
		}})
	})
}

// skipUnsupportedGitdir turns an unsupported-layout error into a silent skip
// (nil error, zero answer) and passes every other error through.
func skipUnsupportedGitdir(dir, question string, err error) error {
	if errors.Is(err, worktreegit.ErrLayoutUnsupported) {
		slog.Debug("workspace pushed-head observer skipping unsupported repository layout",
			"dir", dir, "question", question, "reason", err)
		return nil
	}
	return err
}

// worktreeGitHandle is one worktree's resolved layout, go-git reference
// store, and parsed config. Layout and store are fixed for the life of the
// entry; config is re-read only when its files change on disk. Refs are
// never cached here: go-git reads them from disk on every lookup, which is
// what lets the observer notice a push.
type worktreeGitHandle struct {
	gitDir    string
	commonDir string
	refs      storer.ReferenceStorer

	mu          sync.Mutex
	cfg         *config.Config
	sharedStamp worktreegit.FileStamp
	localStamp  worktreegit.FileStamp
}

// open returns the worktree's reference store and effective config,
// rejecting layouts whose answers go-git would get wrong. A handle that
// fails is dropped so a moved or deleted worktree is re-resolved next time.
func (r gitdirRemoteHeadReader) open(dir string) (storer.ReferenceStorer, *config.Config, error) {
	handle, ok := r.handles.Get(dir)
	if !ok {
		var err error
		handle, err = newWorktreeGitHandle(dir)
		if err != nil {
			return nil, nil, err
		}
		r.handles.Add(dir, handle)
	}
	cfg, err := handle.effectiveConfig()
	if err != nil {
		r.handles.Remove(dir)
		return nil, nil, err
	}
	if cfg.Raw.HasSection("include") || cfg.Raw.HasSection("includeIf") {
		return nil, nil, fmt.Errorf("%w: config uses includes", worktreegit.ErrLayoutUnsupported)
	}
	if storage := cfg.Raw.Section("extensions").Option("refStorage"); storage != "" && !strings.EqualFold(storage, "files") {
		return nil, nil, fmt.Errorf("%w: ref storage %q", worktreegit.ErrLayoutUnsupported, storage)
	}
	return handle.refs, cfg, nil
}

// newWorktreeGitHandle resolves the layout and builds the reference store.
//
// Resolve the worktree and common directories once for the cached handle.
// Ref lookups use the filesystem store directly; effectiveConfig owns the
// worktree-specific config overlay.
func newWorktreeGitHandle(dir string) (*worktreeGitHandle, error) {
	gitDir, commonDir, err := worktreegit.ResolveDirs(dir)
	if err != nil {
		return nil, err
	}
	repoFS := osfs.New(gitDir)
	if commonDir != gitDir {
		repoFS = dotgit.NewRepositoryFilesystem(repoFS, osfs.New(commonDir))
	}
	return &worktreeGitHandle{
		gitDir:    gitDir,
		commonDir: commonDir,
		refs:      filesystem.NewStorage(repoFS, cache.NewObjectLRUDefault()),
	}, nil
}

// effectiveConfig returns the shared config with, when
// extensions.worktreeConfig is on, the worktree's own config.worktree layered
// over it the way git does. Managed clones enable that extension to override
// core.bare per linked worktree, and kit's managed merge-request worktrees
// store branch tracking there, so worktree values must win. The parse is
// reused until either file's size or mtime changes.
func (h *worktreeGitHandle) effectiveConfig() (*config.Config, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	sharedPath := filepath.Join(h.commonDir, "config")
	localPath := filepath.Join(h.gitDir, "config.worktree")
	shared, err := worktreegit.StampFile(sharedPath)
	if err != nil {
		return nil, err
	}
	local, err := worktreegit.StampFile(localPath)
	if err != nil {
		return nil, err
	}
	if h.cfg != nil && shared == h.sharedStamp && local == h.localStamp {
		return h.cfg, nil
	}
	cfg, err := readEffectiveConfig(sharedPath, localPath)
	if err != nil {
		return nil, err
	}
	h.cfg, h.sharedStamp, h.localStamp = cfg, shared, local
	return cfg, nil
}

func readEffectiveConfig(sharedPath, localPath string) (*config.Config, error) {
	shared, err := os.ReadFile(sharedPath)
	if err != nil {
		return nil, err
	}
	cfg, err := config.ReadConfig(bytes.NewReader(shared))
	if err != nil {
		return nil, err
	}
	extensions := cfg.Raw.Section("extensions")
	if !extensions.HasOption("worktreeConfig") || !gitConfigTrue(extensions.Option("worktreeConfig")) {
		return cfg, nil
	}
	local, err := os.ReadFile(localPath)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return nil, err
	}
	// Later assignments win in go-git's config, matching git's precedence.
	return config.ReadConfig(io.MultiReader(bytes.NewReader(shared), strings.NewReader("\n"), bytes.NewReader(local)))
}

// gitConfigTrue applies git-config(1) boolean parsing: yes/on/true, any
// nonzero integer, or a key with no value are true.
func gitConfigTrue(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "true", "yes", "on":
		return true
	case "false", "no", "off":
		return false
	}
	n, err := strconv.Atoi(strings.TrimSpace(value))
	return err == nil && n != 0
}
