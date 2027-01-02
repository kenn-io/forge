package pullapi

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
)

const (
	deferredMergePollInterval         = time.Minute
	defaultDeferredMergeMaxWait       = 24 * time.Hour
	deferredMergeMaxRulesRetries      = 10
	deferredMergeMaxReadFailures      = 5
	deferredMergeMaxMissingCheckPolls = 5
)

type deferredMergeCheckKey struct {
	App  string `json:"app"`
	Name string `json:"name"`
}

type persistedNativeStackWait struct {
	Number int                     `json:"number"`
	Keys   []deferredMergeCheckKey `json:"keys"`
	NoCI   bool                    `json:"no_ci,omitempty"`
}

// deferredMergeHandle tracks one queued background merge. A successful
// user-initiated immediate merge supersedes the queued worker: the worker
// must stand down silently instead of later broadcasting a misleading
// "no longer open" failure for a pull request the maintainer just merged.
type deferredMergeHandle struct {
	// item is the pull request the worker holds, so list filters can match it.
	item        db.RepoItemNumber
	id          string
	superseded  chan struct{}
	once        sync.Once
	release     func()
	releaseOnce sync.Once
}

func newDeferredMergeHandle() *deferredMergeHandle {
	return &deferredMergeHandle{superseded: make(chan struct{})}
}

func (h *deferredMergeHandle) finish() {
	if h == nil || h.release == nil {
		return
	}
	h.releaseOnce.Do(h.release)
}

func (h *deferredMergeHandle) supersede() {
	h.once.Do(func() { close(h.superseded) })
}

func (h *deferredMergeHandle) isSuperseded() bool {
	if h == nil {
		return false
	}
	select {
	case <-h.superseded:
		return true
	default:
		return false
	}
}

type deferredMergeTargetSnapshot struct {
	HeadSHA    string
	BaseBranch string
	BaseSHA    string
}

type DeferredMergeCompletedPayload struct {
	Provider     string `json:"provider"`
	PlatformHost string `json:"platform_host"`
	RepoPath     string `json:"repo_path"`
	Owner        string `json:"owner"`
	Name         string `json:"name"`
	Number       int    `json:"number"`
	HeadSHA      string `json:"head_sha"`
	// Status is "merged", "failed", or "queued" when the merge went to the
	// target branch's merge queue.
	Status                  string `json:"status"`
	Merged                  bool   `json:"merged,omitempty"`
	SHA                     string `json:"sha,omitempty"`
	Message                 string `json:"message,omitempty"`
	Error                   string `json:"error,omitempty"`
	CompletedAt             string `json:"completed_at"`
	Warning                 string `json:"workspace_cleanup_warning,omitempty"`
	WorkspaceCleanupPending bool   `json:"workspace_cleanup_pending,omitempty"`
}

func (s *Handler) deferMergePR(
	ctx context.Context,
	input *deferMergePRInput,
) (*deferMergePROutput, error) {
	if s.workspacesDisabled && input.Body.DeleteWorkspaceID != "" {
		return nil, httpapi.Forbidden("workspace cleanup is unavailable", nil)
	}
	body, err := s.enqueueDeferredMerge(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, input.Number, input.Body, s.deferredMergePollInterval, s.deferredMergeMaxWait)
	if err != nil {
		return nil, err
	}
	return &deferMergePROutput{Status: 202, Body: body}, nil
}

