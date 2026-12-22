package github

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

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
