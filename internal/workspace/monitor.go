package workspace

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/platform"
)

type WorkspacePRAssociation struct {
	WorkspaceID  string
	Provider     platform.Kind
	PlatformHost string
	RepoPath     string
	Owner        string
	Name         string
	IssueNumber  int
	PRNumber     int
	AssociatedAt time.Time
}

// PullCandidateSource supplies hub-owned open pull-request facts for
// associating a local issue, Kata, or ad-hoc workspace with a newly opened PR.
// A spoke must provide this source because it has no provider item replicas.
type PullCandidateSource interface {
	ListOpenPullCandidates(context.Context, Workspace) ([]db.MergeRequest, error)
	GetOpenPullCandidate(context.Context, Workspace, int) (*db.MergeRequest, error)
}

type PRMonitorOptions struct {
	LaunchSpecs               *Manager
	MissingWorktrees          *MissingWorktrees
	PullCandidates            PullCandidateSource
	RetireUnresolvedWorkspace func(context.Context, string) error
}

type PRMonitor struct {
	db                        *db.DB
	launchSpecs               *Manager
	pullCandidates            PullCandidateSource
	retireUnresolvedWorkspace func(context.Context, string) error
	missing                   *MissingWorktrees
}

func NewPRMonitor(database *db.DB, options ...PRMonitorOptions) *PRMonitor {
	monitor := &PRMonitor{db: database, missing: &MissingWorktrees{}}
	if len(options) > 0 {
		if options[0].MissingWorktrees != nil {
			monitor.missing = options[0].MissingWorktrees
		}
		monitor.launchSpecs = options[0].LaunchSpecs
		monitor.pullCandidates = options[0].PullCandidates
		monitor.retireUnresolvedWorkspace = options[0].RetireUnresolvedWorkspace
	}
	return monitor
}

func (m *PRMonitor) RunOnce(
	ctx context.Context,
) ([]WorkspacePRAssociation, error) {
	workspaces, err := m.db.ListWorkspaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("list workspaces: %w", err)
	}

	var updates []WorkspacePRAssociation
	for i := range workspaces {
		ws := workspaces[i]
		if retired, retireErr := m.retireUnresolvedRepositoryWorkspace(ctx, &ws); retired {
			if retireErr != nil {
				slog.Warn("retire unresolved workspace", "workspace_id", ws.ID, "err", retireErr)
			}
			continue
		}
		if !workspacePRMonitorEligible(&ws) {
			continue
		}

		if m.missing.skip(&ws) {
			continue
		}

		update, changed, refreshErr := m.refreshWorkspaceAssociation(ctx, &ws)
		if refreshErr != nil {
			slog.Warn(
				"workspace PR monitor association refresh failed",
				"workspace_id", ws.ID,
				"path", ws.WorktreePath,
				"err", refreshErr,
			)
			continue
		}
		if changed {
			updates = append(updates, update)
		}
	}

	return updates, nil
}

// RefreshWorkspaceAssociation refreshes PR association for one workspace and
// returns errors that would be best-effort in the background monitor loop.
func (m *PRMonitor) RefreshWorkspaceAssociation(
	ctx context.Context,
	workspaceID string,
) (WorkspacePRAssociation, bool, error) {
	ws, err := m.db.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return WorkspacePRAssociation{}, false, fmt.Errorf("get workspace: %w", err)
	}
	if ws == nil {
		return WorkspacePRAssociation{}, false, fmt.Errorf(
			"workspace %q not found", workspaceID,
		)
	}
	if retired, err := m.retireUnresolvedRepositoryWorkspace(ctx, ws); retired {
		return WorkspacePRAssociation{}, false, err
	}
	return m.refreshWorkspaceAssociation(ctx, ws)
}

func (m *PRMonitor) retireUnresolvedRepositoryWorkspace(
	ctx context.Context, ws *Workspace,
) (bool, error) {
	if !ws.RepositoryUnresolved() {
		return false, nil
	}
	if m.retireUnresolvedWorkspace == nil {
		return true, nil
	}
	return true, m.retireUnresolvedWorkspace(ctx, ws.ID)
}

