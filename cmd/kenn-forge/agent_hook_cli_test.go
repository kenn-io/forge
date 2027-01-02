package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/kit/agenthook"
	"go.kenn.io/kit/agentsetup"
)

func isolateAgentHookConfigEnvironment(t *testing.T) {
	t.Helper()
	for _, profile := range agenthook.Profiles() {
		if profile.ConfigEnvironment != "" {
			t.Setenv(profile.ConfigEnvironment, "")
		}
	}
}

func TestAgentHookRunRelaysLifecyclePayloadToDaemon(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var receivedPath, receivedRuntimeKey, receivedAuthorization string
	var receivedPayload []byte
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedPath = r.URL.Path
		receivedRuntimeKey = r.Header.Get("X-Kenn-Forge-Runtime-Session-Key")
		receivedAuthorization = r.Header.Get("Authorization")
		var err error
		receivedPayload, err = io.ReadAll(r.Body)
		assert.NoError(err)
		w.Header().Set("Content-Type", "application/json")
		_, err = io.WriteString(w, `{"hook_output":{"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":"generated workspace context"}}}`)
		assert.NoError(err)
	}))
	t.Cleanup(daemon.Close)
	dataDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(os.WriteFile(
		configPath,
		fmt.Appendf(nil, "data_dir = %q\n", filepath.ToSlash(dataDir)),
		0o600,
	))
	token, err := runtimelock.EnsureAuthToken(dataDir)
	require.NoError(err)
	lock, err := runtimelock.Acquire(t.Context(), dataDir)
	require.NoError(err)
	t.Cleanup(func() { _ = lock.Release() })
	require.NoError(lock.WriteMetadata(runtimelock.Metadata{
		ListenAddr:  strings.TrimPrefix(daemon.URL, "http://"),
		TokenPath:   runtimelock.AuthTokenPath(dataDir),
		RequireAuth: true,
	}))
	t.Setenv(agentactivity.RuntimeSessionKeyEnv, "runtime-1")
	payload := `{"session_id":"agent-1","cwd":"/tmp/worktree","hook_event_name":"SessionStart","source":"startup"}`
	var stdout bytes.Buffer

	require.NoError(runAgentHookCLI([]string{
		"run", "--agent", "claude", "--config", configPath,
		"--source", "kenn-forge-agent-activity",
	}, strings.NewReader(payload), &stdout))

	var output struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	require.NoError(json.Unmarshal(stdout.Bytes(), &output))
	assert.Equal("SessionStart", output.HookSpecificOutput.HookEventName)
	assert.Equal("generated workspace context", output.HookSpecificOutput.AdditionalContext)
	assert.Equal("/api/v1/agent-hooks/claude", receivedPath)
	assert.Equal("runtime-1", receivedRuntimeKey)
	assert.Equal("Bearer "+token, receivedAuthorization)
	assert.JSONEq(payload, string(receivedPayload))
}

// The relay must not round a large integer, or calls one apart would reach the
// daemon looking the same.
func TestAgentHookRunKeepsLargeToolInputNumbersExact(t *testing.T) {
	require := require.New(t)
	var received []byte
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		received, err = io.ReadAll(r.Body)
		assert.NoError(t, err)
		w.Header().Set("Content-Type", "application/json")
		_, err = io.WriteString(w, `{}`)
		assert.NoError(t, err)
	}))
	t.Cleanup(daemon.Close)
	dataDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(os.WriteFile(configPath, fmt.Appendf(nil, "data_dir = %q\n", filepath.ToSlash(dataDir)), 0o600))
	lock, err := runtimelock.Acquire(t.Context(), dataDir)
	require.NoError(err)
	t.Cleanup(func() { _ = lock.Release() })
	require.NoError(lock.WriteMetadata(runtimelock.Metadata{ListenAddr: strings.TrimPrefix(daemon.URL, "http://")}))
	t.Setenv(agentactivity.RuntimeSessionKeyEnv, "runtime-1")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	t.Setenv("ROBOREV_AGENT_HOOK_SUPPRESS", "")
	payload := `{"session_id":"agent-1","cwd":"/tmp/worktree","hook_event_name":"PermissionRequest",` +
		`"tool_name":"mcp__db__delete","tool_input":{"id":9007199254740993}}`

	require.NoError(runAgentHookCLI([]string{
		"run", "--agent", "claude", "--config", configPath, "--source", "kenn-forge-agent-activity",
	}, strings.NewReader(payload), io.Discard))

	assert.Contains(t, string(received), `"id":9007199254740993`)
}

