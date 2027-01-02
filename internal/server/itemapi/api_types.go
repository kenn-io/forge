package itemapi

import (
	"time"
	"uuid"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/pullapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/platform"
)

// RepoCatalogResponse contains stored repository data without provider lookups.
// Keep it exported: Huma skips unexported fields, including embedded structs.
type RepoCatalogResponse struct {
	ID             int64
	Platform       string
	PlatformHost   string
	PlatformRepoID int64
	// BitbucketRepositoryUUID is a Bitbucket Cloud repository's key, set in
	// place of PlatformRepoID; both are filled only from db.Repo.Key.Wire.
	BitbucketRepositoryUUID uuid.UUID `json:"BitbucketRepositoryUUID,omitzero"`
	Owner                   string
	Name                    string
	// Private is absent until the provider reports the repository's privacy.
	Private             *bool `json:"Private,omitempty"`
	LastSyncStartedAt   *time.Time
	LastSyncCompletedAt *time.Time
	LastSyncError       string
	AllowSquashMerge    bool
	AllowMergeCommit    bool
	AllowRebaseMerge    bool
	FastForwardMerge    bool `json:"FastForwardMerge,omitempty"`
	ViewerCanMerge      bool
	CreatedAt           time.Time
}

// RepoListItemResponse is one row of the repository list, with the stored open
// pull request count the repository filter shows beside each repository.
type RepoListItemResponse struct {
	RepoCatalogResponse
	// Archived marks a repository its provider reports archived. Live sync
	// skips it, so LastSyncCompletedAt stops moving; archive collection keeps
	// its history current.
	Archived    bool `json:"Archived,omitempty"`
	OpenPRCount int
}

type RepoResponse struct {
	RepoCatalogResponse
	Capabilities httpapi.ProviderCapabilitiesResponse `json:"capabilities"`
	Operations   httpapi.RepoOperations               `json:"operations"`
}

type RepoSummaryAuthorResponse struct {
	Login     string `json:"login"`
	ItemCount int    `json:"item_count"`
}

type RepoSummaryIssueResponse struct {
	Number         int    `json:"number"`
	Title          string `json:"title"`
	Author         string `json:"author"`
	State          string `json:"state"`
	URL            string `json:"url"`
	LastActivityAt string `json:"last_activity_at"`
}

type RepoSummaryReleaseResponse struct {
	TagName         string `json:"tag_name"`
	Name            string `json:"name"`
	URL             string `json:"url"`
	TargetCommitish string `json:"target_commitish"`
	Prerelease      bool   `json:"prerelease"`
	PublishedAt     string `json:"published_at,omitempty"`
}

type RepoSummaryCommitPointResponse struct {
	SHA         string `json:"sha"`
	Message     string `json:"message"`
	CommittedAt string `json:"committed_at"`
}

type RoborevConfiguredRepositoryResponse struct {
	Provider     string `json:"provider"`
	PlatformHost string `json:"platform_host"`
	RepoPath     string `json:"repo_path"`
	Owner        string `json:"owner"`
	Name         string `json:"name"`
}

type RoborevConfiguredRepositoriesResponse struct {
	Repositories []RoborevConfiguredRepositoryResponse `json:"repositories"`
	Complete     bool                                  `json:"complete"`
}

type RepoSecurityScannerStatusResponse struct {
	ScannerID       string `json:"scanner_id"`
	ScannerName     string `json:"scanner_name"`
	Kind            string `json:"kind"`
	Source          string `json:"source"`
	Status          string `json:"status"`
	StatusReason    string `json:"status_reason,omitempty"`
	OpenCount       int    `json:"open_count"`
	LastSyncedAt    string `json:"last_synced_at,omitempty"`
	LastAttemptedAt string `json:"last_attempted_at,omitempty"`
}

