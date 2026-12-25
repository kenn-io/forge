package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"

	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/itemapi"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/platform"
)

func setupSyncBudgetTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(validReloadConfig), 0o644))
	cfg, err := config.Load(cfgPath)
	require.NoError(t, err)

	database := dbtest.Open(t)
	syncer := ghclient.NewSyncer(
		map[string]ghclient.Client{"github.com": &serverfake.MockGH{}},
		database, nil, nil, time.Minute, nil,
		map[string]*ghclient.SyncBudget{
			"github.com": ghclient.NewSyncBudgetWithEssentialReserve(cfg.BudgetPerHour(platform.KindGitHub)),
		},
	)
	t.Cleanup(syncer.Stop)
	srv := NewWithConfig(
		database, syncer, nil, nil, cfg, cfgPath,
		ServerOptions{HostCheckAllowLoopbackAnyPort: true},
	)
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	return srv, cfgPath
}

func liveSyncCeiling(t *testing.T, srv *Server) itemapi.LocalSyncCeilingStatus {
	t.Helper()
	rr := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/rate-limits", nil)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var limits itemapi.RateLimitsResponse
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&limits))
	require.Len(t, limits.LocalCeilings, 1)
	for _, ceiling := range limits.LocalCeilings {
		return ceiling
	}
	return itemapi.LocalSyncCeilingStatus{}
}

func TestConfigReloadAppliesSyncBudgetWithoutRestart(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	srv, cfgPath := setupSyncBudgetTestServer(t)

	writeConfigToml(t, cfgPath, "sync_budget_per_hour = 1200\n"+validReloadConfig)
	event := srv.configreload.ApplyConfigChange(t.Context())

	require.True(event.Valid, event.Error)
	assert.False(event.RestartRequired)
	assert.Equal(1200, liveSyncCeiling(t, srv).Limit)
}

func TestConfigReloadWaitsForWithConfig(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	srv, cfgPath := setupSyncBudgetTestServer(t)
	defaultBudget := liveSyncCeiling(t, srv).Limit
	require.NotEqual(1200, defaultBudget)

	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	var seenBudget int
	go func() {
		done <- srv.WithConfig(t.Context(), func(cfg *config.Config) error {
			seenBudget = cfg.BudgetPerHour(platform.KindGitHub)
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	writeConfigToml(t, cfgPath, "sync_budget_per_hour = 1200\n"+validReloadConfig)
	reloaded := make(chan struct{})
	go func() {
		srv.configreload.HandleConfigFileChanged()
		close(reloaded)
	}()
	require.Never(func() bool {
		select {
		case <-reloaded:
			return true
		default:
			return false
		}
	}, time.Second, 10*time.Millisecond,
		"a reload must wait until a host built from the old config is published, so the new ceiling reaches its budgets")
	close(release)
	require.NoError(<-done)
	<-reloaded
	assert.Equal(defaultBudget, seenBudget)
	assert.Equal(1200, liveSyncCeiling(t, srv).Limit)
}
