package workspaceapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/ptyowner"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

type agentHandoffFixture struct {
	handler  *Handler
	database *db.DB
	owner    *initialMessagePTYOwner
	mux      *http.ServeMux
}

func newAgentHandoffFixture(t *testing.T, status string) agentHandoffFixture {
	t.Helper()
	dir := t.TempDir()
	database := dbtest.Open(t)
	owner := newInitialMessagePTYOwner()
	runtime := localruntime.NewManager(localruntime.Options{
		Targets: []localruntime.LaunchTarget{
			{
				Key: "codex", Label: "Codex", Kind: localruntime.LaunchTargetAgent,
				Source: "test", Command: []string{"unused"}, Available: true,
			},
			{
				Key: "shell", Label: "Shell", Kind: localruntime.LaunchTargetShell,
				Source: "test", Command: []string{"sh"}, Available: true,
			},
		},
		PtyOwnerRuntime: owner,
	})
	t.Cleanup(runtime.Shutdown)
	handler := New(Deps{
		DB: database, Workspaces: workspacetest.NewManager(t, database, filepath.Join(dir, "worktrees")),
		Runtime: runtime,
	})
	handler.agentHandoffPollInterval = 10 * time.Millisecond
	handler.agentHandoffTimeout = 2 * time.Second
	worktree := filepath.Join(dir, "workspace")
	seedReadyWorkspaceForRuntimeTokenTest(t, database, worktree)
	if status != "ready" {
		require.NoError(t, database.UpdateWorkspaceStatus(t.Context(), "ws-runtime-token", status, nil))
	}
	mux := http.NewServeMux()
	api := humago.NewWithPrefix(mux, "/api/v1", huma.DefaultConfig("agent handoff test", "1"))
	handler.Register(api)
	return agentHandoffFixture{handler: handler, database: database, owner: owner, mux: mux}
}

func (f agentHandoffFixture) request(t *testing.T, body map[string]any) *http.Request {
	t.Helper()
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	request := httptest.NewRequestWithContext(t.Context(),
		http.MethodPost, "/api/v1/workspaces/ws-runtime-token/runtime/agent-handoffs", bytes.NewReader(encoded),
	)
	request.Header.Set("Content-Type", "application/json")
	return request
}

// serve carries no assertions so it can run on a helper goroutine.
func (f agentHandoffFixture) serve(request *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	f.mux.ServeHTTP(recorder, request)
	return recorder
}

func (f agentHandoffFixture) post(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return f.serve(f.request(t, body))
}

// latestPTY is the terminal of the runtime launched last.
func (f agentHandoffFixture) latestPTY() *initialMessagePTY {
	f.owner.mu.Lock()
	defer f.owner.mu.Unlock()
	return f.owner.pty
}

func TestAgentHandoffLaunchesAndDeliversPrompt(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newAgentHandoffFixture(t, "ready")

	response := fixture.post(t, map[string]any{
		"target_key": "CoDeX", "message": "rebase this pull request\r\nonto main",
	})
	require.Equal(http.StatusOK, response.Code, response.Body.String())

	var body struct {
		Session struct {
			Key           string `json:"key"`
			TargetKey     string `json:"target_key"`
			Kind          string `json:"kind"`
			DisplayRegion string `json:"display_region"`
		} `json:"session"`
		InitialMessage struct {
			TargetKey    string `json:"target_key"`
			State        string `json:"state"`
			MessageBytes int    `json:"message_bytes"`
		} `json:"initial_message"`
	}
	require.NoError(json.NewDecoder(response.Body).Decode(&body))
	assert.NotEmpty(body.Session.Key)
	assert.Equal("codex", body.Session.TargetKey)
	assert.Equal("agent", body.Session.Kind)
	assert.Equal("workflow", body.Session.DisplayRegion)
	assert.Equal("codex", body.InitialMessage.TargetKey)
	assert.Equal(initialMessageDelivered, body.InitialMessage.State)
	assert.Equal(len("rebase this pull request\nonto main"), body.InitialMessage.MessageBytes)
	assert.Equal(
		"\x1b[200~rebase this pull request\nonto main\x1b[201~\r",
		string(fixture.owner.pty.written()),
	)

	sessions := fixture.handler.runtime.ListSessions("ws-runtime-token")
	require.Len(sessions, 1)
	assert.Equal(body.Session.Key, sessions[0].Key)
}

