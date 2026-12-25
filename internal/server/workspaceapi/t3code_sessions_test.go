package workspaceapi

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/t3code"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

// t3Fixture serves a workspace handler wired to a fake T3 Code server and a
// fake t3 CLI installed where Forge finds the running server's binary.
type t3Fixture struct {
	database   *db.DB
	handler    *Handler
	mux        *http.ServeMux
	activity   *agentactivity.Store
	wsID       string
	worktree   string
	sendRecord string
	settled    string
	failStop   atomic.Bool
	// launchOutcome makes every launch "refuse" (T3 answers a failure),
	// "drop" (T3 closes the connection without answering), or "unreachable"
	// (T3 stops accepting connections after the launch's settings read).
	launchOutcome atomic.Value
	failSettle    atomic.Bool
	settingsRead  atomic.Bool
	// serverDown reports T3 Code's server as not running.
	serverDown atomic.Bool
	// failStopThread names one thread whose force-stop fails.
	failStopThread atomic.Value
	// stillStopping makes force-stop answer "releasing".
	stillStopping atomic.Bool
	// home is the T3 Code home holding the fake CLI.
	home string
	// projectRoot is the T3 Code project's folder; empty means the worktree.
	// Guarded by mu.
	projectRoot string
	// onSettle runs when T3 Code receives a settle, before it answers.
	onSettle func()
	// onMove runs when T3 Code receives a thread worktree move, before it
	// answers.
	onMove func(payload map[string]any)

	mu        sync.Mutex
	rpcs      []fakeRPCCall
	launches  atomic.Int32
	launchGap chan struct{}
	// settingsGap holds T3's settings reply, which a launch reads while it
	// prepares.
	settingsGap chan struct{}
}

type fakeRPCCall struct {
	Tag     string
	Payload map[string]any
}

func newT3Fixture(t *testing.T) *t3Fixture {
	t.Helper()
	ctx := t.Context()
	f := &t3Fixture{database: dbtest.Open(t), worktree: gitfixture.ScratchDir(t), wsID: "ws-t3code"}
	require.NoError(t, f.database.InsertWorkspace(ctx, &db.Workspace{
		ID: f.wsID, Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
		ItemType: db.WorkspaceItemTypePullRequest, ItemKey: "pr:42", ItemNumber: 42,
		GitHeadRef: "feat/demo", WorkspaceBranch: "feat/demo", WorktreePath: f.worktree, Status: "ready",
		// Deleting leaves an external worktree's files in place, so the
		// test needs no git repository.
		ExternalWorktree: true,
	}))

	server := httptest.NewServer(http.HandlerFunc(f.serveT3))
	t.Cleanup(server.Close)

	// Forge runs the t3 CLI from the running server's version directory.
	home := t.TempDir()
	f.home = home
	f.settled = filepath.Join(t.TempDir(), "settled")
	require.NoError(t, os.WriteFile(f.settled, []byte("false"), 0o600))
	f.sendRecord = filepath.Join(t.TempDir(), "sends")
	versionDir := filepath.Join(home, "runtime", "versions", "0.1.13")
	require.NoError(t, os.MkdirAll(versionDir, 0o755))
	cli, err := os.ReadFile(filepath.Join(writeFakeT3CLI(t, f.settled, f.sendRecord), "t3"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(versionDir, "t3"), cli, 0o755))

	client := t3code.NewClient(
		filepath.Join(t.TempDir(), "t3code-session.json"),
		t3code.WithT3Home(home),
		t3code.WithRuntimeStateReader(func(string) (*t3code.RuntimeState, error) {
			if f.serverDown.Load() {
				return nil, t3code.ErrServerUnavailable
			}
			return &t3code.RuntimeState{Version: 1, PID: os.Getpid(), Port: 3774, Origin: server.URL, ServerVersion: "0.1.13"}, nil
		}),
		t3code.WithPairTokenFunc(func(context.Context, string, *t3code.RuntimeState) (string, error) {
			return "pair-token", nil
		}),
	)

	enabled := true
	agents := []config.Agent{{Key: "t3code", Label: "T3 Code", Protocol: "t3code", Enabled: &enabled}}
	f.activity = agentactivity.NewStore(t.TempDir())
	f.handler = New(Deps{
		DB:         f.database,
		Workspaces: workspacetest.NewManager(t, f.database, t.TempDir()),
		Runtime: localruntime.NewManager(localruntime.Options{
			ACPSessionsDir:  t.TempDir(),
			Targets:         localruntime.ResolveLaunchTargets(agents, nil, nil),
			T3CodeAvailable: client.CheckAvailable,
			PtyOwnerRuntime: newInitialMessagePTYOwner(),
		}),
		AgentActivity:      f.activity,
		T3Code:             client,
		EnrichmentDisabled: true,
	})
	f.handler.ApplyConfig(ConfigSnapshot{AdoptExternalAgents: true, Agents: agents})
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		require.NoError(t, f.handler.Shutdown(shutdownCtx))
	})
	f.mux = http.NewServeMux()
	f.handler.Register(humago.NewWithPrefix(f.mux, "/api/v1", huma.DefaultConfig("workspace test", "1")))
	return f
}

// launchShell starts a shell session in the workspace and returns whether it
// still runs.
func (f *t3Fixture) launchShell(t *testing.T) func() bool {
	t.Helper()
	targets := append(f.handler.runtime.LaunchTargets(), localruntime.LaunchTarget{
		Key: "shell", Label: "Shell", Kind: localruntime.LaunchTargetShell, Command: []string{"sleep", "60"}, Available: true,
	})
	f.handler.runtime.UpdateTargets(targets)
	shell, err := f.handler.runtime.Launch(t.Context(), f.wsID, f.worktree, "shell")
	require.NoError(t, err)
	return func() bool {
		for _, info := range f.handler.runtime.ListSessions(f.wsID) {
			if info.Key == shell.Key && info.Status == localruntime.SessionStatusRunning {
				return true
			}
		}
		return false
	}
}

