package pullapi

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/semantic"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/platform"
)

// ProviderSource supplies hub-owned pull data without spoke-local
// workspace fields.
type ProviderSource interface {
	ListPulls(context.Context, ListQuery) ([]MergeRequestResponse, error)
	GetPull(context.Context, ItemIdentity) (MergeRequestDetailResponse, error)
	GetPulls(context.Context, []ItemIdentity) ([]MergeRequestDetailResponse, error)
	GetDiffDescriptor(context.Context, ItemIdentity) (providerplane.DiffDescriptor, error)
}

type ListQuery struct {
	Numbers       []int64
	Attributes    string
	Label         string
	Labels        []string
	ExcludeLabels []string
	Repo          string
	State         string
	Starred       bool
	InvolvesMe    bool
	Unassigned    bool
	Text          string
	TitleContains string
	Semantic      bool
	Limit         int
	Offset        int
	// NotInvolvesMe and Assigned are the opposites of InvolvesMe and Unassigned.
	NotInvolvesMe bool
	Assigned      bool
}

type ItemIdentity struct {
	Provider     string `json:"provider"`
	PlatformHost string `json:"platform_host"`
	Owner        string `json:"owner"`
	Name         string `json:"name"`
	Number       int    `json:"number" minimum:"1"`
}

type StackContext struct {
	ID       int64
	Name     string
	Position int
	Size     int
	Health   string
	Native   bool
	// MidStackBlocker is the member a merge would leave behind; see
	// stackContextResponse.MidStackBlocker.
	MidStackBlocker int
	Members         []StackMember
}

type StackMember struct {
	Number         int
	Title          string
	State          string
	CIStatus       string
	ReviewDecision string
	MergeableState string
	Position       int
	IsDraft        bool
	BaseBranch     string
	BlockedBy      *int
	// ReviewedHeadSHA is the head a merge of this member pins.
	ReviewedHeadSHA string
}

type DiffQuery struct {
	Whitespace string
	Commit     string
	From       string
	To         string
}

func (s *Handler) ListService(ctx context.Context, req ListQuery) ([]MergeRequestResponse, error) {
	subjects, discardSubjects := s.startWorkspaceSubjects(ctx)
	defer discardSubjects()
	var rows []MergeRequestResponse
	var err error
	if s.providerSource != nil {
		// The hub cannot see this server's workspaces, so apply workspace filters locally.
		var workspaceAttributes []string
		req.Attributes, workspaceAttributes = SplitWorkspaceAttributes(req.Attributes)
		matchesWorkspace := func(row MergeRequestResponse) bool {
			attribute := "no_workspace"
			if row.Workspace != nil {
				attribute = "has_workspace"
			}
			return slices.Contains(workspaceAttributes, attribute)
		}
		if len(workspaceAttributes) > 0 && req.Limit > 0 && req.TitleContains != "" {
			if slices.Contains(workspaceAttributes, "has_workspace") && !slices.Contains(workspaceAttributes, "no_workspace") {
				snapshot, err := subjects()
				if err != nil {
					return nil, httpapi.Internal("load workspace activity failed")
				}
				numbers := make(map[int64]struct{})
				for identity := range pullWorkspaceOverlays(snapshot) {
					number := int64(identity.ItemNumber)
					if len(req.Numbers) == 0 || slices.Contains(req.Numbers, number) {
						numbers[number] = struct{}{}
					}
				}
				if len(numbers) == 0 {
					return []MergeRequestResponse{}, nil
				}
				req.Numbers = make([]int64, 0, len(numbers))
				for number := range numbers {
					req.Numbers = append(req.Numbers, number)
				}
			}
			limit, skip := req.Limit, max(req.Offset, 0)
			req.Limit, req.Offset = 200, 0
			matches := []MergeRequestResponse{}
			for {
				page, err := s.providerSource.ListPulls(ctx, req)
				if err != nil {
					return nil, err
				}
				rows, err := s.overlayLocalWorkspaces(page, subjects)
				if err != nil {
					return nil, err
				}
				for _, row := range rows {
					if !matchesWorkspace(row) {
						continue
					}
					if skip > 0 {
						skip--
						continue
					}
					matches = append(matches, row)
					if len(matches) == limit {
						return matches, nil
					}
				}
				if len(page) < req.Limit {
					return matches, nil
				}
				req.Offset += len(page)
			}
		}
		rows, err = s.providerSource.ListPulls(ctx, req)
		if err != nil {
			return nil, err
		}
		rows, err = s.overlayLocalWorkspaces(rows, subjects)
		if err != nil || len(workspaceAttributes) == 0 {
			return rows, err
		}
		return slices.DeleteFunc(rows, func(row MergeRequestResponse) bool {
			return !matchesWorkspace(row)
		}), nil
	}
	rows, err = s.ListProviderService(ctx, req)
	if err != nil {
		return nil, err
	}
	return s.overlayLocalWorkspaces(rows, subjects)
}

