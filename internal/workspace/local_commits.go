package workspace

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitlayout"
	gitworktree "go.kenn.io/kit/git/worktree"
)

// LocalOnlyCommits counts the commits that deleting these workspaces would
// leave unreachable: those held only by the branches and checkouts that delete
// removes, including unpushed commits inside worktree-owned submodules. A
// commit shared by several of the workspaces counts once. skipDirty leaves out
// the workspaces that a delete without force keeps. It changes nothing on disk,
// and a Git failure is an error, never a zero count.
func (m *Manager) LocalOnlyCommits(
	ctx context.Context, ids []string, skipDirty bool,
) (int, error) {
	repositories := map[string][]*Workspace{}
	for _, id := range ids {
		ws, err := m.db.GetWorkspace(ctx, id)
		if err != nil {
			return 0, fmt.Errorf("get workspace: %w", err)
		}
		// Delete removes no branch for these.
		if ws == nil || ws.ExternalWorktree || workspaceRequiresExistingDirectory(ws) {
			continue
		}
		if skipDirty && len(m.unforcedDeleteBlockers(ctx, ws)) > 0 {
			continue
		}
		repository, ok, err := m.workspaceRemovalRepository(ctx, ws)
		if err != nil {
			return 0, fmt.Errorf("find repository of workspace %s: %w", ws.ID, err)
		}
		if ok {
			repositories[repository] = append(repositories[repository], ws)
		}
	}

	commits := map[string]struct{}{}
	for repository, workspaces := range repositories {
		shas, err := localOnlyRepositoryCommits(ctx, repository, workspaces, "")
		if err != nil {
			return 0, err
		}
		for _, sha := range shas {
			commits[sha] = struct{}{}
		}
		for _, ws := range workspaces {
			subSHAs, err := m.localOnlySubmoduleCommits(ctx, repository, ws)
			if err != nil {
				return 0, err
			}
			for _, sha := range subSHAs {
				commits[sha] = struct{}{}
			}
		}
	}
	return len(commits), nil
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
	commonDir, err := worktreeCommonGitDir(ctx, gitDir)
	if err != nil {
		return "", false, err
	}
	commonDir, err = canonicalFilesystemPath(commonDir)
	return commonDir, err == nil, err
}

// keepBranchOnDelete reports whether a delete of ws must keep the branch it
// would remove so that no commit becomes unreachable. An error means that only
// keeping the whole workspace is safe. A commit check that fails keeps the
// branch.
func (m *Manager) keepBranchOnDelete(
	ctx context.Context, repository string, ws *Workspace,
) (bool, error) {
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
	lost, err := localOnlyRepositoryCommits(ctx, repository, []*Workspace{ws}, head, noStash)
	if err == nil && len(lost) == 0 {
		return false, nil
	}
	branchKept := *ws
	branchKept.WorkspaceBranch = ""
	lost, err = localOnlyRepositoryCommits(ctx, repository, []*Workspace{&branchKept}, head, noStash)
	if err != nil {
		return false, fmt.Errorf("check the workspace for commits held nowhere else: %w", err)
	}
	if len(lost) > 0 {
		return false, errors.New("this workspace's detached HEAD has commits that no branch holds; create a branch for them, then delete again")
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
	sha, _, _ := gitRefSHA(ctx, repository, mr.PlatformHeadSHA)
	return sha
}

// localOnlyRepositoryCommits lists the commits that only the workspaces'
// checkouts and removable branches hold. Commits reachable from pullHead, if
// set, count as held elsewhere. extraExcludes are --exclude options for refs
// that must not count.
func localOnlyRepositoryCommits(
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
		for _, branch := range workspaceRemovalBranches(ws, ws.WorkspaceBranch) {
			branches[branch.Name] = true
		}
	}

	list, err := worktreeGitOutput(ctx, repository, "worktree", "list", "--porcelain")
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
		switch {
		case checkouts[path]:
			tips = append(tips, entry.Head)
		// Git keeps a branch that another checkout has out.
		case !entry.Prunable || entry.Branch != "":
			held = append(held, entry.Head)
		}
	}

	excludes := slices.Clone(extraExcludes)
	for branch := range branches {
		sha, ok, err := gitRefSHA(ctx, repository, "refs/heads/"+branch)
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
	out, err := worktreeGitOutput(ctx, repository, args...)
	if err != nil {
		return nil, fmt.Errorf("list local-only commits: %w", err)
	}
	return strings.Fields(string(out)), nil
}

