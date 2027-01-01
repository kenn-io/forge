package github

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"

	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/internal/telemetry"

	gh "github.com/google/go-github/v93/github"
	"go.kenn.io/forge/internal/cistate"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

// fetchMRDetail performs a full detail fetch for a single MR:
// GetPullRequest, refreshTimeline, refreshCIStatus. Returns the
// number of API calls made.
func (s *Syncer) fetchMRDetail(
	ctx context.Context,
	repo RepoRef,
	repoID int64,
	number int,
) (int, error) {
	removed, err := s.removedUpstreamForLiveSync(
		ctx, repoID, db.ArchiveItemTypeMergeRequest, number,
	)
	if err != nil {
		return 0, fmt.Errorf("check PR #%d visibility: %w", number, err)
	}
	if removed {
		return 0, nil
	}
	calls, err := s.fetchMRDetailWithRouteFence(
		ctx, repo, repoID, number,
	)
	if errors.Is(err, db.ErrRepositoryIdentityChanged) {
		return calls, nil
	}
	s.refreshMergeQueueAfterDetailSync(ctx, repo, repoID, number, &err)
	s.refreshMergeBypassAfterDetailSync(ctx, repo, repoID, number, &err)
	return calls, err
}

func (s *Syncer) fetchMRDetailWithRouteFence(
	ctx context.Context,
	repo RepoRef,
	repoID int64,
	number int,
) (int, error) {
	ctx = withCloneRepositoryIdentity(ctx, repo)
	calls := 0
	mrReader, err := s.mergeRequestReaderFor(repo)
	if err != nil {
		return calls, fmt.Errorf("resolve merge request reader for %s/%s: %w", repo.Owner, repo.Name, err)
	}
	if _, ok := mrReader.(interface {
		GetGitHubPullRequest(context.Context, platform.RepoRef, int) (*gh.PullRequest, platform.MergeRequest, error)
	}); !ok {
		return s.fetchProviderMRDetail(
			ctx, mrReader, repo, repoID, number,
		)
	}

	client, err := s.clientFor(repo)
	if err != nil {
		return calls, fmt.Errorf("resolve client for %s/%s: %w", repo.Owner, repo.Name, err)
	}
	existing, err := s.db.GetMergeRequestByRepoIDAndNumber(
		ctx, repoID, number,
	)
	if err != nil {
		return calls, fmt.Errorf(
			"get existing MR #%d: %w", number, err,
		)
	}

	requestedAt := s.nowUTC()
	fullPR, newETag, notModified, err := s.getPullRequestForDetail(
		ctx, client, repo, number,
	)
	calls++
	// Route fetch failures and detected transfers through the canonical
	// lookup classification so removed, inaccessible, and moved items
	// surface typed outcomes instead of generic upstream failures.
	if provider, ok := mrReader.(*platformgithub.Provider); ok {
		if outcomeErr := provider.MergeRequestLookupOutcomeError(
			ctx, platformRepoRef(repo), number, fullPR, err,
		); outcomeErr != nil {
			return calls, fmt.Errorf("get full PR #%d: %w", number, outcomeErr)
		}
	}
	if err == nil && fullPR == nil {
		if notModified && existing != nil {
			return s.markUnchangedMRDetailFetched(
				ctx, repo, repoID, number, existing, calls,
			)
		}
		err = errors.New("client returned nil pull request")
	}
	if err != nil {
		return calls, fmt.Errorf(
			"get full PR #%d: %w", number, err,
		)
	}
	normalized, err := NormalizePR(repoID, fullPR)
	if err != nil {
		return calls, fmt.Errorf("normalize full PR #%d: %w", number, err)
	}
	normalized.MergeableStateObservedAt = &requestedAt
	preserveMergeableStateIfOmitted(normalized, existing)
	// The REST pull request carries no review decision or CI state. Keep the
	// stored values until the timeline and CI refreshes below re-observe
	// them, so a failed refresh does not leave them cleared.
	CarryMergeRequestDerivedFields(normalized, existing)

	if normalized.Author != "" &&
		normalized.AuthorDisplayName == "" {
		if name, ok := s.resolveDisplayName(
			ctx, client, repo, normalized.Author,
		); ok {
			normalized.AuthorDisplayName = name
		}
		calls++ // GetUser
	}

	// The diff below and commit liveness read the head and base from the
	// clone. Liveness runs first in the parent snapshot when it closes the MR.
	headSHA := normalized.PlatformHeadSHA
	baseSHA := normalized.PlatformBaseSHA
	cloneReady := false
	if s.clones != nil && !s.defersDownload(ctx, repo) {
		if cloneErr := s.ensureCloneHasCommits(ctx, repo, headSHA, baseSHA); cloneErr != nil {
			if !isReportedGitAccessFailure(cloneErr) {
				slog.Warn("detail drain: bare clone failed",
					"repo", repo.Owner+"/"+repo.Name,
					"err", cloneErr,
				)
			}
		} else {
			cloneReady = true
		}
	}
	mrID, revision, accepted, err := s.CommitMergeRequestParentSnapshot(
		ctx, repo, normalized,
	)
	if err != nil {
		return calls, fmt.Errorf(
			"upsert MR #%d: %w", number, err,
		)
	}
	if !accepted {
		return calls, nil
	}

	// Diff SHAs if clone available.
	cloneRepoHost := repo.PlatformHost
	if cloneRepoHost == "" {
		cloneRepoHost = "github.com"
	}
	if cloneReady && headSHA != "" && baseSHA != "" {
		mb, mbErr := s.clones.MergeBase(
			ctx, string(repoPlatform(repo)), cloneRepoHost, repo.Owner,
			repo.Name, baseSHA, headSHA,
		)
		if mbErr != nil {
			slog.Warn("merge-base computation failed",
				"repo", repo.Owner+"/"+repo.Name,
				"number", number, "err", mbErr,
			)
		} else {
			diffApplied, dbErr := s.db.UpdateDiffSHAsSnapshot(
				ctx, mrID, revision, headSHA, baseSHA,
				headSHA, baseSHA, mb,
			)
			if dbErr != nil {
				slog.Warn("update diff SHAs failed",
					"repo", repo.Owner+"/"+repo.Name,
					"number", number, "err", dbErr,
				)
			} else if !diffApplied {
				return calls, nil
			}
		}
	}

	timelineErr := s.refreshTimeline(
		ctx, repo, mrID, revision, number,
		livenessHeadForRound(normalized, existing),
	)
	// Timeline = 4 base calls; review-thread sync is handled inside it.
	calls += 4
	if errors.Is(timelineErr, errParentSnapshotAdvanced) {
		return calls, nil
	}
	if _, err := s.persistMergedTransitionEvent(ctx, mrID, revision, fullPR, normalized.MergedAt); err != nil {
		return calls, errors.Join(timelineErr, fmt.Errorf("persist merged lifecycle event for MR #%d: %w", number, err))
	}

	ciHeadSHA := ""
	if fullPR.GetHead() != nil {
		ciHeadSHA = fullPR.GetHead().GetSHA()
	}
	ciApplied, err := s.refreshCIStatusSnapshot(
		ctx, repo, mrID, revision, normalized,
	)
	calls += ciRefreshCalls
	if err != nil {
		return calls, errors.Join(timelineErr, err)
	}
	if !ciApplied {
		return calls, timelineErr
	}

	// Refresh workflow approval state so the DB-only detail GET
	// can render the Approve workflows button without a foreground
	// sync. Same path as syncMRForRepo, but the budgeted detail
	// drain needs to count this call too.
	approvalApplied, approvalCalls := s.refreshWorkflowApproval(
		ctx, repo, repoID, number, ciHeadSHA, fullPR, normalized,
	)
	calls += approvalCalls
	if !approvalApplied || timelineErr != nil {
		return calls, timelineErr
	}

	// Determine whether CI had pending checks for scoring by
	// reading the DB row that refreshCIStatus just wrote. Use
	// cistate.HasPending (checks individual statuses) rather than the
	// aggregate CIStatus, which becomes "failure" when any check
	// fails even if others are still running.
	pending := false
	freshMR, freshErr := s.db.GetMergeRequestByRepoIDAndNumber(
		ctx, repoID, number,
	)
	if freshErr == nil && freshMR != nil {
		pending = cistate.HasPending(freshMR.CIChecksJSON)
	}

	detailApplied, err := s.db.MarkMergeRequestDetailFetchedSnapshot(
		ctx, mrID, revision, pending, nil,
	)
	if err != nil {
		return calls, fmt.Errorf(
			"mark detail fetched for MR #%d: %w", number, err,
		)
	}
	if !detailApplied {
		return calls, nil
	}

	// Fire onMRSynced hook.
	if s.onMRSynced != nil {
		fresh, fErr := s.db.GetMergeRequestByRepoIDAndNumber(
			ctx, repoID, number,
		)
		if fErr != nil {
			slog.Warn("get MR for onMRSynced hook failed",
				"repo", repo.Owner+"/"+repo.Name,
				"number", number, "err", fErr,
			)
		} else {
			s.onMRSynced(repo.Owner, repo.Name, fresh)
		}
	}

	if newETag != "" {
		if err := s.db.UpsertHTTPEtag(
			ctx, string(repoPlatform(repo)), repoHost(repo), repo.Owner, repo.Name,
			"pull_request", number, newETag,
		); err != nil {
			slog.Warn("persist pull request ETag failed",
				"repo", repo.Owner+"/"+repo.Name,
				"number", number,
				"err", err,
			)
		}
	}

	return calls, nil
}

