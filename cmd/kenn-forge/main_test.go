package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cenkalti/backoff/v7"
	gh "github.com/google/go-github/v93/github"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/cli/serve"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/daemonruntime"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/ptyowner"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/server/hostapi"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitsafe"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/testtmux"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
)

// testRuntimeDirEnv names TestMain's runtime directory to helper processes.
const testRuntimeDirEnv = "KENN_FORGE_TEST_RUNTIME_DIR"

func TestMain(m *testing.M) {
	if applyProgramSettings() {
		main()
		os.Exit(0)
	}
	if code, ok := testtmux.CommandWrapperExitCode(); ok {
		os.Exit(code)
	}
	// Workspace Git settings name the server's executable, which in these tests
	// is this binary: answer Git as the real command would.
	if len(os.Args) > 1 && os.Args[1] == "git-credential" {
		cmd := newGitCredentialCommand(os.Stdin, os.Stdout)
		cmd.SetArgs(os.Args[2:])
		if err := cmd.Execute(); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if err := gitsafe.PinGoDirectories(); err != nil {
		panic(err)
	}
	// A helper rerun of this binary can end with os.Exit and skip the removal
	// below, so it nests its directory in its parent's.
	runtimeDir, err := os.MkdirTemp(os.Getenv(testRuntimeDirEnv), "kenn-forge-test-home-")
	if err != nil {
		panic(err)
	}
	for _, name := range []string{"HOME", "USERPROFILE", "KENN_FORGE_HOME", testRuntimeDirEnv} {
		if err := os.Setenv(name, runtimeDir); err != nil {
			panic(err)
		}
	}
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		for _, name := range []string{roborevHookSuppressEnv, claudeEntrypointEnv} {
			if err := os.Unsetenv(name); err != nil {
				panic(err)
			}
		}
	}
	forgeProgramsDir = filepath.Join(runtimeDir, "programs")
	if err := os.Mkdir(forgeProgramsDir, 0o700); err != nil {
		panic(err)
	}
	code := gitsafe.RunIsolatedMain(m)
	// Windows can briefly keep daemon executables locked after process exit,
	// failing with either an access denied or a sharing violation.
	_, err = backoff.Retry(context.Background(), func() (struct{}, error) {
		err := os.RemoveAll(runtimeDir)
		if err != nil && runtime.GOOS != "windows" {
			return struct{}{}, backoff.Permanent(err)
		}
		return struct{}{}, err
	}, backoff.WithBackOff(backoff.NewConstantBackOff(10*time.Millisecond)), backoff.WithMaxElapsedTime(2*time.Second))
	if err != nil {
		panic(err)
	}
	os.Exit(code)
}

func TestConfigureLoggingRedactsTokens(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	orig := slog.Default()
	t.Cleanup(func() { slog.SetDefault(orig) })
	var buf bytes.Buffer

	closeLog, err := configureLogging(&buf)
	require.NoError(err)
	t.Cleanup(func() { require.NoError(closeLog()) })

	slog.Error(
		"request failed with ghp_message_secret",
		"err", errors.New("https://x-access-token:ghp_error_secret@github.com/acme/widgets.git failed"),
		"token", "plain-provider-secret",
	)

	out := buf.String()
	require.NotEmpty(out)
	for _, secret := range []string{
		"ghp_message_secret",
		"ghp_error_secret",
		"plain-provider-secret",
		"x-access-token",
	} {
		assert.NotContains(out, secret)
	}
	assert.Contains(out, "[REDACTED]")
}

func TestConfigureLoggingRedactsTokensInConfiguredLogFile(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	orig := slog.Default()
	t.Cleanup(func() { slog.SetDefault(orig) })
	var stderr bytes.Buffer
	logFile := filepath.Join(t.TempDir(), "forge.log")
	t.Setenv("KENN_FORGE_LOG_FILE", logFile)

	closeLog, err := configureLogging(&stderr)
	require.NoError(err)

	slog.Error(
		"request failed with glpat-message-secret",
		"err", errors.New("https://oauth2:glpat_url_secret@gitlab.example.com/acme/widgets.git failed"),
		"authorization", "Bearer plain-provider-secret",
	)
	require.NoError(closeLog())

	fileOut, err := os.ReadFile(logFile)
	require.NoError(err)
	for _, out := range []string{stderr.String(), string(fileOut)} {
		require.NotEmpty(out)
		for _, secret := range []string{
			"glpat-message-secret",
			"glpat_url_secret",
			"plain-provider-secret",
			"oauth2",
		} {
			assert.NotContains(out, secret)
		}
		assert.Contains(out, "[REDACTED]")
	}
}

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

