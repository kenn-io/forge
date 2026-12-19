//go:build !windows

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	_ "modernc.org/sqlite"
)

func TestPrepareEphemeralConfigOverridesPortAndDataDir(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "source.toml")
	sourceDataDir := filepath.Join(dir, "source-data")
	workDir := filepath.Join(dir, "run")
	require.NoError(os.MkdirAll(workDir, 0o700))

	source := config.Config{
		SyncInterval:        "5m",
		GitHubTokenEnv:      "KENN_FORGE_GITHUB_TOKEN",
		DefaultPlatformHost: "github.com",
		Host:                "127.0.0.1",
		Port:                8091,
		DataDir:             sourceDataDir,
		Activity:            config.Activity{ViewMode: "threaded", TimeRange: "7d"},
	}
	require.NoError(source.Save(sourcePath))

	prepared, err := prepareEphemeralConfig(ephemeralOptions{
		sourceConfigPath: sourcePath,
		workDir:          workDir,
		backendPort:      39101,
		frontendPort:     39102,
	})
	require.NoError(err)

	reloaded, err := config.Load(prepared.configPath)
	require.NoError(err)
	expectedDataDir, err := filepath.EvalSymlinks(filepath.Join(workDir, "data"))
	require.NoError(err)
	assert.Equal(39101, reloaded.Port)
	assert.Equal(expectedDataDir, reloaded.DataDir)
	assert.Equal(filepath.Join(workDir, "dev-ephemeral.json"), prepared.statusPath)
	assert.Equal("http://127.0.0.1:39101", prepared.backendURL)
	assert.Equal("http://127.0.0.1:39102", prepared.frontendURL)
	assert.Equal(sourceDataDir, source.DataDir)
}

func TestPrepareEphemeralConfigDataDirDoesNotDependOnWorkingDirectory(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "source.toml")
	source := config.Config{
		SyncInterval:   "5m",
		GitHubTokenEnv: "KENN_FORGE_GITHUB_TOKEN",
		Host:           "127.0.0.1",
		Port:           8091,
		DataDir:        filepath.Join(dir, "source-data"),
		Activity:       config.Activity{ViewMode: "threaded", TimeRange: "7d"},
	}
	require.NoError(source.Save(sourcePath))

	t.Chdir(dir)
	prepared, err := prepareEphemeralConfig(ephemeralOptions{
		sourceConfigPath: sourcePath,
		workDir:          "run",
		backendPort:      39101,
		frontendPort:     39102,
	})
	require.NoError(err)
	configPath, err := filepath.Abs(prepared.configPath)
	require.NoError(err)

	// An agent hook loads the config from its own directory.
	t.Chdir(t.TempDir())
	reloaded, err := config.Load(configPath)
	require.NoError(err)
	expectedDataDir, err := filepath.EvalSymlinks(filepath.Join(dir, "run", "data"))
	require.NoError(err)
	actualDataDir, err := filepath.EvalSymlinks(reloaded.DataDir)
	require.NoError(err)
	assert.Equal(t, expectedDataDir, actualDataDir)
}

func TestPrepareEphemeralConfigSharesDefaultMCPListener(t *testing.T) {
	for _, tc := range []struct {
		name          string
		mcp           config.MCP
		mcpPortSet    bool
		requestedPort int
		expectedPort  int
	}{
		{name: "shared default", expectedPort: 39101},
		{name: "explicit flag", mcpPortSet: true, requestedPort: 39103, expectedPort: 39103},
		{name: "explicit zero flag", mcpPortSet: true},
		{name: "source port free port", mcp: config.MCP{Enabled: new(true), Port: 6661}},
		{name: "disabled", mcp: config.MCP{Enabled: new(false)}, mcpPortSet: true, requestedPort: 39103},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			dir := t.TempDir()
			sourcePath := filepath.Join(dir, "source.toml")
			workDir := filepath.Join(dir, "run")
			require.NoError(os.MkdirAll(workDir, 0o700))

			source := config.Config{
				SyncInterval:        "5m",
				GitHubTokenEnv:      "KENN_FORGE_GITHUB_TOKEN",
				DefaultPlatformHost: "github.com",
				Host:                "127.0.0.1",
				Port:                8091,
				DataDir:             filepath.Join(dir, "source-data"),
				Activity:            config.Activity{ViewMode: "threaded", TimeRange: "7d"},
				MCP:                 tc.mcp,
			}
			require.NoError(source.Save(sourcePath))

			prepared, err := prepareEphemeralConfig(ephemeralOptions{
				sourceConfigPath: sourcePath,
				workDir:          workDir,
				backendPort:      39101,
				frontendPort:     39102,
				mcpPort:          tc.requestedPort,
				mcpPortSet:       tc.mcpPortSet,
				freshDB:          true,
			})
			require.NoError(err)

			reloaded, err := config.Load(prepared.configPath)
			require.NoError(err)
			switch {
			case tc.mcp.Enabled != nil && !*tc.mcp.Enabled:
				assert.Equal(new(false), reloaded.MCP.Enabled)
				assert.Zero(reloaded.MCP.Port)
				assert.Zero(prepared.mcpPort)
				assert.Empty(prepared.mcpURL)
			case tc.mcp.Enabled == nil && !tc.mcpPortSet:
				assert.Nil(reloaded.MCP.Enabled)
				assert.Zero(reloaded.MCP.Port)
				assert.Equal(tc.expectedPort, prepared.mcpPort)
			default:
				assert.Equal(new(true), reloaded.MCP.Enabled)
				if tc.expectedPort != 0 {
					assert.Equal(tc.expectedPort, reloaded.MCP.Port)
				} else {
					assert.Positive(reloaded.MCP.Port)
					assert.NotEqual(tc.mcp.Port, reloaded.MCP.Port)
					assert.NotEqual(39101, reloaded.MCP.Port)
					assert.NotEqual(39102, reloaded.MCP.Port)
				}
				assert.Equal(reloaded.MCP.Port, prepared.mcpPort)
			}
			assert.Equal(reloaded.MCPURL(), prepared.mcpURL)
		})
	}
}

