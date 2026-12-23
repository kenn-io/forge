package mcpserver

import (
	"context"
	"errors"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type itemRefInput struct {
	Type                    string           `json:"type" jsonschema:"pr or issue"`
	Provider                string           `json:"provider,omitempty"`
	PlatformHost            string           `json:"platform_host,omitempty" jsonschema:"with provider, defaults to public host"`
	PlatformRepoID          int64            `json:"platform_repo_id,omitempty"`
	BitbucketRepositoryUUID string           `json:"bitbucket_repository_uuid,omitempty"`
	Owner                   string           `json:"owner,omitempty"`
	Name                    string           `json:"name,omitempty"`
	Number                  int              `json:"number"`
	Repository              *repoFilterInput `json:"repository,omitempty" jsonschema:"a Forge listing's repository object"`
}

type getItemContextInput struct {
	Item             itemRefInput `json:"item"`
	EventLimit       int          `json:"event_limit,omitempty"`
	IncludeEvents    *bool        `json:"include_events,omitempty"`
	IncludeChecks    *bool        `json:"include_checks,omitempty"`
	IncludeWorkspace *bool        `json:"include_workspace,omitempty"`
	IncludeStack     *bool        `json:"include_stack,omitempty"`

	IncludeReviewEvidence bool `json:"include_review_evidence,omitempty"`
}

type contextEvent struct {
	Type        string `json:"type"`
	Author      string `json:"author,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
	Summary     string `json:"summary,omitempty"`
	BodyPreview string `json:"body_preview,omitempty"`
}

type contextCheck struct {
	Name            string `json:"name"`
	Status          string `json:"status"`
	Conclusion      string `json:"conclusion"`
	URL             string `json:"url"`
	App             string `json:"app"`
	DurationSeconds *int64 `json:"duration_seconds,omitempty"`
}

type itemContext struct {
	Hints          []resultHint       `json:"hints,omitempty"`
	Labels         []string           `json:"labels,omitempty"`
	Item           itemRef            `json:"item"`
	PullStatus     *contextPullStatus `json:"pull_status,omitempty"`
	Body           string             `json:"body,omitempty"`
	Events         []contextEvent     `json:"events,omitempty"`
	EventsHasMore  *bool              `json:"events_has_more,omitempty" jsonschema:"more events exist; raise event_limit"`
	Checks         []contextCheck     `json:"checks,omitempty"`
	Workspace      *WorkspaceRef      `json:"workspace,omitempty"`
	Stack          candidateStack     `json:"stack,omitzero"`
	Cache          candidateCache     `json:"cache"`
	LastActivityAt string             `json:"last_activity_at,omitempty"`

	PlatformExternalID string `json:"platform_external_id,omitempty"`
}

type getItemContextOutput struct {
	itemContext
	ReviewEvidence *contextReviewEvidence `json:"review_evidence,omitempty"`
}

type contextPullStatus struct {
	MergeableState    string             `json:"mergeable_state" jsonschema:"dirty: conflict here or lower in the stack; unknown: no conclusion"`
	ReviewDecision    string             `json:"review_decision"`
	CIStatus          string             `json:"ci_status"`
	HeadSHA           string             `json:"head_sha"`
	MergeQueue        *MergeQueueEntry   `json:"merge_queue,omitempty"`
	MergeQueueRemoval *MergeQueueRemoval `json:"merge_queue_removal,omitempty" jsonschema:"the queue removed it unmerged"`
	MergeQueueTarget  *MergeQueueTarget  `json:"merge_queue_target,omitempty" jsonschema:"merging adds it to this queue"`
}

// itemIdentityHint tells agents how single-item tools identify an item.
const itemIdentityHint = ` For a unique path use item={"type":"pr","number":7,"owner":"o","name":"r"}. Reuse a listed repository as item.repository. URLs and extra item fields fail.`

func (s *Server) registerItemTools() {
	addTool(s.mcp, &mcp.Tool{
		Name:        "kenn_forge_list_pull_contexts",
		Description: "One page of open PR contexts for a repository, or of every merge queue with merge_queue, with CI, reviews, mergeability, stack and freshness. Use it instead of one read per PR. Follow next_offset. Checks omit completed success, neutral, and skipped results by default; use include_checks: true or kenn_forge_get_item_context for every check. Cached state never certifies merge permission.",
	}, wrapTool(s.listPullContexts))
	addTool(s.mcp, &mcp.Tool{
		Name:        "kenn_forge_get_item_context",
		Description: "Cached PR/issue status, checks, reviews and comments. Use over gh pr view, gh pr checks or gh issue view. Scope opaque platform_external_id to provider, host, repo and type. PR include_review_evidence compares threads to cached head even without events. Thread freshness and completion unknown. Files/lines: kenn_forge_get_item_diff." + itemIdentityHint,
	}, wrapTool(s.getItemContext))
}

func (s *Server) getItemContext(ctx context.Context, in getItemContextInput) (getItemContextOutput, error) {
	item, err := s.itemIdentity(ctx, in.Item, "item.")
	if err != nil {
		return getItemContextOutput{}, err
	}
	if item.Type == "issue" {
		if in.IncludeReviewEvidence {
			return getItemContextOutput{}, FieldError("include_review_evidence", "include_review_evidence requires a PR")
		}
		return s.getIssueContext(ctx, item, in)
	}
	return s.getPullContext(ctx, item, in)
}

func (s *Server) getPullContext(
	ctx context.Context, item ItemIdentity, in getItemContextInput,
) (getItemContextOutput, error) {
	detail, err := s.backend.GetPull(ctx, item)
	if err != nil {
		return getItemContextOutput{}, err
	}
	if detail.Pull == nil {
		return getItemContextOutput{}, errors.New("pull detail missing pull")
	}
	out := getItemContextOutput{itemContext: pullContext(detail, in)}
	out.PlatformExternalID = strings.TrimSpace(detail.PlatformExternalID)
	if in.IncludeReviewEvidence {
		out.ReviewEvidence = reviewEvidence(detail)
	}
	return out, nil
}

func pullContext(detail PullDetail, in getItemContextInput) itemContext {
	pull := *detail.Pull
	out := itemContext{
		Item: pull.itemRef(), Body: pull.Body, Labels: pull.Labels,
		PullStatus: &contextPullStatus{
			MergeableState: firstNonEmpty(pull.MergeableState, "unknown"),
			ReviewDecision: pull.ReviewDecision, CIStatus: pull.CIStatus, HeadSHA: pull.HeadSHA,
			MergeQueue: pull.MergeQueue, MergeQueueRemoval: pull.MergeQueueRemoval,
			MergeQueueTarget: detail.MergeQueueTarget,
		},
		Cache:          candidateCache{DetailLoaded: detail.DetailLoaded, DetailFetchedAt: detail.DetailFetchedAt},
		LastActivityAt: formatMCPTime(pull.LastActivityAt),
	}
	if boolDefault(in.IncludeEvents, true) {
		limit, hints := clampLimitHint("event_limit", in.EventLimit, 30, 100)
		out.Hints = hints
		out.Events = contextEvents(detail.Events, limit)
		out.EventsHasMore = new(len(detail.Events) > len(out.Events))
	}
	if boolDefault(in.IncludeChecks, true) {
		out.Checks = contextChecks(detail.Checks)
	}
	if boolDefault(in.IncludeWorkspace, true) {
		out.Workspace = detail.Workspace
	}
	if boolDefault(in.IncludeStack, true) && detail.Stack != nil {
		out.Stack = candidateStack{
			Present:  true,
			Position: detail.Stack.Position,
			Size:     detail.Stack.Size,
			Health:   detail.Stack.Health,
		}
	}
	return out
}

func (s *Server) getIssueContext(
	ctx context.Context, item ItemIdentity, in getItemContextInput,
) (getItemContextOutput, error) {
	detail, err := s.backend.GetIssue(ctx, item)
	if err != nil {
		return getItemContextOutput{}, err
	}
	if detail.Issue == nil {
		return getItemContextOutput{}, errors.New("issue detail missing issue")
	}
	issue := *detail.Issue
	out := itemContext{
		Item:               issue.itemRef(),
		PlatformExternalID: strings.TrimSpace(detail.PlatformExternalID),
		Body:               issue.Body,
		Cache:              candidateCache{DetailLoaded: detail.DetailLoaded, DetailFetchedAt: detail.DetailFetchedAt},
		LastActivityAt:     formatMCPTime(issue.LastActivityAt),
	}
	if boolDefault(in.IncludeEvents, true) {
		limit, hints := clampLimitHint("event_limit", in.EventLimit, 30, 100)
		out.Hints = hints
		out.Events = contextEvents(detail.Events, limit)
		out.EventsHasMore = new(len(detail.Events) > len(out.Events))
	}
	if boolDefault(in.IncludeWorkspace, true) {
		out.Workspace = detail.Workspace
	}
	return getItemContextOutput{itemContext: out}, nil
}

// repository merges the flat repository fields with the nested repository
// object listings return, so a listing row can pass straight through. A
// field set in both places must agree.
func (ref itemRefInput) repository(field string) (repoFilterInput, error) {
	flat := repoFilterInput{
		Provider: ref.Provider, PlatformHost: ref.PlatformHost,
		PlatformRepoID: ref.PlatformRepoID, BitbucketRepositoryUUID: ref.BitbucketRepositoryUUID,
		Owner: ref.Owner, Name: ref.Name,
	}
	if ref.Repository == nil {
		return flat, nil
	}
	nested := *ref.Repository
	var err error
	merge := func(name string, flatValue, nestedValue string, fold bool) string {
		flatValue, nestedValue = strings.TrimSpace(flatValue), strings.TrimSpace(nestedValue)
		switch {
		case err != nil || nestedValue == "":
			return flatValue
		case flatValue == "" || flatValue == nestedValue || fold && strings.EqualFold(flatValue, nestedValue):
			return nestedValue
		}
		err = FieldError(field+name, field+name+" conflicts with "+field+"repository."+name)
		return ""
	}
	merged := repoFilterInput{
		Provider:                merge("provider", flat.Provider, nested.Provider, true),
		PlatformHost:            merge("platform_host", flat.PlatformHost, nested.PlatformHost, true),
		BitbucketRepositoryUUID: merge("bitbucket_repository_uuid", flat.BitbucketRepositoryUUID, nested.BitbucketRepositoryUUID, true),
		Owner:                   merge("owner", flat.Owner, nested.Owner, false),
		Name:                    merge("name", flat.Name, nested.Name, false),
		RepoPath:                nested.RepoPath,
		PlatformRepoID:          flat.PlatformRepoID,
	}
	if err != nil {
		return repoFilterInput{}, err
	}
	switch {
	case nested.PlatformRepoID == 0:
	case flat.PlatformRepoID == 0:
		merged.PlatformRepoID = nested.PlatformRepoID
	case flat.PlatformRepoID != nested.PlatformRepoID:
		return repoFilterInput{}, FieldError(field+"platform_repo_id",
			field+"platform_repo_id conflicts with "+field+"repository.platform_repo_id")
	}
	return merged, nil
}

// normalize validates an item reference without resolving its repository
// key; Server.itemIdentity resolves a missing key from the route.
func (ref itemRefInput) normalize(field string) (ItemIdentity, error) {
	itemType := strings.ToLower(strings.TrimSpace(ref.Type))
	if itemType != "pr" && itemType != "issue" {
		return ItemIdentity{}, FieldError(field+"type", field+"type must be pr or issue")
	}
	input, err := ref.repository(field)
	if err != nil {
		return ItemIdentity{}, err
	}
	repo, err := input.normalize(field)
	if err != nil {
		return ItemIdentity{}, err
	}
	if ref.Number <= 0 {
		return ItemIdentity{}, FieldError(field+"number", field+"number must be greater than zero")
	}
	return ItemIdentity{
		Type: itemType, Provider: repo.Provider, PlatformHost: repo.PlatformHost, RepoKey: repo.Key,
		Owner: repo.Owner, Name: repo.Name, Number: ref.Number,
	}, nil
}

// itemIdentity validates an item reference from tool input and resolves its
// repository key. Tool handlers call it once where the input enters.
func (s *Server) itemIdentity(ctx context.Context, ref itemRefInput, field string) (ItemIdentity, error) {
	item, err := ref.normalize(field)
	if err != nil {
		return ItemIdentity{}, err
	}
	return s.resolveItemKey(ctx, item)
}

// resolveItemKey fills a missing repository key on a normalized item.
func (s *Server) resolveItemKey(ctx context.Context, item ItemIdentity) (ItemIdentity, error) {
	repo, err := s.resolveRepositoryKey(ctx, item.Repository())
	if err != nil {
		return ItemIdentity{}, err
	}
	item.Provider, item.PlatformHost, item.RepoKey = repo.Provider, repo.PlatformHost, repo.Key
	item.Owner, item.Name = repo.Owner, repo.Name
	return item, nil
}

// repositoryFilter resolves an optional repository filter; an empty filter
// matches every repository.
func (s *Server) repositoryFilter(ctx context.Context, r repoFilterInput, field string) (RepositoryIdentity, error) {
	if r.isZero() {
		return RepositoryIdentity{}, nil
	}
	repo, err := r.normalize(field)
	if err != nil {
		return RepositoryIdentity{}, err
	}
	return s.resolveRepositoryKey(ctx, repo)
}

// resolveRepositoryKey fills a missing provider ID from the route. The
// provider ID names a repository and owner/name are only its last known
// route, so a supplied ID always wins; a route-only reference resolves here,
// once, to the repository that currently occupies the route, and every
// response carries that repository's ID for later calls.
func (s *Server) resolveRepositoryKey(ctx context.Context, repo RepositoryIdentity) (RepositoryIdentity, error) {
	if !repo.Key.IsZero() {
		return repo, nil
	}
	var resolved RepositoryIdentity
	var err error
	if repo.Provider == "" {
		resolved, err = s.resolveUnqualifiedRoute(ctx, repo)
	} else {
		resolved, err = s.backend.ResolveRepositoryRoute(ctx, repo)
	}
	if err != nil {
		return RepositoryIdentity{}, err
	}
	if resolved.Key.IsZero() {
		return RepositoryIdentity{}, errors.New("repository route resolved without a provider ID")
	}
	return resolved, nil
}

// Use the same tracked repositories as kenn_forge_list_repos, including
// when the catalog belongs to a remote hub.
func (s *Server) resolveUnqualifiedRoute(ctx context.Context, route RepositoryIdentity) (RepositoryIdentity, error) {
	rows, err := s.backend.ListRepositories(ctx, RepositoryListOptions{})
	if err != nil {
		return RepositoryIdentity{}, err
	}
	var matches []RepositoryIdentity
	for _, row := range rows {
		repo := row.Repository
		if route.PlatformHost != "" && repo.PlatformHost != route.PlatformHost {
			continue
		}
		if strings.EqualFold(repositoryPath(repo), route.RepoPath) {
			matches = append(matches, repo)
		}
	}
	switch len(matches) {
	case 0:
		return RepositoryIdentity{}, &Error{
			Kind: "not_found", Code: "repoNotFound",
			Message: "No tracked repository matches " + route.RepoPath + ". Call kenn_forge_list_repos for tracked repositories.",
		}
	case 1:
		return matches[0], nil
	default:
		return RepositoryIdentity{}, &Error{
			Kind: "invalid_request", Code: ErrorCodeValidation,
			Message: "Multiple tracked repositories match " + route.RepoPath + ". Specify provider and platform_host.",
			Details: map[string]any{"candidates": matches},
		}
	}
}

func contextEvents(events []DetailEvent, limit int) []contextEvent {
	sort.Slice(events, func(i, j int) bool {
		if !events[i].CreatedAt.Equal(events[j].CreatedAt) {
			return events[i].CreatedAt.After(events[j].CreatedAt)
		}
		return events[i].EventType < events[j].EventType
	})
	if len(events) > limit {
		events = events[:limit]
	}
	out := make([]contextEvent, 0, len(events))
	for _, event := range events {
		out = append(out, contextEvent{
			Type:        event.EventType,
			Author:      event.Author,
			CreatedAt:   formatMCPTime(event.CreatedAt),
			Summary:     event.Summary,
			BodyPreview: truncateBytes(event.Body, 500),
		})
	}
	return out
}

func contextChecks(checks []Check) []contextCheck {
	out := make([]contextCheck, 0, len(checks))
	for _, check := range checks {
		out = append(out, contextCheck(check))
	}
	return out
}

func boolDefault(value *bool, def bool) bool {
	if value == nil {
		return def
	}
	return *value
}

func truncateBytes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(value) <= limit {
		return value
	}
	end := 0
	for i, r := range value {
		size := utf8.RuneLen(r)
		if r == utf8.RuneError {
			_, size = utf8.DecodeRuneInString(value[i:])
		}
		if i+size > limit {
			break
		}
		end = i + size
	}
	return value[:end]
}
