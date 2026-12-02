package workspace

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
)

type remoteHeadKey struct {
	WorkspaceID  string
	RepoID       int64
	Provider     platform.Kind
	PlatformHost string
	RepoPath     string
	ItemType     string
	ItemNumber   int
	RemoteName   string
	BranchName   string
	TrackingRef  string
}

type remoteHeadObservation struct {
	SHA                    string
	ObservedAt             time.Time
	LastRefreshEnqueuedAt  time.Time
	LastRefreshSucceededAt time.Time
}

type PushedHeadUpdate struct {
	WorkspaceID  string
	RepoID       int64
	Provider     platform.Kind
	PlatformHost string
	RepoPath     string
	Owner        string
	Name         string
	Number       int
	OldSHA       string
	NewSHA       string
	RemoteName   string
	BranchName   string
	TrackingRef  string
	ObservedAt   time.Time
}

type WorkspacePRAssociation struct {
	WorkspaceID  string
	Provider     platform.Kind
	PlatformHost string
	RepoPath     string
	Owner        string
	Name         string
	IssueNumber  int
	PRNumber     int
	AssociatedAt time.Time
}

type PushedHeadPassResult struct {
	Associations []WorkspacePRAssociation
	HeadChanges  []PushedHeadUpdate
	// HeadRefFetches are merge-request head ref fetches the pass reserved.
	// Run each with FetchHeadRef outside the pass.
	HeadRefFetches []HeadRefFetch
}

// HeadRefFetch is one reserved merge-request head ref fetch. The pass only
// reserves it: a fetch can wait on a slow remote, and the serial pass must
// keep observing other workspaces meanwhile.
type HeadRefFetch struct {
	WorkspaceID string
	workspace   Workspace
	providerSHA string
}

type remoteHeadGitReader interface {
	BranchName(ctx context.Context, dir string) (string, error)
	UpstreamState(ctx context.Context, dir, branch string) (upstreamState, error)
	RemoteTrackingSHA(ctx context.Context, dir, remote, branch string) (string, string, bool, error)
	ReferenceSHA(ctx context.Context, dir, ref string) (string, bool, error)
	SetBranchUpstream(ctx context.Context, dir, branch, remote, mergeRef string) error
}

type mergeRequestHeadRefFetcher interface {
	RefreshWorkspaceMergeRequestHeadRef(ctx context.Context, ws *Workspace) error
}

const (
	pushedHeadGitTimeout           = 2 * time.Second
	pushedHeadRefreshRetryInterval = 30 * time.Second
	mergeRequestHeadFetchTimeout   = 30 * time.Second
	// mergeRequestHeadNonconvergedRetryInterval spaces retries of a fetch
	// that succeeded without reaching the provider head. The provider's pull
	// ref can briefly lag a push, so such a fetch must eventually retry.
	mergeRequestHeadNonconvergedRetryInterval = 5 * time.Minute
)

// headRefFetchAttempt records the last merge-request head ref fetch for one
// workspace and the provider head SHA it tried to reach.
type headRefFetchAttempt struct {
	providerSHA string
	at          time.Time
	inFlight    bool
	succeeded   bool
}

type PushedHeadObserver struct {
	db             *db.DB
	monitor        *PRMonitor
	git            remoteHeadGitReader
	headRefs       mergeRequestHeadRefFetcher
	now            func() time.Time
	mu             sync.Mutex
	observed       map[remoteHeadKey]remoteHeadObservation
	headRefFetches map[string]headRefFetchAttempt
	failures       map[string]int
}

func NewPushedHeadObserver(
	database *db.DB, manager *Manager, monitors ...*PRMonitor,
) *PushedHeadObserver {
	monitor := NewPRMonitor(database)
	if len(monitors) > 0 {
		monitor = monitors[0]
	}
	return &PushedHeadObserver{
		db:             database,
		monitor:        monitor,
		git:            newGitdirRemoteHeadReader(manager.repositoryWorktrees),
		headRefs:       manager,
		now:            time.Now,
		observed:       make(map[remoteHeadKey]remoteHeadObservation),
		headRefFetches: make(map[string]headRefFetchAttempt),
		failures:       make(map[string]int),
	}
}

