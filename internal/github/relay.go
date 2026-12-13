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

// RelayOptions configures one relay subscription owned by RunRelay or RunRelays.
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
)

type relayRouter struct {
	assigned map[string]int
	scoped   []bool
}

func newRelayRouter(relays []RelayOptions) relayRouter {
	router := relayRouter{
		assigned: make(map[string]int),
		scoped:   make([]bool, len(relays)),
	}
	for i, relay := range relays {
		if len(relay.Owners) == 0 {
			continue
		}
		router.scoped[i] = true
		for _, owner := range relay.Owners {
			lower := strings.ToLower(strings.TrimSpace(owner))
			if lower == "" {
				continue
			}
			if _, exists := router.assigned[lower]; !exists {
				router.assigned[lower] = i
			}
		}
	}
	return router
}

func (r relayRouter) allows(relayIndex int, owner string) bool {
	if relayIndex < 0 || relayIndex >= len(r.scoped) {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(owner))
	if assigned, ok := r.assigned[lower]; ok {
		return assigned == relayIndex
	}
	return !r.scoped[relayIndex]
}

func summarizeRelayStatus(relay *RelayStatus) {
	if len(relay.Endpoints) == 0 {
		return
	}
	allConnected := true
	anyIncompatible := false
	for _, endpoint := range relay.Endpoints {
		if !endpoint.Connected {
			allConnected = false
		}
		if endpoint.Incompatible {
			anyIncompatible = true
		}
	}
	relay.Connected = allConnected
	relay.Incompatible = anyIncompatible
}

func (s *Syncer) updateRelayStatus(update func(*RelayStatus)) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	status := *s.Status()
	relay := RelayStatus{Recent: []RelayActivity{}}
	if status.Relay != nil {
		relay = *status.Relay
		relay.Endpoints = slices.Clone(relay.Endpoints)
	}
	update(&relay)
	summarizeRelayStatus(&relay)
	status.Relay = &relay
	s.publishStatusLocked(&status)
}

func (s *Syncer) updateRelayEndpointStatus(index int, connected, incompatible bool) {
	s.updateRelayStatus(func(status *RelayStatus) {
		if index >= 0 && index < len(status.Endpoints) {
			status.Endpoints[index].Connected = connected
			status.Endpoints[index].Incompatible = incompatible
		}
	})
}

// SetOnRelayRefresh installs the callback before the subscription starts.
func (s *Syncer) SetOnRelayRefresh(fn func(context.Context, int64, string, int)) {
	s.onRelayRefresh = fn
}

// RunRelay keeps one subscription open until ctx ends, reconnecting with
// backoff. Hints are refreshed in arrival order by a single worker so a slow
// provider call never stalls the connection.
func (s *Syncer) RunRelay(ctx context.Context, options RelayOptions) {
	s.RunRelays(ctx, []RelayOptions{options})
}

// RunRelays keeps all configured relay subscriptions open until ctx ends,
// routing hints through their per-owner partitions and refreshing hints in
// arrival order via a single worker so slow provider calls never stall any
// connection.
func (s *Syncer) RunRelays(ctx context.Context, relays []RelayOptions) {
	if len(relays) == 0 {
		return
	}
	endpoints := make([]RelayEndpointStatus, len(relays))
	for i, relay := range relays {
		endpoints[i] = RelayEndpointStatus{
			URL:    relay.URL,
			Owners: slices.Clone(relay.Owners),
		}
	}
	router := newRelayRouter(relays)
	queue := &relayQueue{signal: make(chan struct{}, 1)}
	var workers sync.WaitGroup
	workers.Go(func() { s.drainRelayQueue(ctx, queue) })
	defer workers.Wait()
	s.updateRelayStatus(func(status *RelayStatus) {
		status.Endpoints = endpoints
	})
	for i, relay := range relays {
		workers.Go(func() {
			s.runRelaySubscription(ctx, i, relay, router, queue)
		})
	}
}

func (s *Syncer) runRelaySubscription(
	ctx context.Context,
	index int,
	options RelayOptions,
	router relayRouter,
	queue *relayQueue,
) {
	policy := options.Backoff
	if policy == nil {
		exponential := backoff.NewExponentialBackOff()
		exponential.InitialInterval = time.Second
		exponential.MaxInterval = maxRelayRetryDelay
		exponential.RandomizationFactor = 0.2
		policy = exponential
	}
	policy.Reset()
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
			s.updateRelayEndpointStatus(index, true, incompatible)
			err = stream.Read(func(hint activityrelay.Hint) {
				if incompatible {
					incompatible = false
					s.updateRelayEndpointStatus(index, true, false)
				}
				s.receiveRelayHint(hint, index, router, queue)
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
			s.updateRelayEndpointStatus(index, false, incompatible)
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

func (s *Syncer) receiveRelayHint(hint activityrelay.Hint, relayIndex int, router relayRouter, queue *relayQueue) {
	if !s.SyncEnabled() {
		return
	}
	repo, ok := s.trackedRepoByProviderKey(platform.KindGitHub, hint.Host, platform.RepositoryIDKey(hint.RepositoryID))
	if !ok || repo.Archived || !router.allows(relayIndex, repo.Owner) {
		return
	}
	receivedAt := s.now().UTC()
	repository := repo.Owner + "/" + repo.Name
	s.updateRelayStatus(func(status *RelayStatus) {
		s.relaySeq++
		activity := RelayActivity{
			ID: s.relaySeq, Repository: repository,
			Target: hint.Target, Number: hint.Number, ReceivedAt: receivedAt,
		}
		status.Recent = append([]RelayActivity{activity}, status.Recent[:min(maxRelayRecent-1, len(status.Recent))]...)
	})
	queue.push(hint)
}

// relayQueue coalesces repeated hints for the same target while a refresh waits.
type relayQueue struct {
	mu      sync.Mutex
	order   []activityrelay.Hint
	pending map[activityrelay.Hint]struct{}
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
	select {
	case q.signal <- struct{}{}:
	default:
	}
}

func (q *relayQueue) pop() (activityrelay.Hint, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.order) == 0 {
		return activityrelay.Hint{}, false
	}
	hint := q.order[0]
	q.order = q.order[1:]
	delete(q.pending, hint)
	return hint, true
}

func (s *Syncer) drainRelayQueue(ctx context.Context, queue *relayQueue) {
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
			if !s.SyncEnabled() {
				continue
			}
			err := s.refreshRelayHint(WithSyncBudget(withBackgroundResponseTimeout(ctx)), hint)
			if err != nil && ctx.Err() == nil && !isReportedGitAccessFailure(err) {
				slog.Warn("relay refresh failed", "repository_id", hint.RepositoryID, "target", hint.Target, "number", hint.Number, "err", err)
			}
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
			err = s.syncMRForRepoResolved(ctx, repo, hint.Number, mrDetailFull, &providerAttempted, nil, nil, nil, &repoID, nil)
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
	ctx = withCloneRepositoryIdentity(ctx, repo)
	if s.clones != nil {
		branch := s.defaultBranchForActivity(ctx, repoID, repo)
		previous, err := s.db.GetBranchTip(ctx, repoID, branch)
		if err != nil {
			return err
		}
		if err := s.ensureClone(ctx, repo); err != nil {
			return err
		}
		s.syncDefaultBranchActivity(ctx, repo, repoID, branch, previous)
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