type workspaceSubmodule struct {
	gitDir string
	label  string
}

func (m *Manager) localOnlySubmoduleCommits(
	ctx context.Context, repository string, ws *Workspace,
) ([]string, error) {
	subs, err := m.workspaceSubmodules(ctx, repository, ws)
	if err != nil {
		return nil, err
	}
	var all []string
	for _, sub := range subs {
		shas, err := submoduleLocalOnlyCommits(ctx, sub.gitDir)
		if err != nil {
			return nil, fmt.Errorf("submodule %s: %w", sub.label, err)
		}
		all = append(all, shas...)
	}
	return all, nil
}

func (m *Manager) requireNoSubmoduleWorkAtRisk(
	ctx context.Context, repository string, ws *Workspace,
) error {
	subs, err := m.workspaceSubmodules(ctx, repository, ws)
	if err != nil {
		return fmt.Errorf("inspect workspace submodules: %w", err)
	}
	for _, sub := range subs {
		op, err := pausedGitOperation(sub.gitDir)
		if err != nil {
			return fmt.Errorf("inspect submodule %s Git directory: %w", sub.label, err)
		}
		if op != "" {
			return fmt.Errorf("a %s is in progress in submodule %s; finish or abort it, then delete again", op, sub.label)
		}
		stashes, err := submoduleStashCommits(ctx, sub.gitDir)
		if err != nil {
			return fmt.Errorf("check submodule %s for stashed changes: %w", sub.label, err)
		}
		if len(stashes) > 0 {
			return fmt.Errorf("submodule %s has stashed changes that only this workspace holds; drop or apply them, then delete again", sub.label)
		}
		lost, err := submoduleLocalOnlyCommits(ctx, sub.gitDir)
		if err != nil {
			return fmt.Errorf("check submodule %s for unpushed commits: %w", sub.label, err)
		}
		if len(lost) > 0 {
			if len(lost) == 1 {
				return fmt.Errorf("submodule %s has 1 unpushed commit that only this workspace holds; push it, then delete again", sub.label)
			}
			return fmt.Errorf("submodule %s has %d unpushed commits that only this workspace holds; push them, then delete again", sub.label, len(lost))
		}
	}
	return nil
}

