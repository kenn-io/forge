package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/forge/internal/apiclient/generated"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"

	shellquote "github.com/kballard/go-shellquote"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federationauth"

	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/configreload"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/settingsapi"
	"go.kenn.io/forge/internal/server/spokeapi"
	"go.kenn.io/forge/internal/server/syncevents"
	"go.kenn.io/forge/internal/stacks"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/forge/platform"
)

func setupTestServerWithConfig(
	t *testing.T,
) (*Server, *db.DB, string, *ghclient.Syncer) {
	t.Helper()

	return setupTestServerWithConfigContent(t, serverfake.DefaultTestConfigContent, &serverfake.MockGH{})
}

// setupTestServerWithConfigContentNoSyncer builds a config-backed server that
// was never given a syncer, for settings paths that must work without one.
func setupTestServerWithConfigContentNoSyncer(
	t *testing.T,
	cfgContent string,
) (*Server, *db.DB, string) {
	t.Helper()

	dir := t.TempDir()
	database := dbtest.Open(t)
	cfgPath := filepath.Join(dir, "config.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgContent), 0o644))
	cfg, err := config.Load(cfgPath)
	require.NoError(t, err)
	srv := NewWithConfig(database, nil, nil, nil, cfg, cfgPath, ServerOptions{})
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	return srv, database, cfgPath
}

func setupTestServerWithConfigContent(
	t *testing.T,
	cfgContent string,
	mock *serverfake.MockGH,
) (*Server, *db.DB, string, *ghclient.Syncer) {
	t.Helper()
	return setupTestServerWithConfigContentAndOptions(
		t, cfgContent, mock, ServerOptions{HostCheckAllowLoopbackAnyPort: true},
	)
}

func setupTestServerWithConfigContentAndOptions(
	t *testing.T,
	cfgContent string,
	mock *serverfake.MockGH,
	options ServerOptions,
) (*Server, *db.DB, string, *ghclient.Syncer) {
	t.Helper()

	dir := t.TempDir()
	database := dbtest.Open(t)
	cfgPath := filepath.Join(dir, "config.toml")
	err := os.WriteFile(cfgPath, []byte(cfgContent), 0o644)
	require.NoError(t, err)

	cfg, err := config.Load(cfgPath)
	require.NoError(t, err)

	clients := map[string]ghclient.Client{"github.com": mock}
	resolved := ghclient.ResolveConfiguredRepos(
		t.Context(), clients, cfg.Repos,
	)
	syncer := ghclient.NewSyncer(
		clients, database, nil, resolved.Expanded,
		time.Minute, nil, nil,
	)
	t.Cleanup(syncer.Stop)
	srv := NewWithConfig(
		database, syncer, options.Clones, nil, cfg, cfgPath,
		options,
	)
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	return srv, database, cfgPath, syncer
}

func installSettingsTmuxRecorder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	record := filepath.Join(dir, "commands")
	tmuxPath := filepath.Join(dir, "tmux")
	body := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >> " + shellquote.Join(record) + "\n" +
		`case " $* " in *" list-sessions "*) printf 'sess-A:\n';; *" list-panes "*) printf 'pane-A\npane-B\n';; esac` + "\n"
	require.NoError(t, os.WriteFile(tmuxPath, []byte(body), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return record
}

func readSettingsTmuxMouseCommands(t *testing.T, record string) []string {
	t.Helper()
	content, err := os.ReadFile(record)
	require.NoError(t, err)
	commands := make([]string, 0, 2)
	for command := range strings.SplitSeq(strings.TrimSpace(string(content)), "\n") {
		if strings.Contains(command, " list-sessions -F #{session_name}:#{@forge_owner}") ||
			strings.Contains(command, " set-option -q -g mouse ") {
			commands = append(commands, command)
		}
	}
	return commands
}

func readSettingsTmuxGraphicsCommands(t *testing.T, record string) []string {
	t.Helper()
	content, err := os.ReadFile(record)
	require.NoError(t, err)
	commands := make([]string, 0, 3)
	for command := range strings.SplitSeq(strings.TrimSpace(string(content)), "\n") {
		if strings.Contains(command, "allow-passthrough") ||
			strings.Contains(command, " terminal-features[100]") {
			commands = append(commands, command)
		}
	}
	return commands
}

func TestHandleGetSettingsReportsRepositoryCurrentlyAtUnpinnedRoute(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, database, _, _ := setupTestServerWithConfigContent(t, `
[[repos]]
owner = "acme"
name = "widget"
`, &serverfake.MockGH{})
	_, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1001),
		Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	_, err = database.ObserveRepository(t.Context(), db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Key: platform.RepositoryIDKey(1002),
		Owner: "acme", Name: "widget",
	})
	require.NoError(err)

	rr := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/settings", nil)

	require.Equal(http.StatusOK, rr.Code, rr.Body.String())
	var resp spokeapi.SettingsResponse
	require.NoError(json.NewDecoder(rr.Body).Decode(&resp))
	require.Len(resp.Repos, 1)
	assert.Equal(t, platform.RepositoryIDKey(1002), resp.Repos[0].Key)
}

func TestHandleGetSettingsReportsMCPDesiredAndActiveState(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, _, _, _ := setupTestServerWithConfigContentAndOptions(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[mcp]
enabled = true
port = 9092
diff_cache_mb = 256
`, &serverfake.MockGH{}, ServerOptions{
		HostCheckAllowLoopbackAnyPort: true,
		MCPURL:                        "http://127.0.0.1:9092/mcp",
	})
	srv.bootCfgSnapshot.RequireAuth = true

	rr := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/settings", nil)
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())

	var resp spokeapi.SettingsResponse
	require.NoError(json.NewDecoder(rr.Body).Decode(&resp))
	assert.True(resp.MCP.Enabled)
	assert.Equal(9092, resp.MCP.Port)
	assert.Equal(256, resp.MCP.DiffCacheMB)
	assert.False(resp.MCP.RestartRequired)
	assert.Equal("http://127.0.0.1:9092/mcp", resp.MCP.ActiveURL)
	assert.True(resp.MCP.ActiveRequiresAuth)
}

func TestHandleGetSettingsReportsMobileConnection(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, _, _, _ := setupTestServerWithConfigContentAndOptions(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091
base_path = "/forge/"
allowed_hosts = ["forge.example.ts.net:8443"]
`, &serverfake.MockGH{}, ServerOptions{HostCheckAllowLoopbackAnyPort: true})
	srv.bootCfgSnapshot.RequireAuth = true
	srv.bootCfgSnapshot.TailscaleServe.Enabled = true

	rr := testutil.DoJSON(t, srv, http.MethodGet, "/forge/api/v1/settings", nil)
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())

	var resp spokeapi.SettingsResponse
	require.NoError(json.NewDecoder(rr.Body).Decode(&resp))
	assert.Equal([]string{"https://forge.example.ts.net:8443/forge"}, resp.Mobile.ServerURLs)
	assert.True(resp.Mobile.RequireAuth)
	assert.True(resp.Mobile.TailscaleServe)
}

func TestHandleGetSettingsMCPRestartRequiredAfterEndpointReload(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	for _, tt := range []struct {
		name            string
		from            string
		to              string
		restartRequired bool
	}{
		{name: "unchanged"},
		{name: "host", from: `host = "127.0.0.1"`, to: `host = "0.0.0.0"`, restartRequired: true},
		{name: "backend port", from: "port = 8091", to: "port = 8093", restartRequired: true},
		{name: "base path", from: "port = 8091", to: "port = 8091\nbase_path = \"/forge\"", restartRequired: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			serverfake.RunParallelServerTest(t)
			require := require.New(t)
			assert := assert.New(t)
			const bootURL = "http://127.0.0.1:8091/mcp"
			const bootConfig = validReloadConfig + "\n[api]\nrequire_auth = true\n"
			srv, _, cfgPath, _ := setupTestServerWithConfigContentAndOptions(t, bootConfig, &serverfake.MockGH{}, ServerOptions{
				HostCheckAllowLoopbackAnyPort: true,
				MCPURL:                        bootURL,
			})
			checkSettings := func(restartRequired bool) {
				t.Helper()
				rr := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/settings", nil)
				require.Equal(http.StatusOK, rr.Code, rr.Body.String())
				var resp spokeapi.SettingsResponse
				require.NoError(json.NewDecoder(rr.Body).Decode(&resp))
				assert.Equal(restartRequired, resp.MCP.RestartRequired)
				assert.Equal(bootURL, resp.MCP.ActiveURL)
			}

			checkSettings(false)
			writeConfigToml(t, cfgPath, strings.Replace(bootConfig, tt.from, tt.to, 1))
			event := srv.configreload.ApplyConfigChange(t.Context())
			require.True(event.Valid, event.Error)
			checkSettings(tt.restartRequired)

			writeConfigToml(t, cfgPath, bootConfig)
			event = srv.configreload.ApplyConfigChange(t.Context())
			require.True(event.Valid, event.Error)
			checkSettings(false)
		})
	}
}

func TestAirplaneModeSettingsPersistAndReload(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, _, cfgPath, syncer := setupTestServerWithConfig(t)
	rr := testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", map[string]bool{"airplane_mode": true})
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())
	var response map[string]any
	require.NoError(json.NewDecoder(rr.Body).Decode(&response))
	require.Equal(true, response["airplane_mode"])
	require.False(syncer.AutomaticSyncEnabled())
	reloaded, err := config.Load(cfgPath)
	require.NoError(err)
	require.True(reloaded.AirplaneMode)
	reloaded.AirplaneMode = false
	require.NoError(reloaded.Save(cfgPath))
	srv.configreload.HandleConfigFileChanged()
	require.True(syncer.AutomaticSyncEnabled())
	rr = testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/settings", nil)
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())
	require.NoError(json.NewDecoder(rr.Body).Decode(&response))
	require.Equal(false, response["airplane_mode"])
}

