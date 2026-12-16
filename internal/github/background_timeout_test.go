package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/activityrelay"
	"go.kenn.io/forge/internal/archive"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/githubapp"
	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
	"go.kenn.io/forge/platform/gitlab"
	"go.kenn.io/kit/stacktest"
)

// shortenBackgroundResponseTimeout lets a test reach a silent provider's timeout without a two-minute wait.
func shortenBackgroundResponseTimeout(t *testing.T) {
	t.Helper()
	previous := backgroundResponseTimeout
	backgroundResponseTimeout = 2 * time.Second
	t.Cleanup(func() { backgroundResponseTimeout = previous })
}

func TestArchiveSetupTimeoutDoesNotFailAnotherRepository(t *testing.T) { //nolint:paralleltest // Changes the background timeout.
	shortenBackgroundResponseTimeout(t)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/silent") {
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/healthy") || strings.HasSuffix(r.URL.Path, "/repositories/1") {
			_, _ = w.Write([]byte(`{"id":1,"name":"healthy","full_name":"acme/healthy","owner":{"login":"acme"}}`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	registry, err := platform.NewRegistry(newTestGitHubProvider(t, "github.com", client))
	require.NoError(t, err)
	database := openTestDB(t)
	_, err = reposeed.Seed(t.Context(), database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1), Owner: "acme", Name: "healthy"})
	require.NoError(t, err)
	repos := []RepoRef{{Owner: "acme", Name: "healthy", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1)}, {Owner: "acme", Name: "silent", PlatformHost: "github.com"}}
	syncer := NewSyncerWithRegistry(registry, database, nil, repos, time.Minute, nil, testBudget(1000))
	t.Cleanup(syncer.Stop)
	service, err := archive.NewService(database, registry, nil, syncer, nil, nil)
	require.NoError(t, err)
	syncer.SetArchiveService(service)
	syncer.SetParallelism(1)
	var results []RepoSyncResult
	syncer.SetOnSyncCompleted(func(got []RepoSyncResult) { results = got })
	syncer.RunOnce(t.Context())
	require.Len(t, results, 2)
	require.Empty(t, results[0].Error)
}

func TestRelayReturnsAfterSilentGitHub(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	shortenBackgroundResponseTimeout(t)
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/releases") {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/repos/acme/widget") || strings.HasSuffix(r.URL.Path, "/repositories/1") {
				_, _ = w.Write([]byte(`{"id":1,"name":"widget","full_name":"acme/widget","owner":{"login":"acme"}}`))
			} else {
				_, _ = w.Write([]byte(`[]`))
			}
			return
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	database := openTestDB(t)
	identity := db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1), Owner: "acme", Name: "widget"}
	_, err := reposeed.Seed(t.Context(), database, identity)
	require.NoError(t, err)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	repo := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(1), Owner: "acme", Name: "widget"}
	syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, []RepoRef{repo}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	ctx, cancel := context.WithCancel(t.Context())
	queue := &relayQueue{signal: make(chan struct{}, 1)}
	done := make(chan struct{})
	go func() { defer close(done); syncer.drainRelayQueue(ctx, queue) }()
	t.Cleanup(func() { cancel(); <-done })
	hint := activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: 1, Target: activityrelay.Repository}
	for range 2 {
		queue.push(hint)
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "relay request did not start")
		}
	}
	stored, err := database.GetRepoByIdentity(t.Context(), identity)
	require.NoError(t, err)
	require.NotNil(t, stored)
	require.Contains(t, stored.LastSyncError, "no provider response headers")
}

