package mcpserver

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"go.kenn.io/forge/internal/db"
)

type resultHint struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	RetryWith map[string]any `json:"retry_with,omitempty"`
}

func clampLimitHint(field string, requested, def, maximum int) (int, []resultHint) {
	if requested <= 0 {
		return def, nil
	}
	if requested > maximum {
		return maximum, []resultHint{{Code: "limit_lowered", Message: fmt.Sprintf("Requested %s %d was lowered to %d", field, requested, maximum)}}
	}
	return requested, nil
}

type listReposInput struct {
	Limit int `json:"limit,omitempty"`
}

type repoRow struct {
	Provider                string `json:"provider"`
	PlatformHost            string `json:"platform_host"`
	PlatformRepoID          int64  `json:"platform_repo_id"`
	BitbucketRepositoryUUID string `json:"bitbucket_repository_uuid,omitempty"`
	TangledRepositoryDID    string `json:"tangled_repository_did,omitempty"`
	Owner                   string `json:"owner"`
	Name                    string `json:"name"`
	RepoPath                string `json:"repo_path"`
	OpenPRCount             int    `json:"open_pr_count"`
	OpenIssueCount          int    `json:"open_issue_count"`
	LastSyncCompletedAt     string `json:"last_sync_completed_at,omitempty"`
	LastSyncError           string `json:"last_sync_error,omitempty"`
}

type listReposOutput struct {
	Repos []repoRow `json:"repos"`
}

type listActivityInput struct {
	Since  string          `json:"since,omitempty" jsonschema:"RFC3339 or duration; default 24h"`
	Repo   repoFilterInput `json:"repo,omitzero" jsonschema:"owner and name suffice if unique among visible repos"`
	Types  []string        `json:"types,omitempty"`
	Search string          `json:"search,omitempty"`
	Limit  int             `json:"limit,omitempty"`
	After  string          `json:"after,omitempty"`
}

type activityRow struct {
	ID           string        `json:"id"`
	Cursor       string        `json:"cursor"`
	ActivityType string        `json:"activity_type"`
	Item         itemRef       `json:"item"`
	Workspace    *WorkspaceRef `json:"workspace,omitempty"`
	Author       string        `json:"author"`
	CommitAuthor string        `json:"commit_author,omitempty"`
	ItemAuthor   string        `json:"item_author,omitempty"`
	CreatedAt    string        `json:"created_at"`
	BodyPreview  string        `json:"body_preview,omitempty"`
	ActivityURL  string        `json:"activity_url,omitempty"`
	// NotificationStatus is the notification's own status; Item.State is the
	// linked item's.
	NotificationStatus string `json:"notification_status,omitempty" jsonschema:"unread or read"`
}

type listActivityOutput struct {
	Hints  []resultHint  `json:"hints,omitempty"`
	Items  []activityRow `json:"items"`
	Capped bool          `json:"capped"`
}

type searchItemsInput struct {
	Query     string          `json:"query"`
	ItemTypes []string        `json:"item_types,omitempty" jsonschema:"pr, issue"`
	Repo      repoFilterInput `json:"repo,omitzero" jsonschema:"owner and name suffice if unique among visible repos"`
	State     string          `json:"state,omitempty" jsonschema:"open, closed, merged or all; default open"`
	Semantic  bool            `json:"semantic,omitempty" jsonschema:"rank by meaning across titles, descriptions, and comments instead of matching text; returns keyword matches if search by meaning is off in Forge Settings"`
	Limit     int             `json:"limit,omitempty"`
}

type searchResult struct {
	Workspace      *WorkspaceRef `json:"workspace,omitempty"`
	Item           itemRef       `json:"item"`
	LastActivityAt string        `json:"last_activity_at"`
	Score          *float32      `json:"score,omitempty" jsonschema:"similarity to the query when semantic is set; compare only within one response"`
	// recency is the activity the backend ordered text matches by; it is not
	// part of the tool output.
	recency time.Time
}