func TestHandleUpdateSettingsRejectsInvalidMCPWithoutPublishing(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, _, cfgPath, _ := setupTestServerWithConfig(t)

	rr := testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{MCP: &spokeapi.McpSettingsUpdate{
		Enabled: new(true), Port: new(65536),
	}})

	require.Equal(http.StatusBadRequest, rr.Code, rr.Body.String())
	assert.Equal(config.MCP{}, srv.cfg.MCP)

	reloaded, err := config.Load(cfgPath)
	require.NoError(err)
	assert.Equal(config.MCP{}, reloaded.MCP)
}

func TestCreateRepoPresetRejectsSaveFailureWithoutPublishing(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, _, _, _ := setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"

[[repo_presets]]
name = "Existing"
repos = [{ provider = "github", platform_host = "github.com", platform_repo_id = 1004, repo_path = "acme/widget" }]
`, &serverfake.MockGH{})

	srv.configReloadMu.Lock()
	srv.cfgPath = t.TempDir()
	srv.configReloadMu.Unlock()
	replacement := config.RepoPreset{Name: "Replacement", Repos: []config.RepoPresetRepository{{
		Provider: "github", PlatformHost: "github.com", PlatformRepoID: 1003, RepoPath: "acme/other",
	}}}
	rr := testutil.DoJSON(t, srv, http.MethodPost, "/api/v1/settings/repo-presets", replacement)
	require.Equal(http.StatusInternalServerError, rr.Code, rr.Body.String())
	require.Equal([]config.RepoPreset{{Name: "Existing", Repos: []config.RepoPresetRepository{{
		Provider: "github", PlatformHost: "github.com", PlatformRepoID: 1004, RepoPath: "acme/widget",
	}}}}, srv.cfg.RepoPresets)
}

func TestHandleUpdateSettingsPersistsAndClearsPinnedFilters(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv, _, cfgPath, _ := setupTestServerWithConfig(t)

	initial := []config.PinnedFilter{{Query: " @acme "}, {Query: "!@dependabot[bot]", Label: " No bots "}}
	want := []config.PinnedFilter{{Query: "@acme"}, {Query: "!@dependabot[bot]", Label: "No bots"}}
	rr := testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{PinnedFilters: &initial})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	var resp spokeapi.SettingsResponse
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&resp))
	assert.Equal(t, want, resp.PinnedFilters)
	reloaded, err := config.Load(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, want, reloaded.PinnedFilters)

	// Invalid update must fail and keep previous pinned filters intact.
	duplicate := []config.PinnedFilter{{Query: "@acme"}, {Query: "@ACME"}}
	badRR := testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{PinnedFilters: &duplicate})
	require.Equal(t, http.StatusBadRequest, badRR.Code, badRR.Body.String())
	srv.cfgMu.Lock()
	gotAfterBad := slices.Clone(srv.cfg.PinnedFilters)
	srv.cfgMu.Unlock()
	assert.Equal(t, want, gotAfterBad)

	// Clearing pinned filters persists empty list and serializes as [] rather than null.
	empty := []config.PinnedFilter{}
	clearRR := testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{PinnedFilters: &empty})
	require.Equal(t, http.StatusOK, clearRR.Code, clearRR.Body.String())
	assert.Contains(t, clearRR.Body.String(), `"pinned_filters":[]`)
	reloadedAfterClear, err := config.Load(cfgPath)
	require.NoError(t, err)
	assert.Empty(t, reloadedAfterClear.PinnedFilters)
}

func TestHandleUpdateSettingsPersistsModes(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	srv, _, cfgPath, _ := setupTestServerWithConfig(t)

	modes := config.DefaultModeVisibility()
	*modes.Docs = true
	*modes.Workspaces = false
	*modes.Actions = true

	rr := testutil.DoJSON(
		t, srv, http.MethodPut, "/api/v1/settings",
		spokeapi.UpdateSettingsRequest{Modes: &modes})

	require.Equal(http.StatusOK, rr.Code, rr.Body.String())

	var resp spokeapi.SettingsResponse
	require.NoError(json.NewDecoder(rr.Body).Decode(&resp))
	assert.True(*resp.Modes.Actions)
	assert.True(*resp.Modes.Docs)
	assert.False(*resp.Modes.Workspaces)
	assert.True(*resp.Modes.Activity)
	assert.True(*resp.Modes.Repos)
	assert.True(*resp.Modes.Pulls)
	assert.True(*resp.Modes.Issues)

	cfg2, err := config.Load(cfgPath)
	require.NoError(err)
	assert.True(*cfg2.Modes.Actions)
	assert.True(*cfg2.Modes.Docs)
	assert.False(*cfg2.Modes.Workspaces)
	assert.True(*cfg2.Modes.Activity)
	assert.True(*cfg2.Modes.Repos)
	assert.True(*cfg2.Modes.Pulls)
	assert.True(*cfg2.Modes.Issues)

	// The PUT above rewrote the config file, so the config watcher may be
	// replacing srv.cfg concurrently.
	srv.cfgMu.Lock()
	activity := srv.cfg.Activity
	srv.cfgMu.Unlock()
	activity.TimeRange = "30d"
	rr = testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
		Activity: &activity,
	})
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())
	cfg3, err := config.Load(cfgPath)
	require.NoError(err)
	assert.True(*cfg3.Modes.Actions)
}

func TestHandleUpdateSettingsPublishesPullConfigOnlyAfterPersistence(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, _, _, _ := setupTestServerWithConfig(t)
	require.False(srv.pullAPI.ConfigSnapshot().AllowMidStackMerges)
	require.False(srv.pullAPI.ConfigSnapshot().UseWorkspaceActivityForRecency)
	require.False(srv.issueAPI.ConfigSnapshot().UseWorkspaceActivityForRecency)

	enabled := srv.cfg.PullRequests
	enabled.AllowMidStackMerges = true
	activityEnabled := srv.cfg.Activity
	activityEnabled.UseWorkspaceActivityForRecency = true
	rr := testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
		PullRequests: &enabled,
		Activity:     &activityEnabled,
	})

	require.Equal(http.StatusOK, rr.Code, rr.Body.String())
	require.True(srv.pullAPI.ConfigSnapshot().AllowMidStackMerges)
	require.True(srv.pullAPI.ConfigSnapshot().UseWorkspaceActivityForRecency)
	require.True(srv.issueAPI.ConfigSnapshot().UseWorkspaceActivityForRecency)

	// Swapped under the reload lock: the config watcher goroutine reads
	// cfgPath under configReloadMu.
	srv.configReloadMu.Lock()
	srv.cfgPath = t.TempDir()
	srv.configReloadMu.Unlock()
	disabled := enabled
	disabled.AllowMidStackMerges = false
	activityDisabled := activityEnabled
	activityDisabled.UseWorkspaceActivityForRecency = false
	rr = testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
		PullRequests: &disabled,
		Activity:     &activityDisabled,
	})

	require.Equal(http.StatusInternalServerError, rr.Code, rr.Body.String())
	require.True(
		srv.pullAPI.ConfigSnapshot().AllowMidStackMerges,
		"failed persistence published an uncommitted Pull config",
	)
	require.True(srv.pullAPI.ConfigSnapshot().UseWorkspaceActivityForRecency)
	require.True(srv.issueAPI.ConfigSnapshot().UseWorkspaceActivityForRecency)
}

func TestHandleUpdateSettingsSerializesWithConfigReload(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, _, _, _ := setupTestServerWithConfig(t)

	srv.configReloadMu.Lock()
	done := make(chan error, 1)
	started := make(chan struct{})
	go func() {
		close(started)
		_, err := srv.updateSettings(t.Context(), &settingsapi.UpdateSettingsInput{
			Body: spokeapi.UpdateSettingsRequest{
				Activity: &config.Activity{TimeRange: "30d", ViewMode: "threaded"},
			},
		})
		done <- err
	}()
	<-started

	select {
	case err := <-done:
		srv.configReloadMu.Unlock()
		require.NoError(err)
		require.Fail("settings update completed while config reload lock was held")
	case <-time.After(100 * time.Millisecond): //nolint:kennlint // deadlinetest: shows the event does not happen; the held config reload lock blocks the update until unlock
	}

	srv.configReloadMu.Unlock()
	select {
	case err := <-done:
		require.NoError(err)
	case <-time.After(5 * time.Second):
		require.Fail("settings update did not complete after config reload lock was released")
	}
}

func TestHandleUpdateSettingsMergesWorkspaceFields(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	srv, _, cfgPath, _ := setupTestServerWithConfig(t)
	srv.cfg.Workspaces.AutoAssignOnCreate = true
	srv.cfg.Workspaces.ShowAgentStatusInLists = true
	require.NoError(srv.cfg.Save(cfgPath))

	defaultSidebarView := "item"
	detailSessionPlacement := "right"
	rr := testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
		Workspaces: &spokeapi.WorkspaceSettingsUpdate{
			DefaultSidebarView:     &defaultSidebarView,
			DetailSessionPlacement: &detailSessionPlacement,
		},
	})

	require.Equal(http.StatusOK, rr.Code, rr.Body.String())

	cfg2, err := config.Load(cfgPath)
	require.NoError(err)
	assert.True(cfg2.Workspaces.AutoAssignOnCreate)
	assert.True(cfg2.Workspaces.ShowAgentStatusInLists)
	assert.Equal("item", cfg2.Workspaces.DefaultSidebarView)
	assert.Equal("right", cfg2.Workspaces.DetailSessionPlacement)
	rr = testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
		Workspaces: &spokeapi.WorkspaceSettingsUpdate{ShowAgentStatusInLists: new(false)},
	})
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())
	cfg2, err = config.Load(cfgPath)
	require.NoError(err)
	assert.False(cfg2.Workspaces.ShowAgentStatusInLists)
	assert.True(cfg2.Workspaces.AutoAssignOnCreate)
	assert.Equal("item", cfg2.Workspaces.DefaultSidebarView)
	assert.Equal("right", cfg2.Workspaces.DetailSessionPlacement)
	rr = testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", json.RawMessage(
		`{"workspaces":{"idle_runtime_stop_hours":2,"adopt_external_agents":true,"issue_branch_style":"bare"}}`,
	))
	require.Equal(http.StatusOK, rr.Code, rr.Body.String())
	var result spokeapi.SettingsResponse
	require.NoError(json.NewDecoder(rr.Body).Decode(&result))
	cfg2, err = config.Load(cfgPath)
	require.NoError(err)
	assert.Equal(2, cfg2.Workspaces.IdleRuntimeStopHours)
	assert.Equal(2, result.Workspaces.IdleRuntimeStopHours)
	assert.True(cfg2.Workspaces.AdoptExternalAgents)
	assert.True(result.Workspaces.AdoptExternalAgents)
	assert.Equal("bare", cfg2.IssueWorkspaceBranchStyle)
	assert.Equal("bare", result.Workspaces.IssueBranchStyle)
}

func TestHandleUpdateTerminalSettingsAppliesMouseToDedicatedTmuxServer(t *testing.T) { //nolint:paralleltest // t.Setenv writes PATH through installSettingsTmuxRecorder
	require := require.New(t)
	record := installSettingsTmuxRecorder(t)
	srv, _, _, _ := setupTestServerWithConfigContentAndOptions(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"
`, &serverfake.MockGH{}, ServerOptions{
		HostCheckAllowLoopbackAnyPort: true,
		WorktreeDir:                   t.TempDir(),
	})
	waitForConfigWatcher(t, srv, 2*time.Second)
	stream := streamConfigEvents(t, srv)
	defer stream.Close()
	require.NoError(os.WriteFile(record, nil, 0o600))

	srv.cfgMu.Lock()
	terminal := srv.cfg.Terminal
	srv.cfgMu.Unlock()
	terminal.TmuxMouse = new(false)
	rr := testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
		Terminal: &terminal,
	})

	require.Equal(http.StatusOK, rr.Code, rr.Body.String())
	event := waitForConfigEvent(t, stream, 2*time.Second)
	require.True(event.Valid, event.Error)
	// Both the settings request and the file watcher apply the saved value.
	// Require the intended commands and reject a wrong socket or mouse value,
	// while allowing the watcher to repeat an idempotent application.
	expected := []string{
		"-L kenn-forge list-sessions -F #{session_name}:#{@forge_owner}",
		"-L kenn-forge set-option -q -g mouse off",
	}
	commands := readSettingsTmuxMouseCommands(t, record)
	assert.Subset(t, commands, expected)
	for _, command := range commands {
		assert.Contains(t, expected, command)
	}
}

