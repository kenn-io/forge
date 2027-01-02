package pullapi

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/forge/internal/platformdb"

	"github.com/danielgtaylor/huma/v2"
	gh "github.com/google/go-github/v93/github"
	gitlabapi "gitlab.com/gitlab-org/api/client-go/v3"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/gitclone"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitealike"
)

var discussionIDPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)

const (
	maxFilePreviewBytes          int64 = 4 * 1024 * 1024
	availabilityCodeSelfApproval       = "self_approval"
)

type listPullsInput struct {
	Numbers       []int64  `query:"numbers" doc:"Item numbers in every repo unless repo is set; before pagination."`
	Attributes    string   `query:"attributes" doc:"Comma-separated PR inclusion filters: approved, not_approved, draft, not_draft, ready, merge_conflicts, no_merge_conflicts, failed_ci, passed_ci, merge_queue (in a merge queue, or removed from one and not queued again), merge_queued and not_merge_queued (open and in a merge queue or set to merge after CI, or not), has_workspace and no_workspace (with a workspace on this server, or not), fork and not_fork (the head branch lives in a fork, or not; an unknown head repository is not a fork), roborev_findings and roborev_clean (the newest roborev comment reviewing the current head reports findings, or none; see roborev_verdict). Mutually exclusive filters match either: draft, not_draft, or ready, failed_ci or passed_ci, approved or not_approved, merge_conflicts or no_merge_conflicts, merge_queued or not_merge_queued, has_workspace or no_workspace, fork or not_fork, and roborev_findings or roborev_clean. Every other selected filter, including involves_me and unassigned, must also match before pagination."`
	Label         string   `query:"label" doc:"Exact case-sensitive label name; applied before pagination."`
	Labels        []string `query:"labels,explode" doc:"Only include pull requests carrying every named label. Names match without case across repositories; applied before pagination."`
	ExcludeLabels []string `query:"exclude_labels,explode" doc:"Drop pull requests carrying any named label. Names match without case across repositories; applied before pagination."`
	Repo          string   `query:"repo" doc:"Repository filter. Accepts provider|platform_host/repo_path, with comma-separated values for multiple repositories."`
	State         string   `query:"state" doc:"open (default), closed (including merged), merged, closed_unmerged, or all."`
	Starred       bool     `query:"starred"`
	InvolvesMe    bool     `query:"involves_me" doc:"Only include pull requests involving the authenticated viewer."`
	Unassigned    bool     `query:"unassigned" doc:"Only include pull requests with no assignees."`
	Q             string   `query:"q"`
	TitleContains string   `query:"title_contains" doc:"Only include pull requests whose titles contain this text, ignoring case."`
	Semantic      bool     `query:"semantic" doc:"Rank titles, descriptions, and comments by meaning. Requires q and semantic search on the Forge that syncs providers."`
	Limit         int      `query:"limit"`
	Offset        int      `query:"offset"`
	// The opposites of involves_me and unassigned.
	NotInvolvesMe bool `query:"not_involves_me" doc:"Only include pull requests that do not involve the authenticated viewer. With involves_me, neither filter applies."`
	Assigned      bool `query:"assigned" doc:"Drop pull requests with no assignees; a pull request whose assignees never synchronized stays. With unassigned, neither filter applies."`
}

type listPullsOutput = httpapi.BodyOutput[[]MergeRequestResponse]

type repoNumberInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	CacheControl string `header:"Cache-Control" hidden:"true"`
}

type getPullOutput = httpapi.BodyOutput[MergeRequestDetailResponse]

type getMRImportMetadataOutput = httpapi.BodyOutput[mrImportMetadataResponse]

type statusOnlyOutput = httpapi.OKStatusOutput

type postCommentInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         struct {
		Body string `json:"body"`
	}
}

type postCommentOutput = httpapi.CreatedOutput[mergeRequestEventResponse]

type editCommentInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	CommentID    int64  `path:"comment_id"`
	Body         struct {
		Body string `json:"body"`
	}
}

type editCommentOutput = httpapi.BodyOutput[mergeRequestEventResponse]

type reactCommentInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	CommentID    int64  `path:"comment_id"`
	Body         httpapi.CommentReactionRequest
}
type reactCommentHostInput struct {
	Provider     string `path:"provider"`
	PlatformHost string `path:"platform_host"`
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	CommentID    int64  `path:"comment_id"`
	Body         httpapi.CommentReactionRequest
}
type reactCommentOutput struct {
	Status int `status:"204"`
}

type deleteCommentInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	CommentID    int64  `path:"comment_id"`
}

type deleteCommentOutput struct {
	Status int `status:"204"`
}

type getDiffReviewDraftOutput = httpapi.BodyOutput[diffReviewDraftResponse]

type createDiffReviewDraftCommentInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         struct {
		Body  string              `json:"body"`
		Range diffReviewLineRange `json:"range"`
	}
}

type createDiffReviewDraftCommentOutput = httpapi.CreatedOutput[diffReviewDraftComment]

type editDiffReviewDraftCommentInput struct {
	Provider       string `path:"provider"`
	PlatformHost   string
	Owner          string `path:"owner"`
	Name           string `path:"name"`
	Number         int    `path:"number"`
	DraftCommentID string `path:"draft_comment_id"`
	Body           struct {
		Body  string              `json:"body"`
		Range diffReviewLineRange `json:"range"`
	}
}

type editDiffReviewDraftCommentOutput = httpapi.BodyOutput[diffReviewDraftComment]

type deleteDiffReviewDraftCommentInput struct {
	Provider       string `path:"provider"`
	PlatformHost   string
	Owner          string `path:"owner"`
	Name           string `path:"name"`
	Number         int    `path:"number"`
	DraftCommentID string `path:"draft_comment_id"`
}

type publishDiffReviewDraftInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         struct {
		Body   string `json:"body,omitempty"`
		Action string `json:"action"`
		// ExpectedHeadSHA is the head of the diff the client displayed. If
		// omitted, a review without inline comments is bound to the stored
		// diff head, which can be newer than what the reviewer saw.
		ExpectedHeadSHA string `json:"expected_head_sha,omitempty"`
	}
}

type applyReviewSuggestionInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         struct {
		ExpectedHeadSHA string                             `json:"expected_head_sha,omitempty"`
		Message         string                             `json:"message,omitempty"`
		Suggestions     []applyReviewSuggestionRequestItem `json:"suggestions"`
	}
}

type applyReviewSuggestionRequestItem struct {
	ThreadID    string `json:"thread_id"`
	Replacement string `json:"replacement"`
}

type ApplyReviewSuggestionResponse struct {
	Status    string `json:"status"`
	CommitSHA string `json:"commit_sha,omitempty"`
	CommitURL string `json:"commit_url,omitempty"`
}

type applyReviewSuggestionOutput = httpapi.BodyOutput[ApplyReviewSuggestionResponse]

type discardDiffReviewDraftInput = repoNumberInput

type resolveDiffReviewThreadInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	ThreadID     string `path:"thread_id"`
}

type replyToDiscussionInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	DiscussionID string `path:"discussion_id"`
	Body         struct {
		Body string `json:"body"`
	}
}

type replyToDiscussionOutput = httpapi.CreatedOutput[mergeRequestEventResponse]

type resolveDiscussionInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	DiscussionID string `path:"discussion_id"`
	Body         struct {
		Resolved bool `json:"resolved"`
	}
}

type resolveDiscussionOutput = httpapi.OKStatusOutput

// discussionIDPattern validates GitLab discussion IDs which are 40-char lowercase hex strings.
func validateDiscussionID(discussionID string) error {
	if !discussionIDPattern.MatchString(discussionID) {
		return httpapi.Validation("path.discussion_id", "discussion_id must be a 40-character lowercase hex string")
	}
	return nil
}

type approvePRInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         struct {
		Body string `json:"body"`
		// ExpectedHeadSHA is the provider head the client intends to approve.
		// Current clients capture platform_head_sha when the approval UI opens;
		// if omitted, the server falls back to the best stored provider head
		// for compatibility with older clients.
		ExpectedHeadSHA string `json:"expected_head_sha,omitempty"`
	}
}

type requestChangesPRInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         struct {
		Body            string `json:"body"`
		ExpectedHeadSHA string `json:"expected_head_sha,omitempty"`
	}
}

type ActionStatusBody struct {
	Reason        string `json:"reason,omitempty"`
	Status        string `json:"status"`
	ApprovedCount int    `json:"approved_count,omitempty"`
}

type actionStatusOutput = httpapi.BodyOutput[ActionStatusBody]

type mergePRInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         mergePRInputBody
}

type deferMergePRInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         mergePRInputBody
}

type mergePRInputBody struct {
	CommitTitle   string `json:"commit_title"`
	CommitMessage string `json:"commit_message"`
	Method        string `json:"method"`
	// ExpectedHeadSHA is the reviewed diff head the client rendered.
	// For head-binding providers, merge rejects missing, stale, or
	// mismatched reviewed-head assertions before provider mutation.
	ExpectedHeadSHA   string `json:"expected_head_sha,omitempty"`
	DeleteWorkspaceID string `json:"delete_workspace_id,omitempty"`
	// BypassRules records the user's consent to merge over branch protection
	// or repository rules. GitHub merges over them only with it, and a
	// deferred merge without it fails while they still block the merge.
	BypassRules      bool `json:"bypass_rules,omitempty"`
	workspaceHostKey string
}

type mergePRBody struct {
	Merged bool `json:"merged"`
	// Queued reports that the pull request was added to its base branch's
	// merge queue instead of merging; the queue merges it later.
	Queued                  bool   `json:"queued,omitempty"`
	SHA                     string `json:"sha"`
	Message                 string `json:"message"`
	WorkspaceCleanupPending bool   `json:"workspace_cleanup_pending,omitempty"`
	WorkspaceCleanupWarning string `json:"workspace_cleanup_warning,omitempty"`
}

type mergePROutput = httpapi.BodyOutput[mergePRBody]

type deferMergePRBody struct {
	Status        string `json:"status"`
	PendingChecks int    `json:"pending_checks"`
}

type deferMergePROutput = httpapi.AcceptedBodyOutput[deferMergePRBody]

type editPRContentInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         struct {
		Title        *string `json:"title,omitempty"`
		Body         *string `json:"body,omitempty"`
		ExpectedBody *string `json:"expected_body,omitempty"`
	}
}

type editPRContentOutput = httpapi.BodyOutput[MergeRequestDetailResponse]

type githubStateInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Body         struct {
		State string `json:"state"`
	}
}

type githubStateOutput = httpapi.BodyOutput[httpapi.GithubStateOutputBody]

type listStacksInput struct {
	Repo string `query:"repo" doc:"Repository filter. Accepts provider|platform_host/repo_path, with comma-separated values for multiple repositories, or a single owner/name, which matches that path on every host."`
}

type listStacksOutput = httpapi.BodyOutput[[]stackResponse]

type getStackForPROutput = httpapi.BodyOutput[stackContextResponse]

func (s *Handler) listPulls(ctx context.Context, input *listPullsInput) (*listPullsOutput, error) {
	query := ListQuery{
		Numbers: input.Numbers,
		Repo:    input.Repo, State: input.State,
		Starred: input.Starred, InvolvesMe: input.InvolvesMe, Unassigned: input.Unassigned,
		NotInvolvesMe: input.NotInvolvesMe, Assigned: input.Assigned, Text: input.Q, Semantic: input.Semantic,
		Label: input.Label, Labels: input.Labels, ExcludeLabels: input.ExcludeLabels,
		Attributes: input.Attributes, TitleContains: input.TitleContains, Limit: input.Limit, Offset: input.Offset,
	}
	var rows []MergeRequestResponse
	var err error
	if _, federationRequest := federationauth.PrincipalFromContext(ctx); federationRequest {
		rows, err = s.ListProviderService(ctx, query)
	} else {
		rows, err = s.ListService(ctx, query)
	}
	if err != nil {
		return nil, err
	}
	return &listPullsOutput{Body: rows}, nil
}

