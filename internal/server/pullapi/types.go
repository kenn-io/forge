package pullapi

import (
	"time"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
)

type worktreeLinkResponse struct {
	HostKey        string `json:"host_key,omitempty"`
	WorktreeKey    string `json:"worktree_key"`
	WorktreePath   string `json:"worktree_path,omitempty"`
	WorktreeBranch string `json:"worktree_branch,omitempty"`
}

type MergeRequestResponse struct {
	db.MergeRequest
	Repo                    httpapi.RepoRefResponse    `json:"repo"`
	RepoOwner               string                     `json:"repo_owner"`
	RepoName                string                     `json:"repo_name"`
	PlatformHost            string                     `json:"platform_host"`
	HeadRepoKind            HeadRepoKind               `json:"head_repo_kind" enum:"same_repo,fork,unknown"`
	WorktreeLinks           []worktreeLinkResponse     `json:"worktree_links"`
	Workspace               *workspaceapi.WorkspaceRef `json:"workspace,omitempty"`
	LastWorkspaceActivityAt string                     `json:"last_workspace_activity_at,omitempty" format:"date-time"`
	DetailLoaded            bool                       `json:"detail_loaded"`
	DetailFetchedAt         string                     `json:"detail_fetched_at,omitempty"`
	// LineKinds is present once Forge has counted the pull request's current
	// diff from its local clone.
	LineKinds *gitclone.LineKinds `json:"line_kinds,omitempty" doc:"Changed lines of the current diff by kind of file. Omitted until Forge has counted that diff from its local clone."`
	// RoborevVerdict summarizes the newest roborev PR comment that reviews the
	// current head, so list rows can filter on it.
	RoborevVerdict string `json:"roborev_verdict,omitempty" enum:"findings,clean" doc:"Verdict of the newest roborev comment that reviews the current head: findings or clean. Omitted when no comment reviews the current head (no review yet, the head's review still pending or running, or a review of a commit sync has not stored as the head) and when that review has no verdict line (failed, skipped, or unstructured)."`
	// Stack is present only when the pull request belongs to a stack with more
	// than one visible member, so list rows can show a stack indicator without
	// loading the full stack context.
	Stack *StackPlacementResponse `json:"stack,omitempty"`
	// MergeQueue is present only while the open pull request is queued in
	// its provider merge queue.
	MergeQueue *MergeQueueEntryResponse `json:"merge_queue,omitempty"`
	// MergeQueueRemoval is present while the open pull request is out of the
	// merge queue because the queue removed it without merging.
	MergeQueueRemoval *MergeQueueRemovalResponse `json:"merge_queue_removal,omitempty"`
	// DeferredMergePending reports whether this server's "merge after CI"
	// worker, or the provider's own auto-merge, is waiting on the open pull
	// request, as on the detail response. Omitted while nothing waits.
	DeferredMergePending bool `json:"deferred_merge_pending,omitempty"`
	// AutoMergeEnabled reports that the provider's own auto-merge is enabled
	// on this open pull request, as distinct from Forge's CI-wait worker.
	AutoMergeEnabled bool `json:"auto_merge_enabled,omitempty"`
	// AutoMergeEnabledBy is the login of the user who enabled provider
	// auto-merge on this open pull request, when known.
	AutoMergeEnabledBy string `json:"auto_merge_enabled_by,omitempty"`
	// WorkflowApproval is the synced workflow-approval snapshot for the
	// current head, omitted while it is unchecked, so list rows can offer
	// approving pending workflow runs.
	WorkflowApproval workflowApprovalResponse `json:"workflow_approval,omitzero"`
	SearchScore      *float32                 `json:"search_score,omitempty" doc:"Similarity to q when semantic is set; compare only within one response."`
	// WorkspaceRecencyAt is the workspace activity this server's list ordered
	// the row by, or zero when it counted none. It never leaves this server.
	WorkspaceRecencyAt time.Time `json:"-"`
}

