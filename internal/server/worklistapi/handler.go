// Package worklistapi serves agent-authored worklists to the UI. Agents write
// worklists through MCP, or hand the maintainer a link this package previews
// and imports once they confirm. It also reads, dismisses, and restores
// worklists, and marks items handled.
package worklistapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/issueapi"
	"go.kenn.io/forge/internal/server/pullapi"
	"go.kenn.io/forge/platform"
)

// ChangedEvent is the server-sent event published after every worklist
// write, dismissal, restore, or handled-mark change.
const ChangedEvent = "worklists_changed"

type ChangedEventData struct {
	WorklistID int64 `json:"worklist_id"`
}

// ProviderSource reads hub-owned worklists without workspace references.
type ProviderSource interface {
	GetWorklist(ctx context.Context, id int64, involvesMe bool) (WorklistResponse, error)
}

type Deps struct {
	DB       *db.DB
	Resolver *httpapi.RepositoryResolver
	Pulls    *pullapi.Handler
	Issues   *issueapi.Handler
	Now      func() time.Time
	// FilterRepos keeps the repositories this node tracks. Nil tracks every
	// active repository.
	FilterRepos func([]db.Repo) []db.Repo
	// ProviderSource is set on spokes, which read worklists from the hub.
	ProviderSource ProviderSource
	// Broadcast publishes an event to connected clients. It may be nil.
	Broadcast func(eventType string, data any)
	// Put writes an imported worklist through the same path as MCP and
	// returns HTTP problems.
	Put func(context.Context, mcpserver.WorklistPut) (mcpserver.WorklistPutResult, error)
	// ViewerLogins resolves the authenticated viewer per repository for the
	// items' Involves me flag. Nil leaves every item uninvolved.
	ViewerLogins func(context.Context, []db.RepoFilter) ([]db.RepoViewerLogin, error)
}

type Handler struct {
	db             *db.DB
	resolver       *httpapi.RepositoryResolver
	pulls          *pullapi.Handler
	issues         *issueapi.Handler
	now            func() time.Time
	filterRepos    func([]db.Repo) []db.Repo
	providerSource ProviderSource
	broadcast      func(eventType string, data any)
	put            func(context.Context, mcpserver.WorklistPut) (mcpserver.WorklistPutResult, error)
	viewerLogins   func(context.Context, []db.RepoFilter) ([]db.RepoViewerLogin, error)
}

func New(deps Deps) *Handler {
	return &Handler{
		db: deps.DB, resolver: deps.Resolver, pulls: deps.Pulls, issues: deps.Issues,
		now: deps.Now, filterRepos: deps.FilterRepos, providerSource: deps.ProviderSource,
		broadcast: deps.Broadcast, put: deps.Put, viewerLogins: deps.ViewerLogins,
	}
}

func (h *Handler) Register(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "list-worklists",
		Method:      http.MethodGet,
		Path:        "/worklists",
		Summary:     "List worklists",
		Tags:        []string{"Worklists"},
	}, h.listWorklists)
	huma.Register(api, huma.Operation{
		OperationID: "get-worklist",
		Method:      http.MethodGet,
		Path:        "/worklists/{id}",
		Summary:     "Get worklist",
		Tags:        []string{"Worklists"},
	}, h.getWorklist)
	huma.Register(api, huma.Operation{
		OperationID: "dismiss-worklist",
		Method:      http.MethodPost,
		Path:        "/worklists/{id}/dismiss",
		Summary:     "Dismiss worklist",
		Tags:        []string{"Worklists"},
	}, h.dismissWorklist)
	huma.Register(api, huma.Operation{
		OperationID: "undismiss-worklist",
		Method:      http.MethodPost,
		Path:        "/worklists/{id}/undismiss",
		Summary:     "Restore dismissed worklist",
		Tags:        []string{"Worklists"},
	}, h.undismissWorklist)
	huma.Register(api, huma.Operation{
		OperationID: "set-worklist-items-handled",
		Method:      http.MethodPost,
		Path:        "/worklists/{id}/handled",
		Summary:     "Mark worklist items handled or unhandled",
		Tags:        []string{"Worklists"},
	}, h.setItemsHandled)
	h.registerImport(api)
	h.registerLink(api)
}