type searchItemsOutput struct {
	Hints   []resultHint   `json:"hints,omitempty"`
	Results []searchResult `json:"results"`
	Capped  bool           `json:"capped"`
}

func (s *Server) registerReadTools(server *mcp.Server) {
	addTool(server, &mcp.Tool{
		Name:        "kenn_forge_list_repos",
		Description: "List tracked repositories and their sync freshness.",
	}, wrapTool(s.listRepos))
	addTool(server, &mcp.Tool{
		Name:        "kenn_forge_list_activity",
		Description: "List recent cached activity.",
	}, wrapTool(s.listActivity))
	addTool(server, &mcp.Tool{
		Name:        "kenn_forge_search_items",
		Description: "Search cached PRs and issues by text, including quiet ones. Set semantic to rank by meaning instead, best match first.",
	}, wrapTool(s.searchItems))
}

const toolErrorMetaKey = "io.kenn.forge/error"

// ignoredArgumentsMetaKey lists argument fields a tool accepted but did not use.
const ignoredArgumentsMetaKey = "io.kenn.forge/ignored_arguments"

type toolErrorEvidence struct {
	Kind      string         `json:"kind"`
	Code      string         `json:"code,omitempty"`
	Message   string         `json:"message"`
	Retryable bool           `json:"retryable"`
	Ambiguous bool           `json:"ambiguous"`
	Details   map[string]any `json:"details,omitempty"`
}

type toolErrorOutput struct {
	Error toolErrorEvidence `json:"error"`
}

func wrapTool[In, Out any](
	fn func(context.Context, In) (Out, error),
) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		out, err := fn(ctx, in)
		if err == nil {
			return nil, out, nil
		}
		payload := toolErrorOutput{Error: toolErrorEvidence{
			Kind: "tool_error", Message: err.Error(),
		}}
		if backendErr, ok := errors.AsType[*Error](err); ok {
			payload.Error = toolErrorEvidence{
				Kind: backendErr.Kind, Code: backendErr.Code, Message: backendErr.Message,
				Retryable: backendErr.Retryable, Ambiguous: backendErr.Ambiguous,
				Details: backendErr.Details,
			}
		}
		content, marshalErr := json.Marshal(payload)
		if marshalErr != nil {
			return nil, out, fmt.Errorf("marshal MCP tool error: %w", marshalErr)
		}
		result := &mcp.CallToolResult{
			Meta: mcp.Meta{toolErrorMetaKey: payload.Error},
			Content: []mcp.Content{&mcp.TextContent{
				Text: string(content),
			}},
		}
		result.SetError(err)
		return result, out, nil
	}
}

func (s *Server) listRepos(ctx context.Context, in listReposInput) (listReposOutput, error) {
	rows, err := s.backend.ListRepositories(ctx, RepositoryListOptions{IncludeSummaries: true})
	if err != nil {
		return listReposOutput{}, err
	}
	limit := in.Limit
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	out := listReposOutput{Repos: make([]repoRow, 0, len(rows))}
	for _, row := range rows {
		repo := row.Repository
		platformRepoID, repositoryUUID, repositoryDID := repositoryKeyFields(repo.Key)
		out.Repos = append(out.Repos, repoRow{
			Provider:                repo.Provider,
			PlatformHost:            repo.PlatformHost,
			PlatformRepoID:          platformRepoID,
			BitbucketRepositoryUUID: repositoryUUID,
			TangledRepositoryDID:    repositoryDID,
			Owner:                   repo.Owner,
			Name:                    repo.Name,
			RepoPath:                repositoryPath(repo),
			OpenPRCount:             row.OpenPRCount,
			OpenIssueCount:          row.OpenIssueCount,
			LastSyncCompletedAt:     row.LastSyncCompletedAt,
			LastSyncError:           row.LastSyncError,
		})
	}
	return out, nil
}