func TestAgentHandoffDeliversToLiveSessionWithoutLaunching(t *testing.T) { //nolint:tparallel // subtests share the live agent and shell PTYs checked by the parent after every rejected request.
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newAgentHandoffFixture(t, "ready")
	worktree := t.TempDir()
	agent, err := fixture.handler.runtime.Launch(t.Context(), "ws-runtime-token", worktree, "codex")
	require.NoError(err)
	agentPTY := fixture.latestPTY()
	shell, err := fixture.handler.runtime.Launch(t.Context(), "ws-runtime-token", worktree, "shell")
	require.NoError(err)
	shellPTY := fixture.latestPTY()
	require.NotSame(agentPTY, shellPTY)

	// target_key names a different, unknown agent: the live session decides.
	// The runtime reads the agent's bracketed-paste announcement on its own
	// goroutine, and a live-session handoff does not wait for it.
	var response *httptest.ResponseRecorder
	require.Eventually(func() bool {
		response = fixture.post(t, map[string]any{
			"session_key": agent.Key, "target_key": "missing", "message": "rebase this\r\nonto main",
		})
		return response.Code != http.StatusBadRequest
	}, 2*time.Second, 5*time.Millisecond)
	require.Equal(http.StatusOK, response.Code, response.Body.String())
	var body struct {
		Session struct {
			Key string `json:"key"`
		} `json:"session"`
		InitialMessage struct {
			TargetKey    string `json:"target_key"`
			State        string `json:"state"`
			MessageBytes int    `json:"message_bytes"`
		} `json:"initial_message"`
	}
	require.NoError(json.NewDecoder(response.Body).Decode(&body))
	assert.Equal(agent.Key, body.Session.Key)
	assert.Equal("codex", body.InitialMessage.TargetKey)
	assert.Equal(initialMessageDelivered, body.InitialMessage.State)
	assert.Equal(len("rebase this\nonto main"), body.InitialMessage.MessageBytes)
	assert.Equal("\x1b[200~rebase this\nonto main\x1b[201~\r", string(agentPTY.written()))

	// A quick action can run again in the same session.
	response = fixture.post(t, map[string]any{"session_key": agent.Key, "message": "rebase this\nonto main"})
	require.Equal(http.StatusOK, response.Code, response.Body.String())
	assert.Equal(
		"\x1b[200~rebase this\nonto main\x1b[201~\r\x1b[200~rebase this\nonto main\x1b[201~\r",
		string(agentPTY.written()),
	)

	refused := []struct {
		name string
		body map[string]any
		code int
		want string
	}{
		{
			name: "shell session", body: map[string]any{"session_key": shell.Key, "message": "rm -rf build"},
			code: http.StatusConflict, want: "agent runtime session is not live",
		},
		{
			name: "unknown session", body: map[string]any{"session_key": "nope", "message": "hi"},
			code: http.StatusConflict, want: "agent runtime session is not live",
		},
		{
			name: "blank message", body: map[string]any{"session_key": agent.Key, "message": " \n"},
			code: http.StatusBadRequest, want: "must not be blank",
		},
		{
			name: "ACP options",
			body: map[string]any{"session_key": agent.Key, "message": "hi", "acp_options": map[string]string{"model": "deep"}},
			code: http.StatusBadRequest, want: "acp_options apply only to a newly launched chat",
		},
	}
	written := string(agentPTY.written())
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			response := fixture.post(t, tc.body)
			assert.Equal(tc.code, response.Code, response.Body.String())
			assert.Contains(response.Body.String(), tc.want)
		})
	}
	assert.Equal(written, string(agentPTY.written()))
	assert.Empty(shellPTY.written())
	assert.Len(fixture.handler.runtime.ListSessions("ws-runtime-token"), 2)
}