func (s *Syncer) getPullRequestForDetail(
	ctx context.Context,
	client Client,
	repo RepoRef,
	number int,
) (*gh.PullRequest, string, bool, error) {
	conditional, ok := client.(conditionalPullRequestGetter)
	if !ok {
		pr, err := client.GetPullRequest(ctx, repo.Owner, repo.Name, number)
		return pr, "", false, err
	}

	etag, err := s.db.GetHTTPEtag(
		ctx, string(repoPlatform(repo)), repoHost(repo),
		repo.Owner, repo.Name, "pull_request", number,
	)
	if err != nil {
		slog.Warn("load pull request ETag failed",
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
			"err", err,
		)
		pr, err := client.GetPullRequest(ctx, repo.Owner, repo.Name, number)
		return pr, "", false, err
	}
	return conditional.GetPullRequestIfChanged(
		ctx, repo.Owner, repo.Name, number, etag,
	)
}

func (s *Syncer) markUnchangedMRDetailFetched(
	ctx context.Context,
	repo RepoRef,
	repoID int64,
	number int,
	existing *db.MergeRequest,
	calls int,
) (int, error) {
	var timelineErr error
	if existing.DetailFetchedAt == nil {
		timelineErr = s.refreshTimeline(ctx, repo, existing.ID, existing.SnapshotRevision, number, livenessHeadForRound(existing, existing))
		calls += 4
		if errors.Is(timelineErr, errParentSnapshotAdvanced) {
			return calls, nil
		}
	} else {
		// A parent 304 does not cover edited/deleted comments. Once a detail
		// check is admitted, check comments too before advancing freshness.
		if existing.State == "open" {
			client, err := s.clientFor(repo)
			if err != nil {
				return calls, err
			}
			comments, err := s.listCommentsForRefresh(ctx, client, repo, number, existing.CommentCount)
			calls++
			if err != nil && !platformgithub.IsNotModified(err) {
				return calls, err
			}
			if err == nil {
				if err := s.persistPRComments(ctx, repo, existing, comments); err != nil {
					client.InvalidateListETagsForRepo(repo.Owner, repo.Name, "comments")
					return calls, err
				}
			}
		}
		if err := s.refreshStoredPRCommentVisibility(
			ctx, repo, existing.ID, existing.SnapshotRevision, number,
		); err != nil {
			if errors.Is(err, errParentSnapshotAdvanced) {
				return calls, nil
			}
			return calls, err
		}
		if fetcher := s.fetcherForContext(ctx, repo); fetcher != nil && s.graphQLReadAllowed(ctx, repo, fetcher) {
			threadCalls, err := s.syncProviderMRReviewThreads(
				ctx, repo, existing.ID, number, existing.SnapshotRevision, true,
			)
			calls += threadCalls
			if err != nil {
				if errors.Is(err, errParentSnapshotAdvanced) {
					return calls, nil
				}
				return calls, err
			}
		} else {
			markSyncDegraded(ctx)
		}
	}
	pending := existing.CIHadPending
	if (existing.CIHadPending || cistate.RulesUnread(existing) || cistate.HasWorkflowRun(existing.CIChecksJSON)) &&
		existing.PlatformHeadSHA != "" {
		ciApplied, err := s.refreshCIStatusSnapshot(
			ctx, repo, existing.ID, existing.SnapshotRevision, existing,
		)
		calls += ciRefreshCalls
		if err != nil {
			return calls, errors.Join(timelineErr, err)
		}
		if !ciApplied {
			return calls, timelineErr
		}
		fresh, err := s.db.GetMergeRequestByRepoIDAndNumber(ctx, repoID, number)
		if err == nil && fresh != nil {
			pending = cistate.HasPending(fresh.CIChecksJSON)
		}
	}
	if timelineErr != nil {
		return calls, timelineErr
	}
	// Unchanged rounds have no dataset commit of their own, so commit
	// liveness travels with the detail-fetched marker under the same
	// revision guard instead. The round is unchanged, so no state
	// transition is possible here.
	metadataUpdates := s.computeCommitLiveness(
		ctx, repo, existing.ID, livenessHeadForRound(existing, existing), nil,
	)
	detailApplied, err := s.db.MarkMergeRequestDetailFetchedSnapshot(
		ctx, existing.ID, existing.SnapshotRevision, pending,
		metadataUpdates,
	)
	if err != nil {
		return calls, fmt.Errorf("mark unchanged detail fetched for MR #%d: %w", number, err)
	}
	if !detailApplied {
		return calls, nil
	}
	s.notifyMRDetailSynced(ctx, repo, repoID, number)
	return calls, nil
}