func (o *PushedHeadObserver) setGitReaderForTest(reader remoteHeadGitReader) {
	o.git = reader
}

func (o *PushedHeadObserver) setHeadRefFetcherForTest(fetcher mergeRequestHeadRefFetcher) {
	o.headRefs = fetcher
}

func (o *PushedHeadObserver) setNowForTest(now func() time.Time) {
	o.now = now
}

// MarkRefreshEnqueued and MarkRefreshSucceeded stamp the observation only
// while it still tracks the SHA the refresh was enqueued for. A refresh
// completing after the tracking ref moved on must not stamp the new SHA's
// cycle: its timestamps would satisfy the stop-retrying gate and suppress
// the refresh the new SHA still needs.
func (o *PushedHeadObserver) MarkRefreshEnqueued(update PushedHeadUpdate, at time.Time) {
	key := update.remoteHeadKey()
	o.mu.Lock()
	defer o.mu.Unlock()
	obs := o.observed[key]
	if !strings.EqualFold(obs.SHA, update.NewSHA) {
		return
	}
	obs.LastRefreshEnqueuedAt = at
	o.observed[key] = obs
}

func (o *PushedHeadObserver) MarkRefreshSucceeded(update PushedHeadUpdate, at time.Time) {
	key := update.remoteHeadKey()
	o.mu.Lock()
	defer o.mu.Unlock()
	obs := o.observed[key]
	if !strings.EqualFold(obs.SHA, update.NewSHA) {
		return
	}
	obs.LastRefreshSucceededAt = at
	o.observed[key] = obs
}

func (u PushedHeadUpdate) remoteHeadKey() remoteHeadKey {
	return remoteHeadKey{
		WorkspaceID:  u.WorkspaceID,
		RepoID:       u.RepoID,
		Provider:     u.Provider,
		PlatformHost: u.PlatformHost,
		RepoPath:     u.RepoPath,
		ItemType:     db.WorkspaceItemTypePullRequest,
		ItemNumber:   u.Number,
		RemoteName:   u.RemoteName,
		BranchName:   u.BranchName,
		TrackingRef:  u.TrackingRef,
	}
}

func (o *PushedHeadObserver) RunOnce(ctx context.Context) (PushedHeadPassResult, error) {
	workspaces, err := o.db.ListWorkspaces(ctx)
	if err != nil {
		return PushedHeadPassResult{}, fmt.Errorf("list workspaces: %w", err)
	}

	workspaces = o.dropMissingWorktrees(workspaces)

	result := PushedHeadPassResult{}
	trackingCache := make(map[string]trackingLookup)
	for i := range workspaces {
		ws := workspaces[i]
		if retired, retireErr := o.monitor.retireUnresolvedRepositoryWorkspace(ctx, &ws); retired {
			if retireErr != nil {
				o.recordFailure(ws.ID, retireErr)
			}
			continue
		}
		if !pushedHeadWorkspaceEligible(&ws) {
			continue
		}

		assoc, repo, mr, ok, err := o.resolveWorkspacePR(ctx, &ws)
		if err != nil {
			o.recordFailure(ws.ID, err)
			continue
		}
		if assoc != nil {
			result.Associations = append(result.Associations, *assoc)
		}
		if !ok || repo == nil || mr == nil {
			continue
		}

		observation, observeErr := o.observeWorkspacePR(ctx, &ws, *repo, *mr, trackingCache)
		if observeErr != nil {
			o.recordFailure(ws.ID, observeErr)
			continue
		}
		o.clearFailure(ws.ID)
		if observation.headChanged {
			result.HeadChanges = append(result.HeadChanges, observation.update)
		}
		if observation.headRefFetch != nil {
			result.HeadRefFetches = append(result.HeadRefFetches, *observation.headRefFetch)
		}
	}
	return result, nil
}

