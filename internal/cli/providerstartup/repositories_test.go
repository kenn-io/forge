package providerstartup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

func TestResolveProviderReposAirplaneModeUsesCachedCatalog(t *testing.T) {
	require := require.New(t)
	database := dbtest.Open(t)
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	identity.Key = platform.RepositoryIDKey(1001)
	repoID, err := reposeed.Seed(t.Context(), database, identity)
	require.NoError(err)
	require.NoError(database.UpdateRepoProviderObservation(t.Context(), repoID, db.RepoProviderMetadata{
		WebURL:        "https://github.com/acme/widget",
		CloneURL:      "https://github.com/acme/widget.git",
		DefaultBranch: "main",
	}, nil, nil))
	called := false
	client := &testutil.FixtureClient{ListRepositoriesByOwnerFn: func(context.Context, string) ([]*gh.Repository, error) {
		called = true
		return nil, nil
	}}
	repos := resolveProviderReposForTest(t.Context(), &config.Config{
		AirplaneMode: true,
		Repos: []config.Repo{
			{Owner: "acme", Name: "*"},
			{Owner: "acme", Name: "widget", PlatformRepoID: 1001},
		},
	}, mustProviderRegistry(t, map[string]ghclient.Client{"github.com": client}), database, nil)
	require.False(called)
	require.Equal([]ghclient.RepoRef{{
		Platform:           platform.KindGitHub,
		PlatformHost:       "github.com",
		Owner:              "acme",
		Name:               "widget",
		RepoPath:           "acme/widget",
		Key:                platform.RepositoryIDKey(1001),
		WebURL:             "https://github.com/acme/widget",
		CloneURL:           "https://github.com/acme/widget.git",
		DefaultBranch:      "main",
		ConfiguredRepoPath: "acme/widget",
	}}, repos)
}

func TestResolveProviderReposExpandsConfiguredGlobs(t *testing.T) {
	assert := assert.New(t)
	cfg := &config.Config{
		Repos: []config.Repo{{Owner: "roborev-dev", Name: "*"}},
	}
	client := &testutil.FixtureClient{
		ReposByOwner: map[string][]*gh.Repository{
			"roborev-dev": {
				{
					Name:     new("kenn-forge"),
					Archived: new(false),
				},
				{
					Name:     new("archived"),
					Archived: new(true),
				},
			},
		},
	}

	repos := resolveProviderReposForTest(
		t.Context(),
		cfg,
		mustProviderRegistry(t, map[string]ghclient.Client{"github.com": client}),
		nil,
		nil,
	)

	assert.Equal([]ghclient.RepoRef{
		{
			Platform:     "github",
			Owner:        "roborev-dev",
			Name:         "kenn-forge",
			PlatformHost: "github.com",
			RepoPath:     "roborev-dev/kenn-forge",
		},
		{
			Platform:     "github",
			Owner:        "roborev-dev",
			Name:         "archived",
			PlatformHost: "github.com",
			RepoPath:     "roborev-dev/archived",
			Archived:     true,
		},
	}, repos)
}

type archiveContextRepositoryReader struct {
	mainTestRepositoryReader
	sawArchiveContext *bool
}

func (r archiveContextRepositoryReader) GetRepository(
	ctx context.Context, ref platform.RepoRef,
) (platform.Repository, error) {
	*r.sawArchiveContext = ghclient.IsArchiveSyncBudgetContext(ctx)
	return r.mainTestRepositoryReader.GetRepository(ctx, ref)
}