func (s *Syncer) fetchProviderMRDetail(
	ctx context.Context,
	reader platform.MergeRequestReader,
	repo RepoRef,
	repoID int64,
	number int,
) (int, error) {
	calls := 0
	requestedAt := s.nowUTC()
	mr, loadEvents, err := getProviderMRWithEvents(ctx, reader, platformRepoRef(repo), number)
	calls++
	if err != nil {
		return calls, fmt.Errorf(
			"get full MR #%d: %w", number,
			s.classifyProviderItemLookupError(ctx, repo, err),
		)
	}

	normalized := platformdb.DBMergeRequest(repoID, mr)
	normalized.MergeableStateObservedAt = &requestedAt
	existing, err := s.db.GetMergeRequestByRepoIDAndNumber(
		ctx, repoID, number,
	)
	if err != nil {
		return calls, fmt.Errorf(
			"get existing MR #%d: %w", number, err,
		)
	}
	preserveMergeableStateIfOmitted(normalized, existing)
	if existing != nil && mr.ReviewDecisionUnknown && normalized.State != db.MergeRequestStateOpen {
		normalized.ReviewDecision = existing.ReviewDecision
		normalized.ReviewDecisionObservedAt = existing.ReviewDecisionObservedAt
	}
	// The detail response carries at most a pipeline-only CI status without
	// checks. Keep the stored CI state until the CI-check fetch below
	// replaces it, so a failed or unsupported fetch does not overwrite it.
	carryCIStateOnSameHead(normalized, existing)

	// Commit liveness reads the head's ancestry from the clone, first in the
	// parent snapshot when it closes the MR and then in the extras below.
	livenessHead := livenessHeadForRound(normalized, existing)
	if s.clones != nil && livenessHead != "" {
		if cloneErr := s.ensureCloneHasCommits(
			ctx, repo, livenessHead,
		); cloneErr != nil && !isReportedGitAccessFailure(cloneErr) {
			slog.Warn("detail drain: bare clone failed",
				"repo", repo.Owner+"/"+repo.Name,
				"err", cloneErr,
			)
		}
	}
	mrID, revision, accepted, err := s.CommitMergeRequestParentSnapshot(
		ctx, repo, normalized,
	)
	if err != nil {
		return calls, fmt.Errorf(
			"upsert MR #%d: %w", number, err,
		)
	}
	if !accepted {
		return calls, nil
	}

	detailCalls, pending, err := s.syncProviderMRDetailExtras(
		ctx, loadEvents, repo, mrID, number, revision, normalized.PlatformHeadSHA,
		livenessHead,
	)
	calls += detailCalls
	if err != nil {
		if errors.Is(err, errParentSnapshotAdvanced) {
			return calls, nil
		}
		return calls, err
	}
	if _, err := s.persistMergedActorEvent(ctx, mrID, revision, mr.MergedBy, normalized.MergedAt); err != nil {
		return calls, fmt.Errorf("persist merged lifecycle event for MR #%d: %w", number, err)
	}

	detailApplied, err := s.db.MarkMergeRequestDetailFetchedSnapshot(
		ctx, mrID, revision, pending, nil,
	)
	if err != nil {
		return calls, fmt.Errorf("mark detail fetched for MR #%d: %w", number, err)
	}
	if !detailApplied {
		return calls, nil
	}

	if s.onMRSynced != nil {
		fresh, fErr := s.db.GetMergeRequestByRepoIDAndNumber(ctx, repoID, number)
		if fErr != nil {
			slog.Warn("get MR for onMRSynced hook failed",
				"repo", repo.Owner+"/"+repo.Name,
				"number", number, "err", fErr,
			)
		} else {
			s.onMRSynced(repo.Owner, repo.Name, fresh)
		}
	}

	return calls, nil
}

