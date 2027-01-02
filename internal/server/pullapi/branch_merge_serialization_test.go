package pullapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/tokenauthtest"
	"go.kenn.io/forge/platform"
	platformgitea "go.kenn.io/forge/platform/gitea"
)

type branchSerializationTestProvider struct {
	deferredMergeProviderBase
	onMerge func(ctx context.Context, number int) (platform.MergeResult, error)
}

var _ platform.MergeMutator = (*branchSerializationTestProvider)(nil)

func (p *branchSerializationTestProvider) Capabilities() platform.Capabilities {
	caps := p.deferredMergeProviderBase.Capabilities()
	caps.MergeMutation = true
	return caps
}

func (p *branchSerializationTestProvider) MergeMergeRequest(
	ctx context.Context,
	_ platform.RepoRef,
	number int,
	_, _, _, _ string,
	_ bool,
) (platform.MergeResult, error) {
	result, err := p.onMerge(ctx, number)
	if err != nil {
		return platform.MergeResult{}, err
	}
	if result.Merged {
		p.mu.Lock()
		for i := range p.mergeRequests {
			if p.mergeRequests[i].Number != number || p.mergeRequests[i].State != "open" {
				continue
			}
			mergedAt := p.mergeRequests[i].UpdatedAt.Add(time.Minute)
			p.mergeRequests[i].State = "merged"
			p.mergeRequests[i].MergedAt = &mergedAt
			p.mergeRequests[i].MergedBy = "ada"
			p.mergeRequests[i].UpdatedAt = mergedAt
			p.mergeRequests[i].LastActivityAt = mergedAt
		}
		p.mu.Unlock()
	}
	return result, nil
}

func TestMergeSerializesSameRepositoryAndBaseBranch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		require := require.New(t)
		assert := assert.New(t)
		now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
		ref := platform.RepoRef{
			Platform:      platform.KindGitLab,
			Host:          "gitlab.example.com",
			Owner:         "group",
			Name:          "project",
			RepoPath:      "group/project",
			Key:           platform.RepositoryIDKey(42),
			DefaultBranch: "main",
		}

		var mainInFlight atomic.Int32
		var mainMaxInFlight atomic.Int32
		pr1Entered := make(chan struct{})
		pr1Release := make(chan struct{})
		pr2Entered := make(chan struct{})
		pr3Entered := make(chan struct{})
		pr3Release := make(chan struct{})

		provider := &branchSerializationTestProvider{
			ref: ref,
			mergeRequests: []platform.MergeRequest{
				{Repo: ref, PlatformID: 101, Number: 1, State: "open", Title: "PR 1", HeadBranch: "feat-1", BaseBranch: "main", HeadSHA: "head-1", BaseSHA: "base-main", MergeableState: "clean", CreatedAt: now, UpdatedAt: now, LastActivityAt: now},
				{Repo: ref, PlatformID: 102, Number: 2, State: "open", Title: "PR 2", HeadBranch: "feat-2", BaseBranch: "main", HeadSHA: "head-2", BaseSHA: "base-main", MergeableState: "clean", CreatedAt: now, UpdatedAt: now, LastActivityAt: now},
				{Repo: ref, PlatformID: 103, Number: 3, State: "open", Title: "PR 3", HeadBranch: "feat-3", BaseBranch: "release", HeadSHA: "head-3", BaseSHA: "base-rel", MergeableState: "clean", CreatedAt: now, UpdatedAt: now, LastActivityAt: now},
			},
			onMerge: func(_ context.Context, number int) (platform.MergeResult, error) {
				if number == 1 || number == 2 {
					cur := mainInFlight.Add(1)
					for {
						prev := mainMaxInFlight.Load()
						if cur <= prev || mainMaxInFlight.CompareAndSwap(prev, cur) {
							break
						}
					}
					defer mainInFlight.Add(-1)
				}
				switch number {
				case 1:
					close(pr1Entered)
					<-pr1Release
				case 2:
					close(pr2Entered)
				case 3:
					close(pr3Entered)
					<-pr3Release
				}
				return platform.MergeResult{Merged: true, SHA: fmt.Sprintf("merge-%d", number)}, nil
			},
		}

		registry, err := platform.NewRegistry(provider)
		require.NoError(err)
		database := dbtest.Open(t)
		repoID, err := reposeed.Seed(t.Context(), database, platformdb.DBRepoIdentity(ref))
		require.NoError(err)
		for _, mr := range provider.mergeRequests {
			_, err = database.UpsertMergeRequest(t.Context(), platformdb.DBMergeRequest(repoID, mr))
			require.NoError(err)
		}

		syncer := ghclient.NewSyncerWithRegistry(
			registry, database, nil,
			[]ghclient.RepoRef{{
				Platform: platform.KindGitLab, PlatformHost: ref.Host,
				Owner: ref.Owner, Name: ref.Name, RepoPath: ref.RepoPath, Key: ref.Key,
			}},
			time.Minute, nil,
			map[string]*ghclient.SyncBudget{
				ghclient.RateBucketKey("gitlab", ref.Host, "host"): ghclient.NewSyncBudget(100),
			},
		)
		t.Cleanup(syncer.Stop)
		srv, _ := newDeferredMergeHTTPFixture(t, database, syncer, now, time.Hour)

		mergeAsync := func(number int, headSHA string) <-chan error {
			ch := make(chan error, 1)
			go func() {
				_, mergeErr := srv.handler.mergePRWithBodyAdmitted(
					t.Context(), "gitlab", ref.Host, ref.Owner, ref.Name, number,
					mergePRInputBody{Method: "merge", ExpectedHeadSHA: headSHA}, nil,
				)
				ch <- mergeErr
			}()
			return ch
		}

		err1 := mergeAsync(1, "head-1")
		<-pr1Entered
		err2 := mergeAsync(2, "head-2")
		err3 := mergeAsync(3, "head-3")

		synctest.Wait()
		// #3 targets "release", so it runs in parallel with #1 on "main".
		select {
		case <-pr3Entered:
		default:
			require.Fail("merge to a different base branch should not wait on main")
		}
		// #2 targets "main", so it must wait until #1 finishes.
		select {
		case <-pr2Entered:
			require.Fail("second merge to the same base branch started concurrently with the first")
		default:
		}

		close(pr1Release)
		<-pr2Entered
		close(pr3Release)

		require.NoError(<-err1)
		require.NoError(<-err2)
		require.NoError(<-err3)
		assert.Equal(int32(1), mainMaxInFlight.Load(), "merges targeting the same repo and base branch must not overlap")
	})
}