func (s *Handler) listPullsRouteCore(
	ctx context.Context, input *listPullsInput, items []db.RepoItemNumber,
) (*listPullsOutput, error) {
	if input.Semantic {
		return s.listPullsByMeaning(ctx, input, items)
	}
	if input.State != "" {
		valid := map[string]bool{
			"open": true, "closed": true, "merged": true, "closed_unmerged": true, "all": true,
		}
		if !valid[input.State] {
			return nil, httpapi.Validation(
				"query.state",
				"state must be one of: open, closed, merged, closed_unmerged, all",
				"open", "closed", "merged", "closed_unmerged", "all",
			)
		}
	}
	if hasInvalidRepoFilter(input.Repo) {
		return nil, httpapi.Validation("query.repo", "repo filter must be provider|platform_host/repo_path")
	}

	var attributes []string
	if input.Attributes != "" {
		for attribute := range strings.SplitSeq(input.Attributes, ",") {
			switch attribute {
			case "approved", "not_approved", "draft", "not_draft", "ready", "merge_conflicts", "no_merge_conflicts",
				"failed_ci", "passed_ci", "merge_queue", "merge_queued", "not_merge_queued",
				"has_workspace", "no_workspace", "fork", "not_fork", "roborev_findings", "roborev_clean":
			default:
				return nil, httpapi.Validation("query.attributes", "unknown PR inclusion filter")
			}
			if !slices.Contains(attributes, attribute) {
				attributes = append(attributes, attribute)
			}
		}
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
			if key.ItemType == db.WorkspaceItemTypePullRequest && activity.ActivityAt != nil {
				overrides = append(overrides, db.ItemActivityOverride{
					RepoID: key.RepoID, ItemNumber: key.ItemNumber, ActivityAt: *activity.ActivityAt,
				})
			}
		}
	}
	repoByID, err := s.lookupRepoMap(ctx)
	if err != nil {
		return nil, httpapi.Internal("repo lookup failed")
	}
	allowedRepoIDs := make([]int64, 0, len(repoByID))
	for id := range repoByID {
		allowedRepoIDs = append(allowedRepoIDs, id)
	}
	opts := db.ListMergeRequestsOpts{
		Attributes:        attributes,
		Numbers:           input.Numbers,
		AllowedRepoIDs:    allowedRepoIDs,
		State:             input.State,
		Starred:           input.Starred,
		Unassigned:        input.Unassigned && !input.Assigned,
		Assigned:          input.Assigned && !input.Unassigned,
		Search:            input.Q,
		TitleContains:     input.TitleContains,
		Label:             input.Label,
		Labels:            httpapi.TrimNames(input.Labels),
		ExcludeLabels:     httpapi.TrimNames(input.ExcludeLabels),
		Limit:             input.Limit,
		Offset:            input.Offset,
		RepoFilters:       parseRepoFilters(input.Repo),
		WorkspaceActivity: overrides,
		Items:             items,
	}
	if slices.Contains(attributes, "merge_queued") || slices.Contains(attributes, "not_merge_queued") {
		opts.DeferredMergeItems = s.DeferredMergeItems()
	}
	if slices.Contains(attributes, "has_workspace") || slices.Contains(attributes, "no_workspace") {
		opts.WorkspaceItems = snapshot.PullRequestItems()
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
	mrs, err := s.db.ListMergeRequests(ctx, opts)
	if err != nil {
		return nil, httpapi.Internal("list pulls failed")
	}

	mrIDs := make([]int64, len(mrs))
	for i, mr := range mrs {
		mrIDs[i] = mr.ID
	}
	stackConflictBlocked, err := s.db.ListMRsBlockedByStackConflicts(ctx, mrIDs)
	if err != nil {
		return nil, httpapi.Internal("load stack conflict state failed")
	}
	stackPlacements, err := s.db.ListStackPlacementsForMRs(ctx, mrIDs)
	if err != nil {
		return nil, httpapi.Internal("load stack placements failed")
	}
	mergeQueueStates, err := s.db.ListMergeQueueStatesForMRs(ctx, mrIDs)
	if err != nil {
		return nil, httpapi.Internal("load merge queue states failed")
	}
	roborevVerdicts, err := s.db.ListRoborevVerdictsForMRs(ctx, mrIDs)
	if err != nil {
		return nil, httpapi.Internal("load roborev verdicts failed")
	}
	lineKinds, err := s.db.ListLineKindsForMRs(ctx, mrIDs)
	if err != nil {
		return nil, httpapi.Internal("load line kinds failed")
	}
	links, err := s.db.GetWorktreeLinksForMRs(ctx, mrIDs)
	if err != nil {
		return nil, httpapi.Internal("load worktree links failed")
	}
	linksByMR := indexWorktreeLinksByMR(links, s.selfFleetKey(""))
	out := make([]MergeRequestResponse, 0, len(mrs))
	for _, mr := range mrs {
		rp := repoByID[mr.RepoID]
		wl := linksByMR[mr.ID]
		if wl == nil {
			wl = []worktreeLinkResponse{}
		}
		responseMR := mr
		if stackConflictBlocked[mr.ID] {
			overrideMergeableStateForStackConflict(&responseMR)
		}
		var queueEntry *MergeQueueEntryResponse
		var queueRemoval *MergeQueueRemovalResponse
		if state, ok := mergeQueueStates[mr.ID]; ok {
			queueEntry, queueRemoval = mergeQueueStateResponses(state)
		}
		key := db.WorkspaceSubjectKey{RepoID: mr.RepoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: mr.Number}
		var workspaceRef *workspaceapi.WorkspaceRef
		if activity, ok := snapshot.Subjects[key]; ok {
			workspaceCopy := activity.Workspace
			workspaceRef = &workspaceCopy
		}
		resp := MergeRequestResponse{
			MergeRequest:  responseMR,
			Repo:          s.repoRefFromRepo(rp),
			RepoOwner:     rp.Owner,
			RepoName:      rp.Name,
			PlatformHost:  rp.PlatformHost,
			HeadRepoKind:  classifyHeadRepoKind(rp, mr),
			WorktreeLinks: wl,
			Workspace:     workspaceRef,
			DetailLoaded:  mr.DetailFetchedAt != nil,
		}
		resp.RoborevVerdict = roborevVerdicts[mr.ID]
		if kinds, ok := lineKinds[mr.ID]; ok {
			resp.LineKinds = &kinds
		}
		resp.WorkflowApproval = s.workflowApprovalState(ctx, rp.Owner, rp.Name, &mr)
		if activity, ok := snapshot.Subjects[key]; ok && activity.ActivityAt != nil {
			resp.LastWorkspaceActivityAt = formatUTCRFC3339(*activity.ActivityAt)
			if workspaceRecency {
				resp.WorkspaceRecencyAt = *activity.ActivityAt
			}
		}
		if mr.DetailFetchedAt != nil {
			resp.DetailFetchedAt = formatUTCRFC3339(*mr.DetailFetchedAt)
		}
		if placement, ok := stackPlacements[mr.ID]; ok && placement.Size > 1 {
			resp.Stack = &StackPlacementResponse{StackID: placement.StackID, Position: placement.Position, Size: placement.Size}
		}
		resp.MergeQueue, resp.MergeQueueRemoval = queueEntry, queueRemoval
		autoMergePending := providerAutoMergePending(&mr)
		resp.DeferredMergePending = s.DeferredMergeInFlight(rp, mr.Number) || autoMergePending
		resp.AutoMergeEnabled = autoMergePending
		if autoMergePending {
			resp.AutoMergeEnabledBy = mr.AutoMergeEnabledBy
		}
		out = append(out, resp)
	}

	var cloudPulls []*db.MergeRequest
	for i := range out {
		repo := repoByID[out[i].RepoID]
		if platform.IsBitbucketCloud(repo.Platform, repo.PlatformHost) {
			cloudPulls = append(cloudPulls, &out[i].MergeRequest)
		}
	}
	if err := s.resolvePullAuthors(ctx, cloudPulls...); err != nil {
		return nil, err
	}
	return &listPullsOutput{Body: out}, nil
}

func (s *Handler) getPull(ctx context.Context, input *repoNumberInput) (*getPullOutput, error) {
	item := ItemIdentity{
		Provider: input.Provider, PlatformHost: input.PlatformHost,
		Owner: input.Owner, Name: input.Name, Number: input.Number,
		// Another server, or the app previewing a search result, is not a view.
		CacheOnly: input.CacheControl == "only-if-cached",
	}
	var body MergeRequestDetailResponse
	var err error
	if _, federationRequest := federationauth.PrincipalFromContext(ctx); federationRequest {
		body, err = s.GetProviderService(ctx, item)
	} else {
		body, err = s.GetService(ctx, item)
	}
	if err != nil {
		return nil, err
	}
	return &getPullOutput{Body: body}, nil
}

func (s *Handler) getPullRouteCore(ctx context.Context, input ItemIdentity) (*getPullOutput, error) {
	repo, err := s.lookupRepoByProviderRoute(
		ctx, input.Provider, input.PlatformHost, input.Owner, input.Name,
	)
	if err != nil {
		return nil, providerRouteLookupError(err)
	}
	mr, err := s.visibleMergeRequest(ctx, repo.ID, input.Number)
	if err != nil {
		return nil, httpapi.Internal("get pull request failed")
	}
	if mr == nil {
		return nil, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found", nil)
	}

	body, err := s.buildPullDetailResponse(ctx, mr, input.CacheOnly)
	if err != nil {
		return nil, err
	}
	if !input.CacheOnly {
		s.recordHotView(mr.ID, s.now().UTC())
	}

	return &getPullOutput{Body: body}, nil
}

func (s *Handler) buildPullDetailResponse(
	ctx context.Context,
	mr *db.MergeRequest,
	cacheOnly bool,
) (MergeRequestDetailResponse, error) {
	events, err := s.db.ListMREvents(ctx, mr.ID)
	if err != nil {
		return MergeRequestDetailResponse{}, httpapi.Internal("list mr events failed")
	}
	if events == nil {
		events = []db.MREvent{}
	}
	repo, err := s.db.GetRepoByID(ctx, mr.RepoID)
	if err != nil || repo == nil {
		return MergeRequestDetailResponse{}, httpapi.Internal("load repo failed")
	}
	events = withSyntheticMRLifecycleEvents(*mr, events)
	eventResponses, err := s.mergeRequestEventResponses(ctx, *repo, mr.ID, events)
	if err != nil {
		return MergeRequestDetailResponse{}, huma.Error500InternalServerError(
			"attach review thread metadata failed",
		)
	}

	dbLinks, err := s.db.GetWorktreeLinksForMR(ctx, mr.ID)
	if err != nil {
		return MergeRequestDetailResponse{}, httpapi.Internal("load worktree links failed")
	}

	// Viewer-specific operations can trigger a provider refresh on a cache miss.
	var ref httpapi.RepoRefResponse
	if cacheOnly {
		ref = s.repoRefFromRepo(*repo)
	} else {
		ref = s.repoRefWithMergeRequestOperations(ctx, *repo, *mr)
	}
	resp := MergeRequestDetailResponse{
		Events:               eventResponses,
		Repo:                 ref,
		RepoOwner:            repo.Owner,
		RepoName:             repo.Name,
		PlatformHost:         repo.PlatformHost,
		HeadRepoKind:         classifyHeadRepoKind(*repo, *mr),
		PlatformHeadSHA:      mr.PlatformHeadSHA,
		PlatformBaseSHA:      mr.PlatformBaseSHA,
		ReviewedHeadSHA:      verifiedReviewedHeadSHA(mr),
		DiffHeadSHA:          mr.DiffHeadSHA,
		MergeBaseSHA:         mr.MergeBaseSHA,
		WorktreeLinks:        toWorktreeLinkResponses(dbLinks, s.selfFleetKey("")),
		WorkflowApproval:     s.workflowApprovalState(ctx, repo.Owner, repo.Name, mr),
		Warnings:             s.diffWarnings(mr),
		DetailLoaded:         mr.DetailFetchedAt != nil,
		DeferredMergePending: s.DeferredMergeInFlight(*repo, mr.Number) || providerAutoMergePending(mr),
		AutoMergeEnabled:     providerAutoMergePending(mr),
		AutoMergeEnabledBy:   providerAutoMergeEnabledBy(mr),
	}
	if mr.DetailFetchedAt != nil {
		resp.DetailFetchedAt = formatUTCRFC3339(*mr.DetailFetchedAt)
	}

	stack, members, err := s.db.GetStackForPRByRepoID(ctx, mr.RepoID, mr.Number)
	if err != nil {
		return MergeRequestDetailResponse{}, httpapi.Internal("get stack for pr failed")
	}
	if stack != nil {
		stackContext := stackContextForPR(mr.Number, stack, members)
		resp.Stack = &stackContext
	}
	mergeQueueState, err := s.db.GetMergeQueueState(ctx, mr.RepoID, mr.Number)
	if err != nil {
		return MergeRequestDetailResponse{}, httpapi.Internal("load merge queue state failed")
	}
	if mergeQueueState != nil {
		resp.MergeQueue, resp.MergeQueueRemoval = mergeQueueStateResponses(*mergeQueueState)
	}
	if !resp.DeferredMergePending && resp.MergeQueue == nil {
		resp.DeferredMergeFailure, err = s.db.GetDeferredMergeFailure(ctx, mr.RepoID, mr.Number)
		if err != nil {
			return MergeRequestDetailResponse{}, httpapi.Internal("load deferred merge failure failed")
		}
	}
	queueTarget, err := s.mergeQueueTarget(ctx, *repo, mr, stack, members)
	if err != nil {
		return MergeRequestDetailResponse{}, err
	}
	if queueTarget != nil {
		resp.MergeQueueTarget = &MergeQueueTargetResponse{
			Branch:      queueTarget.BaseBranch,
			MergeMethod: queueTarget.MergeMethod,
		}
	}
	_, rulesBranch := mergeQueueOwner(mr.Number, mr.BaseBranch, stack, members)
	if rulesBranch != "" {
		branchRules, err := s.db.GetBranchMergeRules(ctx, repo.ID, rulesBranch)
		if err != nil {
			return MergeRequestDetailResponse{}, httpapi.Internal("load branch merge rules failed")
		}
		resp.DisallowedMergeMethods = branchRules.DisallowedMethods()
	}
	responseMR := *mr
	if platform.IsBitbucketCloud(repo.Platform, repo.PlatformHost) {
		if err := s.resolvePullAuthors(ctx, &responseMR); err != nil {
			return MergeRequestDetailResponse{}, err
		}
	}
	if stack != nil {
		blockedBy := computeConflictBlockedBy(members)
		if _, ok := blockedBy[mr.Number]; ok && mr.State == db.MergeRequestStateOpen {
			overrideMergeableStateForStackConflict(&responseMR)
		}
	}
	resp.MergeRequest = &responseMR

	checks, err := decodeCIChecks(mr.CIChecksJSON)
	if err != nil {
		slog.Warn(
			"decode merge request ci checks for detail failed",
			"merge_request_id", mr.ID, "err", err,
		)
	}
	resp.Checks = checks

	if s.workspaceSubjects != nil {
		snapshot, snapshotErr := s.workspaceSubjects(ctx)
		if snapshotErr != nil {
			slog.Warn(
				"load workspace activity for pull detail failed",
				"merge_request_id", mr.ID, "err", snapshotErr,
			)
		} else {
			key := db.WorkspaceSubjectKey{
				RepoID: mr.RepoID, ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: mr.Number,
			}
			if activity, ok := snapshot.Subjects[key]; ok {
				workspaceRef := activity.Workspace
				resp.Workspace = &workspaceRef
			}
		}
	}

	return resp, nil
}

func (s *Handler) resolvePullAuthors(ctx context.Context, pulls ...*db.MergeRequest) error {
	accounts := make([]string, len(pulls))
	for i, mr := range pulls {
		accounts[i] = mr.Author
	}
	names, err := s.db.BitbucketDisplayNames(ctx, accounts)
	if err != nil {
		return httpapi.Internal("load pull names failed")
	}
	for _, mr := range pulls {
		mr.AuthorDisplayName = cmp.Or(names[mr.Author], mr.AuthorDisplayName)
	}
	return nil
}

func classifyHeadRepoKind(repo db.Repo, mr db.MergeRequest) HeadRepoKind {
	return ClassifyHeadRepoKind(repo, mr.HeadRepoCloneURL)
}

// ClassifyHeadRepoKind reports whether a pull request's head clone URL names its base
// repository, a fork, or a repository it cannot identify.
func ClassifyHeadRepoKind(repo db.Repo, headRepoCloneURL string) HeadRepoKind {
	return HeadRepoKind(platform.ClassifyHeadRepo(repo.Platform, repo.PlatformHost, repo.Owner, repo.Name, headRepoCloneURL))
}

// BuildDetail assembles the canonical Pull detail response for adjacent HTTP
// domains such as explicit sync without duplicating Pull presentation logic.
func (s *Handler) BuildDetail(
	ctx context.Context,
	mr *db.MergeRequest,
) (MergeRequestDetailResponse, error) {
	return s.buildPullDetailResponse(ctx, mr, false)
}

// overrideMergeableStateForStackConflict reports a PR blocked by a
// conflict lower in its stack as dirty. The PR's own mergeable observation
// time does not date that derived state, so it is dropped when the value
// changes.
func overrideMergeableStateForStackConflict(mr *db.MergeRequest) {
	if mr.MergeableState == "dirty" {
		return
	}
	mr.MergeableState = "dirty"
	mr.MergeableStateObservedAt = nil
}

func verifiedReviewedHeadSHA(mr *db.MergeRequest) string {
	if mr == nil || mr.DiffHeadSHA == "" {
		return ""
	}
	if diffSnapshotStale(mr) {
		return ""
	}
	return mr.DiffHeadSHA
}

func diffSnapshotStale(mr *db.MergeRequest) bool {
	shas := diffSHAsForMergeRequest(mr)
	return shas.Stale()
}

func diffSHAsForMergeRequest(mr *db.MergeRequest) db.DiffSHAs {
	return db.DiffSHAs{
		PlatformHeadSHA: mr.PlatformHeadSHA,
		PlatformBaseSHA: mr.PlatformBaseSHA,
		DiffHeadSHA:     mr.DiffHeadSHA,
		DiffBaseSHA:     mr.DiffBaseSHA,
		State:           string(mr.State),
	}
}