// workspaceSubmodules discovers every submodule repository that deleting ws
// would remove: per-worktree repositories under the linked worktree's modules
// directory (including nested and deinited submodules) plus any embedded
// submodule repositories inside the checkout itself.
func (m *Manager) workspaceSubmodules(
	ctx context.Context, repository string, ws *Workspace,
) ([]workspaceSubmodule, error) {
	registration, err := m.observeWorkspaceRegistration(ctx, repository, ws.WorktreePath)
	if err != nil {
		return nil, fmt.Errorf("inspect workspace Git directory: %w", err)
	}
	if registration.Symlink {
		return nil, nil
	}
	commonDir, err := worktreeCommonGitDir(ctx, repository)
	if err != nil {
		return nil, fmt.Errorf("resolve repository common Git directory: %w", err)
	}
	repoCanon, err := canonicalFilesystemPath(commonDir)
	if err != nil {
		return nil, err
	}

	var wtGitDir string
	if registration.GitDir != "" {
		wtGitDir, err = canonicalFilesystemPath(registration.GitDir)
		if err != nil {
			return nil, err
		}
		// Never treat the shared common repository's modules directory as owned
		// by a linked worktree.
		if wtGitDir == repoCanon {
			wtGitDir = ""
		}
	}

	var wtRoot string
	if ws.WorktreePath != "" {
		info, lstatErr := os.Lstat(ws.WorktreePath)
		switch {
		case lstatErr == nil && info.IsDir():
			wtRoot, err = canonicalFilesystemPath(ws.WorktreePath)
			if err != nil {
				return nil, err
			}
		case lstatErr != nil && !errors.Is(lstatErr, os.ErrNotExist):
			return nil, fmt.Errorf("inspect workspace directory: %w", lstatErr)
		}
	}

	seen := map[string]struct{}{}
	var subs []workspaceSubmodule
	addSubmodule := func(gitDir, subCommon, label string) (bool, error) {
		canon, err := canonicalFilesystemPath(gitDir)
		if err != nil {
			return false, err
		}
		if _, ok := seen[canon]; ok {
			return false, nil
		}
		subCommonCanon, err := canonicalFilesystemPath(subCommon)
		if err != nil {
			return false, err
		}
		owned := (wtGitDir != "" && pathWithinDir(subCommonCanon, wtGitDir, true)) ||
			(wtRoot != "" && pathWithinDir(subCommonCanon, wtRoot, true))
		if !owned {
			return false, nil
		}
		seen[canon] = struct{}{}
		subs = append(subs, workspaceSubmodule{gitDir: canon, label: label})
		return true, nil
	}

	var walkModulesDir func(modulesDir, prefix string) error
	walkModulesDir = func(modulesDir, prefix string) error {
		entries, err := os.ReadDir(modulesDir)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read submodule git directories: %w", err)
		}
		for _, entry := range entries {
			if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
				continue
			}
			child := filepath.Join(modulesDir, entry.Name())
			label := joinSubmoduleLabel(prefix, entry.Name())
			isRepo, err := looksLikeGitDir(child)
			if err != nil {
				return err
			}
			if isRepo {
				dirs, err := gitlayout.Resolve(child)
				if err != nil {
					return fmt.Errorf("inspect submodule %s: %w", label, err)
				}
				if _, err := addSubmodule(dirs.GitDir, dirs.CommonDir, label); err != nil {
					return err
				}
				if err := walkModulesDir(filepath.Join(child, "modules"), label); err != nil {
					return err
				}
				continue
			}
			if err := walkModulesDir(child, label); err != nil {
				return err
			}
		}
		return nil
	}

	if wtGitDir != "" {
		if err := walkModulesDir(filepath.Join(wtGitDir, "modules"), ""); err != nil {
			return nil, err
		}
	}

	visitedWorkDirs := map[string]struct{}{}
	var walkWorktreeSubmodules func(workDir, prefix string) error
	walkWorktreeSubmodules = func(workDir, prefix string) error {
		workCanon, err := canonicalFilesystemPath(workDir)
		if err != nil {
			return err
		}
		if _, ok := visitedWorkDirs[workCanon]; ok {
			return nil
		}
		visitedWorkDirs[workCanon] = struct{}{}

		gitmodulesPath := filepath.Join(workCanon, ".gitmodules")
		info, err := os.Lstat(gitmodulesPath)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("inspect %s: %w", gitmodulesPath, err)
		}
		if !info.Mode().IsRegular() {
			return nil
		}

		paths, err := gitmodulesPaths(ctx, workCanon, gitmodulesPath)
		if err != nil {
			return err
		}
		for _, rawPath := range paths {
			cleanRel := filepath.Clean(filepath.FromSlash(rawPath))
			if cleanRel == "" || cleanRel == "." || cleanRel == ".." ||
				filepath.IsAbs(cleanRel) || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
				continue
			}
			subWorkDir := filepath.Join(workCanon, cleanRel)
			subInfo, err := os.Lstat(subWorkDir)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return fmt.Errorf("inspect submodule %s: %w", rawPath, err)
			}
			if !subInfo.IsDir() {
				continue
			}
			subWorkCanon, err := canonicalFilesystemPath(subWorkDir)
			if err != nil {
				return err
			}
			if !pathWithinDir(subWorkCanon, workCanon, false) {
				continue
			}

			label := joinSubmoduleLabel(prefix, filepath.ToSlash(cleanRel))
			dotGit := filepath.Join(subWorkCanon, ".git")
			dotGitInfo, err := os.Lstat(dotGit)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return fmt.Errorf("inspect submodule %s .git: %w", label, err)
			}
			if dotGitInfo.Mode()&os.ModeSymlink != 0 {
				continue
			}

			if dotGitInfo.IsDir() || dotGitInfo.Mode().IsRegular() {
				dirs, err := gitlayout.Resolve(subWorkCanon)
				if err != nil {
					return fmt.Errorf("inspect submodule %s: %w", label, err)
				}
				added, err := addSubmodule(dirs.GitDir, dirs.CommonDir, label)
				if err != nil {
					return err
				}
				if added {
					if err := walkModulesDir(filepath.Join(dirs.GitDir, "modules"), label); err != nil {
						return err
					}
				}
			}

			if err := walkWorktreeSubmodules(subWorkCanon, label); err != nil {
				return err
			}
		}
		return nil
	}

	if wtRoot != "" {
		if err := walkWorktreeSubmodules(wtRoot, ""); err != nil {
			return nil, err
		}
	}

	slices.SortFunc(subs, func(a, b workspaceSubmodule) int {
		return cmp.Or(cmp.Compare(a.label, b.label), cmp.Compare(a.gitDir, b.gitDir))
	})
	labelCounts := map[string]int{}
	for _, sub := range subs {
		labelCounts[sub.label]++
	}
	for i := range subs {
		if labelCounts[subs[i].label] > 1 {
			subs[i].label = fmt.Sprintf("%s (%s)", subs[i].label, subs[i].gitDir)
		}
	}
	return subs, nil
}