func (f *t3Fixture) serveT3(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/.well-known/t3/environment":
		_, _ = w.Write([]byte(`{"environmentId":"env-test","orchestrationProtocolVersion":2,"serverVersion":"0.1.13"}`))
	case "/api/auth/session":
		if r.Header.Get("Cookie") == "t3_session=cookie-1" {
			_, _ = w.Write([]byte(`{"authenticated":true}`))
			return
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	case "/api/auth/browser-session":
		http.SetCookie(w, &http.Cookie{Name: "t3_session", Value: "cookie-1", Path: "/"})
	case "/api/projects":
		f.mu.Lock()
		root := f.projectRoot
		f.mu.Unlock()
		if root == "" {
			root = f.worktree
		}
		body, _ := json.Marshal(map[string]any{"projects": []map[string]any{{
			"id": "proj-test", "title": "widget", "workspaceRoot": root,
			"defaultModelSelection": map[string]any{"instanceId": "claudeAgent", "model": "claude-sonnet-4-6"},
		}}})
		_, _ = w.Write(body)
	case "/ws":
		if f.launchOutcome.Load() == "unreachable" && f.settingsRead.Load() {
			http.Error(w, "shutting down", http.StatusServiceUnavailable)
			return
		}
		f.serveRPC(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *t3Fixture) serveRPC(w http.ResponseWriter, r *http.Request) {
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
	f.rpcs = append(f.rpcs, fakeRPCCall{Tag: req.Tag, Payload: req.Payload})
	gate := f.launchGap
	settingsGate := f.settingsGap
	f.mu.Unlock()
	var value any = map[string]any{}
	switch req.Tag {
	case "orchestration.launchThread":
		n := f.launches.Add(1)
		if gate != nil {
			<-gate
		}
		if outcome, _ := f.launchOutcome.Load().(string); outcome == "drop" {
			return
		}
		threadID, _ := req.Payload["threadId"].(string)
		if threadID == "" {
			threadID = fmt.Sprintf("thread-%d", n)
		}
		value = map[string]any{"threadId": threadID}
	case "orchestration.dispatchCommand":
		if req.Payload["type"] == "thread.settle" && f.onSettle != nil {
			f.onSettle()
		}
		if req.Payload["type"] == "thread.metadata.update" && f.onMove != nil {
			f.onMove(req.Payload)
		}
	case "orchestration.forceStopThread":
		if f.stillStopping.Load() {
			value = map[string]any{"outcome": "releasing", "sharedWithThreadIds": []string{}}
		}
	case "server.getSettings":
		if settingsGate != nil {
			<-settingsGate
		}
		value = map[string]any{"defaultRuntimeMode": "full-access"}
		f.settingsRead.Store(true)
	}
	exit := map[string]any{"_tag": "Success", "value": value}
	switch {
	case req.Tag == "orchestration.dispatchCommand" && req.Payload["type"] == "thread.settle" && f.failSettle.Load():
		exit = map[string]any{"_tag": "Failure", "cause": "Thread has a queued message. Send it or remove it from the queue before settling."}
	case req.Tag == "orchestration.forceStopThread" && (f.failStop.Load() || f.failStopThread.Load() == req.Payload["threadId"]):
		exit = map[string]any{"_tag": "Failure", "cause": "agent did not stop"}
	case req.Tag == "orchestration.launchThread" && f.launchOutcome.Load() == "refuse":
		exit = map[string]any{"_tag": "Failure", "cause": "provider instance disabled"}
	}
	reply, _ := json.Marshal(map[string]any{"_tag": "Exit", "requestId": req.ID, "exit": exit})
	_ = conn.Write(r.Context(), websocket.MessageText, reply)
}

func (f *t3Fixture) calls(tag string) []map[string]any {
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

func (f *t3Fixture) do(t *testing.T, method, path string, payload any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	body := bytes.NewReader(nil)
	if payload != nil {
		raw, err := json.Marshal(payload)
		require.NoError(t, err)
		body = bytes.NewReader(raw)
	}
	req := httptest.NewRequestWithContext(t.Context(), method, path, body)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	return rec
}

func (f *t3Fixture) launch(t *testing.T) localruntime.SessionInfo {
	t.Helper()
	rec := f.do(t, http.MethodPost, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions", map[string]any{"target_key": "t3code"}, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var session localruntime.SessionInfo
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &session))
	return session
}

// assertStoppedAndSettled checks that Forge stopped the thread's agent,
// settled the thread without deleting it, and stopped following it.
func (f *t3Fixture) assertStoppedAndSettled(t *testing.T, threadID string) {
	t.Helper()
	stops := f.calls("orchestration.forceStopThread")
	require.NotEmpty(t, stops)
	assert.Equal(t, threadID, stops[len(stops)-1]["threadId"])
	var settled bool
	for _, command := range f.calls("orchestration.dispatchCommand") {
		assert.NotEqual(t, "thread.delete", command["type"], "Forge never deletes a T3 Code thread")
		if command["type"] == "thread.settle" && command["threadId"] == threadID {
			settled = true
		}
	}
	assert.True(t, settled, "the stopped thread is settled in T3 Code")
	unlinked, err := f.database.IsT3CodeThreadUnlinked(t.Context(), threadID)
	require.NoError(t, err)
	assert.True(t, unlinked)
}

func TestT3CodeWorkspaceSessionLifecycleAndHookRouting(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	f := newT3Fixture(t)
	ctx := t.Context()
	// T3 Code gets the branch checked out in the worktree.
	gitfixture.Run(t, f.worktree, "init", "-q")
	gitfixture.Run(t, f.worktree, "checkout", "-q", "-b", "feat/demo")

	// 1. A handoff launches a thread with the opening prompt.
	handoffRec := f.do(t, http.MethodPost, "/api/v1/workspaces/"+f.wsID+"/runtime/agent-handoffs", map[string]any{
		"target_key": "t3code", "message": "investigate flaky test",
	}, nil)
	require.Equal(http.StatusOK, handoffRec.Code, handoffRec.Body.String())
	var handoff WorkspaceAgentHandoffResponse
	require.NoError(json.Unmarshal(handoffRec.Body.Bytes(), &handoff))
	launched := handoff.Session
	assert.Equal(localruntime.LaunchTargetT3Code, launched.Kind)
	assert.Equal(localruntime.SessionStatusRunning, launched.Status)
	assert.Equal("env-test", launched.T3CodeEnvironmentID)
	assert.Equal(initialMessageDelivered, handoff.InitialMessage.State)

	launches := f.calls("orchestration.launchThread")
	require.Len(launches, 1)
	strategy, ok := launches[0]["workspaceStrategy"].(map[string]any)
	require.True(ok)
	assert.Equal("existing_worktree", strategy["type"])
	assert.Equal(f.worktree, strategy["worktreePath"])
	assert.Equal("feat/demo", strategy["branch"])
	initialMsg, ok := launches[0]["initialMessage"].(map[string]any)
	require.True(ok)
	assert.Equal("investigate flaky test", initialMsg["text"])

	// 2. The workspace runtime lists the recorded thread as running.
	runtimeRec := f.do(t, http.MethodGet, "/api/v1/workspaces/"+f.wsID+"/runtime", nil, nil)
	require.Equal(http.StatusOK, runtimeRec.Code, runtimeRec.Body.String())
	var runtimeResp workspaceRuntimeResponse
	require.NoError(json.Unmarshal(runtimeRec.Body.Bytes(), &runtimeResp))
	require.Len(runtimeResp.Sessions, 1)
	assert.Equal(launched.Key, runtimeResp.Sessions[0].Key)
	assert.Equal(launched.T3CodeThreadID, runtimeResp.Sessions[0].T3CodeThreadID)

	// 3. A hook from this Forge-owned thread reports to its runtime session
	// and is not queued for external adoption.
	hookHeaders := map[string]string{"X-Kenn-Forge-T3code-Thread": launched.T3CodeThreadID}
	hookRec := f.do(t, http.MethodPost, "/api/v1/agent-hooks/claude", map[string]any{
		"session_id": "claude-sub-1", "cwd": f.worktree, "hook_event_name": "UserPromptSubmit",
	}, hookHeaders)
	require.Equal(http.StatusOK, hookRec.Code, hookRec.Body.String())
	externals, err := f.database.ListActiveExternalAgentSessions(ctx)
	require.NoError(err)
	assert.Empty(externals, "Forge-owned t3code thread must not be queued for external adoption")
	reports := f.activity.LiveReportsForWorkspace(f.worktree, []string{launched.Key})
	require.Len(reports, 1)
	assert.Equal(launched.Key, reports[0].RuntimeSessionKey)
	// A subagent's permission prompt and its approved result reach the same
	// runtime session.
	for _, step := range []struct {
		hook  map[string]any
		state agentactivity.State
	}{
		{map[string]any{"hook_event_name": "PermissionRequest", "agent_id": "a"}, agentactivity.StateWorking},
		{map[string]any{"hook_event_name": "Notification", "notification_type": "permission_prompt"}, agentactivity.StateApproval},
		{map[string]any{"hook_event_name": "PostToolUse", "agent_id": "a"}, agentactivity.StateWorking},
	} {
		step.hook["session_id"], step.hook["cwd"] = "claude-sub-1", f.worktree
		rec := f.do(t, http.MethodPost, "/api/v1/agent-hooks/claude", step.hook, hookHeaders)
		require.Equal(http.StatusOK, rec.Code, rec.Body.String())
		reports = f.activity.LiveReportsForWorkspace(f.worktree, []string{launched.Key})
		require.Len(reports, 1)
		assert.Equal(step.state, reports[0].State, step.hook["hook_event_name"])
	}
	// A subagent's stop leaves the thread's fallback working report in place.
	require.NoError(f.activity.Record(string(launched.Kind), launched.T3CodeThreadID, launched.Key,
		f.worktree, agentactivity.StateWorking))
	subStopRec := f.do(t, http.MethodPost, "/api/v1/agent-hooks/claude", map[string]any{
		"session_id": "claude-sub-1", "cwd": f.worktree, "hook_event_name": "Stop", "agent_id": "a",
	}, hookHeaders)
	require.Equal(http.StatusOK, subStopRec.Code, subStopRec.Body.String())
	assert.True(slices.ContainsFunc(f.activity.LiveReportsForWorkspace(f.worktree, []string{launched.Key}),
		func(report agentactivity.Report) bool { return report.SessionID == launched.T3CodeThreadID }))
	// A Forge chat agent cannot list or resume the conversation T3 Code runs,
	// even after its agent goes idle and its activity report ends.
	// An agent the thread's agent starts in the same worktree reports under
	// the same thread, and its conversation is held too.
	childRec := f.do(t, http.MethodPost, "/api/v1/agent-hooks/claude", map[string]any{
		"session_id": "claude-child", "cwd": f.worktree, "hook_event_name": "UserPromptSubmit",
	}, hookHeaders)
	require.Equal(http.StatusOK, childRec.Code, childRec.Body.String())
	chats, err := f.handler.heldWorkspaceChats(ctx, f.wsID, f.worktree)
	require.NoError(err)
	assert.Equal("T3 Code", chats.External["claude-sub-1"])
	assert.Equal("T3 Code", chats.External["claude-child"])
	endRec := f.do(t, http.MethodPost, "/api/v1/agent-hooks/claude", map[string]any{
		"session_id": "claude-sub-1", "cwd": f.worktree, "hook_event_name": "SessionEnd",
	}, hookHeaders)
	require.Equal(http.StatusOK, endRec.Code, endRec.Body.String())
	chats, err = f.handler.heldWorkspaceChats(ctx, f.wsID, f.worktree)
	require.NoError(err)
	assert.Equal("T3 Code", chats.External["claude-sub-1"])
	assert.Equal("T3 Code", chats.External["claude-child"])

	// 4. Stopping the session stops and settles the thread, and its later
	// hooks are never adopted as a new workspace.
	stopRec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions/"+launched.Key, nil, nil)
	require.Equal(http.StatusNoContent, stopRec.Code, stopRec.Body.String())
	f.assertStoppedAndSettled(t, launched.T3CodeThreadID)

	runtimeRecAfter := f.do(t, http.MethodGet, "/api/v1/workspaces/"+f.wsID+"/runtime", nil, nil)
	var runtimeRespAfter workspaceRuntimeResponse
	require.NoError(json.Unmarshal(runtimeRecAfter.Body.Bytes(), &runtimeRespAfter))
	assert.Empty(runtimeRespAfter.Sessions)

	lateRec := f.do(t, http.MethodPost, "/api/v1/agent-hooks/claude", map[string]any{
		"session_id": "claude-sub-1", "cwd": f.worktree, "hook_event_name": "PostToolUse",
	}, hookHeaders)
	require.Equal(http.StatusOK, lateRec.Code, lateRec.Body.String())
	workspaces, err := f.database.ListWorkspaces(ctx)
	require.NoError(err)
	assert.Len(workspaces, 1, "a stopped thread's hooks create no workspace")
}

func TestT3CodeBareSessionTakesItsInitialMessage(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)

	rec := f.do(t, http.MethodPost,
		"/api/v1/workspaces/"+f.wsID+"/runtime/sessions/"+session.Key+"/initial-message",
		map[string]any{"target_key": "t3code", "message": "start with the failing test"}, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var status agentInitialMessageStatusResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &status))
	assert.Equal(t, initialMessageDelivered, status.State)

	sent, err := os.ReadFile(f.sendRecord)
	require.NoError(t, err)
	assert.Equal(t, "thread\nsend\n--\n"+session.T3CodeThreadID+"\n-\nstdin=start with the failing test\n", string(sent))
}

