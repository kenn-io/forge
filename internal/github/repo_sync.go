package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"go.kenn.io/forge/internal/platformdb"

	gh "github.com/google/go-github/v93/github"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

// markClosedLinkedNotificationsDone sweeps every active notification for a
// closed or merged linked item. Per-item sync paths use the scoped variants
// below because they already know which item changed.
func (s *Syncer) markClosedLinkedNotificationsDone(ctx context.Context) error {
	if err := s.db.MarkClosedLinkedNotificationsDone(ctx, time.Now().UTC()); err != nil {
		return fmt.Errorf("mark closed linked notifications done: %w", err)
	}
	return nil
}

func (s *Syncer) markClosedLinkedPRNotificationsDone(ctx context.Context, repoID int64, number int) error {
	if err := s.db.MarkClosedLinkedPRNotificationsDone(ctx, time.Now().UTC(), repoID, number); err != nil {
		return fmt.Errorf("mark closed linked notifications done for PR #%d: %w", number, err)
	}
	return nil
}

func (s *Syncer) markClosedLinkedIssueNotificationsDone(ctx context.Context, repoID int64, number int) error {
	if err := s.db.MarkClosedLinkedIssueNotificationsDone(ctx, time.Now().UTC(), repoID, number); err != nil {
		return fmt.Errorf("mark closed linked notifications done for issue #%d: %w", number, err)
	}
	return nil
}

// syncRepo syncs one repository outside a pass: open PRs, timeline events, and
// stale closures. Manual and relay refreshes record the outcome like a pass
// does, so a direct success clears a failure warning while sync is paused.
func (s *Syncer) syncRepo(ctx context.Context, repo RepoRef) error {
	_, err := s.syncRepoWithObservation(ctx, repo)
	return err
}

func (s *Syncer) syncRepoWithObservation(ctx context.Context, repo RepoRef) (repoObservation, error) {
	observedRepo := repoObservation{resolved: repo}
	repoCtx, observed := withListETagObservations(ctx)
	err := s.syncRepoResolving(repoCtx, repo, &observedRepo, nil)
	if ctx.Err() == nil {
		s.recordRepoSync(observedRepo.resolved, err)
		if err == nil {
			s.saveListETags(ctx, observedRepo.resolved, observed)
		}
	}
	return observedRepo, err
}

func downloadsOnUse(repo RepoRef) bool {
	return repoPlatform(repo) == platform.KindGitHub && repo.ConfiguredRepoPath == ""
}

func (s *Syncer) DownloadsOnUse(repo db.Repo) bool {
	if s == nil || s.clones == nil {
		return false
	}
	ref, ok := s.trackedRepoByProviderKey(platform.Kind(repo.Platform), repo.PlatformHost, repo.Key)
	return ok && downloadsOnUse(ref)
}

func (s *Syncer) defersDownload(ctx context.Context, repo RepoRef) bool {
	return s.clones != nil && IsSyncBudgetContext(ctx) && downloadsOnUse(repo) && s.existingRepoClonePath(ctx, repo) == ""
}

// A pattern match can finish its first list without ever downloading Git data.
func (s *Syncer) needsInitialList(ctx context.Context, repo RepoRef) bool {
	if s.clones == nil || s.existingRepoClonePath(ctx, repo) != "" {
		return false
	}
	if !IsSyncBudgetContext(ctx) || !downloadsOnUse(repo) {
		return true
	}
	stored, err := s.db.GetRepoByIdentity(ctx, platformdb.DBRepoIdentity(platformRepoRef(repo)))
	return err != nil || stored == nil || stored.LastSyncCompletedAt == nil
}

// syncClone reports whether the fetch succeeded and whether the next pass should retry.
func (s *Syncer) syncClone(
	ctx context.Context, repo RepoRef, repoID int64, branch string, previousTip *db.BranchTip, downloaded bool,
) (fetched, retry bool) {
	err := s.ensureClone(ctx, repo)
	if err == nil {
		return true, !s.syncDefaultBranchActivity(ctx, repo, repoID, branch, previousTip)
	}
	if isReportedGitAccessFailure(err) {
		return false, false
	}
	slog.Warn("bare clone fetch failed", "repo", repo.Owner+"/"+repo.Name, "err", err)
	return false, downloaded
}