func pushedHeadWorkspaceEligible(ws *Workspace) bool {
	if ws == nil || ws.Status != "ready" || strings.TrimSpace(ws.WorktreePath) == "" {
		return false
	}
	if strings.TrimSpace(ws.PlatformHost) == "" || strings.TrimSpace(ws.RepoOwner) == "" || strings.TrimSpace(ws.RepoName) == "" {
		return false
	}
	return ws.ItemType == db.WorkspaceItemTypePullRequest ||
		ws.ItemType == db.WorkspaceItemTypeIssue ||
		ws.ItemType == db.WorkspaceItemTypeKataTask ||
		ws.ItemType == db.WorkspaceItemTypeAdHoc
}

func (o *PushedHeadObserver) resolveWorkspacePR(
	ctx context.Context, ws *Workspace,
) (*WorkspacePRAssociation, *db.Repo, *db.MergeRequest, bool, error) {
	var launchSpec *WorkspaceLaunchSpec
	if o.monitor.launchSpecs != nil && providerBackedWorkspace(ws) {
		var err error
		launchSpec, err = o.monitor.launchSpecs.RequireWorkspaceLaunchSpec(ctx, ws)
		if err != nil {
			return nil, nil, nil, false, err
		}
	}
	repo, err := o.workspaceRepository(ctx, ws, launchSpec)
	if err != nil {
		return nil, nil, nil, false, err
	}
	if repo == nil {
		return nil, nil, nil, false, nil
	}

	var prNumber int
	var assoc *WorkspacePRAssociation
	switch ws.ItemType {
	case db.WorkspaceItemTypePullRequest:
		prNumber = ws.ItemNumber
	case db.WorkspaceItemTypeIssue, db.WorkspaceItemTypeKataTask, db.WorkspaceItemTypeAdHoc:
		if ws.AssociatedPRNumber != nil {
			prNumber = *ws.AssociatedPRNumber
		} else if ws.ItemType == db.WorkspaceItemTypeKataTask {
			return nil, repo, nil, false, nil
		} else {
			detected, ok, err := o.monitor.detectAssociatedPR(ctx, ws)
			if err != nil {
				return nil, repo, nil, false, err
			}
			if !ok {
				return nil, repo, nil, false, nil
			}
			changed, err := o.db.SetWorkspaceAssociatedPRNumberIfNull(ctx, ws.ID, detected)
			if err != nil {
				return nil, repo, nil, false, fmt.Errorf("set associated PR: %w", err)
			}
			prNumber = detected
			if changed {
				assoc = &WorkspacePRAssociation{
					WorkspaceID:  ws.ID,
					Provider:     workspaceProviderKind(ws),
					PlatformHost: repoProviderHost(*repo),
					RepoPath:     repo.RepoPath,
					Owner:        repo.Owner,
					Name:         repo.Name,
					IssueNumber:  ws.ItemNumber,
					PRNumber:     detected,
					AssociatedAt: o.now().UTC(),
				}
			}
		}
	default:
		return nil, repo, nil, false, nil
	}
	if prNumber == 0 {
		return assoc, repo, nil, false, nil
	}

	mr, err := o.monitor.openPullCandidate(ctx, ws, repo.ID, prNumber)
	if err != nil {
		return assoc, repo, nil, false, fmt.Errorf("get open pull candidate: %w", err)
	}
	return assoc, repo, mr, mr != nil, nil
}