func (s *Handler) enqueueDeferredMerge(
	ctx context.Context,
	provider string,
	platformHost string,
	owner string,
	name string,
	number int,
	body mergePRInputBody,
	pollInterval time.Duration,
	maxWait time.Duration,
) (deferMergePRBody, error) {
	body.bindWorkspaceHost(ctx)
	if pollInterval <= 0 {
		pollInterval = deferredMergePollInterval
	}
	if maxWait <= 0 {
		maxWait = defaultDeferredMergeMaxWait
	}
	repo, err := s.requireRepoRouteCapability(
		ctx,
		provider, platformHost, owner, name,
		capabilityMergeMutation,
	)
	if err != nil {
		return deferMergePRBody{}, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityMergeMutation); err != nil {
		return deferMergePRBody{}, err
	}
	mr, err := s.visibleMergeRequest(ctx, repo.ID, number)
	if err != nil {
		return deferMergePRBody{}, httpapi.Internal("get pull request failed")
	}
	if mr == nil {
		return deferMergePRBody{}, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found", nil)
	}
	if mr.State != db.MergeRequestStateOpen {
		return deferMergePRBody{}, httpapi.Conflict(
			httpapi.CodeConflict,
			"pull request is not open",
			map[string]any{"reason": "not_open"},
		)
	}
	if err := s.requireMidStackMergeAllowed(ctx, repo.ID, number); err != nil {
		return deferMergePRBody{}, err
	}
	stack, members, err := s.db.GetStackForPRByRepoID(ctx, repo.ID, number)
	if err != nil {
		return deferMergePRBody{}, httpapi.Internal("get stack for pull request failed")
	}
	// A merge queue tests what it merges against the branch's required checks,
	// so in a stack going to one, a pull request with no CI of its own has
	// nothing for Forge to wait for. Workflows that run only on pull requests
	// into the default branch leave stacked pull requests like that.
	queueChecksNoCI := false
	if stack != nil && stack.Native {
		queue, err := s.mergeQueueTarget(ctx, repo.Repo, mr, stack, members)
		if err != nil {
			return deferMergePRBody{}, err
		}
		queueChecksNoCI = queue != nil
	}
	below, belowPending, err := s.nativeStackWaitsBelow(ctx, repo.Repo, stack, members, number, queueChecksNoCI)
	if err != nil {
		return deferMergePRBody{}, err
	}
	expectedHeadSHA, err := s.preflightMergePR(repo.Row(), mr, number, body)
	if err != nil {
		return deferMergePRBody{}, err
	}
	queuedTarget := deferredMergeTargetSnapshotFromMR(mr)
	if strings.TrimSpace(expectedHeadSHA) != "" {
		queuedTarget.HeadSHA = expectedHeadSHA
	}
	if strings.TrimSpace(queuedTarget.BaseSHA) == "" {
		return deferMergePRBody{}, httpapi.Conflict(
			httpapi.CodeConflict,
			"target base commit has not been synced; refresh and retry",
			map[string]any{"reason": "base_unknown"},
		)
	}
	pendingKeys, err := pendingDeferredMergeCheckKeys(mr.CIChecksJSON)
	if err != nil {
		return deferMergePRBody{}, httpapi.Validation("ci_checks", err.Error())
	}
	key := deferredMergeKey(repo.Repo, number)
	// One deferral at a time chooses between provider auto-merge and the
	// worker, so concurrent requests never start both.
	release := s.mergeLocks.Lock(key)
	defer release()
	// A worker already waiting keeps the merge; the admission below rejects
	// the duplicate without asking the provider.
	var autoMerge *providerAutoMerge
	if !s.DeferredMergeInFlight(repo.Repo, number) {
		autoMerge, err = s.readProviderAutoMerge(ctx, repo.Repo, number)
		if err != nil {
			return deferMergePRBody{}, err
		}
	}
	if autoMerge != nil && autoMerge.state.Enabled {
		if body.BypassRules {
			return deferMergePRBody{}, httpapi.Conflict(
				httpapi.CodeConflict,
				"auto-merge is already on for this pull request",
				map[string]any{"reason": "already_pending"},
			)
		}
		// A retry after a lost answer finds auto-merge on whatever CI did
		// since, and keeps the workspace deletion it asks for.
		if err := s.recordProviderAutoMerge(ctx, repo.Repo, number, body, autoMerge.state.EnabledBy); err != nil {
			return deferMergePRBody{}, err
		}
		return deferMergePRBody{Status: "queued", PendingChecks: len(pendingKeys)}, nil
	}
	aggregateState := deferredMergeAggregateState(mr.CIStatus)
	if aggregateState == "failed" {
		return deferMergePRBody{}, httpapi.Conflict(
			httpapi.CodeConflict,
			"CI checks have already failed",
			map[string]any{"reason": "ci_failed"},
		)
	}
	if len(pendingKeys) == 0 && aggregateState != "pending" {
		refreshed, refreshedKeys, err := s.refreshPendingDeferredMergeCheckKeys(ctx, repo.Repo, number, queuedTarget)
		if err != nil {
			return deferMergePRBody{}, err
		}
		pendingKeys = refreshedKeys
		aggregateState = deferredMergeAggregateState(refreshed.CIStatus)
		if aggregateState == "failed" {
			return deferMergePRBody{}, httpapi.Conflict(
				httpapi.CodeConflict,
				"CI checks have already failed",
				map[string]any{"reason": "ci_failed"},
			)
		}
	}
	// CI still running on a pull request below gives the merge something to
	// wait for once the target's own CI has passed, or when the target has no
	// CI and the merge goes to a queue.
	targetNoCI := queueChecksNoCI && aggregateState == "unknown" && len(pendingKeys) == 0
	targetSettled := aggregateState == "passed" || targetNoCI
	if len(pendingKeys) == 0 && aggregateState != "pending" && (!belowPending || !targetSettled) {
		return deferMergePRBody{}, httpapi.Conflict(
			httpapi.CodeConflict,
			"no pending CI checks to wait for",
			map[string]any{"reason": "no_pending_checks"},
		)
	}
	// GitHub refuses to turn auto-merge on for a pull request in a stack, so
	// the worker waits for the checks and then merges or enqueues it through
	// the stack-aware merge API. A
	// branch-inferred stack counts: with the native stack preview off, Forge
	// records a GitHub native stack as one.
	if stack == nil && autoMerge != nil && useProviderAutoMerge(autoMerge, body.BypassRules) {
		enabledBy, err := autoMerge.mutator.EnableAutoMerge(
			ctx, platformRepoRefFromDB(repo.Repo), number,
			body.CommitTitle, body.CommitMessage, body.Method, expectedHeadSHA,
		)
		if err != nil {
			// Never fall back to the worker: it could merge beside an
			// auto-merge the provider accepted.
			return deferMergePRBody{}, httpapi.ProviderMutationProblem(
				err, string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo), "the auto-merge request",
			)
		}
		if err := s.recordProviderAutoMerge(ctx, repo.Repo, number, body, enabledBy); err != nil {
			return deferMergePRBody{}, err
		}
		return deferMergePRBody{Status: "queued", PendingChecks: len(pendingKeys)}, nil
	}
	var releaseDeferred func()
	if s.providerWriteGate != nil {
		releaseDeferred, err = s.providerWriteGate.BeginDeferredMerge(ctx)
		if err != nil {
			if errors.Is(err, providerplane.ErrSpokePreparationInProgress) {
				return deferMergePRBody{}, httpapi.NewProblem(
					http.StatusConflict, httpapi.CodeSpokePreparationInProgress,
					"spoke preparation has sealed deferred merge admission",
					map[string]any{"reason": "spokePreparationInProgress"},
				)
			}
			return deferMergePRBody{}, httpapi.Internal("admit deferred merge: " + err.Error())
		}
	}
	pendingKeysJSON, belowJSON, err := encodeDeferredMergeWaits(pendingKeys, below)
	if err != nil {
		if releaseDeferred != nil {
			releaseDeferred()
		}
		return deferMergePRBody{}, httpapi.Internal("encode deferred merge checks failed")
	}
	queuedAt := s.now().UTC()
	persisted := db.DeferredMerge{
		RepoID:            repo.ID,
		Number:            number,
		ID:                rand.Text(),
		CommitTitle:       body.CommitTitle,
		CommitMessage:     body.CommitMessage,
		Method:            body.Method,
		ExpectedHeadSHA:   body.ExpectedHeadSHA,
		DeleteWorkspaceID: body.DeleteWorkspaceID,
		WorkspaceHostKey:  body.workspaceHostKey,
		BypassRules:       body.BypassRules,
		HeadSHA:           queuedTarget.HeadSHA,
		BaseBranch:        queuedTarget.BaseBranch,
		BaseSHA:           queuedTarget.BaseSHA,
		TargetNoCI:        targetNoCI,
		PendingKeysJSON:   pendingKeysJSON,
		BelowJSON:         belowJSON,
		QueuedAt:          queuedAt,
		ExpiresAt:         queuedAt.Add(maxWait),
	}
	handle, marked := s.markDeferredMergeInFlightWithID(
		key, db.RepoItemNumber{RepoID: repo.ID, Number: number}, persisted.ID, releaseDeferred,
	)
	if !marked {
		if releaseDeferred != nil {
			releaseDeferred()
		}
		return deferMergePRBody{}, httpapi.Conflict(
			httpapi.CodeConflict,
			"a deferred merge is already waiting for this pull request",
			map[string]any{"reason": "already_pending"},
		)
	}
	if err := s.db.SaveDeferredMerge(ctx, persisted); err != nil {
		s.clearDeferredMergeInFlight(key, handle)
		slog.Error("persist deferred merge failed", "repo_id", repo.ID, "number", number, "err", err)
		return deferMergePRBody{}, httpapi.Internal("saving the deferred merge failed; retry")
	}
	// If a concurrent close or merge superseded this handle or made the pull
	// request terminal while SaveDeferredMerge ran, drop the persisted row so
	// a later reopen and restart cannot resurrect it.
	currentMR, currentErr := s.visibleMergeRequest(ctx, repo.ID, number)
	if handle.isSuperseded() || (currentErr == nil && (currentMR == nil || currentMR.State != db.MergeRequestStateOpen)) {
		s.deletePersistedDeferredMerge(context.WithoutCancel(ctx), handle)
		s.clearDeferredMergeInFlight(key, handle)
		return deferMergePRBody{}, httpapi.Conflict(
			httpapi.CodeConflict,
			"pull request is not open",
			map[string]any{"reason": "not_open"},
		)
	}
	// The worker carries this deferral's own deletion choice and acts on it
	// when it merges, so it replaces a request kept by an earlier one. Drop
	// it only once the worker is admitted, so a rejected deferral keeps it,
	// and start the worker only once it is dropped.
	if err := s.db.CancelMergeWorkspaceCleanup(ctx, repo.ID, number); err != nil {
		s.deletePersistedDeferredMerge(context.WithoutCancel(ctx), handle)
		s.clearDeferredMergeInFlight(key, handle)
		slog.Error("drop earlier merge workspace cleanup failed", "repo_id", repo.ID, "number", number, "err", err)
		return deferMergePRBody{}, httpapi.Internal("dropping the earlier workspace deletion failed; retry")
	}
	started := s.runBackground(func(bgCtx context.Context) {
		defer s.clearDeferredMergeInFlight(key, handle)
		s.runDeferredMerge(bgCtx, repo.Repo, number, body, pendingKeys, below, targetNoCI, queuedTarget, pollInterval, maxWait, handle)
	})
	if !started {
		s.deletePersistedDeferredMerge(context.WithoutCancel(ctx), handle)
		s.clearDeferredMergeInFlight(key, handle)
		return deferMergePRBody{}, httpapi.ServiceUnavailable("server is shutting down")
	}
	return deferMergePRBody{
		Status:        "queued",
		PendingChecks: len(pendingKeys),
	}, nil
}

// providerAutoMerge is the provider's auto-merge and its state for one pull
// request, read before Forge sends anything.
type providerAutoMerge struct {
	mutator platform.AutoMergeMutator
	state   platform.AutoMergeState
}

// readProviderAutoMerge reads whether the provider's own auto-merge can run a
// deferred merge, which outlives a Forge restart and shows on the provider.
// It returns nil when the provider has no auto-merge, and Forge's worker runs
// the merge. Forge decides between them before it sends anything, so its
// worker never runs beside an auto-merge the provider may have accepted.
func (s *Handler) readProviderAutoMerge(
	ctx context.Context, repo db.Repo, number int,
) (*providerAutoMerge, error) {
	kind, host := repoProviderKind(repo), repoProviderHost(repo)
	mutator, err := s.syncer.AutoMergeMutator(kind, host)
	if errors.Is(err, platform.ErrUnsupportedCapability) {
		return nil, nil
	}
	if err != nil {
		return nil, httpapi.ProviderActionProblem(err, string(kind), host, "the auto-merge check")
	}
	state, err := mutator.AutoMergeState(ctx, platformRepoRefFromDB(repo), number)
	if errors.Is(err, platform.ErrUnsupportedCapability) {
		return nil, nil
	}
	if err != nil {
		return nil, httpapi.ProviderActionProblem(err, string(kind), host, "the auto-merge check")
	}
	return &providerAutoMerge{mutator: mutator, state: state}, nil
}

// useProviderAutoMerge reports whether the provider's auto-merge runs a new
// deferred merge. Only Forge's worker merges over the rules, so bypass
// consent keeps it. GitHub refuses auto-merge when the repository setting is
// off (including on a branch with a merge queue) or for a pull request it
// could merge now, so Forge's worker waits for those checks.
func useProviderAutoMerge(autoMerge *providerAutoMerge, bypassRules bool) bool {
	return autoMerge != nil &&
		!bypassRules &&
		!autoMerge.state.MergeableNow &&
		autoMerge.state.RepositoryAllows
}

