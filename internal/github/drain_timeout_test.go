package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

func TestDrainTimeoutFollowsRenamedRepository(t *testing.T) {
	for _, pinned := range []bool{false, true} {
		t.Run(fmt.Sprintf("pinned=%t", pinned), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/repos/acme/old") || strings.HasSuffix(r.URL.Path, "/repositories/1") {
					_, _ = w.Write([]byte(`{"id":1,"name":"new","full_name":"acme/new","owner":{"login":"acme"}}`))
				} else {
					_, _ = w.Write([]byte(`[]`))
				}
			}))
			t.Cleanup(server.Close)
			client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(server.URL))
			require.NoError(t, err)
			database := openTestDB(t)
			_, err = reposeed.Seed(t.Context(), database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1), Owner: "acme", Name: "old"})
			require.NoError(t, err)
			repo := RepoRef{Owner: "acme", Name: "old", PlatformHost: "github.com"}
			if pinned {
				repo.Key = platform.RepositoryIDKey(1)
			}
			syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, []RepoRef{repo}, time.Minute, nil, testBudget(1000))
			t.Cleanup(syncer.Stop)
			ctx := withDrainTimeouts(withBackgroundResponseTimeout(WithSyncBudget(t.Context())))
			repoCtx := withDrainRepoTimeout(ctx, repo)
			resolved, _, _, err := syncer.reconcileRepoIdentityObservation(repoCtx, repo, true)
			require.NoError(t, err)
			require.Equal(t, "new", resolved.Name)
			err = fmt.Errorf("no provider response headers: %w", context.DeadlineExceeded)
			recordRepoResponseTimeout(withDrainRepoTimeout(ctx, resolved), err)
			results := []RepoSyncResult{repoResult(repo)}
			var message, ceilingKey, ceilingReset string
			var code SyncErrorCode
			state := &runState{errMu: &sync.Mutex{}, lastErr: &message, lastErrorCode: &code, lastErrorCeilingKey: &ceilingKey, lastErrorCeilingResetAt: &ceilingReset}
			syncer.recordDrainTimeouts(ctx, state, results)
			problems := syncer.Status().RepoErrors
			require.Len(t, problems, 1)
			require.Equal(t, "acme/new", problems[0].Repository)
			require.Contains(t, problems[0].Error, "context deadline exceeded")
			require.Contains(t, results[0].Error, "context deadline exceeded")
		})
	}
}

// A sync ignores a failed releases read, but a timeout there still has to
// reach the repository's status.
func TestSyncRepoReportsTimeoutFromIgnoredReleasesRead(t *testing.T) {
	database := openTestDB(t)
	repo := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
	client := &mockClient{
		listReleasesFn: func(ctx context.Context, _, _ string, _ int) ([]*gh.RepositoryRelease, error) {
			recordRepoResponseTimeout(ctx, context.DeadlineExceeded)
			return nil, context.DeadlineExceeded
		},
	}
	syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, []RepoRef{repo}, time.Minute, nil, testBudget(1000))
	t.Cleanup(syncer.Stop)
	ctx := withDrainRepoTimeout(withDrainTimeouts(t.Context()), repo)
	err := syncer.syncRepo(ctx, repo)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Len(t, syncer.Status().RepoErrors, 1)
}

// One silent host must not hold the sync workers that a healthy host needs.
func TestRunOnceSilentHostDoesNotHoldWorkersFromHealthyHost(t *testing.T) { //nolint:paralleltest // swaps http.DefaultTransport
	synctest.Test(t, func(t *testing.T) {
		var silentCalls [6]atomic.Int32
		var silentDone atomic.Int32
		var sameHostCalls atomic.Int32
		doneAtHealthy := int32(-1)
		var once sync.Once
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for i := range silentCalls {
				if strings.HasSuffix(r.URL.Path, fmt.Sprintf("/repos/acme/silent%d", i)) {
					silentCalls[i].Add(1)
					<-r.Context().Done()
					silentDone.Add(1)
					return
				}
			}
			switch {
			case strings.HasSuffix(r.URL.Path, "/repos/acme/healthy"), strings.HasSuffix(r.URL.Path, "/repositories/2"):
				once.Do(func() { doneAtHealthy = silentDone.Load() })
				_, _ = w.Write([]byte(`{"id":2,"name":"healthy","owner":{"login":"acme"}}`))
			case strings.HasSuffix(r.URL.Path, "/repos/acme/answers"), strings.HasSuffix(r.URL.Path, "/repositories/3"):
				sameHostCalls.Add(1)
				_, _ = w.Write([]byte(`{"id":3,"name":"answers","owner":{"login":"acme"}}`))
			default:
				_, _ = w.Write([]byte(`[]`))
			}
		})
		previous := http.DefaultTransport
		http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, r)
			if err := r.Context().Err(); err != nil {
				return nil, err
			}
			result := response.Result()
			result.Request = r
			return result, nil
		})
		defer func() { http.DefaultTransport = previous }()
		silent, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting("https://silent.example.com"))
		require.NoError(t, err)
		healthy, err := NewClient(testTokenSource("token"), "other.example.com", nil, nil, WithBaseURLForTesting("https://other.example.com"))
		require.NoError(t, err)
		var repos []RepoRef
		for i := range silentCalls {
			repos = append(repos, RepoRef{Owner: "acme", Name: fmt.Sprintf("silent%d", i), PlatformHost: "github.com"})
		}
		repos = append(repos,
			RepoRef{Owner: "acme", Name: "healthy", PlatformHost: "other.example.com"},
			RepoRef{Owner: "acme", Name: "answers", PlatformHost: "github.com"})
		syncer := NewSyncer(map[string]Client{"github.com": silent, "other.example.com": healthy}, openTestDB(t), nil, repos, time.Minute, nil, testBudget(1000))
		syncer.SetParallelism(2)
		var results []RepoSyncResult
		syncer.SetOnSyncCompleted(func(got []RepoSyncResult) { results = got })
		defer syncer.Stop()
		syncer.RunOnce(t.Context())
		require.GreaterOrEqual(t, doneAtHealthy, int32(0), "the healthy host was never reached")
		require.LessOrEqual(t, doneAtHealthy, int32(2), "the healthy host waited for more than one round of silent requests")
		require.Positive(t, sameHostCalls.Load(), "a repository that answers still syncs on the silent host")
		require.Empty(t, results[len(results)-1].Error)
		require.Len(t, syncer.Status().RepoErrors, len(silentCalls))
		for i := range silentCalls {
			require.Positive(t, silentCalls[i].Load())
		}
	})
}
