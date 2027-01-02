package github

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v93/github"
	"go.kenn.io/forge/platform"
)

func pullAuthorAccountType(value string) *string {
	account := accountType(value)
	if account == platform.AccountTypeUnknown {
		return nil
	}
	return new(string(account))
}

func NormalizePullRequest(repo platform.RepoRef, ghPR *gh.PullRequest) (platform.MergeRequest, error) {
	if ghPR == nil {
		return platform.MergeRequest{}, ErrNilPullRequest
	}
	mr := platform.MergeRequest{
		Repo:               repo,
		PlatformID:         ghPR.GetID(),
		PlatformExternalID: ghPR.GetNodeID(),
		Number:             ghPR.GetNumber(),
		URL:                ghPR.GetHTMLURL(),
		Title:              ghPR.GetTitle(),
		Author:             ActorLogin(ghPR.GetUser()),
		AuthorAccountType:  pullAuthorAccountType(ghPR.GetUser().GetType()),
		AuthorAssociation:  ghPR.AuthorAssociation, //nolint:staticcheck // Removed from Events payloads only; this data comes from REST detail or GraphQL.
		AuthorDisplayName:  nameOrEmpty(ghPR.GetUser()),
		State:              ghPR.GetState(),
		IsDraft:            ghPR.GetDraft(),
		IsLocked:           ghPR.GetLocked(),
		Body:               ghPR.GetBody(),
		Additions:          ghPR.GetAdditions(),
		AdditionsKnown:     ghPR.Additions != nil,
		Deletions:          ghPR.GetDeletions(),
		DeletionsKnown:     ghPR.Deletions != nil,
		FilesChanged:       ghPR.ChangedFiles,
		MergeCommitSHA:     ghPR.GetMergeCommitSHA(),
		CommentCount:       ghPR.GetComments(),
		MergeableState:     ghPR.GetMergeableState(),
		AutoMergeEnabled:   ghPR.AutoMerge != nil,
		AutoMergeEnabledBy: ActorLogin(ghPR.AutoMerge.GetEnabledBy()),
	}
	if ghPR.GetMerged() {
		mr.State = "merged"
	}
	if ghPR.CreatedAt != nil {
		mr.CreatedAt = ghPR.CreatedAt.Time
	}
	if ghPR.UpdatedAt != nil {
		mr.UpdatedAt = ghPR.UpdatedAt.Time
		mr.LastActivityAt = ghPR.UpdatedAt.Time
	}
	if ghPR.MergedAt != nil {
		t := ghPR.MergedAt.Time
		mr.MergedAt = &t
	}
	mr.MergedBy = ActorLogin(ghPR.GetMergedBy())
	if ghPR.ClosedAt != nil {
		t := ghPR.ClosedAt.Time
		mr.ClosedAt = &t
	}
	if ghPR.GetHead() != nil {
		mr.HeadBranch = ghPR.GetHead().GetRef()
		mr.HeadSHA = ghPR.GetHead().GetSHA()
		if ghPR.GetHead().GetRepo() != nil {
			mr.HeadRepoCloneURL = ghPR.GetHead().GetRepo().GetCloneURL()
		}
	}
	if ghPR.GetBase() != nil {
		mr.BaseBranch = ghPR.GetBase().GetRef()
		mr.BaseSHA = ghPR.GetBase().GetSHA()
	}
	mr.Labels = normalizeLabels(repo, ghPR.Labels)
	mr.Assignees = normalizeUserLogins(ghPR.Assignees)
	mr.RequestedReviewers = normalizeUserLogins(ghPR.RequestedReviewers)
	if ghPR.RequestedTeams != nil {
		mr.RequestedTeams = make([]string, 0, len(ghPR.RequestedTeams))
		for _, team := range ghPR.RequestedTeams {
			mr.RequestedTeams = append(mr.RequestedTeams, team.GetSlug())
		}
	}
	return mr, nil
}

// normalizeUserLogins preserves the distinction between a provider
// response without the field (nil, unknown) and an explicit empty list.
func normalizeUserLogins(users []*gh.User) []string {
	if users == nil {
		return nil
	}
	out := make([]string, 0, len(users))
	for _, u := range users {
		if u == nil || u.GetLogin() == "" {
			continue
		}
		out = append(out, u.GetLogin())
	}
	return out
}