// MergeQueueRemovalResponse records why the merge queue removed a pull
// request without merging it.
type MergeQueueRemovalResponse struct {
	Branch       string                          `json:"branch" doc:"Base branch whose merge queue removed the pull request, as sync observed it"`
	RemovedAt    string                          `json:"removed_at" format:"date-time"`
	Reason       string                          `json:"reason" doc:"Provider removal reason, such as a failed required check"`
	FailedChecks []MergeQueueFailedCheckResponse `json:"failed_checks,omitempty" doc:"Checks that failed on the merge group commit the queue tested"`
}

// MergeQueueFailedCheckResponse is a check that failed on the merge group
// commit before the queue removed the pull request.
type MergeQueueFailedCheckResponse struct {
	Name string `json:"name"`
	URL  string `json:"url,omitempty" doc:"Provider page for the failed check run or status"`
}

// MergeQueueTargetResponse describes the merge queue that merging this pull
// request goes through.
type MergeQueueTargetResponse struct {
	Branch      string `json:"branch"`
	MergeMethod string `json:"merge_method" doc:"Merge method the queue uses: merge, squash, or rebase"`
}

// MergeQueueEntryResponse is a pull request's place in its provider merge
// queue, as last observed by sync.
type MergeQueueEntryResponse struct {
	Branch                      string `json:"branch" doc:"Base branch whose merge queue holds the pull request, as sync observed it"`
	Position                    int    `json:"position" doc:"1-based position in the merge queue; 0 until sync observes the position of a pull request Forge just enqueued"`
	State                       string `json:"state" doc:"Provider queue entry state, lowercased: queued, awaiting_checks, mergeable, unmergeable, or locked"`
	EnqueuedAt                  string `json:"enqueued_at" format:"date-time"`
	EstimatedTimeToMergeSeconds *int64 `json:"estimated_time_to_merge_seconds,omitempty" doc:"Provider estimate of seconds until merge, when known"`
	ObservedAt                  string `json:"observed_at" format:"date-time" doc:"When sync last read this entry from the provider"`
}

// StackPlacementResponse is a pull request's position within its stack.
type StackPlacementResponse struct {
	StackID  int64 `json:"stack_id" doc:"Stable local stack identity"`
	Position int   `json:"position" doc:"1-based position of this pull request in its stack"`
	Size     int   `json:"size" doc:"Number of visible pull requests in the stack"`
}

type mergeRequestEventResponse struct {
	ID                 int64
	MergeRequestID     int64
	PlatformID         *int64
	PlatformExternalID string
	EventType          string
	Author             string
	AuthorDisplayName  string `json:"AuthorDisplayName,omitempty"`
	Summary            string
	Body               string
	MetadataJSON       string
	CreatedAt          time.Time
	DedupeKey          string
	DirectURL          string
	ThreadID           *string
	Resolvable         bool
	Resolved           bool
	DiffThread         *diffReviewThreadResponse `json:"diff_thread,omitempty"`
}

type workflowApprovalResponse struct {
	Checked  bool `json:"checked"`
	Required bool `json:"required"`
	Count    int  `json:"count"`
}

type HeadRepoKind string

const (
	HeadRepoKindSameRepo HeadRepoKind = "same_repo"
	HeadRepoKindFork     HeadRepoKind = "fork"
	HeadRepoKindUnknown  HeadRepoKind = "unknown"
)

