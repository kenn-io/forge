package github

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
)

func TestRunOnceCommentDrainReservePreservesCadence(t *testing.T) {
	ctx := t.Context()
	d := openTestDB(t)
	repo := RepoRef{Owner: "owner", Name: "repo", PlatformHost: "github.com"}
	repoID, err := reposeed.Seed(ctx, d, verifiedGitHubRepoIdentity("github.com", repo.Owner, repo.Name))
	require.NoError(t, err)
	now := time.Now().UTC()
	fetched := now.Add(-2 * time.Hour)
	for i := 1; i <= 2; i++ {
		_, err = d.UpsertIssue(ctx, &db.Issue{RepoID: repoID, PlatformID: int64(i) * 1000, Number: i, State: "open", Title: "Issue", Author: "user", CommentCount: 100, CreatedAt: now, UpdatedAt: now, LastActivityAt: now, DetailFetchedAt: &fetched})
		require.NoError(t, err)
	}
	identity := IdentityKey{Host: "github.com", Principal: "user:7"}
	bucket := RateBucketKey("github", "github.com", "user:7")
	tracker := NewRateTracker(d, "github.com", "user:7", "rest")
	registry := NewQuotaRegistry()
	reset := now.Add(time.Hour)
	registry.UpdateSnapshot(identity, QuotaResourceREST, Rate{Limit: 5000, Remaining: 4000, Reset: reset})
	var syncer *Syncer
	var calls atomic.Int32
	mc := &mockClient{listOpenIssuesErr: notModifiedErr()}
	mc.listOpenPRsFn = func(context.Context, string, string) ([]*gh.PullRequest, error) {
		syncer.queueIssueCommentSync(repo, repoID, 1, &fetched)
		syncer.queueIssueCommentSync(repo, repoID, 2, &fetched)
		return nil, nil
	}
	mc.listIssueCommentsFn = func(context.Context, string, string, int) ([]*gh.IssueComment, error) {
		calls.Add(1)
		registry.UpdateSnapshot(identity, QuotaResourceREST, Rate{Limit: 5000, Remaining: RateReserveBuffer, Reset: reset})
		syncer.invalidateReserveVerdicts(bucket)
		return nil, nil
	}
	mc.listIssueCommentsIfChangedFn = mc.listIssueCommentsFn
	syncer = NewSyncer(map[string]Client{"github.com": mc}, d, nil, []RepoRef{repo}, time.Minute, map[string]*RateTracker{bucket: tracker}, nil)
	t.Cleanup(syncer.Stop)
	router, err := NewHostRouter("github.com", &Route{Key: RouteKey{Host: "github.com", Owner: "owner"}, Client: mc, ReadIdentity: identity, WriteIdentity: identity})
	require.NoError(t, err)
	syncer.SetGitHubRouters(map[string]*HostRouter{"github.com": router})
	syncer.SetQuotaRegistry(registry)
	syncer.RunOnce(ctx)
	require.Equal(t, int32(1), calls.Load())
	assert.Empty(t, syncer.nextSyncAfter[bucket])
}
