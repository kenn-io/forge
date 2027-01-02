package itemapi

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v93/github"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/ratelimit"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/issueapi"
	"go.kenn.io/forge/internal/server/pullapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/platform"
)

type RepoNumberInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
}

type IssueRepoNumberInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
}

type SyncIssueInput struct {
	IssueRepoNumberInput
	IfChanged bool `query:"if_changed" doc:"Check GitHub for changes; other providers return the local copy."`
}

type ResolveItemInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	ItemType     string `query:"item_type" enum:"pr,issue" doc:"Optional item type hint for providers whose issues and merge requests have separate number spaces."`
}

type GetRepoInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
}

type GetRepoOutput = httpapi.BodyOutput[RepoResponse]

type CommentAutocompleteInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Trigger      string `query:"trigger"`
	Q            string `query:"q"`
	Limit        int    `query:"limit"`
	// ItemType and ItemNumber identify the item the comment is written on so
	// users already participating in it rank first among @ suggestions.
	ItemType   string `query:"item_type" enum:"pr,issue" doc:"Optional item the comment targets; requires item_number."`
	ItemNumber int64  `query:"item_number" doc:"Optional item number the comment targets; requires item_type."`
}

type CommentAutocompleteOutput = httpapi.BodyOutput[CommentAutocompleteResponse]

type RoborevConfiguredRepositoriesOutput = httpapi.BodyOutput[RoborevConfiguredRepositoriesResponse]

type AcceptedOutput = httpapi.AcceptedStatusOutput

type SyncPROutput = httpapi.BodyOutput[pullapi.MergeRequestDetailResponse]

type SyncPRCIOutput = httpapi.BodyOutput[pullapi.MergeRequestDetailResponse]

type SyncIssueOutput = httpapi.BodyOutput[issueapi.IssueDetailResponse]

type ResolveItemOutput = httpapi.BodyOutput[resolveItemResponse]

type RateLimitsOutput = httpapi.BodyOutput[RateLimitsResponse]

type StreamEventsInput struct {
	WorkspaceID string `query:"workspace_id" doc:"Optional selected local workspace to prewarm and validate while this stream is connected"`
}

// ActivityItemFilterInput narrows Activity by the pull request or issue each row belongs to,
// before the limit.
type ActivityItemFilterInput struct {
	Labels                []string `query:"labels,explode" doc:"Keep only activity whose pull request or issue carries every named label. Names match without case across repositories; repository activity never matches."`
	ExcludeLabels         []string `query:"exclude_labels,explode" doc:"Drop activity whose pull request or issue carries any named label. Names match without case across repositories."`
	HideBotAuthoredIssues bool     `query:"hide_bot_authored_issues" doc:"Drop issue activity on issues a bot account opened. Pull request and repository activity always passes."`
	Starred               bool     `query:"starred" doc:"Keep only activity whose pull request or issue is starred."`
	ReferencedByPR        bool     `query:"referenced_by_pr" doc:"Keep only issue activity on issues a pull request references. Pull request and repository activity always passes."`
	NotReferencedByPR     bool     `query:"not_referenced_by_pr" doc:"Keep only issue activity on issues no pull request references. With referenced_by_pr, neither filter applies."`
}

type ListActivityInput struct {
	Repo              string   `query:"repo" doc:"Repository filter. Accepts provider|platform_host/repo_path, with comma-separated values for multiple repositories."`
	Types             []string `query:"types"`
	ItemTypes         []string `query:"item_types" doc:"Item scopes included before limiting activity results: pr, issue, or repo."`
	Search            string   `query:"search"`
	Author            string   `query:"author" doc:"Exact, case-insensitive pull request or issue author filter."`
	InvolvesMe        bool     `query:"involves_me" doc:"Only include activity for pull requests and issues involving the authenticated viewer."`
	Unassigned        bool     `query:"unassigned" doc:"Only include activity for pull requests and issues with no assignees."`
	NotInvolvesMe     bool     `query:"not_involves_me" doc:"Drop activity for pull requests and issues involving the authenticated viewer. With involves_me, neither filter applies."`
	Assigned          bool     `query:"assigned" doc:"Drop activity for pull requests and issues with no assignees. With unassigned, neither filter applies."`
	After             string   `query:"after"`
	Before            string   `query:"before"`
	SubjectBefore     string   `query:"subject_before"`
	AtOrBefore        string   `query:"at_or_before"`
	Since             string   `query:"since"`
	Projection        string   `query:"projection" enum:"full,collapsed,events" default:"full"`
	Limit             int      `query:"limit" minimum:"1" maximum:"5000"`
	HideClosedMerged  bool     `query:"hide_closed_merged"`
	ClosedMerged      bool     `query:"closed_merged" doc:"Keep only activity for closed or merged pull requests and issues. Wins over hide_closed_merged."`
	HideBots          bool     `query:"hide_bots"`
	Bots              bool     `query:"bots" doc:"Keep only bot-authored activity. Wins over hide_bots."`
	HideDrafts        bool     `query:"hide_drafts" doc:"Exclude activity for draft pull requests."`
	HideMergeQueued   bool     `query:"hide_merge_queued" doc:"Exclude activity for open pull requests in a merge queue or set to merge after CI."`
	MergeQueued       bool     `query:"merge_queued" doc:"Keep only activity for open pull requests in a merge queue or set to merge after CI. Wins over hide_merge_queued."`
	Attributes        string   `query:"attributes" doc:"Comma-separated pull request filters, as on the pull request list: draft, not_draft, approved, not_approved, merge_conflicts, no_merge_conflicts, failed_ci, passed_ci, has_workspace, no_workspace, fork, not_fork, roborev_findings, roborev_clean. They decide only which pull request activity shows, except has_workspace and no_workspace, which also keep issue activity on issues with or without their own workspace on this server. Repository activity always passes. draft wins over hide_drafts."`
	HideDefaultBranch bool     `query:"hide_default_branch"`
	ActivityItemFilterInput
	ParentProvider     string
	ParentPlatformHost string
	ParentRepoKey      platform.RepositoryKey
	ParentItemType     string
	ParentItemNumber   int
}