func withSyntheticMRLifecycleEvents(mr db.MergeRequest, events []db.MREvent) []db.MREvent {
	hasLifecycleEvent := func(eventType string, createdAt time.Time) bool {
		createdAt = createdAt.UTC()
		for _, event := range events {
			if event.EventType != eventType {
				continue
			}
			if event.CreatedAt.UTC().Equal(createdAt) ||
				(eventType == "merged" && strings.TrimSpace(event.Author) != "") {
				return true
			}
		}
		return false
	}
	hasReopenedEventAfterClose := func(closedAt time.Time) bool {
		closedAt = closedAt.UTC()
		for _, event := range events {
			if event.EventType != "reopened" {
				continue
			}
			eventAt := event.CreatedAt.UTC()
			if eventAt.Equal(closedAt) || eventAt.After(closedAt) {
				return true
			}
		}
		return false
	}

	out := append([]db.MREvent{}, events...)
	switch mr.State {
	case db.MergeRequestStateMerged:
		if mr.MergedAt != nil && !hasLifecycleEvent("merged", *mr.MergedAt) {
			out = append(out, syntheticMRLifecycleEvent(mr, -1, "merged", "merged this", *mr.MergedAt))
		}
	case db.MergeRequestStateClosed:
		if mr.ClosedAt != nil && !hasLifecycleEvent("closed", *mr.ClosedAt) {
			out = append(out, syntheticMRLifecycleEvent(mr, -2, "closed", "closed this", *mr.ClosedAt))
		}
	case db.MergeRequestStateOpen:
		if mr.ClosedAt != nil && !hasReopenedEventAfterClose(*mr.ClosedAt) {
			out = append(out, syntheticMRLifecycleEvent(mr, -3, "reopened", "reopened this", mr.UpdatedAt))
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out
}

func syntheticMRLifecycleEvent(
	mr db.MergeRequest,
	id int64,
	eventType string,
	summary string,
	createdAt time.Time,
) db.MREvent {
	return db.MREvent{
		ID:             id,
		MergeRequestID: mr.ID,
		EventType:      eventType,
		Summary:        summary,
		CreatedAt:      createdAt.UTC(),
		DedupeKey:      "synthetic:mr:lifecycle:" + eventType,
	}
}

// diffWarnings returns warnings inferred from the persisted PR row. The
// resolveItem and syncPR paths log diff sync failures via slog and (in
// syncPR's case) surface them in the immediate response, but neither
// persists the failure. Without inferring from the row state, a client
// that lands on the PR detail page after resolveItem (which has no
// warnings field) or after a refresh would see no indication that the
// diff is unavailable. We therefore emit a sanitized warning whenever a
// PR that should have diff data is missing it.
func (s *Handler) diffWarnings(mr *db.MergeRequest) []string {
	if mr == nil {
		return nil
	}
	if !s.syncer.HasDiffSync() {
		return nil
	}
	// Closed (including merged) PRs also get diff SHAs populated via
	// fetchAndUpdateClosed, so the warning logic must cover every state
	// that getDiff would render, not just open and merged.
	if mr.DiffHeadSHA == "" {
		return []string{"Diff data is unavailable for this pull request."}
	}
	if diffSnapshotStale(mr) {
		return []string{"Diff data is out of date for this pull request."}
	}
	return nil
}

// workflowApprovalState reads the persisted workflow-approval
// snapshot from the merge request row. Sync (SyncMROnProvider) is
// the only writer; this read path makes no live calls so detail
// GETs stay cheap. The snapshot is keyed by head SHA: if the head
// has moved since the snapshot was taken, treat it as unchecked so
// the UI doesn't render an approve-workflows button against a SHA
// that no longer has pending runs.
func (s *Handler) workflowApprovalState(
	_ context.Context,
	_, _ string,
	mr *db.MergeRequest,
) workflowApprovalResponse {
	if mr == nil {
		return workflowApprovalResponse{}
	}
	// Closed or merged PRs cannot have pending workflow approvals,
	// regardless of what the persisted snapshot says.
	if mr.State != "open" {
		return workflowApprovalResponse{Checked: true}
	}
	if mr.PlatformHeadSHA == "" {
		return workflowApprovalResponse{}
	}
	if mr.WorkflowApprovalCheckedAt == nil ||
		mr.WorkflowApprovalHeadSHA != mr.PlatformHeadSHA {
		return workflowApprovalResponse{}
	}
	return workflowApprovalResponse{
		Checked:  true,
		Required: mr.WorkflowApprovalRequired,
		Count:    mr.WorkflowApprovalCount,
	}
}

func (s *Handler) getMRImportMetadata(
	ctx context.Context, input *repoNumberInput,
) (*getMRImportMetadataOutput, error) {
	repo, err := s.lookupRepoByProviderRoute(
		ctx, input.Provider, input.PlatformHost, input.Owner, input.Name,
	)
	if err != nil {
		return nil, providerRouteLookupError(err)
	}
	mr, err := s.visibleMergeRequest(ctx, repo.ID, input.Number)
	if err != nil {
		return nil, httpapi.Internal("failed to query merge request")
	}
	if mr == nil {
		return nil, httpapi.NotFound(httpapi.CodePullNotFound, "merge request not found", nil)
	}
	return &getMRImportMetadataOutput{
		Body: mrImportMetadataResponse{
			Number:           mr.Number,
			HeadBranch:       mr.HeadBranch,
			PlatformHeadSHA:  mr.PlatformHeadSHA,
			HeadRepoCloneURL: mr.HeadRepoCloneURL,
			State:            string(mr.State),
			IsDraft:          mr.IsDraft,
			Title:            mr.Title,
		},
	}, nil
}

func (s *Handler) editPRContent(
	ctx context.Context, input *editPRContentInput,
) (*editPRContentOutput, error) {
	if input.Body.Title == nil && input.Body.Body == nil {
		return nil, httpapi.Validation("body",
			"at least one of title or body must be provided",
		)
	}
	if input.Body.Title != nil && strings.TrimSpace(*input.Body.Title) == "" {
		return nil, httpapi.Validation("body.title", "title must not be blank")
	}

	repo, err := s.requireRepoRouteCapability(
		ctx,
		input.Provider, input.PlatformHost, input.Owner, input.Name,
		capabilityStateMutation,
	)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityStateMutation); err != nil {
		return nil, err
	}

	mutator, err := s.syncer.MergeRequestContentMutator(
		repoProviderKind(repo.Repo), repoProviderHost(repo.Repo),
	)
	if err != nil {
		return nil, unsupportedCapabilityProblem(repo.Repo, capabilityStateMutation)
	}

	mr, err := s.visibleMergeRequest(ctx, repo.ID, input.Number)
	if err != nil {
		return nil, httpapi.Internal("get pull request failed")
	}
	if mr == nil {
		return nil, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found", nil)
	}

	if input.Body.Body != nil {
		release, err := s.lockDescription(ctx, input, mr)
		if err != nil {
			return nil, err
		}
		defer release()
	}

	updatedMR, err := mutator.EditMergeRequestContent(
		ctx, platformRepoRefFromDB(repo.Repo), input.Number, input.Body.Title, input.Body.Body, input.Body.ExpectedBody,
	)
	if err != nil {
		if input.Body.ExpectedBody != nil && errors.Is(err, platform.ErrStaleState) {
			if updatedMR.Number != 0 { // the provider refused after reading newer text
				return nil, s.refuseChangedDescription(ctx, mr, updatedMR)
			}
			return nil, httpapi.DescriptionChangedConflict()
		}
		return nil, httpapi.ProviderActionProblem(
			err,
			string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
			"the pull request edit",
		)
	}

	newTitle := mr.Title
	if updatedMR.Title != "" {
		newTitle = updatedMR.Title
	} else if input.Body.Title != nil {
		newTitle = *input.Body.Title
	}
	newBody := mr.Body
	if updatedMR.Body != "" {
		newBody = updatedMR.Body
	} else if input.Body.Body != nil {
		newBody = *input.Body.Body
	}
	updatedAt := updatedMR.UpdatedAt.UTC()
	if updatedAt.IsZero() {
		updatedAt, err = s.providerMergeRequestUpdatedAt(ctx, repo.Repo, input.Number)
		if err != nil {
			return nil, httpapi.ProviderCallProblemWithDetail(
				err,
				string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
				"Forge couldn't refresh the edited pull request.",
			)
		}
	}
	if err := s.db.UpdateMRTitleBody(
		ctx, mr.ID, newTitle, newBody, updatedAt,
	); err != nil {
		return nil, httpapi.Internal("update title/body failed")
	}

	mr, err = s.visibleMergeRequest(ctx, repo.ID, input.Number)
	if err != nil || mr == nil {
		return nil, httpapi.Internal("re-read pull request failed")
	}
	if input.Body.Body != nil {
		mr.Body = newBody // a sync may have stored newer text, which a queued edit must not build on
	}

	body, err := s.buildPullDetailResponse(ctx, mr, false)
	if err != nil {
		return nil, err
	}

	return &editPRContentOutput{Body: body}, nil
}

// lockDescription holds the description lock for one write, so it cannot land
// between another edit's read and write. An edit that sends expected_body is
// refused when the provider's description differs from it.
func (s *Handler) lockDescription(
	ctx context.Context, input *editPRContentInput, mr *db.MergeRequest,
) (func(), error) {
	if input.Body.ExpectedBody == nil { // nothing to compare, so nothing to read
		return httpapi.LockItemMembership("pull", mr.RepoID, mr.Number, "body"), nil
	}
	live, release, err := s.livePull(ctx, &updatePullMembershipInput{
		Provider:     input.Provider,
		PlatformHost: input.PlatformHost,
		Owner:        input.Owner,
		Name:         input.Name,
		Number:       input.Number,
	}, capabilityStateMutation, "body", "the pull request edit")
	if err != nil {
		return nil, err
	}
	if live.Body != *input.Body.ExpectedBody {
		defer release()
		return nil, s.refuseChangedDescription(ctx, mr, live)
	}
	return release, nil
}

// refuseChangedDescription stores the description read from the provider, so the
// editor can show it without another provider request, and refuses the edit.
func (s *Handler) refuseChangedDescription(ctx context.Context, mr *db.MergeRequest, live platform.MergeRequest) error {
	updatedAt := mr.UpdatedAt
	if !live.UpdatedAt.IsZero() {
		updatedAt = live.UpdatedAt.UTC()
	}
	if err := s.db.UpdateMRTitleBody(ctx, mr.ID, cmp.Or(live.Title, mr.Title), live.Body, updatedAt); err != nil {
		return httpapi.Internal("update title/body failed")
	}
	return httpapi.DescriptionChangedConflict()
}

func (s *Handler) postComment(ctx context.Context, input *postCommentInput) (*postCommentOutput, error) {
	if strings.TrimSpace(input.Body.Body) == "" {
		return nil, httpapi.Validation("body.body", "comment body must not be empty")
	}

	repo, err := s.requireRepoRouteCapability(
		ctx,
		input.Provider, input.PlatformHost, input.Owner, input.Name,
		capabilityCommentMutation,
	)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityCommentMutation); err != nil {
		return nil, err
	}
	mr, err := s.requireVisibleMergeRequest(ctx, repo.Row(), input.Number)
	if err != nil {
		return nil, err
	}

	mutator, err := s.syncer.CommentMutator(
		repoProviderKind(repo.Repo), repoProviderHost(repo.Repo),
	)
	if err != nil {
		return nil, unsupportedCapabilityProblem(repo.Repo, capabilityCommentMutation)
	}

	platformEvent, err := mutator.CreateMergeRequestComment(
		ctx, platformRepoRefFromDB(repo.Repo), input.Number, input.Body.Body,
	)
	if err != nil {
		return nil, httpapi.ProviderActionProblem(
			err,
			string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
			"the comment",
		)
	}

	event := platformdb.DBMREvent(mr.ID, platformEvent)
	if err := s.db.AddPostedMRComment(ctx, event); err != nil {
		_ = err
	}

	return &postCommentOutput{Status: http.StatusCreated, Body: mergeRequestEventResponseFromDB(event)}, nil
}

func (s *Handler) reactComment(ctx context.Context, input *reactCommentInput) (*reactCommentOutput, error) {
	repo, err := s.requireRepoRouteCapability(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, capabilityCommentReaction)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityCommentReaction); err != nil {
		return nil, err
	}
	reactor, err := s.syncer.CommentReactor(repoProviderKind(repo.Repo), repoProviderHost(repo.Repo))
	if err != nil {
		return nil, unsupportedCapabilityProblem(repo.Repo, capabilityCommentReaction)
	}
	ref := repoNumberPathRef{repoID: repo.ID, owner: repo.Owner, name: repo.Name, number: input.Number, platformHost: repo.PlatformHost}
	mrID, err := s.lookupMRID(ctx, ref)
	if err != nil {
		return nil, httpapi.NotFound(httpapi.CodePullNotFound, err.Error(), nil)
	}
	exists, err := s.db.MRCommentEventExists(ctx, mrID, input.CommentID)
	if err != nil {
		return nil, httpapi.Internal("validate comment target failed")
	}
	if !exists {
		return nil, httpapi.NotFound(httpapi.CodeCommentNotFound, "comment not found for pull request", nil)
	}
	if err := reactor.ReactToComment(ctx, platformRepoRefFromDB(repo.Repo), input.CommentID, input.Body.Content); err != nil {
		return nil, httpapi.ProviderMutationProblem(err, string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo), "the reaction")
	}
	return &reactCommentOutput{Status: http.StatusNoContent}, nil
}

func (s *Handler) editComment(ctx context.Context, input *editCommentInput) (*editCommentOutput, error) {
	if strings.TrimSpace(input.Body.Body) == "" {
		return nil, httpapi.Validation("body.body", "comment body must not be empty")
	}

	repo, err := s.requireRepoRouteCapability(
		ctx,
		input.Provider, input.PlatformHost, input.Owner, input.Name,
		capabilityCommentMutation,
	)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityCommentMutation); err != nil {
		return nil, err
	}

	mutator, err := s.syncer.CommentMutator(
		repoProviderKind(repo.Repo), repoProviderHost(repo.Repo),
	)
	if err != nil {
		return nil, unsupportedCapabilityProblem(repo.Repo, capabilityCommentMutation)
	}

	ref := repoNumberPathRef{
		repoID:       repo.ID,
		owner:        repo.Owner,
		name:         repo.Name,
		number:       input.Number,
		platformHost: repo.PlatformHost,
	}
	mrID, err := s.lookupMRID(ctx, ref)
	if err != nil {
		return nil, httpapi.NotFound(httpapi.CodePullNotFound, err.Error(), nil)
	}

	exists, err := s.db.MRCommentEventExists(ctx, mrID, input.CommentID)
	if err != nil {
		return nil, httpapi.Internal("validate comment target failed")
	}
	if !exists {
		return nil, httpapi.NotFound(httpapi.CodeCommentNotFound, "comment not found for pull request", nil)
	}

	platformEvent, err := mutator.EditMergeRequestComment(
		ctx, platformRepoRefFromDB(repo.Repo), input.Number, input.CommentID, input.Body.Body,
	)
	if err != nil {
		return nil, httpapi.ProviderActionProblem(
			err,
			string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
			"the comment edit",
		)
	}
	platformEvent.MergeRequestNumber = input.Number

	event := platformdb.DBMREvent(mrID, platformEvent)
	existing, err := s.db.HiddenMRCommentMetadata(ctx, mrID, input.CommentID)
	if err != nil {
		return nil, httpapi.Internal("load existing comment metadata failed")
	}
	event.MetadataJSON = platformdb.PreserveProviderHiddenMetadata(existing[input.CommentID], event.MetadataJSON)
	if err := s.db.UpsertMREvents(ctx, []db.MREvent{event}); err != nil {
		return nil, httpapi.Internal("persist edited comment failed")
	}

	return &editCommentOutput{Body: mergeRequestEventResponseFromDB(event)}, nil
}

