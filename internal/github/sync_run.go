package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.kenn.io/forge/platform"
)

// TriggerRun kicks off a non-blocking ad-hoc sync on the Syncer's
// wait group so callers can request an immediate run without
// blocking the caller. Ad-hoc runs bypass the normal nextSyncAfter
// cadence gate, but still respect hard rate-limit pauses and the
// syncer's lifecycle: Stop cancels the merged context so any
// in-flight GitHub call unblocks, then waits for the goroutine to
// exit. The caller's ctx is honored by a run that starts immediately.
// Once an accepted trigger is coalesced behind an active run, the follow-up
// is owned by the syncer's lifecycle so caller completion cannot retract it.
// It returns true only after the request is retained as active or pending work.
func (s *Syncer) TriggerRun(ctx context.Context) bool {
	_, accepted := s.TriggerRunWithPriority(ctx, nil)
	return accepted
}

// TriggerRunWithPriority kicks off a non-blocking ad-hoc sync and dispatches
// matching repos before the rest of the configured set.
func (s *Syncer) TriggerRunWithPriority(
	ctx context.Context,
	priorityRepos []RepoRef,
) (FullSyncReceipt, bool) {
	return s.triggerRun(ctx, slices.Clone(priorityRepos), nil)
}

// TriggerRunForAdded is TriggerRunWithPriority for repositories that were just
// added. A running sync can take minutes, so they are also read beside it.
func (s *Syncer) TriggerRunForAdded(ctx context.Context, added []RepoRef) {
	s.triggerRunWithCadence(WithUserRefresh(ctx), true, slices.Clone(added), nil, true)
}

// TriggerRunForRepos kicks off a non-blocking ad-hoc sync restricted to the
// matching configured repositories.
func (s *Syncer) TriggerRunForRepos(ctx context.Context, repos []RepoRef) bool {
	_, accepted := s.triggerRun(ctx, nil, slices.Clone(repos))
	return accepted
}

func (s *Syncer) triggerRun(
	ctx context.Context,
	priorityRepos []RepoRef,
	onlyRepos []RepoRef,
) (FullSyncReceipt, bool) {
	return s.triggerRunWithCadence(WithUserRefresh(ctx), true, priorityRepos, onlyRepos, false)
}

type userRefreshReposKey struct{}

func withUserRefreshForRepo(ctx context.Context, repo RepoRef) context.Context {
	if repos, ok := ctx.Value(userRefreshReposKey{}).([]RepoRef); ok && repoMatchesAnyIntent(repo, repos) {
		return WithUserRefresh(ctx)
	}
	return ctx
}

func (s *Syncer) triggerRunWithCadence(
	ctx context.Context,
	bypassNextSyncAfter bool,
	priorityRepos []RepoRef,
	onlyRepos []RepoRef,
	added bool,
) (FullSyncReceipt, bool) {
	if !s.SyncEnabled() {
		return FullSyncReceipt{}, false
	}

	// Admission and lifecycle registration are one operation from the
	// caller's perspective: a successful return means Stop cannot miss the
	// work and an active run has already retained the request.
	s.lifecycleMu.Lock()
	if s.stopped {
		s.lifecycleMu.Unlock()
		return FullSyncReceipt{}, false
	}
	s.runMu.Lock()
	var receipt FullSyncReceipt
	if onlyRepos == nil && (bypassNextSyncAfter || !s.running.Load() || s.exclusiveRun) {
		s.fullGeneration++
		receipt = FullSyncReceipt{InstanceID: s.fullSync.InstanceID, Generation: s.fullGeneration}
	}
	if s.running.Load() {
		accepted := bypassNextSyncAfter || onlyRepos == nil && s.exclusiveRun
		if accepted {
			s.coalescePendingRunLocked(
				bypassNextSyncAfter, priorityRepos, onlyRepos,
			)
			if receipt.Generation > 0 {
				s.pendingRun.fullGeneration = receipt.Generation
			}
			if added {
				s.startAddedReadsLocked(ctx, priorityRepos)
			}
		}
		s.runMu.Unlock()
		s.lifecycleMu.Unlock()
		return receipt, accepted
	}
	s.running.Store(true)
	s.exclusiveRun = onlyRepos != nil
	s.runMu.Unlock()

	s.startClaimedRunLocked(
		ctx, bypassNextSyncAfter, priorityRepos, onlyRepos, nil, receipt.Generation,
	)
	s.lifecycleMu.Unlock()
	return receipt, true
}

// startAddedReadsLocked reads added repositories beside the running sync. The
// caller must hold lifecycleMu and runMu and must have checked stopped.
func (s *Syncer) startAddedReadsLocked(ctx context.Context, repos []RepoRef) {
	lists, downloads := s.addedLists, s.addedDownloads
	for _, repo := range excludeArchivedRepos(repos) {
		readCtx, cancel := s.mergeWithRunCtx(ctx)
		s.addedReads++
		s.wg.Go(func() {
			defer cancel()
			s.readAddedRepo(readCtx, repo, lists, downloads)
			s.runMu.Lock()
			s.addedReads--
			if s.addedReads == 0 {
				s.addedReadsDone.Signal()
			}
			s.runMu.Unlock()
		})
	}
}

// lockRunCompletion leaves both locks held so no addition can slip between
// the last read and the handoff. Reads may publish status while we wait.
func (s *Syncer) lockRunCompletion() {
	for {
		s.statusMu.Lock()
		s.runMu.Lock()
		if s.addedReads == 0 {
			return
		}
		s.statusMu.Unlock()
		s.addedReadsDone.Wait()
		s.runMu.Unlock()
	}
}

// Added reads wait out brief limits without changing the running pass's status.
// Recheck tracking after each wait: the user may have removed the repository.
func (s *Syncer) admitAddedRepo(ctx context.Context, repo RepoRef) bool {
	bucket, err := s.bucketKeyForRepo(repo, false)
	if err != nil || s.backgroundPaused(ctx, repo, bucket) {
		return false
	}
	if tracker := s.hosts().rateTrackers[bucket]; tracker != nil {
		backoff, wait, providerReset := tracker.BackoffWithProviderReset()
		if providerReset && wait > maxWorkerRateWait {
			return false
		}
		if backoff && !waitForRateLimit(ctx, wait) {
			return false
		}
	}
	return ctx.Err() == nil && s.IsTrackedRepoByIdentity(repoPlatform(repo), repo.Owner, repo.Name, repo.PlatformHost) && s.repoEligibility([]RepoRef{repo}, nil, true)[bucket]
}