func (o *PushedHeadObserver) workspaceRepository(
	ctx context.Context,
	ws *Workspace,
	launchSpec *WorkspaceLaunchSpec,
) (*db.Repo, error) {
	if ws.RepoID != 0 {
		repo, err := o.db.GetActiveRepoByID(ctx, ws.RepoID)
		if err != nil || repo == nil {
			return nil, err
		}
		if launchSpec != nil {
			if repo.Key != launchSpec.Repository.Key {
				return nil, errors.New("workspace launch repository identity changed")
			}
			repo.Platform = launchSpec.Repository.Provider
			repo.PlatformHost = launchSpec.Repository.PlatformHost
			repo.Owner = launchSpec.Repository.Owner
			repo.Name = launchSpec.Repository.Name
			repo.RepoPath = launchSpec.Repository.Owner + "/" + launchSpec.Repository.Name
			repo.CloneURL = launchSpec.Repository.CloneURL
			repo.DefaultBranch = launchSpec.Repository.DefaultBranch
		}
		return repo.Row(), nil
	}
	if launchSpec != nil {
		return &db.Repo{
			Platform:      launchSpec.Repository.Provider,
			PlatformHost:  launchSpec.Repository.PlatformHost,
			Key:           launchSpec.Repository.Key,
			Owner:         launchSpec.Repository.Owner,
			Name:          launchSpec.Repository.Name,
			RepoPath:      launchSpec.Repository.Owner + "/" + launchSpec.Repository.Name,
			CloneURL:      launchSpec.Repository.CloneURL,
			DefaultBranch: launchSpec.Repository.DefaultBranch,
		}, nil
	}
	repo, err := o.db.GetRepoByIdentity(ctx, db.RepoIdentity{
		Platform:     workspaceProvider(ws),
		PlatformHost: ws.PlatformHost,
		Owner:        ws.RepoOwner,
		Name:         ws.RepoName,
	})
	if err != nil {
		return nil, fmt.Errorf("get repo: %w", err)
	}
	if repo == nil {
		return nil, nil
	}
	return repo.Row(), nil
}

type trackingLookup struct {
	sha string
	ref string
	ok  bool
	err error
}

type workspacePRObservation struct {
	update       PushedHeadUpdate
	headChanged  bool
	headRefFetch *HeadRefFetch
}

