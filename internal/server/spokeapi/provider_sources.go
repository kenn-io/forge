package spokeapi

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"uuid"

	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/fleet"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/issueapi"
	"go.kenn.io/forge/internal/server/itemapi"
	"go.kenn.io/forge/internal/server/pullapi"
	"go.kenn.io/forge/internal/server/worklistapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/platform"
)

type HubProviderSource struct {
	Client  providerplane.Client
	Db      *db.DB
	Clones  *gitclone.Manager
	Enabled func() bool
}

func (s *HubProviderSource) ResolveWorkspaceLaunchSpec(
	ctx context.Context, request providerplane.WorkspaceLaunchRequest,
) (db.WorkspaceLaunchSpec, error) {
	return s.resolveWorkspaceLaunchSpec(
		ctx, request, false,
		federationauth.ScopeProviderRead,
	)
}

func (s *HubProviderSource) resolveWorkspaceLaunchSpec(
	ctx context.Context, request providerplane.WorkspaceLaunchRequest,
	refresh bool, scope federationauth.Scope,
) (db.WorkspaceLaunchSpec, error) {
	canonicalRoute, err := providerplane.CanonicalRepositoryRoute(request.Repository)
	if err != nil {
		return db.WorkspaceLaunchSpec{}, httpapi.BadRequest(
			httpapi.CodeValidationError, err.Error(), nil,
		)
	}
	request.Repository = canonicalRoute
	body := providerLaunchRequestBody(request)
	var httpRequest *http.Request
	if refresh {
		httpRequest, err = generated.NewFederationRefreshWorkspaceLaunchSpecRequest(ctx, "/api/v1", &generated.FederationRefreshWorkspaceLaunchSpecRequestOptions{Body: body})
	} else {
		httpRequest, err = generated.NewFederationResolveWorkspaceLaunchSpecRequest(ctx, "/api/v1", &generated.FederationResolveWorkspaceLaunchSpecRequestOptions{Body: body})
	}
	if err != nil {
		return db.WorkspaceLaunchSpec{}, err
	}
	var spec db.WorkspaceLaunchSpec
	if err := s.exchange(ctx, scope, httpRequest, &spec); err != nil {
		return db.WorkspaceLaunchSpec{}, err
	}
	if err := providerplane.ValidateFederationWorkspaceLaunchSpecResponse(request, spec); err != nil {
		return db.WorkspaceLaunchSpec{}, InvalidHubDescriptor(err)
	}
	credentialRoute, err := requireWorkspaceLaunchSpecCredentials(ctx, s.Clones, spec)
	if err != nil {
		if errors.Is(err, gitclone.ErrCredentialUnavailable) {
			return db.WorkspaceLaunchSpec{}, httpapi.GitCredentialUnavailable(
				credentialRoute.Provider, credentialRoute.PlatformHost,
				credentialRoute.Owner+"/"+credentialRoute.Name,
			)
		}
		return db.WorkspaceLaunchSpec{}, err
	}
	if err := s.observeWorkspaceLaunchSpec(ctx, spec); err != nil {
		return db.WorkspaceLaunchSpec{}, err
	}
	return spec, nil
}

func requireWorkspaceLaunchSpecCredentials(
	ctx context.Context,
	clones *gitclone.Manager,
	spec db.WorkspaceLaunchSpec,
) (providerplane.RepositoryRoute, error) {
	base := providerplane.RepositoryRoute{
		Provider: spec.Repository.Provider, PlatformHost: spec.Repository.PlatformHost,
		Owner: spec.Repository.Owner, Name: spec.Repository.Name,
	}
	if clones == nil {
		return base, gitclone.ErrCredentialUnavailable
	}
	if err := clones.RequireCredentialRoute(
		ctx, base.Provider, base.PlatformHost, base.Owner, base.Name,
	); err != nil {
		return base, err
	}
	if spec.Pull == nil || spec.Pull.HeadRepoKind != "fork" {
		return providerplane.RepositoryRoute{}, nil
	}
	fork, err := providerplane.FederationRemoteRepositoryRoute(
		spec.Repository.Provider, spec.Repository.PlatformHost,
		spec.Pull.HeadRepoCloneURL,
	)
	if err != nil {
		return fork, err
	}
	if err := clones.RequireCredentialRoute(
		ctx, fork.Provider, fork.PlatformHost, fork.Owner, fork.Name,
	); err != nil {
		return fork, err
	}
	return providerplane.RepositoryRoute{}, nil
}

func (s *HubProviderSource) observeWorkspaceLaunchSpec(
	ctx context.Context, spec db.WorkspaceLaunchSpec,
) error {
	if s.Db == nil {
		return httpapi.Internal("repository catalog is unavailable")
	}
	entry, err := s.Db.ObserveRepository(ctx, db.RepoIdentity{
		Platform: spec.Repository.Provider, PlatformHost: spec.Repository.PlatformHost,
		Key:   spec.Repository.Key,
		Owner: spec.Repository.Owner, Name: spec.Repository.Name,
		RepoPath: spec.Repository.Owner + "/" + spec.Repository.Name,
	})
	if err != nil {
		return localCatalogWriteFailed(err)
	}
	if err := s.Db.UpdateRepoProviderObservation(
		ctx, entry.Repository.ID,
		db.RepoProviderMetadata{
			CloneURL:      spec.Repository.CloneURL,
			DefaultBranch: spec.Repository.DefaultBranch,
		}, nil, nil,
	); err != nil {
		return localCatalogWriteFailed(err)
	}
	return nil
}

func (s *HubProviderSource) RefreshWorkspaceLaunchSpec(
	ctx context.Context, current db.WorkspaceLaunchSpec,
) (db.WorkspaceLaunchSpec, error) {
	refreshed, err := s.resolveWorkspaceLaunchSpec(
		ctx, providerplane.WorkspaceLaunchRequest{
			Repository: providerplane.RepositoryRoute{
				Provider:     current.Repository.Provider,
				PlatformHost: current.Repository.PlatformHost,
				Owner:        current.Repository.Owner,
				Name:         current.Repository.Name,
			},
			RepoKey:  current.Repository.Key,
			ItemType: current.ItemType, ItemNumber: current.ItemNumber,
			ItemKey: current.ItemKey, GitHeadRef: current.GitHeadRef,
		}, true,
		federationauth.ScopeProviderWrite)
	if err != nil {
		return db.WorkspaceLaunchSpec{}, err
	}
	if refreshed.Repository.Key != current.Repository.Key ||
		refreshed.GitHeadRef != current.GitHeadRef {
		return db.WorkspaceLaunchSpec{}, InvalidHubDescriptor(
			errors.New("refreshed workspace launch specification changed durable identity"),
		)
	}
	return refreshed, nil
}

func (s *HubProviderSource) ListOpenPullCandidates(
	ctx context.Context, local workspace.Workspace,
) ([]db.MergeRequest, error) {
	rows, err := s.ListPulls(ctx, pullapi.ListQuery{
		Repo: fmt.Sprintf(
			"%s|%s/%s/%s",
			workspaceProviderName(local), local.PlatformHost, local.RepoOwner, local.RepoName,
		),
		State: string(db.MergeRequestStateOpen), Limit: 1000,
	})
	if err != nil {
		return nil, err
	}
	candidates := make([]db.MergeRequest, 0, len(rows))
	for _, row := range rows {
		if !pullCandidateMatchesWorkspace(row, local) {
			continue
		}
		candidates = append(candidates, row.MergeRequest)
	}
	return candidates, nil
}

