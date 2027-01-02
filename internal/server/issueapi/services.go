package issueapi

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/semantic"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/platform"
)

// ProviderSource supplies hub-owned issue data without spoke-local
// workspace fields.
type ProviderSource interface {
	ListIssues(context.Context, ListQuery) ([]IssueResponse, error)
	GetIssue(context.Context, ItemIdentity) (IssueDetailResponse, error)
}

type ListQuery struct {
	Numbers        []int64
	Repo           string
	State          string
	Starred        bool
	InvolvesMe     bool
	Unassigned     bool
	ReferencedByPR bool
	Text           string
	TitleContains  string
	Semantic       bool
	Assignee       string
	Limit          int
	Offset         int
	// NotInvolvesMe, Assigned, and NotReferencedByPR are the opposites of the three filters above.
	NotInvolvesMe     bool
	Assigned          bool
	NotReferencedByPR bool
	Labels            []string
	ExcludeLabels     []string
	HideBots          bool
	// HasWorkspace and NoWorkspace keep issues with or without their own workspace on this server.
	HasWorkspace bool
	NoWorkspace  bool
}

type ItemIdentity struct {
	Provider     string
	PlatformHost string
	Owner        string
	Name         string
	Number       int
}

const (
	spokeWorkspaceFilterPageSize   = 200
	maxSpokeWorkspaceNumbersFilter = 200
)

func (s *Handler) ListService(ctx context.Context, req ListQuery) ([]IssueResponse, error) {
	subjects, discardSubjects := s.startWorkspaceSubjects(ctx)
	defer discardSubjects()
	var rows []IssueResponse
	var err error
	if s.providerSource != nil {
		// The hub cannot see this server's workspaces, so apply workspace filters locally
		// before applying pagination limits.
		hasWorkspace, noWorkspace := req.HasWorkspace && !req.NoWorkspace, req.NoWorkspace && !req.HasWorkspace
		req.HasWorkspace, req.NoWorkspace = false, false
		if (hasWorkspace || noWorkspace) && (req.Limit > 0 || req.Offset > 0) {
			if hasWorkspace {
				snapshot, err := subjects()
				if err != nil {
					return nil, httpapi.Internal("load workspace activity failed")
				}
				numbers := make(map[int64]struct{})
				for identity := range issueWorkspaceOverlays(snapshot) {
					number := int64(identity.ItemNumber)
					if len(req.Numbers) == 0 || slices.Contains(req.Numbers, number) {
						numbers[number] = struct{}{}
					}
				}
				if len(numbers) == 0 {
					return []IssueResponse{}, nil
				}
				if len(numbers) <= maxSpokeWorkspaceNumbersFilter {
					filtered := make([]int64, 0, len(numbers))
					for number := range numbers {
						filtered = append(filtered, number)
					}
					slices.Sort(filtered)
					req.Numbers = filtered
				}
			}
			limit, skip := req.Limit, max(req.Offset, 0)
			req.Limit, req.Offset = spokeWorkspaceFilterPageSize, 0
			matches := []IssueResponse{}
			for {
				page, err := s.providerSource.ListIssues(ctx, req)
				if err != nil {
					return nil, err
				}
				overlaid, err := s.overlayLocalWorkspaces(page, subjects)
				if err != nil {
					return nil, err
				}
				for _, row := range overlaid {
					if (row.Workspace != nil) != hasWorkspace {
						continue
					}
					if skip > 0 {
						skip--
						continue
					}
					matches = append(matches, row)
					if limit > 0 && len(matches) == limit {
						return matches, nil
					}
				}
				if len(page) < req.Limit {
					return matches, nil
				}
				req.Offset += len(page)
			}
		}
		rows, err = s.providerSource.ListIssues(ctx, req)
		if err != nil {
			return nil, err
		}
		rows, err = s.overlayLocalWorkspaces(rows, subjects)
		if err != nil || (!hasWorkspace && !noWorkspace) {
			return rows, err
		}
		return slices.DeleteFunc(rows, func(row IssueResponse) bool {
			return (row.Workspace != nil) != hasWorkspace
		}), nil
	}
	rows, err = s.ListProviderService(ctx, req)
	if err != nil {
		return nil, err
	}
	return s.overlayLocalWorkspaces(rows, subjects)
}