func TestHandleUpdateTerminalSettingsAppliesGraphicsToDedicatedTmuxServer(t *testing.T) { //nolint:paralleltest // t.Setenv writes PATH through installSettingsTmuxRecorder
	require := require.New(t)
	record := installSettingsTmuxRecorder(t)
	srv, _, _, _ := setupTestServerWithConfigContentAndOptions(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"
`, &serverfake.MockGH{}, ServerOptions{
		HostCheckAllowLoopbackAnyPort: true,
		WorktreeDir:                   t.TempDir(),
	})
	require.NoError(os.WriteFile(record, nil, 0o600))

	srv.cfgMu.Lock()
	terminal := srv.cfg.Terminal
	srv.cfgMu.Unlock()
	terminal.Graphics = new(false)
	rr := testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
		Terminal: &terminal,
	})

	require.Equal(http.StatusOK, rr.Code, rr.Body.String())
	assert.Equal(t, []string{
		"-L kenn-forge set-option -q -g allow-passthrough off",
		"-L kenn-forge set-option -q -s -u terminal-features[100]",
		"-L kenn-forge set-option -q -p -u -t pane-A allow-passthrough",
		"-L kenn-forge set-option -q -p -u -t pane-B allow-passthrough",
	}, readSettingsTmuxGraphicsCommands(t, record))
}

func TestHandleUpdateSettingsRefreshesRuntimeTargets(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	dir := t.TempDir()
	agentPath := filepath.Join(dir, "codex-custom")
	require.NoError(t, os.WriteFile(
		agentPath,
		[]byte("#!/bin/sh\nexit 0\n"),
		0o755,
	))
	srv, _, _, _ := setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"
`, &serverfake.MockGH{})
	srv.runtime = localruntime.NewManager(localruntime.Options{
		Targets: []localruntime.LaunchTarget{{
			Key: "codex", Label: "Codex", Kind: localruntime.LaunchTargetAgent,
			Source: "builtin", Command: []string{"codex"},
			Available: false, DisabledReason: "codex not found on PATH",
		}},
	})
	t.Cleanup(srv.runtime.Shutdown)

	agents := []config.Agent{{
		Key:     "codex",
		Label:   "Custom Codex",
		Command: []string{agentPath, "--full-auto"},
	}}
	rr := testutil.DoJSON(
		t, srv, http.MethodPut, "/api/v1/settings",
		spokeapi.UpdateSettingsRequest{Agents: &agents})

	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

	target := findRuntimeTargetForSettingsTest(
		t, srv.runtime.LaunchTargets(), "codex",
	)
	assert := assert.New(t)
	assert.Equal("Custom Codex", target.Label)
	assert.Equal([]string{agentPath, "--full-auto"}, target.Command)
	assert.True(target.Available)
}

func findRuntimeTargetForSettingsTest(
	t *testing.T,
	targets []localruntime.LaunchTarget,
	key string,
) localruntime.LaunchTarget {
	t.Helper()
	for _, target := range targets {
		if target.Key == key {
			return target
		}
	}
	require.Failf(t, "target not found", "key %q", key)
	return localruntime.LaunchTarget{}
}

func TestMergeTrackedReposReconcilesRenamedRouteByProviderIdentity(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	srv, _, _, syncer := setupTestServerWithConfig(t)
	syncer.SetRepos([]ghclient.RepoRef{{
		Platform: platform.KindGitHub, Owner: "acme", Name: "old-name",
		PlatformHost: "github.com", RepoPath: "acme/old-name",
		Key: platform.RepositoryIDKey(1001),
	}})

	// The same stable provider id resolves under a renamed route: the
	// tracked set must reconcile to one entry, not sync both routes.
	srv.settingsapi.MergeTrackedRepos([]ghclient.RepoRef{{
		Platform: platform.KindGitHub, Owner: "acme", Name: "new-name",
		PlatformHost: "github.com", RepoPath: "acme/new-name",
		Key: platform.RepositoryIDKey(1001), Archived: true,
	}})

	tracked := syncer.TrackedRepos()
	require.Len(tracked, 1)
	assert.Equal("new-name", tracked[0].Name)
	assert.True(tracked[0].Archived)
}

func TestMergeTrackedReposPreservesExactEntryProvenance(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	srv, _, _, syncer := setupTestServerWithConfig(t)
	syncer.SetRepos([]ghclient.RepoRef{{
		Platform: platform.KindGitHub, Owner: "acme", Name: "tools-new",
		PlatformHost: "github.com", RepoPath: "acme/tools-new",
		Key: platform.RepositoryIDKey(1001), ConfiguredRepoPath: "acme/tools",
	}})

	// A settings-resolved duplicate (glob refresh, API add) carries no
	// config-entry provenance; replacing the tracked ref must not erase
	// the correlation the exact entry needs on the next failed reload.
	srv.settingsapi.MergeTrackedRepos([]ghclient.RepoRef{{
		Platform: platform.KindGitHub, Owner: "acme", Name: "tools-new",
		PlatformHost: "github.com", RepoPath: "acme/tools-new",
		Key: platform.RepositoryIDKey(1001), Archived: true,
	}})

	tracked := syncer.TrackedRepos()
	require.Len(tracked, 1)
	assert.True(tracked[0].Archived)
	assert.Equal("acme/tools", tracked[0].ConfiguredRepoPath)
}

func TestMergeTrackedReposDoesNotTransferProvenanceAcrossProviderIdentities(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	srv, _, _, syncer := setupTestServerWithConfig(t)
	syncer.SetRepos([]ghclient.RepoRef{{
		Platform: platform.KindGitHub, Owner: "acme", Name: "tools",
		PlatformHost: "github.com", RepoPath: "acme/tools",
		Key: platform.RepositoryIDKey(1001), ConfiguredRepoPath: "acme/tools",
	}})

	// The tracked repo was renamed away and its old route reused by a
	// different repository. The renamed repo keeps its provenance through
	// stable identity; the route successor must not inherit it — two refs
	// claiming the same config entry would make a later fallback pick
	// whichever it sees first.
	srv.settingsapi.MergeTrackedRepos([]ghclient.RepoRef{
		{
			Platform: platform.KindGitHub, Owner: "acme", Name: "tools-new",
			PlatformHost: "github.com", RepoPath: "acme/tools-new",
			Key: platform.RepositoryIDKey(1001),
		},
		{
			Platform: platform.KindGitHub, Owner: "acme", Name: "tools",
			PlatformHost: "github.com", RepoPath: "acme/tools",
			Key: platform.RepositoryIDKey(1002),
		},
	})

	tracked := syncer.TrackedRepos()
	require.Len(tracked, 2)
	byName := make(map[string]ghclient.RepoRef, len(tracked))
	for _, repo := range tracked {
		byName[repo.Name] = repo
	}
	assert.Equal("acme/tools", byName["tools-new"].ConfiguredRepoPath,
		"stable identity carries provenance through the rename")
	assert.Empty(byName["tools"].ConfiguredRepoPath,
		"a different repository reusing the route must not inherit provenance")
}

