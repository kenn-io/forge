package platform

import (
	"context"
	"io"
	"time"
)

//kit:interfacecheck
type Provider interface {
	Platform() Kind
	Host() string
	Capabilities() Capabilities
}

type RateLimitBucket string

const (
	RateLimitBucketREST    RateLimitBucket = "rest"
	RateLimitBucketGraphQL RateLimitBucket = "graphql"
)

type OperationName string

const (
	OperationApplyReviewSuggestion OperationName = "apply_review_suggestion"
)

// OperationRateLimitReporter lets a provider override the server's default
// operation-to-rate-bucket mapping when an implementation consumes a different
// API budget than the provider-neutral operation normally would.
type OperationRateLimitReporter interface {
	OperationRateLimitBuckets(operation OperationName) ([]RateLimitBucket, bool)
}

type RepositoryReader interface {
	GetRepository(ctx context.Context, ref RepoRef) (Repository, error)
	ListRepositories(
		ctx context.Context,
		owner string,
		opts RepositoryListOptions,
	) ([]Repository, error)
}

type MarkdownImage struct {
	Content     []byte
	ContentType string
	// Mutable marks a source whose bytes can change under the same URL, such
	// as a file read through a branch or tag ref. Callers must cache it
	// briefly instead of treating the URL as content-addressed.
	Mutable bool
}

// MarkdownImageReader fetches provider-hosted images embedded in repository
// Markdown. Providers should accept only their own trusted attachment URLs;
// callers must not be able to turn this into a general-purpose URL fetcher.
type MarkdownImageReader interface {
	GetMarkdownImage(ctx context.Context, ref RepoRef, sourceURL string) (MarkdownImage, error)
}

// MarkdownMedia is an open stream of provider-hosted video. Body stays open
// until the caller closes it or the request context ends.
type MarkdownMedia struct {
	Body        io.ReadCloser
	ContentType string
	// ContentLength is -1 when the upstream did not declare a length.
	ContentLength int64
	ContentRange  string
	Partial       bool
}

// MarkdownMediaReader opens provider-hosted video embedded in repository
// Markdown. Like MarkdownImageReader, providers accept only their own
// trusted attachment URLs. byteRange is forwarded verbatim as the Range
// header when non-empty. The caller must close Body.
type MarkdownMediaReader interface {
	OpenMarkdownMedia(ctx context.Context, ref RepoRef, sourceURL, byteRange string) (MarkdownMedia, error)
}

// MergeRequestEventLoader loads the timeline for one pull request snapshot.
type MergeRequestEventLoader func(context.Context) (events []MergeRequestEvent, requestedReviewers []string, err error)

type MergeRequestReader interface {
	ListOpenMergeRequests(ctx context.Context, ref RepoRef) ([]MergeRequest, error)
	GetMergeRequest(ctx context.Context, ref RepoRef, number int) (MergeRequest, error)
	ListMergeRequestEvents(
		ctx context.Context,
		ref RepoRef,
		number int,
	) ([]MergeRequestEvent, error)
}

// MergeRequestReviewerEventReader is for providers whose MergeRequest leaves
// requested reviewers unknown but whose events read reveals them.
type MergeRequestReviewerEventReader interface {
	ListMergeRequestEventsWithReviewers(
		ctx context.Context,
		ref RepoRef,
		number int,
	) (events []MergeRequestEvent, requestedReviewers []string, err error)
}

type MergeRequestViewerResolver interface {
	ViewerAuthoredMergeRequest(ctx context.Context, mr MergeRequest) (bool, error)
	// MergeRequestAuthoredBy compares the author with a viewer returned by AuthenticatedUser.
	MergeRequestAuthoredBy(mr MergeRequest, viewer string) bool
}

// AuthenticatedUserResolver returns the username attached to the provider
// credential used for a repository. The repository matters for providers
// whose credential routing can vary by owner or repository.
type AuthenticatedUserResolver interface {
	AuthenticatedUser(ctx context.Context, ref RepoRef) (string, error)
}

// AuthenticatedUserCacheKeyResolver identifies the effective credential used
// for a repository without exposing credential material. Repositories with the
// same non-empty key share one authenticated-user lookup for the process.
type AuthenticatedUserCacheKeyResolver interface {
	AuthenticatedUserCacheKey(ref RepoRef) string
}

type IssueReader interface {
	ListOpenIssues(ctx context.Context, ref RepoRef) ([]Issue, error)
	GetIssue(ctx context.Context, ref RepoRef, number int) (Issue, error)
	ListIssueEvents(ctx context.Context, ref RepoRef, number int) ([]IssueEvent, error)
}