func (m *PRMonitor) refreshWorkspaceAssociation(
	ctx context.Context,
	ws *Workspace,
) (WorkspacePRAssociation, bool, error) {
	if !workspacePRMonitorEligible(ws) {
		return WorkspacePRAssociation{}, false, nil
	}

	prNumber, ok, err := m.detectAssociatedPR(ctx, ws)
	if err != nil {
		return WorkspacePRAssociation{}, false, fmt.Errorf(
			"detect associated PR: %w", err,
		)
	}
	if !ok {
		return WorkspacePRAssociation{}, false, nil
	}

	changed, err := m.db.SetWorkspaceAssociatedPRNumberIfNull(
		ctx, ws.ID, prNumber,
	)
	if err != nil {
		return WorkspacePRAssociation{}, false, fmt.Errorf(
			"set associated PR: %w", err,
		)
	}
	if !changed {
		return WorkspacePRAssociation{}, false, nil
	}
	return WorkspacePRAssociation{
		WorkspaceID:  ws.ID,
		Provider:     workspaceProviderKind(ws),
		PlatformHost: ws.PlatformHost,
		RepoPath:     ws.RepoOwner + "/" + ws.RepoName,
		Owner:        ws.RepoOwner,
		Name:         ws.RepoName,
		IssueNumber:  ws.ItemNumber,
		PRNumber:     prNumber,
		AssociatedAt: time.Now().UTC(),
	}, true, nil
}

func workspacePRMonitorEligible(ws *Workspace) bool {
	return ws != nil && ws.ProjectID == "" &&
		(ws.ItemType == db.WorkspaceItemTypeIssue ||
			ws.ItemType == db.WorkspaceItemTypeKataTask ||
			ws.ItemType == db.WorkspaceItemTypeAdHoc) &&
		ws.AssociatedPRNumber == nil &&
		ws.Status == "ready" &&
		strings.TrimSpace(ws.WorktreePath) != ""
}

type upstreamState struct {
	branchName  string
	remoteName  string
	remoteURL   string
	hasTracking bool
}

func (m *PRMonitor) detectAssociatedPR(
	ctx context.Context,
	ws *Workspace,
) (int, bool, error) {
	if m.launchSpecs != nil && providerBackedWorkspace(ws) {
		if _, err := m.launchSpecs.RequireWorkspaceLaunchSpec(ctx, ws); err != nil {
			return 0, false, err
		}
	}
	match, err := m.detectWorktreePR(ctx, ws)
	if err != nil || match == nil {
		return 0, false, err
	}
	return match.Number, true, nil
}

// detectWorktreePR finds the open pull request ws's worktree holds the head
// branch of, by the branch's upstream or else its branch name and head commit.
func (m *PRMonitor) detectWorktreePR(ctx context.Context, ws *Workspace) (*db.MergeRequest, error) {
	currentBranch, err := gitBranchName(ctx, ws.WorktreePath)
	if err != nil {
		return nil, err
	}
	if currentBranch == "" {
		return nil, nil
	}
	candidates, err := m.listOpenPullCandidates(ctx, ws)
	if err != nil {
		return nil, fmt.Errorf("list merge requests: %w", err)
	}
	matched := func(number int) *db.MergeRequest {
		index := slices.IndexFunc(candidates, func(candidate db.MergeRequest) bool {
			return candidate.Number == number
		})
		return &candidates[index]
	}

	upstream, err := gitUpstreamState(ctx, ws.WorktreePath, currentBranch)
	if err != nil {
		return nil, err
	}
	if upstream.hasTracking {
		if prNumber, ok := selectPRByUpstream(ws.Platform, ws.PlatformHost, candidates, upstream); ok {
			return matched(prNumber), nil
		}
	}

	headSHA, err := gitHeadSHA(ctx, ws.WorktreePath)
	if err != nil {
		return nil, err
	}
	if prNumber, ok := selectPRByLocalBranch(
		ws.Platform, ws.PlatformHost, candidates, currentBranch, headSHA, upstream,
	); ok {
		return matched(prNumber), nil
	}
	return nil, nil
}

func (m *PRMonitor) listOpenPullCandidates(
	ctx context.Context, workspace *Workspace,
) ([]db.MergeRequest, error) {
	if m.pullCandidates != nil {
		return m.pullCandidates.ListOpenPullCandidates(ctx, *workspace)
	}
	if workspace.RepoID != 0 {
		repo, err := m.db.GetActiveRepoByID(ctx, workspace.RepoID)
		if err != nil || repo == nil {
			return nil, err
		}
		return m.db.ListMergeRequests(ctx, db.ListMergeRequestsOpts{
			RepoID: repo.ID,
			State:  "open",
		})
	}
	repo, err := m.db.GetRepoByIdentity(ctx, db.RepoIdentity{
		Platform:     workspaceProvider(workspace),
		PlatformHost: workspace.PlatformHost,
		Owner:        workspace.RepoOwner,
		Name:         workspace.RepoName,
	})
	if err != nil || repo == nil {
		return nil, err
	}
	return m.db.ListMergeRequests(ctx, db.ListMergeRequestsOpts{
		RepoID: repo.ID,
		State:  "open",
	})
}