type ListActivityAuthorsInput struct {
	Repo  string `query:"repo" doc:"Repository filter. Accepts provider|platform_host/repo_path, with comma-separated values for multiple repositories."`
	Since string `query:"since"`
}

type ListNotificationsInput struct {
	State  string   `query:"state"`
	Reason []string `query:"reason"`
	Type   []string `query:"type"`
	Repo   string   `query:"repo"`
	Search string   `query:"q"`
	Sort   string   `query:"sort"`
	Limit  int      `query:"limit"`
	Offset int      `query:"offset"`
}

type ListNotificationsOutput struct {
	Body NotificationsResponse
}

type NotificationBulkInput struct {
	Body struct {
		IDs      []int64 `json:"ids"`
		MarkRead *bool   `json:"mark_read,omitempty"`
	}
}

type NotificationBulkOutput struct {
	Body NotificationBulkResponse
}

func (s *Handlers) GetCommentAutocomplete(
	ctx context.Context,
	input *CommentAutocompleteInput,
) (*CommentAutocompleteOutput, error) {
	repo, err := s.RepoResolver.LookupRoute(
		ctx, input.Provider, input.PlatformHost, input.Owner, input.Name,
	)
	if err != nil {
		return nil, httpapi.ProviderRouteLookupError(err)
	}

	limit := input.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 25 {
		limit = 25
	}

	var currentItem *db.CommentAutocompleteItem
	switch {
	case input.ItemType != "" && input.ItemNumber > 0:
		kind := "issue"
		if input.ItemType == "pr" {
			kind = "pull"
		}
		currentItem = &db.CommentAutocompleteItem{Kind: kind, Number: input.ItemNumber}
	case input.ItemType != "" || input.ItemNumber != 0:
		return nil, httpapi.Validation(
			"query.item_number",
			"item_type and item_number must be provided together",
		)
	}

	switch input.Trigger {
	case "@":
		users, err := s.Db.ListCommentAutocompleteUsers(
			ctx,
			repo.Platform,
			repo.PlatformHost,
			input.Owner,
			input.Name,
			input.Q,
			currentItem,
			limit,
		)
		if err != nil {
			return nil, httpapi.Internal("list comment autocomplete users failed")
		}
		return &CommentAutocompleteOutput{Body: CommentAutocompleteResponse{Users: users}}, nil
	case "#", "!":
		itemKind := ""
		if httpapi.ProviderKind(repo.Repo) == platform.KindGitLab {
			itemKind = "issue"
			if input.Trigger == "!" {
				itemKind = "pull"
			}
		} else if input.Trigger == "!" {
			return nil, httpapi.Validation(
				"query.trigger",
				"trigger ! is only supported for GitLab merge requests",
				"@",
				"#",
			)
		}
		references, err := s.Db.ListCommentAutocompleteReferences(
			ctx,
			repo.Platform,
			repo.PlatformHost,
			input.Owner,
			input.Name,
			input.Q,
			itemKind,
			limit,
		)
		if err != nil {
			return nil, httpapi.Internal("list comment autocomplete references failed")
		}
		return &CommentAutocompleteOutput{Body: CommentAutocompleteResponse{References: references}}, nil
	default:
		return nil, httpapi.Validation("query.trigger", "trigger must be @, #, or GitLab !", "@", "#", "!")
	}
}

func RateLimitStatusKey(rt *ratelimit.RateTracker) string {
	return RateLimitStatusKeyFor(rt.Provider(), rt.PlatformHost(), rt.Principal())
}