func (s *HubProviderSource) GetOpenPullCandidate(
	ctx context.Context, local workspace.Workspace, number int,
) (*db.MergeRequest, error) {
	// The hub's listMergeRequests treats zero-padded numeric searches as exact number matches.
	rows, err := s.ListPulls(ctx, pullapi.ListQuery{
		Repo:  fmt.Sprintf("%s|%s/%s/%s", workspaceProviderName(local), local.PlatformHost, local.RepoOwner, local.RepoName),
		State: string(db.MergeRequestStateOpen), Text: "0" + strconv.Itoa(number),
	})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.Number == number && pullCandidateMatchesWorkspace(row, local) {
			return &row.MergeRequest, nil
		}
	}
	return nil, nil
}

func pullCandidateMatchesWorkspace(row pullapi.MergeRequestResponse, local workspace.Workspace) bool {
	return strings.EqualFold(row.Repo.Provider, workspaceProviderName(local)) &&
		strings.EqualFold(row.PlatformHost, local.PlatformHost) &&
		strings.EqualFold(row.RepoOwner, local.RepoOwner) &&
		strings.EqualFold(row.RepoName, local.RepoName)
}

func workspaceProviderName(local workspace.Workspace) string {
	provider := strings.TrimSpace(local.Platform)
	if provider == "" {
		return "github"
	}
	return provider
}

func (s *HubProviderSource) GetRepositoryDescriptor(
	ctx context.Context, route providerplane.RepositoryRoute,
) (providerplane.RepositoryDescriptor, error) {
	return s.getRepositoryDescriptor(ctx, route, platform.RepositoryKey{})
}

func (s *HubProviderSource) getRepositoryDescriptor(
	ctx context.Context, route providerplane.RepositoryRoute, repoKey platform.RepositoryKey,
) (providerplane.RepositoryDescriptor, error) {
	route, err := providerplane.CanonicalRepositoryRoute(route)
	if err != nil {
		return providerplane.RepositoryDescriptor{}, httpapi.BadRequest(
			httpapi.CodeValidationError, err.Error(), nil,
		)
	}
	var descriptor providerplane.RepositoryDescriptor
	httpRequest, err := generated.NewFederationGetRepositoryDescriptorRequest(ctx, "/api/v1", &generated.FederationGetRepositoryDescriptorRequestOptions{Body: &generated.RepositoryDescriptorRequest{Provider: route.Provider, PlatformHost: route.PlatformHost, Owner: optionalProviderQuery(route.Owner), Name: optionalProviderQuery(route.Name), PlatformRepoID: optionalProviderQuery(wireRepoID(repoKey)), BitbucketRepositoryUUID: wireRepoUUID(repoKey), TangledRepositoryDid: wireRepoDID(repoKey)}})
	if err != nil {
		return providerplane.RepositoryDescriptor{}, err
	}
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &descriptor); err != nil {
		return providerplane.RepositoryDescriptor{}, err
	}
	if repoKey.IsZero() {
		err = descriptor.ValidateRoute(route)
	} else if err = descriptor.Validate(); err == nil && descriptor.Identity() != (platform.RepositoryIdentity{
		Provider: route.Provider, PlatformHost: route.PlatformHost, Key: repoKey,
	}).Canonical() {
		err = errors.New("repository descriptor does not match selected repository")
	}
	if err != nil {
		return providerplane.RepositoryDescriptor{}, InvalidHubDescriptor(err)
	}
	if err := s.ObserveRepositoryDescriptor(ctx, descriptor); err != nil {
		return providerplane.RepositoryDescriptor{}, err
	}
	return descriptor, nil
}

func (s *HubProviderSource) ResolveRepositoryRoute(
	ctx context.Context, route providerplane.RepositoryRoute, repoKey platform.RepositoryKey,
) (*db.Repo, error) {
	descriptor, err := s.getRepositoryDescriptor(ctx, route, repoKey)
	if err != nil {
		return nil, err
	}
	entry, err := s.Db.GetRepositoryByProviderID(ctx, descriptor.Identity())
	if err != nil {
		return nil, httpapi.Internal("read reconciled repository identity failed")
	}
	if entry == nil {
		return nil, httpapi.Internal("reconciled repository identity is unavailable")
	}
	return &entry.Repository, nil
}

func (s *HubProviderSource) GetDiffDescriptor(
	ctx context.Context, item pullapi.ItemIdentity,
) (providerplane.DiffDescriptor, error) {
	route, err := providerplane.CanonicalRepositoryRoute(providerplane.RepositoryRoute{
		Provider: item.Provider, PlatformHost: item.PlatformHost,
		Owner: item.Owner, Name: item.Name,
	})
	if err != nil {
		return providerplane.DiffDescriptor{}, httpapi.BadRequest(
			httpapi.CodeValidationError, err.Error(), nil,
		)
	}
	var descriptor providerplane.DiffDescriptor
	httpRequest, err := generated.NewFederationGetDiffDescriptorRequest(ctx, "/api/v1", &generated.FederationGetDiffDescriptorRequestOptions{Body: &generated.FederationGetDiffDescriptorBody{Repository: generated.RepositoryRoute{Provider: route.Provider, PlatformHost: route.PlatformHost, Owner: route.Owner, Name: route.Name}, PullNumber: int64(item.Number)}})
	if err != nil {
		return providerplane.DiffDescriptor{}, err
	}
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &descriptor); err != nil {
		return providerplane.DiffDescriptor{}, err
	}
	if err := descriptor.Validate(); err != nil {
		return providerplane.DiffDescriptor{}, InvalidHubDescriptor(err)
	}
	if err := descriptor.Repository.ValidateRoute(route); err != nil {
		return providerplane.DiffDescriptor{}, InvalidHubDescriptor(err)
	}
	if descriptor.PullNumber != item.Number {
		return providerplane.DiffDescriptor{}, InvalidHubDescriptor(
			errors.New("diff descriptor does not match requested pull number"),
		)
	}
	if err := s.ObserveRepositoryDescriptor(ctx, descriptor.Repository); err != nil {
		return providerplane.DiffDescriptor{}, err
	}
	return descriptor, nil
}

func (s *HubProviderSource) ObserveRepositoryDescriptor(
	ctx context.Context, descriptor providerplane.RepositoryDescriptor,
) error {
	return observeRepositoryDescriptor(ctx, s.Db, descriptor)
}

func observeRepositoryDescriptor(
	ctx context.Context, database *db.DB,
	descriptor providerplane.RepositoryDescriptor,
) error {
	if database == nil {
		return httpapi.Internal("repository catalog is unavailable")
	}
	entry, err := database.ObserveRepository(ctx, db.RepoIdentity{
		Platform: descriptor.Provider, PlatformHost: descriptor.PlatformHost,
		Key:   descriptor.Key,
		Owner: descriptor.Owner, Name: descriptor.Name,
		RepoPath: descriptor.Owner + "/" + descriptor.Name,
	})
	if err != nil {
		return localCatalogWriteFailed(err)
	}
	if err := database.UpdateRepoProviderObservation(
		ctx, entry.Repository.ID,
		db.RepoProviderMetadata{
			CloneURL:      descriptor.CloneURL,
			DefaultBranch: descriptor.DefaultBranch,
			Private:       descriptor.Private,
		}, nil, nil,
	); err != nil {
		return localCatalogWriteFailed(err)
	}
	return nil
}