// IssuePageReader is the archive inventory surface for issues.
type IssuePageReader interface {
	ListIssuesPage(context.Context, RepoRef, ItemPageQuery) (Page[Issue], error)
}

// MergeRequestPageReader is the archive inventory surface for merge requests.
type MergeRequestPageReader interface {
	ListMergeRequestsPage(context.Context, RepoRef, ItemPageQuery) (Page[MergeRequest], error)
}

type LabelCatalog struct {
	Labels      []Label
	NotModified bool
}

type LabelReader interface {
	ListLabels(ctx context.Context, ref RepoRef) (LabelCatalog, error)
}

// ReleaseReader returns published releases, newest first. Prereleases count as
// published; drafts and scheduled releases do not. Implementations may return a
// bounded subset, but an empty result means there are no published releases.
type ReleaseReader interface {
	ListReleases(ctx context.Context, ref RepoRef) ([]Release, error)
}

// TagReader implementations may return a bounded subset of the newest tags.
type TagReader interface {
	ListTags(ctx context.Context, ref RepoRef) ([]Tag, error)
}

type CIReader interface {
	ListCIChecks(ctx context.Context, ref RepoRef, sha string) ([]CICheck, error)
}

// MergeRequestCIReader reads the CI of one merge request at headSHA, for
// providers whose commit lookup can return CI that belongs to another ref. It
// reports no checks when it cannot tie the merge request's CI to headSHA, and
// uses the commit lookup when the provider names no CI for the merge request.
type MergeRequestCIReader interface {
	ListMergeRequestCIChecks(ctx context.Context, ref RepoRef, number int, headSHA string) ([]CICheck, error)
}

type WorkflowCatalogReader interface {
	ListManualWorkflows(context.Context, RepoRef) ([]WorkflowDefinition, error)
	ListWorkflowEnvironments(context.Context, RepoRef) ([]WorkflowEnvironment, error)
}

type WorkflowRunReader interface {
	GetWorkflowRun(context.Context, RepoRef, string) (WorkflowRun, error)
	ListWorkflowRuns(context.Context, RepoRef, WorkflowRunQuery) (Page[WorkflowRun], error)
	ListWorkflowRunJobs(context.Context, RepoRef, string) ([]WorkflowRunJob, error)
}

type WorkflowDispatcher interface {
	DispatchWorkflow(context.Context, RepoRef, WorkflowDispatchRequest) (WorkflowDispatchResult, error)
}

type CommentReactor interface {
	ReactToComment(ctx context.Context, ref RepoRef, commentID int64, content string) error
}

// WriteLoginChecker reports why the user cannot write to a provider whose
// writes use another login than its reads. ErrMissingToken means that the user
// has to log in, and its Err may say how.
type WriteLoginChecker interface {
	CheckWriteLogin(ctx context.Context) error
}

type CommentMutator interface {
	CreateMergeRequestComment(
		ctx context.Context,
		ref RepoRef,
		number int,
		body string,
	) (MergeRequestEvent, error)
	EditMergeRequestComment(
		ctx context.Context,
		ref RepoRef,
		number int,
		commentID int64,
		body string,
	) (MergeRequestEvent, error)
	DeleteMergeRequestComment(ctx context.Context, ref RepoRef, number int, commentID int64) error
	CreateIssueComment(ctx context.Context, ref RepoRef, number int, body string) (IssueEvent, error)
	EditIssueComment(ctx context.Context, ref RepoRef, number int, commentID int64, body string) (IssueEvent, error)
	DeleteIssueComment(ctx context.Context, ref RepoRef, number int, commentID int64) error
}

type StateMutator interface {
	SetMergeRequestState(ctx context.Context, ref RepoRef, number int, state string) (MergeRequest, error)
	SetIssueState(ctx context.Context, ref RepoRef, number int, state string) (Issue, error)
}

type MergeMutator interface {
	// MergeMergeRequest merges the MR. expectedHeadSHA is the head commit
	// the caller reviewed; providers that support head binding must reject
	// the merge when the MR head has moved past it. An empty value skips
	// the check. Providers whose API cannot bind the merge to a head
	// commit treat it as advisory. bypassRules is the user's explicit
	// consent to merge over rules the merging credential may bypass;
	// providers whose merges never bypass rules ignore it.
	MergeMergeRequest(
		ctx context.Context,
		ref RepoRef,
		number int,
		commitTitle string,
		commitMessage string,
		method string,
		expectedHeadSHA string,
		bypassRules bool,
	) (MergeResult, error)
}