// readAddedRepo lists repo in one slot and reads the rest in another, so
// neither the running sync nor another download holds back the list. The
// follow-up sync reads a repository the rate limits don't admit here.
func (s *Syncer) readAddedRepo(ctx context.Context, repo RepoRef, lists, downloads chan struct{}) {
	ctx = WithSyncSpendKind(WithSyncBudget(withBackgroundResponseTimeout(ctx)), SyncSpendDetail)
	ctx = withRepositoryFeatureCooldownBypass(withDrainTimeouts(ctx), s.featureCooldowns.currentGeneration())
	acquire := func(slots chan struct{}) bool {
		select {
		case slots <- struct{}{}:
			return true
		case <-ctx.Done():
			return false
		}
	}
	if !acquire(lists) {
		return
	}
	if !s.admitAddedRepo(ctx, repo) {
		<-lists
		return
	}
	var hooks sync.WaitGroup
	state := &runState{
		results: []RepoSyncResult{repoResult(repo)}, repoHooks: &hooks,
		completed: new(atomic.Int32), canceled: new(atomic.Bool), errMu: new(sync.Mutex),
		lastErr: new(string), lastErrorCode: new(SyncErrorCode),
		lastErrorCeilingKey: new(string), lastErrorCeilingResetAt: new(string),
	}
	first := newFirstSync()
	go func() {
		defer close(first.done)
		s.syncAdmittedRepo(ctx, repoWork{repo: repo, first: first}, state)
	}()
	select {
	case <-first.done:
		<-lists
	case <-first.paused:
		<-lists
		if acquire(downloads) {
			first.proceed <- s.admitAddedRepo(ctx, repo)
			defer func() { <-downloads }()
		}
	}
	<-first.done
	hooks.Wait()
}

// startClaimedRunLocked registers and starts work whose single-flight slot is
// already owned. The caller must hold lifecycleMu and must have checked stopped.
func (s *Syncer) startClaimedRunLocked(
	ctx context.Context,
	bypassNextSyncAfter bool,
	priorityRepos []RepoRef,
	onlyRepos []RepoRef,
	bypassRepos []RepoRef,
	fullGeneration uint64,
) {
	merged, cancel := s.mergeWithRunCtx(ctx)
	s.wg.Go(func() {
		defer cancel()
		s.runOnceWithSlot(
			merged,
			bypassNextSyncAfter,
			priorityRepos,
			onlyRepos,
			bypassRepos,
			true,
			fullGeneration,
		)
	})
}

func (s *Syncer) launchClaimedRun(
	ctx context.Context,
	bypassNextSyncAfter bool,
	priorityRepos []RepoRef,
	onlyRepos []RepoRef,
	bypassRepos []RepoRef,
	fullGeneration uint64,
) bool {
	if !s.SyncEnabled() {
		return false
	}
	s.lifecycleMu.Lock()
	if s.stopped {
		s.lifecycleMu.Unlock()
		return false
	}
	s.startClaimedRunLocked(
		ctx, bypassNextSyncAfter, priorityRepos, onlyRepos, bypassRepos, fullGeneration,
	)
	s.lifecycleMu.Unlock()
	return true
}

// runState holds the per-RunOnce mutable state shared by the
// worker pool. Extracted into a struct so runWorker can be a
// directly testable method instead of an inline closure.
type runState struct {
	archived                []repoObservation // protected by errMu until workers finish
	completed               *atomic.Int32
	maxShown                *atomic.Int32
	errMu                   *sync.Mutex
	lastErr                 *string
	lastErrorCode           *SyncErrorCode
	lastErrorCeilingKey     *string
	lastErrorCeilingResetAt *string
	// canceled is latched to true at the moment any goroutine
	// observes ctx cancellation while work is still outstanding.
	// RunOnce uses this flag (rather than a completed-count
	// heuristic) to decide whether the run was canceled, so a
	// misbehaving syncRepo that ignores ctx and returns success
	// cannot mask cancellation.
	canceled *atomic.Bool
	total    int
	// results is a preallocated slice indexed by repo position so
	// OnSyncCompleted receives results in the configured repo order
	// regardless of worker completion order. Each index is written
	// by exactly one worker, so no mutex is needed.
	results []RepoSyncResult
	// repoHooks tracks onRepoSynced invocations the workers started. The pass
	// joins it before publishing its terminal status.
	repoHooks *sync.WaitGroup
	// exhausted collects buckets that crossed their reserve while the pass
	// was running. Eligibility is computed once before dispatch, so without
	// this the detail and comment drains would keep spending a credential the
	// workers had already stopped using. Written by every worker, so it is a
	// sync.Map rather than the plain eligibility map.
	exhausted *sync.Map
	// longWait excludes workers' long-wait skips from follow-on drains without
	// excluding the bucket from its normal sync cadence.
	longWait *sync.Map
	// firstSyncs tracks the goroutines of syncs that can pause.
	firstSyncs sync.WaitGroup
}

// repoWork pairs a repo with its index in the configured repo list
// so workers can write results to the correct preallocated slot.
type repoWork struct {
	index int
	repo  RepoRef
	// first is set for a new repository whose sync pauses after its pull
	// request list. The pass hands it out twice: with start set to begin the
	// sync, and again to continue it.
	first *firstSync
	start bool
}

// firstSync is the sync of a new repository, which pauses once its open pull
// requests are stored. Reading one new repository in full can take minutes, so
// the pass lists all of them first. The paused sync keeps its list and what it
// decided from it, so continuing repeats no request.
type firstSync struct {
	paused  chan struct{}
	proceed chan bool // buffered, so a sync that already ended takes no reader
	done    chan struct{}
}

func newFirstSync() *firstSync {
	return &firstSync{
		paused: make(chan struct{}), proceed: make(chan bool, 1), done: make(chan struct{}),
	}
}

