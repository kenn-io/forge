package providerstartup

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
)

func mainTestTokenSource(
	t *testing.T,
	platformName, host, envName, token string,
) tokenauth.Source {
	t.Helper()
	t.Setenv(envName, token)
	return tokenauth.NewManagedSource(tokenauth.Descriptor{
		Key: tokenauth.Key{Platform: platformName, Host: host},
		Candidates: []tokenauth.Candidate{{
			Kind:    tokenauth.SourceKindEnv,
			EnvName: envName,
		}},
	}, tokenauth.Options{})
}

func TestBuildProviderControlPlaneKeepsForgeProviderHostsDistinct(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	database := dbtest.Open(t)

	callsByProvider := map[string][]providerFactoryInput{}
	factories := map[string]providerFactory{
		string(platform.KindForgejo): func(_ context.Context, input providerFactoryInput) (providerFactoryOutput, error) {
			callsByProvider[string(platform.KindForgejo)] = append(
				callsByProvider[string(platform.KindForgejo)], input,
			)
			return providerFactoryOutput{provider: mainTestRepositoryReader{
				kind: platform.KindForgejo,
				host: input.host,
			}}, nil
		},
		string(platform.KindGitea): func(_ context.Context, input providerFactoryInput) (providerFactoryOutput, error) {
			callsByProvider[string(platform.KindGitea)] = append(
				callsByProvider[string(platform.KindGitea)], input,
			)
			return providerFactoryOutput{provider: mainTestRepositoryReader{
				kind: platform.KindGitea,
				host: input.host,
			}}, nil
		},
	}

	set := tokenauth.NewSourceSet(tokenauth.Options{})
	cfg := &config.Config{
		SyncBudgetPerHour: 200,
		Platforms: []config.PlatformConfig{
			{Type: string(platform.KindForgejo), Host: "codeberg.org", TokenEnv: "FORGEJO_TEST_TOKEN"},
			{
				Type:          string(platform.KindGitea),
				Host:          "gitea.example.com",
				BaseURL:       "http://gitea-api.example.com:3000",
				AllowInsecure: true,
				TokenEnv:      "GITEA_TEST_TOKEN",
			},
		},
	}
	startup, err := buildProviderControlPlane(
		t.Context(), database,
		cfg,
		set,
		map[string]tokenauth.Source{
			HostKey(string(platform.KindForgejo), "codeberg.org"): mainTestTokenSource(
				t, string(platform.KindForgejo), "codeberg.org", "FORGEJO_TEST_TOKEN", "codeberg-token",
			),
			HostKey(string(platform.KindGitea), "gitea.example.com"): mainTestTokenSource(
				t, string(platform.KindGitea), "gitea.example.com", "GITEA_TEST_TOKEN", "gitea-token",
			),
		},
		factories, nil,
	)
	require.NoError(err)
	gitRoutes, err := buildGitStartup(cfg, set)
	require.NoError(err)
	gitRoutes.ApplyProviderControlPlane(&startup)

	forgejoCalls := callsByProvider[string(platform.KindForgejo)]
	giteaCalls := callsByProvider[string(platform.KindGitea)]
	require.Len(forgejoCalls, 1)
	require.Len(giteaCalls, 1)
	assert.Equal("codeberg.org", forgejoCalls[0].host)
	forgejoFactoryToken, err := forgejoCalls[0].tokenSource.Token(t.Context())
	require.NoError(err)
	assert.Equal("codeberg-token", forgejoFactoryToken)
	assert.Equal("gitea.example.com", giteaCalls[0].host)
	assert.Equal("http://gitea-api.example.com:3000", giteaCalls[0].baseURL)
	assert.True(giteaCalls[0].allowInsecure)
	giteaFactoryToken, err := giteaCalls[0].tokenSource.Token(t.Context())
	require.NoError(err)
	assert.Equal("gitea-token", giteaFactoryToken)
	assert.NotSame(forgejoCalls[0].rateTracker, giteaCalls[0].rateTracker)
	assert.NotSame(forgejoCalls[0].budget, giteaCalls[0].budget)
	forgejoCloneSource := gitRoutes.cloneAuth["codeberg.org"]
	giteaCloneSource := gitRoutes.cloneAuth["gitea.example.com"]
	require.NotNil(forgejoCloneSource)
	require.NotNil(giteaCloneSource)
	forgejoToken, err := forgejoCloneSource.Token(t.Context())
	require.NoError(err)
	giteaToken, err := giteaCloneSource.Token(t.Context())
	require.NoError(err)
	assert.Equal("codeberg-token", forgejoToken)
	assert.Equal("gitea-token", giteaToken)
	assert.NotNil(gitRoutes.cloneSources[tokenauth.Key{
		Platform: string(platform.KindForgejo), Host: "codeberg.org",
	}])
	assert.NotNil(gitRoutes.cloneSources[tokenauth.Key{
		Platform: string(platform.KindGitea), Host: "gitea.example.com",
	}])
	// Clone auth is the dedicated host-level source registered in the
	// SourceSet, not the provider's own source, so config reload can
	// re-point it via tokenauth.CloneKey.
	forgejoCloneManaged, ok := set.Get(tokenauth.CloneKey("codeberg.org"))
	require.True(ok)
	assert.Same(forgejoCloneManaged, forgejoCloneSource)
	giteaCloneManaged, ok := set.Get(tokenauth.CloneKey("gitea.example.com"))
	require.True(ok)
	assert.Same(giteaCloneManaged, giteaCloneSource)

	forgejoReader, err := startup.Registry.RepositoryReader(platform.KindForgejo, "codeberg.org")
	require.NoError(err)
	giteaReader, err := startup.Registry.RepositoryReader(platform.KindGitea, "gitea.example.com")
	require.NoError(err)
	assert.NotNil(forgejoReader)
	assert.NotNil(giteaReader)
}