func TestAgentHandoffToLiveSessionRefusesWhenInputModeIsNotReady(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newAgentHandoffFixture(t, "ready")
	fixture.owner.setEmitBracketedPaste(false)
	agent, err := fixture.handler.runtime.Launch(t.Context(), "ws-runtime-token", t.TempDir(), "codex")
	require.NoError(err)

	// A wait for the mode would end in the fixture's handoff timeout instead.
	response := fixture.post(t, map[string]any{"session_key": agent.Key, "message": "triage this"})
	assert.Equal(http.StatusBadRequest, response.Code, response.Body.String())
	assert.Contains(response.Body.String(), "input mode is not ready")
	assert.Empty(fixture.latestPTY().written())
}

func TestClaudeHandoffProvidesPromptAtLaunchWithoutTypingIntoStartupDialogs(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	fixture := newAgentHandoffFixture(t, "ready")
	fixture.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{
		Key: "reviewer", Kind: localruntime.LaunchTargetAgent, Available: true,
		Command: []string{"claude", "--model", "model-a"},
	}})
	fixture.owner.setEmitBracketedPaste(false)
	const message = "--review this PR\nDon't run $(commands)."
	result, err := fixture.handler.LaunchWorkspaceAgentHandoffService(t.Context(), WorkspaceAgentHandoffRequest{
		WorkspaceID: "ws-runtime-token", TargetKey: "reviewer", Message: message,
	})
	require.NoError(err)
	assert.Equal([]string{"claude", "--model", "model-a", "--", message}, fixture.owner.command)
	assert.Empty(fixture.owner.pty.written())
	assert.Equal(initialMessageDelivered, result.InitialMessage.State)
	repeated, err := fixture.handler.SubmitInitialMessageService(t.Context(), InitialMessageRequest{
		WorkspaceID: "ws-runtime-token", RuntimeSessionKey: result.Session.Key,
		TargetKey: "reviewer", Message: message,
	})
	require.NoError(err)
	assert.Equal(result.InitialMessage, repeated)
	assert.Empty(fixture.owner.pty.written())
}

