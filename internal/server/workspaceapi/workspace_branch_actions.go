package workspaceapi

import (
	"context"
	"errors"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/worktreegit"
)

type workspaceBranchActionInput struct {
	ID string `path:"id"`
}

type revealWorkspaceInput struct {
	ID string `path:"id"`
}

type workspaceBranchActionOutput = httpapi.BodyOutput[workspaceResponse]

var revealWorkspacePath = workspace.RevealWorktreePath

func (s *Handler) pushWorkspaceBranch(
	ctx context.Context,
	input *workspaceBranchActionInput,
) (*workspaceBranchActionOutput, error) {
	if s.workerBroker != nil {
		summary, err := s.getWorkspaceActionSummary(ctx, input.ID)
		if err != nil {
			return nil, err
		}
		if summary.ProjectID != "" {
			return nil, httpapi.BadRequest(httpapi.CodeUnsupportedCapability, "Local project workspaces cannot push from an execution worker", nil)
		}
		if _, err := s.workerBroker.Credential(ctx, summary.RepoOwner+"/"+summary.RepoName, "push"); err != nil {
			return nil, httpapi.Forbidden(err.Error(), nil)
		}
		if err := s.workspaces.ValidateExecutionIdentity(ctx, summary.ID, summary.WorktreePath); err != nil {
			return nil, httpapi.Validation("identity", err.Error())
		}
	}
	return s.runWorkspaceBranchAction(ctx, input.ID, s.workspaces.PushWorktreeBranch)
}

func (s *Handler) pullWorkspaceBranch(
	ctx context.Context,
	input *workspaceBranchActionInput,
) (*workspaceBranchActionOutput, error) {
	return s.runWorkspaceBranchAction(ctx, input.ID, s.workspaces.PullWorktreeBranch)
}

func (s *Handler) revealWorkspace(
	ctx context.Context,
	input *revealWorkspaceInput,
) (*struct{}, error) {
	summary, err := s.getWorkspaceActionSummary(ctx, input.ID)
	if err != nil {
		return nil, err
	}
	if s.executionWorker.Enabled {
		return nil, httpapi.BadRequest(httpapi.CodeUnsupportedCapability, "This worktree is on the devbox: "+summary.WorktreePath, nil)
	}
	if err := revealWorkspacePath(ctx, summary.WorktreePath); err != nil {
		if errors.Is(err, workspace.ErrRevealUnsupported) {
			return nil, httpapi.BadRequest(httpapi.CodeUnsupportedCapability, err.Error(), nil)
		}
		return nil, httpapi.Conflict(httpapi.CodeConflict, err.Error(), nil)
	}
	return nil, nil
}

func (s *Handler) runWorkspaceBranchAction(
	ctx context.Context,
	id string,
	action func(
		ctx context.Context,
		workspaceID, platformName, platformHost, owner, name, dir string,
	) error,
) (*workspaceBranchActionOutput, error) {
	summary, err := s.getWorkspaceActionSummary(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := action(
		ctx, summary.ID, summary.Platform, summary.PlatformHost,
		summary.RepoOwner, summary.RepoName,
		summary.WorktreePath,
	); err != nil {
		return nil, workspaceBranchActionProblem(err)
	}
	refreshed, err := s.workspaces.GetSummary(ctx, id)
	if err != nil {
		return nil, httpapi.Internal("get workspace summary: " + err.Error())
	}
	if refreshed == nil {
		return nil, httpapi.NotFound(httpapi.CodeWorkspaceNotFound, "workspace not found", nil)
	}
	resp := s.refreshWorkspaceResponse(ctx, refreshed)
	resp.PushState = s.workspaces.ExecutionPushState(ctx, refreshed)
	return &workspaceBranchActionOutput{Body: resp}, nil
}

func (s *Handler) getWorkspaceActionSummary(
	ctx context.Context,
	id string,
) (*db.WorkspaceSummary, error) {
	if s.workspaces == nil {
		return nil, httpapi.ServiceUnavailable("workspace manager not configured")
	}
	summary, err := s.workspaces.GetSummary(ctx, id)
	if err != nil {
		return nil, httpapi.Internal("get workspace summary: " + err.Error())
	}
	if summary == nil {
		return nil, httpapi.NotFound(httpapi.CodeWorkspaceNotFound, "workspace not found", nil)
	}
	return summary, nil
}

func workspaceBranchActionProblem(err error) error {
	switch {
	case errors.Is(err, gitclone.ErrCredentialUnavailable):
		return httpapi.GitCredentialUnavailable("", "", "")
	case errors.Is(err, workspace.ErrLaunchSpecRefreshRequired),
		errors.Is(err, workspace.ErrLaunchSpecSourceHidden):
		return workspaceLaunchSpecProblem(err)
	case errors.Is(err, workspace.ErrWorktreeDirty):
		return httpapi.Conflict(httpapi.CodeWorktreeDirty, err.Error(), nil)
	case errors.Is(err, workspace.ErrWorktreeDiverged):
		return httpapi.Conflict(httpapi.CodeBranchConflict, err.Error(), nil)
	case errors.Is(err, workspace.ErrWorktreeInSync):
		// Bulk pulls report an up-to-date branch as a no-op, not a failure.
		return httpapi.Conflict(httpapi.CodeConflict, err.Error(), map[string]any{"reason": "in_sync"})
	case errors.Is(err, worktreegit.ErrNoUpstream):
		return httpapi.Conflict(httpapi.CodeConflict, err.Error(), nil)
	default:
		return httpapi.Conflict(httpapi.CodeConflict, err.Error(), nil)
	}
}