type RepoSecuritySummaryResponse struct {
	Status            string                              `json:"status"`
	StatusReason      string                              `json:"status_reason,omitempty"`
	Stale             bool                                `json:"stale"`
	Partial           bool                                `json:"partial"`
	OpenCount         int                                 `json:"open_count"`
	CriticalCount     int                                 `json:"critical_count"`
	HighCount         int                                 `json:"high_count"`
	MediumCount       int                                 `json:"medium_count"`
	LowCount          int                                 `json:"low_count"`
	UnknownCount      int                                 `json:"unknown_count"`
	HighestSeverity   string                              `json:"highest_severity,omitempty"`
	DistinctCVECount  int                                 `json:"distinct_cve_count"`
	FixAvailableCount int                                 `json:"fix_available_count"`
	LastSyncedAt      string                              `json:"last_synced_at,omitempty"`
	Scanners          []RepoSecurityScannerStatusResponse `json:"scanners"`
}

type RepoSummaryResponse struct {
	Repo                 httpapi.RepoRefResponse          `json:"repo"`
	PlatformHost         string                           `json:"platform_host"`
	WebURL               string                           `json:"web_url,omitempty"`
	DefaultPlatformHost  string                           `json:"default_platform_host"`
	Owner                string                           `json:"owner"`
	Name                 string                           `json:"name"`
	LastSyncStartedAt    string                           `json:"last_sync_started_at,omitempty"`
	LastSyncCompletedAt  string                           `json:"last_sync_completed_at,omitempty"`
	LastSyncError        string                           `json:"last_sync_error,omitempty"`
	CachedPRCount        int                              `json:"cached_pr_count"`
	OpenPRCount          int                              `json:"open_pr_count"`
	DraftPRCount         int                              `json:"draft_pr_count"`
	CachedIssueCount     int                              `json:"cached_issue_count"`
	OpenIssueCount       int                              `json:"open_issue_count"`
	MostRecentActivityAt string                           `json:"most_recent_activity_at,omitempty"`
	LatestRelease        *RepoSummaryReleaseResponse      `json:"latest_release,omitempty"`
	Releases             []RepoSummaryReleaseResponse     `json:"releases"`
	CommitsSinceRelease  *int                             `json:"commits_since_release,omitempty"`
	CommitTimeline       []RepoSummaryCommitPointResponse `json:"commit_timeline"`
	TimelineUpdatedAt    string                           `json:"timeline_updated_at,omitempty"`
	ActiveAuthors        []RepoSummaryAuthorResponse      `json:"active_authors"`
	RecentIssues         []RepoSummaryIssueResponse       `json:"recent_issues"`
	Security             *RepoSecuritySummaryResponse     `json:"security,omitempty"`
	Operations           httpapi.RepoOperations           `json:"operations"`
}

type CommentAutocompleteResponse struct {
	Users      []string                          `json:"users,omitempty"`
	References []db.CommentAutocompleteReference `json:"references,omitempty"`
}

type NotificationResponse struct {
	ID                      int64  `json:"id"`
	PlatformHost            string `json:"platform_host"`
	Provider                string `json:"provider"`
	RepoPath                string `json:"repo_path"`
	PlatformThreadID        string `json:"platform_thread_id"`
	RepoOwner               string `json:"repo_owner"`
	RepoName                string `json:"repo_name"`
	SubjectType             string `json:"subject_type"`
	SubjectTitle            string `json:"subject_title"`
	SubjectURL              string `json:"subject_url"`
	SubjectLatestCommentURL string `json:"subject_latest_comment_url"`
	WebURL                  string `json:"web_url"`
	ItemNumber              *int   `json:"item_number,omitempty"`
	ItemType                string `json:"item_type"`
	ItemAuthor              string `json:"item_author"`
	Reason                  string `json:"reason"`
	Unread                  bool   `json:"unread"`
	Participating           bool   `json:"participating"`
	GitHubUpdatedAt         string `json:"github_updated_at"`
	GitHubLastReadAt        string `json:"github_last_read_at,omitempty"`
	DoneAt                  string `json:"done_at,omitempty"`
	DoneReason              string `json:"done_reason"`
	GitHubReadQueuedAt      string `json:"github_read_queued_at,omitempty"`
	GitHubReadSyncedAt      string `json:"github_read_synced_at,omitempty"`
	GitHubReadError         string `json:"github_read_error"`
	GitHubReadAttempts      int    `json:"github_read_attempts"`
	GitHubReadLastAttemptAt string `json:"github_read_last_attempt_at,omitempty"`
	GitHubReadNextAttemptAt string `json:"github_read_next_attempt_at,omitempty"`
}