// rateLimitStatusKeyFor names one principal's entry in the rate-limit
// response. Tracker-derived rows and registry-derived pools must agree on it
// or the same principal would appear twice.
func RateLimitStatusKeyFor(providerName, host, principal string) string {
	return ghclient.RateStatusKey(providerName, host, principal)
}

func RatePrincipalLabel(providerName, principal string) string {
	if providerName != string(platform.KindGitHub) || principal == "host" {
		return "Host credential"
	}
	if id, ok := strings.CutPrefix(principal, "installation:"); ok {
		return "GitHub App installation " + id
	}
	if id, ok := strings.CutPrefix(principal, "user:"); ok {
		return "GitHub user " + id
	}
	return principal
}

func (s *Handlers) SyncPR(ctx context.Context, input *RepoNumberInput) (*SyncPROutput, error) {
	repo, err := s.RepoResolver.LookupRoute(
		ctx, input.Provider, input.PlatformHost, input.Owner, input.Name,
	)
	if err != nil {
		return nil, httpapi.ProviderRouteLookupError(err)
	}
	removed, err := s.Db.IsArchiveItemRemovedUpstream(
		ctx, repo.ID, db.ArchiveItemTypeMergeRequest, input.Number,
	)
	if err != nil {
		return nil, httpapi.Internal("check pull request visibility: " + err.Error())
	}
	if removed {
		return nil, httpapi.NotFound(
			httpapi.CodePullNotFound, "pull request not found", nil,
		)
	}
	existing, err := s.Db.GetMergeRequestByRepoIDAndNumber(ctx, repo.ID, input.Number)
	if err != nil {
		return nil, httpapi.Internal("get pull request: " + err.Error())
	}
	sync := (*s.Syncer).SyncMROnProvider
	if existing == nil {
		// First-open hydration saves the ETag for the next page poll.
		sync = (*s.Syncer).SyncMROnProviderIfChanged
	}
	// SyncMR distinguishes a non-fatal diff failure from a hard sync failure
	// via DiffSyncError. The PR row, timeline, and CI status are all current
	// in either case, so degrade gracefully: keep the response, but report
	// the diff problem as a warning so the UI can explain why the diff view
	// is stale or empty.
	syncErr := sync(
		ctx, httpapi.ProviderKind(repo.Repo), httpapi.ProviderHost(repo.Repo),
		repo.Owner, repo.Name, input.Number,
	)
	diffErr, _ := errors.AsType[*ghclient.DiffSyncError](syncErr)
	if syncErr != nil && diffErr == nil {
		if errors.Is(syncErr, ghclient.ErrRepoNotTracked) {
			return nil, httpapi.Forbidden(syncErr.Error(), nil)
		}
		return nil, httpapi.ProviderCallProblemWithDetail(
			syncErr,
			string(httpapi.ProviderKind(repo.Repo)), httpapi.ProviderHost(repo.Repo),
			"sync PR: "+syncErr.Error(),
		)
	}

	// Queue membership changes never touch the pull request itself, so an
	// explicit refresh also re-reads its merge queue state.
	(*s.Syncer).RefreshPullRequestMergeQueueForRepository(ctx, repo.ID, input.Number)

	mr, err := s.Db.GetVisibleMergeRequestByRepoIDAndNumber(ctx, repo.ID, input.Number)
	if err != nil {
		return nil, httpapi.Internal("get pull request: " + err.Error())
	}
	if mr == nil {
		return nil, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found after sync", nil)
	}

	body, err := (*s.PullAPI).BuildDetail(ctx, mr)
	if err != nil {
		return nil, err
	}

	if diffErr != nil {
		slog.Warn("diff sync failed during sync PR",
			"owner", input.Owner,
			"name", input.Name,
			"number", input.Number,
			"code", diffErr.Code,
			"err", diffErr.Err,
		)
		// Replace inferred warnings with the explicit error, which is
		// more specific than the row-state-based diffWarnings.
		body.Warnings = []string{diffErr.UserMessage()}
	}

	return &SyncPROutput{Body: body}, nil
}

func ActivityItemIdentity(item ActivityItemResponse) providerplane.ItemIdentity {
	return providerplane.ItemIdentity{
		Repository: platform.RepositoryIdentity{
			Provider: item.Repo.Provider, PlatformHost: item.Repo.PlatformHost,
			Key: item.Repo.Key,
		},
		ItemType: item.ItemType, ItemNumber: item.ItemNumber,
	}.Canonical()
}

func ActivitySubjectIdentity(item ActivitySubjectResponse) providerplane.ItemIdentity {
	return providerplane.ItemIdentity{
		Repository: platform.RepositoryIdentity{
			Provider: item.Repo.Provider, PlatformHost: item.Repo.PlatformHost,
			Key: item.Repo.Key,
		},
		ItemType: item.ItemType, ItemNumber: item.ItemNumber,
	}.Canonical()
}

