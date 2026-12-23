package fleet

import (
	"context"
	"encoding/json/v2"
	"maps"
	"slices"
	"strings"
	"time"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
)

// EnrichProviderState overlays hub-owned provider facts onto an
// observer-neutral aggregate. Repository lookup crosses the federation
// boundary only through provider identity; daemon-local numeric repository IDs
// are used only inside this function and never copied into the result.
//
// deferredMergeInFlight reports a pull request this daemon's deferred merge
// worker is holding for CI; nil means no worker runs here.
func EnrichProviderState(
	ctx context.Context,
	database *db.DB,
	aggregate NeutralSnapshot,
	deferredMergeInFlight func(repo db.Repo, number int) bool,
) (NeutralSnapshot, error) {
	out := aggregate
	out.Worktrees = append([]RawWorktree(nil), aggregate.Worktrees...)
	out.Workspaces = append([]RawWorkspace(nil), aggregate.Workspaces...)

	projects := make(map[providerProjectKey]RepositoryIdentity, len(aggregate.Projects))
	for _, project := range aggregate.Projects {
		projects[providerProjectKey{project.HostKey, project.ScopedKey}] = project.Repository
	}
	repositories := make(map[string]*db.RepositoryCatalogEntry)

	for index := range out.Worktrees {
		worktree := &out.Worktrees[index]
		clearWorktreeProviderState(worktree)
		if worktree.LinkedPRNumber == nil {
			continue
		}
		identity := projects[providerProjectKey{worktree.HostKey, worktree.ProjectKey}]
		repository, err := providerRepository(ctx, database, repositories, identity)
		if err != nil {
			return NeutralSnapshot{}, err
		}
		if repository == nil {
			continue
		}
		pull, err := database.GetVisibleMergeRequestByRepoIDAndNumber(
			ctx, repository.Repository.ID, *worktree.LinkedPRNumber,
		)
		if err != nil {
			return NeutralSnapshot{}, err
		}
		if pull != nil {
			enrichWorktreeFromPull(worktree, pull)
		}
	}

	// openPulls maps each open pull request to the workspaces that show its status.
	openPulls := make(map[int64][]int)
	for index := range out.Workspaces {
		workspace := &out.Workspaces[index]
		clearWorkspaceProviderState(workspace)
		repository, err := providerRepository(
			ctx, database, repositories, workspace.Repository,
		)
		if err != nil {
			return NeutralSnapshot{}, err
		}
		if repository == nil {
			continue
		}
		// The hub's report replaces a spoke's unknown or stale privacy. An
		// unreported hub value keeps whatever the workspace already carries.
		if repository.Repository.Private != nil {
			workspace.RepoPrivate = repository.Repository.Private
		}
		itemType := strings.ToLower(strings.TrimSpace(workspace.ItemType))
		itemNumber := workspace.ItemNumber
		if itemType == db.WorkspaceItemTypeAdHoc && workspace.AssociatedPRNumber != nil {
			// An ad-hoc workspace's linked PR is its item for display.
			itemType, itemNumber = db.WorkspaceItemTypePullRequest, *workspace.AssociatedPRNumber
		}
		var pull *db.MergeRequest
		switch itemType {
		case "pr", "pull_request", "merge_request":
			if itemNumber <= 0 {
				continue
			}
			pull, err = database.GetVisibleMergeRequestByRepoIDAndNumber(
				ctx, repository.Repository.ID, itemNumber,
			)
			if err != nil {
				return NeutralSnapshot{}, err
			}
			if pull != nil {
				enrichWorkspaceFromPull(workspace, pull)
			}
		default:
			if itemType == "issue" && itemNumber > 0 {
				issue, err := database.GetVisibleIssueByRepoIDAndNumber(
					ctx, repository.Repository.ID, itemNumber,
				)
				if err != nil {
					return NeutralSnapshot{}, err
				}
				if issue != nil {
					enrichWorkspaceFromIssue(workspace, issue)
				}
			}
			// An issue or Kata task workspace keeps its own item's title,
			// state, and author. The pull request pushed from it supplies
			// only the status below.
			if workspace.AssociatedPRNumber != nil && *workspace.AssociatedPRNumber > 0 {
				pull, err = database.GetVisibleMergeRequestByRepoIDAndNumber(
					ctx, repository.Repository.ID, *workspace.AssociatedPRNumber,
				)
				if err != nil {
					return NeutralSnapshot{}, err
				}
			}
		}
		if workspace.ItemAuthor != nil && platform.IsBitbucketCloud(repository.Repository.Platform, repository.Repository.PlatformHost) {
			if err := database.ResolveBitbucketNames(ctx, workspace.ItemAuthor); err != nil {
				return NeutralSnapshot{}, err
			}
		}
		if pull == nil {
			continue
		}
		enrichWorkspacePullStatus(workspace, pull)
		queue, err := database.GetMergeQueueState(ctx, repository.Repository.ID, pull.Number)
		if err != nil {
			return NeutralSnapshot{}, err
		}
		workspace.MRMergeQueued = new(queue != nil && queue.Queued)
		providerAutoMerge := pull.State == db.MergeRequestStateOpen && pull.AutoMergeEnabled
		workspace.MRDeferredMergePending = new(pull.State == db.MergeRequestStateOpen &&
			(pull.AutoMergeEnabled || deferredMergeInFlight != nil &&
				deferredMergeInFlight(repository.Repository, pull.Number)))
		if providerAutoMerge {
			workspace.MRAutoMergeEnabled = new(true)
			workspace.MRAutoMergeEnabledBy = pointerIfNotEmpty(pull.AutoMergeEnabledBy)
		} else {
			workspace.MRAutoMergeEnabled = nil
			workspace.MRAutoMergeEnabledBy = nil
		}
		if pull.State == db.MergeRequestStateOpen {
			openPulls[pull.ID] = append(openPulls[pull.ID], index)
		}
	}

	// A conflict in an earlier unmerged pull request of the same stack blocks
	// the ones above it, as the pull request list and detail report.
	blocked, err := database.ListMRsBlockedByStackConflicts(ctx, slices.Collect(maps.Keys(openPulls)))
	if err != nil {
		return NeutralSnapshot{}, err
	}
	for pullID := range blocked {
		for _, index := range openPulls[pullID] {
			out.Workspaces[index].MRMergeableState = new("dirty")
		}
	}
	return out, nil
}

