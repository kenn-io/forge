package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

func missingRepositoryClient(missing string, gone *atomic.Bool) *mockClient {
	return &mockClient{
		getRepositoryFn: func(_ context.Context, owner, name string) (*gh.Repository, error) {
			if name == missing && gone.Load() {
				return nil, &gh.ErrorResponse{
					Response: &http.Response{StatusCode: http.StatusNotFound},
					Message:  "Not Found",
				}
			}
			id := testRepoID(owner, name)
			return &gh.Repository{ID: &id, Name: &name, Owner: &gh.User{Login: &owner}}, nil
		},
	}
}

func TestRepoSyncFailureStaysInStatusUntilTheRepositorySyncs(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	healthy := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
	missing := RepoRef{Owner: "acme", Name: "gone", PlatformHost: "github.com"}
	var gone atomic.Bool
	gone.Store(true)
	syncer := NewSyncer(
		map[string]Client{"github.com": missingRepositoryClient(missing.Name, &gone)},
		openTestDB(t), nil, []RepoRef{healthy, missing}, time.Minute, nil, nil,
	)

	syncer.RunOnce(t.Context())
	problems := syncer.Status().RepoErrors
	require.Len(problems, 1)
	assert.Equal("acme/gone", problems[0].Repository)
	assert.Equal("github.com", problems[0].Host)
	assert.Contains(problems[0].Error, "404")
	assert.False(problems[0].Since.IsZero())

	// A later pass that never reaches the failing repository must not hide it,
	// neither while it runs nor once it reports its own clean result.
	var published []*SyncStatus
	syncer.onStatusChange = func(status *SyncStatus) { published = append(published, status) }
	syncer.runOnce(t.Context(), false, nil, []RepoRef{healthy})
	require.NotEmpty(published)
	for _, status := range published {
		assert.Equal(problems, status.RepoErrors)
	}
	assert.Empty(syncer.Status().LastError, "the scoped pass saw no failure itself")

	gone.Store(false)
	syncer.RunOnce(t.Context())
	assert.Empty(syncer.Status().RepoErrors)
}

func TestDirectRepoSyncClearsABackgroundFailure(t *testing.T) {
	missing := RepoRef{Owner: "acme", Name: "gone", PlatformHost: "github.com"}
	var gone atomic.Bool
	gone.Store(true)
	syncer := NewSyncer(
		map[string]Client{"github.com": missingRepositoryClient(missing.Name, &gone)},
		openTestDB(t), nil, []RepoRef{missing}, time.Minute, nil, nil,
	)
	syncer.RunOnce(t.Context())
	require.Len(t, syncer.Status().RepoErrors, 1)

	// With automatic sync paused, a manual refresh is the only sync left.
	gone.Store(false)
	require.NoError(t, syncer.SyncRepoOnProvider(
		t.Context(), platform.KindGitHub, "github.com", missing.Owner, missing.Name,
	))
	assert.Empty(t, syncer.Status().RepoErrors)
}

func TestRepoSyncFailureClearsWhenTheRepositoryIsNoLongerTracked(t *testing.T) {
	healthy := RepoRef{Owner: "acme", Name: "widget", PlatformHost: "github.com"}
	missing := RepoRef{Owner: "acme", Name: "gone", PlatformHost: "github.com"}
	var gone atomic.Bool
	gone.Store(true)
	syncer := NewSyncer(
		map[string]Client{"github.com": missingRepositoryClient(missing.Name, &gone)},
		openTestDB(t), nil, []RepoRef{healthy, missing}, time.Minute, nil, nil,
	)
	syncer.RunOnce(t.Context())
	require.Len(t, syncer.Status().RepoErrors, 1)

	syncer.SetRepos([]RepoRef{healthy})
	assert.Empty(t, syncer.Status().RepoErrors)
}

func TestSyncReportsTheDetailPhaseAfterEveryRepositoryIsIndexed(t *testing.T) {
	repos := []RepoRef{
		{Owner: "acme", Name: "widget", PlatformHost: "github.com"},
		{Owner: "acme", Name: "gadget", PlatformHost: "github.com"},
	}
	syncer := NewSyncer(
		map[string]Client{"github.com": &mockClient{}},
		openTestDB(t), nil, repos, time.Minute, nil, nil,
	)
	var published []*SyncStatus
	syncer.onStatusChange = func(status *SyncStatus) { published = append(published, status) }

	syncer.RunOnce(t.Context())

	require.GreaterOrEqual(t, len(published), 2)
	terminal := published[len(published)-1]
	assert.False(t, terminal.Running)
	lastRunning := published[len(published)-2]
	assert.True(t, lastRunning.Running)
	assert.Equal(t, detailPhaseProgress, lastRunning.Progress,
		"the bar must not stay on the last index count while details refresh")
}