func TestResolveProviderReposUsesArchiveRouteWithoutOrdinaryPAT(t *testing.T) {
	require := require.New(t)
	sawArchiveContext := false
	cfg := &config.Config{
		Repos: []config.Repo{{Owner: "acme", Name: "widget"}},
		GitHubApps: []config.GitHubAppConfig{{
			Host: "github.com", AppID: 2, Role: config.GitHubAppRoleArchive,
			PrivateKeyPath: "/keys/archive.pem", InstallationID: 20,
			InstallationAccount: "acme", RepositorySelection: "all",
		}},
	}
	registry := mustProviderRegistry(t, nil, archiveContextRepositoryReader{
		kind: platform.KindGitHub, host: "github.com",
		sawArchiveContext: &sawArchiveContext,
	})

	repos := resolveProviderReposForTest(t.Context(), cfg, registry, nil, nil)

	require.Len(repos, 1)
	assert.True(t, sawArchiveContext,
		"archive-covered startup resolution must use the archive route")
}

type slowRepositoryReader struct {
	mainTestRepositoryReader
	wait func()
}

func (r slowRepositoryReader) GetRepository(
	ctx context.Context, ref platform.RepoRef,
) (platform.Repository, error) {
	r.wait()
	if ref.Name == "repo-05" {
		return platform.Repository{}, errors.New("transient resolve failure")
	}
	return r.mainTestRepositoryReader.GetRepository(ctx, ref)
}

func TestResolveProviderReposOverlapsReadsAndKeepsConfigOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := &config.Config{}
		want := []string{}
		for i := range 2 * repositoryReads {
			name := fmt.Sprintf("repo-%02d", i)
			cfg.Repos = append(cfg.Repos, config.Repo{Owner: "acme", Name: name})
			want = append(want, name)
		}
		registry := mustProviderRegistry(t, nil, slowRepositoryReader{
			kind: platform.KindGitHub, host: "github.com",
			wait: func() { time.Sleep(time.Second) },
		})

		start := time.Now()
		repos := resolveProviderReposForTest(t.Context(), cfg, registry, nil, nil)

		assert.Equal(t, 2*time.Second, time.Since(start))
		got := []string{}
		for _, repo := range repos {
			got = append(got, repo.Name)
		}
		assert.Equal(t, want, got, "a failed read keeps its configured repository and its place")
	})
}

type getRepoFailingClient struct {
	*testutil.FixtureClient
}

func (getRepoFailingClient) GetRepository(
	context.Context, string, string,
) (*gh.Repository, error) {
	return nil, errors.New("transient resolve failure")
}

func (getRepoFailingClient) GetRepositoryByID(
	context.Context, string, string, int64,
) (*gh.Repository, error) {
	return nil, errors.New("transient resolve failure")
}

func TestResolveProviderReposPrefersResolvedOverFallbackDuplicates(t *testing.T) {
	assert := assert.New(t)
	// The exact entry fails resolution and falls back to a synthetic ref;
	// the overlapping glob resolves the same repo as archived. The resolved
	// metadata must win or the archived repo would be polled as live.
	cfg := &config.Config{
		Repos: []config.Repo{
			{Owner: "acme", Name: "archived"},
			{Owner: "acme", Name: "*"},
		},
	}
	client := getRepoFailingClient{&testutil.FixtureClient{
		ReposByOwner: map[string][]*gh.Repository{
			"acme": {{
				ID:       new(int64(1001)),
				Name:     new("archived"),
				Owner:    &gh.User{Login: new("acme")},
				Archived: new(true),
			}},
		},
	}}

	repos := resolveProviderReposForTest(
		t.Context(),
		cfg,
		mustProviderRegistry(t, map[string]ghclient.Client{"github.com": client}),
		nil,
		nil,
	)

	assert.Equal([]ghclient.RepoRef{{
		Platform:           "github",
		Owner:              "acme",
		Name:               "archived",
		PlatformHost:       "github.com",
		RepoPath:           "acme/archived",
		Key:                platform.RepositoryIDKey(1001),
		Archived:           true,
		ConfiguredRepoPath: "acme/archived",
	}}, repos)
}