// A quick action sent to the open T3 Code chat names its session: the prompt
// goes to that thread as its next turn and nothing launches.
func TestT3CodeLiveSessionTakesAHandoffNamingIt(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)

	rec := f.do(t, http.MethodPost, "/api/v1/workspaces/"+f.wsID+"/runtime/agent-handoffs",
		map[string]any{"session_key": session.Key, "message": "review this change"}, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var handoff WorkspaceAgentHandoffResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &handoff))
	assert.Equal(t, session.Key, handoff.Session.Key)
	assert.Equal(t, initialMessageDelivered, handoff.InitialMessage.State)

	sent, err := os.ReadFile(f.sendRecord)
	require.NoError(t, err)
	assert.Equal(t, "thread\nsend\n--\n"+session.T3CodeThreadID+"\n-\nstdin=review this change\n", string(sent))
	assert.Len(t, f.calls("orchestration.launchThread"), 1, "the handoff launched no second thread")
}

// A follow-up to a thread T3 Code does not report yet is refused as
// retryable, and the session stays tracked.
func TestT3CodeAgentMessageToAMissingThreadAnswers503(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)
	require.NoError(t, os.WriteFile(f.settled, []byte("missing"), 0o600))

	_, err := f.handler.SubmitAgentMessageService(t.Context(), f.wsID, session.Key, "next step")
	problem, ok := errors.AsType[*httpapi.ProblemError](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, http.StatusServiceUnavailable, problem.Status)
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
	assert.NoFileExists(t, f.sendRecord)
}

