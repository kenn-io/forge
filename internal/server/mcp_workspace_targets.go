package server

import (
	"context"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/mcpapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/platform"
)

func (b mcpBackend) KataTargetsAvailable() bool {
	return b.server.workspaceAPI != nil && b.server.workspaceAPI.KataTargetsAvailable()
}

func (b mcpBackend) AddWorkspaceTarget(ctx context.Context, id string, in mcpserver.WorkspaceTargetRequest) (mcpserver.WorkspaceTarget, error) {
	request := workspaceapi.WorkspaceTargetInput{Type: in.Item.Type, Number: in.Item.Number, URL: in.URL}
	if in.Kata != nil {
		request.Type = "kata"
		request.Kata = &workspaceapi.WorkspaceKataTarget{DaemonID: in.Kata.DaemonID, ProjectUID: in.Kata.ProjectUID, IssueUID: in.Kata.IssueUID}
	} else {
		repo, err := b.resolveWorkspaceRepository(ctx, in.Item.Repository())
		if err != nil {
			return mcpserver.WorkspaceTarget{}, err
		}
		request.Repository = &platform.RepositoryIdentity{Provider: repo.Repo.Platform, PlatformHost: repo.Repo.PlatformHost, Key: repo.Repo.Key}
	}
	target, err := b.server.workspaceAPI.AddWorkspaceTargetService(ctx, id, request)
	if err != nil {
		return mcpserver.WorkspaceTarget{}, mcpapi.McpBackendMutationError(err)
	}
	return mcpWorkspaceTarget(target), nil
}

func (b mcpBackend) ListWorkspaceTargets(ctx context.Context, id string) (mcpserver.WorkspaceTargets, error) {
	result, err := b.server.workspaceAPI.ListWorkspaceTargetsService(ctx, id)
	if err != nil {
		return mcpserver.WorkspaceTargets{}, mcpapi.McpBackendError(err)
	}
	out := mcpserver.WorkspaceTargets{Targets: make([]mcpserver.WorkspaceTarget, 0, len(result.Targets)), KataAvailable: result.KataAvailable}
	for _, target := range result.Targets {
		out.Targets = append(out.Targets, mcpWorkspaceTarget(target))
	}
	return out, nil
}

func (b mcpBackend) RemoveWorkspaceTarget(ctx context.Context, id, kind string, targetID int64) error {
	return mcpapi.McpBackendMutationError(b.server.workspaceAPI.RemoveWorkspaceTargetService(ctx, id, kind, targetID))
}

func mcpWorkspaceTarget(target workspaceapi.WorkspaceTarget) mcpserver.WorkspaceTarget {
	out := mcpserver.WorkspaceTarget{ID: target.ID, Type: target.Type, Number: target.Number, URL: target.URL, Title: target.Title, State: target.State, Source: target.Source, Unavailable: target.Unavailable}
	if target.Repo != nil {
		repo := mcpapi.RepositoryIdentityFromResponse(*target.Repo)
		out.Repository = &repo
	}
	if target.Kata != nil {
		out.Kata = &mcpserver.WorkspaceKataTarget{DaemonID: target.Kata.DaemonID, ProjectUID: target.Kata.ProjectUID, IssueUID: target.Kata.IssueUID, Reference: target.Kata.Reference}
	}
	return out
}

func (b mcpBackend) LookupWorkspaces(ctx context.Context, query mcpserver.WorkspaceLookupQuery) (mcpserver.WorkspaceLookupResult, error) {
	var out mcpserver.WorkspaceLookupResult
	var rows []db.WorkspaceMatch
	var err error
	switch {
	case query.Item != nil:
		// resolveWorkspaceRepository observes hub descriptors on spokes. Keep
		// this read local and let the target read verify the hub identity.
		repo, resolveErr := b.resolveRepository(ctx, query.Item.Repository())
		if resolveErr != nil {
			return out, resolveErr
		}
		kind := db.WorkspaceItemTypeIssue
		if query.Item.Type == "pr" {
			kind = db.WorkspaceItemTypePullRequest
		}
		rows, err = b.server.workspaceAPI.WorkspacesForItemService(ctx, *repo, kind, query.Item.Number)
		if err != nil {
			return out, mcpapi.McpBackendError(err)
		}
		query.Item = new(mcpapi.ItemAtResolvedRoute(*query.Item, repo))
	case query.Repo != nil:
		repo, resolveErr := b.resolveRepository(ctx, *query.Repo)
		if resolveErr != nil {
			return out, resolveErr
		}
		rows, err = b.server.db.WorkspacesForBranch(ctx, repo.ID, query.Branch)
		query.Repo = new(mcpapi.RepositoryIdentityFromRepo(*repo))
	case query.Kata != nil:
		rows, err = b.server.db.WorkspacesForKata(ctx, query.Kata.DaemonID, query.Kata.IssueUID)
	default:
		return out, mcpserver.FieldError("source", "source is required")
	}
	if err != nil {
		return out, mcpapi.McpBackendError(httpapi.Internal("look up workspaces failed"))
	}
	out = mcpserver.NewWorkspaceLookupResult(query)
	for _, row := range rows {
		out.Matches = append(out.Matches, mcpserver.WorkspaceMatch{
			WorkspaceID: row.WorkspaceID, Status: row.Status, ExternalWorktree: row.ExternalWorktree,
			Roles: row.Roles, Unknowns: []string{},
		})
	}
	return out, nil
}