func TestSelectFreePortSkipsReservedPorts(t *testing.T) {
	for _, failNext := range []bool{false, true} {
		t.Run(fmt.Sprintf("allocation error=%t", failNext), func(t *testing.T) {
			require := require.New(t)
			listen := func() (net.Listener, error) {
				return (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
			}
			reserved, err := listen()
			require.NoError(err)
			t.Cleanup(func() { _ = reserved.Close() })
			reservedPort := reserved.Addr().(*net.TCPAddr).Port
			allocationErr := errors.New("listen failed")
			first := true
			selected, err := selectFreePort([]int{reservedPort}, func() (net.Listener, error) {
				if first {
					first = false
					return reserved, nil
				}
				if failNext {
					return nil, allocationErr
				}
				return listen()
			})
			if failNext {
				require.ErrorIs(err, allocationErr)
			} else {
				require.NoError(err)
				assert.NotEqual(t, reservedPort, selected)
			}
			// Even a rejected candidate must be released on success and failure.
			reopened, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", reserved.Addr().String())
			require.NoError(err)
			require.NoError(reopened.Close())
		})
	}
}

func TestRequireDistinctPortsRejectsAnyCollision(t *testing.T) {
	require := require.New(t)

	require.NoError(requireDistinctPorts(1, 2, 3))
	require.Error(requireDistinctPorts(1, 1, 3))
	require.Error(requireDistinctPorts(1, 2, 1))
	require.Error(requireDistinctPorts(1, 2, 2))
}

func TestRunRejectsAnotherWorkDirsFixedPorts(t *testing.T) {
	require := require.New(t)
	first := t.TempDir()
	script := filepath.Join(first, "blocking.sh")
	writeBlockingScript(t, script)
	child, _ := startTestCommand(t, commandSpec{name: script})
	started, err := processStartTime(child.Process.Pid)
	require.NoError(err)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(err)
	t.Cleanup(func() { _ = listener.Close() })
	port := listener.Addr().(*net.TCPAddr).Port
	require.NoError(writeStatusFile(statusPathForWorkDir(first), ephemeralStatus{
		PID: child.Process.Pid, PIDStartedAt: started,
		BackendPID: child.Process.Pid, BackendStartedAt: started, BackendPort: port,
		FrontendPID: child.Process.Pid, FrontendStartedAt: started,
	}))
	require.NoError(run(t.Context(), []string{
		"-work-dir", first, "-backend-port", strconv.Itoa(port),
	}))

	stackScriptDir = t.TempDir()
	t.Cleanup(func() { stackScriptDir = "" })
	for _, flag := range []string{"-backend-port", "-frontend-port"} {
		other := t.TempDir()
		err := run(t.Context(), []string{
			"-work-dir", other, "-config", filepath.Join(other, "source.toml"),
			"-fresh-db", flag, strconv.Itoa(port),
		})
		require.ErrorIs(err, syscall.EADDRINUSE)
		assert.NoFileExists(t, statusPathForWorkDir(other))
	}
}

func TestProcessIdentityAcrossTerminalEnvironments(t *testing.T) {
	t.Setenv("TZ", "Pacific/Honolulu")
	t.Setenv("LC_ALL", "C")
	pid := os.Getpid()
	legacy, err := procutil.CommandContext(t.Context(), "ps", "-p", strconv.Itoa(pid), "-o", "lstart=").Output()
	require.NoError(t, err)
	matches, err := processMatchesStartTime(processRef{pid: pid, startedAt: strings.TrimSpace(string(legacy))})
	require.NoError(t, err)
	assert.True(t, matches)
	started, err := processStartTime(pid)
	require.NoError(t, err)
	t.Setenv("TZ", "UTC")
	t.Setenv("LC_ALL", "en_US.UTF-8")
	matches, err = processMatchesStartTime(processRef{pid: pid, startedAt: started})
	require.NoError(t, err)
	assert.True(t, matches)
}

func TestPrepareEphemeralConfigForcesBackendToLoopback(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "source.toml")

	source := config.Config{
		SyncInterval:        "5m",
		GitHubTokenEnv:      "KENN_FORGE_GITHUB_TOKEN",
		DefaultPlatformHost: "github.com",
		Host:                "::1",
		Port:                8091,
		DataDir:             filepath.Join(dir, "source-data"),
		Activity:            config.Activity{ViewMode: "threaded", TimeRange: "7d"},
	}
	require.NoError(source.Save(sourcePath))

	prepared, err := prepareEphemeralConfig(ephemeralOptions{
		sourceConfigPath: sourcePath,
		workDir:          filepath.Join(dir, "run"),
		backendPort:      39131,
		frontendPort:     39132,
	})
	require.NoError(err)

	reloaded, err := config.Load(prepared.configPath)
	require.NoError(err)
	assert.Equal("127.0.0.1", reloaded.Host)
	assert.Equal("http://127.0.0.1:39131", prepared.backendURL)
	assert.Equal("::1", source.Host)
}