// localCatalogWriteFailed reports a failure to record an already validated hub
// repository in this daemon's database, such as a read-only database file.
// The hub did nothing wrong, so it must not surface as a bad descriptor.
func localCatalogWriteFailed(err error) error {
	return httpapi.Internal("record hub repository in the local catalog: " + err.Error())
}

func InvalidHubDescriptor(err error) error {
	return httpapi.NewProblem(
		http.StatusBadGateway,
		httpapi.CodeUpstreamError,
		"hub returned an invalid repository descriptor: "+err.Error(),
		map[string]any{"reason": "invalidDescriptor"},
	)
}

func (s *HubProviderSource) GetSettings(
	ctx context.Context,
) (ProviderSettingsProjection, error) {
	var response ProviderSettingsResponse
	httpRequest, err := generated.NewFederationGetProviderSettingsRequest(ctx, "/api/v1")
	if err != nil {
		return ProviderSettingsProjection{}, err
	}
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &response); err != nil {
		return ProviderSettingsProjection{}, err
	}
	return response.projection(), nil
}

func (s *HubProviderSource) UpdateSettings(
	ctx context.Context, update UpdateSettingsRequest,
) (SettingsResponse, error) {
	var response ProviderSettingsResponse
	httpRequest, err := generated.NewFederationUpdateProviderSettingsRequest(ctx, "/api/v1", &generated.FederationUpdateProviderSettingsRequestOptions{Body: providerSettingsRequestBody(update)})
	if err != nil {
		return SettingsResponse{}, err
	}
	if err := s.exchange(ctx, federationauth.ScopeProviderWrite, httpRequest, &response); err != nil {
		return SettingsResponse{}, err
	}
	return response.projection().Settings, nil
}

func (s *HubProviderSource) AutoAssignWorkspaceItem(
	ctx context.Context, request workspaceapi.ProviderWorkspaceItemRequest,
) error {
	var response struct{}
	httpRequest, err := generated.NewFederationAutoAssignWorkspaceItemRequest(ctx, "/api/v1", &generated.FederationAutoAssignWorkspaceItemRequestOptions{Body: &generated.FederationAutoAssignWorkspaceItemBody{Repository: generated.RepositoryRoute{Provider: request.Repository.Provider, PlatformHost: request.Repository.PlatformHost, Owner: request.Repository.Owner, Name: request.Repository.Name}, PlatformRepoID: wireRepoID(request.RepoKey), BitbucketRepositoryUUID: wireRepoUUID(request.RepoKey), TangledRepositoryDid: wireRepoDID(request.RepoKey), ItemType: request.ItemType, ItemNumber: int64(request.ItemNumber)}})
	if err != nil {
		return err
	}
	return s.exchangeMutation(ctx, federationauth.ScopeProviderWrite, httpRequest, &response)
}

func (s *HubProviderSource) ListVisibleRepos(ctx context.Context) ([]db.Repo, error) {
	req, err := generated.NewListReposRequest(ctx, "/api/v1")
	if err != nil {
		return nil, err
	}
	var rows []itemapi.RepoListItemResponse
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, req, &rows); err != nil {
		return nil, err
	}
	repos := make([]db.Repo, len(rows))
	for i := range rows {
		repos[i], err = repoFromCatalog(rows[i].RepoCatalogResponse)
		if err != nil {
			return nil, err
		}
	}
	return repos, nil
}

func (s *HubProviderSource) ListRepositorySummaries(
	ctx context.Context,
) ([]itemapi.RepoSummaryResponse, error) {
	var rows []itemapi.RepoSummaryResponse
	httpRequest, err := generated.NewListRepoSummariesRequest(ctx, "/api/v1")
	if err != nil {
		return nil, err
	}
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *HubProviderSource) ResolveRepository(
	ctx context.Context, identity mcpserver.RepositoryIdentity,
) (*db.Repo, error) {
	var httpRequest *http.Request
	var err error
	if strings.TrimSpace(identity.PlatformHost) != "" {
		httpRequest, err = generated.NewGetRepoOnHostRequest(ctx, "/api/v1", &generated.GetRepoOnHostRequestOptions{PathParams: &generated.GetRepoOnHostPath{Provider: identity.Provider, Owner: identity.Owner, Name: identity.Name, PlatformHost: identity.PlatformHost}})
	} else {
		httpRequest, err = generated.NewGetRepoRequest(ctx, "/api/v1", &generated.GetRepoRequestOptions{PathParams: &generated.GetRepoPath{Provider: identity.Provider, Owner: identity.Owner, Name: identity.Name}})
	}
	if err != nil {
		return nil, err
	}
	var response itemapi.RepoResponse
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &response); err != nil {
		return nil, err
	}
	repo, err := repoFromCatalog(response.RepoCatalogResponse)
	if err != nil {
		return nil, err
	}
	return &repo, nil
}

func repoFromCatalog(response itemapi.RepoCatalogResponse) (db.Repo, error) {
	key, err := platform.RepositoryKeyFromWire(response.PlatformRepoID, response.BitbucketRepositoryUUID, response.TangledRepositoryDID)
	if err != nil {
		return db.Repo{}, InvalidHubDescriptor(err)
	}
	return db.Repo{
		Platform: response.Platform, PlatformHost: response.PlatformHost,
		Key:   key,
		Owner: response.Owner, Name: response.Name,
		RepoPath: response.Owner + "/" + response.Name,
	}, nil
}

func (s *HubProviderSource) GetPullStack(
	ctx context.Context, item mcpserver.ItemIdentity,
) (pullapi.StackContext, error) {
	var httpRequest *http.Request
	var err error
	if strings.TrimSpace(item.PlatformHost) != "" {
		httpRequest, err = generated.NewGetPullStackOnHostRequest(ctx, "/api/v1", &generated.GetPullStackOnHostRequestOptions{PathParams: &generated.GetPullStackOnHostPath{Provider: item.Provider, Owner: item.Owner, Name: item.Name, Number: int64(item.Number), PlatformHost: item.PlatformHost}})
	} else {
		httpRequest, err = generated.NewGetPullStackRequest(ctx, "/api/v1", &generated.GetPullStackRequestOptions{PathParams: &generated.GetPullStackPath{Provider: item.Provider, Owner: item.Owner, Name: item.Name, Number: int64(item.Number)}})
	}
	if err != nil {
		return pullapi.StackContext{}, err
	}
	var response hubStackResponse
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &response); err != nil {
		return pullapi.StackContext{}, err
	}
	members := make([]pullapi.StackMember, 0, len(response.Members))
	for _, member := range response.Members {
		members = append(members, pullapi.StackMember{
			Number: member.Number, Title: member.Title, State: member.State,
			CIStatus: member.CIStatus, ReviewDecision: member.ReviewDecision,
			MergeableState: member.MergeableState, Position: member.Position,
			IsDraft: member.IsDraft, BaseBranch: member.BaseBranch,
			BlockedBy: member.BlockedBy, ReviewedHeadSHA: member.ReviewedHeadSHA,
		})
	}
	return pullapi.StackContext{
		ID: response.StackID, Name: response.StackName,
		Position: response.Position, Size: response.Size,
		Health: response.Health, Native: response.Native,
		MidStackBlocker: response.MidStackBlocker, Members: members,
	}, nil
}

