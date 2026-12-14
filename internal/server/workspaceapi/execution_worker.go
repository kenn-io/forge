package workspaceapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/devbox"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/platform"
)

// WorkspaceContextExpiredReason identifies reads the controller can renew and retry.
const WorkspaceContextExpiredReason = "workspace_context_expired"

type WorkerCreateRequest struct {
	SourceRevision      string                       `json:"source_revision,omitempty" pattern:"^([0-9a-f]{40})?$"`
	Repository          db.WorkspaceLaunchRepository `json:"repository"`
	Branch              string                       `json:"branch"`
	ReuseExistingBranch bool                         `json:"reuse_existing_branch"`
	LaunchSpec          *db.WorkspaceLaunchSpec      `json:"launch_spec,omitempty"`
}

func (s *Handler) RegisterWorker(api huma.API) {
	huma.Register(api, huma.Operation{OperationID: "get-worker-workspace-source", Method: http.MethodGet, Path: "/worker/workspaces/{id}/source", Tags: []string{"Devboxes"}, Summary: "Read the requested and checked-out commit"}, s.workerWorkspaceSource)
	huma.Register(api, huma.Operation{
		OperationID: "create-worker-workspace", Method: http.MethodPost, Path: "/worker/workspaces",
		DefaultStatus: http.StatusAccepted, Tags: []string{"Devboxes"}, Summary: "Create a worker workspace from controller context",
	}, s.createWorkerWorkspace)
	huma.Register(api, huma.Operation{
		OperationID: "refresh-worker-context", Method: http.MethodPut, Path: "/worker/workspaces/{id}/context",
		Tags: []string{"Devboxes"}, Summary: "Refresh controller-supplied workspace context",
	}, s.refreshWorkerContext)
	huma.Register(api, huma.Operation{
		OperationID: "update-worker-workspace-target", Method: http.MethodPut, Path: "/worker/workspaces/{id}/targets",
		Tags: []string{"Devboxes"}, Summary: "Save a workspace target verified by the controller",
	}, s.updateWorkerWorkspaceTarget)
}

func (s *Handler) admitWorkerRepository(ctx context.Context, repository db.WorkspaceLaunchRepository) (*devbox.Credential, error) {
	if s.workerBroker == nil || repository.Provider != "github" || repository.PlatformHost != "github.com" {
		return nil, httpapi.Validation("repository", "execution worker requires an admitted github.com repository")
	}
	credential, err := s.workerBroker.Credential(ctx, repository.Owner+"/"+repository.Name, "git")
	if err != nil {
		return nil, httpapi.Forbidden(err.Error(), nil)
	}
	if credential.GitHubUserID != s.executionWorker.GitHubUserID ||
		(!repository.Key.IsZero() && repository.Key != platform.RepositoryIDKey(credential.RepositoryID)) {
		return nil, httpapi.Validation("repository", "broker identity differs from the worker or supplied repository")
	}
	cloneURL := "https://github.com/" + repository.Owner + "/" + repository.Name + ".git"
	if repository.CloneURL != "" && repository.CloneURL != cloneURL {
		return nil, httpapi.Validation("repository.clone_url", "clone URL must match the admitted GitHub repository")
	}
	entry, err := s.db.ObserveRepository(ctx, db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(credential.RepositoryID),
		Owner: repository.Owner, Name: repository.Name,
	})
	if err != nil {
		return nil, httpapi.Internal("record admitted repository: " + err.Error())
	}
	if err := s.db.UpdateRepoProviderObservation(ctx, entry.Repository.ID, db.RepoProviderMetadata{
		CloneURL: cloneURL, WebURL: strings.TrimSuffix(cloneURL, ".git"),
		DefaultBranch: credential.DefaultBranch,
	}, nil, nil); err != nil {
		return nil, httpapi.Internal("record admitted repository metadata: " + err.Error())
	}
	return credential, nil
}

func checkServiceLaunchSpec(credential *devbox.Credential, spec *db.WorkspaceLaunchSpec) error {
	if credential == nil || !credential.Service || spec == nil || spec.ItemType != db.WorkspaceItemTypePullRequest {
		return nil
	}
	if spec.Pull == nil || spec.Pull.HeadRepoKind != "same_repo" {
		return httpapi.Forbidden("service accounts cannot open workspaces for cross-repository pull requests", nil)
	}
	return nil
}