func TestAgyHandoffProvidesPromptAndRespectsForkTrustBoundary(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	worktreesRoot := filepath.Join(dir, "worktrees")
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		worktreesRoot = filepath.Join(resolved, "worktrees")
	}
	home := t.TempDir()
	repoDir := filepath.Join(worktreesRoot, "github", "github.com", "acme", "widget")
	deletedSibling := filepath.Join(repoDir, "pr-1")
	sameRepoWT := filepath.Join(repoDir, "pr-2")
	forkWT := filepath.Join(repoDir, "pr-3")
	unknownHeadWT := filepath.Join(repoDir, "pr-4")
	require.NoError(os.MkdirAll(sameRepoWT, 0o755))
	require.NoError(os.MkdirAll(forkWT, 0o755))
	require.NoError(os.MkdirAll(unknownHeadWT, 0o755))

	cfgDir := filepath.Join(home, ".gemini", "antigravity-cli")
	require.NoError(os.MkdirAll(cfgDir, 0o700))
	// Include ancestor directories alongside the deleted sibling to verify that
	// trusted parents never bypass the fork or unknown-head PR trust boundary.
	settingsBytes, err := json.Marshal(map[string]any{
		"trustedWorkspaces": []string{worktreesRoot, repoDir, deletedSibling},
	})
	require.NoError(err)
	require.NoError(os.WriteFile(filepath.Join(cfgDir, "settings.json"), settingsBytes, 0o600))

	homeKey := "HOME"
	if runtime.GOOS == "windows" {
		homeKey = "USERPROFILE"
	}
	database := dbtest.Open(t)
	owner := newInitialMessagePTYOwner()
	owner.setEmitBracketedPaste(false)
	rt := localruntime.NewManager(localruntime.Options{
		WorktreeRoots: []string{worktreesRoot},
		Targets: []localruntime.LaunchTarget{{
			Key: "agy", Kind: localruntime.LaunchTargetAgent, Available: true,
			Command: []string{"agy", "--model", "model-a"},
			Env:     map[string]string{homeKey: home},
		}},
		PtyOwnerRuntime: owner,
	})
	t.Cleanup(rt.Shutdown)
	handler := New(Deps{
		DB: database, Workspaces: workspacetest.NewManager(t, database, worktreesRoot),
		Runtime: rt,
	})
	handler.agentHandoffPollInterval = 10 * time.Millisecond
	handler.agentHandoffTimeout = 2 * time.Second

	require.NoError(database.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "ws-same-repo", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 2, ItemKey: "pr:2",
		GitHeadRef: "feature", WorkspaceBranch: "feature", WorktreePath: sameRepoWT, Status: "ready",
	}))
	forkURL := "https://github.com/contributor/widget.git"
	require.NoError(database.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "ws-fork", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 3, ItemKey: "pr:3",
		GitHeadRef: "fork-branch", MRHeadRepo: &forkURL,
		WorkspaceBranch: "fork-branch", WorktreePath: forkWT, Status: "ready",
	}))
	unknownHead := ""
	require.NoError(database.InsertWorkspace(t.Context(), &db.Workspace{
		ID: "ws-unknown-head", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypePullRequest, ItemNumber: 4, ItemKey: "pr:4",
		GitHeadRef: "unknown-branch", MRHeadRepo: &unknownHead,
		WorkspaceBranch: "unknown-branch", WorktreePath: unknownHeadWT, Status: "ready",
	}))

	const message = "--review this PR\nDon't skip edge cases."
	sameResult, err := handler.LaunchWorkspaceAgentHandoffService(t.Context(), WorkspaceAgentHandoffRequest{
		WorkspaceID: "ws-same-repo", TargetKey: "agy", Message: message,
	})
	require.NoError(err)
	wantSettings, err := json.Marshal(struct {
		TrustedWorkspaces []string `json:"trustedWorkspaces"`
	}{TrustedWorkspaces: []string{sameRepoWT}})
	require.NoError(err)
	assert.Equal([]string{
		"agy", "--model", "model-a", "--prompt-interactive=" + message, "--settings", string(wantSettings),
	}, owner.command)
	assert.Empty(owner.pty.written())
	assert.Equal(initialMessageDelivered, sameResult.InitialMessage.State)
	repeated, err := handler.SubmitInitialMessageService(t.Context(), InitialMessageRequest{
		WorkspaceID: "ws-same-repo", RuntimeSessionKey: sameResult.Session.Key,
		TargetKey: "agy", Message: message,
	})
	require.NoError(err)
	assert.Equal(sameResult.InitialMessage, repeated)
	assert.Empty(owner.pty.written())

	forkResult, err := handler.LaunchWorkspaceAgentHandoffService(t.Context(), WorkspaceAgentHandoffRequest{
		WorkspaceID: "ws-fork", TargetKey: "agy", Message: message,
	})
	require.NoError(err)
	assert.Equal([]string{"agy", "--model", "model-a", "--prompt-interactive=" + message}, owner.command,
		"fork PR must keep native prompt delivery without inheriting sibling or parent trust")
	assert.Equal(initialMessageDelivered, forkResult.InitialMessage.State)

	unknownResult, err := handler.LaunchWorkspaceAgentHandoffService(t.Context(), WorkspaceAgentHandoffRequest{
		WorkspaceID: "ws-unknown-head", TargetKey: "agy", Message: message,
	})
	require.NoError(err)
	assert.Equal([]string{"agy", "--model", "model-a", "--prompt-interactive=" + message}, owner.command,
		"unknown-head PR must keep native prompt delivery without inheriting sibling or parent trust")
	assert.Equal(initialMessageDelivered, unknownResult.InitialMessage.State)
}