// A thread settled in T3 Code before its opening prompt ends the session,
// along with its activity.
func TestT3CodeInitialMessageToASettledThreadEndsTheSession(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)
	hookRec := f.do(t, http.MethodPost, "/api/v1/agent-hooks/claude", map[string]any{
		"session_id": "claude-sub-1", "cwd": f.worktree, "hook_event_name": "UserPromptSubmit",
	}, map[string]string{"X-Kenn-Forge-T3code-Thread": session.T3CodeThreadID})
	require.Equal(t, http.StatusOK, hookRec.Code, hookRec.Body.String())
	require.Len(t, f.activity.LiveReportsForWorkspace(f.worktree, []string{session.Key}), 1)
	require.NoError(t, os.WriteFile(f.settled, []byte("true"), 0o600))

	rec := f.do(t, http.MethodPost,
		"/api/v1/workspaces/"+f.wsID+"/runtime/sessions/"+session.Key+"/initial-message",
		map[string]any{"target_key": "t3code", "message": "start with the failing test"}, nil)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Empty(t, rows)
	assert.Empty(t, f.activity.LiveReportsForWorkspace(f.worktree, []string{session.Key}), "an ended session keeps no activity")
	assert.NoFileExists(t, f.sendRecord)
}

// T3 Code reports a thread it has not committed yet as missing, so an
// opening prompt to a missing thread is refused and the session stays
// tracked: a launch whose reply was lost can still commit the thread.
func TestT3CodeInitialMessageToAMissingThreadKeepsTheSession(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)
	require.NoError(t, os.WriteFile(f.settled, []byte("missing"), 0o600))

	rec := f.do(t, http.MethodPost,
		"/api/v1/workspaces/"+f.wsID+"/runtime/sessions/"+session.Key+"/initial-message",
		map[string]any{"target_key": "t3code", "message": "start with the failing test"}, nil)
	require.GreaterOrEqual(t, rec.Code, 400, rec.Body.String())
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
	assert.NoFileExists(t, f.sendRecord)
	unlinked, err := f.database.IsT3CodeThreadUnlinked(t.Context(), session.T3CodeThreadID)
	require.NoError(t, err)
	assert.False(t, unlinked)
}

// Not parallel: it counts goroutines waiting on a launch across the whole test
// binary, so another test's launch must not run at the same time.
func TestT3CodeOverlappingLaunchesShareOneThread(t *testing.T) { //nolint:paralleltest // reads every goroutine's stack
	f := newT3Fixture(t)
	gate := make(chan struct{})
	f.mu.Lock()
	f.launchGap = gate
	f.mu.Unlock()

	var inHandler atomic.Int32
	counted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inHandler.Add(1)
		f.mux.ServeHTTP(w, r)
	})
	// Release the held launch even when an assertion below fails, so the
	// fake T3 server can shut down.
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(gate) }) })
	results := make([]localruntime.SessionInfo, 2)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			raw, _ := json.Marshal(map[string]any{"target_key": "t3code"})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
				"/api/v1/workspaces/"+f.wsID+"/runtime/sessions", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			counted.ServeHTTP(rec, req)
			if assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String()) {
				assert.NoError(t, json.Unmarshal(rec.Body.Bytes(), &results[i]))
			}
		})
	}
	// Hold the first launch at T3 until both requests wait on a launch, as a
	// double-click does. A request waits there only after joining a launch,
	// and a second launch of its own would reach T3 first.
	require.Eventually(t, func() bool {
		stacks := make([]byte, 1<<22)
		stacks = stacks[:runtime.Stack(stacks, true)]
		return f.launches.Load() == 1 && inHandler.Load() == 2 &&
			bytes.Count(stacks, []byte("workspaceapi.awaitT3Launch(")) == 2
	}, 10*time.Second, 5*time.Millisecond)
	release.Do(func() { close(gate) })
	wg.Wait()

	assert.Equal(t, int32(1), f.launches.Load(), "overlapping launches start one T3 Code thread")
	assert.Equal(t, results[0].Key, results[1].Key)
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
}

