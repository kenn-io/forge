package issueapi

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/platform"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
)

func (s *Handler) listIssues(ctx context.Context, input *listIssuesInput) (*listIssuesOutput, error) {
	query := ListQuery{
		Numbers: input.Numbers,
		Repo:    input.Repo, State: input.State, Starred: input.Starred,
		InvolvesMe: input.InvolvesMe, Unassigned: input.Unassigned, ReferencedByPR: input.ReferencedByPR,
		NotInvolvesMe: input.NotInvolvesMe, Assigned: input.Assigned, NotReferencedByPR: input.NotReferencedByPR,
		Labels: input.Labels, ExcludeLabels: input.ExcludeLabels, HideBots: input.HideBots,
		HasWorkspace: input.HasWorkspace, NoWorkspace: input.NoWorkspace,
		Text: input.Q, TitleContains: input.TitleContains, Semantic: input.Semantic, Assignee: input.Assignee, Limit: input.Limit, Offset: input.Offset,
	}
	var rows []IssueResponse
	var err error
	if _, federationRequest := federationauth.PrincipalFromContext(ctx); federationRequest {
		rows, err = s.ListProviderService(ctx, query)
	} else {
		rows, err = s.ListService(ctx, query)
	}
	if err != nil {
		return nil, err
	}
	return &listIssuesOutput{Body: rows}, nil
}

func (s *Handler) listIssuesRouteCore(
	ctx context.Context, input *listIssuesInput, items []db.RepoItemNumber,
) (*listIssuesOutput, error) {
	if input.Semantic {
		return s.listIssuesByMeaning(ctx, input, items)
	}
	if input.State != "" && input.State != "open" && input.State != "closed" && input.State != "all" {
		return nil, httpapi.Validation("query.state", "state must be one of: open, closed, all", "open", "closed", "all")
	}
	if hasInvalidRepoFilter(input.Repo) {
		return nil, httpapi.Validation("query.repo", "repo filter must be provider|platform_host/repo_path")
	}
	snapshot := workspaceapi.WorkspaceSubjectSnapshot{
		OwnReferences: map[db.WorkspaceSubjectKey]workspaceapi.WorkspaceRef{},
		Subjects:      map[db.WorkspaceSubjectKey]workspaceapi.SubjectActivity{},
	}
	var err error
	if s.workspaceSubjects != nil {
		snapshot, err = s.workspaceSubjects(ctx)
		if err != nil {
			return nil, httpapi.Internal("load workspace activity failed")
		}
	}
	var overrides []db.ItemActivityOverride
	workspaceRecency := s.ConfigSnapshot().UseWorkspaceActivityForRecency
	if workspaceRecency {
		overrides = make([]db.ItemActivityOverride, 0, len(snapshot.Subjects))
		for key, activity := range snapshot.Subjects {
			if key.ItemType == db.WorkspaceItemTypeIssue && activity.ActivityAt != nil {
				overrides = append(overrides, db.ItemActivityOverride{
					RepoID: key.RepoID, ItemNumber: key.ItemNumber, ActivityAt: *activity.ActivityAt,
				})
			}
		}
	}
	repos, err := s.lookupRepoMap(ctx)
	if err != nil {
		return nil, httpapi.Internal("repo lookup failed")
	}
	allowedRepoIDs := make([]int64, 0, len(repos))
	for id := range repos {
		allowedRepoIDs = append(allowedRepoIDs, id)
	}
	opts := db.ListIssuesOpts{
		Numbers:        input.Numbers,
		AllowedRepoIDs: allowedRepoIDs,
		State:          input.State, Search: input.Q, TitleContains: input.TitleContains, Starred: input.Starred,
		Unassigned: input.Unassigned && !input.Assigned, Assigned: input.Assigned && !input.Unassigned,
		Assignee: input.Assignee, Limit: input.Limit, Offset: input.Offset,
		RepoFilters:       parseRepoFilters(input.Repo),
		WorkspaceActivity: overrides,
		ReferencedByPR:    input.ReferencedByPR && !input.NotReferencedByPR,
		NotReferencedByPR: input.NotReferencedByPR && !input.ReferencedByPR,
		Labels:            httpapi.TrimNames(input.Labels),
		ExcludeLabels:     httpapi.TrimNames(input.ExcludeLabels),
		HideBots:          input.HideBots,
		HasWorkspace:      input.HasWorkspace && !input.NoWorkspace,
		NoWorkspace:       input.NoWorkspace && !input.HasWorkspace,
		Items:             items,
	}
	if opts.HasWorkspace || opts.NoWorkspace {
		opts.WorkspaceItems = snapshot.IssueItems()
	}
	if input.InvolvesMe != input.NotInvolvesMe {
		opts.ViewerUninvolved = input.NotInvolvesMe
		if s.viewerLogins == nil {
			return nil, httpapi.Internal("authenticated viewer lookup unavailable")
		}
		opts.ViewerLogins, err = s.viewerLogins(ctx, opts.RepoFilters)
		if err != nil {
			return nil, err
		}
	}
	if input.Q != "" && s.resolveSearchTeams != nil {
		if err := s.resolveSearchTeams(ctx, input.Q); err != nil {
			return nil, err
		}
	}
	issues, err := s.db.ListIssues(ctx, opts)
	if err != nil {
		return nil, httpapi.Internal("list issues failed")
	}
	var fields []*string
	out := make([]IssueResponse, 0, len(issues))
	for i, issue := range issues {
		repo := repos[issue.RepoID]
		key := db.WorkspaceSubjectKey{RepoID: issue.RepoID, ItemType: db.WorkspaceItemTypeIssue, ItemNumber: issue.Number}
		var workspaceRef *workspaceapi.WorkspaceRef
		if ref, ok := snapshot.OwnReferences[key]; ok {
			refCopy := ref
			workspaceRef = &refCopy
		}
		response := IssueResponse{
			Issue: issue, Repo: s.resolver.Ref(repo),
			PlatformHost: repo.PlatformHost, RepoOwner: repo.Owner, RepoName: repo.Name,
			Workspace:    workspaceRef,
			DetailLoaded: issue.DetailFetchedAt != nil,
		}
		if activity, ok := snapshot.Subjects[key]; ok && activity.ActivityAt != nil {
			response.LastWorkspaceActivityAt = formatUTCRFC3339(*activity.ActivityAt)
			if workspaceRecency {
				response.WorkspaceRecencyAt = *activity.ActivityAt
			}
		}
		if issue.DetailFetchedAt != nil {
			response.DetailFetchedAt = formatUTCRFC3339(*issue.DetailFetchedAt)
		}
		out = append(out, response)
		if platform.IsBitbucketCloud(repo.Platform, repo.PlatformHost) {
			out[i].AuthorAccountID = issue.Author
			fields = appendIssuePeople(fields, &out[i].Issue)
		}
	}
	if err := s.db.ResolveBitbucketNames(ctx, fields...); err != nil {
		return nil, httpapi.Internal("load issue names failed")
	}
	return &listIssuesOutput{Body: out}, nil
}