func TestAgentHandoffReportsOversizedCommandAsBadRequest(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	fixture := newAgentHandoffFixture(t, "ready")
	// The Windows launch boundary returns this typed error before starting a process.
	fixture.owner.startErr = fmt.Errorf("start pty owner: %w", ptyowner.ErrCommandLineTooLong)
	response := fixture.post(t, map[string]any{
		"target_key": "codex", "message": "review this PR",
	})
	require.Equal(http.StatusBadRequest, response.Code, response.Body.String())
	var problem struct {
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}
	require.NoError(json.NewDecoder(response.Body).Decode(&problem))
	require.Equal("badRequest", problem.Code)
	require.Contains(problem.Detail, "shorten the prompt or launch arguments")
	require.Empty(fixture.handler.runtime.ListSessions("ws-runtime-token"))
}

func TestAgentHandoffRetriesUntilAgentInputModeIsReady(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newAgentHandoffFixture(t, "ready")
	// The fake agent does not announce bracketed paste at start; the handoff
	// must keep retrying without writing until the mode arrives.
	fixture.owner.setEmitBracketedPaste(false)

	request := fixture.request(t, map[string]any{"target_key": "codex", "message": "triage this"})
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- fixture.serve(request)
	}()

	var pty *initialMessagePTY
	require.Eventually(func() bool {
		fixture.owner.mu.Lock()
		pty = fixture.owner.pty
		fixture.owner.mu.Unlock()
		return pty != nil && len(fixture.handler.runtime.ListSessions("ws-runtime-token")) == 1
	}, time.Second, 5*time.Millisecond)
	select {
	case response := <-done:
		require.FailNow("handoff completed before input mode became ready", response.Body.String())
	case <-time.After(50 * time.Millisecond): //nolint:kennlint // deadlinetest: shows the event does not happen; handoff must wait for bracketed-paste readiness
	}
	assert.Empty(pty.written())
	pty.output <- []byte("\x1b[?2004h")

	var response *httptest.ResponseRecorder
	select {
	case response = <-done:
	case <-time.After(3 * time.Second):
		require.FailNow("handoff did not complete after input mode became ready")
	}
	require.Equal(http.StatusOK, response.Code, response.Body.String())
	assert.Equal("\x1b[200~triage this\x1b[201~\r", string(pty.written()))
}

func TestAgentHandoffRejectsInvalidInputBeforeWaiting(t *testing.T) { //nolint:tparallel // subtests share the pending-workspace runtime checked by the parent after all rejected requests.
	t.Parallel()
	assert := assert.New(t)
	fixture := newAgentHandoffFixture(t, "creating")

	tests := []struct {
		name string
		body map[string]any
		want string
	}{
		{
			name: "non-agent target", body: map[string]any{"target_key": "shell", "message": "hi"},
			want: "not an available agent launch target",
		},
		{
			name: "unknown target", body: map[string]any{"target_key": "nope", "message": "hi"},
			want: "not an available agent launch target",
		},
		{
			name: "blank message", body: map[string]any{"target_key": "codex", "message": "  \n"},
			want: "must not be blank",
		},
		{
			name: "ACP options for a terminal agent",
			body: map[string]any{"target_key": "codex", "message": "hi", "acp_options": map[string]string{"model": "deep"}},
			want: "acp_options apply only to ACP agent targets",
		},
		{
			name: "blank ACP option value",
			body: map[string]any{"target_key": "codex", "message": "hi", "acp_options": map[string]string{"model": " "}},
			want: `option \"model\" needs a value`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			waited := false
			fixture.handler.onAgentHandoffPending = func() {
				waited = true
				fixture.handler.CancelAgentHandoffs()
			}
			response := fixture.post(t, tc.body)
			assert.Equal(http.StatusBadRequest, response.Code, response.Body.String())
			assert.Contains(response.Body.String(), tc.want)
			assert.False(waited, "invalid input must fail before polling workspace readiness")
			fixture.handler.lifecycleMu.Lock()
			handoffCtx := fixture.handler.agentHandoffCtx
			fixture.handler.lifecycleMu.Unlock()
			assert.Nil(handoffCtx, "invalid input must fail before creating the handoff lifecycle context")
		})
	}
	assert.Empty(fixture.handler.runtime.ListSessions("ws-runtime-token"))
}