func TestAgentHookRunStaysQuietInsideRoborevAgents(t *testing.T) {
	var requests int
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		_, err := io.WriteString(w, `{"hook_output":{"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":"workspace context"}}}`)
		assert.NoError(t, err)
	}))
	t.Cleanup(daemon.Close)
	dataDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(
		configPath,
		fmt.Appendf(nil, "data_dir = %q\n", filepath.ToSlash(dataDir)),
		0o600,
	))
	lock, err := runtimelock.Acquire(t.Context(), dataDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = lock.Release() })
	require.NoError(t, lock.WriteMetadata(runtimelock.Metadata{
		ListenAddr: strings.TrimPrefix(daemon.URL, "http://"),
	}))

	claudePayload := `{"session_id":"review-1","cwd":"/tmp/worktree","hook_event_name":"SessionStart","source":"startup"}`
	geminiPayload := `{"session_id":"review-2","cwd":"/tmp/worktree","hook_event_name":"BeforeTool","tool_name":"run_shell_command","tool_input":{"command":"true"}}`

	t.Run("ROBOREV_AGENT_HOOK_SUPPRESS suppresses every agent hook", func(t *testing.T) {
		requests = 0
		t.Setenv("ROBOREV_AGENT_HOOK_SUPPRESS", "1")
		t.Setenv("CLAUDE_CODE_ENTRYPOINT", "")
		t.Setenv(agentactivity.RuntimeSessionKeyEnv, "runtime-1")

		for _, tc := range []struct {
			agent, payload string
		}{
			{agent: "claude", payload: claudePayload},
			{agent: "gemini", payload: geminiPayload},
		} {
			var stdout bytes.Buffer
			require.NoError(t, runAgentHookCLI([]string{
				"run", "--agent", tc.agent, "--config", configPath,
				"--source", "kenn-forge-agent-activity",
			}, strings.NewReader(tc.payload), &stdout))
			assert.JSONEq(t, `{}`, stdout.String())
		}
		assert.Zero(t, requests, "roborev-launched agent hooks must not reach the daemon")
	})

	t.Run("CLAUDE_CODE_ENTRYPOINT=roborev suppresses Claude hooks", func(t *testing.T) {
		requests = 0
		t.Setenv("ROBOREV_AGENT_HOOK_SUPPRESS", "")
		t.Setenv("CLAUDE_CODE_ENTRYPOINT", "roborev")
		t.Setenv(agentactivity.RuntimeSessionKeyEnv, "")

		var stdout bytes.Buffer
		require.NoError(t, runAgentHookCLI([]string{
			"run", "--agent", "claude", "--config", configPath,
			"--source", "kenn-forge-agent-activity",
		}, strings.NewReader(claudePayload), &stdout))
		assert.JSONEq(t, `{}`, stdout.String())
		assert.Zero(t, requests, "Claude sessions started with CLAUDE_CODE_ENTRYPOINT=roborev must not reach the daemon")
	})

	t.Run("interactive Claude sessions still relay to the daemon", func(t *testing.T) {
		requests = 0
		t.Setenv("ROBOREV_AGENT_HOOK_SUPPRESS", "")
		t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
		t.Setenv(agentactivity.RuntimeSessionKeyEnv, "")

		var stdout bytes.Buffer
		require.NoError(t, runAgentHookCLI([]string{
			"run", "--agent", "claude", "--config", configPath,
			"--source", "kenn-forge-agent-activity",
		}, strings.NewReader(claudePayload), &stdout))
		assert.Contains(t, stdout.String(), "workspace context")
		assert.Equal(t, 1, requests)
	})
}

func TestAgentHookReportsWhatOnlyTheHookCanSeeAboutAnExternalAgent(t *testing.T) {
	t.Setenv("HERDR_PANE_ID", "w1:p1")
	t.Setenv("HERDR_SOCKET_PATH", "/run/herdr.sock")
	t.Setenv("T3CODE_THREAD_ID", "mcp:5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90")
	t.Run("an agent Forge launched reports nothing extra", func(t *testing.T) {
		t.Setenv(agentactivity.RuntimeSessionKeyEnv, "runtime-1")
		header := http.Header{}
		setExternalAgentHeaders(header)
		assert.Empty(t, header)
	})
	t.Run("an agent in a Herdr pane names the pane and its server", func(t *testing.T) {
		t.Setenv(agentactivity.RuntimeSessionKeyEnv, "")
		header := http.Header{}
		setExternalAgentHeaders(header)
		assert.Equal(t, "w1:p1", header.Get("X-Kenn-Forge-Herdr-Pane"))
		assert.Equal(t, "/run/herdr.sock", header.Get("X-Kenn-Forge-Herdr-Socket"))
	})
	t.Run("an agent in a T3 Code thread names the thread", func(t *testing.T) {
		t.Setenv(agentactivity.RuntimeSessionKeyEnv, "")
		header := http.Header{}
		setExternalAgentHeaders(header)
		assert.Equal(t, "mcp:5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90", header.Get("X-Kenn-Forge-T3code-Thread"))
	})
}

