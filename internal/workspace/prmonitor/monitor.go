// Package prmonitor finds the pull request that belongs to a workspace and
// notices when its branch was pushed.
package prmonitor

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/worktreegit"
	"go.kenn.io/forge/platform"
)

type Association struct {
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
	ListOpenPullCandidates(context.Context, workspace.Workspace) ([]db.MergeRequest, error)
	GetOpenPullCandidate(context.Context, workspace.Workspace, int) (*db.MergeRequest, error)
}

type Options struct {
	LaunchSpecs               *workspace.Manager
	MissingWorktrees          *MissingWorktrees
	PullCandidates            PullCandidateSource
	RetireUnresolvedWorkspace func(context.Context, string) error
}

type Monitor struct {
	db                        *db.DB
	launchSpecs               *workspace.Manager
	pullCandidates            PullCandidateSource
	retireUnresolvedWorkspace func(context.Context, string) error
	missing                   *MissingWorktrees
}

func New(database *db.DB, options ...Options) *Monitor {
	monitor := &Monitor{db: database, missing: &MissingWorktrees{}}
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

func (m *Monitor) RunOnce(
	ctx context.Context,
) ([]Association, error) {
	workspaces, err := m.db.ListWorkspaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("list workspaces: %w", err)
	}

	var updates []Association
	for i := range workspaces {
		ws := workspaces[i]
		if retired, retireErr := m.retireUnresolvedRepositoryWorkspace(ctx, &ws); retired {
			if retireErr != nil {
				slog.Warn("retire unresolved workspace", "workspace_id", ws.ID, "err", retireErr)
			}
			continue
		}
		if !workspace.PRMonitorEligible(&ws) {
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
func (m *Monitor) RefreshWorkspaceAssociation(
	ctx context.Context,
	workspaceID string,
) (Association, bool, error) {
	ws, err := m.db.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return Association{}, false, fmt.Errorf("get workspace: %w", err)
	}
	if ws == nil {
		return Association{}, false, fmt.Errorf(
			"workspace %q not found", workspaceID,
		)
	}
	if retired, err := m.retireUnresolvedRepositoryWorkspace(ctx, ws); retired {
		return Association{}, false, err
	}
	return m.refreshWorkspaceAssociation(ctx, ws)
}

func (m *Monitor) retireUnresolvedRepositoryWorkspace(
	ctx context.Context, ws *workspace.Workspace,
) (bool, error) {
	if !ws.RepositoryUnresolved() {
		return false, nil
	}
	if m.retireUnresolvedWorkspace == nil {
		return true, nil
	}
	return true, m.retireUnresolvedWorkspace(ctx, ws.ID)
}

func (m *Monitor) refreshWorkspaceAssociation(
	ctx context.Context,
	ws *workspace.Workspace,
) (Association, bool, error) {
	if !workspace.PRMonitorEligible(ws) {
		return Association{}, false, nil
	}

	prNumber, ok, err := m.detectAssociatedPR(ctx, ws)
	if err != nil {
		return Association{}, false, fmt.Errorf(
			"detect associated PR: %w", err,
		)
	}
	if !ok {
		return Association{}, false, nil
	}

	changed, err := m.db.SetWorkspaceAssociatedPRNumberIfNull(
		ctx, ws.ID, prNumber,
	)
	if err != nil {
		return Association{}, false, fmt.Errorf(
			"set associated PR: %w", err,
		)
	}
	if !changed {
		return Association{}, false, nil
	}
	return Association{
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

func (m *Monitor) detectAssociatedPR(
	ctx context.Context,
	ws *workspace.Workspace,
) (int, bool, error) {
	if m.launchSpecs != nil && workspace.ProviderBacked(ws) {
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
func (m *Monitor) detectWorktreePR(ctx context.Context, ws *workspace.Workspace) (*db.MergeRequest, error) {
	currentBranch, err := worktreegit.BranchName(ctx, ws.WorktreePath)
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

	upstream, err := worktreegit.ReadUpstreamState(ctx, ws.WorktreePath, currentBranch)
	if err != nil {
		return nil, err
	}
	if upstream.HasTracking {
		if prNumber, ok := selectPRByUpstream(ws.Platform, ws.PlatformHost, candidates, upstream); ok {
			return matched(prNumber), nil
		}
	}

	headSHA, err := worktreegit.HeadSHA(ctx, ws.WorktreePath)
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

func (m *Monitor) listOpenPullCandidates(
	ctx context.Context, workspace *workspace.Workspace,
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

func (m *Monitor) openPullCandidate(
	ctx context.Context, ws *workspace.Workspace, repoID int64, number int,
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
	upstream worktreegit.UpstreamState,
) (int, bool) {
	if upstream.BranchName == "" {
		return 0, false
	}

	remoteRepo := platform.CloneRepoIdentity(provider, platformHost, upstream.RemoteURL)
	if strings.TrimSpace(upstream.RemoteURL) != "" && remoteRepo == "" {
		return 0, false
	}
	matches := make([]db.MergeRequest, 0, len(candidates))
	for i := range candidates {
		candidate := candidates[i]
		if candidate.HeadBranch != upstream.BranchName {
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
	upstream worktreegit.UpstreamState,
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
	upstream worktreegit.UpstreamState,
) bool {
	if !upstream.HasTracking {
		return true
	}
	remoteRepo := platform.CloneRepoIdentity(provider, platformHost, upstream.RemoteURL)
	candidateRepo := platform.CloneRepoIdentity(provider, platformHost, candidate.HeadRepoCloneURL)
	return remoteRepo == "" ||
		candidateRepo == "" ||
		candidateRepo == remoteRepo
}