// ListProviderService returns provider-owned rows in hub order.
func (s *Handler) ListProviderService(
	ctx context.Context, req ListQuery,
) ([]IssueResponse, error) {
	output, err := s.listIssuesRouteCore(ctx, &listIssuesInput{
		Repo: req.Repo, State: req.State, Starred: req.Starred,
		InvolvesMe: req.InvolvesMe, Unassigned: req.Unassigned, ReferencedByPR: req.ReferencedByPR,
		NotInvolvesMe: req.NotInvolvesMe, Assigned: req.Assigned, NotReferencedByPR: req.NotReferencedByPR,
		Labels: req.Labels, ExcludeLabels: req.ExcludeLabels, HideBots: req.HideBots,
		HasWorkspace: req.HasWorkspace, NoWorkspace: req.NoWorkspace,
		Numbers: req.Numbers, Q: req.Text, TitleContains: req.TitleContains, Semantic: req.Semantic, Assignee: req.Assignee, Limit: req.Limit, Offset: req.Offset,
	}, nil)
	if err != nil {
		return nil, err
	}
	rows := output.Body
	for i := range rows {
		rows[i].Workspace = nil
		rows[i].LastWorkspaceActivityAt = ""
	}
	return rows, nil
}

// RowsForItems returns list-issues rows for the named visible issues in any
// state, without workspace references. Rows for repositories the list hides
// are omitted.
func (s *Handler) RowsForItems(
	ctx context.Context, items []db.RepoItemNumber,
) ([]IssueResponse, error) {
	if len(items) == 0 {
		return nil, nil
	}
	output, err := s.listIssuesRouteCore(ctx, &listIssuesInput{State: "all"}, items)
	if err != nil {
		return nil, err
	}
	rows := output.Body
	for i := range rows {
		rows[i].Workspace = nil
		rows[i].LastWorkspaceActivityAt = ""
	}
	return rows, nil
}

func (s *Handler) GetService(
	ctx context.Context, item ItemIdentity,
) (IssueDetailResponse, error) {
	subjects, discardSubjects := s.startWorkspaceSubjects(ctx)
	defer discardSubjects()
	var detail IssueDetailResponse
	var err error
	if s.providerSource != nil {
		detail, err = s.providerSource.GetIssue(ctx, item)
	} else {
		detail, err = s.GetProviderService(ctx, item)
	}
	if err != nil {
		return IssueDetailResponse{}, err
	}
	detail.Workspace = nil
	return s.overlayLocalIssueDetail(detail, subjects), nil
}

// GetProviderService returns hub-owned issue detail without a
// workspace reference from the hub machine.
func (s *Handler) GetProviderService(
	ctx context.Context, item ItemIdentity,
) (IssueDetailResponse, error) {
	output, err := s.getIssueRouteCore(ctx, &issueRepoNumberInput{
		Provider: item.Provider, PlatformHost: item.PlatformHost,
		Owner: item.Owner, Name: item.Name, Number: item.Number,
	})
	if err != nil {
		return IssueDetailResponse{}, err
	}
	detail := output.Body
	detail.Workspace = nil
	return detail, nil
}

// OverlayLocalWorkspaces replaces workspace references on provider rows
// with this machine's own, since a reference from another node names a
// workspace this machine cannot open. It returns a copy.
func (s *Handler) OverlayLocalWorkspaces(
	ctx context.Context, rows []IssueResponse,
) ([]IssueResponse, error) {
	subjects, discardSubjects := s.startWorkspaceSubjects(ctx)
	defer discardSubjects()
	return s.overlayLocalWorkspaces(rows, subjects)
}

// startWorkspaceSubjects starts reading this machine's workspace snapshot,
// which needs nothing from the provider read it overlays. It returns wait,
// which blocks for the result, and discard, which cancels a read that is no
// longer needed and waits for it to exit. Callers must defer discard.
func (s *Handler) startWorkspaceSubjects(
	ctx context.Context,
) (wait func() (workspaceapi.WorkspaceSubjectSnapshot, error), discard func()) {
	if s.workspaceSubjects == nil {
		return func() (workspaceapi.WorkspaceSubjectSnapshot, error) {
			return workspaceapi.WorkspaceSubjectSnapshot{}, nil
		}, func() {}
	}
	readCtx, cancel := context.WithCancel(ctx)
	var read sync.WaitGroup
	var snapshot workspaceapi.WorkspaceSubjectSnapshot
	var err error
	read.Go(func() { snapshot, err = s.workspaceSubjects(readCtx) })
	return func() (workspaceapi.WorkspaceSubjectSnapshot, error) {
			read.Wait()
			return snapshot, err
		}, func() {
			cancel()
			read.Wait()
		}
}

