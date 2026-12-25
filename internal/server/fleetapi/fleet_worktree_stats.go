package fleetapi

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"time"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/fleet"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/internal/workspace/worktreediff"
	"go.kenn.io/forge/internal/workspace/worktreegit"
)

// fleetWorktreeStatsInterval is how often the sampler re-measures every
// worktree's git stats. It is longer than the discovery interval because the
// work is heavier (a diff plus an ahead/behind probe per worktree) and the
// numbers drift more slowly than the structural worktree set. A worktree whose
// git-directory fingerprint has not moved since its last sample costs only the
// stat calls behind that fingerprint.
const fleetWorktreeStatsInterval = 30 * time.Second

// fleetWorktreeStatsFingerprintMaxAge bounds how long a matching fingerprint
// may keep a worktree from being re-measured. The fingerprint only sees the
// git directory, so unstaged edits, untracked files, and a rewrite that lands
// within the filesystem's timestamp resolution are invisible to it; this cap
// turns that blind spot into bounded staleness.
const fleetWorktreeStatsFingerprintMaxAge = 10 * time.Minute

// fleetWorktreeStatsSampler keeps live git stats fresh for every worktree the
// fleet snapshot reports. On a fixed interval it measures each worktree's
// whole-branch diff size and upstream ahead/behind, writing them to the store
// so the snapshot read path (buildLocalRaw) stays free of per-worktree git I/O.
// It is the only writer of forge_worktree_stats.
type fleetWorktreeStatsSampler struct {
	db       *db.DB
	interval time.Duration
	// onChanged, when set, is invoked once after a sampling pass (background,
	// fleet-wide, or single-worktree) observes changed git stats. It is a
	// payload-free signal — a refetch hint — not a stats carrier. May be nil.
	onChanged         func()
	workspaceSnapshot func(context.Context) (workspaceapi.FleetSnapshot, error)
	gate              *fleetMonitorGate

	// now is the sampler's clock; nil means time.Now.
	now func() time.Time

	// fingerprints remembers, per normalized worktree path, the sampling key
	// observed by the last sample that reached the store: the git-directory
	// fingerprint plus the default branch the diff was measured against. A
	// background pass whose key still matches and is younger than the max age
	// skips the git probes and the upsert; the entry is dropped when the path
	// leaves the target set.
	fingerprintsMu sync.Mutex
	fingerprints   map[string]worktreeStatsSampleKey
}

// worktreeStatsSampleKey is one remembered sampling key and when it was
// recorded.
type worktreeStatsSampleKey struct {
	key string
	at  time.Time
}

func (s *fleetWorktreeStatsSampler) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func newFleetWorktreeStatsSampler(
	database *db.DB,
	workspaceSnapshot func(context.Context) (workspaceapi.FleetSnapshot, error),
	onChanged func(),
	hasSubscribers func() bool,
) *fleetWorktreeStatsSampler {
	return &fleetWorktreeStatsSampler{
		db:                database,
		interval:          fleetWorktreeStatsInterval,
		onChanged:         onChanged,
		workspaceSnapshot: workspaceSnapshot,
		gate:              newFleetMonitorGate("worktree stats", hasSubscribers),
		fingerprints:      map[string]worktreeStatsSampleKey{},
	}
}

// run drives sampling passes until ctx is cancelled. The first pass runs as
// soon as a client is subscribed so a freshly started daemon reports stats
// without waiting a full interval.
func (s *fleetWorktreeStatsSampler) run(ctx context.Context) {
	if s == nil || s.db == nil {
		return
	}
	runFleetMonitorLoop(ctx, s.interval, s.gate, s.runOnce)
}

// worktreeStatsTarget is one worktree to sample: its normalized path and the
// default branch its whole-branch diff is measured against.
type worktreeStatsTarget struct {
	path          string
	defaultBranch string
}

// runOnce samples every worktree whose sampling key changed and prunes stats
// for paths that have left the snapshot's worktree set.
func (s *fleetWorktreeStatsSampler) runOnce(ctx context.Context) {
	s.runPass(ctx, false)
}

// runOnceForced samples every worktree unconditionally. It backs the
// fleet-wide refresh route, whose callers expect working-tree edits the
// fingerprint cannot see to be measured.
func (s *fleetWorktreeStatsSampler) runOnceForced(ctx context.Context) {
	s.runPass(ctx, true)
}

func (s *fleetWorktreeStatsSampler) runPass(ctx context.Context, force bool) {
	if s == nil || s.db == nil {
		return
	}
	targets, err := s.collectTargets(ctx)
	if err != nil {
		slog.Warn("fleet worktree stats: collect targets failed", "err", err)
		return
	}
	anyChanged, keep := s.sampleTargets(ctx, targets, force)
	if err := s.db.PruneWorktreeStats(ctx, keep); err != nil {
		slog.Warn("fleet worktree stats: prune failed", "err", err)
	}
	s.pruneFingerprints(keep)
	if anyChanged {
		s.fireChanged()
	}
}