func getProviderMRWithEvents(
	ctx context.Context, reader platform.MergeRequestReader, ref platform.RepoRef, number int,
) (platform.MergeRequest, platform.MergeRequestEventLoader, error) {
	if combined, ok := reader.(interface {
		GetMergeRequestWithEvents(context.Context, platform.RepoRef, int) (platform.MergeRequest, platform.MergeRequestEventLoader, error)
	}); ok {
		return combined.GetMergeRequestWithEvents(ctx, ref, number)
	}
	mr, err := reader.GetMergeRequest(ctx, ref, number)
	return mr, func(ctx context.Context) ([]platform.MergeRequestEvent, []string, error) {
		if reviewerReader, ok := reader.(platform.MergeRequestReviewerEventReader); ok {
			return reviewerReader.ListMergeRequestEventsWithReviewers(ctx, ref, number)
		}
		events, err := reader.ListMergeRequestEvents(ctx, ref, number)
		return events, nil, err
	}, err
}

func (s *Syncer) syncProviderMRDetailExtras(
	ctx context.Context,
	loadEvents platform.MergeRequestEventLoader,
	repo RepoRef,
	mrID int64,
	number int,
	expectedRevision int64,
	headSHA string,
	livenessHeadSHA string,
) (int, bool, error) {
	calls := 0
	events, requestedReviewers, err := loadEvents(ctx)
	calls++
	if err != nil && !errors.Is(err, platform.ErrUnsupportedCapability) {
		return calls, false, fmt.Errorf("list MR events for #%d: %w", number, err)
	}
	if err == nil {
		dbEvents := make([]db.MREvent, 0, len(events))
		comments := make([]db.MREvent, 0, len(events))
		reviews := make([]db.MREvent, 0, len(events))
		commitOrderer, orderErr := s.commitOrderAssigner(ctx, mrID)
		if orderErr != nil {
			return calls, false, fmt.Errorf("load commit order for MR #%d: %w", number, orderErr)
		}
		commitListOrder := 0
		for _, event := range events {
			dbEvent := platformdb.DBMREvent(mrID, event)
			if dbEvent.EventType == "commit" {
				commitListOrder++
				commitOrderer.apply(&dbEvent, commitListOrder)
			}
			switch dbEvent.EventType {
			case "issue_comment":
				comments = append(comments, dbEvent)
			case "review":
				reviews = append(reviews, dbEvent)
			default:
				dbEvents = append(dbEvents, dbEvent)
			}
		}
		dbEvents, err = s.filterDuplicateMergedLifecycleEvents(ctx, mrID, dbEvents)
		if err != nil {
			return calls, false, fmt.Errorf("dedupe merged lifecycle events for MR #%d: %w", number, err)
		}
		applied, commitErr := s.commitMergeRequestDatasets(
			ctx, repo, mrID, number, expectedRevision,
			comments, true,
			reviews,
			nil, nil, false, dbEvents, nil,
			livenessHeadSHA,
		)
		if commitErr != nil {
			return calls, false, fmt.Errorf("replace provider MR events for #%d: %w", number, commitErr)
		}
		if applied && requestedReviewers != nil {
			applied, err = s.db.UpdateMergeRequestReviewersSnapshot(ctx, mrID, expectedRevision, requestedReviewers)
			if err != nil {
				return calls, false, fmt.Errorf("store requested reviewers for MR #%d: %w", number, err)
			}
		}
		if !applied {
			return calls, false, errParentSnapshotAdvanced
		}
	}

	reviewThreadCalls, err := s.syncProviderMRReviewThreads(ctx, repo, mrID, number, expectedRevision, false)
	calls += reviewThreadCalls
	if err != nil {
		return calls, false, fmt.Errorf("sync review threads for MR #%d: %w", number, err)
	}

	pending := false
	if headSHA == "" {
		return calls, pending, nil
	}
	ciReader, err := s.ciReaderFor(repo)
	if err != nil {
		if errors.Is(err, platform.ErrUnsupportedCapability) {
			return calls, pending, nil
		}
		return calls, false, fmt.Errorf("resolve CI reader for %s/%s: %w", repo.Owner, repo.Name, err)
	}
	ciRequestedAt := s.nowUTC()
	checks, err := listMergeRequestCIChecks(ctx, ciReader, repo, number, headSHA)
	calls++
	if errors.Is(err, platform.ErrUnsupportedCapability) {
		return calls, pending, nil
	}
	s.observeSync(ctx, repo, telemetry.SyncSourceChecks, err)
	if err != nil {
		return calls, false, fmt.Errorf("list CI checks for MR #%d: %w", number, err)
	}
	dbChecks := platformdb.DBCIChecks(checks)
	if dbChecks == nil {
		dbChecks = []db.CICheck{}
	}
	ciJSON, err := json.Marshal(dbChecks)
	if err != nil {
		return calls, false, fmt.Errorf("encode CI checks for MR #%d: %w", number, err)
	}
	ci, ciApplied, err := s.db.UpdateMergeRequestCISnapshot(ctx, mrID, expectedRevision, s.applyCI(cistate.Read{
		Status: cistate.Status(dbChecks), ChecksJSON: string(ciJSON), At: ciRequestedAt, Full: true,
	}))
	if err != nil {
		return calls, false, fmt.Errorf("update CI status for MR #%d: %w", number, err)
	}
	if !ciApplied {
		return calls, false, errParentSnapshotAdvanced
	}
	pending = cistate.HasPending(ci.ChecksJSON)
	return calls, pending, nil
}