func TestAgentHookRunRelaysLifecyclePayload(t *testing.T) {
	const interrupt = `{"session_id":"codex-1","cwd":"/tmp/worktree","turn_id":"turn-1","hook_event_name":"Interrupt"}`
	for _, tc := range []struct {
		agent, payload, want string
	}{
		{
			agent: "gemini",
			payload: `{
  "session_id":"gemini-1",
  "cwd":"/tmp/worktree",
  "hook_event_name":"BeforeTool",
  "tool_name":"run_shell_command",
  "tool_input":{"command":"true"}
}`,
			want: `{
  "session_id":"gemini-1",
  "cwd":"/tmp/worktree",
  "hook_event_name":"PreToolUse",
  "tool_name":"Bash",
  "tool_input":{"command":"true"}
}`,
		},
		{agent: "codex", payload: interrupt, want: interrupt},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			var receivedPath string
			var receivedPayload []byte
			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				receivedPath = r.URL.Path
				var err error
				receivedPayload, err = io.ReadAll(r.Body)
				assert.NoError(err)
				w.Header().Set("Content-Type", "application/json")
				_, err = io.WriteString(w, `{}`)
				assert.NoError(err)
			}))
			t.Cleanup(daemon.Close)
			dataDir := t.TempDir()
			configPath := filepath.Join(t.TempDir(), "config.toml")
			require.NoError(os.WriteFile(
				configPath,
				fmt.Appendf(nil, "data_dir = %q\n", filepath.ToSlash(dataDir)),
				0o600,
			))
			lock, err := runtimelock.Acquire(t.Context(), dataDir)
			require.NoError(err)
			t.Cleanup(func() { _ = lock.Release() })
			require.NoError(lock.WriteMetadata(runtimelock.Metadata{
				ListenAddr: strings.TrimPrefix(daemon.URL, "http://"),
			}))
			var stdout bytes.Buffer

			require.NoError(runAgentHookCLI([]string{
				"run", "--agent", tc.agent, "--config", configPath,
				"--source", "kenn-forge-agent-activity",
			}, strings.NewReader(tc.payload), &stdout))

			assert.Equal("/api/v1/agent-hooks/"+tc.agent, receivedPath)
			assert.JSONEq(`{}`, stdout.String())
			assert.JSONEq(tc.want, string(receivedPayload))
		})
	}
}

func TestAgentHookInstallDefaultsToEveryKitProfile(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LOCALAPPDATA", home)
	t.Setenv("USERPROFILE", home)
	isolateAgentHookConfigEnvironment(t)
	configPath := filepath.Join(home, "forge.toml")
	require.NoError(os.WriteFile(
		configPath,
		fmt.Appendf(nil, "data_dir = %q\n", filepath.Join(home, "data")),
		0o600,
	))
	var output bytes.Buffer

	require.NoError(runAgentHookInstall("install", []string{
		"--config", configPath,
		"--binary", "/opt/kenn-forge",
	}, &output))

	for _, profile := range agenthook.Profiles() {
		plan, err := agenthook.PlanUninstall(profile.Agent, agenthook.InstallOptions{Marker: agentHookMarker})
		require.NoError(err)
		assert.True(plan.Changed, "%s hooks should carry the kenn-forge marker", profile.Agent)
		plan, err = agenthook.PlanUninstall(profile.Agent, agenthook.InstallOptions{
			Marker:         "--agent " + string(profile.Agent),
			ReplaceForeign: true,
		})
		require.NoError(err)
		assert.True(plan.Changed, "%s hooks should route to their own agent", profile.Agent)
		assert.Contains(output.String(), "Installed kenn-forge "+profile.DisplayName+" hooks")
	}
}