func TestBuildProviderControlPlaneOrDegradedKeepsHealthyProviderWhenFactoryFails(t *testing.T) {
	require := require.New(t)

	set := tokenauth.NewSourceSet(tokenauth.Options{})
	startup, _, err := buildProviderControlPlaneOrDegraded(
		t.Context(), dbtest.Open(t), &config.Config{}, set,
		map[string]tokenauth.Source{
			HostKey(string(platform.KindForgejo), "forge.example.com"): mainTestTokenSource(
				t, string(platform.KindForgejo), "forge.example.com", "FORGEJO_TEST_TOKEN", "forgejo-token",
			),
			HostKey(string(platform.KindGitea), "gitea.example.com"): mainTestTokenSource(
				t, string(platform.KindGitea), "gitea.example.com", "GITEA_TEST_TOKEN", "gitea-token",
			),
		},
		map[string]providerFactory{
			string(platform.KindForgejo): func(context.Context, providerFactoryInput) (providerFactoryOutput, error) {
				return providerFactoryOutput{}, errors.New("provider API unavailable")
			},
			string(platform.KindGitea): func(_ context.Context, input providerFactoryInput) (providerFactoryOutput, error) {
				return providerFactoryOutput{provider: mainTestRepositoryReader{
					kind: platform.KindGitea,
					host: input.host,
				}}, nil
			},
		},
		nil,
	)
	require.NoError(err)
	_, err = startup.Registry.Provider(platform.KindGitea, "gitea.example.com")
	require.NoError(err)
}

func TestBuildProviderControlPlaneForServeReturnsFactoryErrorWhenSyncDisabled(t *testing.T) {
	require := require.New(t)

	set := tokenauth.NewSourceSet(tokenauth.Options{})
	_, _, err := buildProviderControlPlaneForServe(
		t.Context(), dbtest.Open(t), &config.Config{}, set,
		map[string]tokenauth.Source{
			HostKey(string(platform.KindForgejo), "forge.example.com"): mainTestTokenSource(
				t, string(platform.KindForgejo), "forge.example.com", "FORGEJO_TEST_TOKEN", "forgejo-token",
			),
		},
		map[string]providerFactory{
			string(platform.KindForgejo): func(context.Context, providerFactoryInput) (providerFactoryOutput, error) {
				return providerFactoryOutput{}, errors.New("provider API unavailable")
			},
		},
		nil, true,
	)
	require.ErrorContains(err, "create Forgejo client for forge.example.com: provider API unavailable")
}