type hubStackResponse struct {
	StackID         int64                    `json:"stack_id"`
	StackName       string                   `json:"stack_name"`
	Position        int                      `json:"position"`
	Size            int                      `json:"size"`
	Health          string                   `json:"health"`
	Native          bool                     `json:"native"`
	MidStackBlocker int                      `json:"mid_stack_blocker"`
	Members         []hubStackMemberResponse `json:"members"`
}

type hubStackMemberResponse struct {
	Number          int    `json:"number"`
	Title           string `json:"title"`
	State           string `json:"state"`
	CIStatus        string `json:"ci_status"`
	ReviewDecision  string `json:"review_decision"`
	MergeableState  string `json:"mergeable_state"`
	Position        int    `json:"position"`
	IsDraft         bool   `json:"is_draft"`
	BaseBranch      string `json:"base_branch"`
	BlockedBy       *int   `json:"blocked_by"`
	ReviewedHeadSHA string `json:"reviewed_head_sha"`
}

func (s *HubProviderSource) ListPulls(
	ctx context.Context, query pullapi.ListQuery,
) ([]pullapi.MergeRequestResponse, error) {
	return s.listPullsPaged(ctx, query)
}

// listPullsPaged reads hub pulls in bounded pages, keeping every filter and
// the initial offset, until the requested limit (or all rows if zero) is met.
func (s *HubProviderSource) listPullsPaged(
	ctx context.Context, query pullapi.ListQuery,
) ([]pullapi.MergeRequestResponse, error) {
	var rows []pullapi.MergeRequestResponse
	const pageSize = 200
	limit := query.Limit
	for {
		query.Limit = pageSize
		if limit > 0 {
			query.Limit = min(pageSize, limit-len(rows))
		}
		page, err := s.listPullsPage(ctx, query)
		if err != nil {
			return nil, err
		}
		rows = append(rows, page...)
		if len(page) < query.Limit || (limit > 0 && len(rows) >= limit) {
			return rows, nil
		}
		query.Offset += len(page)
	}
}

func (s *HubProviderSource) listPullsPage(ctx context.Context, query pullapi.ListQuery) ([]pullapi.MergeRequestResponse, error) {
	var rows []pullapi.MergeRequestResponse
	httpRequest, err := generated.NewListPullsRequest(ctx, "/api/v1", &generated.ListPullsRequestOptions{Query: &generated.ListPullsQuery{Numbers: query.Numbers, Attributes: optionalProviderQuery(query.Attributes), Repo: optionalProviderQuery(query.Repo), State: optionalProviderQuery(query.State), Starred: optionalProviderQuery(query.Starred), InvolvesMe: optionalProviderQuery(query.InvolvesMe), Unassigned: optionalProviderQuery(query.Unassigned), NotInvolvesMe: optionalProviderQuery(query.NotInvolvesMe), Assigned: optionalProviderQuery(query.Assigned), Q: optionalProviderQuery(query.Text), TitleContains: optionalProviderQuery(query.TitleContains), Semantic: optionalProviderQuery(query.Semantic), Label: optionalProviderQuery(query.Label), Labels: query.Labels, ExcludeLabels: query.ExcludeLabels, Limit: optionalProviderQuery(int64(query.Limit)), Offset: optionalProviderQuery(int64(query.Offset))}})
	if err != nil {
		return nil, err
	}
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *HubProviderSource) GetPull(
	ctx context.Context, item pullapi.ItemIdentity,
) (pullapi.MergeRequestDetailResponse, error) {
	var detail pullapi.MergeRequestDetailResponse
	var httpRequest *http.Request
	var err error
	if strings.TrimSpace(item.PlatformHost) != "" {
		httpRequest, err = generated.NewGetPullOnHostRequest(ctx, "/api/v1", &generated.GetPullOnHostRequestOptions{PathParams: &generated.GetPullOnHostPath{Provider: item.Provider, Owner: item.Owner, Name: item.Name, Number: int64(item.Number), PlatformHost: item.PlatformHost}})
	} else {
		httpRequest, err = generated.NewGetPullRequest(ctx, "/api/v1", &generated.GetPullRequestOptions{PathParams: &generated.GetPullPath{Provider: item.Provider, Owner: item.Owner, Name: item.Name, Number: int64(item.Number)}})
	}
	if err != nil {
		return pullapi.MergeRequestDetailResponse{}, err
	}
	if item.CacheOnly {
		httpRequest.Header.Set("Cache-Control", "only-if-cached")
	}
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &detail); err != nil {
		return pullapi.MergeRequestDetailResponse{}, err
	}
	return detail, nil
}

func (s *HubProviderSource) GetPulls(
	ctx context.Context, items []pullapi.ItemIdentity,
) ([]pullapi.MergeRequestDetailResponse, error) {
	identities := make([]generated.ItemIdentity, 0, len(items))
	for _, item := range items {
		identities = append(identities, generated.ItemIdentity{
			Provider: item.Provider, PlatformHost: item.PlatformHost,
			Owner: item.Owner, Name: item.Name, Number: int64(item.Number),
		})
	}
	request, err := generated.NewFederationGetPullsRequest(ctx, "/api/v1", &generated.FederationGetPullsRequestOptions{
		Body: &generated.GetPullsInputBody{Items: identities},
	})
	if err != nil {
		return nil, err
	}
	var details []pullapi.MergeRequestDetailResponse
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, request, &details); err != nil {
		return nil, err
	}
	return details, nil
}

func (s *HubProviderSource) ResolveMergeRequestWorktreeFacts(
	ctx context.Context, route providerplane.RepositoryRoute, number int,
) (workspaceapi.MergeRequestWorktreeFacts, error) {
	detail, err := s.GetPull(ctx, pullapi.ItemIdentity{
		Provider: route.Provider, PlatformHost: route.PlatformHost,
		Owner: route.Owner, Name: route.Name, Number: number,
	})
	if err != nil {
		return workspaceapi.MergeRequestWorktreeFacts{}, err
	}
	if detail.MergeRequest == nil || detail.MergeRequest.Number != number ||
		!strings.EqualFold(detail.Repo.Provider, route.Provider) ||
		!strings.EqualFold(detail.PlatformHost, route.PlatformHost) ||
		!strings.EqualFold(detail.RepoOwner, route.Owner) ||
		!strings.EqualFold(detail.RepoName, route.Name) {
		return workspaceapi.MergeRequestWorktreeFacts{}, InvalidHubDescriptor(
			errors.New("merge request worktree facts do not match the requested item"),
		)
	}
	mr := detail.MergeRequest
	return workspaceapi.MergeRequestWorktreeFacts{
		Number: mr.Number, URL: mr.URL, State: string(mr.State),
		Title: mr.Title, IsDraft: mr.IsDraft, HeadBranch: mr.HeadBranch,
		HeadRepoCloneURL: mr.HeadRepoCloneURL,
		ExpectedHeadSHA:  detail.PlatformHeadSHA,
	}, nil
}