func (s *Handler) createWorkerWorkspace(ctx context.Context, input *struct{ Body WorkerCreateRequest }) (*createWorkspaceOutput, error) {
	request := input.Body
	if request.SourceRevision != "" && (request.LaunchSpec != nil || request.ReuseExistingBranch || !db.ValidSourceRevision(request.SourceRevision)) {
		return nil, httpapi.Validation("source_revision", "requires a full commit ID and a new repository-only workspace")
	}
	if request.LaunchSpec != nil {
		if request.Repository != request.LaunchSpec.Repository {
			return nil, httpapi.Validation("launch_spec", "launch context must match the requested repository")
		}
		if err := request.LaunchSpec.RequireVisible(s.now().UTC()); err != nil {
			return nil, workspaceLaunchSpecProblem(err)
		}
	}
	credential, err := s.admitWorkerRepository(ctx, request.Repository)
	if err != nil {
		return nil, err
	}
	if err := checkServiceLaunchSpec(credential, request.LaunchSpec); err != nil {
		return nil, err
	}
	if request.LaunchSpec == nil {
		if strings.TrimSpace(request.Branch) == "" {
			return nil, httpapi.Validation("branch", "repository-only creation requires an explicit branch")
		}
		result, err := s.CreateAdHocWorkspaceService(ctx, CreateAdHocWorkspaceRequest{
			Provider: request.Repository.Provider, PlatformHost: request.Repository.PlatformHost,
			RepoKey: request.Repository.Key,
			Owner:   request.Repository.Owner, Name: request.Repository.Name,
			Branch: &request.Branch, ReuseExistingBranch: request.ReuseExistingBranch, SourceRevision: request.SourceRevision,
		})
		if err != nil {
			return nil, err
		}
		return &createWorkspaceOutput{Status: http.StatusAccepted, Body: result.Workspace}, nil
	}
	var ws *workspace.Workspace
	if request.LaunchSpec.ItemType == db.WorkspaceItemTypePullRequest {
		if request.LaunchSpec.Pull == nil || request.LaunchSpec.Pull.BaseBranch == "" {
			return nil, httpapi.Validation("launch_spec.pull", "worker context requires the pull request base branch")
		}
		ws, err = s.workspaces.CreateFromLaunchSpec(ctx, *request.LaunchSpec)
	} else {
		ws, err = s.workspaces.CreateIssueFromLaunchSpec(ctx, *request.LaunchSpec, workspace.CreateIssueOptions{ReuseExistingBranch: request.ReuseExistingBranch})
	}
	if errors.Is(err, workspace.ErrWorkspaceDuplicate) {
		ws, err = s.workspaces.GetByLaunchSpecIdentity(ctx, *request.LaunchSpec)
	}
	if err != nil {
		return nil, workspaceLaunchSpecProblem(err)
	}
	if ws == nil {
		return nil, httpapi.Internal("workspace missing after creation")
	}
	if ws.Status == "creating" {
		s.runWorkspaceSetup(ws)
	}
	result, err := s.GetWorkspaceService(ctx, ws.ID)
	if err != nil {
		return nil, err
	}
	return &createWorkspaceOutput{Status: http.StatusAccepted, Body: result.Workspace}, nil
}

func (s *Handler) refreshWorkerContext(ctx context.Context, input *struct {
	ID   string `path:"id"`
	Body db.WorkspaceLaunchSpec
},
) (*struct{}, error) {
	if err := input.Body.RequireVisible(s.now().UTC()); err != nil {
		return nil, workspaceLaunchSpecProblem(err)
	}
	credential, err := s.admitWorkerRepository(ctx, input.Body.Repository)
	if err != nil {
		return nil, err
	}
	if err := checkServiceLaunchSpec(credential, &input.Body); err != nil {
		return nil, err
	}
	if _, err := s.db.PutRefreshedWorkspaceLaunchSpec(ctx, input.ID, input.Body); err != nil {
		return nil, workspaceLaunchSpecProblem(err)
	}
	return &struct{}{}, nil
}

func (s *Handler) workerWorkspaceSource(ctx context.Context, input *struct {
	ID string `path:"id"`
},
) (*struct{ Body workspace.SourceState }, error) {
	state, err := s.workspaces.SourceState(ctx, input.ID)
	if err != nil {
		return nil, httpapi.Validation("workspace", err.Error())
	}
	return &struct{ Body workspace.SourceState }{Body: state}, nil
}