func TestReplaceGlobReposPreservesExactEntryProvenance(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	srv, _, _, syncer := setupTestServerWithConfig(t)
	syncer.SetRepos([]ghclient.RepoRef{{
		Platform: platform.KindGitHub, Owner: "acme", Name: "tools-new",
		PlatformHost: "github.com", RepoPath: "acme/tools-new",
		Key: platform.RepositoryIDKey(1001), ConfiguredRepoPath: "acme/tools",
	}})

	glob := config.Repo{Owner: "acme", Name: "*"}
	srv.settingsapi.ReplaceGlobRepos(glob, []ghclient.RepoRef{{
		Platform: platform.KindGitHub, Owner: "acme", Name: "tools-new",
		PlatformHost: "github.com", RepoPath: "acme/tools-new",
		Key: platform.RepositoryIDKey(1001), Archived: true,
	}}, []config.Repo{{Owner: "acme", Name: "tools"}, glob})

	tracked := syncer.TrackedRepos()
	require.Len(tracked, 1)
	assert.True(tracked[0].Archived)
	assert.Equal("acme/tools", tracked[0].ConfiguredRepoPath)
}

func TestSettingsMatchGitLabSubgroupsForWildcardEntries(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv, _, _, syncer := setupTestServerWithConfig(t)
	track := func(kind platform.Kind, routes ...[2]string) []ghclient.RepoRef {
		var refs []ghclient.RepoRef
		for i, route := range routes {
			refs = append(refs, ghclient.RepoRef{
				Platform: kind, PlatformHost: "code.example.com", Owner: route[0], Name: route[1],
				RepoPath: route[0] + "/" + route[1], Key: platform.RepositoryIDKey(int64(i + 1)),
			})
		}
		return refs
	}
	entry := func(kind platform.Kind, owner, name string) config.Repo {
		return config.Repo{Platform: string(kind), PlatformHost: "code.example.com", Owner: owner, Name: name}
	}
	routes := [][2]string{{"demo", "lib-a"}, {"Demo/Sub", "lib-b"}, {"demo/sub", "app"}, {"demo-other", "lib-c"}}
	for _, tc := range []struct {
		name  string
		kind  platform.Kind
		entry [2]string
		other *[2]string
		count int
		// kept lists what stays tracked after a refresh that finds nothing.
		kept []string
	}{
		{
			name: "group", kind: platform.KindGitLab, entry: [2]string{"demo", "lib-*"},
			count: 2, kept: []string{"demo/sub/app", "demo-other/lib-c"},
		},
		{
			name: "subgroup held by another entry", kind: platform.KindGitLab, entry: [2]string{"demo", "lib-*"},
			other: &[2]string{"demo/sub", "*"},
			count: 2, kept: []string{"Demo/Sub/lib-b", "demo/sub/app", "demo-other/lib-c"},
		},
		{
			name: "provider without subgroups", kind: platform.KindGitea, entry: [2]string{"demo", "lib-*"},
			count: 1, kept: []string{"Demo/Sub/lib-b", "demo/sub/app", "demo-other/lib-c"},
		},
		{
			name: "named repository stays exact", kind: platform.KindGitLab, entry: [2]string{"demo", "lib-b"},
			count: 0, kept: []string{"demo/lib-a", "Demo/Sub/lib-b", "demo/sub/app", "demo-other/lib-c"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := entry(tc.kind, tc.entry[0], tc.entry[1])
			configured := []config.Repo{target}
			if tc.other != nil {
				configured = append(configured, entry(tc.kind, tc.other[0], tc.other[1]))
			}
			syncer.SetRepos(track(tc.kind, routes...))
			assert.Equal(t, tc.count, settingsapi.MatchedRepoCount(target, syncer.TrackedRepos()))

			srv.settingsapi.ReplaceGlobRepos(target, nil, configured)
			var kept []string
			for _, repo := range syncer.TrackedRepos() {
				kept = append(kept, repo.RepoPath)
			}
			assert.ElementsMatch(t, tc.kept, kept)
		})
	}
}

func trackedRepoArchived(syncer *ghclient.Syncer, owner, name string) bool {
	for _, repo := range syncer.TrackedRepos() {
		if strings.EqualFold(repo.Owner, owner) && strings.EqualFold(repo.Name, name) {
			return repo.Archived
		}
	}
	return false
}

func TestWorktreeBasePathResolverMatchesProviderIdentity(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)

	srv := wiredServer(&Server{cfg: &config.Config{Repos: []config.Repo{
		{
			Platform:         "github",
			PlatformHost:     "forge.example.com",
			PlatformRepoID:   1001,
			Owner:            "acme",
			Name:             "widget",
			WorktreeBasePath: "/tmp/github-widget",
		},
		{
			Platform:         "gitlab",
			PlatformHost:     "forge.example.com",
			PlatformRepoID:   1002,
			Owner:            "acme",
			Name:             "widget",
			WorktreeBasePath: "/tmp/gitlab-widget",
		},
	}}})

	got, ok, err := srv.settingsapi.WorktreeBasePathForRepo(
		t.Context(), workspace.WorktreeBaseRepository{
			Platform: "gitlab", PlatformHost: "forge.example.com",
			Key: platform.RepositoryIDKey(1002), Owner: "acme", Name: "widget",
		},
	)

	require.NoError(err)
	require.True(ok)
	assert.Equal("/tmp/gitlab-widget", got)

	_, ok, err = srv.settingsapi.WorktreeBasePathForRepo(
		t.Context(), workspace.WorktreeBaseRepository{
			Platform: "gitlab", PlatformHost: "forge.example.com",
			Key: platform.RepositoryIDKey(1003), Owner: "acme", Name: "widget",
		},
	)
	require.NoError(err)
	assert.False(ok)
}

func TestWorktreeBasePathResolverMatchesRegisteredProjectIdentity(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	database := dbtest.Open(t)
	repoID, err := reposeed.Seed(t.Context(), database, db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1004), Owner: "acme", Name: "widget",
	})
	require.NoError(err)
	_, err = database.CreateProject(t.Context(), db.CreateProjectInput{
		DisplayName: "widget", LocalPath: "/work/widget",
		RepoID: sql.NullInt64{Int64: repoID, Valid: true},
	})
	require.NoError(err)
	srv := wiredServer(&Server{db: database})

	got, ok, err := srv.settingsapi.WorktreeBasePathForRepo(
		t.Context(), workspace.WorktreeBaseRepository{
			Platform: "github", PlatformHost: "github.com",
			Key: platform.RepositoryIDKey(1004), Owner: "acme", Name: "widget",
		},
	)
	require.NoError(err)
	require.True(ok)
	assert.Equal("/work/widget", got)

	_, ok, err = srv.settingsapi.WorktreeBasePathForRepo(
		t.Context(), workspace.WorktreeBaseRepository{
			Platform: "github", PlatformHost: "github.com",
			Key: platform.RepositoryIDKey(1003), Owner: "acme", Name: "widget",
		},
	)
	require.NoError(err)
	assert.False(ok)
}

func TestProviderSettingsProjectionCarriesCatalogObservation(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	database := dbtest.Open(t)
	_, err := database.ObserveRepository(
		t.Context(), db.RepoIdentity{
			Platform: "github", PlatformHost: "github.com",
			Key: platform.RepositoryIDKey(1001), Owner: "acme-renamed", Name: "widget-renamed",
			RepoPath: "acme-renamed/widget-renamed",
		},
	)
	require.NoError(err)
	srv := wiredServer(&Server{db: database})

	projection, err := srv.syncevents.BuildProviderSettingsProjection(
		t.Context(), spokeapi.SettingsResponse{Repos: []ghclient.ConfiguredRepoStatus{{
			Provider: "github", PlatformHost: "github.com",
			Key: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget",
			RepoPath: "acme/widget", TrackedRepoPath: "acme/widget",
		}}},
	)

	require.NoError(err)
	assert.Equal(t, []spokeapi.ProviderRepositoryObservation{{
		Provider: "github", PlatformHost: "github.com",
		Key: platform.RepositoryIDKey(1001), Owner: "acme-renamed", Name: "widget-renamed",
		RepoPath: "acme-renamed/widget-renamed",
	}}, projection.RepositoryObservations)
}

