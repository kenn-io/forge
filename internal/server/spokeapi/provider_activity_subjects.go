package spokeapi

import (
	"cmp"
	"context"
	"strconv"

	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/fleet"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/platform"
)

type FederationUnassignedActivitySubjectsResponse struct {
	Subjects []FederationActivitySubjectIdentity `json:"subjects" nullable:"false"`
}

type FederationActivityRepositoryIdentity struct {
	Provider     string                 `json:"provider"`
	PlatformHost string                 `json:"platform_host"`
	Key          platform.RepositoryKey `json:"-" repokey:"platform_repo_id,bitbucket_repository_uuid"`
}

func (r FederationActivityRepositoryIdentity) MarshalJSON() ([]byte, error) {
	type plain FederationActivityRepositoryIdentity
	return platform.MarshalKeyedJSON(plain(r))
}

func (r *FederationActivityRepositoryIdentity) UnmarshalJSON(data []byte) error {
	type plain FederationActivityRepositoryIdentity
	return platform.UnmarshalKeyedJSON(data, (*plain)(r))
}

type FederationActivitySubjectIdentity struct {
	Repository FederationActivityRepositoryIdentity `json:"repository"`
	ItemType   string                               `json:"item_type"`
	ItemNumber int                                  `json:"item_number"`
}

func (identity FederationActivitySubjectIdentity) Provider() providerplane.ItemIdentity {
	return providerplane.ItemIdentity{
		Repository: platform.RepositoryIdentity{
			Provider:     identity.Repository.Provider,
			PlatformHost: identity.Repository.PlatformHost,
			Key:          identity.Repository.Key,
		},
		ItemType: identity.ItemType, ItemNumber: identity.ItemNumber,
	}
}

func WorkspaceActivitySubjectIdentities(
	snapshot workspaceapi.WorkspaceSubjectSnapshot,
	repositories map[int64]platform.RepositoryIdentity,
) (map[db.WorkspaceSubjectKey]providerplane.ItemIdentity, []providerplane.ItemIdentity) {
	capacity := len(snapshot.Subjects) + len(snapshot.OwnReferences)
	byKey := make(map[db.WorkspaceSubjectKey]providerplane.ItemIdentity, capacity)
	identities := make([]providerplane.ItemIdentity, 0, capacity)
	seen := make(map[providerplane.ItemIdentity]struct{}, capacity)
	appendIdentity := func(key db.WorkspaceSubjectKey, repository platform.RepositoryIdentity) {
		itemType := "pr"
		if key.ItemType == db.WorkspaceItemTypeIssue {
			itemType = "issue"
		}
		identity := providerplane.ItemIdentity{
			Repository: repository,
			ItemType:   itemType,
			ItemNumber: key.ItemNumber,
		}.Canonical()
		if !identity.Valid() {
			return
		}
		byKey[key] = identity
		if _, ok := seen[identity]; ok {
			return
		}
		seen[identity] = struct{}{}
		identities = append(identities, identity)
	}
	for key := range snapshot.Subjects {
		appendIdentity(key, repositories[key.RepoID])
	}
	for key := range snapshot.OwnReferences {
		if _, ok := byKey[key]; ok {
			continue
		}
		appendIdentity(key, repositories[key.RepoID])
	}
	return byKey, identities
}

// FilterActivitySubjectsByIdentity keeps the listed subjects when keep is true,
// and every other subject when it is false.
func FilterActivitySubjectsByIdentity(
	snapshot *workspaceapi.WorkspaceSubjectSnapshot,
	identitiesByKey map[db.WorkspaceSubjectKey]providerplane.ItemIdentity,
	listed []providerplane.ItemIdentity,
	keep bool,
) {
	matched := make(map[providerplane.ItemIdentity]struct{}, len(listed))
	for _, identity := range listed {
		matched[identity.Canonical()] = struct{}{}
	}
	for key := range snapshot.Subjects {
		if _, ok := matched[identitiesByKey[key]]; ok != keep {
			delete(snapshot.Subjects, key)
		}
	}
	for key := range snapshot.OwnReferences {
		if _, ok := matched[identitiesByKey[key]]; ok != keep {
			delete(snapshot.OwnReferences, key)
		}
	}
}