func TestDeletingWorkspaceStopsAndSettlesItsT3CodeThreads(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)

	rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID, nil, nil)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	f.assertStoppedAndSettled(t, session.T3CodeThreadID)
	ws, err := f.database.GetWorkspace(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Nil(t, ws)
}

// reportThreadWorktree makes T3 Code report every thread in the fixture's
// project, on branch feat/demo in the workspace's worktree.
func (f *t3Fixture) reportThreadWorktree(t *testing.T) {
	t.Helper()
	extra := fmt.Sprintf(`,"projectId":"proj-test","branch":"feat/demo","worktreePath":%q`, f.worktree)
	require.NoError(t, os.WriteFile(f.settled+".thread", []byte(extra), 0o600))
}

// moveProject puts the T3 Code project in its own folder, outside the
// workspace's worktree, and returns that folder.
func (f *t3Fixture) moveProject(t *testing.T) string {
	t.Helper()
	root := gitfixture.ScratchDir(t)
	f.mu.Lock()
	f.projectRoot = root
	f.mu.Unlock()
	return root
}

// ownWorktree makes the workspace's worktree one Forge made, whose files a
// deletion removes.
func (f *t3Fixture) ownWorktree(t *testing.T) {
	t.Helper()
	_, err := f.database.WriteDB().ExecContext(t.Context(),
		`UPDATE forge_workspaces SET external_worktree = 0 WHERE id = ?`, f.wsID)
	require.NoError(t, err)
}

func (f *t3Fixture) worktreeMoves() []map[string]any {
	var moves []map[string]any
	for _, command := range f.calls("orchestration.dispatchCommand") {
		if command["type"] == "thread.metadata.update" {
			moves = append(moves, command)
		}
	}
	return moves
}

// A deletion that removes the worktree hands its T3 Code threads to a folder
// in T3 Code's own worktrees folder, where T3 Code checks the branch out again
// when the thread is unsettled.
func TestDeletingWorkspaceMovesT3CodeThreadsOffTheRemovedWorktree(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	f.reportThreadWorktree(t)
	first := f.launch(t)
	second := f.launch(t)
	projectRoot := f.moveProject(t)
	// Forge removes the files of a worktree it made, unlike an external one.
	f.ownWorktree(t)
	// The first thread is resumed at once, so T3 Code checks its branch out
	// before Forge moves the second thread.
	f.onMove = func(payload map[string]any) {
		path, _ := payload["worktreePath"].(string)
		_ = os.MkdirAll(path, 0o755)
	}

	rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"?force=true", nil, nil)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.NoDirExists(t, f.worktree)

	moves := f.worktreeMoves()
	require.Len(t, moves, 2)
	assert.ElementsMatch(t, []any{first.T3CodeThreadID, second.T3CodeThreadID},
		[]any{moves[0]["threadId"], moves[1]["threadId"]})
	target, _ := moves[0]["worktreePath"].(string)
	assert.Equal(t, target, moves[1]["worktreePath"], "Git checks a branch out in one worktree, so the threads share it")
	assert.Equal(t, filepath.Join(f.home, "worktrees", filepath.Base(projectRoot)), filepath.Dir(target))
	assert.Regexp(t, `^feat-demo-[0-9a-f]{16}$`, filepath.Base(target))
	for _, move := range moves {
		assert.Equal(t, "feat/demo", move["branch"])
		assert.Equal(t, f.worktree, move["expectedWorktreePath"])
		assert.Equal(t, "feat/demo", move["expectedBranch"])
	}
}

// A deletion refused after it stopped a thread keeps the worktree, so the
// thread moves when a later attempt removes it.
func TestRefusedDeletionStillMovesItsT3CodeThreadLater(t *testing.T) {
	t.Parallel()
	for name, query := range map[string]string{"retried": "", "forced": "?force=true"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			f := newT3Fixture(t)
			repo := gitfixture.NewRepository(t, false)
			gitfixture.Run(t, repo.Dir, "remote", "add", "origin", "https://github.com/acme/widget.git")
			gitfixture.Run(t, repo.Dir, "worktree", "add", f.worktree, "-b", "feat/demo", "HEAD")
			f.handler.workspaces.SetWorktreeBasePathResolver(func(context.Context, workspace.WorktreeBaseRepository) (string, bool, error) {
				return repo.Dir, true, nil
			})
			f.reportThreadWorktree(t)
			session := f.launch(t)
			f.moveProject(t)
			f.ownWorktree(t)
			notes := filepath.Join(f.worktree, "notes.txt")
			f.onSettle = func() { _ = os.WriteFile(notes, []byte("saved late\n"), 0o600) }

			rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID, nil, nil)
			require.Equal(http.StatusConflict, rec.Code, rec.Body.String())
			require.Contains(rec.Body.String(), "worktreeDirty")
			require.FileExists(notes)
			require.Empty(f.worktreeMoves(), "the thread keeps its folder while the worktree stays")
			if query == "" {
				require.NoError(os.Remove(notes))
			}

			rec = f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+query, nil, nil)
			require.Equal(http.StatusNoContent, rec.Code, rec.Body.String())
			require.NoDirExists(f.worktree)
			moves := f.worktreeMoves()
			require.Len(moves, 1)
			require.Equal(session.T3CodeThreadID, moves[0]["threadId"])
			require.Equal(f.worktree, moves[0]["expectedWorktreePath"])
		})
	}
}

// Deleting a workspace on an external worktree leaves its files, so its
// T3 Code threads keep their folder.
func TestDeletingWorkspaceKeepsT3CodeThreadsInAWorktreeThatStays(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	f.reportThreadWorktree(t)
	f.launch(t)
	f.moveProject(t)

	rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID, nil, nil)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.DirExists(t, f.worktree)
	assert.Empty(t, f.worktreeMoves())
}