// submoduleLocalOnlyCommits lists unique commits in subGitDir that deleting the
// worktree would discard: commits on local branches not reachable from
// refs/remotes/* (or fetched shallow/FETCH_HEAD tips), detached HEAD commits
// not reachable from refs/remotes/*, refs/tags/*, or fetched shallow/FETCH_HEAD
// tips, and stash entries in refs/stash.
func submoduleLocalOnlyCommits(ctx context.Context, subGitDir string) ([]string, error) {
	seen := map[string]struct{}{}
	var shas []string
	addSHAs := func(list []string) {
		for _, sha := range list {
			if _, ok := seen[sha]; !ok {
				seen[sha] = struct{}{}
				shas = append(shas, sha)
			}
		}
	}

	var fetched []string
	fetchedLoaded := false
	loadFetched := func() ([]string, error) {
		if !fetchedLoaded {
			var err error
			fetched, err = submoduleFetchedCommits(ctx, subGitDir)
			if err != nil {
				return nil, err
			}
			fetchedLoaded = true
		}
		return fetched, nil
	}

	branchSHAs, err := submoduleRevList(ctx, subGitDir, []string{"--branches"}, []string{"--remotes"})
	if err != nil {
		return nil, fmt.Errorf("list local-only submodule commits: %w", err)
	}
	if len(branchSHAs) > 0 {
		if extra, err := loadFetched(); err != nil {
			return nil, err
		} else if len(extra) > 0 {
			excludes := append([]string{"--remotes"}, extra...)
			branchSHAs, err = submoduleRevList(ctx, subGitDir, []string{"--branches"}, excludes)
			if err != nil {
				return nil, fmt.Errorf("list local-only submodule commits: %w", err)
			}
		}
		addSHAs(branchSHAs)
	}

	headSHA, hasHead, err := bareGitRefSHA(ctx, subGitDir, "HEAD")
	if err != nil {
		return nil, fmt.Errorf("read submodule HEAD: %w", err)
	}
	if !hasHead {
		// An unborn branch still resolves via symbolic-ref; anything else means
		// HEAD is broken and the check must fail closed.
		unborn, symErr := bareGitSymbolicRefExists(ctx, subGitDir, "HEAD")
		if symErr != nil {
			return nil, fmt.Errorf("inspect submodule HEAD: %w", symErr)
		}
		if !unborn {
			return nil, errors.New("submodule HEAD does not point to a valid commit")
		}
	} else {
		// Submodules pinned to an upstream tag whose branch was deleted have a
		// detached HEAD reachable from refs/tags/* but not refs/remotes/*;
		// excluding --tags here avoids false positives on untouched tag-pinned
		// submodules (Git cannot distinguish local tags from fetched ones),
		// while still catching unpushed local branches even if locally tagged.
		headSHAs, err := submoduleRevList(ctx, subGitDir, []string{headSHA}, []string{"--remotes", "--tags"})
		if err != nil {
			return nil, fmt.Errorf("list detached submodule commits: %w", err)
		}
		if len(headSHAs) > 0 {
			if extra, err := loadFetched(); err != nil {
				return nil, err
			} else if len(extra) > 0 {
				excludes := append([]string{"--remotes", "--tags"}, extra...)
				headSHAs, err = submoduleRevList(ctx, subGitDir, []string{headSHA}, excludes)
				if err != nil {
					return nil, fmt.Errorf("list detached submodule commits: %w", err)
				}
			}
			addSHAs(headSHAs)
		}
	}

	stashes, err := submoduleStashCommits(ctx, subGitDir)
	if err != nil {
		return nil, err
	}
	addSHAs(stashes)
	return shas, nil
}