func TestPrepareEphemeralConfigDisablesReverseProxyTrustForDirectBackend(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "source.toml")

	source := config.Config{
		SyncInterval:        "5m",
		GitHubTokenEnv:      "KENN_FORGE_GITHUB_TOKEN",
		DefaultPlatformHost: "github.com",
		Host:                "127.0.0.1",
		Port:                8091,
		DataDir:             filepath.Join(dir, "source-data"),
		AllowedHosts:        []string{"forge.example.test"},
		TrustReverseProxy:   true,
		Activity:            config.Activity{ViewMode: "threaded", TimeRange: "7d"},
	}
	require.NoError(source.Save(sourcePath))

	prepared, err := prepareEphemeralConfig(ephemeralOptions{
		sourceConfigPath: sourcePath,
		workDir:          filepath.Join(dir, "run"),
		backendPort:      39141,
		frontendPort:     39142,
	})
	require.NoError(err)

	reloaded, err := config.Load(prepared.configPath)
	require.NoError(err)
	assert.False(reloaded.TrustReverseProxy)
	assert.True(source.TrustReverseProxy)

	srv := server.NewWithConfig(
		dbtest.Open(t), nil, nil, nil, reloaded, prepared.configPath, server.ServerOptions{},
	)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/version", nil)
	req.Host = "127.0.0.1:39141"
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())
}

func TestPrepareEphemeralConfigCopiesSourceDatabaseByDefault(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "source.toml")
	sourceDataDir := filepath.Join(dir, "source-data")
	workDir := filepath.Join(dir, "run")

	source := config.Config{
		SyncInterval:        "5m",
		GitHubTokenEnv:      "KENN_FORGE_GITHUB_TOKEN",
		DefaultPlatformHost: "github.com",
		Host:                "127.0.0.1",
		Port:                8091,
		DataDir:             sourceDataDir,
		Activity:            config.Activity{ViewMode: "threaded", TimeRange: "7d"},
	}
	require.NoError(os.MkdirAll(sourceDataDir, 0o700))
	require.NoError(source.Save(sourcePath))
	writeSQLiteMarker(t, source.DBPath(), "copied state")

	prepared, err := prepareEphemeralConfig(ephemeralOptions{
		sourceConfigPath: sourcePath,
		workDir:          workDir,
		backendPort:      39111,
		frontendPort:     39112,
	})
	require.NoError(err)

	assert.Equal(t, "copied state", readSQLiteMarker(t, filepath.Join(prepared.dataDir, "forge.db")))
}

func TestPrepareEphemeralDatabaseRejectsSourceDestinationMatch(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "forge.db")
	writeSQLiteMarker(t, dbPath, "preserve me")

	err := prepareEphemeralDatabase(dbPath, dbPath, true)
	require.Error(err)

	assert.Contains(t, err.Error(), "source and destination database are the same")
	assert.Equal(t, "preserve me", readSQLiteMarker(t, dbPath))
}

func TestPrepareEphemeralDatabaseRejectsSymlinkedSourceDestinationMatch(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real")
	linkDir := filepath.Join(dir, "link")
	require.NoError(os.MkdirAll(realDir, 0o700))
	require.NoError(os.Symlink(realDir, linkDir))

	sourcePath := filepath.Join(realDir, "forge.db")
	destPath := filepath.Join(linkDir, "forge.db")
	writeSQLiteMarker(t, sourcePath, "preserve me")

	err := prepareEphemeralDatabase(sourcePath, destPath, true)
	require.Error(err)

	assert.Contains(t, err.Error(), "source and destination database are the same")
	assert.Equal(t, "preserve me", readSQLiteMarker(t, sourcePath))
}

func TestPrepareEphemeralConfigCanStartWithFreshDatabase(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "source.toml")
	sourceDataDir := filepath.Join(dir, "source-data")
	workDir := filepath.Join(dir, "run")

	source := config.Config{
		SyncInterval:        "5m",
		GitHubTokenEnv:      "KENN_FORGE_GITHUB_TOKEN",
		DefaultPlatformHost: "github.com",
		Host:                "127.0.0.1",
		Port:                8091,
		DataDir:             sourceDataDir,
		Activity:            config.Activity{ViewMode: "threaded", TimeRange: "7d"},
	}
	require.NoError(os.MkdirAll(sourceDataDir, 0o700))
	require.NoError(source.Save(sourcePath))
	writeSQLiteMarker(t, source.DBPath(), "do not copy")

	prepared, err := prepareEphemeralConfig(ephemeralOptions{
		sourceConfigPath: sourcePath,
		workDir:          workDir,
		backendPort:      39121,
		frontendPort:     39122,
		freshDB:          true,
	})
	require.NoError(err)

	_, err = os.Stat(filepath.Join(prepared.dataDir, "forge.db"))
	require.ErrorIs(err, os.ErrNotExist)
}

func TestPrepareEphemeralConfigKeepsBasePathInBackendURL(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "source.toml")

	source := config.Config{
		SyncInterval:        "5m",
		GitHubTokenEnv:      "KENN_FORGE_GITHUB_TOKEN",
		DefaultPlatformHost: "github.com",
		Host:                "127.0.0.1",
		Port:                8091,
		BasePath:            "/kenn-forge/",
		DataDir:             filepath.Join(dir, "source-data"),
		Activity:            config.Activity{ViewMode: "threaded", TimeRange: "7d"},
	}
	require.NoError(source.Save(sourcePath))

	prepared, err := prepareEphemeralConfig(ephemeralOptions{
		sourceConfigPath: sourcePath,
		workDir:          filepath.Join(dir, "run"),
		backendPort:      39201,
		frontendPort:     39202,
	})
	require.NoError(err)

	assert.Equal(t, "http://127.0.0.1:39201/kenn-forge", prepared.backendURL)
}