func (o *PushedHeadObserver) observeWorkspacePR(ctx context.Context, ws *Workspace, repo db.Repo, mr db.MergeRequest, trackingCache map[string]trackingLookup) (workspacePRObservation, error) {
	branch, err := o.git.BranchName(ctx, ws.WorktreePath)
	if err != nil {
		return workspacePRObservation{}, err
	}
	branch = strings.TrimSpace(branch)
	if branch == "" {
		fetch, fetchErr := o.reserveMergeRequestHeadRefFetch(ctx, ws, mr)
		return workspacePRObservation{headRefFetch: fetch}, fetchErr
	}

	upstream, err := o.git.UpstreamState(ctx, ws.WorktreePath, branch)
	if err != nil {
		return workspacePRObservation{}, err
	}
	if !upstream.hasTracking || upstream.remoteName == "" || upstream.branchName == "" {
		healed, healErr := o.configureMissingUpstream(ctx, ws, mr, branch, trackingCache)
		if healErr != nil {
			return workspacePRObservation{}, healErr
		}
		if !healed {
			slog.Debug("workspace pushed-head observer missing upstream", "workspace_id", ws.ID, "branch", branch)
			fetch, fetchErr := o.reserveMergeRequestHeadRefFetch(ctx, ws, mr)
			return workspacePRObservation{headRefFetch: fetch}, fetchErr
		}
		upstream = upstreamState{
			hasTracking: true,
			remoteName:  "origin",
			branchName:  mr.HeadBranch,
		}
	}
	if upstream.branchName != mr.HeadBranch {
		return workspacePRObservation{}, nil
	}

	lookup := o.lookupRemoteTrackingSHA(
		ctx, ws.WorktreePath, upstream.remoteName, upstream.branchName,
		trackingCache,
	)
	if lookup.err != nil {
		return workspacePRObservation{}, lookup.err
	}
	if !lookup.ok || lookup.sha == "" {
		slog.Debug("workspace pushed-head observer missing tracking ref", "workspace_id", ws.ID, "remote", upstream.remoteName, "branch", upstream.branchName)
		return workspacePRObservation{}, nil
	}

	provider := repoProviderKind(repo)
	host := repoProviderHost(repo)
	observedAt := o.now().UTC()
	key := remoteHeadKey{
		WorkspaceID:  ws.ID,
		RepoID:       repo.ID,
		Provider:     provider,
		PlatformHost: host,
		RepoPath:     repo.RepoPath,
		ItemType:     db.WorkspaceItemTypePullRequest,
		ItemNumber:   mr.Number,
		RemoteName:   upstream.remoteName,
		BranchName:   upstream.branchName,
		TrackingRef:  lookup.ref,
	}
	update := PushedHeadUpdate{
		WorkspaceID:  ws.ID,
		RepoID:       repo.ID,
		Provider:     provider,
		PlatformHost: host,
		RepoPath:     repo.RepoPath,
		Owner:        repo.Owner,
		Name:         repo.Name,
		Number:       mr.Number,
		NewSHA:       lookup.sha,
		RemoteName:   upstream.remoteName,
		BranchName:   upstream.branchName,
		TrackingRef:  lookup.ref,
		ObservedAt:   observedAt,
	}

	o.mu.Lock()
	defer o.mu.Unlock()
	prior, seen := o.observed[key]
	if !seen {
		o.observed[key] = remoteHeadObservation{SHA: lookup.sha, ObservedAt: observedAt}
		providerSHA := strings.TrimSpace(mr.PlatformHeadSHA)
		if providerSHA == "" || strings.EqualFold(lookup.sha, providerSHA) {
			return workspacePRObservation{}, nil
		}
		update.OldSHA = providerSHA
		return workspacePRObservation{update: update, headChanged: true}, nil
	}
	if strings.EqualFold(prior.SHA, lookup.sha) {
		prior.ObservedAt = observedAt
		o.observed[key] = prior
		providerSHA := strings.TrimSpace(mr.PlatformHeadSHA)
		if providerSHA == "" || strings.EqualFold(providerSHA, lookup.sha) {
			return workspacePRObservation{}, nil
		}
		// A refresh enqueued for this same observed SHA already completed:
		// the provider authoritatively answered with a head that still
		// differs, meaning the local tracking ref is stale (the PR moved
		// somewhere else), not that the provider lags a local push.
		// Re-syncing cannot converge, so stop until the local ref moves;
		// retries stay reserved for refreshes that failed outright.
		if !prior.LastRefreshSucceededAt.IsZero() && !prior.LastRefreshSucceededAt.Before(prior.LastRefreshEnqueuedAt) {
			return workspacePRObservation{}, nil
		}
		if !prior.LastRefreshEnqueuedAt.IsZero() && observedAt.Sub(prior.LastRefreshEnqueuedAt) < pushedHeadRefreshRetryInterval {
			return workspacePRObservation{}, nil
		}
		update.OldSHA = providerSHA
		return workspacePRObservation{update: update, headChanged: true}, nil
	}
	update.OldSHA = prior.SHA
	// The refresh timestamps belong to the previously observed SHA. If they
	// survived a SHA change and the enqueue for the new SHA is dropped (a
	// same-key detail sync already in flight), the old success stamp would
	// satisfy the stop-retrying gate above and permanently suppress the new
	// SHA's refresh.
	prior = remoteHeadObservation{SHA: lookup.sha, ObservedAt: observedAt}
	o.observed[key] = prior
	return workspacePRObservation{update: update, headChanged: true}, nil
}