// Keep the catalog ID with the resolved route for a final read if the repo was archived.
// A new repository calls afterFirstList, if set, once its open pull requests are
// stored. An error from it ends the sync, and the next one reads the list again.
// Only the first reader clears firstReads: an overlapping pass may finish
// earlier on a 304 while the first reader is still loading details.
func (s *Syncer) syncRepoResolving(
	ctx context.Context, repo RepoRef, observation *repoObservation, afterFirstList func(context.Context) error,
) error {
	ctx = WithSyncSpendKind(ctx, SyncSpendDiscovery)
	resolvedRef, repoID, resolvedRepo, err := s.reconcileRepoIdentityObservation(ctx, repo, true)
	if err != nil {
		if repoID != 0 {
			if markErr := s.db.UpdateRepoSyncStarted(ctx, repoID, time.Now().UTC()); markErr != nil {
				slog.Warn("mark sync started after failed lookup", "repo", repo.Owner+"/"+repo.Name, "err", markErr)
			}
		}
		return fmt.Errorf("resolve repo identity %s/%s: %w", repo.Owner, repo.Name, err)
	}
	*observation = repoObservation{tracked: repo, resolved: resolvedRef, id: repoID}
	repo = resolvedRef
	if repo.Archived {
		slog.Info("repo archived upstream; skipping live sync", "repo", repo.Owner+"/"+repo.Name)
		return nil
	}
	ctx = withCloneRepositoryIdentity(ctx, repo)

	// A failed settings commit aborts the sync: a new repository row must
	// not have items indexed under it while it still advertises the
	// permissive schema defaults.
	if err := s.refreshRepoSettings(ctx, repo, repoID, resolvedRepo); err != nil {
		err = fmt.Errorf(
			"refresh repo settings for %s/%s: %w", repo.Owner, repo.Name, err,
		)
		s.recordAbortedRepoSync(ctx, repo, repoID, err)
		return err
	}

	startedAt := time.Now().UTC()
	if err := s.db.UpdateRepoSyncStarted(ctx, repoID, startedAt); err != nil {
		return fmt.Errorf("mark sync started for %s/%s: %w", repo.Owner, repo.Name, err)
	}

	// Capture the previous tip before fetching new refs.
	defaultBranch := s.defaultBranchForActivity(ctx, repoID, repo)
	var previousTip *db.BranchTip
	if defaultBranch != "" {
		tip, err := s.db.GetBranchTip(ctx, repoID, defaultBranch)
		if err != nil {
			slog.Warn("get default branch tip failed",
				"repo", repo.Owner+"/"+repo.Name,
				"branch", defaultBranch,
				"err", err,
			)
		} else {
			previousTip = tip
		}
	}
	initialList := s.needsInitialList(ctx, repo)
	var cloneFetchOK, retryClone, retryOverview bool
	fetchClone := func() {
		if s.defersDownload(ctx, repo) {
			return
		}
		cloneFetchOK, retryClone = s.syncClone(ctx, repo, repoID, defaultBranch, previousTip, !initialList)
	}

	var syncErr, pauseErr error
	if initialList {
		if _, held := s.firstReads.LoadOrStore(repoID, struct{}{}); !held {
			defer s.firstReads.Delete(repoID)
		}
		listed := false
		syncErr = s.indexSyncRepoWithInitialList(ctx, observation, false, func(mrs []platform.MergeRequest, requestedAt time.Time) (bool, error) {
			listed = true
			s.publishInitialMRList(ctx, repoID, mrs, requestedAt)
			if afterFirstList != nil {
				if pauseErr = afterFirstList(ctx); pauseErr != nil {
					return false, pauseErr
				}
			}
			fetchClone()
			return cloneFetchOK, nil
		})
		if pauseErr != nil {
			return pauseErr
		}
		// Still clone if listing failed or the provider doesn't support PRs.
		if !listed {
			fetchClone()
		}
	} else if s.clones != nil {
		fetchClone()
	}
	if client, ok := s.optionalGitHubClientFor(repo); ok {
		retryOverview = s.syncRepoOverview(ctx, client, repo, repoID, cloneFetchOK)
	} else {
		s.syncProviderRepoOverview(ctx, repo, repoID, cloneFetchOK)
	}

	labelsOK := s.syncRepoLabelCatalog(ctx, repo, repoID)
	securityOK := s.syncRepoSecurity(ctx, repo, repoID)

	if !initialList {
		syncErr = s.indexSyncRepoWithInitialList(ctx, observation, cloneFetchOK, nil)
	}
	if first, ok := ctx.Value(repoResponseTimeoutKey{}).(*atomic.Pointer[error]); ok {
		if timeout := first.Load(); timeout != nil && !errors.Is(syncErr, *timeout) {
			syncErr = errors.Join(syncErr, *timeout)
		}
	}
	if err := s.markClosedLinkedNotificationsDone(ctx); err != nil {
		markErr := err
		if syncErr == nil {
			syncErr = markErr
		} else {
			syncErr = joinPartialFailureCause(syncErr, markErr)
		}
	}

	// A refused cycle has not completed a new health observation. Keep the
	// previous completed result, including a real failure, until work resumes.
	if syncBudgetWait(syncErr) {
		return syncErr
	}
	syncErrStr := ""
	if syncErr != nil {
		syncErrStr = syncErr.Error()
	}
	// The read is only current as of its start; later changes may be missing from it.
	if err := s.db.UpdateRepoSyncCompleted(ctx, repoID, startedAt, syncErrStr); err != nil {
		slog.Error("mark sync completed", "repo", repo.Owner+"/"+repo.Name, "err", err)
	}
	// Retry incomplete reads even if GitHub reports no changes.
	if !labelsOK || !securityOK || retryClone || retryOverview {
		if err := s.db.UpdateRepoSyncStarted(ctx, repoID, time.Now().UTC()); err != nil {
			slog.Warn("mark sync started after incomplete read", "repo", repo.Owner+"/"+repo.Name, "err", err)
		}
	}

	return syncErr
}

