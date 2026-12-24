package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cenkalti/backoff/v7"
	"golang.org/x/time/rate"

	"go.kenn.io/forge/internal/activityrelay"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

// RelayEndpointStatus is a process-local view of one relay subscription.
type RelayEndpointStatus struct {
	URL          string   `json:"url"`
	Owners       []string `json:"owners,omitempty"`
	Connected    bool     `json:"connected"`
	Incompatible bool     `json:"incompatible,omitempty"`
}

// RelayStatus is a process-local view of the active relay subscriptions,
// carried with sync status.
type RelayStatus struct {
	Connected    bool                  `json:"connected"`
	Incompatible bool                  `json:"incompatible,omitempty"`
	Endpoints    []RelayEndpointStatus `json:"endpoints,omitempty"`
	Recent       []RelayActivity       `json:"recent"`
}

type RelayActivity struct {
	ID         int64     `json:"id"`
	Repository string    `json:"repository"`
	Target     string    `json:"target" enum:"pull_request,pull_request_checks,workflow_runs,issue,repository_refs,repository"`
	Number     int       `json:"number"`
	ReceivedAt time.Time `json:"received_at"`
}

// RelayOptions configures one relay subscription owned by RunRelay.
type RelayOptions struct {
	URL    string
	Owners []string
	Client *http.Client
	// Backoff paces reconnect attempts. Nil selects jittered exponential
	// backoff from one second to a 30-second ceiling.
	Backoff backoff.BackOff
}

const (
	maxRelayRetryDelay = 30 * time.Second
	// relayStableAfter is how long a subscription must stay open before its
	// reconnect backoff resets.
	relayStableAfter = maxRelayRetryDelay
	maxRelayRecent   = 20
	// relayQueueLimit bounds refresh work waiting on provider budget; hints
	// beyond it are dropped and covered by ordinary syncing.
	relayQueueLimit = 1024
	// Workflow notifications have no ordinary-sync fallback.
	relayWorkflowReserve = 256

	// Relay refreshes may send relayRequestBurst requests at once and then
	// relayRequestsPerSecond, so at most 600 in any minute. GitHub refuses an
	// account's requests past 900 a minute, and scheduled syncs, page visits,
	// and the account's other tools need the rest.
	relayRequestBurst      = 240
	relayRequestsPerSecond = 6
)

// relayRequests is about how many REST requests refreshing target sends.
func relayRequests(target string) int {
	switch target {
	case activityrelay.WorkflowRuns, activityrelay.RepositoryRefs:
		return 0
	case activityrelay.PullRequest:
		return 12
	default:
		return 5
	}
}

type relayEndpointState struct {
	gen          uint64
	connected    bool
	incompatible bool
}

type relayRunState struct {
	relays []RelayOptions
	active map[int]relayEndpointState
	recent []RelayActivity
}

func (s *Syncer) notifyRelayReposChanged() {
	if s.relayReposCh == nil {
		return
	}
	select {
	case s.relayReposCh <- struct{}{}:
	default:
	}
}

func (s *Syncer) activeRelaySet(relays []RelayOptions) map[int]bool {
	trackedOwners := make(map[string]struct{})
	for _, repo := range s.TrackedRepos() {
		if repo.Archived || repoPlatform(repo) != platform.KindGitHub || !strings.EqualFold(repoHost(repo), "github.com") {
			continue
		}
		trackedOwners[strings.ToLower(strings.TrimSpace(repo.Owner))] = struct{}{}
	}
	wanted := make(map[int]bool, len(relays))
	for i, relay := range relays {
		if len(relay.Owners) == 0 {
			wanted[i] = true
			continue
		}
		for _, owner := range relay.Owners {
			if _, ok := trackedOwners[strings.ToLower(strings.TrimSpace(owner))]; ok {
				wanted[i] = true
				break
			}
		}
	}
	return wanted
}