func NormalizeIssue(repo platform.RepoRef, ghIssue *gh.Issue) (platform.Issue, error) {
	if ghIssue == nil {
		return platform.Issue{}, ErrNilIssue
	}

	var assignees []string
	for _, a := range ghIssue.Assignees {
		if a != nil && a.Login != nil {
			assignees = append(assignees, *a.Login)
		}
	}

	issue := platform.Issue{
		Repo:               repo,
		PlatformID:         ghIssue.GetID(),
		PlatformExternalID: ghIssue.GetNodeID(),
		Number:             ghIssue.GetNumber(),
		URL:                ghIssue.GetHTMLURL(),
		Title:              ghIssue.GetTitle(),
		Author:             ActorLogin(ghIssue.GetUser()),
		AuthorAssociation:  ghIssue.AuthorAssociation, //nolint:staticcheck // Removed from Events payloads only; this data comes from REST detail or GraphQL.
		State:              ghIssue.GetState(),
		Body:               ghIssue.GetBody(),
		CommentCount:       ghIssue.GetComments(),
		Assignees:          assignees,
	}
	if ghIssue.CreatedAt != nil {
		issue.CreatedAt = ghIssue.CreatedAt.Time
	}
	if ghIssue.UpdatedAt != nil {
		issue.UpdatedAt = ghIssue.UpdatedAt.Time
		issue.LastActivityAt = ghIssue.UpdatedAt.Time
	} else {
		issue.UpdatedAt = issue.CreatedAt
		issue.LastActivityAt = issue.CreatedAt
	}
	if ghIssue.ClosedAt != nil {
		t := ghIssue.ClosedAt.Time
		issue.ClosedAt = &t
	}
	issue.Labels = normalizeLabels(repo, ghIssue.Labels)
	return issue, nil
}

func NormalizeCommentEvent(
	repo platform.RepoRef,
	mrNumber int,
	c *gh.IssueComment,
) platform.MergeRequestEvent {
	event := normalizeIssueCommentBase(repo, c)
	event.MergeRequestNumber = mrNumber
	event.DedupeKey = fmt.Sprintf("comment-%d", c.GetID())
	return event
}

func NormalizeReviewEvent(
	repo platform.RepoRef,
	mrNumber int,
	r *gh.PullRequestReview,
) platform.MergeRequestEvent {
	// GraphQL can report a review without its numeric ID. The node ID keeps
	// such reviews apart until a read that has the number renames the key.
	dedupeKey := fmt.Sprintf("review-%d", r.GetID())
	if r.GetID() == 0 && r.GetNodeID() != "" {
		dedupeKey = "review-" + r.GetNodeID()
	}
	event := platform.MergeRequestEvent{
		Repo:               repo,
		PlatformID:         r.GetID(),
		PlatformExternalID: r.GetNodeID(),
		MergeRequestNumber: mrNumber,
		EventType:          "review",
		DedupeKey:          dedupeKey,
		Author:             ActorLogin(r.GetUser()),
		AuthorAssociation:  r.AuthorAssociation, //nolint:staticcheck // Removed from Events payloads only; this data comes from REST detail or GraphQL.
		Body:               r.GetBody(),
		Summary:            r.GetState(),
		DirectURL:          r.GetHTMLURL(),
	}
	event.MetadataJSON = WithActorAccountType(event.MetadataJSON, r.GetUser().GetType())
	if r.SubmittedAt != nil {
		event.CreatedAt = r.SubmittedAt.Time
	}
	return event
}

func NormalizeReviewCommentEvent(
	repo platform.RepoRef,
	mrNumber int,
	c *gh.PullRequestComment,
) platform.MergeRequestEvent {
	event := platform.MergeRequestEvent{
		Repo:               repo,
		PlatformID:         c.GetID(),
		PlatformExternalID: strconv.FormatInt(c.GetID(), 10),
		MergeRequestNumber: mrNumber,
		EventType:          "review_comment",
		DedupeKey:          fmt.Sprintf("review_comment:%d", c.GetID()),
		Author:             ActorLogin(c.GetUser()),
		AuthorAssociation:  c.AuthorAssociation, //nolint:staticcheck // Removed from Events payloads only; this data comes from REST detail or GraphQL.
		Body:               c.GetBody(),
		DirectURL:          c.GetHTMLURL(),
	}
	event.MetadataJSON = WithActorAccountType(event.MetadataJSON, c.GetUser().GetType())
	if c.CreatedAt != nil {
		event.CreatedAt = c.CreatedAt.Time
	}
	return event
}

