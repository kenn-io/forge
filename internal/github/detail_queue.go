package github

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"go.kenn.io/forge/internal/cistate"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
)

// --- Detail Drain ---

// Include daily work even when a credential's budget or provider throttle
// kept its repository out of this pass. Disabled features have their own probe.
func (s *Syncer) overdueDetails(ctx context.Context, failed map[string]bool) []OverdueDetail {
	now := s.nowUTC()
	var overdue []OverdueDetail
	for _, item := range s.buildDetailQueueItems(ctx, s.TrackedRepos()) {
		if item.DetailFetchedAt != nil && now.Sub(*item.DetailFetchedAt) < dailyRefetchInterval {
			continue
		}
		repo, ok := s.trackedRepoByIdentity(item.Platform, item.RepoOwner, item.RepoName, item.PlatformHost)
		if !ok || repo.Archived || s.featureCooldowns.inCooldown(repo, item.feature(), now) {
			continue
		}
		detail := OverdueDetail{
			Repository: platformRepoRef(repo).RepoPath, Host: item.PlatformHost,
			Kind: "pr", Number: item.Number, LastCheckedAt: item.DetailFetchedAt,
			Reason: "queued",
		}
		if item.Type == QueueItemIssue {
			detail.Kind = "issue"
		}
		if failed[detailFreshnessTarget(item).key] {
			detail.Reason = "failed"
		} else if budget, ok := s.BudgetForRepo(repo); ok && !budget.CanSpend(item.WorstCaseCost()) {
			detail.Reason = "budget"
			detail.ResetAt = new(budget.ResetAt())
		} else if ok && !budget.CanSpendPaced(1) {
			detail.Reason = "budget"
		} else if reserve := s.reserveVerdictForContext(ctx, repo, QuotaResourceREST, false, true); reserve.exhausted {
			detail.Reason = "throttled"
			detail.ResetAt = reserve.resetAt
		} else if tracker, ok := s.RateTrackerForRepo(repo, "rest"); ok {
			if until := tracker.PausedUntil(); !until.IsZero() {
				detail.Reason = "throttled"
				detail.ResetAt = &until
			} else if tracker.IsPaused() && !reserve.known {
				detail.Reason = "throttled"
				detail.ResetAt = tracker.RetryAt()
			}
		}
		overdue = append(overdue, detail)
	}
	return overdue
}

func (qi QueueItem) feature() string {
	if qi.Type == QueueItemIssue {
		return platform.RepositoryFeatureIssues
	}
	return platform.RepositoryFeatureMergeRequests
}

