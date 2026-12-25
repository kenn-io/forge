package archive

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"go.kenn.io/forge/internal/archive/report"
	"go.kenn.io/forge/internal/archive/snapshot"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/platform"
	"golang.org/x/sync/errgroup"
)

type ConfiguredRepositorySource interface {
	ConfiguredRepositories(context.Context) ([]platform.RepoRef, error)
}

// ItemSyncer is the existing live item-ingestion path used by archive
// hydration. Archive owns discovery, scheduling, and progress; it must not
// grow a second provider read/normalize/persist pipeline.
type ItemSyncer interface {
	ArchiveItemSyncCost(platform.Kind, db.ArchiveItemType) int
	SyncArchiveItem(
		context.Context, platform.RepoRef, db.ArchiveItemType, int,
	) (ItemSyncResult, error)
}

// ItemSyncFinalizer applies provider-specific persistence that must observe a
// successful archive lifecycle commit. Most item sources need no finalizer.
type ItemSyncFinalizer interface {
	FinalizeArchiveItemSync(
		context.Context, int64, db.ArchiveItemType, int,
	)
}

// ItemSyncResult carries provider work accounting and any canonical evidence
// that archive progress must revalidate atomically after domain persistence.
type ItemSyncResult struct {
	ProviderAttempted    bool
	MergeRequestEvidence *db.ArchiveMergeRequestEvidence
}

type AdmissionResult struct {
	Allowed         bool
	RetryAt         *time.Time
	Context         context.Context
	FeatureDeferred *FeatureDeferral
	Complete        AdmissionComplete
	Detail          string
}

type AdmissionComplete func(cause error, providerAttempted bool) *FeatureDeferral

type FeatureDeferral struct {
	RetryAt time.Time
	Detail  string
}

type inventoryProbeContextKey struct{}

// withInventoryProbe marks enumeration reads that must verify current provider
// state instead of consuming a cached repository-feature cooldown. Hydration
// deliberately does not carry this marker.
func withInventoryProbe(ctx context.Context) context.Context {
	return context.WithValue(ctx, inventoryProbeContextKey{}, true)
}

// InventoryProbeRequested reports whether archive enumeration needs a live
// feature probe. Admission implementations use this to bypass cached feature
// cooldowns without weakening hydration suppression.
func InventoryProbeRequested(ctx context.Context) bool {
	requested, _ := ctx.Value(inventoryProbeContextKey{}).(bool)
	return requested
}

type Admission interface {
	Admit(context.Context, platform.RepoRef, db.ArchiveItemType, int) (AdmissionResult, error)
}

// pauseReporter is implemented by admissions that hold a repository back with
// an in-memory pause, which the stored archive state never records.
type pauseReporter interface {
	ArchivePausedUntil(platform.RepoRef) time.Time
}

// pausedProgress overlays ref's in-memory pause on progress derived from state.
func (s *Service) pausedProgress(
	ref platform.RepoRef, state db.ArchiveRepoState, progress db.ArchiveRepoProgress,
) db.ArchiveRepoProgress {
	if pauses, ok := s.admission.(pauseReporter); ok {
		if until := pauses.ArchivePausedUntil(ref); !until.IsZero() {
			return db.ArchiveProgressDuringPause(state, progress, until.UTC(), s.now())
		}
	}
	return progress
}

type RetryDecision struct {
	Code    db.ArchiveErrorCode
	RetryAt *time.Time
}

type RetryClassifier interface {
	Classify(error, int, time.Time) RetryDecision
}

type Clock interface{ Now() time.Time }

type Service struct {
	db                  *db.DB
	registry            *platform.Registry
	admission           Admission
	configured          ConfiguredRepositorySource
	items               ItemSyncer
	retries             RetryClassifier
	clock               Clock
	scheduler           *Scheduler
	maintenanceInterval time.Duration
	wake                func()

	reposMu sync.Mutex
	repos   *resolvedRepositoryCache

	// snapshotSlots bounds concurrent snapshot exports. Each export holds a
	// read connection for its whole transaction, and the read pool is
	// shared with interactive reads, so unbounded exports could take every
	// connection and stall short reads behind them.
	snapshotSlots chan struct{}

	// Optional test overrides; non-positive values use package defaults.
	maxDetailedRecords int
	maxSnapshotRecords int
	maxSnapshotBytes   int
}

