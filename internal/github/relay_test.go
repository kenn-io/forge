package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cenkalti/backoff/v7"
	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/activityrelay"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

// relayStatuses forwards every published relay status so tests wait on the
// exact transition they care about instead of polling.
func relayStatuses(t *testing.T, syncer *Syncer) <-chan RelayStatus {
	t.Helper()
	statuses := make(chan RelayStatus, 256)
	syncer.SetOnStatusChange(func(status *SyncStatus) {
		if status.Relay != nil {
			statuses <- *status.Relay
		}
	})
	return statuses
}

func awaitRelayStatus(t *testing.T, statuses <-chan RelayStatus, matches func(RelayStatus) bool) RelayStatus {
	t.Helper()
	for {
		select {
		case status := <-statuses:
			if matches(status) {
				return status
			}
		case <-time.After(10 * time.Second):
			require.FailNow(t, "relay status transition did not arrive")
		}
	}
}

func TestRelaySubscriptionStatusAndRecentActivity(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	ctx, cancel := context.WithCancel(t.Context())
	database := openTestDB(t)
	budget := NewSyncBudget(1)
	budget.Spend(1) // Received events must be visible even while refreshes wait for budget.
	repos := []RepoRef{
		{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001), Owner: "team", Name: "project"},
		{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(1003), Archived: true},
		{Platform: platform.KindGitLab, PlatformHost: "gitlab.example.com", Key: platform.RepositoryIDKey(123)},
	}
	syncer := NewSyncer(nil, database, nil, repos, time.Minute, nil, map[string]*SyncBudget{"github.com": budget})
	assert.Nil(syncer.Status().Relay)
	statuses := relayStatuses(t, syncer)
	feed := new(activityrelay.Broadcaster)
	_, handler := activityrelay.Handlers(feed, nil)
	var unavailable atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		syncer.RunRelay(ctx, RelayOptions{URL: server.URL, Client: server.Client(), Backoff: backoff.NewConstantBackOff(time.Millisecond)})
	}()
	t.Cleanup(func() { cancel(); <-stopped })
	connected := awaitRelayStatus(t, statuses, func(status RelayStatus) bool { return status.Connected })
	assert.Empty(connected.Recent)
	var hints []activityrelay.Hint
	for number := 1; number <= 25; number++ {
		hints = append(hints, activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: 1001, Target: activityrelay.Issue, Number: number})
	}
	hints = append(hints,
		activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: 1099, Target: activityrelay.Issue, Number: 99},
		activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: 1003, Target: activityrelay.Repository},
	)
	feed.Publish(hints)
	status := awaitRelayStatus(t, statuses, func(status RelayStatus) bool {
		return len(status.Recent) == 20 && status.Recent[0].Number == 25
	})
	assert.Equal(6, status.Recent[19].Number)
	assert.Equal("team/project", status.Recent[0].Repository)
	assert.True(status.Connected)
	assert.False(status.Recent[0].ReceivedAt.IsZero())
	assert.Greater(status.Recent[0].ID, status.Recent[1].ID)
	syncer.publishStatus(&SyncStatus{Running: true})
	assert.Equal(status, *syncer.Status().Relay, "ordinary sync must preserve relay activity")
	published := syncer.Status()
	unavailable.Store(true)
	server.CloseClientConnections()
	disconnected := awaitRelayStatus(t, statuses, func(status RelayStatus) bool { return !status.Connected })
	assert.Equal(status.Recent, disconnected.Recent)
	assert.True(published.Relay.Connected, "a published snapshot must not change after a later transition")
	unavailable.Store(false)
	awaitRelayStatus(t, statuses, func(status RelayStatus) bool { return status.Connected })
	assert.Len(syncer.Status().Relay.Recent, 20, "reconnecting must not replay activity")
}

func TestRelayProtocolWarningSurvivesReconnectUntilValidHint(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"payload", "version"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			database := openTestDB(t)
			syncer := NewSyncer(nil, database, nil, nil, time.Minute, nil, nil)
			statuses := relayStatuses(t, syncer)
			var connections atomic.Int32
			recoverFeed := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if connections.Add(1) == 1 {
					if failure == "version" {
						w.Header().Set("X-Kenn-Forge-Relay-Protocol", "999")
						fmt.Fprint(w, ": connected\n\n")
						http.NewResponseController(w).Flush()
						<-r.Context().Done()
						return
					}
					fmt.Fprint(w, "event: hint\ndata: {\"provider\":\"github\",\"host\":\"github.com\",\"repository_id\":\"R_legacy\",\"target\":\"issue\",\"number\":7}\n\n")
					return
				}
				fmt.Fprint(w, ": connected\n\n")
				http.NewResponseController(w).Flush()
				select {
				case <-r.Context().Done():
					return
				case <-recoverFeed:
				}
				// A valid hint proves decoding works even for an untracked repository.
				fmt.Fprint(w, "event: hint\ndata: {\"provider\":\"github\",\"host\":\"github.com\",\"repository_id\":1001,\"target\":\"issue\",\"number\":7}\n\n")
				http.NewResponseController(w).Flush()
				<-r.Context().Done()
			}))
			t.Cleanup(server.Close)
			ctx, cancel := context.WithCancel(t.Context())
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				syncer.RunRelay(ctx, RelayOptions{URL: server.URL, Client: server.Client(), Backoff: backoff.NewConstantBackOff(time.Millisecond)})
			}()
			t.Cleanup(func() { cancel(); <-stopped })
			failed := awaitRelayStatus(t, statuses, func(status RelayStatus) bool { return status.Incompatible })
			require.False(failed.Connected)
			reconnected := awaitRelayStatus(t, statuses, func(status RelayStatus) bool { return status.Connected })
			require.True(reconnected.Incompatible, "opening a new stream must not erase the decoding failure")
			close(recoverFeed)
			awaitRelayStatus(t, statuses, func(status RelayStatus) bool { return status.Connected && !status.Incompatible })
		})
	}
}