// recordProviderAutoMerge records auto-merge that is on and keeps the
// requested workspace deletion until sync records the provider's merge. It
// runs even if the call that turned auto-merge on was cancelled.
func (s *Handler) recordProviderAutoMerge(
	ctx context.Context, repo db.Repo, number int, body mergePRInputBody, enabledBy string,
) error {
	ctx = context.WithoutCancel(ctx)
	if err := s.db.DeleteDeferredMergeByItem(ctx, repo.ID, number); err != nil {
		slog.Warn("clear deferred merge after auto-merge failed", "repo_id", repo.ID, "number", number, "err", err)
	}
	if err := s.db.SetMergeRequestAutoMergeEnabled(ctx, repo.ID, number, true, enabledBy); err != nil {
		slog.Warn("record provider auto-merge failed", "repo_id", repo.ID, "number", number, "err", err)
	}
	s.publish(Event{Type: "data_changed", Data: struct{}{}})
	if body.DeleteWorkspaceID == "" {
		// The latest choice declines deletion, so it replaces an earlier
		// request, as an immediate merge's does.
		if err := s.db.CancelMergeWorkspaceCleanup(ctx, repo.ID, number); err != nil {
			slog.Error("drop earlier merge workspace cleanup failed", "repo_id", repo.ID, "number", number, "err", err)
			return httpapi.Internal("auto-merge is on, but dropping the earlier workspace deletion failed; retry to drop it")
		}
		return nil
	}
	if err := s.db.SaveMergeWorkspaceCleanup(ctx, db.MergeWorkspaceCleanup{
		RepoID: repo.ID, Number: number,
		WorkspaceID: body.DeleteWorkspaceID, HostKey: body.workspaceHostKey,
		RequestedAt: s.now().UTC(),
	}); err != nil {
		slog.Error("keep workspace cleanup for auto-merge failed",
			"repo_id", repo.ID, "number", number,
			"workspace_id", body.DeleteWorkspaceID, "err", err)
		return httpapi.Internal("auto-merge is on, but keeping the workspace deletion failed; retry to keep it")
	}
	return nil
}

// providerAutoMergePending reports that the provider will merge the open
// pull request itself once its requirements pass.
func providerAutoMergePending(mr *db.MergeRequest) bool {
	return mr.AutoMergeEnabled && mr.State == db.MergeRequestStateOpen
}

// providerAutoMergeEnabledBy returns the login that enabled provider
// auto-merge on an open pull request, or "" when inactive or unknown.
func providerAutoMergeEnabledBy(mr *db.MergeRequest) string {
	if !providerAutoMergePending(mr) {
		return ""
	}
	return mr.AutoMergeEnabledBy
}

func (s *Handler) cancelDeferredMergePR(ctx context.Context, input *repoNumberInput) (*actionStatusOutput, error) {
	repo, err := s.requireRepoRouteCapability(ctx, input.Provider, input.PlatformHost, input.Owner, input.Name, capabilityMergeMutation)
	if err != nil {
		return nil, err
	}
	if err := s.requireSyncerCapability(repo.Repo, capabilityMergeMutation); err != nil {
		return nil, err
	}
	release := s.mergeLocks.Lock(deferredMergeKey(repo.Repo, input.Number))
	defer release()
	mr, err := s.visibleMergeRequest(ctx, repo.ID, input.Number)
	if err != nil {
		return nil, httpapi.Internal("get pull request failed")
	}
	if mr == nil {
		return nil, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found", nil)
	}
	if mr.State != db.MergeRequestStateOpen {
		return nil, httpapi.Conflict(httpapi.CodeConflict, "pull request is not open", map[string]any{"reason": "not_open"})
	}
	// A pull request already in the merge queue is the queue's to merge, and
	// turning auto-merge off does not take it out. Keep its workspace cleanup
	// rather than report a cancel that did not happen. A stored read that
	// shows it queued stands: a fresh read could drop that row once the
	// queue merges it, before sync records the merge.
	if queued, err := s.mergeQueueHolds(ctx, repo.ID, input.Number); err != nil || queued {
		return nil, mergeQueuedConflict(err)
	}
	// Check the provider even while Forge's worker waits: someone can turn
	// auto-merge on at the provider beside it.
	autoMerge, err := s.readProviderAutoMerge(ctx, repo.Repo, input.Number)
	if err != nil {
		return nil, err
	}
	if autoMerge != nil && autoMerge.state.Enabled {
		if err := autoMerge.mutator.DisableAutoMerge(ctx, platformRepoRefFromDB(repo.Repo), input.Number); err != nil {
			return nil, httpapi.ProviderMutationProblem(err, string(repoProviderKind(repo.Repo)), repoProviderHost(repo.Repo), "the auto-merge cancellation")
		}
	}
	// The provider's auto-merge or a waiting worker may have enqueued it
	// while auto-merge was still on, so read the queue now, after turning it
	// off and before forgetting anything. A read that cannot run keeps the
	// stored state.
	s.syncer.RefreshPullRequestMergeQueueForRepository(ctx, repo.ID, input.Number)
	if queued, err := s.mergeQueueHolds(ctx, repo.ID, input.Number); err != nil || queued {
		return nil, mergeQueuedConflict(err)
	}
	s.supersedeDeferredMerge(deferredMergeKey(repo.Repo, input.Number))
	ctx = context.WithoutCancel(ctx)
	if err := s.db.CancelPendingDeferredMerge(ctx, repo.ID, input.Number); err != nil {
		slog.Warn("delete persisted deferred merge on cancel failed", "repo_id", repo.ID, "number", input.Number, "err", err)
	}
	if err := s.db.SetMergeRequestAutoMergeEnabled(ctx, repo.ID, input.Number, false, ""); err != nil {
		return nil, httpapi.Internal("merge cancelled, but recording its state failed")
	}
	// A kept workspace deletion is the user's durable choice and stays: the
	// pull request's merge deletes the workspace, its close drops the
	// request, and a later merge replaces it with its own choice.
	s.publish(Event{Type: "data_changed", Data: struct{}{}})
	return &actionStatusOutput{Body: ActionStatusBody{Status: "cancelled"}}, nil
}

// mergeQueueHolds reports that the stored merge queue state shows the pull
// request in the queue.
func (s *Handler) mergeQueueHolds(ctx context.Context, repoID int64, number int) (bool, error) {
	queue, err := s.db.GetMergeQueueState(ctx, repoID, number)
	if err != nil {
		return false, err
	}
	return queue != nil && queue.Queued, nil
}

// mergeQueuedConflict refuses a cancel for a pull request the merge queue
// holds, or reports that its queue state could not be read.
func mergeQueuedConflict(err error) error {
	if err != nil {
		return httpapi.Internal("get merge queue state failed")
	}
	return httpapi.Conflict(
		httpapi.CodeConflict,
		"pull request is already in the merge queue",
		map[string]any{"reason": "merge_queued"},
	)
}

// A failed provider read makes the whole poll inconclusive.
type deferredMergeReadError struct{ error }

func (s *Handler) runDeferredMerge(
	ctx context.Context,
	repo db.Repo,
	number int,
	body mergePRInputBody,
	pendingKeys []deferredMergeCheckKey,
	below []nativeStackWait,
	targetNoCI bool,
	queuedTarget deferredMergeTargetSnapshot,
	pollInterval time.Duration,
	maxWait time.Duration,
	handle *deferredMergeHandle,
) {
	if maxWait <= 0 {
		maxWait = defaultDeferredMergeMaxWait
	}
	// Only a merge queue tests a pull request with no CI, so a merge that
	// counted on it must not turn into a direct one.
	needsQueue := targetNoCI || slices.ContainsFunc(below, func(wait nativeStackWait) bool { return wait.noCI })
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	timeout := time.NewTimer(maxWait)
	defer timeout.Stop()
	waitingOnRules := false
	var rulesRetries, missingCheckPolls, readFailures int
	for {
		ci, missingCapturedOnly, err := s.refreshDeferredMergeCI(ctx, repo, number, pendingKeys, queuedTarget)
		if targetNoCI && ci == "unknown" {
			ci = "passed"
		}
		if ci == "passed" || ci == "pending" {
			// A native stack merge lands the members below with the target,
			// so it also waits for their CI, and a failure there ends the
			// wait as one on the target does.
			stackCI, stackMissingOnly, stackErr := s.nativeStackMembersCI(ctx, repo, below)
			err = stackErr
			if ci == "passed" {
				ci = stackCI
				missingCapturedOnly = stackMissingOnly
			} else if ci == "pending" && stackCI == "pending" && !stackMissingOnly {
				// Active CI is still running below the target, so do not count
				// this poll toward the vanished-check cap.
				missingCapturedOnly = false
			}
		}
		rules, queue := "", false
		if ci == "passed" {
			var current platform.MergeRequest
			if current, err = s.ensureDeferredMergeTargetUnchanged(ctx, repo, number, queuedTarget); err == nil {
				rules, queue = s.deferredMergeRules(ctx, repo, current)
			}
		}
		if ctx.Err() != nil {
			return
		}
		failure := ""
		if _, failedRead := errors.AsType[deferredMergeReadError](err); failedRead {
			readFailures, rulesRetries, missingCheckPolls = readFailures+1, 0, 0
			if blocked := s.deferredMergeBlocked(ctx, repo, number, queuedTarget, below); blocked != nil {
				err = blocked
			} else if readFailures < deferredMergeMaxReadFailures {
				goto wait
			}
		}
		if errors.Is(err, errDeferredMergeTargetMerged) {
			s.deletePersistedDeferredMerge(context.WithoutCancel(ctx), handle)
			return
		}
		if err != nil {
			s.broadcastDeferredMergeFailure(repo, number, deferredMergeHeadSHA(body, queuedTarget.HeadSHA), err.Error(), handle)
			return
		}
		readFailures = 0
		switch deferredMergeNextStep(ci, rules, queue, body.BypassRules) {
		case deferredMergeMerge:
			s.completeDeferredMerge(ctx, repo, number, body, queuedTarget, needsQueue, handle)
			return
		case deferredMergeFailCI:
			failure = "a current CI check failed; merge was not performed"
		case deferredMergeFailCIUnavailable:
			failure = "aggregate CI status is unavailable after refresh; merge was not performed"
		case deferredMergeFailNeedsBypass:
			failure = "merge needs a bypass of branch protection or repository rules; it was not performed"
		case deferredMergeRetryRules:
			waitingOnRules = true
			missingCheckPolls = 0
			rulesRetries++
			if rulesRetries >= deferredMergeMaxRulesRetries {
				failure = "Forge could not confirm the pull request's merge state; merge was not performed"
			}
		case deferredMergeWaitForCI:
			rulesRetries = 0
			if missingCapturedOnly {
				missingCheckPolls++
				if missingCheckPolls >= deferredMergeMaxMissingCheckPolls {
					failure = "a CI check that was pending when the merge was queued is no longer reported; merge was not performed"
				}
			} else {
				missingCheckPolls = 0
			}
		}
		if failure != "" {
			s.broadcastDeferredMergeFailure(repo, number, deferredMergeHeadSHA(body, queuedTarget.HeadSHA), failure, handle)
			return
		}
	wait:
		select {
		case <-ctx.Done():
			return
		case <-handle.superseded:
			// The pull request was merged through the immediate path while
			// this worker waited; there is nothing left to do and no failure
			// to report.
			return
		case <-timeout.C:
			message := "timed out waiting for pending CI checks to finish; merge was not performed"
			if waitingOnRules {
				message = "timed out because Forge could not confirm the pull request's merge state; merge was not performed"
			}
			s.broadcastDeferredMergeFailure(repo, number, deferredMergeHeadSHA(body, queuedTarget.HeadSHA), message, handle)
			return
		case <-ticker.C:
		}
	}
}