// SynchronousMergeMutator merges through a provider's synchronous merge
// endpoint. That endpoint takes no bypass choice, so a credential allowed to
// bypass rules merges over them without asking, and it merges neither stacks
// nor through a merge queue. Callers use it only when their latest reads show
// nothing blocking the merge and no merge queue on the target branch.
type SynchronousMergeMutator interface {
	MergeMergeRequestSync(
		ctx context.Context,
		ref RepoRef,
		number int,
		commitTitle string,
		commitMessage string,
		method string,
		expectedHeadSHA string,
	) (MergeResult, error)
}

// MergeQueueMutator adds a merge request to the provider's merge queue for
// its target branch. The queue merges it with the queue's configured method
// once the queue's own checks pass, so no commit title, message, or method
// applies. expectedHeadSHA binds the request like MergeMergeRequest. A
// successful result reports Queued unless the provider merged it outright.
type MergeQueueMutator interface {
	EnqueueMergeRequest(
		ctx context.Context,
		ref RepoRef,
		number int,
		expectedHeadSHA string,
	) (MergeResult, error)
	// DequeueMergeRequest removes the merge request from the merge queue. A
	// merge request that is not queued is a refusal (ErrCodeConflict).
	DequeueMergeRequest(ctx context.Context, ref RepoRef, number int) error
}

// AutoMergeState is what the provider reports about auto-merge for one
// merge request.
type AutoMergeState struct {
	// RepositoryAllows reports that the repository lets auto-merge be
	// enabled.
	RepositoryAllows bool
	// MergeableNow reports that the provider would merge the merge request
	// at once, so it refuses auto-merge for it.
	MergeableNow bool
	// Enabled reports that auto-merge is on for the merge request.
	Enabled bool
	// EnabledBy is the login of the user who enabled auto-merge, when reported.
	EnabledBy string
}

// AutoMergeMutator asks the provider to merge a merge request itself once its
// requirements pass. The provider keeps the request across Forge restarts and
// reports it on the merge request as AutoMergeEnabled.
type AutoMergeMutator interface {
	AutoMergeState(ctx context.Context, ref RepoRef, number int) (AutoMergeState, error)
	// EnableAutoMerge turns auto-merge on and returns the login that enabled it
	// when the provider reports one. expectedHeadSHA binds the request like
	// MergeMergeRequest.
	EnableAutoMerge(
		ctx context.Context,
		ref RepoRef,
		number int,
		commitTitle string,
		commitMessage string,
		method string,
		expectedHeadSHA string,
	) (string, error)
	DisableAutoMerge(ctx context.Context, ref RepoRef, number int) error
}

type WorkflowApprovalMutator interface {
	ApproveWorkflow(ctx context.Context, ref RepoRef, runID string) error
}

// BranchUpdateMutator queues a merge of the base branch into the pinned head.
// Success acknowledges acceptance; callers observe completion through normal reads.
type BranchUpdateMutator interface {
	UpdateBranch(ctx context.Context, ref RepoRef, number int, expectedHeadSHA string) error
}

type ReadyForReviewMutator interface {
	MarkReadyForReview(ctx context.Context, ref RepoRef, number int) (MergeRequest, error)
}

type DraftMutator interface {
	ConvertMergeRequestToDraft(ctx context.Context, ref RepoRef, number int) (time.Time, error)
}

type IssueMutator interface {
	CreateIssue(ctx context.Context, ref RepoRef, title string, body string) (Issue, error)
}

type LabelMutator interface {
	SetMergeRequestLabels(ctx context.Context, ref RepoRef, number int, names []string) ([]Label, error)
	SetIssueLabels(ctx context.Context, ref RepoRef, number int, names []string) ([]Label, error)
}

// AssigneeMutator replaces the full assignee username set on a merge
// request or issue and returns the provider-normalized assignee list.
type AssigneeMutator interface {
	SetMergeRequestAssignees(ctx context.Context, ref RepoRef, number int, usernames []string) ([]string, error)
	SetIssueAssignees(ctx context.Context, ref RepoRef, number int, usernames []string) ([]string, error)
}

// ReviewerMutator requests reviews from users on a merge request and
// removes pending review requests. Both calls return the full updated
// requested-reviewer identity list after the mutation. Requesting an
// empty identity list is a read: it mutates nothing and returns the
// provider's current requested-reviewer set, so callers can diff a
// desired set against live provider state instead of cached state.
// Identities are individual user logins, except providers implementing
// ReviewerDirectory, whose identities are stable account IDs.
// Implementations must exclude team or group reviewer identities so a
// caller-computed removal diff never targets an unsupported identity.
type ReviewerMutator interface {
	RequestMergeRequestReviewers(ctx context.Context, ref RepoRef, number int, usernames []string) ([]string, error)
	RemoveMergeRequestReviewers(ctx context.Context, ref RepoRef, number int, usernames []string) ([]string, error)
}