func submoduleRevList(ctx context.Context, subGitDir string, tips, excludes []string) ([]string, error) {
	args := make([]string, 0, 4+len(tips)+len(excludes))
	args = append(args, "--bare", "--git-dir="+subGitDir, "rev-list")
	args = append(args, tips...)
	args = append(args, "--not")
	args = append(args, excludes...)
	out, err := worktreeGitOutput(ctx, subGitDir, args...)
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

// submoduleFetchedCommits returns valid commit OIDs recorded in subGitDir's
// shallow file or fetched from a configured remote in FETCH_HEAD. These
// represent commits obtained from an upstream remote (such as shallow-cloned or
// SHA-pinned submodules) even when they are not reachable from refs/remotes/*.
// Local fetches into FETCH_HEAD (for example `git pull` on a branch tracking a
// local branch, `git fetch .`, or fetching from the submodule itself) are
// ignored so they can never hide unpushed commits.
func submoduleFetchedCommits(ctx context.Context, subGitDir string) ([]string, error) {
	candidates := map[string]struct{}{}
	if data, err := os.ReadFile(filepath.Join(subGitDir, "shallow")); err == nil {
		for line := range strings.SplitSeq(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) > 0 && isGitOIDHex(fields[0]) {
				candidates[fields[0]] = struct{}{}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read submodule shallow: %w", err)
	}

	if data, err := os.ReadFile(filepath.Join(subGitDir, "FETCH_HEAD")); err == nil {
		remotes, err := bareGitRemoteURLs(ctx, subGitDir)
		if err != nil {
			return nil, fmt.Errorf("read submodule remotes: %w", err)
		}
		if len(remotes) > 0 {
			for line := range strings.SplitSeq(string(data), "\n") {
				oid, source, ok := parseFetchHeadLine(line)
				if !ok {
					continue
				}
				if _, matched := remotes[normalizeFetchSource(source)]; matched {
					candidates[oid] = struct{}{}
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read submodule FETCH_HEAD: %w", err)
	}

	var valid []string
	for oid := range candidates {
		sha, ok, err := bareGitRefSHA(ctx, subGitDir, oid)
		if err != nil {
			return nil, fmt.Errorf("verify fetched submodule commit %s: %w", oid, err)
		}
		if ok {
			valid = append(valid, sha)
		}
	}
	slices.Sort(valid)
	return valid, nil
}

func parseFetchHeadLine(line string) (oid, source string, ok bool) {
	oid, rest, found := strings.Cut(line, "\t")
	if !found || !isGitOIDHex(oid) {
		return "", "", false
	}
	_, desc, found := strings.Cut(rest, "\t")
	if !found {
		return "", "", false
	}
	_, source, found = strings.CutLast(desc, " of ")
	if !found {
		return "", "", false
	}
	source = strings.TrimSpace(source)
	if source == "" || source == "." {
		return "", "", false
	}
	return oid, source, true
}

func bareGitRemoteURLs(ctx context.Context, subGitDir string) (map[string]struct{}, error) {
	out, err := worktreeGitOutput(
		ctx, subGitDir, "--bare", "--git-dir="+subGitDir,
		"config", "--null", "--get-regexp", `^remote\..*\.url$`,
	)
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 1 {
			return nil, nil
		}
		return nil, err
	}
	remotes := map[string]struct{}{}
	for record := range strings.SplitSeq(string(out), "\x00") {
		if record == "" {
			continue
		}
		_, rawURL, ok := strings.Cut(record, "\n")
		if !ok {
			continue
		}
		norm := normalizeFetchSource(rawURL)
		if norm == "" || norm == "." {
			continue
		}
		remotes[norm] = struct{}{}
	}
	return remotes, nil
}

// normalizeFetchSource normalizes a configured remote URL or FETCH_HEAD source
// to match Git's anonymized display form: strips credentials from scheme URLs
// and SCP-style SSH remotes (user@host:path), trims trailing slashes, and
// removes a trailing "/.git" or ".git" suffix.
func normalizeFetchSource(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.Contains(s, "://") {
		if parsed, err := url.Parse(s); err == nil {
			parsed.User = nil
			s = parsed.String()
		}
	} else if hostPart, _, ok := strings.Cut(s, ":"); ok && !strings.ContainsAny(hostPart, `/\`) {
		if _, host, hasUser := strings.Cut(hostPart, "@"); hasUser {
			s = host + s[len(hostPart):]
		}
	}
	s = strings.TrimRight(s, "/")
	if trimmed, ok := strings.CutSuffix(s, "/.git"); ok {
		s = trimmed
	} else if trimmed, ok := strings.CutSuffix(s, ".git"); ok {
		s = trimmed
	}
	return strings.TrimRight(s, "/")
}

func isGitOIDHex(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func submoduleStashCommits(ctx context.Context, subGitDir string) ([]string, error) {
	stashSHA, hasStash, err := bareGitRefSHA(ctx, subGitDir, "refs/stash")
	if err != nil {
		return nil, fmt.Errorf("read submodule stash: %w", err)
	}
	if !hasStash {
		return nil, nil
	}
	out, err := worktreeGitOutput(
		ctx, subGitDir, "--bare", "--git-dir="+subGitDir,
		"rev-list", "--walk-reflogs", "--no-walk", "refs/stash",
	)
	if err != nil {
		return nil, fmt.Errorf("list submodule stashes: %w", err)
	}
	shas := strings.Fields(string(out))
	if len(shas) == 0 {
		return []string{stashSHA}, nil
	}
	return shas, nil
}

func looksLikeGitDir(dir string) (bool, error) {
	headInfo, err := os.Lstat(filepath.Join(dir, "HEAD"))
	if err == nil && headInfo.Mode().IsRegular() {
		return true, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	// Also recognize a damaged gitdir missing HEAD so callers fail closed.
	objInfo, err := os.Lstat(filepath.Join(dir, "objects"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if !objInfo.IsDir() {
		return false, nil
	}
	cfgInfo, err := os.Lstat(filepath.Join(dir, "config"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return cfgInfo.Mode().IsRegular(), nil
}

func joinSubmoduleLabel(prefix, segment string) string {
	if prefix == "" {
		return segment
	}
	return prefix + "/" + segment
}

func pathWithinDir(target, base string, allowEqual bool) bool {
	base = filepath.Clean(base)
	target = filepath.Clean(target)
	if !filepath.IsAbs(base) || !filepath.IsAbs(target) {
		return false
	}
	if runtime.GOOS == "windows" {
		base = strings.ToLower(base)
		target = strings.ToLower(target)
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return allowEqual
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func gitmodulesPaths(ctx context.Context, workDir, gitmodulesPath string) ([]string, error) {
	out, err := worktreeGitOutput(
		ctx, workDir, "config", "--file", gitmodulesPath,
		"--null", "--get-regexp", `^submodule\..*\.path$`,
	)
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 1 {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", gitmodulesPath, err)
	}
	var paths []string
	for record := range strings.SplitSeq(string(out), "\x00") {
		if record == "" {
			continue
		}
		_, value, ok := strings.Cut(record, "\n")
		if ok && value != "" {
			paths = append(paths, value)
		}
	}
	return paths, nil
}

func bareGitRefSHA(ctx context.Context, gitDir, ref string) (string, bool, error) {
	out, err := worktreeGitOutput(
		ctx, gitDir, "--bare", "--git-dir="+gitDir,
		"rev-parse", "--verify", "--quiet", ref+"^{commit}",
	)
	if err == nil {
		return strings.TrimSpace(string(out)), true, nil
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 1 {
		return "", false, nil
	}
	return "", false, err
}

func bareGitSymbolicRefExists(ctx context.Context, gitDir, ref string) (bool, error) {
	_, err := worktreeGitOutput(
		ctx, gitDir, "--bare", "--git-dir="+gitDir,
		"symbolic-ref", "--quiet", ref,
	)
	if err == nil {
		return true, nil
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

func bareGitBranches(ctx context.Context, gitDir string) (map[string]string, error) {
	out, err := worktreeGitOutput(
		ctx, gitDir, "--bare", "--git-dir="+gitDir,
		"for-each-ref", "--format=%(objectname) %(refname)", "refs/heads",
	)
	if err != nil {
		return nil, err
	}
	branches := map[string]string{}
	for line := range strings.SplitSeq(string(out), "\n") {
		sha, refName, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok && sha != "" && refName != "" {
			branches[refName] = sha
		}
	}
	return branches, nil
}