// sampleTargets measures and upserts each target's git stats, reporting whether
// any sample's counts changed and the set of paths to keep (for pruning).
// Unless force is set, a target whose sampling key matches its last stored
// sample and is younger than the max age is skipped outright. A target whose
// path is gone or whose probe fails leaves its prior sample in place and does
// not count as a change.
func (s *fleetWorktreeStatsSampler) sampleTargets(
	ctx context.Context, targets []worktreeStatsTarget, force bool,
) (anyChanged bool, keep []string) {
	now := s.clock()
	keep = make([]string, 0, len(targets))
	for _, target := range targets {
		keep = append(keep, target.path)
		key, keyErr := worktreeStatsSamplingKey(target)
		if !force && keyErr == nil && s.fingerprintMatches(target.path, key, now) {
			continue
		}
		changed, ok := s.sampleAndStore(ctx, target.path, target.defaultBranch, now)
		if !ok {
			continue
		}
		if keyErr == nil {
			s.rememberFingerprint(target.path, key, now)
		}
		anyChanged = anyChanged || changed
	}
	return anyChanged, keep
}

// worktreeStatsSamplingKey is the change key for one target: its
// git-directory fingerprint joined with the default branch its diff is
// measured against, so a discovery pass that changes the project's default
// branch invalidates the sample even though no git file moved.
func worktreeStatsSamplingKey(target worktreeStatsTarget) (string, error) {
	fingerprint, err := worktreeStatsFingerprint(target.path)
	if err != nil {
		return "", err
	}
	return fingerprint + "\x00" + target.defaultBranch, nil
}

// sampleAndStore measures one worktree and upserts the result. ok is false
// when the sample could not be taken or stored, in which case any prior row
// stays untouched.
func (s *fleetWorktreeStatsSampler) sampleAndStore(
	ctx context.Context, path, defaultBranch string, now time.Time,
) (changed, ok bool) {
	s.forgetFingerprint(path)
	stats, ok := sampleWorktreeGitStats(ctx, path, defaultBranch)
	if !ok {
		return false, false
	}
	changed, err := s.db.UpsertWorktreeStats(ctx, path, stats, now)
	if err != nil {
		slog.Warn("fleet worktree stats: upsert failed", "path", path, "err", err)
		return false, false
	}
	return changed, true
}

func (s *fleetWorktreeStatsSampler) fingerprintMatches(path, key string, now time.Time) bool {
	s.fingerprintsMu.Lock()
	defer s.fingerprintsMu.Unlock()
	previous, seen := s.fingerprints[path]
	return seen && previous.key == key &&
		now.Sub(previous.at) < fleetWorktreeStatsFingerprintMaxAge
}

func (s *fleetWorktreeStatsSampler) rememberFingerprint(path, key string, now time.Time) {
	s.fingerprintsMu.Lock()
	defer s.fingerprintsMu.Unlock()
	if s.fingerprints == nil {
		s.fingerprints = map[string]worktreeStatsSampleKey{}
	}
	s.fingerprints[path] = worktreeStatsSampleKey{key: key, at: now}
}

func (s *fleetWorktreeStatsSampler) forgetFingerprint(path string) {
	s.fingerprintsMu.Lock()
	defer s.fingerprintsMu.Unlock()
	delete(s.fingerprints, path)
}

func (s *fleetWorktreeStatsSampler) pruneFingerprints(keep []string) {
	s.fingerprintsMu.Lock()
	defer s.fingerprintsMu.Unlock()
	live := make(map[string]struct{}, len(keep))
	for _, path := range keep {
		live[path] = struct{}{}
	}
	for path := range s.fingerprints {
		if _, ok := live[path]; !ok {
			delete(s.fingerprints, path)
		}
	}
}

// fireChanged invokes the onChanged refetch hint if one is registered. It is the
// single point through which background, fleet-wide, and single-worktree passes
// signal observed stat changes, so they share identical firing semantics.
func (s *fleetWorktreeStatsSampler) fireChanged() {
	if s.onChanged != nil {
		s.onChanged()
	}
}