func TestRelayTargetedChecksAndBudgetGate(t *testing.T) {
	require := require.New(t)
	t.Parallel()
	assert := assert.New(t)
	database := openTestDB(t)
	ctx := t.Context()
	repoID, err := reposeed.Seed(ctx, database, db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1002), Owner: "team", Name: "project",
	})
	require.NoError(err)
	for _, number := range []int{7, 8} {
		_, err = database.UpsertMergeRequest(ctx, &db.MergeRequest{
			RepoID: repoID, Number: number, PlatformID: int64(number), PlatformExternalID: "pr-" + strconv.Itoa(number),
			Title: "Test PR", State: "open", PlatformHeadSHA: "abcdef", CIStatus: "pending",
			CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		})
		require.NoError(err)
	}
	provider := &mockClient{
		checkRuns: []*gh.CheckRun{{Name: new("ci"), Status: new("completed"), Conclusion: new("success")}},
		ciStatus:  &gh.CombinedStatus{State: new("success")},
	}
	budget := NewSyncBudget(100)
	// A cached catalog ref need not carry GitHub's numeric REST ID.
	repo := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(1002), Owner: "team", Name: "project"}
	syncer := NewSyncer(map[string]Client{"github.com": provider}, database, nil, []RepoRef{repo}, time.Minute, nil, map[string]*SyncBudget{"github.com": budget})
	syncer.SetAirplaneMode(true)
	hint := activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: 1002, Target: activityrelay.PullRequestChecks, Number: 7}
	budget.Spend(100 - (ciRefreshCalls*wireAttemptsPerRequest - 1))
	require.NoError(syncer.refreshRelayHint(WithSyncBudget(ctx), hint))
	assert.Zero(provider.getCombinedCalls.Load(), "a budget short of a full CI read drops the hint instead of spending")
	budget.Reset()
	var notified int
	syncer.SetOnRelayRefresh(func(_ context.Context, id int64, target string, number int) {
		assert.Equal(repoID, id)
		assert.Equal(activityrelay.PullRequestChecks, target)
		notified = number
	})
	require.NoError(syncer.refreshRelayHint(WithSyncBudget(ctx), hint))
	assert.Equal(7, notified)
	assert.Equal(int32(1), provider.getCombinedCalls.Load())
	updated, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(err)
	assert.Equal("success", updated.CIStatus)
	unrelated, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 8)
	require.NoError(err)
	assert.Equal("pending", unrelated.CIStatus)
	for _, state := range []db.MergeRequestState{"closed", "merged"} {
		updated.State = state
		_, err = database.UpsertMergeRequest(ctx, updated)
		require.NoError(err)
		require.NoError(syncer.refreshRelayHint(WithSyncBudget(ctx), hint))
	}
	hint.Number = 99
	require.NoError(syncer.refreshRelayHint(WithSyncBudget(ctx), hint))
	updated.State, updated.PlatformHeadSHA = db.MergeRequestStateOpen, ""
	_, err = database.UpsertMergeRequest(ctx, updated)
	require.NoError(err)
	hint.Number = 7
	require.NoError(syncer.refreshRelayHint(WithSyncBudget(ctx), hint))
	assert.Equal(int32(1), provider.getCombinedCalls.Load(), "closed, unknown, and headless PRs do not spend CI budget")
}

func TestRelayWorkflowNotificationBypassesBackgroundReserve(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	database := openTestDB(t)
	repo := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001), Owner: "team", Name: "project"}
	repoID, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{
		Platform: "github", PlatformHost: repo.PlatformHost, Key: repo.Key, Owner: repo.Owner, Name: repo.Name,
	})
	require.NoError(err)
	quota := NewQuotaRegistry()
	quota.UpdateSnapshot(HostIdentity(repo.PlatformHost), QuotaResourceREST, Rate{
		Limit: 5000, Remaining: RateReserveBuffer, Reset: time.Now().UTC().Add(time.Hour),
	})
	syncer := NewSyncer(nil, database, nil, []RepoRef{repo}, time.Minute, nil, nil)
	syncer.SetQuotaRegistry(quota)
	require.True(syncer.backgroundReserveExhausted(repo, QuotaResourceREST, false))
	var notified []string
	syncer.SetOnRelayRefresh(func(_ context.Context, id int64, target string, _ int) {
		assert.Equal(repoID, id)
		notified = append(notified, target)
	})
	for _, target := range []string{activityrelay.RepositoryRefs, activityrelay.WorkflowRuns} {
		require.NoError(syncer.refreshRelayHint(WithSyncBudget(t.Context()), activityrelay.Hint{
			Provider: "github", Host: repo.PlatformHost, RepositoryID: 1001, Target: target,
		}))
	}
	assert.Equal([]string{activityrelay.WorkflowRuns}, notified, "only the notification bypasses the background quota gate")
}

func TestRelayChecksRefreshImmediatelyAndKeepEventsDuringRefresh(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		require := require.New(t)
		assert := assert.New(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		database := openTestDB(t)
		repo := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001), Owner: "team", Name: "project"}
		repoID, err := reposeed.Seed(ctx, database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001), Owner: "team", Name: "project"})
		require.NoError(err)
		_, err = database.UpsertMergeRequest(ctx, &db.MergeRequest{
			RepoID: repoID, Number: 7, PlatformID: 7, PlatformExternalID: "pr-7", State: "open", PlatformHeadSHA: "abcdef", CIStatus: "pending",
			CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		})
		require.NoError(err)
		started := make(chan time.Time, 2)
		finish := make(chan struct{}, 2)
		provider := &mockClient{ciStatus: &gh.CombinedStatus{State: new("success")}}
		provider.listCheckRunsForRefFn = func(ctx context.Context, _, _, _ string) ([]*gh.CheckRun, error) {
			started <- time.Now()
			select {
			case <-finish:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []*gh.CheckRun{{Name: new("ci"), Status: new("completed"), Conclusion: new("success")}}, nil
		}
		syncer := NewSyncer(map[string]Client{"github.com": provider}, database, nil, []RepoRef{repo}, time.Minute, nil, nil)
		refreshed := make(chan struct{}, 2)
		syncer.SetOnRelayRefresh(func(context.Context, int64, string, int) { refreshed <- struct{}{} })
		queue := &relayQueue{signal: make(chan struct{}, 1)}
		go syncer.drainRelayQueue(ctx, queue)
		hint := activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: 1001, Target: activityrelay.PullRequestChecks, Number: 7}
		begin := time.Now()
		queue.push(hint)
		first := <-started
		assert.Equal(begin, first, "Forge must not add another delay after the relay batch")
		queue.push(hint) // A completion arriving during the provider request must survive it.
		finish <- struct{}{}
		<-refreshed
		second := <-started
		assert.Equal(first, second, "a new hint received during a request stays ready to run")
		finish <- struct{}{}
		<-refreshed
		time.Sleep(time.Minute)
		synctest.Wait()
		assert.Empty(started, "no refresh runs without another hint")
		assert.Equal(int32(2), provider.getCombinedCalls.Load())
		updated, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
		require.NoError(err)
		assert.Equal("success", updated.CIStatus)
	})
}