type MergeRequestDetailResponse struct {
	MergeRequest     *db.MergeRequest            `json:"merge_request"`
	Events           []mergeRequestEventResponse `json:"events"`
	Repo             httpapi.RepoRefResponse     `json:"repo"`
	RepoOwner        string                      `json:"repo_owner"`
	RepoName         string                      `json:"repo_name"`
	PlatformHost     string                      `json:"platform_host"`
	PlatformHeadSHA  string                      `json:"platform_head_sha"`
	HeadRepoKind     HeadRepoKind                `json:"head_repo_kind" enum:"same_repo,fork,unknown"`
	PlatformBaseSHA  string                      `json:"platform_base_sha"`
	ReviewedHeadSHA  string                      `json:"reviewed_head_sha"`
	DiffHeadSHA      string                      `json:"diff_head_sha"`
	MergeBaseSHA     string                      `json:"merge_base_sha"`
	WorktreeLinks    []worktreeLinkResponse      `json:"worktree_links"`
	WorkflowApproval workflowApprovalResponse    `json:"workflow_approval"`
	Warnings         []string                    `json:"warnings,omitempty"`
	DetailLoaded     bool                        `json:"detail_loaded"`
	// DeferredMergePending reports whether a background "merge after CI"
	// worker in this server process, or the provider's own auto-merge, is
	// waiting on this pull request, so the UI can show the queued state
	// instead of a merge action.
	DeferredMergePending bool                     `json:"deferred_merge_pending"`
	DeferredMergeFailure *db.DeferredMergeFailure `json:"deferred_merge_failure,omitempty"`
	// AutoMergeEnabled reports that the provider's own auto-merge (such as
	// GitHub auto-merge) is enabled on this open pull request, as distinct from
	// Forge's in-process CI-wait worker.
	AutoMergeEnabled bool `json:"auto_merge_enabled,omitempty"`
	// AutoMergeEnabledBy is the login of the user who enabled provider
	// auto-merge on this open pull request, when known.
	AutoMergeEnabledBy string                     `json:"auto_merge_enabled_by,omitempty"`
	DetailFetchedAt    string                     `json:"detail_fetched_at,omitempty"`
	Workspace          *workspaceapi.WorkspaceRef `json:"workspace,omitempty"`
	Stack              *stackContextResponse      `json:"stack,omitempty"`
	// MergeQueue is present only while the open pull request is queued in
	// its provider merge queue.
	MergeQueue *MergeQueueEntryResponse `json:"merge_queue,omitempty"`
	// MergeQueueRemoval is present while the open pull request is out of the
	// merge queue because the queue removed it without merging.
	MergeQueueRemoval *MergeQueueRemovalResponse `json:"merge_queue_removal,omitempty"`
	// MergeQueueTarget is present when merging adds the pull request to its
	// base branch's merge queue instead of merging it directly.
	MergeQueueTarget *MergeQueueTargetResponse `json:"merge_queue_target,omitempty"`
	// Checks is the merge request's CI checks decoded from its cached
	// ci_checks_json. Omitted when the merge request has no cached checks.
	Checks []db.CICheck `json:"checks,omitempty"`
	// DisallowedMergeMethods lists merge methods ("merge", "squash", "rebase")
	// forbidden by rules on the pull request's base branch, when known.
	DisallowedMergeMethods []string `json:"disallowed_merge_methods,omitempty"`
}

type (
	diffResponse  = httpapi.DiffResponse
	filesResponse = httpapi.FilesResponse
)

type diffReviewLineRange struct {
	Path        string `json:"path"`
	OldPath     string `json:"old_path,omitempty"`
	Side        string `json:"side"`
	StartSide   string `json:"start_side,omitempty"`
	StartLine   *int   `json:"start_line,omitempty"`
	Line        int    `json:"line"`
	OldLine     *int   `json:"old_line,omitempty"`
	NewLine     *int   `json:"new_line,omitempty"`
	LineType    string `json:"line_type"`
	DiffHeadSHA string `json:"diff_head_sha,omitempty"`
	CommitSHA   string `json:"commit_sha,omitempty"`
}