func TestResolveProviderReposKeepsExactReposWhenResolutionFails(t *testing.T) {
	assert := assert.New(t)
	cfg := &config.Config{
		Repos: []config.Repo{{Owner: "roborev-dev", Name: "kenn-forge"}},
	}

	repos := resolveProviderReposForTest(
		t.Context(),
		cfg,
		mustProviderRegistry(t, nil),
		nil,
		nil,
	)

	assert.Equal([]ghclient.RepoRef{{
		Platform:           "github",
		Owner:              "roborev-dev",
		Name:               "kenn-forge",
		PlatformHost:       "github.com",
		RepoPath:           "roborev-dev/kenn-forge",
		ConfiguredRepoPath: "roborev-dev/kenn-forge",
	}}, repos)
}

func TestResolveProviderReposUsesStableIdentityAfterRouteReuse(t *testing.T) {
	require := require.New(t)
	database := dbtest.Open(t)
	renamed := db.GitHubRepoIdentity("github.com", "acme", "tools-renamed")
	renamed.Key = platform.RepositoryIDKey(1001)
	_, err := database.ObserveRepository(t.Context(), renamed)
	require.NoError(err)
	replacement := db.GitHubRepoIdentity("github.com", "acme", "tools")
	replacement.Key = platform.RepositoryIDKey(1002)
	_, err = database.ObserveRepository(t.Context(), replacement)
	require.NoError(err)

	cfg := &config.Config{Repos: []config.Repo{{
		Owner: "acme", Name: "tools", PlatformRepoID: 1001,
	}}}
	client := getRepoFailingClient{&testutil.FixtureClient{}}
	repos := resolveProviderReposForTest(
		t.Context(), cfg,
		mustProviderRegistry(t, map[string]ghclient.Client{"github.com": client}),
		database, nil,
	)

	require.Len(repos, 1)
	require.Equal(renamed.Key, repos[0].Key)
	require.Equal("acme/tools-renamed", repos[0].RepoPath)

	withoutCatalog := resolveProviderReposForTest(
		t.Context(), cfg,
		mustProviderRegistry(t, map[string]ghclient.Client{"github.com": client}),
		nil, nil,
	)
	require.Empty(withoutCatalog, "a stable identity must not fall back to a reused route")
}

func TestResolveProviderReposRegistersCredentialAliasForCatalogFallback(t *testing.T) {
	require := require.New(t)
	database := dbtest.Open(t)
	renamed := db.GitHubRepoIdentity("github.com", "acme", "tools-new")
	renamed.Key = platform.RepositoryIDKey(1001)
	_, err := database.ObserveRepository(t.Context(), renamed)
	require.NoError(err)

	client := getRepoFailingClient{&testutil.FixtureClient{}}
	router, err := ghclient.NewHostRouter("github.com", &ghclient.Route{
		Key:    ghclient.RouteKey{Host: "github.com", Owner: "acme", Name: "tools"},
		Client: client,
	})
	require.NoError(err)
	cfg := &config.Config{Repos: []config.Repo{{
		Owner: "acme", Name: "tools", PlatformRepoID: 1001,
	}}}

	repos := resolveProviderReposForTest(
		t.Context(),
		cfg,
		mustProviderRegistry(t, map[string]ghclient.Client{"github.com": client}),
		database,
		map[string]*ghclient.HostRouter{"github.com": router},
	)

	require.Len(repos, 1)
	require.Equal("tools-new", repos[0].Name)
	// The recovered renamed route must keep resolving to the exact entry's
	// repo-scoped credential instead of falling through to owner or host
	// routes.
	route, err := router.RouteForRepo("acme", "tools-new")
	require.NoError(err)
	require.Equal("tools", route.Key.Name)
}