func TestAgentHookInstallRejectsInvalidConfig(t *testing.T) {
	for _, tc := range []struct {
		name, contents, env  string
		missing, defaultPath bool
	}{
		{name: "relative data directory", contents: "data_dir = 'relative-data'\n"},
		{name: "missing custom config", missing: true},
		{name: "relative environment without config", missing: true, defaultPath: true, env: "relative-data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("KENN_FORGE_HOME", dir)
			t.Setenv("CODEX_HOME", filepath.Join(dir, "codex"))
			t.Setenv("KENN_FORGE_DATA_DIR", tc.env)
			if tc.env == "" {
				require.NoError(t, os.Unsetenv("KENN_FORGE_DATA_DIR"))
			}
			configPath := filepath.Join(dir, "custom.toml")
			if tc.defaultPath {
				configPath = config.DefaultConfigPath()
			}
			if !tc.missing {
				require.NoError(t, os.WriteFile(configPath, []byte(tc.contents), 0o600))
			}
			err := runAgentHookInstall("install", []string{"--config", configPath, "--agent", "codex", "--binary", "/opt/kenn-forge"}, io.Discard)
			if tc.missing && !tc.defaultPath {
				require.ErrorIs(t, err, os.ErrNotExist)
			} else {
				require.ErrorContains(t, err, "absolute data_dir")
			}
			err = runAgentHookInstall("status", []string{"--config", configPath, "--agent", "codex", "--binary", "/opt/kenn-forge"}, io.Discard)
			if tc.missing && !tc.defaultPath {
				require.ErrorIs(t, err, os.ErrNotExist)
			} else {
				require.ErrorContains(t, err, "absolute data_dir")
			}
			assert.NoFileExists(t, filepath.Join(dir, "codex", "hooks.json"))
		})
	}
}

func TestAgentHookRunIgnoresMalformedHookFlags(t *testing.T) {
	var stdout bytes.Buffer

	err := runAgentHookCLI(
		[]string{"run", "--not-a-hook-flag"},
		strings.NewReader(`{"hook_event_name":"SessionStart"}`),
		&stdout,
	)

	require.NoError(t, err)
	assert.Empty(t, stdout.String())
}

func TestAgentHookRunFailsOpenForMalformedPayload(t *testing.T) {
	var stdout bytes.Buffer

	err := runAgentHookCLI(
		[]string{
			"run", "--agent", "claude", "--source", "kenn-forge-agent-activity",
		},
		strings.NewReader(`not json`),
		&stdout,
	)

	require.NoError(t, err)
	assert.Empty(t, stdout.String())
}

func TestAgentHookSessionEndReportsDaemonFailure(t *testing.T) { //nolint:tparallel // subtests change the shared HTTP server response before the final unreachable-daemon check.
	t.Parallel()
	var mu sync.Mutex
	var status int
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.WriteHeader(status)
		_, err := io.WriteString(w, body)
		assert.NoError(t, err)
	}))
	t.Cleanup(server.Close)
	configPath := archiveCLITestConfig(t, server.URL, "", "test-token")
	receive := func(event string) error {
		input := `{"session_id":"chat","hook_event_name":"` + event +
			`","source":"startup","reason":"prompt_input_exit"}`
		return receiveAgentHook(
			t.Context(), "claude", configPath, agentHookSource, strings.NewReader(input), io.Discard,
		)
	}
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		wantErr []string
	}{
		{
			name:   "server failure",
			status: http.StatusInternalServerError,
			body:   `{"detail":"record agent hook activity: remove D:\\activity\\report.json: access denied"}`,
			wantErr: []string{
				"500 Internal Server Error",
				`remove D:\activity\report.json: access denied`,
			},
		},
		{
			name:   "unavailable",
			status: http.StatusServiceUnavailable,
			body:   `{"detail":"daemon restarting"}`,
		},
		{
			name:    "unparseable body",
			status:  http.StatusInternalServerError,
			body:    "invalid",
			wantErr: []string{"500 Internal Server Error"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			mu.Lock()
			status, body = tc.status, tc.body
			mu.Unlock()
			err := receive("SessionEnd")
			if tc.wantErr == nil {
				require.NoError(err)
			} else {
				require.ErrorIs(err, errAgentHookResponse)
				for _, want := range tc.wantErr {
					require.ErrorContains(err, want)
				}
			}
			require.NoError(receive("SessionStart"), "only SessionEnd reports daemon failures")
		})
	}
	server.Close()
	require.NoError(t, receive("SessionEnd"), "an unreachable daemon must not fail the hook")
}

