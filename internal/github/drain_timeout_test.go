package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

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