// SetSnapshotLimitsForTesting overrides the snapshot record and byte caps on
// this Service instance. Non-positive values keep the default caps.
func (s *Service) SetSnapshotLimitsForTesting(maxRecords, maxBytes int) {
	s.maxSnapshotRecords = maxRecords
	s.maxSnapshotBytes = maxBytes
}

func (s *Service) detailedRecordLimit() int {
	if s.maxDetailedRecords > 0 {
		return s.maxDetailedRecords
	}
	return report.MaxDetailedRecords
}

func (s *Service) snapshotRecordLimit() int {
	if s.maxSnapshotRecords > 0 {
		return s.maxSnapshotRecords
	}
	return snapshot.MaxRecords
}

func (s *Service) snapshotByteLimit() int {
	if s.maxSnapshotBytes > 0 {
		return s.maxSnapshotBytes
	}
	return snapshot.MaxBytes
}

// maxConcurrentSnapshots leaves most of the read pool free for interactive
// reads while snapshot exports queue behind one another.
const maxConcurrentSnapshots = 1

// resolvedRepositoryCache remembers the worker's resolved configured
// repositories so an idle pass performs no repository resolution queries.
// Repository rows keep their ID for their whole life, so the cache is valid
// while the configured refs match what it was built from. It is only kept
// when every ref resolved, so a failed ref is retried on the next pass.
type resolvedRepositoryCache struct {
	refKeys  []string
	resolved []resolvedRepository
}

type Status struct {
	Repo     platform.RepoRef
	RepoID   int64
	State    db.ArchiveRepoState
	Progress db.ArchiveRepoProgress
}

func NewService(
	database *db.DB,
	registry *platform.Registry,
	admission Admission,
	configured ConfiguredRepositorySource,
	retries RetryClassifier,
	clock Clock,
) (*Service, error) {
	if database == nil || registry == nil {
		return nil, errors.New("create archive service: database and registry are required")
	}
	if clock == nil {
		clock = wallClock{}
	}
	if retries == nil {
		retries = defaultRetryClassifier{}
	}
	service := &Service{
		db: database, registry: registry,
		admission: admission, configured: configured, retries: retries, clock: clock,
		scheduler:           NewScheduler(),
		maintenanceInterval: 5 * time.Minute,
		snapshotSlots:       make(chan struct{}, maxConcurrentSnapshots),
	}
	if items, ok := configured.(ItemSyncer); ok {
		service.items = items
	} else if items, ok := admission.(ItemSyncer); ok {
		service.items = items
	}
	return service, nil
}

func (s *Service) SetMaintenanceInterval(interval time.Duration) {
	if interval > 0 {
		s.maintenanceInterval = interval
	}
}

func (s *Service) SetWake(wake func()) { s.wake = wake }

// workerRepositories returns the configured repositories the worker should
// schedule, resolving them only when the configured repositories or their
// provider IDs changed since the cached resolution or an earlier pass left a
// ref unresolved.
func (s *Service) workerRepositories(ctx context.Context) ([]resolvedRepository, error) {
	if s.configured == nil {
		return nil, errors.New("run eligible archives: configured repository source is required")
	}
	refs, err := s.configured.ConfiguredRepositories(ctx)
	if err != nil {
		return nil, fmt.Errorf("list configured archive repositories: %w", err)
	}
	// The key carries each ref's provider repository key, so a different
	// repository taking over a configured route invalidates the cache. A ref
	// without a key is resolved every pass rather than trusted by route.
	refKeys := make([]string, 0, len(refs))
	cacheable := true
	for _, ref := range refs {
		refKeys = append(refKeys, archiveRepoIdentityKey(ref)+"\x00"+ref.Key.String())
		cacheable = cacheable && !ref.Key.IsZero()
	}
	s.reposMu.Lock()
	cached := s.repos
	s.reposMu.Unlock()
	if cached != nil && slices.Equal(cached.refKeys, refKeys) {
		return cached.resolved, nil
	}
	// The pass stays read-only when nothing is eligible. Resolution failures
	// are repository-scoped: a configured entry that seeding skipped must not
	// block archive work for every healthy repository.
	resolved, err := s.resolveRepositoriesTolerant(ctx, refs, true)
	if err != nil {
		return nil, err
	}
	if cacheable && len(resolved) == len(refs) {
		s.reposMu.Lock()
		s.repos = &resolvedRepositoryCache{refKeys: refKeys, resolved: resolved}
		s.reposMu.Unlock()
	}
	return resolved, nil
}

