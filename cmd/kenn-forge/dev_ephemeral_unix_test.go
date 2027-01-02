//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/devephemeral"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
)

func TestDevEphemeralDefaultStartsWithoutProviderAccess(t *testing.T) {
	require := require.New(t)
	forgeBin := forgeProgram(t, programSettings{})
	backendScript, err := os.ReadFile(filepath.Join("..", "..", "scripts", "dev-stack-backend.sh"))
	require.NoError(err)

	var providerCalls atomic.Int32
	provider := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":42,"path":"widget","path_with_namespace":"acme/widget"}`)
	}))
	provider.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			providerCalls.Add(1)
		}
	}
	provider.StartTLS()
	t.Cleanup(provider.Close)
	providerHost := provider.Listener.Addr().String()

	root := t.TempDir()
	sourceDataDir := filepath.Join(root, "source-data")
	require.NoError(os.MkdirAll(sourceDataDir, 0o700))
	sourcePath := filepath.Join(root, "source.toml")
	sourceConfig := config.Config{
		SyncInterval: "5m", Host: "127.0.0.1", Port: 8091, DataDir: sourceDataDir,
		Repos: []config.Repo{{
			Platform: "github", PlatformHost: providerHost,
			Owner: "acme", Name: "widget",
		}},
		GitHubApps: []config.GitHubAppConfig{{
			Host: providerHost, AppID: 7,
			PrivateKeyPath: filepath.Join(root, "missing-app-key.pem"),
			InstallationID: 789, InstallationAccount: "acme",
			RepositorySelection: "all",
		}},
	}
	require.NoError(sourceConfig.Save(sourcePath))
	database := dbtest.OpenAt(t, filepath.Join(sourceDataDir, "forge.db"))
	_, err = reposeed.Seed(t.Context(), database, db.RepoIdentity{
		Platform: "github", PlatformHost: providerHost, Key: platform.RepositoryIDKey(42),
		Owner: "acme", Name: "widget", RepoPath: "acme/widget",
	})
	require.NoError(err)
	require.NoError(database.Close())

	commandDir := filepath.Join(root, "commands")
	require.NoError(os.MkdirAll(filepath.Join(commandDir, "scripts"), 0o700))
	require.NoError(os.WriteFile(
		filepath.Join(commandDir, "scripts", "dev-stack-backend.sh"), backendScript, 0o700,
	))
	require.NoError(os.WriteFile(
		filepath.Join(commandDir, "scripts", "frontend-dev.sh"),
		[]byte("#!/usr/bin/env sh\ntrap 'exit 0' INT TERM\nwhile :; do sleep 1; done\n"), 0o700,
	))
	binDir := filepath.Join(root, "bin")
	require.NoError(os.Mkdir(binDir, 0o700))
	require.NoError(os.WriteFile(filepath.Join(binDir, "air"), []byte(`#!/usr/bin/env sh
while [ "$1" != "--" ]; do shift; done
shift
exec "$FORGE_TEST_BIN" "$@"
`), 0o700))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FORGE_TEST_BIN", forgeBin)
	t.Setenv("KENN_FORGE_HOME", filepath.Join(root, "runtime"))
	t.Setenv("BACKEND_ARGS", "")

	// The stack scripts run from the working directory.
	t.Chdir(commandDir)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- devephemeral.Run(ctx, []string{
			"-config", sourcePath,
			"-work-dir", filepath.Join(root, "run"),
			"-backend-port", "0", "-frontend-port", "0",
		})
	}()
	statusPath := filepath.Join(root, "run", "dev-ephemeral.json")
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	// The file is replaced atomically, so it is complete once it exists.
	statusData, err := os.ReadFile(statusPath)
	for errors.Is(err, os.ErrNotExist) {
		select {
		case runErr := <-errCh:
			require.FailNow("dev stack exited before publishing its status", "error: %v", runErr)
		case <-deadline:
			require.FailNow("dev stack did not publish its status")
		case <-ticker.C:
			statusData, err = os.ReadFile(statusPath)
		}
	}
	require.NoError(err)
	var status struct {
		BackendURL string `json:"backend_url"`
	}
	require.NoError(json.Unmarshal(statusData, &status))
	require.Eventually(func() bool {
		req, requestErr := http.NewRequestWithContext(
			t.Context(), http.MethodGet, status.BackendURL+"/api/v1/repos", nil,
		)
		if requestErr != nil {
			return false
		}
		resp, requestErr := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if requestErr != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 10*time.Second, 100*time.Millisecond)
	require.Zero(providerCalls.Load())

	req, err := http.NewRequestWithContext(
		t.Context(), http.MethodPost, status.BackendURL+"/api/v1/sync", strings.NewReader("{}"),
	)
	require.NoError(err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(err)
	require.Equal(http.StatusServiceUnavailable, resp.StatusCode)
	require.NoError(resp.Body.Close())

	cancel()
	select {
	case runErr := <-errCh:
		require.NoError(runErr)
	case <-time.After(5 * time.Second):
		require.Fail("timed out waiting for dev-ephemeral shutdown")
	}
}