func (s *Syncer) syncProviderMRReviewThreads(
	ctx context.Context,
	repo RepoRef,
	mrID int64,
	number int,
	expectedRevision int64,
	preserveOnReadFailure bool,
) (int, error) {
	read := s.readProviderMRReviewThreads(ctx, repo, number)
	if read.requested && read.err != nil && preserveOnReadFailure {
		logSyncFailure(ctx, slog.LevelWarn, "current PR review-thread visibility fetch failed; preserving stored state", read.err,
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
		)
		return 1, nil
	}
	calls := 0
	if read.requested {
		calls = 1
	}
	return calls, s.commitProviderMRReviewThreads(ctx, repo, mrID, number, expectedRevision, read)
}

// reviewThreadRead is one answer about a pull request's review threads.
// requested is false when the provider has none to read or the reader could not
// be resolved, so no request was made.
type reviewThreadRead struct {
	threads   []platform.MergeRequestReviewThread
	requested bool
	err       error
}

func (s *Syncer) readProviderMRReviewThreads(ctx context.Context, repo RepoRef, number int) reviewThreadRead {
	caps, err := s.clients.Capabilities(repoPlatform(repo), repoHost(repo))
	if errors.Is(err, platform.ErrUnsupportedCapability) {
		return reviewThreadRead{}
	}
	if err != nil {
		return reviewThreadRead{err: err}
	}
	if !caps.ReadReviewThreads {
		return reviewThreadRead{}
	}
	reader, err := s.clients.MergeRequestReviewThreadReader(repoPlatform(repo), repoHost(repo))
	if err != nil {
		return reviewThreadRead{err: err}
	}
	threads, err := reader.ListMergeRequestReviewThreads(ctx, platformRepoRef(repo), number)
	return reviewThreadRead{threads: threads, requested: true, err: err}
}

