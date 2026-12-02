package configreload

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/kit/embedconfig"
)

func TestReloadPauseRetryMovesToEarlierDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var cfg *config.Config
		var syncer *ghclient.Syncer
		var cfgMu, reloadMu sync.Mutex
		done := make(chan struct{})
		handlers := Handlers{
			Cfg: &cfg, Syncer: &syncer, CfgMu: &cfgMu, ConfigReloadMu: &reloadMu,
			RunBackground: func(fn func(context.Context)) bool {
				go func() { fn(ctx); close(done) }()
				return true
			},
		}
		handlers.scheduleReloadPauseRetry(time.Now().Add(time.Hour))
		handlers.scheduleReloadPauseRetry(time.Now().Add(2 * time.Minute))
		handlers.scheduleReloadPauseRetry(time.Now().Add(5 * time.Minute))
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		select {
		case <-done:
		default:
			require.FailNow(t, "retry did not run at the earliest deadline")
		}
	})
}

// A settings write validates its clone, and validation rewrites each declared
// spoke while hub reconciliation reads the running config without that lock.
func TestCloneReloadedConfigDetachesDeclaredSpokes(t *testing.T) {
	running := &config.Config{Fleet: config.Fleet{
		DeclaredSpokes: []config.FleetDeclaredSpoke{{
			Name: "build-box", BaseURL: "https://spoke.example",
		}},
	}}

	candidate := CloneReloadedConfig(running)
	candidate.Fleet.DeclaredSpokes[0].Name = "mutated"

	require.Equal(t, "build-box", running.Fleet.DeclaredSpokes[0].Name)
}

func TestApplyConfigChangeWithoutConfigReturnsDisabledBeforeFileLoad(t *testing.T) {
	var cfg *config.Config
	var cfgMu sync.Mutex
	cfgPath := filepath.Join(t.TempDir(), "missing.toml")
	handlers := Handlers{
		Cfg:                       &cfg,
		CfgMu:                     &cfgMu,
		CfgPath:                   &cfgPath,
		UpdateRuntimeStripEnvVars: func(*config.Config) {},
	}

	event := handlers.ApplyConfigChange(t.Context())

	require.False(t, event.Valid)
	require.Equal(t, "config reload disabled: server has no in-memory config", event.Error)
}

func TestProviderHostRestartRequiredIsScopedToTheHost(t *testing.T) {
	boot := &config.Config{Platforms: []config.PlatformConfig{
		{Type: "gitea", Host: "gitea-a.example.test", BaseURL: "https://gitea-a.example.test", TokenEnv: "GITEA_A_TOKEN"},
		{Type: "gitea", Host: "gitea-b.example.test", BaseURL: "https://gitea-b.example.test", TokenEnv: "GITEA_B_TOKEN"},
	}}
	snapshot := SnapshotStartupConfig(boot)
	changed := func(edit func(*config.Config)) *config.Config {
		cfg := CloneReloadedConfig(boot)
		edit(&cfg)
		return &cfg
	}
	for _, tc := range []struct {
		name string
		cfg  *config.Config
		want bool
	}{{
		name: "own transport moved",
		cfg:  changed(func(c *config.Config) { c.Platforms[0].BaseURL = "https://moved.example.test" }),
		want: true,
	}, {
		name: "other host's transport moved",
		cfg:  changed(func(c *config.Config) { c.Platforms[1].BaseURL = "https://moved.example.test" }),
	}, {
		name: "own token renamed",
		cfg:  changed(func(c *config.Config) { c.Platforms[0].TokenEnv = "GITEA_A_ROTATED_TOKEN" }),
	}, {
		name: "host removed",
		cfg:  changed(func(c *config.Config) { c.Platforms = c.Platforms[1:] }),
		want: true,
	}} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, snapshot.ProviderHostRestartRequired(tc.cfg, "gitea", "gitea-a.example.test"))
		})
	}
}

