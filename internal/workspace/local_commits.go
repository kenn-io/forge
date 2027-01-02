package workspace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/workspace/worktreegit"
	gitworktree "go.kenn.io/kit/git/worktree"
)

const maxCommitConfirmationTokens = 64

type commitConfirmationStore struct {
	mu     sync.Mutex
	tokens map[string]map[string]struct{}
	order  []string
}

func (s *commitConfirmationStore) record(commits map[string]struct{}) string {
	if len(commits) == 0 {
		return ""
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return ""
	}
	token := hex.EncodeToString(raw[:])
	snapshot := maps.Clone(commits)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tokens == nil {
		s.tokens = make(map[string]map[string]struct{}, maxCommitConfirmationTokens)
	}
	for len(s.order) >= maxCommitConfirmationTokens {
		oldest := s.order[0]
		s.order = s.order[1:]
		delete(s.tokens, oldest)
	}
	s.tokens[token] = snapshot
	s.order = append(s.order, token)
	return token
}

func (s *commitConfirmationStore) allows(token string, commits map[string]struct{}) bool {
	if token == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	confirmed, ok := s.tokens[token]
	if !ok {
		return false
	}
	for sha := range commits {
		if _, ok := confirmed[sha]; !ok {
			return false
		}
	}
	return true
}

// LocalOnlyCommitsError reports that deleting a workspace would leave commits
// unreachable, and the caller did not opt in to discarding them.
type LocalOnlyCommitsError struct {
	Count        int
	DiscardToken string
}

func (e *LocalOnlyCommitsError) Error() string {
	if e.Count == 1 {
		return "workspace has 1 commit that exists nowhere else"
	}
	return fmt.Sprintf("workspace has %d commits that exist nowhere else", e.Count)
}

// LocalOnlyCommits counts the commits that deleting these workspaces would
// leave unreachable: those held only by the branches and checkouts that delete
// removes, including checkouts inside the workspaces and the submodule
// repositories they own. A commit shared by several of the workspaces counts
// once. skipDirty leaves out the workspaces that a delete without force keeps.
// It changes nothing on disk, and a Git failure is an error, never a zero count.
func (m *Manager) LocalOnlyCommits(
	ctx context.Context, ids []string, skipDirty bool,
) (int, error) {
	count, _, _, err := m.LocalOnlyCommitsChecked(ctx, ids, skipDirty)
	return count, err
}

// LocalOnlyCommitsChecked is LocalOnlyCommits plus the subset of requested
// workspace IDs that were included in the count (excluding workspaces skipped
// because they had uncommitted changes) and a confirmation token covering the
// exact commits counted.
func (m *Manager) LocalOnlyCommitsChecked(
	ctx context.Context, ids []string, skipDirty bool,
) (int, []string, string, error) {
	repositories := map[string][]*Workspace{}
	checkedIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		ws, err := m.db.GetWorkspace(ctx, id)
		if err != nil {
			return 0, nil, "", fmt.Errorf("get workspace: %w", err)
		}
		// Delete removes no branch for these.
		if ws == nil || ws.ExternalWorktree || workspaceRequiresExistingDirectory(ws) {
			if ws != nil {
				checkedIDs = append(checkedIDs, ws.ID)
			}
			continue
		}
		if skipDirty {
			files, failures, _ := m.uncommittedWork(ctx, ws)
			if len(files) > 0 {
				continue
			}
			// The check can work again by the time of the delete.
			if len(failures) > 0 {
				return 0, nil, "", fmt.Errorf("check workspace %s for uncommitted changes: %s", ws.ID, failures[0])
			}
		}
		checkedIDs = append(checkedIDs, ws.ID)
		repository, ok, err := m.workspaceRemovalRepository(ctx, ws)
		if err != nil {
			return 0, nil, "", fmt.Errorf("find repository of workspace %s: %w", ws.ID, err)
		}
		if ok {
			repositories[repository] = append(repositories[repository], ws)
		}
	}

	commits := map[string]struct{}{}
	for repository, workspaces := range repositories {
		if err := m.collectRepositoryLocalOnlyCommits(ctx, repository, workspaces, commits); err != nil {
			return 0, nil, "", err
		}
	}
	return len(commits), checkedIDs, m.commitConfirmations.record(commits), nil
}

func (m *Manager) checkWorkspaceLocalOnlyCommits(
	ctx context.Context, repository string, ws *Workspace, discardToken string,
) error {
	commits := map[string]struct{}{}
	if err := m.collectRepositoryLocalOnlyCommits(ctx, repository, []*Workspace{ws}, commits); err != nil {
		return err
	}
	if len(commits) == 0 {
		return nil
	}
	if discardToken != "" && m.commitConfirmations.allows(discardToken, commits) {
		return nil
	}
	return &LocalOnlyCommitsError{
		Count:        len(commits),
		DiscardToken: m.commitConfirmations.record(commits),
	}
}