type commitEventMetadata struct {
	CommitAuthor string `json:"commit_author,omitempty"`
}

func commitIdentity(user *gh.User, signature *gh.CommitAuthor) string {
	// GraphQL reports only the Git signature of a bot's commit. Copilot commits
	// under the name "Copilot", so the login stays as REST wrote it.
	if login := user.GetLogin(); login != "" {
		return login
	}
	if signature != nil {
		return signature.GetName()
	}
	return ""
}

func NormalizeCommitEvent(
	repo platform.RepoRef,
	mrNumber int,
	c *gh.RepositoryCommit,
) platform.MergeRequestEvent {
	sha := c.GetSHA()
	dedupeKey := sha
	if len(sha) > 12 {
		dedupeKey = sha[:12]
	}

	commit := c.GetCommit()
	authorSignature := (*gh.CommitAuthor)(nil)
	committerSignature := (*gh.CommitAuthor)(nil)
	if commit != nil {
		authorSignature = commit.GetAuthor()
		committerSignature = commit.GetCommitter()
	}
	author := commitIdentity(c.GetAuthor(), authorSignature)
	actor := commitIdentity(c.GetCommitter(), committerSignature)
	actorType := ""
	if c.GetCommitter().GetLogin() != "" {
		actorType = c.GetCommitter().GetType()
	} else if actor == "" {
		actor = author
		if c.GetAuthor().GetLogin() != "" {
			actorType = c.GetAuthor().GetType()
		}
	}

	event := platform.MergeRequestEvent{
		Repo:               repo,
		MergeRequestNumber: mrNumber,
		EventType:          "commit",
		DedupeKey:          "commit-" + dedupeKey,
		Author:             actor,
		Summary:            sha,
	}
	if author != "" {
		event.MetadataJSON = platform.EventMetadataJSON(commitEventMetadata{CommitAuthor: author})
	}
	event.MetadataJSON = WithActorAccountType(event.MetadataJSON, actorType)
	if commit != nil {
		event.Body = commit.GetMessage()
		if committerSignature != nil && committerSignature.Date != nil {
			event.CreatedAt = committerSignature.Date.UTC()
		} else if authorSignature != nil && authorSignature.Date != nil {
			event.CreatedAt = authorSignature.Date.UTC()
		}
	}
	return event
}

func NormalizeForcePushEvent(
	repo platform.RepoRef,
	mrNumber int,
	fp ForcePushEvent,
) platform.MergeRequestEvent {
	metadata := platform.EventMetadataJSON(forcePushMetadata{
		BeforeSHA: fp.BeforeSHA,
		AfterSHA:  fp.AfterSHA,
		Ref:       fp.Ref,
	})

	return platform.MergeRequestEvent{
		Repo:               repo,
		MergeRequestNumber: mrNumber,
		EventType:          "force_push",
		Author:             fp.Actor,
		Summary:            shortSHA(fp.BeforeSHA) + " -> " + shortSHA(fp.AfterSHA),
		MetadataJSON:       metadata,
		CreatedAt:          fp.CreatedAt,
		DedupeKey:          fmt.Sprintf("force-push-%s-%s", fp.BeforeSHA, fp.AfterSHA),
	}
}

