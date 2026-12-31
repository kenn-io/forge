package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/mcpserver"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/itemapi"
	"go.kenn.io/forge/internal/server/syncevents"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/tokenauthtest"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"

	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
)

func TestDeferredPullDetail(t *testing.T) {
	database := dbtest.Open(t)
	serverfake.SeedPR(t, database, "acme", "widget", 1)
	ref := ghclient.RepoRef{Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget", RepoPath: "acme/widget", Key: platform.RepositoryIDKey(testutil.FixtureRepoID("acme", "widget"))}
	clones := gitclone.New(t.TempDir(), nil)
	t.Cleanup(clones.Wait)
	syncer := ghclient.NewSyncer(map[string]ghclient.Client{"github.com": &serverfake.MockGH{}}, database, clones, []ghclient.RepoRef{ref}, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	srv := New(database, syncer, nil, "/", nil, ServerOptions{Clones: clones})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	resp := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/pulls/gh/acme/widget/1", nil)
	require.Equal(t, http.StatusOK, resp.Code)
	require.NotContains(t, resp.Body.String(), "Diff data is unavailable")
	for _, query := range []string{"commit=a&from=b", "commit=a&to=b", "from=b", "to=c"} {
		resp := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/pulls/gh/acme/widget/1/diff?"+query, nil)
		assert.Equal(t, http.StatusBadRequest, resp.Code, query)
		assert.Contains(t, resp.Body.String(), "invalid scope")
	}
}

func TestSummaryDownloadsUseOneCatalogSnapshot(t *testing.T) {
	database := dbtest.Open(t)
	var refs []ghclient.RepoRef
	for _, name := range []string{"first", "second"} {
		serverfake.SeedPR(t, database, "acme", name, 1)
		row, err := database.GetRepoByIdentity(t.Context(), serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", name))
		require.NoError(t, err)
		require.NoError(t, database.UpsertRepoOverview(t.Context(), row.ID, db.RepoOverview{LatestRelease: &db.RepoRelease{TagName: "v1"}}))
		refs = append(refs, ghclient.RepoRef{Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: name, RepoPath: "acme/" + name, Key: row.Key})
	}
	clones := gitclone.New(t.TempDir(), nil)
	t.Cleanup(clones.Wait)
	syncer := ghclient.NewSyncer(map[string]ghclient.Client{"github.com": &serverfake.MockGH{}}, database, clones, refs, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	srv := New(database, syncer, nil, "/", nil, ServerOptions{Clones: clones})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	convert := srv.activityapi.ToRepoSummaryResponse
	count := 0
	srv.activityapi.ToRepoSummaryResponse = func(summary db.RepoSummary, host string) itemapi.RepoSummaryResponse {
		count++
		if count == 2 {
			syncer.SetRepos(nil)
		}
		return convert(summary, host)
	}
	rows, err := srv.activityapi.ListRepoSummariesService(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, row := range rows {
		require.NotNil(t, row.LatestRelease)
		require.True(t, row.DownloadPending, row.Name)
	}
}

func TestPullDownloadRetries(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		pageFirst, merged, mcp bool
	}{
		{"page first", true, false, false},
		{"diff first", false, false, false},
		{"merged page first", true, true, false},
		{"merged diff first", false, true, false},
		{"MCP", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serverfake.RunParallelServerTest(t)
			acquireRootWorkspaceGitSlot(t)
			ctx := t.Context()
			database := dbtest.Open(t)
			remote, head := gitfixture.ForkPullRemote(t, "feature", 1)
			base := gitfixture.SHA(t, remote, "main")
			serverfake.SeedPR(t, database, "acme", "widget", 1)
			id := testutil.FixtureRepoID("acme", "widget")
			ref := ghclient.RepoRef{Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget", RepoPath: "acme/widget", Key: platform.RepositoryIDKey(id), CloneURL: remote}
			var calls atomic.Int32
			block := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(block) })
			hold := make(chan struct{})
			release := sync.OnceFunc(func() { close(hold) })
			mock := &serverfake.MockGH{
				GetRepositoryFn: func(context.Context, string, string) (*gh.Repository, error) {
					return &gh.Repository{ID: &id, Name: &ref.Name, Owner: &gh.User{Login: &ref.Owner}, CloneURL: &remote, DefaultBranch: new("main")}, nil
				},
				GetPullRequestFn: func(ctx context.Context, _, _ string, number int) (*gh.PullRequest, error) {
					call := calls.Add(1)
					if call == 3 {
						select {
						case <-block:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}
					if call == 1 {
						select {
						case <-hold:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
						return nil, errors.New("provider unavailable")
					}
					when := gh.Timestamp{Time: time.Now().UTC().Add(time.Minute)}
					pr := &gh.PullRequest{ID: new(int64(1000)), Number: &number, Title: new("Change"), State: new("open"), CreatedAt: &when, UpdatedAt: &when, Head: &gh.PullRequestBranch{SHA: &head, Ref: new("feature")}, Base: &gh.PullRequestBranch{SHA: &base, Ref: new("main")}}
					if tc.merged {
						pr.State = new("closed")
						pr.Merged = new(true)
						pr.MergedAt = &when
						pr.ClosedAt = &when
						pr.MergeCommitSHA = &head
					}
					return pr, nil
				},
			}
			mock.KnowRoute(id, "acme", "widget")
			clones := gitclone.New(t.TempDir(), nil)
			t.Cleanup(clones.Wait)
			syncer := ghclient.NewSyncer(map[string]ghclient.Client{"github.com": mock}, database, clones, []ghclient.RepoRef{ref}, time.Minute, nil, nil)
			t.Cleanup(syncer.Stop)
			srv := New(database, syncer, nil, "/", nil, ServerOptions{Clones: clones})
			t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
			t.Cleanup(release)
			t.Cleanup(unblock)
			events, _ := srv.hub.Subscribe(ctx, false)
			page := func() {
				_, err := srv.activityapi.EnqueuePRSync(ctx, &itemapi.RepoNumberInput{Provider: "github", Owner: "acme", Name: "widget", Number: 1})
				require.NoError(t, err)
			}
			reason := func(endpoint string, status int) any {
				t.Helper()
				resp := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/pulls/gh/acme/widget/1/"+endpoint, nil)
				require.Equal(t, status, resp.Code, resp.Body.String())
				var problem httpapi.ProblemError
				require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &problem))
				return problem.Details["reason"]
			}
			item := mcpserver.ItemIdentity{Type: "pr", Provider: "github", PlatformHost: "github.com", RepoKey: ref.Key, Owner: "acme", Name: "widget", Number: 1}
			if tc.pageFirst {
				page()
			}
			if tc.mcp {
				_, err := srv.MCPBackend().GetPullDiff(ctx, item, false)
				var problem *mcpserver.Error
				require.ErrorAs(t, err, &problem)
				require.True(t, problem.Retryable, problem.Kind)
				require.Equal(t, "repositoryDownloading", problem.Details["reason"])
			}
			for _, endpoint := range []string{"diff", "files", "commits"} {
				require.Equal(t, "repositoryDownloading", reason(endpoint, http.StatusServiceUnavailable))
			}
			if !tc.pageFirst && !tc.mcp {
				page()
			}
			release()
			select {
			case event := <-events:
				require.Equal(t, "data_changed", event.Event.Type)
			case <-time.After(5 * time.Second):
				t.Fatal("no notification after provider failure")
			}
			require.Nil(t, reason("diff", http.StatusNotFound))
			srv.bg.Wait()
			require.EqualValues(t, 1, calls.Load())
			if tc.mcp {
				// If the download finishes before the read, the diff is already available.
				_, _ = srv.MCPBackend().GetPullDiff(ctx, item, true)
			} else {
				page()
			}
			srv.bg.Wait()
			require.EqualValues(t, 2, calls.Load())
			if tc.mcp {
				diff, err := srv.MCPBackend().GetPullDiff(ctx, item, true)
				require.NoError(t, err)
				require.Len(t, diff.Files, 1)
				require.EqualValues(t, 2, calls.Load())
			}
			resp := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/pulls/gh/acme/widget/1/diff", nil)
			require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			require.Contains(t, resp.Body.String(), "fork.txt")
			// A refresh during a later page sync still queues another read.
			page()
			page()
			unblock()
			srv.bg.Wait()
			require.EqualValues(t, 4, calls.Load())
		})
	}
}

func TestReaderJoinsVisibleRefresh(t *testing.T) {
	srv, database, _ := setupTestServer(t)
	serverfake.SeedPR(t, database, "acme", "widget", 1)
	repo, err := database.GetRepoByIdentity(t.Context(), serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(t, err)
	events, _ := srv.hub.Subscribe(t.Context(), false)
	const key = "pr:github:github.com:acme/widget#1"
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	require.True(t, srv.syncevents.EnqueueDetailSyncOrRerun(key, nil, repo.Repo, 1, func(context.Context) error { <-hold; return nil }))
	var attempts atomic.Int32
	start := func() bool {
		return srv.syncevents.StartDetailSyncOnce(key, nil, repo.Repo, 1, func(context.Context) error {
			attempts.Add(1)
			return errors.New("lookup failed")
		}, true)
	}
	var readers sync.WaitGroup
	for range 10 {
		readers.Go(func() { assert.True(t, start()) })
	}
	readers.Wait()
	require.False(t, srv.syncevents.EnqueueDetailSyncOrRerun(key, nil, repo.Repo, 1, func(context.Context) error {
		t.Error("visible refresh replaced a pending download")
		return nil
	}))
	release()
	srv.bg.Wait()
	require.EqualValues(t, 1, attempts.Load())
	select {
	case event := <-events:
		require.Equal(t, "data_changed", event.Event.Type)
	case <-time.After(5 * time.Second):
		t.Fatal("reader was not notified")
	}
	require.False(t, start())
}

func TestPageDownloadPreservesMutationRerun(t *testing.T) {
	srv, database, _ := setupTestServer(t)
	serverfake.SeedPR(t, database, "acme", "widget", 1)
	repo, err := database.GetRepoByIdentity(t.Context(), serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(t, err)
	events, _ := srv.hub.Subscribe(t.Context(), false)
	const key = "pr:github:github.com:acme/widget#1"
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	require.True(t, srv.syncevents.StartDetailSyncOnce(key, nil, repo.Repo, 1, func(context.Context) error {
		<-hold
		return errors.New("provider unavailable")
	}, false))
	var completed bool
	require.False(t, srv.syncevents.EnqueueDetailSyncOrRerunWithCompletion(key, nil, repo.Repo, 1, func(context.Context) error { return nil }, func(context.Context) { completed = true }))
	release()
	srv.bg.Wait()
	require.True(t, completed)
	select {
	case event := <-events:
		t.Fatalf("unexpected event without a waiting reader: %s", event.Event.Type)
	default:
	}
}

func TestEnqueueDetailSyncOrRerunRunsPendingAfterInFlight(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv, _, _ := setupTestServer(t)

	synctest.Test(t, func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		firstStarted := make(chan struct{})
		releaseFirst := make(chan struct{})
		secondDone := make(chan struct{})
		var calls atomic.Int64

		started := srv.syncevents.EnqueueDetailSyncOrRerun("pr:github:github.com:acme/widget#7", nil, db.Repo{}, 0, func(context.Context) error {
			calls.Add(1)
			close(firstStarted)
			<-releaseFirst
			return nil
		})
		require.True(started)
		synctest.Wait()
		<-firstStarted

		started = srv.syncevents.EnqueueDetailSyncOrRerun("pr:github:github.com:acme/widget#7", nil, db.Repo{}, 0, func(context.Context) error {
			calls.Add(1)
			close(secondDone)
			return nil
		})
		assert.False(started, "duplicate detail sync should report deduped while queuing a rerun")

		close(releaseFirst)
		synctest.Wait()
		<-secondDone
		assert.Equal(int64(2), calls.Load())
		srv.bg.Wait()
	})
}

func TestEnqueueDetailSyncOrRerunKeepsReplacedCompletion(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv, _, _ := setupTestServer(t)

	synctest.Test(t, func(t *testing.T) {
		assert := assert.New(t)
		require := require.New(t)
		const key = "pr:github:github.com:acme/widget#7"
		releaseFirst := make(chan struct{})
		var order []string
		record := func(step string) func(context.Context) error {
			return func(context.Context) error {
				order = append(order, step)
				return nil
			}
		}

		require.True(srv.syncevents.EnqueueDetailSyncOrRerun(key, nil, db.Repo{}, 0, func(context.Context) error {
			<-releaseFirst
			return nil
		}))
		synctest.Wait()

		// A mutation queues a rerun with follow-up work, then a plain refresh
		// replaces that rerun before the in-flight sync finishes.
		require.False(srv.syncevents.EnqueueDetailSyncOrRerunWithCompletion(
			key, nil, db.Repo{}, 0, record("mutation sync"),
			func(context.Context) { order = append(order, "mutation completion") },
		))
		require.False(srv.syncevents.EnqueueDetailSyncOrRerun(key, nil, db.Repo{}, 0, record("refresh sync")))

		close(releaseFirst)
		synctest.Wait()
		srv.bg.Wait()
		assert.Equal([]string{"refresh sync", "mutation completion"}, order)
	})
}

func TestEnqueuePRSyncBroadcastsSnapshotChanges(t *testing.T) {
	for _, tc := range []struct {
		name  string
		queue bool
	}{
		{"unchanged", false},
		{"queue", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serverfake.RunParallelServerTest(t)
			when := gh.Timestamp{Time: time.Now().UTC().Add(time.Minute).Truncate(time.Second)}
			comment, state := "original", "open"
			commentWhen := gh.Timestamp{Time: when.Add(time.Minute)}
			var timelineCalls atomic.Int64
			mock := &serverfake.MockGH{
				GetPullRequestFn: func(_ context.Context, _, _ string, number int) (*gh.PullRequest, error) {
					return &gh.PullRequest{ID: new(int64(1000)), Number: &number, State: &state, Title: new("Example pull"), Body: new("body"), CreatedAt: &when, UpdatedAt: &when, Head: &gh.PullRequestBranch{SHA: new("abc123"), Ref: new("feature")}, Base: &gh.PullRequestBranch{Ref: new("main")}}, nil
				},
				ListPRTimelineEventsFn: func(context.Context, string, string, int) ([]platformgithub.PullRequestTimelineEvent, error) {
					timelineCalls.Add(1)
					return []platformgithub.PullRequestTimelineEvent{{NodeID: "title-1", EventType: "renamed_title", PreviousTitle: "Old", CurrentTitle: "New", CreatedAt: when.Time}}, nil
				},
				ListIssueCommentsFn: func(context.Context, string, string, int) ([]*gh.IssueComment, error) {
					return []*gh.IssueComment{{ID: new(int64(99)), Body: &comment, CreatedAt: &commentWhen, UpdatedAt: &commentWhen}}, nil
				},
			}
			srv, database, syncer := setupTestServerWithMock(t, mock)
			serverfake.SeedPR(t, database, "acme", "widget", 1)
			input := &itemapi.RepoNumberInput{Provider: "github", Owner: "acme", Name: "widget", Number: 1}
			var fetchers map[string]*ghclient.GraphQLFetcher
			if tc.queue {
				queueServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					w.Header().Set("Content-Type", "application/json")
					switch {
					case strings.Contains(string(body), "isMergeQueueEnabled"):
						_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":{"state":"OPEN","baseRefName":"main","isMergeQueueEnabled":true,"mergeQueueEntry":{"position":1,"state":"AWAITING_CHECKS","enqueuedAt":"2026-10-14T19:05:15Z","estimatedTimeToMerge":240},"latestQueueEvent":{"nodes":[{"__typename":"AddedToMergeQueueEvent"}]}}}}}`)
					case strings.Contains(string(body), "configuration"):
						_, _ = io.WriteString(w, `{"data":{"repository":{"mergeQueue":{"configuration":{"mergeMethod":"SQUASH"}}}}}`)
					default:
						_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":{}}}}`)
					}
				}))
				t.Cleanup(queueServer.Close)
				fetchers = map[string]*ghclient.GraphQLFetcher{"github.com": ghclient.NewGraphQLFetcher(tokenauthtest.Source("token"), "github.com", nil, nil, ghclient.WithGraphQLEndpointForTesting(queueServer.URL))}
			}
			_, err := srv.activityapi.EnqueuePRSync(t.Context(), input)
			require.NoError(t, err)
			srv.bg.Wait()

			result, err := database.WriteDB().ExecContext(t.Context(), `UPDATE forge_mr_events SET metadata_json = '{"current_title":"New","previous_title":"Old"}' WHERE dedupe_key = 'timeline-title-1'`)
			require.NoError(t, err)
			rows, err := result.RowsAffected()
			require.NoError(t, err)
			require.EqualValues(t, 1, rows)

			if tc.queue {
				syncer.SetFetchers(fetchers)
			}

			oldHub := srv.hub
			srv.hub = syncevents.NewEventHub()
			oldHub.Close()
			defer srv.hub.Close()
			events, _ := srv.hub.Subscribe(t.Context(), false)
			_, err = srv.activityapi.EnqueuePRSync(t.Context(), input)
			require.NoError(t, err)
			srv.bg.Wait()
			require.EqualValues(t, 2, timelineCalls.Load())
			var change syncevents.Event
			var detailRefresh syncevents.Event
		drain:
			for {
				select {
				case event := <-events:
					switch event.Event.Type {
					case "data_changed":
						require.Empty(t, change.Type, "extra data_changed event")
						change = event.Event
					case "pr_detail_refreshed":
						detailRefresh = event.Event
					}
				default:
					break drain
				}
			}
			require.Equal(t, tc.queue, change.Type == "data_changed", "unexpected refresh event")
			require.Equal(t, tc.queue, detailRefresh.Type == "pr_detail_refreshed", "unexpected pr_detail_refreshed event")
			if !tc.queue {
				return
			}
			payload, err := json.Marshal(change.Data)
			require.NoError(t, err)
			var data struct {
				Repositories []struct {
					Provider     string `json:"provider"`
					PlatformHost string `json:"platform_host"`
					RepoPath     string `json:"repo_path"`
				} `json:"repositories"`
			}
			require.NoError(t, json.Unmarshal(payload, &data))
			require.Len(t, data.Repositories, 1)
			require.Equal(t, "github", data.Repositories[0].Provider)
			require.Equal(t, "github.com", data.Repositories[0].PlatformHost)
			require.Equal(t, "acme/widget", data.Repositories[0].RepoPath)
			assert.Never(t, func() bool {
				select {
				case event := <-events:
					return event.Event.Type == "data_changed"
				default:
					return false
				}
			}, syncevents.DataChangedInterval+200*time.Millisecond, 10*time.Millisecond, "extra data_changed event")
		})
	}
}