func (m *Manager) collectRepositoryLocalOnlyCommits(
	ctx context.Context, repository string, workspaces []*Workspace, commits map[string]struct{},
) error {
	shas, err := m.localOnlyRepositoryCommits(ctx, repository, workspaces, "")
	if err != nil {
		return err
	}
	for _, sha := range shas {
		commits[sha] = struct{}{}
	}
	for _, ws := range workspaces {
		subSHAs, err := m.localOnlySubmoduleCommits(ctx, repository, ws)
		if err != nil {
			return err
		}
		for _, sha := range subSHAs {
			commits[sha] = struct{}{}
		}
	}
	return nil
}

// workspaceRemovalRepository returns the common Git directory that delete would
// remove the workspace's branches from.
func (m *Manager) workspaceRemovalRepository(
	ctx context.Context, ws *Workspace,
) (string, bool, error) {
	gitDir, ok, err := m.workspaceCleanupGitDir(ctx, ws)
	if err == nil && !ok {
		gitDir, ok, err = m.workspaceRegisteredCleanupGitDir(ctx, ws)
	}
	if err != nil || !ok {
		return "", false, err
	}
	commonDir, err := canonicalCommonDir(ctx, gitDir)
	return commonDir, err == nil, err
}

func canonicalCommonDir(ctx context.Context, gitDir string) (string, error) {
	commonDir, err := worktreegit.CommonDir(ctx, gitDir)
	if err != nil {
		return "", err
	}
	return canonicalFilesystemPath(commonDir)
}

// keepBranchOnDelete reports whether a delete of ws must keep the branch it
// would remove so that no commit becomes unreachable. An error means that only
// keeping the whole workspace is safe. A commit check that fails keeps the
// branch.
func (m *Manager) keepBranchOnDelete(
	ctx context.Context, repository string, ws *Workspace,
) (bool, error) {
	nested, err := nestedWorktrees(ctx, repository, ws.WorktreePath)
	if err != nil {
		return false, err
	}
	for _, wt := range nested {
		inner := *ws
		inner.WorktreePath = wt.Path
		if err := m.requireNoPausedGitOperation(ctx, repository, &inner); err != nil {
			return false, fmt.Errorf("worktree %s: %w", wt.name, err)
		}
	}
	if err := m.requireNoPausedGitOperation(ctx, repository, ws); err != nil {
		return false, err
	}
	if err := m.requireNoSubmoduleWorkAtRisk(ctx, repository, ws); err != nil {
		return false, err
	}
	// A squash or rebase merge leaves the branch's own commits out of the base,
	// but the pull request had them.
	head := m.storedPullHead(ctx, repository, ws)
	// The stash is shared, and popping it drops its hold on the commit below.
	const noStash = "--exclude=refs/stash"
	lost, err := m.localOnlyRepositoryCommits(ctx, repository, []*Workspace{ws}, head, noStash)
	if err == nil && len(lost) == 0 {
		return false, nil
	}
	branchKept := *ws
	branchKept.WorkspaceBranch = ""
	lost, err = m.localOnlyRepositoryCommits(ctx, repository, []*Workspace{&branchKept}, head, noStash)
	if err != nil {
		return false, fmt.Errorf("check the workspace for commits held nowhere else: %w", err)
	}
	if len(lost) > 0 {
		return false, errors.New("a detached HEAD in this workspace has commits that no branch holds; create a branch for them, then delete again")
	}
	return true, nil
}

// requireNoPausedGitOperation refuses while Git keeps a rebase or merge in the
// checkout's own Git directory, which can hold autostashed edits that status
// does not show.
func (m *Manager) requireNoPausedGitOperation(ctx context.Context, repository string, ws *Workspace) error {
	registration, err := m.observeWorkspaceRegistration(ctx, repository, ws.WorktreePath)
	if err != nil {
		return fmt.Errorf("inspect workspace Git directory: %w", err)
	}
	if registration.GitDir == "" {
		return nil
	}
	op, err := pausedGitOperation(registration.GitDir)
	if err != nil {
		return fmt.Errorf("inspect workspace Git directory: %w", err)
	}
	if op != "" {
		return fmt.Errorf("a %s is in progress in this workspace; finish or abort it, then delete again", op)
	}
	return nil
}