func ActivityRepoRef(repo httpapi.RepoRefResponse) ActivityRepoRefResponse {
	return ActivityRepoRefResponse{
		Provider:     repo.Provider,
		PlatformHost: repo.PlatformHost,
		Key:          repo.Key,
		RepoPath:     repo.RepoPath,
		Owner:        repo.Owner,
		Name:         repo.Name,
		Private:      repo.Private,
	}
}

func (s *Handlers) WorkspaceActivityResponse(
	input *ListActivityInput,
	opts db.ListActivityOpts,
	snapshot workspaceapi.WorkspaceSubjectSnapshot,
	providerItems []db.ActivityItem,
	labels map[db.WorkspaceSubjectKey][]db.Label,
	headRepoKinds map[db.WorkspaceSubjectKey]pullapi.HeadRepoKind,
	useWorkspaceActivityForRecency bool,
	providerSubjects []db.ActivitySubject,
) []WorkspaceActivitySubjectResponse {
	if !useWorkspaceActivityForRecency {
		return []WorkspaceActivitySubjectResponse{}
	}
	itemTypes := make(map[string]struct{}, len(input.ItemTypes))
	for _, itemType := range input.ItemTypes {
		itemTypes[strings.ToLower(strings.TrimSpace(itemType))] = struct{}{}
	}
	allowedRepoIDs := make(map[int64]struct{}, len(opts.AllowedRepoIDs))
	for _, repoID := range opts.AllowedRepoIDs {
		allowedRepoIDs[repoID] = struct{}{}
	}
	searchQuery := db.ParseSearchQuery(opts.Search)
	matchedSubjects := make(map[db.WorkspaceSubjectKey]struct{})
	if len(searchQuery.Include) > 0 {
		for _, activity := range providerSubjects {
			key := activity.Subject.Key
			key.ItemType = WorkspaceItemTypeFromActivity(key.ItemType)
			matchedSubjects[key] = struct{}{}
		}
		for _, item := range providerItems {
			itemType := WorkspaceItemTypeFromActivity(item.ItemType)
			if itemType == "" {
				continue
			}
			matchedSubjects[db.WorkspaceSubjectKey{
				RepoID: item.RepoID, ItemType: itemType, ItemNumber: item.ItemNumber,
			}] = struct{}{}
		}
	}
	result := make([]WorkspaceActivitySubjectResponse, 0, len(snapshot.Subjects))
	for key, activity := range snapshot.Subjects {
		if activity.ActivityAt == nil || (opts.Since != nil && activity.ActivityAt.Before(*opts.Since)) {
			continue
		}
		wireType := "issue"
		if key.ItemType == db.WorkspaceItemTypePullRequest {
			wireType = "pr"
		}
		if len(itemTypes) > 0 {
			if _, ok := itemTypes[wireType]; !ok {
				continue
			}
		}
		subject := activity.Subject
		if opts.AllowedRepoIDs != nil {
			if _, ok := allowedRepoIDs[key.RepoID]; !ok {
				continue
			}
		}
		if !workspaceSubjectMatchesRepoFilters(subject, opts.RepoFilters) {
			continue
		}
		_, matchedProviderEvent := matchedSubjects[key]
		if opts.Author != "" && !strings.EqualFold(cmp.Or(subject.AuthorID, subject.Author), opts.Author) {
			continue
		}
		// Pull request conditions leave issue activity alone.
		if key.ItemType == db.WorkspaceItemTypePullRequest && (opts.HideMergeQueued || opts.OnlyMergeQueued) &&
			workspaceSubjectMergeQueued(subject, opts.DeferredMergeItems) != opts.OnlyMergeQueued {
			continue
		}
		if opts.HideDrafts && subject.IsDraft {
			continue
		}
		closed := subject.State == string(db.MergeRequestStateClosed) || subject.State == string(db.MergeRequestStateMerged)
		if (opts.OnlyClosedMerged && !closed) || (opts.HideClosedMerged && closed) {
			continue
		}
		bot := db.IsBotLogin(cmp.Or(subject.AuthorID, subject.Author))
		if (opts.OnlyBots && !bot) || (opts.HideBots && bot) {
			continue
		}
		if !searchQuery.Empty() && !workspaceSubjectMatchesSearch(searchQuery, subject, key.ItemNumber, matchedProviderEvent) {
			continue
		}
		ref := activity.Workspace
		result = append(result, WorkspaceActivitySubjectResponse{
			Repo: ActivityRepoRef(s.RepoResolver.Ref(db.Repo{
				Platform: subject.Platform, PlatformHost: subject.PlatformHost,
				Key: subject.RepoKey, Owner: subject.RepoOwner,
				Name: subject.RepoName, RepoPath: subject.RepoPath,
				Private: subject.RepoPrivate,
			})),
			PlatformHost: subject.PlatformHost, RepoOwner: subject.RepoOwner, RepoName: subject.RepoName,
			ItemType: wireType, ItemNumber: key.ItemNumber, ItemTitle: subject.Title,
			ItemURL: subject.URL, ItemState: subject.State, ItemAuthor: subject.Author,
			Labels: labels[key], Workspace: &ref, HeadRepoKind: headRepoKinds[key],
			ActivityAt: FormatUTCRFC3339(*activity.ActivityAt),
		})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].ActivityAt != result[j].ActivityAt {
			return result[i].ActivityAt > result[j].ActivityAt
		}
		left := result[i].Repo.RepoPath + result[i].ItemType + strconv.Itoa(result[i].ItemNumber)
		right := result[j].Repo.RepoPath + result[j].ItemType + strconv.Itoa(result[j].ItemNumber)
		return left < right
	})
	return result
}

