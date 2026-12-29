package t3code

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/testutil/gitfixture"
)

func TestParsePairTokenAndLoopbackOrigin(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "abc-123-xyz", ParsePairToken("Scan QR:\n  Token: abc-123-xyz\n"))
	assert.Empty(t, ParsePairToken("no token here"))

	assert.True(t, IsLoopbackOrigin("http://127.0.0.1:3774"))
	assert.True(t, IsLoopbackOrigin("http://localhost:3774"))
	assert.True(t, IsLoopbackOrigin("http://[::1]:3774"))
	assert.False(t, IsLoopbackOrigin("https://example.com"))
	assert.False(t, IsLoopbackOrigin("ftp://127.0.0.1:3774"))
	assert.False(t, IsLoopbackOrigin("http://user@127.0.0.1:3774"))
	assert.False(t, IsLoopbackOrigin("http://127.0.0.1:3774/elsewhere"))
}

func TestNormalizeGitRemote(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "github.com/org/repo", normalizeGitRemote("https://github.com/Org/Repo.git"))
	assert.Equal(t, "github.com/org/repo", normalizeGitRemote("git@github.com:org/repo.git"))
	assert.Equal(t, "github.com/org/repo", normalizeGitRemote("ssh://git@github.com/org/repo"))
	// As in T3 Code, trailing slashes and ".git" in any case go.
	assert.Equal(t, "github.com/org/repo", normalizeGitRemote("https://github.com/org/repo.git/"))
	assert.Equal(t, "github.com/org/repo", normalizeGitRemote("https://github.com/org/repo.GIT"))
	// The configured remote keeps its port in every form.
	for _, form := range []string{
		"https://git.example.com:8443/Org/Repo.git",
		"ssh://git@git.example.com:8443/org/repo",
		"git.example.com:8443/org/repo",
	} {
		assert.Equal(t, "git.example.com:8443/org/repo", normalizeGitRemote(form), form)
	}
	assert.NotEqual(t, normalizeGitRemote("https://git.example.com:8443/org/repo"), normalizeGitRemote("https://git.example.com/org/repo"))
	// An SSH remote's path can start with digits; it is not a port.
	assert.Equal(t, "git.example.com/123/repo", normalizeGitRemote("git@git.example.com:123/repo.git"))
	assert.NotEqual(t, normalizeGitRemote("git@git.example.com:8443/org/repo.git"), normalizeGitRemote("https://git.example.com:8443/org/repo.git"))
	// Bracketed IPv6 hosts keep their colons.
	assert.Equal(t, "[::1]:8443/acme/widgets", normalizeGitRemote("https://[::1]:8443/acme/widgets"))
	assert.Equal(t, "[::1]:8443/acme/widgets", normalizeGitRemote("[::1]:8443/acme/widgets"))
	assert.Equal(t, "[::1]/123/repo", normalizeGitRemote("git@[::1]:123/repo.git"))
	assert.Equal(t, "[::1]/org/repo", normalizeGitRemote("git@[::1]:org/repo.git"))
	assert.NotEqual(t, normalizeGitRemote("git@[::1]:8443/org/repo"), normalizeGitRemote("https://[::1]:8443/org/repo"))
	assert.Equal(t, "github.com/org/repo", normalizeGitRemote("github.com:org/repo"))
	assert.Equal(t, "github.com/org/repo", normalizeGitRemote("github.com/org/repo"))
}

const fakeCookie = "t3_session=secret-cookie"

// fakeT3 is a T3 Code server that speaks the HTTP and WebSocket RPC calls
// Forge makes, records them, and counts every HTTP request.
type fakeT3 struct {
	t             *testing.T
	srv           *httptest.Server
	projects      []map[string]any
	settings      map[string]any
	sessionStatus atomic.Int32
	requests      atomic.Int32
	// firstLaunch makes the first launch "drop" its reply or "fail".
	firstLaunch   atomic.Value
	launchReplies atomic.Int32
	// echoThread, when set, is the thread id T3 answers instead of the
	// requested one.
	echoThread atomic.Value
	// forceStopOutcome is the outcome T3 answers a force-stop with.
	forceStopOutcome atomic.Value
	// providers is what server.getConfig lists.
	providers      []map[string]any
	mu             sync.Mutex
	rpcs           []fakeRPC
	createdProject map[string]any
	// shell is the body GET /api/orchestration/shell answers.
	shell string
}

type fakeRPC struct {
	Tag     string
	Payload map[string]any
}