func TestRunMainShutdownStopsSignalsBeforeLongCleanup(t *testing.T) {
	var order []string
	record := func(name string) {
		order = append(order, name)
	}

	errs := runMainShutdown(t.Context(), mainShutdownCallbacks{
		StopSignals: func() {
			record("signals")
		},
		StopBackgroundLoops: func(context.Context) error {
			record("background")
			return nil
		},
		ShutdownMCPHTTP: func(context.Context) error {
			record("mcp-http")
			return nil
		},
		ShutdownPrimaryHTTP: func(context.Context) error {
			record("primary-http")
			return nil
		},
		StopSyncer: func() {
			record("syncer")
		},
		ShutdownProfiler: func(context.Context) error {
			record("profiler")
			return nil
		},
		CloseTelemetry: func() error {
			record("telemetry")
			return nil
		},
		CloseMCP: func() error {
			record("mcp")
			return nil
		},
		CloseDatabase: func() error {
			record("database")
			return nil
		},
	})

	assert.Empty(t, errs)
	assert.Equal(t, []string{
		"signals",
		"background",
		"mcp-http",
		"primary-http",
		"syncer",
		"profiler",
		"telemetry",
		"mcp",
		"database",
	}, order)
}

func TestRunMainShutdownBoundsMCPStoreCleanup(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	release := make(chan struct{})
	databaseClosed := make(chan struct{})
	done := make(chan []mainShutdownError, 1)
	go func() {
		done <- runMainShutdown(ctx, mainShutdownCallbacks{
			CloseMCP: func() error {
				<-release
				return nil
			},
			CloseDatabase: func() error {
				close(databaseClosed)
				return nil
			},
		})
	}()

	select {
	case errs := <-done:
		// The canceled parent context may also record a canceled database
		// bound even though the database callback ran; only the MCP entry is
		// required.
		require.NotEmpty(errs)
		assert.Equal("close MCP temp store", errs[0].message)
		require.ErrorIs(errs[0].err, context.Canceled)
		for _, shutdownErr := range errs[1:] {
			assert.Equal("close database", shutdownErr.message)
			require.ErrorIs(shutdownErr.err, context.Canceled)
		}
	case <-time.After(5 * time.Second):
		close(release)
		<-done
		require.Fail("MCP temp-store cleanup ignored the shutdown context")
	}

	// Later cleanup must still run after the MCP cleanup budget expires:
	// the database closes while the abandoned MCP cleanup stays blocked.
	select {
	case <-databaseClosed:
	case <-time.After(5 * time.Second):
		require.Fail("database cleanup did not run after MCP cleanup timed out")
	}
	close(release)
}

func TestRunBoundedShutdownHonorsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseCallback := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(releaseCallback)

		err := runBoundedShutdown(t.Context(), 20*time.Millisecond, func() error {
			<-release
			return nil
		})

		require.ErrorIs(t, err, context.DeadlineExceeded)
		releaseCallback()
		synctest.Wait()
	})
}

func TestMCPStartupHandlerStaysUnavailableUntilFullServerSwap(t *testing.T) {
	switcher := hostapi.NewSwitchHandler(newMCPStartupHandler())
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:8092/mcp", nil)
	startup := httptest.NewRecorder()

	switcher.ServeHTTP(startup, request)

	assert.Equal(t, http.StatusServiceUnavailable, startup.Code)
	switcher.Swap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	ready := httptest.NewRecorder()
	switcher.ServeHTTP(ready, request)
	assert.Equal(t, http.StatusNoContent, ready.Code)
}

