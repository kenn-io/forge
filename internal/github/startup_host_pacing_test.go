package github

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitea"
)

func TestOnStartupHostReadyPreservesRestartSyncPacing(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	database := openTestDB(t)

	recentRef := RepoRef{
		Platform:     platform.KindGitea,
		PlatformHost: "gitea.example.test",
		Owner:        "team",
		Name:         "recent",
		Key:          platform.RepositoryIDKey(101),
	}
	neverSyncedRef := RepoRef{
		Platform:     platform.KindGitea,
		PlatformHost: "gitea.example.test",
		Owner:        "team",
		Name:         "fresh",
		Key:          platform.RepositoryIDKey(102),
	}
	recentID, err := reposeed.Seed(ctx, database, verifiedDBRepoIdentity(platformRepoRef(recentRef)))
	require.NoError(err)
	// Mark recentRef as synced 1 minute ago (well inside the 10-minute interval).
	recentTime := time.Now().UTC().Add(-time.Minute)
	require.NoError(database.UpdateRepoSyncCompleted(ctx, recentID, recentTime, ""))

	var recentCalls, freshCalls atomic.Int32
	giteaServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/team/recent") || strings.Contains(r.URL.Path, "/repositories/101"):
			recentCalls.Add(1)
			_, _ = io.WriteString(w, `{"id":101,"name":"recent","full_name":"team/recent","owner":{"login":"team"},"default_branch":"main"}`)
		case strings.Contains(r.URL.Path, "/team/fresh") || strings.Contains(r.URL.Path, "/repositories/102"):
			freshCalls.Add(1)
			if strings.HasSuffix(r.URL.Path, "/team/fresh") || strings.HasSuffix(r.URL.Path, "/repositories/102") {
				_, _ = io.WriteString(w, `{"id":102,"name":"fresh","full_name":"team/fresh","owner":{"login":"team"},"default_branch":"main"}`)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	}))
	t.Cleanup(giteaServer.Close)

	registry, err := platform.NewRegistry()
	require.NoError(err)
	syncer := NewSyncerWithRegistry(registry, database, nil, []RepoRef{recentRef}, 10*time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)

	// While gitea.example.test is still starting up, a full sync pass must skip
	// its repositories without recording a run error or LastSyncError.
	syncer.SetProviderHostOutage(platform.KindGitea, "gitea.example.test", ProviderHostOutage{
		Reason:   "starting up",
		Starting: true,
	})
	syncer.RunOnce(ctx)
	assert.Empty(syncer.Status().LastError, "starting host skip must not record a run sync error")
	assert.Empty(syncer.repoSyncProblems(), "starting host skip must not record an in-memory repo sync problem")
	stored, err := database.GetRepoByIdentity(ctx, verifiedDBRepoIdentity(platformRepoRef(recentRef)))
	require.NoError(err)
	require.NotNil(stored)
	assert.Empty(stored.LastSyncError, "starting host must not write LastSyncError during an earlier host's pass")

	// Register gitea.example.test late via AddProviderHost and invoke
	// OnStartupHostReady. Because recentRef synced 1 minute ago inside a 10m
	// cadence, restart pacing must skip an immediate forced re-sync.
	rt := NewRateTracker(database, "gitea", "gitea.example.test", "rest")
	provider, err := gitea.NewClient(
		"gitea.example.test",
		testTokenSource("synthetic-token"),
		gitea.WithBaseURL(giteaServer.URL, true),
		gitea.WithTransport(giteaServer.Client().Transport),
		gitea.WithRateTracker(rt),
	)
	require.NoError(err)
	require.NoError(syncer.AddProviderHost(platform.KindGitea, "gitea.example.test", ProviderHostWiring{
		Providers:    []platform.Provider{provider},
		RateTrackers: map[string]*RateTracker{"gitea:gitea.example.test": rt},
	}))

	syncer.OnStartupHostReady(ctx, platform.KindGitea, "gitea.example.test")
	syncer.wg.Wait() // the pass runs as a tracked background run
	assert.Zero(recentCalls.Load(), "late-starting host must preserve restart sync pacing for recently synced repos")

	// Adding a never-synced repository on that host must still sync on
	// OnStartupHostReady via startup retry without forcing recentRef.
	syncer.SetStartupRepos([]RepoRef{recentRef, neverSyncedRef})
	syncer.OnStartupHostReady(ctx, platform.KindGitea, "gitea.example.test")
	syncer.wg.Wait() // the pass runs as a tracked background run
	assert.Positive(freshCalls.Load(), "never-synced repo on late-starting host must sync immediately")
	assert.Zero(recentCalls.Load(), "recently synced repo on the same host remains cadence-paced")
}