func (s *HubProviderSource) ListIssues(
	ctx context.Context, query issueapi.ListQuery,
) ([]issueapi.IssueResponse, error) {
	var rows []issueapi.IssueResponse
	httpRequest, err := generated.NewListIssuesRequest(ctx, "/api/v1", &generated.ListIssuesRequestOptions{Query: &generated.ListIssuesQuery{Numbers: query.Numbers, Repo: optionalProviderQuery(query.Repo), State: optionalProviderQuery(query.State), Starred: optionalProviderQuery(query.Starred), InvolvesMe: optionalProviderQuery(query.InvolvesMe), Unassigned: optionalProviderQuery(query.Unassigned), ReferencedByPr: optionalProviderQuery(query.ReferencedByPR), NotInvolvesMe: optionalProviderQuery(query.NotInvolvesMe), Assigned: optionalProviderQuery(query.Assigned), NotReferencedByPr: optionalProviderQuery(query.NotReferencedByPR), Q: optionalProviderQuery(query.Text), TitleContains: optionalProviderQuery(query.TitleContains), Semantic: optionalProviderQuery(query.Semantic), Assignee: optionalProviderQuery(query.Assignee), Labels: query.Labels, ExcludeLabels: query.ExcludeLabels, HideBots: optionalProviderQuery(query.HideBots), Limit: optionalProviderQuery(int64(query.Limit)), Offset: optionalProviderQuery(int64(query.Offset))}})
	if err != nil {
		return nil, err
	}
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *HubProviderSource) GetIssue(
	ctx context.Context, item issueapi.ItemIdentity,
) (issueapi.IssueDetailResponse, error) {
	var detail issueapi.IssueDetailResponse
	var httpRequest *http.Request
	var err error
	if strings.TrimSpace(item.PlatformHost) != "" {
		httpRequest, err = generated.NewGetIssueOnHostRequest(ctx, "/api/v1", &generated.GetIssueOnHostRequestOptions{PathParams: &generated.GetIssueOnHostPath{Provider: item.Provider, Owner: item.Owner, Name: item.Name, Number: int64(item.Number), PlatformHost: item.PlatformHost}})
	} else {
		httpRequest, err = generated.NewGetIssueRequest(ctx, "/api/v1", &generated.GetIssueRequestOptions{PathParams: &generated.GetIssuePath{Provider: item.Provider, Owner: item.Owner, Name: item.Name, Number: int64(item.Number)}})
	}
	if err != nil {
		return issueapi.IssueDetailResponse{}, err
	}
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &detail); err != nil {
		return issueapi.IssueDetailResponse{}, err
	}
	return detail, nil
}

func (s *HubProviderSource) ListActivity(
	ctx context.Context, input *itemapi.ListActivityInput,
) (itemapi.ActivityResponse, error) {
	var response itemapi.ActivityResponse
	httpRequest, err := generated.NewListActivityRequest(ctx, "/api/v1", &generated.ListActivityRequestOptions{Query: &generated.ListActivityQuery{Repo: optionalProviderQuery(input.Repo), Search: optionalProviderQuery(input.Search), Author: optionalProviderQuery(input.Author), InvolvesMe: optionalProviderQuery(input.InvolvesMe), Unassigned: optionalProviderQuery(input.Unassigned), NotInvolvesMe: optionalProviderQuery(input.NotInvolvesMe), Assigned: optionalProviderQuery(input.Assigned), After: optionalProviderQuery(input.After), Before: optionalProviderQuery(input.Before), SubjectBefore: optionalProviderQuery(input.SubjectBefore), AtOrBefore: optionalProviderQuery(input.AtOrBefore), Since: optionalProviderQuery(input.Since), Projection: optionalProviderQuery(generated.ListActivityQueryProjection(input.Projection)), Limit: optionalProviderQuery(int64(input.Limit)), HideClosedMerged: optionalProviderQuery(input.HideClosedMerged), ClosedMerged: optionalProviderQuery(input.ClosedMerged), HideBots: optionalProviderQuery(input.HideBots), Bots: optionalProviderQuery(input.Bots), HideDrafts: optionalProviderQuery(input.HideDrafts), HideMergeQueued: optionalProviderQuery(input.HideMergeQueued), MergeQueued: optionalProviderQuery(input.MergeQueued), Attributes: optionalProviderQuery(input.Attributes), HideDefaultBranch: optionalProviderQuery(input.HideDefaultBranch), Labels: input.Labels, ExcludeLabels: input.ExcludeLabels, HideBotAuthoredIssues: optionalProviderQuery(input.HideBotAuthoredIssues), Starred: optionalProviderQuery(input.Starred), ReferencedByPr: optionalProviderQuery(input.ReferencedByPR), NotReferencedByPr: optionalProviderQuery(input.NotReferencedByPR), Types: input.Types, ItemTypes: input.ItemTypes}})
	if err != nil {
		return itemapi.ActivityResponse{}, err
	}
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &response); err != nil {
		return itemapi.ActivityResponse{}, err
	}
	return response, nil
}

func (s *HubProviderSource) FilterUnassignedActivitySubjects(
	ctx context.Context, subjects []providerplane.ItemIdentity,
) ([]providerplane.ItemIdentity, error) {
	const batchSize = 500
	result := make([]providerplane.ItemIdentity, 0, len(subjects))
	for start := 0; start < len(subjects); start += batchSize {
		end := min(start+batchSize, len(subjects))
		requestSubjects := make([]generated.FederationActivitySubjectIdentity, 0, end-start)
		for _, subject := range subjects[start:end] {
			requestSubjects = append(
				requestSubjects, generated.FederationActivitySubjectIdentity{Repository: generated.FederationActivityRepositoryIdentity{Provider: subject.Repository.Provider, PlatformHost: subject.Repository.PlatformHost, PlatformRepoID: wireRepoID(subject.Repository.Key), BitbucketRepositoryUUID: wireRepoUUID(subject.Repository.Key), TangledRepositoryDid: wireRepoDID(subject.Repository.Key)}, ItemType: subject.ItemType, ItemNumber: int64(subject.ItemNumber)},
			)
		}
		body := &generated.FederationFilterUnassignedActivitySubjectsBody{Subjects: requestSubjects}
		var response FederationUnassignedActivitySubjectsResponse
		httpRequest, err := generated.NewFederationFilterUnassignedActivitySubjectsRequest(ctx, "/api/v1", &generated.FederationFilterUnassignedActivitySubjectsRequestOptions{Body: body})
		if err != nil {
			return nil, err
		}
		if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &response); err != nil {
			return nil, err
		}
		for _, subject := range response.Subjects {
			result = append(result, subject.Provider())
		}
	}
	return result, nil
}

func (s *HubProviderSource) ListActivityAuthors(
	ctx context.Context, input *itemapi.ListActivityAuthorsInput,
) (itemapi.ActivityAuthorsResponse, error) {
	var response itemapi.ActivityAuthorsResponse
	httpRequest, err := generated.NewListActivityAuthorsRequest(ctx, "/api/v1", &generated.ListActivityAuthorsRequestOptions{Query: &generated.ListActivityAuthorsQuery{Repo: optionalProviderQuery(input.Repo), Since: optionalProviderQuery(input.Since)}})
	if err != nil {
		return itemapi.ActivityAuthorsResponse{}, err
	}
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &response); err != nil {
		return itemapi.ActivityAuthorsResponse{}, err
	}
	return response, nil
}

type workspaceProviderStateResponse struct {
	Workspaces []workspaceProviderState `json:"workspaces"`
}