func TestRelayPullRequestUpdatesDoNotWaitForOtherWork(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		require := require.New(t)
		assert := assert.New(t)
		ctx, cancel := context.WithCancel(t.Context())
		database := openTestDB(t)
		providerID := testRepoID("team", "project")
		repo := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(providerID), Owner: "team", Name: "project"}
		repoID, err := reposeed.Seed(ctx, database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: repo.Key, Owner: repo.Owner, Name: repo.Name})
		require.NoError(err)
		busyID := testRepoID("team", "busy")
		busy := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(busyID), Owner: "team", Name: "busy"}
		_, err = reposeed.Seed(ctx, database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: busy.Key, Owner: busy.Owner, Name: busy.Name})
		require.NoError(err)
		now := time.Now().UTC()
		for _, number := range []int{1, 2, 3, 4, 7} {
			_, err = database.UpsertMergeRequest(ctx, &db.MergeRequest{
				RepoID: repoID, Number: number, PlatformID: int64(number) * 1000, Title: "Old title", State: "open",
				BaseBranch: "main", PlatformHeadSHA: "head-" + strconv.Itoa(number), CIStatus: "success", CIObservedAt: &now, CreatedAt: now, UpdatedAt: now,
			})
			require.NoError(err)
		}
		block := func(ctx context.Context, release <-chan struct{}) error {
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		pullChecks := make(chan struct{})
		provider := &mockClient{
			ciStatus: &gh.CombinedStatus{State: new("success")},
			getPullRequestFn: func(_ context.Context, _, _ string, number int) (*gh.PullRequest, error) {
				pr := buildOpenPRWithSHA(number, now.Add(time.Minute), "head-"+strconv.Itoa(number))
				pr.Title = new("New title")
				return pr, nil
			},
			// Only pull request 7's checks can finish; the others stay busy.
			listCheckRunsForRefFn: func(ctx context.Context, _, _, sha string) ([]*gh.CheckRun, error) {
				if sha == "head-7" {
					return nil, block(ctx, pullChecks)
				}
				return nil, block(ctx, nil)
			},
			listOpenPRsFn: func(ctx context.Context, _, _ string) ([]*gh.PullRequest, error) {
				return nil, block(ctx, nil)
			},
		}
		syncer := NewSyncer(map[string]Client{"github.com": provider}, database, nil, []RepoRef{repo, busy}, time.Minute, nil, nil)
		refreshed := make(chan int, 4)
		syncer.SetOnRelayRefresh(func(_ context.Context, _ int64, _ string, number int) { refreshed <- number })
		queue := &relayQueue{signal: make(chan struct{}, 1)}
		drained := make(chan struct{})
		go func() { defer close(drained); syncer.drainRelayQueue(ctx, queue) }()
		t.Cleanup(func() { cancel(); <-drained })

		hint := activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: providerID}
		for number := 1; number <= 4; number++ {
			hint.Target, hint.Number = activityrelay.PullRequestChecks, number
			queue.push(hint)
		}
		queue.push(activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: busyID, Target: relayPullIndex})
		hint.Target, hint.Number = activityrelay.PullRequest, 7
		queue.push(hint)

		synctest.Wait()
		require.Len(refreshed, 1, "the stored pull request is announced while its checks and other work are unfinished")
		assert.Equal(7, <-refreshed)
		stored, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
		require.NoError(err)
		assert.Equal("New title", stored.Title)

		close(pullChecks)
		synctest.Wait()
		require.Len(refreshed, 1, "the finished refresh is announced too")
		assert.Equal(7, <-refreshed)
	})
}

// GitHub refuses an account's requests past 900 a minute. A pull request with a
// long history takes many pages, so the limit has to count each request sent.
func TestRelayBurstStaysWithinGitHubRequestsPerMinute(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const pulls, pages = 40, 30
		require := require.New(t)
		assert := assert.New(t)
		ctx, cancel := context.WithCancel(t.Context())
		database := openTestDB(t)
		providerID := testRepoID("team", "project")
		repo := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(providerID), Owner: "team", Name: "project"}
		_, err := reposeed.Seed(ctx, database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: repo.Key, Owner: repo.Owner, Name: repo.Name})
		require.NoError(err)
		var sent, refreshed atomic.Int32
		transport := WrapSyncBudgetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			sent.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
		}), nil)
		provider := &mockClient{getPullRequestFn: func(ctx context.Context, _, _ string, number int) (*gh.PullRequest, error) {
			for range pages {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/page", nil)
				if err != nil {
					return nil, err
				}
				resp, err := transport.RoundTrip(req)
				if err != nil {
					return nil, err
				}
				if err := resp.Body.Close(); err != nil {
					return nil, err
				}
			}
			refreshed.Add(1)
			return buildOpenPR(number, time.Now().UTC()), nil
		}}
		syncer := NewSyncer(map[string]Client{"github.com": provider}, database, nil, []RepoRef{repo}, time.Minute, nil, nil)
		queue := &relayQueue{signal: make(chan struct{}, 1)}
		drained := make(chan struct{})
		go func() { defer close(drained); syncer.drainRelayQueue(ctx, queue) }()
		t.Cleanup(func() { cancel(); <-drained })

		for number := 1; number <= pulls; number++ {
			queue.push(activityrelay.Hint{
				Provider: "github", Host: "github.com", RepositoryID: providerID, Target: activityrelay.PullRequest, Number: number,
			})
		}
		synctest.Wait()
		assert.GreaterOrEqual(sent.Load(), int32(200), "a minute as busy as 99 in 100 does not wait")
		time.Sleep(time.Minute)
		synctest.Wait()
		assert.LessOrEqual(sent.Load(), int32(600))
		time.Sleep(3 * time.Minute)
		synctest.Wait()
		assert.Equal(int32(pulls), refreshed.Load(), "every pull request is still refreshed")
	})
}