func (s *Handler) overlayLocalWorkspaces(
	rows []IssueResponse, subjects func() (workspaceapi.WorkspaceSubjectSnapshot, error),
) ([]IssueResponse, error) {
	rows = append(make([]IssueResponse, 0, len(rows)), rows...)
	for i := range rows {
		rows[i].Workspace = nil
		rows[i].LastWorkspaceActivityAt = ""
	}
	snapshot, err := subjects()
	if s.workspaceSubjects == nil {
		return rows, nil
	}
	if err != nil {
		return nil, httpapi.Internal("load workspace activity failed")
	}
	overlays := issueWorkspaceOverlays(snapshot)
	for i := range rows {
		activity, ok := overlays[issueResponseIdentity(rows[i])]
		if !ok {
			continue
		}
		workspace := activity.Workspace
		rows[i].Workspace = &workspace
		if activity.ActivityAt != nil {
			rows[i].LastWorkspaceActivityAt = formatUTCRFC3339(*activity.ActivityAt)
		}
	}
	return rows, nil
}

func (s *Handler) overlayLocalIssueDetail(
	detail IssueDetailResponse, subjects func() (workspaceapi.WorkspaceSubjectSnapshot, error),
) IssueDetailResponse {
	snapshot, err := subjects()
	if s.workspaceSubjects == nil || detail.Issue == nil {
		return detail
	}
	if err != nil {
		slog.Warn("load workspace activity for issue detail failed", "err", err)
		return detail
	}
	identity := providerplane.ItemIdentity{
		Repository: platform.RepositoryIdentity{
			Provider: detail.Repo.Provider, PlatformHost: detail.Repo.PlatformHost,
			Key: detail.Repo.Key,
		},
		ItemType: "issue", ItemNumber: detail.Issue.Number,
	}.Canonical()
	if activity, ok := issueWorkspaceOverlays(snapshot)[identity]; ok {
		workspace := activity.Workspace
		detail.Workspace = &workspace
	}
	return detail
}

func issueWorkspaceOverlays(
	snapshot workspaceapi.WorkspaceSubjectSnapshot,
) map[providerplane.ItemIdentity]workspaceapi.SubjectActivity {
	overlays := make(map[providerplane.ItemIdentity]workspaceapi.SubjectActivity)
	for key, workspace := range snapshot.OwnReferences {
		if key.ItemType != db.WorkspaceItemTypeIssue {
			continue
		}
		identity := providerplane.ItemIdentity{
			Repository: snapshot.Repositories[key.RepoID],
			ItemType:   "issue", ItemNumber: key.ItemNumber,
		}.Canonical()
		if identity.Valid() {
			activity := snapshot.Subjects[key]
			activity.Workspace = workspace
			overlays[identity] = activity
		}
	}
	return overlays
}

func issueResponseIdentity(row IssueResponse) providerplane.ItemIdentity {
	return providerplane.ItemIdentity{
		Repository: platform.RepositoryIdentity{
			Provider: row.Repo.Provider, PlatformHost: row.Repo.PlatformHost,
			Key: row.Repo.Key,
		},
		ItemType: "issue", ItemNumber: row.Number,
	}.Canonical()
}

// listIssuesByMeaning applies every list filter except q, then orders the
// matching issues by how closely their prose matches q before paging.
func (s *Handler) listIssuesByMeaning(
	ctx context.Context, input *listIssuesInput, items []db.RepoItemNumber,
) (*listIssuesOutput, error) {
	index, err := httpapi.SemanticSearchIndex(input.Q, s.semantic)
	if err != nil {
		return nil, err
	}
	filtered := *input
	filtered.Q, filtered.Semantic, filtered.Limit, filtered.Offset = "", false, 0, 0
	output, err := s.listIssuesRouteCore(ctx, &filtered, items)
	if err != nil {
		return nil, err
	}
	ranked, err := semantic.Rank(ctx, index, input.Q, "issue", output.Body,
		func(row IssueResponse) db.RepoItemNumber {
			return db.RepoItemNumber{RepoID: row.RepoID, Number: row.Number}
		}, input.Offset, input.Limit)
	if err != nil {
		return nil, httpapi.SemanticSearchFailed(err)
	}
	rows := make([]IssueResponse, 0, len(ranked))
	for _, match := range ranked {
		match.Row.SearchScore = &match.Score
		rows = append(rows, match.Row)
	}
	return &listIssuesOutput{Body: rows}, nil
}