type NotificationSummaryResponse struct {
	TotalActive int            `json:"total_active"`
	Unread      int            `json:"unread"`
	Done        int            `json:"done"`
	ByReason    map[string]int `json:"by_reason"`
	ByRepo      map[string]int `json:"by_repo"`
}

type NotificationSyncStatusResponse struct {
	Running        bool   `json:"running"`
	LastStartedAt  string `json:"last_started_at,omitempty"`
	LastFinishedAt string `json:"last_finished_at,omitempty"`
	LastError      string `json:"last_error"`
}

type NotificationsResponse struct {
	Items   []NotificationResponse         `json:"items"`
	Summary NotificationSummaryResponse    `json:"summary"`
	Sync    NotificationSyncStatusResponse `json:"sync"`
}

type NotificationBulkFailure struct {
	ID    int64  `json:"id"`
	Error string `json:"error"`
}

type NotificationBulkResponse struct {
	Succeeded []int64                   `json:"succeeded"`
	Queued    []int64                   `json:"queued"`
	Failed    []NotificationBulkFailure `json:"failed"`
}

type resolveItemResponse struct {
	ItemType    string `json:"item_type" doc:"'pr' or 'issue'"`
	Number      int    `json:"number"`
	RepoTracked bool   `json:"repo_tracked"`
	Owner       string `json:"owner,omitempty" doc:"Canonical repository owner for the tracked repository."`
	Name        string `json:"name,omitempty" doc:"Canonical repository name for the tracked repository."`
	RepoPath    string `json:"repo_path,omitempty" doc:"Canonical repository path for the tracked repository."`
}

type DiffResponse = httpapi.DiffResponse

type RateLimitResourceStatus struct {
	Remaining int    `json:"remaining"`
	Limit     int    `json:"limit"`
	ResetAt   string `json:"reset_at"`
	Known     bool   `json:"known"`
	Requests  int    `json:"requests"`
	// AttemptCost is the quota one archive request reserves in this window.
	AttemptCost int `json:"attempt_cost,omitempty"`
	// ArchiveReserved is archive spend reserved in this window that no
	// response has confirmed yet; archive admission subtracts it from Remaining.
	ArchiveReserved int `json:"archive_reserved,omitempty"`
}

// rateLimitHostStatus is one credential principal's provider-side quota on one
// host. GitHub meters each principal independently, so an App installation and
// the user's PAT appear as separate entries for the same host.
type RateLimitHostStatus struct {
	Provider           string                  `json:"provider"`
	PlatformHost       string                  `json:"platform_host"`
	RatePrincipal      string                  `json:"rate_principal"`
	PrincipalLabel     string                  `json:"principal_label"`
	ReserveBuffer      int                     `json:"reserve_buffer"`
	SyncThrottleFactor int                     `json:"sync_throttle_factor"`
	SyncPaused         bool                    `json:"sync_paused"`
	REST               RateLimitResourceStatus `json:"rest"`
	GraphQL            RateLimitResourceStatus `json:"graphql"`
}

type LocalSyncSpendByKind struct {
	Discovery        int `json:"discovery"`
	WatchedPRRefresh int `json:"watched_pr_refresh"`
	Detail           int `json:"detail"`
	Archive          int `json:"archive"`
}

// LocalSyncCeilingStatus is kenn-forge's own hourly spend guard for one
// principal. It is independent of provider quota: the ceiling can be reached
// while GitHub still reports capacity, and it resets on its own clock.
type LocalSyncCeilingStatus struct {
	Provider        string               `json:"provider"`
	PlatformHost    string               `json:"platform_host"`
	RatePrincipal   string               `json:"rate_principal"`
	PrincipalLabel  string               `json:"principal_label"`
	Limit           int                  `json:"limit"`
	BackgroundLimit int                  `json:"background_limit"`
	Spent           int                  `json:"spent"`
	SpentByKind     LocalSyncSpendByKind `json:"spent_by_kind"`
	Remaining       int                  `json:"remaining"`
	ResetAt         string               `json:"reset_at"`
}