// T3 Code checks a missing worktree out from the project's folder, so a
// project inside the removed worktree leaves the thread where it was.
func TestDeletingWorkspaceKeepsT3CodeThreadsWhoseProjectWentWithTheWorktree(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	f.reportThreadWorktree(t)
	f.launch(t)
	f.ownWorktree(t)

	rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"?force=true", nil, nil)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	require.NoDirExists(t, f.worktree)
	assert.Empty(t, f.worktreeMoves())
}

// A T3 Code worktrees folder Forge cannot read leaves the thread where it
// was, and the deletion still finishes.
func TestDeletingWorkspaceFinishesWhenT3CodeWorktreesFolderIsUnusable(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	f.reportThreadWorktree(t)
	f.launch(t)
	f.moveProject(t)
	f.ownWorktree(t)
	// A file where the worktrees folder belongs makes every candidate path
	// fail with "not a directory".
	require.NoError(t, os.WriteFile(filepath.Join(f.home, "worktrees"), nil, 0o600))

	rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"?force=true", nil, nil)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Empty(t, f.worktreeMoves())
}

func TestT3CodeTargetsLaunchOnlyInAWorkspace(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	_, err := f.handler.runtime.Launch(t.Context(), f.wsID, f.worktree, "t3code")
	require.ErrorContains(t, err, "runs in T3 Code")
	assert.Zero(t, f.launches.Load())
}

func TestT3CodeInitialMessageRetriesAfterAFailureBeforeSending(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)
	submit := func() *httptest.ResponseRecorder {
		return f.do(t, http.MethodPost,
			"/api/v1/workspaces/"+f.wsID+"/runtime/sessions/"+session.Key+"/initial-message",
			map[string]any{"target_key": "t3code", "message": "start here"}, nil)
	}

	// T3 Code answers the thread check with something Forge cannot read, so
	// Forge never sends the prompt.
	require.NoError(t, os.WriteFile(f.settled, []byte("garbled"), 0o600))
	rec := submit()
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	_, err := os.Stat(f.sendRecord)
	require.ErrorIs(t, err, os.ErrNotExist)

	require.NoError(t, os.WriteFile(f.settled, []byte("false"), 0o600))
	rec = submit()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	sent, err := os.ReadFile(f.sendRecord)
	require.NoError(t, err)
	assert.Contains(t, string(sent), "stdin=start here")
}

func TestT3CodeStopKeepsTheSessionWhenTheAgentDoesNotStop(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)
	f.failStop.Store(true)

	rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions/"+session.Key, nil, nil)
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Len(t, rows, 1, "Forge keeps tracking an agent it could not stop")
	unlinked, err := f.database.IsT3CodeThreadUnlinked(t.Context(), session.T3CodeThreadID)
	require.NoError(t, err)
	assert.False(t, unlinked)
}

// T3 Code continues a cut-short turn when it starts again, so Forge keeps
// tracking a thread it could not stop while T3 Code was down.
func TestT3CodeStopWaitsForT3CodeToRun(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)
	shellRunning := f.launchShell(t)
	f.serverDown.Store(true)

	rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions/"+session.Key, nil, nil)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	rec = f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID, nil, nil)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, "an unforced deletion keeps a thread T3 Code may resume")
	assert.True(t, shellRunning(), "a refused deletion leaves the workspace's other sessions running")
	ws, err := f.database.GetWorkspace(t.Context(), f.wsID)
	require.NoError(t, err)
	require.NotNil(t, ws)
	assert.Equal(t, "ready", ws.Status, "a refused deletion never started")
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Len(t, rows, 1, "Forge keeps tracking the T3 Code thread")
	unlinked, err := f.database.IsT3CodeThreadUnlinked(t.Context(), session.T3CodeThreadID)
	require.NoError(t, err)
	assert.False(t, unlinked)

	rec = f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"?force=true", nil, nil)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.False(t, shellRunning())
	unlinked, err = f.database.IsT3CodeThreadUnlinked(t.Context(), session.T3CodeThreadID)
	require.NoError(t, err)
	assert.True(t, unlinked)
}

func TestT3CodeLaunchRecordsTheThreadForgeNamed(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)
	launches := f.calls("orchestration.launchThread")
	require.Len(t, launches, 1)
	assert.Equal(t, session.T3CodeThreadID, launches[0]["threadId"], "T3 Code starts the thread Forge recorded")
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, session.T3CodeThreadID, rows[0].T3CodeThreadID)
}

func TestT3CodeRefusedLaunchLeavesNoSession(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	f.launchOutcome.Store("refuse")
	// T3 Code answered with a failure and has no such thread.
	require.NoError(t, os.WriteFile(f.settled, []byte("missing"), 0o600))
	rec := f.do(t, http.MethodPost, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions", map[string]any{"target_key": "t3code"}, nil)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Equal(t, int32(1), f.launches.Load(), "a launch T3 Code answered is not resent")
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Empty(t, rows)
	_, counted, err := f.database.PreferredWorkspaceAgentTarget(t.Context(), time.Time{}, []string{"t3code"})
	require.NoError(t, err)
	assert.False(t, counted, "a launch T3 Code refused is not counted as agent usage")
}

func TestT3CodeUncertainLaunchStaysTracked(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	f.launchOutcome.Store("drop")
	rec := f.do(t, http.MethodPost, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions", map[string]any{"target_key": "t3code"}, nil)
	// T3 Code may be running the thread, so Forge keeps tracking it and
	// shows it instead of reporting a failure that invites a second launch.
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	require.Len(t, rows, 1)

	// T3 Code does not report the thread yet, but it may still start it, so
	// Stop keeps tracking it and answers 503.
	require.NoError(t, os.WriteFile(f.settled, []byte("missing"), 0o600))
	stop := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions/"+rows[0].SessionKey, nil, nil)
	require.Equal(t, http.StatusServiceUnavailable, stop.Code, stop.Body.String())
	rows, err = f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	unlinked, err := f.database.IsT3CodeThreadUnlinked(t.Context(), rows[0].T3CodeThreadID)
	require.NoError(t, err)
	assert.False(t, unlinked)

	// A deletion refuses too, keeping the workspace and the thread's
	// session, and a forced deletion lets it go.
	refused := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID, nil, nil)
	require.Equal(t, http.StatusServiceUnavailable, refused.Code, refused.Body.String())
	rows, err = f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	unlinked, err = f.database.IsT3CodeThreadUnlinked(t.Context(), rows[0].T3CodeThreadID)
	require.NoError(t, err)
	assert.False(t, unlinked)
	deleted := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"?force=true", nil, nil)
	require.Equal(t, http.StatusNoContent, deleted.Code, deleted.Body.String())
}

