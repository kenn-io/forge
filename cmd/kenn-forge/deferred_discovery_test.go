package main

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitealike"
)

// atomicDiscoveryReader counts reads without a data race, so a duplicate
// discovery owner shows up as an extra count instead of a race report. It can
// throttle or fail the first repository list.
type atomicDiscoveryReader struct {
	mainTestRepositoryReader
	tracker       *ghclient.RateTracker
	listed        []platform.Repository
	firstListErr  error
	secondListErr error
	lists         atomic.Int32
}

var _ platform.RepositoryReader = (*atomicDiscoveryReader)(nil)

func newAtomicDiscoveryReader(kind platform.Kind, host string) *atomicDiscoveryReader {
	reader := &atomicDiscoveryReader{}
	reader.kind = kind
	reader.host = host
	return reader
}

func (r *atomicDiscoveryReader) GetRepository(ctx context.Context, ref platform.RepoRef) (platform.Repository, error) {
	repo, err := r.mainTestRepositoryReader.GetRepository(ctx, ref)
	repo.Ref.Key = platform.RepositoryIDKey(int64(len(ref.Host)*100 + len(ref.Name)))
	repo.Ref.RepoPath = ref.Owner + "/" + ref.Name
	return repo, err
}

func (r *atomicDiscoveryReader) ListRepositories(ctx context.Context, owner string, opts platform.RepositoryListOptions) ([]platform.Repository, error) {
	count := r.lists.Add(1)
	first := count == 1
	if first && r.firstListErr != nil {
		if httpErr, ok := errors.AsType[*gitealike.HTTPError](r.firstListErr); ok && httpErr.StatusCode == http.StatusTooManyRequests {
			r.tracker.UpdateFromRate(platform.Rate{ThrottleUntil: httpErr.RetryAt})
		}
		return nil, r.firstListErr
	}
	if count == 2 && r.secondListErr != nil {
		return nil, r.secondListErr
	}
	if r.listed != nil {
		return r.listed, nil
	}
	return r.mainTestRepositoryReader.ListRepositories(ctx, owner, opts)
}

type deferredDiscoveryTestState struct {
	database *db.DB
	tracker  *ghclient.RateTracker
	syncer   *ghclient.Syncer
	srv      *server.Server
	loops    *backgroundLoopHandle
}

func newDeferredDiscoveryTestState(
	t *testing.T,
	paused *atomicDiscoveryReader,
	cfg *config.Config,
	extraReaders ...*atomicDiscoveryReader,
) deferredDiscoveryTestState {
	t.Helper()
	database := dbtest.Open(t)
	tracker := ghclient.NewPlatformRateTracker(database, string(paused.Platform()), paused.Host(), "host", "rest")
	paused.tracker = tracker
	key := ghclient.RateBucketKey(string(paused.Platform()), paused.Host(), "host")
	providers := make([]platform.Provider, 0, 1+len(extraReaders))
	providers = append(providers, paused)
	for _, reader := range extraReaders {
		providers = append(providers, reader)
	}
	syncer := ghclient.NewSyncerWithRegistry(
		mustProviderRegistry(t, nil, providers...), database, nil, nil, time.Hour,
		map[string]*ghclient.RateTracker{key: tracker}, nil,
	)
	t.Cleanup(syncer.Stop)
	srv := server.New(database, syncer, nil, "/", cfg, server.ServerOptions{})
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	loops := newBackgroundLoopHandle(t.Context())
	t.Cleanup(func() { require.NoError(t, loops.Stop(context.WithoutCancel(t.Context()))) })
	return deferredDiscoveryTestState{
		database: database, tracker: tracker, syncer: syncer, srv: srv, loops: loops,
	}
}