func TestBindDaemonListenersOwnsOptionalMCPPortAndClosesPrimaryOnFailure(t *testing.T) {
	tests := []struct {
		name        string
		mcp         config.MCP
		sharedPort  bool
		separateMCP bool
		occupiedMCP bool
	}{
		{name: "disabled", mcp: config.MCP{Enabled: new(false)}},
		{name: "default port", mcp: config.MCP{Enabled: new(true)}},
		{name: "explicit port", mcp: config.MCP{Enabled: new(true)}, separateMCP: true},
		{name: "occupied port", mcp: config.MCP{Enabled: new(true)}, separateMCP: true, occupiedMCP: true},
		{name: "backend port", mcp: config.MCP{Enabled: new(true)}, sharedPort: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			listenConfig := &net.ListenConfig{}
			primary, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
			require.NoError(err)
			t.Cleanup(func() { _ = primary.Close() })
			mcp, err := listenConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
			require.NoError(err)
			t.Cleanup(func() { _ = mcp.Close() })

			cfg := &config.Config{Host: "127.0.0.1", Port: primary.Addr().(*net.TCPAddr).Port, MCP: tt.mcp}
			if tt.sharedPort {
				cfg.MCP.Port = cfg.Port
			} else if tt.separateMCP {
				cfg.MCP.Port = mcp.Addr().(*net.TCPAddr).Port
			}

			// Hand the already bound sockets to the code under test, so another
			// process cannot claim either port between allocation and use.
			calls := 0
			listen := func(ctx context.Context, network, address string) (net.Listener, error) {
				calls++
				require.Equal("tcp", network)
				if calls == 1 {
					require.Equal(primary.Addr().String(), address)
					return primary, nil
				}
				require.Equal(2, calls)
				require.Equal(mcp.Addr().String(), address)
				if tt.occupiedMCP {
					return listenConfig.Listen(ctx, network, address)
				}
				return mcp, nil
			}

			if tt.occupiedMCP {
				require.NoError(primary.(*net.TCPListener).SetDeadline(time.Now()))
			}
			primaryListener, mcpListener, err := bindDaemonListenersWith(cfg, listen)
			if tt.occupiedMCP {
				require.ErrorContains(err, "MCP")
				_, acceptErr := primary.Accept()
				require.ErrorIs(acceptErr, net.ErrClosed, "primary listener must close after MCP bind failure")
				assert.Equal(2, calls)
				return
			}
			require.NoError(err)
			assert.Same(primary, primaryListener)
			if tt.separateMCP {
				assert.Same(mcp, mcpListener)
				assert.Equal(2, calls)
			} else {
				assert.Nil(mcpListener)
				assert.Equal(1, calls)
			}
		})
	}
}

func TestRunClosesPrimaryListenerWhenProfilerStartFails(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	require.NoError(os.MkdirAll(dataDir, 0o700))
	cfgPath := filepath.Join(root, "config.toml")
	appPort := reserveFreePort(t)
	installFailingGitHubCLI(t)
	writeMinimalConfig(t, cfgPath, dataDir, appPort)

	err := run(serve.Options{
		ConfigPath:   cfgPath,
		ProfilerAddr: "0.0.0.0:0",
	})
	require.Error(err)
	assert.Contains(err.Error(), "profiler address")

	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(appPort))
	assert.Eventually(func() bool {
		ln, listenErr := (&net.ListenConfig{}).Listen(t.Context(), "tcp", addr)
		if listenErr != nil {
			return false
		}
		return ln.Close() == nil
	}, 2*time.Second, 25*time.Millisecond)
}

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