func NormalizeTimelineEvent(
	repo platform.RepoRef,
	mrNumber int,
	event PullRequestTimelineEvent,
) *platform.MergeRequestEvent {
	switch event.EventType {
	case "comment_deleted":
		metadata := platform.EventMetadataJSON(commentDeletedMetadata{
			DeletedCommentAuthor: event.DeletedCommentAuthor,
		})
		return &platform.MergeRequestEvent{
			Repo:               repo,
			MergeRequestNumber: mrNumber,
			EventType:          "comment_deleted",
			Author:             event.Actor,
			Summary:            deletedCommentSummary(event.DeletedCommentAuthor),
			MetadataJSON:       metadata,
			CreatedAt:          event.CreatedAt,
			DedupeKey:          timelineDedupeKey(event),
		}
	case "force_push":
		normalized := NormalizeForcePushEvent(repo, mrNumber, ForcePushEvent{
			Actor:     event.Actor,
			BeforeSHA: event.BeforeSHA,
			AfterSHA:  event.AfterSHA,
			Ref:       event.Ref,
			CreatedAt: event.CreatedAt,
		})
		normalized.MetadataJSON = WithActorAccountType(normalized.MetadataJSON, event.ActorAccountType)
		if event.NodeID != "" {
			normalized.DedupeKey = timelineDedupeKey(event)
		}
		return &normalized
	case "cross_referenced":
		return &platform.MergeRequestEvent{
			Repo:               repo,
			MergeRequestNumber: mrNumber,
			EventType:          "cross_referenced",
			Author:             event.Actor,
			Summary:            fmt.Sprintf("Referenced from %s/%s#%d", event.SourceOwner, event.SourceRepo, event.SourceNumber),
			MetadataJSON:       CrossReferenceMetadataJSON(event),
			CreatedAt:          event.CreatedAt,
			DedupeKey:          timelineDedupeKey(event),
		}
	case "renamed_title":
		metadata := platform.EventMetadataJSON(renamedTitleMetadata{
			PreviousTitle: event.PreviousTitle,
			CurrentTitle:  event.CurrentTitle,
		})
		return &platform.MergeRequestEvent{
			Repo:               repo,
			MergeRequestNumber: mrNumber,
			EventType:          "renamed_title",
			Author:             event.Actor,
			Summary:            fmt.Sprintf("%q -> %q", event.PreviousTitle, event.CurrentTitle),
			MetadataJSON:       metadata,
			CreatedAt:          event.CreatedAt,
			DedupeKey:          timelineDedupeKey(event),
		}
	case "base_ref_changed":
		metadata := platform.EventMetadataJSON(baseRefChangedMetadata{
			PreviousRefName: event.PreviousRefName,
			CurrentRefName:  event.CurrentRefName,
		})
		return &platform.MergeRequestEvent{
			Repo:               repo,
			MergeRequestNumber: mrNumber,
			EventType:          "base_ref_changed",
			Author:             event.Actor,
			Summary:            event.PreviousRefName + " -> " + event.CurrentRefName,
			MetadataJSON:       metadata,
			CreatedAt:          event.CreatedAt,
			DedupeKey:          timelineDedupeKey(event),
		}
	case "assigned", "unassigned":
		metadata := platform.EventMetadataJSON(assignmentMetadata{
			Assignee: event.Assignee,
		})
		return &platform.MergeRequestEvent{
			Repo:               repo,
			MergeRequestNumber: mrNumber,
			EventType:          event.EventType,
			Author:             event.Actor,
			Summary:            assignmentSummary(event.EventType, event.Actor, event.Assignee),
			MetadataJSON:       WithActorAccountType(metadata, event.ActorAccountType),
			CreatedAt:          event.CreatedAt,
			DedupeKey:          timelineDedupeKey(event),
		}
	case "added_to_merge_queue", "merged", "closed", "reopened":
		return &platform.MergeRequestEvent{
			Repo:               repo,
			MergeRequestNumber: mrNumber,
			EventType:          event.EventType,
			Author:             event.Actor,
			Summary:            lifecycleSummary(event.EventType),
			MetadataJSON:       WithActorAccountType("", event.ActorAccountType),
			CreatedAt:          event.CreatedAt,
			DedupeKey:          timelineDedupeKey(event),
		}
	default:
		return nil
	}
}

func lifecycleSummary(eventType string) string {
	switch eventType {
	case "added_to_merge_queue":
		return "added this to the merge queue"
	case "merged":
		return "merged this"
	case "closed":
		return "closed this"
	case "reopened":
		return "reopened this"
	default:
		return ""
	}
}