func TestArchiveRecordsSilentProvidersWhileOtherHostsProgress(t *testing.T) { //nolint:paralleltest // Changes the background timeout for this test.
	shortenBackgroundResponseTimeout(t)
	for _, kind := range []platform.Kind{platform.KindGitHub, platform.KindGitLab} {
		t.Run(string(kind), func(t *testing.T) {
			var stall atomic.Bool
			release := make(chan struct{})
			silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if stall.Load() {
					select {
					case <-r.Context().Done():
					case <-release:
					}
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/issues") || strings.HasSuffix(r.URL.Path, "/merge_requests") || strings.HasSuffix(r.URL.Path, "/pulls") {
					_, _ = w.Write([]byte(`[]`))
					return
				}
				if r.URL.Path == "/api/graphql" {
					_, _ = w.Write([]byte(`{"data":{"repository":{"issues":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}`))
					return
				}
				_, _ = w.Write([]byte(`{"id":1,"name":"silent","full_name":"acme/silent","owner":{"login":"acme"},"path":"silent","path_with_namespace":"acme/silent"}`))
			}))
			t.Cleanup(silent.Close)
			t.Cleanup(func() { close(release) })
			healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/pulls") {
					_, _ = w.Write([]byte(`[]`))
					return
				}
				if r.URL.Path != "/api/graphql" {
					_, _ = w.Write([]byte(`{"id":2,"name":"healthy","full_name":"acme/healthy","owner":{"login":"acme"}}`))
					return
				}
				_, _ = w.Write([]byte(`{"data":{"repository":{"issues":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}`))
			}))
			t.Cleanup(healthy.Close)
			var failingProvider platform.Provider
			host := "github.com"
			if kind == platform.KindGitHub {
				failingProvider = newArchiveTestGitHubProvider(t, silent.URL)
			} else {
				host = "gitlab.example.com"
				client, err := gitlab.NewClient(host, testTokenSource("token"), gitlab.WithBaseURLForTesting(silent.URL+"/api/v4"), gitlab.WithTransport(WrapSyncBudgetTransport(http.DefaultTransport, nil)))
				require.NoError(t, err)
				failingProvider = client
			}
			healthyClient, err := NewClient(testTokenSource("token"), "github.example.com", nil, nil, WithBaseURLForTesting(healthy.URL))
			require.NoError(t, err)
			healthyProvider := newTestGitHubProvider(t, "github.example.com", healthyClient)
			registry, err := platform.NewRegistry(failingProvider, healthyProvider)
			require.NoError(t, err)
			refs := []platform.RepoRef{
				{Platform: kind, Host: host, Owner: "acme", Name: "silent", RepoPath: "acme/silent", Key: platform.RepositoryIDKey(1)},
				{Platform: platform.KindGitHub, Host: "github.example.com", Owner: "acme", Name: "healthy", RepoPath: "acme/healthy", Key: platform.RepositoryIDKey(2)},
			}
			database := dbtest.Open(t)
			configured := make([]RepoRef, 0, len(refs))
			for _, ref := range refs {
				configured = append(configured, RepoRef{Platform: ref.Platform, PlatformHost: ref.Host, Owner: ref.Owner, Name: ref.Name, RepoPath: ref.RepoPath, Key: ref.Key})
			}
			trackers := map[string]*RateTracker{}
			budgets := map[string]*SyncBudget{}
			for _, ref := range refs {
				key := RateBucketKey(string(ref.Platform), ref.Host, "host")
				tracker := NewPlatformRateTracker(database, string(ref.Platform), ref.Host, "host", "rest")
				tracker.UpdateFromRate(Rate{Limit: 5000, Remaining: 5000, Reset: time.Now().Add(time.Minute)})
				trackers[key] = tracker
				budgets[key] = NewSyncBudget(5000)
			}
			syncer := NewSyncerWithRegistry(registry, database, nil, configured, time.Minute, trackers, budgets)
			now := time.Now().UTC()
			service, err := archive.NewService(database, registry, syncer, syncer, nil, archiveLifecycleClock{now: func() time.Time { return now }})
			require.NoError(t, err)
			requireEnsureConfigured(t, service, refs)
			_, err = service.Start(t.Context(), refs)
			require.NoError(t, err)
			stall.Store(true)
			err = service.RunEligible(t.Context())
			require.ErrorContains(t, err, "no provider response headers")
			for i, ref := range refs {
				repo, err := database.GetRepoByIdentity(t.Context(), platformdb.DBRepoIdentity(ref))
				require.NoError(t, err)
				require.NotNil(t, repo)
				states, err := database.ListArchiveRepoStates(t.Context(), []int64{repo.ID})
				require.NoError(t, err)
				require.Len(t, states, 1)
				if i == 0 {
					require.Equal(t, string(db.ArchiveErrorCodeTransient), *states[0].LastErrorCode)
					require.NotNil(t, states[0].NextRetryAt)
				} else {
					require.True(t, states[0].IssueInventory.Complete())
				}
			}
		})
	}
}