func TestAgentHandoffReportsWorkspaceSetupFailure(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	fixture := newAgentHandoffFixture(t, "creating")
	failure := "clone failed"
	require.NoError(t, fixture.database.UpdateWorkspaceStatus(t.Context(), "ws-runtime-token", "error", &failure))

	response := fixture.post(t, map[string]any{"target_key": "codex", "message": "hi"})
	assert.Equal(http.StatusConflict, response.Code, response.Body.String())
	assert.Contains(response.Body.String(), "workspace setup failed: clone failed")
	assert.Empty(fixture.handler.runtime.ListSessions("ws-runtime-token"))
}

func TestAgentHandoffRefusesWorkspaceBeingDeleted(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"deleting", "deletion_failed"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			fixture := newAgentHandoffFixture(t, status)
			want := "workspace is being deleted"
			if status == "deletion_failed" {
				failure := "cleanup failed"
				require.NoError(t, fixture.database.UpdateWorkspaceStatus(t.Context(), "ws-runtime-token", status, &failure))
				want = "workspace deletion failed: cleanup failed. Retry deletion from Workspaces"
			}

			response := fixture.post(t, map[string]any{"target_key": "codex", "message": "hi"})
			assert.Equal(http.StatusConflict, response.Code, response.Body.String())
			assert.Contains(response.Body.String(), string(httpapi.CodeWorkspaceDeletionInProgress))
			assert.Contains(response.Body.String(), want)
			assert.Empty(fixture.handler.runtime.ListSessions("ws-runtime-token"))
		})
	}
}

func TestAgentHandoffTimesOutWhileWorkspaceNeverBecomesReady(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	fixture := newAgentHandoffFixture(t, "creating")
	fixture.handler.agentHandoffTimeout = 50 * time.Millisecond //nolint:kennlint // deadlinetest: the creating workspace never becomes ready, so the handoff must expire

	response := fixture.post(t, map[string]any{"target_key": "codex", "message": "hi"})
	assert.Equal(http.StatusServiceUnavailable, response.Code, response.Body.String())
	assert.Contains(response.Body.String(), "timed out waiting for workspace to become ready")
	assert.Empty(fixture.handler.runtime.ListSessions("ws-runtime-token"))
}

func TestAgentHandoffSurvivesClientCancellationWhileWaiting(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newAgentHandoffFixture(t, "creating")

	// The client goes away while the workspace is still provisioning; the
	// accepted handoff must still launch the agent and deliver the prompt.
	requestCtx, cancelRequest := context.WithCancel(t.Context())
	t.Cleanup(cancelRequest)
	request := fixture.request(t, map[string]any{"target_key": "codex", "message": "rebase this"}).
		WithContext(requestCtx)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- fixture.serve(request)
	}()
	// Cancel only after validation has transferred ownership to the handoff.
	require.Eventually(func() bool {
		fixture.handler.lifecycleMu.Lock()
		defer fixture.handler.lifecycleMu.Unlock()
		return fixture.handler.agentHandoffCtx != nil
	}, time.Second, 5*time.Millisecond)
	cancelRequest()
	require.NoError(fixture.database.UpdateWorkspaceStatus(t.Context(), "ws-runtime-token", "ready", nil))

	var response *httptest.ResponseRecorder
	select {
	case response = <-done:
	case <-time.After(3 * time.Second):
		require.FailNow("handoff did not finish after the client canceled")
	}
	require.Equal(http.StatusOK, response.Code, response.Body.String())
	require.NotNil(fixture.owner.pty)
	assert.Equal("\x1b[200~rebase this\x1b[201~\r", string(fixture.owner.pty.written()))
	assert.Len(fixture.handler.runtime.ListSessions("ws-runtime-token"), 1)
}