// seedReads bounds the provider reads in flight while repositories are seeded.
const seedReads = 8

// EnsureConfigured seeds archive state for the configured repositories and
// returns the refs that seeded successfully. Failures scoped to a single
// repository are logged and skipped so one bad configured entry cannot block
// the rest (or crash-loop the daemon at startup); only batch reconciliation
// errors (a broken store) are returned.
func (s *Service) EnsureConfigured(ctx context.Context, refs []platform.RepoRef) ([]platform.RepoRef, error) {
	seen := make(map[string]struct{}, len(refs))
	refs = slices.DeleteFunc(slices.Clone(refs), func(ref platform.RepoRef) bool {
		key := archiveRepoIdentityKey(ref)
		_, duplicate := seen[key]
		seen[key] = struct{}{}
		return duplicate
	})
	// A repository new to the catalog needs a provider read, and the first sync
	// waits for all of them, so overlap the reads.
	repoIDs := make([]int64, len(refs))
	seedErrs := make([]error, len(refs))
	var seeds errgroup.Group
	seeds.SetLimit(seedReads)
	for i, ref := range refs {
		seeds.Go(func() error {
			repoIDs[i], seedErrs[i] = s.seedArchiveRepository(ctx, ref)
			return nil
		})
	}
	_ = seeds.Wait()

	seededRefs := make([]platform.RepoRef, 0, len(refs))
	resolved := make([]resolvedRepository, 0, len(refs))
	protectedIDs := make([]int64, 0, len(refs))
	unresolvable := make([]string, 0)
	for i, ref := range refs {
		repoID, err := repoIDs[i], seedErrs[i]
		if err == nil {
			var repo *resolvedRepository
			repo, err = s.resolveRepository(ctx, ref, false)
			if err == nil {
				seededRefs = append(seededRefs, ref)
				resolved = append(resolved, *repo)
				protectedIDs = append(protectedIDs, repo.ID)
				continue
			}
		}
		slog.Warn("skip archive seeding",
			"platform", ref.Platform, "host", ref.Host,
			"owner", ref.Owner, "name", ref.Name, "err", err)
		if repoID != 0 {
			// The row is known, so it stays protected from removal pausing
			// even though this pass could not finish seeding it.
			protectedIDs = append(protectedIDs, repoID)
		} else {
			unresolvable = append(unresolvable, ref.Owner+"/"+ref.Name)
		}
	}
	sort.Slice(resolved, func(i, j int) bool {
		return archiveRepoIdentityKey(resolved[i].Ref) < archiveRepoIdentityKey(resolved[j].Ref)
	})
	ids := resolvedRepoIDs(resolved)
	if len(unresolvable) > 0 {
		// An unresolvable ref could correspond to any existing row, so
		// pausing with an incomplete protection list could pause the wrong
		// repository's archive. Defer removal pausing until a clean pass.
		slog.Warn("archive removal reconciliation deferred",
			"unresolvable_repos", unresolvable)
		if err := s.db.EnsureDiscoveryArchives(ctx, ids, s.now()); err != nil {
			return seededRefs, err
		}
	} else if err := s.db.ReconcileDiscoveryArchives(ctx, protectedIDs, s.now()); err != nil {
		return seededRefs, err
	}
	for _, repo := range resolved {
		if err := s.db.ReconcileArchiveCoverage(
			ctx, repo.ID, archiveCoverage(repo.Capabilities), s.now(),
		); err != nil {
			return seededRefs, err
		}
	}
	return seededRefs, s.db.RequeueArchiveLifecycleDetails(ctx, ids, s.now())
}