func TestResolveProviderReposFallsBackToDBForOfflineGlobs(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	database := dbtest.Open(t)

	ctx := t.Context()
	widgets := db.GitHubRepoIdentity("github.com", "acme", "widgets")
	widgets.Key = platform.RepositoryIDKey(1001)
	_, err := reposeed.Seed(ctx, database, widgets)
	require.NoError(err)
	tools := db.GitHubRepoIdentity("github.com", "acme", "tools")
	tools.Key = platform.RepositoryIDKey(1002)
	_, err = reposeed.Seed(ctx, database, tools)
	require.NoError(err)

	cfg := &config.Config{
		Repos: []config.Repo{{Owner: "acme", Name: "*"}},
	}

	repos := resolveProviderReposForTest(
		ctx, cfg, mustProviderRegistry(t, nil), database, nil,
	)

	assert.ElementsMatch([]ghclient.RepoRef{
		{
			Platform:     platform.KindGitHub,
			Owner:        "acme",
			Name:         "widgets",
			PlatformHost: "github.com",
			RepoPath:     "acme/widgets",
			Key:          platform.RepositoryIDKey(1001),
		},
		{
			Platform:     platform.KindGitHub,
			Owner:        "acme",
			Name:         "tools",
			PlatformHost: "github.com",
			RepoPath:     "acme/tools",
			Key:          platform.RepositoryIDKey(1002),
		},
	}, repos)
}

func TestResolveProviderReposUsesProviderRegistryForGitLab(t *testing.T) {
	assert := assert.New(t)
	cfg := &config.Config{
		Repos: []config.Repo{{
			Platform:     "gitlab",
			PlatformHost: "gitlab.com",
			Owner:        "group/subgroup",
			Name:         "project",
		}},
	}
	registry := mustProviderRegistry(t, nil, mainTestRepositoryReader{
		kind: platform.KindGitLab,
		host: "gitlab.com",
	})

	repos := resolveProviderReposForTest(t.Context(), cfg, registry, nil, nil)

	assert.Equal([]ghclient.RepoRef{{
		Platform:           platform.KindGitLab,
		PlatformHost:       "gitlab.com",
		Owner:              "group/subgroup",
		Name:               "project",
		RepoPath:           "group/subgroup/project",
		ConfiguredRepoPath: "group/subgroup/project",
	}}, repos)
}

type pausedRepositoryReader struct {
	mainTestRepositoryReader
	until time.Time
}

func (r pausedRepositoryReader) GetRepository(context.Context, platform.RepoRef) (platform.Repository, error) {
	return platform.Repository{}, &platform.Error{Provider: r.kind, PlatformHost: r.host, Code: platform.ErrCodeRateLimited, ResetAt: &r.until, Err: platform.ErrBackgroundPaused}
}

func TestResolveProviderReposRecordsPausedPinnedGitLabRepo(t *testing.T) {
	until := time.Now().Add(time.Minute)
	cfg := &config.Config{Repos: []config.Repo{{
		Platform: "gitlab", PlatformHost: "gitlab.com", Owner: "group", Name: "project", PlatformRepoID: 1001,
	}}}
	registry := mustProviderRegistry(t, nil, pausedRepositoryReader{
		kind:  platform.KindGitLab,
		host:  "gitlab.com",
		until: until,
	})
	var pauseUntil time.Time
	repos := ResolveRepos(t.Context(), cfg, registry, nil, nil, &pauseUntil)
	assert.Empty(t, repos)
	assert.Equal(t, until, pauseUntil)
}

func TestConfigureCloneTransportPolicyUsesExactProviderIdentity(t *testing.T) {
	clones := gitclone.New(t.TempDir(), nil)
	ConfigureCloneTransportPolicy(clones, &config.Config{
		Platforms: []config.PlatformConfig{
			{
				Type:          "gitea",
				Host:          "gitea.example.test:3000",
				AllowInsecure: true,
			},
			{
				Type: "gitea",
				Host: "secure-gitea.example.test",
			},
		},
	})

	assert.True(t, clones.AllowsInsecureHTTP("gitea", "gitea.example.test:3000"))
	assert.False(t, clones.AllowsInsecureHTTP("forgejo", "gitea.example.test:3000"))
	assert.False(t, clones.AllowsInsecureHTTP("gitea", "secure-gitea.example.test"))
}

