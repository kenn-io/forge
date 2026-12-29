package server

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/providerapi"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/platform"
)

func (s *Server) registerProviderStateHandoffAPI(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "federation-import-review-draft",
		Method:      http.MethodPost,
		Path:        "/federation/provider-state/review-drafts/import",
		Summary:     "Import one review draft while preparing a Forge spoke",
		Tags:        []string{"Fleet"},
	}, s.providerapi.FederationImportReviewDraft)
	if s.bootCfgSnapshot.WorkspacesDisabled {
		return
	}
	huma.Register(api, huma.Operation{
		OperationID: "federation-resolve-workspace-launch-spec",
		Method:      http.MethodPost,
		Path:        "/federation/provider/workspace-launch-spec",
		Summary:     "Resolve current provider facts for a workspace launch",
		Tags:        []string{"Fleet"},
	}, s.federationResolveWorkspaceLaunchSpec)
	huma.Register(api, huma.Operation{
		OperationID: "federation-refresh-workspace-launch-spec",
		Method:      http.MethodPost,
		Path:        "/federation/provider/workspace-launch-spec/refresh",
		Summary:     "Refresh provider facts for a Forge spoke workspace",
		Tags:        []string{"Fleet"},
	}, s.federationRefreshWorkspaceLaunchSpec)
}

func (s *Server) federationResolveWorkspaceLaunchSpec(
	ctx context.Context,
	input *providerapi.FederationResolveWorkspaceLaunchSpecInput,
) (*providerapi.FederationResolveWorkspaceLaunchSpecOutput, error) {
	spec, err := s.ResolveWorkspaceLaunchSpec(ctx, input.Body)
	if err != nil {
		return nil, err
	}
	if err := providerplane.ValidateFederationWorkspaceLaunchSpecResponse(input.Body, spec); err != nil {
		return nil, httpapi.Conflict(httpapi.CodeConflict, err.Error(), map[string]any{
			"reason": "launchSpecUnavailable",
		})
	}
	return &providerapi.FederationResolveWorkspaceLaunchSpecOutput{Body: spec}, nil
}

func (s *Server) federationRefreshWorkspaceLaunchSpec(
	ctx context.Context, input *providerapi.FederationRefreshWorkspaceLaunchSpecInput,
) (*providerapi.FederationResolveWorkspaceLaunchSpecOutput, error) {
	// The refresh only re-reads one item from the provider into the hub's
	// cache, and a failed refresh leaves the spoke's workspace unchanged, so
	// shutdown need not wait for a slow provider.
	ctx, release := httpapi.StreamContext(ctx, s.streamCtx)
	defer release()
	err := s.workspaceAPI.RefreshProviderWorkspaceFacts(ctx, input.Body)
	var out *providerapi.FederationResolveWorkspaceLaunchSpecOutput
	if err == nil {
		out, err = s.federationResolveWorkspaceLaunchSpec(
			ctx, &providerapi.FederationResolveWorkspaceLaunchSpecInput{Body: input.Body},
		)
	}
	if err != nil && s.streamCtx.Err() != nil {
		return nil, serverStoppingProblem()
	}
	return out, err
}