// recordAbortedRepoSync surfaces a sync that stopped before item indexing on
// the repository row's sync health, so the UI reports the failed attempt
// instead of presenting the previous outcome as current. Best effort.
func (s *Syncer) recordAbortedRepoSync(
	ctx context.Context,
	repo RepoRef,
	repoID int64,
	syncErr error,
) {
	if syncBudgetWait(syncErr) {
		return
	}
	now := time.Now().UTC()
	if err := s.db.UpdateRepoSyncStarted(ctx, repoID, now); err != nil {
		slog.Warn("record aborted sync start failed",
			"repo", repo.Owner+"/"+repo.Name, "err", err,
		)
		return
	}
	if err := s.db.UpdateRepoSyncCompleted(ctx, repoID, now, syncErr.Error()); err != nil {
		slog.Warn("record aborted sync completion failed",
			"repo", repo.Owner+"/"+repo.Name, "err", err,
		)
	}
}

// refreshRepoSettings persists the repository's provider metadata and merge
// settings from the snapshot identity resolution already fetched, or fetches
// one when resolution could not.
func (s *Syncer) refreshRepoSettings(
	ctx context.Context,
	repo RepoRef,
	repoID int64,
	resolvedRepo *platform.Repository,
) error {
	if resolvedRepo != nil {
		return s.updateRepoSettingsFromProvider(ctx, repoID, *resolvedRepo)
	}
	if client, ok := s.optionalGitHubClientFor(repo); ok {
		ghRepo, err := client.GetRepository(ctx, repo.Owner, repo.Name)
		if err != nil {
			return fmt.Errorf("get repo settings: %w", err)
		}
		return s.updateRepoSettingsFromProvider(
			ctx, repoID, platformgithub.GitHubPlatformRepository(repoHost(repo), repo.Owner, ghRepo),
		)
	}
	reader, err := s.clients.RepositoryReader(repoPlatform(repo), repoHost(repo))
	if err != nil {
		if errors.Is(err, platform.ErrUnsupportedCapability) || errors.Is(err, platform.ErrProviderNotConfigured) {
			return nil
		}
		return fmt.Errorf("resolve repo settings reader: %w", err)
	}
	providerRepo, err := reader.GetRepository(ctx, platformRepoRef(repo))
	if err != nil {
		return fmt.Errorf("get repo settings: %w", err)
	}
	return s.updateRepoSettingsFromProvider(ctx, repoID, providerRepo)
}