func TestRoleAwareSettingsRequireOneOwnerPerNodeWrite(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	hub, hubDB, hubConfigPath, _ := setupTestServerWithConfigContentAndOptions(t, `
host = "127.0.0.1"
port = 8091

[detail]
initial_timeline_entry_limit = 50

[workspaces]
auto_assign_on_create = false
default_sidebar_view = "diff"

[roborev]
init_managed_clones = false

[[repos]]
platform = "github"
platform_host = "github.com"
owner = "acme"
name = "widget"

	[fleet]
	role = "hub"
	`, &serverfake.MockGH{}, ServerOptions{HostCheckAllowLoopbackAnyPort: true})
	serverfake.SeedVerifiedRepo(t, hubDB, serverfake.VerifiedGitHubRepoIdentity(
		"github.com", "acme", "widget",
	))
	hubHTTP := httptest.NewTLSServer(hub)
	t.Cleanup(hubHTTP.Close)

	credentials, err := federationauth.Open(filepath.Join(t.TempDir(), "credentials.json"))
	require.NoError(err)
	require.NoError(credentials.StoreOutbound(
		proxyTestHubID, "settings-spoke-secret", federationauth.SpokeToHubScopes(),
	))
	nodeConfigDir := t.TempDir()
	nodeConfigPath := filepath.Join(nodeConfigDir, "config.toml")
	nodeConfigBody := fmt.Sprintf(`
host = "127.0.0.1"
port = 8091

[api]
require_auth = true

[detail]
initial_timeline_entry_limit = 25

[workspaces]
auto_assign_on_create = false
default_sidebar_view = "diff"

[[repos]]
platform = "github"
platform_host = "github.com"
owner = "acme"
name = "widget"

[fleet]
enabled = true
role = "spoke"
base_url = "https://spoke.example"

[fleet.hub]
node_id = %q
base_url = %q
`, proxyTestHubID, hubHTTP.URL)
	require.NoError(os.WriteFile(nodeConfigPath, []byte(nodeConfigBody), 0o600))
	nodeConfig, err := config.Load(nodeConfigPath)
	require.NoError(err)
	spoke := NewWithConfig(
		dbtest.Open(t), nil, nil, nil, nodeConfig, nodeConfigPath,
		ServerOptions{
			HostCheckAllowLoopbackAnyPort:      true,
			FederationSpokeID:                  proxyTestNodeID,
			FederationSpokeActive:              true,
			FederationCredentials:              credentials,
			FederationHTTPClient:               hubHTTP.Client(),
			DisableWorkspaceBackgroundMonitors: true,
		},
	)
	t.Cleanup(func() { serverfake.GracefulShutdown(t, spoke) })

	for _, activity := range []config.Activity{
		{
			ViewMode: "flat", TimeRange: "30d",
			ItemTypes: []string{"issue"}, EventTypes: []string{"review", "commit"},
			HideNotifications: true, HideDefaultBranch: true, RollUpCommits: true,
		},
		{
			ViewMode: "threaded", TimeRange: "7d",
			ItemTypes: []string{}, EventTypes: []string{},
		},
	} {
		response := testutil.DoJSON(t, spoke, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
			Activity: &activity,
		})
		require.Equal(http.StatusOK, response.Code, response.Body.String())
		var settings spokeapi.SettingsResponse
		require.NoError(json.NewDecoder(response.Body).Decode(&settings))
		assert.Equal(activity.ItemTypes, settings.Activity.ItemTypes)
		assert.Equal(activity.EventTypes, settings.Activity.EventTypes)
		assert.Equal(activity.HideNotifications, settings.Activity.HideNotifications)
		assert.Equal(activity.HideDefaultBranch, settings.Activity.HideDefaultBranch)
		assert.Equal(activity.RollUpCommits, settings.Activity.RollUpCommits)

		persisted, err := config.Load(hubConfigPath)
		require.NoError(err)
		assert.Equal(activity.ItemTypes, persisted.Activity.ItemTypes)
		assert.Equal(activity.EventTypes, persisted.Activity.EventTypes)
		assert.Equal(activity.HideNotifications, persisted.Activity.HideNotifications)
		assert.Equal(activity.HideDefaultBranch, persisted.Activity.HideDefaultBranch)
		assert.Equal(activity.RollUpCommits, persisted.Activity.RollUpCommits)
	}

	for _, filters := range [][]config.PinnedFilter{
		{{Query: "@acme"}, {Query: "!@dependabot[bot]", Label: "No bots"}},
		{},
	} {
		pinnedUpdate := filters
		response := testutil.DoJSON(t, spoke, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
			PinnedFilters: &pinnedUpdate,
		})
		require.Equal(http.StatusOK, response.Code, response.Body.String())
		var settings spokeapi.SettingsResponse
		require.NoError(json.NewDecoder(response.Body).Decode(&settings))
		assert.Equal(filters, settings.PinnedFilters)

		persisted, err := config.Load(hubConfigPath)
		require.NoError(err)
		if len(filters) == 0 {
			assert.Empty(persisted.PinnedFilters)
		} else {
			assert.Equal(filters, persisted.PinnedFilters)
		}
	}

	autoAssign := true
	response := testutil.DoJSON(t, spoke, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
		Detail:     &config.Detail{InitialTimelineEntryLimit: 75},
		Workspaces: &spokeapi.WorkspaceSettingsUpdate{AutoAssignOnCreate: &autoAssign},
	})

	require.Equal(http.StatusBadRequest, response.Code, response.Body.String())
	var problem httpapi.ProblemError
	require.NoError(json.NewDecoder(response.Body).Decode(&problem))
	assert.Equal(httpapi.CodeValidationError, problem.Code)
	assert.Equal("mixedSettingsOwnership", problem.Details["reason"])
	hub.cfgMu.Lock()
	assert.Equal(50, hub.cfg.Detail.InitialTimelineEntryLimit)
	assert.False(hub.cfg.Workspaces.AutoAssignOnCreate)
	hub.cfgMu.Unlock()
	spoke.cfgMu.Lock()
	assert.Equal(25, spoke.cfg.Detail.InitialTimelineEntryLimit)
	assert.False(spoke.cfg.Workspaces.AutoAssignOnCreate)
	spoke.cfgMu.Unlock()

	response = testutil.DoJSON(t, spoke, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
		Detail: &config.Detail{InitialTimelineEntryLimit: 75},
	})

	require.Equal(http.StatusOK, response.Code, response.Body.String())
	response = testutil.DoJSON(t, spoke, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
		Workspaces: &spokeapi.WorkspaceSettingsUpdate{AutoAssignOnCreate: &autoAssign},
	})

	require.Equal(http.StatusOK, response.Code, response.Body.String())
	response = testutil.DoJSON(t, spoke, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
		Roborev: &spokeapi.RoborevSettingsUpdate{InitManagedClones: new(true)},
	})

	require.Equal(http.StatusOK, response.Code, response.Body.String())

	hub.cfgMu.Lock()
	assert.Equal(75, hub.cfg.Detail.InitialTimelineEntryLimit)
	assert.False(hub.cfg.Workspaces.AutoAssignOnCreate)
	hub.cfgMu.Unlock()
	spoke.cfgMu.Lock()
	assert.Equal(25, spoke.cfg.Detail.InitialTimelineEntryLimit)
	assert.True(spoke.cfg.Workspaces.AutoAssignOnCreate)
	assert.True(spoke.cfg.Roborev.InitManagedClones)
	spoke.cfgMu.Unlock()

	worktreeBase := t.TempDir()
	canonicalWorktreeBase, err := filepath.EvalSymlinks(worktreeBase)
	require.NoError(err)
	gitfixture.Run(t, worktreeBase, "init", "--initial-branch=main")
	gitfixture.Run(t, worktreeBase, "remote", "add", "origin", "https://github.com/acme/widget.git")
	response = testutil.DoJSON(
		t, spoke, http.MethodPut,
		"/api/v1/repo/github/acme/widget/worktree-base",
		settingsapi.RepoWorktreeBaseRequest{WorktreeBasePath: worktreeBase})

	require.Equal(http.StatusOK, response.Code, response.Body.String())
	spoke.cfgMu.Lock()
	assert.Equal(canonicalWorktreeBase, spoke.cfg.Repos[0].WorktreeBasePath)
	spoke.cfgMu.Unlock()
	hub.cfgMu.Lock()
	assert.Empty(hub.cfg.Repos[0].WorktreeBasePath)
	hub.cfgMu.Unlock()

	var settings spokeapi.SettingsResponse
	require.NoError(json.NewDecoder(response.Body).Decode(&settings))
	require.Len(settings.Repos, 1)
	assert.Equal(canonicalWorktreeBase, settings.Repos[0].WorktreeBasePath)
	assert.Equal(75, settings.Detail.InitialTimelineEntryLimit)
	assert.True(settings.Workspaces.AutoAssignOnCreate)
	assert.Equal(config.FleetRoleSpoke, settings.Fleet.Role)

	response = testutil.DoJSON(t, spoke, http.MethodGet, "/api/v1/settings", nil)
	require.Equal(http.StatusOK, response.Code, response.Body.String())
	require.NoError(json.NewDecoder(response.Body).Decode(&settings))
	require.Len(settings.Repos, 1)
	assert.Equal(canonicalWorktreeBase, settings.Repos[0].WorktreeBasePath)

	response = testutil.DoJSON(t, spoke, http.MethodGet, "/api/v1/settings/local", nil)
	require.Equal(http.StatusOK, response.Code, response.Body.String())
	require.NoError(json.NewDecoder(response.Body).Decode(&settings))
	assert.Equal(25, settings.Detail.InitialTimelineEntryLimit)
	assert.True(settings.Workspaces.AutoAssignOnCreate)
	assert.Equal(config.FleetRoleSpoke, settings.Fleet.Role)
	assert.False(settings.ProviderSettingsLoaded)
}