func TestRelayPushAnnouncesPullRequestOnlyWithItsChecks(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	for name, stored := range map[string]db.MergeRequest{
		"push not stored yet":          {BaseBranch: "main", PlatformHeadSHA: "old-head", CIStatus: "success", CIObservedAt: &now},
		"push stored by the list read": {BaseBranch: "main", PlatformHeadSHA: "new-head"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			assert := assert.New(t)
			ctx := WithSyncBudget(t.Context())
			database := openTestDB(t)
			providerID := testRepoID("team", "project")
			repo := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(providerID), Owner: "team", Name: "project"}
			repoID, err := reposeed.Seed(ctx, database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: repo.Key, Owner: repo.Owner, Name: repo.Name})
			require.NoError(err)
			stored.RepoID, stored.Number, stored.PlatformID, stored.State = repoID, 7, 7000, db.MergeRequestStateOpen
			stored.CreatedAt, stored.UpdatedAt = now, now
			_, err = database.UpsertMergeRequest(ctx, &stored)
			require.NoError(err)
			provider := &mockClient{
				ciStatus: &gh.CombinedStatus{State: new("success")},
				getPullRequestFn: func(context.Context, string, string, int) (*gh.PullRequest, error) {
					return buildOpenPRWithSHA(7, now.Add(time.Minute), "new-head"), nil
				},
				checkRuns: []*gh.CheckRun{{Name: new("ci"), Status: new("completed"), Conclusion: new("failure")}},
			}
			syncer := NewSyncer(map[string]Client{"github.com": provider}, database, nil, []RepoRef{repo}, time.Minute, nil, nil)
			var announced []string
			syncer.SetOnRelayRefresh(func(ctx context.Context, _ int64, _ string, _ int) {
				current, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
				require.NoError(err)
				announced = append(announced, current.PlatformHeadSHA+" "+current.CIStatus)
			})
			require.NoError(syncer.refreshRelayHint(ctx, activityrelay.Hint{
				Provider: "github", Host: "github.com", RepositoryID: providerID, Target: activityrelay.PullRequest, Number: 7,
			}))
			assert.Equal([]string{"new-head failure"}, announced, "a new commit must not be shown without its checks")
		})
	}
}

func TestRelayPushDoesNotOverlapPullRequestRefresh(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		require := require.New(t)
		assert := assert.New(t)
		ctx, cancel := context.WithCancel(t.Context())
		database := openTestDB(t)
		providerID := testRepoID("team", "project")
		repo := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(providerID), Owner: "team", Name: "project"}
		repoID, err := reposeed.Seed(ctx, database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Key: repo.Key, Owner: repo.Owner, Name: repo.Name})
		require.NoError(err)
		now := time.Now().UTC()
		_, err = database.UpsertMergeRequest(ctx, &db.MergeRequest{
			RepoID: repoID, Number: 7, PlatformID: 7000, State: "open", PlatformHeadSHA: "head",
			CIStatus: "success", CIObservedAt: &now, CreatedAt: now, UpdatedAt: now,
		})
		require.NoError(err)
		checksReady := make(chan struct{})
		var listReads atomic.Int32
		pull := buildOpenPRWithSHA(7, now.Add(time.Minute), "head")
		provider := &mockClient{
			ciStatus: &gh.CombinedStatus{State: new("success")},
			getPullRequestFn: func(context.Context, string, string, int) (*gh.PullRequest, error) {
				return pull, nil
			},
			listOpenPRsFn: func(context.Context, string, string) ([]*gh.PullRequest, error) {
				listReads.Add(1)
				return []*gh.PullRequest{pull}, nil
			},
			listCheckRunsForRefFn: func(ctx context.Context, _, _, _ string) ([]*gh.CheckRun, error) {
				select {
				case <-checksReady:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return []*gh.CheckRun{{Name: new("ci"), Status: new("completed"), Conclusion: new("failure")}}, nil
			},
		}
		syncer := NewSyncer(map[string]Client{"github.com": provider}, database, nil, []RepoRef{repo}, time.Minute, nil, nil)
		queue := &relayQueue{signal: make(chan struct{}, 1)}
		drained := make(chan struct{})
		go func() { defer close(drained); syncer.drainRelayQueue(ctx, queue) }()
		t.Cleanup(func() { cancel(); <-drained })

		hint := activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: providerID, Target: activityrelay.PullRequest, Number: 7}
		syncer.receiveRelayHint(hint, nil, nil, queue)
		synctest.Wait()
		hint.Target, hint.Number = activityrelay.RepositoryRefs, 0
		syncer.receiveRelayHint(hint, nil, nil, queue)
		synctest.Wait()
		assert.Zero(listReads.Load(), "the push must wait for the pull request refresh")
		close(checksReady)
		synctest.Wait()
		assert.Equal(int32(1), listReads.Load())
		stored, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
		require.NoError(err)
		assert.Equal("failure", stored.CIStatus)
	})
}

func TestRelayQueueGivesRepositoryWideWorkATurn(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	queue := &relayQueue{signal: make(chan struct{}, 1)}
	hint := func(repository int64, target string, number int) activityrelay.Hint {
		return activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: repository, Target: target, Number: number}
	}
	next := func(want activityrelay.Hint) {
		t.Helper()
		got, ok := queue.pop()
		require.True(ok)
		require.Equal(want, got)
	}
	idle := func() {
		t.Helper()
		_, ok := queue.pop()
		require.False(ok)
	}
	running, index := hint(1001, activityrelay.PullRequest, 7), hint(1001, relayPullIndex, 0)
	later, elsewhere := hint(1001, activityrelay.PullRequest, 8), hint(1002, activityrelay.PullRequest, 9)
	queue.push(running)
	next(running)
	for _, waiting := range []activityrelay.Hint{index, later, elsewhere} {
		queue.push(waiting)
	}
	next(elsewhere)
	idle() // The index waits for 7, and 8 must not overtake it.
	queue.done(running)
	next(index)
	idle() // 8 waits while the index runs.
	queue.done(index)
	next(later)
	queue.done(later)
	queue.done(elsewhere)

	// An index that waits only for a free slot still keeps its place.
	busy := []activityrelay.Hint{hint(1003, relayPullIndex, 0), hint(1004, relayPullIndex, 0)}
	for _, other := range busy {
		queue.push(other)
		next(other)
	}
	queue.push(index)
	queue.push(later)
	idle()
	queue.done(busy[0])
	next(index)
}

func TestRelayQueueRunsOneRefreshPerPullRequest(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	queue := &relayQueue{signal: make(chan struct{}, 1)}
	checks := activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: 1001, Target: activityrelay.PullRequestChecks, Number: 7}
	details, other := checks, checks
	details.Target = activityrelay.PullRequest
	other.Target, other.Number = activityrelay.PullRequest, 8
	for _, hint := range []activityrelay.Hint{checks, details, other} {
		queue.push(hint)
	}
	first, ok := queue.pop()
	require.True(ok)
	require.Equal(checks, first)
	second, ok := queue.pop()
	require.True(ok)
	require.Equal(other, second, "another pull request must not wait behind a busy one")
	_, ok = queue.pop()
	require.False(ok, "details wait while the same pull request's checks refresh")
	queue.done(checks)
	third, ok := queue.pop()
	require.True(ok)
	require.Equal(details, third)
}