// drainDetailQueue builds a priority queue of items needing detail
// fetches and processes them within the per-provider/host budget. Return
// failed item keys so the completed pass can distinguish failures from waits.
func (s *Syncer) drainDetailQueue(
	ctx context.Context,
	eligibleBuckets map[string]bool,
	repos []RepoRef,
) map[string]bool {
	if len(s.hosts().budgets) == 0 {
		return nil
	}

	items := s.buildDetailQueueItems(ctx, repos)
	if len(items) == 0 {
		return nil
	}

	queue := BuildQueue(items, time.Now())
	if len(queue) == 0 {
		return nil
	}

	probedAt := s.nowUTC()
	var targets []freshnessTarget
	var pacing freshnessProbePacing
	for _, qi := range queue {
		repo, ok := s.trackedRepoByIdentity(qi.Platform, qi.RepoOwner, qi.RepoName, qi.PlatformHost)
		if !ok || repo.Archived {
			continue
		}
		if first, ok := withDrainRepoTimeout(ctx, repo).Value(repoResponseTimeoutKey{}).(*atomic.Pointer[error]); ok && first.Load() != nil {
			continue
		}
		bucket, err := s.bucketKeyForRepo(repo, false)
		if err != nil || !eligibleBuckets[bucket] {
			continue
		}
		budget := s.hosts().budgets[bucket]
		if budget == nil {
			continue
		}
		if s.featureCooldowns.inCooldown(repo, qi.feature(), probedAt) {
			continue
		}
		if qi.dailyDue {
			continue
		}
		target := detailFreshnessTarget(qi)
		if s.drainFreshness.overflowed(target.key, probedAt) {
			continue
		}
		fetcher := s.fetcherForContext(ctx, repo)
		if fetcher == nil || !s.graphQLReadAllowed(ctx, repo, fetcher) {
			continue
		}
		// Leave one paced request for the detail loop after all admitted probes.
		if !pacing.admit(bucket, budget, fetcher, repo.Owner, 0, 1) {
			continue
		}
		target.repo = repo
		targets = append(targets, target)
	}
	fingerprints := s.probeFreshness(ctx, targets, prCompleteFreshnessFields, true)
	for key, freshness := range fingerprints {
		if freshness.Overflow {
			s.drainFreshness.recordIncomplete(key, probedAt)
		}
	}

	// A failed detail attempt stays overdue, but must not spend more budget
	// retrying through the comment-only pass in this same cycle.
	type detailAttempt struct {
		repoID int64
		number int
		kind   QueueItemType
	}
	attempted := make(map[detailAttempt]bool)
	defer func() {
		s.commentRefreshMu.Lock()
		defer s.commentRefreshMu.Unlock()
		s.pendingPRCommentSyncs = slices.DeleteFunc(s.pendingPRCommentSyncs, func(item queuedPRCommentSync) bool {
			return attempted[detailAttempt{item.repoID, item.number, QueueItemPR}]
		})
		s.pendingIssueCommentSyncs = slices.DeleteFunc(s.pendingIssueCommentSyncs, func(item queuedIssueCommentSync) bool {
			return attempted[detailAttempt{item.repoID, item.number, QueueItemIssue}]
		})
	}()

	// Track which hosts are exhausted so we skip quickly.
	exhausted := make(map[string]bool)
	repoResolutions := make(repoResolutionCache)

	failed := make(map[string]bool)
	batched := make(map[string]bool)
	for i := range queue {
		if ctx.Err() != nil {
			return nil
		}
		qi := &queue[i]
		target := detailFreshnessTarget(*qi)
		if batched[target.key] {
			continue
		}
		repo := RepoRef{
			Owner: qi.RepoOwner, Name: qi.RepoName,
			Platform: qi.Platform, PlatformHost: qi.PlatformHost,
		}
		host := repoHost(repo)
		if tracked, ok := s.trackedRepoByIdentity(qi.Platform, qi.RepoOwner, qi.RepoName, host); ok {
			repo = tracked
			repo.Owner = qi.RepoOwner
			repo.Name = qi.RepoName
			repo.PlatformHost = host
		}
		ctx := withDrainRepoTimeout(withUserRefreshForRepo(ctx, repo), repo)
		// The queue was built before the pass ran, so it can hold items
		// for a repository the pass just published as archived. Detail
		// work is live syncing; archived repos hydrate through the
		// archive budget path instead.
		if repo.Archived {
			continue
		}
		// Resolve the credential bucket from the tracked repository. Routing
		// keys off the owner and host that survive tracking, not the raw
		// queue row, so this must follow the lookup above.
		bucket, err := s.bucketKeyForRepo(repo, false)
		if err != nil || !eligibleBuckets[bucket] {
			continue
		}
		feature := qi.feature()
		probe, due := s.beginRepositoryFeatureProbe(ctx, repo, feature)
		if !due {
			continue
		}
		budget := s.hosts().budgets[bucket]
		if budget == nil {
			probe.abandon()
			continue
		}

		// Soft admission checks nominal capacity; the transport accounts for
		// each actual request.
		if !budget.CanSpendPaced(1) {
			probe.abandon()
			exhausted[bucket] = true
			continue
		}
		fingerprint := fingerprints[target.key].Fingerprint
		probeMatches := fingerprint != "" && s.drainFreshness.matches(target.key, fingerprint, probedAt)
		// Check reserves for matched probes too: freshness marking reads CI.
		// Admit full reads before identity verification spends their headroom.
		// Re-read the provider reserve per item because a long drain can
		// reach it after starting with headroom.
		if exhausted[bucket] || s.backgroundReserveExhausted(repo, QuotaResourceREST, false) {
			probe.abandon()
			exhausted[bucket] = true
			continue
		}
		if !probeMatches && !budget.CanSpend(qi.WorstCaseCost()) {
			probe.abandon()
			continue
		}
		resolution, fresh := repoResolutions.resolve(ctx, s, repo)
		if !fresh && (resolution.err != nil || resolution.repoID == 0) {
			probe.abandon()
			continue
		}
		if resolution.err != nil {
			probe.abandon()
			slog.Warn("detail drain: verify repo identity failed",
				"repo", qi.RepoOwner+"/"+qi.RepoName,
				"err", resolution.err,
			)
			continue
		}
		repo, repoID := resolution.repo, resolution.repoID
		if repo.Archived {
			// Identity verification just discovered the archived flip;
			// the publication already dropped the repo from live sync.
			probe.abandon()
			continue
		}
		if repoID == 0 {
			probe.abandon()
			slog.Warn("detail drain: verified repo has no database identity",
				"repo", qi.RepoOwner+"/"+qi.RepoName,
			)
			continue
		}
		if probeMatches {
			var marked bool
			if qi.Type == QueueItemPR {
				marked, err = s.markMRFreshFromProbe(ctx, WatchedMR{
					Platform: qi.Platform, PlatformHost: qi.PlatformHost,
					Owner: qi.RepoOwner, Name: qi.RepoName, Number: qi.Number,
				}, repoResolutions)
			} else {
				marked, err = s.markIssueFreshFromProbe(ctx, repoID, qi.Number)
			}
			if err == nil && marked {
				attempted[detailAttempt{repoID, qi.Number, qi.Type}] = true
				probe.abandon()
				continue
			}
			// A failed freshness mark falls back to a full read, which still
			// needs admission even though the matching probe did not.
			if reserve := s.backgroundReserveExhausted(repo, QuotaResourceREST, false); reserve || !budget.CanSpend(qi.WorstCaseCost()) {
				probe.abandon()
				exhausted[bucket] = reserve
				continue
			}
		}
		itemCtx := withCloneRepositoryIdentity(ctx, repo)
		itemCtx, degraded := withDegradedSyncTracking(itemCtx)
		readStarted := time.Now()

		var providerCalls int
		if qi.Type == QueueItemPR {
			providerCalls, err = s.fetchMRDetail(
				itemCtx, repo, repoID, qi.Number,
			)
		} else {
			if qi.dailyDue && qi.nodeID != "" && !repo.Key.IsZero() {
				if fetcher := s.fetcherForContext(itemCtx, repo); fetcher != nil && s.graphQLReadAllowed(itemCtx, repo, fetcher) {
					s.readDailyIssueBatch(itemCtx, repo, repoID, fetcher, queue[i:], batched)
				}
			}
			if batched[target.key] {
				providerCalls = 1
			} else {
				providerCalls, err = s.fetchIssueDetail(itemCtx, repo, repoID, qi.Number)
			}
		}
		if err != nil && !syncBudgetWait(err) {
			failed[target.key] = true
		}
		if err == nil && !degraded.Load() && fingerprint != "" && s.detailReadSince(ctx, target, readStarted) {
			s.drainFreshness.record(target.key, fingerprint, probedAt)
		} else if !s.drainFreshness.overflowed(target.key, probedAt) {
			s.drainFreshness.forget(target.key)
		}
		if providerCalls > 0 {
			attempted[detailAttempt{repoID, qi.Number, qi.Type}] = true
		}

		if err != nil {
			disabledErr := repositoryFeatureDisabledError(repo, feature, err)
			disabled := disabledErr != nil &&
				s.recordRepositoryFeatureDisabled(repo, feature, disabledErr)
			if providerCalls > 0 {
				probe.release()
			} else {
				probe.abandon()
			}
			if disabled {
				continue
			}
			logSyncFailure(ctx, slog.LevelWarn, "detail drain: fetch failed", err,
				"repo", qi.RepoOwner+"/"+qi.RepoName,
				"number", qi.Number,
				"type", qi.Type,
			)
			continue
		}
		if providerCalls > 0 {
			probe.release()
		} else {
			probe.abandon()
		}
	}
	return failed
}

