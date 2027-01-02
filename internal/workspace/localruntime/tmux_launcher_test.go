package localruntime

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	shellquote "github.com/kballard/go-shellquote"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTmuxPaneHandoffWithoutSystemTemp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tmux handoff requires a POSIX shell")
	}
	for _, configured := range []bool{false, true} {
		t.Run(strconv.FormatBool(configured), func(t *testing.T) {
			assert := assert.New(t)
			root := t.TempDir()
			t.Setenv("KENN_FORGE_HOME", filepath.Join(root, "forge"))
			t.Setenv("KENN_FORGE_TMUX_ENV_DIR", "")
			t.Setenv("TMPDIR", filepath.Join(root, "unavailable"))
			dir := ""
			wantDir := filepath.Join(root, "forge", "tmux-env")
			if configured {
				dir = filepath.Join(root, "custom-state", "tmux-env")
				wantDir = dir
			}
			command, cleanup, err := NewTmuxPaneHandoff(dir,
				[]string{"HANDOFF_VALUE=hello 'pane'"},
				[]string{"/bin/sh", "-c", `printf '%s' "$HANDOFF_VALUE"`},
			)
			require.NoError(t, err)
			t.Cleanup(cleanup)
			entries, err := os.ReadDir(wantDir)
			require.NoError(t, err)
			require.Len(t, entries, 2)
			for _, entry := range entries {
				info, err := entry.Info()
				require.NoError(t, err)
				assert.Equal(os.FileMode(0o600), info.Mode().Perm())
			}
			output, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", command).CombinedOutput()
			require.NoError(t, err, string(output))
			assert.Equal("hello 'pane'", string(output))
			entries, err = os.ReadDir(wantDir)
			require.NoError(t, err)
			assert.Empty(entries, "a started pane removes both handoff files")

			_, cleanup, err = NewTmuxPaneHandoff(dir, nil, []string{"/bin/sh"})
			require.NoError(t, err)
			cleanup()
			entries, err = os.ReadDir(wantDir)
			require.NoError(t, err)
			assert.Empty(entries, "a failed launch removes both handoff files")
		})
	}
}

func TestTmuxLauncherAgentOperationsKeepEnvValuesOutOfArgv(t *testing.T) {
	assert := assert.New(t)
	t.Setenv("XDG_RUNTIME_DIR", "argv-visible-value")
	t.Setenv("KENN_FORGE_GITHUB_TOKEN", "secret-value")

	paneEnv := tmuxAgentEnvPolicy.paneEnvironment(
		os.Environ(), []string{"/bin/sh", "-lc", "sleep 10"}, nil,
	)
	launcher := tmuxLauncher{
		TmuxCommand: []string{"/usr/bin/tmux"},
		Session:     "kenn-forge-test",
		CWD:         "/tmp/work tree",
		Pane:        paneEnv,
		OwnerMarker: "kenn-forge:test-owner",
	}

	paneCommand, cleanup, err := launcher.newSessionPaneCommand()
	require.NoError(t, err)
	t.Cleanup(cleanup)
	scriptText := requireTmuxPaneScript(t, paneCommand)
	newSession := launcher.newSessionCommand(paneCommand)
	newSessionText := strings.Join(newSession, "\n")
	paneCommandArg := ""
	for i, arg := range newSession {
		if arg == ";" && i > 0 {
			paneCommandArg = newSession[i-1]
			break
		}
	}
	require.NotEmpty(t, paneCommandArg)

	assert.Equal("new-session", newSession[1])
	assert.Contains(newSession, "-E")
	assert.NotContains(newSession, "-e")
	assert.Equal(paneCommand, paneCommandArg)
	assert.Contains(newSession, "-c")
	assert.Contains(newSession, "/tmp/work tree")
	assert.Contains(scriptText, "exec env -i")
	assert.Contains(newSession, ";")
	assert.Contains(newSession, "set-option")
	assert.Contains(newSession, "@forge_owner")
	assert.Contains(newSession, "kenn-forge:test-owner")
	assert.Contains(scriptText, `XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR-}"`)
	assert.Contains(scriptText, "__kenn_forge_env_file=")
	assert.Contains(scriptText, "__kenn_forge_script_file=")
	assert.Contains(scriptText, "trap __kenn_forge_cleanup_tmux_files EXIT")
	assert.Contains(scriptText, "trap - EXIT")
	assert.NotContains(newSessionText, "argv-visible-value")
	assert.NotContains(newSessionText, "secret-value")
	assert.NotContains(scriptText, "argv-visible-value")
	assert.NotContains(scriptText, "secret-value")
}

func TestTmuxPaneEnvironmentExtraReplacesInheritedValue(t *testing.T) {
	pane := tmuxAgentEnvPolicy.paneEnvironmentWithExtra(
		[]string{"PATH=/usr/bin", "KENN_FORGE_RUNTIME_SESSION_KEY=parent"},
		[]string{"/bin/sh"}, nil,
		map[string]string{"KENN_FORGE_RUNTIME_SESSION_KEY": "child"},
	)

	assert.Contains(t, pane.commandEnv, "KENN_FORGE_RUNTIME_SESSION_KEY=child")
	assert.NotContains(t, pane.commandEnv, "KENN_FORGE_RUNTIME_SESSION_KEY=parent")
}

// The pane's TERM defaults to the browser terminal's, replacing the daemon's,
// but a TERM configured for the agent wins.
func TestTmuxPaneEnvironmentConfiguredTermWins(t *testing.T) {
	base := []string{"PATH=/usr/bin", "TERM=screen"}
	pane := tmuxAgentEnvPolicy.paneEnvironmentWithExtra(base, []string{"/bin/sh"}, nil, nil)
	assert.Contains(t, pane.commandEnv, "TERM=xterm-256color")
	assert.NotContains(t, pane.commandEnv, "TERM=screen")

	pane = tmuxAgentEnvPolicy.paneEnvironmentWithExtra(base, []string{"/bin/sh"}, nil, map[string]string{"TERM": "dumb"})
	assert.Contains(t, pane.commandEnv, "TERM=dumb")
	assert.NotContains(t, pane.commandEnv, "TERM=xterm-256color")
}

func TestRexPaneTerm(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pane handoff requires a POSIX shell")
	}
	for _, tc := range []struct {
		name     string
		extra    map[string]string
		paneTerm string
		want     string
	}{
		{name: "default", want: "xterm-256color"},
		{name: "terminal provided", paneTerm: "xterm", want: "xterm"},
		{name: "configured", extra: map[string]string{"TERM": "dumb"}, paneTerm: "xterm", want: "dumb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pane := paneEnvironmentFromEnvWithPaneLocals(nil, tc.extra, []string{"/bin/sh", "-c", `printf '%s' "$TERM"`}, []string{"TERM", "REX_SESSION", "REX_BLOCK"})
			argv, cleanup, err := paneHandoffArgv(t.TempDir(), pane)
			require.NoError(t, err)
			t.Cleanup(cleanup)
			cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
			cmd.Env = []string{"PATH=/usr/bin:/bin", "TERM=" + tc.paneTerm}
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, string(output))
			assert.Equal(t, tc.want, string(output))
		})
	}
}

func TestTmuxLauncherCanHideStatusOnNewSessions(t *testing.T) {
	assert := assert.New(t)

	paneEnv := tmuxAgentEnvPolicy.paneEnvironment(
		os.Environ(), []string{"/bin/sh", "-lc", "sleep 10"}, nil,
	)
	launcher := tmuxLauncher{
		TmuxCommand: []string{"/usr/bin/tmux"},
		Session:     "kenn-forge-test",
		CWD:         "/tmp/work tree",
		Pane:        paneEnv,
		OwnerMarker: "kenn-forge:test-owner",
		HideStatus:  true,
	}

	paneCommand, cleanup, err := launcher.newSessionPaneCommand()
	require.NoError(t, err)
	t.Cleanup(cleanup)
	newSession := launcher.newSessionCommand(paneCommand)

	hideStatus := launcher.hideStatusCommand()

	assert.NotContains(newSession, "status")
	assert.True(containsArgvSequence(hideStatus, []string{
		"set-option", "-q", "-t", "=kenn-forge-test:", "status", "off",
	}))
	assert.NotContains(launcher.attachSessionCommand(), "status")
}

