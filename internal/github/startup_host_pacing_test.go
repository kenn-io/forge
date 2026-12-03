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
	// its repositories without recording a LastSyncError in SQLite.
	syncer.SetProviderHostOutage(platform.KindGitea, "gitea.example.test", ProviderHostOutage{
		Reason:   "starting up",
		RetryAt:  time.Now().UTC(),
		Starting: true,
	})
	syncer.RunOnce(ctx)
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
	assert.Zero(recentCalls.Load(), "late-starting host must preserve restart sync pacing for recently synced repos")

	// Adding a never-synced repository on that host must still sync on
	// OnStartupHostReady via startup retry without forcing recentRef.
	syncer.SetStartupRepos([]RepoRef{recentRef, neverSyncedRef})
	syncer.OnStartupHostReady(ctx, platform.KindGitea, "gitea.example.test")
	assert.Positive(freshCalls.Load(), "never-synced repo on late-starting host must sync immediately")
	assert.Zero(recentCalls.Load(), "recently synced repo on the same host remains cadence-paced")
}