type providerProjectKey struct {
	host    string
	project string
}

func providerRepository(
	ctx context.Context,
	database *db.DB,
	cache map[string]*db.RepositoryCatalogEntry,
	identity RepositoryIdentity,
) (*db.RepositoryCatalogEntry, error) {
	if database == nil || strings.TrimSpace(identity.Provider) == "" ||
		strings.TrimSpace(identity.PlatformHost) == "" ||
		identity.Key.IsZero() {
		return nil, nil
	}
	key := strings.ToLower(strings.TrimSpace(identity.Provider)) + "\x00" +
		strings.ToLower(strings.TrimSpace(identity.PlatformHost)) + "\x00" +
		identity.Key.String()
	if repository, ok := cache[key]; ok {
		return repository, nil
	}
	repository, err := database.GetRepositoryByProviderID(ctx, identity.ProviderIdentity())
	if err != nil {
		return nil, err
	}
	cache[key] = repository
	return repository, nil
}

func clearWorktreeProviderState(worktree *RawWorktree) {
	worktree.PRState = nil
	worktree.PRTitle = nil
	worktree.ChecksStatus = nil
	worktree.PRReviewDecision = nil
	worktree.PRMergeable = nil
	worktree.PRAdditions = nil
	worktree.PRDeletions = nil
	worktree.PRCommentCount = nil
	worktree.PRURL = nil
	worktree.PRUpdatedAt = nil
	worktree.ChecksDetail = nil
	worktree.LastPolledAt = nil
}

