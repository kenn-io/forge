package archive

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/kit/textcut"

	"go.kenn.io/forge/internal/archive/snapshot"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/platform"
)

type SnapshotOptions struct {
	Start, End       time.Time
	Repositories     []platform.RepoRef
	IssueScope       string
	PullRequestScope string
}

var ErrSnapshotScope = errors.New("snapshot repositories must belong to the configured cached inventory")

// Snapshot exports the configured cached inventory in one read transaction.
// It never starts sync, records hot views, or resolves identities with a provider.
func (s *Service) Snapshot(ctx context.Context, opts SnapshotOptions) (snapshot.ArchiveSnapshot, error) {
	return s.snapshot(ctx, opts, nil)
}

func (s *Service) snapshot(ctx context.Context, opts SnapshotOptions, afterCoverage func() error) (snapshot.ArchiveSnapshot, error) {
	start, end := opts.Start, opts.End
	result := snapshot.ArchiveSnapshot{ExportSchema: snapshot.Schema, Start: start.UTC(), End: end.UTC(), IssueScope: opts.IssueScope, PullRequestScope: opts.PullRequestScope, Repositories: []snapshot.SnapshotRepository{}, PullRequests: []snapshot.SnapshotPullRequest{}, Issues: []snapshot.SnapshotItem{}, Relations: []snapshot.SnapshotRelation{}}
	if opts.PullRequestScope != "" && opts.PullRequestScope != "recently_closed" {
		return result, errors.New("unsupported snapshot pull request scope")
	}
	if opts.IssueScope != "" && opts.IssueScope != "open" {
		return result, errors.New("unsupported snapshot issue scope")
	}
	if start.IsZero() || end.IsZero() || !start.Before(end) {
		return result, errors.New("snapshot start must precede end")
	}
	refs, err := s.configuredRepositories(ctx)
	if err != nil {
		return result, err
	}
	if len(refs) == 0 {
		return result, ErrEmptyReportScope
	}
	select {
	case s.snapshotSlots <- struct{}{}:
	case <-ctx.Done():
		return result, ctx.Err()
	}
	defer func() { <-s.snapshotSlots }()
	// Observe after the wait for a slot: the recently closed window ends at
	// this time, so an earlier one would drop pull requests closed meanwhile.
	result.ObservedAt = s.now().UTC()
	tx, err := s.db.ReadDB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback() }()
	selected := map[int64]bool{}
	for _, ref := range opts.Repositories {
		repo, err := db.LoadArchiveSnapshotRepository(ctx, tx, platformdb.DBRepoIdentity(ref))
		if err != nil {
			return result, err
		}
		if repo == nil {
			return result, ErrSnapshotScope
		}
		selected[repo.ID] = false
	}
	repos := map[int64]db.Repo{}
	repoIDs := []int64{}
	repoPositions := map[int64]int{}
	for _, ref := range refs {
		repo, err := db.LoadArchiveSnapshotRepository(ctx, tx, platformdb.DBRepoIdentity(ref))
		if err != nil {
			return result, err
		}
		if repo == nil {
			if len(selected) > 0 {
				continue
			}
			unresolved := snapshot.SnapshotRepository{ID: "unresolved:" + string(ref.Platform) + ":" + ref.Host + ":" + ref.RepoPath, Provider: string(ref.Platform), Host: ref.Host, Path: ref.RepoPath, SyncError: "Configured repository has no active cached identity"}
			unresolved.ProviderID, unresolved.BitbucketRepositoryUUID, unresolved.TangledRepositoryDID = ref.Key.Wire()
			result.Repositories = append(result.Repositories, unresolved)
			continue
		}
		if len(selected) > 0 {
			if _, ok := selected[repo.ID]; !ok {
				continue
			}
			selected[repo.ID] = true
		}
		if _, exists := repos[repo.ID]; exists {
			continue
		}
		repos[repo.ID] = *repo
		repoIDs = append(repoIDs, repo.ID)
		record := snapshot.SnapshotRepository{ID: snapshotRepositoryID(*repo), Provider: repo.Platform, Host: repo.PlatformHost, Path: repo.RepoPath, DefaultBranch: repo.DefaultBranch, LastSyncAt: repo.LastSyncCompletedAt, SyncError: repo.LastSyncError}
		record.ProviderID, record.BitbucketRepositoryUUID, record.TangledRepositoryDID = repo.Key.Wire()
		repoPositions[repo.ID] = len(result.Repositories)
		result.Repositories = append(result.Repositories, record)
	}
	for _, found := range selected {
		if !found {
			return result, ErrSnapshotScope
		}
	}
	coverage, err := db.LoadArchiveSnapshotCoverage(ctx, tx, repoIDs, result.ObservedAt)
	if err != nil {
		return result, err
	}
	s.overlayPauses(coverage)
	for _, row := range coverage {
		value := snapshot.SnapshotCoverage(reportCoverage(row))
		result.Repositories[repoPositions[row.RepoID]].Coverage = &value
	}
	if afterCoverage != nil {
		if err := afterCoverage(); err != nil {
			return result, err
		}
	}
	measurement, err := db.MeasureArchiveSnapshot(ctx, tx, repoIDs, start, end, opts.IssueScope == "open", opts.PullRequestScope == "recently_closed", result.ObservedAt)
	if err != nil {
		return result, err
	}
	maxRecords := s.snapshotRecordLimit()
	maxBytes := s.snapshotByteLimit()
	if measurement.Records > maxRecords || measurement.TextBytes > int64(maxBytes) {
		return snapshot.ArchiveSnapshot{}, snapshot.ErrTooLarge
	}
	items, err := db.LoadArchiveSnapshotItems(ctx, tx, repoIDs, start, end, opts.IssueScope == "open", opts.PullRequestScope == "recently_closed", result.ObservedAt)
	if err != nil {
		return result, err
	}
	mrIDs := []int64{}
	pullPositions := map[int64]int{}
	issueIDs := map[int64]string{}
	for _, row := range items {
		repo := repos[row.RepoID]
		bodyLimit := 8192
		if opts.PullRequestScope == "recently_closed" && row.Kind == "pull_request" && row.BodyClass == 1 {
			bodyLimit = maxBytes
		}
		body, cut := snapshotText(row.Body, bodyLimit)
		labels := []string{}
		if err := json.Unmarshal([]byte(row.LabelsJSON), &labels); err != nil {
			return result, fmt.Errorf("decode cached labels: %w", err)
		}
		slices.Sort(labels)
		labels = slices.Compact(labels)
		item := snapshot.SnapshotItem{ID: snapshotRepositoryID(repo) + ":" + row.Kind + ":" + strconv.Itoa(row.Number), RepositoryID: snapshotRepositoryID(repo), Number: row.Number, URL: row.URL, Title: row.Title, Author: row.Author, AuthorAssociation: row.AuthorAssociation, Body: body, BodyTruncated: cut, State: row.State, Labels: labels, CreatedAt: row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC(), DetailFetchedAt: row.DetailFetchedAt, Assignees: db.ParseUserNamesJSON(row.AssigneesJSON), LastActivityAt: new(row.LastActivityAt.UTC())}
		if row.Kind == "issue" {
			// Issues retain their cached close time.
			item.ClosedAt = row.ClosedAt
			issueIDs[row.ID] = item.ID
			result.Issues = append(result.Issues, item)
			continue
		}
		if row.State != "open" {
			item.ClosedAt = row.ClosedAt
			if row.State == "merged" && row.MergedAt != nil {
				item.ClosedAt = row.MergedAt
			}
		}
		mrIDs = append(mrIDs, row.ID)
		pullPositions[row.ID] = len(result.PullRequests)
		mergeStatusTimes := []*time.Time{row.CIObservedAt, row.MergeableStateObservedAt}
		if repo.Platform == string(platform.KindGitHub) {
			mergeStatusTimes = append(mergeStatusTimes, row.ReviewDecisionObservedAt)
		}
		mergeStatusObservedAt := minObservedAt(mergeStatusTimes)
		pull := snapshot.SnapshotPullRequest{SnapshotItem: item, Draft: row.Draft, HeadSHA: row.HeadSHA, HeadBranch: row.HeadBranch, BaseBranch: row.BaseBranch, ChangedFiles: row.FilesChanged, ReviewState: row.ReviewDecision, CheckState: row.CIStatus, MergeableState: row.MergeableState, RequestedReviewers: db.ParseUserNamesJSON(row.ReviewersJSON), MergeStatusObservedAt: mergeStatusObservedAt, Checks: []snapshot.SnapshotCheck{}, Reviews: []snapshot.SnapshotReview{}, Gaps: []string{}}
		if opts.PullRequestScope == "recently_closed" {
			if row.BodyClass == 2 {
				pull.Gaps = append(pull.Gaps, "contributor_classification_unknown")
			}
			if row.AuthorAccountType != nil && strings.EqualFold(*row.AuthorAccountType, "bot") && !strings.HasSuffix(strings.ToLower(pull.Author), "[bot]") {
				pull.Author += "[bot]"
			}
			if row.ReferenceIdentityUnknown {
				pull.Gaps = append(pull.Gaps, "reference_identity_unknown")
			}
			if row.CommentAuthorAssociationUnknown {
				pull.Gaps = append(pull.Gaps, "comment_author_association_unknown")
			}
		}
		if mergeStatusObservedAt == nil {
			pull.Gaps = append(pull.Gaps, "merge_status_observation_time_unknown")
		}
		if !row.HeadRepoIdentityStale {
			host := platform.PlatformHostIdentity(repo.CloneURL)
			base := platform.CloneRepoIdentity(repo.Platform, host, repo.CloneURL)
			head := platform.CloneRepoIdentity(repo.Platform, host, row.HeadRepoCloneURL)
			if base != "" && head != "" {
				pull.HeadInSameRepository = new(base == head)
			}
		}
		// Older storage cannot distinguish an observed zero from an omitted size.
		// Export positive observations and leave ambiguous zero counts unknown.
		if row.Additions > 0 {
			pull.Additions = new(row.Additions)
		}
		if row.Deletions > 0 {
			pull.Deletions = new(row.Deletions)
		}
		if row.ChecksJSON != "" {
			var checks []db.CICheck
			if err := json.Unmarshal([]byte(row.ChecksJSON), &checks); err != nil {
				pull.Gaps = append(pull.Gaps, "invalid_cached_checks")
			} else {
				for _, check := range checks {
					pull.Checks = append(pull.Checks, snapshot.SnapshotCheck{Name: check.Name, Status: check.Status, Conclusion: check.Conclusion, URL: check.URL})
				}
			}
		}
		result.PullRequests = append(result.PullRequests, pull)
	}
	reviews, err := db.LoadArchiveSnapshotReviews(ctx, tx, mrIDs)
	if err != nil {
		return result, err
	}
	for _, row := range reviews {
		pull := &result.PullRequests[pullPositions[row.MergeRequestID]]
		body, cut := snapshotText(row.Body, 2048)
		pull.Reviews = append(pull.Reviews, snapshot.SnapshotReview{ID: pull.ID + "/review/" + url.QueryEscape(row.Key), Author: row.Author, AuthorAssociation: row.AuthorAssociation, Body: body, BodyTruncated: cut, State: row.State, URL: row.URL, CreatedAt: row.CreatedAt.UTC()})
	}
	links, err := db.LoadArchiveSnapshotReferences(ctx, tx, repoIDs, mrIDs)
	if err != nil {
		return result, err
	}
	for _, link := range links {
		pull := &result.PullRequests[pullPositions[link.MergeRequestID]]
		issueID, ok := issueIDs[link.IssueID]
		if !ok {
			if !slices.Contains(pull.Gaps, "unresolved_issue_reference") {
				pull.Gaps = append(pull.Gaps, "unresolved_issue_reference")
			}
			continue
		}
		result.Relations = append(result.Relations, snapshot.SnapshotRelation{SourceID: pull.ID, TargetID: issueID, Kind: "linked_issue", EvidenceID: issueID + "/reference/" + url.QueryEscape(link.EventKey), URL: link.URL, ObservedAt: link.ObservedAt.UTC()})
	}
	if opts.PullRequestScope == "recently_closed" {
		lifecycle, err := db.LoadArchiveSnapshotLifecycle(ctx, tx, mrIDs)
		if err != nil {
			return result, err
		}
		for _, row := range lifecycle {
			pull := &result.PullRequests[pullPositions[row.MergeRequestID]]
			terminal := pull.ClosedAt
			switch row.Kind {
			case "reopened":
				pull.ClosedBy = nil
			case pull.State:
				pull.ClosedBy = nil
				if terminal != nil && row.OccurredAt.Equal(*terminal) && row.Actor != "" {
					pull.ClosedBy = new(row.Actor)
				}
			}
		}
		for i := range result.PullRequests {
			pull := &result.PullRequests[i]
			if pull.DetailFetchedAt == nil || pull.UpdatedAt.After(*pull.DetailFetchedAt) {
				pull.Gaps = append(pull.Gaps, "activity_incomplete")
			}
			if pull.State != "open" && pull.ClosedBy == nil {
				pull.Gaps = append(pull.Gaps, "closer_unknown")
			}
		}
		activity, err := db.LoadArchiveSnapshotActivity(ctx, tx, mrIDs)
		if err != nil {
			return result, err
		}
		authorIDs := map[int64]int64{}
		maintainerIDs := map[int64]int64{}
		for _, row := range activity {
			pull := &result.PullRequests[pullPositions[row.MergeRequestID]]
			if row.Class == "unknown" {
				laterThan := func(action *snapshot.SnapshotAction, id int64) bool {
					return action == nil || row.OccurredAt.After(action.OccurredAt) || (row.OccurredAt.Equal(action.OccurredAt) && row.ID > id)
				}
				if laterThan(pull.LastAuthorAction, authorIDs[row.MergeRequestID]) || laterThan(pull.LastMaintainerAction, maintainerIDs[row.MergeRequestID]) {
					pull.Gaps = append(pull.Gaps, "actor_role_unknown")
				}
				continue
			}
			action := &snapshot.SnapshotAction{Kind: row.Kind, Actor: row.Actor, OccurredAt: row.OccurredAt.UTC()}
			if row.Class == "author" {
				pull.LastAuthorAction = action
				authorIDs[row.MergeRequestID] = row.ID
			} else {
				pull.LastMaintainerAction = action
				maintainerIDs[row.MergeRequestID] = row.ID
			}
		}
		comments, refs, err := db.LoadArchiveSnapshotPullEvidence(ctx, tx, repoIDs, mrIDs, result.ObservedAt)
		if err != nil {
			return result, err
		}
		for _, row := range comments {
			pull := &result.PullRequests[pullPositions[row.MergeRequestID]]
			body, cut := snapshotText(row.Body, maxBytes)
			pull.Comments = append(pull.Comments, snapshot.SnapshotComment{ID: pull.ID + "/comment/" + url.QueryEscape(row.Key), Author: row.Author, AuthorAssociation: row.AuthorAssociation, Body: body, BodyTruncated: cut, URL: row.URL, CreatedAt: row.CreatedAt.UTC()})
		}
		for _, ref := range refs {
			repoID := snapshotRepositoryID(ref.TargetRepo)
			sourceRepoID := repoID
			if ref.SourceProviderID > 0 {
				repo := ref.TargetRepo
				repo.Key = platform.RepositoryIDKey(ref.SourceProviderID)
				sourceRepoID = snapshotRepositoryID(repo)
			}
			sourceID := sourceRepoID + ":pull_request:" + strconv.Itoa(ref.SourceNumber)
			targetID := repoID + ":pull_request:" + strconv.Itoa(ref.TargetNumber)
			result.Relations = append(result.Relations, snapshot.SnapshotRelation{SourceID: sourceID, TargetID: targetID, Kind: "pull_request_reference", EvidenceID: targetID + "/reference/" + url.QueryEscape(ref.Key), URL: ref.URL, ObservedAt: ref.ObservedAt.UTC()})
		}
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return result, err
	}
	if len(encoded) > maxBytes {
		return snapshot.ArchiveSnapshot{}, snapshot.ErrTooLarge
	}
	if err := tx.Commit(); err != nil {
		return snapshot.ArchiveSnapshot{}, err
	}
	return result, nil
}

func snapshotRepositoryID(repo db.Repo) string {
	return strings.Join([]string{url.QueryEscape(repo.Platform), url.QueryEscape(repo.PlatformHost), url.QueryEscape(repo.Key.String())}, ":")
}

// minObservedAt returns the earliest of the given observation times, or nil
// if the input is empty or any of them is unknown: one missing counted time
// makes the combined time unknown. Computed in Go rather than SQL min(),
// which has no stable DATETIME decltype for a computed column.
func minObservedAt(times []*time.Time) *time.Time {
	if len(times) == 0 {
		return nil
	}
	var earliest time.Time
	for i, t := range times {
		if t == nil {
			return nil
		}
		if i == 0 || t.Before(earliest) {
			earliest = *t
		}
	}
	return new(earliest.UTC())
}

func snapshotText(value string, limit int) (string, bool) {
	cut := textcut.PrefixBytes(value, limit)
	return cut, len(cut) < len(value)
}