func TestTmuxLauncherEnablesPassthroughPerPane(t *testing.T) {
	launcher := tmuxLauncher{
		TmuxCommand: []string{"/usr/bin/tmux", "-L", "kenn-forge-test"},
		Session:     "kenn-forge-test",
		Graphics:    true,
	}

	assert.Equal(t,
		[]string{
			"/usr/bin/tmux", "-L", "kenn-forge-test",
			"set-option", "-q", "-p", "-t", "=kenn-forge-test:",
			"allow-passthrough", "on",
		},
		launcher.passthroughCommand(),
	)
}

func TestTmuxLauncherDisablesGraphicsOnDedicatedServer(t *testing.T) {
	launcher := tmuxLauncher{
		TmuxCommand:     []string{"/usr/bin/tmux", "-L", "kenn-forge-test"},
		Session:         "kenn-forge-test",
		ConfigureServer: true,
	}

	assert.Equal(t, []string{
		"/usr/bin/tmux", "-L", "kenn-forge-test",
		"set-option", "-q", "-g", "allow-passthrough", "off",
	}, launcher.globalPassthroughCommand())
	assert.Equal(t, []string{
		"/usr/bin/tmux", "-L", "kenn-forge-test",
		"set-option", "-q", "-s", "-u", "terminal-features[100]",
	}, launcher.sixelCommand())
	assert.Equal(t, []string{
		"/usr/bin/tmux", "-L", "kenn-forge-test",
		"set-option", "-q", "-p", "-t", "=kenn-forge-test:",
		"allow-passthrough", "off",
	}, launcher.passthroughCommand())
}

func TestTmuxLauncherConfiguresGlobalMouse(t *testing.T) {
	for _, test := range []struct {
		name    string
		enabled bool
		value   string
	}{
		{name: "enabled", enabled: true, value: "on"},
		{name: "disabled", enabled: false, value: "off"},
	} {
		t.Run(test.name, func(t *testing.T) {
			launcher := tmuxLauncher{
				TmuxCommand: []string{"/usr/bin/tmux", "-L", "kenn-forge-test"},
				Session:     "kenn-forge-test",
				TmuxMouse:   test.enabled,
			}
			assert.Equal(t,
				[]string{
					"/usr/bin/tmux", "-L", "kenn-forge-test",
					"set-option", "-q", "-g",
					"mouse", test.value,
				},
				launcher.tmuxMouseCommand(),
			)
		})
	}
}

func TestTmuxLauncherCleansUpWhenHideStatusFails(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	record := filepath.Join(dir, "tmux-record")
	created := filepath.Join(dir, "created")
	tmuxPath := filepath.Join(dir, "tmux")
	require.NoError(os.WriteFile(tmuxPath, []byte("#!/bin/sh\n"+
		"TMUX_RECORD="+shellquote.Join(record)+"\n"+
		"TMUX_CREATED="+shellquote.Join(created)+"\n"+
		"TMUX_EXISTING_OWNER='kenn-forge:test-owner'\n"+
		`printf '%s\0' "$#" "$@" >> "$TMUX_RECORD"
case "$1" in
  has-session)
    if [ -f "$TMUX_CREATED" ]; then exit 0; fi
    echo "can't find session: $3" >&2
    exit 1
    ;;
  new-session)
    : > "$TMUX_CREATED"
    previous=""
    for arg in "$@"; do
      if [ "$previous" = "status" ] && [ "$arg" = "off" ]; then
        echo "status update failed" >&2
        exit 1
      fi
      previous="$arg"
    done
    exit 0
    ;;
  show-options)
    printf '%s\n' "$TMUX_EXISTING_OWNER"
    exit 0
    ;;
  set-option)
    if [ "$5" = "status" ] && [ "$6" = "off" ]; then
      echo "status update failed" >&2
      exit 1
    fi
    exit 0
    ;;
  kill-session)
    rm -f "$TMUX_CREATED"
    exit 0
    ;;
  attach-session)
    exit 0
    ;;
esac
exit 0
`), 0o755))

	launcher := tmuxLauncher{
		TmuxCommand: []string{tmuxPath},
		Session:     "kenn-forge-test",
		Pane: tmuxPaneEnvironment{
			paneCommand: "exec /bin/sh",
			keys:        []string{"PATH", "TERM"},
			commandEnv:  os.Environ(),
		},
		OwnerMarker: "kenn-forge:test-owner",
		HideStatus:  true,
	}

	_, err := launcher.prepare(t.Context())

	require.Error(err)
	assert.Contains(err.Error(), "hide tmux status")
	records := readNullArgvRecord(t, record)
	assert.Contains(records, []string{
		"kill-session", "-t", "=kenn-forge-test",
	})
	assert.NotContains(records, []string{
		"-u", "attach-session", "-E", "-t", "=kenn-forge-test",
	})
	assert.NoFileExists(created)
}

func TestTmuxLauncherCleansUpCreatedSessionAfterLaunchContextCancellation(
	t *testing.T,
) {
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	record := filepath.Join(dir, "tmux-record")
	createdSessionState := filepath.Join(dir, "created-session")
	statusStarted := filepath.Join(dir, "status-started")
	tmuxPath := filepath.Join(dir, "tmux")
	statusRelease := filepath.Join(dir, "status-release")
	require.NoError(os.WriteFile(tmuxPath, []byte("#!/bin/sh\n"+
		"TMUX_RECORD="+shellquote.Join(record)+"\n"+
		"TMUX_CREATED="+shellquote.Join(createdSessionState)+"\n"+
		"TMUX_STATUS_STARTED="+shellquote.Join(statusStarted)+"\n"+
		"TMUX_STATUS_RELEASE="+shellquote.Join(statusRelease)+"\n"+
		`printf '%s\0' "$#" "$@" >> "$TMUX_RECORD"
case "$1" in
  has-session)
    if [ -f "$TMUX_CREATED" ]; then exit 0; fi
    echo "can't find session: $3" >&2
    exit 1
    ;;
  new-session)
    : > "$TMUX_CREATED"
    exit 0
    ;;
  set-option)
    if [ "$5" = "status" ] && [ "$6" = "off" ]; then
      : > "$TMUX_STATUS_STARTED"
      while [ ! -f "$TMUX_STATUS_RELEASE" ]; do
        sleep 0.01
      done
    fi
    exit 0
    ;;
  kill-session)
    rm -f "$TMUX_CREATED"
    exit 0
    ;;
esac
exit 0
`), 0o755))

	launcher := tmuxLauncher{
		TmuxCommand: []string{tmuxPath},
		Session:     "kenn-forge-test",
		Pane: tmuxPaneEnvironment{
			paneCommand: "exec /bin/sh",
			keys:        []string{"PATH", "TERM"},
			commandEnv: []string{
				"PATH=" + os.Getenv("PATH"),
				"TERM=xterm-256color",
			},
		},
		HideStatus: true,
	}

	ctx, cancel := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() {
		_, err := launcher.prepare(ctx)
		errCh <- err
	}()

	require.Eventually(func() bool {
		_, err := os.Stat(statusStarted)
		return err == nil
	}, time.Second, 10*time.Millisecond)

	cancel()

	var err error
	select {
	case err = <-errCh:
	case <-time.After(5 * time.Second):
		require.FailNow("tmux launcher did not return after cancellation")
	}

	require.Error(err)
	assert.Contains(err.Error(), "hide tmux status")
	assert.NoFileExists(createdSessionState)
	assert.Contains(readNullArgvRecord(t, record), []string{
		"kill-session", "-t", "=" + launcher.Session,
	})
}