func NormalizeIssueTimelineEvent(
	repo platform.RepoRef,
	issueNumber int,
	event PullRequestTimelineEvent,
) *platform.IssueEvent {
	switch event.EventType {
	case "assigned", "unassigned":
		metadata := platform.EventMetadataJSON(assignmentMetadata{
			Assignee: event.Assignee,
		})
		return &platform.IssueEvent{
			Repo:         repo,
			IssueNumber:  issueNumber,
			EventType:    event.EventType,
			Author:       event.Actor,
			Summary:      assignmentSummary(event.EventType, event.Actor, event.Assignee),
			MetadataJSON: metadata,
			CreatedAt:    event.CreatedAt,
			DedupeKey:    timelineDedupeKey(event),
		}
	case "cross_referenced":
		return &platform.IssueEvent{
			Repo:         repo,
			IssueNumber:  issueNumber,
			EventType:    "cross_referenced",
			Author:       event.Actor,
			Summary:      fmt.Sprintf("Referenced from %s/%s#%d", event.SourceOwner, event.SourceRepo, event.SourceNumber),
			MetadataJSON: CrossReferenceMetadataJSON(event),
			CreatedAt:    event.CreatedAt,
			DedupeKey:    timelineDedupeKey(event),
		}
	case "closed", "reopened":
		return &platform.IssueEvent{
			Repo:        repo,
			IssueNumber: issueNumber,
			EventType:   event.EventType,
			Author:      event.Actor,
			Summary:     lifecycleSummary(event.EventType),
			CreatedAt:   event.CreatedAt,
			DedupeKey:   timelineDedupeKey(event),
		}
	default:
		return nil
	}
}

func NormalizeIssueCommentEvent(
	repo platform.RepoRef,
	issueNumber int,
	c *gh.IssueComment,
) platform.IssueEvent {
	event := normalizeIssueCommentBase(repo, c)
	return platform.IssueEvent{
		Repo:               repo,
		IssueNumber:        issueNumber,
		PlatformID:         event.PlatformID,
		PlatformExternalID: event.PlatformExternalID,
		EventType:          event.EventType,
		Author:             event.Author,
		Summary:            event.Summary,
		Body:               event.Body,
		CreatedAt:          event.CreatedAt,
		DedupeKey:          fmt.Sprintf("issue-comment-%d", c.GetID()),
		DirectURL:          event.DirectURL,
	}
}

// NormalizeCIChecks lists the current result of each check. Workflows can share
// a job name, so workflowRuns tells their jobs apart. A check outside GitHub
// Actions counts as the same check as others of its app and name. So does a job
// whose workflow run is not listed, except that a later run does not hide its
// failure or that it still runs: the later run may be of another workflow.
func NormalizeCIChecks(
	repo platform.RepoRef,
	runs []*gh.CheckRun,
	combined *gh.CombinedStatus,
	workflowRuns []*gh.WorkflowRun,
) []platform.CICheck {
	return normalizeCIChecks(repo, runs, combinedStatuses(combined), workflowRuns)
}

func DeriveOverallCIStatus(checks []platform.CICheck, combined *gh.CombinedStatus) string {
	status := deriveCIStatusFromChecks(checks)
	if combined == nil || combined.GetTotalCount() == 0 {
		return status
	}
	switch combined.GetState() {
	case "failure", "error":
		return "failure"
	case "pending":
		if status != "failure" {
			return "pending"
		}
	case "success":
		if status == "" {
			return "success"
		}
	}
	return status
}

type forcePushMetadata struct {
	BeforeSHA string `json:"before_sha"`
	AfterSHA  string `json:"after_sha"`
	Ref       string `json:"ref"`
}

type commentDeletedMetadata struct {
	DeletedCommentAuthor string `json:"deleted_comment_author"`
}

func CrossReferenceMetadataJSON(event PullRequestTimelineEvent) string {
	return platform.EventMetadataJSON(crossReferenceMetadata{
		SourceType:        event.SourceType,
		SourceOwner:       event.SourceOwner,
		SourceRepo:        event.SourceRepo,
		SourceRepoID:      event.SourceRepoID,
		SourceNumber:      event.SourceNumber,
		SourceTitle:       event.SourceTitle,
		SourceURL:         event.SourceURL,
		IsCrossRepository: event.IsCrossRepository,
		WillCloseTarget:   event.WillCloseTarget,
	})
}

type crossReferenceMetadata struct {
	SourceType        string `json:"source_type"`
	SourceOwner       string `json:"source_owner"`
	SourceRepo        string `json:"source_repo"`
	SourceRepoID      int64  `json:"source_repo_id,omitempty"`
	SourceNumber      int    `json:"source_number"`
	SourceTitle       string `json:"source_title"`
	SourceURL         string `json:"source_url"`
	IsCrossRepository bool   `json:"is_cross_repository"`
	WillCloseTarget   bool   `json:"will_close_target"`
}

