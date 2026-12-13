package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kballard/go-shellquote"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/runtimelock"
	"go.kenn.io/forge/internal/server"
	"go.kenn.io/forge/internal/server/authapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/gitsafe"
	"go.kenn.io/forge/internal/testutil/reposeed"
	serverfake "go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/platform"
)

const gitCredentialTestToken = "synthetic-host-token"

// A real git push from a pull request workspace to a host that demands a
// password, with no sign-in other than the token Forge holds.
func TestWorkspaceGitPushUsesForgeTokenE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("real git push against a running server")
	}
	require := require.New(t)
	assert := assert.New(t)
	root := gitfixture.ScratchDir(t)
	runner := gitsafe.Runner()
	version, err := runner.Output(t.Context(), "", "--version")
	require.NoError(err)
	var major, minor int
	_, err = fmt.Sscanf(string(version), "git version %d.%d", &major, &minor)
	require.NoError(err)
	if major < 2 || major == 2 && minor < 46 {
		t.Skip("Forge's push credential needs Git 2.46 or newer")
	}
	git := func(dir string, args ...string) string {
		out, stderr, err := runner.Run(t.Context(), dir, nil, args...)
		require.NoError(err, "git %v: %s%s", args, out, stderr)
		return strings.TrimSpace(string(out))
	}

	projects := filepath.Join(root, "remote")
	remote := filepath.Join(projects, "acme", "widget.git")
	require.NoError(os.MkdirAll(remote, 0o755))
	git(remote, "init", "--bare", "--initial-branch=main")
	git(remote, "config", "http.receivepack", "true")
	work := filepath.Join(root, "work")
	git(root, "clone", remote, work)
	git(work, "config", "user.email", "test@test.com")
	git(work, "config", "user.name", "Test")
	git(work, "commit", "--allow-empty", "-m", "base commit")
	git(work, "push", "origin", "HEAD:main")
	git(work, "commit", "--allow-empty", "-m", "feature commit")
	git(work, "push", "origin", "HEAD:feature", "HEAD:refs/pull/1/head")

	gitPath, err := exec.LookPath("git")
	require.NoError(err)
	backend := &cgi.Handler{
		Path: gitPath, Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + projects, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=x", "GIT_CONFIG_NOSYSTEM=1"},
	}
	gitHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, ok := r.BasicAuth(); !ok || user != "x-access-token" || password != gitCredentialTestToken {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// Git sends a push larger than its post buffer chunked, which CGI
		// refuses.
		if len(r.TransferEncoding) > 0 {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
			r.TransferEncoding = nil
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(gitHost.Close)
	host := strings.TrimPrefix(gitHost.URL, "http://")
	cloneURL := gitHost.URL + "/acme/widget.git"

	clones := gitclone.New(filepath.Join(root, "clones"), gitclone.HostSources{host: serverfake.StaticTestTokenSource(gitCredentialTestToken)})
	t.Cleanup(clones.Wait)
	identity := serverfake.VerifiedGitHubRepoIdentity(host, "acme", "widget")
	bare, err := clones.ClonePathForContext(
		gitclone.WithRepositoryIdentity(t.Context(), platform.RepositoryIdentity{Key: identity.Key}),
		"github", host, "acme", "widget",
	)
	require.NoError(err)
	require.NoError(os.MkdirAll(filepath.Dir(bare), 0o755))
	git(root, "clone", "--bare", remote, bare)
	git(bare, "remote", "set-url", "origin", cloneURL)

	dataDir := filepath.Join(root, "data")
	// A relative --config and data_dir, which Git's helper must still find from
	// the worktree.
	t.Chdir(root)
	configPath := "config.toml"
	require.NoError(os.WriteFile(configPath, []byte("data_dir = \"data\"\n"), 0o600))
	require.NoError(os.MkdirAll(dataDir, 0o700))
	// Unset, so only config.toml names the data directory.
	t.Setenv("KENN_FORGE_DATA_DIR", "")
	require.NoError(os.Unsetenv("KENN_FORGE_DATA_DIR"))
	cfg, err := config.Load(configPath)
	require.NoError(err)
	cfg.Tmux.Command = []string{filepath.Join(root, "missing-tmux")}
	daemonToken, err := runtimelock.EnsureAuthToken(dataDir)
	require.NoError(err)

	database := dbtest.Open(t)
	syncer := ghclient.NewSyncer(
		map[string]ghclient.Client{host: &serverfake.MockGH{}}, database, nil,
		[]ghclient.RepoRef{{Owner: "acme", Name: "widget", PlatformHost: host}}, time.Minute, nil, nil,
	)
	t.Cleanup(syncer.Stop)
	srv := server.NewWithConfig(
		database, syncer, clones, nil,
		cfg,
		configPath,
		server.ServerOptions{
			WorktreeDir:                        filepath.Join(root, "worktrees"),
			DisableWorkspaceBackgroundMonitors: true,
			DisableWorkspaceEnrichment:         true,
			PtyOwnerInProcess:                  true,
			HostCheckAllowLoopbackAnyPort:      true,
			HostCheck:                          authapi.HostCheckOptions{Bind: config.HostKey{Host: "127.0.0.1", Port: "8091"}},
			DaemonAccess:                       authapi.DaemonAccessOptions{Token: daemonToken},
		},
	)
	t.Cleanup(func() { serverfake.GracefulShutdown(t, srv) })
	var asked atomic.Int32
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/git-credential") {
			asked.Add(1)
		}
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(daemon.Close)
	lock, err := runtimelock.Acquire(t.Context(), dataDir)
	require.NoError(err)
	t.Cleanup(func() { _ = lock.Release() })
	require.NoError(lock.WriteMetadata(runtimelock.Metadata{
		PID: os.Getpid(), ListenAddr: strings.TrimPrefix(daemon.URL, "http://"),
		TokenPath: runtimelock.AuthTokenPath(dataDir),
	}))

	serverfake.SeedPROnHost(t, database, host, "acme", "widget", 1,
		func(pr *db.MergeRequest) { pr.HeadRepoCloneURL = cloneURL })

	call := func(method, path, token string, body any) (int, []byte) {
		payload, err := json.Marshal(body)
		require.NoError(err)
		req, err := http.NewRequestWithContext(t.Context(), method, daemon.URL+"/api/v1"+path, bytes.NewReader(payload))
		require.NoError(err)
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := daemon.Client().Do(req)
		require.NoError(err)
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		require.NoError(err)
		return resp.StatusCode, out
	}
	status, body := call(http.MethodPost, "/workspaces", "", map[string]any{
		"provider": "github", "platform_host": host, "platform_repo_id": reposeed.SyntheticID(identity),
		"owner": "acme", "name": "widget", "mr_number": 1,
	})
	require.Equal(http.StatusAccepted, status, string(body))
	var created struct {
		ID string `json:"id"`
	}
	require.NoError(json.Unmarshal(body, &created))
	var workspace struct {
		Status       string `json:"status"`
		WorktreePath string `json:"worktree_path"`
		ErrorMessage string `json:"error_message"`
	}
	require.Eventually(func() bool {
		_, body := call(http.MethodGet, "/workspaces/"+created.ID, "", nil)
		require.NoError(json.Unmarshal(body, &workspace))
		return workspace.Status == "ready" || workspace.Status == "error"
	}, 30*time.Second, 50*time.Millisecond)
	require.Equal("ready", workspace.Status, workspace.ErrorMessage)
	worktree := workspace.WorktreePath

	push := func() {
		git(worktree, "commit", "--allow-empty", "-m", "agent commit")
		git(worktree, "push")
		assert.Equal(git(worktree, "rev-parse", "HEAD"), git(remote, "rev-parse", "feature"))
	}
	git(worktree, "config", "user.email", "test@test.com")
	git(worktree, "config", "user.name", "Test")
	// A saving helper the user has must not keep Forge's token.
	signedIn := gitsafe.MutableRunner(t)
	setGlobalHelper := func(helper string) {
		_, stderr, err := signedIn.Run(t.Context(), worktree, nil, "config", "--global", "credential.helper", helper)
		require.NoError(err, string(stderr))
	}
	storeFile := filepath.Join(root, "git-credentials")
	storeLog := filepath.Join(root, "git-credentials.log")
	setGlobalHelper("!f() { tee -a " + shellquote.Join(filepath.ToSlash(storeLog)) +
		" | git credential-store --file=" + shellquote.Join(filepath.ToSlash(storeFile)) + ` "$1"; }; f`)
	runner = signedIn
	push()
	assert.NoFileExists(storeFile)
	// What the saving helper was handed tells it not to keep the token.
	offered, err := os.ReadFile(storeLog)
	require.NoError(err)
	assert.Contains(string(offered), "authtype=Basic\n")
	assert.Contains(string(offered), "credential="+
		base64.StdEncoding.EncodeToString([]byte("x-access-token:"+gitCredentialTestToken))+"\n")
	assert.Contains(string(offered), "ephemeral=1\n")
	assert.Positive(asked.Load())
	assert.NotContains(git(worktree, "config", "--list"), gitCredentialTestToken)

	// A push over the user's post buffer signs in too. Git raises any smaller
	// setting to 65520 bytes, and random bytes keep the pack over that.
	git(worktree, "config", "--global", "http.postBuffer", "65520")
	large := make([]byte, 128<<10)
	_, err = rand.Read(large)
	require.NoError(err)
	require.NoError(os.WriteFile(filepath.Join(worktree, "large.bin"), large, 0o600))
	git(worktree, "add", "large.bin")
	push()

	// Another repository on the same host never reaches Forge's helper.
	before := asked.Load()
	_, _, err = runner.Run(t.Context(), worktree, nil, "ls-remote", gitHost.URL+"/acme/other.git")
	require.Error(err)
	assert.Equal(before, asked.Load())

	// A sign-in the user already has answers first.
	setGlobalHelper(`!f() { test "$1" = get && echo username=x-access-token && echo password=` + gitCredentialTestToken + `; }; f`)
	push()
	assert.Equal(before, asked.Load())

	// So does an askpass program, from the environment or from Git's settings.
	askpass := filepath.Join(root, "askpass")
	askpassLog := filepath.Join(root, "askpass.log")
	require.NoError(os.WriteFile(askpass, []byte("#!/bin/sh\n"+
		"echo \"$1\" >>"+shellquote.Join(filepath.ToSlash(askpassLog))+"\n"+
		"case $1 in Username*) echo x-access-token;; *) echo "+gitCredentialTestToken+";; esac\n"), 0o700))
	setGlobalHelper("")
	pushWithAskpass := func() {
		require.NoError(os.RemoveAll(askpassLog))
		push()
		assert.FileExists(askpassLog)
		assert.Equal(before, asked.Load())
	}
	envAskpass := signedIn
	envAskpass.Env = append(slices.Clone(signedIn.Env), "GIT_ASKPASS="+filepath.ToSlash(askpass))
	runner = envAskpass
	pushWithAskpass()
	runner = signedIn
	git(worktree, "config", "--global", "core.askPass", filepath.ToSlash(askpass))
	pushWithAskpass()

	// The route demands the daemon token even with API authentication off.
	request := map[string]any{"protocol": "http", "host": host}
	path := "/workspaces/" + created.ID + "/git-credential"
	status, _ = call(http.MethodPost, path, "", request)
	assert.Equal(http.StatusUnauthorized, status)
	status, _ = call(http.MethodPost, path, daemonToken, request)
	assert.Equal(http.StatusOK, status)
	status, _ = call(http.MethodPost, path, daemonToken, map[string]any{"protocol": "http", "host": "other.test"})
	assert.Equal(http.StatusNotFound, status)
}

func TestGitCredentialHelperStaysSilentWithoutForge(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(configPath, fmt.Appendf(nil, "data_dir = %q\n", filepath.ToSlash(t.TempDir())), 0o600))
	for _, action := range []string{"get", "store", "erase"} {
		var out bytes.Buffer
		cmd := newGitCredentialCommand(strings.NewReader("protocol=https\nhost=github.com\n\n"), &out)
		cmd.SetArgs([]string{"--workspace", "ws-1", "--config", configPath, action})

		require.NoError(t, cmd.ExecuteContext(t.Context()), action)
		assert.Empty(t, out.String(), action)
	}
}