type RateLimitsResponse struct {
	ProviderPools map[string]RateLimitHostStatus    `json:"provider_pools"`
	LocalCeilings map[string]LocalSyncCeilingStatus `json:"local_ceilings"`
}

const ActivitySafetyCap = 5000

type ActivityResponse struct {
	Items                          []ActivityItemResponse             `json:"items"`
	ItemActivity                   []ActivitySubjectResponse          `json:"item_activity"`
	WorkspaceActivity              []WorkspaceActivitySubjectResponse `json:"workspace_activity"`
	UseWorkspaceActivityForRecency bool                               `json:"use_workspace_activity_for_recency"`
	Capped                         bool                               `json:"capped"`
	ItemActivityCapped             bool                               `json:"item_activity_capped"`
	EventCursor                    string                             `json:"event_cursor"`
	NextCursor                     string                             `json:"next_cursor,omitempty"`
	NextSubjectCursor              string                             `json:"next_subject_cursor,omitempty"`
}

// activityRepoRefResponse carries only stable identity and current route
// metadata. Repeating provider capabilities on every Activity row made the
// parent-only projection several times larger without serving a consumer.
type ActivityRepoRefResponse struct {
	Provider     string                 `json:"provider"`
	PlatformHost string                 `json:"platform_host"`
	Key          platform.RepositoryKey `json:"-" repokey:"platform_repo_id,bitbucket_repository_uuid,omitempty"`
	RepoPath     string                 `json:"repo_path"`
	Owner        string                 `json:"owner"`
	Name         string                 `json:"name"`
	Private      *bool                  `json:"private,omitempty"`
}

func (r ActivityRepoRefResponse) MarshalJSON() ([]byte, error) {
	type plain ActivityRepoRefResponse
	return platform.MarshalKeyedJSON(plain(r))
}

func (r *ActivityRepoRefResponse) UnmarshalJSON(data []byte) error {
	type plain ActivityRepoRefResponse
	return platform.UnmarshalKeyedJSON(data, (*plain)(r))
}

type ActivitySubjectResponse struct {
	Repo                ActivityRepoRefResponse    `json:"repo"`
	PlatformHost        string                     `json:"platform_host"`
	RepoOwner           string                     `json:"repo_owner"`
	RepoName            string                     `json:"repo_name"`
	ItemType            string                     `json:"item_type"`
	ItemNumber          int                        `json:"item_number"`
	ItemTitle           string                     `json:"item_title"`
	ItemURL             string                     `json:"item_url"`
	ItemState           string                     `json:"item_state"`
	ItemAuthor          string                     `json:"item_author,omitempty"`
	Labels              []db.Label                 `json:"labels,omitempty" doc:"The pull request's or issue's current labels."`
	Workspace           *workspaceapi.WorkspaceRef `json:"workspace,omitempty"`
	HeadRepoKind        pullapi.HeadRepoKind       `json:"head_repo_kind,omitempty" enum:"same_repo,fork,unknown" doc:"Whether a pull request's head branch lives in its base repository or a fork; absent for issues and repository-level activity."`
	ActivityAt          string                     `json:"activity_at" format:"date-time"`
	EventLedgerRevision string                     `json:"event_ledger_revision"`
}

type WorkspaceActivitySubjectResponse struct {
	Repo         ActivityRepoRefResponse    `json:"repo"`
	PlatformHost string                     `json:"platform_host"`
	RepoOwner    string                     `json:"repo_owner"`
	RepoName     string                     `json:"repo_name"`
	ItemType     string                     `json:"item_type"`
	ItemNumber   int                        `json:"item_number"`
	ItemTitle    string                     `json:"item_title"`
	ItemURL      string                     `json:"item_url"`
	ItemState    string                     `json:"item_state"`
	ItemAuthor   string                     `json:"item_author,omitempty"`
	Labels       []db.Label                 `json:"labels,omitempty" doc:"The pull request's or issue's current labels, when this server syncs its repository."`
	Workspace    *workspaceapi.WorkspaceRef `json:"workspace,omitempty"`
	HeadRepoKind pullapi.HeadRepoKind       `json:"head_repo_kind,omitempty" enum:"same_repo,fork,unknown" doc:"Whether a pull request's head branch lives in its base repository or a fork; absent for issues and when this server does not sync the repository."`
	ActivityAt   string                     `json:"activity_at" format:"date-time"`
}