type renamedTitleMetadata struct {
	PreviousTitle string `json:"previous_title"`
	CurrentTitle  string `json:"current_title"`
}

type baseRefChangedMetadata struct {
	PreviousRefName string `json:"previous_ref_name"`
	CurrentRefName  string `json:"current_ref_name"`
}

type assignmentMetadata struct {
	Assignee string `json:"assignee"`
}

func assignmentSummary(eventType, actor, assignee string) string {
	switch eventType {
	case "assigned":
		if actor != "" && actor == assignee {
			return "self-assigned this"
		}
		if assignee != "" {
			return "assigned " + assignee
		}
		return "assigned someone"
	case "unassigned":
		if actor != "" && actor == assignee {
			return "unassigned themselves"
		}
		if assignee != "" {
			return "unassigned " + assignee
		}
		return "removed an assignment"
	default:
		return ""
	}
}

type ciCheckCandidate struct {
	check platform.CICheck
	key   string
	// job is set on a GitHub Actions job whose workflow run is not listed. It is
	// the app+name key without the check suite ID.
	job   string
	suite int64
	at    time.Time
	id    int64
	order int
}

func normalizeCIChecks(
	repo platform.RepoRef,
	runs []*gh.CheckRun,
	statuses []*gh.RepoStatus,
	workflowRuns []*gh.WorkflowRun,
) []platform.CICheck {
	triggers := make(map[int64]workflowTrigger, len(workflowRuns))
	for _, run := range workflowRuns {
		triggers[run.GetCheckSuiteID()] = triggerOf(run)
	}
	candidates := make([]ciCheckCandidate, 0, len(runs)+len(statuses))
	newestSuite := make(map[string]int64)
	for _, r := range runs {
		suite := r.GetCheckSuite().GetID()
		trigger, listed := triggers[suite]
		key, job := checkRunDedupeKey(r, trigger), ""
		if !listed && suite != 0 && key != "" && appName(r) == "GitHub Actions" {
			job, key = key, fmt.Sprintf("%s\x00%d", key, suite)
			newestSuite[job] = max(newestSuite[job], suite)
		}
		candidates = append(candidates, ciCheckCandidate{
			check: platform.CICheck{
				Repo:       repo,
				PlatformID: r.GetID(),
				Name:       r.GetName(),
				Status:     statusWithVerdict(r.GetStatus(), r.GetConclusion()),
				Conclusion: r.GetConclusion(),
				URL:        r.GetHTMLURL(),
				App:        appName(r),
				StartedAt:  timePtr(timestampTime(r.StartedAt)),
				CompletedAt: timePtr(
					timestampTime(r.CompletedAt),
				),
			},
			key:   key,
			job:   job,
			suite: suite,
			at:    checkRunRecency(r),
			id:    r.GetID(),
			order: len(candidates),
		})
	}
	for _, s := range statuses {
		candidates = append(candidates, ciCheckCandidate{
			check: platform.CICheck{
				Repo:       repo,
				PlatformID: s.GetID(),
				Name:       s.GetContext(),
				Status:     repoStatusCheckState(s),
				Conclusion: repoStatusConclusion(s),
				URL:        sanitizeURL(s.GetTargetURL()),
				App:        s.GetContext(),
			},
			key:   repoStatusDedupeKey(s),
			at:    repoStatusRecency(s),
			id:    s.GetID(),
			order: len(candidates),
		})
	}
	if len(candidates) == 0 {
		return nil
	}

	byName := make(map[string]ciCheckCandidate, len(candidates))
	orderedKeys := make([]string, 0, len(candidates))
	checks := make([]platform.CICheck, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.key == "" {
			checks = append(checks, candidate.check)
			continue
		}
		existing, ok := byName[candidate.key]
		if !ok {
			orderedKeys = append(orderedKeys, candidate.key)
			byName[candidate.key] = candidate
			continue
		}
		if ciCheckCandidateIsNewer(existing, candidate) {
			byName[candidate.key] = candidate
		}
	}
	for _, key := range orderedKeys {
		candidate := byName[key]
		conclusion := candidate.check.Conclusion
		if candidate.job != "" &&
			candidate.suite < newestSuite[candidate.job] &&
			candidate.check.Status == "completed" &&
			(conclusionPassed(conclusion) || conclusion == "cancelled") {
			continue
		}
		checks = append(checks, candidate.check)
	}
	sortCIChecksByName(checks)
	return checks
}