func TestEnqueuePRSyncBroadcastsPRDetailRefreshedOnInitialHydration(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	when := gh.Timestamp{Time: time.Now().UTC().Add(time.Minute).Truncate(time.Second)}
	state := "open"
	mock := &serverfake.MockGH{
		GetPullRequestFn: func(_ context.Context, _, _ string, number int) (*gh.PullRequest, error) {
			return &gh.PullRequest{
				ID:        new(int64(1000)),
				Number:    &number,
				State:     &state,
				Title:     new("Example pull"),
				Body:      new("body"),
				CreatedAt: &when,
				UpdatedAt: &when,
				Head:      &gh.PullRequestBranch{SHA: new("abc123"), Ref: new("feature")},
				Base:      &gh.PullRequestBranch{Ref: new("main")},
			}, nil
		},
	}
	srv, database, _ := setupTestServerWithMock(t, mock)
	serverfake.SeedPR(t, database, "acme", "widget", 1)

	events, _ := srv.hub.Subscribe(t.Context(), false)
	input := &itemapi.RepoNumberInput{Provider: "github", Owner: "acme", Name: "widget", Number: 1}
	_, err := srv.activityapi.EnqueuePRSync(t.Context(), input)
	require.NoError(t, err)
	srv.bg.Wait()

	var refreshPayload struct {
		Provider     string `json:"provider"`
		PlatformHost string `json:"platform_host"`
		RepoPath     string `json:"repo_path"`
		Owner        string `json:"owner"`
		Name         string `json:"name"`
		Number       int    `json:"number"`
	}
	foundRefresh := false
drain:
	for {
		select {
		case event := <-events:
			if event.Event.Type == "pr_detail_refreshed" {
				raw, marshalErr := json.Marshal(event.Event.Data)
				require.NoError(t, marshalErr)
				require.NoError(t, json.Unmarshal(raw, &refreshPayload))
				foundRefresh = true
			}
		default:
			break drain
		}
	}
	require.True(t, foundRefresh, "initial detail hydration must broadcast pr_detail_refreshed")
	assert.Equal(t, "github", refreshPayload.Provider)
	assert.Equal(t, "github.com", refreshPayload.PlatformHost)
	assert.Equal(t, "acme/widget", refreshPayload.RepoPath)
	assert.Equal(t, "acme", refreshPayload.Owner)
	assert.Equal(t, "widget", refreshPayload.Name)
	assert.Equal(t, 1, refreshPayload.Number)
}