type workspaceProviderState struct {
	ID                     string              `json:"id"`
	RepoPrivate            *bool               `json:"repo_private,omitempty"`
	ItemAuthor             *string             `json:"item_author,omitempty"`
	ItemAuthorDisplayName  *string             `json:"item_author_display_name,omitempty"`
	ItemLastActivityAt     *string             `json:"item_last_activity_at,omitempty"`
	MRTitle                *string             `json:"mr_title,omitempty"`
	MRState                *string             `json:"mr_state,omitempty"`
	MRIsDraft              *bool               `json:"mr_is_draft,omitempty"`
	MRMergeQueued          *bool               `json:"mr_merge_queued,omitempty"`
	MRCIStatus             *string             `json:"mr_ci_status,omitempty"`
	MRReviewDecision       *string             `json:"mr_review_decision,omitempty"`
	MRAdditions            *int                `json:"mr_additions,omitempty"`
	MRDeletions            *int                `json:"mr_deletions,omitempty"`
	MRDeferredMergePending *bool               `json:"mr_deferred_merge_pending,omitempty"`
	MRAutoMergeEnabled     *bool               `json:"mr_auto_merge_enabled,omitempty"`
	MRAutoMergeEnabledBy   *string             `json:"mr_auto_merge_enabled_by,omitempty"`
	MRMergeableState       *string             `json:"mr_mergeable_state,omitempty"`
	MRCommentCount         *int                `json:"mr_comment_count,omitempty"`
	MRChecks               []fleet.CheckDetail `json:"mr_checks,omitempty"`
}

// WorkspaceProviderState returns a copy of workspaces with the hub's provider
// state applied. Workspaces without a stable repository identity have no
// provider item the hub can resolve, so they are returned unchanged.
func (s *HubProviderSource) WorkspaceProviderState(
	ctx context.Context, workspaces []fleet.RawWorkspace,
) ([]fleet.RawWorkspace, error) {
	out := append([]fleet.RawWorkspace(nil), workspaces...)
	subjects := make([]generated.FederationWorkspaceProviderSubject, 0, len(workspaces))
	for _, workspace := range workspaces {
		if workspace.Repository.Key.IsZero() {
			continue
		}
		subject := generated.FederationWorkspaceProviderSubject{
			ID: workspace.ID,
			Repository: generated.FederationActivityRepositoryIdentity{
				Provider:                workspace.Repository.Provider,
				PlatformHost:            workspace.Repository.PlatformHost,
				PlatformRepoID:          wireRepoID(workspace.Repository.Key),
				BitbucketRepositoryUUID: wireRepoUUID(workspace.Repository.Key), TangledRepositoryDid: wireRepoDID(workspace.Repository.Key),
			},
			ItemType: workspace.ItemType, ItemNumber: int64(workspace.ItemNumber),
		}
		if workspace.AssociatedPRNumber != nil {
			subject.AssociatedPrNumber = new(int64(*workspace.AssociatedPRNumber))
		}
		subjects = append(subjects, subject)
	}
	states := make(map[string]workspaceProviderState, len(subjects))
	for start := 0; start < len(subjects); start += 500 {
		end := min(start+500, len(subjects))
		body := &generated.FederationWorkspaceProviderStateRequest{Workspaces: subjects[start:end]}
		httpRequest, err := generated.NewFederationQueryWorkspaceProviderStateRequest(ctx, "/api/v1", &generated.FederationQueryWorkspaceProviderStateRequestOptions{Body: body})
		if err != nil {
			return nil, err
		}
		var response workspaceProviderStateResponse
		if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &response); err != nil {
			return nil, err
		}
		for _, state := range response.Workspaces {
			states[state.ID] = state
		}
	}
	for index := range out {
		state, ok := states[out[index].ID]
		if !ok {
			continue
		}
		workspace := &out[index]
		if state.RepoPrivate != nil {
			workspace.RepoPrivate = state.RepoPrivate
		}
		workspace.ItemAuthor, workspace.ItemAuthorDisplayName = state.ItemAuthor, state.ItemAuthorDisplayName
		workspace.ItemLastActivityAt = state.ItemLastActivityAt
		workspace.MRTitle, workspace.MRState = state.MRTitle, state.MRState
		workspace.MRIsDraft, workspace.MRCIStatus = state.MRIsDraft, state.MRCIStatus
		workspace.MRMergeQueued = state.MRMergeQueued
		workspace.MRReviewDecision = state.MRReviewDecision
		workspace.MRAdditions, workspace.MRDeletions = state.MRAdditions, state.MRDeletions
		workspace.MRDeferredMergePending = state.MRDeferredMergePending
		workspace.MRAutoMergeEnabled = state.MRAutoMergeEnabled
		workspace.MRAutoMergeEnabledBy = state.MRAutoMergeEnabledBy
		workspace.MRMergeableState = state.MRMergeableState
		workspace.MRCommentCount = state.MRCommentCount
		workspace.MRChecks = state.MRChecks
	}
	return out, nil
}

// ConvertPendingGitHubRepositories finishes the integer repository-ID
// conversion for GitHub rows this spoke stored under node IDs. A spoke has no
// GitHub credentials, so the hub asks GitHub on its behalf. Until a host
// converts, the catalog refuses the hub's descriptors for it. A failed lookup
// leaves the row pending for the next hub connection.
func (s *HubProviderSource) ConvertPendingGitHubRepositories(ctx context.Context) {
	pending, err := s.Db.ListPendingGitHubRepositories(ctx)
	if err != nil {
		slog.Warn("list pending github repository conversions", "err", err)
		return
	}
	for _, repo := range pending {
		if ctx.Err() != nil {
			return
		}
		httpRequest, err := generated.NewFederationResolveGithubRepositoryIDRequest(ctx, "/api/v1", &generated.FederationResolveGithubRepositoryIDRequestOptions{Body: &generated.GitHubRepositoryIDRequest{PlatformHost: repo.PlatformHost, Owner: repo.Owner, Name: repo.Name, NodeID: repo.NodeID}})
		if err != nil {
			slog.Warn("build github repository id request", "err", err)
			return
		}
		var resolved generated.GitHubRepositoryIDResponse
		if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &resolved); err != nil {
			slog.Warn("resolve github repository id through hub",
				"repo", repo.Owner+"/"+repo.Name, "host", repo.PlatformHost, "err", err,
			)
			continue
		}
		id := resolved.PlatformRepoID
		if !resolved.Found {
			id = 0
			slog.Warn("github no longer resolves stored repository; keeping it inactive",
				"repo", repo.Owner+"/"+repo.Name, "host", repo.PlatformHost,
			)
		}
		if err := s.Db.CompleteGitHubRepositoryConversion(ctx, repo.RepoID, id); err != nil {
			slog.Warn("record github repository id",
				"repo", repo.Owner+"/"+repo.Name, "host", repo.PlatformHost, "err", err,
			)
		}
	}
}

func (s *HubProviderSource) exchange(ctx context.Context, scope federationauth.Scope, request *http.Request, target any) error {
	return s.exchangeWithProblem(ctx, scope, request, target, hubProviderProblem)
}

func (s *HubProviderSource) exchangeMutation(ctx context.Context, scope federationauth.Scope, request *http.Request, target any) error {
	return s.exchangeWithProblem(ctx, scope, request, target, hubProviderMutationProblem)
}

func (s *HubProviderSource) exchangeWithProblem(ctx context.Context, scope federationauth.Scope, request *http.Request, target any, problem func(error) error) error {
	if s.Client == nil || (s.Enabled != nil && !s.Enabled()) {
		return httpapi.HubUnavailable("provider data is unavailable because fleet federation is disabled or inactive")
	}
	if err := providerplane.ReadJSON(ctx, s.Client, scope, request, target); err != nil {
		return problem(err)
	}
	return nil
}