func TestRelayQueueCoalescesAndSkipsDisabledSync(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	queue := &relayQueue{signal: make(chan struct{}, 1)}
	hint := activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: 1002, Target: activityrelay.Issue, Number: 9}
	other := hint
	other.Number = 10
	queue.push(hint)
	queue.push(hint)
	queue.push(other)
	first, ok := queue.pop()
	require.True(ok)
	second, ok := queue.pop()
	require.True(ok)
	_, ok = queue.pop()
	assert.False(ok, "repeated hints for one target coalesce while waiting")
	assert.Equal([]activityrelay.Hint{hint, other}, []activityrelay.Hint{first, second})

	database := openTestDB(t)
	syncer := NewSyncer(nil, database, nil, []RepoRef{{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(1002), Owner: "team", Name: "project"}}, time.Minute, nil, nil)
	syncer.DisableSync()
	syncer.receiveRelayHint(hint, nil, nil, queue)
	_, ok = queue.pop()
	assert.False(ok, "hints are ignored while syncing is disabled")
	assert.Nil(syncer.Status().Relay)
}

func TestRelayQueueReservesRoomForWorkflowUpdates(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	queue := &relayQueue{
		signal:          make(chan struct{}, 1),
		limit:           8,
		workflowReserve: 4,
	}
	for number := 1; number <= 9; number++ {
		queue.push(activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: 1001, Target: activityrelay.PullRequestChecks, Number: number})
	}
	var expected []activityrelay.Hint
	for i := range 5 {
		hint := activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: int64(2000 + i), Target: activityrelay.WorkflowRuns}
		queue.push(hint)
		queue.push(hint)
		if i < 4 {
			expected = append(expected, hint)
		}
	}
	var workflows []activityrelay.Hint
	var checks int
	for hint, ok := queue.pop(); ok; hint, ok = queue.pop() {
		if hint.Target == activityrelay.WorkflowRuns {
			workflows = append(workflows, hint)
		} else {
			checks++
		}
		queue.done(hint)
	}
	require.Equal(expected, workflows, "workflow updates have bounded, coalesced space beyond a full check queue")
	require.Equal(8, checks)
}

func TestRelayRepositoryHintsRespectBudgetAdmission(t *testing.T) {
	t.Parallel()
	for _, target := range []string{activityrelay.Repository, activityrelay.RepositoryRefs, relayPullIndex} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			assert := assert.New(t)
			ctx := WithSyncBudget(t.Context())
			database := openTestDB(t)
			repo := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(1002), Owner: "team", Name: "project"}
			_, err := reposeed.Seed(ctx, database, db.RepoIdentity{
				Platform: "github", PlatformHost: "github.com", Key: repo.Key, Owner: repo.Owner, Name: repo.Name,
			})
			require.NoError(err)
			budget := NewSyncBudgetWithEssentialReserve(100)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/api/v3/repositories/1002" {
					_, _ = w.Write([]byte(`{"id":1002,"name":"project","owner":{"login":"team"},"default_branch":"main","has_issues":true}`))
					return
				}
				_, _ = w.Write([]byte(`[]`))
			}))
			t.Cleanup(server.Close)
			client, err := NewClient(testTokenSource("token"), "github.com", nil, budget, WithBaseURLForTesting(server.URL))
			require.NoError(err)
			syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, []RepoRef{repo}, time.Minute, nil, map[string]*SyncBudget{"github.com": budget})
			var refreshed int
			syncer.SetOnRelayRefresh(func(context.Context, int64, string, int) { refreshed++ })
			hint := activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: 1002, Target: target}

			// Both the reserve alone and less than the conservative refresh cost
			// must leave the hint to ordinary syncing, without any provider I/O.
			for _, spent := range []int{90, 65} {
				budget.Reset()
				budget.Spend(spent)
				require.NoError(syncer.refreshRelayHint(ctx, hint))
				assert.Zero(requests.Load())
				assert.Equal(spent, budget.Spent())
				assert.Zero(refreshed)
			}

			budget.Reset()
			budget.Spend(64)
			require.NoError(syncer.refreshRelayHint(ctx, hint))
			assert.Positive(requests.Load(), "an affordable hint must refresh the provider")
			assert.Equal(1, refreshed)
		})
	}
}

func TestRelayDisabledIssueRespectsCooldown(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	database := openTestDB(t)
	ref := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Owner: "team", Name: "project", Key: platform.RepositoryIDKey(testRepoID("team", "project"))}
	_, err := reposeed.Seed(ctx, database, verifiedGitHubRepoIdentity("github.com", ref.Owner, ref.Name))
	require.NoError(err)
	provider := &partialFailureMock{}
	var calls int
	provider.getIssueFn = func(context.Context, string, string, int) (*gh.Issue, error) {
		calls++
		return nil, platform.RepositoryFeatureDisabled(platform.KindGitHub, "github.com", platform.RepositoryFeatureIssues, errors.New("issues disabled"))
	}
	syncer := NewSyncer(map[string]Client{"github.com": provider}, database, nil, []RepoRef{ref}, time.Minute, nil, testBudget(1000))
	now := time.Now().UTC()
	syncer.now = func() time.Time { return now }
	hint := activityrelay.Hint{Provider: "github", Host: "github.com", RepositoryID: testRepoID("team", "project"), Target: activityrelay.Issue, Number: 9}
	require.NoError(syncer.refreshRelayHint(WithSyncBudget(ctx), hint))
	require.NoError(syncer.refreshRelayHint(WithSyncBudget(ctx), hint))
	assert.Equal(1, calls, "disabled features must not be retried for every hint")
	now = now.Add(24*time.Hour + time.Second)
	require.NoError(syncer.refreshRelayHint(WithSyncBudget(ctx), hint))
	assert.Equal(2, calls)
}