// readDailyIssueBatch marks only fully saved issues. Leave missing or
// truncated results to the normal budget checks on each issue's turn.
func (s *Syncer) readDailyIssueBatch(
	ctx context.Context, repo RepoRef, repoID int64, fetcher *GraphQLFetcher,
	queue []QueueItem, batched map[string]bool,
) {
	first := queue[0]
	var ids []string
	revisions := make(map[int]int64)
	targets := make(map[int]freshnessTarget)
	for i := range queue {
		qi := &queue[i]
		if !qi.dailyDue {
			break
		}
		if qi.Type != QueueItemIssue || qi.nodeID == "" || qi.Platform != first.Platform ||
			qi.PlatformHost != first.PlatformHost || qi.RepoOwner != first.RepoOwner || qi.RepoName != first.RepoName {
			continue
		}
		removed, err := s.removedUpstreamForLiveSync(ctx, repoID, db.ArchiveItemTypeIssue, qi.Number)
		if err != nil || removed {
			continue
		}
		issue, err := s.db.GetIssueByRepoIDAndNumber(ctx, repoID, qi.Number)
		if err != nil || issue == nil {
			continue
		}
		ids = append(ids, qi.nodeID)
		qi.nodeID = "" // Don't batch this issue again if the query fails.
		revisions[qi.Number] = issue.SnapshotRevision
		targets[qi.Number] = detailFreshnessTarget(*qi)
		if len(ids) == topLevelPageSize {
			break
		}
	}

	started := time.Now()
	result, err := fetcher.fetchRepoIssues(ctx, repo.Owner, repo.Name, repo.Key, ids, dailyIssuesByID)
	if err != nil {
		logSyncFailure(ctx, slog.LevelWarn, "detail drain: fetch daily issues failed", err, "repo", repo.Owner+"/"+repo.Name)
		return
	}
	for i := range result.Issues {
		bulk := &result.Issues[i]
		if !bulk.CommentsComplete || !bulk.TimelineComplete {
			continue
		}
		target := targets[bulk.Issue.GetNumber()]
		if err := s.syncOpenIssueFromBulk(ctx, repo, repoID, revisions, bulk); err != nil {
			logSyncFailure(ctx, slog.LevelWarn, "detail drain: save daily issue failed", err,
				"repo", repo.Owner+"/"+repo.Name, "number", target.ref.Number)
			continue
		}
		if s.detailReadSince(ctx, target, started) {
			batched[target.key] = true
		}
	}
}