var _ platform.RepositoryReader = slowRepositoryReader{}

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
		for i := range 2 * startupRepositoryReads {
			name := fmt.Sprintf("repo-%02d", i)
			cfg.Repos = append(cfg.Repos, config.Repo{Owner: "acme", Name: name})
			want = append(want, name)
		}
		registry := mustProviderRegistry(t, nil, slowRepositoryReader{
			mainTestRepositoryReader{kind: platform.KindGitHub, host: "github.com"},
			func() { time.Sleep(time.Second) },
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
	repos := resolveProviderRepos(t.Context(), cfg, registry, nil, nil, &pauseUntil)
	assert.Empty(t, repos)
	assert.Equal(t, until, pauseUntil)
}

func TestConfigureCloneTransportPolicyUsesExactProviderIdentity(t *testing.T) {
	clones := gitclone.New(t.TempDir(), nil)
	configureCloneTransportPolicy(clones, &config.Config{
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
			providerHostKey(string(platform.KindForgejo), "codeberg.org"): mainTestTokenSource(
				t, string(platform.KindForgejo), "codeberg.org", "FORGEJO_TEST_TOKEN", "codeberg-token",
			),
			providerHostKey(string(platform.KindGitea), "gitea.example.com"): mainTestTokenSource(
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

	forgejoReader, err := startup.registry.RepositoryReader(platform.KindForgejo, "codeberg.org")
	require.NoError(err)
	giteaReader, err := startup.registry.RepositoryReader(platform.KindGitea, "gitea.example.com")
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
			providerHostKey(string(platform.KindForgejo), "forge.example.com"): mainTestTokenSource(
				t, string(platform.KindForgejo), "forge.example.com", "FORGEJO_TEST_TOKEN", "forgejo-token",
			),
			providerHostKey(string(platform.KindGitea), "gitea.example.com"): mainTestTokenSource(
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
	_, err = startup.registry.Provider(platform.KindGitea, "gitea.example.com")
	require.NoError(err)
}

func TestBuildProviderControlPlaneForServeReturnsFactoryErrorWhenSyncDisabled(t *testing.T) {
	require := require.New(t)

	set := tokenauth.NewSourceSet(tokenauth.Options{})
	_, _, err := buildProviderControlPlaneForServe(
		t.Context(), dbtest.Open(t), &config.Config{}, set,
		map[string]tokenauth.Source{
			providerHostKey(string(platform.KindForgejo), "forge.example.com"): mainTestTokenSource(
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
			providerHostKey("codeberg", "codeberg.org"): codebergSource,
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

	reader, err := startup.registry.RepositoryReader(platform.Kind("codeberg"), "codeberg.org")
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
	providerSources, err := collectProviderTokenSources(t.Context(), cfg, set)
	require.NoError(err)
	require.Len(providerSources, 2)

	factories := map[string]providerFactory{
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
	forgejoKey := providerHostKey(string(platform.KindForgejo), "code.example.com")
	giteaKey := providerHostKey(string(platform.KindGitea), "code.example.com")
	assert.NotSame(providerSources[forgejoKey], cloneSource)
	assert.NotSame(providerSources[giteaKey], cloneSource)
	token, err := cloneSource.Token(t.Context())
	require.NoError(err)
	assert.Equal("shared-token", token)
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

func TestRunCLIConfigReadPort(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	require.NoError(os.WriteFile(cfgPath, []byte("port = 9123\n"), 0o644))

	var stdout bytes.Buffer
	err := runCLI([]string{"config", "read", "-config", cfgPath, "port"}, &stdout)
	require.NoError(err)
	assert.Equal("9123\n", stdout.String())
}

func TestRootHelpListsEveryPublicCommandWithoutStartingServer(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var stdout bytes.Buffer
	started := false
	cmd := newRootCommand(cliOptions{
		Stdin:  strings.NewReader(""),
		Stdout: &stdout,
		Stderr: io.Discard,
		RunServer: func(serve.Options) error {
			started = true
			return nil
		},
	})
	cmd.SetArgs([]string{"--help"})

	require.NoError(cmd.Execute())

	for _, name := range []string{
		"activity", "agent-hook", "api", "archive", "config", "docs",
		"daemon", "github-app", "healthcheck", "issues", "mcp", "pulls", "quickstart", "rate-limits",
		"repos", "serve", "stacks", "sync", "version", "workspaces",
	} {
		assert.Contains(stdout.String(), name)
	}
	assert.NotContains(stdout.String(), "pty-owner")
	assert.NotContains(stdout.String(), "repo-summaries")
	assert.NotContains(stdout.String(), "completion")
	assert.False(started)
}

func TestRootUnknownCommandDoesNotStartServer(t *testing.T) {
	require := require.New(t)
	started := false
	cmd := newRootCommand(cliOptions{
		Stdin:  strings.NewReader(""),
		Stdout: io.Discard,
		Stderr: io.Discard,
		RunServer: func(serve.Options) error {
			started = true
			return nil
		},
	})
	cmd.SetArgs([]string{"not-a-command"})

	err := cmd.Execute()

	require.Error(err)
	require.False(started)
}

func TestRootRefusesWordsNoCommandTakes(t *testing.T) {
	newCommand := func() *cobra.Command {
		return newRootCommand(cliOptions{
			Stdin:     strings.NewReader(""),
			Stdout:    io.Discard,
			Stderr:    io.Discard,
			RunServer: func(serve.Options) error { return errors.New("serve should not start") },
		})
	}
	for _, args := range [][]string{
		{"agent", "stup"},
		{"agent-hook", "instal"},
		{"archive", "stauts"},
		{"config", "raed", "host"},
		{"devbox", "brokr"},
		{"docs", "list-folder"},
		{"embeddings", "lcoal"},
		{"github-app", "creat"},
		{"quickstart", "pulls"},
		{"repos", "sumaries"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			cmd := newCommand()
			cmd.SetArgs(args)

			require.ErrorContains(t, cmd.Execute(), fmt.Sprintf("unknown command %q", args[1]))
		})
	}
	for _, group := range []string{"archive", "config", "docs", "github-app"} {
		t.Run(group+" rejects control flags", func(t *testing.T) {
			cmd := newCommand()
			cmd.SetArgs([]string{group, "--server", "http://127.0.0.1:1"})

			require.ErrorContains(t, cmd.Execute(), "--server can only be used with API control commands")
		})
	}
	t.Run("gh keeps its arguments", func(t *testing.T) {
		gh, args, err := newCommand().Find([]string{"gh", "pr", "view", "1"})

		require.NoError(t, err)
		require.NoError(t, gh.ValidateArgs(args))
	})
}

func TestRootNestedHelpExposesCommandFlags(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{name: "version", args: []string{"version", "--help"}, want: []string{"--json"}},
		{name: "config read", args: []string{"config", "read", "--help"}, want: []string{"--config"}},
		{name: "docs add", args: []string{"docs", "add-folder", "--help"}, want: []string{"--config", "--id", "--name", "--daemon"}},
		{name: "archive report", args: []string{"archive", "report", "--help"}, want: []string{"--days", "--start", "--end", "--format", "--repo"}},
		{name: "agent hook run", args: []string{"agent-hook", "run", "--help"}, want: []string{"--agent", "--config", "--source"}},
		{name: "daemon start", args: []string{"daemon", "start", "--help"}, want: []string{"--config", "background", "kenn-forge serve"}},
		{name: "daemon status", args: []string{"daemon", "status", "--help"}, want: []string{"--config", "--json"}},
		{name: "daemon stop", args: []string{"daemon", "stop", "--help"}, want: []string{"--config"}},
		{name: "daemon restart", args: []string{"daemon", "restart", "--help"}, want: []string{"--config"}},
		{name: "quickstart", args: []string{"quickstart", "--help"}, want: []string{"API request examples", "kenn-forge mcp quickstart"}},
		{name: "mcp quickstart", args: []string{"mcp", "quickstart", "--help"}, want: []string{"--config", "--json", "--timeout", "MCP connectivity", "kenn-forge quickstart"}},
		{name: "serve", args: []string{"serve", "--help"}, want: []string{"--config", "--pprof-addr", "foreground", "kenn-forge daemon start"}},
		{name: "repos", args: []string{"repos", "--help"}, want: []string{"summaries"}},
		{name: "api", args: []string{"api", "--help"}, want: []string{"list", "--config", "-d", "-i", "--timeout"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			var stdout bytes.Buffer
			cmd := newRootCommand(cliOptions{
				Stdin:     strings.NewReader(""),
				Stdout:    &stdout,
				Stderr:    io.Discard,
				RunServer: func(serve.Options) error { return errors.New("serve should not start") },
			})
			cmd.SetArgs(tt.args)

			require.NoError(cmd.Execute())
			for _, value := range tt.want {
				assert.Contains(stdout.String(), value)
			}
		})
	}
}

func TestRootAPIUsesControlModeForExplicitServer(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var receivedMethod, receivedPath string
	var receivedBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedMethod = r.Method
		receivedPath = r.URL.Path
		var err error
		receivedBody, err = io.ReadAll(r.Body)
		assert.NoError(err)
		w.Header().Set("Content-Type", "application/json")
		_, err = io.WriteString(w, `{"ok":true}`)
		assert.NoError(err)
	}))
	t.Cleanup(server.Close)
	var stdout bytes.Buffer
	cmd := newRootCommand(cliOptions{
		Stdin:  strings.NewReader(""),
		Stdout: &stdout,
		Stderr: io.Discard,
		RunServer: func(serve.Options) error {
			return errors.New("serve should not start")
		},
	})
	cmd.SetArgs([]string{
		"--server", server.URL,
		"--output", "yaml",
		"api", "POST", "/widgets", "name: sample",
	})

	require.NoError(cmd.Execute())

	assert.Equal(http.MethodPost, receivedMethod)
	assert.Equal("/api/v1/widgets", receivedPath)
	assert.JSONEq(`{"name":"sample"}`, string(receivedBody))
	assert.Contains(stdout.String(), "ok: true")
}

func TestRootAPIRejectsRelayFlagsInControlMode(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(server.Close)
	tests := []struct {
		name     string
		args     []string
		wantFlag string
	}{
		{
			name:     "data",
			args:     []string{"--server", server.URL, "api", "-d", `{"x":1}`, "POST", "/widgets"},
			wantFlag: "--data",
		},
		{
			name:     "include",
			args:     []string{"--server", server.URL, "api", "-i", "POST", "/widgets"},
			wantFlag: "--include",
		},
		{
			name:     "config",
			args:     []string{"--server", server.URL, "api", "--config", filepath.Join(t.TempDir(), "config.toml"), "POST", "/widgets"},
			wantFlag: "--config",
		},
		{
			name:     "local timeout",
			args:     []string{"--server", server.URL, "api", "--timeout", "1s", "POST", "/widgets", "name: sample"},
			wantFlag: "--timeout",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			requests = 0
			cmd := newRootCommand(cliOptions{
				Stdin:     strings.NewReader(""),
				Stdout:    io.Discard,
				Stderr:    io.Discard,
				RunServer: func(serve.Options) error { return errors.New("serve should not start") },
			})
			cmd.SetArgs(tt.args)

			err := cmd.Execute()

			require.Error(err)
			assert.Contains(err.Error(), tt.wantFlag)
			assert.Zero(requests)
		})
	}
}

func TestRootRejectsControlFlagsForNonControlCommands(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		wantFlag string
	}{
		{name: "bare server", args: []string{"--server", "http://forge.test"}, wantFlag: "--server"},
		{name: "version output", args: []string{"--output", "yaml", "version"}, wantFlag: "--output"},
		{name: "version timeout", args: []string{"--timeout", "1s", "version"}, wantFlag: "--timeout"},
		{name: "github-app output", args: []string{"github-app", "list", "--output", "yaml"}, wantFlag: "--output"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			started := false
			cmd := newRootCommand(cliOptions{
				Stdin:  strings.NewReader(""),
				Stdout: io.Discard,
				Stderr: io.Discard,
				RunServer: func(serve.Options) error {
					started = true
					return nil
				},
			})
			cmd.SetArgs(tt.args)

			err := cmd.Execute()

			require.Error(err)
			assert.Contains(err.Error(), tt.wantFlag)
			assert.False(started)
		})
	}
}

func TestRunCLIVersionPreservesHumanOutput(t *testing.T) {
	originalVersion, originalCommit, originalBuildDate := version, commit, buildDate
	version, commit, buildDate = "1.2.3", "abc1234", "2026-07-12T12:00:00Z"
	t.Cleanup(func() {
		version, commit, buildDate = originalVersion, originalCommit, originalBuildDate
	})

	var stdout bytes.Buffer
	err := runCLI([]string{"version"}, &stdout)

	require.NoError(t, err)
	assert.Equal(t, "kenn-forge 1.2.3 (abc1234) built 2026-07-12T12:00:00Z\n", stdout.String())
}

func TestRunCLIVersionJSONReturnsStableBuildMetadata(t *testing.T) {
	originalVersion, originalCommit, originalBuildDate := version, commit, buildDate
	version, commit, buildDate = "1.2.3", "abc1234", "2026-07-12T12:00:00Z"
	t.Cleanup(func() {
		version, commit, buildDate = originalVersion, originalCommit, originalBuildDate
	})

	var stdout bytes.Buffer
	err := runCLI([]string{"version", "--json"}, &stdout)

	require.NoError(t, err)
	assert.JSONEq(t, `{
		"name": "kenn-forge",
		"version": "1.2.3",
		"commit": "abc1234",
		"buildDate": "2026-07-12T12:00:00Z"
	}`, stdout.String())
	assert.True(t, strings.HasSuffix(stdout.String(), "\n"))
}

func TestRunCLIConfigReadPortCreatesDefaultConfig(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")

	var stdout bytes.Buffer
	err := runCLI([]string{"config", "read", "-config", cfgPath, "port"}, &stdout)
	require.NoError(err)
	assert.Equal("8091\n", stdout.String())

	content, err := os.ReadFile(cfgPath)
	require.NoError(err)
	assert.Contains(string(content), "port = 8091")
}

func TestRunCLIBareInvocationShowsHelpWithoutStartingServer(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	original := runServer
	t.Cleanup(func() { runServer = original })
	runServer = func(serve.Options) error {
		return errors.New("serve should not start")
	}

	var stdout bytes.Buffer
	err := runCLI(nil, &stdout)

	require.NoError(err)
	assert.Contains(stdout.String(), "Usage:")
	assert.Contains(stdout.String(), "daemon")
	assert.Contains(stdout.String(), "serve")
}

func TestRunCLIServeSubcommandUsesServerRunner(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	original := runServer
	t.Cleanup(func() { runServer = original })
	var got serve.Options
	runServer = func(opts serve.Options) error {
		got = opts
		return nil
	}

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	var stdout bytes.Buffer
	err := runCLI([]string{"serve", "-config", cfgPath}, &stdout)

	require.NoError(err)
	assert.Equal(cfgPath, got.ConfigPath)
	assert.Empty(got.ProfilerAddr)
	assert.Empty(stdout.String())
}

func TestRunCLIServePassesProfilerAddress(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	original := runServer
	t.Cleanup(func() { runServer = original })
	t.Setenv("KENN_FORGE_PPROF_ADDR", "127.0.0.1:6060")
	var got serve.Options
	runServer = func(opts serve.Options) error {
		got = opts
		return nil
	}

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	var stdout bytes.Buffer
	err := runCLI([]string{
		"serve",
		"-config", cfgPath,
		"-pprof-addr", "127.0.0.1:7070",
	}, &stdout)

	require.NoError(err)
	assert.Equal(cfgPath, got.ConfigPath)
	assert.Equal("127.0.0.1:7070", got.ProfilerAddr)
	assert.Empty(stdout.String())
}

func TestRunCLIServeDefaultsProfilerAddressFromEnv(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	original := runServer
	t.Cleanup(func() { runServer = original })
	t.Setenv("KENN_FORGE_PPROF_ADDR", "127.0.0.1:6060")
	var got serve.Options
	runServer = func(opts serve.Options) error {
		got = opts
		return nil
	}

	var stdout bytes.Buffer
	err := runCLI([]string{"serve"}, &stdout)

	require.NoError(err)
	assert.Equal(config.DefaultConfigPath(), got.ConfigPath)
	assert.Equal("127.0.0.1:6060", got.ProfilerAddr)
	assert.Empty(stdout.String())
}

func TestRunCLIControlCommandsDoNotStartServer(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	original := runServer
	t.Cleanup(func() { runServer = original })
	runServer = func(serve.Options) error {
		return errors.New("serve should not start")
	}

	var stdout bytes.Buffer
	err := runCLI([]string{"--server", "http://forge.test", "quickstart"}, &stdout)

	require.NoError(err)
	assert.Contains(stdout.String(), `"api_base_url": "http://forge.test/api/v1"`)
	assert.Contains(stdout.String(), "kenn-forge api GET /pulls")
}

func TestRunCLIPtyOwnerRejectsMissingRequiredFlags(t *testing.T) {
	var stdout bytes.Buffer

	err := runCLI([]string{"pty-owner"}, &stdout)

	require.Error(t, err)
	require.Contains(t, err.Error(), "session")
}

// A configured credential reaches a detached owner's command: the owner keeps
// the names it is given after it strips credentials.
func TestRunCLIPtyOwnerKeepsConfiguredVariables(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "configured")
	t.Setenv("TERM", "xterm")
	root := t.TempDir()
	out := filepath.Join(t.TempDir(), "token")
	command, err := json.Marshal([]string{"sh", "-c", `printf '%s %s' "$GITHUB_TOKEN" "$TERM" > "$0"`, out})
	require.NoError(t, err)
	t.Cleanup(func() { _ = (&ptyowner.Client{Root: root}).Stop(context.WithoutCancel(t.Context()), "keep-env") })
	go func() {
		_ = runCLI([]string{
			"pty-owner",
			"-root", root,
			"-session", "keep-env",
			"-cwd", t.TempDir(),
			"-command-json", string(command),
			"-keep-env", "GITHUB_TOKEN,TERM",
		}, &bytes.Buffer{})
	}()
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(out)
		return err == nil && string(data) == "configured xterm"
	}, 10*time.Second, 20*time.Millisecond)
}