func TestT3CodeUncertainLaunchNeverResendsItsPrompt(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	f.launchOutcome.Store("drop")
	rec := f.do(t, http.MethodPost, "/api/v1/workspaces/"+f.wsID+"/runtime/agent-handoffs",
		map[string]any{"target_key": "t3code", "message": "fix the bug"}, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var handoff WorkspaceAgentHandoffResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &handoff))
	assert.Equal(t, initialMessageUncertain, handoff.InitialMessage.State, "the prompt may already be with T3 Code")
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	require.Len(t, rows, 1)

	// T3 Code may already be working on the prompt, so Forge reports the
	// delivery as uncertain and does not send it again.
	retry := f.do(t, http.MethodPost,
		"/api/v1/workspaces/"+f.wsID+"/runtime/sessions/"+rows[0].SessionKey+"/initial-message",
		map[string]any{"target_key": "t3code", "message": "fix the bug"}, nil)
	var status agentInitialMessageStatusResponse
	require.NoError(t, json.Unmarshal(retry.Body.Bytes(), &status), retry.Body.String())
	assert.Equal(t, initialMessageUncertain, status.State)
	_, err = os.Stat(f.sendRecord)
	assert.ErrorIs(t, err, os.ErrNotExist, "the prompt is not sent a second time")
}

// Not parallel: it reads every goroutine's stack to see Stop waiting.
func TestT3CodeStopWaitsForItsLaunch(t *testing.T) { //nolint:paralleltest // reads every goroutine's stack
	f := newT3Fixture(t)
	gate := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(gate) }) })
	f.mu.Lock()
	f.launchGap = gate
	f.mu.Unlock()

	var wg sync.WaitGroup
	wg.Go(func() {
		f.do(t, http.MethodPost, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions", map[string]any{"target_key": "t3code"}, nil)
	})
	// The session is listed while T3 Code holds the launch.
	var key string
	require.Eventually(t, func() bool {
		rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
		if err != nil || len(rows) != 1 || f.launches.Load() != 1 {
			return false
		}
		key = rows[0].SessionKey
		return true
	}, 10*time.Second, 5*time.Millisecond)

	wg.Go(func() {
		rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions/"+key, nil, nil)
		assert.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	})
	require.Eventually(t, func() bool {
		stacks := make([]byte, 1<<22)
		stacks = stacks[:runtime.Stack(stacks, true)]
		return bytes.Contains(stacks, []byte("stopWorkspaceRuntimeSession(")) &&
			bytes.Contains(stacks, []byte("(*KeyedLocks).Lock("))
	}, 10*time.Second, 5*time.Millisecond, "Stop waits for the launch")
	assert.Empty(t, f.calls("orchestration.forceStopThread"))

	release.Do(func() { close(gate) })
	wg.Wait()
	stops := f.calls("orchestration.forceStopThread")
	require.Len(t, stops, 1, "Stop ends the thread the launch started")
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Empty(t, rows)
}

func TestT3CodeLaunchThatNeverReachedT3LeavesNoSession(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	f.launchOutcome.Store("unreachable")
	rec := f.do(t, http.MethodPost, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions", map[string]any{"target_key": "t3code"}, nil)
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	assert.Zero(t, f.launches.Load(), "no launch reached T3 Code")
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Empty(t, rows)
	_, counted, err := f.database.PreferredWorkspaceAgentTarget(t.Context(), time.Time{}, []string{"t3code"})
	require.NoError(t, err)
	assert.False(t, counted)
}

// T3 Code can fail after it has started the thread, so a failure it answers
// leaves the session tracked, and shown, while the thread exists.
func TestT3CodeFailedLaunchOfAnExistingThreadStaysTracked(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	f.launchOutcome.Store("refuse")
	rec := f.do(t, http.MethodPost, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions", map[string]any{"target_key": "t3code"}, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
}

func TestT3CodeStopHoldsTheQueueBeforeForceStop(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)
	// A queued follow-up keeps T3 Code from settling the thread.
	f.failSettle.Store(true)

	rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions/"+session.Key, nil, nil)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	f.mu.Lock()
	var order []string
	for _, rpc := range f.rpcs {
		switch rpc.Tag {
		case "orchestration.dispatchCommand":
			order = append(order, rpc.Payload["type"].(string))
		case "orchestration.forceStopThread":
			order = append(order, "force-stop")
		}
	}
	f.mu.Unlock()
	assert.Equal(t, []string{"thread.stop", "force-stop", "thread.settle"}, order,
		"Stop holds the queue so the queued follow-up cannot start")
	unlinked, err := f.database.IsT3CodeThreadUnlinked(t.Context(), session.T3CodeThreadID)
	require.NoError(t, err)
	assert.True(t, unlinked)
}

func TestForcedDeletionProceedsWhenT3CodeCannotStopTheThread(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)
	shellRunning := f.launchShell(t)
	f.failStop.Store(true)

	rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID, nil, nil)
	require.NotEqual(t, http.StatusNoContent, rec.Code, "an unforced deletion keeps a thread Forge could not stop")
	assert.True(t, shellRunning(), "a refused deletion leaves the workspace's other sessions running")
	rec = f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"?force=true", nil, nil)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	unlinked, err := f.database.IsT3CodeThreadUnlinked(t.Context(), session.T3CodeThreadID)
	require.NoError(t, err)
	assert.True(t, unlinked)
}