type setItemsHandledInput struct {
	ID   int64 `path:"id"`
	Body SetWorklistItemsHandledBody
}

func (h *Handler) setItemsHandled(
	ctx context.Context, input *setItemsHandledInput,
) (*httpapi.BodyOutput[WorklistHandledResponse], error) {
	response, err := h.SetHandledService(ctx, input.ID, input.Body.Items, input.Body.Handled)
	if err != nil {
		return nil, err
	}
	if federationRequest(ctx) {
		response.Worklist.WorkspaceID = ""
	}
	return &httpapi.BodyOutput[WorklistHandledResponse]{Body: response}, nil
}

// SetHandledService marks or unmarks items on a worklist. Every item must be
// on the list; otherwise nothing changes.
func (h *Handler) SetHandledService(
	ctx context.Context, id int64, refs []WorklistItemRef, handled bool,
) (WorklistHandledResponse, error) {
	keys := make([]db.WorklistItemKey, 0, len(refs))
	repos := make([]httpapi.RepoRefResponse, 0, len(refs))
	for i, ref := range refs {
		identity := platform.RepositoryIdentity{
			Provider: ref.Provider, PlatformHost: ref.PlatformHost, Key: ref.RepoKey,
		}.Canonical()
		if !identity.Valid() {
			return WorklistHandledResponse{}, httpapi.Validation(
				fmt.Sprintf("body.items[%d]", i), "a verified repository identity is required",
			)
		}
		repo, err := h.db.GetRepositoryByProviderID(ctx, identity)
		if err != nil {
			return WorklistHandledResponse{}, httpapi.Internal("read repository failed")
		}
		if repo == nil {
			return WorklistHandledResponse{}, httpapi.NotFound(
				httpapi.CodeRepoNotFound, "repository not found", map[string]any{"item_index": i},
			)
		}
		keys = append(keys, db.WorklistItemKey{RepoID: repo.Repository.ID, ItemType: ref.ItemType, ItemNumber: ref.Number})
		repos = append(repos, h.resolver.Ref(repo.Repository))
	}
	err := h.db.SetWorklistItemsHandled(ctx, id, keys, handled, h.now())
	if errors.Is(err, db.ErrWorklistNotFound) {
		return WorklistHandledResponse{}, NotFound(id)
	}
	if notOnList, ok := errors.AsType[*db.WorklistItemNotOnListError](err); ok {
		return WorklistHandledResponse{}, httpapi.NotFound(
			httpapi.CodeNotFound, "item is not on the worklist",
			map[string]any{"worklist_id": id, "item_index": notOnList.Index},
		)
	}
	if err != nil {
		return WorklistHandledResponse{}, httpapi.Internal("update worklist failed")
	}
	h.PublishChanged(id)
	tracked, err := h.TrackedRepoIDs(ctx)
	if err != nil {
		return WorklistHandledResponse{}, err
	}
	detail, err := h.db.GetWorklist(ctx, id, tracked)
	if errors.Is(err, db.ErrWorklistNotFound) {
		return WorklistHandledResponse{}, NotFound(id)
	}
	if err != nil {
		return WorklistHandledResponse{}, httpapi.Internal("read worklist failed")
	}
	marks := make(map[db.WorklistItemKey]*time.Time, len(detail.Items))
	for _, item := range detail.Items {
		marks[db.WorklistItemKey{RepoID: item.RepoID, ItemType: item.ItemType, ItemNumber: item.ItemNumber}] = item.HandledAt
	}
	response := WorklistHandledResponse{
		Worklist: summaryResponse(db.SummarizeWorklist(*detail)),
		Items:    make([]WorklistItemMarkResponse, 0, len(refs)),
	}
	for i, ref := range refs {
		response.Items = append(response.Items, WorklistItemMarkResponse{
			Repo: repos[i], ItemType: ref.ItemType, Number: ref.Number,
			HandledAt: formatTimePtr(marks[keys[i]]),
		})
	}
	return response, nil
}

