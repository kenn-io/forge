package issueapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"go.kenn.io/forge/internal/platformdb"

	gh "github.com/google/go-github/v93/github"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/httpapi"
)

func (s *Handler) postIssueComment(ctx context.Context, input *postIssueCommentInput) (*postIssueCommentOutput, error) {
	if strings.TrimSpace(input.Body.Body) == "" {
		return nil, httpapi.Validation("body.body", "comment body must not be empty")
	}
	repo, err := s.resolver.RequireRouteCapability(
		ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, capabilityCommentMutation,
	)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityCommentMutation); err != nil {
		return nil, err
	}
	issueID, err := s.lookupIssueID(ctx, repo.Row(), input.Number)
	if err != nil {
		return nil, err
	}
	mutator, err := s.syncer.CommentMutator(httpapi.ProviderKind(repo.Repo), httpapi.ProviderHost(repo.Repo))
	if err != nil {
		return nil, httpapi.UnsupportedCapability(repo.Repo, capabilityCommentMutation)
	}
	providerEvent, err := mutator.CreateIssueComment(ctx, httpapi.PlatformRepoRef(repo.Repo), input.Number, input.Body.Body)
	if err != nil {
		return nil, httpapi.ProviderCallProblemWithDetail(
			err, string(httpapi.ProviderKind(repo.Repo)), httpapi.ProviderHost(repo.Repo),
			"create comment on provider failed",
		)
	}
	event := platformdb.DBIssueEvent(issueID, providerEvent)
	// Preserve the established best-effort local write: provider success is
	// authoritative and the next detail sync can recover a failed cache write.
	_ = s.db.AddPostedIssueComment(ctx, event)
	return &postIssueCommentOutput{Status: http.StatusCreated, Body: event}, nil
}

func (s *Handler) reactComment(ctx context.Context, input *reactCommentInput) (*reactCommentOutput, error) {
	repo, err := s.resolver.RequireRouteCapability(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, capabilityCommentReaction)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityCommentReaction); err != nil {
		return nil, err
	}
	issueID, err := s.lookupIssueID(ctx, repo.Row(), input.Number)
	if err != nil {
		return nil, err
	}
	reactor, err := s.syncer.CommentReactor(httpapi.ProviderKind(repo.Repo), httpapi.ProviderHost(repo.Repo))
	if err != nil {
		return nil, httpapi.UnsupportedCapability(repo.Repo, capabilityCommentReaction)
	}
	exists, err := s.db.IssueCommentEventExists(ctx, issueID, input.CommentID)
	if err != nil {
		return nil, httpapi.Internal("validate comment target failed")
	}
	if !exists {
		return nil, httpapi.NotFound(httpapi.CodeCommentNotFound, "comment not found for issue", nil)
	}
	if err := reactor.ReactToComment(ctx, httpapi.PlatformRepoRef(repo.Repo), input.CommentID, input.Body.Content); err != nil {
		return nil, httpapi.ProviderMutationProblem(err, string(httpapi.ProviderKind(repo.Repo)), httpapi.ProviderHost(repo.Repo))
	}
	return &reactCommentOutput{Status: http.StatusNoContent}, nil
}