func TestConcurrentSyncProgressEndsInTheDetailPhase(t *testing.T) {
	syncer := NewSyncer(nil, nil, nil, nil, time.Minute, nil, nil)
	// Verify both arrival orders deterministically first.
	for _, order := range [][]int32{{1, 2}, {2, 1}} {
		var maxShown atomic.Int32
		state := &runState{maxShown: &maxShown, total: 2}
		for _, done := range order {
			syncer.publishMonotonicProgress(state, done)
		}
		require.Equal(t, detailPhaseProgress, syncer.Status().Progress,
			"an earlier completion must not overwrite the detail phase")
	}
	// Exercise competing completions under -race without repository I/O.
	for range 200 {
		var maxShown atomic.Int32
		state := &runState{maxShown: &maxShown, total: 2}
		start := make(chan struct{})
		var workers sync.WaitGroup
		for done := int32(1); done <= 2; done++ {
			workers.Go(func() {
				<-start
				syncer.publishMonotonicProgress(state, done)
			})
		}
		close(start)
		workers.Wait()
		require.Equal(t, detailPhaseProgress, syncer.Status().Progress,
			"an earlier completion must not overwrite the detail phase")
	}
}

func TestRepoSyncFailureFollowsRepositoryChangesDuringThePass(t *testing.T) {
	for _, tc := range []struct {
		name, owner, repo, nextOwner, nextRepo, wantTokenOwner string
		initialLookupFails                                     bool
	}{
		{name: "rename", owner: "acme", repo: "old", nextOwner: "acme", nextRepo: "new", initialLookupFails: true},
		{name: "transfer", owner: "org-a", repo: "widget", nextOwner: "org-b", nextRepo: "widget", wantTokenOwner: "org-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var moved atomic.Bool
			id := int64(4242)
			client := &mockClient{
				getRepositoryFn: func(_ context.Context, _, _ string) (*gh.Repository, error) {
					owner, name := tc.owner, tc.repo
					if moved.Load() {
						owner, name = tc.nextOwner, tc.nextRepo
					} else if tc.initialLookupFails {
						return nil, errors.New("connection reset by peer")
					}
					return &gh.Repository{ID: &id, Name: &name, Owner: &gh.User{Login: &owner}}, nil
				},
				listOpenPRsFn: func(context.Context, string, string) ([]*gh.PullRequest, error) {
					return nil, &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusForbidden}, Message: "pull request listing unavailable"}
				},
			}
			syncer := NewSyncer(map[string]Client{"github.com": client}, openTestDB(t), nil,
				[]RepoRef{{Owner: tc.owner, Name: tc.repo, PlatformHost: "github.com"}}, time.Minute, nil, nil)
			syncer.RunOnce(t.Context())
			require.Len(t, syncer.Status().RepoErrors, 1)
			since := syncer.Status().RepoErrors[0].Since
			moved.Store(true)
			syncer.RunOnce(t.Context())
			problems := syncer.Status().RepoErrors
			require.Len(t, problems, 1)
			assert.Equal(t, tc.nextOwner+"/"+tc.nextRepo, problems[0].Repository)
			assert.Contains(t, problems[0].Error, "pull request listing unavailable")
			assert.Equal(t, since, problems[0].Since, "the failure keeps the time it started")
			if tc.wantTokenOwner != "" {
				assert.Equal(t, tc.wantTokenOwner, problems[0].TokenOwner)
			}
		})
	}
}