// seedArchiveRepository reconciles one configured ref into the repository
// catalog. It returns the repository row id when one is known — including on
// failure, so callers can keep a known row protected from removal pausing.
func (s *Service) seedArchiveRepository(ctx context.Context, ref platform.RepoRef) (int64, error) {
	if err := validateArchiveRepoRef(ref); err != nil {
		return 0, err
	}
	if _, err := s.registry.Provider(ref.Platform, ref.Host); err != nil {
		return 0, err
	}
	identity := platformdb.DBRepoIdentity(ref)
	if !identity.Key.IsZero() {
		stored, err := s.db.GetRepositoryByProviderID(ctx, identity.ProviderIdentity())
		if err != nil {
			return 0, fmt.Errorf("resolve stored archive repository %s: %w", archiveRepoIdentityKey(ref), err)
		}
		if stored != nil {
			return stored.Repository.ID, nil
		}
	} else {
		stored, err := s.db.ResolveActiveRepositoryRoute(ctx, identity)
		if err != nil {
			return 0, fmt.Errorf("resolve stored archive repository %s: %w", archiveRepoIdentityKey(ref), err)
		}
		if stored != nil {
			return stored.Repository.ID, nil
		}
	}
	// Unknown to the catalog: the provider decides the repository (by ID
	// when the configuration pins one) and its current route.
	reader, err := s.registry.RepositoryReader(ref.Platform, ref.Host)
	if err != nil {
		return 0, fmt.Errorf("resolve archive repository %s: %w", archiveRepoIdentityKey(ref), err)
	}
	resolved, err := reader.GetRepository(ctx, ref)
	if err != nil {
		return 0, fmt.Errorf("resolve archive repository %s: %w", archiveRepoIdentityKey(ref), err)
	}
	if !identity.Key.IsZero() && resolved.Ref.Key != identity.Key {
		return 0, fmt.Errorf("resolve archive repository %s: %w", archiveRepoIdentityKey(ref), db.ErrRepositoryIdentityChanged)
	}
	entry, err := s.db.ObserveRepository(ctx, platformdb.DBRepositoryIdentity(resolved))
	if err != nil {
		return 0, fmt.Errorf("seed archive repository %s: %w", archiveRepoIdentityKey(ref), err)
	}
	return entry.Repository.ID, nil
}

// RetryAuthentication makes credential-blocked repositories eligible after a
// config reload without resetting their durable archive progress.
func (s *Service) RetryAuthentication(ctx context.Context, refs []platform.RepoRef) error {
	resolved, err := s.resolveRepositories(ctx, refs, false)
	if err != nil {
		return err
	}
	return s.db.RetryArchiveAuthentication(ctx, resolvedRepoIDs(resolved), s.now())
}

func (s *Service) Start(ctx context.Context, refs []platform.RepoRef) ([]Status, error) {
	resolved, err := s.resolveRepositories(ctx, refs, true)
	if err != nil {
		return nil, err
	}
	for _, repo := range resolved {
		if !repo.Capabilities.HasHistoricalInventory() {
			return nil, platform.UnsupportedCapability(
				repo.Ref.Platform, repo.Ref.Host, "historical_inventory",
			)
		}
	}
	if err := s.db.StartFullArchives(ctx, resolvedRepoIDs(resolved), s.now()); err != nil {
		return nil, err
	}
	for _, repo := range resolved {
		if err := s.db.ReconcileArchiveCoverage(ctx, repo.ID, archiveCoverage(repo.Capabilities), s.now()); err != nil {
			return nil, err
		}
	}
	if len(resolved) > 0 && s.wake != nil {
		s.wake()
	}
	return s.statusResolved(ctx, resolved)
}

func (s *Service) StartAll(ctx context.Context) ([]Status, error) {
	refs, err := s.configuredRepositories(ctx)
	if err != nil {
		return nil, err
	}
	return s.Start(ctx, refs)
}

func (s *Service) Pause(ctx context.Context, refs []platform.RepoRef) ([]Status, error) {
	resolved, err := s.resolveRepositories(ctx, refs, false)
	if err != nil {
		return nil, err
	}
	if err := s.db.PauseArchives(ctx, resolvedRepoIDs(resolved), s.now()); err != nil {
		return nil, err
	}
	return s.statusResolved(ctx, resolved)
}