func (s *Syncer) publishRelayStateLocked(state *relayRunState) {
	if len(state.active) == 0 {
		if s.Status().Relay != nil {
			status := *s.Status()
			status.Relay = nil
			s.storeStatusLocked(&status)
		}
		return
	}
	endpoints := make([]RelayEndpointStatus, 0, len(state.active))
	allConnected := true
	anyIncompatible := false
	for i, relay := range state.relays {
		ep, ok := state.active[i]
		if !ok {
			continue
		}
		if !ep.connected {
			allConnected = false
		}
		if ep.incompatible {
			anyIncompatible = true
		}
		endpoints = append(endpoints, RelayEndpointStatus{
			URL:          relay.URL,
			Owners:       slices.Clone(relay.Owners),
			Connected:    ep.connected,
			Incompatible: ep.incompatible,
		})
	}
	recent := make([]RelayActivity, len(state.recent))
	copy(recent, state.recent)
	status := *s.Status()
	status.Relay = &RelayStatus{
		Connected:    allConnected,
		Incompatible: anyIncompatible,
		Endpoints:    endpoints,
		Recent:       recent,
	}
	s.storeStatusLocked(&status)
}

func (s *Syncer) updateRelayEndpointState(state *relayRunState, index int, gen uint64, connected, incompatible bool) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	ep, ok := state.active[index]
	if !ok || ep.gen != gen {
		return
	}
	ep.connected = connected
	ep.incompatible = incompatible
	state.active[index] = ep
	s.publishRelayStateLocked(state)
}

// SetOnRelayRefresh installs the callback before the subscription starts. A
// pull request hint calls it once the pull request itself is stored and again
// when its comments, reviews, and checks are, so open views show a new title or
// state without waiting for the rest. A pull request whose current commit has
// no checks read yet gets only the second call, because views show missing
// checks as passed. Hints refresh in parallel, so the callback must be safe for
// concurrent use.
func (s *Syncer) SetOnRelayRefresh(fn func(context.Context, int64, string, int)) {
	s.onRelayRefresh = fn
}

// RunRelay keeps configured relay subscriptions open until ctx ends, routing
// hints through their per-owner partitions into one refresh queue so slow
// provider calls never stall any connection.
// Relays with explicit Owners connect only while at least one active
// github.com repository under those owners is tracked.
func (s *Syncer) RunRelay(ctx context.Context, relays ...RelayOptions) {
	if len(relays) == 0 {
		return
	}
	assigned := make(map[string]int)
	for i, relay := range relays {
		for _, owner := range relay.Owners {
			lower := strings.ToLower(strings.TrimSpace(owner))
			if lower == "" {
				continue
			}
			if _, exists := assigned[lower]; !exists {
				assigned[lower] = i
			}
		}
	}
	allowsFor := func(index int) func(string) bool {
		scoped := len(relays[index].Owners) > 0
		return func(owner string) bool {
			if ownerIndex, ok := assigned[strings.ToLower(strings.TrimSpace(owner))]; ok {
				return ownerIndex == index
			}
			return !scoped
		}
	}

	state := &relayRunState{
		relays: relays,
		active: make(map[int]relayEndpointState, len(relays)),
	}
	queue := &relayQueue{signal: make(chan struct{}, 1)}
	var workers sync.WaitGroup
	workers.Go(func() { s.drainRelayQueue(ctx, queue) })
	defer workers.Wait()

	running := make(map[int]context.CancelFunc, len(relays))
	defer func() {
		for _, cancel := range running {
			cancel()
		}
	}()
	var nextGen uint64
	reconcile := func() {
		wanted := s.activeRelaySet(relays)
		changed := false
		for i, cancel := range running {
			if wanted[i] {
				continue
			}
			cancel()
			delete(running, i)
			s.statusMu.Lock()
			delete(state.active, i)
			s.statusMu.Unlock()
			changed = true
		}
		for i, relay := range relays {
			if !wanted[i] || running[i] != nil {
				continue
			}
			subCtx, subCancel := context.WithCancel(ctx)
			running[i] = subCancel
			nextGen++
			gen := nextGen
			s.statusMu.Lock()
			state.active[i] = relayEndpointState{gen: gen}
			s.statusMu.Unlock()
			allows := allowsFor(i)
			workers.Go(func() {
				s.runRelaySubscription(subCtx, i, gen, relay, allows, queue, state)
			})
			changed = true
		}
		if changed {
			s.statusMu.Lock()
			s.publishRelayStateLocked(state)
			s.statusMu.Unlock()
		}
	}

	reconcile()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.relayReposCh:
			reconcile()
		}
	}
}