func (s *Handler) deleteComment(ctx context.Context, input *deleteCommentInput) (*deleteCommentOutput, error) {
	repo, err := s.requireRepoRouteCapability(
		ctx,
		input.Provider, input.PlatformHost, input.Owner, input.Name,
		capabilityCommentMutation,
	)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityCommentMutation); err != nil {
		return nil, err
	}
	mutator, err := s.syncer.CommentMutator(repoProviderKind(repo.Repo), repoProviderHost(repo.Repo))
	if err != nil {
		return nil, unsupportedCapabilityProblem(repo.Repo, capabilityCommentMutation)
	}
	ref := repoNumberPathRef{
		repoID: repo.ID, owner: repo.Owner, name: repo.Name,
		number: input.Number, platformHost: repo.PlatformHost,
	}
	mrID, err := s.lookupMRID(ctx, ref)
	if err != nil {
		return nil, httpapi.NotFound(httpapi.CodePullNotFound, err.Error(), nil)
	}
	commentExists, err := s.db.MRCommentEventExists(ctx, mrID, input.CommentID)
	if err != nil {
		return nil, httpapi.Internal("validate comment target failed")
	}
	if !commentExists {
		return nil, httpapi.NotFound(httpapi.CodeCommentNotFound, "comment not found for pull request", nil)
	}
	if err := mutator.DeleteMergeRequestComment(
		ctx, platformRepoRefFromDB(repo.Repo), input.Number, input.CommentID,
	); err != nil {
		return nil, httpapi.ProviderActionProblem(
			err, string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
			"the comment deletion",
		)
	}
	return &deleteCommentOutput{Status: http.StatusNoContent}, nil
}

func (s *Handler) replyToDiscussion(ctx context.Context, input *replyToDiscussionInput) (*replyToDiscussionOutput, error) {
	if strings.TrimSpace(input.Body.Body) == "" {
		return nil, httpapi.Validation("body.body", "reply body must not be empty")
	}

	repo, err := s.requireRepoRouteCapability(
		ctx,
		input.Provider, input.PlatformHost, input.Owner, input.Name,
		capabilityThreadReply,
	)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityThreadReply); err != nil {
		return nil, err
	}

	// Verify the MR exists locally before calling the provider to avoid
	// creating upstream replies for untracked or non-existent PRs.
	mr, err := s.visibleMergeRequest(ctx, repo.ID, input.Number)
	if err != nil {
		return nil, httpapi.Internal("get pull request failed")
	}
	if mr == nil {
		return nil, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found", nil)
	}

	provider, err := s.syncer.Registry().Provider(repoProviderKind(repo.Repo), repoProviderHost(repo.Repo))
	if err != nil {
		return nil, httpapi.Internal("provider lookup failed")
	}

	replier, ok := provider.(platform.ThreadReplier)
	if !ok {
		caps := provider.Capabilities()
		if !caps.ThreadReply {
			return nil, unsupportedCapabilityProblem(repo.Repo, capabilityThreadReply)
		}
		return nil, httpapi.Internal("provider does not implement ThreadReplier")
	}

	providerDiscussionID := input.DiscussionID
	eventThreadID := ""
	if threadID, parseErr := strconv.ParseInt(input.DiscussionID, 10, 64); parseErr == nil && threadID > 0 {
		thread, err := s.db.GetMRReviewThread(ctx, mr.ID, threadID)
		if err != nil {
			return nil, httpapi.Internal("get review thread failed")
		}
		if thread == nil {
			if repoProviderKind(repo.Repo) == platform.KindGitHub {
				return nil, httpapi.NotFound(httpapi.CodeNotFound, "review thread not found", nil)
			}
			if err := validateDiscussionID(input.DiscussionID); err != nil {
				return nil, err
			}
		} else if repoProviderKind(repo.Repo) == platform.KindGitHub {
			if strings.TrimSpace(thread.ProviderCommentID) == "" {
				return nil, httpapi.Internal("review thread is missing provider comment id")
			}
			if strings.TrimSpace(thread.ProviderThreadID) == "" {
				return nil, httpapi.Internal("review thread is missing provider thread id")
			}
			providerDiscussionID = thread.ProviderCommentID
			eventThreadID = thread.ProviderThreadID
		} else {
			if strings.TrimSpace(thread.ProviderThreadID) == "" {
				return nil, httpapi.Internal("review thread is missing provider thread id")
			}
			providerDiscussionID = thread.ProviderThreadID
		}
	} else if repoProviderKind(repo.Repo) == platform.KindGitHub {
		if _, err := parseReviewLocalID(input.DiscussionID, "review thread"); err != nil {
			return nil, err
		}
	} else {
		if err := validateDiscussionID(input.DiscussionID); err != nil {
			return nil, err
		}
	}

	platformEvent, err := replier.ReplyToThread(
		ctx, platformRepoRefFromDB(repo.Repo), input.Number, providerDiscussionID, input.Body.Body,
	)
	if err != nil {
		return nil, httpapi.ProviderActionProblem(
			err,
			string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
			"the reply",
		)
	}
	if eventThreadID != "" {
		platformEvent.ThreadID = eventThreadID
	}

	event := platformdb.DBMREvent(mr.ID, platformEvent)
	providerUpdatedAt, activityErr := s.providerMergeRequestUpdatedAt(ctx, repo.Repo, input.Number)
	if activityErr != nil {
		slog.WarnContext(ctx, "failed to refresh pull request activity after discussion reply",
			"mr_id", mr.ID, "discussion_id", input.DiscussionID, "error", activityErr)
		if err := s.db.UpsertMREvents(ctx, []db.MREvent{event}); err != nil {
			slog.ErrorContext(ctx, "failed to persist discussion reply event",
				"mr_id", mr.ID, "discussion_id", input.DiscussionID, "error", err)
			return nil, httpapi.Internal("failed to persist reply event")
		}
		s.syncAfterReviewDraftPublish(repo.Repo, input.Number)
		return &replyToDiscussionOutput{Status: http.StatusCreated, Body: mergeRequestEventResponseFromDB(event)}, nil
	}
	applied, err := s.db.CommitMergeRequestChildSnapshot(ctx, db.MergeRequestChildSnapshot{
		MergeRequestID:    mr.ID,
		ExpectedRevision:  mr.SnapshotRevision,
		ProviderUpdatedAt: &providerUpdatedAt,
		OtherEvents:       []db.MREvent{event},
	})
	if err != nil {
		slog.ErrorContext(ctx, "failed to persist discussion reply event",
			"mr_id", mr.ID, "discussion_id", input.DiscussionID, "error", err)
		return nil, httpapi.Internal("failed to persist reply event")
	}
	if !applied {
		s.syncAfterReviewDraftPublish(repo.Repo, input.Number)
	}

	return &replyToDiscussionOutput{Status: http.StatusCreated, Body: mergeRequestEventResponseFromDB(event)}, nil
}

func (s *Handler) resolveDiscussion(ctx context.Context, input *resolveDiscussionInput) (*resolveDiscussionOutput, error) {
	if err := validateDiscussionID(input.DiscussionID); err != nil {
		return nil, err
	}

	repo, err := s.requireRepoRouteCapability(
		ctx,
		input.Provider, input.PlatformHost, input.Owner, input.Name,
		capabilityThreadResolve,
	)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityThreadResolve); err != nil {
		return nil, err
	}

	// Verify the MR exists locally before calling the provider to avoid
	// resolving discussions on untracked or non-existent PRs.
	mr, err := s.visibleMergeRequest(ctx, repo.ID, input.Number)
	if err != nil {
		return nil, httpapi.Internal("get pull request failed")
	}
	if mr == nil {
		return nil, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found", nil)
	}

	provider, err := s.syncer.Registry().Provider(repoProviderKind(repo.Repo), repoProviderHost(repo.Repo))
	if err != nil {
		return nil, httpapi.Internal("provider lookup failed")
	}

	resolver, ok := provider.(platform.ThreadResolver)
	if !ok {
		caps := provider.Capabilities()
		if !caps.ThreadResolve {
			return nil, unsupportedCapabilityProblem(repo.Repo, capabilityThreadResolve)
		}
		return nil, httpapi.Internal("provider does not implement ThreadResolver")
	}

	if err := resolver.ResolveThread(
		ctx, platformRepoRefFromDB(repo.Repo), input.Number, input.DiscussionID, input.Body.Resolved,
	); err != nil {
		return nil, httpapi.ProviderActionProblem(
			err,
			string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
			"the discussion update",
		)
	}

	// Update local discussion events' resolved state to keep dashboard in sync.
	if err := s.db.UpdateThreadResolved(ctx, mr.ID, input.DiscussionID, input.Body.Resolved); err != nil {
		slog.ErrorContext(ctx, "failed to update local discussion resolved state",
			"mr_id", mr.ID, "discussion_id", input.DiscussionID, "error", err)
		// Don't fail the request since the upstream mutation succeeded;
		// the state will be corrected on the next sync.
	}

	return &resolveDiscussionOutput{Status: http.StatusOK}, nil
}

func (s *Handler) approvePR(ctx context.Context, input *approvePRInput) (*actionStatusOutput, error) {
	repo, err := s.requireRepoRouteCapability(
		ctx,
		input.Provider, input.PlatformHost, input.Owner, input.Name,
		capabilityReviewMutation,
	)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityReviewMutation); err != nil {
		return nil, err
	}
	mutator, err := s.syncer.ReviewMutator(
		repoProviderKind(repo.Repo), repoProviderHost(repo.Repo),
	)
	if err != nil {
		return nil, unsupportedCapabilityProblem(repo.Repo, capabilityReviewMutation)
	}

	mr, err := s.visibleMergeRequest(ctx, repo.ID, input.Number)
	if err != nil {
		return nil, httpapi.Internal("get pull request failed")
	}
	if mr == nil {
		return nil, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found", nil)
	}
	if s.mergeRequestAuthoredByViewer(ctx, repo.Repo, *mr) {
		return nil, selfApprovalProblem(repo.Repo)
	}

	expectedHeadSHA := approvalReviewHeadSHA(mr, input.Body.ExpectedHeadSHA)
	if strings.TrimSpace(expectedHeadSHA) == "" {
		return nil, httpapi.Conflict(
			httpapi.CodeConflict,
			"merge request head commit has not been synced; refresh and re-review it once the head commit is available",
			map[string]any{"reason": "head_unknown"},
		)
	}

	platformEvent, err := mutator.ApproveMergeRequest(
		ctx, platformRepoRefFromDB(repo.Repo), input.Number, input.Body.Body,
		expectedHeadSHA,
	)
	if err != nil {
		if errors.Is(err, platform.ErrStaleState) {
			// The MR head moved past the requested approval target; refresh
			// local state so the user retries against the current head.
			s.runBackground(func(bgCtx context.Context) {
				if syncErr := s.syncer.SyncMROnProvider(
					bgCtx,
					repoProviderKind(repo.Repo), repoProviderHost(repo.Repo),
					repo.Owner, repo.Name, input.Number,
				); syncErr != nil {
					slog.Warn("background sync after stale approval", "err", syncErr)
				}
			})
		}
		return nil, httpapi.ProviderActionProblem(
			err,
			string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
			"the approval",
		)
	}

	if platformEvent.DedupeKey != "" {
		event := platformdb.DBMREvent(mr.ID, platformEvent)
		_ = s.db.UpsertMREvents(ctx, []db.MREvent{event})
	}
	s.syncAfterProviderMutation(repo.Repo, input.Number, "approve", nil)

	return &actionStatusOutput{Body: ActionStatusBody{Status: "approved"}}, nil
}

func (s *Handler) requestChangesPR(ctx context.Context, input *requestChangesPRInput) (*actionStatusOutput, error) {
	repo, err := s.requireRepoRouteCapability(
		ctx,
		input.Provider, input.PlatformHost, input.Owner, input.Name,
		capabilityReviewMutation,
	)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityReviewMutation); err != nil {
		return nil, err
	}
	caps := s.capabilitiesForRepo(repo.Repo)
	if !reviewActionSupported(caps, platform.ReviewActionRequestChanges) {
		return nil, httpapi.UnsupportedCapability(repo.Repo, "review_action_request_changes")
	}
	body := input.Body.Body
	if strings.TrimSpace(body) == "" {
		return nil, huma.Error400BadRequest("request changes review body is required")
	}

	mr, err := s.visibleMergeRequest(ctx, repo.ID, input.Number)
	if err != nil {
		return nil, httpapi.Internal("get pull request failed")
	}
	if mr == nil {
		return nil, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found", nil)
	}
	if s.mergeRequestAuthoredByViewer(ctx, repo.Repo, *mr) {
		return nil, httpapi.Forbidden(
			"You cannot request changes on your own pull request",
			map[string]any{"reason": availabilityCodeSelfApproval, "provider": string(repoProviderKind(repo.Repo)), "platformHost": repoProviderHost(repo.Repo)},
		)
	}
	mutator, err := s.syncer.RequestChangesMutator(
		repoProviderKind(repo.Repo), repoProviderHost(repo.Repo),
	)
	if err != nil {
		return nil, httpapi.UnsupportedCapability(repo.Repo, "review_action_request_changes")
	}
	expectedHeadSHA := approvalReviewHeadSHA(mr, input.Body.ExpectedHeadSHA)
	err = mutator.RequestChanges(ctx, platformRepoRefFromDB(repo.Repo), input.Number, body, expectedHeadSHA)
	if err != nil {
		if errors.Is(err, platform.ErrStaleState) {
			s.syncAfterReviewDraftPublish(repo.Repo, input.Number)
		}
		return nil, httpapi.ProviderActionProblem(
			err,
			string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
			"the request for changes",
		)
	}

	s.syncAfterProviderMutation(repo.Repo, input.Number, "request_changes", nil)
	return &actionStatusOutput{Body: ActionStatusBody{Status: "changes_requested"}}, nil
}

// approvalReviewHeadSHA resolves the provider commit to attach a direct
// review to. Direct /approve and /request-changes share this resolution;
// /approve additionally rejects an empty resolved head so an unverified
// pull request (for example from an unreadable fork) cannot be approved.
// Clients should send the head captured when the review UI opened, normally
// platform_head_sha. Omitting the pin is a compatibility path for older
// clients; in that case kenn-forge binds the review to the best stored
// provider head rather than rejecting the request. Stale supplied pins are
// delegated to provider head-binding where available and mapped through the
// normal stale_state path. Merge and draft-review publish use
// reviewedHeadSHA instead because those paths require a verified diff
// snapshot.
func approvalReviewHeadSHA(mr *db.MergeRequest, clientSHA string) string {
	if sha := strings.TrimSpace(clientSHA); sha != "" {
		return sha
	}
	if mr == nil {
		return ""
	}
	if mr.DiffHeadSHA != "" && !diffSnapshotStale(mr) {
		return mr.DiffHeadSHA
	}
	return mr.PlatformHeadSHA
}