func TestAdoptProviderHost(t *testing.T) {
	boot := &config.Config{}
	snapshot := SnapshotStartupConfig(boot)
	changed := CloneReloadedConfig(boot)
	changed.SetPlatformTokenFile("forgejo", "code.example.org", "/tokens/forgejo")
	changed.SetPlatformTokenFile("gitea", "git.example.org", "/tokens/gitea")
	require.True(t, snapshot.AdoptProviderHost(&changed, "forgejo", "code.example.org"))
	require.False(t, snapshot.ProviderHostRestartRequired(&changed, "forgejo", "code.example.org"))
	require.True(t, snapshot.ProviderHostRestartRequired(&changed, "gitea", "git.example.org"))
	require.True(t, snapshot.RestartRequiredFor(&changed))
	require.True(t, snapshot.AdoptProviderHost(&changed, "gitea", "git.example.org"))
	require.False(t, snapshot.RestartRequiredFor(&changed))
}

func TestRegisteredCredentialRecoveryKeepsTransportDrift(t *testing.T) {
	boot := &config.Config{Platforms: []config.PlatformConfig{{Type: "gitea", Host: "git.example.org", BaseURL: "https://old.example.org"}}}
	snapshot := SnapshotStartupConfig(boot)
	changed := CloneReloadedConfig(boot)
	changed.Platforms[0].BaseURL = "https://new.example.org"
	changed.SetPlatformTokenFile("gitea", "git.example.org", "/tokens/gitea")
	require.True(t, snapshot.AdoptRegisteredHostCredential(&changed, "gitea", "git.example.org"))
	require.True(t, snapshot.RestartRequiredFor(&changed))
	require.True(t, snapshot.AdoptRegisteredHostCredential(&changed, "gitea", "git.example.org"))
	require.True(t, snapshot.RestartRequiredFor(&changed))
}

func TestRegisteredCredentialRecoveryKeepsScopedRoutes(t *testing.T) {
	boot := &config.Config{Repos: []config.Repo{{Owner: "team", Name: "project"}, {Owner: "other", Name: "project", PlatformHost: "ghe.example.org"}}, GitHubOwnerTokens: []config.GitHubOwnerTokenConfig{{Host: "github.com", Owner: "team", TokenEnv: "OLD_TOKEN"}}}
	snapshot := SnapshotStartupConfig(boot)
	oldRoutes := slices.Clone(snapshot.GitHubCredentialRoutes)
	changed := CloneReloadedConfig(boot)
	changed.GitHubOwnerTokens[0].TokenEnv = "NEW_TOKEN"
	changed.SetPlatformTokenFile("github", "github.com", "/tokens/github")
	require.True(t, snapshot.AdoptRegisteredHostCredential(&changed, "github", "github.com"))
	require.Equal(t, oldRoutes, snapshot.GitHubCredentialRoutes)
	require.True(t, snapshot.RestartRequiredFor(&changed))
}

func TestAdoptProviderHostRejectsGitHubAppTopologyChange(t *testing.T) {
	plain := &config.Config{Repos: []config.Repo{{Owner: "team", Name: "project"}}}
	withApp := CloneReloadedConfig(plain)
	withApp.GitHubApps = []config.GitHubAppConfig{{Host: "github.com", AppID: 1, PrivateKeyPath: "/keys/app.pem", InstallationID: 2, InstallationAccount: "team", RepositorySelection: "all"}}
	before := SnapshotStartupConfig(plain)
	after := SnapshotStartupConfig(&withApp)
	require.NotEqual(t, before.providerHostBinding("github", "github.com").AppSplit, after.providerHostBinding("github", "github.com").AppSplit)
	require.False(t, before.AdoptProviderHost(&withApp, "github", "github.com"))
	require.False(t, after.AdoptProviderHost(plain, "github", "github.com"))
}

func TestEmbeddingsChangeRequiresRestart(t *testing.T) {
	boot := &config.Config{}
	snapshot := SnapshotStartupConfig(boot)
	require.False(t, snapshot.RestartRequiredFor(boot))

	enabled := *boot
	enabled.Embeddings = embedconfig.Embedder{
		BaseURL: "http://127.0.0.1:11434/v1", Model: "nomic-embed-text", Dims: 768,
	}
	require.True(t, snapshot.RestartRequiredFor(&enabled), "the encoder is built once at startup")

	local := *boot
	local.LocalEmbeddings = "auto"
	require.True(t, snapshot.RestartRequiredFor(&local))
}