func TestDeferredMergesSerializeSameRepositoryAndBaseBranch(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		require := require.New(t)
		assert := assert.New(t)
		now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
		ref := platform.RepoRef{
			Platform:      platform.KindGitLab,
			Host:          "gitlab.example.com",
			Owner:         "group",
			Name:          "project",
			RepoPath:      "group/project",
			Key:           platform.RepositoryIDKey(43),
			DefaultBranch: "main",
		}

		var inFlight atomic.Int32
		var maxInFlight atomic.Int32
		firstEntered := make(chan struct{})
		firstEnteredOnce := sync.Once{}
		firstRelease := make(chan struct{})

		provider := &branchSerializationTestProvider{
			ref: ref,
			mergeRequests: []platform.MergeRequest{
				{Repo: ref, PlatformID: 201, Number: 1, State: "open", Title: "PR 1", HeadBranch: "feat-1", BaseBranch: "main", HeadSHA: "head-1", BaseSHA: "base-main", MergeableState: "clean", CreatedAt: now, UpdatedAt: now, LastActivityAt: now},
				{Repo: ref, PlatformID: 202, Number: 2, State: "open", Title: "PR 2", HeadBranch: "feat-2", BaseBranch: "main", HeadSHA: "head-2", BaseSHA: "base-main", MergeableState: "clean", CreatedAt: now, UpdatedAt: now, LastActivityAt: now},
			},
			ciChecks: map[string][]platform.CICheck{
				"head-1": {{Name: "test", Status: "pending", App: "pipeline"}},
				"head-2": {{Name: "test", Status: "pending", App: "pipeline"}},
			},
			onMerge: func(_ context.Context, number int) (platform.MergeResult, error) {
				cur := inFlight.Add(1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				defer inFlight.Add(-1)
				isFirst := false
				firstEnteredOnce.Do(func() {
					isFirst = true
					close(firstEntered)
				})
				if isFirst {
					<-firstRelease
				}
				return platform.MergeResult{Merged: true, SHA: fmt.Sprintf("merge-%d", number)}, nil
			},
		}

		registry, err := platform.NewRegistry(provider)
		require.NoError(err)
		database := dbtest.Open(t)
		repoID, err := reposeed.Seed(t.Context(), database, platformdb.DBRepoIdentity(ref))
		require.NoError(err)
		pendingJSON := mustDeferredMergeChecksJSON(t, []db.CICheck{{Name: "test", Status: "pending", App: "pipeline"}})
		for _, mr := range provider.mergeRequests {
			row := platformdb.DBMergeRequest(repoID, mr)
			row.CIStatus = "pending"
			row.CIChecksJSON = pendingJSON
			row.CIHadPending = true
			_, err = database.UpsertMergeRequest(t.Context(), row)
			require.NoError(err)
		}

		syncer := ghclient.NewSyncerWithRegistry(
			registry, database, nil,
			[]ghclient.RepoRef{{
				Platform: platform.KindGitLab, PlatformHost: ref.Host,
				Owner: ref.Owner, Name: ref.Name, RepoPath: ref.RepoPath, Key: ref.Key,
			}},
			time.Minute, nil,
			map[string]*ghclient.SyncBudget{
				ghclient.RateBucketKey("gitlab", ref.Host, "host"): ghclient.NewSyncBudget(100),
			},
		)
		t.Cleanup(syncer.Stop)
		srv, _ := newDeferredMergeHTTPFixture(t, database, syncer, now, time.Hour)

		for _, tc := range []struct {
			number int
			head   string
		}{{1, "head-1"}, {2, "head-2"}} {
			_, err = srv.handler.enqueueDeferredMerge(
				t.Context(), "gitlab", ref.Host, ref.Owner, ref.Name, tc.number,
				mergePRInputBody{Method: "merge", ExpectedHeadSHA: tc.head},
				time.Second, time.Hour,
			)
			require.NoError(err)
		}

		provider.mu.Lock()
		provider.ciChecks["head-1"] = []platform.CICheck{{Name: "test", Status: "completed", Conclusion: "success", App: "pipeline"}}
		provider.ciChecks["head-2"] = []platform.CICheck{{Name: "test", Status: "completed", Conclusion: "success", App: "pipeline"}}
		provider.mu.Unlock()

		time.Sleep(time.Second)
		<-firstEntered
		synctest.Wait()
		assert.Equal(int32(1), inFlight.Load(), "second ready deferred merge must wait while first holds the branch lock")

		close(firstRelease)
		synctest.Wait()

		eventsCh, _ := srv.Hub().Subscribe(t.Context(), false)
		merged := map[int]bool{}
		for len(merged) < 2 {
			ev := <-eventsCh
			if ev.Event.Type != "deferred_merge_completed" {
				continue
			}
			payload, ok := ev.Event.Data.(DeferredMergeCompletedPayload)
			require.True(ok)
			require.Equal("merged", payload.Status, "deferred merge #%d failed: %s", payload.Number, payload.Error)
			merged[payload.Number] = true
		}
		assert.Equal(int32(1), maxInFlight.Load())
	})
}