func TestRelayRefsDoesNotConsumeNormalSyncListChange(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	database := openTestDB(t)
	repo := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(1002), Owner: "team", Name: "project"}
	repoID, err := reposeed.Seed(ctx, database, db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Key: repo.Key, Owner: repo.Owner, Name: repo.Name,
	})
	require.NoError(err)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/repositories/1002":
			_, _ = fmt.Fprint(w, `{"id":1002,"name":"project","owner":{"login":"team"},"default_branch":"main","has_issues":true}`)
		case "/api/v3/repos/team/project/pulls":
			if r.Header.Get("If-None-Match") == `"new-base"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"new-base"`)
			_, _ = fmt.Fprint(w, `[{"id":700,"number":7,"title":"Test PR","state":"open","head":{"sha":"head","ref":"feature"},"base":{"sha":"new-base","ref":"main","repo":{"id":1002,"name":"project","owner":{"login":"team"}}},"created_at":"2026-09-01T00:00:00Z","updated_at":"2026-09-01T00:00:00Z"}]`)
		default:
			http.Error(w, "unexpected provider request", http.StatusNotFound)
		}
	}))
	t.Cleanup(provider.Close)
	client, err := NewClient(testTokenSource("token"), "github.com", nil, nil, WithBaseURLForTesting(provider.URL))
	require.NoError(err)
	syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, []RepoRef{repo}, time.Minute, nil, testBudget(1000))
	t.Cleanup(syncer.Stop)
	for range 3 {
		require.NoError(syncer.refreshRelayHint(WithSyncBudget(ctx), activityrelay.Hint{
			Provider: "github", Host: "github.com", RepositoryID: 1002, Target: relayPullIndex,
		}))
	}
	stored, err := database.GetMergeRequestByRepoIDAndNumber(ctx, repoID, 7)
	require.NoError(err)
	require.NotNil(stored)
	assert.Equal(int64(2), stored.SnapshotRevision, "repeated relay hints leave indexed pull requests alone")
	assert.Equal("new-base", stored.PlatformBaseSHA)
	assert.Empty(stored.MergeableState, "the relay list read has not observed mergeability")

	// Normal sync must still see a changed list so it can run its GraphQL
	// mergeability refresh. The relay only indexed the REST list fields.
	prs, err := client.ListOpenPullRequests(ctx, repo.Owner, repo.Name)
	require.NoError(err)
	require.Len(prs, 1)
	assert.Equal(7, prs[0].GetNumber())
	_, err = client.ListOpenPullRequests(ctx, repo.Owner, repo.Name)
	assert.True(platformgithub.IsNotModified(err), "normal sync still benefits from its own list ETag")
}

func TestSyncRefreshesMergeabilityAfterBaseChange(t *testing.T) {
	t.Parallel()
	for _, relay := range []bool{false, true} {
		t.Run(fmt.Sprintf("relay=%v", relay), func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			assert := assert.New(t)
			ctx := t.Context()
			database := openTestDB(t)
			repo := RepoRef{Owner: "owner", Name: "repo", PlatformHost: "github.com", Key: platform.RepositoryIDKey(testRepoID("owner", "repo"))}
			updated := time.Now().UTC().Add(-time.Hour)
			pr := buildOpenPR(1, updated)
			pr.Base.SHA = new("old-base")
			pr.MergeableState = new("clean")
			client := &mockClient{openPRs: []*gh.PullRequest{pr}}
			syncer := NewSyncer(map[string]Client{"github.com": client}, database, nil, []RepoRef{repo}, time.Minute, nil, testBudget(1000))
			syncer.RunOnce(ctx)
			stored, err := database.GetMergeRequest(ctx, "github", "github.com", "owner", "repo", 1)
			require.NoError(err)
			require.NotNil(stored)
			assert.Equal("clean", stored.MergeableState)
			require.NotNil(stored.DetailFetchedAt)

			// A push to main changes the base, not the PR head or updated_at.
			listed := buildOpenPR(1, updated)
			listed.Base.SHA = new("new-base")
			client.openPRs = []*gh.PullRequest{listed}
			client.getPullRequestFn = func(context.Context, string, string, int) (*gh.PullRequest, error) {
				full := buildOpenPR(1, updated)
				full.Base.SHA = new("new-base")
				full.MergeableState = new("dirty")
				return full, nil
			}
			if relay {
				require.NoError(syncer.refreshRelayHint(WithSyncBudget(ctx), activityrelay.Hint{
					Provider: "github", Host: "github.com", RepositoryID: testRepoID("owner", "repo"), Target: relayPullIndex,
				}))
				// The scheduled pass may get a 304 after the hint indexed the list.
				client.listOpenPRsErr = notModifiedErr()
			}
			syncer.RunOnce(ctx)
			stored, err = database.GetMergeRequest(ctx, "github", "github.com", "owner", "repo", 1)
			require.NoError(err)
			require.NotNil(stored)
			assert.Equal("new-base", stored.PlatformBaseSHA)
			assert.Equal("dirty", stored.MergeableState)
		})
	}
}