func TestSetupHookKeepsSelectedHome(t *testing.T) {
	for _, tc := range []struct {
		name, installHome, dataDir            string
		missingConfig, fileData, customConfig bool
	}{
		{name: "custom home", installHome: "custom"},
		{name: "override before config exists", installHome: "custom", dataDir: "override", missingConfig: true},
		{name: "override with file data directory", dataDir: "override", fileData: true, customConfig: true},
		{name: "file data directory", fileData: true, customConfig: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := setupAgentTest(t, "/tmp/unused")
			t.Setenv("KENN_FORGE_DATA_DIR", "")
			require.NoError(t, os.Unsetenv("KENN_FORGE_DATA_DIR"))
			if tc.installHome == "" {
				t.Setenv("KENN_FORGE_HOME", "")
			}
			forgeHome := config.DefaultDataDir()
			if tc.fileData && tc.dataDir == "" {
				forgeHome = filepath.Join(home, "file-selected")
			}
			if tc.dataDir != "" {
				forgeHome = filepath.Join(home, tc.dataDir)
				t.Setenv("KENN_FORGE_DATA_DIR", forgeHome)
			}
			configPath := config.DefaultConfigPath()
			if tc.customConfig {
				configPath = filepath.Join(home, "custom.toml")
			}
			require.NoError(t, os.MkdirAll(forgeHome, 0o700))
			fileData := ""
			if tc.fileData {
				fileDir := forgeHome
				if tc.dataDir != "" {
					fileDir = filepath.Join(home, "file-data")
				}
				fileData = fmt.Sprintf("data_dir = %q\n", fileDir)
			}
			require.NoError(t, os.WriteFile(configPath, []byte(fileData), 0o600))
			if tc.missingConfig {
				require.NoError(t, os.Remove(configPath))
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
				_, _ = io.WriteString(w, `{"hook_output":{"hookSpecificOutput":{"additionalContext":"delivered"}}}`)
			}))
			t.Cleanup(server.Close)
			lock, err := runtimelock.Acquire(t.Context(), forgeHome)
			require.NoError(t, err)
			t.Cleanup(func() { _ = lock.Release() })
			require.NoError(t, lock.WriteMetadata(runtimelock.Metadata{PID: os.Getpid(), ListenAddr: strings.TrimPrefix(server.URL, "http://")}))
			require.NoError(t, os.WriteFile(filepath.Join(forgeHome, "auth_token"), []byte("test-token"), 0o600))
			exe, err := os.Executable()
			require.NoError(t, err)
			wrapper := filepath.Join(home, "hook-wrapper")
			require.NoError(t, os.WriteFile(wrapper, fmt.Appendf(nil, "#!/bin/sh\nGO_WANT_HELPER_PROCESS=1 exec %q -test.run=^TestSetupHookHelper$ -- \"$@\"\n", exe), 0o700))
			require.NoError(t, installAgentHooks("install", configPath, "claude", wrapper, false, false, io.Discard))
			if tc.missingConfig {
				require.NoError(t, os.WriteFile(configPath, []byte(""), 0o600))
			}
			data, err := os.ReadFile(filepath.Join(home, "claude", "settings.json"))
			require.NoError(t, err)
			var settings struct {
				Hooks map[string][]struct {
					Hooks []struct {
						Command string `json:"command"`
					} `json:"hooks"`
				} `json:"hooks"`
			}
			require.NoError(t, json.Unmarshal(data, &settings))
			require.NotEmpty(t, settings.Hooks["SessionStart"])
			require.NotEmpty(t, settings.Hooks["Interrupt"])
			command := settings.Hooks["SessionStart"][0].Hooks[0].Command
			t.Setenv("KENN_FORGE_DATA_DIR", filepath.Join(home, "later-override"))
			t.Setenv("KENN_FORGE_HOME", "")
			cmd := procutil.CommandContext(t.Context(), "/bin/sh", "-c", command)
			cmd.Stdin = strings.NewReader(`{"session_id":"a","cwd":"/tmp","hook_event_name":"SessionStart","source":"startup"}`)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			assert.Contains(t, string(out), "delivered")
		})
	}
}

func TestAgentHookCodexNames(t *testing.T) {
	home := setupAgentTest(t, t.TempDir())
	path := filepath.Join(home, "codex", "hooks.json")
	configPath := config.DefaultConfigPath()
	const binary = "/usr/bin/kenn-forge"
	install := func() {
		t.Helper()
		require.NoError(t, installAgentHooks("install", configPath, "codex", binary, false, false, io.Discard))
	}
	install()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var settings struct {
		Hooks map[string][]struct {
			Hooks []map[string]any `json:"hooks"`
		} `json:"hooks"`
	}
	require.NoError(t, json.Unmarshal(data, &settings))
	for event, name := range map[string]string{
		"SessionStart":      "Forge session start",
		"UserPromptSubmit":  "Forge prompt submit",
		"PreToolUse":        "Forge before tool use",
		"PostToolUse":       "Forge after tool use",
		"PermissionRequest": "Forge permission request",
		"Stop":              "Forge stop",
		"Interrupt":         "Forge interrupt",
		"SessionEnd":        "Forge session end",
	} {
		groups := settings.Hooks[event]
		require.Len(t, groups, 1, event)
		require.Len(t, groups[0].Hooks, 1, event)
		assert.Equal(t, name, groups[0].Hooks[0]["statusMessage"], event)
	}

	custom := bytes.Replace(data, []byte("Forge stop"), []byte("My stop hook"), 1)
	require.Contains(t, string(custom), "My stop hook")
	require.NoError(t, os.WriteFile(path, custom, 0o600))
	var out bytes.Buffer
	require.NoError(t, agentHookStatus(configPath, "codex", binary, &out))
	assert.Contains(t, out.String(), "registration current")
	install()
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.JSONEq(t, string(custom), string(after))
}