func workspaceSubjectMatchesSearch(
	searchQuery db.SearchQuery, subject db.WorkspaceSubjectMetadata, itemNumber int, matchedProviderEvent bool,
) bool {
	num := strconv.Itoa(itemNumber)
	baseFields := []string{
		subject.Title, subject.Author, subject.AuthorID,
		subject.RepoOwner + "/" + subject.RepoName, subject.RepoPath, "#" + num,
	}
	repoNumFields := append(slices.Clone(baseFields), subject.RepoPath+"#"+num)
	matchesTerm := func(term string) bool {
		fields := baseFields
		if db.HasHashDigit(term) {
			fields = repoNumFields
		}
		return (db.SearchQuery{Include: []string{term}}).Matches(fields...)
	}
	if !matchedProviderEvent {
		for _, term := range searchQuery.Include {
			if !matchesTerm(term) {
				return false
			}
		}
	}
	return !slices.ContainsFunc(searchQuery.Exclude, matchesTerm)
}

// workspaceSubjectMergeQueued reports an open pull request in a merge queue,
// with provider auto-merge on, or held by this server's worker for a merge
// after CI.
func workspaceSubjectMergeQueued(subject db.WorkspaceSubjectMetadata, held []db.RepoItemNumber) bool {
	if subject.IsMergeQueued {
		return true
	}
	return subject.Key.ItemType == db.WorkspaceItemTypePullRequest && subject.State == string(db.MergeRequestStateOpen) &&
		slices.Contains(held, db.RepoItemNumber{RepoID: subject.Key.RepoID, Number: subject.Key.ItemNumber})
}

func workspaceSubjectMatchesRepoFilters(
	subject db.WorkspaceSubjectMetadata,
	filters []db.RepoFilter,
) bool {
	if len(filters) == 0 {
		return true
	}
	for _, filter := range filters {
		if !strings.EqualFold(filter.Platform, subject.Platform) ||
			!strings.EqualFold(filter.PlatformHost, subject.PlatformHost) {
			continue
		}
		if filter.RepoPath != "" && strings.EqualFold(filter.RepoPath, subject.RepoPath) {
			return true
		}
		if filter.RepoOwner != "" && filter.RepoName != "" &&
			strings.EqualFold(filter.RepoOwner, subject.RepoOwner) &&
			strings.EqualFold(filter.RepoName, subject.RepoName) {
			return true
		}
	}
	return false
}

type workspaceActivityAuthorCandidate struct {
	author     string
	activityAt time.Time
}