func TestStartupFallbackKeepsPersistedGlobMatchesInAPIs(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	dir := t.TempDir()
	database := dbtest.Open(t)

	forge := db.GitHubRepoIdentity("github.com", "roborev-dev", "kenn-forge")
	forge.Key = platform.RepositoryIDKey(1001)
	_, err := reposeed.Seed(t.Context(), database, forge)
	require.NoError(err)
	worker := db.GitHubRepoIdentity("github.com", "roborev-dev", "worker")
	worker.Key = platform.RepositoryIDKey(1002)
	_, err = reposeed.Seed(t.Context(), database, worker)
	require.NoError(err)

	cfgPath := filepath.Join(dir, "config.toml")
	cfg := &config.Config{
		GitHubTokenEnv: "KENN_FORGE_GITHUB_TOKEN",
		Host:           "127.0.0.1",
		Port:           8091,
		BasePath:       "/",
		DataDir:        dir,
		Repos: []config.Repo{
			{Owner: "roborev-dev", Name: "*"},
		},
		Activity: config.Activity{
			ViewMode:  "flat",
			TimeRange: "7d",
		},
	}
	require.NoError(cfg.Save(cfgPath))

	client := &testutil.FixtureClient{
		ListRepositoriesByOwnerFn: func(
			context.Context, string,
		) ([]*gh.Repository, error) {
			return nil, errors.New("offline")
		},
	}
	repos := resolveProviderReposForTest(
		t.Context(),
		cfg,
		mustProviderRegistry(t, map[string]ghclient.Client{"github.com": client}),
		database,
		nil,
	)
	syncer := ghclient.NewSyncer(
		map[string]ghclient.Client{"github.com": client},
		database, nil, repos, 0, nil, nil,
	)
	t.Cleanup(syncer.Stop)

	srv := server.NewWithConfig(
		database, syncer, nil, nil, cfg, cfgPath,
		server.ServerOptions{},
	)

	reposReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/repos", nil)
	reposReq.Host = "127.0.0.1:8091"
	reposRR := httptest.NewRecorder()
	srv.ServeHTTP(reposRR, reposReq)
	require.Equal(http.StatusOK, reposRR.Code, reposRR.Body.String())

	var listed []struct {
		Owner string `json:"owner"`
		Name  string `json:"name"`
	}
	require.NoError(json.NewDecoder(reposRR.Body).Decode(&listed))
	require.Len(listed, 2)
	assert.ElementsMatch([]string{"kenn-forge", "worker"}, []string{
		listed[0].Name,
		listed[1].Name,
	})

	settingsReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/settings", nil)
	settingsReq.Host = "127.0.0.1:8091"
	settingsRR := httptest.NewRecorder()
	srv.ServeHTTP(settingsRR, settingsReq)
	require.Equal(http.StatusOK, settingsRR.Code, settingsRR.Body.String())

	var settings struct {
		Repos []struct {
			Owner            string `json:"owner"`
			Name             string `json:"name"`
			MatchedRepoCount int    `json:"matched_repo_count"`
		} `json:"repos"`
	}
	require.NoError(json.NewDecoder(settingsRR.Body).Decode(&settings))
	require.Len(settings.Repos, 1)
	assert.Equal("roborev-dev", settings.Repos[0].Owner)
	assert.Equal("*", settings.Repos[0].Name)
	assert.Equal(2, settings.Repos[0].MatchedRepoCount)
}

func mustProviderRegistry(
	t *testing.T,
	clients map[string]ghclient.Client,
	providers ...platform.Provider,
) *platform.Registry {
	t.Helper()
	registry, err := ghclient.NewProviderRegistry(clients, providers...)
	require.NoError(t, err)
	return registry
}

type mainTestRepositoryReader struct {
	kind platform.Kind
	host string
}

func (r mainTestRepositoryReader) Platform() platform.Kind {
	return r.kind
}

func (r mainTestRepositoryReader) Host() string {
	return r.host
}

func (r mainTestRepositoryReader) Capabilities() platform.Capabilities {
	return platform.Capabilities{ReadRepositories: true}
}