// nativeStackWait is what a native stack merge waits for on a pull request
// below its target: the checks pending on it when the merge was queued, which
// must pass, as the target's pendingKeys must. noCI records that it had no CI
// then and a merge queue tests it, so unknown CI later does not fail the merge.
type nativeStackWait struct {
	number int
	keys   []deferredMergeCheckKey
	noCI   bool
}

// nativeStackWaitsBelow refreshes the CI of the unmerged pull requests below
// the target of a native stack merge, which lands them with it, and reads
// each through the same check as the target, so the checks it waits for come
// from the provider rather than a stored copy. It refuses the merge when one is closed, a draft, or
// conflicting, or its CI failed, or its CI is unknown unless queueChecksNoCI
// says a merge queue tests it. It reports whether CI still runs on any of them.
func (s *Handler) nativeStackWaitsBelow(
	ctx context.Context, repo db.Repo, stack *db.Stack, members []db.StackMemberWithPR, number int,
	queueChecksNoCI bool,
) ([]nativeStackWait, bool, error) {
	if stack == nil || !stack.Native {
		return nil, false, nil
	}
	var waits []nativeStackWait
	pending := false
	for _, member := range members {
		if member.Number == number {
			break
		}
		if member.State == string(db.MergeRequestStateMerged) {
			continue
		}
		warnings, err := s.syncer.RefreshMRCIStatusOnProvider(
			ctx, mergeRequestRepoRef(repo), repo.ID, member.Number, member.PlatformHeadSHA,
		)
		if err != nil {
			return nil, false, deferredMergeProblem(repo, fmt.Errorf("refresh CI on #%d before deferring merge: %w", member.Number, err))
		}
		if len(warnings) > 0 {
			return nil, false, httpapi.Conflict(
				httpapi.CodeConflict,
				fmt.Sprintf("could not refresh CI checks on #%d before deferring merge", member.Number),
				map[string]any{"reason": "ci_refresh_unavailable", "warnings": warnings, "blocking_number": member.Number},
			)
		}
		mr, err := s.visibleMergeRequest(ctx, repo.ID, member.Number)
		if err != nil {
			return nil, false, httpapi.Internal("get stack member failed")
		}
		refuse := func(reason string) error {
			return httpapi.Conflict(
				httpapi.CodeConflict,
				reason+", and a stack merge lands every pull request below this one with it",
				map[string]any{"reason": "stack_member_not_ready", "blocking_number": member.Number},
			)
		}
		if mr == nil {
			return nil, false, refuse(fmt.Sprintf("#%d no longer exists", member.Number))
		}
		if reason := nativeStackMemberBlocked(mr); reason != "" {
			return nil, false, refuse(reason)
		}
		keys, err := pendingDeferredMergeCheckKeys(mr.CIChecksJSON)
		if err != nil {
			return nil, false, httpapi.Validation("ci_checks", err.Error())
		}
		state, err := deferredMergeCheckState(mr.CIStatus, keys, mr.CIChecksJSON)
		if err != nil {
			return nil, false, httpapi.Validation("ci_checks", err.Error())
		}
		noCI := false
		switch state {
		case "failed":
			return nil, false, refuse(fmt.Sprintf("CI failed on #%d", member.Number))
		case "unknown":
			if !queueChecksNoCI || len(keys) > 0 {
				return nil, false, refuse(fmt.Sprintf("Forge has no CI status for #%d", member.Number))
			}
			noCI = true
		case "pending":
			pending = true
		}
		waits = append(waits, nativeStackWait{number: member.Number, keys: keys, noCI: noCI})
	}
	return waits, pending, nil
}

// nativeStackMembersCI refreshes the CI of the pull requests below the target
// that the merge recorded when it was queued, whatever the stack projection
// says now, and reads each through the same check as the target. It reports
// "pending" while CI runs on one of them and "passed" once all passed, and
// fails the merge when one failed or is no longer mergeable, or has unknown CI
// when it had CI as the merge was queued. A pull request merged since then no
// longer lands.
func (s *Handler) nativeStackMembersCI(ctx context.Context, repo db.Repo, below []nativeStackWait) (string, bool, error) {
	state := "passed"
	missingCapturedOnly := false
	hasActivePending := false
	for _, wait := range below {
		number := wait.number
		gone := fmt.Errorf("#%d no longer exists; merge was not performed", number)
		mr, err := s.visibleMergeRequest(ctx, repo.ID, number)
		if err != nil {
			return "", false, err
		}
		if mr == nil {
			return "", false, gone
		}
		if mr.State == db.MergeRequestStateMerged {
			continue
		}
		warnings, err := s.syncer.RefreshMRCIStatusOnProvider(
			ctx, mergeRequestRepoRef(repo), repo.ID, number, mr.PlatformHeadSHA,
		)
		if err != nil {
			return "", false, deferredMergeReadError{deferredMergeProblem(repo, fmt.Errorf("refreshing CI on #%d: %w", number, err))}
		}
		if len(warnings) > 0 {
			return "", false, deferredMergeReadError{fmt.Errorf(
				"could not refresh CI checks on #%d; merge was not performed: %s",
				number, strings.Join(warnings, "; "),
			)}
		}
		if mr, err = s.visibleMergeRequest(ctx, repo.ID, number); err != nil {
			return "", false, err
		}
		if mr == nil {
			return "", false, gone
		}
		if reason := nativeStackMemberBlocked(mr); reason != "" {
			return "", false, errors.New(reason + ", and the stack merge would land it; merge was not performed")
		}
		ci, memberMissingOnly, err := deferredMergeCheckStateDetail(mr.CIStatus, wait.keys, mr.CIChecksJSON)
		if err != nil {
			return "", false, err
		}
		switch ci {
		case "failed":
			return "", false, fmt.Errorf("CI failed on #%d, and the stack merge would land it; merge was not performed", number)
		case "unknown":
			if !wait.noCI {
				return "", false, fmt.Errorf("CI status of #%d is unavailable after refresh; merge was not performed", number)
			}
		case "pending":
			state = "pending"
			if memberMissingOnly {
				missingCapturedOnly = true
			} else {
				hasActivePending = true
			}
		}
	}
	return state, state == "pending" && missingCapturedOnly && !hasActivePending, nil
}

// nativeStackMemberBlocked says why the stack merge cannot land a pull request
// below the target whatever its CI does: it is closed, a draft, or
// conflicting. It returns "" otherwise.
func nativeStackMemberBlocked(mr *db.MergeRequest) string {
	switch {
	case mr.State != db.MergeRequestStateOpen:
		return fmt.Sprintf("#%d is %s", mr.Number, mr.State)
	case mr.IsDraft:
		return fmt.Sprintf("#%d is a draft", mr.Number)
	case mr.MergeableState == "dirty":
		return fmt.Sprintf("#%d has merge conflicts", mr.Number)
	}
	return ""
}