func TestNodeWorktreeBaseOverrideFollowsHubRepositoryIdentity(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, database, configPath := setupTestServerWithConfigContentNoSyncer(t, `
host = "127.0.0.1"
port = 8091
`)
	projection := spokeapi.ProviderSettingsResponse{
		Repos: []ghclient.ConfiguredRepoStatus{{
			Provider: "github", PlatformHost: "github.com",
			Key: platform.RepositoryIDKey(1005), Owner: "acme", Name: "late",
			RepoPath: "acme/late", TrackedRepoPath: "acme/late",
		}},
		RepositoryObservations: []spokeapi.ProviderRepositoryObservation{{
			Provider: "github", PlatformHost: "github.com",
			Key: platform.RepositoryIDKey(1005), Owner: "acme", Name: "late",
			RepoPath: "acme/late",
		}},
		RepoPresets: []config.RepoPreset{},
	}
	var reads atomic.Int32
	srv.providerSource = &spokeapi.HubProviderSource{
		Db: database,
		Client: providerPlaneClientFunc(func(
			_ context.Context, scope federationauth.Scope, request *http.Request,
		) (*http.Response, error) {
			require.Equal(federationauth.ScopeProviderRead, scope)
			require.Equal("/api/v1/federation/provider/settings", request.URL.Path)
			reads.Add(1)
			encoded, err := json.Marshal(projection)
			require.NoError(err)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(encoded)),
				Request:    request,
			}, nil
		}),
	}
	worktreeBase := t.TempDir()
	canonicalWorktreeBase, err := filepath.EvalSymlinks(worktreeBase)
	require.NoError(err)
	gitfixture.Run(t, worktreeBase, "init", "--initial-branch=main")
	gitfixture.Run(t, worktreeBase, "remote", "add", "origin", "https://github.com/acme/late.git")

	response := testutil.DoJSON(
		t, srv, http.MethodPut, "/api/v1/repo/github/acme/late/worktree-base",
		settingsapi.RepoWorktreeBaseRequest{WorktreeBasePath: worktreeBase})

	require.Equal(http.StatusOK, response.Code, response.Body.String())
	srv.cfgMu.Lock()
	configuredRepos := configreload.CloneReloadedConfig(srv.cfg).Repos
	srv.cfgMu.Unlock()
	require.Len(configuredRepos, 1)
	assert.Equal(canonicalWorktreeBase, configuredRepos[0].WorktreeBasePath)

	projection.Repos[0].Owner = "renamed"
	projection.Repos[0].Name = "late-renamed"
	projection.Repos[0].RepoPath = "renamed/late-renamed"
	projection.Repos[0].TrackedRepoPath = "renamed/late-renamed"
	projection.RepositoryObservations[0].Owner = "renamed"
	projection.RepositoryObservations[0].Name = "late-renamed"
	projection.RepositoryObservations[0].RepoPath = "renamed/late-renamed"
	response = testutil.DoJSON(
		t, srv, http.MethodPut,
		"/api/v1/repo/github/renamed/late-renamed/worktree-base",
		settingsapi.RepoWorktreeBaseRequest{})

	require.Equal(http.StatusOK, response.Code, response.Body.String())
	assert.Equal(int32(2), reads.Load(), "each mutation uses one pre-commit hub snapshot")
	srv.cfgMu.Lock()
	configuredRepos = configreload.CloneReloadedConfig(srv.cfg).Repos
	srv.cfgMu.Unlock()
	require.Len(configuredRepos, 1)
	assert.Equal("renamed", configuredRepos[0].Owner)
	assert.Equal("late-renamed", configuredRepos[0].Name)
	assert.Empty(configuredRepos[0].WorktreeBasePath)
	contents, err := os.ReadFile(configPath)
	require.NoError(err)
	assert.Contains(string(contents), `platform_repo_id = 1005`)
	var settings spokeapi.SettingsResponse
	require.NoError(json.NewDecoder(response.Body).Decode(&settings))
	require.Len(settings.Repos, 1)
	assert.Equal(platform.RepositoryIDKey(1005), settings.Repos[0].Key)
	assert.Empty(settings.Repos[0].WorktreeBasePath)
	assert.True(settings.ProviderSettingsLoaded)
}

func TestNodeLocalSettingsCommitWhileHubIsUnavailable(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, _, configPath, _ := setupTestServerWithConfigContent(t, `
host = "127.0.0.1"
port = 8091

[workspaces]
auto_assign_on_create = false
`, &serverfake.MockGH{})
	srv.providerSource = &spokeapi.HubProviderSource{
		Client: providerPlaneClientFunc(func(
			context.Context, federationauth.Scope, *http.Request,
		) (*http.Response, error) {
			return nil, providerplane.ErrHubUnavailable
		}),
	}
	autoAssign := true

	response := testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
		Workspaces: &spokeapi.WorkspaceSettingsUpdate{AutoAssignOnCreate: &autoAssign},
		ACP:        &spokeapi.ACPSettingsUpdate{FontFamily: new("monospace"), FontSize: new(18)},
	})

	require.Equal(http.StatusOK, response.Code, response.Body.String())
	var settings spokeapi.SettingsResponse
	require.NoError(json.NewDecoder(response.Body).Decode(&settings))
	assert.True(settings.Workspaces.AutoAssignOnCreate)
	assert.False(settings.ProviderSettingsLoaded)
	assert.Equal("monospace", settings.ACP.FontFamily)
	assert.Equal(18, settings.ACP.FontSize)
	persisted, err := config.Load(configPath)
	require.NoError(err)
	assert.True(persisted.Workspaces.AutoAssignOnCreate)
	assert.Equal("monospace", persisted.ACP.FontFamily)
	assert.Equal(18, persisted.ACP.FontSize)
}

func TestNodeLocalSettingsSaveStopsWaitingForHubAtPeerTimeout(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, _, configPath, _ := setupTestServerWithConfigContent(t, `
host = "127.0.0.1"
port = 8091

[fleet]
peer_timeout = "50ms"
`, &serverfake.MockGH{})
	var (
		hubDeadline    time.Time
		hubRemaining   time.Duration
		hasHubDeadline bool
		hubErr         error
	)
	srv.providerSource = &spokeapi.HubProviderSource{
		Client: providerPlaneClientFunc(func(
			ctx context.Context, _ federationauth.Scope, _ *http.Request,
		) (*http.Response, error) {
			hubDeadline, hasHubDeadline = ctx.Deadline()
			if hasHubDeadline {
				hubRemaining = time.Until(hubDeadline)
			}
			<-ctx.Done()
			hubErr = ctx.Err()
			return nil, hubErr
		}),
	}
	callerContext, cancelCaller := context.WithTimeout(t.Context(), time.Hour)
	defer cancelCaller()
	callerDeadline, _ := callerContext.Deadline()
	autoAssign := true

	output, err := srv.updateSettings(callerContext, &settingsapi.UpdateSettingsInput{Body: spokeapi.UpdateSettingsRequest{
		Workspaces: &spokeapi.WorkspaceSettingsUpdate{AutoAssignOnCreate: &autoAssign},
	}})

	require.NoError(err)
	require.True(hasHubDeadline, "hub settings load must carry a peer timeout deadline")
	assert.True(hubDeadline.Before(callerDeadline),
		"a committed spoke-local save must not wait on the hub past the peer timeout")
	assert.LessOrEqual(hubRemaining, 50*time.Millisecond,
		"hub settings load budget must match peer_timeout")
	require.ErrorIs(hubErr, context.DeadlineExceeded)
	require.NoError(callerContext.Err())
	assert.True(output.Body.Workspaces.AutoAssignOnCreate)
	assert.False(output.Body.ProviderSettingsLoaded)
	persisted, err := config.Load(configPath)
	require.NoError(err)
	assert.True(persisted.Workspaces.AutoAssignOnCreate)
}

func TestNodeSettingsLoadWhileFederationIsDisabled(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, _, _, _ := setupTestServerWithConfig(t)
	srv.cfg.Fleet.Enabled = false
	srv.cfg.Fleet.Role = config.FleetRoleSpoke
	srv.providerSource = &spokeapi.HubProviderSource{
		Client: providerPlaneClientFunc(func(
			context.Context, federationauth.Scope, *http.Request,
		) (*http.Response, error) {
			require.Fail("disabled federation must not request hub settings")
			return nil, nil
		}),
		Enabled: srv.streamapi.FederationEnabled,
	}

	response := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/settings", nil)

	require.Equal(http.StatusOK, response.Code, response.Body.String())
	var settings spokeapi.SettingsResponse
	require.NoError(json.NewDecoder(response.Body).Decode(&settings))
	require.False(settings.Fleet.Enabled)
	require.False(settings.ProviderSettingsLoaded,
		"a spoke without its hub's settings must not present local values as hub-owned")
}

func TestInactiveSpokeSettingsStayLocal(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, _, configPath, _ := setupTestServerWithConfigContentAndOptions(t, `
host = "127.0.0.1"
port = 8091

[api]
require_auth = true

[workspaces]
auto_assign_on_create = false

[fleet]
enabled = true
role = "spoke"
base_url = "https://spoke.example"

[fleet.hub]
node_id = "0123456789abcdef0123456789abcdef"
base_url = "https://hub.example"
`, &serverfake.MockGH{}, ServerOptions{
		HostCheckAllowLoopbackAnyPort: true,
		FederationSpokeID:             proxyTestNodeID,
	})
	require.NotNil(srv.providerSource)
	require.Nil(srv.providerSource.Client)

	response := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/settings", nil)
	require.Equal(http.StatusOK, response.Code, response.Body.String())

	autoAssign := true
	response = testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
		Workspaces: &spokeapi.WorkspaceSettingsUpdate{AutoAssignOnCreate: &autoAssign},
	})

	require.Equal(http.StatusOK, response.Code, response.Body.String())
	var settings spokeapi.SettingsResponse
	require.NoError(json.NewDecoder(response.Body).Decode(&settings))
	assert.True(settings.Workspaces.AutoAssignOnCreate)
	persisted, err := config.Load(configPath)
	require.NoError(err)
	assert.True(persisted.Workspaces.AutoAssignOnCreate)
}