func (s *Handler) approveWorkflows(ctx context.Context, input *repoNumberInput) (*actionStatusOutput, error) {
	repo, err := s.requireRepoRouteCapability(
		ctx,
		input.Provider, input.PlatformHost, input.Owner, input.Name,
		capabilityWorkflowApproval,
	)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityWorkflowApproval); err != nil {
		return nil, err
	}
	mr, err := s.visibleMergeRequest(ctx, repo.ID, input.Number)
	if err != nil {
		return nil, httpapi.Internal("get pull request failed")
	}
	if mr == nil {
		return nil, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found", nil)
	}

	client, err := s.syncer.DirectClientForHost(repo.PlatformHost)
	if err != nil {
		return nil, unsupportedCapabilityProblem(repo.Repo, capabilityWorkflowApproval)
	}
	mutator, err := s.syncer.WorkflowApprovalMutator(
		repoProviderKind(repo.Repo), repoProviderHost(repo.Repo),
	)
	if err != nil {
		return nil, unsupportedCapabilityProblem(repo.Repo, capabilityWorkflowApproval)
	}

	pr, err := client.GetPullRequest(ctx, input.Owner, input.Name, input.Number)
	if err != nil {
		return nil, httpapi.ProviderActionProblem(
			err,
			string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
			"the workflow approval",
		)
	}
	if pr == nil {
		return nil, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found", nil)
	}

	headSHA := pr.GetHead().GetSHA()
	if pr.GetState() != "open" || headSHA == "" {
		return &actionStatusOutput{Body: ActionStatusBody{Status: "approved_workflows"}}, nil
	}

	runs, err := client.ListWorkflowRunsForHeadSHA(ctx, input.Owner, input.Name, headSHA)
	if err != nil {
		return nil, httpapi.ProviderActionProblem(
			err,
			string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
			"the workflow approval",
		)
	}
	pending := ghclient.FilterWorkflowRunsAwaitingApproval(runs, ghclient.PRSource{
		Number:           input.Number,
		HeadSHA:          headSHA,
		HeadRepoFullName: pr.GetHead().GetRepo().GetFullName(),
		HeadRef:          pr.GetHead().GetRef(),
	})

	approvedCount := 0
	for _, run := range pending {
		if err := mutator.ApproveWorkflow(
			ctx, platformRepoRefFromDB(repo.Repo), strconv.FormatInt(run.GetID(), 10),
		); err != nil {
			if approvedCount > 0 {
				s.syncAfterProviderMutation(repo.Repo, input.Number, "approve_workflows", nil)
			}
			return nil, httpapi.ProviderActionProblem(
				err,
				string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
				"the workflow approval",
			)
		}
		approvedCount++
	}

	clearApprovalState := func(ctx context.Context) {
		if err := s.db.UpdateMRWorkflowApproval(
			ctx, repo.ID, input.Number, s.now().UTC(), headSHA, false, 0,
		); err != nil {
			slog.Warn("clear workflow approval state after approval",
				"repo", repo.Owner+"/"+repo.Name,
				"number", input.Number,
				"err", err,
			)
		}
	}
	// Clear now so the detail reload after this response hides the button,
	// and again after the background sync: GitHub can still list an approved
	// run as action_required for a moment, and the sync would otherwise
	// restore the flag. A push during the sync gives the pull request a new
	// head whose runs this approval did not cover, so the second clear
	// leaves that head's state alone.
	clearApprovalState(ctx)
	s.syncAfterProviderMutation(repo.Repo, input.Number, "approve_workflows", func(ctx context.Context) {
		current, err := s.db.GetMergeRequestByRepoIDAndNumber(ctx, repo.ID, input.Number)
		if err != nil || current == nil || current.PlatformHeadSHA != headSHA {
			return
		}
		clearApprovalState(ctx)
	})

	return &actionStatusOutput{Body: ActionStatusBody{
		Status:        "approved_workflows",
		ApprovedCount: approvedCount,
	}}, nil
}

func (s *Handler) readyForReview(ctx context.Context, input *repoNumberInput) (*actionStatusOutput, error) {
	repo, err := s.requireRepoRouteCapability(
		ctx,
		input.Provider, input.PlatformHost, input.Owner, input.Name,
		capabilityReadyForReview,
	)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityReadyForReview); err != nil {
		return nil, err
	}
	stored, err := s.requireVisibleMergeRequest(ctx, repo.Row(), input.Number)
	if err != nil {
		return nil, err
	}
	mutator, err := s.syncer.ReadyForReviewMutator(
		repoProviderKind(repo.Repo), repoProviderHost(repo.Repo),
	)
	if err != nil {
		return nil, unsupportedCapabilityProblem(repo.Repo, capabilityReadyForReview)
	}
	requestedAt := s.now().UTC()
	pr, err := mutator.MarkReadyForReview(ctx, platformRepoRefFromDB(repo.Repo), input.Number)
	if err != nil {
		type readyForReviewFailure interface {
			error
			StatusCode() int
			IsStaleState() bool
		}

		staleState := false
		if readyErr, ok := errors.AsType[readyForReviewFailure](err); ok && readyErr != nil && readyErr.IsStaleState() {
			staleState = true
		}
		if !staleState {
			if ghErr, ok := errors.AsType[*gh.ErrorResponse](err); ok && ghErr != nil && ghErr.Response != nil && ghErr.Response.StatusCode == http.StatusNotFound {
				staleState = true
			}
		}
		if staleState {
			if syncErr := s.syncer.SyncMROnProvider(
				context.WithoutCancel(ctx),
				repoProviderKind(repo.Repo), repoProviderHost(repo.Repo),
				repo.Owner, repo.Name, input.Number,
			); syncErr != nil {
				slog.Warn(
					"sync after ready for review stale state failed",
					"owner", input.Owner,
					"repo", input.Name,
					"number", input.Number,
					"err", syncErr,
				)
			} else {
				return &actionStatusOutput{Body: ActionStatusBody{Status: "ready_for_review"}}, nil
			}
		}
		slog.Warn(
			"ready for review failed",
			"owner", input.Owner,
			"repo", input.Name,
			"number", input.Number,
			"err", err,
		)
		return nil, httpapi.ProviderActionProblem(
			err,
			string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
			"the change to ready for review",
		)
	}
	if pr.Number == 0 {
		return nil, httpapi.Upstream(
			"Forge couldn't confirm that the pull request is ready for review.",
			string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
		)
	}

	normalized := platformdb.DBMergeRequest(repo.ID, pr)
	normalized.MergeableStateObservedAt = &requestedAt
	// The mutation response cannot represent sync-derived review and CI
	// state; carry them so marking a PR ready does not erase them.
	ghclient.CarryMergeRequestDerivedFields(normalized, stored)
	_, _, _, _ = s.syncer.CommitMergeRequestParentSnapshot(ctx, mergeRequestRepoRef(repo.Repo), normalized)

	return &actionStatusOutput{Body: ActionStatusBody{Status: "ready_for_review"}}, nil
}

func (s *Handler) mergePR(ctx context.Context, input *mergePRInput) (*mergePROutput, error) {
	if s.workspacesDisabled && input.Body.DeleteWorkspaceID != "" {
		return nil, httpapi.Forbidden("workspace cleanup is unavailable", nil)
	}
	result, err := s.mergePRWithBody(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.Number, input.Body)
	if err != nil {
		return nil, err
	}
	return &mergePROutput{Body: result}, nil
}

func (s *Handler) mergePRWithBody(
	ctx context.Context,
	provider string,
	platformHost string,
	owner string,
	name string,
	number int,
	body mergePRInputBody,
) (mergePRBody, error) {
	return s.mergePRWithBodyAdmitted(ctx, provider, platformHost, owner, name, number, body, nil)
}

// errMergeNotAdmitted reports that admit declined the provider mutation.
var errMergeNotAdmitted = errors.New("merge was not admitted")

// mergePRWithBodyAdmitted merges or enqueues while holding the pull request's
// merge lock. admit, when set, runs under that lock immediately before the
// provider mutation and learns whether it adds to a merge queue; an error
// aborts the mutation with that error. A deferred worker uses it to check
// supersession without racing an immediate merge or enqueue of the same pull
// request, and to refuse a direct merge it counted on a queue for.
func (s *Handler) mergePRWithBodyAdmitted(
	ctx context.Context,
	provider string,
	platformHost string,
	owner string,
	name string,
	number int,
	body mergePRInputBody,
	admit func(toQueue bool) error,
) (mergePRBody, error) {
	body.bindWorkspaceHost(ctx)
	repo, err := s.requireRepoRouteCapability(
		ctx,
		provider, platformHost, owner, name,
		capabilityMergeMutation,
	)
	if err != nil {
		return mergePRBody{}, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityMergeMutation); err != nil {
		return mergePRBody{}, err
	}
	mutator, err := s.syncer.MergeMutator(
		repoProviderKind(repo.Repo), repoProviderHost(repo.Repo),
	)
	if err != nil {
		return mergePRBody{}, unsupportedCapabilityProblem(repo.Repo, capabilityMergeMutation)
	}
	release := s.mergeLocks.Lock(deferredMergeKey(repo.Repo, number))
	defer release()

	mr, err := s.visibleMergeRequest(ctx, repo.ID, number)
	if err != nil {
		return mergePRBody{}, httpapi.Internal("get pull request failed")
	}
	if mr == nil {
		return mergePRBody{}, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found", nil)
	}
	// Serialize merges targeting the same repository and base branch so concurrent
	// bulk merges and simultaneous deferred merges do not collide on provider
	// branch/ref locks. Lock order is always mergeLocks(PR) -> branchMergeLocks.
	if baseBranch := strings.TrimSpace(mr.BaseBranch); baseBranch != "" {
		releaseBranch, lockErr := s.branchMergeLocks.LockContext(ctx, branchMergeKey(repo.ID, baseBranch))
		if lockErr != nil {
			return mergePRBody{}, lockErr
		}
		defer releaseBranch()
		mr, err = s.visibleMergeRequest(ctx, repo.ID, number)
		if err != nil {
			return mergePRBody{}, httpapi.Internal("get pull request failed")
		}
		if mr == nil {
			return mergePRBody{}, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found", nil)
		}
	}
	if err := s.requireMidStackMergeAllowed(ctx, repo.ID, number); err != nil {
		return mergePRBody{}, err
	}
	expectedHeadSHA, err := s.preflightMergePR(repo.Row(), mr, number, body)
	if err != nil {
		return mergePRBody{}, err
	}

	queueMutator, err := s.mergeQueueMutatorFor(ctx, repo.Repo, mr)
	if err != nil {
		return mergePRBody{}, err
	}
	var syncMutator platform.SynchronousMergeMutator
	if queueMutator == nil {
		// Choosing the endpoint reads GitHub, so it runs before admit, which
		// must stay immediately before the provider mutation.
		syncMutator, err = s.synchronousMergeMutatorFor(ctx, repo.Repo, mutator, mr, body.BypassRules)
		if err != nil {
			return mergePRBody{}, err
		}
	}
	if admit != nil {
		if err := admit(queueMutator != nil); err != nil {
			return mergePRBody{}, err
		}
	}
	// Queue reads made from here on reflect this merge, so they may drop a
	// workspace cleanup it keeps for the merge queue.
	requestedAt := s.now().UTC()
	var result platform.MergeResult
	enqueue := func(queueMutator platform.MergeQueueMutator) (platform.MergeResult, error) {
		return queueMutator.EnqueueMergeRequest(
			ctx, platformRepoRefFromDB(repo.Repo), number, expectedHeadSHA,
		)
	}
	switch {
	case queueMutator != nil:
		result, err = enqueue(queueMutator)
	case syncMutator != nil:
		result, err = syncMutator.MergeMergeRequestSync(
			ctx,
			platformRepoRefFromDB(repo.Repo),
			number,
			body.CommitTitle,
			body.CommitMessage,
			body.Method,
			expectedHeadSHA,
		)
	default:
		result, err = mutator.MergeMergeRequest(
			ctx,
			platformRepoRefFromDB(repo.Repo),
			number,
			body.CommitTitle,
			body.CommitMessage,
			body.Method,
			expectedHeadSHA,
			body.BypassRules,
		)
	}
	if queueMutator == nil {
		// Forge may not know the branch requires a merge queue: reading the
		// queue can be forbidden to the sync credential while the merge
		// credential may still enqueue. The provider's refusal is the
		// authoritative signal, so add the pull request to the queue instead.
		if errors.Is(err, platform.ErrMergeQueueRequired) {
			if fallback, mutatorErr := s.syncer.MergeQueueMutator(
				repoProviderKind(repo.Repo), repoProviderHost(repo.Repo),
			); mutatorErr == nil {
				slog.Info("branch requires the merge queue; adding pull request to it",
					"owner", owner, "repo", name, "number", number)
				result, err = enqueue(fallback)
			}
		}
	}
	if err != nil {
		if errors.Is(err, platform.ErrStaleState) {
			slog.Warn("provider merge rejected stale head",
				"owner", owner, "repo", name,
				"number", number, "method", body.Method,
				"err", err)
			// Resync on stale heads so the user can re-review current state,
			// whether the mismatch came from a provider HTTP conflict or a
			// preflight head check.
			s.runBackground(func(bgCtx context.Context) {
				if syncErr := s.syncer.SyncMROnProvider(
					bgCtx,
					repoProviderKind(repo.Repo), repoProviderHost(repo.Repo),
					repo.Owner, repo.Name, number,
				); syncErr != nil {
					slog.Warn("background sync after merge failure", "err", syncErr)
				}
			})
			return mergePRBody{}, httpapi.ProviderActionProblem(
				err,
				string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
				"the merge",
			)
		}
		if status, message, ok := mergeHTTPErrorStatus(err); ok {
			provider := string(repoProviderKind(repo.Repo))
			var problem huma.StatusError
			slog.Error("provider merge failed",
				"owner", owner, "repo", name,
				"number", number, "method", body.Method,
				"status", status,
				"message", message,
				"err", err)

			if status == http.StatusMethodNotAllowed || status == http.StatusConflict {
				// Resync on providers without hard head binding (the refresh
				// only improves the local mergeable view). For head-binding
				// providers a generic-conflict resync would persist a newer
				// head and let a retry from the same stale UI mutate a commit
				// nobody reviewed.
				if !s.capabilitiesForRepo(repo.Repo).MutationHeadBinding {
					s.runBackground(func(bgCtx context.Context) {
						if syncErr := s.syncer.SyncMROnProvider(
							bgCtx,
							repoProviderKind(repo.Repo), repoProviderHost(repo.Repo),
							repo.Owner, repo.Name, number,
						); syncErr != nil {
							slog.Warn("background sync after merge failure", "err", syncErr)
						}
					})
				}
				problem = httpapi.Conflict(httpapi.CodeConflict, message, map[string]any{"reason": "conflict"})
			} else if status >= 400 && status < 500 {
				problem = httpapi.NewProblem(status, httpapi.CodeForStatus(status), message, nil)
			} else {
				problem = httpapi.Upstream(message, provider, repoProviderHost(repo.Repo))
			}
			return mergePRBody{}, httpapi.WithProviderAction(problem, err, provider, "the merge")
		}
		slog.Error("provider merge transport error",
			"owner", owner, "repo", name,
			"number", number, "method", body.Method,
			"err", err)
		return mergePRBody{}, httpapi.ProviderActionProblem(
			err,
			string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
			"the merge",
		)
	}

	workspaceCleanup := workspaceCleanupResult{}
	if result.Merged || result.Queued {
		// This merge's own deletion choice replaces one kept by an earlier
		// auto-merge or enqueue, before the sync below can act on it: a merge
		// without deletion must keep the workspace.
		if err := s.db.CancelMergeWorkspaceCleanup(context.WithoutCancel(ctx), repo.ID, number); err != nil {
			slog.Error("drop earlier merge workspace cleanup failed",
				"repo_id", repo.ID, "number", number, "err", err)
		}
	}
	if result.Merged {
		// Record the transition through the same close-detection flow the
		// periodic sync uses rather than an eager local state write. The sync
		// fetches the provider's own merged snapshot — state, provider
		// timestamps, and the merging actor — and commits it through the
		// parent-snapshot choke point, which finalizes commit liveness inside
		// the same transaction. An eager write would suppress that transition
		// and advance updated_at past the provider's, leaving later resyncs
		// rejected as stale. If this sync fails, the row stays open until the
		// next periodic round repairs it through the same path; the response
		// below still reports the provider's merge result.
		if syncErr := s.syncer.SyncClosedMROnProvider(
			ctx, repo.ID, number,
		); syncErr != nil {
			slog.Warn("sync after merge",
				"owner", repo.Owner, "repo", repo.Name,
				"number", number, "err", syncErr)
		}
		s.markClosedLinkedNotificationsDone(ctx)

		// The merge landed, so any deferred merge still queued for this pull
		// request is superseded: its worker stands down silently instead of
		// later reporting a failure for a pull request that is already merged.
		// (A deferred worker completing through this same path supersedes its
		// own handle, which is a no-op by the time it broadcasts completion.)
		s.supersedeDeferredMerge(deferredMergeKey(repo.Repo, number))
		if err := s.db.DeleteDeferredMergeByItem(context.WithoutCancel(ctx), repo.ID, number); err != nil {
			slog.Warn("delete deferred merge after merge failed", "repo_id", repo.ID, "number", number, "err", err)
		}
		workspaceCleanup = s.queueMergedWorkspaceCleanup(
			ctx, body.workspaceHostKey, body.DeleteWorkspaceID,
		)
	}

	if result.Queued {
		// The queue now owns this merge, so a waiting "merge after CI"
		// worker must not later enqueue again or report a failure.
		s.supersedeDeferredMerge(deferredMergeKey(repo.Repo, number))
		if err := s.db.DeleteDeferredMergeByItem(context.WithoutCancel(ctx), repo.ID, number); err != nil {
			slog.Warn("delete deferred merge after merge failed", "repo_id", repo.ID, "number", number, "err", err)
		}
		// The workspace outlives the enqueue: it is deleted once sync records
		// the queue's merge. The provider already accepted the enqueue, so
		// keep the request even if the call that made it was cancelled.
		if body.DeleteWorkspaceID != "" {
			if err := s.db.SaveMergeWorkspaceCleanup(context.WithoutCancel(ctx), db.MergeWorkspaceCleanup{
				RepoID: repo.ID, Number: number,
				WorkspaceID: body.DeleteWorkspaceID, HostKey: body.workspaceHostKey,
				RequestedAt: requestedAt,
			}); err != nil {
				slog.Error("keep workspace cleanup for merge queue failed",
					"repo_id", repo.ID, "number", number,
					"workspace_id", body.DeleteWorkspaceID, "err", err)
			}
		}
		// Record the pull request's queue state now so the detail refresh
		// that follows this response shows it queued.
		s.syncer.RecordPullRequestEnqueued(
			ctx, mergeRequestRepoRef(repo.Repo), repo.ID, number, mr.BaseBranch,
		)
	}

	return mergePRBody{
		Merged:                  result.Merged,
		Queued:                  result.Queued,
		SHA:                     result.SHA,
		Message:                 result.Message,
		WorkspaceCleanupPending: workspaceCleanup.Pending,
		WorkspaceCleanupWarning: workspaceCleanup.Warning,
	}, nil
}