func (s *Server) listActivity(ctx context.Context, in listActivityInput) (listActivityOutput, error) {
	limit, hints := clampLimitHint("limit", in.Limit, 50, 200)
	repo, err := s.repositoryFilter(ctx, in.Repo, "repo.")
	if err != nil {
		return listActivityOutput{}, err
	}
	resp, err := s.backend.ListActivity(ctx, ActivityQuery{
		Since:      sinceToRFC3339(firstNonEmpty(in.Since, "24h")),
		Repository: repo, ActivityTypes: slices.Clone(in.Types),
		Search: in.Search, After: in.After,
	})
	if err != nil {
		return listActivityOutput{}, err
	}
	capped := resp.Capped || len(resp.Items) > limit
	if len(resp.Items) > limit {
		resp.Items = resp.Items[:limit]
	}
	out := listActivityOutput{Items: make([]activityRow, 0, len(resp.Items)), Capped: capped, Hints: hints}
	for _, item := range resp.Items {
		row := activityRow{
			ID:           item.ID,
			Cursor:       item.Cursor,
			ActivityType: item.ActivityType,
			Item:         item.itemRef(),
			Workspace:    item.Workspace,
			Author:       item.Author,
			CommitAuthor: item.CommitAuthor,
			ItemAuthor:   item.ItemAuthor,
			CreatedAt:    item.CreatedAt,
			BodyPreview:  item.BodyPreview,
			ActivityURL:  item.ActivityURL,
		}
		if item.ActivityType == "notification" {
			row.NotificationStatus = item.ItemState
		}
		out.Items = append(out.Items, row)
	}
	return out, nil
}

func (s *Server) searchItems(ctx context.Context, in searchItemsInput) (searchItemsOutput, error) {
	if strings.TrimSpace(in.Query) == "" {
		return searchItemsOutput{}, errors.New("query is required")
	}
	state := strings.TrimSpace(in.State)
	if state == "" {
		state = "open"
	}
	if state != "open" && state != "closed" && state != "merged" && state != "all" {
		return searchItemsOutput{}, errors.New("state must be open, closed, merged, or all")
	}
	limit, hints := clampLimitHint("limit", in.Limit, 25, 100)
	repo, err := s.repositoryFilter(ctx, in.Repo, "repo.")
	if err != nil {
		return searchItemsOutput{}, err
	}
	includePR, includeIssue, err := itemTypeSelection(in.ItemTypes)
	if err != nil {
		return searchItemsOutput{}, err
	}

	var pulls, issues []searchResult
	if includePR {
		pulls, err = s.searchPulls(ctx, in.Query, in.Semantic, state, repo, limit)
	}
	if err == nil && includeIssue && state != "merged" {
		issues, err = s.searchIssues(ctx, in.Query, in.Semantic, state, repo, limit)
	}
	if err != nil {
		problem, ok := errors.AsType[*Error](err)
		if !in.Semantic || !ok || (problem.Details["reason"] != "semanticSearchUnavailable" && problem.Details["reason"] != "semanticSearchOff") {
			return searchItemsOutput{}, err
		}
		in.Semantic = false
		out, err := s.searchItems(ctx, in)
		if err != nil {
			return searchItemsOutput{}, err
		}
		out.Hints = append(out.Hints, resultHint{Code: "keyword_results", Message: problem.Message})
		return out, nil
	}
	results := mergeSearchResults(pulls, issues, in.Semantic)
	capped := len(results) > limit
	results = results[:min(limit, len(results))]
	out := searchItemsOutput{Results: results, Capped: capped}
	if len(results) == 0 {
		var hidden bool
		if strings.TrimSpace(in.State) == "" {
			probe := in
			probe.State, probe.Limit = "all", 1
			found, probeErr := s.searchItems(ctx, probe)
			hidden = probeErr == nil && len(found.Results) > 0
		}
		if hidden {
			out.Hints = append(out.Hints, resultHint{Code: "excluded_default_state", Message: "The default state is open; closed, merged, or locked items match", RetryWith: map[string]any{"state": "all"}})
		}
		parsedQuery := db.ParseSearchQuery(in.Query)
		if !hidden && len(parsedQuery.Include)+len(parsedQuery.IncludeTeams) > 1 {
			out.Hints = append(out.Hints, resultHint{Code: "every_word_required", Message: "Every included search term must match; try fewer terms"})
		}
	}
	out.Hints = append(out.Hints, hints...)
	return out, nil
}