func NormalizeLabels(repo platform.RepoRef, labels []*gh.Label) []platform.Label {
	return normalizeLabels(repo, labels)
}

func normalizeLabels(repo platform.RepoRef, labels []*gh.Label) []platform.Label {
	if len(labels) == 0 {
		return nil
	}
	out := make([]platform.Label, 0, len(labels))
	for _, l := range labels {
		if l == nil {
			continue
		}
		name := strings.TrimSpace(l.GetName())
		if name == "" {
			continue
		}
		out = append(out, platform.Label{
			Repo:               repo,
			PlatformID:         l.GetID(),
			PlatformExternalID: l.GetNodeID(),
			Name:               name,
			Description:        l.GetDescription(),
			Color:              l.GetColor(),
			IsDefault:          l.GetDefault(),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeIssueCommentBase(repo platform.RepoRef, c *gh.IssueComment) platform.MergeRequestEvent {
	event := platform.MergeRequestEvent{
		Repo:               repo,
		PlatformID:         c.GetID(),
		PlatformExternalID: c.GetNodeID(),
		EventType:          "issue_comment",
		Author:             ActorLogin(c.GetUser()),
		AuthorAssociation:  c.AuthorAssociation, //nolint:staticcheck // Removed from Events payloads only; this data comes from REST detail or GraphQL.
		Body:               c.GetBody(),
		DirectURL:          c.GetHTMLURL(),
	}
	event.MetadataJSON = WithActorAccountType(event.MetadataJSON, c.GetUser().GetType())
	if c.CreatedAt != nil {
		event.CreatedAt = c.CreatedAt.Time
	}
	return event
}

func deletedCommentSummary(author string) string {
	if author == "" {
		return "deleted a comment"
	}
	return "deleted a comment from " + author
}

func timelineDedupeKey(event PullRequestTimelineEvent) string {
	if event.NodeID != "" {
		return "timeline-" + event.NodeID
	}
	raw := strings.Join([]string{
		event.EventType,
		event.CreatedAt.UTC().Format(time.RFC3339Nano),
		event.Actor,
		event.Assignee,
		event.DeletedCommentAuthor,
		event.BeforeSHA,
		event.AfterSHA,
		event.Ref,
		event.PreviousTitle,
		event.CurrentTitle,
		event.PreviousRefName,
		event.CurrentRefName,
		event.SourceType,
		event.SourceOwner,
		event.SourceRepo,
		strconv.Itoa(event.SourceNumber),
		event.SourceURL,
		strconv.FormatBool(event.IsCrossRepository),
		strconv.FormatBool(event.WillCloseTarget),
	}, "\x00")
	return "timeline-" + shortHash(raw)
}

func deriveCIStatusFromChecks(checks []platform.CICheck) string {
	if len(checks) == 0 {
		return ""
	}
	hasPending := false
	hasFailed := false
	for _, c := range checks {
		if c.Status != "completed" {
			hasPending = true
			continue
		}
		switch c.Conclusion {
		case "success", "neutral", "skipped":
		default:
			if c.Conclusion != "" {
				hasFailed = true
			}
		}
	}
	if hasFailed {
		return "failure"
	}
	if hasPending {
		return "pending"
	}
	return "success"
}

// ciCheckCandidateIsNewer prefers the run from the newer check suite, then the
// higher provider ID, because GitHub assigns check suite, check run, and commit
// status IDs in creation order. A rerun of an older workflow run gets a newer
// check run ID than a newer workflow run's cancelled run, yet GitHub still
// counts the cancelled run, so the suite decides first. Timestamps order
// candidates only when an ID is missing, as for GraphQL status contexts.
func ciCheckCandidateIsNewer(existing, candidate ciCheckCandidate) bool {
	if existing.suite != 0 && candidate.suite != 0 && existing.suite != candidate.suite {
		return candidate.suite > existing.suite
	}
	if existing.id != 0 && candidate.id != 0 && existing.id != candidate.id {
		return candidate.id > existing.id
	}
	if existing.at.IsZero() != candidate.at.IsZero() {
		return existing.at.IsZero()
	}
	if !existing.at.Equal(candidate.at) {
		return candidate.at.After(existing.at)
	}
	if existing.id != candidate.id {
		return candidate.id > existing.id
	}
	return candidate.order > existing.order
}

func combinedStatuses(combined *gh.CombinedStatus) []*gh.RepoStatus {
	if combined == nil {
		return nil
	}
	return combined.Statuses
}

// checkRunRecency orders same-named check runs by when each attempt began.
// Completion time is the last resort: a cancelled run often completes after
// its replacement is queued, which would let the stale failure hide the rerun.
func checkRunRecency(r *gh.CheckRun) time.Time {
	startedAt := timestampTime(r.StartedAt)
	if !startedAt.IsZero() {
		return startedAt
	}
	if suite := r.GetCheckSuite(); suite != nil {
		if createdAt := timestampTime(suite.CreatedAt); !createdAt.IsZero() {
			return createdAt
		}
	}
	return timestampTime(r.CompletedAt)
}

func checkRunDedupeKey(r *gh.CheckRun, trigger workflowTrigger) string {
	name := r.GetName()
	if name == "" {
		return ""
	}
	return fmt.Sprintf("check-run\x00%s\x00%s\x00%d\x00%s", appName(r), name, trigger.workflowID, trigger.event)
}

func repoStatusDedupeKey(s *gh.RepoStatus) string {
	context := s.GetContext()
	if context == "" {
		return ""
	}
	return "status\x00" + context
}

func repoStatusRecency(s *gh.RepoStatus) time.Time {
	updatedAt := timestampTime(s.UpdatedAt)
	if !updatedAt.IsZero() {
		return updatedAt
	}
	return timestampTime(s.CreatedAt)
}

func timestampTime(t *gh.Timestamp) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.Time
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// statusWithVerdict reports a completed check or run that has no conclusion as
// still running, because nothing says yet whether it passed.
func statusWithVerdict(status, conclusion string) string {
	if status == "completed" && conclusion == "" {
		return "in_progress"
	}
	return status
}

func repoStatusCheckState(s *gh.RepoStatus) string {
	switch s.GetState() {
	case "pending", "expected":
		return "in_progress"
	default:
		return "completed"
	}
}

func repoStatusConclusion(s *gh.RepoStatus) string {
	switch s.GetState() {
	case "pending", "expected":
		return ""
	case "failure", "error":
		return "failure"
	default:
		return s.GetState()
	}
}

func sortCIChecksByName(checks []platform.CICheck) {
	slices.SortStableFunc(checks, func(left, right platform.CICheck) int {
		leftFolded := strings.ToLower(left.Name)
		rightFolded := strings.ToLower(right.Name)
		if leftFolded != rightFolded {
			return strings.Compare(leftFolded, rightFolded)
		}
		return strings.Compare(left.Name, right.Name)
	})
}

func sanitizeURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "https" || scheme == "http" {
		return raw
	}
	return ""
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func shortHash(value string) string {
	sum := sha1.Sum([]byte(value))
	return hex.EncodeToString(sum[:])[:12]
}

func appName(r *gh.CheckRun) string {
	if r.GetApp() != nil {
		return r.GetApp().GetName()
	}
	return ""
}

// ActorLogin returns the login Forge stores for a REST author or actor. REST
// names both Copilot apps "Copilot" on some records and gives their "[bot]"
// login on others, so the user ID decides which app it is. Do not use it for
// assignees or requested reviewers, which Forge sends back to GitHub.
func ActorLogin(u *gh.User) string {
	if u.GetLogin() == "Copilot" && u.GetType() == "Bot" {
		switch u.GetID() {
		case 198982749:
			return "copilot-swe-agent[bot]"
		case 175728472:
			return "copilot-pull-request-reviewer[bot]"
		}
	}
	return u.GetLogin()
}

func nameOrEmpty(u *gh.User) string {
	if u == nil {
		return ""
	}
	if u.GetType() == "Bot" {
		return ActorLogin(u)
	}
	return sanitizeDisplayName(u.GetName())
}

func sanitizeDisplayName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch r {
		case '\n', '\r', '<', '>':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}