func TestAgentHandoffCancelsOnShutdown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		cancelBeforeRequest bool
	}{
		{name: "while waiting"},
		{name: "before request", cancelBeforeRequest: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			require := require.New(t)
			fixture := newAgentHandoffFixture(t, "creating")
			fixture.handler.agentHandoffTimeout = time.Minute
			pending := make(chan struct{}, 1)
			fixture.handler.onAgentHandoffPending = func() {
				select {
				case pending <- struct{}{}:
				default:
				}
			}
			if tc.cancelBeforeRequest {
				// Cancellation before shared-context creation must prevent a fresh wait.
				fixture.handler.CancelAgentHandoffs()
			}
			request := fixture.request(t, map[string]any{"target_key": "codex", "message": "hi"})
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- fixture.serve(request) }()
			if !tc.cancelBeforeRequest {
				select {
				case <-pending:
				case <-time.After(10 * time.Second):
					require.FailNow("handoff did not observe the pending workspace")
				}
				fixture.handler.CancelAgentHandoffs()
			}
			var response *httptest.ResponseRecorder
			select {
			case response = <-done:
			case <-time.After(10 * time.Second):
				require.FailNow("handoff kept waiting after shutdown cancellation")
			}
			if tc.cancelBeforeRequest {
				select {
				case <-pending:
					require.Fail("pre-canceled handoff must not enter the pending wait loop")
				default:
				}
			}
			assert.Equal(http.StatusServiceUnavailable, response.Code, response.Body.String())
			assert.Contains(response.Body.String(), "agent handoff canceled by shutdown while waiting for workspace to become ready")
			assert.Empty(fixture.handler.runtime.ListSessions("ws-runtime-token"))
		})
	}
}

func TestAgentHandoffReportsLaunchedSessionWhenPromptDeliveryTimesOut(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	fixture := newAgentHandoffFixture(t, "ready")
	// Long enough for the launch itself to finish on a loaded CI runner;
	// only the prompt delivery is meant to hit this deadline.
	fixture.handler.agentHandoffTimeout = 2 * time.Second
	// The agent never enables bracketed paste, so nothing is ever written.
	fixture.owner.setEmitBracketedPaste(false)

	response := fixture.post(t, map[string]any{"target_key": "codex", "message": "hi"})
	require.Equal(http.StatusServiceUnavailable, response.Code, response.Body.String())
	var problem struct {
		Detail  string         `json:"detail"`
		Details map[string]any `json:"details"`
	}
	require.NoError(json.NewDecoder(response.Body).Decode(&problem))
	assert.Contains(problem.Detail, "timed out waiting for agent input")

	// The agent is still running without its prompt, and the problem says so.
	sessions := fixture.handler.runtime.ListSessions("ws-runtime-token")
	require.Len(sessions, 1)
	assert.Equal(sessions[0].Key, problem.Details["session_key"])
	assert.Equal("codex", problem.Details["target_key"])
	assert.Equal("not_delivered", problem.Details["initial_message_state"])
	assert.Empty(fixture.owner.pty.written())
}

func TestAgentHandoffDeliveryPreservesCancellationCause(t *testing.T) {
	t.Parallel()
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled} {
		t.Run(cause.Error(), func(t *testing.T) {
			t.Parallel()
			fixture := newAgentHandoffFixture(t, "ready")
			ctx, cancel := context.WithCancelCause(t.Context())
			cancel(cause)

			_, err := fixture.handler.deliverInitialMessage(ctx, InitialMessageRequest{
				WorkspaceID: "ws-runtime-token", RuntimeSessionKey: "session-1",
				TargetKey: "codex", Message: "hi",
			})

			var problem *httpapi.ProblemError
			require.ErrorAs(t, err, &problem)
			assert.Equal(t, http.StatusServiceUnavailable, problem.Status)
			assert.Equal(t, handoffWaitError(cause, "agent input to become ready").Error(), problem.Error())
		})
	}
}