func TestRetryDeferredProviderDiscoveryWaitsForExtendedDeadline(t *testing.T) {
	t.Run("cancellation", testRetryDeferredProviderDiscoveryHonorsCancellation)
	assert := assert.New(t)
	require := require.New(t)
	paused := newAtomicDiscoveryReader(platform.KindForgejo, "paused.example")
	paused.listed = []platform.Repository{
		{Ref: platform.RepoRef{Platform: platform.KindForgejo, Host: "paused.example", Owner: "acme", Name: "one", Key: platform.RepositoryIDKey(1)}},
	}
	cfg := &config.Config{Host: "127.0.0.1", Port: 8091, Repos: []config.Repo{
		{Platform: "forgejo", PlatformHost: "paused.example", Owner: "acme", Name: "*"},
	}}
	state := newDeferredDiscoveryTestState(t, paused, cfg)
	firstDeadline := time.Now().UTC().Add(time.Minute)
	secondDeadline := firstDeadline.Add(time.Minute)
	state.tracker.UpdateFromRate(platform.Rate{ThrottleUntil: firstDeadline})
	var waits []time.Time
	wait := func(_ context.Context, at time.Time) bool {
		waits = append(waits, at)
		if len(waits) == 1 {
			state.tracker.UpdateFromRate(platform.Rate{ThrottleUntil: secondDeadline})
			return true
		}
		return false
	}
	retryDeferredProviderDiscovery(
		t.Context(), providerHostKey("forgejo", "paused.example"),
		state.srv, state.syncer, state.database, state.loops, wait,
	)
	require.Len(waits, 2)
	assert.True(firstDeadline.Equal(waits[0]))
	assert.True(secondDeadline.Equal(waits[1]))
	assert.Zero(paused.lists.Load(), "discovery stays paused while the extended deadline is active")
}

func testRetryDeferredProviderDiscoveryHonorsCancellation(t *testing.T) {
	paused := newAtomicDiscoveryReader(platform.KindForgejo, "paused.example")
	cfg := &config.Config{Host: "127.0.0.1", Port: 8091, Repos: []config.Repo{
		{Platform: "forgejo", PlatformHost: "paused.example", Owner: "acme", Name: "*"},
	}}
	state := newDeferredDiscoveryTestState(t, paused, cfg)
	synctest.Test(t, func(t *testing.T) {
		require := require.New(t)
		state.tracker.UpdateFromRate(platform.Rate{ThrottleUntil: time.Now().Add(time.Hour)})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		waitStarted := make(chan struct{})
		done := make(chan struct{})
		go func() {
			retryDeferredProviderDiscovery(
				ctx, providerHostKey("forgejo", "paused.example"),
				state.srv, state.syncer, state.database, state.loops,
				func(ctx context.Context, at time.Time) bool {
					close(waitStarted)
					return waitUntil(ctx, at)
				},
			)
			close(done)
		}()
		synctest.Wait()
		select {
		case <-waitStarted:
		default:
			require.FailNow("deferred discovery did not enter its deadline wait")
		}

		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			require.FailNow("cancellation did not interrupt the deadline wait")
		}
		require.ErrorIs(ctx.Err(), context.Canceled)
	})
	assert.Zero(t, paused.lists.Load(), "cancellation prevents discovery")
}

func TestDiscoveryRetriesElapsedRateLimit(t *testing.T) {
	for _, kind := range []platform.Kind{platform.KindForgejo, platform.KindGitea} {
		t.Run(string(kind), func(t *testing.T) {
			paused := newAtomicDiscoveryReader(kind, "paused.example")
			paused.firstListErr = &gitealike.HTTPError{StatusCode: http.StatusTooManyRequests, RetryAt: time.Now()}
			paused.listed = []platform.Repository{{Ref: platform.RepoRef{Platform: kind, Host: "paused.example", Owner: "acme", Name: "one", Key: platform.RepositoryIDKey(1)}}}
			cfg := &config.Config{Host: "127.0.0.1", Port: 8091, Repos: []config.Repo{{Platform: string(kind), PlatformHost: "paused.example", Owner: "acme", Name: "*"}}}
			state := newDeferredDiscoveryTestState(t, paused, cfg)
			deferred := &deferredDiscovery{trackers: state.syncer.RateTrackers(), hosts: make(map[string]struct{})}
			resolveProviderRepos(t.Context(), cfg, state.syncer.SyncRegistry(), state.database, nil, deferred)
			key := providerHostKey(string(kind), "paused.example")
			require.Contains(t, deferred.hosts, key)
			state.loops.owned[key] = struct{}{}
			waits := 0
			retryDeferredProviderDiscovery(t.Context(), key, state.srv, state.syncer, state.database, state.loops, func(context.Context, time.Time) bool { waits++; return true })
			assert.EqualValues(t, 2, paused.lists.Load())
			assert.Len(t, state.syncer.TrackedRepos(), 1)
			assert.Equal(t, 1, waits)
		})
	}
}