func (m *PRMonitor) openPullCandidate(
	ctx context.Context, ws *Workspace, repoID int64, number int,
) (*db.MergeRequest, error) {
	if m.pullCandidates != nil {
		return m.pullCandidates.GetOpenPullCandidate(ctx, *ws, number)
	}
	mr, err := m.db.GetVisibleMergeRequestByRepoIDAndNumber(ctx, repoID, number)
	if err != nil || mr == nil {
		return nil, err
	}
	// Mirror ListMergeRequests' State "open" filter.
	if mr.State != db.MergeRequestStateOpen || mr.IsLocked {
		return nil, nil
	}
	return mr, nil
}

func selectPRByUpstream(
	provider, platformHost string,
	candidates []db.MergeRequest,
	upstream upstreamState,
) (int, bool) {
	if upstream.branchName == "" {
		return 0, false
	}

	remoteRepo := platform.CloneRepoIdentity(provider, platformHost, upstream.remoteURL)
	if strings.TrimSpace(upstream.remoteURL) != "" && remoteRepo == "" {
		return 0, false
	}
	matches := make([]db.MergeRequest, 0, len(candidates))
	for i := range candidates {
		candidate := candidates[i]
		if candidate.HeadBranch != upstream.branchName {
			continue
		}
		candidateRepo := platform.CloneRepoIdentity(provider, platformHost, candidate.HeadRepoCloneURL)
		if remoteRepo != "" {
			if candidateRepo == "" || candidateRepo != remoteRepo {
				continue
			}
		}
		matches = append(matches, candidate)
	}
	if len(matches) != 1 {
		return 0, false
	}
	return matches[0].Number, true
}

func selectPRByLocalBranch(
	provider, platformHost string,
	candidates []db.MergeRequest,
	currentBranch, currentHeadSHA string,
	upstream upstreamState,
) (int, bool) {
	currentHeadSHA = strings.TrimSpace(currentHeadSHA)
	if currentBranch == "" || currentHeadSHA == "" {
		return 0, false
	}

	matches := make([]db.MergeRequest, 0, len(candidates))
	for i := range candidates {
		candidate := candidates[i]
		if candidate.HeadBranch == currentBranch &&
			strings.EqualFold(candidate.PlatformHeadSHA, currentHeadSHA) &&
			localBranchCandidateMatchesUpstream(provider, platformHost, candidate, upstream) {
			matches = append(matches, candidate)
		}
	}
	if len(matches) != 1 {
		return 0, false
	}
	return matches[0].Number, true
}

func localBranchCandidateMatchesUpstream(
	provider, platformHost string,
	candidate db.MergeRequest,
	upstream upstreamState,
) bool {
	if !upstream.hasTracking {
		return true
	}
	remoteRepo := platform.CloneRepoIdentity(provider, platformHost, upstream.remoteURL)
	candidateRepo := platform.CloneRepoIdentity(provider, platformHost, candidate.HeadRepoCloneURL)
	return remoteRepo == "" ||
		candidateRepo == "" ||
		candidateRepo == remoteRepo
}

func gitBranchName(
	ctx context.Context,
	dir string,
) (string, error) {
	out, err := gitOutput(ctx, dir, "branch", "--show-current")
	if err != nil {
		return "", fmt.Errorf("git branch --show-current: %w", err)
	}
	return strings.TrimSpace(out), nil
}

func gitHeadSHA(
	ctx context.Context,
	dir string,
) (string, error) {
	out, err := gitOutput(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	return strings.TrimSpace(out), nil
}

func gitUpstreamState(
	ctx context.Context,
	dir, branch string,
) (upstreamState, error) {
	state := upstreamState{}
	remoteName, remoteErr := gitConfigValue(
		ctx, dir, "branch."+branch+".remote",
	)
	mergeRef, mergeErr := gitConfigValue(
		ctx, dir, "branch."+branch+".merge",
	)
	// Git uses "." when the upstream is another local branch.
	if remoteErr == nil && mergeErr == nil && remoteName != "." {
		state.hasTracking = true
		state.remoteName = remoteName
		state.branchName = strings.TrimPrefix(mergeRef, "refs/heads/")
		remoteURL, err := gitRemoteURL(ctx, dir, remoteName)
		if err != nil {
			return state, fmt.Errorf("git remote get-url %q: %w", remoteName, err)
		}
		state.remoteURL = remoteURL
		return state, nil
	}
	return state, nil
}

func gitConfigValue(
	ctx context.Context,
	dir, key string,
) (string, error) {
	out, err := gitOutput(ctx, dir, "config", "--get", key)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func gitRemoteURL(
	ctx context.Context,
	dir, remote string,
) (string, error) {
	out, err := gitOutput(ctx, dir, "remote", "get-url", remote)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func gitOutput(
	ctx context.Context,
	dir string,
	args ...string,
) (string, error) {
	cmd := procutil.GitRunner().Command(ctx, dir, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}