func (s *Service) PauseAll(ctx context.Context) ([]Status, error) {
	refs, err := s.configuredRepositories(ctx)
	if err != nil {
		return nil, err
	}
	return s.Pause(ctx, refs)
}

func (s *Service) Status(ctx context.Context, refs []platform.RepoRef) ([]Status, error) {
	if len(refs) == 0 {
		return s.statusAll(ctx)
	}
	resolved, err := s.resolveRepositories(ctx, refs, false)
	if err != nil {
		return nil, err
	}
	return s.statusResolved(ctx, resolved)
}

func (s *Service) configuredRepositories(ctx context.Context) ([]platform.RepoRef, error) {
	if s.configured == nil {
		return nil, errors.New("archive configured repository source is required")
	}
	refs, err := s.configured.ConfiguredRepositories(ctx)
	if err != nil {
		return nil, fmt.Errorf("list configured archive repositories: %w", err)
	}
	return refs, nil
}

func (s *Service) statusAll(ctx context.Context) ([]Status, error) {
	states, err := s.db.ListArchiveRepoStates(ctx, nil)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(states))
	for i := range states {
		ids[i] = states[i].RepoID
	}
	progress, err := s.db.GetArchiveProgress(ctx, db.ArchiveProgressOpts{RepoIDs: ids, Now: s.now()})
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]db.ArchiveRepoProgress, len(progress))
	for _, item := range progress {
		byID[item.RepoID] = item
	}
	statuses := make([]Status, 0, len(states))
	for _, state := range states {
		repo, err := s.db.GetRepoByID(ctx, state.RepoID)
		if err != nil {
			return nil, err
		}
		if repo == nil {
			continue
		}
		ref := platform.RepoRef{
			Platform: platform.Kind(repo.Platform), Host: repo.PlatformHost,
			Owner: repo.Owner, Name: repo.Name, RepoPath: repo.RepoPath,
			Key: repo.Key, WebURL: repo.WebURL,
			CloneURL: repo.CloneURL, DefaultBranch: repo.DefaultBranch,
		}
		statuses = append(statuses, Status{
			Repo: ref, RepoID: state.RepoID, State: state,
			Progress: s.pausedProgress(ref, state, byID[state.RepoID]),
		})
	}
	sort.Slice(statuses, func(i, j int) bool {
		return archiveRepoIdentityKey(statuses[i].Repo) < archiveRepoIdentityKey(statuses[j].Repo)
	})
	return statuses, nil
}

func (s *Service) statusResolved(ctx context.Context, repos []resolvedRepository) ([]Status, error) {
	progress, err := s.db.GetArchiveProgress(ctx, db.ArchiveProgressOpts{RepoIDs: resolvedRepoIDs(repos), Now: s.now()})
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]db.ArchiveRepoProgress, len(progress))
	for _, item := range progress {
		byID[item.RepoID] = item
	}
	states, err := s.db.ListArchiveRepoStates(ctx, resolvedRepoIDs(repos))
	if err != nil {
		return nil, err
	}
	stateByID := make(map[int64]db.ArchiveRepoState, len(states))
	for _, state := range states {
		stateByID[state.RepoID] = state
	}
	statuses := make([]Status, 0, len(repos))
	for _, repo := range repos {
		item, ok := byID[repo.ID]
		if !ok {
			return nil, &db.ArchiveRepoStateNotFoundError{RepoIDs: []int64{repo.ID}}
		}
		statuses = append(statuses, Status{
			Repo: repo.Ref, RepoID: repo.ID, State: stateByID[repo.ID],
			Progress: s.pausedProgress(repo.Ref, stateByID[repo.ID], item),
		})
	}
	return statuses, nil
}

type resolvedRepository struct {
	ID            int64
	Ref           platform.RepoRef
	Issues        platform.IssuePageReader
	MergeRequests platform.MergeRequestPageReader
	Capabilities  platform.ArchiveCapabilities
}