func TestSetupHookStableAfterConfigCreation(t *testing.T) {
	home := setupAgentTest(t, "/tmp/unused")
	dataDir := filepath.Join(home, "data")
	require.NoError(t, os.Mkdir(dataDir, 0o700))
	alias := filepath.Join(home, "alias")
	if err := os.Symlink(dataDir, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	t.Setenv("KENN_FORGE_HOME", alias)
	require.NoError(t, os.Unsetenv("KENN_FORGE_DATA_DIR"))
	configPath := config.DefaultConfigPath()
	require.NoError(t, installAgentHooks("install", configPath, "codex", "/usr/bin/kenn-forge", false, false, io.Discard))
	hooksPath := filepath.Join(home, "codex", "hooks.json")
	before, err := os.ReadFile(hooksPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(configPath, []byte(""), 0o600))
	require.NoError(t, installAgentHooks("install", configPath, "codex", "/usr/bin/kenn-forge", false, false, io.Discard))
	after, err := os.ReadFile(hooksPath)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestSetupHookBeforeFirstStartInvalidEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name, home, dataDir string
		setData             bool
	}{
		{name: "relative home", home: "relative"},
		{name: "empty data directory", setData: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			t.Setenv("HOME", dir)
			t.Setenv("KENN_FORGE_HOME", tc.home)
			t.Setenv("KENN_FORGE_DATA_DIR", tc.dataDir)
			if !tc.setData {
				require.NoError(t, os.Unsetenv("KENN_FORGE_DATA_DIR"))
			}
			_, err := resolveAgentHookTarget(config.DefaultConfigPath(), "/usr/bin/kenn-forge")
			require.Error(t, err)
		})
	}
}

func TestSetupHookBeforeLegacyMigration(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KENN_FORGE_HOME", "")
	t.Setenv("KENN_FORGE_DATA_DIR", "")
	require.NoError(t, os.Unsetenv("KENN_FORGE_DATA_DIR"))
	legacy := filepath.Join(home, ".config", "middleman")
	require.NoError(t, os.MkdirAll(legacy, 0o700))
	want := filepath.Join(home, "selected")
	require.NoError(t, os.WriteFile(filepath.Join(legacy, "config.toml"), fmt.Appendf(nil, "data_dir = %q\n", want), 0o600))
	path := config.DefaultConfigPath()
	target, err := resolveAgentHookTarget(path, "/usr/bin/kenn-forge")
	require.NoError(t, err)
	assert.NoFileExists(t, path)
	cfg, err := config.LoadOrCreate(path)
	require.NoError(t, err)
	assert.Equal(t, cfg.DataDir, target.home)
}

func TestSetupHookHelper(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			if err := runAgentHookCLI(os.Args[i+2:], os.Stdin, os.Stdout); err != nil {
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
}

func TestAgentHookPreviewAndStatus(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LOCALAPPDATA", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PATH", t.TempDir())
	isolateAgentHookConfigEnvironment(t)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("KENN_FORGE_DATA_DIR", "")
	require.NoError(t, os.Unsetenv("KENN_FORGE_DATA_DIR"))
	configPath := filepath.Join(home, "forge.toml")
	require.NoError(t, os.WriteFile(configPath, fmt.Appendf(nil, "data_dir = %q\n", filepath.Join(home, "data")), 0o600))
	binary := filepath.Join(home, "forge-bin.exe")
	require.NoError(t, os.WriteFile(binary, []byte("fixture"), 0o700))
	args := []string{"--config", configPath, "--binary", binary}
	var out bytes.Buffer
	run := func(action string, extra ...string) error {
		out.Reset()
		return runAgentHookInstall(action, append(append([]string{}, args...), extra...), &out)
	}
	require.NoError(t, run("install", "--dry-run"))
	assert.Contains(t, out.String(), "Would install")
	assert.NotContains(t, out.String(), "Open /hooks")
	entries, err := os.ReadDir(home)
	require.NoError(t, err)
	assert.Len(t, entries, 2)
	require.NoError(t, run("uninstall", "--agent", "claude", "--dry-run"))
	assert.Contains(t, out.String(), "No kenn-forge Claude")
	require.NoError(t, run("status", "--agent", "claude"))
	assert.Contains(t, out.String(), "Claude Code: registration needs install")
	assert.Contains(t, out.String(), "readiness: unknown")
	require.NoError(t, run("install", "--agent", "claude"))
	require.NoError(t, run("status", "--agent", "claude"))
	assert.Contains(t, out.String(), "Claude Code: registration current")
	settings := filepath.Join(home, ".claude", "settings.json")
	before, err := os.ReadFile(settings)
	require.NoError(t, err)
	require.NoError(t, run("install", "--agent", "claude", "--dry-run"))
	assert.Contains(t, out.String(), "already current")
	require.NoError(t, run("uninstall", "--agent", "claude", "--dry-run"))
	assert.Contains(t, out.String(), "Would remove")
	after, err := os.ReadFile(settings)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	require.NoError(t, os.WriteFile(settings, []byte("invalid"), 0o600))
	require.ErrorIs(t, run("status"), agentsetup.ErrNotReady)
	assert.Contains(t, out.String(), "Claude Code: unknown:")
	assert.Equal(t, 1, strings.Count(out.String(), settings))
	assert.Contains(t, out.String(), "Codex:")
	after, err = os.ReadFile(settings)
	require.NoError(t, err)
	assert.Equal(t, "invalid", string(after))
	require.ErrorContains(t, run("status", "--dry-run"), "unknown flag: --dry-run")
}

