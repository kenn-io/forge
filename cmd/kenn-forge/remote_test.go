package main

import (
	"bytes"
	"encoding/json/v2"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/testutil/secrettest"
)

func runRemoteCLI(t *testing.T, input string, args ...string) string {
	t.Helper()
	var stdout bytes.Buffer
	cmd := newRootCommand(cliOptions{Stdin: strings.NewReader(input), Stdout: &stdout, Stderr: io.Discard})
	cmd.SetArgs(args)
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	return stdout.String()
}

func TestRemoteCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	const original = "# My settings\nport = 8443  # keep\n[other]\nfuture = ['one', 'two']\n"
	require.NoError(t, os.WriteFile(path, []byte(original), 0o600))
	run := func(input, action string, args ...string) string {
		return runRemoteCLI(t, input, append([]string{"remote", "--config", path, action}, args...)...)
	}
	const input = `{"version":1,"url":"https://forge.example.test","token":"sensitive"}`
	const redacted = `{"version":1,"url":"https://forge.example.test","allow_insecure":false,"token":"[redacted]"}`
	assert.JSONEq(t, redacted, run(input, "configure", "--json"))
	assert.JSONEq(t, redacted, run("", "show", "--json"))
	assert.NotContains(t, run("", "show"), "sensitive")
	cfg, err := config.Load(path)
	require.NoError(t, err)
	require.NotNil(t, cfg.Remote)
	assert.Equal(t, "sensitive", cfg.Remote.Token)

	const replacement = `{"version":1,"url":"http://192.0.2.1","credential_provider":["helper","one arg"],"allow_insecure":true}`
	run(replacement, "configure")
	assert.JSONEq(t, replacement, run("", "show", "--json"))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), original)
	assert.NotContains(t, string(data), "sensitive")
	run("", "remove")
	run("", "remove")
	assert.JSONEq(t, "null", run("", "show", "--json"))
	data, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, original, string(data))
}

func TestRemoteConfigureRejectsBadInput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	const original = "[remote]\nurl = 'https://forge.example.test'\nallow_insecure = false\n"
	require.NoError(t, os.WriteFile(path, []byte(original), 0o600))
	for _, input := range []string{
		`{"version":2,"url":"https://forge.example.test"}`,
		`{"version":1,"url":"https://forge.example.test","token":"hidden","unknown":1}`,
		`{"version":1,"url":"https://forge.example.test","certificate":"bad"}`,
		`{"version":1,"url":"https://forge.example.test","certificate":null}`,
		`{"version":1,"url":"https://forge.example.test","credential_provider":null}`,
		`{"version":1,"url":"https://forge.example.test","credential_provider":["helper",null]}`,
		`{"version":1,"url":"file:///hidden"}`,
		`{"version":1,"url":"http://forge.example.test","token":"hidden"}`,
		`{"version":1,"url":"https://forge.example.test","token":"hidden","token_file":"other"}`,
		`{"version":1,"url":"https://forge.example.test"} {}`,
		`{"version":1,"url":"https://forge.example.test"}` + strings.Repeat(" ", 16<<10),
	} {
		var stdout, stderr bytes.Buffer
		cmd := newRootCommand(cliOptions{Stdin: strings.NewReader(input), Stdout: &stdout, Stderr: &stderr})
		cmd.SetArgs([]string{"remote", "configure", "--config", path})
		err := cmd.ExecuteContext(t.Context())
		var exit *cliExitError
		require.ErrorAs(t, err, &exit)
		assert.Equal(t, 2, exit.code)
		assert.NotContains(t, err.Error()+stderr.String(), "hidden")
		assert.Empty(t, stdout.String())
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, original, string(data))
	}
	runRemoteCLI(t, "", "remote", "remove", "--config", path)
	got, err := config.LoadRemote(path)
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestRemoteConfigureExitCode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cmd := procutil.CommandContext(t.Context(), forgeProgram(t, programSettings{}), "remote", "configure", "--config", path)
	cmd.Stdin = strings.NewReader(`{"version":1,"url":"bad"}`)
	cmd.Env = programEnv(t, t.TempDir())
	var exit *exec.ExitError
	require.ErrorAs(t, cmd.Run(), &exit)
	assert.Equal(t, 2, exit.ExitCode())
	assert.NoFileExists(t, path)
}