func TestMultiRelayPerOrgPartitioningAndStatus(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx, cancel := context.WithCancel(t.Context())
	database := openTestDB(t)
	budget := NewSyncBudget(1)
	budget.Spend(1) // Keep provider refreshes off so this test isolates routing and status.
	repos := []RepoRef{
		{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "api"},
		{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(1002), Owner: "widgets", Name: "web"},
		{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(1003), Owner: "other", Name: "tool"},
	}
	syncer := NewSyncer(nil, database, nil, repos, time.Minute, nil, map[string]*SyncBudget{"github.com": budget})
	statuses := relayStatuses(t, syncer)

	newFeedServer := func() (*activityrelay.Broadcaster, *httptest.Server, *atomic.Bool) {
		feed := new(activityrelay.Broadcaster)
		_, handler := activityrelay.Handlers(feed, nil)
		var unavailable atomic.Bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if unavailable.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			handler.ServeHTTP(w, r)
		}))
		t.Cleanup(server.Close)
		return feed, server, &unavailable
	}

	acmeFeed, acmeServer, acmeDown := newFeedServer()
	widgetsFeed, widgetsServer, _ := newFeedServer()
	fallbackFeed, fallbackServer, _ := newFeedServer()

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		syncer.RunRelay(ctx,
			RelayOptions{URL: acmeServer.URL, Owners: []string{"Acme"}, Client: acmeServer.Client(), Backoff: backoff.NewConstantBackOff(time.Millisecond)},
			RelayOptions{URL: widgetsServer.URL, Owners: []string{"widgets", "gadgets"}, Client: widgetsServer.Client(), Backoff: backoff.NewConstantBackOff(time.Millisecond)},
			RelayOptions{URL: fallbackServer.URL, Client: fallbackServer.Client(), Backoff: backoff.NewConstantBackOff(time.Millisecond)},
		)
	}()
	t.Cleanup(func() { cancel(); <-stopped })

	allUp := awaitRelayStatus(t, statuses, func(status RelayStatus) bool { return status.Connected })
	require.Len(allUp.Endpoints, 3)
	assert.Equal([]string{"Acme"}, allUp.Endpoints[0].Owners)
	assert.Equal([]string{"widgets", "gadgets"}, allUp.Endpoints[1].Owners)
	assert.Empty(allUp.Endpoints[2].Owners)

	// Out-of-partition hints must be dropped: acme hints on widgets/fallback
	// relays and unassigned hints on scoped relays must not appear in Recent.
	widgetsFeed.Publish([]activityrelay.Hint{{Provider: "github", Host: "github.com", RepositoryID: 1001, Target: activityrelay.Issue, Number: 91}})
	fallbackFeed.Publish([]activityrelay.Hint{{Provider: "github", Host: "github.com", RepositoryID: 1001, Target: activityrelay.Issue, Number: 92}})
	acmeFeed.Publish([]activityrelay.Hint{{Provider: "github", Host: "github.com", RepositoryID: 1003, Target: activityrelay.Issue, Number: 93}})

	// In-partition hints arrive from each owning relay (including case-insensitive owner match).
	acmeFeed.Publish([]activityrelay.Hint{{Provider: "github", Host: "github.com", RepositoryID: 1001, Target: activityrelay.Issue, Number: 11}})
	widgetsFeed.Publish([]activityrelay.Hint{{Provider: "github", Host: "github.com", RepositoryID: 1002, Target: activityrelay.Issue, Number: 22}})
	fallbackFeed.Publish([]activityrelay.Hint{{Provider: "github", Host: "github.com", RepositoryID: 1003, Target: activityrelay.Issue, Number: 33}})

	received := awaitRelayStatus(t, statuses, func(status RelayStatus) bool {
		return len(status.Recent) == 3
	})
	var got []string
	for _, item := range received.Recent {
		got = append(got, fmt.Sprintf("%s#%d", item.Repository, item.Number))
	}
	assert.ElementsMatch([]string{"acme/api#11", "widgets/web#22", "other/tool#33"}, got)
	assert.Greater(received.Recent[0].ID, received.Recent[1].ID)
	assert.Greater(received.Recent[1].ID, received.Recent[2].ID)

	// Dropping one relay marks aggregate Connected false while keeping the
	// other relays connected and preserving previously published snapshots.
	published := syncer.Status()
	acmeDown.Store(true)
	acmeServer.CloseClientConnections()
	degraded := awaitRelayStatus(t, statuses, func(status RelayStatus) bool {
		return !status.Connected && len(status.Endpoints) == 3 && !status.Endpoints[0].Connected
	})
	assert.True(degraded.Endpoints[1].Connected)
	assert.True(degraded.Endpoints[2].Connected)
	assert.True(published.Relay.Endpoints[0].Connected, "a published endpoint snapshot must not be mutated")

	// Healthy relays keep delivering while another relay is disconnected.
	widgetsFeed.Publish([]activityrelay.Hint{{Provider: "github", Host: "github.com", RepositoryID: 1002, Target: activityrelay.Issue, Number: 23}})
	afterPartial := awaitRelayStatus(t, statuses, func(status RelayStatus) bool {
		return len(status.Recent) == 4 && status.Recent[0].Number == 23
	})
	assert.Equal("widgets/web", afterPartial.Recent[0].Repository)

	acmeDown.Store(false)
	recovered := awaitRelayStatus(t, statuses, func(status RelayStatus) bool { return status.Connected })
	assert.True(recovered.Endpoints[0].Connected)
}

func TestMultiRelayIncompatibleIsolatedToFailingEndpoint(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx, cancel := context.WithCancel(t.Context())
	database := openTestDB(t)
	budget := NewSyncBudget(1)
	budget.Spend(1)
	repos := []RepoRef{
		{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(2001), Owner: "acme", Name: "api"},
		{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(2002), Owner: "widgets", Name: "web"},
	}
	syncer := NewSyncer(nil, database, nil, repos, time.Minute, nil, map[string]*SyncBudget{"github.com": budget})
	statuses := relayStatuses(t, syncer)

	var badConns atomic.Int32
	recoverBad := make(chan struct{})
	badServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if badConns.Add(1) == 1 {
			w.Header().Set("X-Kenn-Forge-Relay-Protocol", "999")
			fmt.Fprint(w, ": connected\n\n")
			http.NewResponseController(w).Flush()
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, ": connected\n\n")
		http.NewResponseController(w).Flush()
		select {
		case <-r.Context().Done():
			return
		case <-recoverBad:
		}
		fmt.Fprint(w, "event: hint\ndata: {\"provider\":\"github\",\"host\":\"github.com\",\"repository_id\":2001,\"target\":\"issue\",\"number\":5}\n\n")
		http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(badServer.Close)

	goodFeed := new(activityrelay.Broadcaster)
	_, goodHandler := activityrelay.Handlers(goodFeed, nil)
	goodServer := httptest.NewServer(goodHandler)
	t.Cleanup(goodServer.Close)

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		syncer.RunRelay(ctx,
			RelayOptions{URL: badServer.URL, Owners: []string{"acme"}, Client: badServer.Client(), Backoff: backoff.NewConstantBackOff(time.Millisecond)},
			RelayOptions{URL: goodServer.URL, Owners: []string{"widgets"}, Client: goodServer.Client(), Backoff: backoff.NewConstantBackOff(time.Millisecond)},
		)
	}()
	t.Cleanup(func() { cancel(); <-stopped })

	degraded := awaitRelayStatus(t, statuses, func(status RelayStatus) bool {
		return status.Incompatible && len(status.Endpoints) == 2 && status.Endpoints[1].Connected
	})
	assert.True(degraded.Endpoints[0].Incompatible)
	assert.False(degraded.Endpoints[1].Incompatible)

	goodFeed.Publish([]activityrelay.Hint{{Provider: "github", Host: "github.com", RepositoryID: 2002, Target: activityrelay.Issue, Number: 12}})
	whileBad := awaitRelayStatus(t, statuses, func(status RelayStatus) bool {
		return len(status.Recent) == 1 && status.Recent[0].Repository == "widgets/web"
	})
	assert.True(whileBad.Incompatible)

	close(recoverBad)
	recovered := awaitRelayStatus(t, statuses, func(status RelayStatus) bool {
		return status.Connected && !status.Incompatible
	})
	require.Len(recovered.Endpoints, 2)
	assert.False(recovered.Endpoints[0].Incompatible)
	assert.False(recovered.Endpoints[1].Incompatible)
}