func (r mainTestRepositoryReader) GetRepository(
	_ context.Context,
	ref platform.RepoRef,
) (platform.Repository, error) {
	return platform.Repository{Ref: ref}, nil
}

func (r mainTestRepositoryReader) ListRepositories(
	_ context.Context,
	owner string,
	_ platform.RepositoryListOptions,
) ([]platform.Repository, error) {
	return []platform.Repository{{
		Ref: platform.RepoRef{
			Platform: r.kind,
			Host:     r.host,
			Owner:    owner,
			Name:     "project",
			RepoPath: owner + "/project",
		},
	}}, nil
}

func TestResolveStartupReposDoesNotContactProvider(t *testing.T) {
	require := require.New(t)
	database := dbtest.Open(t)
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	identity.Key = platform.RepositoryIDKey(1001)
	_, err := reposeed.Seed(t.Context(), database, identity)
	require.NoError(err)
	repos := ResolveStartupRepos(t.Context(), &config.Config{
		Repos: []config.Repo{{Owner: "acme", Name: "*"}},
	}, database, nil)
	require.Len(repos, 1)
	require.Equal(platform.RepositoryIDKey(1001), repos[0].Key)
}

func TestResolveStartupReposKeepsGitLabSubgroups(t *testing.T) {
	require := require.New(t)
	database := dbtest.Open(t)
	for id, route := range map[int64][2]string{
		1: {"demo", "lib-a"}, 2: {"demo/sub", "lib-b"}, 3: {"demo-other", "lib-c"},
	} {
		_, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{
			Platform: "gitlab", PlatformHost: "gitlab.example.com", Key: platform.RepositoryIDKey(id),
			Owner: route[0], Name: route[1], RepoPath: route[0] + "/" + route[1],
		})
		require.NoError(err)
	}
	repos := ResolveStartupRepos(t.Context(), &config.Config{
		Repos: []config.Repo{{Platform: "gitlab", PlatformHost: "gitlab.example.com", Owner: "demo", Name: "lib-*"}},
	}, database, nil)
	var got []string
	for _, repo := range repos {
		got = append(got, repo.RepoPath)
	}
	require.ElementsMatch([]string{"demo/lib-a", "demo/sub/lib-b"}, got)
}

func TestResolveStartupReposPreservesProviderIdentities(t *testing.T) {
	for _, provider := range []string{"github", "gitlab", "forgejo", "gitea"} {
		t.Run(provider, func(t *testing.T) {
			require := require.New(t)
			database := dbtest.Open(t)
			identity := db.RepoIdentity{Platform: provider, PlatformHost: "forge.example", Key: platform.RepositoryIDKey(12345), Owner: "acme", Name: "widget", RepoPath: "acme/widget"}
			_, err := reposeed.Seed(t.Context(), database, identity)
			require.NoError(err)
			cfg := &config.Config{Repos: []config.Repo{
				{Platform: provider, PlatformHost: "forge.example", Owner: "acme", Name: "widget", PlatformRepoID: 12345},
				{Platform: provider, PlatformHost: "forge.example", Owner: "acme", Name: "widget", PlatformRepoID: 67890},
				{Platform: provider, PlatformHost: "forge.example", Owner: "acme", Name: "new"},
			}}
			repos := ResolveStartupRepos(t.Context(), cfg, database, nil)
			require.Len(repos, 1, "uncached configurations await background discovery")
			require.Equal(platform.RepositoryIDKey(12345), repos[0].Key)
			require.Equal(platform.Kind(provider), repos[0].Platform)
		})
	}
}

var (
	_ platform.RepositoryReader = (*archiveContextRepositoryReader)(nil)
	_ platform.RepositoryReader = (*mainTestRepositoryReader)(nil)
	_ platform.RepositoryReader = (*pausedRepositoryReader)(nil)
	_ platform.RepositoryReader = (*slowRepositoryReader)(nil)
)