// ApplyHubActivitySubjectState applies the hub's repository privacy, title, state, and
// author to every subject and its draft and merge queue state to pull request subjects.
// A field the hub does not report keeps its local value. A spoke can hold a
// workspace for an item it has no current local row for, so only the hub
// knows those facts.
func (s *HubProviderSource) ApplyHubActivitySubjectState(
	ctx context.Context,
	snapshot *workspaceapi.WorkspaceSubjectSnapshot,
	identitiesByKey map[db.WorkspaceSubjectKey]providerplane.ItemIdentity,
) error {
	keys := make([]db.WorkspaceSubjectKey, 0, len(snapshot.Subjects))
	workspaces := make([]fleet.RawWorkspace, 0, len(snapshot.Subjects))
	for key := range snapshot.Subjects {
		identity, ok := identitiesByKey[key]
		if !ok {
			continue
		}
		workspaces = append(workspaces, fleet.RawWorkspace{
			ID: strconv.Itoa(len(keys)),
			Repository: fleet.RepositoryIdentity{
				Provider:     identity.Repository.Provider,
				PlatformHost: identity.Repository.PlatformHost,
				Key:          identity.Repository.Key,
			},
			ItemType: key.ItemType, ItemNumber: key.ItemNumber,
		})
		keys = append(keys, key)
	}
	if len(workspaces) == 0 {
		return nil
	}
	enriched, err := s.WorkspaceProviderState(ctx, workspaces)
	if err != nil {
		return err
	}
	for index, workspace := range enriched {
		activity := snapshot.Subjects[keys[index]]
		if workspace.RepoPrivate != nil {
			activity.Subject.RepoPrivate = workspace.RepoPrivate
		}
		// These decide the search and the State, Bots, and author filters; the hub owns them.
		if workspace.MRTitle != nil {
			activity.Subject.Title = *workspace.MRTitle
		}
		if workspace.MRState != nil {
			activity.Subject.State = *workspace.MRState
		}
		if workspace.ItemAuthor != nil && (*workspace.ItemAuthor != activity.Subject.AuthorID || workspace.ItemAuthorDisplayName != nil) {
			activity.Subject.AuthorID = *workspace.ItemAuthor
			activity.Subject.Author = *cmp.Or(workspace.ItemAuthorDisplayName, workspace.ItemAuthor)
		}
		if keys[index].ItemType == db.WorkspaceItemTypePullRequest && workspace.MRIsDraft != nil {
			activity.Subject.IsDraft = *workspace.MRIsDraft
		}
		if keys[index].ItemType == db.WorkspaceItemTypePullRequest &&
			(workspace.MRMergeQueued != nil || workspace.MRDeferredMergePending != nil) {
			// The hub's view: in its merge queue, or waiting to merge after CI.
			activity.Subject.IsMergeQueued = workspace.MRMergeQueued != nil && *workspace.MRMergeQueued ||
				workspace.MRDeferredMergePending != nil && *workspace.MRDeferredMergePending
		}
		snapshot.Subjects[keys[index]] = activity
	}
	return nil
}

// ListGitHubTeamMembers asks the hub for the cached member roster of a GitHub team.
func (s *HubProviderSource) ListGitHubTeamMembers(
	ctx context.Context, org, slug string,
) ([]generated.GithubTeamMember, error) {
	httpRequest, err := generated.NewListGithubTeamMembersRequest(ctx, "/api/v1", &generated.ListGithubTeamMembersRequestOptions{
		PathParams: &generated.ListGithubTeamMembersPath{Slug: slug},
		Query:      &generated.ListGithubTeamMembersQuery{Org: org},
	})
	if err != nil {
		return nil, err
	}
	var resp generated.GithubTeamMembersResponse
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &resp); err != nil {
		return nil, err
	}
	return resp.Members, nil
}

// ListGitHubOrgMembers asks the hub for the cached member roster of a GitHub organization.
func (s *HubProviderSource) ListGitHubOrgMembers(
	ctx context.Context, org string,
) ([]generated.GithubTeamMember, error) {
	httpRequest, err := generated.NewListGithubOrgMembersRequest(ctx, "/api/v1", &generated.ListGithubOrgMembersRequestOptions{
		Query: &generated.ListGithubOrgMembersQuery{Org: org},
	})
	if err != nil {
		return nil, err
	}
	var resp generated.GithubTeamMembersResponse
	if err := s.exchange(ctx, federationauth.ScopeProviderRead, httpRequest, &resp); err != nil {
		return nil, err
	}
	return resp.Members, nil
}