func (s *Handler) requireMidStackMergeAllowed(ctx context.Context, repoID int64, number int) error {
	if s.allowMidStackMerges() {
		return nil
	}

	stack, members, err := s.db.GetStackForPRByRepoID(ctx, repoID, number)
	if err != nil {
		return httpapi.Internal("get stack for pull request failed")
	}
	if blocker, ok := midStackBlocker(stack, members, number); ok {
		return httpapi.Conflict(
			httpapi.CodeConflict,
			"mid-stack merges are disabled; merge the bottom unmerged branch first",
			map[string]any{
				"reason":          "mid_stack_merge_disallowed",
				"blocking_number": blocker.Number,
			},
		)
	}
	return nil
}

func (s *Handler) preflightMergePR(
	repo *db.Repo,
	mr *db.MergeRequest,
	number int,
	body mergePRInputBody,
) (string, error) {
	if mr.State == db.MergeRequestStateClosed || mr.State == db.MergeRequestStateMerged {
		return "", httpapi.Conflict(
			httpapi.CodeConflict,
			"pull request is not open",
			map[string]any{"reason": "not_open"},
		)
	}
	validMethods := map[string]bool{"merge": true, "squash": true, "rebase": true}
	if !validMethods[body.Method] {
		return "", httpapi.Validation(
			"body.method",
			"invalid merge method: must be merge, squash, or rebase",
			"merge", "squash", "rebase",
		)
	}

	// Bind the merge to the head commit the user reviewed locally so a
	// source-branch push between review and merge is rejected upstream
	// instead of merging unreviewed code.
	expectedHeadSHA, err := s.reviewedHeadSHA(repo, mr)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(expectedHeadSHA) == "" {
		return "", httpapi.Conflict(
			httpapi.CodeConflict,
			"merge request head commit has not been synced; refresh and re-review it once the head commit is available",
			map[string]any{"reason": "head_unknown"},
		)
	}
	// Head-binding providers require the client to pin the head it
	// rendered: an omitted pin would silently bind to whatever the cache
	// holds now, which may be newer than what the user reviewed.
	if strings.TrimSpace(body.ExpectedHeadSHA) == "" &&
		s.capabilitiesForRepo(*repo).MutationHeadBinding {
		return "", httpapi.Validation(
			"body.expected_head_sha",
			"required for this provider: echo the platform_head_sha you rendered",
		)
	}
	if err := s.verifyClientReviewedHead(
		repo, number, body.ExpectedHeadSHA, expectedHeadSHA,
	); err != nil {
		return "", err
	}
	return expectedHeadSHA, nil
}

// reviewedHeadSHA resolves the head commit a mutation should be pinned
// to. For head-bound providers, this is the verified diff snapshot head,
// not the mutable platform head row: if diff sync is missing or stale,
// kenn-forge cannot prove the user reviewed the current code and must
// fail closed. Deliberately, this path never refreshes a missing diff,
// because persisting a fresh head here could arm a retry from the same
// stale UI to mutate a commit nobody reviewed.
func (s *Handler) reviewedHeadSHA(
	repo *db.Repo,
	mr *db.MergeRequest,
) (string, error) {
	if !s.capabilitiesForRepo(*repo).MutationHeadBinding {
		return mr.PlatformHeadSHA, nil
	}
	if mr.DiffHeadSHA == "" {
		return "", httpapi.Conflict(
			httpapi.CodeConflict,
			"reviewed diff data is unavailable for this pull request; refresh and re-review it once diff sync completes",
			map[string]any{"reason": "head_unknown"},
		)
	}
	if diffSnapshotStale(mr) {
		s.runBackground(func(bgCtx context.Context) {
			if syncErr := s.syncer.SyncMROnProvider(
				bgCtx,
				repoProviderKind(*repo), repoProviderHost(*repo),
				repo.Owner, repo.Name, mr.Number,
			); syncErr != nil {
				slog.Warn("background sync after stale reviewed diff", "err", syncErr)
			}
		})
		return "", httpapi.Conflict(
			httpapi.CodeConflict,
			"reviewed diff data is out of date for this pull request; refresh and re-review it",
			map[string]any{"reason": "stale_state"},
		)
	}
	return mr.DiffHeadSHA, nil
}

// verifyClientReviewedHead enforces the client's optional assertion of
// the head commit it rendered. The locally stored head is only a cache —
// any sync between render and click can move it — so when the client
// supplies expected_head_sha it must match the head the mutation will
// bind to, or the action is rejected before reaching the provider.
func (s *Handler) verifyClientReviewedHead(
	repo *db.Repo,
	number int,
	clientSHA, boundSHA string,
) error {
	err := verifyClientReviewedHeadWithoutRefresh(clientSHA, boundSHA)
	if err == nil || strings.TrimSpace(clientSHA) == "" || strings.TrimSpace(boundSHA) == "" ||
		strings.TrimSpace(clientSHA) == strings.TrimSpace(boundSHA) {
		return err
	}
	s.runBackground(func(bgCtx context.Context) {
		if syncErr := s.syncer.SyncMROnProvider(
			bgCtx,
			repoProviderKind(*repo), repoProviderHost(*repo),
			repo.Owner, repo.Name, number,
		); syncErr != nil {
			slog.Warn("background sync after stale client head", "err", syncErr)
		}
	})
	return err
}

func verifyClientReviewedHeadWithoutRefresh(clientSHA, boundSHA string) error {
	clientSHA = strings.TrimSpace(clientSHA)
	boundSHA = strings.TrimSpace(boundSHA)
	if clientSHA == "" {
		return nil
	}
	if boundSHA == "" {
		return httpapi.Conflict(
			httpapi.CodeConflict,
			"merge request head commit has not been synced; re-review it once the next sync completes",
			map[string]any{"reason": "head_unknown"},
		)
	}
	if clientSHA != boundSHA {
		return httpapi.Conflict(
			httpapi.CodeConflict,
			"target changed since it was reviewed; refresh and retry",
			map[string]any{"reason": "stale_state"},
		)
	}
	return nil
}

func mergeHTTPErrorStatus(err error) (int, string, bool) {
	if ghErr, ok := errors.AsType[*gh.ErrorResponse](err); ok && ghErr != nil && ghErr.Response != nil {
		return ghErr.Response.StatusCode, httpapi.ProviderReason(err), true
	}
	if httpErr, ok := errors.AsType[*gitealike.HTTPError](err); ok && httpErr != nil && httpErr.StatusCode != 0 {
		return httpErr.StatusCode, httpErr.Error(), true
	}
	if gitlabErr, ok := errors.AsType[*gitlabapi.ErrorResponse](err); ok && gitlabErr != nil && gitlabErr.Response != nil {
		return gitlabErr.Response.StatusCode, gitlabErr.Message, true
	}
	return 0, "", false
}

func (s *Handler) setPRGitHubState(
	ctx context.Context, input *githubStateInput,
) (*githubStateOutput, error) {
	if input.Body.State != "open" && input.Body.State != "closed" && input.Body.State != "draft" {
		return nil, httpapi.Validation(
			"body.state",
			"state must be 'open', 'closed', or 'draft'",
			"open", "closed", "draft",
		)
	}

	requiredCapability := capabilityStateMutation
	if input.Body.State == "draft" {
		requiredCapability = capabilityDraftMutation
	}
	repo, err := s.requireRepoRouteCapability(
		ctx,
		input.Provider, input.PlatformHost, input.Owner, input.Name,
		requiredCapability,
	)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, requiredCapability); err != nil {
		return nil, err
	}

	mr, err := s.visibleMergeRequest(ctx, repo.ID, input.Number)
	if err != nil {
		return nil, httpapi.Internal("get pull request: " + err.Error())
	}
	if mr == nil {
		return nil, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found", nil)
	}
	if mr.State == "merged" {
		return nil, httpapi.Conflict(
			httpapi.CodeConflict,
			"cannot change state of a merged pull request",
			nil,
		)
	}
	if input.Body.State == "draft" {
		mutator, err := s.syncer.DraftMutator(
			repoProviderKind(repo.Repo), repoProviderHost(repo.Repo),
		)
		if err != nil {
			return nil, unsupportedCapabilityProblem(repo.Repo, capabilityDraftMutation)
		}
		providerUpdatedAt, err := mutator.ConvertMergeRequestToDraft(
			ctx, platformRepoRefFromDB(repo.Repo), input.Number,
		)
		if err != nil {
			return nil, httpapi.ProviderActionProblem(
				err,
				string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
				"the change to draft",
			)
		}
		if err := s.db.UpdateMRDraftState(
			ctx, repo.ID, input.Number, true, providerUpdatedAt,
		); err != nil {
			return nil, httpapi.Internal("update mr draft state: " + err.Error())
		}
		out := &githubStateOutput{}
		out.Body.State = input.Body.State
		return out, nil
	}

	mutator, err := s.syncer.StateMutator(
		repoProviderKind(repo.Repo), repoProviderHost(repo.Repo),
	)
	if err != nil {
		return nil, unsupportedCapabilityProblem(repo.Repo, capabilityStateMutation)
	}
	mutationRequestedAt := s.now().UTC()
	updatedMR, err := mutator.SetMergeRequestState(
		ctx, platformRepoRefFromDB(repo.Repo), input.Number, input.Body.State,
	)
	if err != nil {
		if ghErr, ok := errors.AsType[*gh.ErrorResponse](err); ok && ghErr != nil && ghErr.Response != nil &&
			ghErr.Response.StatusCode == http.StatusUnprocessableEntity {
			// Re-fetch to sync local state and determine the real cause.
			repoID := repo.ID
			{
				client, clientErr := s.syncer.ClientForHost(repo.PlatformHost)
				if clientErr != nil {
					return nil, httpapi.ProviderCallProblemWithDetail(
						clientErr, string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
						"Forge couldn't confirm the pull request state on GitHub.",
					)
				}
				refetchRequestedAt := s.now().UTC()
				ghPR, fetchErr := client.GetPullRequest(
					ctx, input.Owner, input.Name, input.Number,
				)
				if fetchErr == nil {
					if ghPR == nil {
						return nil, httpapi.Upstream(
							"Forge couldn't confirm the pull request state on GitHub.",
							string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
						)
					}
					normalized, normalizeErr := ghclient.NormalizePR(repoID, ghPR)
					if normalizeErr != nil {
						return nil, httpapi.Upstream(
							"Forge couldn't confirm the pull request state on GitHub.",
							string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
						)
					}
					normalized.MergeableStateObservedAt = &refetchRequestedAt
					// Refetched snapshots cannot represent sync-derived
					// columns either; carry them like the success path so
					// a concurrent close recovered here does not erase
					// them from a row no later sync will refetch.
					ghclient.CarryMergeRequestDerivedFields(normalized, mr)
					_, _, _, _ = s.syncer.CommitMergeRequestParentSnapshot(
						ctx, mergeRequestRepoRef(repo.Repo), normalized,
					)
					s.markClosedLinkedNotificationsDone(ctx)
					if ghPR.GetMerged() {
						return nil, httpapi.Conflict(
							httpapi.CodeConflict,
							"cannot change state of a merged pull request",
							nil,
						)
					}
					// Already in requested state (concurrent edit).
					if ghPR.GetState() == input.Body.State {
						out := &githubStateOutput{}
						out.Body.State = input.Body.State
						return out, nil
					}
				}
			}
		}
		return nil, httpapi.ProviderActionProblem(
			err,
			string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo),
			"the pull request state change",
		)
	}

	// Commit the provider's own post-mutation snapshot through the
	// parent-snapshot choke point rather than writing local state eagerly:
	// a close transition finalizes commit liveness inside that snapshot's
	// transaction, and the provider's timestamps keep concurrent stale
	// syncs ordered behind this write instead of an eager local clock
	// suppressing them. If the commit is rejected or fails, the next sync
	// round repairs state through the same path; the provider mutation
	// itself succeeded.
	if updatedMR.Number == input.Number {
		normalized := platformdb.DBMergeRequest(repo.ID, updatedMR)
		normalized.MergeableStateObservedAt = &mutationRequestedAt
		// Edit responses cannot represent sync-derived columns (CI state,
		// review decision, comment count); carry them from the stored row
		// so a UI close does not erase them from a row no later sync will
		// ever refetch.
		ghclient.CarryMergeRequestDerivedFields(normalized, mr)
		if _, _, _, commitErr := s.syncer.CommitMergeRequestParentSnapshot(
			ctx, mergeRequestRepoRef(repo.Repo), normalized,
		); commitErr != nil {
			slog.Warn("record state change snapshot",
				"owner", repo.Owner, "repo", repo.Name,
				"number", input.Number, "state", input.Body.State, "err", commitErr)
		}
	} else {
		slog.Warn("state change returned mismatched merge request; leaving local state to the next sync",
			"owner", repo.Owner, "repo", repo.Name,
			"number", input.Number, "returned_number", updatedMR.Number,
			"state", input.Body.State)
	}
	if input.Body.State == "closed" {
		s.markClosedLinkedNotificationsDone(ctx)
	}

	out := &githubStateOutput{}
	out.Body.State = input.Body.State
	return out, nil
}