func TestBuildCommandSpecsWiresEphemeralEnvironment(t *testing.T) {
	assert := assert.New(t)
	t.Setenv("PATH", "/bin")
	t.Setenv("HOME", "/tmp/home")
	t.Setenv("TMPDIR", "/tmp")
	t.Setenv("KENN_FORGE_VITE_HMR_HOST", "dev.example.test")
	t.Setenv("VITE_KENN_FORGE_FORCE_MOBILE_ROUTES", "1")
	t.Setenv("KENN_FORGE_GITHUB_TOKEN", "secret-token")
	t.Setenv("GH_TOKEN", "secret-gh")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret-aws")
	t.Setenv("OPENAI_API_KEY", "secret-openai")
	t.Setenv("AWS_ACCESS_KEY_ID", "secret-access-key")
	t.Setenv("GITHUB_PAT", "secret-pat")
	t.Setenv("SESSION_COOKIE", "secret-cookie")
	t.Setenv("PLAIN_FRONTEND_SETTING", "kept")

	specs := buildCommandSpecs(ephemeralRun{
		configPath:   "/tmp/kenn-forge-dev/config.toml",
		backendURL:   "http://127.0.0.1:39301",
		frontendPort: 39302,
		logDir:       "/tmp/kenn-forge-dev/logs",
	}, false, []string{"--host", "127.0.0.1"})

	assert.Equal("./scripts/dev-stack-backend.sh", specs.backend.name)
	assert.Contains(specs.backend.env, "KENN_FORGE_CONFIG=/tmp/kenn-forge-dev/config.toml")
	assert.Contains(specs.backend.env, "KENN_FORGE_LOG_FILE=/tmp/kenn-forge-dev/logs/backend-dev.log")
	assert.Equal("./scripts/frontend-dev.sh", specs.frontend.name)
	assert.Equal([]string{"--port", "39302", "--host", "127.0.0.1"}, specs.frontend.args)
	assert.Contains(specs.frontend.env, "KENN_FORGE_CONFIG=/tmp/kenn-forge-dev/config.toml")
	assert.Contains(specs.frontend.env, "KENN_FORGE_API_URL=http://127.0.0.1:39301")
	assert.Contains(specs.frontend.env, "PATH=/bin")
	assert.Contains(specs.frontend.env, "HOME=/tmp/home")
	assert.Contains(specs.frontend.env, "TMPDIR=/tmp")
	assert.Contains(specs.frontend.env, "KENN_FORGE_VITE_HMR_HOST=dev.example.test")
	assert.Contains(specs.frontend.env, "VITE_KENN_FORGE_FORCE_MOBILE_ROUTES=1")
	assert.NotContains(specs.frontend.env, "PLAIN_FRONTEND_SETTING=kept")
	assert.NotContains(specs.frontend.env, "KENN_FORGE_GITHUB_TOKEN=secret-token")
	assert.NotContains(specs.frontend.env, "GH_TOKEN=secret-gh")
	assert.NotContains(specs.frontend.env, "AWS_SECRET_ACCESS_KEY=secret-aws")
	assert.NotContains(specs.frontend.env, "OPENAI_API_KEY=secret-openai")
	assert.NotContains(specs.frontend.env, "AWS_ACCESS_KEY_ID=secret-access-key")
	assert.NotContains(specs.frontend.env, "GITHUB_PAT=secret-pat")
	assert.NotContains(specs.frontend.env, "SESSION_COOKIE=secret-cookie")
	assert.Contains(specs.backend.env, "KENN_FORGE_GITHUB_TOKEN=secret-token")
	assert.Contains(specs.backend.env, "OPENAI_API_KEY=secret-openai")
	assert.Contains(specs.backend.env, "BACKEND_ARGS=--disable-sync")
}

func TestBuildCommandSpecsAllowsExplicitSyncOptIn(t *testing.T) {
	assert := assert.New(t)
	t.Setenv("BACKEND_ARGS", "--debug")
	run := ephemeralRun{
		configPath:   "/tmp/kenn-forge-dev/config.toml",
		backendURL:   "http://127.0.0.1:39301",
		frontendPort: 39302,
		logDir:       "/tmp/kenn-forge-dev/logs",
	}

	specs := buildCommandSpecs(run, true, nil)

	assert.Contains(specs.backend.env, "BACKEND_ARGS=--debug")
	assert.NotContains(specs.backend.env, "--disable-sync")
}

func TestDevEphemeralDefaultStartsWithoutProviderAccess(t *testing.T) {
	require := require.New(t)
	repositoryRoot := repoRoot(t)
	forgeBin := filepath.Join(t.TempDir(), "kenn-forge")
	build := procutil.Command("go", "build", "-o", forgeBin, "./cmd/kenn-forge")
	build.Dir = repositoryRoot
	output, err := build.CombinedOutput()
	require.NoError(err, string(output))
	backendScript, err := os.ReadFile(filepath.Join(repositoryRoot, "scripts", "dev-stack-backend.sh"))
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
	writeBlockingScript(t, filepath.Join(commandDir, "scripts", "frontend-dev.sh"))
	airPath := filepath.Join(root, "air")
	require.NoError(os.WriteFile(airPath, []byte(`#!/usr/bin/env sh
while [ "$1" != "--" ]; do shift; done
shift
exec "$FORGE_TEST_BIN" "$@"
`), 0o700))
	t.Setenv("AIR_BIN", airPath)
	t.Setenv("FORGE_TEST_BIN", forgeBin)
	t.Setenv("KENN_FORGE_HOME", filepath.Join(root, "runtime"))
	t.Setenv("BACKEND_ARGS", "")

	stackScriptDir = commandDir
	t.Cleanup(func() { stackScriptDir = "" })

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		errCh <- run(ctx, []string{
			"-config", sourcePath,
			"-work-dir", filepath.Join(root, "run"),
			"-backend-port", "0", "-frontend-port", "0",
		})
	}()
	status := waitForStatusFile(t, filepath.Join(root, "run", "dev-ephemeral.json"), errCh)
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