type listWorklistsInput struct {
	IncludeDismissed bool `query:"include_dismissed" doc:"Include dismissed worklists."`
}

type worklistIDInput struct {
	ID int64 `path:"id"`
}

func (h *Handler) listWorklists(
	ctx context.Context, input *listWorklistsInput,
) (*httpapi.BodyOutput[ListWorklistsResponse], error) {
	worklists, err := h.ListService(ctx, input.IncludeDismissed)
	if err != nil {
		return nil, err
	}
	if federationRequest(ctx) {
		for i := range worklists {
			worklists[i].WorkspaceID = ""
		}
	}
	return &httpapi.BodyOutput[ListWorklistsResponse]{Body: ListWorklistsResponse{Worklists: worklists}}, nil
}

type getWorklistInput struct {
	ID         int64 `path:"id"`
	InvolvesMe bool  `query:"involves_me" doc:"Mark the items that involve the authenticated viewer. Resolving the viewer may call providers, so reads leave it off unless a filter needs it."`
}

func (h *Handler) getWorklist(
	ctx context.Context, input *getWorklistInput,
) (*httpapi.BodyOutput[WorklistResponse], error) {
	var (
		worklist WorklistResponse
		err      error
	)
	if federationRequest(ctx) {
		worklist, err = h.GetProviderService(ctx, input.ID, input.InvolvesMe)
	} else {
		worklist, err = h.GetService(ctx, input.ID, input.InvolvesMe)
	}
	if err != nil {
		return nil, err
	}
	return &httpapi.BodyOutput[WorklistResponse]{Body: worklist}, nil
}

func (h *Handler) dismissWorklist(
	ctx context.Context, input *worklistIDInput,
) (*httpapi.BodyOutput[WorklistSummaryResponse], error) {
	summary, err := h.SetDismissedService(ctx, input.ID, true)
	if err != nil {
		return nil, err
	}
	if federationRequest(ctx) {
		summary.WorkspaceID = ""
	}
	return &httpapi.BodyOutput[WorklistSummaryResponse]{Body: summary}, nil
}

func (h *Handler) undismissWorklist(
	ctx context.Context, input *worklistIDInput,
) (*httpapi.BodyOutput[WorklistSummaryResponse], error) {
	summary, err := h.SetDismissedService(ctx, input.ID, false)
	if err != nil {
		return nil, err
	}
	if federationRequest(ctx) {
		summary.WorkspaceID = ""
	}
	return &httpapi.BodyOutput[WorklistSummaryResponse]{Body: summary}, nil
}

// federationRequest reports a request from another node. That node cannot
// tell which machine a workspace ID names, so responses to it carry none.
func federationRequest(ctx context.Context) bool {
	_, ok := federationauth.PrincipalFromContext(ctx)
	return ok
}

func (h *Handler) PublishChanged(worklistID int64) {
	if h != nil && h.broadcast != nil {
		h.broadcast(ChangedEvent, ChangedEventData{WorklistID: worklistID})
	}
}

func NotFound(id int64) error {
	return httpapi.NotFound(httpapi.CodeWorklistNotFound, "worklist not found", map[string]any{"worklist_id": id})
}

// ListService returns worklist summaries, most recently updated first.
func (h *Handler) ListService(ctx context.Context, includeDismissed bool) ([]WorklistSummaryResponse, error) {
	tracked, err := h.TrackedRepoIDs(ctx)
	if err != nil {
		return nil, err
	}
	summaries, err := h.db.ListWorklists(ctx, includeDismissed, tracked)
	if err != nil {
		return nil, httpapi.Internal("list worklists failed")
	}
	out := make([]WorklistSummaryResponse, 0, len(summaries))
	for _, summary := range summaries {
		out = append(out, summaryResponse(summary))
	}
	return out, nil
}