// lookupRemoteTrackingSHA resolves a remote-tracking ref through the pass's
// per-worktree cache so the heal probe and the observation share one git call.
func (o *PushedHeadObserver) lookupRemoteTrackingSHA(
	ctx context.Context, dir, remote, branch string,
	trackingCache map[string]trackingLookup,
) trackingLookup {
	cacheKey := dir + "\x00" + remote + "\x00" + branch
	lookup, cached := trackingCache[cacheKey]
	if !cached {
		sha, ref, ok, err := o.git.RemoteTrackingSHA(ctx, dir, remote, branch)
		lookup = trackingLookup{sha: strings.TrimSpace(sha), ref: ref, ok: ok, err: err}
		trackingCache[cacheKey] = lookup
	}
	return lookup
}

// reserveMergeRequestHeadRefFetch keeps the fetched merge-request head ref of
// a pull-request workspace without an upstream at the synced provider head.
// Such a workspace (every fork head) reports its ahead/behind counts against
// that ref, yet only a plain fetch of the base remote updates it: fetches with
// explicit refspecs and pushes to the fork leave it in place, so commits
// already on the PR read as unpushed. A mismatch reserves one fetch at a time;
// a failed fetch retries after pushedHeadRefreshRetryInterval, and a fetch
// that succeeded without reaching the provider head retries after
// mergeRequestHeadNonconvergedRetryInterval.
func (o *PushedHeadObserver) reserveMergeRequestHeadRefFetch(
	ctx context.Context, ws *Workspace, mr db.MergeRequest,
) (*HeadRefFetch, error) {
	providerSHA := strings.TrimSpace(mr.PlatformHeadSHA)
	// Forge writes no refs into a checkout it did not create.
	if ws.ItemType != db.WorkspaceItemTypePullRequest || o.headRefs == nil || providerSHA == "" || ws.ExternalWorktree {
		return nil, nil
	}
	ref := platform.MergeRequestHeadRef(workspaceProviderKind(ws), ws.ItemNumber)
	localSHA, ok, err := o.git.ReferenceSHA(ctx, ws.WorktreePath, ref)
	if errors.Is(err, errGitdirUnsupported) {
		// The ref cannot be read here, so a mismatch is unknowable; skip
		// the layout like every other observation does.
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	now := o.now().UTC()
	o.mu.Lock()
	defer o.mu.Unlock()
	if ok && strings.EqualFold(localSHA, providerSHA) {
		delete(o.headRefFetches, ws.ID)
		return nil, nil
	}
	prior := o.headRefFetches[ws.ID]
	retryAfter := pushedHeadRefreshRetryInterval
	if prior.succeeded {
		retryAfter = mergeRequestHeadNonconvergedRetryInterval
	}
	if prior.inFlight || strings.EqualFold(prior.providerSHA, providerSHA) &&
		now.Sub(prior.at) < retryAfter {
		return nil, nil
	}
	o.headRefFetches[ws.ID] = headRefFetchAttempt{providerSHA: providerSHA, at: now, inFlight: true}
	return &HeadRefFetch{WorkspaceID: ws.ID, workspace: *ws, providerSHA: providerSHA}, nil
}

// FetchHeadRef runs a reserved merge-request head ref fetch and reports
// whether the ref was fetched, which changes the workspace's ahead/behind
// counts. A failure is logged and retried by a later pass.
func (o *PushedHeadObserver) FetchHeadRef(ctx context.Context, fetch HeadRefFetch) bool {
	fetchCtx, cancel := context.WithTimeout(ctx, mergeRequestHeadFetchTimeout)
	err := o.headRefs.RefreshWorkspaceMergeRequestHeadRef(fetchCtx, &fetch.workspace)
	cancel()
	failureKey := "head-ref:" + fetch.WorkspaceID
	o.mu.Lock()
	if attempt := o.headRefFetches[fetch.WorkspaceID]; strings.EqualFold(attempt.providerSHA, fetch.providerSHA) {
		// Failures retry an interval after they finish, not after they began.
		attempt.at = o.now().UTC()
		attempt.inFlight = false
		attempt.succeeded = err == nil
		o.headRefFetches[fetch.WorkspaceID] = attempt
	}
	o.mu.Unlock()
	if err != nil {
		o.recordFailure(failureKey, fmt.Errorf("refresh merge request head ref: %w", err))
		return false
	}
	o.clearFailure(failureKey)
	return true
}

// configureMissingUpstream restores tracking configuration for a workspace
// branch that should follow the open PR's head branch but has no upstream —
// the state every synthetic fallback branch was created in before upstreams
// were configured at worktree add. Without an upstream, every derived surface
// (sidebar ahead/behind counts, push, pull, unpushed-commit flags) silently
// reports nothing.
//
// The rewiring demands positive evidence before touching config. A nil
// workspace MRHeadRepo is not proof of a same-repo head: it is also nil when
// head-repo metadata was unavailable at creation, and issue workspaces never
// set it even when their associated PR is fork-backed. The merge-request row
// must place the head branch in the base repository, the checked-out branch
// must be the PR head branch or kenn-forge's synthetic PR branch (an unrelated
// user branch must not be rewired), and the remote-tracking ref must already
// exist — mirroring worktree creation — so the branch never ends up tracking
// a ref that resolves to nothing.
func (o *PushedHeadObserver) configureMissingUpstream(
	ctx context.Context, ws *Workspace, mr db.MergeRequest, branch string,
	trackingCache map[string]trackingLookup,
) (bool, error) {
	head := strings.TrimSpace(mr.HeadBranch)
	if head == "" || ws.ExternalWorktree {
		return false, nil
	}
	if strings.TrimSpace(mr.HeadRepoCloneURL) == "" || platform.HeadRepo(
		ws.Platform, ws.PlatformHost, ws.RepoOwner, ws.RepoName, mr.HeadRepoCloneURL,
	) != nil {
		return false, nil
	}
	synthetic := ws.ItemType == db.WorkspaceItemTypePullRequest &&
		isSyntheticPRWorktreeBranch(ws.ItemNumber, branch)
	if branch != head && !synthetic {
		return false, nil
	}
	lookup := o.lookupRemoteTrackingSHA(
		ctx, ws.WorktreePath, "origin", head, trackingCache,
	)
	if lookup.err != nil {
		return false, lookup.err
	}
	if !lookup.ok || lookup.sha == "" {
		return false, nil
	}
	if err := o.git.SetBranchUpstream(
		ctx, ws.WorktreePath, branch, "origin", "refs/heads/"+head,
	); err != nil {
		return false, fmt.Errorf("configure branch upstream: %w", err)
	}
	slog.Info("configured missing workspace branch upstream",
		"workspace_id", ws.ID, "branch", branch, "head_branch", head)
	return true, nil
}

func (o *PushedHeadObserver) recordFailure(workspaceID string, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.failures[workspaceID]++
	if o.failures[workspaceID] > 1 {
		slog.Warn("workspace pushed-head observer git inspection failed", "workspace_id", workspaceID, "err", err)
		return
	}
	slog.Debug("workspace pushed-head observer git inspection failed", "workspace_id", workspaceID, "err", err)
}

func (o *PushedHeadObserver) clearFailure(workspaceID string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.failures, workspaceID)
}

func workspaceProvider(ws *Workspace) string {
	provider := strings.TrimSpace(ws.Platform)
	if provider == "" {
		return string(platform.KindGitHub)
	}
	return provider
}

func workspaceProviderKind(ws *Workspace) platform.Kind {
	return platform.Kind(workspaceProvider(ws))
}

func repoProviderKind(repo db.Repo) platform.Kind {
	if strings.TrimSpace(repo.Platform) == "" {
		return platform.KindGitHub
	}
	return platform.Kind(repo.Platform)
}

func repoProviderHost(repo db.Repo) string {
	if strings.TrimSpace(repo.PlatformHost) != "" {
		return repo.PlatformHost
	}
	if host, ok := platform.DefaultHost(repoProviderKind(repo)); ok {
		return host
	}
	return platform.DefaultGitHubHost
}