func TestRunOnceReportsSilentAppTokenMintWhileHealthyRepoSyncs(t *testing.T) { //nolint:paralleltest // Changes the background timeout and default transport.
	shortenBackgroundResponseTimeout(t)
	entered := make(chan string, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case entered <- r.URL.Path:
		default:
		}
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	previousTransport := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = previousTransport })

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	keyPath := filepath.Join(t.TempDir(), "app.pem")
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	require.NoError(t, os.WriteFile(keyPath, keyPEM, 0o600))
	serverURL, err := url.Parse(server.URL)
	require.NoError(t, err)
	host := serverURL.Host
	source := tokenauth.NewManagedSource(tokenauth.Descriptor{
		Key:        tokenauth.Key{Platform: "github", Host: host},
		Candidates: []tokenauth.Candidate{{Kind: tokenauth.SourceKindGitHubApp, Host: host, AppID: 77, InstallationID: 42, FilePath: keyPath}},
	}, tokenauth.Options{GitHubApp: func(ctx context.Context, candidate tokenauth.Candidate) (string, time.Time, error) {
		return githubapp.MintInstallationToken(ctx, candidate.Host, candidate.AppID, candidate.SecretRef(), candidate.InstallationID)
	}})
	client, err := NewClient(source, host, nil, nil, WithBaseURLForTesting(server.URL))
	require.NoError(t, err)
	healthy := &mockClient{}
	repos := []RepoRef{{Owner: "acme", Name: "silent", PlatformHost: host}, {Owner: "acme", Name: "healthy", PlatformHost: "github.com"}}
	syncer := NewSyncer(map[string]Client{host: client, "github.com": healthy}, openTestDB(t), nil, repos, time.Minute, nil, nil)
	syncer.SetParallelism(2)
	var results []RepoSyncResult
	syncer.SetOnSyncCompleted(func(got []RepoSyncResult) { results = got })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); syncer.RunOnce(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case path := <-entered:
		require.Equal(t, "/api/v3/app/installations/42/access_tokens", path)
	case <-ctx.Done():
		stacktest.Dump(t)
		require.FailNow(t, "installation token request did not start")
	}

	<-done
	require.NoError(t, ctx.Err())
	cancel()

	require.Contains(t, syncer.Status().LastError, "context deadline exceeded")
	require.Len(t, syncer.Status().RepoErrors, 1)
	require.Len(t, results, 2)
	require.Contains(t, results[0].Error, "context deadline exceeded")
	require.Empty(t, results[1].Error)
}

func TestSyncArchiveItemReportsCheckRunTimeout(t *testing.T) {
	for _, tc := range []struct {
		name        string
		err         error
		wantTimeout bool
	}{
		{name: "timeout", err: context.DeadlineExceeded, wantTimeout: true},
		{name: "server error", err: errors.New("server error")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := openTestDB(t)
			repo := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Owner: "acme", Name: "widget"}
			_, err := reposeed.Seed(t.Context(), database, verifiedGitHubRepoIdentity("github.com", repo.Owner, repo.Name))
			require.NoError(t, err)
			pr := buildOpenPR(7, time.Now().UTC())
			pr.State = new("closed")
			pr.ClosedAt = makeTimestamp(time.Now().UTC())
			var calls atomic.Int32
			client := &mockClient{singlePR: pr, listCheckRunsForRefFn: func(ctx context.Context, _, _, _ string) ([]*gh.CheckRun, error) {
				calls.Add(1)
				if tc.wantTimeout {
					recordRepoResponseTimeout(ctx, tc.err)
				}
				return nil, tc.err
			}}
			syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, []RepoRef{repo}, time.Minute, nil, testBudget(1000))
			t.Cleanup(syncer.Stop)
			result, err := syncer.SyncArchiveItem(withBackgroundResponseTimeout(WithArchiveSyncBudget(t.Context())), platformRepoRef(repo), db.ArchiveItemTypeMergeRequest, 7)
			require.Positive(t, calls.Load())
			require.True(t, result.ProviderAttempted)
			if tc.wantTimeout {
				require.ErrorIs(t, err, context.DeadlineExceeded)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