func MergeWorkspaceActivityAuthors(
	providerAuthors []string,
	snapshot workspaceapi.WorkspaceSubjectSnapshot,
	opts db.ListActivityAuthorsOpts,
) []string {
	authors := make([]string, 0, len(providerAuthors)+len(snapshot.Subjects))
	seen := make(map[string]struct{}, len(providerAuthors)+len(snapshot.Subjects))
	for _, author := range providerAuthors {
		key := strings.ToLower(strings.TrimSpace(author))
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		authors = append(authors, author)
	}

	allowedRepoIDs := make(map[int64]struct{}, len(opts.AllowedRepoIDs))
	for _, repoID := range opts.AllowedRepoIDs {
		allowedRepoIDs[repoID] = struct{}{}
	}
	workspaceCandidates := make(map[string]workspaceActivityAuthorCandidate)
	for key, activity := range snapshot.Subjects {
		if activity.ActivityAt == nil || (opts.Since != nil && activity.ActivityAt.Before(*opts.Since)) {
			continue
		}
		if opts.AllowedRepoIDs != nil {
			if _, ok := allowedRepoIDs[key.RepoID]; !ok {
				continue
			}
		}
		if !workspaceSubjectMatchesRepoFilters(activity.Subject, opts.RepoFilters) {
			continue
		}
		author := strings.TrimSpace(cmp.Or(activity.Subject.AuthorID, activity.Subject.Author))
		authorKey := strings.ToLower(author)
		if authorKey == "" {
			continue
		}
		if _, ok := seen[authorKey]; ok {
			continue
		}
		candidate, ok := workspaceCandidates[authorKey]
		if !ok || activity.ActivityAt.After(candidate.activityAt) ||
			(activity.ActivityAt.Equal(candidate.activityAt) && author < candidate.author) {
			workspaceCandidates[authorKey] = workspaceActivityAuthorCandidate{
				author: author, activityAt: *activity.ActivityAt,
			}
		}
	}

	orderedWorkspaceCandidates := make([]workspaceActivityAuthorCandidate, 0, len(workspaceCandidates))
	for _, candidate := range workspaceCandidates {
		orderedWorkspaceCandidates = append(orderedWorkspaceCandidates, candidate)
	}
	sort.Slice(orderedWorkspaceCandidates, func(i, j int) bool {
		left, right := orderedWorkspaceCandidates[i], orderedWorkspaceCandidates[j]
		if !left.activityAt.Equal(right.activityAt) {
			return left.activityAt.After(right.activityAt)
		}
		leftKey, rightKey := strings.ToLower(left.author), strings.ToLower(right.author)
		if leftKey != rightKey {
			return leftKey < rightKey
		}
		return left.author < right.author
	})
	for _, candidate := range orderedWorkspaceCandidates {
		authors = append(authors, candidate.author)
	}
	return authors
}