func TestGiteaMergeConflictWithBroken409JSONReportsConflictReason(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/repos/acme/widget/pulls/7/merge", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(http.MethodPost, r.Method)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		// Gitea can respond with truncated JSON lacking a "message" field on conflict.
		_, _ = w.Write([]byte(`{"Style":"merge"`))
	})
	mux.HandleFunc("/api/v1/repos/acme/widget/pulls/7", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":         7001,
			"number":     7,
			"state":      "open",
			"title":      "Conflicting change",
			"html_url":   "https://gitea.example.com/acme/widget/pulls/7",
			"mergeable":  false,
			"merge_base": "mb-1",
			"head":       map[string]any{"ref": "feature", "sha": "head-sha"},
			"base":       map[string]any{"ref": "main", "sha": "base-tip"},
			"user":       map[string]any{"username": "ada"},
			"created_at": now.Format(time.RFC3339),
			"updated_at": now.Format(time.RFC3339),
		})
	})
	giteaServer := httptest.NewTestServer(t, mux)

	giteaClient, err := platformgitea.NewClient(
		"gitea.example.com",
		tokenauthtest.Source("token"),
		platformgitea.WithBaseURL("http://gitea.example.com", true),
		platformgitea.WithServerVersion("1.24.6"),
		platformgitea.WithTransport(giteaServer.Client().Transport),
	)
	require.NoError(err)

	ref := platform.RepoRef{
		Platform:      platform.KindGitea,
		Host:          "gitea.example.com",
		Owner:         "acme",
		Name:          "widget",
		RepoPath:      "acme/widget",
		Key:           platform.RepositoryIDKey(44),
		DefaultBranch: "main",
	}
	registry, err := platform.NewRegistry(giteaClient)
	require.NoError(err)
	database := dbtest.Open(t)
	repoID, err := reposeed.Seed(t.Context(), database, platformdb.DBRepoIdentity(ref))
	require.NoError(err)
	_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID:          repoID,
		PlatformID:      7001,
		Number:          7,
		URL:             "https://gitea.example.com/acme/widget/pulls/7",
		Title:           "Conflicting change",
		Author:          "ada",
		State:           db.MergeRequestStateOpen,
		HeadBranch:      "feature",
		BaseBranch:      "main",
		PlatformHeadSHA: "head-sha",
		PlatformBaseSHA: "mb-1",
		DiffHeadSHA:     "head-sha",
		DiffBaseSHA:     "mb-1",
		MergeBaseSHA:    "mb-1",
		MergeableState:  "clean",
		CreatedAt:       now,
		UpdatedAt:       now,
		LastActivityAt:  now,
	})
	require.NoError(err)
	require.NoError(database.UpdateDiffSHAs(t.Context(), repoID, 7, "head-sha", "mb-1", "mb-1"))

	syncer := ghclient.NewSyncerWithRegistry(
		registry, database, nil,
		[]ghclient.RepoRef{{
			Platform: platform.KindGitea, PlatformHost: ref.Host,
			Owner: ref.Owner, Name: ref.Name, RepoPath: ref.RepoPath, Key: ref.Key,
		}},
		time.Minute, nil,
		map[string]*ghclient.SyncBudget{
			ghclient.RateBucketKey("gitea", ref.Host, "host"): ghclient.NewSyncBudget(100),
		},
	)
	t.Cleanup(syncer.Stop)
	_, client := newDeferredMergeHTTPFixture(t, database, syncer, now, time.Hour)

	resp, err := client.HTTP.MergePullOnHostWithResponse(t.Context(), &generated.MergePullOnHostRequestOptions{
		PathParams: &generated.MergePullOnHostPath{
			Provider: "gitea", PlatformHost: ref.Host, Owner: ref.Owner, Name: ref.Name, Number: 7,
		},
		Body: &generated.MergePullOnHostBody{
			Method:          "merge",
			ExpectedHeadSha: new("head-sha"),
		},
	})
	require.Error(err)
	require.NotNil(resp)
	require.Equal(http.StatusConflict, resp.StatusCode)
	var problem struct {
		Detail string `json:"detail"`
	}
	require.NoError(json.Unmarshal(resp.Body, &problem))
	assert.Equal("Gitea refused the merge: pull request has merge conflicts", problem.Detail)
}