func pausedGitOperation(gitDir string) (string, error) {
	for _, state := range []struct{ file, operation string }{
		{"rebase-merge", "rebase"}, {"rebase-apply", "rebase"}, {"MERGE_HEAD", "merge"},
	} {
		_, err := os.Lstat(filepath.Join(gitDir, state.file))
		if err == nil {
			return state.operation, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", nil
}

// storedPullHead returns the head Forge last stored for the workspace's pull
// request, or "" when it is unknown or repository lacks that commit.
func (m *Manager) storedPullHead(ctx context.Context, repository string, ws *Workspace) string {
	number := ws.AssociatedPRNumber
	if ws.ItemType == db.WorkspaceItemTypePullRequest {
		number = &ws.ItemNumber
	}
	if number == nil {
		return ""
	}
	mr, err := m.db.GetMergeRequestByRepoIDAndNumber(ctx, ws.RepoID, *number)
	if err != nil || mr == nil || mr.PlatformHeadSHA == "" {
		return ""
	}
	sha, _, _ := worktreegit.RefSHA(ctx, repository, mr.PlatformHeadSHA)
	return sha
}

// localOnlyRepositoryCommits lists the commits that only the workspaces'
// checkouts and removable branches hold. Commits reachable from pullHead, if
// set, count as held elsewhere. Another workspace that is being deleted holds
// nothing: its own check may have counted on these workspaces. extraExcludes
// are --exclude options for refs that must not count.
func (m *Manager) localOnlyRepositoryCommits(
	ctx context.Context, repository string, workspaces []*Workspace, pullHead string, extraExcludes ...string,
) ([]string, error) {
	checkouts := map[string]bool{}
	branches := map[string]bool{}
	for _, ws := range workspaces {
		// Resolves symlinked parents even when the checkout folder is gone.
		path, err := canonicalWorktreeListPath(ws.WorktreePath)
		if err != nil {
			return nil, err
		}
		checkouts[path] = true
		removals, err := checkedOutRemovalBranches(ctx, repository, ws)
		if err != nil {
			return nil, err
		}
		for _, branch := range removals {
			branches[branch.Name] = true
		}
	}

	excludes := slices.Clone(extraExcludes)
	common, err := canonicalCommonDir(ctx, repository)
	if err != nil {
		return nil, err
	}
	leaving := map[string]bool{}
	all, err := m.db.ListWorkspaces(ctx)
	if err != nil {
		return nil, err
	}
	for i := range all {
		ws := &all[i]
		if ws.Status != "deleting" || ws.ExternalWorktree || workspaceRequiresExistingDirectory(ws) ||
			slices.ContainsFunc(workspaces, func(own *Workspace) bool { return own.ID == ws.ID }) {
			continue
		}
		// Git unregisters a checkout before the delete removes its branch, and
		// nothing then says which repository the branch is in. It counts as
		// leaving this one, which at worst asks about a commit that is safe.
		other, ok, err := m.workspaceRemovalRepository(ctx, ws)
		if err == nil && ok && other != common {
			continue
		}
		path, err := canonicalWorktreeListPath(ws.WorktreePath)
		if err != nil {
			return nil, err
		}
		leaving[path] = true
		for _, branch := range workspaceRemovalBranches(ws, ws.WorkspaceBranch) {
			excludes = append(excludes, "--exclude=refs/heads/"+branch.Name)
		}
	}

	list, err := worktreegit.Output(ctx, repository, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("list worktrees: %w", err)
	}
	var tips, held []string
	if pullHead != "" {
		held = append(held, pullHead)
	}
	for _, entry := range gitworktree.ParsePorcelain(string(list)) {
		// An unborn HEAD is all zeros and names no commit.
		if entry.Bare || strings.Trim(entry.Head, "0") == "" {
			continue
		}
		path, err := canonicalWorktreeListPath(entry.Path)
		if err != nil {
			return nil, err
		}
		// A checkout inside one that goes away holds nothing either.
		inside := func(roots map[string]bool) bool {
			for root := range roots {
				if _, ok := nestedPath(root, path); ok {
					return entry.Detached && !entry.Prunable
				}
			}
			return false
		}
		switch {
		case checkouts[path] || inside(checkouts):
			tips = append(tips, entry.Head)
		case leaving[path] || inside(leaving):
		// Git keeps a branch that another checkout has out.
		case !entry.Prunable || entry.Branch != "":
			held = append(held, entry.Head)
		}
	}

	for branch := range branches {
		sha, ok, err := worktreegit.RefSHA(ctx, repository, "refs/heads/"+branch)
		if err != nil {
			return nil, fmt.Errorf("resolve branch %s: %w", branch, err)
		}
		if ok {
			tips = append(tips, sha)
			excludes = append(excludes, "--exclude=refs/heads/"+branch)
		}
	}
	if len(tips) == 0 {
		return nil, nil
	}

	// --exclude applies only to the next ref option, here --glob.
	args := append([]string{"rev-list"}, tips...)
	args = append(args, "--not")
	args = append(args, excludes...)
	args = append(args, "--glob=refs/*")
	args = append(args, held...)
	out, err := worktreegit.Output(ctx, repository, args...)
	if err != nil {
		return nil, fmt.Errorf("list local-only commits: %w", err)
	}
	return strings.Fields(string(out)), nil
}
