package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
)

func TestConnectProviderAccountPublishesSavedConfig(t *testing.T) {
	srv, _, path, _ := setupTestServerWithConfig(t)
	var started bool
	srv.SetProviderAccountConnector(nil, func(_ context.Context, cfg *config.Config, kind, host string) error {
		require.Equal(t, "forgejo", kind)
		require.Equal(t, "code.example.org", host)
		require.Equal(t, "/tokens/account", cfg.Platforms[len(cfg.Platforms)-1].TokenFile)
		return nil
	}, func(ctx context.Context, _, _ string) {
		started = true
		require.NoError(t, srv.WithConfig(ctx, func(cfg *config.Config) error {
			require.Equal(t, "/tokens/account", cfg.Platforms[len(cfg.Platforms)-1].TokenFile)
			return nil
		}))
	})
	require.NoError(t, srv.connectProviderAccount(t.Context(), "forgejo", "code.example.org", "/tokens/account"))
	require.True(t, started)
	loaded, err := config.Load(path)
	require.NoError(t, err)
	require.Equal(t, "/tokens/account", loaded.Platforms[len(loaded.Platforms)-1].TokenFile)
	require.False(t, srv.bootCfgSnapshot.RestartRequiredFor(loaded))
}

func TestConnectProviderAccountRestoresConfigOnPublicationFailure(t *testing.T) {
	srv, _, path, _ := setupTestServerWithConfig(t)
	srv.SetProviderAccountConnector(nil, func(context.Context, *config.Config, string, string) error { return nil }, nil)
	require.NoError(t, srv.connectProviderAccount(t.Context(), "forgejo", "code.example.org", "/tokens/old"))
	before, err := config.Load(path)
	require.NoError(t, err)
	srv.SetProviderAccountConnector(nil, func(context.Context, *config.Config, string, string) error {
		return errors.New("provider start failed")
	}, nil)
	require.Error(t, srv.connectProviderAccount(t.Context(), "forgejo", "code.example.org", "/tokens/new"))
	after, err := config.Load(path)
	require.NoError(t, err)
	require.Equal(t, before.Platforms, after.Platforms)
	require.Equal(t, before.Platforms, srv.cfg.Platforms)
	require.Equal(t, "/tokens/old", after.Platforms[len(after.Platforms)-1].TokenFile)
	require.False(t, srv.bootCfgSnapshot.RestartRequiredFor(before))
}

func TestValidateProviderAccountDoesNotHoldConfigLock(t *testing.T) {
	srv, _, _, _ := setupTestServerWithConfig(t)
	srv.SetProviderAccountConnector(func(context.Context, *config.Config, string, string, string) (string, error) {
		require.True(t, srv.cfgMu.TryLock())
		srv.cfgMu.Unlock()
		return "user", nil
	}, nil, nil)
	_, err := srv.validateProviderAccount(t.Context(), "forgejo", "code.example.org", "token")
	require.NoError(t, err)
}

func TestProviderAccountsRouteIsWired(t *testing.T) {
	srv, _, _, _ := setupTestServerWithConfig(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/accounts", nil)
	req.Host = "127.0.0.1:8091"
	response := httptest.NewRecorder()
	srv.ServeHTTP(response, req)
	require.Equal(t, http.StatusOK, response.Code)
	require.Contains(t, response.Body.String(), "github.com")
}