// ReviewerAccount separates the provider's action identity from its display label.
type ReviewerAccount struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Nickname    string `json:"nickname"`
	AvatarURL   string `json:"avatar_url"`
}

// ReviewerAccounts retains current account labels when candidate discovery fails.
type ReviewerAccounts struct {
	Accounts       []ReviewerAccount `json:"accounts"`
	CandidateError string            `json:"candidate_error"`
}

// ReviewerDirectory supplies selectable accounts and current reviewers for
// providers whose reviewer identities are not human-readable logins.
type ReviewerDirectory interface {
	ListReviewerAccounts(ctx context.Context, ref RepoRef, number int) (ReviewerAccounts, error)
}

type ReviewMutator interface {
	// ApproveMergeRequest approves the MR. expectedHeadSHA is the caller's
	// target provider head for the approval; providers that support head
	// binding must reject the approval when the MR head has moved past it.
	// An empty value skips the check. Providers whose API cannot bind the
	// approval to a head commit treat it as advisory.
	ApproveMergeRequest(
		ctx context.Context,
		ref RepoRef,
		number int,
		body string,
		expectedHeadSHA string,
	) (MergeRequestEvent, error)
}

type RequestChangesMutator interface {
	// RequestChanges submits a blocking review pinned to expectedHeadSHA
	// with the same head-binding semantics as
	// ReviewMutator.ApproveMergeRequest: the pin is forwarded to the
	// provider, which attaches the review to that commit or rejects a
	// stale head where it can natively. Implementations must not layer
	// extra client-side head verification or post-submit revocation on
	// top — request changes and approve share one submission contract.
	RequestChanges(
		ctx context.Context,
		ref RepoRef,
		number int,
		body string,
		expectedHeadSHA string,
	) error
}

type ThreadReplier interface {
	ReplyToThread(
		ctx context.Context,
		ref RepoRef,
		number int,
		threadID string,
		body string,
	) (MergeRequestEvent, error)
}

type ThreadResolver interface {
	ResolveThread(
		ctx context.Context,
		ref RepoRef,
		number int,
		threadID string,
		resolved bool,
	) error
}

type DiffReviewDraftMutator interface {
	PublishDiffReviewDraft(
		ctx context.Context,
		ref RepoRef,
		number int,
		input PublishDiffReviewDraftInput,
	) (*PublishedDiffReview, error)
}

type ReviewSuggestionApplier interface {
	ApplyReviewSuggestions(
		ctx context.Context,
		ref RepoRef,
		number int,
		input ApplyReviewSuggestionsInput,
	) (*AppliedReviewSuggestions, error)
}

type DiffReviewThreadResolver interface {
	ResolveDiffReviewThread(ctx context.Context, ref RepoRef, number int, providerThreadID string) error
	UnresolveDiffReviewThread(ctx context.Context, ref RepoRef, number int, providerThreadID string) error
}

type MergeRequestReviewThreadReader interface {
	ListMergeRequestReviewThreads(
		ctx context.Context,
		ref RepoRef,
		number int,
	) ([]MergeRequestReviewThread, error)
}

type MergeRequestContentMutator interface {
	EditMergeRequestContent(
		ctx context.Context,
		ref RepoRef,
		number int,
		title *string,
		body *string,
		// expectedBody is the description body was edited from. A provider whose
		// write carries a version it reads first returns stale_state when the
		// description it read differs, along with the merge request it read.
		expectedBody *string,
	) (MergeRequest, error)
}

type IssueContentMutator interface {
	EditIssueContent(
		ctx context.Context,
		ref RepoRef,
		number int,
		title *string,
		body *string,
	) (Issue, error)
}

// NotificationReader lists the authenticated user's notification
// threads for a host. The second return reports whether more pages
// remain.
type NotificationReader interface {
	ListNotifications(
		ctx context.Context,
		opts NotificationListOptions,
	) ([]NotificationThread, bool, error)
}

// NotificationMutator acknowledges notification threads upstream
// (mark-as-read propagation from the local inbox).
type NotificationMutator interface {
	MarkNotificationThreadRead(ctx context.Context, threadID string) error
}

// SecurityScannerReader exposes one or more provider-native security scanners
// (for example GitHub Dependabot alerts or code scanning). Each scanner has a
// stable ID and kind so findings from distinct sources stay distinguishable.
type SecurityScannerReader interface {
	SecurityScanners() []SecurityScannerDescriptor
	ListOpenSecurityAlerts(
		ctx context.Context,
		ref RepoRef,
		scannerID string,
	) ([]SecurityAlert, error)
}