func hubProviderMutationProblem(err error) error {
	if _, ok := errors.AsType[*providerplane.ResponseError](err); ok ||
		errors.Is(err, providerplane.ErrCredentialUnavailable) ||
		errors.Is(err, providerplane.ErrRequestBodyTooLarge) ||
		errors.Is(err, providerplane.ErrInvalidScope) {
		return hubProviderProblem(err)
	}
	return httpapi.MutationOutcomeUnknown(
		"The federation hub could not confirm whether the provider mutation was applied.",
		"", "",
	)
}

func hubProviderProblem(err error) error {
	if responseErr, ok := errors.AsType[*providerplane.ResponseError](err); ok {
		var problem httpapi.ProblemError
		if json.Unmarshal(responseErr.Body, &problem) == nil && problem.Code != "" {
			problem.Status = responseErr.Status
			return &problem
		}
		return httpapi.NewProblem(
			http.StatusBadGateway,
			httpapi.CodeUpstreamError,
			fmt.Sprintf("hub returned HTTP %d without a valid problem", responseErr.Status),
			nil,
		)
	}
	if errors.Is(err, providerplane.ErrHubUnavailable) ||
		errors.Is(err, providerplane.ErrCredentialUnavailable) {
		return httpapi.HubUnavailable(
			"provider data is unavailable because the federation hub cannot be reached",
		)
	}
	return httpapi.NewProblem(
		http.StatusBadGateway,
		httpapi.CodeUpstreamError,
		"hub returned an invalid provider response",
		nil,
	)
}

// wireRepoID, wireRepoUUID, and wireRepoDID are a key's flat encoding for generated
// federation request bodies.
func wireRepoID(key platform.RepositoryKey) int64 {
	id, _, _ := key.Wire()
	return id
}

func wireRepoUUID(key platform.RepositoryKey) *uuid.UUID {
	repositoryUUID, ok := key.UUID()
	if !ok {
		return nil
	}
	return &repositoryUUID
}

func wireRepoDID(key platform.RepositoryKey) *string {
	repositoryDID, ok := key.DID()
	if !ok {
		return nil
	}
	return &repositoryDID
}

func optionalProviderQuery[T comparable](value T) *T {
	var zero T
	if value == zero {
		return nil
	}
	return &value
}

func providerLaunchRequestBody(request providerplane.WorkspaceLaunchRequest) *generated.WorkspaceLaunchRequest {
	return &generated.WorkspaceLaunchRequest{
		Repository: generated.RepositoryRoute{Provider: request.Repository.Provider, PlatformHost: request.Repository.PlatformHost, Owner: request.Repository.Owner, Name: request.Repository.Name}, ItemType: request.ItemType, ItemNumber: int64(request.ItemNumber),
		ItemKey: optionalProviderQuery(request.ItemKey), GitHeadRef: optionalProviderQuery(request.GitHeadRef),
		PlatformRepoID: optionalProviderQuery(wireRepoID(request.RepoKey)), BitbucketRepositoryUUID: wireRepoUUID(request.RepoKey), TangledRepositoryDid: wireRepoDID(request.RepoKey), IssueBranchSlug: optionalProviderQuery(request.IssueBranchSlug),
		ForCreation: optionalProviderQuery(request.ForCreation),
	}
}

func providerSettingsRequestBody(update UpdateSettingsRequest) *generated.FederationUpdateProviderSettingsBody {
	body := &generated.FederationUpdateProviderSettingsBody{}
	if value := update.PinnedFilters; value != nil {
		items := make([]generated.PinnedFilter, len(*value))
		for i, filter := range *value {
			items[i] = generated.PinnedFilter{Query: filter.Query, Label: optionalProviderQuery(filter.Label)}
		}
		body.PinnedFilters = &generated.PinnedFiltersSettingsUpdate{Items: items}
	}
	if value := update.Activity; value != nil {
		body.Activity = &generated.Activity{
			CollapseThreads: value.CollapseThreads, DefaultBranchMaxCommits: int64(value.DefaultBranchMaxCommits),
			DefaultBranchRetentionDays: new(int64(value.DefaultBranchRetentionDays)),
			HideBots:                   value.HideBots, HideClosed: value.HideClosed,
			ItemTypes: value.ItemTypes, EventTypes: value.EventTypes, HideDrafts: value.HideDrafts, HideMergeQueued: value.HideMergeQueued,
			HideNotifications: value.HideNotifications, HideDefaultBranch: value.HideDefaultBranch, RollUpCommits: value.RollUpCommits,
			TimeRange: generated.ActivityTimeRange(value.TimeRange), ViewMode: generated.ActivityViewMode(value.ViewMode),
			UseWorkspaceActivityForRecency: value.UseWorkspaceActivityForRecency,
		}
	}
	if value := update.Detail; value != nil {
		body.Detail = &generated.Detail{CollapseSingleLineBreaks: value.CollapseSingleLineBreaks, InitialTimelineEntryLimit: int64(value.InitialTimelineEntryLimit), RenderCommitMessagesAsMarkdown: value.RenderCommitMessagesAsMarkdown}
	}
	if value := update.PullRequests; value != nil {
		body.PullRequests = &generated.PullRequests{AllowMidStackMerges: value.AllowMidStackMerges, PreferGithubNativeStacks: value.GitHubNativeStacksEnabled()}
	}
	if value := update.Issues; value != nil {
		body.Issues = new(generated.Issues(*value))
	}
	if value := update.Sync; value != nil {
		body.Sync = &generated.SyncSettingsUpdate{}
		if value.BranchRetentionDays != nil {
			body.Sync.BranchRetentionDays = new(generated.SyncSettingsUpdateBranchRetentionDays(*value.BranchRetentionDays))
		}
		if value.BudgetPerHour != nil {
			body.Sync.BudgetPerHour = new(int64(*value.BudgetPerHour))
		}
		if value.Interval != nil {
			body.Sync.Interval = new(generated.SyncSettingsUpdateInterval(*value.Interval))
		}
	}
	if value := update.Notifications; value != nil {
		body.Notifications = &generated.NotificationsSettingsUpdate{}
		if value.Mode != nil {
			body.Notifications.Mode = new(generated.NotificationsSettingsUpdateMode(*value.Mode))
		}
	}
	return body
}

// ObserveWorkspaceTargetRepository imports only the selected hub repository into
// the spoke's sparse catalog, retaining the caller's stable provider identity.
func (s *HubProviderSource) ObserveWorkspaceTargetRepository(ctx context.Context, identity platform.RepositoryIdentity) error {
	request, err := generated.NewFederationGetRepositoryDescriptorRequest(ctx, "/api/v1", &generated.FederationGetRepositoryDescriptorRequestOptions{Body: &generated.RepositoryDescriptorRequest{
		Provider: identity.Provider, PlatformHost: identity.PlatformHost,
		PlatformRepoID: optionalProviderQuery(wireRepoID(identity.Key)), BitbucketRepositoryUUID: wireRepoUUID(identity.Key), TangledRepositoryDid: wireRepoDID(identity.Key),
	}})
	if err != nil {
		return err
	}
	var descriptor providerplane.RepositoryDescriptor
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, request, &descriptor); err != nil {
		return err
	}
	if err := descriptor.Validate(); err != nil {
		return InvalidHubDescriptor(err)
	}
	if descriptor.Identity() != identity.Canonical() {
		return InvalidHubDescriptor(errors.New("repository descriptor does not match selected repository"))
	}
	return s.ObserveRepositoryDescriptor(ctx, descriptor)
}

