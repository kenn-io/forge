package workspaceapi

import (
	"context"
	"time"

	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/forge/platform"
)

type CreatePullWorkspaceRequest struct {
	Provider           string
	PlatformHost       string
	RepoKey            platform.RepositoryKey
	Owner              string
	Name               string
	Number             int
	SuppressAutoAssign bool
}

type CreateIssueWorkspaceRequest struct {
	Provider               string
	PlatformHost           string
	RepoKey                platform.RepositoryKey
	Owner                  string
	Name                   string
	Number                 int
	GitHeadRef             *string
	ReuseExistingBranch    bool
	ReuseExistingDirectory bool
	SuppressAutoAssign     bool
}

type CreateAdHocWorkspaceRequest struct {
	SourceRevision      string
	Provider            string
	PlatformHost        string
	RepoKey             platform.RepositoryKey
	Owner               string
	Name                string
	Branch              *string
	ReuseExistingBranch bool
}

// ProviderWorkspaceItemRequest names a workspace's source item for hub-owned
// automation. Its JSON form flattens the key; see platform.MarshalKeyedJSON.
type ProviderWorkspaceItemRequest struct {
	Repository providerplane.RepositoryRoute `json:"repository"`
	RepoKey    platform.RepositoryKey        `json:"-" repokey:"platform_repo_id,bitbucket_repository_uuid,tangled_repository_did"`
	ItemType   string                        `json:"item_type"`
	ItemNumber int                           `json:"item_number"`
}

func (r ProviderWorkspaceItemRequest) MarshalJSON() ([]byte, error) {
	type plain ProviderWorkspaceItemRequest
	return platform.MarshalKeyedJSON(plain(r))
}

func (r *ProviderWorkspaceItemRequest) UnmarshalJSON(data []byte) error {
	type plain ProviderWorkspaceItemRequest
	return platform.UnmarshalKeyedJSON(data, (*plain)(r))
}

type ProviderWorkspaceAutomation interface {
	AutoAssignWorkspaceItem(context.Context, ProviderWorkspaceItemRequest) error
}

type MergeRequestWorktreeFacts struct {
	Number           int
	URL              string
	State            string
	Title            string
	IsDraft          bool
	HeadBranch       string
	HeadRepoCloneURL string
	ExpectedHeadSHA  string
}

type MergeRequestWorktreeSource interface {
	ResolveMergeRequestWorktreeFacts(
		context.Context, providerplane.RepositoryRoute, int,
	) (MergeRequestWorktreeFacts, error)
}

type WorkspaceResult struct {
	Workspace WorkspaceResponse
	// record is the stored workspace Workspace was built from.
	record *workspace.Workspace
}

type WorkspaceRuntimeResult struct {
	LaunchTargets []localruntime.LaunchTarget
	Sessions      []localruntime.SessionInfo
}

type AgentSessionResult struct {
	Agent             string
	SessionID         string
	RuntimeSessionKey string
	TargetKey         string
	State             agentactivity.State
	UpdatedAt         time.Time
	InitialMessage    *InitialMessageResult
}

type InitialMessageRequest struct {
	WorkspaceID       string
	RuntimeSessionKey string
	TargetKey         string
	Message           string
	// FromAgent marks a message an agent sends through a Forge tool rather
	// than a person.
	FromAgent bool
}

type InitialMessageResult struct {
	TargetKey    string
	State        string
	MessageBytes int
	ReservedAt   time.Time
	DeliveredAt  *time.Time
}

type AgentMessageResult struct {
	TargetKey    string
	MessageBytes int
	SubmittedAt  time.Time
}

func (s *Handler) resolveWorkspaceLaunchSpec(
	ctx context.Context,
	route providerplane.RepositoryRoute,
	repoKey platform.RepositoryKey,
	itemType string,
	itemNumber int,
	gitHeadRef string,
	issueBranchSlug bool,
) (db.WorkspaceLaunchSpec, error) {
	if s.launchSpecResolver == nil {
		return db.WorkspaceLaunchSpec{}, providerplane.ErrHubUnavailable
	}
	return s.launchSpecResolver.ResolveWorkspaceLaunchSpec(
		ctx,
		providerplane.WorkspaceLaunchRequest{
			Repository: route, ItemType: itemType, ItemNumber: itemNumber,
			RepoKey:     repoKey,
			ForCreation: true,
			GitHeadRef:  gitHeadRef, IssueBranchSlug: issueBranchSlug,
		},
	)
}

// RefreshProviderWorkspaceFacts updates hub-owned provider state for
// a spoke's manual workspace refresh. It never writes spoke-local workspace
// state; the spoke persists the returned launch specification separately.
func (s *Handler) RefreshProviderWorkspaceFacts(
	ctx context.Context, request providerplane.WorkspaceLaunchRequest,
) error {
	if s.syncer == nil {
		return httpapi.ServiceUnavailable("syncer not configured")
	}
	route, err := providerplane.CanonicalRepositoryRoute(request.Repository)
	if err != nil {
		return httpapi.BadRequest(httpapi.CodeValidationError, err.Error(), nil)
	}
	var repo *db.ActiveRepo
	if !request.RepoKey.IsZero() {
		entry, lookupErr := s.db.GetRepositoryByProviderID(ctx, platform.RepositoryIdentity{
			Provider: route.Provider, PlatformHost: route.PlatformHost, Key: request.RepoKey,
		})
		if lookupErr != nil {
			return providerRouteLookupError(lookupErr)
		}
		if entry != nil {
			if repo, err = entry.ActiveRepo(); err != nil {
				return httpapi.Internal("resolve repository failed")
			}
		}
	} else {
		repo, err = s.lookupRepoByProviderRoute(
			ctx, route.Provider, route.PlatformHost, route.Owner, route.Name,
		)
		if err != nil {
			return providerRouteLookupError(err)
		}
	}
	if repo == nil {
		return httpapi.NotFound(httpapi.CodeRepoNotFound, "repo not found", nil)
	}
	kind := repoProviderKind(repo.Repo)
	host := repoProviderHost(repo.Repo)
	if request.ItemType == db.WorkspaceItemTypeIssue {
		return s.refreshWorkspaceIssue(
			ctx, repo.ID, kind, host, repo.Owner, repo.Name, request.ItemNumber,
		)
	}
	if request.ItemType == db.WorkspaceItemTypePullRequest {
		return s.refreshWorkspacePullRequest(
			ctx, repo.ID, kind, host, repo.Owner, repo.Name, request.ItemNumber,
		)
	}
	return nil
}