// deferredMergeBlocked says why the stored pull requests already rule the merge
// out, whatever the provider reports next. Merged members no longer land.
func (s *Handler) deferredMergeBlocked(
	ctx context.Context, repo db.Repo, number int, queuedTarget deferredMergeTargetSnapshot, below []nativeStackWait,
) error {
	mr, err := s.visibleMergeRequest(ctx, repo.ID, number)
	if err != nil {
		return err
	}
	if err := deferredMergeTargetMatchesDB(mr, queuedTarget); err != nil {
		return err
	}
	if err := deferredMergeRequireOpenDB(mr); err != nil {
		return err
	}
	for _, wait := range below {
		mr, err := s.visibleMergeRequest(ctx, repo.ID, wait.number)
		if err != nil {
			return err
		}
		if mr == nil {
			return fmt.Errorf("#%d no longer exists; merge was not performed", wait.number)
		}
		if reason := nativeStackMemberBlocked(mr); reason != "" && mr.State != db.MergeRequestStateMerged {
			return errors.New(reason + ", and the stack merge would land it; merge was not performed")
		}
	}
	return nil
}

func (s *Handler) refreshDeferredMergeCI(
	ctx context.Context,
	repo db.Repo,
	number int,
	pendingKeys []deferredMergeCheckKey,
	queuedTarget deferredMergeTargetSnapshot,
) (string, bool, error) {
	if err := s.deferredMergeBlocked(ctx, repo, number, queuedTarget, nil); err != nil {
		return "", false, err
	}
	warnings, err := s.syncer.RefreshMRCIStatusOnProvider(
		ctx,
		mergeRequestRepoRef(repo),
		repo.ID,
		number,
		queuedTarget.HeadSHA,
	)
	if err != nil {
		return "", false, deferredMergeReadError{deferredMergeProblem(repo, err)}
	}
	if len(warnings) > 0 {
		return "", false, deferredMergeReadError{errors.New("could not refresh CI checks; deferred merge was not performed: " + strings.Join(warnings, "; "))}
	}
	refreshed, err := s.visibleMergeRequest(ctx, repo.ID, number)
	if err != nil {
		return "", false, err
	}
	if refreshed == nil {
		return "", false, errors.New("pull request no longer exists after CI refresh")
	}
	if err := deferredMergeTargetMatchesDB(refreshed, queuedTarget); err != nil {
		return "", false, err
	}
	if err := deferredMergeRequireOpenDB(refreshed); err != nil {
		return "", false, err
	}
	s.publish(Event{
		Type: "pr_ci_refreshed",
		Data: workspaceapi.PRCIRefreshedPayload{
			Provider:     string(repoProviderKind(repo)),
			PlatformHost: repoProviderHost(repo),
			RepoPath:     repo.RepoPath,
			Owner:        repo.Owner,
			Name:         repo.Name,
			Number:       number,
			HeadSHA:      refreshed.PlatformHeadSHA,
			RefreshedAt:  formatUTCRFC3339(s.now().UTC()),
			Warnings:     []string{},
		},
	})
	return deferredMergeCheckStateDetail(refreshed.CIStatus, pendingKeys, refreshed.CIChecksJSON)
}

func (s *Handler) refreshPendingDeferredMergeCheckKeys(
	ctx context.Context,
	repo db.Repo,
	number int,
	queuedTarget deferredMergeTargetSnapshot,
) (*db.MergeRequest, []deferredMergeCheckKey, error) {
	warnings, err := s.syncer.RefreshMRCIStatusOnProvider(
		ctx,
		mergeRequestRepoRef(repo),
		repo.ID,
		number,
		queuedTarget.HeadSHA,
	)
	if err != nil {
		return nil, nil, deferredMergeProblem(repo, fmt.Errorf("refresh PR CI before deferring merge: %w", err))
	}
	if len(warnings) > 0 {
		return nil, nil, httpapi.Conflict(
			httpapi.CodeConflict,
			"could not refresh CI checks before deferring merge",
			map[string]any{"reason": "ci_refresh_unavailable", "warnings": warnings},
		)
	}
	refreshed, err := s.visibleMergeRequest(ctx, repo.ID, number)
	if err != nil {
		return nil, nil, httpapi.Internal("get pull request after CI refresh failed")
	}
	if refreshed == nil {
		return nil, nil, httpapi.NotFound(httpapi.CodePullNotFound, "pull request not found after CI refresh", nil)
	}
	if err := deferredMergeTargetMatchesDB(refreshed, queuedTarget); err != nil {
		return nil, nil, httpapi.Conflict(
			httpapi.CodeConflict,
			err.Error(),
			map[string]any{"reason": "stale_state"},
		)
	}
	keys, err := pendingDeferredMergeCheckKeys(refreshed.CIChecksJSON)
	if err != nil {
		return nil, nil, httpapi.Validation("ci_checks", err.Error())
	}
	return refreshed, keys, nil
}

func mergeRequestRepoRef(repo db.Repo) ghclient.RepoRef {
	return ghclient.RepoRef{
		Platform:      repoProviderKind(repo),
		Owner:         repo.Owner,
		Name:          repo.Name,
		PlatformHost:  repoProviderHost(repo),
		RepoPath:      repo.RepoPath,
		Key:           repo.Key,
		WebURL:        repo.WebURL,
		CloneURL:      repo.CloneURL,
		DefaultBranch: repo.DefaultBranch,
	}
}

// completeDeferredMerge merges once Recheck admitted the merge.
func (s *Handler) completeDeferredMerge(
	ctx context.Context,
	repo db.Repo,
	number int,
	body mergePRInputBody,
	queuedTarget deferredMergeTargetSnapshot,
	needsQueue bool,
	handle *deferredMergeHandle,
) {
	// An immediate enqueue can supersede this worker while its CI or target
	// reads block. Enqueueing leaves the pull request open, so the target
	// checks in Recheck cannot detect it. The supersession check runs under
	// the pull request's merge lock, so it cannot race an immediate merge or
	// enqueue that is still talking to the provider. The queue check reads the
	// choice the merge will act on, so sync cannot change it in between.
	result, err := s.mergePRWithBodyAdmitted(
		ctx, string(repoProviderKind(repo)), repoProviderHost(repo), repo.Owner, repo.Name, number, body,
		func(toQueue bool) error {
			if handle.isSuperseded() {
				return errMergeNotAdmitted
			}
			if needsQueue && !toQueue {
				return errors.New("the base branch no longer has a merge queue; merge was not performed")
			}
			return nil
		},
	)
	if errors.Is(err, errMergeNotAdmitted) {
		return
	}
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		s.broadcastDeferredMergeFailure(repo, number, deferredMergeHeadSHA(body, queuedTarget.HeadSHA), err.Error(), handle)
		return
	}
	if result.Queued {
		// The enqueue above superseded this worker's own handle; that is
		// expected and must not suppress its completion.
		// The target branch's merge queue now owns the merge; it reports
		// its own outcome through the pull request's queue state.
		s.deletePersistedDeferredMerge(context.WithoutCancel(ctx), handle)
		s.clearDeferredMergeInFlight(deferredMergeKey(repo, number), handle)
		s.publish(Event{Type: "data_changed", Data: struct{}{}})
		s.publish(Event{
			Type: "deferred_merge_completed",
			Data: DeferredMergeCompletedPayload{
				Provider:     string(repoProviderKind(repo)),
				PlatformHost: repoProviderHost(repo),
				RepoPath:     repo.RepoPath,
				Owner:        repo.Owner,
				Name:         repo.Name,
				Number:       number,
				HeadSHA:      deferredMergeHeadSHA(body, queuedTarget.HeadSHA),
				Status:       "queued",
				Message:      result.Message,
				CompletedAt:  formatUTCRFC3339(s.now().UTC()),
			},
		})
		return
	}
	if !result.Merged {
		message := strings.TrimSpace(result.Message)
		if message == "" {
			message = "provider did not merge the pull request"
		}
		s.broadcastDeferredMergeFailure(repo, number, deferredMergeHeadSHA(body, queuedTarget.HeadSHA), message, handle)
		return
	}
	// Clear pending before announcing completion: clients refresh detail the
	// moment they see deferred_merge_completed, and that refresh must not
	// read a stale deferred_merge_pending=true.
	s.deletePersistedDeferredMerge(context.WithoutCancel(ctx), handle)
	s.clearDeferredMergeInFlight(deferredMergeKey(repo, number), handle)
	s.publish(Event{Type: "data_changed", Data: struct{}{}})
	s.publish(Event{
		Type: "deferred_merge_completed",
		Data: DeferredMergeCompletedPayload{
			Provider:                string(repoProviderKind(repo)),
			PlatformHost:            repoProviderHost(repo),
			RepoPath:                repo.RepoPath,
			Owner:                   repo.Owner,
			Name:                    repo.Name,
			Number:                  number,
			HeadSHA:                 deferredMergeHeadSHA(body, queuedTarget.HeadSHA),
			Status:                  "merged",
			Merged:                  result.Merged,
			SHA:                     result.SHA,
			Message:                 result.Message,
			CompletedAt:             formatUTCRFC3339(s.now().UTC()),
			Warning:                 result.WorkspaceCleanupWarning,
			WorkspaceCleanupPending: result.WorkspaceCleanupPending,
		},
	})
}

// deferredMergeStep is the deferred merge worker's next state.
type deferredMergeStep int