func (s *Service) resolveRepositories(ctx context.Context, refs []platform.RepoRef, requireArchive bool) ([]resolvedRepository, error) {
	if len(refs) == 0 {
		return []resolvedRepository{}, nil
	}
	resolved := make([]resolvedRepository, 0, len(refs))
	seen := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		key := archiveRepoIdentityKey(ref)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		repo, err := s.resolveRepository(ctx, ref, requireArchive)
		if err != nil {
			return nil, err
		}
		resolved = append(resolved, *repo)
	}
	sort.Slice(resolved, func(i, j int) bool {
		return archiveRepoIdentityKey(resolved[i].Ref) < archiveRepoIdentityKey(resolved[j].Ref)
	})
	return resolved, nil
}

// resolveRepositoriesTolerant resolves each reference independently and drops
// the ones that fail, so a configured entry whose seeding was skipped cannot
// starve archive work for every healthy repository. Failures are logged at
// debug level: the worker re-resolves after every configuration or
// reconciliation change and EnsureConfigured already warns once per
// reconciliation for the same repositories.
func (s *Service) resolveRepositoriesTolerant(ctx context.Context, refs []platform.RepoRef, requireArchive bool) ([]resolvedRepository, error) {
	resolved := make([]resolvedRepository, 0, len(refs))
	seen := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		key := archiveRepoIdentityKey(ref)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		repo, err := s.resolveRepository(ctx, ref, requireArchive)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// Only provider-classified failures (invalid ref, provider not
			// configured, missing capability) are repository-scoped. Anything
			// else — a broken store above all — is infrastructure and must
			// surface instead of emptying the pass into a silent success.
			if _, ok := errors.AsType[*platform.Error](err); !ok {
				return nil, err
			}
			slog.Debug("skip unresolvable archive repository",
				"platform", ref.Platform, "host", ref.Host,
				"owner", ref.Owner, "name", ref.Name, "error", err)
			continue
		}
		resolved = append(resolved, *repo)
	}
	sort.Slice(resolved, func(i, j int) bool {
		return archiveRepoIdentityKey(resolved[i].Ref) < archiveRepoIdentityKey(resolved[j].Ref)
	})
	return resolved, nil
}

func (s *Service) resolveRepository(ctx context.Context, ref platform.RepoRef, requireArchive bool) (*resolvedRepository, error) {
	if err := validateArchiveRepoRef(ref); err != nil {
		return nil, err
	}
	provider, err := s.registry.Provider(ref.Platform, ref.Host)
	if err != nil {
		return nil, err
	}
	issues, err := s.registry.IssuePageReader(ref.Platform, ref.Host)
	if err != nil && requireArchive {
		return nil, err
	}
	mergeRequests, err := s.registry.MergeRequestPageReader(ref.Platform, ref.Host)
	if err != nil && requireArchive {
		return nil, err
	}
	repo, err := s.db.GetRepoByIdentity(ctx, platformdb.DBRepoIdentity(ref))
	if err != nil {
		return nil, fmt.Errorf("resolve archive repository %s: %w", archiveRepoIdentityKey(ref), err)
	}
	if repo == nil {
		return nil, &platform.Error{
			Code: platform.ErrCodeInvalidRepoRef, Provider: ref.Platform,
			PlatformHost: ref.Host, Field: "repository",
			Err: fmt.Errorf("repository %s/%s is not configured", ref.Owner, ref.Name),
		}
	}
	return &resolvedRepository{
		ID: repo.ID, Ref: ref, Issues: issues, MergeRequests: mergeRequests,
		Capabilities: provider.Capabilities().Archive,
	}, nil
}

func validateArchiveRepoRef(ref platform.RepoRef) error {
	if ref.Platform == "" || strings.TrimSpace(ref.Host) == "" || strings.TrimSpace(ref.Owner) == "" || strings.TrimSpace(ref.Name) == "" {
		return platform.ProviderContract(ref.Platform, ref.Host, "archive_repository_identity", errors.New("provider, host, owner, and repository are required"))
	}
	return nil
}

func archiveRepoIdentityKey(ref platform.RepoRef) string {
	return strings.Join([]string{string(ref.Platform), ref.Host, ref.Owner, ref.Name}, "\x00")
}

func resolvedRepoIDs(repos []resolvedRepository) []int64 {
	ids := make([]int64, 0, len(repos))
	for _, repo := range repos {
		ids = append(ids, repo.ID)
	}
	return ids
}

