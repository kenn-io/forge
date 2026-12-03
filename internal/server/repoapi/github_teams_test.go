package repoapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

type teamFixture struct {
	ghclient.Client
	calls          int
	orgCalls       int
	orgMemberCalls int
	memberCalls    int
	err            error
	memberErr      error
	org            string
	members        map[string][]*gh.User
	orgMembers     []*gh.User
}

func (f *teamFixture) ListOrgTeams(_ context.Context, org string) ([]*gh.Team, error) {
	f.calls++
	f.orgCalls++
	f.org = org
	if f.err != nil {
		return nil, f.err
	}
	return []*gh.Team{
		{Slug: new("payments"), Name: new("Payments")},
		{Slug: new(""), Name: new("Blank")},
		{Slug: new("payments"), Name: new("Duplicate Payments")},
		{Slug: new("alpha"), Name: new("alpha")},
	}, nil
}

func (f *teamFixture) ListTeamRepositories(_ context.Context, org, _ string) ([]*gh.Repository, error) {
	f.calls++
	f.org = org
	if f.err != nil {
		return nil, f.err
	}
	return []*gh.Repository{
		{ID: new(int64(1)), FullName: new("acme/new")}, {ID: new(int64(1)), FullName: new("acme/new")}, {ID: new(int64(2)), FullName: new("acme/other")}, {ID: new(int64(3)), FullName: new("acme/hidden")}, {ID: new(int64(4)), FullName: new("acme/team-api")}, {ID: new(int64(5)), FullName: new("acme/peer")}, {ID: new(int64(6)), FullName: new("forks/project")}, {ID: new(int64(7)), FullName: new("acme/pinned")},
	}, nil
}

func (f *teamFixture) ListTeamMembers(_ context.Context, org, slug string) ([]*gh.User, error) {
	f.calls++
	f.memberCalls++
	f.org = org
	if f.memberErr != nil {
		return nil, f.memberErr
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.members != nil {
		return f.members[slug], nil
	}
	return []*gh.User{{Login: new("alice")}, {Login: new("bob")}}, nil
}

func (f *teamFixture) ListOrgMembers(_ context.Context, org string) ([]*gh.User, error) {
	f.calls++
	f.orgMemberCalls++
	f.org = org
	if f.memberErr != nil {
		return nil, f.memberErr
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.orgMembers != nil {
		return f.orgMembers, nil
	}
	return []*gh.User{{Login: new("alice")}, {Login: new("bob")}, {Login: new("carol")}}, nil
}

func TestGitHubTeamRepositoriesConfiguredVisibleIdentity(t *testing.T) {
	database := dbtest.Open(t)
	refs := []ghclient.RepoRef{}
	for id, name := range []string{"new", "other", "hidden", "team-api", "peer"} {
		key := platform.RepositoryIDKey(int64(id + 1))
		rowID, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: name, Key: key})
		require.NoError(t, err)
		if name == "hidden" {
			require.NoError(t, database.SetRepoHiddenFromUI(t.Context(), rowID, true))
		}
		ref := ghclient.RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Owner: "acme", Name: name, Key: key}
		if name == "new" {
			ref.ConfiguredRepoPath = "acme/old"
		}
		refs = append(refs, ref)
	}
	key := platform.RepositoryIDKey(6)
	_, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Owner: "forks", Name: "project", Key: key})
	require.NoError(t, err)
	refs = append(refs, ghclient.RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Owner: "forks", Name: "project", Key: key, ConfiguredRepoPath: "other/old"})
	key = platform.RepositoryIDKey(7)
	_, err = reposeed.Seed(t.Context(), database, db.RepoIdentity{Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "pinned", Key: key})
	require.NoError(t, err)
	refs = append(refs, ghclient.RepoRef{Platform: platform.KindGitHub, PlatformHost: "github.com", Owner: "acme", Name: "pinned", Key: key})
	fake := &teamFixture{}
	syncer := ghclient.NewSyncer(map[string]ghclient.Client{"github.com": fake}, database, nil, refs, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	pinned := config.Repo{Owner: "acme", Name: "pinned"}
	pinned.SetRepositoryKey(platform.RepositoryIDKey(8))
	cfg := &config.Config{Repos: []config.Repo{{Owner: "acme", Name: "old"}, {Owner: "acme", Name: "hidden"}, {Owner: "acme", Name: "team-*"}, {Owner: "other", Name: "alias", RepoPath: "other/old"}, pinned}}
	mu := &sync.Mutex{}
	h := &Handlers{Cfg: &cfg, CfgMu: mu, Db: database, Syncer: &syncer}
	for _, slug := range []string{"", ".", "..", "team/other", "team?other", "team%2Fother"} {
		_, err := h.ListGitHubTeamRepositories(t.Context(), &githubTeamReposInput{PlatformHost: "github.com", Org: "acme", Slug: slug})
		require.Error(t, err, "slug %q", slug)
		require.Zero(t, fake.calls, "slug %q must not reach the provider", slug)
	}
	out, err := h.ListGitHubTeamRepositories(t.Context(), &githubTeamReposInput{PlatformHost: "github.com", Org: "acme", Slug: "payments"})
	require.NoError(t, err)
	require.Equal(t, []githubTeamRepo{{PlatformRepoID: 1, RepoPath: "acme/new"}, {PlatformRepoID: 4, RepoPath: "acme/team-api"}, {PlatformRepoID: 6, RepoPath: "forks/project"}}, out.Body)
	_, err = h.ListGitHubTeams(t.Context(), &githubTeamInput{PlatformHost: "github.com", Org: "unconfigured"})
	require.Error(t, err)
	_, err = h.ListGitHubTeams(t.Context(), &githubTeamInput{PlatformHost: "other.example", Org: "acme"})
	require.Error(t, err)
	require.Equal(t, 1, fake.calls)
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1"))
	huma.Get(api, "/repos/github-teams", h.ListGitHubTeams)
	huma.Get(api, "/repos/github-teams/{slug}/repositories", h.ListGitHubTeamRepositories)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/payments/repositories?platform_host=+GITHUB.COM+&org=+acme+", nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.JSONEq(t, `[{"platform_repo_id":1,"repo_path":"acme/new"},{"platform_repo_id":4,"repo_path":"acme/team-api"},{"platform_repo_id":6,"repo_path":"forks/project"}]`, response.Body.String())
	require.Equal(t, "acme", fake.org)
	response = httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams?platform_host=+GITHUB.COM+&org=+acme+", nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.JSONEq(t, `[{"slug":"alpha","name":"alpha"},{"slug":"payments","name":"Payments"}]`, response.Body.String())
	require.Equal(t, "acme", fake.org)
}