// buildDetailQueueItems queries the DB for open PRs and issues in the
// selected repos that may need a detail fetch, combining with
// starred/watched state to build queue items for scoring.
func (s *Syncer) buildDetailQueueItems(
	ctx context.Context,
	repos []RepoRef,
) []QueueItem {
	// Build the set of repos selected for this run. In addition to filtering
	// stale DB rows from removed repos, this keeps repository-scoped runs from
	// spending their detail budget on unrelated repositories on the same host.
	trackedRepos := make(map[string]bool, len(repos))
	for _, r := range repos {
		if r.Archived {
			continue
		}
		trackedRepos[detailRepoKey(repoPlatform(r), repoHost(r), r.Owner, r.Name)] = true
	}
	if len(trackedRepos) == 0 {
		return nil
	}
	storedRepos, err := s.db.ListRepos(ctx)
	if err != nil {
		slog.Warn("detail drain: list repositories failed", "err", err)
		return nil
	}
	reposByID := make(map[int64]db.Repo, len(trackedRepos))
	repoIDs := make([]int64, 0, len(trackedRepos))
	for _, repo := range storedRepos {
		if !trackedRepos[detailRepoKey(platform.Kind(repo.Platform), repo.PlatformHost, repo.Owner, repo.Name)] {
			continue
		}
		reposByID[repo.ID] = repo
		repoIDs = append(repoIDs, repo.ID)
	}
	// Gather watched MR numbers for matching.
	s.watchMu.Lock()
	watched := make(map[string]bool, len(s.watchedMRs))
	for _, w := range s.watchedMRs {
		watched[watchedMRKey(w)] = true
	}
	s.watchMu.Unlock()

	var items []QueueItem

	// Open PRs.
	prs, err := s.db.ListMergeRequests(
		ctx, db.ListMergeRequestsOpts{State: "open", AllowedRepoIDs: repoIDs},
	)
	if err != nil {
		slog.Warn("detail drain: list open PRs failed",
			"err", err,
		)
		return nil
	}
	prCountsByRepoID := make(map[int64]int, len(prs))
	for _, pr := range prs {
		prCountsByRepoID[pr.RepoID]++
	}
	for _, pr := range prs {
		repo := reposByID[pr.RepoID]
		watchKey := detailRepoKey(
			platform.Kind(repo.Platform), repo.PlatformHost,
			repo.Owner, repo.Name,
		) + fmt.Sprintf("#%d", pr.Number)
		// A stored failed run clears only on a CI read, and a same-head rerun
		// changes neither the parent nor the pending state.
		ciHadPending := pr.CIHadPending || cistate.HasPending(pr.CIChecksJSON) ||
			cistate.HasWorkflowRun(pr.CIChecksJSON)
		if repo.Platform == "github" && pr.MergeableState == "dirty" {
			// GitHub runs no pull request workflows while a pull request has
			// merge conflicts, so a required check that never reported stays
			// expected until the author pushes, which changes updated_at.
			// Counting it re-read every conflicted pull request on every pass.
			ciHadPending = cistate.HasReportedPending(pr.CIChecksJSON)
		}
		if repo.Platform == "github" && cistate.RulesUnread(&pr) {
			ciHadPending = true
		}
		mergeabilityPending := repo.Platform == "github" &&
			(pr.MergeableState == "" || pr.MergeableState == "unknown")
		items = append(items, QueueItem{
			Type:                QueueItemPR,
			Platform:            platform.Kind(repo.Platform),
			RepoOwner:           repo.Owner,
			RepoName:            repo.Name,
			Number:              pr.Number,
			PlatformHost:        repo.PlatformHost,
			UpdatedAt:           pr.UpdatedAt,
			DetailFetchedAt:     pr.DetailFetchedAt,
			CIHadPending:        ciHadPending,
			MergeabilityPending: mergeabilityPending,
			Starred:             pr.Starred,
			Watched:             watched[watchKey],
			IsOpen:              true,
			LargeRepo:           prCountsByRepoID[pr.RepoID] >= largeRepoBulkGraphQLThreshold,
		})
	}

	// Open issues.
	issues, err := s.db.ListIssues(
		ctx, db.ListIssuesOpts{State: "open", AllowedRepoIDs: repoIDs},
	)
	if err != nil {
		slog.Warn("detail drain: list open issues failed",
			"err", err,
		)
		return items
	}
	issueCountsByRepoID := make(map[int64]int, len(issues))
	for _, issue := range issues {
		issueCountsByRepoID[issue.RepoID]++
	}
	for _, issue := range issues {
		repo := reposByID[issue.RepoID]
		items = append(items, QueueItem{
			Type:            QueueItemIssue,
			Platform:        platform.Kind(repo.Platform),
			RepoOwner:       repo.Owner,
			RepoName:        repo.Name,
			Number:          issue.Number,
			nodeID:          issue.PlatformExternalID,
			PlatformHost:    repo.PlatformHost,
			UpdatedAt:       issue.UpdatedAt,
			DetailFetchedAt: issue.DetailFetchedAt,
			Starred:         issue.Starred,
			IsOpen:          true,
			LargeRepo:       issueCountsByRepoID[issue.RepoID] >= largeRepoBulkGraphQLThreshold,
		})
	}

	return append(items, s.finalReadQueueItems(ctx, reposByID)...)
}