func (s *Handler) editIssueComment(ctx context.Context, input *editIssueCommentInput) (*editIssueCommentOutput, error) {
	if strings.TrimSpace(input.Body.Body) == "" {
		return nil, httpapi.Validation("body.body", "comment body must not be empty")
	}
	repo, err := s.resolver.RequireRouteCapability(
		ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, capabilityCommentMutation,
	)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityCommentMutation); err != nil {
		return nil, err
	}
	issueID, err := s.lookupIssueID(ctx, repo.Row(), input.Number)
	if err != nil {
		return nil, err
	}
	mutator, err := s.syncer.CommentMutator(httpapi.ProviderKind(repo.Repo), httpapi.ProviderHost(repo.Repo))
	if err != nil {
		return nil, httpapi.UnsupportedCapability(repo.Repo, capabilityCommentMutation)
	}
	exists, err := s.db.IssueCommentEventExists(ctx, issueID, input.CommentID)
	if err != nil {
		return nil, httpapi.Internal("validate comment target failed")
	}
	if !exists {
		return nil, httpapi.NotFound(httpapi.CodeCommentNotFound, "comment not found for issue", nil)
	}
	providerEvent, err := mutator.EditIssueComment(
		ctx, httpapi.PlatformRepoRef(repo.Repo), input.Number, input.CommentID, input.Body.Body,
	)
	if err != nil {
		return nil, httpapi.ProviderCallProblemWithDetail(
			err, string(httpapi.ProviderKind(repo.Repo)), httpapi.ProviderHost(repo.Repo),
			"edit comment on provider failed",
		)
	}
	providerEvent.IssueNumber = input.Number
	event := platformdb.DBIssueEvent(issueID, providerEvent)
	existingEvents, err := s.db.ListIssueEvents(ctx, issueID)
	if err != nil {
		return nil, httpapi.Internal("load existing comment metadata failed")
	}
	for _, existing := range existingEvents {
		if existing.EventType == "issue_comment" && existing.PlatformID != nil &&
			*existing.PlatformID == input.CommentID {
			event.MetadataJSON = platformdb.PreserveProviderHiddenMetadata(
				existing.MetadataJSON, event.MetadataJSON,
			)
			break
		}
	}
	if err := s.db.UpsertIssueEvents(ctx, []db.IssueEvent{event}); err != nil {
		return nil, httpapi.Internal("persist edited comment failed")
	}
	return &editIssueCommentOutput{Body: event}, nil
}

func (s *Handler) deleteIssueComment(ctx context.Context, input *deleteIssueCommentInput) (*deleteIssueCommentOutput, error) {
	repo, err := s.resolver.RequireRouteCapability(
		ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, capabilityCommentMutation,
	)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityCommentMutation); err != nil {
		return nil, err
	}
	issueID, err := s.lookupIssueID(ctx, repo.Row(), input.Number)
	if err != nil {
		return nil, err
	}
	mutator, err := s.syncer.CommentMutator(httpapi.ProviderKind(repo.Repo), httpapi.ProviderHost(repo.Repo))
	if err != nil {
		return nil, httpapi.UnsupportedCapability(repo.Repo, capabilityCommentMutation)
	}
	exists, err := s.db.IssueCommentEventExists(ctx, issueID, input.CommentID)
	if err != nil {
		return nil, httpapi.Internal("validate comment target failed")
	}
	if !exists {
		return nil, httpapi.NotFound(httpapi.CodeCommentNotFound, "comment not found for issue", nil)
	}
	if err := mutator.DeleteIssueComment(ctx, httpapi.PlatformRepoRef(repo.Repo), input.Number, input.CommentID); err != nil {
		return nil, httpapi.ProviderCallProblemWithDetail(
			err, string(httpapi.ProviderKind(repo.Repo)), httpapi.ProviderHost(repo.Repo),
			"delete comment on provider failed",
		)
	}
	return &deleteIssueCommentOutput{Status: http.StatusNoContent}, nil
}

func (s *Handler) lookupIssueID(ctx context.Context, repo *db.Repo, number int) (int64, error) {
	issue, err := s.requireVisibleIssue(ctx, repo, number)
	if err != nil {
		return 0, err
	}
	return issue.ID, nil
}

func (s *Handler) requireVisibleIssue(
	ctx context.Context,
	repo *db.Repo,
	number int,
) (*db.Issue, error) {
	issue, err := s.db.GetVisibleIssueByRepoIDAndNumber(ctx, repo.ID, number)
	if err != nil {
		return nil, httpapi.Internal("get issue failed: " + err.Error())
	}
	if issue == nil {
		return nil, httpapi.NotFound(
			httpapi.CodeIssueNotFound,
			fmt.Sprintf("issue %s/%s#%d on %s not found", repo.Owner, repo.Name, number, repo.PlatformHost),
			nil,
		)
	}
	return issue, nil
}