func (s *HubProviderSource) ReadWorkspaceTarget(ctx context.Context, repo db.Repo, kind string, number int) (workspaceapi.WorkspaceTargetMetadata, error) {
	if kind == db.WorkspaceItemTypePullRequest {
		detail, err := s.GetPull(ctx, pullapi.ItemIdentity{Provider: repo.Platform, PlatformHost: repo.PlatformHost, Owner: repo.Owner, Name: repo.Name, Number: number})
		if err != nil {
			return workspaceapi.WorkspaceTargetMetadata{}, err
		}
		if detail.MergeRequest == nil || detail.Repo.Identity() != (platform.RepositoryIdentity{Provider: repo.Platform, PlatformHost: repo.PlatformHost, Key: repo.Key}).Canonical() {
			return workspaceapi.WorkspaceTargetMetadata{}, InvalidHubDescriptor(errors.New("workspace target repository identity changed"))
		}
		return workspaceapi.WorkspaceTargetMetadata{URL: detail.MergeRequest.URL, Title: detail.MergeRequest.Title, State: string(detail.MergeRequest.State)}, nil
	}
	detail, err := s.GetIssue(ctx, issueapi.ItemIdentity{Provider: repo.Platform, PlatformHost: repo.PlatformHost, Owner: repo.Owner, Name: repo.Name, Number: number})
	if err != nil {
		return workspaceapi.WorkspaceTargetMetadata{}, err
	}
	if detail.Issue == nil || detail.Repo.Identity() != (platform.RepositoryIdentity{Provider: repo.Platform, PlatformHost: repo.PlatformHost, Key: repo.Key}).Canonical() {
		return workspaceapi.WorkspaceTargetMetadata{}, InvalidHubDescriptor(errors.New("workspace target repository identity changed"))
	}
	return workspaceapi.WorkspaceTargetMetadata{URL: detail.Issue.URL, Title: detail.Issue.Title, State: detail.Issue.State}, nil
}

func (s *HubProviderSource) PutWorklist(
	ctx context.Context, put mcpserver.WorklistPut,
) (mcpserver.WorklistPutResult, error) {
	items := make([]generated.FederationWorklistPutItem, 0, len(put.Items))
	for _, item := range put.Items {
		var score *int64
		if item.Score != nil {
			score = new(int64(*item.Score))
		}
		wire := generated.FederationWorklistPutItem{
			Item: generated.FederationWorkflowItemIdentity{
				Type: item.Item.Type, Provider: item.Item.Provider, PlatformHost: item.Item.PlatformHost,
				PlatformRepoID: wireRepoID(item.Item.RepoKey), BitbucketRepositoryUUID: wireRepoUUID(item.Item.RepoKey), TangledRepositoryDid: wireRepoDID(item.Item.RepoKey),
				Owner: item.Item.Owner, Name: item.Item.Name, Number: int64(item.Item.Number),
			},
			Score: score, Section: item.Section, Note: item.Note, Caveat: item.Caveat,
		}
		if item.CaveatLevel != "" {
			wire.CaveatLevel = new(generated.FederationWorklistPutItemCaveatLevel(item.CaveatLevel))
		}
		items = append(items, wire)
	}
	body := generated.FederationPutWorklistBody{
		Title: put.Title, Recipe: put.Recipe, CreatedBy: put.CreatedBy,
		WorkspaceID: put.WorkspaceID, Items: items,
	}
	if put.WorklistID != 0 {
		body.WorklistID = new(put.WorklistID)
	}
	httpRequest, err := generated.NewFederationPutWorklistRequest(ctx, "/api/v1", &generated.FederationPutWorklistRequestOptions{Body: &body})
	if err != nil {
		return mcpserver.WorklistPutResult{}, err
	}
	var response mcpserver.WorklistPutResult
	if err := s.exchangeMutation(ctx, federationauth.ScopeProviderWrite, httpRequest, &response); err != nil {
		return mcpserver.WorklistPutResult{}, err
	}
	return response, nil
}

// ImportWorklist imports a worklist link on the hub, as the hub's import
// page does.
func (s *HubProviderSource) ImportWorklist(
	ctx context.Context, fragment string,
) (worklistapi.WorklistImportResponse, error) {
	httpRequest, err := generated.NewImportWorklistRequest(ctx, "/api/v1", &generated.ImportWorklistRequestOptions{Body: &generated.ImportWorklistBody{Fragment: fragment}})
	if err != nil {
		return worklistapi.WorklistImportResponse{}, err
	}
	var response worklistapi.WorklistImportResponse
	if err := s.exchangeMutation(ctx, federationauth.ScopeProviderWrite, httpRequest, &response); err != nil {
		return worklistapi.WorklistImportResponse{}, err
	}
	return response, nil
}

func (s *HubProviderSource) GetWorklist(
	ctx context.Context, id int64, involvesMe bool,
) (worklistapi.WorklistResponse, error) {
	httpRequest, err := generated.NewGetWorklistRequest(ctx, "/api/v1", &generated.GetWorklistRequestOptions{
		PathParams: &generated.GetWorklistPath{ID: id},
		Query:      &generated.GetWorklistQuery{InvolvesMe: new(involvesMe)},
	})
	if err != nil {
		return worklistapi.WorklistResponse{}, err
	}
	var response worklistapi.WorklistResponse
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &response); err != nil {
		return worklistapi.WorklistResponse{}, err
	}
	return response, nil
}

func (s *HubProviderSource) ListWorklists(
	ctx context.Context, includeDismissed bool,
) ([]worklistapi.WorklistSummaryResponse, error) {
	httpRequest, err := generated.NewListWorklistsRequest(ctx, "/api/v1", &generated.ListWorklistsRequestOptions{Query: &generated.ListWorklistsQuery{IncludeDismissed: new(includeDismissed)}})
	if err != nil {
		return nil, err
	}
	var response worklistapi.ListWorklistsResponse
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &response); err != nil {
		return nil, err
	}
	return response.Worklists, nil
}

func (s *HubProviderSource) DismissWorklist(
	ctx context.Context, id int64,
) (worklistapi.WorklistSummaryResponse, error) {
	httpRequest, err := generated.NewDismissWorklistRequest(ctx, "/api/v1", &generated.DismissWorklistRequestOptions{PathParams: &generated.DismissWorklistPath{ID: id}})
	if err != nil {
		return worklistapi.WorklistSummaryResponse{}, err
	}
	var response worklistapi.WorklistSummaryResponse
	if err := s.exchangeMutation(ctx, federationauth.ScopeProviderWrite, httpRequest, &response); err != nil {
		return worklistapi.WorklistSummaryResponse{}, err
	}
	return response, nil
}

func (s *HubProviderSource) ClearWorklistMarks(
	ctx context.Context, id int64,
) (mcpserver.WorklistMarksCleared, error) {
	httpRequest, err := generated.NewFederationClearWorklistMarksRequest(ctx, "/api/v1", &generated.FederationClearWorklistMarksRequestOptions{PathParams: &generated.FederationClearWorklistMarksPath{ID: id}})
	if err != nil {
		return mcpserver.WorklistMarksCleared{}, err
	}
	var response mcpserver.WorklistMarksCleared
	if err := s.exchangeMutation(ctx, federationauth.ScopeProviderWrite, httpRequest, &response); err != nil {
		return mcpserver.WorklistMarksCleared{}, err
	}
	return response, nil
}