func enrichWorktreeFromPull(worktree *RawWorktree, pull *db.MergeRequest) {
	state := strings.TrimSpace(string(pull.State))
	if strings.EqualFold(state, "open") && pull.IsDraft {
		state = "draft"
	}
	worktree.PRState = pointerIfNotEmpty(state)
	worktree.PRTitle = pointerIfNotEmpty(pull.Title)
	worktree.ChecksStatus = pointerIfNotEmpty(pull.CIStatus)
	worktree.PRReviewDecision = pointerIfNotEmpty(pull.ReviewDecision)
	worktree.PRMergeable = pointerIfNotEmpty(pull.MergeableState)
	worktree.PRAdditions = pointerIfKnown(pull.Additions, pull.AdditionsKnown)
	worktree.PRDeletions = pointerIfKnown(pull.Deletions, pull.DeletionsKnown)
	worktree.PRCommentCount = pointerIfNonzero(pull.CommentCount)
	worktree.PRURL = pointerIfNotEmpty(pull.URL)
	worktree.PRUpdatedAt = pointerTime(pull.UpdatedAt)
	worktree.LastPolledAt = pointerTimeValue(pull.DetailFetchedAt)
	worktree.ChecksDetail = decodeCheckDetails(pull.CIChecksJSON)
}

func clearWorkspaceProviderState(workspace *RawWorkspace) {
	workspace.ItemAuthor = nil
	workspace.ItemLastActivityAt = nil
	workspace.MRTitle = nil
	workspace.MRState = nil
	workspace.MRIsDraft = nil
	workspace.MRMergeQueued = nil
	workspace.MRCIStatus = nil
	workspace.MRReviewDecision = nil
	workspace.MRAdditions = nil
	workspace.MRDeletions = nil
	workspace.MRDeferredMergePending = nil
	workspace.MRAutoMergeEnabled = nil
	workspace.MRAutoMergeEnabledBy = nil
	workspace.MRMergeableState = nil
	workspace.MRCommentCount = nil
	workspace.MRChecks = nil
}

func enrichWorkspaceFromPull(workspace *RawWorkspace, pull *db.MergeRequest) {
	workspace.ItemAuthor = pointerIfNotEmpty(pull.Author)
	workspace.ItemLastActivityAt = pointerTime(pull.LastActivityAt)
	workspace.MRTitle = pointerIfNotEmpty(pull.Title)
	workspace.MRState = pointerIfNotEmpty(string(pull.State))
	workspace.MRIsDraft = &pull.IsDraft
	workspace.MRAdditions = pointerIfKnown(pull.Additions, pull.AdditionsKnown)
	workspace.MRDeletions = pointerIfKnown(pull.Deletions, pull.DeletionsKnown)
}

// enrichWorkspacePullStatus sets the status of the pull request a workspace
// shows status icons for: its own item, or the one pushed from it.
func enrichWorkspacePullStatus(workspace *RawWorkspace, pull *db.MergeRequest) {
	workspace.MRCIStatus = pointerIfNotEmpty(pull.CIStatus)
	workspace.MRReviewDecision = pointerIfNotEmpty(pull.ReviewDecision)
	workspace.MRMergeableState = pointerIfNotEmpty(pull.MergeableState)
	workspace.MRCommentCount = pointerIfNonzero(pull.CommentCount)
	workspace.MRChecks = decodeCheckDetails(pull.CIChecksJSON)
}

func enrichWorkspaceFromIssue(workspace *RawWorkspace, issue *db.Issue) {
	workspace.ItemAuthor = pointerIfNotEmpty(issue.Author)
	workspace.ItemLastActivityAt = pointerTime(issue.LastActivityAt)
	workspace.MRTitle = pointerIfNotEmpty(issue.Title)
	workspace.MRState = pointerIfNotEmpty(issue.State)
}

func pointerIfNotEmpty(value string) *string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return &value
}

func pointerIfNonzero(value int) *int {
	if value == 0 {
		return nil
	}
	return &value
}

func pointerIfKnown(value int, known bool) *int {
	if !known && value == 0 {
		return nil
	}
	return &value
}

func pointerTime(value time.Time) *string {
	if value.IsZero() {
		return nil
	}
	formatted := value.UTC().Format(time.RFC3339)
	return &formatted
}

func pointerTimeValue(value *time.Time) *string {
	if value == nil {
		return nil
	}
	return pointerTime(*value)
}

func decodeCheckDetails(raw string) []CheckDetail {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var checks []db.CICheck
	if err := json.Unmarshal([]byte(raw), &checks); err != nil {
		return nil
	}
	out := make([]CheckDetail, 0, len(checks))
	for _, check := range checks {
		out = append(out, CheckDetail{
			Name:       check.Name,
			Status:     strings.ToLower(check.Status),
			URL:        check.URL,
			Conclusion: strings.ToLower(check.Conclusion),
		})
	}
	return out
}