type ActivityAuthorsResponse struct {
	DisplayNames                   map[string]string `json:"display_names,omitempty"`
	Authors                        []string          `json:"authors"`
	UseWorkspaceActivityForRecency bool              `json:"use_workspace_activity_for_recency"`
}

type ActivityItemResponse struct {
	ID                 string                     `json:"id"`
	Cursor             string                     `json:"cursor"`
	ActivityType       string                     `json:"activity_type"`
	Repo               ActivityRepoRefResponse    `json:"repo"`
	PlatformHost       string                     `json:"platform_host"`
	RepoOwner          string                     `json:"repo_owner"`
	RepoName           string                     `json:"repo_name"`
	ItemType           string                     `json:"item_type"`
	ItemNumber         int                        `json:"item_number"`
	ItemTitle          string                     `json:"item_title"`
	ItemURL            string                     `json:"item_url"`
	ItemState          string                     `json:"item_state"`
	Labels             []db.Label                 `json:"labels,omitempty" doc:"The parent pull request's or issue's current labels; absent for repository-level activity."`
	Workspace          *workspaceapi.WorkspaceRef `json:"workspace,omitempty"`
	HeadRepoKind       pullapi.HeadRepoKind       `json:"head_repo_kind,omitempty" enum:"same_repo,fork,unknown" doc:"Whether the parent pull request's head branch lives in its base repository or a fork; absent for issues and repository-level activity."`
	Author             string                     `json:"author"`
	ItemAuthor         string                     `json:"item_author,omitempty"`
	CreatedAt          string                     `json:"created_at"`
	ItemLastActivityAt string                     `json:"item_last_activity_at,omitempty" format:"date-time"`
	BodyPreview        string                     `json:"body_preview"`
	BranchName         string                     `json:"branch_name,omitempty"`
	CommitSHA          string                     `json:"commit_sha,omitempty"`
	BeforeSHA          string                     `json:"before_sha,omitempty"`
	AfterSHA           string                     `json:"after_sha,omitempty"`
	AuthorName         string                     `json:"author_name,omitempty"`
	CommitAuthor       string                     `json:"commit_author,omitempty"`
	AuthorEmail        string                     `json:"author_email,omitempty"`
	CommitterName      string                     `json:"committer_name,omitempty"`
	CommitterEmail     string                     `json:"committer_email,omitempty"`
	AuthoredAt         string                     `json:"authored_at,omitempty"`
	CommittedAt        string                     `json:"committed_at,omitempty"`
	ActivityURL        string                     `json:"activity_url,omitempty"`
	SubjectState       string                     `json:"subject_state,omitempty"`
}

func RepoCatalog(repo db.Repo) RepoCatalogResponse {
	response := RepoCatalogResponse{
		ID:                  repo.ID,
		Platform:            repo.Platform,
		PlatformHost:        repo.PlatformHost,
		Owner:               repo.Owner,
		Name:                repo.Name,
		Private:             repo.Private,
		LastSyncStartedAt:   repo.LastSyncStartedAt,
		LastSyncCompletedAt: repo.LastSyncCompletedAt,
		LastSyncError:       repo.LastSyncError,
		AllowSquashMerge:    repo.AllowSquashMerge,
		AllowMergeCommit:    repo.AllowMergeCommit,
		AllowRebaseMerge:    repo.AllowRebaseMerge,
		FastForwardMerge:    repo.FastForwardMerge,
		ViewerCanMerge:      repo.ViewerCanMerge,
		CreatedAt:           repo.CreatedAt,
	}
	response.PlatformRepoID, response.BitbucketRepositoryUUID = repo.Key.Wire()
	return response
}