func TestGitHubTeamHandlerErrors(t *testing.T) {
	for _, tc := range []struct {
		name         string
		err          error
		status       int
		code, detail string
	}{
		{"missing user", ghclient.ErrMissingWriteIdentity, 400, "badRequest", "run gh auth login, then restart Forge and reopen this picker"},
		{"missing route", &ghclient.MissingRouteError{Host: "github.com", Owner: "acme"}, 400, "badRequest", "In config.toml, add a [[github_owner_tokens]] entry with this organization as owner, its GitHub hostname as host, and token_env or token_file. Restart Forge and reopen this picker. Repository-only tokens are not used."},
		{"denied", &platform.Error{Code: platform.ErrCodePermissionDenied, Provider: platform.KindGitHub}, 403, "forbidden", "read:org"},
		{"not found", &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusNotFound}, Message: "not found"}, 404, "notFound", "personal account"},
		{"rate limited", &platform.Error{Code: platform.ErrCodeRateLimited, Provider: platform.KindGitHub}, 429, "rateLimited", ""},
		{"other", errors.New("broken upstream"), 502, "upstreamError", "broken upstream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &teamFixture{err: tc.err}
			syncer := ghclient.NewSyncer(map[string]ghclient.Client{"github.com": fake}, nil, nil, nil, time.Minute, nil, nil)
			t.Cleanup(syncer.Stop)
			cfg := &config.Config{Repos: []config.Repo{{Owner: "acme", Name: "repo"}}}
			h := &Handlers{Cfg: &cfg, CfgMu: &sync.Mutex{}, Syncer: &syncer}
			mux := http.NewServeMux()
			api := humago.New(mux, huma.DefaultConfig("test", "1"))
			huma.Get(api, "/repos/github-teams", h.ListGitHubTeams)
			huma.Get(api, "/repos/github-teams/{slug}/repositories", h.ListGitHubTeamRepositories)
			for _, route := range []string{"/repos/github-teams", "/repos/github-teams/team/repositories"} {
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, route+"?platform_host=github.com&org=acme", nil))
				require.Equal(t, tc.status, response.Code, response.Body.String())
				require.Contains(t, response.Body.String(), tc.code)
				if tc.detail != "" {
					require.Contains(t, response.Body.String(), tc.detail)
				}
			}
		})
	}
}