func TestRunCLIPtyOwnerParsesBeforeServerStartup(t *testing.T) {
	t.Setenv("KENN_FORGE_GITHUB_TOKEN", "")
	var stdout bytes.Buffer

	err := runCLI([]string{
		"pty-owner",
		"-root", t.TempDir(),
		"-session", "bad/session",
		"-cwd", t.TempDir(),
		"-command-json", `["sh","-c","exit 0"]`,
	}, &stdout)

	require.Error(t, err)
	require.Contains(t, err.Error(), "unsafe pty owner session")
}

func TestResolveStartupReposDoesNotContactProvider(t *testing.T) {
	require := require.New(t)
	database := dbtest.Open(t)
	identity := db.GitHubRepoIdentity("github.com", "acme", "widget")
	identity.Key = platform.RepositoryIDKey(1001)
	_, err := reposeed.Seed(t.Context(), database, identity)
	require.NoError(err)
	repos := resolveStartupRepos(t.Context(), &config.Config{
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
	repos := resolveStartupRepos(t.Context(), &config.Config{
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
			repos := resolveStartupRepos(t.Context(), cfg, database, nil)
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
)

func TestRestartShutdownResult(t *testing.T) {
	other := errors.New("other error")
	telemetryErr := errors.New("telemetry close failed")
	for _, tc := range []struct {
		name      string
		result    error
		callbacks mainShutdownCallbacks
		want      error
	}{
		{name: "primary timeout", result: errRestartRequested, callbacks: mainShutdownCallbacks{ShutdownPrimaryHTTP: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}, want: context.DeadlineExceeded},
		{name: "other result", result: other, callbacks: mainShutdownCallbacks{ShutdownPrimaryHTTP: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}, want: other},
		{name: "telemetry error", result: errRestartRequested, callbacks: mainShutdownCallbacks{CloseTelemetry: func() error { return telemetryErr }}, want: errRestartRequested},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				errs := runMainShutdown(t.Context(), tc.callbacks)
				assert.ErrorIs(t, restartShutdownResult(tc.result, errs), tc.want)
			})
		})
	}
}