func (h *Handler) SetDismissedService(
	ctx context.Context, id int64, dismissed bool,
) (WorklistSummaryResponse, error) {
	if err := h.db.SetWorklistDismissed(ctx, id, dismissed, h.now()); err != nil {
		if errors.Is(err, db.ErrWorklistNotFound) {
			return WorklistSummaryResponse{}, NotFound(id)
		}
		return WorklistSummaryResponse{}, httpapi.Internal("update worklist failed")
	}
	h.PublishChanged(id)
	tracked, err := h.TrackedRepoIDs(ctx)
	if err != nil {
		return WorklistSummaryResponse{}, err
	}
	summary, err := h.db.GetWorklistSummary(ctx, id, tracked)
	if errors.Is(err, db.ErrWorklistNotFound) {
		return WorklistSummaryResponse{}, NotFound(id)
	}
	if err != nil {
		return WorklistSummaryResponse{}, httpapi.Internal("read worklist failed")
	}
	return summaryResponse(*summary), nil
}

// ClearMarksService unmarks every handled item on a worklist and returns how
// many it unmarked.
func (h *Handler) ClearMarksService(ctx context.Context, id int64) (int, error) {
	cleared, err := h.db.ClearWorklistMarks(ctx, id)
	if errors.Is(err, db.ErrWorklistNotFound) {
		return 0, NotFound(id)
	}
	if err != nil {
		return 0, httpapi.Internal("clear worklist marks failed")
	}
	h.PublishChanged(id)
	return cleared, nil
}

// TrackedRepoIDs returns the repositories whose items can be live, or nil
// when every active repository is tracked.
func (h *Handler) TrackedRepoIDs(ctx context.Context) ([]int64, error) {
	if h.filterRepos == nil {
		return nil, nil
	}
	repos, err := h.db.ListRepos(ctx)
	if err != nil {
		return nil, httpapi.Internal("list repositories failed")
	}
	repos = h.filterRepos(repos)
	ids := make([]int64, 0, len(repos))
	for _, repo := range repos {
		ids = append(ids, repo.ID)
	}
	return ids, nil
}

// GetService returns a worklist with every item's freshness and its list
// row, carrying this machine's workspace references. A spoke reads the
// worklist from the hub. involvesMe marks the items that involve the viewer.
func (h *Handler) GetService(ctx context.Context, id int64, involvesMe bool) (WorklistResponse, error) {
	var (
		worklist WorklistResponse
		err      error
	)
	if h.providerSource != nil {
		worklist, err = h.providerSource.GetWorklist(ctx, id, involvesMe)
	} else {
		worklist, err = h.readWorklist(ctx, id, involvesMe)
	}
	if err != nil {
		return WorklistResponse{}, err
	}
	return h.overlayLocalWorkspaces(ctx, worklist)
}

// GetProviderService returns a worklist for another node, without workspace
// references.
func (h *Handler) GetProviderService(ctx context.Context, id int64, involvesMe bool) (WorklistResponse, error) {
	worklist, err := h.readWorklist(ctx, id, involvesMe)
	if err != nil {
		return WorklistResponse{}, err
	}
	worklist.WorkspaceID = ""
	return worklist, nil
}

func (h *Handler) overlayLocalWorkspaces(
	ctx context.Context, worklist WorklistResponse,
) (WorklistResponse, error) {
	// The index slices start non-nil so NilAway can prove the loops below,
	// which range over each overlay result, never index a nil slice.
	var (
		pulls      []pullapi.MergeRequestResponse
		pullIndex  = []int{}
		issues     []issueapi.IssueResponse
		issueIndex = []int{}
	)
	for i, item := range worklist.Items {
		switch {
		case item.Pull != nil:
			pulls, pullIndex = append(pulls, *item.Pull), append(pullIndex, i)
		case item.Issue != nil:
			issues, issueIndex = append(issues, *item.Issue), append(issueIndex, i)
		}
	}
	if len(pulls) > 0 {
		overlaid, err := h.pulls.OverlayLocalWorkspaces(ctx, pulls)
		if err != nil {
			return WorklistResponse{}, err
		}
		for i := range overlaid {
			worklist.Items[pullIndex[i]].Pull = &overlaid[i]
		}
	}
	if len(issues) > 0 {
		overlaid, err := h.issues.OverlayLocalWorkspaces(ctx, issues)
		if err != nil {
			return WorklistResponse{}, err
		}
		for i := range overlaid {
			worklist.Items[issueIndex[i]].Issue = &overlaid[i]
		}
	}
	return worklist, nil
}