func (s *Handlers) ResolveItem(
	ctx context.Context, input *ResolveItemInput,
) (*ResolveItemOutput, error) {
	number := input.Number
	requestedItemType := input.ItemType
	if requestedItemType != "" &&
		requestedItemType != "pr" &&
		requestedItemType != "issue" {
		return nil, httpapi.Validation("query.item_type",
			"item_type must be 'pr' or 'issue'", "pr", "issue")
	}
	repo, err := s.RepoResolver.LookupRoute(
		ctx, input.Provider, input.PlatformHost, input.Owner, input.Name,
	)
	if errors.Is(err, httpapi.ErrRepoNotFound) {
		_ = httpapi.RecordUntrackedRepoOpen(ctx, s.Db, *s.Syncer, input.Provider, input.PlatformHost, input.Owner, input.Name, requestedItemType, number)
		return &ResolveItemOutput{
			Body: resolveItemResponse{
				Number:      number,
				RepoTracked: false,
			},
		}, nil
	}
	if err != nil {
		return nil, httpapi.ProviderRouteLookupError(err)
	}
	providerKind := httpapi.ProviderKind(repo.Repo)
	providerHost := httpapi.ProviderHost(repo.Repo)
	canonicalRepoPath := strings.TrimSpace(repo.RepoPath)
	if canonicalRepoPath == "" {
		canonicalRepoPath = repo.Owner + "/" + repo.Name
	}
	// GitLab and Bitbucket number issues and pull requests separately, so
	// only their hints select between two items sharing a number.
	itemTypeHint := requestedItemType
	if providerKind != platform.KindGitLab && providerKind != platform.KindBitbucket {
		itemTypeHint = ""
	}
	if !s.IsConfiguredRepoTracked(repo.Repo) {
		_ = httpapi.RecordUntrackedRepoOpen(ctx, s.Db, *s.Syncer, input.Provider, input.PlatformHost, input.Owner, input.Name, requestedItemType, number)
		return &ResolveItemOutput{
			Body: resolveItemResponse{
				Number:      number,
				RepoTracked: false,
			},
		}, nil
	}
	var (
		itemType string
		found    bool
	)
	if itemTypeHint != "" {
		itemType, found, err = s.Db.ResolveItemNumberOfType(
			ctx, repo.ID, number, itemTypeHint,
		)
	} else {
		itemType, found, err = s.Db.ResolveItemNumber(ctx, repo.ID, number)
	}
	if err != nil {
		return nil, httpapi.Internal("resolve item: " + err.Error())
	}
	if found {
		return &ResolveItemOutput{
			Body: resolveItemResponse{
				ItemType:    itemType,
				Number:      number,
				RepoTracked: true,
				Owner:       repo.Owner,
				Name:        repo.Name,
				RepoPath:    canonicalRepoPath,
			},
		}, nil
	}
	archiveTypes := []db.ArchiveItemType{
		db.ArchiveItemTypeMergeRequest,
		db.ArchiveItemTypeIssue,
	}
	switch itemTypeHint {
	case "pr":
		archiveTypes = []db.ArchiveItemType{db.ArchiveItemTypeMergeRequest}
	case "issue":
		archiveTypes = []db.ArchiveItemType{db.ArchiveItemTypeIssue}
	}
	for _, archiveType := range archiveTypes {
		removed, removedErr := s.Db.IsArchiveItemRemovedUpstream(
			ctx, repo.ID, archiveType, number,
		)
		if removedErr != nil {
			return nil, httpapi.Internal("resolve item: " + removedErr.Error())
		}
		if removed {
			return nil, httpapi.NotFound(httpapi.CodeNotFound, "item not found", nil)
		}
	}

	if (providerKind == platform.KindGitLab || providerKind == platform.KindBitbucket) && itemTypeHint != "" {
		var syncErr error
		switch itemTypeHint {
		case "pr":
			syncErr = (*s.Syncer).SyncMROnProvider(
				ctx, providerKind, providerHost, repo.Owner, repo.Name, number,
			)
		case "issue":
			syncErr = (*s.Syncer).SyncIssueOnProvider(
				ctx, providerKind, providerHost, repo.Owner, repo.Name, number,
			)
		}
		diffErr, _ := errors.AsType[*ghclient.DiffSyncError](syncErr)
		if syncErr != nil && diffErr == nil {
			if errors.Is(syncErr, ghclient.ErrRepoNotTracked) {
				return nil, httpapi.Forbidden(syncErr.Error(), nil)
			}
			return nil, httpapi.ProviderCallProblemWithDetail(
				syncErr, string(providerKind), providerHost,
				"resolve item: "+syncErr.Error(),
			)
		}
		itemType, found, err = s.Db.ResolveItemNumberOfType(
			ctx, repo.ID, number, itemTypeHint,
		)
		if err != nil {
			return nil, httpapi.Internal("resolve item: " + err.Error())
		}
		if !found {
			return nil, httpapi.NotFound(httpapi.CodeNotFound, "item not found", nil)
		}
		if diffErr != nil {
			slog.Warn("resolve item: diff sync failed but PR row was synced",
				"owner", repo.Owner,
				"name", repo.Name,
				"number", number,
				"err", syncErr,
			)
		}
		return &ResolveItemOutput{
			Body: resolveItemResponse{
				ItemType:    itemType,
				Number:      number,
				RepoTracked: true,
				Owner:       repo.Owner,
				Name:        repo.Name,
				RepoPath:    canonicalRepoPath,
			},
		}, nil
	}

	var (
		syncErr error
		diffErr *ghclient.DiffSyncError
	)
	switch providerKind {
	case platform.KindForgejo, platform.KindGitea, platform.KindBitbucket:
		// Forgejo and Gitea share one number space across pull requests and
		// issues, and their issue endpoint also returns pull requests. Bitbucket
		// numbers them separately, so without a hint the pull request wins, as
		// it does for stored rows. Try SyncMROnProvider first and fall back to
		// SyncIssueOnProvider only when the pull-request lookup confirms absence
		// or pull requests are disabled, so a later event/CI 404 cannot
		// duplicate a saved Forgejo or Gitea PR as an issue.
		mrErr := (*s.Syncer).SyncMROnProvider(
			ctx, providerKind, providerHost, repo.Owner, repo.Name, number,
		)
		diffErr, _ = errors.AsType[*ghclient.DiffSyncError](mrErr)
		if mrErr != nil && diffErr == nil {
			if errors.Is(mrErr, ghclient.ErrRepoNotTracked) {
				return nil, httpapi.Forbidden(mrErr.Error(), nil)
			}
			canFallbackToIssue := errors.Is(mrErr, platform.ErrLookupNotPresent) ||
				errors.Is(mrErr, platform.ErrRepositoryFeatureDisabled) ||
				errors.Is(mrErr, platform.ErrUnsupportedCapability)
			if !canFallbackToIssue {
				return nil, httpapi.ProviderCallProblemWithDetail(
					mrErr, string(providerKind), providerHost,
					"resolve item: "+mrErr.Error(),
				)
			}
			issueErr := (*s.Syncer).SyncIssueOnProvider(
				ctx, providerKind, providerHost, repo.Owner, repo.Name, number,
			)
			if issueErr != nil {
				if errors.Is(issueErr, ghclient.ErrRepoNotTracked) {
					return nil, httpapi.Forbidden(issueErr.Error(), nil)
				}
				if (errors.Is(issueErr, platform.ErrUnsupportedCapability) ||
					errors.Is(issueErr, platform.ErrRepositoryFeatureDisabled)) &&
					errors.Is(mrErr, platform.ErrLookupNotPresent) {
					return nil, httpapi.NotFound(httpapi.CodeNotFound, "item not found", nil)
				}
				return nil, httpapi.ProviderCallProblemWithDetail(
					issueErr, string(providerKind), providerHost,
					"resolve item: "+issueErr.Error(),
				)
			}
		}
		syncErr = mrErr
	case platform.KindGitHub:
		itemType, syncErr = (*s.Syncer).SyncItemByNumber(
			ctx, repo.Owner, repo.Name, number,
		)
		if syncErr == nil && itemTypeHint != "" && itemType != itemTypeHint {
			return nil, httpapi.NotFound(httpapi.CodeNotFound, "item not found", nil)
		}
		// A DiffSyncError means the PR row was upserted but the diff
		// computation failed. Resolution doesn't need diff data, so treat
		// the result as success here. The resolve response has no warnings
		// field, so the staleness reaches the client when they navigate to
		// the PR detail page: getPull infers the warning from the persisted
		// row state via diffWarnings.
		diffErr, _ = errors.AsType[*ghclient.DiffSyncError](syncErr)
		if syncErr != nil && diffErr == nil {
			// Classified lookup outcomes (removed, inaccessible, moved with
			// its destination) arrive as platform errors; map them to their
			// typed problems instead of collapsing into an internal error.
			if _, ok := errors.AsType[*platform.Error](syncErr); ok {
				return nil, httpapi.MapPlatformError(syncErr)
			}
			if ghErr, ok := errors.AsType[*gh.ErrorResponse](syncErr); ok {
				if ghErr.Response != nil &&
					ghErr.Response.StatusCode == http.StatusNotFound {
					return nil, httpapi.NotFound(httpapi.CodeNotFound,
						"item not found: "+syncErr.Error(), nil)
				}
				return nil, httpapi.Upstream(
					"GitHub API error: "+syncErr.Error(),
					string(httpapi.ProviderKind(repo.Repo)), httpapi.ProviderHost(repo.Repo),
				)
			}
			return nil, httpapi.Internal("resolve item: " + syncErr.Error())
		}
	default:
		return nil, httpapi.NotFound(httpapi.CodeNotFound, "item not found", nil)
	}
	if diffErr != nil {
		slog.Warn("resolve item: diff sync failed but PR row was synced",
			"owner", repo.Owner,
			"name", repo.Name,
			"number", number,
			"err", syncErr,
		)
	}
	resolvedType, visible, resolveErr := s.Db.ResolveItemNumber(ctx, repo.ID, number)
	if resolveErr != nil {
		return nil, httpapi.Internal("resolve item: " + resolveErr.Error())
	}
	if !visible {
		return nil, httpapi.NotFound(httpapi.CodeNotFound, "item not found", nil)
	}
	return &ResolveItemOutput{
		Body: resolveItemResponse{
			ItemType:    resolvedType,
			Number:      number,
			RepoTracked: true,
			Owner:       repo.Owner,
			Name:        repo.Name,
			RepoPath:    canonicalRepoPath,
		},
	}, nil
}