func TestBuildProviderControlPlaneUsesRegisteredFactoryForFutureProvider(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	database := dbtest.Open(t)

	called := false
	set := tokenauth.NewSourceSet(tokenauth.Options{})
	codebergSource := mainTestTokenSource(
		t, "codeberg", "codeberg.org", "CODEBERG_TEST_TOKEN", "codeberg-token",
	)
	startup, err := buildProviderControlPlane(
		t.Context(), database,
		&config.Config{},
		set,
		map[string]tokenauth.Source{
			HostKey("codeberg", "codeberg.org"): codebergSource,
		},
		map[string]providerFactory{
			"codeberg": func(_ context.Context, input providerFactoryInput) (providerFactoryOutput, error) {
				called = true
				assert.Equal("codeberg.org", input.host)
				token, err := input.tokenSource.Token(t.Context())
				require.NoError(err)
				assert.Equal("codeberg-token", token)
				return providerFactoryOutput{
					provider: mainTestRepositoryReader{
						kind: platform.Kind("codeberg"),
						host: input.host,
					},
				}, nil
			},
		}, nil,
	)
	require.NoError(err)
	assert.True(called)

	reader, err := startup.Registry.RepositoryReader(platform.Kind("codeberg"), "codeberg.org")
	require.NoError(err)
	assert.NotNil(reader)
}

func TestBuildProviderControlPlaneSharedHostCloneAuthUsesHostLevelSource(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	database := dbtest.Open(t)
	t.Setenv("SHARED_FORGE_TOKEN", "shared-token")
	t.Setenv("KENN_FORGE_GITHUB_TOKEN", "")

	// Two providers on one host with the same credential chain, mirroring
	// the only multi-provider-per-host layout startup validation accepts.
	cfg := &config.Config{
		Platforms: []config.PlatformConfig{
			{
				Type:     string(platform.KindForgejo),
				Host:     "code.example.com",
				TokenEnv: "SHARED_FORGE_TOKEN",
			},
			{
				Type:     string(platform.KindGitea),
				Host:     "code.example.com",
				TokenEnv: "SHARED_FORGE_TOKEN",
			},
		},
	}
	set := tokenauth.NewSourceSet(tokenauth.Options{})
	providerSources, err := CollectTokenSources(t.Context(), cfg, set)
	require.NoError(err)
	require.Len(providerSources, 3)

	factories := map[string]providerFactory{
		string(platform.KindTangled): DefaultFactories()[string(platform.KindTangled)],
		string(platform.KindForgejo): func(_ context.Context, input providerFactoryInput) (providerFactoryOutput, error) {
			return providerFactoryOutput{provider: mainTestRepositoryReader{
				kind: platform.KindForgejo,
				host: input.host,
			}}, nil
		},
		string(platform.KindGitea): func(_ context.Context, input providerFactoryInput) (providerFactoryOutput, error) {
			return providerFactoryOutput{provider: mainTestRepositoryReader{
				kind: platform.KindGitea,
				host: input.host,
			}}, nil
		},
	}
	startup, err := buildProviderControlPlane(t.Context(), database, cfg, set, providerSources, factories, nil)
	require.NoError(err)
	gitRoutes, err := buildGitStartup(cfg, set)
	require.NoError(err)
	gitRoutes.ApplyProviderControlPlane(&startup)

	// Clone auth must be the host-level source under tokenauth.CloneKey,
	// not whichever provider source map iteration yielded first: reload
	// updates the host key from the config's effective per-host chain, so
	// pointing git at a provider source would detach clone auth from
	// reload whenever that provider entry is removed or loses its token.
	cloneSource := gitRoutes.cloneAuth["code.example.com"]
	require.NotNil(cloneSource)
	cloneManaged, ok := set.Get(tokenauth.CloneKey("code.example.com"))
	require.True(ok)
	assert.Same(cloneManaged, cloneSource)
	forgejoKey := HostKey(string(platform.KindForgejo), "code.example.com")
	giteaKey := HostKey(string(platform.KindGitea), "code.example.com")
	assert.NotSame(providerSources[forgejoKey], cloneSource)
	assert.NotSame(providerSources[giteaKey], cloneSource)
	token, err := cloneSource.Token(t.Context())
	require.NoError(err)
	assert.Equal("shared-token", token)
}