func TestTmuxLauncherDoesNotKillSessionAfterNewSessionError(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	record := filepath.Join(dir, "tmux-record")
	tmuxPath := filepath.Join(dir, "tmux")
	require.NoError(os.WriteFile(tmuxPath, []byte("#!/bin/sh\n"+
		"TMUX_RECORD="+shellquote.Join(record)+"\n"+
		`printf '%s\0' "$#" "$@" >> "$TMUX_RECORD"
case "$1" in
  has-session)
    echo "can't find session: $3" >&2
    exit 1
    ;;
  new-session)
    echo "new session failed" >&2
    exit 1
    ;;
  kill-session)
    exit 0
    ;;
esac
exit 0
`), 0o755))

	launcher := tmuxLauncher{
		TmuxCommand: []string{tmuxPath},
		Session:     "kenn-forge-test",
		Pane: tmuxPaneEnvironment{
			paneCommand: "exec /bin/sh",
			keys:        []string{"PATH", "TERM"},
			commandEnv: []string{
				"PATH=" + os.Getenv("PATH"),
				"TERM=xterm-256color",
			},
		},
	}

	_, err := launcher.prepare(t.Context())

	require.Error(err)
	assert.Contains(err.Error(), "tmux new-session")
	assert.NotContains(readNullArgvRecord(t, record), []string{
		"kill-session", "-t", launcher.Session,
	})
}

func TestTmuxLauncherShellPolicyPreservesCustomEnvByKey(t *testing.T) {
	assert := assert.New(t)
	t.Setenv("KENN_FORGE_TEST_CUSTOM_SHELL_ENV", "custom-visible-value")

	shellKeys := tmuxShellEnvPolicy.keys(nil)
	agentKeys := tmuxAgentEnvPolicy.keys(nil)

	assert.Contains(shellKeys, "KENN_FORGE_TEST_CUSTOM_SHELL_ENV")
	assert.NotContains(agentKeys, "KENN_FORGE_TEST_CUSTOM_SHELL_ENV")

	paneCommand := tmuxShellEnvPolicy.paneEnvironment(
		os.Environ(), []string{"/bin/sh"}, nil,
	).paneCommand
	assert.Contains(
		paneCommand,
		`KENN_FORGE_TEST_CUSTOM_SHELL_ENV="${KENN_FORGE_TEST_CUSTOM_SHELL_ENV-}"`,
	)
	assert.NotContains(paneCommand, "custom-visible-value")
}

func TestTmuxLauncherShellPolicyDefaultsMacOSCharacterLocale(t *testing.T) {
	tests := []struct {
		name    string
		goos    string
		env     []string
		want    string
		wantSet bool
	}{
		{
			name:    "macOS without a locale",
			goos:    "darwin",
			env:     []string{"PATH=/usr/bin"},
			want:    "LC_CTYPE=UTF-8",
			wantSet: true,
		},
		{
			name: "macOS with empty locale variables",
			goos: "darwin",
			env: []string{
				"PATH=/usr/bin", "LANG=", "LC_ALL=", "LC_CTYPE=",
			},
			want:    "LC_CTYPE=UTF-8",
			wantSet: true,
		},
		{
			name:    "macOS with LANG",
			goos:    "darwin",
			env:     []string{"PATH=/usr/bin", "LANG=en_US.UTF-8"},
			want:    "LC_CTYPE=UTF-8",
			wantSet: false,
		},
		{
			name:    "macOS with LC_ALL",
			goos:    "darwin",
			env:     []string{"PATH=/usr/bin", "LC_ALL=C"},
			want:    "LC_CTYPE=UTF-8",
			wantSet: false,
		},
		{
			name:    "macOS with LC_CTYPE",
			goos:    "darwin",
			env:     []string{"PATH=/usr/bin", "LC_CTYPE=C"},
			want:    "LC_CTYPE=UTF-8",
			wantSet: false,
		},
		{
			name:    "Linux without a locale",
			goos:    "linux",
			env:     []string{"PATH=/usr/bin"},
			want:    "LC_CTYPE=UTF-8",
			wantSet: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := tmuxShellEnvPolicy.environmentForOS(tt.env, nil, tt.goos)

			if tt.wantSet {
				assert.Contains(t, env, tt.want)
				return
			}
			assert.NotContains(t, env, tt.want)
		})
	}
}

func TestTmuxLauncherRejectsUnownedExistingSession(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	record := filepath.Join(dir, "tmux-record")
	tmuxPath := filepath.Join(dir, "tmux")
	require.NoError(os.WriteFile(tmuxPath, []byte("#!/bin/sh\n"+
		"TMUX_RECORD="+shellquote.Join(record)+"\n"+
		"TMUX_EXISTING_OWNER='other-owner'\n"+
		`printf '%s\0' "$#" "$@" >> "$TMUX_RECORD"
case "$1" in
  has-session)
    exit 0
    ;;
  show-options)
    printf '%s\n' "$TMUX_EXISTING_OWNER"
    exit 0
    ;;
  attach-session)
    exit 0
    ;;
esac
exit 0
`), 0o755))

	launcher := tmuxLauncher{
		TmuxCommand: []string{tmuxPath},
		Session:     "kenn-forge-test",
		Pane: tmuxPaneEnvironment{
			paneCommand: "exec /bin/sh",
			keys:        []string{"PATH", "TERM"},
			commandEnv:  os.Environ(),
		},
		OwnerMarker: "kenn-forge:test-owner",
	}

	_, err := launcher.prepare(t.Context())

	require.Error(err)
	records := readNullArgvRecord(t, record)
	assert.Contains(records, []string{
		"has-session", "-t", "=kenn-forge-test",
	})
	assert.Contains(records, []string{
		"show-options", "-qv", "-t", "=kenn-forge-test:", "@forge_owner",
	})
	assert.NotContains(records, []string{
		"-u", "attach-session", "-E", "-t", "=kenn-forge-test",
	})
	assert.NotContains(records, []string{
		"new-session", "-e", "PATH", "-e", "TERM",
		"-d", "-s", "kenn-forge-test", "exec /bin/sh",
	})
}

func readNullArgvRecord(t *testing.T, path string) [][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	if len(data) == 0 {
		return nil
	}
	fields := strings.Split(string(data), "\x00")
	var records [][]string
	for i := 0; i < len(fields); {
		if fields[i] == "" && i == len(fields)-1 {
			break
		}
		count, err := strconv.Atoi(fields[i])
		require.NoError(t, err)
		i++
		require.LessOrEqual(t, i+count, len(fields))
		records = append(records, fields[i:i+count])
		i += count
	}
	return records
}

func requireNewSessionPaneScript(t *testing.T, newSession []string) string {
	t.Helper()
	require.NotEmpty(t, newSession)
	command := newSession[len(newSession)-1]
	for i, arg := range newSession {
		if arg == ";" && i > 0 {
			command = newSession[i-1]
			break
		}
	}
	return requireTmuxPaneScript(t, command)
}

func requireTmuxPaneScript(t *testing.T, command string) string {
	t.Helper()
	words, err := shellquote.Split(command)
	require.NoError(t, err)
	require.Len(t, words, 2)
	require.Equal(t, "/bin/sh", words[0])
	data, err := os.ReadFile(words[1])
	require.NoError(t, err)
	return string(data)
}

func containsArgvSequence(argv []string, sequence []string) bool {
	if len(sequence) == 0 {
		return true
	}
	for i := 0; i+len(sequence) <= len(argv); i++ {
		if slices.Equal(argv[i:i+len(sequence)], sequence) {
			return true
		}
	}
	return false
}