func TestWriteStatusFileOmitsDisabledMCP(t *testing.T) {
	require := require.New(t)
	path := filepath.Join(t.TempDir(), "dev-ephemeral.json")
	require.NoError(writeStatusFile(path, ephemeralStatus{}))
	content, err := os.ReadFile(path)
	require.NoError(err)
	var fields map[string]any
	require.NoError(json.Unmarshal(content, &fields))
	assert.NotContains(t, fields, "mcp_port")
	assert.NotContains(t, fields, "mcp_url")
}

func TestResolveRunWorkDirDefaultsToStableDirectory(t *testing.T) {
	workDir, err := resolveRunWorkDir("")
	require.NoError(t, err)

	assert.Equal(t, filepath.Join("tmp", "dev-ephemeral"), workDir)
}

func TestResolveStopStatusPathDefaultsToStableStatusPath(t *testing.T) {
	statusPath, err := resolveStopStatusPath("", "")
	require.NoError(t, err)

	assert.Equal(t, filepath.Join("tmp", "dev-ephemeral", "dev-ephemeral.json"), statusPath)
}

func TestLockEphemeralWorkDirRejectsConcurrentLock(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()

	release, err := lockEphemeralWorkDir(dir)
	require.NoError(err)

	_, err = lockEphemeralWorkDir(dir)
	require.Error(err)
	assert.Contains(t, err.Error(), "ephemeral work directory is locked")

	require.NoError(release())
	release, err = lockEphemeralWorkDir(dir)
	require.NoError(err)
	require.NoError(release())
}

func TestRunWaitsForWorkDirLockBeforeReusingLiveStatus(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "dev-ephemeral.json")
	scriptPath := filepath.Join(dir, "blocking.sh")
	writeBlockingScript(t, scriptPath)
	backend, _ := startTestCommand(t, commandSpec{name: scriptPath})
	frontend, _ := startTestCommand(t, commandSpec{name: scriptPath})
	launcherStartedAt, err := processStartTime(os.Getpid())
	require.NoError(err)
	backendStartedAt, err := processStartTime(backend.Process.Pid)
	require.NoError(err)
	frontendStartedAt, err := processStartTime(frontend.Process.Pid)
	require.NoError(err)
	release, err := lockEphemeralWorkDir(dir)
	require.NoError(err)
	lockReleased := false
	t.Cleanup(func() {
		if !lockReleased {
			require.NoError(release())
		}
	})
	require.NoError(writeStatusFile(statusPath, ephemeralStatus{
		PID:               os.Getpid(),
		PIDStartedAt:      launcherStartedAt,
		BackendPID:        backend.Process.Pid,
		BackendStartedAt:  backendStartedAt,
		FrontendPID:       frontend.Process.Pid,
		FrontendStartedAt: frontendStartedAt,
		BackendURL:        "http://127.0.0.1:39411",
		FrontendURL:       "http://127.0.0.1:39412",
	}))

	errCh := make(chan error, 1)
	go func() {
		// Reusing live status binds no ports; keep allocation out of this lock test.
		errCh <- run(t.Context(), []string{
			"-work-dir", dir,
			"-backend-port", "39411",
			"-frontend-port", "39412",
			"-mcp-port", "39413",
		})
	}()
	select {
	case err := <-errCh:
		require.Failf("run returned while the workdir lock was held", "err: %v", err)
	case <-time.After(150 * time.Millisecond): //nolint:kennlint // deadlinetest: shows the event does not happen; the held workdir lock blocks run until release
	}

	require.NoError(release())
	lockReleased = true
	select {
	case err := <-errCh:
		require.NoError(err)
	case <-time.After(5 * time.Second):
		require.Fail("timed out waiting for run to reuse live status after lock release")
	}
}