func (s *Syncer) commitProviderMRReviewThreads(
	ctx context.Context,
	repo RepoRef,
	mrID int64,
	number int,
	expectedRevision int64,
	read reviewThreadRead,
) error {
	if read.err != nil || !read.requested {
		return read.err
	}
	events, dbThreads := platformdb.DBReviewThreads(read.threads)
	applied, err := s.commitMergeRequestDatasets(
		ctx, repo, mrID, number, expectedRevision,
		nil, false, nil, events, dbThreads, true, nil, nil, "",
	)
	if err != nil {
		return err
	}
	if !applied {
		return errParentSnapshotAdvanced
	}
	return nil
}

// refreshTimeline fetches comments, reviews, and commits for a PR and
// updates its derived fields (ReviewDecision, CommentCount, LastActivityAt, CIStatus).
func (s *Syncer) refreshTimeline(
	ctx context.Context,
	repo RepoRef,
	mrID int64,
	expectedRevision int64,
	number int,
	livenessHeadSHA string,
) error {
	client, err := s.clientFor(repo)
	if err != nil {
		return fmt.Errorf("resolve client for %s/%s: %w", repo.Owner, repo.Name, err)
	}

	// No read here needs another's answer, so they share one round trip.
	// Failures are then handled in a fixed order, whichever came first.
	var (
		comments           []*gh.IssueComment
		reviews            []*gh.PullRequestReview
		commits            []*gh.RepositoryCommit
		timelineEvents     []platformgithub.PullRequestTimelineEvent
		threads            reviewThreadRead
		observedVisibility map[int64]platformgithub.CommentVisibility
		providerDecision   string
		providerObserved   bool

		commentsErr, reviewsErr, commitsErr, timelineErr error
	)
	requestedAt := s.nowUTC()
	s.readTogether(ctx, func(ctx context.Context) {
		comments, commentsErr = client.ListIssueComments(ctx, repo.Owner, repo.Name, number)
	}, func(ctx context.Context) {
		reviews, reviewsErr = client.ListReviews(ctx, repo.Owner, repo.Name, number)
	}, func(ctx context.Context) {
		commits, commitsErr = client.ListCommits(ctx, repo.Owner, repo.Name, number)
	}, func(ctx context.Context) {
		timelineEvents, timelineErr = client.ListPullRequestTimelineEvents(ctx, repo.Owner, repo.Name, number)
	}, func(ctx context.Context) {
		observedVisibility, providerDecision, providerObserved = s.currentPRCommentVisibility(ctx, repo, number)
	}, func(ctx context.Context) {
		threads = s.readProviderMRReviewThreads(ctx, repo, number)
	})
	if commentsErr != nil {
		return fmt.Errorf("list comments for MR #%d: %w", number, commentsErr)
	}
	if reviewsErr != nil {
		return fmt.Errorf("list reviews for MR #%d: %w", number, reviewsErr)
	}
	if commitsErr != nil {
		return fmt.Errorf("list commits for MR #%d: %w", number, commitsErr)
	}
	if timelineErr != nil {
		if disabledErr := repositoryFeatureDisabledError(
			repo, platform.RepositoryFeatureMergeRequests, timelineErr,
		); disabledErr != nil {
			return disabledErr
		}
		logSyncFailure(ctx, slog.LevelWarn, "timeline event fetch failed during timeline refresh", timelineErr,
			"repo", repo.Owner+"/"+repo.Name,
			"number", number,
		)
		timelineEvents = nil
	}

	commentEvents := make([]db.MREvent, 0, len(comments))
	reviewEvents := make([]db.MREvent, 0, len(reviews))
	var events []db.MREvent
	commitOrderer, err := s.commitOrderAssigner(ctx, mrID)
	if err != nil {
		return fmt.Errorf("load commit order for MR #%d: %w", number, err)
	}
	commentVisibility, err := s.storedPRCommentVisibility(ctx, mrID)
	if err != nil {
		return fmt.Errorf("load stored comment visibility for MR #%d: %w", number, err)
	}
	if providerObserved {
		commentVisibility = observedVisibility
	}
	for _, c := range comments {
		commentEvents = append(commentEvents, NormalizeCommentEventWithVisibility(
			mrID, c, commentVisibility[c.GetID()],
		))
	}
	for _, r := range reviews {
		reviewEvents = append(reviewEvents, NormalizeReviewEvent(mrID, r))
	}
	for i, c := range commits {
		event := NormalizeCommitEvent(mrID, c)
		commitOrderer.apply(&event, i+1)
		events = append(events, event)
	}
	for _, timelineEvent := range timelineEvents {
		event := NormalizeTimelineEvent(mrID, timelineEvent)
		if event == nil {
			continue
		}
		events = append(events, *event)
	}
	events, err = s.filterDuplicateMergedLifecycleEvents(ctx, mrID, events)
	if err != nil {
		return fmt.Errorf("dedupe merged lifecycle events for MR #%d: %w", number, err)
	}

	// The review list does not show how many approvals the rules require, so
	// GitHub's own decision wins when the query returned one. A null decision
	// means GitHub enforces none, and the complete review list decides.
	reviewDecision, reviewDecisionObservedAt := DeriveReviewDecision(reviews), &requestedAt
	if decision, authoritative := mapGraphQLReviewDecision(providerDecision); providerObserved && authoritative {
		reviewDecision = decision
	} else if !providerObserved {
		// Without GitHub's decision, a stored required review stays. A
		// requested change would let a later approval read as "approved"
		// while the rules still need more approvals.
		storedDecision, storedDecisionObservedAt, err := s.db.GetMRReviewDecision(ctx, mrID)
		if err != nil {
			return fmt.Errorf("load review decision for MR #%d: %w", number, err)
		}
		if storedDecision == reviewDecisionRequired {
			reviewDecision, reviewDecisionObservedAt = storedDecision, storedDecisionObservedAt
		}
	}
	derived := db.MRDerivedFields{
		ReviewDecision:           reviewDecision,
		ReviewDecisionObservedAt: reviewDecisionObservedAt,
		CommentCount:             len(comments),
	}
	applied, err := s.commitMergeRequestDatasets(
		ctx, repo, mrID, number, expectedRevision,
		commentEvents, true,
		reviewEvents,
		nil, nil, false, events, &derived,
		livenessHeadSHA,
	)
	if err != nil {
		return fmt.Errorf("commit comments and reviews for MR #%d: %w", number, err)
	}
	if !applied {
		return errParentSnapshotAdvanced
	}
	if timelineErr != nil {
		cleared, err := s.db.ClearMRDetailFetchedSnapshot(ctx, mrID, expectedRevision)
		if err != nil {
			return fmt.Errorf("clear detail fetched for MR #%d: %w", number, err)
		}
		if !cleared {
			return errParentSnapshotAdvanced
		}
	}
	if err := s.commitProviderMRReviewThreads(ctx, repo, mrID, number, expectedRevision, threads); err != nil {
		return fmt.Errorf("sync review threads for MR #%d: %w", number, err)
	}
	if timelineErr != nil {
		return fmt.Errorf("list timeline events for MR #%d: %w", number, timelineErr)
	}
	return nil
}
