package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/fleet"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/spokeapi"
)

type federationWorkspaceProviderStateRequest struct {
	Workspaces []federationWorkspaceProviderSubject `json:"workspaces" nullable:"false" maxItems:"500"`
}

type federationWorkspaceProviderStateInput struct {
	Body federationWorkspaceProviderStateRequest
}

type federationWorkspaceProviderSubject struct {
	ID                 string                                        `json:"id"`
	Repository         spokeapi.FederationActivityRepositoryIdentity `json:"repository"`
	ItemType           string                                        `json:"item_type"`
	ItemNumber         int                                           `json:"item_number"`
	AssociatedPRNumber *int                                          `json:"associated_pr_number,omitempty"`
}

type federationWorkspaceProviderStateResponse struct {
	Workspaces []federationWorkspaceProviderState `json:"workspaces" nullable:"false"`
}

type federationWorkspaceProviderState struct {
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

type federationWorkspaceProviderStateOutput = httpapi.BodyOutput[federationWorkspaceProviderStateResponse]

func (s *Server) registerProviderWorkspaceStateAPI(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "federation-query-workspace-provider-state",
		Method:      http.MethodPost,
		Path:        "/federation/provider/workspace-state/query",
		Summary:     "Read hub provider state for a spoke's workspaces",
		Tags:        []string{"Fleet"},
	}, s.federationQueryWorkspaceProviderState)
}

// federationQueryWorkspaceProviderState lets a spoke pull the provider state
// for its own workspaces. It applies the same enrichment the hub uses for
// member snapshots, so a spoke the hub cannot reach still sees its PR state.
func (s *Server) federationQueryWorkspaceProviderState(
	ctx context.Context,
	input *federationWorkspaceProviderStateInput,
) (*federationWorkspaceProviderStateOutput, error) {
	workspaces := make([]fleet.RawWorkspace, 0, len(input.Body.Workspaces))
	for _, subject := range input.Body.Workspaces {
		if strings.TrimSpace(subject.ID) == "" {
			return nil, httpapi.Validation("body.workspaces", "each workspace must have an id")
		}
		workspaces = append(workspaces, fleet.RawWorkspace{
			ID: subject.ID,
			Repository: fleet.RepositoryIdentity{
				Provider:     subject.Repository.Provider,
				PlatformHost: subject.Repository.PlatformHost,
				Key:          subject.Repository.Key,
			},
			ItemType: subject.ItemType, ItemNumber: subject.ItemNumber,
			AssociatedPRNumber: subject.AssociatedPRNumber,
		})
	}
	enriched, err := fleet.EnrichProviderState(
		ctx, s.db, fleet.NeutralSnapshot{Workspaces: workspaces}, s.deferredMergeInFlight,
	)
	if err != nil {
		return nil, httpapi.Internal("query workspace provider state failed")
	}
	states, err := s.workspaceProviderStates(ctx, enriched.Workspaces)
	if err != nil {
		return nil, httpapi.Internal("query workspace provider state failed")
	}
	return &federationWorkspaceProviderStateOutput{Body: federationWorkspaceProviderStateResponse{
		Workspaces: states,
	}}, nil
}

// workspaceProviderStates converts enriched workspaces to their wire form and
// names the Bitbucket Cloud accounts that authored their items.
func (s *Server) workspaceProviderStates(
	ctx context.Context, workspaces []fleet.RawWorkspace,
) ([]federationWorkspaceProviderState, error) {
	authors := make([]string, 0, len(workspaces))
	for _, workspace := range workspaces {
		if workspace.ItemAuthor != nil {
			authors = append(authors, *workspace.ItemAuthor)
		}
	}
	names, err := s.db.BitbucketDisplayNames(ctx, authors)
	if err != nil {
		return nil, err
	}
	states := make([]federationWorkspaceProviderState, 0, len(workspaces))
	for _, workspace := range workspaces {
		var authorName *string
		if workspace.ItemAuthor != nil {
			if name, ok := names[*workspace.ItemAuthor]; ok {
				authorName = &name
			}
		}
		states = append(states, federationWorkspaceProviderState{
			ID:                    workspace.ID,
			RepoPrivate:           workspace.RepoPrivate,
			ItemLastActivityAt:    workspace.ItemLastActivityAt,
			ItemAuthor:            workspace.ItemAuthor,
			ItemAuthorDisplayName: authorName,
			MRTitle:               workspace.MRTitle, MRState: workspace.MRState,
			MRIsDraft: workspace.MRIsDraft, MRCIStatus: workspace.MRCIStatus,
			MRMergeQueued:    workspace.MRMergeQueued,
			MRReviewDecision: workspace.MRReviewDecision,
			MRAdditions:      workspace.MRAdditions, MRDeletions: workspace.MRDeletions,
			MRDeferredMergePending: workspace.MRDeferredMergePending,
			MRAutoMergeEnabled:     workspace.MRAutoMergeEnabled,
			MRAutoMergeEnabledBy:   workspace.MRAutoMergeEnabledBy,
			MRMergeableState:       workspace.MRMergeableState,
			MRCommentCount:         workspace.MRCommentCount,
			MRChecks:               workspace.MRChecks,
		})
	}
	return states, nil
}

// deferredMergeInFlight reports a pull request the deferred merge worker is
// holding for CI.
func (s *Server) deferredMergeInFlight(repo db.Repo, number int) bool {
	return s.pullAPI != nil && s.pullAPI.DeferredMergeInFlight(repo, number)
}