// errSyncThrottled ends a paused sync that the rate limits no longer admit.
var errSyncThrottled = errors.New("skipped: rate limit throttled")

// pause returns when a worker continues the sync, or an error to end it.
func (f *firstSync) pause(ctx context.Context) error {
	close(f.paused)
	select {
	case proceed := <-f.proceed:
		if !proceed {
			return errSyncThrottled
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// listing reports whether the sync has reached neither its pause nor its end.
func (f *firstSync) listing() bool {
	if f == nil {
		return false
	}
	select {
	case <-f.paused:
		return false
	case <-f.done:
		return false
	default:
		return true
	}
}

func (s *Syncer) recordRunError(
	state *runState,
	repo RepoRef,
	err error,
	errMessage string,
) {
	errorCode := syncErrorCodeFor(err)
	ceilingKey := ""
	ceilingResetAt := ""
	if errorCode == SyncErrorCodeLocalCeilingExhausted {
		identity, identityErr := s.identityForRepo(repo, false)
		if identityErr == nil {
			ceilingKey = RateStatusKey(
				string(repoPlatform(repo)), identity.Host, identity.Principal,
			)
		}
		if exhausted, ok := errors.AsType[*syncBudgetExhaustedError](err); ok {
			ceilingResetAt = exhausted.resetAt.UTC().Format(time.RFC3339)
		}
	}

	state.errMu.Lock()
	defer state.errMu.Unlock()
	if *state.lastErrorCode == SyncErrorCodeLocalCeilingExhausted &&
		errorCode != SyncErrorCodeLocalCeilingExhausted {
		return
	}
	*state.lastErr = errMessage
	*state.lastErrorCode = errorCode
	*state.lastErrorCeilingKey = ceilingKey
	*state.lastErrorCeilingResetAt = ceilingResetAt
}

// runWorker drains the work channel until it is closed or ctx
// is canceled. It is the body of each goroutine spawned by
// RunOnce. Extracted from the inline closure so cancellation
// behavior can be unit-tested directly without racing against
// the dispatch loop.
func (s *Syncer) runWorker(
	ctx context.Context,
	work <-chan repoWork,
	state *runState,
) {
	for item := range work {
		// Defense-in-depth against the dispatch race: the
		// dispatch loop pre-checks ctx before its select, but
		// a cancel can still land in the micro-window between
		// the pre-check and the select, in which case Go's
		// select may pick the send branch and hand this worker
		// a repo that should never have been enqueued. Bail
		// here before logging or starting any work, and latch
		// the canceled flag so RunOnce reports the run as
		// canceled regardless of how many repos happened to
		// finish in parallel.
		if ctx.Err() != nil {
			state.canceled.Store(true)
			return
		}
		if item.first != nil && !item.start {
			select {
			case <-item.first.paused:
			case <-item.first.done:
				// It ended before its list, and is already counted.
				continue
			}
		}
		if !s.admitRepo(ctx, item, state) {
			switch {
			case item.start:
				close(item.first.done)
			case item.first != nil:
				item.first.proceed <- false
				<-item.first.done
			}
			continue
		}
		switch {
		case item.start:
			state.firstSyncs.Go(func() {
				defer close(item.first.done)
				s.syncAdmittedRepo(ctx, item, state)
			})
			select {
			case <-item.first.paused:
			case <-item.first.done:
			}
		case item.first != nil:
			item.first.proceed <- true
			<-item.first.done
		default:
			s.syncAdmittedRepo(ctx, item, state)
		}
	}
}

// admitRepo applies the rate limits before a worker spends requests on repo. It
// waits out a short backoff, and records the skip when it returns false.
func (s *Syncer) admitRepo(ctx context.Context, item repoWork, state *runState) bool {
	repo, index := item.repo, item.index
	bucket, bucketErr := s.bucketKeyForRepo(repo, false)
	if bucketErr != nil {
		errMessage := bucketErr.Error()
		s.recordRunError(state, repo, bucketErr, errMessage)
		s.recordRepoSync(repo, bucketErr)
		state.results[index].Error = errMessage
		return false
	}
	// Check the credential's reserve and the tracker's separate backoff.
	//
	// Crossing the reserve mid-pass skips the repository rather than
	// sleeping the worker until reset. Dispatch already reports the same
	// result for buckets that were over their reserve before the pass
	// began, and holding a worker for up to an hour would let one spent
	// credential occupy the whole pool while repositories on healthy
	// credentials wait behind it. The next pass re-admits this one.
	exhausted := s.backgroundReserveExhausted(repo, QuotaResourceREST, false)
	var backoff, providerReset bool
	var wait time.Duration
	if rt := s.hosts().rateTrackers[bucket]; rt != nil {
		backoff, wait, providerReset = rt.BackoffWithProviderReset()
	}
	longWait := backoff && providerReset && wait > maxWorkerRateWait && withUserRefreshForRepo(ctx, repo).Value(userRefreshKey{}) == nil
	if exhausted || longWait || s.backgroundPaused(ctx, repo, bucket) {
		state.results[index].Error = errSyncThrottled.Error()
		// A pause skips only this repository: a user-refreshed one may share
		// the bucket, and revokeExhaustedBuckets rechecks the pause.
		if exhausted && state.exhausted != nil {
			state.exhausted.Store(bucket, struct{}{})
		}
		if longWait && state.longWait != nil {
			state.longWait.Store(bucket, struct{}{})
		}
		// A paused sync counts itself when it resumes, including a failed list.
		if item.first == nil || item.start {
			s.publishMonotonicProgress(state, state.completed.Add(1))
		}
		return false
	}
	if backoff {
		s.publishStatus(&SyncStatus{
			Running:  true,
			Progress: "rate limited, waiting " + formatRateLimitWait(wait),
		})
		if !waitForRateLimit(ctx, wait) {
			state.canceled.Store(true)
			return false
		}
	}
	return true
}

func waitForRateLimit(ctx context.Context, wait time.Duration) bool {
	select {
	case <-time.After(wait):
		return true
	case <-ctx.Done():
		return false
	}
}

// syncAdmittedRepo syncs one repository of the pass and records its result.
func (s *Syncer) syncAdmittedRepo(ctx context.Context, item repoWork, state *runState) {
	repo := item.repo
	repoName := repo.Owner + "/" + repo.Name
	slog.Info("syncing repo", "repo", repoName)
	nativeResultKey := repoFailKey(repo)
	s.nativeStackResults.Delete(nativeResultKey)
	observation := repoObservation{resolved: repo}
	repoCtx, observed := withListETagObservations(withDrainRepoTimeout(withUserRefreshForRepo(ctx, repo), repo))
	var afterFirstList func(context.Context) error
	if item.first != nil {
		afterFirstList = item.first.pause
	}
	err := s.syncRepoResolving(repoCtx, repo, &observation, afterFirstList)
	if errors.Is(err, errSyncThrottled) {
		s.publishMonotonicProgress(state, state.completed.Add(1))
		return
	}
	resolved := observation.resolved
	if nativeResult, ok := s.nativeStackResults.LoadAndDelete(nativeResultKey); ok {
		state.results[item.index].GitHubNativeStacks = nativeResult.(*GitHubNativeStackSyncResult)
	}
	if err != nil {
		// Bail without counting this repo only when the
		// *run* context itself is canceled and the error
		// reflects that. Per-request timeouts also come
		// back as wrapped context.DeadlineExceeded but
		// must reach the normal error path so they're
		// captured in lastErr instead of being silently
		// dropped.
		if ctx.Err() != nil &&
			(errors.Is(err, context.Canceled) ||
				errors.Is(err, context.DeadlineExceeded)) {
			state.canceled.Store(true)
			return
		}
		errStr := err.Error()
		if syncBudgetWait(err) {
			slog.Info("repo waits for sync budget", "repo", repoName, "err", err)
		} else {
			slog.Error("sync repo failed", "repo", repoName, "err", err)
		}
		s.recordRunError(state, repo, err, errStr)
		recordWorkerTimeout(repoCtx, err)
		state.results[item.index].setError(err)
	} else if resolved.Archived {
		state.errMu.Lock()
		state.archived = append(state.archived, observation)
		state.errMu.Unlock()
	}
	// Latch the canceled flag if ctx was canceled during
	// syncRepo. A misbehaving Client implementation can
	// ignore ctx and return nil (or a non-context error)
	// even after cancellation; without this check the run
	// would fall through to the success path and fire
	// onSyncCompleted for what the user asked to cancel.
	if ctx.Err() != nil {
		state.canceled.Store(true)
		return
	}
	s.recordRepoSync(resolved, err)
	if err == nil {
		s.saveListETags(ctx, resolved, observed)
	}
	s.startRepoSyncedHook(state, item.index)
	done := state.completed.Add(1)
	s.publishMonotonicProgress(state, done)
}

// startRepoSyncedHook hands a finished repository to onRepoSynced without
// waiting for the rest of the pass. Stack projection needs only what this
// repository's sync wrote, so holding it behind every other repository and the
// detail and comment drains delayed new stacks by minutes. The hook gets a copy
// of the result so it never shares a slot with the end-of-pass hook.
func (s *Syncer) startRepoSyncedHook(state *runState, index int) {
	if s.onRepoSynced == nil || state.repoHooks == nil {
		return
	}
	result := []RepoSyncResult{state.results[index]}
	state.repoHooks.Go(func() {
		s.RunUnderStackProjection(func() {
			s.dropStaleNativeStackResults(result)
			s.onRepoSynced(result)
		})
	})
}

func (result *RepoSyncResult) setError(err error) {
	result.Error = err.Error()
	result.PartialFailure, _ = ExclusivePartialSyncFailure(err)
}

func syncErrorCodeFor(err error) SyncErrorCode {
	if errors.Is(err, platform.ErrSyncBudgetExhausted) {
		return SyncErrorCodeLocalCeilingExhausted
	}
	return ""
}

// backgroundPaused reports whether a server-directed pause holds repo's work. A
// user refresh of repo bypasses it.
func (s *Syncer) backgroundPaused(ctx context.Context, repo RepoRef, bucket string) bool {
	tracker := s.hosts().rateTrackers[bucket]
	return tracker != nil && !tracker.PausedUntil().IsZero() &&
		withUserRefreshForRepo(ctx, repo).Value(userRefreshKey{}) == nil
}

const maxWorkerRateWait = 5 * time.Second

// revokeExhaustedBuckets clears eligibility for credentials that have reached
// their reserve, or been paused, since eligibility was computed. It folds in the
// markers workers recorded and re-reads the current pools, because a credential
// can cross its reserve on the very last repository that uses it, leaving no
// later worker to notice. A paused bucket stays eligible for a user refresh.
func (s *Syncer) revokeExhaustedBuckets(
	ctx context.Context, eligibleBuckets map[string]bool, state *runState, repos []RepoRef,
) {
	if state != nil && state.exhausted != nil {
		state.exhausted.Range(func(key, _ any) bool {
			eligibleBuckets[key.(string)] = false
			return true
		})
	}
	checked := make(map[string]struct{}, len(eligibleBuckets))
	unpaused := make(map[string]bool, len(eligibleBuckets))
	for _, repo := range repos {
		bucket, err := s.bucketKeyForRepo(repo, false)
		if err != nil || !eligibleBuckets[bucket] {
			continue
		}
		unpaused[bucket] = unpaused[bucket] || !s.backgroundPaused(ctx, repo, bucket)
		if _, seen := checked[bucket]; seen {
			continue
		}
		checked[bucket] = struct{}{}
		if s.backgroundReserveExhausted(repo, QuotaResourceREST, false) {
			eligibleBuckets[bucket] = false
		}
	}
	for bucket := range checked {
		eligibleBuckets[bucket] = eligibleBuckets[bucket] && unpaused[bucket]
	}
}

// detailPhaseProgress is the running progress once every repository's index
// has finished, while the detail and comment drains spend the remaining budget.
const detailPhaseProgress = "refreshing details"

// publishMonotonicProgress publishes a progress update only if done
// is the highest value seen so far. The final "total/total" reports
// the detail phase instead, because detail drain still runs after
// index completes.
// Both worker completions and throttled-repo skips use this to
// guarantee SSE progress never regresses.
func (s *Syncer) publishMonotonicProgress(
	state *runState, done int32,
) {
	if int(done) > state.total {
		return
	}
	// Claim the count and publish it under the same lock. Otherwise an
	// earlier worker can publish after a later one and regress the status.
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if done <= state.maxShown.Load() {
		return
	}
	state.maxShown.Store(done)
	progress := fmt.Sprintf("%d/%d", done, state.total)
	if int(done) == state.total {
		progress = detailPhaseProgress
	}
	s.publishStatusLocked(&SyncStatus{
		Running:  true,
		Progress: progress,
	})
}

func repoResult(r RepoRef) RepoSyncResult {
	host := r.PlatformHost
	if host == "" {
		host = "github.com"
	}
	return RepoSyncResult{Platform: repoPlatform(r), Owner: r.Owner, Name: r.Name, PlatformHost: host}
}

// RunOnce performs a single sync pass across all configured repos.
// If a sync is already in progress it returns immediately (single-flight).
//
// SetParallelism bounds the main workers. Repositories added during the
// pass share separate listing and download slots of the same size.
func (s *Syncer) RunOnce(ctx context.Context) {
	if !s.AutomaticSyncEnabled() {
		return
	}
	s.runOnce(ctx, false, nil, nil)
}

func (s *Syncer) runOnce(
	ctx context.Context,
	bypassNextSyncAfter bool,
	priorityRepos []RepoRef,
	onlyRepos []RepoRef,
) {
	s.runOnceWithSlot(ctx, bypassNextSyncAfter, priorityRepos, onlyRepos, nil, false, 0)
}

func (s *Syncer) runOnceWithSlot(
	ctx context.Context,
	bypassNextSyncAfter bool,
	priorityRepos []RepoRef,
	onlyRepos []RepoRef,
	bypassRepos []RepoRef,
	slotClaimed bool,
	fullGeneration uint64,
) {
	if !s.SyncEnabled() {
		if slotClaimed {
			s.releaseRunSlotWithStatus(nil, fullGeneration)
		}
		return
	}
	s.runMu.Lock()
	if !slotClaimed {
		if s.running.Load() {
			if bypassNextSyncAfter || onlyRepos == nil && s.exclusiveRun {
				s.coalescePendingRunLocked(
					bypassNextSyncAfter, priorityRepos, onlyRepos,
				)
				s.pendingRun.startupRetryRepos = appendUniqueRepoRefs(
					s.pendingRun.startupRetryRepos, bypassRepos,
				)
			}
			s.runMu.Unlock()
			return
		}
		s.running.Store(true)
		s.exclusiveRun = onlyRepos != nil
	}
	for key, last := range s.startupRepoSyncTimes {
		if _, exists := s.nextSyncAfter[key]; !exists && s.hosts().rateTrackers[key] != nil {
			s.nextSyncAfter[key] = last.Add(s.interval)
		}
	}
	s.startupRepoSyncTimes = nil
	startedAt := time.Now()
	if onlyRepos == nil && s.syncTicker != nil {
		// The next tick must not precede the deadlines based on startedAt.
		s.syncTicker.Reset(s.interval)
	}
	s.runMu.Unlock()
	var terminalStatus *SyncStatus
	defer func() {
		// Serialize the terminal snapshot with slot release. A new run may
		// claim runMu as soon as running becomes false, but its Running:true
		// publication must follow this pass's terminal status.
		s.lockRunCompletion()
		if terminalStatus != nil && ctx.Err() != nil {
			// Cancellation cannot establish a fresh backlog count.
			terminalStatus.DetailRefreshOverdue = s.Status().DetailRefreshOverdue
			terminalStatus.overdueSnapshot = s.Status().overdueSnapshot
		}
		failure := "sync canceled"
		if terminalStatus != nil {
			failure = terminalStatus.LastError
		}
		s.settleFullSyncLocked(fullGeneration, failure)
		pending := s.pendingRun
		s.pendingRun = nil
		if pending != nil && !s.AutomaticSyncEnabled() && !pending.bypassNextSyncAfter {
			pending.startupRetryRepos = nil
			if len(pending.bypassRepos) == 0 {
				pending = nil
			} else {
				pending.full = false
				pending.onlyRepos = pending.bypassRepos
			}
		}
		if pending == nil {
			s.running.Store(false)
			s.exclusiveRun = false
		} else {
			// Keep ownership of the single-flight slot while the accepted
			// follow-up is registered. New arrivals coalesce behind it.
			s.exclusiveRun = !pending.full
		}
		s.runMu.Unlock()
		if pending == nil {
			if terminalStatus != nil {
				s.publishStatusLocked(terminalStatus)
			}
			s.statusMu.Unlock()
			// A completed sync can change archive eligibility, for example by
			// clearing a repository feature cooldown, so the idle archive
			// worker must not wait out its backoff to notice.
			s.WakeArchive()
			return
		}
		s.statusMu.Unlock()
		only := pending.onlyRepos
		if pending.full {
			only = nil
		}
		// The queued request's caller may be gone; the syncer's run context
		// alone bounds this run.
		pendingCtx := context.Background()
		if pending.bypassNextSyncAfter || !pending.full {
			pendingCtx = WithUserRefresh(pendingCtx)
		} else if len(pending.bypassRepos) > 0 {
			pendingCtx = context.WithValue(pendingCtx, userRefreshReposKey{}, pending.bypassRepos)
		}
		launched := s.launchClaimedRun(
			pendingCtx,
			pending.bypassNextSyncAfter,
			pending.priorityRepos,
			only,
			appendUniqueRepoRefs(pending.bypassRepos, pending.startupRetryRepos),
			pending.fullGeneration,
		)
		if !launched {
			s.releaseRunSlotWithStatus(terminalStatus, pending.fullGeneration)
		}
	}()

	ctx = withBackgroundResponseTimeout(ctx)
	rateLimitSnapshotCtx := ctx
	if bypassNextSyncAfter {
		ctx = withRepositoryFeatureCooldownBypass(
			ctx, s.featureCooldowns.currentGeneration(),
		)
	} else if len(bypassRepos) > 0 {
		ctx = withRepositoryFeatureCooldownBypassForRepos(
			ctx, s.featureCooldowns.currentGeneration(), bypassRepos,
		)
	}

	// Mark context so the budget transport counts HTTP calls
	// made during background sync. User-initiated server
	// handler paths do not carry this key and are not counted.
	ctx = WithSyncSpendKind(WithSyncBudget(ctx), SyncSpendDetail)
	var pass *syncPass
	if onlyRepos == nil && s.onSyncFailed != nil {
		pass = &syncPass{}
		ctx = context.WithValue(ctx, syncPassKey{}, pass)
	}
	s.convertPendingGitHubRepositories(ctx)

	s.reposMu.Lock()
	repos := slices.Clone(s.repos)
	s.reposMu.Unlock()
	if onlyRepos != nil {
		repos = selectRepos(repos, onlyRepos)
	}
	nextAfter := s.nextSyncAfter
	if bypassNextSyncAfter {
		nextAfter = nil
	}
	// Computed over the selected set before still-archived refs drop
	// out, so buckets holding only archived repositories keep an entry
	// for the cadence advance below.
	archivedEligibility := s.repoEligibility(repos, nextAfter, ctx.Value(userRefreshKey{}) != nil)
	archivedBypassEligibility := s.repoEligibility(
		selectRepos(repos, bypassRepos), nil, true,
	)
	ctx = withDrainTimeouts(ctx)
	repos, archived := s.reconcileArchivedRepos(
		ctx,
		repos,
		archivedEligibility,
		bypassRepos,
		archivedBypassEligibility,
	)
	repos = prioritizeRepos(repos, priorityRepos)

	total := len(repos)
	s.publishStatus(&SyncStatus{
		Running:  true,
		Progress: fmt.Sprintf("0/%d", total),
	})
	slog.Info("sync started", "repos", total)
	s.resetPendingCommentSyncs()

	workers := min(max(int(s.parallelism.Load()), 1), total)

	work := make(chan repoWork)
	results := make([]RepoSyncResult, total)
	for i, r := range repos {
		results[i] = repoResult(r)
	}

	if rateLimitSnapshotCtx.Err() == nil {
		refreshed := s.refreshRateLimitSnapshots(rateLimitSnapshotCtx)
		s.clearRecoveredRateLimitGates(refreshed, nextAfter, s.interval)
	}
	cadenceEligibleBuckets := s.repoEligibility(repos, nextAfter, ctx.Value(userRefreshKey{}) != nil)
	bypassEligibleBuckets := s.repoEligibility(
		selectRepos(repos, bypassRepos), nil, true,
	)
	eligibleBuckets := maps.Clone(cadenceEligibleBuckets)
	activeRepos := make([]RepoRef, 0, len(repos))

	var (
		completed               atomic.Int32
		maxShown                atomic.Int32
		errMu                   sync.Mutex
		lastErr                 string
		lastErrorCode           SyncErrorCode
		lastErrorCeilingKey     string
		lastErrorCeilingResetAt string
		canceled                atomic.Bool
		wg                      sync.WaitGroup
		repoHooks               sync.WaitGroup
	)
	// Registered after the terminal-status defer so it runs first: the pass
	// reports completion, and the UI refetches, only after every per-repository
	// hook has written its result.
	defer repoHooks.Wait()

	state := &runState{
		completed:               &completed,
		maxShown:                &maxShown,
		errMu:                   &errMu,
		lastErr:                 &lastErr,
		lastErrorCode:           &lastErrorCode,
		lastErrorCeilingKey:     &lastErrorCeilingKey,
		lastErrorCeilingResetAt: &lastErrorCeilingResetAt,
		canceled:                &canceled,
		total:                   total,
		results:                 results,
		repoHooks:               &repoHooks,
		exhausted:               &sync.Map{},
		longWait:                &sync.Map{},
	}
	for range workers {
		wg.Go(func() {
			s.runWorker(ctx, work, state)
		})
	}

	admitted := func(bucket string, repo RepoRef) bool {
		return cadenceEligibleBuckets[bucket] ||
			repoMatchesAnyIntent(repo, bypassRepos) && bypassEligibleBuckets[bucket]
	}
	send := func(item repoWork) bool {
		select {
		case work <- item:
			return true
		case <-ctx.Done():
			canceled.Store(true)
			return false
		}
	}
	// A few new repositories all get a worker at once, so only more of them
	// are listed first.
	var unlisted []int
	for i, r := range repos {
		if bucket, err := s.bucketKeyForRepo(r, false); err == nil && admitted(bucket, r) && s.needsInitialClone(ctx, r) {
			unlisted = append(unlisted, i)
		}
	}
	if len(unlisted) <= workers {
		unlisted = nil
	}
	started := make(map[int]*firstSync, len(unlisted))

	var deferred []repoWork
dispatch:
	for i, r := range repos {
		bucket, err := s.bucketKeyForRepo(r, false)
		if err != nil {
			s.recordRunError(state, r, err, err.Error())
			s.observeRepoFailure(ctx, r, err)
			s.recordRepoSync(r, err)
			results[i].Error = err.Error()
			done := completed.Add(1)
			s.publishMonotonicProgress(state, done)
			continue
		}
		if !admitted(bucket, r) {
			results[i].Error = errSyncThrottled.Error()
			done := completed.Add(1)
			s.publishMonotonicProgress(state, done)
			continue
		}
		eligibleBuckets[bucket] = true
		activeRepos = append(activeRepos, r)
		// Check ctx before entering the select. Go's select picks
		// pseudo-randomly when both branches are ready, so a naked
		// `select { case work <- r: case <-ctx.Done(): }` can still
		// hand a repo to a ready worker after the run has been
		// canceled. The pre-check biases the loop toward cancel so
		// the dispatch reliably stops once ctx is done.
		if ctx.Err() != nil {
			canceled.Store(true)
			break dispatch
		}
		// Repositories before the first new one keep their turn.
		if len(unlisted) > 0 && i == unlisted[0] {
			for _, n := range unlisted {
				if hostTimedOut(ctx, repos[n]) {
					continue
				}
				first := newFirstSync()
				if !send(repoWork{index: n, repo: repos[n], first: first, start: true}) {
					break dispatch
				}
				started[n] = first
			}
		}
		item := repoWork{index: i, repo: r, first: started[i]}
		if hostTimedOut(ctx, r) || item.first.listing() {
			deferred = append(deferred, item)
			continue
		}
		if !send(item) {
			break dispatch
		}
	}
	for _, item := range deferred {
		if ctx.Err() != nil {
			canceled.Store(true)
			break
		}
		send(item)
	}
	close(work)
	wg.Wait()
	// End a sync that lost its turn, such as when its credential was removed.
	for _, first := range started {
		select {
		case first.proceed <- false:
		default:
		}
	}
	state.firstSyncs.Wait()
	drainEligibleBuckets := maps.Clone(eligibleBuckets)
	state.longWait.Range(func(key, _ any) bool {
		bucket := key.(string)
		if rt := s.hosts().rateTrackers[bucket]; rt != nil {
			backoff, wait, providerReset := rt.BackoffWithProviderReset()
			if backoff && providerReset && wait > maxWorkerRateWait {
				drainEligibleBuckets[bucket] = false
				return true
			}
		}
		state.longWait.Delete(bucket)
		return true
	})

	var failedDetails map[string]bool
	// Detail drain: fetch full details for highest-priority items
	// within the per-host budget. Runs after index scan completes.
	if !canceled.Load() && ctx.Err() == nil {
		// Eligibility was computed before the pass, so it cannot know which
		// credentials ran out while the pass was in flight. Re-check every
		// bucket rather than trusting only the workers' markers: the last
		// repository on a credential can spend the headroom with no later
		// repository left to observe it.
		s.revokeExhaustedBuckets(ctx, eligibleBuckets, state, activeRepos)
		s.revokeExhaustedBuckets(ctx, drainEligibleBuckets, state, activeRepos)
		failedDetails = s.drainDetailQueue(ctx, drainEligibleBuckets, activeRepos)
	}

	if !canceled.Load() && ctx.Err() == nil {
		// The detail drain spends the same credentials, so re-check again
		// before the comment drain rather than reusing a map the drain that
		// just ran may have invalidated.
		s.revokeExhaustedBuckets(ctx, eligibleBuckets, state, activeRepos)
		s.revokeExhaustedBuckets(ctx, drainEligibleBuckets, state, activeRepos)
		s.drainPendingCommentSyncs(ctx, drainEligibleBuckets)
		for bucket, eligible := range drainEligibleBuckets {
			if _, skipped := state.longWait.Load(bucket); !eligible && !skipped {
				eligibleBuckets[bucket] = false
			}
		}
	}
	if !canceled.Load() && ctx.Err() == nil {
		s.recordDrainTimeouts(ctx, state, results)
		for _, repo := range append(archived, state.archived...) {
			s.finishArchivedRepo(ctx, repo, state)
		}
		results = state.results
		s.finishSyncPass(pass)
	}

	// Use a latched flag (set by the dispatch loop and workers at
	// the moment they observe ctx cancellation) rather than a
	// completed-count heuristic. A misbehaving syncRepo that
	// ignores ctx and returns success would otherwise let the
	// run fall through to onSyncCompleted even though the user
	// asked to cancel. A full receipt also requires its completion
	// hooks to finish before cancellation can be reported as success.
	if canceled.Load() || fullGeneration > 0 && ctx.Err() != nil {
		err := ctx.Err()
		if err == nil {
			err = context.Canceled
		}
		slog.Info("sync canceled", "repos", total, "err", err)
		terminalStatus = &SyncStatus{
			Running:   false,
			LastRunAt: time.Now().UTC(),
			LastError: err.Error(),
		}
		return
	}

	if rateLimitSnapshotCtx.Err() == nil {
		s.RefreshRateLimitSnapshots(rateLimitSnapshotCtx)
	}
	if onlyRepos == nil {
		for bucket, eligible := range cadenceEligibleBuckets {
			if eligible && !eligibleBuckets[bucket] {
				cadenceEligibleBuckets[bucket] = false
			}
		}
		// Archived-only buckets are absent from eligibleBuckets — their
		// refs dropped out before it was computed — but an attempted
		// archived refresh must advance the bucket's cadence gate too,
		// or the refresh would rerun every base interval regardless of
		// throttle factor. The post-reconciliation value wins for
		// buckets present in both maps.
		advance := maps.Clone(archivedEligibility)
		maps.Copy(advance, cadenceEligibleBuckets)
		s.advanceNextSync(advance, s.nextSyncAfter, s.interval, startedAt)
	}

	slog.Info("sync complete", "repos", total)

	if s.onSyncCompleted != nil {
		// The drains can save a retarget or merge after a repository's early
		// projection, so the end-of-pass hook reconciles stacks again. Join the
		// early projections first so none of them lands after it.
		repoHooks.Wait()
		s.RunUnderStackProjection(func() {
			s.dropStaleNativeStackResults(results)
			s.onSyncCompleted(results)
		})
	}

	overdue := s.overdueDetails(ctx, failedDetails)
	terminalStatus = &SyncStatus{
		Running:                 false,
		LastRunAt:               time.Now().UTC(),
		LastError:               lastErr,
		LastErrorCode:           lastErrorCode,
		LastErrorCeilingKey:     lastErrorCeilingKey,
		LastErrorCeilingResetAt: lastErrorCeilingResetAt,
		DetailRefreshOverdue:    len(overdue),
		overdueSnapshot:         overdue,
	}
}

func (s *Syncer) settleFullSyncLocked(generation uint64, failure string) {
	if generation == 0 {
		return
	}
	s.fullSync.SettledGeneration = generation
	s.fullSync.LastError = failure
	if failure == "" {
		s.fullSync.SuccessfulGeneration = generation
	}
}

func (s *Syncer) releaseRunSlotWithStatus(status *SyncStatus, generation uint64) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.runMu.Lock()
	if s.pendingRun != nil && s.pendingRun.fullGeneration > generation {
		generation = s.pendingRun.fullGeneration
	}
	s.settleFullSyncLocked(generation, "sync canceled")
	s.running.Store(false)
	s.exclusiveRun = false
	s.pendingRun = nil
	s.runMu.Unlock()
	if status == nil {
		status = &SyncStatus{LastError: "sync canceled"}
	}
	s.publishStatusLocked(status)
}

// coalescePendingRunLocked records work accepted while another pass owns the
// single-flight slot. A full pass subsumes scoped work; the scoped repositories
// become priorities so the stronger request still reaches them first.
func (s *Syncer) coalescePendingRunLocked(
	bypassNextSyncAfter bool,
	priorityRepos []RepoRef,
	onlyRepos []RepoRef,
) {
	full := onlyRepos == nil
	bypassAll := bypassNextSyncAfter && full
	var bypassRepos []RepoRef
	if bypassNextSyncAfter && !full {
		bypassRepos = onlyRepos
	}
	if s.pendingRun == nil {
		s.pendingRun = &pendingSyncRun{
			bypassNextSyncAfter: bypassAll,
			full:                full,
			priorityRepos:       appendUniqueRepoRefs(nil, priorityRepos),
			onlyRepos:           uniqueRepoRefsPreservingNil(onlyRepos),
			bypassRepos:         appendUniqueRepoRefs(nil, bypassRepos),
		}
		return
	}

	pending := s.pendingRun
	pending.bypassNextSyncAfter = pending.bypassNextSyncAfter || bypassAll
	pending.bypassRepos = appendUniqueRepoRefs(pending.bypassRepos, bypassRepos)
	if full {
		if !pending.full {
			pending.priorityRepos = appendUniqueRepoRefs(
				pending.priorityRepos, pending.onlyRepos,
			)
			pending.onlyRepos = nil
			pending.full = true
		}
		pending.priorityRepos = appendUniqueRepoRefs(
			pending.priorityRepos, priorityRepos,
		)
		return
	}

	if pending.full {
		pending.priorityRepos = appendUniqueRepoRefs(
			pending.priorityRepos, onlyRepos,
		)
	} else {
		pending.onlyRepos = appendUniqueRepoRefs(pending.onlyRepos, onlyRepos)
	}
	pending.priorityRepos = appendUniqueRepoRefs(
		pending.priorityRepos, priorityRepos,
	)
}

func uniqueRepoRefsPreservingNil(repos []RepoRef) []RepoRef {
	if repos == nil {
		return nil
	}
	return appendUniqueRepoRefs(make([]RepoRef, 0, len(repos)), repos)
}

func appendUniqueRepoRefs(dst []RepoRef, repos []RepoRef) []RepoRef {
	for _, repo := range repos {
		if slices.ContainsFunc(dst, func(existing RepoRef) bool {
			return sameRepoIntent(existing, repo)
		}) {
			continue
		}
		dst = append(dst, repo)
	}
	return dst
}

func prioritizeRepos(repos, priorityRepos []RepoRef) []RepoRef {
	if len(repos) == 0 || len(priorityRepos) == 0 {
		return repos
	}

	priorityOrder := make(map[RepoRef]int, len(repos))
	for _, repo := range repos {
		for i, priority := range priorityRepos {
			if sameRepoIntent(repo, priority) {
				priorityOrder[repo] = i
				break
			}
		}
	}
	if len(priorityOrder) == 0 {
		return repos
	}

	out := slices.Clone(repos)
	slices.SortStableFunc(out, func(a, b RepoRef) int {
		ai, aOK := priorityOrder[a]
		bi, bOK := priorityOrder[b]
		switch {
		case aOK && bOK:
			return ai - bi
		case aOK:
			return -1
		case bOK:
			return 1
		default:
			return 0
		}
	})
	return out
}

// excludeArchivedRepos drops provider-archived repositories from a live sync
// pass. Archived repos stay tracked in s.repos for archive collection and
// API surfaces; only live polling skips them.
func excludeArchivedRepos(repos []RepoRef) []RepoRef {
	live := make([]RepoRef, 0, len(repos))
	skipped := make([]string, 0)
	for _, repo := range repos {
		if repo.Archived {
			skipped = append(skipped, repo.Owner+"/"+repo.Name)
			continue
		}
		live = append(live, repo)
	}
	if len(skipped) > 0 {
		slog.Debug("skipping archived repos in live sync", "repos", skipped)
	}
	return live
}

func selectRepos(repos, selectedRepos []RepoRef) []RepoRef {
	out := make([]RepoRef, 0, len(selectedRepos))
	for _, repo := range repos {
		if slices.ContainsFunc(selectedRepos, func(selected RepoRef) bool {
			return sameRepoIntent(repo, selected)
		}) {
			out = append(out, repo)
		}
	}
	return out
}

// sameRepoIntent matches stable provider identity whenever both refs have one.
// Route fallback is reserved for refs that have not yet been provider-verified.
func sameRepoIntent(a, b RepoRef) bool {
	if repoPlatform(a) != repoPlatform(b) ||
		!strings.EqualFold(repoHost(a), repoHost(b)) {
		return false
	}
	aKey := a.Key
	bKey := b.Key
	if !aKey.IsZero() && !bKey.IsZero() {
		return aKey == bKey
	}
	aRoute := repoPriorityKey(a)
	return aRoute != "" && aRoute == repoPriorityKey(b)
}

func repoMatchesAnyIntent(repo RepoRef, intents []RepoRef) bool {
	return slices.ContainsFunc(intents, func(intent RepoRef) bool {
		return sameRepoIntent(repo, intent)
	})
}

func repoPriorityKey(repo RepoRef) string {
	repoPath := strings.Trim(strings.TrimSpace(repo.RepoPath), "/")
	if repoPath == "" {
		owner := strings.Trim(strings.TrimSpace(repo.Owner), "/")
		name := strings.Trim(strings.TrimSpace(repo.Name), "/")
		if owner == "" || name == "" {
			return ""
		}
		repoPath = owner + "/" + name
	}
	return strings.ToLower(
		string(repoPlatform(repo)) + "/" + repoHost(repo) + "/" + repoPath,
	)
}
