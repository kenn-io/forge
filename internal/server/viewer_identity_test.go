package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.kenn.io/forge/internal/platformdb"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/server/operationapi"
	"go.kenn.io/forge/internal/server/pullapi"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/platform"
	ghplatform "go.kenn.io/forge/platform/github"
)

type viewerIdentityProvider struct {
	kind       platform.Kind
	host       string
	cacheKeys  map[string]string
	logins     map[string]string
	errs       map[string]error
	lookupGate <-chan struct{}
	lookupDone chan<- struct{}

	mu    sync.Mutex
	calls []string
}

func (p *viewerIdentityProvider) Platform() platform.Kind { return p.kind }
func (p *viewerIdentityProvider) Host() string            { return p.host }
func (p *viewerIdentityProvider) Capabilities() platform.Capabilities {
	return platform.Capabilities{ReadAuthenticatedUser: true}
}

func (p *viewerIdentityProvider) AuthenticatedUser(ctx context.Context, ref platform.RepoRef) (string, error) {
	p.mu.Lock()
	gate, done, login, err := p.lookupGate, p.lookupDone, p.logins[ref.RepoPath], p.errs[ref.RepoPath]
	p.calls = append(p.calls, ref.RepoPath)
	p.mu.Unlock()
	if gate != nil {
		if done != nil {
			defer close(done)
		}
		select {
		case <-gate:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return login, err
}

func (p *viewerIdentityProvider) AuthenticatedUserCacheKey(ref platform.RepoRef) string {
	return p.cacheKeys[ref.RepoPath]
}

func (p *viewerIdentityProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func (p *viewerIdentityProvider) setLogin(repoPath, login string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.logins[repoPath] = login
}

func newViewerIdentityTestServer(
	t *testing.T,
	providers []*viewerIdentityProvider,
	repos []platform.RepoRef,
) (*Server, map[string]int64) {
	t.Helper()
	database := dbtest.Open(t)
	providerList := make([]platform.Provider, 0, len(providers))
	for _, provider := range providers {
		providerList = append(providerList, provider)
	}
	registry, err := platform.NewRegistry(providerList...)
	require.NoError(t, err)
	refs := make([]ghclient.RepoRef, 0, len(repos))
	repoIDs := make(map[string]int64, len(repos))
	for _, repo := range repos {
		id, err := reposeed.Seed(t.Context(), database, platformdb.DBRepoIdentity(repo))
		require.NoError(t, err)
		repoIDs[repo.RepoPath] = id
		refs = append(refs, ghclient.RepoRef{
			Platform: repo.Platform, PlatformHost: repo.Host,
			Owner: repo.Owner, Name: repo.Name, RepoPath: repo.RepoPath,
			Key: repo.Key,
		})
	}
	syncer := ghclient.NewSyncerWithRegistry(registry, database, nil, refs, time.Hour, nil, nil)
	t.Cleanup(syncer.Stop)
	return wiredServer(&Server{db: database, syncer: syncer}), repoIDs
}

func TestResolveAuthenticatedViewerLoginsRestrictsProviderCallsToRepoFilters(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	selected := &viewerIdentityProvider{
		kind: platform.KindGitHub, host: "github.com",
		cacheKeys: map[string]string{"acme/widget": "selected-credential"},
		logins:    map[string]string{"acme/widget": "alice"},
	}
	unrelated := &viewerIdentityProvider{
		kind: platform.KindGitLab, host: "gitlab.example.com",
		cacheKeys: map[string]string{"other/tool": "unrelated-credential"},
		errs:      map[string]error{"other/tool": errors.New("unavailable credential")},
	}
	srv, repoIDs := newViewerIdentityTestServer(t, []*viewerIdentityProvider{selected, unrelated}, []platform.RepoRef{
		{Platform: platform.KindGitHub, Host: "github.com", Owner: "acme", Name: "widget", RepoPath: "acme/widget", Key: platform.RepositoryIDKey(1001)},
		{Platform: platform.KindGitLab, Host: "gitlab.example.com", Owner: "other", Name: "tool", RepoPath: "other/tool", Key: platform.RepositoryIDKey(1002)},
	})

	got, err := srv.authapi.ResolveAuthenticatedViewerLogins(t.Context(), []db.RepoFilter{{
		Platform: "github", PlatformHost: "github.com", RepoPath: "acme/widget",
	}})
	require.NoError(t, err)
	assert.Equal([]db.RepoViewerLogin{{RepoID: repoIDs["acme/widget"], Login: "alice"}}, got)
	assert.Equal(1, selected.callCount())
	assert.Zero(unrelated.callCount())
}

func TestResolveAuthenticatedViewerLoginsRefreshesExpiredCredentialCacheInBackground(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	provider := &viewerIdentityProvider{
		kind: platform.KindGitHub, host: "github.com",
		cacheKeys: map[string]string{
			"acme/widget": "shared-credential",
			"acme/gadget": "shared-credential",
		},
		logins: map[string]string{
			"acme/widget": "alice",
			"acme/gadget": "alice",
		},
	}
	srv, _ := newViewerIdentityTestServer(t, []*viewerIdentityProvider{provider}, []platform.RepoRef{
		{Platform: platform.KindGitHub, Host: "github.com", Owner: "acme", Name: "widget", RepoPath: "acme/widget", Key: platform.RepositoryIDKey(1001)},
		{Platform: platform.KindGitHub, Host: "github.com", Owner: "acme", Name: "gadget", RepoPath: "acme/gadget", Key: platform.RepositoryIDKey(1003)},
	})

	first, err := srv.authapi.ResolveAuthenticatedViewerLogins(t.Context(), nil)
	require.NoError(err)
	require.Len(first, 2)
	provider.setLogin("acme/widget", "bob")
	provider.setLogin("acme/gadget", "bob")
	srv.viewerLoginMu.Lock()
	for key, entry := range srv.viewerLoginCache {
		entry.FetchedAt = time.Now().Add(-authapi.AuthenticatedViewerLoginTTL - time.Minute)
		srv.viewerLoginCache[key] = entry
	}
	srv.viewerLoginMu.Unlock()

	lookupGate := make(chan struct{})
	releaseLookup := sync.OnceFunc(func() { close(lookupGate) })
	t.Cleanup(releaseLookup)
	provider.mu.Lock()
	provider.lookupGate = lookupGate
	provider.mu.Unlock()

	second, err := srv.authapi.ResolveAuthenticatedViewerLogins(t.Context(), nil)
	require.NoError(err)
	require.Equal(first, second)
	releaseLookup()
	require.Eventually(func() bool { return provider.callCount() == 2 }, time.Second, 10*time.Millisecond)

	// The provider call returns before the background refresh writes the cache.
	require.EventuallyWithT(func(c *assert.CollectT) {
		third, err := srv.authapi.ResolveAuthenticatedViewerLogins(t.Context(), nil)
		if !assert.NoError(c, err) {
			return
		}
		assert.Equal(c, []db.RepoViewerLogin{
			{RepoID: first[0].RepoID, Login: "bob"},
			{RepoID: first[1].RepoID, Login: "bob"},
		}, third)
	}, 5*time.Second, 10*time.Millisecond)
}

func TestResolveAuthenticatedViewerLoginsDoesNotCacheFailures(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	provider := &viewerIdentityProvider{
		kind: platform.KindGitHub, host: "github.com",
		cacheKeys: map[string]string{"acme/widget": "credential"},
		logins:    map[string]string{"acme/widget": "alice"},
		errs:      map[string]error{"acme/widget": errors.New("temporary failure")},
	}
	srv, _ := newViewerIdentityTestServer(t, []*viewerIdentityProvider{provider}, []platform.RepoRef{{
		Platform: platform.KindGitHub, Host: "github.com", Owner: "acme", Name: "widget", RepoPath: "acme/widget", Key: platform.RepositoryIDKey(1001),
	}})

	got, err := srv.authapi.ResolveAuthenticatedViewerLogins(t.Context(), nil)
	require.NoError(err)
	assert.Empty(got)
	delete(provider.errs, "acme/widget")
	got, err = srv.authapi.ResolveAuthenticatedViewerLogins(t.Context(), nil)
	require.NoError(err)
	assert.Len(got, 1)
	assert.Equal(2, provider.callCount())
}

func TestPullDetailKeepsSelfApprovalWhileExpiredViewerRefreshes(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	refreshStarted := make(chan struct{})
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	var calls atomic.Int32
	mock := &serverfake.MockGH{
		AuthenticatedViewerLoginFn: func(ctx context.Context) (string, error) {
			if calls.Add(1) == 1 {
				return "alice", nil
			}
			close(refreshStarted)
			select {
			case <-gate:
				return "alice", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		},
	}
	// Use the real provider to exercise the pull-detail self-approval gate.
	provider, err := ghplatform.NewProvider(ghplatform.ProviderConfig{
		Host: "github.com", Client: mock, Clock: time.Now,
	})
	require.NoError(err)
	registry, err := platform.NewRegistry(provider)
	require.NoError(err)
	database := dbtest.Open(t)
	serverfake.SeedPR(t, database, "acme", "widget", 1, serverfake.WithSeedPRAuthor("alice"))
	syncer := ghclient.NewSyncerWithRegistry(registry, database, nil, serverfake.DefaultTestRepos, time.Hour, nil, nil)
	t.Cleanup(syncer.Stop)
	srv := New(database, syncer, nil, "/", nil, ServerOptions{})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	viewers, err := srv.authapi.ResolveAuthenticatedViewerLogins(t.Context(), nil)
	require.NoError(err)
	require.Len(viewers, 1)
	require.Equal("alice", viewers[0].Login)

	srv.viewerLoginMu.Lock()
	for key, entry := range srv.viewerLoginCache {
		entry.FetchedAt = time.Now().Add(-authapi.AuthenticatedViewerLoginTTL - time.Minute)
		srv.viewerLoginCache[key] = entry
	}
	srv.viewerLoginMu.Unlock()

	rr := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/pulls/github/acme/widget/1", nil)
	require.Equal(http.StatusOK, rr.Code)
	var detail pullapi.MergeRequestDetailResponse
	require.NoError(json.NewDecoder(rr.Body).Decode(&detail))
	require.False(detail.Repo.Operations.SubmitReview.Available)
	require.Equal(operationapi.AvailabilityCodeSelfApproval, detail.Repo.Operations.SubmitReview.Code)
	require.Eventually(func() bool {
		select {
		case <-refreshStarted:
			return true
		default:
			return false
		}
	}, 5*time.Second, 10*time.Millisecond)
	release()
	require.Eventually(func() bool {
		srv.viewerLoginMu.Lock()
		defer srv.viewerLoginMu.Unlock()
		return len(srv.viewerLoginInFlight) == 0
	}, 5*time.Second, 10*time.Millisecond)
	require.Equal(int32(2), calls.Load())
}

func TestCachedAuthenticatedViewerLoginRefreshesMissInBackground(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	provider := &viewerIdentityProvider{
		kind: platform.KindGitHub, host: "github.com",
		cacheKeys:  map[string]string{"acme/widget": "credential"},
		logins:     map[string]string{"acme/widget": "alice"},
		lookupGate: gate,
	}
	srv, repoIDs := newViewerIdentityTestServer(t, []*viewerIdentityProvider{provider}, []platform.RepoRef{{
		Platform: platform.KindGitHub, Host: "github.com", Owner: "acme", Name: "widget", RepoPath: "acme/widget", Key: platform.RepositoryIDKey(1001),
	}})
	repo, err := srv.db.GetRepoByID(t.Context(), repoIDs["acme/widget"])
	require.NoError(t, err)
	var login string
	var ok bool
	returned := make(chan struct{})
	var requests sync.WaitGroup
	requests.Go(func() {
		login, ok = srv.authapi.CachedAuthenticatedViewerLogin(t.Context(), *repo)
		close(returned)
	})
	defer requests.Wait()
	defer release()
	require.Eventually(t, func() bool {
		select {
		case <-returned:
			return true
		default:
			return false
		}
	}, 5*time.Second, 10*time.Millisecond)
	require.False(t, ok)
	require.Empty(t, login)
	release()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		login, ok := srv.authapi.CachedAuthenticatedViewerLogin(t.Context(), *repo)
		assert.True(c, ok)
		assert.Equal(c, "alice", login)
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, 1, provider.callCount())
}

func TestAccountSwitchDiscardsViewerLookupFromPreviousToken(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	gate := make(chan struct{})
	done := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	provider := &viewerIdentityProvider{
		kind: platform.KindGitLab, host: "gitlab.example.com",
		logins: map[string]string{"acme/widget": "alice"}, lookupGate: gate, lookupDone: done,
	}
	srv, ids := newViewerIdentityTestServer(t, []*viewerIdentityProvider{provider}, []platform.RepoRef{{
		Platform: platform.KindGitLab, Host: "gitlab.example.com", Owner: "acme", Name: "widget", RepoPath: "acme/widget", Key: platform.RepositoryIDKey(1001),
	}})
	repo, err := srv.db.GetRepoByID(t.Context(), ids["acme/widget"])
	require.NoError(t, err)
	login, ok := srv.authapi.CachedAuthenticatedViewerLogin(t.Context(), *repo)
	require.False(t, ok)
	require.Empty(t, login)
	require.Eventually(t, func() bool { return provider.callCount() == 1 }, 5*time.Second, 10*time.Millisecond)
	provider.mu.Lock()
	provider.logins["acme/widget"] = "bob"
	provider.lookupGate = nil
	provider.mu.Unlock()
	srv.authapi.InvalidateAuthenticatedViewerLogins(platform.KindGitLab, "GITLAB.EXAMPLE.COM")
	viewers, err := srv.authapi.ResolveAuthenticatedViewerLogins(t.Context(), nil)
	require.NoError(t, err)
	require.Equal(t, []db.RepoViewerLogin{{RepoID: ids["acme/widget"], Login: "bob"}}, viewers)
	release()
	<-done
	require.Eventually(t, func() bool { return provider.callCount() == 2 }, 5*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool {
		srv.viewerLoginMu.Lock()
		defer srv.viewerLoginMu.Unlock()
		return len(srv.viewerLoginInFlight) == 0
	}, 5*time.Second, 10*time.Millisecond)
	login, ok = srv.authapi.CachedAuthenticatedViewerLogin(t.Context(), *repo)
	require.True(t, ok)
	require.Equal(t, "bob", login)
}

func TestResolveAuthenticatedViewerLoginsKeepsAvailableRepositories(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	provider := &viewerIdentityProvider{
		kind: platform.KindGitHub, host: "github.com",
		cacheKeys: map[string]string{
			"acme/widget": "available-credential",
			"other/tool":  "unavailable-credential",
		},
		logins: map[string]string{"acme/widget": "alice"},
		errs:   map[string]error{"other/tool": errors.New("unavailable credential")},
	}
	srv, repoIDs := newViewerIdentityTestServer(t, []*viewerIdentityProvider{provider}, []platform.RepoRef{
		{Platform: platform.KindGitHub, Host: "github.com", Owner: "acme", Name: "widget", RepoPath: "acme/widget", Key: platform.RepositoryIDKey(1001)},
		{Platform: platform.KindGitHub, Host: "github.com", Owner: "other", Name: "tool", RepoPath: "other/tool", Key: platform.RepositoryIDKey(1002)},
	})

	got, err := srv.authapi.ResolveAuthenticatedViewerLogins(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, []db.RepoViewerLogin{{RepoID: repoIDs["acme/widget"], Login: "alice"}}, got)
}

type unkeyedViewerIdentityProvider struct {
	base *viewerIdentityProvider
}

func (p *unkeyedViewerIdentityProvider) Platform() platform.Kind { return p.base.Platform() }
func (p *unkeyedViewerIdentityProvider) Host() string            { return p.base.Host() }
func (p *unkeyedViewerIdentityProvider) Capabilities() platform.Capabilities {
	return p.base.Capabilities()
}

func (p *unkeyedViewerIdentityProvider) AuthenticatedUser(
	ctx context.Context, ref platform.RepoRef,
) (string, error) {
	return p.base.AuthenticatedUser(ctx, ref)
}

func TestResolveAuthenticatedViewerLoginsKeepsUnkeyedGitHubReposSeparate(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	base := &viewerIdentityProvider{
		kind: platform.KindGitHub, host: "github.com",
		logins: map[string]string{
			"acme/widget": "alice",
			"other/tool":  "bob",
		},
	}
	provider := &unkeyedViewerIdentityProvider{base: base}
	database := dbtest.Open(t)
	registry, err := platform.NewRegistry(provider)
	require.NoError(err)
	refs := []ghclient.RepoRef{
		{Platform: platform.KindGitHub, PlatformHost: "github.com", Owner: "acme", Name: "widget", RepoPath: "acme/widget", Key: platform.RepositoryIDKey(1001)},
		{Platform: platform.KindGitHub, PlatformHost: "github.com", Owner: "other", Name: "tool", RepoPath: "other/tool", Key: platform.RepositoryIDKey(1002)},
	}
	for _, ref := range refs {
		_, err := reposeed.Seed(t.Context(), database, platformdb.DBRepoIdentity(platform.RepoRef{
			Platform: ref.Platform, Host: ref.PlatformHost, Owner: ref.Owner, Name: ref.Name,
			RepoPath: ref.RepoPath, Key: ref.Key,
		}))
		require.NoError(err)
	}
	syncer := ghclient.NewSyncerWithRegistry(registry, database, nil, refs, time.Hour, nil, nil)
	t.Cleanup(syncer.Stop)
	srv := wiredServer(&Server{db: database, syncer: syncer})

	got, err := srv.authapi.ResolveAuthenticatedViewerLogins(t.Context(), nil)
	require.NoError(err)
	require.Len(got, 2)
	assert.Equal(2, base.callCount())
}

var (
	_ platform.AuthenticatedUserResolver         = (*unkeyedViewerIdentityProvider)(nil)
	_ platform.AuthenticatedUserCacheKeyResolver = (*viewerIdentityProvider)(nil)
	_ platform.AuthenticatedUserResolver         = (*viewerIdentityProvider)(nil)
)
