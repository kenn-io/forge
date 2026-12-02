package github

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/archive"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/tokenauthtest"
	"go.kenn.io/forge/platform"
	gitlabprovider "go.kenn.io/forge/platform/gitlab"
)

func TestGitLabArchiveRetryUsesProductionAdmission(t *testing.T) {
	require := require.New(t)
	var healthy atomic.Bool
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		if !healthy.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `[]`)
	}))
	defer server.Close()
	database := dbtest.Open(t)
	now := time.Now().UTC().Truncate(time.Second)
	ref := platform.RepoRef{Platform: platform.KindGitLab, Host: "gitlab.example.com", Owner: "group", Name: "project", RepoPath: "group/project", Key: platform.RepositoryIDKey(42)}
	_, err := reposeed.Seed(t.Context(), database, platformdb.DBRepoIdentity(ref))
	require.NoError(err)
	budget := NewSyncBudget(5000)
	client, err := gitlabprovider.NewClient(ref.Host, tokenauthtest.Source("token"), gitlabprovider.WithBaseURLForTesting(server.URL+"/api/v4"), gitlabprovider.WithTransport(WrapSyncBudgetTransport(http.DefaultTransport, budget)))
	require.NoError(err)
	registry, err := platform.NewRegistry(client)
	require.NoError(err)
	key := RateBucketKey("gitlab", ref.Host, "host")
	tracker := NewPlatformRateTracker(database, "gitlab", ref.Host, "host", "rest")
	tracker.UpdateFromRate(Rate{Limit: 5000, Remaining: 4999, Reset: now.Add(time.Minute)})
	tracked := RepoRef{Platform: ref.Platform, PlatformHost: ref.Host, Owner: ref.Owner, Name: ref.Name, RepoPath: ref.RepoPath, Key: ref.Key}
	syncer := NewSyncerWithRegistry(registry, database, nil, []RepoRef{tracked}, time.Hour, map[string]*RateTracker{key: tracker}, map[string]*SyncBudget{key: budget})
	syncer.now = func() time.Time { return now }
	service, err := archive.NewService(database, registry, syncer, syncer, nil, archiveLifecycleClock{now: func() time.Time { return now }})
	require.NoError(err)
	requireEnsureConfigured(t, service, []platform.RepoRef{ref})
	_, err = service.Start(t.Context(), []platform.RepoRef{ref})
	require.NoError(err)
	require.Error(service.RunEligible(t.Context()))
	require.Greater(budget.ArchiveSpent(), 0)
	statuses, err := service.Status(t.Context(), []platform.RepoRef{ref})
	require.NoError(err)
	require.Len(statuses, 1)
	require.NotEqual(db.ArchiveStatusBlocked, statuses[0].Progress.Status)
	require.Equal(now.Add(time.Minute), *statuses[0].State.NextRetryAt)
	healthy.Store(true)
	before := calls.Load()
	require.NoError(service.RunEligible(t.Context()))
	require.Equal(before, calls.Load())
	now = now.Add(time.Minute)
	require.NoError(service.RunEligible(t.Context()))
	require.Greater(calls.Load(), before)
}

func TestGitLabArchiveDefersWhenRetryAllowanceExhausted(t *testing.T) {
	require := require.New(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	database := dbtest.Open(t)
	now := time.Now().UTC().Truncate(time.Second)
	ref := platform.RepoRef{Platform: platform.KindGitLab, Host: "gitlab.example.com", Owner: "group", Name: "project", RepoPath: "group/project", Key: platform.RepositoryIDKey(42)}
	repo, err := reposeed.Seed(t.Context(), database, platformdb.DBRepoIdentity(ref))
	require.NoError(err)
	budget := NewSyncBudget(100)
	_, ok := budget.TrySpendEssential(100 - archiveLiveFloor(ref.Platform) - 4)
	require.True(ok)
	client, err := gitlabprovider.NewClient(ref.Host, tokenauthtest.Source("token"), gitlabprovider.WithBaseURLForTesting(server.URL+"/api/v4"), gitlabprovider.WithTransport(WrapSyncBudgetTransport(http.DefaultTransport, budget)))
	require.NoError(err)
	registry, err := platform.NewRegistry(client)
	require.NoError(err)
	key := RateBucketKey("gitlab", ref.Host, "host")
	tracker := NewPlatformRateTracker(database, "gitlab", ref.Host, "host", "rest")
	tracker.UpdateFromRate(Rate{Limit: 5000, Remaining: 4999, Reset: now.Add(time.Minute)})
	tracked := RepoRef{Platform: ref.Platform, PlatformHost: ref.Host, Owner: ref.Owner, Name: ref.Name, RepoPath: ref.RepoPath, Key: ref.Key}
	syncer := NewSyncerWithRegistry(registry, database, nil, []RepoRef{tracked}, time.Hour, map[string]*RateTracker{key: tracker}, map[string]*SyncBudget{key: budget})
	syncer.now = func() time.Time { return now }
	service, err := archive.NewService(database, registry, syncer, syncer, nil, archiveLifecycleClock{now: func() time.Time { return now }})
	require.NoError(err)
	requireEnsureConfigured(t, service, []platform.RepoRef{ref})
	_, err = service.Start(t.Context(), []platform.RepoRef{ref})
	require.NoError(err)
	require.NoError(service.RunEligible(t.Context()))
	require.Equal(int32(4), calls.Load())
	require.Equal(4, budget.ArchiveSpent())
	states, err := database.ListArchiveRepoStates(t.Context(), []int64{repo})
	require.NoError(err)
	require.Equal(string(db.ArchiveErrorCodeBudgetExhausted), *states[0].LastErrorCode)
	require.False(states[0].IssueInventory.Blocked())
	require.Equal(now.Add(time.Minute), *states[0].NextRetryAt)
}