func TestReportFatalPrintsVersionMismatchPlainly(t *testing.T) {
	assert := assert.New(t)
	orig := slog.Default()
	t.Cleanup(func() { slog.SetDefault(orig) })

	mismatch := fmt.Errorf(
		"daemon start: %w; run `kenn-forge daemon restart` to replace it",
		&daemonruntime.VersionMismatchError{},
	)
	var stderr, logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))

	assert.Equal(1, reportFatal(&stderr, mismatch))
	assert.Equal(mismatch.Error()+"\n", stderr.String())
	assert.Empty(logs.String())

	stderr.Reset()
	assert.Equal(1, reportFatal(&stderr, errors.New("boom")))
	assert.Empty(stderr.String())
	assert.Contains(logs.String(), "level=ERROR msg=fatal err=boom")
}

func TestReportFatalLogsVersionMismatchToConfiguredFile(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	orig := slog.Default()
	t.Cleanup(func() { slog.SetDefault(orig) })
	logFile := filepath.Join(t.TempDir(), "forge.log")
	t.Setenv("KENN_FORGE_LOG_FILE", logFile)
	t.Setenv("KENN_FORGE_LOG_LEVEL", "info")
	t.Setenv("KENN_FORGE_LOG_STDERR_LEVEL", "info")
	var stderr bytes.Buffer
	closeLog, err := configureLogging(&stderr)
	require.NoError(err)

	mismatch := fmt.Errorf("daemon start: %w", &daemonruntime.VersionMismatchError{Running: "ghp_example_secret", Expected: "new"})
	assert.Equal(1, reportFatal(&stderr, mismatch))
	assert.Equal(strings.ReplaceAll(mismatch.Error(), "ghp_example_secret", "[REDACTED]")+"\n", stderr.String())
	assert.NotContains(stderr.String(), "level=ERROR")
	require.NoError(closeLog())

	fileOut, err := os.ReadFile(logFile)
	require.NoError(err)
	assert.Contains(string(fileOut), "level=ERROR msg=fatal")
	for _, out := range []string{stderr.String(), string(fileOut)} {
		assert.Contains(out, "[REDACTED]")
		assert.NotContains(out, "ghp_example_secret")
	}
}