// writeIssueLabels replaces an issue's labels. Callers hold the item's labels
// lock.
func (s *Handler) writeIssueLabels(ctx context.Context, input *setIssueLabelsInput, checkCatalog []string) (*setLabelsOutput, error) {
	repo, issue, names, err := s.resolveRequestedLabelNames(
		ctx, input.Provider, input.PlatformHost, input.Owner, input.Name,
		input.Number, input.Body.LabelNames(), checkCatalog,
	)
	if err != nil {
		return nil, err
	}
	if s.syncer == nil {
		return nil, httpapi.UnsupportedCapability(*repo, capabilityLabelMutation)
	}
	mutator, err := s.syncer.LabelMutator(httpapi.ProviderKind(*repo), httpapi.ProviderHost(*repo))
	if err != nil {
		return nil, httpapi.UnsupportedCapability(*repo, capabilityLabelMutation)
	}
	providerLabels, err := mutator.SetIssueLabels(ctx, httpapi.PlatformRepoRef(*repo), input.Number, names)
	if err != nil {
		return nil, httpapi.ProviderCallProblemWithDetail(
			err, string(httpapi.ProviderKind(*repo)), httpapi.ProviderHost(*repo), "provider API error: "+err.Error(),
		)
	}
	labels := platformdb.DBLabels(providerLabels, time.Now().UTC())
	if err := s.db.ReplaceIssueLabels(ctx, repo.ID, issue.ID, labels); err != nil {
		return nil, httpapi.Internal("save issue labels failed")
	}
	stored, err := s.db.GetVisibleIssueByRepoIDAndNumber(ctx, repo.ID, input.Number)
	if err != nil || stored == nil {
		return nil, httpapi.Internal("get issue failed")
	}
	return &setLabelsOutput{Body: httpapi.ItemLabelsResponse{Labels: stored.Labels}}, nil
}

func (s *Handler) resolveRequestedLabelNames(
	ctx context.Context,
	provider, platformHost, owner, name string,
	number int,
	names, checkCatalog []string,
) (*db.Repo, *db.Issue, []string, error) {
	repo, err := s.resolver.LookupRoute(ctx, provider, platformHost, owner, name)
	if err != nil {
		return nil, nil, nil, httpapi.ProviderRouteLookupError(err)
	}
	caps := s.resolver.CapabilitiesForRepo(repo.Repo)
	if !httpapi.CapabilityEnabled(caps, capabilityReadLabels) {
		return nil, nil, nil, httpapi.UnsupportedCapability(repo.Repo, capabilityReadLabels)
	}
	if !httpapi.CapabilityEnabled(caps, capabilityLabelMutation) {
		return nil, nil, nil, httpapi.UnsupportedCapability(repo.Repo, capabilityLabelMutation)
	}
	issue, err := s.requireVisibleIssue(ctx, repo.Row(), number)
	if err != nil {
		return nil, nil, nil, err
	}
	if names == nil {
		return nil, nil, nil, httpapi.Validation("body.labels", "labels must be an array")
	}
	catalog, freshness, err := s.db.ListRepoLabelCatalog(ctx, repo.ID)
	if err != nil {
		return nil, nil, nil, httpapi.Internal("list repo labels failed")
	}
	if labelCatalogStale(freshness, time.Now().UTC()) && s.syncer != nil {
		_ = s.syncer.RefreshRepoLabelCatalog(ctx, repo.Repo)
		catalog, _, err = s.db.ListRepoLabelCatalog(ctx, repo.ID)
		if err != nil {
			return nil, nil, nil, httpapi.Internal("list repo labels failed")
		}
	}
	catalogByName := make(map[string]struct{}, len(catalog))
	for _, label := range catalog {
		catalogByName[label.Name] = struct{}{}
	}
	seen := make(map[string]struct{}, len(names))
	resolved := make([]string, 0, len(names))
	for _, raw := range names {
		label := strings.TrimSpace(raw)
		if label == "" {
			return nil, nil, nil, httpapi.Validation("body.labels", "label names must not be empty")
		}
		if _, ok := seen[label]; ok {
			return nil, nil, nil, httpapi.Validation("body.labels", fmt.Sprintf("duplicate label %q", label))
		}
		seen[label] = struct{}{}
		resolved = append(resolved, label)
	}
	// PATCH carries forward provider labels that may not be in the catalog yet.
	for _, raw := range checkCatalog {
		label := strings.TrimSpace(raw)
		if label == "" {
			continue
		}
		if _, ok := catalogByName[label]; !ok {
			return nil, nil, nil, httpapi.NewProblem(
				http.StatusBadRequest, httpapi.CodeValidationError,
				fmt.Sprintf("label %q is not in the repository label catalog", label),
				map[string]any{"field": "body.labels", "label": label},
			)
		}
	}
	return repo.Row(), issue, resolved, nil
}