type getCommitsOutput = httpapi.BodyOutput[commitsResponse]

type resolvedPullCloneSnapshot struct {
	ctx   context.Context
	repo  *db.Repo
	shas  *db.DiffSHAs
	stale bool
}

func (s *Handler) resolvePullCloneSnapshot(
	ctx context.Context, item ItemIdentity,
) (*resolvedPullCloneSnapshot, error) {
	if s.providerSource == nil {
		repo, err := s.lookupRepoByProviderRoute(
			ctx, item.Provider, item.PlatformHost, item.Owner, item.Name,
		)
		if err != nil {
			return nil, providerRouteLookupError(err)
		}
		shas, err := s.visibleDiffSHAs(ctx, repo.ID, item.Number)
		if err != nil {
			return nil, httpapi.Internal("failed to look up PR")
		}
		if shas == nil {
			return nil, httpapi.NotFound(
				httpapi.CodePullNotFound, "pull request not found", nil,
			)
		}
		if s.clones == nil {
			return nil, httpapi.ServiceUnavailable(
				"clone-backed pull request reads are not configured",
			)
		}
		return &resolvedPullCloneSnapshot{
			ctx:  gitclone.WithRepositoryIdentity(ctx, repo.Identity()),
			repo: repo.Row(), shas: shas, stale: shas.Stale(),
		}, nil
	}
	if s.clones == nil {
		return nil, httpapi.ServiceUnavailable(
			"clone-backed pull request reads are not configured",
		)
	}

	descriptor, err := s.providerSource.GetDiffDescriptor(ctx, item)
	if err != nil {
		return nil, err
	}
	repository := descriptor.Repository
	repo, err := s.lookupRepoByProviderRoute(
		ctx, repository.Provider, repository.PlatformHost,
		repository.Owner, repository.Name,
	)
	if err != nil {
		return nil, providerRouteLookupError(err)
	}
	if repo.Key != repository.Key {
		return nil, httpapi.Upstream(
			"hub descriptor did not resolve to its stable repository",
			repository.Provider, repository.PlatformHost,
		)
	}
	if err := s.clones.RequireReadCredentialRoute(
		ctx, repository.Provider, repository.PlatformHost,
		repository.Owner, repository.Name,
	); err != nil {
		return nil, pullClonePreparationProblem(err, repository)
	}
	cloneCtx := gitclone.WithRequiredCredential(
		gitclone.WithRepositoryIdentity(ctx, repo.Identity()),
	)
	if err := s.clones.EnsureCloneValidated(
		cloneCtx, repository.Provider, repository.PlatformHost,
		repository.Owner, repository.Name, repository.CloneURL, nil,
	); err != nil {
		return nil, pullClonePreparationProblem(err, repository)
	}
	if platform.Kind(repository.Provider) == platform.KindGitLab {
		if err := s.clones.FetchMergeRequestHead(
			cloneCtx, repository.Provider, repository.PlatformHost,
			repository.Owner, repository.Name, item.Number,
		); err != nil {
			return nil, pullClonePreparationProblem(err, repository)
		}
	}
	return &resolvedPullCloneSnapshot{
		ctx:  cloneCtx,
		repo: repo.Row(),
		shas: &db.DiffSHAs{
			PlatformHeadSHA: descriptor.PlatformHeadSHA,
			PlatformBaseSHA: descriptor.PlatformBaseSHA,
			DiffHeadSHA:     descriptor.DiffHeadSHA,
			DiffBaseSHA:     descriptor.DiffBaseSHA,
			MergeBaseSHA:    descriptor.MergeBaseSHA,
		},
		stale: descriptor.Stale,
	}, nil
}

func pullClonePreparationProblem(
	err error, repository providerplane.RepositoryDescriptor,
) error {
	if errors.Is(err, gitclone.ErrCredentialUnavailable) {
		return httpapi.GitCredentialUnavailable(
			repository.Provider, repository.PlatformHost,
			repository.Owner+"/"+repository.Name,
		)
	}
	if errors.Is(err, db.ErrRepositoryIdentityChanged) {
		return httpapi.NotFound(
			httpapi.CodeRepoNotFound, "repository route changed", nil,
		)
	}
	return httpapi.Upstream(
		"failed to prepare the spoke-local repository clone",
		repository.Provider, repository.PlatformHost,
	)
}

// pullDiffUnavailable explains why a pull request has no diff yet. A
// repository's first sync lists its pull requests before its clone finishes.
func (s *Handler) pullDiffUnavailable(ctx context.Context, repo *db.Repo, number int, detail string) error {
	if (s.startPullDownload != nil && s.startPullDownload(ctx, *repo, number)) || (repo.LastSyncStartedAt != nil && repo.LastSyncCompletedAt == nil) {
		return httpapi.RepositoryDownloading(detail)
	}
	return httpapi.NotFound(httpapi.CodeNotFound, detail, nil)
}

func (s *Handler) getCommits(ctx context.Context, input *repoNumberInput) (*getCommitsOutput, error) {
	resolved, err := s.resolvePullCloneSnapshot(ctx, ItemIdentity{
		Provider: input.Provider, PlatformHost: input.PlatformHost,
		Owner: input.Owner, Name: input.Name, Number: input.Number,
	})
	if err != nil {
		return nil, err
	}
	repo, shas := resolved.repo, resolved.shas
	if shas.DiffHeadSHA == "" || shas.MergeBaseSHA == "" {
		return nil, s.pullDiffUnavailable(ctx, repo, input.Number, "commits not available for this pull request")
	}

	host := repoProviderHost(*repo)
	commits, err := s.clones.ListCommits(
		resolved.ctx, string(repoProviderKind(*repo)), host, repo.Owner, repo.Name,
		shas.MergeBaseSHA, shas.DiffHeadSHA,
	)
	if err != nil {
		if errors.Is(err, gitclone.ErrNotFound) {
			return nil, httpapi.NotFound(httpapi.CodeNotFound, "commits not available: referenced commit not found", nil)
		}
		return nil, httpapi.Upstream(
			"failed to list commits: "+err.Error(),
			string(repoProviderKind(*repo)), repoProviderHost(*repo),
		)
	}

	stats, statsErr := s.clones.CommitStats(resolved.ctx, string(repoProviderKind(*repo)), host, repo.Owner, repo.Name, commits)
	if statsErr != nil {
		slog.Warn("failed to read pull request commit stats", "err", statsErr)
	}

	resp := commitsResponse{Commits: make([]commitResponse, len(commits))}
	for i, c := range commits {
		resp.Commits[i] = commitResponse{
			SHA:        c.SHA,
			Stats:      stats[c.SHA],
			Message:    c.Message,
			AuthorName: c.AuthorName,
			AuthoredAt: c.AuthoredAt.UTC(),
		}
	}
	return &getCommitsOutput{Body: resp}, nil
}

// --- Diff ---

type getDiffInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Whitespace   string `query:"whitespace"`
	Commit       string `query:"commit" doc:"Scope to a single commit SHA"`
	From         string `query:"from"   doc:"Start SHA for range diff (inclusive)"`
	To           string `query:"to"     doc:"End SHA for range diff (inclusive)"`
}

type getDiffOutput = httpapi.BodyOutput[diffResponse]

type resolvedDiffRange struct {
	ctx      context.Context
	platform string
	host     string
	owner    string
	name     string
	fromSHA  string
	toSHA    string
	diffSHAs *db.DiffSHAs
	stale    bool
}

func (s *Handler) resolveDiffRange(
	ctx context.Context,
	input *getDiffInput,
) (*resolvedDiffRange, error) {
	resolved, err := s.resolvePullCloneSnapshot(ctx, ItemIdentity{
		Provider: input.Provider, PlatformHost: input.PlatformHost,
		Owner: input.Owner, Name: input.Name, Number: input.Number,
	})
	if err != nil {
		return nil, err
	}
	repo, shas := resolved.repo, resolved.shas
	if shas.DiffHeadSHA == "" || shas.MergeBaseSHA == "" {
		return nil, s.pullDiffUnavailable(ctx, repo, input.Number, "diff not available for this pull request")
	}

	host := repoProviderHost(*repo)
	ctx = resolved.ctx
	diffFrom := shas.MergeBaseSHA
	diffTo := shas.DiffHeadSHA

	hasCommit := input.Commit != ""
	hasFrom := input.From != ""
	hasTo := input.To != ""

	switch {
	case !hasCommit && !hasFrom && !hasTo:
		// Default: full PR diff. diffFrom/diffTo already set.

	case hasCommit && !hasFrom && !hasTo:
		if _, err := s.validateSHAs(
			ctx, string(repoProviderKind(*repo)), host, input, shas, input.Commit,
		); err != nil {
			return nil, err
		}
		parent, err := s.clones.ParentOf(
			ctx, string(repoProviderKind(*repo)), host, repo.Owner, repo.Name, input.Commit,
		)
		if err != nil {
			return nil, httpapi.Internal("failed to resolve parent: " + err.Error())
		}
		diffFrom = parent
		diffTo = input.Commit

	case !hasCommit && hasFrom && hasTo:
		indexMap, err := s.validateSHAs(
			ctx, string(repoProviderKind(*repo)), host, input, shas,
			input.From, input.To,
		)
		if err != nil {
			return nil, err
		}
		// In newest-first order, "from" (older) must have a higher index than "to" (newer).
		if indexMap[input.From] <= indexMap[input.To] {
			return nil, httpapi.Validation("query", "invalid range: 'from' must be older than 'to'")
		}
		parent, err := s.clones.ParentOf(
			ctx, string(repoProviderKind(*repo)), host, repo.Owner, repo.Name, input.From,
		)
		if err != nil {
			return nil, httpapi.Internal("failed to resolve parent: " + err.Error())
		}
		diffFrom = parent
		diffTo = input.To

	default:
		return nil, httpapi.Validation("query", "invalid scope: use 'commit' alone or 'from'+'to' together")
	}

	return &resolvedDiffRange{
		ctx:      ctx,
		platform: string(repoProviderKind(*repo)),
		host:     host,
		owner:    repo.Owner,
		name:     repo.Name,
		fromSHA:  diffFrom,
		toSHA:    diffTo,
		diffSHAs: shas,
		stale:    resolved.stale,
	}, nil
}

func (s *Handler) getDiff(ctx context.Context, input *getDiffInput) (*getDiffOutput, error) {
	body, _, err := s.GetDiffService(ctx, ItemIdentity{
		Provider: input.Provider, PlatformHost: input.PlatformHost,
		Owner: input.Owner, Name: input.Name, Number: input.Number,
	}, DiffQuery{
		Whitespace: input.Whitespace, Commit: input.Commit, From: input.From, To: input.To,
	})
	if err != nil {
		return nil, err
	}
	return &getDiffOutput{Body: body}, nil
}

func (s *Handler) getDiffRouteCore(ctx context.Context, input *getDiffInput) (*getDiffOutput, db.DiffSHAs, error) {
	resolved, err := s.resolveDiffRange(ctx, input)
	if err != nil {
		return nil, db.DiffSHAs{}, err
	}
	ctx = resolved.ctx

	hideWhitespace := input.Whitespace == "hide"
	result, err := s.clones.Diff(
		ctx, resolved.platform, resolved.host, resolved.owner, resolved.name,
		resolved.fromSHA, resolved.toSHA, hideWhitespace,
	)
	if err != nil {
		if errors.Is(err, gitclone.ErrNotFound) {
			return nil, db.DiffSHAs{}, httpapi.NotFound(httpapi.CodeNotFound, "diff not available: referenced commit not found", nil)
		}
		slog.Error("failed to compute diff", "owner", input.Owner, "name", input.Name, "number", input.Number, "err", err)
		return nil, db.DiffSHAs{}, httpapi.Upstream("failed to compute diff", "", "")
	}

	result.Stale = resolved.stale

	return &getDiffOutput{Body: diffResponse{
		Stale:               result.Stale,
		WhitespaceOnlyCount: result.WhitespaceOnlyCount,
		Files:               result.Files,
		DiffHeadSHA:         resolved.diffSHAs.DiffHeadSHA,
	}}, *resolved.diffSHAs, nil
}

// --- File preview ---

type getFilePreviewInput struct {
	Provider     string `path:"provider"`
	PlatformHost string
	Owner        string `path:"owner"`
	Name         string `path:"name"`
	Number       int    `path:"number"`
	Path         string `query:"path" doc:"Changed file path to preview"`
	Side         string `query:"side" enum:"old,new" doc:"Optional diff side to read for context expansion"`
	Commit       string `query:"commit" doc:"Scope to a single commit SHA"`
	From         string `query:"from"   doc:"Start SHA for range diff (inclusive)"`
	To           string `query:"to"     doc:"End SHA for range diff (inclusive)"`
}

type getFilePreviewOutput = httpapi.BodyOutput[filePreviewResponse]