func (s *Handler) createIssue(ctx context.Context, input *createIssueInput) (*createIssueOutput, error) {
	title := strings.TrimSpace(input.Body.Title)
	if title == "" {
		return nil, httpapi.Validation("body.title", "issue title must not be empty")
	}
	repo, err := s.resolver.RequireRouteCapability(
		ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, capabilityIssueMutation,
	)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityIssueMutation); err != nil {
		return nil, err
	}
	mutator, err := s.syncer.IssueMutator(httpapi.ProviderKind(repo.Repo), httpapi.ProviderHost(repo.Repo))
	if err != nil {
		return nil, httpapi.UnsupportedCapability(repo.Repo, capabilityIssueMutation)
	}
	providerIssue, err := mutator.CreateIssue(ctx, httpapi.PlatformRepoRef(repo.Repo), title, input.Body.Body)
	if err != nil {
		return nil, httpapi.ProviderMutationProblem(err, string(httpapi.ProviderKind(repo.Repo)), httpapi.ProviderHost(repo.Repo), "the new issue")
	}
	issue := platformdb.DBIssue(repo.ID, providerIssue)
	issueID, err := s.db.UpsertIssue(ctx, issue)
	if err != nil {
		return nil, createIssuePersistenceProblem(repo.Repo)
	}
	if err := s.db.ReplaceIssueLabels(ctx, repo.ID, issueID, issue.Labels); err != nil {
		return nil, createIssuePersistenceProblem(repo.Repo)
	}
	saved, err := s.db.GetIssueByRepoIDAndNumber(ctx, repo.ID, issue.Number)
	if err != nil || saved == nil {
		return nil, createIssuePersistenceProblem(repo.Repo)
	}
	saved.ID = issueID
	response := IssueResponse{
		Issue: *saved, Repo: s.resolver.Ref(repo.Repo),
		PlatformHost: repo.PlatformHost, RepoOwner: repo.Owner, RepoName: repo.Name,
		DetailLoaded: saved.DetailFetchedAt != nil,
	}
	if saved.DetailFetchedAt != nil {
		response.DetailFetchedAt = formatUTCRFC3339(*saved.DetailFetchedAt)
	}
	return &createIssueOutput{Status: http.StatusCreated, Body: response}, nil
}