func (s *Syncer) runRelaySubscription(
	ctx context.Context,
	index int,
	gen uint64,
	options RelayOptions,
	allows func(string) bool,
	queue *relayQueue,
	state *relayRunState,
) {
	policy := options.Backoff
	if policy == nil {
		exponential := backoff.NewExponentialBackOff()
		exponential.InitialInterval = time.Second
		exponential.MaxInterval = maxRelayRetryDelay
		exponential.RandomizationFactor = 0.2
		exponential.Reset()
		policy = exponential
	}
	connected, incompatible := false, false
	// An outage logs one warning and, once a subscription is accepted again,
	// one reconnect notice. Only a stream that stays up ends the outage, so a
	// relay that accepts and drops at once cannot fill the log.
	warned, announced := false, false
	for ctx.Err() == nil {
		stream, err := activityrelay.Open(ctx, options.Client, options.URL)
		accepted := err == nil
		// Test err itself: NilAway cannot see through accepted that stream is set.
		if err == nil {
			if warned && !announced {
				slog.Info("relay subscription reconnected", "url", options.URL)
				announced = true
			}
			opened := time.Now()
			connected = true
			s.updateRelayEndpointState(state, index, gen, true, incompatible)
			err = stream.Read(func(hint activityrelay.Hint) {
				if incompatible {
					incompatible = false
					s.updateRelayEndpointState(state, index, gen, true, false)
				}
				s.receiveRelayHint(hint, allows, func(activity RelayActivity) {
					s.statusMu.Lock()
					defer s.statusMu.Unlock()
					ep, ok := state.active[index]
					if !ok || ep.gen != gen {
						return
					}
					s.relaySeq++
					activity.ID = s.relaySeq
					state.recent = append([]RelayActivity{activity}, state.recent[:min(maxRelayRecent-1, len(state.recent))]...)
					s.publishRelayStateLocked(state)
				}, queue)
			})
			_ = stream.Close()
			// An accepted stream that dies at once is still a failure; only a
			// stream that stayed up resets the backoff, so a relay or proxy
			// that accepts and immediately drops cannot cause a reconnect storm.
			if time.Since(opened) >= relayStableAfter {
				policy.Reset()
				warned, announced = false, false
			}
		}
		errIncompatible := errors.Is(err, activityrelay.ErrIncompatible)
		if errIncompatible && !incompatible {
			slog.Warn("relay message format is incompatible; update Forge and the relay to compatible versions", "url", options.URL)
		}
		nextIncompatible := incompatible || errIncompatible
		if connected || nextIncompatible != incompatible {
			connected = false
			incompatible = nextIncompatible
			s.updateRelayEndpointState(state, index, gen, false, incompatible)
		}
		if ctx.Err() != nil {
			return
		}
		if !warned {
			warned = true
			switch {
			case errIncompatible:
				// The incompatibility warning covers this outage.
			case accepted:
				slog.Warn("relay subscription dropped; reconnecting, normal syncing continues", "url", options.URL, "err", err)
			default:
				slog.Warn("cannot reach relay; retrying, normal syncing continues", "url", options.URL, "err", err)
			}
		}
		delay := policy.NextBackOff()
		if delay == backoff.Stop {
			delay = maxRelayRetryDelay
		}
		slog.Debug("retrying relay subscription", "url", options.URL, "next", delay, "err", err)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s *Syncer) receiveRelayHint(
	hint activityrelay.Hint,
	allows func(string) bool,
	record func(RelayActivity),
	queue *relayQueue,
) {
	if !s.SyncEnabled() {
		return
	}
	repo, ok := s.trackedRepoByProviderKey(platform.KindGitHub, hint.Host, platform.RepositoryIDKey(hint.RepositoryID))
	if !ok || repo.Archived || (allows != nil && !allows(repo.Owner)) {
		return
	}
	if record != nil {
		record(RelayActivity{
			Repository: repo.Owner + "/" + repo.Name,
			Target:     hint.Target,
			Number:     hint.Number,
			ReceivedAt: s.now().UTC(),
		})
	}
	queue.push(hint)
	if hint.Target == activityrelay.RepositoryRefs {
		hint.Target = relayPullIndex
		queue.push(hint)
	}
}

// relayPullIndex is the half of a push that re-reads the open pull request
// list, because a push moves heads and bases. Fetching the pushed commits is
// the other half, and it can overlap pull request refreshes.
const relayPullIndex = "pull_index"

// relayLane names the refresh slots a hint uses and how many there are. Each
// kind of work has its own slots, so checks of other pull requests and pushes
// to other repositories do not hold up a pull request or issue update. A pull
// request refresh that needs a Git fetch still keeps its slot meanwhile.
func relayLane(target string) (string, int) {
	switch target {
	case activityrelay.PullRequestChecks, activityrelay.RepositoryRefs:
		return target, 2
	case relayPullIndex, activityrelay.Repository:
		return activityrelay.Repository, 2
	case activityrelay.WorkflowRuns:
		return target, 1
	default:
		return activityrelay.PullRequest, 4
	}
}

// relayRepositoryWide reports a hint that rewrites every open item of its
// repository. It never overlaps an item refresh there: each would discard or
// overwrite what the other read.
func relayRepositoryWide(target string) bool {
	return target == relayPullIndex || target == activityrelay.Repository
}

// relaySubject identifies what a hint refreshes. Hints with the same subject
// run one at a time.
func relaySubject(hint activityrelay.Hint) activityrelay.Hint {
	switch hint.Target {
	case activityrelay.PullRequestChecks:
		hint.Target = activityrelay.PullRequest
	case relayPullIndex:
		hint.Target = activityrelay.Repository
	}
	return hint
}

// relayQueue coalesces repeated hints for the same target while a refresh
// waits, and hands out the oldest hint that may run beside the running ones.
type relayQueue struct {
	mu      sync.Mutex
	order   []activityrelay.Hint
	pending map[activityrelay.Hint]struct{}
	running map[activityrelay.Hint]struct{}
	signal  chan struct{}

	// Optional test overrides; non-positive values use the package defaults.
	limit           int
	workflowReserve int
}

func (q *relayQueue) queueLimit() int {
	if q.limit > 0 {
		return q.limit
	}
	return relayQueueLimit
}

func (q *relayQueue) workflowReserveLimit() int {
	if q.workflowReserve > 0 {
		return q.workflowReserve
	}
	return relayWorkflowReserve
}

func (q *relayQueue) push(hint activityrelay.Hint) {
	q.mu.Lock()
	limit := q.queueLimit()
	if hint.Target == activityrelay.WorkflowRuns {
		limit += q.workflowReserveLimit()
	}
	if _, waiting := q.pending[hint]; !waiting && len(q.order) < limit {
		if q.pending == nil {
			q.pending = make(map[activityrelay.Hint]struct{})
		}
		q.pending[hint] = struct{}{}
		q.order = append(q.order, hint)
	}
	q.mu.Unlock()
	q.wake()
}

func (q *relayQueue) wake() {
	select {
	case q.signal <- struct{}{}:
	default:
	}
}

// pop starts the oldest hint that can run now. The caller must pass it to done
// when its refresh ends.
func (q *relayQueue) pop() (activityrelay.Hint, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	lanes := make(map[string]int)
	subjects := make(map[activityrelay.Hint]bool)
	itemsRunning := make(map[int64]bool)
	// Repositories whose items must wait for a repository-wide refresh that is
	// running or that is older and still waiting.
	itemsHeld := make(map[int64]bool)
	for hint := range q.running {
		lane, _ := relayLane(hint.Target)
		lanes[lane]++
		subjects[relaySubject(hint)] = true
		if relayRepositoryWide(hint.Target) {
			itemsHeld[hint.RepositoryID] = true
		} else if hint.Number != 0 {
			itemsRunning[hint.RepositoryID] = true
		}
	}
	for i, hint := range q.order {
		lane, slots := relayLane(hint.Target)
		wide := relayRepositoryWide(hint.Target)
		if lanes[lane] >= slots || subjects[relaySubject(hint)] ||
			hint.Number != 0 && itemsHeld[hint.RepositoryID] ||
			wide && itemsRunning[hint.RepositoryID] {
			if wide {
				itemsHeld[hint.RepositoryID] = true
			}
			continue
		}
		if q.running == nil {
			q.running = make(map[activityrelay.Hint]struct{})
		}
		q.running[hint] = struct{}{}
		q.order = slices.Delete(q.order, i, i+1)
		delete(q.pending, hint)
		return hint, true
	}
	return activityrelay.Hint{}, false
}

func (q *relayQueue) done(hint activityrelay.Hint) {
	q.mu.Lock()
	delete(q.running, hint)
	q.mu.Unlock()
	q.wake()
}

// drainRelayQueue refreshes queued hints until ctx ends, then waits for the
// refreshes it started. A refresh waiting for its turn under the request pace
// keeps its lane slot, so later hints for it still coalesce in the queue.
func (s *Syncer) drainRelayQueue(ctx context.Context, queue *relayQueue) {
	var refreshes sync.WaitGroup
	defer refreshes.Wait()
	pace := rate.NewLimiter(relayRequestsPerSecond, relayRequestBurst)
	for {
		select {
		case <-ctx.Done():
			return
		case <-queue.signal:
		}
		for hint, ok := queue.pop(); ok; hint, ok = queue.pop() {
			if ctx.Err() != nil {
				return
			}
			refreshes.Go(func() {
				defer queue.done(hint)
				if !s.SyncEnabled() || pace.WaitN(ctx, relayRequests(hint.Target)) != nil {
					return
				}
				err := s.refreshRelayHint(WithSyncBudget(withBackgroundResponseTimeout(ctx)), hint)
				if err != nil && ctx.Err() == nil && !isReportedGitAccessFailure(err) {
					slog.Warn("relay refresh failed", "repository_id", hint.RepositoryID, "target", hint.Target, "number", hint.Number, "err", err)
				}
			})
		}
	}
}

// refreshRelayHint performs one provider refresh. A hint that cannot be
// served now, because budget, cooldown, or catalog state forbids it, is
// dropped: ordinary syncing covers it later.
func (s *Syncer) refreshRelayHint(ctx context.Context, hint activityrelay.Hint) error {
	repo, tracked := s.trackedRepoByProviderKey(platform.KindGitHub, hint.Host, platform.RepositoryIDKey(hint.RepositoryID))
	if !tracked || repo.Archived {
		return nil
	}
	bucket, err := s.bucketKeyForRepo(repo, false)
	if err != nil {
		return err
	}
	if hint.Target != activityrelay.WorkflowRuns && s.backgroundReserveExhausted(repo, QuotaResourceREST, false) {
		return nil
	}
	stored, err := s.db.GetRepositoryByProviderID(ctx, repo.Identity())
	if err != nil {
		return err
	}
	if stored == nil || stored.Lifecycle != db.RepositoryLifecycleActive {
		return nil
	}
	repoID := stored.Repository.ID
	// Resolve the current route from the provider-verified catalog, preserving
	// the configured credentials and stable provider identity.
	repo.Owner, repo.Name = stored.Repository.Owner, stored.Repository.Name
	target := hint.Target
	if target == activityrelay.PullRequestChecks {
		mr, err := s.db.GetMergeRequestByRepoIDAndNumber(ctx, repoID, hint.Number)
		if err != nil {
			return err
		}
		if mr == nil || mr.State != db.MergeRequestStateOpen || mr.PlatformHeadSHA == "" {
			return nil
		}
		if budget := s.hosts().budgets[bucket]; budget != nil && !budget.CanSpend(ciRefreshCalls*wireAttemptsPerRequest) {
			return nil
		}
		warnings, err := s.RefreshMRCIStatusForRepository(ctx, repo, repoID, hint.Number, mr.PlatformHeadSHA)
		if err != nil || len(warnings) != 0 {
			return errors.Join(err, errors.New("relay CI refresh incomplete"))
		}
	}
	cost := detailWorstCaseAttemptCost(platform.KindGitHub, QueueItemPR)
	if target == activityrelay.Issue {
		cost = detailWorstCaseAttemptCost(platform.KindGitHub, QueueItemIssue)
	}
	switch target {
	case activityrelay.WorkflowRuns:
		// Notify open Actions views; only a visible view reads workflow runs.
	case activityrelay.PullRequest, activityrelay.Issue:
		if budget := s.hosts().budgets[bucket]; budget != nil && !budget.CanSpend(cost) {
			return nil
		}
		feature := platform.RepositoryFeatureMergeRequests
		if target == activityrelay.Issue {
			feature = platform.RepositoryFeatureIssues
		}
		probe, due := s.beginRepositoryFeatureProbe(ctx, repo, feature)
		if !due {
			return nil
		}
		providerAttempted := false
		if target == activityrelay.PullRequest {
			err = s.syncMRForRepoResolved(ctx, repo, hint.Number, mrDetailFull, &providerAttempted, nil, nil, nil, &repoID, nil, func() {
				if s.onRelayRefresh != nil {
					s.onRelayRefresh(ctx, repoID, target, hint.Number)
				}
			})
			if _, onlyDiffFailed := err.(*DiffSyncError); onlyDiffFailed { //nolint:errorlint // joined hard failures must surface
				err = nil
			}
		} else {
			err = s.syncIssueForRepo(platformgithub.WithUnconditionalRead(ctx), repo, hint.Number, &providerAttempted)
		}
		disabled := err != nil && s.recordGitHubRepositoryFeatureDisabled(repo, feature, err)
		if providerAttempted {
			probe.release()
		} else {
			probe.abandon()
		}
		if disabled {
			return nil
		}
	case activityrelay.Repository:
		if budget := s.hosts().budgets[bucket]; budget != nil && !budget.CanSpend(cost) {
			return nil
		}
		err = s.syncRepo(withDrainRepoTimeout(withDrainTimeouts(ctx), repo), repo)
	case activityrelay.RepositoryRefs:
		if budget := s.hosts().budgets[bucket]; budget != nil && !budget.CanSpend(cost) {
			return nil
		}
		err = s.refreshRelayRefs(ctx, repo)
	case relayPullIndex:
		if budget := s.hosts().budgets[bucket]; budget != nil && !budget.CanSpend(cost) {
			return nil
		}
		err = s.refreshRelayPullIndex(ctx, repo)
	}
	if err != nil {
		return fmt.Errorf("refresh %d/%s/%d: %w", hint.RepositoryID, target, hint.Number, err)
	}
	if s.onRelayRefresh != nil {
		s.onRelayRefresh(ctx, repoID, target, hint.Number)
	}
	return nil
}

func (s *Syncer) refreshRelayRefs(ctx context.Context, repo RepoRef) error {
	repo, repoID, err := s.reconcileRepoForDirectSync(ctx, repo)
	if err != nil {
		return err
	}
	if s.clones == nil {
		return nil
	}
	ctx = withCloneRepositoryIdentity(ctx, repo)
	branch := s.defaultBranchForActivity(ctx, repoID, repo)
	previous, err := s.db.GetBranchTip(ctx, repoID, branch)
	if err != nil {
		return err
	}
	// The hint does not name the pushed commit, so a fetch that was already
	// running cannot be trusted to have it.
	if err := s.ensureCloneUnlessStale(ctx, repo, func() bool { return true }); err != nil {
		return err
	}
	s.syncDefaultBranchActivity(ctx, repo, repoID, branch, previous)
	return nil
}

func (s *Syncer) refreshRelayPullIndex(ctx context.Context, repo RepoRef) error {
	repo, repoID, err := s.reconcileRepoForDirectSync(ctx, repo)
	if err != nil {
		return err
	}
	client, err := s.clientFor(repo)
	if err != nil {
		return err
	}
	requestedAt := s.nowUTC()
	// This read only indexes REST fields. Leave the list ETag to normal sync,
	// where a changed list also triggers the GraphQL mergeability refresh.
	prs, err := client.ListOpenPullRequests(platformgithub.WithUnconditionalRead(ctx), repo.Owner, repo.Name)
	if platformgithub.IsNotModified(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, pr := range prs {
		if err := s.indexUpsertMR(ctx, client, repo, repoID, pr, requestedAt); err != nil {
			return err
		}
	}
	return nil
}