func TestGitHubTeamMembersCacheAndPartialTypingGuard(t *testing.T) {
	database := dbtest.Open(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	fake := &teamFixture{
		members: map[string][]*gh.User{
			"payments": {{Login: new("alice")}, {Login: new("Bob")}},
		},
	}
	syncer := ghclient.NewSyncer(map[string]ghclient.Client{"github.com": fake}, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	cfg := &config.Config{Repos: []config.Repo{{Owner: "acme", Name: "widget"}}}
	h := &Handlers{Cfg: &cfg, CfgMu: &sync.Mutex{}, Db: database, Now: &nowFn, Syncer: &syncer}

	// Partial slug while typing loads the org team index once and skips ListTeamMembers.
	h.EnsureSearchTeamsCached(t.Context(), "@acme/pay")
	require.Equal(t, 1, fake.orgCalls)
	require.Zero(t, fake.memberCalls)

	// Unconfigured org never calls GitHub.
	h.EnsureSearchTeamsCached(t.Context(), "@unconfigured/team")
	require.Equal(t, 1, fake.orgCalls)
	require.Zero(t, fake.memberCalls)

	// Valid team fetches members once and reuses the SQLite cache within TTL.
	h.EnsureSearchTeamsCached(t.Context(), "@acme/payments")
	require.Equal(t, 1, fake.orgCalls)
	require.Equal(t, 1, fake.memberCalls)

	h.EnsureSearchTeamsCached(t.Context(), "@acme/payments !@acme/payments")
	require.Equal(t, 1, fake.orgCalls)
	require.Equal(t, 1, fake.memberCalls)

	members, err := database.ListGitHubTeamMembers(t.Context(), "github.com", "acme", "payments")
	require.NoError(t, err)
	require.Equal(t, []string{"alice", "Bob"}, members)

	// After TTL expires, airplane mode keeps serving the cached roster without hitting GitHub.
	now = now.Add(GitHubTeamCacheTTL + time.Minute)
	cfg.AirplaneMode = true
	h.EnsureSearchTeamsCached(t.Context(), "@acme/payments")
	require.Equal(t, 1, fake.orgCalls)
	require.Equal(t, 1, fake.memberCalls)

	// Leaving airplane mode refreshes after TTL; if refresh fails, stale cache survives.
	cfg.AirplaneMode = false
	fake.memberErr = errors.New("temporary outage")
	h.EnsureSearchTeamsCached(t.Context(), "@acme/payments")
	require.Equal(t, 2, fake.orgCalls)
	require.Equal(t, 2, fake.memberCalls)
	members, err = database.ListGitHubTeamMembers(t.Context(), "github.com", "acme", "payments")
	require.NoError(t, err)
	require.Equal(t, []string{"alice", "Bob"}, members)

	// Once GitHub recovers, refresh updates the cached roster.
	fake.memberErr = nil
	fake.members["payments"] = []*gh.User{{Login: new("carol")}}
	h.EnsureSearchTeamsCached(t.Context(), "@acme/payments")
	members, err = database.ListGitHubTeamMembers(t.Context(), "github.com", "acme", "payments")
	require.NoError(t, err)
	require.Equal(t, []string{"carol"}, members)
}

func TestListGitHubTeamMembersEndpoint(t *testing.T) {
	database := dbtest.Open(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	fake := &teamFixture{
		members: map[string][]*gh.User{
			"payments": {{Login: new("Bob")}, {Login: new("alice")}},
		},
	}
	syncer := ghclient.NewSyncer(map[string]ghclient.Client{"github.com": fake}, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	cfg := &config.Config{Repos: []config.Repo{{Owner: "acme", Name: "widget"}}}
	h := &Handlers{Cfg: &cfg, CfgMu: &sync.Mutex{}, Db: database, Now: &nowFn, Syncer: &syncer}

	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1"))
	huma.Get(api, "/repos/github-teams/{slug}/members", h.ListGitHubTeamMembers)

	// Host-less query resolves configured GitHub hosts and returns sorted logins.
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/payments/members?org=acme", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.JSONEq(t, `[{"platform_host":"github.com","login":"alice"},{"platform_host":"github.com","login":"Bob"}]`, res.Body.String())

	// Unconfigured org without platform_host returns an empty list rather than an error.
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/payments/members?org=other", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.JSONEq(t, `[]`, res.Body.String())

	// Unconfigured org with explicit platform_host fails validation.
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/payments/members?platform_host=github.com&org=other", nil))
	require.Equal(t, http.StatusBadRequest, res.Code, res.Body.String())

	// Bare @org resolves and caches organization members.
	h.EnsureSearchTeamsCached(t.Context(), "@acme @unconfigured")
	require.Equal(t, 1, fake.orgMemberCalls)
	h.EnsureSearchTeamsCached(t.Context(), "@acme")
	require.Equal(t, 1, fake.orgMemberCalls)

	huma.Get(api, "/repos/github-org-members", h.ListGitHubOrgMembers)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-org-members?org=acme", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.JSONEq(t, `[{"platform_host":"github.com","login":"alice"},{"platform_host":"github.com","login":"bob"},{"platform_host":"github.com","login":"carol"}]`, res.Body.String())

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-org-members?org=other", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.JSONEq(t, `[]`, res.Body.String())
}

func TestListGitHubTeamAndOrgMembersHostlessErrorsAndRecovery(t *testing.T) {
	database := dbtest.Open(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	ghDotCom := &teamFixture{
		members:    map[string][]*gh.User{"payments": {{Login: new("alice")}}},
		orgMembers: []*gh.User{{Login: new("alice")}},
	}
	ghe := &teamFixture{
		err:        errors.New("temporary ghe outage"),
		members:    map[string][]*gh.User{"payments": {{Login: new("carol")}}},
		orgMembers: []*gh.User{{Login: new("carol")}},
	}
	personal := &teamFixture{
		err: &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusNotFound}, Message: "Not Found"},
	}
	syncer := ghclient.NewSyncer(map[string]ghclient.Client{
		"github.com":      ghDotCom,
		"ghe.example.com": ghe,
		"personal.local":  personal,
	}, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	cfg := &config.Config{Repos: []config.Repo{
		{Owner: "acme", Name: "widget"},
		{Owner: "acme", Name: "enterprise", PlatformHost: "ghe.example.com"},
		{Owner: "solo", Name: "notes", PlatformHost: "personal.local"},
	}}
	h := &Handlers{Cfg: &cfg, CfgMu: &sync.Mutex{}, Db: database, Now: &nowFn, Syncer: &syncer}

	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1"))
	huma.Get(api, "/repos/github-teams/{slug}/members", h.ListGitHubTeamMembers)
	huma.Get(api, "/repos/github-org-members", h.ListGitHubOrgMembers)

	// When one configured host fails transiently on a cold cache, the hostless endpoint
	// must fail instead of returning a partial or empty 200 that callers cache for 15 minutes.
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/payments/members?org=acme", nil))
	require.Equal(t, http.StatusBadGateway, res.Code, res.Body.String())

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-org-members?org=acme", nil))
	require.Equal(t, http.StatusBadGateway, res.Code, res.Body.String())

	// Confirmed 404 (e.g. personal account owner) still succeeds with an empty roster.
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/payments/members?org=solo", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.JSONEq(t, `[]`, res.Body.String())

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-org-members?org=solo", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.JSONEq(t, `[]`, res.Body.String())

	// Once GHE recovers, both hosts succeed and return the combined roster.
	ghe.err = nil
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/payments/members?org=acme", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.JSONEq(t, `[{"platform_host":"ghe.example.com","login":"carol"},{"platform_host":"github.com","login":"alice"}]`, res.Body.String())

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-org-members?org=acme", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.JSONEq(t, `[{"platform_host":"ghe.example.com","login":"carol"},{"platform_host":"github.com","login":"alice"}]`, res.Body.String())

	// Confirmed missing team returns 200 [].
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/missing/members?org=acme", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.JSONEq(t, `[]`, res.Body.String())

	// After TTL expires, transient refresh failure falls back to the stale cached roster.
	now = now.Add(GitHubTeamCacheTTL + time.Minute)
	ghe.err = errors.New("temporary ghe outage again")
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/payments/members?org=acme", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.JSONEq(t, `[{"platform_host":"ghe.example.com","login":"carol"},{"platform_host":"github.com","login":"alice"}]`, res.Body.String())

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-org-members?org=acme", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.JSONEq(t, `[{"platform_host":"ghe.example.com","login":"carol"},{"platform_host":"github.com","login":"alice"}]`, res.Body.String())
}