// TestTmuxAgentPolicyPreservesTmuxTmpdirInClientEnv pins socket routing:
// tmux resolves -L sockets under TMUX_TMPDIR, so the launcher's tmux
// client must see the daemon's value or agent sessions land on a
// different tmux server than the manager-owned base sessions, breaking
// attachment and orphan reaping.
func TestTmuxAgentPolicyPreservesTmuxTmpdirInClientEnv(t *testing.T) {
	assert := assert.New(t)
	env := []string{
		"PATH=/usr/bin",
		"TMUX_TMPDIR=/private/socket-dir",
		"GITHUB_TOKEN=agent-secret",
	}
	pane := tmuxAgentEnvPolicy.paneEnvironment(env, []string{"agent"}, nil)
	joined := strings.Join(pane.commandEnv, "\n")
	assert.Contains(joined, "TMUX_TMPDIR=/private/socket-dir",
		"tmux client must resolve the same socket directory as the daemon")
	assert.NotContains(joined, "GITHUB_TOKEN",
		"credential stripping must survive the socket-routing fix")
	client := TmuxClientEnvironment(
		append(env,
			"TMUX_GITHUB_TOKEN=sneaky",
			"XDG_CONFIGURED_TOKEN=xdg-sneaky",
			"XDG_RUNTIME_DIR=/run/user/1000",
		),
		[]string{"XDG_CONFIGURED_TOKEN"},
	)
	clientJoined := strings.Join(client, "\n")
	assert.Contains(clientJoined, "TMUX_TMPDIR=/private/socket-dir")
	assert.Contains(clientJoined, "XDG_RUNTIME_DIR=/run/user/1000")
	assert.NotContains(clientJoined, "TMUX_GITHUB_TOKEN",
		"the allowlist must name exact variables, not a TMUX_ wildcard a secret could hide under")
	assert.NotContains(clientJoined, "XDG_CONFIGURED_TOKEN",
		"configured token names must be stripped even under allowlisted prefixes")
	undeclared := TmuxClientEnvironment(
		append(env,
			"XDG_API_TOKEN=undeclared-xdg-secret",
			"LC_SECRET_TOKEN=undeclared-lc-secret",
			"XDG_RUNTIME_DIR=/run/user/1000",
			"LC_ALL=en_US.UTF-8",
		),
		nil,
	)
	undeclaredJoined := strings.Join(undeclared, "\n")
	assert.Contains(undeclaredJoined, "XDG_RUNTIME_DIR=/run/user/1000")
	assert.Contains(undeclaredJoined, "LC_ALL=en_US.UTF-8")
	assert.NotContains(undeclaredJoined, "XDG_API_TOKEN",
		"the allowlist must name exact XDG variables, not a prefix a secret could hide under")
	assert.NotContains(undeclaredJoined, "LC_SECRET_TOKEN",
		"the allowlist must name exact locale variables, not a prefix a secret could hide under")
}

// TestTmuxAttachSessionCommandDisablesUpdateEnvironment pins -E on every
// daemon-side attach: a pane can widen the server's update-environment,
// and without -E the next attach would copy the attach client's
// variables into the session environment where panes read them back.
func TestTmuxAttachSessionCommandDisablesUpdateEnvironment(t *testing.T) {
	assert.Equal(t,
		[]string{"tmux", "-L", "sock", "-u", "attach-session", "-E", "-t", "=kenn-forge-test"},
		tmuxAttachSessionCommand(
			[]string{"tmux", "-L", "sock"}, "kenn-forge-test",
		),
	)
}

// TestTmuxPaneEnvironmentExtraNeverReachesClientEnv pins the client/pane
// split: launch extras come from API request bodies, so they may only
// reach the pane via the env-file handoff. The tmux client environment
// must derive from the pre-extras policy env, or an extra such as
// TMUX_TMPDIR could steer new-session to a different socket than the
// daemon's own management clients.
func TestTmuxPaneEnvironmentExtraNeverReachesClientEnv(t *testing.T) {
	assert := assert.New(t)
	pane := tmuxAgentEnvPolicy.paneEnvironmentWithExtra(
		[]string{"PATH=/usr/bin", "TMUX_TMPDIR=/daemon/sockets"},
		[]string{"/bin/sh"}, nil,
		map[string]string{
			"TMUX_TMPDIR": "/attacker/sockets",
			"HOME":        "/attacker/home",
		},
	)

	clientJoined := strings.Join(pane.clientEnv, "\n")
	assert.Contains(clientJoined, "TMUX_TMPDIR=/daemon/sockets")
	assert.NotContains(clientJoined, "/attacker/sockets")
	assert.NotContains(clientJoined, "/attacker/home")
	// The pane still receives the extras through the handoff env.
	commandJoined := strings.Join(pane.commandEnv, "\n")
	assert.Contains(commandJoined, "TMUX_TMPDIR=/attacker/sockets")
	assert.Contains(commandJoined, "HOME=/attacker/home")
}

// TestShouldStripSessionVarFold pins Windows semantics: environment
// variable names resolve case-insensitively there, so github_token is
// the same credential as GITHUB_TOKEN.
func TestShouldStripSessionVarFold(t *testing.T) {
	assert := assert.New(t)
	assert.True(shouldStripSessionVarFold("github_token", nil, true))
	assert.True(shouldStripSessionVarFold("Kata_Auth_Token", nil, true))
	assert.True(shouldStripSessionVarFold("my_token", []string{"MY_TOKEN"}, true))
	assert.False(shouldStripSessionVarFold("github_token", nil, false))
	assert.True(shouldStripSessionVarFold("GITHUB_TOKEN", nil, false))
}

// TestTmuxEnvironmentKeysRejectsReservedHandoffNames pins that
// handoff-internal variables can never be sourced from the env file:
// the cleanup trap removes the paths they hold, so an API-supplied
// override could aim rm at caller-selected files.
func TestTmuxEnvironmentKeysRejectsReservedHandoffNames(t *testing.T) {
	pane := tmuxAgentEnvPolicy.paneEnvironmentWithExtra(
		[]string{"PATH=/usr/bin"},
		[]string{"/bin/sh"}, nil,
		map[string]string{
			"__kenn_forge_env_file":    "/victim/path",
			"__kenn_forge_script_file": "/victim/script",
		},
	)
	assert := assert.New(t)
	assert.NotContains(pane.keys, "__kenn_forge_env_file")
	assert.NotContains(pane.keys, "__kenn_forge_script_file")
	assert.NotContains(pane.paneCommand, "__kenn_forge_env_file=")
}

// TestShouldAllowTmuxSessionVarFold pins admission casing: exact names
// on case-sensitive platforms, folded on Windows where environment
// names resolve case-insensitively.
func TestShouldAllowTmuxSessionVarFold(t *testing.T) {
	assert := assert.New(t)
	assert.True(shouldAllowTmuxSessionVarFold("EDITOR", false))
	assert.False(shouldAllowTmuxSessionVarFold("editor", false),
		"a Unix variable named editor is unrelated to EDITOR")
	assert.False(shouldAllowTmuxSessionVarFold("path", false))
	assert.True(shouldAllowTmuxSessionVarFold("Path", true),
		"Windows resolves Path as PATH")
	assert.True(shouldAllowTmuxSessionVarFold("editor", true))
}

func TestTmuxLauncherAcceptsApplicationClipboard(t *testing.T) {
	if privateTmuxOwner == nil {
		t.Skip("tmux requires Unix")
	}
	tmuxPath, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux unavailable")
	}
	for _, reuse := range []bool{false, true} {
		t.Run(strconv.FormatBool(reuse), func(t *testing.T) {
			require := require.New(t)
			launcher := tmuxLauncher{
				TmuxCommand: privateTmuxOwner.Command(t, tmuxPath),
				Session:     "clipboard-test",
				OwnerMarker: "clipboard-owner",
				Pane:        tmuxAgentEnvPolicy.paneEnvironment(os.Environ(), []string{"/bin/sh"}, nil),
			}
			// Start with the default that rejected application copies, including
			// when Forge reattaches to a server created by an older release.
			if reuse {
				_, err := launcher.prepare(t.Context())
				require.NoError(err)
				require.NoError(launcher.run(t.Context(), append(slices.Clone(launcher.TmuxCommand), "set-option", "-s", "set-clipboard", "external")))
			}
			launcher.ConfigureServer = true
			_, err := launcher.prepare(t.Context())
			require.NoError(err)
			require.NoError(launcher.run(t.Context(), append(slices.Clone(launcher.TmuxCommand), "send-keys", "-t", launcher.Session,
				`printf '\033]52;c;Y2xpcGJvYXJkLXByb29m\007'`, "Enter")))
			require.Eventually(func() bool {
				out, err := launcher.output(t.Context(), append(slices.Clone(launcher.TmuxCommand), "show-buffer"))
				return err == nil && string(out) == "clipboard-proof"
			}, 5*time.Second, 20*time.Millisecond)
		})
	}
}