func TestRepoSyncProblemOffersOwnerTokenOnlyWhereItCanServeTheRepository(t *testing.T) {
	status := func(code int) error {
		return fmt.Errorf("get repository: %w", &gh.ErrorResponse{Response: &http.Response{StatusCode: code}, Message: http.StatusText(code)})
	}
	github := RepoRef{Owner: "org-a", Name: "widget", PlatformHost: "github.com"}
	ownerRoute := &Route{Key: RouteKey{Host: "github.com", Owner: "org-a"}, CredentialKey: "owner-token"}
	repoRoute := &Route{Key: RouteKey{Host: "github.com", Owner: "org-a", Name: "widget"}, RepoTokenOverride: true}
	sharedRoute := &Route{Key: RouteKey{Host: "github.com", Owner: "org-a", Name: "widget"}, CredentialKey: "owner-token"}
	archiveOverride := &Route{
		Key:               RouteKey{Host: "github.com", Owner: "org-a", Name: "widget"},
		ArchiveKey:        RouteKey{Host: "github.com", Owner: "org-a", Name: "widget"},
		CredentialKey:     "repository-token",
		RepoTokenOverride: true,
	}
	appRoute := &Route{
		Key:          RouteKey{Host: "github.com", Owner: "org-a"},
		ReadIdentity: IdentityKey{Host: "github.com", Principal: "installation:7"},
	}
	// A repository transferred from org-a to org-b still takes its
	// credential from org-a's route, so an org-b token would never be picked.
	transferred := RepoRef{Owner: "org-b", Name: "widget", PlatformHost: "github.com"}
	registerAlias := func(router *HostRouter) {
		router.RegisterRepoCredentialAlias("org-b", "widget",
			RouteKey{Host: "github.com", Owner: "org-a", Name: "widget"}, platform.RepositoryIDKey(4242))
	}
	renameAlias := func(router *HostRouter) {
		router.RegisterRepoCredentialAlias("org-a", "widget",
			RouteKey{Host: "github.com", Owner: "ORG-A", Name: "old"}, platform.RepositoryIDKey(4242))
	}
	for _, tc := range []struct {
		name   string
		repo   RepoRef
		err    error
		routes []*Route
		setup  func(*HostRouter)
		want   string
	}{
		{"forbidden", github, status(http.StatusForbidden), nil, nil, "org-a"},
		{"permission denied", github, &platform.Error{Code: platform.ErrCodePermissionDenied, Provider: platform.KindGitHub}, nil, nil, "org-a"},
		{"missing route", github, &MissingRouteError{Host: "github.com", Owner: "org-a"}, nil, nil, "org-a"},
		{"expired token", github, status(http.StatusUnauthorized), nil, nil, "org-a"},
		{"private repository without access", github, status(http.StatusNotFound), nil, nil, "org-a"},
		{"network error", github, errors.New("connection reset"), nil, nil, ""},
		{"enterprise host", RepoRef{Owner: "org-a", Name: "widget", PlatformHost: "ghe.example.com"}, status(http.StatusForbidden), nil, nil, ""},
		{"owner token", github, status(http.StatusNotFound), []*Route{ownerRoute}, nil, "org-a"},
		{"repository override sharing host fallback", github, status(http.StatusNotFound), []*Route{{Key: RouteKey{Host: "github.com"}, CredentialKey: "shared"}, {Key: RouteKey{Host: "github.com", Owner: "org-a", Name: "widget"}, CredentialKey: "shared", RepoTokenOverride: true}}, nil, ""},
		{"archive selection without ordinary fallback", github, status(http.StatusNotFound), []*Route{{Key: RouteKey{Host: "github.com", Owner: "org-a", Name: "widget"}, ArchiveKey: RouteKey{Host: "github.com", Owner: "org-a", Name: "widget"}}}, nil, "org-a"},
		{"repository token", github, status(http.StatusNotFound), []*Route{ownerRoute, repoRoute}, nil, ""},
		{"repository token without fallback", github, status(http.StatusNotFound), []*Route{repoRoute}, nil, ""},
		{"repository route sharing owner credential", github, status(http.StatusNotFound), []*Route{ownerRoute, sharedRoute}, nil, "org-a"},
		{"archive selected repository with own token", github, status(http.StatusNotFound), []*Route{ownerRoute, archiveOverride}, nil, ""},
		{"github app", github, status(http.StatusNotFound), []*Route{appRoute}, nil, ""},
		{"rename alias", github, status(http.StatusNotFound), []*Route{ownerRoute}, renameAlias, "org-a"},
		{"transfer alias", transferred, status(http.StatusNotFound), []*Route{ownerRoute}, registerAlias, ""},
		{"transfer alias without route", transferred, status(http.StatusNotFound), []*Route{}, registerAlias, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			syncer := NewSyncer(nil, openTestDB(t), nil, []RepoRef{tc.repo}, time.Minute, nil, nil)
			if tc.routes != nil {
				router, err := NewHostRouter("github.com", tc.routes...)
				require.NoError(t, err)
				if tc.setup != nil {
					tc.setup(router)
				}
				syncer.updateHosts(func(state *providerHostState) {
					state.routers = map[string]*HostRouter{"github.com": router}
				})
			}
			syncer.recordRepoSync(tc.repo, tc.err)
			problems := syncer.Status().RepoErrors
			require.Len(t, problems, 1)
			assert.Equal(t, tc.want, problems[0].TokenOwner)
		})
	}
}