// collectTargets enumerates the same worktrees buildLocalRaw reports — each
// registered project's primary and linked worktrees, plus active-workspace
// worktrees — deduped by normalized path. A registered worktree wins over a
// workspace overlay at the same path, so its project default branch sets the
// diff base. Stale projects and worktrees are skipped.
func (s *fleetWorktreeStatsSampler) collectTargets(
	ctx context.Context,
) ([]worktreeStatsTarget, error) {
	projects, err := s.db.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var targets []worktreeStatsTarget
	add := func(rawPath, defaultBranch string) {
		path := normPath(rawPath)
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		targets = append(targets, worktreeStatsTarget{
			path:          path,
			defaultBranch: defaultBranch,
		})
	}

	for i := range projects {
		project := projects[i]
		if project.IsStale {
			continue
		}
		add(project.LocalPath, project.DefaultBranch)
		worktrees, err := s.db.ListProjectWorktrees(ctx, project.ID)
		if err != nil {
			return nil, err
		}
		for _, worktree := range worktrees {
			if worktree.IsStale {
				continue
			}
			add(worktree.Path, project.DefaultBranch)
		}
	}

	var workspaceSnapshot workspaceapi.FleetSnapshot
	if s.workspaceSnapshot != nil {
		workspaceSnapshot, err = s.workspaceSnapshot(ctx)
		if err != nil {
			return nil, err
		}
	}
	for i := range workspaceSnapshot.Workspaces {
		sum := workspaceSnapshot.Workspaces[i]
		if seen[normPath(sum.WorktreePath)] {
			continue
		}
		add(sum.WorktreePath, s.workspaceDefaultBranch(ctx, sum))
	}
	return targets, nil
}

// workspaceDefaultBranch resolves the diff base for an orphan-workspace worktree
// (one with no registered project) from the synced repo row, or "" when the repo
// is unknown — matching the snapshot's synthesized-project default branch.
func (s *fleetWorktreeStatsSampler) workspaceDefaultBranch(
	ctx context.Context, sum fleet.RawWorkspace,
) string {
	repo, err := s.db.GetRepoByIdentity(ctx, db.RepoIdentity{
		Platform:     sum.Repository.Provider,
		PlatformHost: sum.Repository.PlatformHost,
		Key:          sum.Repository.Key,
		Owner:        sum.Repository.Owner,
		Name:         sum.Repository.Name,
	})
	if err != nil || repo == nil {
		return ""
	}
	return repo.DefaultBranch
}

// sampleWorktreeGitStats measures one worktree's whole-branch diff size and
// upstream ahead/behind. The boolean is false when the path is gone or the diff
// probe failed unexpectedly, so the caller leaves any prior sample in place; a
// branch with no upstream is a normal zero-sync sample, not a failure.
func sampleWorktreeGitStats(
	ctx context.Context, path, defaultBranch string,
) (db.WorktreeGitStats, bool) {
	if _, err := os.Stat(path); err != nil {
		return db.WorktreeGitStats{}, false
	}
	added, removed, ok, err := worktreediff.Totals(ctx, path, defaultBranch)
	if err != nil {
		slog.Warn("fleet worktree stats: diff totals failed", "path", path, "err", err)
		return db.WorktreeGitStats{}, false
	}
	if !ok {
		// No diff base resolved (bare or empty repository): a zero sample
		// would misreport a failed probe as a measured clean diff.
		return db.WorktreeGitStats{}, false
	}
	// A divergence probe that errors must not publish a clean in-sync zero;
	// ok=false with no error is the documented no-upstream case, which is a
	// genuine zero-sync sample.
	divergence, _, err := worktreegit.UpstreamDivergence(ctx, path)
	if err != nil {
		slog.Warn("fleet worktree stats: divergence failed", "path", path, "err", err)
		return db.WorktreeGitStats{}, false
	}
	return db.WorktreeGitStats{
		DiffAdded:   added,
		DiffRemoved: removed,
		SyncAhead:   divergence.Ahead,
		SyncBehind:  divergence.Behind,
	}, true
}

// refreshWorktreeStats re-measures a single worktree's git stats and upserts
// them immediately, bypassing the interval wait and the change fingerprint. It
// lets a lifecycle mutation (or an on-demand refresh) make the fleet snapshot's
// diff/sync fields coherent for the affected worktree without a full sampler
// pass, including working-tree edits the fingerprint cannot see; the
// background sampler remains the eventual-consistency fallback. It mirrors
// runOnce's per-target work — a path that is gone or whose diff probe fails
// leaves any prior sample in place — and normalizes the path so the upserted
// row matches the snapshot overlay's lookup key.
func (s *fleetWorktreeStatsSampler) refreshWorktreeStats(
	ctx context.Context, path, defaultBranch string,
) error {
	if s == nil || s.db == nil {
		return nil
	}
	path = normPath(path)
	if path == "" {
		return nil
	}
	now := s.clock()
	key, keyErr := worktreeStatsSamplingKey(worktreeStatsTarget{
		path: path, defaultBranch: defaultBranch,
	})
	s.forgetFingerprint(path)
	stats, ok := sampleWorktreeGitStats(ctx, path, defaultBranch)
	if !ok {
		return nil
	}
	changed, err := s.db.UpsertWorktreeStats(ctx, path, stats, now)
	if err != nil {
		return err
	}
	if keyErr == nil {
		s.rememberFingerprint(path, key, now)
	}
	if changed {
		s.fireChanged()
	}
	return nil
}