func TestTmuxLauncherDeliversDragClipboardDuringRedraw(t *testing.T) {
	if privateTmuxOwner == nil {
		t.Skip("private tmux servers are unavailable")
	}
	tmuxPath, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux unavailable")
	}
	for _, tc := range []struct {
		name          string
		table         string
		reuse         bool
		dedicated     bool
		copyCommand   bool
		disabled      bool
		unowned       bool
		customBinding bool
		absoluteOnly  bool
	}{
		{name: "dedicated-emacs", table: "copy-mode", dedicated: true},
		{name: "dedicated-vi-reused", table: "copy-mode-vi", reuse: true, dedicated: true},
		{name: "custom-emacs", table: "copy-mode"},
		{name: "custom-vi-reused", table: "copy-mode-vi", reuse: true},
		{name: "custom-copy-command", table: "copy-mode", reuse: true, copyCommand: true},
		{name: "custom-disabled", table: "copy-mode", copyCommand: true, disabled: true},
		{name: "unowned-session", table: "copy-mode", copyCommand: true, unowned: true},
		{name: "custom-binding", table: "copy-mode", customBinding: true},
		{name: "absolute-command", table: "copy-mode", absoluteOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			launcher := tmuxLauncher{
				TmuxCommand: privateTmuxOwner.Command(t, tmuxPath),
				Session:     "clipboard-redraw",
				OwnerMarker: "clipboard-owner",
				Pane: tmuxAgentEnvPolicy.paneEnvironment(os.Environ(), []string{
					"/bin/sh", "-c", "printf 'line-one\\nline-two\\n'; exec /bin/sh",
				}, nil),
			}
			if tc.unowned {
				launcher.OwnerMarker = ""
			}
			if tc.reuse {
				_, err := launcher.prepare(t.Context())
				require.NoError(err)
			}
			copyPath := filepath.Join(t.TempDir(), "copied")
			launcher.ConfigureServer = tc.dedicated
			prepared, err := launcher.prepare(t.Context())
			require.NoError(err)
			s, err := startTmuxAttachSession(SessionInfo{TmuxSession: launcher.Session}, prepared.AttachCommand, t.TempDir(), nil)
			require.NoError(err)
			go s.watch()
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
				defer cancel()
				require.NoError(s.stop(ctx))
				waitSessionDone(s)
			})
			output, unsubscribe := s.subscribe()
			defer unsubscribe()
			run := func(args ...string) string {
				t.Helper()
				out, err := launcher.output(t.Context(), append(slices.Clone(launcher.TmuxCommand), args...))
				require.NoError(err, string(out))
				return strings.TrimSpace(string(out))
			}
			require.Eventually(func() bool {
				return run("list-clients", "-t", launcher.Session, "-F", "#{client_tty}") != "" &&
					strings.Contains(run("capture-pane", "-p", "-t", launcher.Session), "line-two")
			}, 5*time.Second, 20*time.Millisecond)
			copyShell := "cat > " + shellquote.Join(copyPath) + "; printf policy-copy-complete > " + shellquote.Join(run("list-clients", "-t", launcher.Session, "-F", "#{client_tty}"))
			if tc.copyCommand {
				run("set-option", "-s", "copy-command", copyShell)
			}
			if tc.customBinding {
				run("bind-key", "-T", tc.table, "MouseDragEnd1Pane", "send-keys", "-X", "copy-pipe-and-cancel", copyShell)
			}
			if tc.disabled {
				run("set-option", "-s", "set-clipboard", "off")
			}
			if tc.absoluteOnly {
				run("set-environment", "-g", "PATH", t.TempDir())
				run("bind-key", "-T", tc.table, "MouseDragEnd1Pane", "send-keys", "-X", "copy-pipe-and-cancel")
			}
			_, err = launcher.prepare(t.Context())
			require.NoError(err)
			run("copy-mode", "-t", launcher.Session, ";", "send-keys", "-t", launcher.Session, "-X", "history-top",
				";", "send-keys", "-t", launcher.Session, "-X", "begin-selection",
				";", "send-keys", "-t", launcher.Session, "-X", "cursor-down")
			binding := run("list-keys", "-T", tc.table, "MouseDragEnd1Pane")
			args, err := shellquote.Split(binding)
			require.NoError(err)
			key := slices.Index(args, "MouseDragEnd1Pane")
			require.GreaterOrEqual(key, 0)
			// Execute the installed copy command in the same batch as a redraw.
			// Native tmux copy loses OSC 52 at this boundary.
			run(append([]string{"refresh-client", ";"}, args[key+1:]...)...)
			var received []byte
			timeout := time.NewTimer(5 * time.Second)
			defer timeout.Stop()
			wantClipboard := !tc.disabled && !tc.unowned && !tc.customBinding
			witness := []byte("\x1b]52;;bGluZS1vbmUK\a")
			if !wantClipboard || tc.copyCommand {
				witness = []byte("policy-copy-complete")
			}
			for !bytes.Contains(received, witness) {
				select {
				case chunk, ok := <-output:
					require.True(ok, "terminal closed before delivering clipboard data")
					received = append(received, chunk...)
				case <-timeout.C:
					require.FailNow("terminal never delivered the selected line through OSC 52")
				}
			}
			require.Equal(wantClipboard, bytes.Contains(received, []byte("\x1b]52;;bGluZS1vbmUK\a")))
			require.Equal("line-one", run("show-buffer"))
			if tc.copyCommand || tc.customBinding {
				require.Eventually(func() bool {
					copied, err := os.ReadFile(copyPath)
					return err == nil && string(copied) == "line-one\n"
				}, 5*time.Second, 20*time.Millisecond, "custom copy-command must receive the selected bytes")
			}
			if tc.disabled {
				require.Equal("off", run("show-options", "-sv", "set-clipboard"))
			} else if !tc.dedicated {
				require.Equal("external", run("show-options", "-sv", "set-clipboard"))
			}
			require.Eventually(func() bool {
				return len(strings.Fields(run("list-buffers", "-F", "#{buffer_name}"))) == 1
			}, 5*time.Second, 20*time.Millisecond, "clipboard delivery must leave only the normal copy buffer")
		})
	}
}

func tmuxCommandWithConfig(t *testing.T, base []string, conf string) []string {
	t.Helper()
	cmd := slices.Clone(base)
	idx := slices.Index(cmd, "-f")
	require.GreaterOrEqual(t, idx, 0, "private tmux command must pass -f")
	require.Less(t, idx+1, len(cmd))
	cmd[idx+1] = conf
	return cmd
}