func TestAgentHookForeignOwnership(t *testing.T) {
	assert := assert.New(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LOCALAPPDATA", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PATH", t.TempDir())
	isolateAgentHookConfigEnvironment(t)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("KENN_FORGE_DATA_DIR", filepath.Join(home, "data"))
	configPath := filepath.Join(home, "forge.toml")
	require.NoError(t, os.WriteFile(configPath, fmt.Appendf(nil, "data_dir = %q\n", filepath.Join(home, "data")), 0o600))
	settings := filepath.Join(home, ".claude", "settings.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(settings), 0o700))
	fixture := []byte(`{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"/other/forge agent-hook run --source kenn-forge-agent-activity # skillshare:forge"},{"type":"command","command":"/fixture/unrelated"}]}]}}`)
	require.NoError(t, os.WriteFile(settings, fixture, 0o600))
	var out bytes.Buffer
	run := func(action string, extra ...string) error {
		out.Reset()
		args := append([]string{"--config", configPath, "--binary", "/fixture/forge"}, extra...)
		return runAgentHookInstall(action, args, &out)
	}
	require.ErrorIs(t, run("install", "--agent", "claude"), agenthook.ErrForeignHook)
	assert.Contains(out.String(), "PreToolUse")
	assert.Contains(out.String(), "/other/forge")
	assert.Contains(out.String(), `managed by "skillshare"`)
	assert.Contains(out.String(), "--replace")
	data, err := os.ReadFile(settings)
	require.NoError(t, err)
	assert.Equal(fixture, data)
	assert.NoFileExists(filepath.Join(filepath.Dir(settings), ".settings.json.agenthook"))
	untagged := bytes.ReplaceAll(fixture, []byte(" # skillshare:forge"), nil)
	require.NoError(t, os.WriteFile(settings, untagged, 0o600))
	require.ErrorIs(t, run("install", "--agent", "claude"), agenthook.ErrForeignHook)
	assert.Contains(out.String(), "not recorded as written by kenn-forge")
	assert.NotContains(out.String(), "managed by")
	require.NoError(t, os.WriteFile(settings, fixture, 0o600))
	require.ErrorIs(t, run("status", "--agent", "claude"), agentsetup.ErrNotReady)
	assert.Contains(out.String(), "present but not owned")
	assert.Contains(out.String(), "install --replace with the same options takes it over")
	require.ErrorIs(t, run("uninstall", "--agent", "claude"), agenthook.ErrForeignHook)
	assert.Contains(out.String(), `managed by "skillshare"`)
	assert.Contains(out.String(), "pass --replace to remove it as well")
	data, err = os.ReadFile(settings)
	require.NoError(t, err)
	assert.Equal(fixture, data)
	require.ErrorIs(t, run("install"), agenthook.ErrForeignHook)
	assert.Contains(out.String(), "Codex")
	require.NoError(t, run("install", "--agent", "claude", "--replace"))
	data, err = os.ReadFile(settings)
	require.NoError(t, err)
	assert.NotContains(string(data), "/other/forge")
	require.NoError(t, run("status", "--agent", "claude"))
	assert.Contains(out.String(), "registration current")
	var doc map[string]any
	require.NoError(t, json.Unmarshal(data, &doc))
	hooks := doc["hooks"].(map[string]any)
	hooks["PreToolUse"] = append(hooks["PreToolUse"].([]any), map[string]any{"hooks": []any{
		map[string]any{"type": "command", "command": "/other/forge agent-hook run --source kenn-forge-agent-activity # skillshare:forge"},
		map[string]any{"type": "command", "command": "/fixture/unrelated"},
	}})
	data, err = json.Marshal(doc)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(settings, data, 0o600))
	require.ErrorIs(t, run("uninstall", "--agent", "claude"), agenthook.ErrForeignHook)
	assert.Contains(out.String(), "Removed kenn-forge Claude Code hooks")
	assert.Contains(out.String(), `managed by "skillshare"`)
	data, err = os.ReadFile(settings)
	require.NoError(t, err)
	assert.NotContains(string(data), "/fixture/forge")
	assert.Contains(string(data), "/other/forge")
	assert.Contains(string(data), "/fixture/unrelated")
	require.NoError(t, os.WriteFile(settings, fixture, 0o600))
	require.NoError(t, run("uninstall", "--agent", "claude", "--replace"))
	data, err = os.ReadFile(settings)
	require.NoError(t, err)
	assert.NotContains(string(data), "/other/forge")
	assert.Contains(string(data), "/fixture/unrelated")
}