func createIssuePersistenceProblem(repo db.Repo) error {
	return httpapi.MutationOutcomeUnknown(
		"The provider created the issue, but kenn-forge could not confirm its local state.",
		string(httpapi.ProviderKind(repo)),
		httpapi.ProviderHost(repo),
	)
}

func (s *Handler) getIssue(ctx context.Context, input *issueRepoNumberInput) (*getIssueOutput, error) {
	item := ItemIdentity{
		Provider: input.Provider, PlatformHost: input.PlatformHost,
		Owner: input.Owner, Name: input.Name, Number: input.Number,
	}
	var body IssueDetailResponse
	var err error
	if _, federationRequest := federationauth.PrincipalFromContext(ctx); federationRequest {
		body, err = s.GetProviderService(ctx, item)
	} else {
		body, err = s.GetService(ctx, item)
	}
	if err != nil {
		return nil, err
	}
	return &getIssueOutput{Body: body}, nil
}

func (s *Handler) getIssueRouteCore(ctx context.Context, input *issueRepoNumberInput) (*getIssueOutput, error) {
	repo, err := s.resolver.LookupRoute(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name)
	if err != nil {
		return nil, httpapi.ProviderRouteLookupError(err)
	}
	issue, err := s.db.GetVisibleIssueByRepoIDAndNumber(ctx, repo.ID, input.Number)
	if err != nil {
		return nil, httpapi.Internal("get issue failed")
	}
	if issue == nil {
		return nil, httpapi.NotFound(httpapi.CodeIssueNotFound, "issue not found", nil)
	}
	response, err := s.BuildDetail(ctx, repo.Row(), issue)
	if err != nil {
		return nil, err
	}
	return &getIssueOutput{Body: response}, nil
}

func (s *Handler) BuildDetail(ctx context.Context, repo *db.Repo, issue *db.Issue) (IssueDetailResponse, error) {
	events, err := s.db.ListIssueEvents(ctx, issue.ID)
	if err != nil {
		return IssueDetailResponse{}, httpapi.Internal("list issue events failed")
	}
	if events == nil {
		events = []db.IssueEvent{}
	}
	model := *issue
	if platform.IsBitbucketCloud(repo.Platform, repo.PlatformHost) {
		model.Assignees = slices.Clone(issue.Assignees)
		fields := appendIssuePeople(nil, &model)
		for i := range events {
			fields = append(fields, &events[i].Author)
		}
		if err := s.db.ResolveBitbucketNames(ctx, fields...); err != nil {
			return IssueDetailResponse{}, httpapi.Internal("load issue names failed")
		}
	}
	ref := s.resolver.Ref(*repo)
	operations := s.operations(*repo)
	ref.Operations = &operations
	response := IssueDetailResponse{
		Issue: &model, Events: events, Repo: ref,
		PlatformHost: repo.PlatformHost, RepoOwner: repo.Owner, RepoName: repo.Name,
		DetailLoaded: issue.DetailFetchedAt != nil,
	}
	if issue.DetailFetchedAt != nil {
		response.DetailFetchedAt = formatUTCRFC3339(*issue.DetailFetchedAt)
	}
	if s.workspaceSubjects != nil {
		snapshot, snapshotErr := s.workspaceSubjects(ctx)
		if snapshotErr != nil {
			slog.Warn(
				"load workspace activity for issue detail failed",
				"issue_id", issue.ID, "err", snapshotErr,
			)
		} else {
			key := db.WorkspaceSubjectKey{
				RepoID: repo.ID, ItemType: db.WorkspaceItemTypeIssue, ItemNumber: issue.Number,
			}
			if workspaceRef, ok := snapshot.OwnReferences[key]; ok {
				response.Workspace = &workspaceRef
			}
		}
	}
	return response, nil
}