func TestRoleAwareSettingsRejectFederationWriteToHubLocalPolicy(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv, _, _, _ := setupTestServerWithConfig(t)
	autoAssign := true
	ctx := federationauth.WithPrincipal(t.Context(), federationauth.Principal{
		NodeID: proxyTestNodeID,
		Scopes: map[federationauth.Scope]struct{}{
			federationauth.ScopeProviderWrite: {},
		},
	})
	_, err := srv.updateSettings(ctx, &settingsapi.UpdateSettingsInput{Body: spokeapi.UpdateSettingsRequest{
		Workspaces: &spokeapi.WorkspaceSettingsUpdate{AutoAssignOnCreate: &autoAssign},
	}})
	var statusErr huma.StatusError
	require.ErrorAs(t, err, &statusErr)
	assert.Equal(t, http.StatusForbidden, statusErr.GetStatus())
	assert.False(t, srv.cfg.Workspaces.AutoAssignOnCreate)
}

// TestReconcileNativeStackProjectionSkipsSupersededDisable covers the window
// between the swap and the projection lock. A disable that lost the race to a
// later enable must not replay: the enable has already published native
// ordering, and replaying branch inference over it would leave the projection
// disagreeing with the preference until another sync.
func TestReconcileNativeStackProjectionSkipsSupersededDisable(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	assert := assert.New(t)
	require := require.New(t)
	srv, database, _, syncer := setupTestServerWithConfigContent(t, `
sync_interval = "5m"
github_token_env = "KENN_FORGE_GITHUB_TOKEN"
host = "127.0.0.1"
port = 8091

[[repos]]
owner = "acme"
name = "widget"

[pull_requests]
prefer_github_native_stacks = true
`, &serverfake.MockGH{})
	ctx := t.Context()
	serverfake.SeedStackedPR(t, database, "acme", "widget", 10, "feat/base", "main", db.MergeRequestStateOpen, "", "")
	serverfake.SeedStackedPR(t, database, "acme", "widget", 11, "feat/tip", "feat/base", db.MergeRequestStateOpen, "", "")
	repo, err := database.GetRepoByIdentity(ctx, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widget"))
	require.NoError(err)
	require.NotNil(repo)
	now := time.Now().UTC()
	require.NoError(database.ReplaceGitHubNativeStack(ctx, db.GitHubNativeStack{
		RepoID: repo.ID, GitHubID: 9001, Number: 42, Size: 2,
		BaseRef: "main", IsOpen: true, GitHubCreatedAt: now,
		ContentFingerprint: "native", LastObservedAt: now,
		Members: []db.GitHubNativeStackMember{
			{Position: 1, PullRequestNumber: 11, State: "open", HeadRef: "feat/tip", HeadSHA: "sha11"},
			{Position: 2, PullRequestNumber: 10, State: "open", HeadRef: "feat/base", HeadSHA: "sha10"},
		},
	}))
	require.NoError(stacks.RunDetectionWithNativeStacks(ctx, database, repo.ID, []int{42}))
	client := setupTestClientWithBaseURL(t, srv, "http://127.0.0.1:8091")
	require.True(syncer.PrefersGitHubNativeStacks())

	// A disable observed the enabled value, but by the time it reaches
	// reconciliation a later enable has already won the swap.
	srv.syncevents.ReconcileGitHubNativeStackProjection(true, false)

	after, err := client.HTTP.GetPullStackWithResponse(ctx, &generated.GetPullStackRequestOptions{PathParams: &generated.GetPullStackPath{Provider: "gh", Owner: "acme", Name: "widget", Number: int64(10)}})
	require.NoError(err)
	require.NotNil(after.JSON200)
	require.NotNil(after.JSON200.Members)
	assert.Equal([]int64{11, 10}, serverfake.StackMemberNumbers(after.JSON200.Members),
		"a superseded disable must not overwrite the projection the current preference produced")
}

func TestActivitySavePreservesAndRejectsConflictingRetention(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv, _, path, syncer := setupTestServerWithConfig(t)
	// Each save rewrites the config file, so the config watcher may be
	// replacing srv.cfg concurrently.
	currentActivity := func() config.Activity {
		srv.cfgMu.Lock()
		defer srv.cfgMu.Unlock()
		return srv.cfg.Activity
	}
	response := testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", json.RawMessage(`{"sync":{"branch_retention_days":180}}`))
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	activity := currentActivity()
	activity.DefaultBranchRetentionDays = 30
	response = testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{Activity: &activity})
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "branch_retention_days")
	activity = currentActivity()
	activity.HideBots = true
	activityJSON, err := json.Marshal(activity)
	require.NoError(t, err)
	var activityRequest map[string]any
	require.NoError(t, json.Unmarshal(activityJSON, &activityRequest))
	delete(activityRequest, "default_branch_retention_days")
	response = testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", map[string]any{"activity": activityRequest})
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, 180, currentActivity().DefaultBranchRetentionDays)
	require.True(t, currentActivity().HideBots)
	reloaded, err := config.Load(path)
	require.NoError(t, err)
	require.Equal(t, 180, reloaded.Activity.DefaultBranchRetentionDays)
	retention, _ := syncer.BranchActivityLimits()
	require.Equal(t, 180*24*time.Hour, retention)
	unwritablePath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.Mkdir(unwritablePath, 0o755))
	// The config watcher reads cfgPath under configReloadMu.
	srv.configReloadMu.Lock()
	srv.cfgPath = unwritablePath
	srv.configReloadMu.Unlock()
	response = testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", json.RawMessage(`{"sync":{"branch_retention_days":30}}`))
	require.Equal(t, http.StatusInternalServerError, response.Code, response.Body.String())
	retention, _ = syncer.BranchActivityLimits()
	require.Equal(t, 180*24*time.Hour, retention)
	require.Equal(t, 180, currentActivity().DefaultBranchRetentionDays)
}

func TestSettingsCadenceAndNotifications(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	cases := []struct {
		name  string
		body  string
		check func(*testing.T, spokeapi.SettingsResponse, *config.Config)
	}{
		{"sync", `{"sync":{"interval":"15m"}}`, func(t *testing.T, r spokeapi.SettingsResponse, c *config.Config) {
			t.Helper()
			require.Equal(t, "15m", c.SyncInterval)
			require.True(t, r.Sync.RestartRequired)
			require.False(t, r.Notifications.RestartRequired)
		}},
		{"notifications", `{"notifications":{"mode":"off"}}`, func(t *testing.T, r spokeapi.SettingsResponse, c *config.Config) {
			t.Helper()
			require.False(t, c.NotificationPollingEnabled())
			require.Equal(t, "off", r.Notifications.Mode)
			require.True(t, r.Notifications.RestartRequired)
			require.False(t, r.Sync.RestartRequired)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _, path, _ := setupTestServerWithConfig(t)
			response := testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", json.RawMessage(tc.body))
			require.Equal(t, http.StatusOK, response.Code, response.Body.String())
			var result spokeapi.SettingsResponse
			require.NoError(t, json.NewDecoder(response.Body).Decode(&result))
			cfg, err := config.Load(path)
			require.NoError(t, err)
			tc.check(t, result, cfg)
		})
	}
}

func TestSpokeForwardsSyncBudgetRetentionAndNotificationMode(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)
	srv, _, _, _ := setupTestServerWithConfigContent(t, `
host = "127.0.0.1"
port = 8091
`, &serverfake.MockGH{})
	srv.syncer = nil
	srv.cfg.Fleet.Enabled = true
	srv.fleetEnabledAtBoot = true
	hubSettings := spokeapi.ProviderSettingsResponse{
		Repos: []ghclient.ConfiguredRepoStatus{}, RepoPresets: []config.RepoPreset{},
		RepositoryObservations: []spokeapi.ProviderRepositoryObservation{},
		Sync:                   spokeapi.SyncSettingsResponse{BudgetPerHour: 2400},
	}
	var forwarded syncevents.ProviderSettingsUpdate
	var forwardedBody map[string]json.RawMessage
	srv.providerSource = &spokeapi.HubProviderSource{
		Client: providerPlaneClientFunc(func(
			_ context.Context, _ federationauth.Scope, request *http.Request,
		) (*http.Response, error) {
			if request.Method == http.MethodPut {
				body, err := io.ReadAll(request.Body)
				require.NoError(err)
				require.NoError(json.Unmarshal(body, &forwarded))
				require.NoError(json.Unmarshal(body, &forwardedBody))
				if forwarded.Sync != nil && forwarded.Sync.BudgetPerHour != nil {
					hubSettings.Sync.BudgetPerHour = *forwarded.Sync.BudgetPerHour
				}
			}
			encoded, err := json.Marshal(hubSettings)
			require.NoError(err)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(encoded)),
				Request:    request,
			}, nil
		}),
	}

	response := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/settings", nil)
	require.Equal(http.StatusOK, response.Code, response.Body.String())
	var settings spokeapi.SettingsResponse
	require.NoError(json.NewDecoder(response.Body).Decode(&settings))
	assert.Equal(2400, settings.Sync.BudgetPerHour)

	budget := 1800
	response = testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
		Sync: &spokeapi.SyncSettingsUpdate{BudgetPerHour: &budget},
	})
	require.Equal(http.StatusOK, response.Code, response.Body.String())
	require.NotNil(forwarded.Sync)
	require.NotNil(forwarded.Sync.BudgetPerHour)
	assert.Equal(1800, *forwarded.Sync.BudgetPerHour)
	require.NoError(json.NewDecoder(response.Body).Decode(&settings))
	assert.Equal(1800, settings.Sync.BudgetPerHour)

	interval, mode, retention := "15m", "off", 180
	response = testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{
		Sync: &spokeapi.SyncSettingsUpdate{Interval: &interval, BranchRetentionDays: &retention}, Notifications: &spokeapi.NotificationsSettingsUpdate{Mode: &mode},
	})
	require.Equal(http.StatusOK, response.Code, response.Body.String())
	require.Equal(interval, *forwarded.Sync.Interval)
	require.Equal(retention, *forwarded.Sync.BranchRetentionDays)
	require.Equal(mode, *forwarded.Notifications.Mode)

	activity := srv.cfg.Activity
	activity.DefaultBranchRetentionDays = 180
	activity.HideBots = true
	response = testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{Activity: &activity})
	require.Equal(http.StatusOK, response.Code, response.Body.String())
	var forwardedActivity map[string]json.RawMessage
	require.NoError(json.Unmarshal(forwardedBody["activity"], &forwardedActivity))
	assert.JSONEq("true", string(forwardedActivity["hide_bots"]))
	assert.JSONEq("180", string(forwardedActivity["default_branch_retention_days"]))
}