// reconcileRepoForDirectSync resolves repository identity for a direct item
// sync and persists the verified provider snapshot, so a new repository row
// never serves permissive schema defaults.
func (s *Syncer) reconcileRepoForDirectSync(
	ctx context.Context,
	repo RepoRef,
) (RepoRef, int64, error) {
	resolvedRef, repoID, providerRepo, err := s.reconcileRepoIdentityObservation(ctx, repo, false)
	if err != nil {
		return RepoRef{}, 0, fmt.Errorf(
			"resolve repo identity %s/%s: %w", repo.Owner, repo.Name, err,
		)
	}
	if providerRepo == nil {
		return resolvedRef, repoID, nil
	}
	if err := s.updateRepoSettingsFromProvider(ctx, repoID, *providerRepo); err != nil {
		return RepoRef{}, 0, fmt.Errorf(
			"persist repository settings for %s/%s: %w",
			resolvedRef.Owner, resolvedRef.Name, err,
		)
	}
	return resolvedRef, repoID, nil
}

func (s *Syncer) updateRepoSettingsFromProvider(
	ctx context.Context,
	repoID int64,
	repo platform.Repository,
) error {
	var settings *db.RepoMergeSettings
	if repo.MergeSettings != nil {
		settings = &db.RepoMergeSettings{
			AllowSquashMerge: repo.MergeSettings.AllowSquashMerge,
			AllowMergeCommit: repo.MergeSettings.AllowMergeCommit,
			AllowRebaseMerge: repo.MergeSettings.AllowRebaseMerge,
			FastForwardMerge: repo.MergeSettings.FastForwardMerge,
		}
	}
	return s.db.UpdateRepoProviderObservation(
		ctx,
		repoID,
		db.RepoProviderMetadata{
			WebURL:        repo.WebURL,
			CloneURL:      repo.CloneURL,
			DefaultBranch: repo.DefaultBranch,
			Private:       repo.Private,
		},
		settings,
		repo.ViewerCanMerge,
	)
}

func (s *Syncer) syncRepoLabelCatalog(ctx context.Context, repo RepoRef, repoID int64) bool {
	checkedAt := time.Now().UTC()
	reader, err := s.labelReaderFor(repo)
	var catalog platform.LabelCatalog
	if err == nil {
		catalog, err = reader.ListLabels(ctx, platformRepoRef(repo))
	}
	if errors.Is(err, platform.ErrUnsupportedCapability) || errors.Is(err, platform.ErrProviderNotConfigured) {
		return true
	}
	if err != nil {
		_ = s.db.UpdateRepoLabelCatalogCheck(ctx, repoID, checkedAt, err.Error())
		return false
	}
	if catalog.NotModified {
		if err := s.db.MarkRepoLabelCatalogSynced(ctx, repoID, checkedAt); err != nil {
			slog.Warn("mark label catalog synced", "repo", repo.Owner+"/"+repo.Name, "err", err)
		}
		return true
	}
	if err := s.db.ReplaceRepoLabelCatalog(ctx, repoID, platformdb.DBLabels(catalog.Labels, checkedAt), checkedAt); err != nil {
		slog.Warn("replace label catalog", "repo", repo.Owner+"/"+repo.Name, "err", err)
		return false
	}
	return true
}