// A deletion refused partway still ends the sessions of the threads it
// already stopped, because those threads are settled.
func TestRefusedDeletionEndsTheT3CodeSessionsItStopped(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	first := f.launch(t)
	second := f.launch(t)
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	// Deletion stops the threads in the order the rows are stored.
	stoppedFirst, failing := first, second
	if rows[0].SessionKey == second.Key {
		stoppedFirst, failing = second, first
	}
	f.failStopThread.Store(failing.T3CodeThreadID)

	rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID, nil, nil)
	require.NotEqual(t, http.StatusNoContent, rec.Code)
	rows, err = f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, failing.Key, rows[0].SessionKey)
	assert.NotEqual(t, stoppedFirst.Key, rows[0].SessionKey)
}

// T3 Code answers a force-stop it is still carrying out with "releasing";
// Stop and deletion refuse with 503 so the user tries again.
func TestT3CodeStillStoppingAnswers503(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)
	f.stillStopping.Store(true)

	rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions/"+session.Key, nil, nil)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	rec = f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID, nil, nil)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Len(t, rows, 1, "Forge keeps tracking an agent T3 Code may still run")
}

// A missing t3 CLI is retryable once T3 Code is reinstalled, so Stop answers
// 503 and keeps the session.
func TestT3CodeStopWithoutTheCLIAnswers503(t *testing.T) { //nolint:paralleltest // empties PATH
	f := newT3Fixture(t)
	session := f.launch(t)
	require.NoError(t, os.RemoveAll(filepath.Join(f.home, "runtime", "versions")))
	t.Setenv("PATH", t.TempDir())

	rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions/"+session.Key, nil, nil)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
}

// A request canceled after T3 Code stopped the thread still unlinks it, so
// its later hooks are never adopted as a new workspace.
func TestT3CodeStopUnlinksTheThreadWhenTheRequestIsCanceled(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.onSettle = cancel

	_, stopErr := f.handler.stopT3CodeThread(ctx, session.T3CodeThreadID)
	require.NoError(t, stopErr)
	require.Error(t, ctx.Err(), "the request was canceled during the stop")
	unlinked, err := f.database.IsT3CodeThreadUnlinked(t.Context(), session.T3CodeThreadID)
	require.NoError(t, err)
	assert.True(t, unlinked)
}

// Another fleet member cannot start a T3 Code thread here, because its
// browser cannot show this host's T3 Code chat.
func TestT3CodeLaunchFromAFleetPeerIsRefused(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	ctx := federationauth.WithPrincipal(t.Context(), federationauth.Principal{NodeID: "peer-node"})
	// Both a launch and a quick action's handoff, which runs past the request.
	for path, body := range map[string]string{
		"/runtime/sessions":       `{"target_key":"t3code"}`,
		"/runtime/agent-handoffs": `{"target_key":"t3code","message":"Summarize this change"}`,
	} {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/workspaces/"+f.wsID+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		f.mux.ServeHTTP(rec, req)
		require.Equal(t, http.StatusConflict, rec.Code, "%s: %s", path, rec.Body.String())
	}
	assert.Empty(t, f.calls("orchestration.launchThread"))
}

// A Stop request canceled after T3 Code stopped the thread still ends the
// session, so it is not left listed as running.
func TestT3CodeStopRequestCanceledAfterTheStopEndsTheSession(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.onSettle = cancel

	req := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions/"+session.Key, nil)
	f.mux.ServeHTTP(httptest.NewRecorder(), req)
	require.Error(t, ctx.Err(), "the request was canceled during the stop")
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// T3 Code's CLI reports a server it cannot reach, so Stop answers 503 and
// keeps the session for a retry.
func TestT3CodeStopWithAnUnreachableServerAnswers503(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	session := f.launch(t)
	require.NoError(t, os.WriteFile(f.settled, []byte("unreachable"), 0o600))

	rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions/"+session.Key, nil, nil)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
}

func TestT3CodeLaunchRejectsAnACPSessionToResume(t *testing.T) {
	t.Parallel()
	f := newT3Fixture(t)
	rec := f.do(t, http.MethodPost, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions",
		map[string]any{"target_key": "t3code", "acp_session_id": "acp-1"}, nil)
	assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Zero(t, f.launches.Load())
}

// A launch is admitted before it prepares, so deleting the workspace while
// T3 Code is slow to answer waits for the launch and then stops its thread.
// Not parallel: it reads every goroutine's stack to see deletion waiting.
func TestDeletingWorkspaceWaitsForALaunchStillPreparing(t *testing.T) { //nolint:paralleltest // reads every goroutine's stack
	f := newT3Fixture(t)
	gate := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(gate) }) })
	f.mu.Lock()
	f.settingsGap = gate
	f.mu.Unlock()

	var session localruntime.SessionInfo
	var wg sync.WaitGroup
	wg.Go(func() {
		rec := f.do(t, http.MethodPost, "/api/v1/workspaces/"+f.wsID+"/runtime/sessions", map[string]any{"target_key": "t3code"}, nil)
		if assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String()) {
			assert.NoError(t, json.Unmarshal(rec.Body.Bytes(), &session))
		}
	})
	require.Eventually(t, func() bool { return len(f.calls("server.getSettings")) == 1 }, 10*time.Second, 5*time.Millisecond)
	var deleted atomic.Bool
	wg.Go(func() {
		rec := f.do(t, http.MethodDelete, "/api/v1/workspaces/"+f.wsID, nil, nil)
		assert.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		deleted.Store(true)
	})
	// Release T3 Code only once deletion is waiting for launches, or has
	// already finished without waiting.
	require.Eventually(t, func() bool {
		stacks := make([]byte, 1<<22)
		stacks = stacks[:runtime.Stack(stacks, true)]
		return deleted.Load() || bytes.Contains(stacks, []byte("(*Manager).waitInflight("))
	}, 10*time.Second, 5*time.Millisecond)
	assert.False(t, deleted.Load(), "deletion waits for the launch still preparing")
	release.Do(func() { close(gate) })
	wg.Wait()

	require.NotEmpty(t, session.T3CodeThreadID)
	f.assertStoppedAndSettled(t, session.T3CodeThreadID)
	ws, err := f.database.GetWorkspace(t.Context(), f.wsID)
	require.NoError(t, err)
	assert.Nil(t, ws)
}