// writeIssueAssignees replaces an issue's assignees. Callers hold the item's
// assignees lock.
func (s *Handler) writeIssueAssignees(ctx context.Context, input *setIssueAssigneesInput) (*setAssigneesOutput, error) {
	repo, names, err := s.resolveAssignees(
		ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.Body.Assignees,
	)
	if err != nil {
		return nil, err
	}
	issue, err := s.requireVisibleIssue(ctx, repo, input.Number)
	if err != nil {
		return nil, err
	}
	mutator, err := s.syncer.AssigneeMutator(httpapi.ProviderKind(*repo), httpapi.ProviderHost(*repo))
	if err != nil {
		return nil, httpapi.UnsupportedCapability(*repo, capabilityAssigneeMutation)
	}
	assignees, err := mutator.SetIssueAssignees(ctx, httpapi.PlatformRepoRef(*repo), input.Number, names)
	if err != nil {
		return nil, httpapi.ProviderCallProblemWithDetail(
			err, string(httpapi.ProviderKind(*repo)), httpapi.ProviderHost(*repo), "provider API error: "+err.Error(),
		)
	}
	if err := s.db.UpdateIssueAssignees(ctx, repo.ID, issue.ID, assignees); err != nil {
		return nil, httpapi.Internal("save issue assignees failed")
	}
	return &setAssigneesOutput{Body: httpapi.ItemAssigneesResponse{Assignees: emptyIfNil(assignees)}}, nil
}

func (s *Handler) resolveAssignees(
	ctx context.Context,
	provider, platformHost, owner, name string,
	raw *[]string,
) (*db.Repo, []string, error) {
	repo, err := s.resolver.RequireRouteCapability(
		ctx, provider, platformHost, owner, name, capabilityAssigneeMutation,
	)
	if err != nil {
		return nil, nil, err
	}
	if s.syncer == nil {
		return nil, nil, httpapi.UnsupportedCapability(repo.Repo, capabilityAssigneeMutation)
	}
	if raw == nil {
		return nil, nil, httpapi.Validation("body.assignees", "value must be an array of usernames")
	}
	seen := make(map[string]struct{}, len(*raw))
	resolved := make([]string, 0, len(*raw))
	for _, value := range *raw {
		username := strings.TrimSpace(value)
		if username == "" {
			return nil, nil, httpapi.Validation("body.assignees", "usernames must not be empty")
		}
		key := strings.ToLower(username)
		if _, ok := seen[key]; ok {
			return nil, nil, httpapi.Validation("body.assignees", fmt.Sprintf("duplicate username %q", username))
		}
		seen[key] = struct{}{}
		resolved = append(resolved, username)
	}
	return repo.Row(), resolved, nil
}