func (h *Handler) readWorklist(ctx context.Context, id int64, involvesMe bool) (WorklistResponse, error) {
	tracked, err := h.TrackedRepoIDs(ctx)
	if err != nil {
		return WorklistResponse{}, err
	}
	detail, err := h.db.GetWorklist(ctx, id, tracked)
	if errors.Is(err, db.ErrWorklistNotFound) {
		return WorklistResponse{}, NotFound(id)
	}
	if err != nil {
		return WorklistResponse{}, httpapi.Internal("read worklist failed")
	}
	repos := make(map[int64]httpapi.RepoRefResponse)
	var (
		repoRows              []db.Repo
		pullItems, issueItems []db.RepoItemNumber
		visibleSubjects       []db.WorkspaceSubjectKey
	)
	for _, item := range detail.Items {
		if _, ok := repos[item.RepoID]; !ok {
			repo, err := h.db.GetRepoByID(ctx, item.RepoID)
			if err != nil || repo == nil {
				return WorklistResponse{}, httpapi.Internal("read worklist repository failed")
			}
			repos[item.RepoID] = h.resolver.Ref(*repo)
			repoRows = append(repoRows, *repo)
		}
		if item.Live == nil {
			continue
		}
		key := db.RepoItemNumber{RepoID: item.RepoID, Number: item.ItemNumber}
		visibleSubjects = append(visibleSubjects, worklistSubjectKey(item))
		if item.ItemType == db.ItemTypePR {
			pullItems = append(pullItems, key)
		} else {
			issueItems = append(issueItems, key)
		}
	}
	var involved map[db.WorkspaceSubjectKey]struct{}
	if involvesMe {
		involved, err = h.involvedSubjects(ctx, repoRows, visibleSubjects)
		if err != nil {
			return WorklistResponse{}, err
		}
	}
	pulls, err := h.pulls.RowsForItems(ctx, pullItems)
	if err != nil {
		return WorklistResponse{}, err
	}
	issues, err := h.issues.RowsForItems(ctx, issueItems)
	if err != nil {
		return WorklistResponse{}, err
	}
	pullRows := make(map[db.RepoItemNumber]*pullapi.MergeRequestResponse, len(pulls))
	for i := range pulls {
		pullRows[db.RepoItemNumber{RepoID: pulls[i].RepoID, Number: pulls[i].Number}] = &pulls[i]
	}
	issueRows := make(map[db.RepoItemNumber]*issueapi.IssueResponse, len(issues))
	for i := range issues {
		issueRows[db.RepoItemNumber{RepoID: issues[i].RepoID, Number: issues[i].Number}] = &issues[i]
	}

	out := WorklistResponse{
		ID: detail.ID, Title: detail.Title, Recipe: detail.Recipe, CreatedBy: detail.CreatedBy,
		WorkspaceID: detail.WorkspaceID, CreatedAt: formatTime(detail.CreatedAt),
		UpdatedAt: formatTime(detail.UpdatedAt), DismissedAt: formatTimePtr(detail.DismissedAt),
		Items: make([]WorklistItemResponse, 0, len(detail.Items)),
	}
	for _, item := range detail.Items {
		key := db.RepoItemNumber{RepoID: item.RepoID, Number: item.ItemNumber}
		response := WorklistItemResponse{
			Position: item.Position, Repo: repos[item.RepoID], ItemType: item.ItemType,
			Number: item.ItemNumber, Title: item.Title, URL: item.URL, Score: item.Score,
			Section: item.Section, Note: item.Note, Caveat: item.Caveat, CaveatLevel: item.CaveatLevel,
			WrittenAt: formatTime(item.WrittenAt), Snapshot: stateResponse(item.Snapshot),
			Freshness: string(item.Freshness), Changes: changesResponse(item.Changes),
			HandledAt: formatTimePtr(item.HandledAt),
		}
		if item.Live != nil {
			live := stateResponse(*item.Live)
			response.Live = &live
			_, response.InvolvesViewer = involved[worklistSubjectKey(item)]
			if item.ItemType == db.ItemTypePR {
				response.Pull = pullRows[key]
			} else {
				response.Issue = issueRows[key]
			}
		}
		out.Items = append(out.Items, response)
	}
	return out, nil
}