const (
	deferredMergeWaitForCI deferredMergeStep = iota
	deferredMergeFailCI
	deferredMergeFailCIUnavailable
	deferredMergeMerge
	deferredMergeFailNeedsBypass
	deferredMergeRetryRules
)

// deferredMergeNextStep is the deferred merge worker's state machine
// (context/deferred-merge.md). rules is "" when unknown. A merge queue target
// is exempt from the rules; consent, fixed at queue time, merges over them.
func deferredMergeNextStep(ci, rules string, queue, consent bool) deferredMergeStep {
	switch {
	case ci == "failed":
		return deferredMergeFailCI
	case ci == "unknown":
		return deferredMergeFailCIUnavailable
	case ci != "passed":
		return deferredMergeWaitForCI
	case queue || rules == ghclient.MergeRulesClear:
		return deferredMergeMerge
	case rules == "":
		return deferredMergeRetryRules
	case consent:
		return deferredMergeMerge
	default:
		return deferredMergeFailNeedsBypass
	}
}

// deferredMergeRules reads Recheck's inputs: how the rules treat the merge
// credential's merge, and whether the base branch's merge queue exempts it.
// A pull request the provider read reports blocked is read again as the merge
// credential, because the sync credential can see it blocked where the merge
// credential does not; hosts that cannot answer keep the provider state.
func (s *Handler) deferredMergeRules(
	ctx context.Context, repo db.Repo, current platform.MergeRequest,
) (rules string, queue bool) {
	rules = ghclient.MergeRulesClear
	if current.MergeableState == "blocked" {
		rules = ghclient.MergeRulesBlocked
		if repoProviderKind(repo) == platform.KindGitHub {
			if read, readable := s.syncer.ReadMergeRules(ctx, mergeRequestRepoRef(repo), current.Number); readable {
				rules = read
			}
		}
	}
	if rules == ghclient.MergeRulesClear {
		return rules, false
	}
	stack, members, err := s.db.GetStackForPRByRepoID(ctx, repo.ID, current.Number)
	if err != nil {
		return rules, false
	}
	owner, baseBranch := mergeQueueOwner(current.Number, current.BaseBranch, stack, members)
	stored, err := s.db.GetMergeQueueState(ctx, repo.ID, owner)
	if err == nil && stored == nil {
		// Forge has not read this pull request's queue state, and a branch
		// that requires a merge queue also reports direct merges blocked.
		s.syncer.RefreshPullRequestMergeQueueForRepository(ctx, repo.ID, owner)
		stored, err = s.db.GetMergeQueueState(ctx, repo.ID, owner)
	}
	return rules, err == nil && stored != nil && stored.Enabled && stored.BaseBranch == baseBranch
}

func (s *Handler) ensureDeferredMergeTargetUnchanged(
	ctx context.Context, repo db.Repo, number int, queuedTarget deferredMergeTargetSnapshot,
) (platform.MergeRequest, error) {
	if err := s.deferredMergeBlocked(ctx, repo, number, queuedTarget, nil); err != nil {
		return platform.MergeRequest{}, err
	}
	reader, err := s.syncer.SyncRegistry().MergeRequestReader(repoProviderKind(repo), repoProviderHost(repo))
	if err != nil {
		return platform.MergeRequest{}, deferredMergeProblem(repo, err)
	}
	current, err := reader.GetMergeRequest(ctx, platformRepoRefFromDB(repo), number)
	if err != nil {
		return platform.MergeRequest{}, deferredMergeReadError{deferredMergeProblem(repo, err)}
	}
	if err := deferredMergeTargetMatchesProvider(current, queuedTarget); err != nil {
		return platform.MergeRequest{}, err
	}
	if err := deferredMergeRequireOpenProvider(current); err != nil {
		return platform.MergeRequest{}, err
	}
	return current, nil
}

func deferredMergeTargetSnapshotFromMR(mr *db.MergeRequest) deferredMergeTargetSnapshot {
	if mr == nil {
		return deferredMergeTargetSnapshot{}
	}
	return deferredMergeTargetSnapshot{
		HeadSHA:    strings.TrimSpace(mr.PlatformHeadSHA),
		BaseBranch: strings.TrimSpace(mr.BaseBranch),
		BaseSHA:    strings.TrimSpace(mr.PlatformBaseSHA),
	}
}

func deferredMergeTargetMatchesDB(mr *db.MergeRequest, queued deferredMergeTargetSnapshot) error {
	if mr == nil {
		return errors.New("pull request no longer exists")
	}
	return deferredMergeTargetMatches(
		queued,
		strings.TrimSpace(mr.PlatformHeadSHA),
		strings.TrimSpace(mr.BaseBranch),
		strings.TrimSpace(mr.PlatformBaseSHA),
	)
}

func deferredMergeTargetMatchesProvider(mr platform.MergeRequest, queued deferredMergeTargetSnapshot) error {
	return deferredMergeTargetMatches(
		queued,
		strings.TrimSpace(mr.HeadSHA),
		strings.TrimSpace(mr.BaseBranch),
		strings.TrimSpace(mr.BaseSHA),
	)
}

// errDeferredMergeTargetMerged marks a queued deferred merge whose pull
// request was already merged through another path (an immediate merge or an
// external merge observed via sync). The worker stands down silently on it: a
// "failed" event for a pull request that ended up merged is misleading. The
// supersede handle cannot cover this alone — the worker syncs provider state
// independently, so it can observe the merge before supersedeDeferredMerge
// runs in the immediate-merge path.
var errDeferredMergeTargetMerged = errors.New("pull request was already merged; deferred merge has nothing left to do")

// errDeferredMergeTargetClosed fails a queued deferred merge whose pull
// request was closed.
var errDeferredMergeTargetClosed = errors.New("pull request is no longer open; deferred merge was not performed")

// deferredMergeRequireOpenDB fails a deferred merge whose target is no longer
// open in the local snapshot. Closing a pull request is the only cancel a user
// has for a queued deferred merge, so the background worker must abort once the
// close has synced rather than merge a pull request the maintainer retracted.
// A merged target returns errDeferredMergeTargetMerged instead of a failure.
func deferredMergeRequireOpenDB(mr *db.MergeRequest) error {
	if mr == nil {
		return errors.New("pull request no longer exists")
	}
	if mr.State == db.MergeRequestStateMerged {
		return errDeferredMergeTargetMerged
	}
	if mr.State != db.MergeRequestStateOpen {
		return errDeferredMergeTargetClosed
	}
	return nil
}

// deferredMergeRequireOpenProvider re-checks open state against the provider
// immediately before merging. This is the authoritative gate: the local row can
// lag a close until the next sync, and a closed pull request that is reopened
// with the same head must not be silently merged by the queued worker.
// A merged target returns errDeferredMergeTargetMerged instead of a failure.
func deferredMergeRequireOpenProvider(mr platform.MergeRequest) error {
	state := strings.TrimSpace(mr.State)
	if strings.EqualFold(state, string(db.MergeRequestStateMerged)) {
		return errDeferredMergeTargetMerged
	}
	if !strings.EqualFold(state, string(db.MergeRequestStateOpen)) {
		return errDeferredMergeTargetClosed
	}
	return nil
}

func deferredMergeTargetMatches(queued deferredMergeTargetSnapshot, headSHA, baseBranch, baseSHA string) error {
	if strings.TrimSpace(queued.HeadSHA) != "" && headSHA != queued.HeadSHA {
		return errors.New("target changed since deferred merge was queued; refresh and retry")
	}
	if strings.TrimSpace(queued.BaseBranch) != "" && baseBranch != queued.BaseBranch {
		return errors.New("target changed since deferred merge was queued; refresh and retry")
	}
	if strings.TrimSpace(queued.BaseSHA) != "" && baseSHA != queued.BaseSHA {
		return errors.New("target changed since deferred merge was queued; refresh and retry")
	}
	return nil
}

func deferredMergeHeadSHA(body mergePRInputBody, queuedHeadSHA string) string {
	if strings.TrimSpace(body.ExpectedHeadSHA) != "" {
		return body.ExpectedHeadSHA
	}
	return queuedHeadSHA
}

func deferredMergeProblem(repo db.Repo, err error) error {
	// The problem keeps only the sentence shown to users, so log the cause here.
	slog.Warn("deferred merge provider call failed",
		"provider", repoProviderKind(repo), "repo_path", repo.RepoPath,
		"err", tokenauth.RedactKnownSecrets(err.Error()))
	return httpapi.ProviderActionProblem(err, string(repoProviderKind(repo)), repoProviderHost(repo), "the pull request refresh before merging")
}

func (s *Handler) broadcastDeferredMergeFailure(repo db.Repo, number int, headSHA string, message string, handle *deferredMergeHandle) {
	// A superseded worker lost its pull request to a successful immediate
	// merge; reporting a deferred-merge failure for it would be misleading.
	if handle.isSuperseded() {
		return
	}
	// Clear pending before announcing the failure, for the same
	// refresh-on-event ordering reason as the success path.
	s.recordDeferredMergeFailure(context.Background(), repo.ID, number, handle.id, message)
	s.clearDeferredMergeInFlight(deferredMergeKey(repo, number), handle)
	s.publishDeferredMergeFailure(repo, number, headSHA, message)
}