func TestDiscoveryRetriesTemporaryFailureAfterRateLimit(t *testing.T) {
	paused := newAtomicDiscoveryReader(platform.KindForgejo, "paused.example")
	paused.firstListErr = &gitealike.HTTPError{StatusCode: http.StatusTooManyRequests, RetryAt: time.Now()}
	paused.secondListErr = &gitealike.HTTPError{StatusCode: http.StatusServiceUnavailable}
	paused.listed = []platform.Repository{{Ref: platform.RepoRef{Platform: platform.KindForgejo, Host: "paused.example", Owner: "acme", Name: "one", Key: platform.RepositoryIDKey(1)}}}
	cfg := &config.Config{Host: "127.0.0.1", Port: 8091, Repos: []config.Repo{{Platform: "forgejo", PlatformHost: "paused.example", Owner: "acme", Name: "*"}}}
	state := newDeferredDiscoveryTestState(t, paused, cfg)
	deferred := &deferredDiscovery{trackers: state.syncer.RateTrackers(), hosts: make(map[string]struct{})}
	resolveProviderRepos(t.Context(), cfg, state.syncer.SyncRegistry(), state.database, nil, deferred)
	key := providerHostKey("forgejo", "paused.example")
	require.Contains(t, deferred.hosts, key)
	state.loops.owned[key] = struct{}{}
	waits := 0
	retryDeferredProviderDiscovery(t.Context(), key, state.srv, state.syncer, state.database, state.loops, func(context.Context, time.Time) bool { waits++; return true })
	assert.EqualValues(t, 3, paused.lists.Load())
	assert.Len(t, state.syncer.TrackedRepos(), 1)
	assert.Equal(t, 2, waits)
}

func TestDiscoveryRecoveryStartsAfterRateLimit(t *testing.T) {
	for _, late := range []bool{false, true} {
		name := "startup"
		if late {
			name = "late host"
		}
		t.Run(name, func(t *testing.T) {
			paused := newAtomicDiscoveryReader(platform.KindForgejo, "paused.example")
			paused.listed = []platform.Repository{
				{Ref: platform.RepoRef{Platform: platform.KindForgejo, Host: "paused.example", Owner: "acme", Name: "one", Key: platform.RepositoryIDKey(1)}},
				{Ref: platform.RepoRef{Platform: platform.KindForgejo, Host: "paused.example", Owner: "acme", Name: "two", Key: platform.RepositoryIDKey(2)}},
			}
			healthy := newAtomicDiscoveryReader(platform.KindForgejo, "healthy.example")
			healthy.listed = []platform.Repository{
				{Ref: platform.RepoRef{Platform: platform.KindForgejo, Host: "healthy.example", Owner: "acme", Name: "first", Key: platform.RepositoryIDKey(3)}},
				{Ref: platform.RepoRef{Platform: platform.KindForgejo, Host: "healthy.example", Owner: "acme", Name: "second", Key: platform.RepositoryIDKey(4)}},
			}
			cfg := &config.Config{Host: "127.0.0.1", Port: 8091, Repos: []config.Repo{
				{Platform: "forgejo", PlatformHost: "paused.example", Owner: "acme", Name: "*"},
				{Platform: "forgejo", PlatformHost: "healthy.example", Owner: "acme", Name: "*"},
			}}
			state := newDeferredDiscoveryTestState(t, paused, cfg, healthy)
			if late {
				state.syncer.SetRepos([]ghclient.RepoRef{
					{Platform: platform.KindForgejo, PlatformHost: "healthy.example", Owner: "acme", Name: "first", Key: platform.RepositoryIDKey(3)},
					{Platform: platform.KindForgejo, PlatformHost: "healthy.example", Owner: "acme", Name: "second", Key: platform.RepositoryIDKey(4)},
				})
			}
			paused.firstListErr = &gitealike.HTTPError{StatusCode: http.StatusTooManyRequests, RetryAt: time.Now().Add(time.Second)}
			if late {
				assert.True(t, resolveStartedProviderHost(t.Context(), state.srv, state.syncer, state.database, platform.KindForgejo, "paused.example", state.loops))
			} else {
				require.NoError(t, initializeProviderRepositories(t.Context(), state.srv, state.syncer, state.database, nil, state.loops))
			}
			assert.EqualValues(t, 1, paused.lists.Load())
			require.Eventually(t, func() bool { return len(state.syncer.TrackedRepos()) == 4 }, 5*time.Second, 10*time.Millisecond)
			assert.EqualValues(t, 2, paused.lists.Load())
		})
	}
}
