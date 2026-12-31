package github

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/reposeed"
)

func TestStartupRestoresCadenceAndRetries(t *testing.T) {
	for _, tc := range []struct {
		name           string
		sameCredential bool
		secondAge      time.Duration
		lastError      string
		manual         bool
		startupFetches []string
		probeDeadlines bool
		poll           bool
	}{
		{name: "two credentials restore independent deadlines", secondAge: 65 * time.Minute, startupFetches: []string{"second"}, probeDeadlines: true},
		{name: "two credentials keep polling", secondAge: 65 * time.Minute, startupFetches: []string{"second"}, poll: true},
		{name: "future completion is ignored", secondAge: -2 * time.Minute, startupFetches: []string{"second"}},
		{name: "oldest healthy repository sets shared cadence", sameCredential: true, secondAge: 65 * time.Minute, startupFetches: []string{"first", "second"}},
		{name: "failed repository retries alone", sameCredential: true, secondAge: 5 * time.Minute, lastError: "provider unavailable", startupFetches: []string{"second"}},
		{name: "failed repository retries after scoped manual sync", sameCredential: true, secondAge: 5 * time.Minute, lastError: "provider unavailable", manual: true, startupFetches: []string{"second"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := openTestDB(t)
				start := time.Now().UTC()
				listed := make(chan string, 10)
				releaseManual := make(chan struct{})
				client := &mockClient{listOpenPRsFn: func(ctx context.Context, _, name string) ([]*gh.PullRequest, error) {
					listed <- name
					if name == "manual" {
						select {
						case <-releaseManual:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}
					return nil, nil
				}}
				var repos []RepoRef
				clients := map[string]Client{}
				trackers := map[string]*RateTracker{}
				names := []string{"first", "second"}
				if tc.manual {
					names = append(names, "manual")
				}
				for i, name := range names {
					host := name + ".example.com"
					if tc.sameCredential {
						host = "github.com"
					}
					repo := RepoRef{Owner: "acme", Name: name, PlatformHost: host}
					repos = append(repos, repo)
					clients[host] = client
					trackers[host] = NewRateTracker(d, host, "host", "rest")
					id, err := reposeed.Seed(t.Context(), d, verifiedGitHubRepoIdentity(host, repo.Owner, name))
					require.NoError(t, err)
					age := 5 * time.Minute
					var lastError string
					if i == 1 {
						age, lastError = tc.secondAge, tc.lastError
					}
					require.NoError(t, d.UpdateRepoSyncCompleted(t.Context(), id, start.Add(-age), lastError))
				}
				s := NewSyncer(clients, d, nil, repos, time.Hour, trackers, nil)
				defer s.Stop()
				if tc.manual {
					require.True(t, s.TriggerRunForRepos(t.Context(), repos[2:]))
					require.Equal(t, "manual", <-listed)
				}
				s.Start(t.Context())
				synctest.Wait()
				close(releaseManual)
				synctest.Wait()
				require.Len(t, listed, len(tc.startupFetches), "startup fetches")
				var fetched []string
				for range tc.startupFetches {
					fetched = append(fetched, <-listed)
				}
				require.ElementsMatch(t, tc.startupFetches, fetched)
				if tc.poll {
					time.Sleep(time.Hour)
					synctest.Wait()
					require.Len(t, listed, 2)
					require.ElementsMatch(t, names, []string{<-listed, <-listed})
				}
				if tc.probeDeadlines {
					time.Sleep(55*time.Minute - time.Second)
					s.RunOnce(t.Context())
					synctest.Wait()
					require.Empty(t, listed, "neither credential is due before the restored deadline")
					time.Sleep(2 * time.Second)
					s.RunOnce(t.Context())
					synctest.Wait()
					require.Len(t, listed, 1, "first credential is due at the restored deadline")
					require.Equal(t, "first", <-listed)
					time.Sleep(5 * time.Minute)
					s.RunOnce(t.Context())
					synctest.Wait()
					require.Len(t, listed, 1, "second credential polls an hour after its startup fetch")
					require.Equal(t, "second", <-listed)
				}
			})
		})
	}
}

func TestStartupRetriesFailedOrgRepo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		listed := make(chan string, 101)
		client := &mockClient{listOpenPRsFn: func(_ context.Context, _, name string) ([]*gh.PullRequest, error) {
			listed <- name
			return nil, nil
		}}
		s := orgTestRepos(t, 101, "", client)
		repo := s.TrackedRepos()[90]
		_, err := s.db.WriteDB().ExecContext(t.Context(), "UPDATE forge_repos SET last_sync_started_at=NULL,last_sync_completed_at=NULL WHERE id=?", s.TrackedRepos()[91].RepoID)
		require.NoError(t, err)
		require.NoError(t, s.db.UpdateRepoSyncCompleted(t.Context(), repo.RepoID, time.Now().UTC().Add(-time.Minute), "provider unavailable"))
		s.updateHosts(func(h *providerHostState) {
			h.rateTrackers = map[string]*RateTracker{"github.com": NewRateTracker(s.db, "github.com", "host", "rest")}
		})
		s.Start(t.Context())
		synctest.Wait()
		require.Len(t, listed, 1)
		require.Equal(t, repo.Name, <-listed)
	})
}
