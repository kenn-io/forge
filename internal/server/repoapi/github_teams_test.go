package repoapi

import (
	"context"
	"encoding/json"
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
	mu               sync.Mutex
	calls            int
	orgCalls         int
	orgMemberCalls   int
	memberCalls      int
	err              error
	memberErr        error
	org              string
	members          map[string][]*gh.User
	orgMembers       []*gh.User
	onListOrgMembers func()
}

func (f *teamFixture) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *teamFixture) ListOrgTeams(_ context.Context, org string) ([]*gh.Team, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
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
	f.mu.Lock()
	defer f.mu.Unlock()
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
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.memberCalls++
	f.org = org
	if f.memberErr != nil {
		return nil, f.memberErr
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.members[slug], nil
}

func (f *teamFixture) ListOrgMembers(_ context.Context, org string) ([]*gh.User, error) {
	f.mu.Lock()
	f.calls++
	f.orgMemberCalls++
	f.org = org
	onCall := f.onListOrgMembers
	f.mu.Unlock()
	if onCall != nil {
		onCall()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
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
		host         string
		err          error
		status       int
		code, detail string
	}{
		{"missing user", "github.com", ghclient.ErrMissingWriteIdentity, 400, "missingCredential", `"platformHost":"github.com"`},
		{"missing user on enterprise host", "github.example.com", ghclient.ErrMissingWriteIdentity, 400, "badRequest", "run gh auth login, then restart Forge and try again"},
		{"missing route", "github.com", &ghclient.MissingRouteError{Host: "github.com", Owner: "acme"}, 400, "badRequest", "Add a token for this organization in Settings > Accounts, restart Forge, then try again. Repository-only tokens are not used."},
		{"enterprise missing route", "ghe.example.com", &ghclient.MissingRouteError{Host: "ghe.example.com", Owner: "acme"}, 400, "badRequest", "In config.toml, add a [[github_owner_tokens]] entry with this organization as owner, its GitHub hostname as host, and token_env or token_file. Restart Forge, then try again. Repository-only tokens are not used."},
		{"ownerless missing route", "github.com", &ghclient.MissingRouteError{Host: "github.com"}, 400, "badRequest", "In config.toml, add a [[github_owner_tokens]] entry"},
		{"denied", "github.com", &platform.Error{Code: platform.ErrCodePermissionDenied, Provider: platform.KindGitHub}, 403, "forbidden", "read:org"},
		{"not found", "github.com", &gh.ErrorResponse{Response: &http.Response{StatusCode: http.StatusNotFound}, Message: "not found"}, 404, "notFound", "personal account"},
		{"rate limited", "github.com", &platform.Error{Code: platform.ErrCodeRateLimited, Provider: platform.KindGitHub}, 429, "rateLimited", ""},
		{"other", "github.com", errors.New("broken upstream"), 502, "upstreamError", "broken upstream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &teamFixture{err: tc.err}
			syncer := ghclient.NewSyncer(map[string]ghclient.Client{tc.host: fake}, nil, nil, nil, time.Minute, nil, nil)
			t.Cleanup(syncer.Stop)
			cfg := &config.Config{Repos: []config.Repo{{Owner: "acme", Name: "repo", PlatformHost: tc.host}}}
			h := &Handlers{Cfg: &cfg, CfgMu: &sync.Mutex{}, Syncer: &syncer}
			mux := http.NewServeMux()
			api := humago.New(mux, huma.DefaultConfig("test", "1"))
			huma.Get(api, "/repos/github-teams", h.ListGitHubTeams)
			huma.Get(api, "/repos/github-teams/{slug}/repositories", h.ListGitHubTeamRepositories)
			for _, route := range []string{"/repos/github-teams", "/repos/github-teams/team/repositories"} {
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, route+"?platform_host="+tc.host+"&org=acme", nil))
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
	require.NoError(t, h.EnsureSearchTeamsCached(t.Context(), "@acme/pay"))
	require.Equal(t, 1, fake.orgCalls)
	require.Zero(t, fake.memberCalls)

	// Unconfigured org never calls GitHub.
	require.NoError(t, h.EnsureSearchTeamsCached(t.Context(), "@unconfigured/team"))
	require.Equal(t, 1, fake.orgCalls)
	require.Zero(t, fake.memberCalls)

	// Valid team fetches members once and reuses the SQLite cache within TTL.
	require.NoError(t, h.EnsureSearchTeamsCached(t.Context(), "@acme/payments"))
	require.Equal(t, 1, fake.orgCalls)
	require.Equal(t, 1, fake.memberCalls)

	require.NoError(t, h.EnsureSearchTeamsCached(t.Context(), "@acme/payments !@acme/payments"))
	require.Equal(t, 1, fake.orgCalls)
	require.Equal(t, 1, fake.memberCalls)

	members, err := database.ListGitHubTeamMembers(t.Context(), "github.com", "acme", "payments")
	require.NoError(t, err)
	require.Equal(t, []string{"alice", "Bob"}, members)

	// After TTL expires, airplane mode keeps serving the cached roster without hitting GitHub.
	now = now.Add(GitHubTeamCacheTTL + time.Minute)
	cfg.AirplaneMode = true
	require.NoError(t, h.EnsureSearchTeamsCached(t.Context(), "@acme/payments"))
	require.Equal(t, 1, fake.orgCalls)
	require.Equal(t, 1, fake.memberCalls)

	// Leaving airplane mode refreshes after TTL; if refresh fails, stale cache survives without error.
	cfg.AirplaneMode = false
	fake.memberErr = errors.New("temporary outage")
	require.NoError(t, h.EnsureSearchTeamsCached(t.Context(), "@acme/payments"))
	require.Equal(t, 2, fake.orgCalls)
	require.Equal(t, 2, fake.memberCalls)
	members, err = database.ListGitHubTeamMembers(t.Context(), "github.com", "acme", "payments")
	require.NoError(t, err)
	require.Equal(t, []string{"alice", "Bob"}, members)

	// Cold-cache non-404 lookup failure returns an API problem error instead of silently returning empty rows.
	require.Error(t, h.EnsureSearchTeamsCached(t.Context(), "@acme/alpha"))

	// Once GitHub recovers, refresh updates the cached roster.
	fake.memberErr = nil
	fake.members["payments"] = []*gh.User{{Login: new("carol")}}
	require.NoError(t, h.EnsureSearchTeamsCached(t.Context(), "@acme/payments"))
	members, err = database.ListGitHubTeamMembers(t.Context(), "github.com", "acme", "payments")
	require.NoError(t, err)
	require.Equal(t, []string{"carol"}, members)

	// Removing an org's last configured repo prunes its cached team/org rows.
	cfg.Repos = []config.Repo{{Owner: "other", Name: "retained"}}
	h.PruneUnconfiguredGitHubTeamCache(t.Context())
	members, err = database.ListGitHubTeamMembers(t.Context(), "github.com", "acme", "payments")
	require.NoError(t, err)
	require.Empty(t, members)
}

func decodeMembers(t *testing.T, body []byte) githubTeamMembersResponse {
	t.Helper()
	var got githubTeamMembersResponse
	require.NoError(t, json.Unmarshal(body, &got), string(body))
	return got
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
	require.Equal(t, githubTeamMembersResponse{
		Members: []githubTeamMember{
			{PlatformHost: "github.com", Login: "alice"},
			{PlatformHost: "github.com", Login: "Bob"},
		},
	}, decodeMembers(t, res.Body.Bytes()))

	// Unconfigured org without platform_host returns an empty list rather than an error.
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/payments/members?org=other", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Equal(t, githubTeamMembersResponse{Members: []githubTeamMember{}}, decodeMembers(t, res.Body.Bytes()))

	// Unconfigured org with explicit platform_host fails validation.
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/payments/members?platform_host=github.com&org=other", nil))
	require.Equal(t, http.StatusBadRequest, res.Code, res.Body.String())

	// Bare @org resolves and caches organization members.
	require.NoError(t, h.EnsureSearchTeamsCached(t.Context(), "@acme @unconfigured"))
	require.Equal(t, 1, fake.orgMemberCalls)
	require.NoError(t, h.EnsureSearchTeamsCached(t.Context(), "@acme"))
	require.Equal(t, 1, fake.orgMemberCalls)

	huma.Get(api, "/repos/github-org-members", h.ListGitHubOrgMembers)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-org-members?org=acme", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Equal(t, githubTeamMembersResponse{
		Members: []githubTeamMember{
			{PlatformHost: "github.com", Login: "alice"},
			{PlatformHost: "github.com", Login: "bob"},
			{PlatformHost: "github.com", Login: "carol"},
		},
	}, decodeMembers(t, res.Body.Bytes()))

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-org-members?org=other", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Equal(t, githubTeamMembersResponse{Members: []githubTeamMember{}}, decodeMembers(t, res.Body.Bytes()))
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
	brokenOnly := &teamFixture{
		err: errors.New("upstream unavailable"),
	}
	syncer := ghclient.NewSyncer(map[string]ghclient.Client{
		"github.com":      ghDotCom,
		"ghe.example.com": ghe,
		"personal.local":  personal,
		"broken.local":    brokenOnly,
	}, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	cfg := &config.Config{Repos: []config.Repo{
		{Owner: "acme", Name: "widget"},
		{Owner: "acme", Name: "enterprise", PlatformHost: "ghe.example.com"},
		{Owner: "solo", Name: "notes", PlatformHost: "personal.local"},
		{Owner: "down", Name: "app", PlatformHost: "broken.local"},
	}}
	h := &Handlers{Cfg: &cfg, CfgMu: &sync.Mutex{}, Db: database, Now: &nowFn, Syncer: &syncer}

	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1"))
	huma.Get(api, "/repos/github-teams/{slug}/members", h.ListGitHubTeamMembers)
	huma.Get(api, "/repos/github-org-members", h.ListGitHubOrgMembers)

	// When no configured host resolves on a cold cache, return an HTTP error.
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/payments/members?org=down", nil))
	require.Equal(t, http.StatusBadGateway, res.Code, res.Body.String())

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-org-members?org=down", nil))
	require.Equal(t, http.StatusBadGateway, res.Code, res.Body.String())

	// When one host succeeds and another fails transiently, return the healthy host's members
	// marked incomplete so callers keep filtering healthy hosts without caching it for 15 minutes.
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/payments/members?org=acme", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	partial := decodeMembers(t, res.Body.Bytes())
	require.True(t, partial.Incomplete)
	require.Equal(t, []githubTeamMember{{PlatformHost: "github.com", Login: "alice"}}, partial.Members)
	require.Contains(t, partial.Error, "ghe.example.com:")

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-org-members?org=acme", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	partial = decodeMembers(t, res.Body.Bytes())
	require.True(t, partial.Incomplete)
	require.Equal(t, []githubTeamMember{{PlatformHost: "github.com", Login: "alice"}}, partial.Members)

	// Server-side list searches allow partial include-only multi-host resolution while
	// failing exclusions so excluded authors never leak.
	require.NoError(t, h.EnsureSearchTeamsCached(t.Context(), "@acme/payments"))
	require.NoError(t, h.EnsureSearchTeamsCached(t.Context(), "@acme"))
	require.Error(t, h.EnsureSearchTeamsCached(t.Context(), "!@acme/payments"))
	require.NoError(t, h.EnsureSearchTeamsCached(t.Context(), "@solo"))

	// Confirmed 404 (e.g. personal account owner) still succeeds with a complete empty roster.
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/payments/members?org=solo", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Equal(t, githubTeamMembersResponse{Members: []githubTeamMember{}}, decodeMembers(t, res.Body.Bytes()))

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-org-members?org=solo", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Equal(t, githubTeamMembersResponse{Members: []githubTeamMember{}}, decodeMembers(t, res.Body.Bytes()))

	// Once GHE recovers, both hosts succeed and return the complete combined roster.
	combined := githubTeamMembersResponse{
		Members: []githubTeamMember{
			{PlatformHost: "ghe.example.com", Login: "carol"},
			{PlatformHost: "github.com", Login: "alice"},
		},
	}
	ghe.err = nil
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/payments/members?org=acme", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Equal(t, combined, decodeMembers(t, res.Body.Bytes()))

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-org-members?org=acme", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Equal(t, combined, decodeMembers(t, res.Body.Bytes()))

	// Confirmed missing team returns 200 empty roster.
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/missing/members?org=acme", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Equal(t, githubTeamMembersResponse{Members: []githubTeamMember{}}, decodeMembers(t, res.Body.Bytes()))

	// After TTL expires, transient refresh failure falls back to the stale cached roster.
	now = now.Add(GitHubTeamCacheTTL + time.Minute)
	ghe.err = errors.New("temporary ghe outage again")
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-teams/payments/members?org=acme", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Equal(t, combined, decodeMembers(t, res.Body.Bytes()))

	res = httptest.NewRecorder()
	mux.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/github-org-members?org=acme", nil))
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.Equal(t, combined, decodeMembers(t, res.Body.Bytes()))
}

func TestEnsureSearchTeamsCachedBareOrgEmptyPartialFails(t *testing.T) {
	t.Parallel()

	database := dbtest.Open(t)
	now := time.Date(2026, 4, 15, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	personal := &teamFixture{err: platform.ErrNotFound}
	broken := &teamFixture{err: errors.New("temporary ghe outage")}
	syncer := ghclient.NewSyncer(map[string]ghclient.Client{
		"github.com":      personal,
		"ghe.example.com": broken,
	}, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	cfg := &config.Config{Repos: []config.Repo{
		{Owner: "acme", Name: "widget"},
		{Owner: "acme", Name: "enterprise", PlatformHost: "ghe.example.com"},
	}}
	h := &Handlers{Cfg: &cfg, CfgMu: &sync.Mutex{}, Db: database, Now: &nowFn, Syncer: &syncer}

	// One host returned 404 (empty) while another host failed with nothing cached:
	// bare @acme must return an error so SQL does not fall back to literal author='acme'.
	require.Error(t, h.EnsureSearchTeamsCached(t.Context(), "@acme"))
}

func TestPruneUnconfiguredGitHubTeamCacheBlocksInFlightRestore(t *testing.T) {
	t.Parallel()

	database := dbtest.Open(t)
	now := time.Date(2026, 4, 15, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	started := make(chan struct{})
	release := make(chan struct{})
	fixture := &teamFixture{
		orgMembers: []*gh.User{{Login: new("alice")}},
		onListOrgMembers: func() {
			close(started)
			<-release
		},
	}
	syncer := ghclient.NewSyncer(map[string]ghclient.Client{
		"github.com": fixture,
	}, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)
	cfg := &config.Config{Repos: []config.Repo{{Owner: "acme", Name: "widget"}}}
	h := &Handlers{Cfg: &cfg, CfgMu: &sync.Mutex{}, Db: database, Now: &nowFn, Syncer: &syncer}

	done := make(chan error, 1)
	go func() {
		done <- h.EnsureSearchTeamsCached(t.Context(), "@acme")
	}()

	<-started
	h.CfgMu.Lock()
	cfg = &config.Config{}
	h.CfgMu.Unlock()
	h.PruneUnconfiguredGitHubTeamCache(t.Context())
	close(release)

	require.NoError(t, <-done)
	members, err := database.ListGitHubOrgMembers(t.Context(), "github.com", "acme")
	require.NoError(t, err)
	require.Empty(t, members)
	syncedAt, err := database.GetGitHubOrgMembersSyncTime(t.Context(), "github.com", "acme")
	require.NoError(t, err)
	require.Nil(t, syncedAt)
}

func TestAirplaneModeGitHubTeamLookupsDistinguishUncachedFromCached(t *testing.T) {
	t.Parallel()

	database := dbtest.Open(t)
	now := time.Date(2026, 4, 15, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	onlineFixture := &teamFixture{
		members:    map[string][]*gh.User{"payments": {{Login: new("alice")}}},
		orgMembers: []*gh.User{{Login: new("alice")}},
	}
	personalFixture := &teamFixture{err: platform.ErrNotFound}
	syncer := ghclient.NewSyncer(map[string]ghclient.Client{
		"github.com":     onlineFixture,
		"personal.local": personalFixture,
	}, database, nil, nil, time.Minute, nil, nil)
	t.Cleanup(syncer.Stop)

	cfg := &config.Config{
		AirplaneMode: true,
		Repos: []config.Repo{
			{Owner: "acme", Name: "widget"},
			{Owner: "solo", Name: "notes", PlatformHost: "personal.local"},
		},
	}
	h := &Handlers{Cfg: &cfg, CfgMu: &sync.Mutex{}, Db: database, Now: &nowFn, Syncer: &syncer}

	// Uncached configured org/team lookups must return a non-retryable 409 problem naming the mention.
	orgErr := h.EnsureSearchTeamsCached(t.Context(), "@acme")
	require.Error(t, orgErr)
	var statusErr huma.StatusError
	require.ErrorAs(t, orgErr, &statusErr)
	require.Equal(t, http.StatusConflict, statusErr.GetStatus())
	require.Contains(t, orgErr.Error(), "@acme")
	require.Contains(t, orgErr.Error(), "Sync settings")

	require.Error(t, h.EnsureSearchTeamsCached(t.Context(), "!@acme"))
	teamErr := h.EnsureSearchTeamsCached(t.Context(), "@acme/payments")
	require.Error(t, teamErr)
	require.Contains(t, teamErr.Error(), "@acme/payments")
	require.Error(t, h.EnsureSearchTeamsCached(t.Context(), "!@acme/payments"))
	require.Zero(t, onlineFixture.callCount())

	// Populate the cache while online (including a confirmed empty 404 personal account).
	cfg.AirplaneMode = false
	require.NoError(t, h.EnsureSearchTeamsCached(t.Context(), "@acme @acme/payments @solo"))
	callsOnline := onlineFixture.callCount()

	// Re-enable airplane mode well past the TTL: stale cached rosters and confirmed empty rosters still succeed offline.
	cfg.AirplaneMode = true
	now = now.Add(24 * time.Hour)
	require.NoError(t, h.EnsureSearchTeamsCached(t.Context(), "@acme !@acme @acme/payments !@acme/payments @solo"))
	require.Equal(t, callsOnline, onlineFixture.callCount())

	// A team in the cached org catalog whose members were never fetched still fails offline with its team mention.
	alphaErr := h.EnsureSearchTeamsCached(t.Context(), "@acme/alpha")
	require.Error(t, alphaErr)
	require.Contains(t, alphaErr.Error(), "@acme/alpha")
}