// ResolveWorkspaceLaunchSpec resolves provider facts from the hub's
// authoritative store. It also implements providerplane's local resolver for
// hub-owned workspace lifecycle operations.
func (s *Server) ResolveWorkspaceLaunchSpec(
	ctx context.Context, request providerplane.WorkspaceLaunchRequest,
) (db.WorkspaceLaunchSpec, error) {
	route, err := providerplane.CanonicalRepositoryRoute(request.Repository)
	if err != nil {
		return db.WorkspaceLaunchSpec{}, httpapi.BadRequest(
			httpapi.CodeValidationError, err.Error(), nil,
		)
	}
	request.Repository = route
	var repo *db.ActiveRepo
	if request.ForCreation {
		repo, err = s.repoResolver.LookupSelection(
			ctx, route.Provider, route.PlatformHost, route.Owner, route.Name, request.RepoKey,
		)
		if err != nil {
			return db.WorkspaceLaunchSpec{}, httpapi.ProviderRouteLookupError(err)
		}
	} else if !request.RepoKey.IsZero() {
		entry, lookupErr := s.db.GetRepositoryByProviderID(ctx, platform.RepositoryIdentity{
			Provider: route.Provider, PlatformHost: route.PlatformHost, Key: request.RepoKey,
		})
		if lookupErr != nil {
			return db.WorkspaceLaunchSpec{}, httpapi.ProviderRouteLookupError(lookupErr)
		}
		if entry != nil {
			if repo, err = entry.ActiveRepo(); err != nil {
				return db.WorkspaceLaunchSpec{}, httpapi.Internal("resolve repository failed")
			}
		}
	} else {
		repo, err = s.repoResolver.LookupRoute(
			ctx, route.Provider, route.PlatformHost, route.Owner, route.Name,
		)
		if err != nil {
			return db.WorkspaceLaunchSpec{}, httpapi.ProviderRouteLookupError(err)
		}
	}
	if repo == nil || strings.TrimSpace(repo.CloneURL) == "" ||
		strings.TrimSpace(repo.DefaultBranch) == "" {
		return db.WorkspaceLaunchSpec{}, httpapi.NotFound(
			httpapi.CodeRepoNotFound,
			"repository does not have complete provider launch metadata", nil,
		)
	}
	issuedAt := s.now().UTC()
	spec := db.WorkspaceLaunchSpec{
		Version: db.WorkspaceLaunchSpecVersion,
		Repository: db.WorkspaceLaunchRepository{
			Provider: repo.Platform, PlatformHost: repo.PlatformHost,
			Key:   repo.Key,
			Owner: repo.Owner, Name: repo.Name,
			CloneURL: repo.CloneURL, DefaultBranch: repo.DefaultBranch,
		},
		ItemType: request.ItemType, ItemNumber: request.ItemNumber,
		ItemKey: request.ItemKey, GitHeadRef: strings.TrimSpace(request.GitHeadRef),
		IssuedAt:           issuedAt,
		SourceVisibleUntil: issuedAt.Add(db.WorkspaceLaunchSpecVisibilityLease),
	}
	if spec.ItemKey == "" {
		spec.ItemKey = strconv.Itoa(spec.ItemNumber)
	}
	switch spec.ItemType {
	case db.WorkspaceItemTypePullRequest:
		pull, readErr := s.db.GetMergeRequestByRepoIDAndNumber(ctx, repo.ID, spec.ItemNumber)
		if readErr != nil {
			return db.WorkspaceLaunchSpec{}, httpapi.Internal("read pull request launch facts: " + readErr.Error())
		}
		if pull == nil {
			return db.WorkspaceLaunchSpec{}, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found", nil)
		}
		visible, readErr := s.db.GetVisibleMergeRequestByRepoIDAndNumber(ctx, repo.ID, spec.ItemNumber)
		if readErr != nil {
			return db.WorkspaceLaunchSpec{}, httpapi.Internal("read pull request visibility: " + readErr.Error())
		}
		spec.SourceVisible = visible != nil
		spec.SourceTitle = pull.Title
		spec.SourceURL = pull.URL
		if spec.GitHeadRef == "" {
			spec.GitHeadRef = pull.HeadBranch
		}
		headRepo := platform.HeadRepo(
			repo.Platform, repo.PlatformHost, repo.Owner, repo.Name,
			pull.HeadRepoCloneURL,
		)
		launchPull := &db.WorkspaceLaunchPull{
			HeadBranch: pull.HeadBranch, SnapshotRevision: pull.SnapshotRevision,
			BaseBranch: pull.BaseBranch,
			BaseOID:    pull.PlatformBaseSHA, HeadOID: pull.PlatformHeadSHA,
		}
		switch {
		case headRepo == nil:
			launchPull.HeadRepoKind = "same_repo"
		case *headRepo == "":
			launchPull.HeadRepoKind = "unknown"
		default:
			launchPull.HeadRepoKind = "fork"
			launchPull.HeadRepoCloneURL = *headRepo
		}
		spec.Pull = launchPull
	case db.WorkspaceItemTypeIssue:
		issue, readErr := s.db.GetIssueByRepoIDAndNumber(ctx, repo.ID, spec.ItemNumber)
		if readErr != nil {
			return db.WorkspaceLaunchSpec{}, httpapi.Internal("read issue launch facts: " + readErr.Error())
		}
		if issue == nil {
			return db.WorkspaceLaunchSpec{}, httpapi.NotFound(httpapi.CodeIssueNotFound, "issue not found", nil)
		}
		visible, readErr := s.db.GetVisibleIssueByRepoIDAndNumber(ctx, repo.ID, spec.ItemNumber)
		if readErr != nil {
			return db.WorkspaceLaunchSpec{}, httpapi.Internal("read issue visibility: " + readErr.Error())
		}
		spec.SourceVisible = visible != nil
		spec.SourceTitle = issue.Title
		spec.SourceURL = issue.URL
		if spec.GitHeadRef == "" {
			spec.GitHeadRef = workspace.IssueWorkspaceBranch(
				spec.ItemNumber, issue.Title, request.IssueBranchSlug,
			)
		}
	default:
		return db.WorkspaceLaunchSpec{}, httpapi.Validation("body.item_type", "item type must be pull_request or issue")
	}
	if err := providerplane.ValidateWorkspaceLaunchSpecResponse(request, spec); err != nil {
		return db.WorkspaceLaunchSpec{}, httpapi.Conflict(httpapi.CodeConflict, err.Error(), map[string]any{
			"reason": "launchSpecUnavailable",
		})
	}
	return spec, nil
}

// RefreshWorkspaceLaunchSpec renews visibility while preserving the durable
// workspace identity chosen at creation time.
func (s *Server) RefreshWorkspaceLaunchSpec(
	ctx context.Context, current db.WorkspaceLaunchSpec,
) (db.WorkspaceLaunchSpec, error) {
	refreshed, err := s.ResolveWorkspaceLaunchSpec(ctx, providerplane.WorkspaceLaunchRequest{
		Repository: providerplane.RepositoryRoute{
			Provider:     current.Repository.Provider,
			PlatformHost: current.Repository.PlatformHost,
			Owner:        current.Repository.Owner,
			Name:         current.Repository.Name,
		},
		RepoKey:  current.Repository.Key,
		ItemType: current.ItemType, ItemNumber: current.ItemNumber,
		ItemKey: current.ItemKey, GitHeadRef: current.GitHeadRef,
	})
	if err != nil {
		return db.WorkspaceLaunchSpec{}, err
	}
	if !current.Repository.Key.IsZero() &&
		refreshed.Repository.Key != current.Repository.Key {
		return db.WorkspaceLaunchSpec{}, httpapi.Conflict(
			httpapi.CodeConflict,
			"workspace repository identity changed while refreshing launch facts",
			map[string]any{"reason": "launchSpecRepositoryChanged"},
		)
	}
	return refreshed, nil
}