func TestGiteaDeferredMergeSurvivesBaseBranchTipAdvance(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		require := require.New(t)
		now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)

		var mu sync.Mutex
		baseTip := "tip-1"
		ciState := "pending"
		merged := false

		mux := http.NewServeMux()
		mux.HandleFunc("/api/v1/repos/acme/widget/pulls/7", func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			curTip, curMerged := baseTip, merged
			mu.Unlock()
			state := "open"
			updatedAt := now
			var mergedAt any
			if curMerged {
				state = "closed"
				updatedAt = now.Add(time.Minute)
				mergedAt = updatedAt.Format(time.RFC3339)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":         7001,
				"number":     7,
				"state":      state,
				"merged":     curMerged,
				"merged_at":  mergedAt,
				"title":      "Queued PR",
				"html_url":   "https://gitea.example.com/acme/widget/pulls/7",
				"mergeable":  true,
				"merge_base": "stable-merge-base",
				"head":       map[string]any{"ref": "feature", "sha": "head-sha"},
				"base":       map[string]any{"ref": "main", "sha": curTip},
				"user":       map[string]any{"username": "ada"},
				"created_at": now.Format(time.RFC3339),
				"updated_at": updatedAt.Format(time.RFC3339),
			})
		})
		mux.HandleFunc("/api/v1/repos/acme/widget/pulls/7/merge", func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodPost, r.Method)
			mu.Lock()
			merged = true
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		})
		mux.HandleFunc("/api/v1/repos/acme/widget/commits/head-sha/status", func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			curState := ciState
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Total-Count", "1")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"statuses": []map[string]any{{
					"id":         1,
					"context":    "ci/test",
					"status":     curState,
					"created_at": now.Format(time.RFC3339),
					"updated_at": now.Format(time.RFC3339),
				}},
			})
		})
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(r.URL.Path, "/actions/runs") {
				_, _ = w.Write([]byte(`{"workflow_runs":[]}`))
				return
			}
			_, _ = w.Write([]byte(`[]`))
		})
		giteaServer := httptest.NewTestServer(t, mux)

		giteaClient, err := platformgitea.NewClient(
			"gitea.example.com",
			tokenauthtest.Source("token"),
			platformgitea.WithBaseURL("http://gitea.example.com", true),
			platformgitea.WithServerVersion("1.24.6"),
			platformgitea.WithTransport(giteaServer.Client().Transport),
		)
		require.NoError(err)

		ref := platform.RepoRef{
			Platform:      platform.KindGitea,
			Host:          "gitea.example.com",
			Owner:         "acme",
			Name:          "widget",
			RepoPath:      "acme/widget",
			Key:           platform.RepositoryIDKey(45),
			DefaultBranch: "main",
		}
		registry, err := platform.NewRegistry(giteaClient)
		require.NoError(err)
		database := dbtest.Open(t)
		repoID, err := reposeed.Seed(t.Context(), database, platformdb.DBRepoIdentity(ref))
		require.NoError(err)
		_, err = database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
			RepoID:          repoID,
			PlatformID:      7001,
			Number:          7,
			URL:             "https://gitea.example.com/acme/widget/pulls/7",
			Title:           "Queued PR",
			Author:          "ada",
			State:           db.MergeRequestStateOpen,
			HeadBranch:      "feature",
			BaseBranch:      "main",
			PlatformHeadSHA: "head-sha",
			PlatformBaseSHA: "stable-merge-base",
			DiffHeadSHA:     "head-sha",
			DiffBaseSHA:     "stable-merge-base",
			MergeBaseSHA:    "stable-merge-base",
			MergeableState:  "clean",
			CIStatus:        "pending",
			CIChecksJSON:    mustDeferredMergeChecksJSON(t, []db.CICheck{{Name: "ci/test", Status: "pending", App: "status"}}),
			CIHadPending:    true,
			CreatedAt:       now,
			UpdatedAt:       now,
			LastActivityAt:  now,
		})
		require.NoError(err)
		require.NoError(database.UpdateDiffSHAs(t.Context(), repoID, 7, "head-sha", "stable-merge-base", "stable-merge-base"))

		syncer := ghclient.NewSyncerWithRegistry(
			registry, database, nil,
			[]ghclient.RepoRef{{
				Platform: platform.KindGitea, PlatformHost: ref.Host,
				Owner: ref.Owner, Name: ref.Name, RepoPath: ref.RepoPath, Key: ref.Key,
			}},
			time.Minute, nil,
			map[string]*ghclient.SyncBudget{
				ghclient.RateBucketKey("gitea", ref.Host, "host"): ghclient.NewSyncBudget(100),
			},
		)
		t.Cleanup(syncer.Stop)
		srv, _ := newDeferredMergeHTTPFixture(t, database, syncer, now, time.Hour)

		_, err = srv.handler.enqueueDeferredMerge(
			t.Context(), "gitea", ref.Host, ref.Owner, ref.Name, 7,
			mergePRInputBody{Method: "merge", ExpectedHeadSHA: "head-sha"},
			time.Second, time.Hour,
		)
		require.NoError(err)

		// Another PR merges into main, moving base.sha while merge_base stays constant.
		mu.Lock()
		baseTip = "tip-2-after-unrelated-merge"
		ciState = "success"
		mu.Unlock()

		time.Sleep(time.Second)
		synctest.Wait()

		eventsCh, _ := srv.Hub().Subscribe(t.Context(), false)
		for {
			ev := <-eventsCh
			if ev.Event.Type != "deferred_merge_completed" {
				continue
			}
			payload, ok := ev.Event.Data.(DeferredMergeCompletedPayload)
			require.True(ok)
			require.Equal("merged", payload.Status, "deferred merge failed: %s", payload.Error)
			break
		}
	})
}