// onlyDetailReadsTimelines reports whether list sync leaves a provider's
// comments and history to the detail queue. The queue then also owes each
// closed item one read made after it closed.
//
// A Tangled timeline takes two requests, so reading every one in the list pass
// can exceed the hourly budget, and the retry would start over.
func onlyDetailReadsTimelines(kind platform.Kind) bool {
	return kind == platform.KindTangled
}

func (s *Syncer) finalReadQueueItems(ctx context.Context, reposByID map[int64]db.Repo) []QueueItem {
	var repoIDs []int64
	for id, repo := range reposByID {
		if onlyDetailReadsTimelines(platform.Kind(repo.Platform)) {
			repoIDs = append(repoIDs, id)
		}
	}
	if len(repoIDs) == 0 {
		return nil
	}
	prs, err := s.db.ListMergeRequests(ctx, db.ListMergeRequestsOpts{State: "closed", DetailStale: true, AllowedRepoIDs: repoIDs})
	if err != nil {
		slog.Warn("detail drain: list closed PRs failed", "err", err)
		return nil
	}
	issues, err := s.db.ListIssues(ctx, db.ListIssuesOpts{State: "closed", DetailStale: true, AllowedRepoIDs: repoIDs})
	if err != nil {
		slog.Warn("detail drain: list closed issues failed", "err", err)
		return nil
	}
	items := make([]QueueItem, 0, len(prs)+len(issues))
	add := func(kind QueueItemType, repo db.Repo, number int, updatedAt time.Time, fetchedAt *time.Time) {
		items = append(items, QueueItem{
			Type: kind, Platform: platform.Kind(repo.Platform), PlatformHost: repo.PlatformHost,
			RepoOwner: repo.Owner, RepoName: repo.Name, Number: number,
			UpdatedAt: updatedAt, DetailFetchedAt: fetchedAt, FinalReadDue: true,
		})
	}
	for _, pr := range prs {
		add(QueueItemPR, reposByID[pr.RepoID], pr.Number, pr.UpdatedAt, pr.DetailFetchedAt)
	}
	for _, issue := range issues {
		add(QueueItemIssue, reposByID[issue.RepoID], issue.Number, issue.UpdatedAt, issue.DetailFetchedAt)
	}
	return items
}

func detailFreshnessTarget(qi QueueItem) freshnessTarget {
	target := mrFreshnessTarget(WatchedMR{
		Platform: qi.Platform, PlatformHost: qi.PlatformHost,
		Owner: qi.RepoOwner, Name: qi.RepoName, Number: qi.Number,
	})
	if qi.Type == QueueItemIssue {
		target.ref.IsIssue = true
		target.key += ":issue"
	}
	return target
}