func (s *Handler) getFilePreview(ctx context.Context, input *getFilePreviewInput) (*getFilePreviewOutput, error) {
	if strings.TrimSpace(input.Path) == "" {
		return nil, httpapi.Validation("query.path", "path is required")
	}
	side := strings.TrimSpace(input.Side)
	if side != "" && side != "old" && side != "new" {
		return nil, httpapi.Validation("query.side", "side must be old or new")
	}

	resolved, err := s.resolveDiffRange(ctx, &getDiffInput{
		Provider:     input.Provider,
		PlatformHost: input.PlatformHost,
		Owner:        input.Owner,
		Name:         input.Name,
		Number:       input.Number,
		Commit:       input.Commit,
		From:         input.From,
		To:           input.To,
	})
	if err != nil {
		return nil, err
	}
	ctx = resolved.ctx

	previewRef := resolved.toSHA
	previewPath := input.Path
	file, found, err := s.clones.DiffFile(
		ctx,
		resolved.platform,
		resolved.host,
		resolved.owner,
		resolved.name,
		resolved.fromSHA,
		resolved.toSHA,
		input.Path,
	)
	if err != nil {
		if errors.Is(err, gitclone.ErrNotFound) {
			return nil, httpapi.NotFound(httpapi.CodeNotFound, "file preview not available: referenced commit not found", nil)
		}
		slog.Error("failed to validate preview path", "owner", input.Owner, "name", input.Name, "number", input.Number, "path", input.Path, "err", err)
		return nil, httpapi.Upstream("failed to validate file preview", "", "")
	}
	if !found {
		return nil, httpapi.NotFound(httpapi.CodeNotFound, "file preview not available: file is not changed in this diff", nil)
	}
	switch {
	case side == "old" && file.Status == "added":
		return nil, httpapi.NotFound(httpapi.CodeNotFound, "file preview not available: old side does not exist", nil)
	case side == "new" && file.Status == "deleted":
		return nil, httpapi.NotFound(httpapi.CodeNotFound, "file preview not available: new side does not exist", nil)
	case side == "old" || side == "" && file.Status == "deleted":
		previewRef = resolved.fromSHA
		if file.OldPath != "" {
			previewPath = file.OldPath
		}
	}

	content, err := s.clones.FileContent(
		ctx,
		resolved.platform,
		resolved.host,
		resolved.owner,
		resolved.name,
		previewRef,
		previewPath,
		maxFilePreviewBytes,
	)
	if err != nil {
		if errors.Is(err, gitclone.ErrNotFound) {
			return nil, httpapi.NotFound(httpapi.CodeNotFound, "file preview not available: referenced file not found", nil)
		}
		if errors.Is(err, gitclone.ErrTooLarge) {
			return nil, httpapi.PayloadTooLarge("file preview is too large", maxFilePreviewBytes)
		}
		slog.Error("failed to read file preview", "owner", input.Owner, "name", input.Name, "number", input.Number, "path", input.Path, "err", err)
		return nil, httpapi.Upstream("failed to read file preview", "", "")
	}

	return &getFilePreviewOutput{Body: filePreviewResponse{
		Path:      content.Path,
		MediaType: previewMediaType(content.Path, content.Data),
		Encoding:  "base64",
		Content:   base64.StdEncoding.EncodeToString(content.Data),
		Size:      content.Size,
	}}, nil
}

func previewMediaType(path string, data []byte) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".markdown", ".mdown", ".mkd":
		return "text/markdown; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".jsonc":
		return "application/jsonc; charset=utf-8"
	case ".toml":
		return "application/toml; charset=utf-8"
	case ".yaml", ".yml":
		return "application/yaml; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	}
	if mediaType := mime.TypeByExtension(filepath.Ext(path)); mediaType != "" {
		return mediaType
	}
	return http.DetectContentType(data)
}

// --- Files (lightweight) ---

type getFilesInput = repoNumberInput

type getFilesOutput = httpapi.BodyOutput[filesResponse]

func (s *Handler) getFiles(ctx context.Context, input *getFilesInput) (*getFilesOutput, error) {
	body, _, err := s.GetFilesService(ctx, ItemIdentity{
		Provider: input.Provider, PlatformHost: input.PlatformHost,
		Owner: input.Owner, Name: input.Name, Number: input.Number,
	})
	if err != nil {
		return nil, err
	}
	return &getFilesOutput{Body: body}, nil
}

func (s *Handler) getFilesRouteCore(ctx context.Context, input *getFilesInput) (*getFilesOutput, db.DiffSHAs, error) {
	resolved, err := s.resolvePullCloneSnapshot(ctx, ItemIdentity{
		Provider: input.Provider, PlatformHost: input.PlatformHost,
		Owner: input.Owner, Name: input.Name, Number: input.Number,
	})
	if err != nil {
		return nil, db.DiffSHAs{}, err
	}
	repo, shas := resolved.repo, resolved.shas
	if shas.DiffHeadSHA == "" || shas.MergeBaseSHA == "" {
		return nil, db.DiffSHAs{}, s.pullDiffUnavailable(ctx, repo, input.Number, "file list not available for this pull request")
	}

	host := repoProviderHost(*repo)
	files, err := s.clones.DiffFiles(
		resolved.ctx, string(repoProviderKind(*repo)), host, repo.Owner, repo.Name,
		shas.MergeBaseSHA, shas.DiffHeadSHA,
	)
	if err != nil {
		if errors.Is(err, gitclone.ErrNotFound) {
			return nil, db.DiffSHAs{}, httpapi.NotFound(httpapi.CodeNotFound, "file list not available: referenced commit not found", nil)
		}
		slog.Error("failed to list files", "owner", input.Owner, "name", input.Name, "number", input.Number, "err", err)
		return nil, db.DiffSHAs{}, httpapi.Upstream("failed to list files", "", "")
	}

	return &getFilesOutput{Body: filesResponse{
		Stale: resolved.stale,
		Files: files,
	}}, *shas, nil
}

// validateSHAs checks that all provided SHAs are in the PR's first-parent commit list.
// Returns a SHA -> index map (newest-first order) so callers can check range ordering.
func (s *Handler) validateSHAs(
	ctx context.Context,
	platformName, host string,
	input *getDiffInput,
	shas *db.DiffSHAs,
	userSHAs ...string,
) (map[string]int, error) {
	commits, err := s.clones.ListCommits(
		ctx, platformName, host, input.Owner, input.Name,
		shas.MergeBaseSHA, shas.DiffHeadSHA,
	)
	if err != nil {
		return nil, httpapi.Internal("failed to list commits for validation: " + err.Error())
	}
	indexMap := make(map[string]int, len(commits))
	for i, c := range commits {
		indexMap[c.SHA] = i
	}
	for _, sha := range userSHAs {
		if _, ok := indexMap[sha]; !ok {
			return nil, httpapi.Validation("query", "sha not in pull request: "+sha)
		}
	}
	return indexMap, nil
}

// --- Stacks ---

// stackRepoFilters accepts the repository filter of the other lists, and a bare owner/name.
func (s *Handler) stackRepoFilters(ctx context.Context, repo string) ([]db.RepoFilter, error) {
	if repo == "" {
		return nil, nil
	}
	invalid := httpapi.Validation("query.repo", "invalid repo filter: expected provider|platform_host/repo_path or owner/name")
	if strings.Contains(repo, "|") {
		if hasInvalidRepoFilter(repo) {
			return nil, invalid
		}
		return parseRepoFilters(repo), nil
	}
	parts := strings.Split(repo, "/")
	if len(parts) < 2 || slices.ContainsFunc(parts, func(part string) bool { return strings.TrimSpace(part) == "" }) {
		return nil, invalid
	}
	if len(parts) > 2 {
		// A longer path can be a subgroup, or a host that needs its provider.
		registered, err := s.db.ListRepositoryCatalog(ctx, db.RepositoryCatalogFilter{
			RepoPath: repo, Lifecycle: db.RepositoryLifecycleActive,
		})
		if err != nil {
			return nil, httpapi.Internal("list stacks failed")
		}
		if len(registered) == 0 {
			return nil, invalid
		}
	}
	return []db.RepoFilter{{RepoPath: repo}}, nil
}

func (s *Handler) listStacks(ctx context.Context, input *listStacksInput) (*listStacksOutput, error) {
	repoFilters, err := s.stackRepoFilters(ctx, input.Repo)
	if err != nil {
		return nil, err
	}
	stackList, memberMap, err := s.db.ListStacksWithMembers(ctx, repoFilters)
	if err != nil {
		return nil, httpapi.Internal("list stacks failed")
	}

	out := make([]stackResponse, 0, len(stackList))
	for _, st := range stackList {
		members := memberMap[st.ID]
		out = append(out, stackResponse{
			ID:        st.ID,
			Name:      st.Name,
			Repo:      s.repoRefFromRepo(st.Repo),
			RepoOwner: st.Repo.Owner,
			RepoName:  st.Repo.Name,
			Health:    computeStackHealth(members),
			Members:   toStackMemberResponses(members),
		})
	}

	return &listStacksOutput{Body: out}, nil
}

func stackContextForPR(number int, stack *db.Stack, members []db.StackMemberWithPR) stackContextResponse {
	var position int
	for _, m := range members {
		if m.Number == number {
			position = m.Position
			break
		}
	}

	response := stackContextResponse{
		StackID:   stack.ID,
		StackName: stack.Name,
		Position:  position,
		Size:      len(members),
		Health:    computeStackHealth(members),
		Native:    stack.Native,
		Members:   toStackMemberResponses(members),
	}
	if blocker, ok := midStackBlocker(stack, members, number); ok {
		response.MidStackBlocker = blocker.Number
	}
	return response
}

func (s *Handler) getStackForPR(ctx context.Context, input *repoNumberInput) (*getStackForPROutput, error) {
	body, err := s.GetStackService(ctx, ItemIdentity{
		Provider: input.Provider, PlatformHost: input.PlatformHost,
		Owner: input.Owner, Name: input.Name, Number: input.Number,
	})
	if err != nil {
		return nil, err
	}
	return &getStackForPROutput{Body: body.routeResponse()}, nil
}

func (s *Handler) getStackForPRRouteCore(ctx context.Context, input *repoNumberInput) (*getStackForPROutput, error) {
	repo, err := s.lookupRepoByProviderRoute(
		ctx, input.Provider, input.PlatformHost, input.Owner, input.Name,
	)
	if err != nil {
		return nil, providerRouteLookupError(err)
	}
	stack, members, err := s.db.GetStackForPRByRepoID(ctx, repo.ID, input.Number)
	if err != nil {
		return nil, httpapi.Internal("get stack for pr failed")
	}
	if stack == nil {
		return nil, httpapi.NotFound(httpapi.CodeNotFound, "PR is not part of a stack", nil)
	}

	return &getStackForPROutput{
		Body: stackContextForPR(input.Number, stack, members),
	}, nil
}

// mergeQueueStateResponses converts stored queue state into the queued entry
// or the removal a reader shows, whichever applies.
func mergeQueueStateResponses(
	state db.MergeQueueState,
) (*MergeQueueEntryResponse, *MergeQueueRemovalResponse) {
	if state.Queued {
		entry := &MergeQueueEntryResponse{
			Branch:     state.BaseBranch,
			Position:   state.Position,
			State:      strings.ToLower(state.State),
			ObservedAt: formatUTCRFC3339(state.ObservedAt),
		}
		if state.EnqueuedAt != nil {
			entry.EnqueuedAt = formatUTCRFC3339(*state.EnqueuedAt)
		} else {
			entry.EnqueuedAt = formatUTCRFC3339(state.ObservedAt)
		}
		if state.EstimatedTimeToMerge != nil {
			entry.EstimatedTimeToMergeSeconds = new(int64(state.EstimatedTimeToMerge.Seconds()))
		}
		return entry, nil
	}
	if state.RemovalReason != "" && state.RemovedAt != nil {
		removal := &MergeQueueRemovalResponse{
			Branch:    state.BaseBranch,
			RemovedAt: formatUTCRFC3339(*state.RemovedAt),
			Reason:    state.RemovalReason,
		}
		for _, check := range state.RemovalFailedChecks {
			removal.FailedChecks = append(removal.FailedChecks, MergeQueueFailedCheckResponse(check))
		}
		return nil, removal
	}
	return nil, nil
}

// synchronousMergeMutatorFor returns the mutator for a merge that can use the
// provider's synchronous merge endpoint, or nil when it needs the
// asynchronous one. A pending asynchronous operation refuses every later
// asynchronous request for the pull request with 409. The synchronous
// endpoint cannot merge a native stack, takes no bypass choice, and may not
// enforce a merge queue, so a merge uses it only without a bypass, outside
// any stack, when Forge read the base branch without a queue, and when
// both the stored merge state and a fresh read as the merge credential show
// nothing blocking the merge. The fresh read matters because a credential
// allowed to bypass rules merges over them on this endpoint, and a dismissed
// review or an advanced base leaves the head, and so preflight's head
// binding, unchanged. It allows only the statuses the stored state allows:
// BEHIND can mean the branch must be brought up to date first.
// A branch-inferred stack counts too: with the native stack preview off,
// Forge records a GitHub native stack as one.
func (s *Handler) synchronousMergeMutatorFor(
	ctx context.Context, repo db.Repo, mutator platform.MergeMutator,
	mr *db.MergeRequest, bypassRules bool,
) (platform.SynchronousMergeMutator, error) {
	syncMutator, ok := mutator.(platform.SynchronousMergeMutator)
	if !ok || bypassRules {
		return nil, nil
	}
	switch mr.MergeableState {
	case "clean", "unstable", "has_hooks":
	case "blocked":
		if mr.MergeRules != ghclient.MergeRulesClear {
			return nil, nil
		}
	default:
		return nil, nil
	}
	stack, _, err := s.db.GetStackForPRByRepoID(ctx, repo.ID, mr.Number)
	if err != nil {
		return nil, httpapi.Internal("get stack for pull request failed")
	}
	if stack != nil {
		return nil, nil
	}
	queue, err := s.db.GetMergeQueueState(ctx, repo.ID, mr.Number)
	if err != nil {
		return nil, httpapi.Internal("load merge queue state failed")
	}
	if queue == nil || queue.Enabled || queue.BaseBranch != mr.BaseBranch {
		return nil, nil
	}
	status, _ := s.syncer.ReadMergeStateStatus(ctx, mergeRequestRepoRef(repo), mr.Number)
	switch status {
	case "CLEAN", "UNSTABLE", "HAS_HOOKS":
		return syncMutator, nil
	default:
		return nil, nil
	}
}

// mergeQueueMutatorFor returns the provider's merge queue mutator when sync
// last saw mr's base branch with a merge queue, so merging adds it to the
// queue. It returns nil for a direct merge; a direct merge GitHub refuses
// because the branch requires the queue still enqueues.
func (s *Handler) mergeQueueMutatorFor(
	ctx context.Context, repo db.Repo, mr *db.MergeRequest,
) (platform.MergeQueueMutator, error) {
	stack, members, err := s.db.GetStackForPRByRepoID(ctx, repo.ID, mr.Number)
	if err != nil {
		return nil, httpapi.Internal("get stack for pull request failed")
	}
	state, err := s.mergeQueueTarget(ctx, repo, mr, stack, members)
	if err != nil || state == nil {
		return nil, err
	}
	mutator, err := s.syncer.MergeQueueMutator(repoProviderKind(repo), repoProviderHost(repo))
	if err != nil {
		return nil, unsupportedCapabilityProblem(repo, capabilityMergeQueueMutation)
	}
	return mutator, nil
}