func newFakeT3(t *testing.T) *fakeT3 {
	t.Helper()
	f := &fakeT3{t: t, settings: map[string]any{"defaultRuntimeMode": "full-access"}}
	f.sessionStatus.Store(http.StatusOK)
	f.firstLaunch.Store("")
	f.echoThread.Store("")
	f.forceStopOutcome.Store("killed")
	f.providers = []map[string]any{{
		"instanceId": "codex", "driver": "codex", "enabled": true, "status": "ready",
		"models": []map[string]any{{"slug": "gpt-default", "isDefault": true}},
	}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeT3) calls(tag string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, rpc := range f.rpcs {
		if rpc.Tag == tag {
			out = append(out, rpc.Payload)
		}
	}
	return out
}

func (f *fakeT3) serve(w http.ResponseWriter, r *http.Request) {
	f.requests.Add(1)
	authed := r.Header.Get("Cookie") == fakeCookie
	switch r.URL.Path {
	case "/.well-known/t3/environment":
		_, _ = w.Write([]byte(`{"environmentId":"env-1","orchestrationProtocolVersion":2,"serverVersion":"0.1.13"}`))
	case "/api/auth/session":
		if status := int(f.sessionStatus.Load()); status != http.StatusOK {
			http.Error(w, "unavailable", status)
			return
		}
		if !authed {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"authenticated":true}`))
	case "/api/auth/browser-session":
		http.SetCookie(w, &http.Cookie{Name: "t3_session", Value: "secret-cookie", Path: "/"})
	case "/api/projects":
		if !authed {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		resp, err := json.Marshal(map[string]any{"projects": f.projects})
		f.mu.Unlock()
		assert.NoError(f.t, err)
		_, _ = w.Write(resp)
	case "/api/projects/mutate":
		var body map[string]any
		_ = json.UnmarshalRead(r.Body, &body)
		f.mu.Lock()
		f.createdProject = body
		f.mu.Unlock()
		resp, err := json.Marshal(map[string]any{"id": body["projectId"], "title": body["title"], "workspaceRoot": body["workspaceRoot"]})
		assert.NoError(f.t, err)
		_, _ = w.Write(resp)
	case "/api/orchestration/shell":
		if !authed || r.Header.Get("X-T3-Orchestration-Protocol") != "2" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		// Without these, T3 Code also sends every older settled thread.
		if q := r.URL.Query(); q.Get("omitOlderSettled") != "1" || q.Get("omitIdleSubagents") != "1" {
			http.Error(w, "full snapshot", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(f.shell))
	case "/ws":
		if !authed {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		f.serveRPC(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeT3) serveRPC(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	_, data, err := conn.Read(r.Context())
	if err != nil {
		return
	}
	var req struct {
		ID      string         `json:"id"`
		Tag     string         `json:"tag"`
		Payload map[string]any `json:"payload"`
	}
	if json.Unmarshal(data, &req) != nil {
		return
	}
	f.mu.Lock()
	f.rpcs = append(f.rpcs, fakeRPC{Tag: req.Tag, Payload: req.Payload})
	f.mu.Unlock()
	var value any = map[string]any{}
	switch req.Tag {
	case "orchestration.launchThread":
		if f.launchReplies.Add(1) == 1 {
			switch f.firstLaunch.Load() {
			case "drop":
				return
			case "fail":
				failure, err := json.Marshal(map[string]any{
					"_tag": "Exit", "requestId": req.ID,
					"exit": map[string]any{"_tag": "Failure", "cause": "projection read failed"},
				})
				assert.NoError(f.t, err)
				_ = conn.Write(r.Context(), websocket.MessageText, failure)
				return
			}
		}
		threadID, _ := req.Payload["threadId"].(string)
		if echo, _ := f.echoThread.Load().(string); echo != "" {
			threadID = echo
		}
		value = map[string]any{"threadId": threadID}
	case "server.getSettings":
		f.mu.Lock()
		value = f.settings
		f.mu.Unlock()
	case "server.getConfig":
		f.mu.Lock()
		value = map[string]any{"providers": f.providers}
		f.mu.Unlock()
	case "orchestration.forceStopThread":
		value = map[string]any{"outcome": f.forceStopOutcome.Load(), "sharedWithThreadIds": []string{}}
	}
	reply, err := json.Marshal(map[string]any{
		"_tag": "Exit", "requestId": req.ID,
		"exit": map[string]any{"_tag": "Success", "value": value},
	})
	assert.NoError(f.t, err)
	_ = conn.Write(r.Context(), websocket.MessageText, reply)
}

func (f *fakeT3) client(t *testing.T, pid *atomic.Int32, pairCalls *atomic.Int32) *Client {
	t.Helper()
	return f.clientAt(filepath.Join(t.TempDir(), "t3code-session.json"), pid, pairCalls)
}

// clientAt is a client that keeps its session at sessionPath, as a new Forge
// process would.
func (f *fakeT3) clientAt(sessionPath string, pid *atomic.Int32, pairCalls *atomic.Int32) *Client {
	return NewClient(
		sessionPath,
		WithRuntimeStateReader(func(string) (*RuntimeState, error) {
			return &RuntimeState{Version: 1, PID: int(pid.Load()), Port: 3774, Origin: f.srv.URL}, nil
		}),
		WithPairTokenFunc(func(context.Context, string, *RuntimeState) (string, error) {
			pairCalls.Add(1)
			return "pair-token-1", nil
		}),
	)
}

// launch prepares and sends a launch of a thread named threadID.
func launch(ctx context.Context, client *Client, threadID string, req LaunchThreadRequest) (*PreparedLaunch, error) {
	req.ThreadID = threadID
	prepared, err := client.PrepareLaunch(ctx, req)
	if err != nil {
		return nil, err
	}
	return prepared, client.SendLaunch(ctx, prepared)
}

func TestClientLaunchThreadPairsAndUsesExistingWorktree(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	worktreeDir := gitfixture.ScratchDir(t)
	gitfixture.Run(t, worktreeDir, "init", "-q")
	gitfixture.Run(t, worktreeDir, "checkout", "-q", "-b", "feat/demo")
	fake := newFakeT3(t)
	fake.projects = []map[string]any{{
		"id": "proj-1", "title": "demo", "workspaceRoot": worktreeDir,
		"defaultModelSelection": map[string]any{"instanceId": "claudeAgent", "model": "claude-sonnet-4-6"},
	}}
	fake.settings = map[string]any{
		"defaultRuntimeMode": "full-access",
		"projectSettingsOverrides": map[string]any{
			"proj-1": map[string]any{"defaultRuntimeMode": "approval-required"},
		},
	}
	var pid, pairCalls atomic.Int32
	pid.Store(int32(os.Getpid()))
	sessionPath := filepath.Join(t.TempDir(), "t3code-session.json")
	client := fake.clientAt(sessionPath, &pid, &pairCalls)

	res, err := launch(ctx, client, "thread-42", LaunchThreadRequest{
		WorktreePath:   worktreeDir,
		Title:          "PR #42",
		InitialMessage: "    indented code\nkeep trailing space ",
	})
	require.NoError(t, err)
	assert.Equal(t, "env-1", res.EnvironmentID)
	assert.Equal(t, "proj-1", res.ProjectID)
	assert.Equal(t, int32(1), pairCalls.Load())

	launches := fake.calls("orchestration.launchThread")
	require.Len(t, launches, 1)
	launched := launches[0]
	strategy, ok := launched["workspaceStrategy"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "existing_worktree", strategy["type"])
	assert.Equal(t, worktreeDir, strategy["worktreePath"])
	assert.Equal(t, "feat/demo", strategy["branch"])
	assert.Equal(t, "approval-required", launched["runtimeMode"], "the project's T3 runtime mode wins over the global one")
	assert.Equal(t, "thread-42", launched["threadId"], "T3 Code starts the thread Forge named")
	initialMsg, ok := launched["initialMessage"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "    indented code\nkeep trailing space ", initialMsg["text"])

	// A restarted Forge reuses the saved cookie without pairing again.
	restarted := fake.clientAt(sessionPath, &pid, &pairCalls)
	_, err = launch(ctx, restarted, "thread-43", LaunchThreadRequest{WorktreePath: worktreeDir, Title: "Blank launch"})
	require.NoError(t, err)
	assert.Equal(t, int32(1), pairCalls.Load())
	launches = fake.calls("orchestration.launchThread")
	require.Len(t, launches, 2)
	_, hasInitial := launches[1]["initialMessage"]
	assert.False(t, hasInitial)
	assert.NotEqual(t, launches[0]["commandId"], launches[1]["commandId"])
}

func TestEnsureSessionReturnsCachedSessionWithoutCallingT3(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fake := newFakeT3(t)
	var pid, pairCalls atomic.Int32
	pid.Store(100)
	client := fake.client(t, &pid, &pairCalls)

	first, err := client.EnsureSession(ctx, false)
	require.NoError(t, err)
	require.Equal(t, int32(1), pairCalls.Load())
	before := fake.requests.Load()

	second, err := client.EnsureSession(ctx, false)
	require.NoError(t, err)
	assert.Equal(t, first.CookieValue, second.CookieValue)
	assert.Equal(t, before, fake.requests.Load(), "a cached session for the same server needs no request to T3")

	// A restarted server is checked again before its session is trusted.
	pid.Store(101)
	_, err = client.EnsureSession(ctx, false)
	require.NoError(t, err)
	assert.Greater(t, fake.requests.Load(), before)
	assert.Equal(t, int32(1), pairCalls.Load(), "the still-valid cookie is kept")
}

func TestEnsureSessionDoesNotPairWhenTheSessionCheckFails(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fake := newFakeT3(t)
	var pid, pairCalls atomic.Int32
	pid.Store(100)
	client := fake.client(t, &pid, &pairCalls)
	_, err := client.EnsureSession(ctx, false)
	require.NoError(t, err)

	fake.sessionStatus.Store(http.StatusInternalServerError)
	pid.Store(101)
	_, err = client.EnsureSession(ctx, false)
	require.Error(t, err)
	assert.Equal(t, int32(1), pairCalls.Load(), "a failed check says nothing about the cookie")
}

func TestLaunchThreadMatchesProjectOnTheSameGitHost(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	worktreeDir := gitfixture.ScratchDir(t)
	gitfixture.Run(t, worktreeDir, "init", "-q")
	gitfixture.Run(t, worktreeDir, "remote", "add", "origin", "git@github.com:acme/widgets.git")
	fake := newFakeT3(t)
	fake.projects = []map[string]any{
		{
			"id": "other-host", "title": "widgets", "workspaceRoot": t.TempDir(),
			"repositoryIdentity": map[string]any{"canonicalKey": "gitlab.example.com/acme/widgets", "owner": "acme", "name": "widgets"},
		},
		{
			"id": "same-host", "title": "widgets", "workspaceRoot": t.TempDir(),
			"repositoryIdentity": map[string]any{"canonicalKey": "github.com/acme/widgets", "owner": "acme", "name": "widgets"},
		},
	}
	var pid, pairCalls atomic.Int32
	pid.Store(100)
	client := fake.client(t, &pid, &pairCalls)

	res, err := launch(ctx, client, "thread-1", LaunchThreadRequest{WorktreePath: worktreeDir, RepoOwner: "acme", RepoName: "widgets"})
	require.NoError(t, err)
	assert.Equal(t, "same-host", res.ProjectID)

	// With only the other host's project, Forge creates one instead of
	// borrowing a project for a different repository, even one whose root
	// contains the worktree.
	fake.mu.Lock()
	fake.projects = fake.projects[:1]
	fake.projects[0]["workspaceRoot"] = filepath.Dir(worktreeDir)
	fake.mu.Unlock()
	res, err = launch(ctx, client, "thread-2", LaunchThreadRequest{WorktreePath: worktreeDir, RepoOwner: "acme", RepoName: "widgets"})
	require.NoError(t, err)
	assert.NotEqual(t, "other-host", res.ProjectID)
	fake.mu.Lock()
	created := fake.createdProject
	fake.mu.Unlock()
	require.NotNil(t, created)
	assert.Equal(t, worktreeDir, created["workspaceRoot"])
}

// With no default model, T3 Code v0.1.13's composer takes the first provider
// group before any other, and never a provider in error.
func TestLaunchWithoutADefaultModelPicksTheProviderT3CodeWould(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	worktreeDir := t.TempDir()
	provider := func(id, status string) map[string]any {
		return map[string]any{
			"instanceId": id, "driver": id, "enabled": true, "status": status,
			"models": []map[string]any{{"slug": id + "-model", "isDefault": true}},
		}
	}
	// instances configures provider instances in the machine's settings.
	instances := func(ids ...string) map[string]any {
		out := map[string]any{}
		for _, id := range ids {
			out[id] = map[string]any{"driver": "opencode", "enabled": true}
		}
		return map[string]any{"providerInstances": out}
	}
	for name, tc := range map[string]struct {
		providers []map[string]any
		settings  map[string]any
		want      string
	}{
		"a first group with a warning beats a later ready provider": {
			[]map[string]any{provider("codex", "warning"), provider("claudeAgent", "ready")}, nil, "codex-model",
		},
		"a warning with a working sub-provider counts as ready": {
			[]map[string]any{
				{
					"instanceId": "opencode", "driver": "opencode", "enabled": true, "status": "warning",
					"subProviders": []map[string]any{{"name": "broken", "unavailableReason": "signed out"}, {"name": "works"}},
					"models":       []map[string]any{{"slug": "works-model", "subProvider": "works"}},
				},
				func() map[string]any {
					p := provider("opencode-2", "ready")
					p["driver"] = "opencode"
					return p
				}(),
			}, instances("opencode", "opencode-2"), "works-model",
		},
		"a provider listing no models is passed over": {
			[]map[string]any{func() map[string]any {
				p := provider("codex", "ready")
				p["models"] = []map[string]any{}
				return p
			}(), provider("claudeAgent", "ready")}, nil, "claudeAgent-model",
		},
		"a provider the machine disabled is never picked": {
			// T3 Code lists an instance as enabled when any project enables
			// it, but the machine's setting decides for this project.
			[]map[string]any{provider("codex", "error"), provider("claudeAgent", "ready")},
			map[string]any{"providerInstances": map[string]any{"claudeAgent": map[string]any{"driver": "claudeAgent", "enabled": false}}},
			"",
		},
		"a provider in error is never picked": {
			[]map[string]any{provider("codex", "error")}, nil, "",
		},
		"an unavailable first group falls through to the next": {
			[]map[string]any{func() map[string]any {
				p := provider("codex", "ready")
				p["availability"] = "unavailable"
				return p
			}(), provider("claudeAgent", "warning")}, nil, "claudeAgent-model",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeT3(t)
			fake.projects = []map[string]any{{"id": "proj-1", "title": "demo", "workspaceRoot": worktreeDir}}
			fake.providers = tc.providers
			if tc.settings != nil {
				tc.settings["defaultRuntimeMode"] = "full-access"
				fake.settings = tc.settings
			}
			var pid, pairCalls atomic.Int32
			pid.Store(100)
			_, err := launch(ctx, fake.client(t, &pid, &pairCalls), "thread-1", LaunchThreadRequest{WorktreePath: worktreeDir})
			if tc.want == "" {
				require.Error(t, err)
				assert.Empty(t, fake.calls("orchestration.launchThread"))
				return
			}
			require.NoError(t, err)
			launches := fake.calls("orchestration.launchThread")
			require.Len(t, launches, 1)
			selection, _ := launches[0]["modelSelection"].(map[string]any)
			assert.Equal(t, tc.want, selection["model"])
		})
	}
}

// T3 Code v0.1.13 keys a repository by host and path without a port
// (parseGitRemoteRepository), so Forge joins the project T3 Code itself
// would give the worktree.
func TestLaunchMatchesProjectByT3RepositoryIdentity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	identity := func(key, remote string) map[string]any {
		return map[string]any{"canonicalKey": key, "locator": map[string]any{"source": "git-remote", "remoteName": "origin", "remoteUrl": remote}}
	}
	// T3 Code keys a fork by its upstream remote and records its origin.
	forkIdentity := identity("github.com/acme/widgets", "git@github.com:acme/widgets.git")
	forkIdentity["origin"] = map[string]any{"canonicalKey": "github.com/someone/widgets", "remoteUrl": "git@github.com:someone/widgets.git"}
	for name, tc := range map[string]struct {
		origin   string
		identity map[string]any
		match    bool
	}{
		"portless key matches a ported remote": {
			"https://git.example.com:3000/acme/widgets.git", identity("git.example.com/acme/widgets", "git@git.example.com:acme/widgets.git"), true,
		},
		"same port matches": {
			"https://git.example.com:3000/acme/widgets.git", identity("git.example.com/acme/widgets", "https://git.example.com:3000/acme/widgets.git"), true,
		},
		"T3 Code's key names one repository on every port": {
			"https://git.example.com:3000/acme/widgets.git", identity("git.example.com/acme/widgets", "https://git.example.com/acme/widgets.git"), true,
		},
		"key resolves an SSH host alias": {
			"git@github.com:acme/widgets.git", identity("github.com/acme/widgets", "git@github-work:acme/widgets.git"), true,
		},
		"the same SSH host alias": {
			"git@github-work:acme/widgets.git", identity("github.com/acme/widgets", "git@github-work:acme/widgets.git"), true,
		},
		"GitLab's SSH over port 443": {
			"ssh://git@altssh.gitlab.com:443/group/project.git", identity("gitlab.com/group/project", "https://gitlab.com/group/project.git"), true,
		},
		"Bitbucket Cloud's SSH host": {
			"git@altssh.bitbucket.org:acme/widgets.git", identity("bitbucket.org/acme/widgets", "https://bitbucket.org/acme/widgets.git"), true,
		},
		"bracketed IPv6 key": {
			"ssh://git@[fd00::1]:2222/acme/widgets.git", identity("[fd00::1]/acme/widgets", "ssh://git@[fd00::1]:2222/acme/widgets.git"), true,
		},
		"another host": {
			"https://git.example.com/acme/widgets.git", identity("gitlab.example.com/acme/widgets", "https://gitlab.example.com/acme/widgets.git"), false,
		},
		"a fork's origin, not its upstream, names the project": {
			"git@github.com:someone/widgets.git", forkIdentity, true,
		},
		"the upstream does not claim a fork's project": {
			"git@github.com:acme/widgets.git", forkIdentity, false,
		},
		"a locator without a key must match exactly": {
			"https://git.example.com:3000/acme/widgets.git",
			map[string]any{"locator": map[string]any{"source": "git-remote", "remoteName": "origin", "remoteUrl": "https://git.example.com/acme/widgets.git"}},
			false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			worktreeDir := gitfixture.ScratchDir(t)
			gitfixture.Run(t, worktreeDir, "init", "-q")
			gitfixture.Run(t, worktreeDir, "remote", "add", "origin", tc.origin)
			fake := newFakeT3(t)
			fake.projects = []map[string]any{{
				"id": "repo-project", "title": "widgets", "workspaceRoot": t.TempDir(), "repositoryIdentity": tc.identity,
			}}
			var pid, pairCalls atomic.Int32
			pid.Store(100)
			res, err := launch(ctx, fake.client(t, &pid, &pairCalls), "thread-1", LaunchThreadRequest{WorktreePath: worktreeDir})
			require.NoError(t, err)
			assert.Equal(t, tc.match, res.ProjectID == "repo-project", "project %s", res.ProjectID)
		})
	}
}

// A repository inside another's folder never joins the outer repository's
// project, even before T3 Code has worked out that project's identity.
func TestLaunchDoesNotJoinAnEnclosingRepositorysProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	outer := gitfixture.ScratchDir(t)
	gitfixture.Run(t, outer, "init", "-q")
	gitfixture.Run(t, outer, "remote", "add", "origin", "git@github.com:acme/outer.git")
	// Fixtures are made outside every repository, then moved into place.
	made := gitfixture.ScratchDir(t)
	gitfixture.Run(t, made, "init", "-q")
	gitfixture.Run(t, made, "remote", "add", "origin", "git@github.com:acme/inner.git")
	inner := filepath.Join(outer, "vendor", "inner")
	require.NoError(t, os.MkdirAll(filepath.Dir(inner), 0o755))
	require.NoError(t, os.Rename(made, inner))
	fake := newFakeT3(t)
	fake.projects = []map[string]any{{"id": "outer", "title": "outer", "workspaceRoot": outer}}
	var pid, pairCalls atomic.Int32
	pid.Store(100)
	res, err := launch(ctx, fake.client(t, &pid, &pairCalls), "thread-1", LaunchThreadRequest{WorktreePath: inner})
	require.NoError(t, err)
	assert.NotEqual(t, "outer", res.ProjectID)
}

// Git checks a branch out in one worktree, so threads of one removed worktree
// share a folder only when they share a branch, even when the folder names
// flatten or cut two branches to the same prefix.
func TestManagedWorktreePathKeepsBranchesApart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fake := newFakeT3(t)
	fake.projects = []map[string]any{{"id": "proj", "title": "widgets", "workspaceRoot": t.TempDir()}}
	var pid, pairCalls atomic.Int32
	pid.Store(100)
	client := fake.client(t, &pid, &pairCalls)
	client.t3Home = t.TempDir()
	removed := filepath.Join(t.TempDir(), "removed")

	path := func(branch string) string {
		t.Helper()
		target, err := client.ManagedWorktreePath(ctx, "proj", removed, branch)
		require.NoError(t, err)
		return target
	}
	target := path("feat/a-b")
	assert.Equal(t, target, path("feat/a-b"))
	assert.NotEqual(t, target, path("feat-a/b"))
	assert.NotEqual(t, path("feature/long-branch-name-one"), path("feature/long-branch-name-two"))
	assert.Regexp(t, `^[0-9a-f]{16}$`, filepath.Base(path("👨‍👩‍👧‍👦-fix")))
}

// Git and T3 Code name a remote with several URLs by its first.
func TestLaunchUsesTheFirstOriginURL(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	worktreeDir := gitfixture.ScratchDir(t)
	gitfixture.Run(t, worktreeDir, "init", "-q")
	gitfixture.Run(t, worktreeDir, "remote", "add", "origin", "git@github.com:acme/first.git")
	gitfixture.Run(t, worktreeDir, "config", "--add", "remote.origin.url", "git@github.com:acme/second.git")
	fake := newFakeT3(t)
	fake.projects = []map[string]any{
		{"id": "second", "title": "second", "workspaceRoot": t.TempDir(), "repositoryIdentity": map[string]any{"canonicalKey": "github.com/acme/second"}},
		{"id": "first", "title": "first", "workspaceRoot": t.TempDir(), "repositoryIdentity": map[string]any{"canonicalKey": "github.com/acme/first"}},
	}
	var pid, pairCalls atomic.Int32
	pid.Store(100)
	res, err := launch(ctx, fake.client(t, &pid, &pairCalls), "thread-1", LaunchThreadRequest{WorktreePath: worktreeDir})
	require.NoError(t, err)
	assert.Equal(t, "first", res.ProjectID)
}

// A shorthand remote names a repository only once git expands it, as in
// T3 Code's own resolver test.
func TestLaunchExpandsAShorthandOrigin(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	worktreeDir := gitfixture.ScratchDir(t)
	gitfixture.Run(t, worktreeDir, "init", "-q")
	gitfixture.Run(t, worktreeDir, "remote", "add", "origin", "gh:acme/widgets.git")
	gitfixture.Run(t, worktreeDir, "config", "url.https://github.com/.insteadOf", "gh:")
	fake := newFakeT3(t)
	fake.projects = []map[string]any{{
		"id": "widgets", "title": "widgets", "workspaceRoot": t.TempDir(),
		"repositoryIdentity": map[string]any{"canonicalKey": "github.com/acme/widgets"},
	}}
	var pid, pairCalls atomic.Int32
	pid.Store(100)
	res, err := launch(ctx, fake.client(t, &pid, &pairCalls), "thread-1", LaunchThreadRequest{WorktreePath: worktreeDir})
	require.NoError(t, err)
	assert.Equal(t, "widgets", res.ProjectID)
}

// T3 Code prefers an active project, and brings back an archived one it
// opens again.
func TestLaunchPrefersAnActiveProjectAndUnarchivesAReusedOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	worktreeDir := gitfixture.ScratchDir(t)
	gitfixture.Run(t, worktreeDir, "init", "-q")
	gitfixture.Run(t, worktreeDir, "remote", "add", "origin", "git@github.com:acme/widgets.git")
	identity := map[string]any{"canonicalKey": "github.com/acme/widgets"}
	archived := map[string]any{
		"id": "archived", "title": "widgets", "workspaceRoot": t.TempDir(),
		"repositoryIdentity": identity, "archivedAt": "2026-01-01T00:00:00Z",
	}
	active := map[string]any{"id": "active", "title": "widgets", "workspaceRoot": t.TempDir(), "repositoryIdentity": identity}

	fake := newFakeT3(t)
	fake.projects = []map[string]any{archived, active}
	var pid, pairCalls atomic.Int32
	pid.Store(100)
	client := fake.client(t, &pid, &pairCalls)
	res, err := launch(ctx, client, "thread-1", LaunchThreadRequest{WorktreePath: worktreeDir})
	require.NoError(t, err)
	assert.Equal(t, "active", res.ProjectID)

	// An active project for the repository beats an archived one rooted at
	// the worktree itself.
	rootedArchive := map[string]any{"id": "rooted", "title": "widgets", "workspaceRoot": worktreeDir, "archivedAt": "2026-01-01T00:00:00Z"}
	fake.mu.Lock()
	fake.projects = []map[string]any{rootedArchive, active}
	fake.mu.Unlock()
	res, err = launch(ctx, client, "thread-3", LaunchThreadRequest{WorktreePath: worktreeDir})
	require.NoError(t, err)
	assert.Equal(t, "active", res.ProjectID)

	fake.mu.Lock()
	fake.projects = []map[string]any{archived}
	assert.Nil(t, fake.createdProject, "an active project needs no change")
	fake.mu.Unlock()
	res, err = launch(ctx, client, "thread-2", LaunchThreadRequest{WorktreePath: worktreeDir})
	require.NoError(t, err)
	assert.Equal(t, "archived", res.ProjectID)
	fake.mu.Lock()
	update := fake.createdProject
	fake.mu.Unlock()
	require.NotNil(t, update)
	assert.Equal(t, "project.update", update["type"])
	assert.Equal(t, "archived", update["projectId"])
	assert.Equal(t, false, update["archived"])
}

// A configured URL that names a host wins over a url.*.insteadOf rewrite,
// even when the host has no dot.
func TestLaunchKeepsAnExplicitOriginHost(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	worktreeDir := gitfixture.ScratchDir(t)
	gitfixture.Run(t, worktreeDir, "init", "-q")
	gitfixture.Run(t, worktreeDir, "remote", "add", "origin", "https://gitlab/acme/widgets.git")
	gitfixture.Run(t, worktreeDir, "config", "url.https://mirror.example.com/.insteadOf", "https://gitlab/")
	fake := newFakeT3(t)
	fake.projects = []map[string]any{{
		"id": "widgets", "title": "widgets", "workspaceRoot": t.TempDir(),
		"repositoryIdentity": map[string]any{"canonicalKey": "gitlab/acme/widgets"},
	}}
	var pid, pairCalls atomic.Int32
	pid.Store(100)
	res, err := launch(ctx, fake.client(t, &pid, &pairCalls), "thread-1", LaunchThreadRequest{WorktreePath: worktreeDir})
	require.NoError(t, err)
	assert.Equal(t, "widgets", res.ProjectID)
}

// A URL with a scheme but no host, such as file:///..., is expanded by git.
func TestLaunchExpandsAHostlessOriginURL(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	worktreeDir := gitfixture.ScratchDir(t)
	gitfixture.Run(t, worktreeDir, "init", "-q")
	gitfixture.Run(t, worktreeDir, "remote", "add", "origin", "file:///repos/widgets.git")
	gitfixture.Run(t, worktreeDir, "config", "url.https://github.com/acme/.insteadOf", "file:///repos/")
	fake := newFakeT3(t)
	fake.projects = []map[string]any{{
		"id": "widgets", "title": "widgets", "workspaceRoot": t.TempDir(),
		"repositoryIdentity": map[string]any{"canonicalKey": "github.com/acme/widgets"},
	}}
	var pid, pairCalls atomic.Int32
	pid.Store(100)
	res, err := launch(ctx, fake.client(t, &pid, &pairCalls), "thread-1", LaunchThreadRequest{WorktreePath: worktreeDir})
	require.NoError(t, err)
	assert.Equal(t, "widgets", res.ProjectID)
}

// T3 Code renames a branch it takes for its own temporary one when a launch
// carries a prompt, so Forge leaves such a name out then.
func TestLaunchKeepsATemporaryLookingBranchFromBeingRenamed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	worktreeDir := gitfixture.ScratchDir(t)
	gitfixture.Run(t, worktreeDir, "init", "-q")
	gitfixture.Run(t, worktreeDir, "checkout", "-q", "-b", "t3/1234abcd")
	fake := newFakeT3(t)
	fake.projects = []map[string]any{{"id": "proj-1", "title": "demo", "workspaceRoot": worktreeDir}}
	var pid, pairCalls atomic.Int32
	pid.Store(100)
	client := fake.client(t, &pid, &pairCalls)
	_, err := launch(ctx, client, "thread-1", LaunchThreadRequest{WorktreePath: worktreeDir, InitialMessage: "fix the bug"})
	require.NoError(t, err)
	_, err = launch(ctx, client, "thread-2", LaunchThreadRequest{WorktreePath: worktreeDir})
	require.NoError(t, err)
	launches := fake.calls("orchestration.launchThread")
	require.Len(t, launches, 2)
	prompted, _ := launches[0]["workspaceStrategy"].(map[string]any)
	assert.NotContains(t, prompted, "branch", "a prompted launch would let T3 Code rename the branch")
	bare, _ := launches[1]["workspaceStrategy"].(map[string]any)
	assert.Equal(t, "t3/1234abcd", bare["branch"])
}

// A detached HEAD has no branch for T3 Code to record.
func TestLaunchSendsNoBranchForADetachedHead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repo := gitfixture.NewRepository(t, false)
	worktreeDir := repo.Dir
	gitfixture.Run(t, worktreeDir, "checkout", "-q", "--detach")
	fake := newFakeT3(t)
	fake.projects = []map[string]any{{"id": "proj-1", "title": "demo", "workspaceRoot": worktreeDir}}
	var pid, pairCalls atomic.Int32
	pid.Store(100)
	_, err := launch(ctx, fake.client(t, &pid, &pairCalls), "thread-1", LaunchThreadRequest{WorktreePath: worktreeDir})
	require.NoError(t, err)
	launches := fake.calls("orchestration.launchThread")
	require.Len(t, launches, 1)
	strategy, _ := launches[0]["workspaceStrategy"].(map[string]any)
	assert.Equal(t, worktreeDir, strategy["worktreePath"])
	assert.NotContains(t, strategy, "branch")
}

func TestForceStopAndSettleThread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fake := newFakeT3(t)
	var pid, pairCalls atomic.Int32
	pid.Store(100)
	client := fake.client(t, &pid, &pairCalls)

	require.NoError(t, client.ForceStopThread(ctx, "thread-42"))
	require.NoError(t, client.SettleThread(ctx, "thread-42"))

	stops := fake.calls("orchestration.forceStopThread")
	require.Len(t, stops, 1)
	assert.Equal(t, map[string]any{"threadId": "thread-42"}, stops[0])
	commands := fake.calls("orchestration.dispatchCommand")
	require.Len(t, commands, 1)
	assert.Equal(t, "thread.settle", commands[0]["type"])
	assert.Equal(t, "thread-42", commands[0]["threadId"])

	// T3 Code answers "releasing" when teardown outlasts its wait, so the
	// agent may still run.
	fake.forceStopOutcome.Store("releasing")
	require.Error(t, client.ForceStopThread(ctx, "thread-42"))
}

func TestInvalidatedSessionIsNotReloadedFromDisk(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fake := newFakeT3(t)
	var pid, pairCalls atomic.Int32
	pid.Store(100)
	client := fake.client(t, &pid, &pairCalls)
	session, err := client.EnsureSession(ctx, false)
	require.NoError(t, err)

	// T3 rejected the cookie: the next request pairs again rather than
	// trusting the copy saved on disk.
	client.InvalidateSession(session.CookieValue)
	_, err = client.EnsureSession(ctx, false)
	require.NoError(t, err)
	assert.Equal(t, int32(2), pairCalls.Load())
}

func TestServerAbsentOnlyWhenConfirmed(t *testing.T) {
	t.Parallel()
	absent := NewClient("", WithRuntimeStateReader(func(string) (*RuntimeState, error) {
		return nil, ErrServerUnavailable
	}))
	assert.True(t, absent.ServerAbsent())
	unreadable := NewClient("", WithRuntimeStateReader(func(string) (*RuntimeState, error) {
		return nil, os.ErrPermission
	}))
	assert.False(t, unreadable.ServerAbsent(), "an unreadable runtime file does not prove the server is gone")
}

func TestServerAbsentReadsTheRuntimeFile(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	client := NewClient("", WithT3Home(home))
	assert.True(t, client.ServerAbsent(), "no runtime file means no server")

	require.NoError(t, os.MkdirAll(filepath.Join(home, "userdata"), 0o755))
	runtimeFile := filepath.Join(home, "userdata", "server-runtime.json")
	require.NoError(t, os.WriteFile(runtimeFile, []byte(`{"pid":`+strconv.Itoa(os.Getpid())+`}`), 0o600))
	assert.False(t, client.ServerAbsent(), "a live process with malformed metadata may still run the agent")
}

// The T3 Code desktop app runs its server inside the app and puts the CLI in
// <home>/bin, which is not on the PATH of a daemon started outside a shell.
func TestResolveBinaryFindsTheDesktopAppLauncher(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	client := NewClient("", WithT3Home(home), WithRuntimeStateReader(func(string) (*RuntimeState, error) {
		return &RuntimeState{Version: 1, PID: os.Getpid(), Port: 3773, Origin: "http://127.0.0.1:3773", ServerVersion: "0.1.14"}, nil
	}))
	bin, searched := client.ResolveBinary()
	assert.Empty(t, bin)

	launcher := filepath.Join(home, "bin", "t3")
	service := filepath.Join(home, "runtime", "versions", "0.1.14", "t3")
	if runtime.GOOS == "windows" {
		launcher += ".cmd"
		service += ".exe"
		shim := filepath.Join(home, ".local", "bin", "t3.cmd")
		require.NoError(t, os.MkdirAll(filepath.Dir(shim), 0o755))
		require.NoError(t, os.WriteFile(shim, nil, 0o755))
		bin, _ = client.ResolveBinary()
		assert.Equal(t, shim, bin)
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(launcher), 0o755))
	require.NoError(t, os.WriteFile(launcher, []byte("#!/bin/sh\n"), 0o755))
	assert.Contains(t, searched, launcher)
	assert.Contains(t, searched, service)
	bin, _ = client.ResolveBinary()
	assert.Equal(t, launcher, bin)
	available, reason := client.CheckAvailable()
	assert.True(t, available, reason)

	require.NoError(t, os.MkdirAll(filepath.Dir(service), 0o755))
	require.NoError(t, os.WriteFile(service, nil, 0o755))
	bin, _ = client.ResolveBinary()
	assert.Equal(t, service, bin)
}

// The cases follow T3 Code v0.1.13's resolveProjectSettings and its
// composer's provider fallback.
func TestLaunchUsesTheModelT3CodeWouldPick(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	worktreeDir := t.TempDir()
	legacyProject := map[string]any{
		"id": "proj-1", "title": "demo", "workspaceRoot": worktreeDir,
		"defaultModelSelection": map[string]any{"instanceId": "codex", "model": "legacy"},
	}
	plainProject := map[string]any{"id": "proj-1", "title": "demo", "workspaceRoot": worktreeDir}
	model := func(instance, name string) map[string]any {
		return map[string]any{"instanceId": instance, "model": name}
	}
	override := func(fields map[string]any) map[string]any {
		return map[string]any{"proj-1": fields}
	}
	for name, tc := range map[string]struct {
		project  map[string]any
		settings map[string]any
		want     string
	}{
		"project override beats legacy and user default": {legacyProject, map[string]any{
			"defaultModelSelection":    model("codex", "global"),
			"projectSettingsOverrides": override(map[string]any{"defaultModelSelection": model("codex", "project")}),
		}, "project"},
		"legacy project model beats user default until folded": {legacyProject, map[string]any{
			"defaultModelSelection": model("codex", "global"),
		}, "legacy"},
		"folded settings ignore the legacy model": {legacyProject, map[string]any{
			"defaultModelSelection": model("codex", "global"), "projectSettingsFolded": true,
		}, "global"},
		"fallback model is only for exhausted limits": {plainProject, map[string]any{
			"fallbackModelSelection": model("codex", "fallback"),
		}, "gpt-default"},
		"a stored null override clears the project's default": {legacyProject, map[string]any{
			"defaultModelSelection":    model("codex", "global"),
			"projectSettingsOverrides": override(map[string]any{"defaultModelSelection": nil}),
		}, "gpt-default"},
		"an override for a provider the project disabled is skipped": {plainProject, map[string]any{
			"defaultModelSelection": model("codex", "global"),
			"projectSettingsOverrides": override(map[string]any{
				"defaultModelSelection": model("claudeAgent", "project"),
				"providerInstances":     map[string]any{"claudeAgent": map[string]any{"enabled": false}},
			}),
		}, "global"},
		"a hidden override model is skipped": {plainProject, map[string]any{
			"defaultModelSelection":    model("codex", "global"),
			"projectSettingsOverrides": override(map[string]any{"defaultModelSelection": model("codex", "hidden")}),
			"providerModelPreferences": map[string]any{"codex": map[string]any{"hiddenModels": []string{"hidden"}}},
		}, "global"},
		"a hidden custom model still counts": {plainProject, map[string]any{
			"defaultModelSelection":    model("codex", "global"),
			"projectSettingsOverrides": override(map[string]any{"defaultModelSelection": model("codex", "mine")}),
			"providerModelPreferences": map[string]any{"codex": map[string]any{"hiddenModels": []string{"mine"}}},
			"providerInstances":        map[string]any{"codex": map[string]any{"config": map[string]any{"customModels": []any{map[string]any{"slug": "mine"}}}}},
		}, "mine"},
		"a machine config that disables the default's provider falls through to the scan": {plainProject, map[string]any{
			"defaultModelSelection": model("codex", "global"),
			"providerInstances":     map[string]any{"codex": map[string]any{"driver": "codex", "config": map[string]any{"enabled": false}}},
		}, "claude-default"},
		"a driver config of an unexpected shape is ignored, as T3 Code does": {plainProject, map[string]any{
			"defaultModelSelection": model("codex", "global"),
			"providerInstances": map[string]any{
				"codex":       map[string]any{"driver": "codex", "config": map[string]any{"enabled": nil}},
				"cursor":      map[string]any{"driver": "cursor", "config": "set by hand"},
				"claudeAgent": map[string]any{"driver": "claudeAgent", "config": map[string]any{"enabled": "yes", "customModels": 3}},
			},
		}, "global"},
		"a project can enable a provider the machine disabled": {plainProject, map[string]any{
			"defaultModelSelection":    model("codex", "global"),
			"providerInstances":        map[string]any{"codex": map[string]any{"driver": "codex", "enabled": false}},
			"projectSettingsOverrides": override(map[string]any{"providerInstances": map[string]any{"codex": map[string]any{"enabled": true}}}),
		}, "global"},
		"an unconfigured instance of an opt-in driver is off": {plainProject, map[string]any{
			"defaultModelSelection": model("cursor", "global"),
		}, "gpt-default"},
		"the provider scan skips a disabled provider and prefers a built-in model": {plainProject, map[string]any{
			"projectSettingsOverrides": override(map[string]any{
				"providerInstances": map[string]any{"codex": map[string]any{"enabled": false}},
			}),
		}, "claude-default"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := newFakeT3(t)
			fake.projects = []map[string]any{tc.project}
			fake.providers = append(fake.providers, map[string]any{
				"instanceId": "claudeAgent", "driver": "claudeAgent", "enabled": true, "status": "ready",
				// T3 Code picks a built-in model over a custom default.
				"models": []map[string]any{
					{"slug": "claude-custom", "isDefault": true, "isCustom": true},
					{"slug": "claude-default"},
				},
			})
			tc.settings["defaultRuntimeMode"] = "full-access"
			fake.settings = tc.settings
			var pid, pairCalls atomic.Int32
			pid.Store(100)
			_, err := launch(ctx, fake.client(t, &pid, &pairCalls), "thread-1", LaunchThreadRequest{WorktreePath: worktreeDir})
			require.NoError(t, err)
			launches := fake.calls("orchestration.launchThread")
			require.Len(t, launches, 1)
			selection, _ := launches[0]["modelSelection"].(map[string]any)
			assert.Equal(t, tc.want, selection["model"])
		})
	}
}

func TestSendLaunchOutcomes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	worktreeDir := t.TempDir()
	setup := func(t *testing.T) (*fakeT3, *Client) {
		t.Helper()
		fake := newFakeT3(t)
		fake.projects = []map[string]any{{
			"id": "proj-1", "title": "demo", "workspaceRoot": worktreeDir,
			"defaultModelSelection": map[string]any{"instanceId": "codex", "model": "m"},
		}}
		var pid, pairCalls atomic.Int32
		pid.Store(100)
		return fake, fake.client(t, &pid, &pairCalls)
	}

	t.Run("lost reply then replay", func(t *testing.T) {
		t.Parallel()
		fake, client := setup(t)
		fake.firstLaunch.Store("drop")
		_, err := launch(ctx, client, "thread-1", LaunchThreadRequest{WorktreePath: worktreeDir})
		require.NoError(t, err)
		launches := fake.calls("orchestration.launchThread")
		require.Len(t, launches, 2)
		assert.Equal(t, launches[0]["commandId"], launches[1]["commandId"], "the resend replays the same command")
	})

	t.Run("answered failure is not resent", func(t *testing.T) {
		t.Parallel()
		fake, client := setup(t)
		fake.firstLaunch.Store("fail")
		_, err := launch(ctx, client, "thread-1", LaunchThreadRequest{WorktreePath: worktreeDir})
		require.ErrorIs(t, err, ErrLaunchFailed)
		assert.Len(t, fake.calls("orchestration.launchThread"), 1)
	})

	t.Run("another thread id", func(t *testing.T) {
		t.Parallel()
		fake, client := setup(t)
		fake.echoThread.Store("thread-other")
		_, err := launch(ctx, client, "thread-1", LaunchThreadRequest{WorktreePath: worktreeDir})
		require.ErrorContains(t, err, "thread-other")
	})
}