func TestRunWaitsForStopLockBeforeStartingReplacementStack(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "source.toml")
	sourceDataDir := filepath.Join(dir, "source-data")
	workDir := filepath.Join(dir, "run")
	statusPath := filepath.Join(workDir, "dev-ephemeral.json")

	source := config.Config{
		SyncInterval:        "5m",
		GitHubTokenEnv:      "KENN_FORGE_GITHUB_TOKEN",
		DefaultPlatformHost: "github.com",
		Host:                "127.0.0.1",
		Port:                8091,
		DataDir:             sourceDataDir,
		Activity:            config.Activity{ViewMode: "threaded", TimeRange: "7d"},
	}
	require.NoError(os.MkdirAll(sourceDataDir, 0o700))
	require.NoError(source.Save(sourcePath))

	commandDir := filepath.Join(dir, "commands")
	writeBlockingScript(t, filepath.Join(commandDir, "scripts", "dev-stack-backend.sh"))
	writeBlockingScript(t, filepath.Join(commandDir, "scripts", "frontend-dev.sh"))

	oldScriptPath := filepath.Join(dir, "old-stack.sh")
	writeBlockingScript(t, oldScriptPath)
	oldLauncher, _ := startTestCommand(t, commandSpec{name: oldScriptPath})
	oldBackend, _ := startTestCommand(t, commandSpec{name: oldScriptPath})
	oldFrontend, _ := startTestCommand(t, commandSpec{name: oldScriptPath})
	oldLauncherStartedAt, err := processStartTime(oldLauncher.Process.Pid)
	require.NoError(err)
	oldBackendStartedAt, err := processStartTime(oldBackend.Process.Pid)
	require.NoError(err)
	oldFrontendStartedAt, err := processStartTime(oldFrontend.Process.Pid)
	require.NoError(err)
	require.NoError(writeStatusFile(statusPath, ephemeralStatus{
		PID:               oldLauncher.Process.Pid,
		PIDStartedAt:      oldLauncherStartedAt,
		BackendPID:        oldBackend.Process.Pid,
		BackendStartedAt:  oldBackendStartedAt,
		FrontendPID:       oldFrontend.Process.Pid,
		FrontendStartedAt: oldFrontendStartedAt,
		BackendURL:        "http://127.0.0.1:39411",
		FrontendURL:       "http://127.0.0.1:39412",
	}))

	release, err := lockEphemeralWorkDir(workDir)
	require.NoError(err)
	lockReleased := false
	t.Cleanup(func() {
		if !lockReleased {
			require.NoError(release())
		}
	})

	stackScriptDir = commandDir
	t.Cleanup(func() { stackScriptDir = "" })

	errCh := make(chan error, 1)
	go func() {
		errCh <- run(t.Context(), []string{
			"-config", sourcePath,
			"-work-dir", workDir,
			"-backend-port", "39511",
			"-frontend-port", "39512",
		})
	}()
	select {
	case err := <-errCh:
		require.Failf("run returned while stop held the workdir lock", "err: %v", err)
	case <-time.After(150 * time.Millisecond): //nolint:kennlint // deadlinetest: shows the event does not happen; stop holds the workdir lock until release
	}

	require.NoError(stopEphemeralStack(statusPath))
	require.NoError(release())
	lockReleased = true

	status := waitForStatusFile(t, statusPath, errCh)
	assert.NotEqual(oldBackend.Process.Pid, status.BackendPID)
	assert.NotEqual(oldFrontend.Process.Pid, status.FrontendPID)
	assert.Equal("http://127.0.0.1:39511", status.BackendURL)
	assert.Equal("http://127.0.0.1:39512", status.FrontendURL)

	status.PID = 0
	require.NoError(writeStatusFile(statusPath, status))
	require.NoError(stopEphemeralStack(statusPath))
	select {
	case err := <-errCh:
		require.NoError(err)
	case <-time.After(5 * time.Second):
		require.Fail("timed out waiting for replacement dev-ephemeral run to stop")
	}
}

func TestReadRunningEphemeralStatusReturnsLiveStatus(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "dev-ephemeral.json")
	scriptPath := filepath.Join(dir, "blocking.sh")
	writeBlockingScript(t, scriptPath)
	backend, _ := startTestCommand(t, commandSpec{name: scriptPath})
	frontend, _ := startTestCommand(t, commandSpec{name: scriptPath})
	launcherStartedAt, err := processStartTime(os.Getpid())
	require.NoError(err)
	backendStartedAt, err := processStartTime(backend.Process.Pid)
	require.NoError(err)
	frontendStartedAt, err := processStartTime(frontend.Process.Pid)
	require.NoError(err)
	err = writeStatusFile(statusPath, ephemeralStatus{
		PID:               os.Getpid(),
		PIDStartedAt:      launcherStartedAt,
		BackendPID:        backend.Process.Pid,
		BackendStartedAt:  backendStartedAt,
		FrontendPID:       frontend.Process.Pid,
		FrontendStartedAt: frontendStartedAt,
		BackendURL:        "http://127.0.0.1:39411",
		FrontendURL:       "http://127.0.0.1:39412",
	})
	require.NoError(err)

	status, running, err := readRunningEphemeralStatus(statusPath)
	require.NoError(err)

	assert := assert.New(t)
	assert.True(running)
	assert.Equal(os.Getpid(), status.PID)
	assert.Equal("http://127.0.0.1:39411", status.BackendURL)
}

func TestReadRunningEphemeralStatusRemovesStaleStatus(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "dev-ephemeral.json")
	err := writeStatusFile(statusPath, ephemeralStatus{
		PID:         0,
		BackendPID:  0,
		FrontendPID: 0,
	})
	require.NoError(err)

	_, running, err := readRunningEphemeralStatus(statusPath)
	require.NoError(err)

	assert := assert.New(t)
	assert.False(running)
	_, err = os.Stat(statusPath)
	assert.ErrorIs(err, os.ErrNotExist)
}

func TestReadRunningEphemeralStatusStopsPartialStackAndRemovesStatus(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "dev-ephemeral.json")
	scriptPath := filepath.Join(dir, "blocking.sh")
	writeBlockingScript(t, scriptPath)
	cmd, waitCh := startTestCommand(t, commandSpec{name: scriptPath})
	startedAt, err := processStartTime(cmd.Process.Pid)
	require.NoError(err)

	err = writeStatusFile(statusPath, ephemeralStatus{
		BackendPID:       cmd.Process.Pid,
		BackendStartedAt: startedAt,
		BackendURL:       "http://127.0.0.1:39411",
		FrontendURL:      "http://127.0.0.1:39412",
	})
	require.NoError(err)

	_, running, err := readRunningEphemeralStatus(statusPath)
	require.NoError(err)

	assert.False(running)
	waitForCommandExit(t, cmd, waitCh)
	_, err = os.Stat(statusPath)
	assert.ErrorIs(err, os.ErrNotExist)
}