func TestOnStartupHostReadyQueuesFollowUpDuringActiveSync(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	database := openTestDB(t)

	hostARef := RepoRef{
		Platform:     platform.KindGitea,
		PlatformHost: "gitea-a.example.test",
		Owner:        "team",
		Name:         "alpha",
		Key:          platform.RepositoryIDKey(201),
	}
	hostABlockedRef := RepoRef{
		Platform:     platform.KindGitea,
		PlatformHost: "gitea-a.example.test",
		Owner:        "team",
		Name:         "beta",
		Key:          platform.RepositoryIDKey(204),
	}
	hostBRecentRef := RepoRef{
		Platform:     platform.KindGitea,
		PlatformHost: "gitea-b.example.test",
		Owner:        "team",
		Name:         "recent",
		Key:          platform.RepositoryIDKey(202),
	}
	hostBFreshRef := RepoRef{
		Platform:     platform.KindGitea,
		PlatformHost: "gitea-b.example.test",
		Owner:        "team",
		Name:         "fresh",
		Key:          platform.RepositoryIDKey(203),
	}
	recentID, err := reposeed.Seed(ctx, database, verifiedDBRepoIdentity(platformRepoRef(hostBRecentRef)))
	require.NoError(err)
	require.NoError(database.UpdateRepoSyncCompleted(ctx, recentID, time.Now().UTC().Add(-time.Minute), ""))

	hostASyncStarted := make(chan struct{})
	releaseHostASync := make(chan struct{})
	var hostAStartedOnce atomic.Bool
	hostAServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hostAStartedOnce.CompareAndSwap(false, true) {
			close(hostASyncStarted)
		}
		select {
		case <-releaseHostASync:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/team/alpha") || strings.HasSuffix(r.URL.Path, "/repositories/201") {
			_, _ = io.WriteString(w, `{"id":201,"name":"alpha","full_name":"team/alpha","owner":{"login":"team"},"default_branch":"main"}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/team/beta") || strings.HasSuffix(r.URL.Path, "/repositories/204") {
			_, _ = io.WriteString(w, `{"id":204,"name":"beta","full_name":"team/beta","owner":{"login":"team"},"default_branch":"main"}`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(func() {
		select {
		case <-releaseHostASync:
		default:
			close(releaseHostASync)
		}
		hostAServer.Close()
	})

	var hostBRecentCalls, hostBFreshCalls atomic.Int32
	hostBServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/team/recent") || strings.Contains(r.URL.Path, "/repositories/202"):
			hostBRecentCalls.Add(1)
			_, _ = io.WriteString(w, `{"id":202,"name":"recent","full_name":"team/recent","owner":{"login":"team"},"default_branch":"main"}`)
		case strings.Contains(r.URL.Path, "/team/fresh") || strings.Contains(r.URL.Path, "/repositories/203"):
			hostBFreshCalls.Add(1)
			if strings.HasSuffix(r.URL.Path, "/team/fresh") || strings.HasSuffix(r.URL.Path, "/repositories/203") {
				_, _ = io.WriteString(w, `{"id":203,"name":"fresh","full_name":"team/fresh","owner":{"login":"team"},"default_branch":"main"}`)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	}))
	t.Cleanup(hostBServer.Close)

	rtA := NewRateTracker(database, "gitea", "gitea-a.example.test", "rest")
	providerA, err := gitea.NewClient(
		"gitea-a.example.test",
		testTokenSource("synthetic-token-a"),
		gitea.WithBaseURL(hostAServer.URL, true),
		gitea.WithTransport(hostAServer.Client().Transport),
		gitea.WithRateTracker(rtA),
	)
	require.NoError(err)
	registry, err := platform.NewRegistry(providerA)
	require.NoError(err)

	syncer := NewSyncerWithRegistry(
		registry, database, nil,
		[]RepoRef{hostARef, hostABlockedRef, hostBRecentRef, hostBFreshRef},
		10*time.Minute,
		map[string]*RateTracker{"gitea:gitea-a.example.test": rtA},
		nil,
	)
	// Parallelism 1 holds the dispatch loop on hostABlockedRef while worker 1
	// is blocked on hostARef, so host B becomes ready BEFORE dispatch reaches
	// hostBRecentRef.
	syncer.SetParallelism(1)
	t.Cleanup(syncer.Stop)
	syncer.SetProviderHostOutage(platform.KindGitea, "gitea-b.example.test", ProviderHostOutage{
		Reason:   "starting up",
		Starting: true,
	})

	// Start a full sync pass on host A and hold it open while host B finishes
	// starting up and calls OnStartupHostReady concurrently.
	passDone := make(chan struct{})
	go func() {
		defer close(passDone)
		syncer.RunOnce(ctx)
	}()
	select {
	case <-hostASyncStarted:
	case <-time.After(5 * time.Second):
		require.FailNow("host A sync pass did not start")
	}

	rtB := NewRateTracker(database, "gitea", "gitea-b.example.test", "rest")
	providerB, err := gitea.NewClient(
		"gitea-b.example.test",
		testTokenSource("synthetic-token-b"),
		gitea.WithBaseURL(hostBServer.URL, true),
		gitea.WithTransport(hostBServer.Client().Transport),
		gitea.WithRateTracker(rtB),
	)
	require.NoError(err)
	require.NoError(syncer.AddProviderHost(platform.KindGitea, "gitea-b.example.test", ProviderHostWiring{
		Providers:    []platform.Provider{providerB},
		RateTrackers: map[string]*RateTracker{"gitea:gitea-b.example.test": rtB},
	}))
	syncer.OnStartupHostReady(ctx, platform.KindGitea, "gitea-b.example.test")

	// Release host A's pass; the queued follow-up pass must sync host B's
	// never-synced repository without waiting a full 10-minute interval and
	// without forcing host B's recently synced repository.
	close(releaseHostASync)
	select {
	case <-passDone:
	case <-time.After(5 * time.Second):
		require.FailNow("host A sync pass did not finish")
	}
	require.Eventually(func() bool {
		return hostBFreshCalls.Load() > 0 && !syncer.Status().Running
	}, 5*time.Second, 20*time.Millisecond, "queued follow-up pass must sync late-starting host's never-synced repo")
	assert.Zero(hostBRecentCalls.Load(), "recently synced repo on late-starting host remains cadence-paced")
}

func TestAddProviderHostKeepsStartingGateUntilOnStartupHostReady(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		outage ProviderHostOutage
	}{
		{name: "first attempt", outage: ProviderHostOutage{Reason: "starting up", Starting: true}},
		{
			// A transient first failure replaces the Starting gate with a
			// retry outage; the retry that succeeds must not unblock sync
			// before the host's saved pacing is staged.
			name: "retry after failed first attempt",
			outage: ProviderHostOutage{
				Reason: "provider unreachable", RetryAt: time.Now().UTC().Add(time.Minute),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testAddProviderHostKeepsStartingGate(t, tc.outage)
		})
	}
}

func testAddProviderHostKeepsStartingGate(t *testing.T, outage ProviderHostOutage) {
	t.Helper()
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()

	database := openTestDB(t)
	recentRef := RepoRef{
		Platform:     platform.KindGitea,
		PlatformHost: "gitea.example.test",
		Owner:        "acme",
		Name:         "recent",
		Key:          platform.RepositoryIDKey(501),
	}
	recentID, err := reposeed.Seed(ctx, database, verifiedDBRepoIdentity(platformRepoRef(recentRef)))
	require.NoError(err)
	recentNow := time.Now().UTC().Add(-1 * time.Minute)
	require.NoError(database.UpdateRepoSyncCompleted(ctx, recentID, recentNow, ""))

	var syncCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		syncCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(server.Close)

	registry, err := platform.NewRegistry()
	require.NoError(err)
	syncer := NewSyncerWithRegistry(registry, database, nil, []RepoRef{recentRef}, 10*time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	syncer.SetProviderHostOutage(platform.KindGitea, "gitea.example.test", outage)

	rt := NewRateTracker(database, "gitea", "gitea.example.test", "rest")
	provider, err := gitea.NewClient(
		"gitea.example.test",
		testTokenSource("synthetic-token"),
		gitea.WithBaseURL(server.URL, true),
		gitea.WithTransport(server.Client().Transport),
		gitea.WithRateTracker(rt),
	)
	require.NoError(err)

	// AddProviderHost registers the client for discovery but keeps the Starting
	// gate active so an overlapping sync pass cannot treat the recently synced
	// repository as due before OnStartupHostReady stages its completion time.
	require.NoError(syncer.AddProviderHost(platform.KindGitea, "gitea.example.test", ProviderHostWiring{
		Providers:    []platform.Provider{provider},
		RateTrackers: map[string]*RateTracker{"gitea:gitea.example.test": rt},
	}))
	assert.True(syncer.IsProviderHostStarting(platform.KindGitea, "gitea.example.test"))

	syncer.RunOnce(ctx)
	assert.Zero(syncCalls.Load(), "overlapping sync pass must skip host until OnStartupHostReady stages pacing")

	syncer.OnStartupHostReady(ctx, platform.KindGitea, "gitea.example.test")
	syncer.wg.Wait() // the pass runs as a tracked background run
	assert.False(syncer.IsProviderHostStarting(platform.KindGitea, "gitea.example.test"))

	syncer.RunOnce(ctx)
	assert.Zero(syncCalls.Load(), "recently synced repo stays cadence-paced after OnStartupHostReady")
}

// Config reloads call OnStartupHostReady while holding the reload lock, so the
// pass it starts must not run on the caller's goroutine, and Stop must cancel
// and join it like any other run.
func TestOnStartupHostReadyHandsPassToTrackedRun(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	ctx := t.Context()

	database := openTestDB(t)
	ref := RepoRef{
		Platform:     platform.KindGitea,
		PlatformHost: "gitea.example.test",
		Owner:        "acme",
		Name:         "fresh",
		Key:          platform.RepositoryIDKey(601),
	}
	_, err := reposeed.Seed(ctx, database, verifiedDBRepoIdentity(platformRepoRef(ref)))
	require.NoError(err)

	entered := make(chan struct{})
	var enteredOnce atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if enteredOnce.CompareAndSwap(false, true) {
			close(entered)
		}
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)

	registry, err := platform.NewRegistry()
	require.NoError(err)
	syncer := NewSyncerWithRegistry(registry, database, nil, []RepoRef{ref}, 10*time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	syncer.SetProviderHostOutage(platform.KindGitea, "gitea.example.test", ProviderHostOutage{
		Reason:   "starting up",
		Starting: true,
	})
	rt := NewRateTracker(database, "gitea", "gitea.example.test", "rest")
	provider, err := gitea.NewClient(
		"gitea.example.test",
		testTokenSource("synthetic-token"),
		gitea.WithBaseURL(server.URL, true),
		gitea.WithTransport(server.Client().Transport),
		gitea.WithRateTracker(rt),
	)
	require.NoError(err)
	require.NoError(syncer.AddProviderHost(platform.KindGitea, "gitea.example.test", ProviderHostWiring{
		Providers:    []platform.Provider{provider},
		RateTrackers: map[string]*RateTracker{"gitea:gitea.example.test": rt},
	}))

	// The never-synced repository is due, so a pass starts and blocks in the
	// upstream request. OnStartupHostReady must return while that pass is
	// still in flight; an inline pass only returns once it has finished.
	syncer.OnStartupHostReady(ctx, platform.KindGitea, "gitea.example.test")
	require.True(syncer.running.Load(), "startup-ready pass must still be running when OnStartupHostReady returns")
	<-entered
	require.False(syncer.IsProviderHostStarting(platform.KindGitea, "gitea.example.test"))

	// Stop cancels the run's context, which ends the blocked request, and
	// waits for the pass to unwind.
	syncer.Stop()
}

// Hosts register in the background after SetArchiveService runs at startup.
// A provider rate window reset on such a host must still reset its budget and
// wake archive work that backed off waiting for quota.
func TestLateProviderHostWindowResetWakesArchive(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	database := openTestDB(t)

	registry, err := platform.NewRegistry()
	require.NoError(err)
	syncer := NewSyncerWithRegistry(registry, database, nil, nil, 10*time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	syncer.SetArchiveService(&signalingArchiveRunner{})

	rt := NewRateTracker(database, "gitea", "gitea.example.test", "rest")
	budget := NewSyncBudget(100)
	require.NoError(syncer.AddProviderHost(platform.KindGitea, "gitea.example.test", ProviderHostWiring{
		RateTrackers: map[string]*RateTracker{"gitea:gitea.example.test": rt},
		Budgets:      map[string]*SyncBudget{"gitea:gitea.example.test": budget},
	}))
	budget.Spend(40)

	rt.UpdateFromRate(Rate{Remaining: 4990, Limit: 5000, Reset: time.Now().Add(time.Hour)})
	rt.SetResetAtForTesting(time.Now().Add(-time.Second))
	rt.UpdateFromRate(Rate{Remaining: 5000, Limit: 5000, Reset: time.Now().Add(2 * time.Hour)})

	assert.Zero(budget.Spent(), "window reset must reset the late host's budget")
	select {
	case <-syncer.archiveWake:
	default:
		assert.Fail("window reset on a late-registered host must wake archive work")
	}
}

// An archived repository on a host that is registered but still starting must
// not be refreshed by an overlapping pass, and its bucket's cadence must wait
// for OnStartupHostReady to stage the saved completion time.
func TestOverlappingPassSkipsArchivedReposOnStartingHost(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()

	database := openTestDB(t)
	archivedRef := RepoRef{
		Platform:     platform.KindGitea,
		PlatformHost: "gitea.example.test",
		Owner:        "acme",
		Name:         "old",
		Key:          platform.RepositoryIDKey(701),
		Archived:     true,
	}
	_, err := reposeed.Seed(ctx, database, verifiedDBRepoIdentity(platformRepoRef(archivedRef)))
	require.NoError(err)

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)

	registry, err := platform.NewRegistry()
	require.NoError(err)
	syncer := NewSyncerWithRegistry(registry, database, nil, []RepoRef{archivedRef}, 10*time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	syncer.SetProviderHostOutage(platform.KindGitea, "gitea.example.test", ProviderHostOutage{
		Reason:   "starting up",
		Starting: true,
	})
	rt := NewRateTracker(database, "gitea", "gitea.example.test", "rest")
	provider, err := gitea.NewClient(
		"gitea.example.test",
		testTokenSource("synthetic-token"),
		gitea.WithBaseURL(server.URL, true),
		gitea.WithTransport(server.Client().Transport),
		gitea.WithRateTracker(rt),
	)
	require.NoError(err)
	require.NoError(syncer.AddProviderHost(platform.KindGitea, "gitea.example.test", ProviderHostWiring{
		Providers:    []platform.Provider{provider},
		RateTrackers: map[string]*RateTracker{"gitea:gitea.example.test": rt},
	}))

	syncer.RunOnce(ctx)

	assert.Zero(calls.Load(), "archived repository on a starting host must not be refreshed")
	syncer.runMu.Lock()
	_, advanced := syncer.nextSyncAfter["gitea:gitea.example.test"]
	syncer.runMu.Unlock()
	assert.False(advanced, "starting host's archived-only bucket must keep its cadence for OnStartupHostReady")
}