func TestMultiRelayConnectsDynamicallyForTrackedOwners(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx, cancel := context.WithCancel(t.Context())
	database := openTestDB(t)
	budget := NewSyncBudget(1)
	budget.Spend(1)

	acmeRepo := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(3001), Owner: "acme", Name: "api"}
	widgetsArchived := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(3002), Owner: "widgets", Name: "web", Archived: true}
	widgetsActive := RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Key: platform.RepositoryIDKey(3002), Owner: "widgets", Name: "web"}
	widgetsGitLab := RepoRef{Platform: platform.KindGitLab, PlatformHost: "gitlab.com", Key: platform.RepositoryIDKey(3003), Owner: "widgets", Name: "web"}

	// Start with only acme active on github.com; archived and non-GitHub
	// widgets repos must not trigger a connection to the widgets relay.
	syncer := NewSyncer(nil, database, nil, []RepoRef{acmeRepo, widgetsArchived, widgetsGitLab}, time.Minute, nil, map[string]*SyncBudget{"github.com": budget})
	allStatuses := make(chan *SyncStatus, 256)
	syncer.SetOnStatusChange(func(status *SyncStatus) { allStatuses <- status })
	awaitSyncStatus := func(matches func(*SyncStatus) bool) *SyncStatus {
		t.Helper()
		for {
			select {
			case status := <-allStatuses:
				if matches(status) {
					return status
				}
			case <-time.After(10 * time.Second):
				require.FailNow("expected sync status transition did not arrive")
			}
		}
	}

	acmeFeed := new(activityrelay.Broadcaster)
	_, acmeHandler := activityrelay.Handlers(acmeFeed, nil)
	acmeServer := httptest.NewServer(acmeHandler)
	t.Cleanup(acmeServer.Close)

	widgetsFeed := new(activityrelay.Broadcaster)
	_, widgetsHandler := activityrelay.Handlers(widgetsFeed, nil)
	var widgetsRequests atomic.Int32
	widgetsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		widgetsRequests.Add(1)
		widgetsHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(widgetsServer.Close)

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		syncer.RunRelay(ctx,
			RelayOptions{URL: acmeServer.URL, Owners: []string{"acme"}, Client: acmeServer.Client(), Backoff: backoff.NewConstantBackOff(time.Millisecond)},
			RelayOptions{URL: widgetsServer.URL, Owners: []string{"widgets"}, Client: widgetsServer.Client(), Backoff: backoff.NewConstantBackOff(time.Millisecond)},
		)
	}()
	t.Cleanup(func() { cancel(); <-stopped })

	initial := awaitSyncStatus(func(s *SyncStatus) bool {
		return s.Relay != nil && s.Relay.Connected
	})
	require.Len(initial.Relay.Endpoints, 1)
	assert.Equal(acmeServer.URL, initial.Relay.Endpoints[0].URL)
	assert.Zero(widgetsRequests.Load(), "an owner-scoped relay with no active github.com repos must not connect")

	// Adding an active widgets repo starts the widgets relay dynamically.
	syncer.SetRepos([]RepoRef{acmeRepo, widgetsActive})
	bothUp := awaitSyncStatus(func(s *SyncStatus) bool {
		return s.Relay != nil && s.Relay.Connected && len(s.Relay.Endpoints) == 2
	})
	assert.Equal(acmeServer.URL, bothUp.Relay.Endpoints[0].URL)
	assert.Equal(widgetsServer.URL, bothUp.Relay.Endpoints[1].URL)
	assert.Positive(widgetsRequests.Load())

	widgetsFeed.Publish([]activityrelay.Hint{{Provider: "github", Host: "github.com", RepositoryID: 3002, Target: activityrelay.Issue, Number: 41}})
	withHint := awaitSyncStatus(func(s *SyncStatus) bool {
		return s.Relay != nil && len(s.Relay.Recent) == 1 && s.Relay.Recent[0].Number == 41
	})
	assert.Equal("widgets/web", withHint.Relay.Recent[0].Repository)

	// Archiving the last acme repo via provider metadata observation disconnects
	// acme while keeping widgets active, without reloading configuration.
	acmeArchived := acmeRepo
	acmeArchived.Archived = true
	_, ok := syncer.publishResolvedRepository(acmeRepo, acmeArchived, true)
	require.True(ok)
	onlyWidgets := awaitSyncStatus(func(s *SyncStatus) bool {
		return s.Relay != nil && s.Relay.Connected && len(s.Relay.Endpoints) == 1 && s.Relay.Endpoints[0].URL == widgetsServer.URL
	})
	assert.Equal([]string{"widgets"}, onlyWidgets.Relay.Endpoints[0].Owners)
	require.Eventually(func() bool { return acmeFeed.Subscribers() == 0 }, 5*time.Second, 10*time.Millisecond)

	// Unarchiving acme via provider metadata reconnects its relay without reload.
	_, ok = syncer.publishResolvedRepository(acmeArchived, acmeRepo, true)
	require.True(ok)
	bothAgain := awaitSyncStatus(func(s *SyncStatus) bool {
		return s.Relay != nil && s.Relay.Connected && len(s.Relay.Endpoints) == 2
	})
	assert.Equal(acmeServer.URL, bothAgain.Relay.Endpoints[0].URL)
	acmeFeed.Publish([]activityrelay.Hint{{Provider: "github", Host: "github.com", RepositoryID: 3001, Target: activityrelay.Issue, Number: 42}})
	afterUnarchive := awaitSyncStatus(func(s *SyncStatus) bool {
		return s.Relay != nil && len(s.Relay.Recent) >= 1 && s.Relay.Recent[0].Number == 42
	})
	assert.Equal("acme/api", afterUnarchive.Relay.Recent[0].Repository)

	// Removing all matching repos stops every scoped relay and clears status.Relay.
	syncer.SetRepos(nil)
	cleared := awaitSyncStatus(func(s *SyncStatus) bool { return s.Relay == nil })
	assert.Nil(cleared.Relay)
	require.Eventually(func() bool { return acmeFeed.Subscribers() == 0 && widgetsFeed.Subscribers() == 0 }, 5*time.Second, 10*time.Millisecond)

	// Re-adding acme restarts its subscription cleanly.
	syncer.SetRepos([]RepoRef{acmeRepo})
	restarted := awaitSyncStatus(func(s *SyncStatus) bool {
		return s.Relay != nil && s.Relay.Connected && len(s.Relay.Endpoints) == 1 && s.Relay.Endpoints[0].URL == acmeServer.URL
	})
	assert.Equal([]string{"acme"}, restarted.Relay.Endpoints[0].Owners)
	acmeFeed.Publish([]activityrelay.Hint{{Provider: "github", Host: "github.com", RepositoryID: 3001, Target: activityrelay.Issue, Number: 43}})
	afterRestart := awaitSyncStatus(func(s *SyncStatus) bool {
		return s.Relay != nil && len(s.Relay.Recent) >= 1 && s.Relay.Recent[0].Number == 43
	})
	assert.Equal("acme/api", afterRestart.Relay.Recent[0].Repository)
}