func (s *Handler) editIssueContent(ctx context.Context, input *editIssueContentInput) (*editIssueContentOutput, error) {
	if input.Body.Title == nil && input.Body.Body == nil {
		return nil, httpapi.Validation("body", "at least one of title or body must be provided")
	}
	if input.Body.Title != nil && strings.TrimSpace(*input.Body.Title) == "" {
		return nil, httpapi.Validation("body.title", "title must not be blank")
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
	mutator, err := s.syncer.IssueContentMutator(httpapi.ProviderKind(repo.Repo), httpapi.ProviderHost(repo.Repo))
	if err != nil {
		return nil, httpapi.UnsupportedCapability(repo.Repo, capabilityStateMutation)
	}
	if input.Body.Body != nil {
		release, err := s.lockDescription(ctx, input, issue)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	updated, err := mutator.EditIssueContent(ctx, httpapi.PlatformRepoRef(repo.Repo), input.Number, input.Body.Title, input.Body.Body)
	if err != nil {
		return nil, httpapi.ProviderActionProblem(err, string(httpapi.ProviderKind(repo.Repo)), httpapi.ProviderHost(repo.Repo), "the issue edit")
	}
	newTitle := issue.Title
	if updated.Title != "" {
		newTitle = updated.Title
	} else if input.Body.Title != nil {
		newTitle = *input.Body.Title
	}
	newBody := issue.Body
	if updated.Body != "" {
		newBody = updated.Body
	} else if input.Body.Body != nil {
		newBody = *input.Body.Body
	}
	updatedAt := issue.UpdatedAt
	if !updated.UpdatedAt.IsZero() {
		updatedAt = updated.UpdatedAt.UTC()
	}
	if err := s.db.UpdateIssueTitleBody(ctx, issue.ID, newTitle, newBody, updatedAt); err != nil {
		return nil, httpapi.Internal("update title/body failed")
	}
	issue, err = s.db.GetVisibleIssueByRepoIDAndNumber(ctx, repo.ID, input.Number)
	if err != nil || issue == nil {
		return nil, httpapi.Internal("re-read issue failed")
	}
	if input.Body.Body != nil {
		issue.Body = newBody // a sync may have stored newer text, which a queued edit must not build on
	}
	response, err := s.BuildDetail(ctx, repo.Row(), issue)
	if err != nil {
		return nil, err
	}
	return &editIssueContentOutput{Body: response}, nil
}

// lockDescription holds the description lock for one write, so it cannot land
// between another edit's read and write. An edit that sends expected_body is
// refused when the provider's description differs from it.
func (s *Handler) lockDescription(
	ctx context.Context, input *editIssueContentInput, issue *db.Issue,
) (func(), error) {
	if input.Body.ExpectedBody == nil { // nothing to compare, so nothing to read
		return httpapi.LockItemMembership("issue", issue.RepoID, issue.Number, "body"), nil
	}
	live, release, err := s.liveIssue(ctx, &updateIssueMembershipInput{
		Provider:     input.Provider,
		PlatformHost: input.PlatformHost,
		Owner:        input.Owner,
		Name:         input.Name,
		Number:       input.Number,
	}, capabilityStateMutation, "body", "the issue edit")
	if err != nil {
		return nil, err
	}
	if live.Body == *input.Body.ExpectedBody {
		return release, nil
	}
	defer release()
	// Stored so the editor can show it without another provider request.
	updatedAt := issue.UpdatedAt
	if !live.UpdatedAt.IsZero() {
		updatedAt = live.UpdatedAt.UTC()
	}
	if err := s.db.UpdateIssueTitleBody(ctx, issue.ID, cmp.Or(live.Title, issue.Title), live.Body, updatedAt); err != nil {
		return nil, httpapi.Internal("update title/body failed")
	}
	return nil, httpapi.DescriptionChangedConflict()
}

func appendIssuePeople(fields []*string, issue *db.Issue) []*string {
	fields = append(fields, &issue.Author)
	for i := range issue.Assignees {
		fields = append(fields, &issue.Assignees[i])
	}
	return fields
}