func TestStopEphemeralStackTreatsMissingStatusAsStopped(t *testing.T) {
	err := stopEphemeralStack(filepath.Join(t.TempDir(), "dev-ephemeral.json"))

	require.NoError(t, err)
}

func TestStopEphemeralStackWaitsForProcessesBeforeRemovingStatus(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "dev-ephemeral.json")
	scriptPath := filepath.Join(dir, "ignore-int.sh")
	writeInterruptIgnoringScript(t, scriptPath)
	cmd, waitCh := startTestCommand(t, commandSpec{name: scriptPath})
	startedAt, err := processStartTime(cmd.Process.Pid)
	require.NoError(err)

	err = writeStatusFile(statusPath, ephemeralStatus{
		BackendPID:       cmd.Process.Pid,
		BackendStartedAt: startedAt,
	})
	require.NoError(err)

	err = stopEphemeralStack(statusPath)
	require.NoError(err)

	waitForCommandExit(t, cmd, waitCh)
	_, err = os.Stat(statusPath)
	assert.ErrorIs(err, os.ErrNotExist)
}

func TestStopEphemeralStackDoesNotSignalMismatchedProcessIdentity(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	dir := t.TempDir()
	statusPath := filepath.Join(dir, "dev-ephemeral.json")
	scriptPath := filepath.Join(dir, "blocking.sh")
	writeBlockingScript(t, scriptPath)
	cmd, waitCh := startTestCommand(t, commandSpec{name: scriptPath})

	content := fmt.Appendf(nil,
		`{"backend_pid":%d,"backend_started_at":"definitely-not-%s"}`+"\n",
		cmd.Process.Pid,
		filepath.Base(scriptPath),
	)
	require.NoError(os.WriteFile(statusPath, content, 0o644))

	err := stopEphemeralStack(statusPath)
	require.NoError(err)

	running, err := processRunning(cmd.Process.Pid)
	require.NoError(err)
	assert.True(running)
	_, err = os.Stat(statusPath)
	require.ErrorIs(err, os.ErrNotExist)

	stopProcess(cmd.Process)
	waitForCommandExit(t, cmd, waitCh)
}

func TestWaitForCommandsEscalatesIgnoredInterrupt(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	backendScript := filepath.Join(dir, "backend.sh")
	frontendScript := filepath.Join(dir, "frontend.sh")
	writeInterruptIgnoringScript(t, backendScript)
	writeBlockingScript(t, frontendScript)
	backend, err := startCommand(t.Context(), commandSpec{name: backendScript})
	require.NoError(err)
	frontend, err := startCommand(t.Context(), commandSpec{name: frontendScript})
	require.NoError(err)
	t.Cleanup(func() {
		stopProcess(backend.Process)
		stopProcess(frontend.Process)
	})

	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	err = waitForCommands(cancelCtx, backend, frontend)
	require.NoError(err)

	backendRunning, err := processRunning(backend.Process.Pid)
	require.NoError(err)
	frontendRunning, err := processRunning(frontend.Process.Pid)
	require.NoError(err)
	assert.False(t, backendRunning)
	assert.False(t, frontendRunning)
}

// Ending the launch context must interrupt a child so it can shut down. A kill
// skips that shutdown and reaches waitForCommands as a launch failure.
func TestStartCommandInterruptsChildWhenContextEnds(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	interrupted := filepath.Join(dir, "interrupted")
	scriptPath := filepath.Join(dir, "child.sh")
	require.NoError(os.WriteFile(scriptPath, []byte(`#!/usr/bin/env sh
trap ': > "$CHILD_INTERRUPTED"; exit 0' INT
: > "$CHILD_READY"
while :; do sleep 1; done
`), 0o700))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cmd, err := startCommand(ctx, commandSpec{
		name: scriptPath,
		env: append(os.Environ(),
			"CHILD_READY="+ready,
			"CHILD_INTERRUPTED="+interrupted,
		),
	})
	require.NoError(err)
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	require.Eventually(func() bool {
		_, err := os.Stat(ready)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)

	cancel()
	select {
	case <-waitCh:
	case <-time.After(5 * time.Second):
		stopProcess(cmd.Process)
		require.Fail("canceled child did not exit")
	}
	require.FileExists(interrupted)
}

func TestStopStartedCommandsEscalatesAndWaits(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "ignore-int.sh")
	writeInterruptIgnoringScript(t, scriptPath)
	cmd, err := startCommand(t.Context(), commandSpec{name: scriptPath})
	require.NoError(err)
	t.Cleanup(func() { stopProcess(cmd.Process) })

	errs := stopStartedCommands(cmd)
	require.Empty(errs)

	running, err := processRunning(cmd.Process.Pid)
	require.NoError(err)
	assert.False(t, running)
}