func (s *Handler) setIssueGitHubState(ctx context.Context, input *githubStateInput) (*githubStateOutput, error) {
	if input.Body.State != "open" && input.Body.State != "closed" {
		return nil, httpapi.Validation("body.state", "state must be 'open' or 'closed'", "open", "closed")
	}
	repo, err := s.resolver.RequireRouteCapability(
		ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, capabilityStateMutation,
	)
	if err != nil {
		return nil, err
	}
	issue, err := s.requireVisibleIssue(ctx, repo.Row(), input.Number)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityStateMutation); err != nil {
		return nil, err
	}
	mutator, err := s.syncer.StateMutator(httpapi.ProviderKind(repo.Repo), httpapi.ProviderHost(repo.Repo))
	if err != nil {
		return nil, httpapi.UnsupportedCapability(repo.Repo, capabilityStateMutation)
	}
	updated, err := mutator.SetIssueState(ctx, httpapi.PlatformRepoRef(repo.Repo), input.Number, input.Body.State)
	if err != nil {
		if githubError, ok := errors.AsType[*gh.ErrorResponse](err); ok && githubError != nil && githubError.Response != nil &&
			githubError.Response.StatusCode == http.StatusUnprocessableEntity {
			client, clientErr := s.syncer.ClientForHost(repo.PlatformHost)
			if clientErr != nil {
				return nil, httpapi.ProviderCallProblemWithDetail(
					clientErr, string(httpapi.ProviderKind(repo.Repo)), httpapi.ProviderHost(repo.Repo),
					"GitHub API error: "+err.Error(),
				)
			}
			githubIssue, fetchErr := client.GetIssue(ctx, input.Owner, input.Name, input.Number)
			if fetchErr == nil {
				if githubIssue == nil {
					return nil, httpapi.Upstream("GitHub API returned no issue", string(httpapi.ProviderKind(repo.Repo)), httpapi.ProviderHost(repo.Repo))
				}
				normalized, normalizeErr := ghclient.NormalizeIssue(repo.ID, githubIssue)
				if normalizeErr != nil {
					return nil, httpapi.Upstream("GitHub API error: "+normalizeErr.Error(), string(httpapi.ProviderKind(repo.Repo)), httpapi.ProviderHost(repo.Repo))
				}
				_, _ = s.db.UpsertIssue(ctx, normalized)
				s.markClosedLinkedNotificationsDone(ctx)
				if githubIssue.GetState() == input.Body.State {
					output := &githubStateOutput{}
					output.Body.State = input.Body.State
					return output, nil
				}
			}
		}
		return nil, httpapi.ProviderCallProblemWithDetail(
			err, string(httpapi.ProviderKind(repo.Repo)), httpapi.ProviderHost(repo.Repo), "GitHub API error: "+err.Error(),
		)
	}
	var closedAt *time.Time
	if input.Body.State == "closed" {
		now := s.now().UTC()
		closedAt = &now
		// Reports credit a closer only at the exact stored close time.
		if updated.ClosedBy != "" && updated.ClosedAt != nil {
			closedAt = updated.ClosedAt
		}
	}
	if err := s.db.UpdateIssueState(ctx, repo.ID, issue.Number, input.Body.State, updated.UpdatedAt, closedAt); err != nil {
		return nil, httpapi.Internal("update issue state: " + err.Error())
	}
	if input.Body.State == "closed" {
		// The issue is closed either way, and the next refresh records the closer.
		if err := s.syncer.RecordIssueCloser(ctx, issue.ID, updated); err != nil {
			slog.Warn("record issue closer after state change",
				"repo_id", repo.ID, "number", issue.Number, "err", err)
		}
		s.markClosedLinkedNotificationsDone(ctx)
	}
	output := &githubStateOutput{}
	output.Body.State = input.Body.State
	return output, nil
}