func TestHubAppliesSyncBudgetFromSpoke(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	srv, _, configPath, _ := setupTestServerWithConfig(t)
	srv.syncer = nil
	ctx := federationauth.WithPrincipal(t.Context(), federationauth.Principal{
		NodeID: proxyTestNodeID,
		Scopes: map[federationauth.Scope]struct{}{federationauth.ScopeProviderWrite: {}},
	})
	budget := 1800

	output, err := srv.federationUpdateProviderSettings(ctx, &syncevents.FederationUpdateProviderSettingsInput{
		Body: syncevents.ProviderSettingsUpdate{Sync: &spokeapi.SyncSettingsUpdate{BudgetPerHour: &budget}},
	})

	require.NoError(err)
	require.Equal(1800, output.Body.Sync.BudgetPerHour)
	persisted, err := config.Load(configPath)
	require.NoError(err)
	require.Equal(1800, persisted.SyncBudgetPerHour)
	activity := persisted.Activity
	activity.HideBots = true
	output, err = srv.federationUpdateProviderSettings(ctx, &syncevents.FederationUpdateProviderSettingsInput{Body: syncevents.ProviderSettingsUpdate{Activity: &activity}})
	require.NoError(err)
	require.True(output.Body.Activity.HideBots)
	require.Equal(persisted.Activity.DefaultBranchRetentionDays, output.Body.Activity.DefaultBranchRetentionDays)
	activity.DefaultBranchRetentionDays = 30
	_, err = srv.federationUpdateProviderSettings(ctx, &syncevents.FederationUpdateProviderSettingsInput{Body: syncevents.ProviderSettingsUpdate{Activity: &activity}})
	require.Error(err)
}

func TestSettingsRestart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   string
		status int
		calls  int
	}{
		{"invalid config", "invalid", http.StatusConflict, 0},
		{"busy MCP port", "mcp", http.StatusConflict, 0},
		{"busy main port", "main", http.StatusConflict, 0},
		{"narrow owned wildcard", "narrow", http.StatusAccepted, 1},
		{"widen with conflicting listener", "widen", http.StatusConflict, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			opts := ServerOptions{HostCheckAllowLoopbackAnyPort: true, OwnedAddrs: []string{"127.0.0.1:8091"}, Restart: func() { calls++ }}
			var listener net.Listener
			if tc.kind == "mcp" || tc.kind == "main" || tc.kind == "narrow" || tc.kind == "widen" {
				host := "127.0.0.1"
				if tc.kind == "narrow" {
					host = "0.0.0.0"
				}
				var err error
				listener, err = (&net.ListenConfig{}).Listen(t.Context(), "tcp4", net.JoinHostPort(host, "0"))
				require.NoError(t, err)
				t.Cleanup(func() { _ = listener.Close() })
				if tc.kind == "narrow" || tc.kind == "widen" {
					opts.OwnedAddrs = []string{listener.Addr().String()}
				}
				if tc.kind == "widen" {
					other, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", net.JoinHostPort("127.0.0.2", strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)))
					if err != nil {
						t.Skipf("second loopback address unavailable: %v", err)
					}
					t.Cleanup(func() { _ = other.Close() })
				}
			}
			srv, _, cfgPath, _ := setupTestServerWithConfigContentAndOptions(t, serverfake.DefaultTestConfigContent, &serverfake.MockGH{}, opts)
			content, err := os.ReadFile(cfgPath)
			require.NoError(t, err)
			switch tc.kind {
			case "invalid":
				content = []byte("port = = [\n")
			case "mcp":
				content = append(content, fmt.Sprintf("\n[mcp]\nenabled = true\nport = %d\n", listener.Addr().(*net.TCPAddr).Port)...)
			case "main", "narrow", "widen":
				content = []byte(strings.Replace(string(content), "port = 8091", fmt.Sprintf("port = %d", listener.Addr().(*net.TCPAddr).Port), 1))
				if tc.kind == "widen" {
					content = []byte(strings.Replace(string(content), "127.0.0.1", "0.0.0.0", 1))
					content = append(content, "\n[api]\nrequire_auth = true\n"...)
				}
			}
			require.NoError(t, os.WriteFile(cfgPath, content, 0o600))
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1/api/v1/settings/restart", nil))
			assert.Equal(t, tc.status, rec.Code, rec.Body.String())
			assert.Equal(t, tc.calls, calls)
		})
	}
}

func TestOverlapsOwnedListener(t *testing.T) {
	for _, tc := range []struct {
		owned, candidate string
		want             bool
	}{
		{"127.0.0.1:8091", "0.0.0.0:8091", false},
		{"0.0.0.0:8091", "127.0.0.1:8091", true},
		{"127.0.0.1:8091", "127.0.0.1:8092", false},
		{"[::]:8091", "[::1]:8091", true},
	} {
		t.Run(tc.owned+"/"+tc.candidate, func(t *testing.T) {
			assert.Equal(t, tc.want, overlapsOwnedListener(tc.candidate, []string{tc.owned}))
		})
	}
}

func TestWorkspacesDisabled(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	srv, _, path, _ := setupTestServerWithConfigContentAndOptions(t, serverfake.DefaultTestConfigContent+`
[workspaces]
enabled = false
[[agents]]
key = "sample"
label = "Example"
command = ["example-agent"]
[[quick_actions]]
label = "Review"
agent = "sample"
prompt = "Review this change"
`, &serverfake.MockGH{}, ServerOptions{WorktreeDir: t.TempDir()})
	require.Nil(t, srv.runtime)
	require.Nil(t, srv.workspaces)
	for _, route := range []string{
		"/api/v1/workspaces", "/api/v1/runtime/sessions", "/api/v1/kata/workspaces",
		"/api/v1/repo/github/acme/widget/workspaces", "/api/v1/issues/github/acme/widget/1/workspace",
		"/api/v1/fleet/hosts/remote/workspaces", "/api/v1/devboxes/remote/workspaces",
		"/api/v1/settings/agents/test-acp", "/api/v1/settings/agents/acp-options",
	} {
		rr := testutil.DoJSON(t, srv, http.MethodPost, route, map[string]any{})
		assert.Equal(t, http.StatusNotFound, rr.Code, "%s: %s", route, rr.Body.String())
	}
	for _, route := range []string{"/api/v1/workspaces", "/ws/v1/workspaces/example/terminal", "/api/t3code/"} {
		rr := testutil.DoJSON(t, srv, http.MethodGet, route, nil)
		assert.Equal(t, http.StatusNotFound, rr.Code, "%s: %s", route, rr.Body.String())
	}
	for _, route := range []string{"/api/v1/pulls/github/acme/widget/1/merge", "/api/v1/pulls/github/acme/widget/1/merge/deferred"} {
		rr := testutil.DoJSON(t, srv, http.MethodPost, route, map[string]any{
			"method": "squash", "commit_title": "", "commit_message": "", "delete_workspace_id": "example",
		})
		assert.Equal(t, http.StatusForbidden, rr.Code, "%s: %s", route, rr.Body.String())
	}
	enable := testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", map[string]any{
		"workspaces": map[string]any{"enabled": true},
	})
	assert.Equal(t, http.StatusUnprocessableEntity, enable.Code, enable.Body.String())
	for key, value := range map[string]any{
		"agents": []any{}, "quick_actions": []any{}, "acp": map[string]any{"font_size": 15},
		"workspaces": map[string]any{"adopt_external_agents": true}, "terminal": srv.cfg.Terminal,
	} {
		rr := testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", map[string]any{key: value, "airplane_mode": true})
		assert.Equal(t, http.StatusForbidden, rr.Code, "%s: %s", key, rr.Body.String())
	}
	modes := config.DefaultModeVisibility()
	modes.Actions = new(true)
	rr := testutil.DoJSON(t, srv, http.MethodPut, "/api/v1/settings", spokeapi.UpdateSettingsRequest{Modes: &modes})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var settings spokeapi.SettingsResponse
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&settings))
	assert.False(t, settings.AirplaneMode)
	assert.True(t, *settings.Modes.Actions)
	assert.False(t, *settings.Modes.Workspaces)
	assert.True(t, settings.Workspaces.Disabled())
	assert.Empty(t, settings.Agents)
	assert.Empty(t, settings.QuickActions)
	assert.Empty(t, settings.LaunchTargets)
	cfg, err := config.Load(path)
	require.NoError(t, err)
	require.True(t, cfg.Workspaces.Disabled())
	require.Len(t, cfg.Agents, 1)
	assert.Equal(t, []string{"example-agent"}, cfg.Agents[0].Command)
	require.Len(t, cfg.QuickActions, 1)
	assert.Equal(t, "Review this change", cfg.QuickActions[0].Prompt)

	cfg.Workspaces.Enabled = new(true)
	require.NoError(t, cfg.Save(path))
	change := srv.configreload.ApplyConfigChange(t.Context())
	require.True(t, change.Valid)
	require.True(t, change.RestartRequired)
	rr = testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/settings/local", nil)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var pending spokeapi.SettingsResponse
	require.NoError(t, json.NewDecoder(rr.Body).Decode(&pending))
	assert.True(t, pending.Workspaces.Disabled())
}
