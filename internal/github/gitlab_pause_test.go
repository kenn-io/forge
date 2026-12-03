package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/archive"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitlab"
)

func TestUserRefreshBypassesBackgroundPause(t *testing.T) {
	d := openTestDB(t)
	tracker := NewRateTracker(d, "paused.example.com", "host", "rest")
	tracker.Pause(time.Now().Add(time.Minute))
	client := &trackingClient{}
	repos := []RepoRef{{Owner: "a", Name: "one", PlatformHost: "paused.example.com"}}
	syncer := NewSyncer(map[string]Client{"paused.example.com": client}, d, nil, repos, time.Minute, map[string]*RateTracker{"paused.example.com": tracker}, nil)
	syncer.RunOnce(WithUserRefresh(t.Context()))
	require.Positive(t, client.listCalls.Load(), "manual sync skipped the repository on the paused host")
}

func TestArchiveAdmissionRespectsGitLabPause(t *testing.T) {
	d := openTestDB(t)
	host := "gitlab.example.com"
	key := RateBucketKey("gitlab", host, "host")
	tracker := NewPlatformRateTracker(d, "gitlab", host, "host", "rest")
	tracker.UpdateFromRate(Rate{Limit: 5000, Remaining: 4999, Reset: time.Now().Add(time.Minute)})
	tracker.Pause(time.Now().Add(time.Minute))
	syncer := NewSyncerWithRegistry(nil, d, nil, nil, time.Hour, map[string]*RateTracker{key: tracker}, map[string]*SyncBudget{key: NewSyncBudget(5000)})
	_, err := syncer.Admit(t.Context(), platform.RepoRef{Platform: platform.KindGitLab, Host: host, Owner: "a", Name: "one"}, db.ArchiveItemTypeIssue, 1)
	require.ErrorIs(t, err, platform.ErrBackgroundPaused)
}

func TestGitLabPauseCoversFullPassAndClearsOnRestart(t *testing.T) {
	const host = "gitlab.example.com"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(server.Close)
	d := openTestDB(t)
	repos := make([]RepoRef, 0, 2)
	for i, name := range []string{"one", "two"} {
		key := platform.RepositoryIDKey(int64(i + 1))
		_, err := reposeed.Seed(t.Context(), d, db.RepoIdentity{Platform: "gitlab", PlatformHost: host, Key: key, Owner: "group", Name: name})
		require.NoError(t, err)
		repos = append(repos, RepoRef{Platform: platform.KindGitLab, PlatformHost: host, Owner: "group", Name: name, RepoPath: "group/" + name, Key: key})
	}
	bucket := RateBucketKey("gitlab", host, "host")
	start := func() (*Syncer, *RateTracker) {
		tracker := NewPlatformRateTracker(d, "gitlab", host, "host", "rest")
		client, err := gitlab.NewClient(
			host, testTokenSource("token"), gitlab.WithBaseURLForTesting(server.URL+"/api/v4"),
			gitlab.WithTransport(WrapGitLabSyncBudgetTransport(http.DefaultTransport, nil, tracker)),
		)
		require.NoError(t, err)
		registry, err := platform.NewRegistry(client)
		require.NoError(t, err)
		syncer := NewSyncerWithRegistry(registry, d, nil, repos, time.Minute, map[string]*RateTracker{bucket: tracker}, nil)
		t.Cleanup(syncer.Stop)
		syncer.SetParallelism(1)
		return syncer, tracker
	}

	syncer, tracker := start()
	syncer.RunOnce(t.Context())
	assert.EqualValues(t, 1, calls.Load(), "one request gets the 429")
	clear(syncer.nextSyncAfter) // leave the pause as the only gate
	var results []RepoSyncResult
	syncer.SetOnSyncCompleted(func(got []RepoSyncResult) { results = got })
	syncer.RunOnce(t.Context())
	assert.EqualValues(t, 1, calls.Load(), "a paused host gets no requests")
	require.Len(t, results, 2)
	for _, result := range results {
		assert.Equal(t, "skipped: rate limit throttled", result.Error)
	}
	tracker.Flush()

	restarted, _ := start()
	restarted.RunOnce(t.Context())
	assert.EqualValues(t, 2, calls.Load(), "a restart clears the pause")
}

func TestPauseAfterLastRepositoryStopsBackgroundDrainsOnly(t *testing.T) {
	for _, refreshed := range []bool{false, true} {
		name := "background"
		if refreshed {
			name = "user refresh"
		}
		t.Run(name, func(t *testing.T) {
			d := openTestDB(t)
			tracker := NewRateTracker(d, "github.com", "host", "rest")
			client := &detailTrackingClient{}
			client.listOpenPRsFn = func(context.Context, string, string) ([]*gh.PullRequest, error) {
				tracker.Pause(time.Now().Add(time.Hour))
				return []*gh.PullRequest{buildOpenPR(1, time.Now())}, nil
			}
			repos := []RepoRef{
				{Owner: "owner", Name: "repo", PlatformHost: "github.com"},
				{Owner: "owner", Name: "other", PlatformHost: "github.com"},
			}
			ctx := t.Context()
			if refreshed {
				ctx = context.WithValue(ctx, userRefreshReposKey{}, repos[:1])
			} else {
				repos = repos[:1] // no later worker notices the pause
			}
			syncer := NewSyncer(map[string]Client{"github.com": client}, d, nil, repos, time.Minute, map[string]*RateTracker{"github.com": tracker}, testBudget(500))
			t.Cleanup(syncer.Stop)
			syncer.SetParallelism(1)
			syncer.RunOnce(ctx)
			assert.Equal(t, refreshed, client.getPRCalls.Load() > 0)
		})
	}
}