func TestRemoteCLISelection(t *testing.T) {
	t.Setenv("KENN_FORGE_TOKEN", "")
	t.Setenv("KENN_FORGE_SERVER", "")
	t.Setenv("KENN_FORGE_API_TOKEN", "local-agent-only")
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `[%q,%q]`, r.URL.Path, r.Header.Get("Authorization"))
	})
	local := httptest.NewServer(echo)
	t.Cleanup(local.Close)
	path := archiveCLITestConfig(t, local.URL, "", "local-token")
	t.Setenv("KENN_FORGE_HOME", filepath.Dir(path))
	remote := httptest.NewTLSServer(echo)
	t.Cleanup(remote.Close)
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: remote.Certificate().Raw}))
	doc, err := json.Marshal(map[string]any{"version": 1, "url": remote.URL + "/base/", "certificate": cert, "token_env": "TEST_BEARER"})
	require.NoError(t, err)
	runRemoteCLI(t, string(doc), "remote", "configure")
	var shown map[string]any
	require.NoError(t, json.Unmarshal([]byte(runRemoteCLI(t, "", "remote", "show", "--json")), &shown))
	assert.Equal(t, cert, shown["certificate"])
	t.Setenv("TEST_BEARER", "saved")
	run := func(args ...string) string { return runRemoteCLI(t, "", args...) }
	assert.JSONEq(t, `["/base/api/v1/repos","Bearer saved"]`, run("repos"))
	assert.JSONEq(t, `["/base/api/v1/widgets","Bearer saved"]`, run("api", "-d", "@-", "POST", "/widgets"))
	assert.JSONEq(t, `["/custom/api/v1/repos",""]`, run("--server", local.URL+"/custom", "repos"))
	t.Setenv("KENN_FORGE_TOKEN", "from-env")
	assert.JSONEq(t, `["/base/api/v1/repos","Bearer from-env"]`, run("repos"))
	assert.JSONEq(t, `["/base/api/v1/repos","Bearer override"]`, run("--token", "override", "repos"))
	t.Setenv("KENN_FORGE_SERVER", local.URL+"/custom")
	assert.JSONEq(t, `["/custom/api/v1/repos","Bearer from-env"]`, run("api", "GET", "repos"))
	assert.JSONEq(t, `["/base/api/v1/repos","Bearer saved"]`, run("--server", remote.URL+"/base", "repos"))
	assert.JSONEq(t, `["/api/v1/repos","Bearer local-token"]`, run("--local", "repos"))
	assert.JSONEq(t, `["/api/v1/repos","Bearer local-token"]`, run("--local", "api", "GET", "repos"))
}

func TestRemoteExplicitServerRejectsBrokenPin(t *testing.T) {
	t.Setenv("KENN_FORGE_HOME", t.TempDir())
	t.Setenv("KENN_FORGE_SERVER", "")
	t.Setenv("KENN_FORGE_TOKEN", "")
	const saved = "[remote]\nurl = 'https://forge.example.test'\ncertificate = 'broken'\n"
	require.NoError(t, os.WriteFile(config.DefaultConfigPath(), []byte(saved), 0o600))
	cmd := newRootCommand(cliOptions{Stdout: io.Discard, Stderr: io.Discard})
	cmd.SetArgs([]string{"--server", "https://forge.example.test/", "quickstart"})
	require.ErrorContains(t, cmd.ExecuteContext(t.Context()), "PEM")
}

func TestRemoteLocalIgnoresInvalidRemote(t *testing.T) {
	t.Setenv("KENN_FORGE_SERVER", "")
	t.Setenv("KENN_FORGE_TOKEN", "")
	companion, _ := startGuardedStatelessMCPServer(t, "", false, "local")
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer local-token", r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/api/v1/repos":
			_, _ = io.WriteString(w, `["local"]`)
		case "/api/v1/settings":
			_, _ = fmt.Fprintf(w, `{"mcp":{"enabled":true,"active_url":"%s/mcp"}}`, companion.URL)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(local.Close)
	path := archiveCLITestConfig(t, local.URL, "", "local-token")
	t.Setenv("KENN_FORGE_HOME", filepath.Dir(path))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	const broken = "[remote]\nurl = 'https://forge.example.test'\ncertificate = 'broken'\n"
	require.NoError(t, os.WriteFile(path, append(data, broken...), 0o600))

	cmd := newRootCommand(cliOptions{Stdout: io.Discard, Stderr: io.Discard})
	cmd.SetArgs([]string{"repos"})
	require.ErrorContains(t, cmd.ExecuteContext(t.Context()), "PEM")
	assert.JSONEq(t, `["local"]`, runRemoteCLI(t, "", "--local", "repos"))
	assert.JSONEq(t, `["local"]`, runRemoteCLI(t, "", "--local", "api", "GET", "repos"))
	session := remoteMCPSession(t, "--local")
	tools, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	require.NotEmpty(t, tools.Tools)
	assert.Equal(t, "kenn_forge_echo", tools.Tools[0].Name)
}

func TestRemoteLocalMCPReportsStoppedDaemon(t *testing.T) {
	t.Setenv("KENN_FORGE_HOME", t.TempDir())
	const saved = "[remote]\nurl = 'https://forge.example.test'\ncredential_provider = 'helper'\n"
	require.NoError(t, os.WriteFile(config.DefaultConfigPath(), []byte(saved), 0o600))
	const initRequest = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n"
	out := runRemoteCLI(t, initRequest, "--local", "mcp", "serve")
	assert.Contains(t, out, "Forge daemon is not running")
}

func TestRemoteTokenFile(t *testing.T) {
	t.Setenv("KENN_FORGE_TOKEN", "")
	t.Setenv("KENN_FORGE_SERVER", "")
	dir := secrettest.Dir(t)
	path := filepath.Join(dir, "client.toml")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer from-file", r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "token"), []byte("from-file\n"), 0o600))
	runRemoteCLI(t, fmt.Sprintf(`{"version":1,"url":%q,"token_file":"token"}`, srv.URL), "remote", "configure", "--config", path)
	assert.Equal(t, "ok", runRemoteCLI(t, "", "api", "--config", path, "GET", "/version"))
}