func archiveCoverage(caps platform.ArchiveCapabilities) db.ArchiveCoverageSet {
	return db.ArchiveCoverageSet{
		Issues:         coverageValue(caps.HistoricalIssues),
		MergeRequests:  coverageValue(caps.HistoricalMergeRequests),
		Comments:       coverageValue(caps.OrdinaryComments),
		Reviews:        coverageValue(caps.SubmittedReviews),
		InlineComments: coverageValue(caps.InlineReviewComments),
	}
}

func coverageValue(supported bool) db.ArchiveCoverage {
	if supported {
		return db.ArchiveCoverageSupported
	}
	return db.ArchiveCoverageUnsupported
}

func (s *Service) now() time.Time { return s.clock.Now().UTC() }

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now().UTC() }

// pageScopedProviderFailure reports provider errors that indict only the
// current scan or dataset rather than the repository: page-contract
// violations from the validating wrapper (echoed cursor, malformed page,
// wrong-parent item, malformed lookup outcome) and page-limit exhaustion.
// Repository-wide contract failures — wrong repository identity, capability
// misdeclaration, authentication — stay repository-scoped.
func pageScopedProviderFailure(err error) bool {
	if errors.Is(err, platform.ErrPageLimit) {
		return true
	}
	platformErr, ok := errors.AsType[*platform.Error](err)
	if !ok {
		return false
	}
	if platformErr.Code != platform.ErrCodeProviderContract {
		return false
	}
	switch platformErr.Field {
	case "archive_page", "archive_page_cursor",
		"item_number", "event_number", "thread_number",
		"archive_lookup_outcome", "archive_lookup_destination", "lookup_destination":
		return true
	default:
		return false
	}
}

// scanBlockCode names the durable block reason for a page-scoped failure.
// Page-limit exhaustion is the deliberately ambiguous page_bound; everything
// else detected on the page itself is an invalid-cursor style contract break.
func scanBlockCode(err error) string {
	if errors.Is(err, platform.ErrPageLimit) {
		return "page_bound"
	}
	return "invalid_cursor"
}

type defaultRetryClassifier struct{}

func (defaultRetryClassifier) Classify(err error, attempt int, now time.Time) RetryDecision {
	return defaultArchiveRetryDecision(err, attempt, now)
}

func defaultArchiveRetryDecision(err error, attempt int, now time.Time) RetryDecision {
	switch {
	case errors.Is(err, platform.ErrBackgroundPaused):
		return RetryDecision{Code: db.ArchiveErrorCodeBudgetExhausted}
	case errors.Is(err, platform.ErrArchiveAttemptBudget), errors.Is(err, platform.ErrSyncBudgetExhausted):
		// Local capacity refusals are scheduling deferrals. Check before
		// provider contract errors, which may wrap the transport refusal.
		retryAt := now.Add(time.Minute)
		return RetryDecision{Code: db.ArchiveErrorCodeBudgetExhausted, RetryAt: &retryAt}
	case errors.Is(err, platform.ErrMissingToken), errors.Is(err, platform.ErrPermissionDenied):
		return RetryDecision{Code: db.ArchiveErrorCodeAuthentication}
	case errors.Is(err, platform.ErrUnsupportedCapability), errors.Is(err, platform.ErrProviderContract),
		errors.Is(err, platform.ErrPageLimit),
		errors.Is(err, platform.ErrInvalidRepoRef), errors.Is(err, platform.ErrInvalidArgument):
		return RetryDecision{Code: db.ArchiveErrorCodeRepoBlocked}
	case errors.Is(err, platform.ErrRateLimited):
		if platformErr, ok := errors.AsType[*platform.Error](err); ok && platformErr.ResetAt != nil {
			reset := platformErr.ResetAt.UTC()
			return RetryDecision{Code: db.ArchiveErrorCodeBudgetExhausted, RetryAt: &reset}
		}
	}
	delay := time.Minute << min(attempt, 6)
	retryAt := now.Add(delay)
	return RetryDecision{Code: db.ArchiveErrorCodeTransient, RetryAt: &retryAt}
}