func TestWatchedSyncSkipsPausedHost(t *testing.T) {
	for _, paused := range []bool{false, true} {
		tracker := NewRateTracker(openTestDB(t), "github.com", "host", "rest")
		if paused {
			tracker.Pause(time.Now().Add(time.Hour))
		}
		client := &detailTrackingClient{}
		client.singlePR = buildOpenPR(7, time.Now())
		syncer := NewSyncer(
			map[string]Client{"github.com": client}, openTestDB(t), nil,
			[]RepoRef{{Owner: "acme", Name: "app", PlatformHost: "github.com"}},
			time.Hour, map[string]*RateTracker{"github.com": tracker}, nil,
		)
		t.Cleanup(syncer.Stop)
		syncer.SetWatchedMRs([]WatchedMR{{Owner: "acme", Name: "app", Number: 7}})
		syncer.syncWatchedMRs(t.Context())
		assert.Equal(t, !paused, client.getPRCalls.Load() > 0)
	}
}

func TestArchiveReportsGitLabPauseUntilRestart(t *testing.T) {
	const host = "gitlab.example.com"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/issues") {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"id":1,"path":"one","path_with_namespace":"group/one","name":"one"}`))
	}))
	t.Cleanup(server.Close)
	d := openTestDB(t)
	ref := platform.RepoRef{Platform: platform.KindGitLab, Host: host, Owner: "group", Name: "one", RepoPath: "group/one", Key: platform.RepositoryIDKey(1)}
	repoID, err := reposeed.Seed(t.Context(), d, db.RepoIdentity{Platform: "gitlab", PlatformHost: host, Key: ref.Key, Owner: ref.Owner, Name: ref.Name})
	require.NoError(t, err)
	bucket := RateBucketKey("gitlab", host, "host")
	start := func() (*archive.Service, *RateTracker) {
		tracker := NewPlatformRateTracker(d, "gitlab", host, "host", "rest")
		client, err := gitlab.NewClient(
			host, testTokenSource("token"), gitlab.WithBaseURLForTesting(server.URL+"/api/v4"),
			gitlab.WithTransport(WrapGitLabSyncBudgetTransport(http.DefaultTransport, nil, tracker)),
		)
		require.NoError(t, err)
		registry, err := platform.NewRegistry(client)
		require.NoError(t, err)
		// A provider-observed window lets the archive spend the shared budget.
		tracker.UpdateFromRate(Rate{Limit: 5000, Remaining: 4999, Reset: time.Now().Add(time.Minute)})
		syncer := NewSyncerWithRegistry(
			registry, d, nil, []RepoRef{{Platform: ref.Platform, PlatformHost: host, Owner: ref.Owner, Name: ref.Name, RepoPath: ref.RepoPath, Key: ref.Key}},
			time.Hour, map[string]*RateTracker{bucket: tracker}, map[string]*SyncBudget{bucket: NewSyncBudget(5000)},
		)
		t.Cleanup(syncer.Stop)
		service, err := archive.NewService(d, registry, syncer, syncer, nil, nil)
		require.NoError(t, err)
		return service, tracker
	}
	service, tracker := start()
	_, err = service.EnsureConfigured(t.Context(), []platform.RepoRef{ref})
	require.NoError(t, err)
	_, err = service.Start(t.Context(), []platform.RepoRef{ref})
	require.NoError(t, err)

	calls.Store(0)
	for range 2 { // the 429, then an admission refusal
		require.NoError(t, service.RunEligible(t.Context()))
		until := tracker.PausedUntil()
		require.False(t, until.IsZero())
		for _, refs := range [][]platform.RepoRef{nil, {ref}} {
			statuses, err := service.Status(t.Context(), refs)
			require.NoError(t, err)
			require.Len(t, statuses, 1)
			assert.Equal(t, db.ArchiveStatusWaitingForBudget, statuses[0].Progress.Status)
			require.NotNil(t, statuses[0].Progress.BudgetWaitUntil)
			assert.WithinDuration(t, until, *statuses[0].Progress.BudgetWaitUntil, 0)
		}
		model, err := service.Report(t.Context(), archive.ReportOptions{Start: time.Now().Add(-time.Hour), End: time.Now()})
		require.NoError(t, err)
		require.Len(t, model.Repositories, 1)
		assert.Equal(t, string(db.ArchiveStatusWaitingForBudget), model.Repositories[0].Coverage.Status)
		require.NotNil(t, model.Repositories[0].Coverage.BudgetWaitUntil)
	}
	assert.EqualValues(t, 1, calls.Load())
	states, err := d.ListArchiveRepoStates(t.Context(), []int64{repoID})
	require.NoError(t, err)
	require.Len(t, states, 1)
	assert.Nil(t, states[0].NextRetryAt, "the pause deadline is never saved")
	tracker.Flush()

	restarted, _ := start()
	statuses, err := restarted.Status(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, statuses, 1)
	assert.Equal(t, db.ArchiveStatusRunning, statuses[0].Progress.Status)
	require.NoError(t, restarted.RunEligible(t.Context()))
	assert.EqualValues(t, 2, calls.Load(), "a restart lets the archive try again")
}