func (s *Handler) recordDeferredMergeFailure(ctx context.Context, repoID int64, number int, id, message string) {
	if err := s.db.FailDeferredMerge(ctx, repoID, number, id, message); err != nil {
		slog.Warn("record deferred merge failure failed", "repo_id", repoID, "number", number, "err", err)
	}
}

func (s *Handler) publishDeferredMergeFailure(repo db.Repo, number int, headSHA string, message string) {
	slog.Warn("deferred merge failed",
		"provider", repoProviderKind(repo),
		"platform_host", repoProviderHost(repo),
		"repo_path", repo.RepoPath,
		"number", number,
		"err", message,
	)
	s.publish(Event{
		Type: "deferred_merge_completed",
		Data: DeferredMergeCompletedPayload{
			Provider:     string(repoProviderKind(repo)),
			PlatformHost: repoProviderHost(repo),
			RepoPath:     repo.RepoPath,
			Owner:        repo.Owner,
			Name:         repo.Name,
			Number:       number,
			HeadSHA:      headSHA,
			Status:       "failed",
			Error:        message,
			CompletedAt:  formatUTCRFC3339(s.now().UTC()),
		},
	})
}

// decodeCIChecks decodes a merge request's cached ci_checks_json into CICheck
// values. An empty or whitespace-only string yields no checks and no error.
func decodeCIChecks(checksJSON string) ([]db.CICheck, error) {
	if strings.TrimSpace(checksJSON) == "" {
		return nil, nil
	}
	var checks []db.CICheck
	if err := json.Unmarshal([]byte(checksJSON), &checks); err != nil {
		return nil, err
	}
	return checks, nil
}

func pendingDeferredMergeCheckKeys(checksJSON string) ([]deferredMergeCheckKey, error) {
	checks, err := decodeCIChecks(checksJSON)
	if err != nil {
		return nil, err
	}
	keys := make([]deferredMergeCheckKey, 0)
	for _, check := range checks {
		// An entry with an origin stands in for a check that does not exist yet.
		// The check reports under its own app and name, so a key would never
		// match; the current snapshot still holds the merge while it is pending.
		if check.Status != "completed" && check.Origin == "" {
			keys = append(keys, deferredMergeCheckKey{App: check.App, Name: check.Name})
		}
	}
	return keys, nil
}

func deferredMergeCheckState(aggregateStatus string, keys []deferredMergeCheckKey, checksJSON string) (string, error) {
	state, _, err := deferredMergeCheckStateDetail(aggregateStatus, keys, checksJSON)
	return state, err
}

// deferredMergeCheckStateDetail evaluates the current CI snapshot against the
// checks pending at queue time. missingCapturedOnly reports that aggregate CI
// passed and no current check is pending, so the merge is waiting solely on
// captured check keys that vanished from the provider's response.
func deferredMergeCheckStateDetail(aggregateStatus string, keys []deferredMergeCheckKey, checksJSON string) (string, bool, error) {
	aggregateState := deferredMergeAggregateState(aggregateStatus)
	if aggregateState == "failed" {
		return "failed", false, nil
	}
	checks, err := decodeCIChecks(checksJSON)
	if err != nil {
		return "", false, err
	}
	// Kenn Forge does not have a provider-neutral required-check model. Deferred
	// merge therefore fails closed: the checks that were pending when queued
	// must pass, and the current refreshed snapshot must contain no failed or
	// still-pending checks before the merge is attempted.
	byKey := make(map[deferredMergeCheckKey]db.CICheck, len(checks))
	byName := make(map[string]db.CICheck, len(checks))
	nameCount := make(map[string]int, len(checks))
	currentPending := false
	for _, check := range checks {
		byKey[deferredMergeCheckKey{App: check.App, Name: check.Name}] = check
		byName[check.Name] = check
		nameCount[check.Name]++
		if check.Status != "completed" {
			currentPending = true
			continue
		}
		switch check.Conclusion {
		case "success", "neutral", "skipped":
		default:
			return "failed", false, nil
		}
	}
	if aggregateState == "unknown" {
		return "unknown", false, nil
	}
	captured := make(map[deferredMergeCheckKey]struct{}, len(keys))
	capturedNameCount := make(map[string]int, len(keys))
	for _, key := range keys {
		if _, seen := captured[key]; !seen {
			captured[key] = struct{}{}
			capturedNameCount[key.Name]++
		}
	}
	pending := false
	missingCaptured := false
	for _, key := range keys {
		check, ok := byKey[key]
		if !ok && key.App == "" && nameCount[key.Name] == 1 && capturedNameCount[key.Name] == 1 {
			// GraphQL check runs can omit checkSuite.app while REST populates
			// it; match by check name when App was empty at queue time and the
			// name is unique on both sides, so one refreshed check cannot
			// satisfy two captured checks.
			check, ok = byName[key.Name]
		}
		if !ok {
			pending = true
			missingCaptured = true
			continue
		}
		if check.Status != "completed" {
			pending = true
			continue
		}
		switch check.Conclusion {
		case "success", "neutral", "skipped":
		default:
			return "failed", false, nil
		}
	}
	if pending {
		return "pending", missingCaptured && !currentPending && aggregateState == "passed", nil
	}
	if currentPending {
		return "pending", false, nil
	}
	if aggregateState != "passed" {
		return "pending", false, nil
	}
	return "passed", false, nil
}

func deferredMergeAggregateState(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "":
		return "unknown"
	case "success", "passed":
		return "passed"
	case "failure", "failed", "error", "cancelled", "canceled", "timed_out":
		return "failed"
	case "pending", "in_progress", "queued", "running", "waiting":
		return "pending"
	default:
		return "unknown"
	}
}

func deferredMergeKey(repo db.Repo, number int) string {
	return string(repoProviderKind(repo)) + ":" + repoProviderHost(repo) + ":" + repo.RepoPath + "#" + strconv.Itoa(number)
}

func branchMergeKey(repoID int64, baseBranch string) string {
	return strconv.FormatInt(repoID, 10) + "\x00" + baseBranch
}

func (s *Handler) markDeferredMergeInFlight(
	key string,
	item db.RepoItemNumber,
	releases ...func(),
) (*deferredMergeHandle, bool) {
	return s.markDeferredMergeInFlightWithID(key, item, "", releases...)
}

func (s *Handler) markDeferredMergeInFlightWithID(
	key string,
	item db.RepoItemNumber,
	id string,
	releases ...func(),
) (*deferredMergeHandle, bool) {
	s.deferredMergeMu.Lock()
	defer s.deferredMergeMu.Unlock()
	if s.deferredMergeInFlight == nil {
		s.deferredMergeInFlight = make(map[string]*deferredMergeHandle)
	}
	if _, ok := s.deferredMergeInFlight[key]; ok {
		return nil, false
	}
	handle := newDeferredMergeHandle()
	handle.item = item
	handle.id = id
	if len(releases) > 0 {
		handle.release = releases[0]
	}
	s.deferredMergeInFlight[key] = handle
	return handle, true
}

// DeferredMergeInFlight reports whether this daemon's worker is holding a
// merge of the pull request for CI. Provider auto-merge is stored on the pull
// request instead.
func (s *Handler) DeferredMergeInFlight(repo db.Repo, number int) bool {
	s.deferredMergeMu.Lock()
	defer s.deferredMergeMu.Unlock()
	_, ok := s.deferredMergeInFlight[deferredMergeKey(repo, number)]
	return ok
}

// DeferredMergeItems lists the pull requests this daemon's workers hold for
// CI. Provider auto-merge is stored on the pull request instead.
func (s *Handler) DeferredMergeItems() []db.RepoItemNumber {
	s.deferredMergeMu.Lock()
	defer s.deferredMergeMu.Unlock()
	items := make([]db.RepoItemNumber, 0, len(s.deferredMergeInFlight))
	for _, handle := range s.deferredMergeInFlight {
		items = append(items, handle.item)
	}
	return items
}

// clearDeferredMergeInFlight removes the key only while it still maps to
// handle. Terminal paths clear before broadcasting, so a new deferred merge
// can be queued for the same key before the old worker goroutine runs its
// deferred cleanup; that cleanup must not delete the newer handle.
func (s *Handler) clearDeferredMergeInFlight(key string, handle *deferredMergeHandle) {
	s.deferredMergeMu.Lock()
	defer s.deferredMergeMu.Unlock()
	if s.deferredMergeInFlight[key] == handle {
		delete(s.deferredMergeInFlight, key)
		handle.finish()
	}
}