func (s *Syncer) RefreshRepoLabelCatalog(ctx context.Context, repo db.Repo) error {
	ref := RepoRef{
		Platform:      platform.Kind(repo.Platform),
		PlatformHost:  repoProviderHostFromDB(repo),
		Owner:         repo.Owner,
		Name:          repo.Name,
		RepoPath:      repo.RepoPath,
		Key:           repo.Key,
		CloneURL:      repo.CloneURL,
		WebURL:        repo.WebURL,
		DefaultBranch: repo.DefaultBranch,
	}
	checkedAt := time.Now().UTC()
	reader, err := s.labelReaderFor(ref)
	if err != nil {
		if updateErr := s.db.UpdateRepoLabelCatalogCheck(ctx, repo.ID, checkedAt, err.Error()); updateErr != nil {
			if errors.Is(updateErr, db.ErrRepositoryIdentityChanged) {
				return nil
			}
			return errors.Join(err, updateErr)
		}
		return err
	}
	catalog, err := reader.ListLabels(ctx, platformRepoRef(ref))
	if err != nil {
		if updateErr := s.db.UpdateRepoLabelCatalogCheck(ctx, repo.ID, checkedAt, err.Error()); updateErr != nil {
			if errors.Is(updateErr, db.ErrRepositoryIdentityChanged) {
				return nil
			}
			return errors.Join(err, updateErr)
		}
		return err
	}
	if catalog.NotModified {
		err := s.db.MarkRepoLabelCatalogSynced(ctx, repo.ID, checkedAt)
		if errors.Is(err, db.ErrRepositoryIdentityChanged) {
			return nil
		}
		return err
	}
	err = s.db.ReplaceRepoLabelCatalog(ctx, repo.ID, platformdb.DBLabels(catalog.Labels, checkedAt), checkedAt)
	if errors.Is(err, db.ErrRepositoryIdentityChanged) {
		return nil
	}
	return err
}

// SyncRepoOnProvider performs the index sync for one configured repository.
// It is used by manual refresh paths that need fresh PR discovery before they
// can act on a specific item number.
func (s *Syncer) SyncRepoOnProvider(
	ctx context.Context,
	kind platform.Kind,
	host, owner, name string,
) error {
	repo, ok := s.trackedRepoByIdentity(kind, owner, name, host)
	if !ok {
		host = repoHost(RepoRef{Platform: kind, PlatformHost: host})
		return fmt.Errorf(
			"repo %s/%s on %s/%s is %w",
			owner, name, kind, host, ErrRepoNotTracked,
		)
	}
	repo.Owner = owner
	repo.Name = name
	repo.PlatformHost = repoHost(repo)
	return s.syncRepo(withRepositoryFeatureCooldownBypass(
		ctx, s.featureCooldowns.currentGeneration(),
	), repo)
}

func (s *Syncer) canReadAddedRepo(ctx context.Context, repo RepoRef) (bool, error) {
	bucket, err := s.bucketKeyForRepo(repo, false)
	if err != nil || !s.repoEligibility([]RepoRef{repo}, nil, ctx.Value(userRefreshKey{}) != nil)[bucket] {
		return false, err
	}
	if tracker := s.hosts().rateTrackers[bucket]; tracker != nil {
		backoff, _ := tracker.ShouldBackoff()
		return !backoff, nil
	}
	return true, nil
}