// searchPulls asks the list for the exact state, so the provider owner
// filters before it ranks or pages. The tool's closed excludes merged pull
// requests, which the list calls closed_unmerged. One row past limit shows
// that there are more.
func (s *Server) searchPulls(
	ctx context.Context,
	text string,
	semantic bool,
	state string,
	repo RepositoryIdentity,
	limit int,
) ([]searchResult, error) {
	if state == "closed" {
		state = "closed_unmerged"
	}
	rows, err := s.backend.ListPulls(ctx, ItemListQuery{
		Repository: repo, State: state, Text: text, Semantic: semantic, Limit: limit + 1,
	})
	if err != nil {
		return nil, err
	}
	out := make([]searchResult, 0, len(rows))
	for _, row := range rows {
		out = append(out, searchResult{
			Item:           row.itemRef(),
			LastActivityAt: formatMCPTime(row.LastActivityAt),
			Score:          row.SearchScore,
			Workspace:      row.Workspace,
			recency:        listRecency(row.LastActivityAt, row.WorkspaceRecencyAt),
		})
	}
	return out, nil
}

func (s *Server) searchIssues(
	ctx context.Context,
	text string,
	semantic bool,
	state string,
	repo RepositoryIdentity,
	limit int,
) ([]searchResult, error) {
	rows, err := s.backend.ListIssues(ctx, ItemListQuery{
		Repository: repo, State: state, Text: text, Semantic: semantic, Limit: limit + 1,
	})
	if err != nil {
		return nil, err
	}
	out := make([]searchResult, 0, len(rows))
	for _, row := range rows {
		out = append(out, searchResult{
			Item:           row.itemRef(),
			LastActivityAt: formatMCPTime(row.LastActivityAt),
			Score:          row.SearchScore,
			Workspace:      row.Workspace,
			recency:        listRecency(row.LastActivityAt, row.WorkspaceRecencyAt),
		})
	}
	return out, nil
}

func itemTypeSelection(values []string) (bool, bool, error) {
	if len(values) == 0 {
		return true, true, nil
	}
	var includePR, includeIssue bool
	for _, value := range values {
		switch value {
		case "pr":
			includePR = true
		case "issue":
			includeIssue = true
		default:
			return false, false, errors.New("item_types must contain only pr or issue")
		}
	}
	return includePR, includeIssue, nil
}

// mergeSearchResults interleaves text matches by recent activity and semantic
// matches by score. Each list arrives in backend order and keeps it: sorting a
// limited list again would make the limit decide which item leads.
func mergeSearchResults(pulls, issues []searchResult, semantic bool) []searchResult {
	merged := make([]searchResult, 0, len(pulls)+len(issues))
	for len(pulls) > 0 && len(issues) > 0 {
		issueLeads := issues[0].recency.After(pulls[0].recency)
		if semantic {
			issueLeads = scoreOf(issues[0]) > scoreOf(pulls[0])
		}
		if issueLeads {
			merged, issues = append(merged, issues[0]), issues[1:]
		} else {
			merged, pulls = append(merged, pulls[0]), pulls[1:]
		}
	}
	return append(append(merged, pulls...), issues...)
}

// listRecency is the activity time item lists order by: the later of provider
// activity and any workspace activity the list counted.
func listRecency(lastActivityAt, workspaceRecencyAt time.Time) time.Time {
	if workspaceRecencyAt.After(lastActivityAt) {
		return workspaceRecencyAt
	}
	return lastActivityAt
}

func scoreOf(result searchResult) float32 {
	if result.Score == nil {
		return 0
	}
	return *result.Score
}

func sinceToRFC3339(raw string) string {
	if d, err := time.ParseDuration(raw); err == nil {
		return time.Now().UTC().Add(-d).Format(time.RFC3339)
	}
	return raw
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