func TestTmuxLauncherProtectsSessionsFromUserTmuxConfig(t *testing.T) {
	if privateTmuxOwner == nil {
		t.Skip("tmux requires Unix")
	}
	tmuxPath, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux unavailable")
	}
	require := require.New(t)
	ctx := t.Context()

	dir := t.TempDir()
	conf := filepath.Join(dir, "tmux.conf")
	userHookMarker := filepath.Join(dir, "user-hook-ran")
	userHook100Marker := filepath.Join(dir, "user-hook-100-ran")
	require.NoError(os.WriteFile(conf, []byte(
		"set -g detach-on-destroy off\n"+
			"set -gw remain-on-exit on\n"+
			"set -g destroy-unattached on\n"+
			"set-hook -g after-new-window[0] \"run-shell 'echo #{session_name} >> "+userHookMarker+"'\"\n"+
			"set-hook -g after-new-window[100] \"run-shell 'echo #{session_name} >> "+userHook100Marker+"'\"\n",
	), 0o600))
	tmuxCmd := tmuxCommandWithConfig(t, privateTmuxOwner.Command(t, tmuxPath), conf)
	runTmux := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, tmuxCmd[0], append(slices.Clone(tmuxCmd[1:]), args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(err, string(out))
		return strings.TrimSpace(string(out))
	}

	markerFile := filepath.Join(dir, "ws-b-typed.txt")
	launcherB := tmuxLauncher{
		TmuxCommand: tmuxCmd,
		Session:     "forge-ws-b",
		OwnerMarker: "owner-1",
		Pane: tmuxAgentEnvPolicy.paneEnvironment(os.Environ(), []string{
			"/bin/sh", "-c",
			"while IFS= read -r line; do printf '%s\\n' \"$line\" >> " + shellquote.Join(markerFile) + "; done",
		}, nil),
	}
	_, err = launcherB.prepare(ctx)
	require.NoError(err, "destroy-unattached on must not kill a new session")

	// Forge must not install or copy after-new-window hooks on a shared tmux
	// server: user global hooks (including [0] and [100]) stay untouched and
	// fire naturally without session-level overrides.
	runTmux("new-window", "-d", "-t", "=forge-ws-b:", "-n", "extra-win", "sleep 60")
	require.Eventually(func() bool {
		data, err := os.ReadFile(userHookMarker)
		return err == nil && strings.Contains(string(data), "forge-ws-b")
	}, 5*time.Second, 20*time.Millisecond, "Forge must leave user global after-new-window[0] intact")
	require.Eventually(func() bool {
		data, err := os.ReadFile(userHook100Marker)
		return err == nil && strings.Contains(string(data), "forge-ws-b")
	}, 5*time.Second, 20*time.Millisecond, "Forge must leave user global after-new-window[100] intact")
	require.Empty(runTmux("show-hooks", "-t", "=forge-ws-b:", "after-new-window"),
		"Forge must not install session-scoped after-new-window hooks that shadow or freeze user hooks")
	require.NotContains(runTmux("show-hooks", "-g", "after-new-window"), "remain-on-exit",
		"Forge must not mutate global after-new-window hooks on a shared tmux server")
	runTmux("kill-window", "-t", "=forge-ws-b:extra-win")

	exitSignal := filepath.Join(dir, "exit-a")
	launcherA := tmuxLauncher{
		TmuxCommand: tmuxCmd,
		Session:     "forge-ws-a",
		OwnerMarker: "owner-1",
		Pane: tmuxAgentEnvPolicy.paneEnvironment(os.Environ(), []string{
			"/bin/sh", "-c", "while [ ! -e " + shellquote.Join(exitSignal) + " ]; do sleep 0.05; done",
		}, nil),
	}
	preparedA, err := launcherA.prepare(ctx)
	require.NoError(err)

	sessionA, err := startTmuxAttachSession(SessionInfo{TmuxSession: launcherA.Session}, preparedA.AttachCommand, dir, nil)
	require.NoError(err)
	go sessionA.watch()
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		_ = sessionA.stop(cleanupCtx)
		waitSessionDone(sessionA)
	})

	require.Eventually(func() bool {
		out, err := launcherA.output(ctx, append(slices.Clone(tmuxCmd), "list-clients", "-t", launcherA.Session))
		return err == nil && len(bytes.TrimSpace(out)) > 0
	}, 5*time.Second, 20*time.Millisecond)

	// End workspace A's process. remain-on-exit off must close the session,
	// and detach-on-destroy on must end sessionA's attach client instead of
	// switching it into workspace B's session.
	require.NoError(os.WriteFile(exitSignal, nil, 0o600))
	select {
	case <-sessionA.done:
	case <-time.After(5 * time.Second):
		require.FailNow("attach client did not detach when workspace A ended (likely switched to workspace B or stayed on dead pane)")
	}
	// Send input through the exited attach client and then a sentinel directly
	// to workspace B to prove workspace B is still reading input and never
	// received anything written to workspace A's client.
	_ = sessionA.writeInput([]byte("leaked-from-a\n"))

	existsA, err := launcherA.sessionExists(ctx)
	require.NoError(err)
	require.False(existsA, "exited session must not remain open as a dead pane")

	existsB, err := launcherB.sessionExists(ctx)
	require.NoError(err)
	require.True(existsB, "sibling workspace session must stay alive")
	runTmux("send-keys", "-t", "=forge-ws-b:", "direct-to-b", "Enter")
	require.Eventually(func() bool {
		data, err := os.ReadFile(markerFile)
		return err == nil && strings.Contains(string(data), "direct-to-b\n")
	}, 5*time.Second, 20*time.Millisecond, "sibling workspace must stay responsive to its own input")
	gotB, err := os.ReadFile(markerFile)
	require.NoError(err)
	require.Equal("direct-to-b\n", string(gotB),
		"sibling workspace must not receive input written to the exited session")

	// Existing sessions adopted via prepareExisting apply lifecycle options
	// using exact session targets, cover all unlinked windows, and never
	// mutate windows linked from an unowned user session or another session's
	// window sharing the Forge session name.
	runTmux("new-session", "-d", "-s", "user-own", "-n", "forge-existing", "sleep 60", ";",
		"set-option", "-q", "-t", "=user-own:", "destroy-unattached", "off")
	sharedWindowID := runTmux("display-message", "-p", "-t", "=user-own:forge-existing", "#{window_id}")

	runTmux("new-session", "-d", "-s", "forge-existing", "-n", "owned-1", "sleep 60", ";",
		"set-option", "-q", "-t", "=forge-existing:", "destroy-unattached", "off", ";",
		"set-option", "-q", "-t", "=forge-existing:", "@forge_owner", "owner-1")
	ownedWin1 := runTmux("display-message", "-p", "-t", "=forge-existing:owned-1", "#{window_id}")
	runTmux("new-window", "-d", "-t", "=forge-existing:", "-n", "owned-2", "sleep 60")
	ownedWin2 := runTmux("display-message", "-p", "-t", "=forge-existing:owned-2", "#{window_id}")
	runTmux("link-window", "-s", sharedWindowID, "-t", "=forge-existing:")
	runTmux("select-window", "-t", "=forge-existing:forge-existing")

	launcherExisting := tmuxLauncher{
		TmuxCommand: tmuxCmd,
		Session:     "forge-existing",
		OwnerMarker: "owner-1",
		Pane:        tmuxAgentEnvPolicy.paneEnvironment(os.Environ(), []string{"/bin/sh"}, nil),
	}
	_, err = launcherExisting.prepare(ctx)
	require.NoError(err)

	require.Equal("on", runTmux("show-options", "-qv", "-t", "=forge-existing:", "detach-on-destroy"))
	require.Equal("off", runTmux("show-options", "-qv", "-w", "-t", ownedWin1, "remain-on-exit"))
	require.Equal("off", runTmux("show-options", "-qv", "-w", "-t", ownedWin2, "remain-on-exit"))
	require.Empty(runTmux("show-options", "-qv", "-w", "-t", sharedWindowID, "remain-on-exit"),
		"prepareExisting must not mutate a window linked from an unowned session")
	require.Empty(runTmux("show-options", "-qv", "-t", "=user-own:", "detach-on-destroy"),
		"prepareExisting must not mutate an unowned session")

	// Unowned sessions must keep firing both user global hooks (including [100])
	// and must not inherit Forge's remain-on-exit override.
	runTmux("new-window", "-d", "-t", "=user-own:", "-n", "user-extra", "sleep 60")
	userExtraWinID := runTmux("display-message", "-p", "-t", "=user-own:user-extra", "#{window_id}")
	require.Empty(runTmux("show-options", "-qv", "-w", "-t", userExtraWinID, "remain-on-exit"),
		"unowned session windows must not receive Forge's remain-on-exit override")
	require.Eventually(func() bool {
		data0, err0 := os.ReadFile(userHookMarker)
		data100, err100 := os.ReadFile(userHook100Marker)
		return err0 == nil && err100 == nil &&
			strings.Contains(string(data0), "user-own") &&
			strings.Contains(string(data100), "user-own")
	}, 5*time.Second, 20*time.Millisecond, "user global hooks at [0] and [100] must keep firing in unowned sessions")

	// Sessions owned by a different Forge manager on the same shared server
	// must not have their new windows mutated by this manager.
	runTmux("new-session", "-d", "-s", "forge-other-mgr", "sleep 60", ";",
		"set-option", "-q", "-t", "=forge-other-mgr:", "destroy-unattached", "off", ";",
		"set-option", "-q", "-t", "=forge-other-mgr:", "@forge_owner", "owner-2")
	runTmux("new-window", "-d", "-t", "=forge-other-mgr:", "-n", "other-extra", "sleep 60")
	otherExtraWinID := runTmux("display-message", "-p", "-t", "=forge-other-mgr:other-extra", "#{window_id}")
	require.Empty(runTmux("show-options", "-qv", "-w", "-t", otherExtraWinID, "remain-on-exit"),
		"sessions owned by another Forge manager must not receive this manager's remain-on-exit override")

	// Launcher ownership check must use exact session targets: create the
	// unowned "forge-target" session first, then create an owned session
	// containing a window named "forge-target" last so a bare target lookup
	// would match the owned session's window instead of the unowned session.
	runTmux("new-session", "-d", "-s", "forge-target", "sleep 60", ";",
		"set-option", "-q", "-t", "=forge-target:", "destroy-unattached", "off")
	runTmux("new-session", "-d", "-s", "forge-owner-win", "-n", "forge-target", "sleep 60", ";",
		"set-option", "-q", "-t", "=forge-owner-win:", "destroy-unattached", "off", ";",
		"set-option", "-q", "-t", "=forge-owner-win:", "@forge_owner", "owner-1")
	launcherTarget := tmuxLauncher{
		TmuxCommand: tmuxCmd,
		Session:     "forge-target",
		OwnerMarker: "owner-1",
		Pane:        tmuxAgentEnvPolicy.paneEnvironment(os.Environ(), []string{"/bin/sh"}, nil),
	}
	_, err = launcherTarget.prepare(ctx)
	require.Error(err)
	require.Contains(err.Error(), "is not owned by this manager")
	require.Empty(runTmux("show-options", "-qv", "-t", "=forge-target:", "detach-on-destroy"),
		"rejected unowned session must not be mutated")

	// A user after-new-session hook that links and selects a shared dashboard
	// window must not cause new-session lifecycle options to mutate the linked
	// dashboard, while Forge's own created window still gets remain-on-exit off.
	runTmux("new-window", "-d", "-t", "=user-own:", "-n", "dash", "sleep 60")
	dashWinID := runTmux("display-message", "-p", "-t", "=user-own:dash", "#{window_id}")
	runTmux("set-hook", "-g", "after-new-session", "link-window -s =user-own:dash ; select-window -t :dash")
	launcherAfterHook := tmuxLauncher{
		TmuxCommand: tmuxCmd,
		Session:     "forge-after-hook",
		OwnerMarker: "owner-1",
		Pane:        tmuxAgentEnvPolicy.paneEnvironment(os.Environ(), []string{"sleep", "60"}, nil),
	}
	_, err = launcherAfterHook.prepare(ctx)
	require.NoError(err)
	runTmux("set-hook", "-gu", "after-new-session")
	require.Empty(runTmux("show-options", "-qv", "-w", "-t", dashWinID, "remain-on-exit"),
		"new-session must not mutate a linked dashboard window selected by after-new-session")
	var createdWinID string
	for line := range strings.SplitSeq(runTmux("list-windows", "-t", "=forge-after-hook:", "-F", "#{window_id}:#{window_linked}"), "\n") {
		wid, linked, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok && linked == "0" {
			createdWinID = wid
		}
	}
	require.NotEmpty(createdWinID)
	require.Equal("off", runTmux("show-options", "-qv", "-w", "-t", createdWinID, "remain-on-exit"),
		"Forge's newly created unlinked window must get remain-on-exit off even when after-new-session selects a linked window")

	// A user after-new-session hook that links Forge's newly created window into
	// an unowned session must leave that linked window's remain-on-exit intact.
	runTmux("set-hook", "-g", "after-new-session", "link-window -s =forge-linked-out: -t =user-own:")
	launcherLinkedOut := tmuxLauncher{
		TmuxCommand: tmuxCmd,
		Session:     "forge-linked-out",
		OwnerMarker: "owner-1",
		Pane:        tmuxAgentEnvPolicy.paneEnvironment(os.Environ(), []string{"sleep", "60"}, nil),
	}
	_, err = launcherLinkedOut.prepare(ctx)
	require.NoError(err)
	runTmux("set-hook", "-gu", "after-new-session")
	linkedOutWinID := runTmux("display-message", "-p", "-t", "=forge-linked-out:", "#{window_id}")
	require.Equal("1", runTmux("display-message", "-p", "-t", linkedOutWinID, "#{window_linked}"))
	require.Empty(runTmux("show-options", "-qv", "-w", "-t", linkedOutWinID, "remain-on-exit"),
		"new-session must not mutate Forge's initial window once after-new-session linked it into an unowned session")

	// A blocking after-new-session hook can let a fast-exiting pane finish while
	// inherited remain-on-exit is still on; Forge must still close the dead
	// unlinked pane instead of leaving pane_dead=1 behind on shared servers.
	runTmux("set-hook", "-g", "after-new-session", "run-shell 'sleep 0.2'")
	launcherBlockingShared := tmuxLauncher{
		TmuxCommand: tmuxCmd,
		Session:     "forge-blocking-shared",
		OwnerMarker: "owner-1",
		Pane:        tmuxAgentEnvPolicy.paneEnvironment(os.Environ(), []string{"/bin/sh", "-c", "exit 0"}, nil),
	}
	_, err = launcherBlockingShared.prepare(ctx)
	require.NoError(err)
	runTmux("set-hook", "-gu", "after-new-session")
	require.Eventually(func() bool {
		err := exec.CommandContext(ctx, tmuxCmd[0], append(slices.Clone(tmuxCmd[1:]), "has-session", "-t", "=forge-blocking-shared:")...).Run()
		return err != nil
	}, 5*time.Second, 20*time.Millisecond, "fast-exiting pane behind a blocking after-new-session hook must not leave a dead pane on shared servers")

	// On Forge's dedicated server (ConfigureServer=true), global remain-on-exit
	// is set to off without installing any hooks so additional windows also
	// close cleanly on exit, and a blocking after-new-session hook still closes
	// a fast-exiting initial pane cleanly.
	dedicatedCmd := tmuxCommandWithConfig(t, privateTmuxOwner.Command(t, tmuxPath), conf)
	runDedicated := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, dedicatedCmd[0], append(slices.Clone(dedicatedCmd[1:]), args...)...)
		out, err := cmd.CombinedOutput()
		require.NoError(err, string(out))
		return strings.TrimSpace(string(out))
	}
	launcherDedicated := tmuxLauncher{
		TmuxCommand:     dedicatedCmd,
		Session:         "forge-dedicated",
		OwnerMarker:     "owner-1",
		ConfigureServer: true,
		Pane:            tmuxAgentEnvPolicy.paneEnvironment(os.Environ(), []string{"sleep", "60"}, nil),
	}
	_, err = launcherDedicated.prepare(ctx)
	require.NoError(err)
	dedicatedExit := filepath.Join(dir, "dedicated-win-exit")
	runDedicated("new-window", "-d", "-t", "=forge-dedicated:", "-n", "extra-win",
		"/bin/sh -c "+shellquote.Join("while [ ! -e "+shellquote.Join(dedicatedExit)+" ]; do sleep 0.05; done"))
	require.Eventually(func() bool {
		return strings.Contains(runDedicated("list-windows", "-t", "=forge-dedicated:", "-F", "#{window_name}"), "extra-win")
	}, 5*time.Second, 20*time.Millisecond)
	require.NoError(os.WriteFile(dedicatedExit, nil, 0o600))
	require.Eventually(func() bool {
		return !strings.Contains(runDedicated("list-windows", "-t", "=forge-dedicated:", "-F", "#{window_name}"), "extra-win")
	}, 5*time.Second, 20*time.Millisecond, "additional windows on Forge's dedicated server must close on exit without dead panes")

	// Local window remain-on-exit overrides on a dedicated server must also be
	// repaired when preparing an existing owned session, even when a pane-level
	// remain-on-exit off override masks the window's effective value.
	runDedicated("set-option", "-q", "-w", "-t", "=forge-dedicated:", "remain-on-exit", "on", ";",
		"set-option", "-q", "-p", "-t", "=forge-dedicated:", "remain-on-exit", "off")
	_, err = launcherDedicated.prepare(ctx)
	require.NoError(err)
	require.Equal("off", runDedicated("show-options", "-qv", "-w", "-t", "=forge-dedicated:", "remain-on-exit"),
		"dedicated server lifecycle repair must clear local window remain-on-exit overrides even when masked by a pane override")
	splitPaneID := runDedicated("split-window", "-d", "-P", "-F", "#{pane_id}", "-t", "=forge-dedicated:", "/bin/sh -c 'exit 0'")
	require.Eventually(func() bool {
		return !strings.Contains(runDedicated("list-panes", "-t", "=forge-dedicated:", "-F", "#{pane_id}"), splitPaneID)
	}, 5*time.Second, 20*time.Millisecond, "new split pane must inherit remain-on-exit off and close on exit")

	// Also verify a fresh dedicated server whose ~/.tmux.conf installs both
	// remain-on-exit on and a blocking after-new-session hook closes a
	// fast-exiting pane without leaving pane_dead=1 behind.
	blockingConf := filepath.Join(dir, "tmux-blocking.conf")
	require.NoError(os.WriteFile(blockingConf, []byte(
		"set -g detach-on-destroy off\n"+
			"set -gw remain-on-exit on\n"+
			"set -g destroy-unattached on\n"+
			"set-hook -g after-new-session \"run-shell 'sleep 0.2'\"\n",
	), 0o600))
	blockingDedicatedCmd := tmuxCommandWithConfig(t, privateTmuxOwner.Command(t, tmuxPath), blockingConf)
	launcherBlockingDedicated := tmuxLauncher{
		TmuxCommand:     blockingDedicatedCmd,
		Session:         "forge-blocking-dedicated",
		OwnerMarker:     "owner-1",
		ConfigureServer: true,
		Pane:            tmuxAgentEnvPolicy.paneEnvironment(os.Environ(), []string{"/bin/sh", "-c", "exit 0"}, nil),
	}
	_, err = launcherBlockingDedicated.prepare(ctx)
	require.NoError(err)
	require.Eventually(func() bool {
		err := exec.CommandContext(ctx, blockingDedicatedCmd[0], append(slices.Clone(blockingDedicatedCmd[1:]), "has-session", "-t", "=forge-blocking-dedicated:")...).Run()
		return err != nil
	}, 5*time.Second, 20*time.Millisecond, "fast-exiting pane behind a blocking after-new-session hook must not leave a dead pane on dedicated servers")

	// Rollback/kill of a missing base session must use exact target syntax so a
	// surviving sibling agent session sharing the prefix is never killed.
	runTmux("new-session", "-d", "-s", "forge-prefix-agent", "sleep 60", ";",
		"set-option", "-q", "-t", "=forge-prefix-agent:", "destroy-unattached", "off")
	launcherPrefix := tmuxLauncher{
		TmuxCommand: tmuxCmd,
		Session:     "forge-prefix",
		OwnerMarker: "owner-1",
	}
	_ = launcherPrefix.run(ctx, launcherPrefix.killSessionCommand())
	require.NoError(exec.CommandContext(ctx, tmuxCmd[0], append(slices.Clone(tmuxCmd[1:]), "has-session", "-t", "=forge-prefix-agent")...).Run(),
		"killing a missing base session must not prefix-match and kill a sibling agent session")

	// A user after-list-panes hook that links an owned window into an unowned
	// session right after discovery must not allow applySessionLifecycle to
	// mutate the now-linked window's remain-on-exit option.
	runTmux("new-session", "-d", "-s", "forge-late-link", "-n", "late-win", "sleep 60", ";",
		"set-option", "-q", "-t", "=forge-late-link:", "destroy-unattached", "off", ";",
		"set-option", "-q", "-t", "=forge-late-link:", "@forge_owner", "owner-1")
	lateWinID := runTmux("display-message", "-p", "-t", "=forge-late-link:late-win", "#{window_id}")
	runTmux("set-hook", "-g", "after-list-panes", "link-window -s =forge-late-link:late-win -t =user-own:")
	launcherLateLink := tmuxLauncher{
		TmuxCommand: tmuxCmd,
		Session:     "forge-late-link",
		OwnerMarker: "owner-1",
		Pane:        tmuxAgentEnvPolicy.paneEnvironment(os.Environ(), []string{"sleep", "60"}, nil),
	}
	_, err = launcherLateLink.prepare(ctx)
	require.NoError(err)
	runTmux("set-hook", "-gu", "after-list-panes")
	require.Equal("1", runTmux("display-message", "-p", "-t", lateWinID, "#{window_linked}"))
	require.Empty(runTmux("show-options", "-qv", "-w", "-t", lateWinID, "remain-on-exit"),
		"applySessionLifecycle must guard each window remain-on-exit write at mutation time")

	// Existing owned session whose only pane is a retained dead pane must have
	// the dead pane closed and be replaced with a fresh live session on prepare.
	runTmux("new-session", "-d", "-s", "forge-retained-dead", "/bin/sh -c 'exit 0'", ";",
		"set-option", "-q", "-t", "=forge-retained-dead:", "destroy-unattached", "off", ";",
		"set-option", "-q", "-t", "=forge-retained-dead:", "@forge_owner", "owner-1")
	require.Eventually(func() bool {
		return runTmux("display-message", "-p", "-t", "=forge-retained-dead:", "#{pane_dead}") == "1"
	}, 5*time.Second, 20*time.Millisecond)
	launcherRetainedDead := tmuxLauncher{
		TmuxCommand: tmuxCmd,
		Session:     "forge-retained-dead",
		OwnerMarker: "owner-1",
		Pane:        tmuxAgentEnvPolicy.paneEnvironment(os.Environ(), []string{"sleep", "60"}, nil),
	}
	res, err := launcherRetainedDead.prepare(ctx)
	require.NoError(err)
	require.True(res.Created, "reopening a retained dead-only session must recreate a live session")
	require.Equal("0", runTmux("display-message", "-p", "-t", "=forge-retained-dead:", "#{pane_dead}"))
	require.Equal("off", runTmux("show-options", "-qv", "-w", "-t", "=forge-retained-dead:", "remain-on-exit"))
}