func TestRunWritesStatusAndReusesLiveDefaultStack(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "source.toml")
	sourceDataDir := filepath.Join(dir, "source-data")
	workDir := filepath.Join(dir, "run")

	source := config.Config{
		SyncInterval:        "5m",
		GitHubTokenEnv:      "KENN_FORGE_GITHUB_TOKEN",
		DefaultPlatformHost: "github.com",
		Host:                "127.0.0.1",
		Port:                8091,
		DataDir:             sourceDataDir,
		Activity:            config.Activity{ViewMode: "threaded", TimeRange: "7d"},
	}
	require.NoError(os.MkdirAll(sourceDataDir, 0o700))
	require.NoError(source.Save(sourcePath))
	writeSQLiteMarker(t, source.DBPath(), "workflow state")

	commandDir := filepath.Join(dir, "commands")
	writeBlockingScript(t, filepath.Join(commandDir, "scripts", "dev-stack-backend.sh"))
	writeBlockingScript(t, filepath.Join(commandDir, "scripts", "frontend-dev.sh"))

	stackScriptDir = commandDir
	t.Cleanup(func() { stackScriptDir = "" })

	ctx := t.Context()
	errCh := make(chan error, 1)
	go func() {
		errCh <- run(ctx, []string{
			"-config", sourcePath,
			"-work-dir", workDir,
			"-backend-port", "39501",
			"-frontend-port", "39502",
			"--",
			"--host", "127.0.0.1",
		})
	}()

	statusPath := filepath.Join(workDir, "dev-ephemeral.json")
	status := waitForStatusFile(t, statusPath, errCh)
	assert.NotZero(status.PID)
	assert.NotZero(status.BackendPID)
	assert.NotZero(status.FrontendPID)
	assert.Equal("http://127.0.0.1:39501", status.BackendURL)
	assert.Equal("http://127.0.0.1:39502", status.FrontendURL)
	assert.Equal("workflow state", readSQLiteMarker(t, filepath.Join(workDir, "data", "forge.db")))

	var reuseErr error
	require.Eventually(func() bool {
		reuseErr = run(t.Context(), []string{
			"-config", sourcePath,
			"-work-dir", workDir,
			"-backend-port", "39503",
			"-frontend-port", "39504",
		})
		return reuseErr == nil
	}, 2*time.Second, 10*time.Millisecond, "reuse run failed: %v", reuseErr)
	reused := readStatusFile(t, statusPath)
	assert.Equal(status.BackendPID, reused.BackendPID)
	assert.Equal(status.FrontendPID, reused.FrontendPID)

	status.PID = 0
	require.NoError(writeStatusFile(statusPath, status))
	require.NoError(stopEphemeralStack(statusPath))
	select {
	case err := <-errCh:
		require.NoError(err)
	case <-time.After(5 * time.Second):
		require.Fail("timed out waiting for dev-ephemeral run to stop")
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	require.NoError(t, err)
	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

func writeBlockingScript(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	content := []byte("#!/usr/bin/env sh\ntrap 'exit 0' INT TERM\nwhile :; do sleep 1; done\n")
	require.NoError(t, os.WriteFile(path, content, 0o700))
}

func writeInterruptIgnoringScript(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	content := []byte("#!/usr/bin/env sh\ntrap '' INT\ntrap 'exit 0' TERM\nwhile :; do sleep 1; done\n")
	require.NoError(t, os.WriteFile(path, content, 0o700))
}

func startTestCommand(t *testing.T, spec commandSpec) (*exec.Cmd, <-chan error) {
	t.Helper()
	cmd, err := startCommand(t.Context(), spec)
	require.NoError(t, err)
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()
	t.Cleanup(func() {
		running, err := processRunning(cmd.Process.Pid)
		if err == nil && !running {
			return
		}
		stopProcess(cmd.Process)
		select {
		case <-waitCh:
		case <-time.After(5 * time.Second):
			require.Fail(t, "timed out waiting for test command cleanup")
		}
	})
	return cmd, waitCh
}

func waitForCommandExit(t *testing.T, cmd *exec.Cmd, waitCh <-chan error) {
	t.Helper()
	select {
	case err := <-waitCh:
		require.NoError(t, commandWaitError("test command", err))
	case <-time.After(5 * time.Second):
		stopProcess(cmd.Process)
		require.Fail(t, "timed out waiting for command to exit")
	}
}

func waitForStatusFile(t *testing.T, path string, errCh <-chan error) ephemeralStatus {
	t.Helper()
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if status, ok := tryReadStatusFile(t, path); ok {
			return status
		}
		select {
		case err := <-errCh:
			require.Failf(t, "dev stack exited before publishing status", "error: %v", err)
			return ephemeralStatus{}
		case <-deadline:
			require.Failf(t, "timed out waiting for status file", "path: %s", path)
			return ephemeralStatus{}
		case <-ticker.C:
		}
	}
}

func readStatusFile(t *testing.T, path string) ephemeralStatus {
	t.Helper()
	status, ok := tryReadStatusFile(t, path)
	require.True(t, ok, "status file should be readable: %s", path)
	return status
}

func tryReadStatusFile(t *testing.T, path string) (ephemeralStatus, bool) {
	t.Helper()
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ephemeralStatus{}, false
	}
	require.NoError(t, err)
	var status ephemeralStatus
	if err := json.Unmarshal(content, &status); err != nil {
		return ephemeralStatus{}, false
	}
	return status, true
}

func writeSQLiteMarker(t *testing.T, path, value string) {
	t.Helper()
	require := require.New(t)
	db, err := sql.Open("sqlite", path)
	require.NoError(err)
	defer db.Close()
	_, err = db.ExecContext(t.Context(), "CREATE TABLE marker (value TEXT NOT NULL)")
	require.NoError(err)
	_, err = db.ExecContext(t.Context(), "INSERT INTO marker (value) VALUES (?)", value)
	require.NoError(err)
}

func readSQLiteMarker(t *testing.T, path string) string {
	t.Helper()
	require := require.New(t)
	db, err := sql.Open("sqlite", path)
	require.NoError(err)
	defer db.Close()
	var value string
	require.NoError(db.QueryRowContext(t.Context(), "SELECT value FROM marker").Scan(&value))
	return value
}