// supersedeDeferredMerge stands down any queued deferred merge for the key
// after a merge landed through another path. Pending state clears here, before
// callers observe the merge result, so a detail refresh triggered by the merge
// never reports a queued merge that no longer exists.
// It reports whether a queued merge was stood down.
func (s *Handler) supersedeDeferredMerge(key string) bool {
	s.deferredMergeMu.Lock()
	handle, ok := s.deferredMergeInFlight[key]
	if !ok {
		s.deferredMergeMu.Unlock()
		return false
	}
	handle.supersede()
	delete(s.deferredMergeInFlight, key)
	s.deferredMergeMu.Unlock()
	s.deletePersistedDeferredMerge(context.Background(), handle)
	handle.finish()
	return true
}

func (s *Handler) deletePersistedDeferredMerge(ctx context.Context, handle *deferredMergeHandle) {
	if s.db == nil || handle == nil || handle.id == "" {
		return
	}
	if err := s.db.DeleteDeferredMerge(ctx, handle.item.RepoID, handle.item.Number, handle.id); err != nil {
		slog.Warn("delete persisted deferred merge failed",
			"repo_id", handle.item.RepoID, "number", handle.item.Number, "err", err)
	}
}

func encodeDeferredMergeWaits(
	pendingKeys []deferredMergeCheckKey, below []nativeStackWait,
) (string, string, error) {
	if pendingKeys == nil {
		pendingKeys = []deferredMergeCheckKey{}
	}
	keysBytes, err := json.Marshal(pendingKeys)
	if err != nil {
		return "", "", err
	}
	persistedBelow := make([]persistedNativeStackWait, 0, len(below))
	for _, wait := range below {
		keys := wait.keys
		if keys == nil {
			keys = []deferredMergeCheckKey{}
		}
		persistedBelow = append(persistedBelow, persistedNativeStackWait{
			Number: wait.number,
			Keys:   keys,
			NoCI:   wait.noCI,
		})
	}
	belowBytes, err := json.Marshal(persistedBelow)
	if err != nil {
		return "", "", err
	}
	return string(keysBytes), string(belowBytes), nil
}

func decodeDeferredMergeWaits(
	pendingKeysJSON, belowJSON string,
) ([]deferredMergeCheckKey, []nativeStackWait, error) {
	var pendingKeys []deferredMergeCheckKey
	if strings.TrimSpace(pendingKeysJSON) != "" {
		if err := json.Unmarshal([]byte(pendingKeysJSON), &pendingKeys); err != nil {
			return nil, nil, fmt.Errorf("decode pending check keys: %w", err)
		}
	}
	var persistedBelow []persistedNativeStackWait
	if strings.TrimSpace(belowJSON) != "" {
		if err := json.Unmarshal([]byte(belowJSON), &persistedBelow); err != nil {
			return nil, nil, fmt.Errorf("decode stack waits: %w", err)
		}
	}
	below := make([]nativeStackWait, 0, len(persistedBelow))
	for _, wait := range persistedBelow {
		below = append(below, nativeStackWait{
			number: wait.Number,
			keys:   wait.Keys,
			noCI:   wait.NoCI,
		})
	}
	return pendingKeys, below, nil
}

// RestoreDeferredMerges restarts persisted "merge after CI" workers that were
// waiting when the server stopped. Terminal or expired rows are resolved and
// removed; active rows resume immediately with their remaining wait budget.
func (s *Handler) RestoreDeferredMerges(ctx context.Context) {
	if s.db == nil || s.syncer == nil {
		return
	}
	rows, err := s.db.ListDeferredMerges(ctx)
	if err != nil {
		slog.Error("list persisted deferred merges failed", "err", err)
		return
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		s.restoreDeferredMergeRow(ctx, row)
	}
}

func (s *Handler) restoreDeferredMergeRow(ctx context.Context, row db.DeferredMerge) {
	deleteRow := func() {
		if err := s.db.DeleteDeferredMerge(context.WithoutCancel(ctx), row.RepoID, row.Number, row.ID); err != nil {
			slog.Warn("delete restored deferred merge failed",
				"repo_id", row.RepoID, "number", row.Number, "err", err)
		}
	}
	repo, err := s.db.GetRepoByID(ctx, row.RepoID)
	if err != nil {
		slog.Warn("restore deferred merge: get repo failed", "repo_id", row.RepoID, "number", row.Number, "err", err)
		return
	}
	if repo == nil || (s.filterRepos != nil && len(s.filterRepos([]db.Repo{*repo})) == 0) {
		deleteRow()
		return
	}
	mr, err := s.visibleMergeRequest(ctx, row.RepoID, row.Number)
	if err != nil {
		slog.Warn("restore deferred merge: get pull request failed", "repo_id", row.RepoID, "number", row.Number, "err", err)
		return
	}
	if mr == nil || mr.State == db.MergeRequestStateMerged {
		deleteRow()
		return
	}
	body := mergePRInputBody{
		CommitTitle:       row.CommitTitle,
		CommitMessage:     row.CommitMessage,
		Method:            row.Method,
		ExpectedHeadSHA:   row.ExpectedHeadSHA,
		DeleteWorkspaceID: row.DeleteWorkspaceID,
		BypassRules:       row.BypassRules,
		workspaceHostKey:  row.WorkspaceHostKey,
	}
	queuedTarget := deferredMergeTargetSnapshot{
		HeadSHA:    row.HeadSHA,
		BaseBranch: row.BaseBranch,
		BaseSHA:    row.BaseSHA,
	}
	if mr.State != db.MergeRequestStateOpen {
		deleteRow()
		s.publishDeferredMergeFailure(*repo, row.Number, deferredMergeHeadSHA(body, queuedTarget.HeadSHA), errDeferredMergeTargetClosed.Error())
		return
	}
	remaining := row.ExpiresAt.Sub(s.now().UTC())
	if remaining <= 0 {
		message := "timed out waiting for pending CI checks to finish; merge was not performed"
		s.recordDeferredMergeFailure(context.WithoutCancel(ctx), row.RepoID, row.Number, row.ID, message)
		s.publishDeferredMergeFailure(*repo, row.Number, deferredMergeHeadSHA(body, queuedTarget.HeadSHA), message)
		return
	}
	pendingKeys, below, err := decodeDeferredMergeWaits(row.PendingKeysJSON, row.BelowJSON)
	if err != nil {
		slog.Warn("restore deferred merge: decode persisted checks failed", "repo_id", row.RepoID, "number", row.Number, "err", err)
		deleteRow()
		return
	}
	key := deferredMergeKey(*repo, row.Number)
	releaseLock := s.mergeLocks.Lock(key)
	defer releaseLock()
	var releaseDeferred func()
	if s.providerWriteGate != nil {
		releaseDeferred, err = s.providerWriteGate.ResumeDeferredMerge(ctx)
		if err != nil {
			slog.Warn("restore deferred merge: write gate refused admission",
				"repo_id", row.RepoID, "number", row.Number, "err", err)
			return
		}
	}
	handle, marked := s.markDeferredMergeInFlightWithID(
		key, db.RepoItemNumber{RepoID: repo.ID, Number: row.Number}, row.ID, releaseDeferred,
	)
	if !marked {
		if releaseDeferred != nil {
			releaseDeferred()
		}
		return
	}
	started := s.runBackground(func(bgCtx context.Context) {
		defer s.clearDeferredMergeInFlight(key, handle)
		s.runDeferredMerge(bgCtx, *repo, row.Number, body, pendingKeys, below, row.TargetNoCI, queuedTarget, s.deferredMergePollInterval, remaining, handle)
	})
	if !started {
		s.clearDeferredMergeInFlight(key, handle)
		return
	}
	slog.Info("restored deferred merge worker",
		"provider", repoProviderKind(*repo),
		"platform_host", repoProviderHost(*repo),
		"repo_path", repo.RepoPath,
		"number", row.Number,
	)
}

// StopDeferredMergeForTerminalPull ends a queued deferred merge as soon as an
// accepted snapshot, from Forge's own close or from sync, records the pull
// request closed or merged. GitHub disables auto-merge at the close and a
// reopen does not restore it; waiting for the worker's next poll would let a
// close and reopen between polls merge anyway. A close publishes the failure
// the worker would have published; a merge stands down silently.
func (s *Handler) StopDeferredMergeForTerminalPull(ctx context.Context, repoID int64, number int) {
	s.deferredMergeMu.Lock()
	queued := len(s.deferredMergeInFlight) > 0
	s.deferredMergeMu.Unlock()
	if !queued {
		return
	}
	repo, err := s.db.GetRepoByID(ctx, repoID)
	if err != nil {
		slog.Warn("stop deferred merge: get repo failed", "repo_id", repoID, "number", number, "err", err)
		return
	}
	if repo == nil {
		return
	}
	mr, err := s.visibleMergeRequest(ctx, repoID, number)
	if err != nil {
		slog.Warn("stop deferred merge: get pull request failed", "repo_id", repoID, "number", number, "err", err)
		return
	}
	if mr == nil || mr.State == db.MergeRequestStateOpen {
		return
	}
	if !s.supersedeDeferredMerge(deferredMergeKey(*repo, number)) || mr.State == db.MergeRequestStateMerged {
		return
	}
	s.publishDeferredMergeFailure(*repo, number, strings.TrimSpace(mr.PlatformHeadSHA), errDeferredMergeTargetClosed.Error())
}