// readAddedRepo syncs a new repository alongside the running pass.
// After a rate limit, Settings additions have a queued refresh and config
// additions wait for the next scheduled sync.
func (s *Syncer) readAddedRepo(ctx context.Context, repo RepoRef) error {
	repo, tracked := s.currentTrackedRepo(repo)
	if !tracked {
		return nil
	}
	if ok, err := s.canReadAddedRepo(ctx, repo); !ok {
		return err
	}
	ctx = WithSyncBudget(withBackgroundResponseTimeout(ctx))
	ctx = withRepositoryFeatureCooldownBypass(ctx, s.featureCooldowns.currentGeneration())
	observation, err := s.syncRepoWithObservation(withDrainRepoTimeout(withDrainTimeouts(ctx), repo), repo)
	if ctx.Err() != nil {
		return err
	}
	result := repoResult(repo)
	result.GitHubNativeStacks = observation.nativeStacks
	if err != nil {
		result.setError(err)
	}
	if s.onRepoSynced != nil {
		s.runRepoSyncedHook(result)
	} else if s.onInitialMRList != nil {
		s.onInitialMRList()
	}
	return err
}

type archivedItems struct {
	mrs, issues []int
}

func (s *Syncer) archivedWorklist(ctx context.Context, repoID int64) (archivedItems, error) {
	if cached, ok := s.archivedItems.Load(repoID); ok {
		return cached.(archivedItems), nil
	}
	mrs, err := s.db.GetPreviouslyOpenMRNumbers(ctx, repoID, nil)
	if err != nil {
		return archivedItems{}, err
	}
	issues, err := s.db.GetPreviouslyOpenIssueNumbers(ctx, repoID, nil)
	if err != nil {
		return archivedItems{}, err
	}
	pending := archivedItems{mrs: mrs, issues: issues}
	s.archivedItems.Store(repoID, pending)
	return pending, nil
}

// Keep an empty worklist after success: genuinely open items must not
// become polling targets while another item is failing.
func (s *Syncer) readArchivedItems(ctx context.Context, repo RepoRef, repoID int64) (bool, error) {
	pending, err := s.archivedWorklist(ctx, repoID)
	if err != nil {
		return false, err
	}
	ctx = WithSyncSpendKind(ctx, SyncSpendDetail)
	var retry archivedItems
	var mrErr, issueErr error
	if len(pending.mrs) > 0 {
		reader, err := s.mergeRequestReaderFor(repo)
		if err != nil {
			mrErr = err
			retry.mrs = pending.mrs
		} else {
			retry.mrs, mrErr = s.readArchivedNumbers(repo, platform.RepositoryFeatureMergeRequests, pending.mrs, func(number int) error {
				return s.fetchAndUpdateClosedMergeRequest(ctx, reader, repo, repoID, number, false)
			})
		}
	}
	type gitHubIssueLister interface {
		ListOpenGitHubIssues(context.Context, platform.RepoRef) ([]*gh.Issue, error)
	}
	updateIssue := s.fetchAndUpdateClosedPlatformIssue
	if len(pending.issues) > 0 {
		reader, _ := s.issueReaderFor(repo)
		_, hasGitHubClient := s.optionalGitHubClientFor(repo)
		if _, ok := reader.(gitHubIssueLister); ok && hasGitHubClient {
			updateIssue = s.fetchAndUpdateClosedIssue
		}
	}
	retry.issues, issueErr = s.readArchivedNumbers(repo, platform.RepositoryFeatureIssues, pending.issues, func(number int) error {
		return updateIssue(ctx, repo, repoID, number)
	})
	s.archivedItems.Store(repoID, retry)
	firstErr := retainSyncFailureCause(mrErr, issueErr)
	if firstErr != nil {
		firstErr = &PartialSyncError{MergeRequests: len(retry.mrs) > 0, Issues: len(retry.issues) > 0, Cause: firstErr}
	}
	return len(pending.mrs) > 0, firstErr
}

// readArchivedNumbers returns the numbers to retry. A disabled feature ends
// reads of that item type without failing the repo, as in live sync.
func (s *Syncer) readArchivedNumbers(
	repo RepoRef, feature string, numbers []int, read func(int) error,
) (retry []int, cause error) {
	for _, number := range numbers {
		if err := read(number); err != nil {
			if s.recordGitHubRepositoryFeatureDisabled(repo, feature, err) {
				return nil, nil
			}
			cause = retainSyncFailureCause(cause, err)
			retry = append(retry, number)
		}
	}
	return retry, cause
}