type diffReviewDraftComment struct {
	ID          string `json:"id"`
	Body        string `json:"body"`
	Path        string `json:"path"`
	OldPath     string `json:"old_path,omitempty"`
	Side        string `json:"side"`
	StartSide   string `json:"start_side,omitempty"`
	StartLine   *int   `json:"start_line,omitempty"`
	Line        int    `json:"line"`
	OldLine     *int   `json:"old_line,omitempty"`
	NewLine     *int   `json:"new_line,omitempty"`
	LineType    string `json:"line_type"`
	DiffHeadSHA string `json:"diff_head_sha,omitempty"`
	CommitSHA   string `json:"commit_sha,omitempty"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

type diffReviewDraftResponse struct {
	DraftID               string                   `json:"draft_id,omitempty"`
	Comments              []diffReviewDraftComment `json:"comments"`
	SupportedActions      []string                 `json:"supported_actions"`
	NativeMultilineRanges bool                     `json:"native_multiline_ranges"`
}

type diffReviewThreadResponse struct {
	ID                string `json:"id"`
	ProviderCommentID string `json:"provider_comment_id,omitempty"`
	Path              string `json:"path"`
	OldPath           string `json:"old_path,omitempty"`
	Side              string `json:"side"`
	StartSide         string `json:"start_side,omitempty"`
	StartLine         *int   `json:"start_line,omitempty"`
	Line              int    `json:"line"`
	OldLine           *int   `json:"old_line,omitempty"`
	NewLine           *int   `json:"new_line,omitempty"`
	LineType          string `json:"line_type"`
	DiffHeadSHA       string `json:"diff_head_sha,omitempty"`
	CommitSHA         string `json:"commit_sha,omitempty"`
	Body              string `json:"body"`
	MetadataJSON      string `json:"metadata_json,omitempty"`
	AuthorLogin       string `json:"author_login,omitempty"`
	Resolved          bool   `json:"resolved"`
	CanResolve        bool   `json:"can_resolve"`
	CreatedAt         string `json:"created_at"`
	UpdatedAt         string `json:"updated_at"`
}

type filePreviewResponse = httpapi.FilePreviewResponse

type mrImportMetadataResponse struct {
	Number           int    `json:"number"`
	HeadBranch       string `json:"head_branch"`
	PlatformHeadSHA  string `json:"platform_head_sha"`
	HeadRepoCloneURL string `json:"head_repo_clone_url"`
	State            string `json:"state"`
	IsDraft          bool   `json:"is_draft"`
	Title            string `json:"title"`
}

type (
	commitResponse  = httpapi.CommitResponse
	commitsResponse = httpapi.CommitsResponse
)

type stackMemberResponse struct {
	Number         int    `json:"number"`
	Title          string `json:"title"`
	State          string `json:"state"`
	CIStatus       string `json:"ci_status"`
	ReviewDecision string `json:"review_decision"`
	MergeableState string `json:"mergeable_state"`
	Position       int    `json:"position"`
	IsDraft        bool   `json:"is_draft"`
	BaseBranch     string `json:"base_branch"`
	BlockedBy      *int   `json:"blocked_by"`
	// ReviewedHeadSHA is the head a merge of this member pins, empty while
	// its diff is unsynced or stale, as the detail's reviewed_head_sha is.
	ReviewedHeadSHA string `json:"reviewed_head_sha" doc:"Head commit a merge of this member pins: its synced diff head, or empty while the diff is missing or stale"`
}

type stackResponse struct {
	ID        int64                   `json:"id"`
	Name      string                  `json:"name"`
	Repo      httpapi.RepoRefResponse `json:"repo"`
	RepoOwner string                  `json:"repo_owner"`
	RepoName  string                  `json:"repo_name"`
	Health    string                  `json:"health"`
	Members   []stackMemberResponse   `json:"members"`
}

type stackContextResponse struct {
	StackID   int64  `json:"stack_id"`
	StackName string `json:"stack_name"`
	Position  int    `json:"position"`
	Size      int    `json:"size"`
	Health    string `json:"health"`
	Native    bool   `json:"native" doc:"Membership comes from the provider's native stack feature; merging a member also merges every unmerged member below it"`
	// MidStackBlocker is the one rule both the merge route and the client
	// apply when mid-stack merges are disabled.
	MidStackBlocker int                   `json:"mid_stack_blocker,omitzero" doc:"Number of the lowest unmerged member below this pull request that merging it alone would leave behind; absent when nothing is left behind, including in native stacks, where the provider merges those members together"`
	Members         []stackMemberResponse `json:"members"`
}