// SplitWorkspaceAttributes removes has_workspace and no_workspace from comma-separated
// attributes and returns them separately.
func SplitWorkspaceAttributes(attributes string) (string, []string) {
	if attributes == "" {
		return "", nil
	}
	var forwarded, workspace []string
	for attribute := range strings.SplitSeq(attributes, ",") {
		if attribute == "has_workspace" || attribute == "no_workspace" {
			workspace = append(workspace, attribute)
		} else {
			forwarded = append(forwarded, attribute)
		}
	}
	return strings.Join(forwarded, ","), workspace
}

// ListProviderService returns provider-owned rows in hub order. It
// intentionally removes workspace fields before data crosses a spoke boundary.
func (s *Handler) ListProviderService(
	ctx context.Context, req ListQuery,
) ([]MergeRequestResponse, error) {
	output, err := s.listPullsRouteCore(ctx, &listPullsInput{
		Repo: req.Repo, State: req.State,
		Starred: req.Starred, InvolvesMe: req.InvolvesMe, Unassigned: req.Unassigned,
		NotInvolvesMe: req.NotInvolvesMe, Assigned: req.Assigned,
		Numbers: req.Numbers, Q: req.Text, TitleContains: req.TitleContains, Semantic: req.Semantic, Label: req.Label, Labels: req.Labels, ExcludeLabels: req.ExcludeLabels,
		Attributes: req.Attributes, Limit: req.Limit, Offset: req.Offset,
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

// RowsForItems returns list-pulls rows for the named visible pull requests in
// any state, without workspace references. Rows for repositories the list
// hides are omitted.
func (s *Handler) RowsForItems(
	ctx context.Context, items []db.RepoItemNumber,
) ([]MergeRequestResponse, error) {
	if len(items) == 0 {
		return nil, nil
	}
	output, err := s.listPullsRouteCore(ctx, &listPullsInput{State: "all"}, items)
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
) (MergeRequestDetailResponse, error) {
	subjects, discardSubjects := s.startWorkspaceSubjects(ctx)
	defer discardSubjects()
	var detail MergeRequestDetailResponse
	var err error
	if s.providerSource != nil {
		detail, err = s.providerSource.GetPull(ctx, item)
	} else {
		detail, err = s.GetProviderService(ctx, item)
	}
	if err != nil {
		return MergeRequestDetailResponse{}, err
	}
	detail.Workspace = nil
	return s.overlayLocalPullDetail(detail, subjects), nil
}

// GetServices reads an ordered batch and applies this node's workspace snapshot once.
func (s *Handler) GetServices(ctx context.Context, items []ItemIdentity) ([]MergeRequestDetailResponse, error) {
	if len(items) == 0 {
		return []MergeRequestDetailResponse{}, nil
	}
	subjects, discardSubjects := s.startWorkspaceSubjects(ctx)
	defer discardSubjects()
	var details []MergeRequestDetailResponse
	var err error
	if s.providerSource != nil {
		details, err = s.providerSource.GetPulls(ctx, items)
	} else {
		details, err = s.getProviderPulls(ctx, items)
	}
	if err != nil {
		return nil, err
	}
	for i := range details {
		details[i].Workspace = nil
		details[i] = s.overlayLocalPullDetail(details[i], subjects)
	}
	return details, nil
}

func (s *Handler) getProviderPulls(ctx context.Context, items []ItemIdentity) ([]MergeRequestDetailResponse, error) {
	details := make([]MergeRequestDetailResponse, 0, len(items))
	for _, item := range items {
		detail, err := s.GetProviderService(ctx, item)
		if err != nil {
			return nil, fmt.Errorf("PR %d context: %w", item.Number, err)
		}
		details = append(details, detail)
	}
	return details, nil
}

// GetCachedService returns one pull detail without refreshing viewer-specific
// UI operations or recording an interactive hot view on a local/hub node.
func (s *Handler) GetCachedService(ctx context.Context, item ItemIdentity) (MergeRequestDetailResponse, error) {
	subjects, discardSubjects := s.startWorkspaceSubjects(ctx)
	defer discardSubjects()
	var detail MergeRequestDetailResponse
	var err error
	if s.providerSource != nil {
		detail, err = s.providerSource.GetPull(ctx, item)
	} else {
		detail, err = s.providerPullDetail(ctx, item, cachedPullDetail)
	}
	if err != nil {
		return MergeRequestDetailResponse{}, err
	}
	detail.Workspace = nil
	return s.overlayLocalPullDetail(detail, subjects), nil
}

// GetProviderService returns hub-owned pull detail without a
// workspace reference from the hub machine.
func (s *Handler) GetProviderService(
	ctx context.Context, item ItemIdentity,
) (MergeRequestDetailResponse, error) {
	return s.providerPullDetail(ctx, item, interactivePullDetail)
}

func (s *Handler) providerPullDetail(
	ctx context.Context, item ItemIdentity, mode pullDetailMode,
) (MergeRequestDetailResponse, error) {
	output, err := s.getPullRouteCore(ctx, item.routeInput(), mode)
	if err != nil {
		return MergeRequestDetailResponse{}, err
	}
	detail := output.Body
	detail.Workspace = nil
	return detail, nil
}

// OverlayLocalWorkspaces replaces workspace references on provider rows
// with this machine's own, since a reference from another node names a
// workspace this machine cannot open. It returns a copy.
func (s *Handler) OverlayLocalWorkspaces(
	ctx context.Context, rows []MergeRequestResponse,
) ([]MergeRequestResponse, error) {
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
	rows []MergeRequestResponse, subjects func() (workspaceapi.WorkspaceSubjectSnapshot, error),
) ([]MergeRequestResponse, error) {
	rows = append(make([]MergeRequestResponse, 0, len(rows)), rows...)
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
	overlays := pullWorkspaceOverlays(snapshot)
	for i := range rows {
		identity := pullResponseIdentity(rows[i])
		activity, ok := overlays[identity]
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

func (s *Handler) overlayLocalPullDetail(
	detail MergeRequestDetailResponse, subjects func() (workspaceapi.WorkspaceSubjectSnapshot, error),
) MergeRequestDetailResponse {
	snapshot, err := subjects()
	if s.workspaceSubjects == nil || detail.MergeRequest == nil {
		return detail
	}
	if err != nil {
		slog.Warn("load workspace activity for pull detail failed", "err", err)
		return detail
	}
	identity := providerplane.ItemIdentity{
		Repository: platform.RepositoryIdentity{
			Provider: detail.Repo.Provider, PlatformHost: detail.Repo.PlatformHost,
			Key: detail.Repo.Key,
		},
		ItemType: "pr", ItemNumber: detail.MergeRequest.Number,
	}.Canonical()
	if activity, ok := pullWorkspaceOverlays(snapshot)[identity]; ok {
		workspace := activity.Workspace
		detail.Workspace = &workspace
	}
	return detail
}

func pullWorkspaceOverlays(
	snapshot workspaceapi.WorkspaceSubjectSnapshot,
) map[providerplane.ItemIdentity]workspaceapi.SubjectActivity {
	overlays := make(map[providerplane.ItemIdentity]workspaceapi.SubjectActivity)
	for key, activity := range snapshot.Subjects {
		if key.ItemType != db.WorkspaceItemTypePullRequest {
			continue
		}
		identity := providerplane.ItemIdentity{
			Repository: platform.RepositoryIdentity{
				Provider:     activity.Subject.Platform,
				PlatformHost: activity.Subject.PlatformHost,
				Key:          activity.Subject.RepoKey,
			},
			ItemType: "pr", ItemNumber: key.ItemNumber,
		}.Canonical()
		if identity.Valid() {
			overlays[identity] = activity
		}
	}
	return overlays
}

func pullResponseIdentity(row MergeRequestResponse) providerplane.ItemIdentity {
	return providerplane.ItemIdentity{
		Repository: platform.RepositoryIdentity{
			Provider: row.Repo.Provider, PlatformHost: row.Repo.PlatformHost,
			Key: row.Repo.Key,
		},
		ItemType: "pr", ItemNumber: row.Number,
	}.Canonical()
}

func (s *Handler) GetDiffService(
	ctx context.Context, item ItemIdentity, query DiffQuery,
) (httpapi.DiffResponse, error) {
	output, err := s.getDiffRouteCore(ctx, &getDiffInput{
		Provider: item.Provider, PlatformHost: item.PlatformHost,
		Owner: item.Owner, Name: item.Name, Number: item.Number,
		Whitespace: query.Whitespace, Commit: query.Commit, From: query.From, To: query.To,
	})
	if err != nil {
		return httpapi.DiffResponse{}, err
	}
	return output.Body, nil
}

func (s *Handler) GetFilesService(
	ctx context.Context, item ItemIdentity,
) (httpapi.FilesResponse, error) {
	output, err := s.getFilesRouteCore(ctx, &getFilesInput{
		Provider: item.Provider, PlatformHost: item.PlatformHost,
		Owner: item.Owner, Name: item.Name, Number: item.Number,
	})
	if err != nil {
		return httpapi.FilesResponse{}, err
	}
	return output.Body, nil
}

func (s *Handler) GetStackService(
	ctx context.Context, item ItemIdentity,
) (StackContext, error) {
	output, err := s.getStackForPRRouteCore(ctx, item.routeInput())
	if err != nil {
		return StackContext{}, err
	}
	stack := StackContext{
		ID: output.Body.StackID, Name: output.Body.StackName,
		Position: output.Body.Position, Size: output.Body.Size, Health: output.Body.Health,
		Native: output.Body.Native, MidStackBlocker: output.Body.MidStackBlocker,
		Members: make([]StackMember, 0, len(output.Body.Members)),
	}
	for _, member := range output.Body.Members {
		stack.Members = append(stack.Members, StackMember(member))
	}
	return stack, nil
}

func (stack StackContext) routeResponse() stackContextResponse {
	response := stackContextResponse{
		StackID: stack.ID, StackName: stack.Name, Position: stack.Position,
		Size: stack.Size, Health: stack.Health, Native: stack.Native,
		MidStackBlocker: stack.MidStackBlocker,
		Members:         make([]stackMemberResponse, 0, len(stack.Members)),
	}
	for _, member := range stack.Members {
		response.Members = append(response.Members, stackMemberResponse(member))
	}
	return response
}

func (item ItemIdentity) routeInput() *repoNumberInput {
	return &repoNumberInput{
		Provider: item.Provider, PlatformHost: item.PlatformHost,
		Owner: item.Owner, Name: item.Name, Number: item.Number,
	}
}

// listPullsByMeaning applies every list filter except q, then orders the
// matching pull requests by how closely their prose matches q before paging.
func (s *Handler) listPullsByMeaning(
	ctx context.Context, input *listPullsInput, items []db.RepoItemNumber,
) (*listPullsOutput, error) {
	if err := httpapi.SemanticSearchAvailable(input.Q, s.semantic != nil); err != nil {
		return nil, err
	}
	filtered := *input
	filtered.Q, filtered.Semantic, filtered.Limit, filtered.Offset = "", false, 0, 0
	output, err := s.listPullsRouteCore(ctx, &filtered, items)
	if err != nil {
		return nil, err
	}
	ranked, err := semantic.Rank(ctx, s.semantic, input.Q, "pr", output.Body,
		func(row MergeRequestResponse) db.RepoItemNumber {
			return db.RepoItemNumber{RepoID: row.RepoID, Number: row.Number}
		}, input.Offset, input.Limit)
	if err != nil {
		return nil, httpapi.SemanticSearchFailed(err)
	}
	rows := make([]MergeRequestResponse, 0, len(ranked))
	for _, match := range ranked {
		match.Row.SearchScore = &match.Score
		rows = append(rows, match.Row)
	}
	return &listPullsOutput{Body: rows}, nil
}