func TestTmuxClipboardArgsMatchesTmux37ListKeysSpacing(t *testing.T) {
	if privateTmuxOwner == nil {
		t.Skip("private tmux servers are unavailable")
	}
	tmuxPath, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux unavailable")
	}
	require := require.New(t)
	ctx := t.Context()

	// Wrap real tmux so list-keys emits tmux 3.7+/3.8a column padding
	// (two spaces after bind-key and extra spaces before MouseDragEnd1Pane).
	wrapper := filepath.Join(t.TempDir(), "tmux-37")
	wrapperBody := "#!/bin/sh\n" +
		"for arg in \"$@\"; do\n" +
		"  if [ \"$arg\" = list-keys ]; then\n" +
		"    " + shellquote.Join(tmuxPath) + " \"$@\" | sed 's/^bind-key -T copy-mode MouseDragEnd1Pane /bind-key  -T copy-mode    MouseDragEnd1Pane /; s/^bind-key -T copy-mode-vi MouseDragEnd1Pane /bind-key  -T copy-mode-vi MouseDragEnd1Pane /'\n" +
		"    exit $?\n" +
		"  fi\n" +
		"done\n" +
		"exec " + shellquote.Join(tmuxPath) + " \"$@\"\n"
	require.NoError(os.WriteFile(wrapper, []byte(wrapperBody), 0o755))

	launcher := tmuxLauncher{
		TmuxCommand:     privateTmuxOwner.Command(t, wrapper),
		Session:         "clipboard-tmux37",
		OwnerMarker:     "clipboard-owner",
		ConfigureServer: true,
		Pane:            tmuxAgentEnvPolicy.paneEnvironment(os.Environ(), []string{"/bin/sh"}, nil),
	}
	_, err = launcher.prepare(ctx)
	require.NoError(err)

	for _, table := range []string{"copy-mode", "copy-mode-vi"} {
		out, err := launcher.output(ctx, append(slices.Clone(launcher.TmuxCommand), "list-keys", "-T", table, "MouseDragEnd1Pane"))
		require.NoError(err)
		require.Contains(string(out), "load-buffer -w", "clipboard fix must install for %s with tmux 3.7+ spacing", table)
	}
}