// involvedSubjects names the items that involve the authenticated viewer, by
// the same rule as the pull request and issue lists' Involves me filter.
func (h *Handler) involvedSubjects(
	ctx context.Context, repos []db.Repo, subjects []db.WorkspaceSubjectKey,
) (map[db.WorkspaceSubjectKey]struct{}, error) {
	if h.viewerLogins == nil || len(subjects) == 0 {
		return nil, nil
	}
	filters := make([]db.RepoFilter, 0, len(repos))
	for _, repo := range repos {
		filters = append(filters, db.RepoFilter{
			Platform: repo.Platform, PlatformHost: repo.PlatformHost, RepoOwner: repo.Owner, RepoName: repo.Name,
		})
	}
	// The flag only narrows a filter, so a node that cannot name its viewer
	// still serves the list, with no item marked.
	viewers, err := h.viewerLogins(ctx, filters)
	if err != nil {
		slog.WarnContext(ctx, "worklist viewer lookup failed", "err", err)
		return nil, nil
	}
	involved, err := h.db.ListInvolvedWorkspaceSubjectKeys(ctx, viewers, subjects)
	if err != nil {
		return nil, httpapi.Internal("read worklist involvement failed")
	}
	return involved, nil
}

func worklistSubjectKey(item db.WorklistItem) db.WorkspaceSubjectKey {
	itemType := db.WorkspaceItemTypeIssue
	if item.ItemType == db.ItemTypePR {
		itemType = db.WorkspaceItemTypePullRequest
	}
	return db.WorkspaceSubjectKey{RepoID: item.RepoID, ItemType: itemType, ItemNumber: item.ItemNumber}
}

func summaryResponse(summary db.WorklistSummary) WorklistSummaryResponse {
	return WorklistSummaryResponse{
		ID: summary.ID, Title: summary.Title, Recipe: summary.Recipe, CreatedBy: summary.CreatedBy,
		WorkspaceID: summary.WorkspaceID, ItemCount: summary.ItemCount,
		ChangedCount: summary.ChangedCount, GoneCount: summary.GoneCount,
		HandledCount: summary.HandledCount, RemainingCount: summary.RemainingCount,
		CreatedAt: formatTime(summary.CreatedAt), UpdatedAt: formatTime(summary.UpdatedAt),
		DismissedAt: formatTimePtr(summary.DismissedAt),
	}
}

func stateResponse(state db.WorklistItemState) WorklistItemStateResponse {
	return WorklistItemStateResponse{
		State: state.State, HeadSHA: state.HeadSHA, CommentCount: state.CommentCount,
		CIStatus: state.CIStatus, ReviewDecision: state.ReviewDecision,
		LastActivityAt: formatTimePtr(state.LastActivityAt), MergeQueued: state.MergeQueued,
	}
}

func changesResponse(changes db.WorklistChanges) WorklistChangesResponse {
	return WorklistChangesResponse{
		StateFrom: changes.StateFrom, StateTo: changes.StateTo,
		NewCommits: changes.NewCommits, NewComments: changes.NewComments,
		CIFrom: changes.CIFrom, CITo: changes.CITo,
		ReviewFrom: changes.ReviewFrom, ReviewTo: changes.ReviewTo,
	}
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

func formatTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	return new(formatTime(*t))
}