func TestAgentHookForeignDiagnosticControlCharacters(t *testing.T) {
	assert := assert.New(t)
	var out bytes.Buffer
	result := agenthook.Result{
		ConfigPath: "/fixture/settings\nforged-path.json",
		Foreign: []agenthook.ForeignHook{{
			Event:     "PreToolUse\nforged-event",
			Command:   "/other/forge\nforged-command --source kenn-forge-agent-activity",
			ManagedBy: "manager\nforged-manager",
		}},
	}
	require.NoError(t, printForeignHooks(&out, "Claude Code", "pass --replace", result))
	assert.Equal(1, strings.Count(out.String(), "\n"))
	assert.NotContains(out.String(), "\nforged-event")
	assert.NotContains(out.String(), "\nforged-manager")
	assert.NotContains(out.String(), "\nforged-path")
	assert.NotContains(out.String(), "\nforged-command")
}

func TestAgentHookInstallAndUninstallContinuePastConfigErrors(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LOCALAPPDATA", home)
	t.Setenv("USERPROFILE", home)
	isolateAgentHookConfigEnvironment(t)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("KENN_FORGE_DATA_DIR", filepath.Join(home, "data"))
	configPath := filepath.Join(home, "forge.toml")
	require.NoError(os.WriteFile(
		configPath,
		fmt.Appendf(nil, "data_dir = %q\n", filepath.Join(home, "data")),
		0o600,
	))

	geminiSettings := filepath.Join(home, ".gemini", "settings.json")
	require.NoError(os.MkdirAll(filepath.Dir(geminiSettings), 0o700))
	const commented = "// user comment\n{\"hooks\":{}}\n"
	require.NoError(os.WriteFile(geminiSettings, []byte(commented), 0o600))

	var out bytes.Buffer
	err := runAgentHookInstall("install", []string{"--config", configPath, "--binary", "/opt/kenn-forge"}, &out)
	require.Error(err)
	require.ErrorContains(err, "Gemini CLI")
	assert.Contains(out.String(), "Gemini CLI:")

	// Gemini's commented file was preserved untouched, and every other profile
	// (including those alphabetically after Gemini) was installed.
	data, readErr := os.ReadFile(geminiSettings)
	require.NoError(readErr)
	assert.Equal(commented, string(data))
	for _, profile := range agenthook.Profiles() {
		if profile.Agent == agenthook.AgentGemini {
			continue
		}
		plan, planErr := agenthook.PlanUninstall(profile.Agent, agenthook.InstallOptions{Marker: agentHookMarker})
		require.NoError(planErr, "agent %s", profile.Agent)
		assert.True(plan.Changed, "%s hooks should still be installed despite Gemini failure", profile.Agent)
		assert.Contains(out.String(), "Installed kenn-forge "+profile.DisplayName+" hooks")
	}

	out.Reset()
	err = runAgentHookInstall("uninstall", []string{"--config", configPath, "--binary", "/opt/kenn-forge"}, &out)
	require.Error(err)
	require.ErrorContains(err, "Gemini CLI")
	assert.Contains(out.String(), "Gemini CLI:")

	data, readErr = os.ReadFile(geminiSettings)
	require.NoError(readErr)
	assert.Equal(commented, string(data))
	for _, profile := range agenthook.Profiles() {
		if profile.Agent == agenthook.AgentGemini {
			continue
		}
		plan, planErr := agenthook.PlanUninstall(profile.Agent, agenthook.InstallOptions{Marker: agentHookMarker})
		require.NoError(planErr, "agent %s", profile.Agent)
		assert.False(plan.Changed, "%s hooks should still be uninstalled despite Gemini failure", profile.Agent)
		assert.Contains(out.String(), "Removed kenn-forge "+profile.DisplayName+" hooks")
	}
}