// ApplyActivityFilters copies the pull request, state, and bot filters from input onto opts.
// A required choice wins over the saved hide choice for the same condition.
func ApplyActivityFilters(opts *db.ListActivityOpts, input *ListActivityInput) error {
	var attributes []string
	if input.Attributes != "" {
		for attribute := range strings.SplitSeq(input.Attributes, ",") {
			switch attribute {
			case "draft", "not_draft", "approved", "not_approved", "merge_conflicts", "no_merge_conflicts",
				"failed_ci", "passed_ci", "has_workspace", "no_workspace", "fork", "not_fork", "roborev_findings", "roborev_clean":
			default:
				return httpapi.Validation("query.attributes", "unknown pull request filter")
			}
			if !slices.Contains(attributes, attribute) {
				attributes = append(attributes, attribute)
			}
		}
	}
	opts.PullAttributes = attributes
	opts.ActivityItemFilters = db.ActivityItemFilters{
		Labels:                httpapi.TrimNames(input.Labels),
		ExcludeLabels:         httpapi.TrimNames(input.ExcludeLabels),
		HideBotAuthoredIssues: input.HideBotAuthoredIssues,
		Starred:               input.Starred,
		ReferencedByPR:        input.ReferencedByPR && !input.NotReferencedByPR,
		NotReferencedByPR:     input.NotReferencedByPR && !input.ReferencedByPR,
		// An issue can have its own workspace too, so these two also narrow issue activity.
		HasWorkspace: slices.Contains(attributes, "has_workspace") && !slices.Contains(attributes, "no_workspace"),
		NoWorkspace:  slices.Contains(attributes, "no_workspace") && !slices.Contains(attributes, "has_workspace"),
	}
	opts.OnlyClosedMerged = input.ClosedMerged
	opts.HideClosedMerged = input.HideClosedMerged && !input.ClosedMerged
	opts.OnlyBots = input.Bots
	opts.HideBots = input.HideBots && !input.Bots
	opts.HideDrafts = input.HideDrafts && !slices.Contains(attributes, "draft")
	opts.OnlyMergeQueued = input.MergeQueued
	opts.HideMergeQueued = input.HideMergeQueued && !input.MergeQueued
	return nil
}
