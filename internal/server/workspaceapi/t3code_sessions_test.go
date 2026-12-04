package workspaceapi

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	"go.kenn.io/forge/internal/t3code"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

func TestT3CodeWorkspaceSessionLifecycleAndHookRouting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	require := require.New(t)
	assert := assert.New(t)

	database := dbtest.Open(t)
	worktree := t.TempDir()
	wsID := "ws-t3code-lifecycle"
	require.NoError(database.InsertWorkspace(ctx, &db.Workspace{
		ID:              wsID,
		Platform:        "github",
		PlatformHost:    "github.com",
		RepoOwner:       "acme",
		RepoName:        "widget",
		ItemType:        db.WorkspaceItemTypePullRequest,
		ItemKey:         "pr:42",
		ItemNumber:      42,
		GitHeadRef:      "feat/demo",
		WorkspaceBranch: "feat/demo",
		WorktreePath:    worktree,
		Status:          "ready",
	}))

	var capturedLaunch map[string]any
	t3Server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/t3/environment":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"environmentId":"env-test","orchestrationProtocolVersion":2,"serverVersion":"0.1.13"}`))
		case "/api/auth/session":
			if r.Header.Get("Cookie") == "t3_session=cookie-1" {
				_, _ = w.Write([]byte(`{"authenticated":true}`))
				return
			}
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "/api/auth/browser-session":
			http.SetCookie(w, &http.Cookie{Name: "t3_session", Value: "cookie-1", Path: "/"})
			w.WriteHeader(http.StatusOK)
		case "/api/projects":
			body, _ := json.Marshal(map[string]any{
				"projects": []map[string]any{{
					"id":            "proj-test",
					"title":         "widget",
					"workspaceRoot": worktree,
					"defaultModelSelection": map[string]any{
						"instanceId": "claude:default",
						"model":      "claude-sonnet-4-6",
					},
				}},
			})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
		case "/ws":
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
			if err := json.Unmarshal(data, &req); err != nil {
				return
			}
			capturedLaunch = req.Payload
			reply, _ := json.Marshal(map[string]any{
				"_tag":      "Exit",
				"requestId": req.ID,
				"exit": map[string]any{
					"_tag":  "Success",
					"value": map[string]any{"threadId": "thread-99"},
				},
			})
			_ = conn.Write(r.Context(), websocket.MessageText, reply)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(t3Server.Close)

	t3Client := t3code.NewClient(
		filepath.Join(t.TempDir(), "t3code-session.json"),
		t3code.WithRuntimeStateReader(func(string) (*t3code.RuntimeState, error) {
			return &t3code.RuntimeState{Version: 1, PID: os.Getpid(), Port: 3774, Origin: t3Server.URL}, nil
		}),
		t3code.WithPairTokenFunc(func(context.Context, string, *t3code.RuntimeState, []string) (string, error) {
			return "pair-token", nil
		}),
	)

	enabled := true
	agents := []config.Agent{{
		Key:      "t3code",
		Label:    "T3 Code",
		Protocol: "t3code",
		Enabled:  &enabled,
	}}
	manager := workspacetest.NewManager(t, database, t.TempDir())
	activityStore := agentactivity.NewStore(t.TempDir())
	handler := New(Deps{
		DB:         database,
		Workspaces: manager,
		Runtime: localruntime.NewManager(localruntime.Options{
			ACPSessionsDir: t.TempDir(),
			Targets:        localruntime.ResolveLaunchTargets(agents, nil, nil),
		}),
		AgentActivity:      activityStore,
		T3Code:             t3Client,
		EnrichmentDisabled: true,
	})
	handler.ApplyConfig(ConfigSnapshot{
		AdoptExternalAgents: true,
		Agents:              agents,
	})
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		require.NoError(handler.Shutdown(shutdownCtx))
	})

	mux := http.NewServeMux()
	handler.Register(humago.NewWithPrefix(mux, "/api/v1", huma.DefaultConfig("workspace test", "1")))

	do := func(method, path string, payload any, headers map[string]string) *httptest.ResponseRecorder {
		var body *bytes.Reader
		if payload != nil {
			raw, err := json.Marshal(payload)
			require.NoError(err)
			body = bytes.NewReader(raw)
		} else {
			body = bytes.NewReader(nil)
		}
		req := httptest.NewRequestWithContext(ctx, method, path, body)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Launch a t3code runtime session via agent-handoffs with an initial prompt.
	handoffRec := do(http.MethodPost, "/api/v1/workspaces/"+wsID+"/runtime/agent-handoffs", map[string]any{
		"target_key": "t3code",
		"message":    "investigate flaky test",
	}, nil)
	require.Equal(http.StatusOK, handoffRec.Code, handoffRec.Body.String())

	var handoff WorkspaceAgentHandoffResponse
	require.NoError(json.Unmarshal(handoffRec.Body.Bytes(), &handoff))
	launched := handoff.Session
	assert.Equal(localruntime.LaunchTargetT3Code, launched.Kind)
	assert.Equal(localruntime.SessionStatusRunning, launched.Status)
	assert.Equal("env-test", launched.T3CodeEnvironmentID)
	assert.Equal("thread-99", launched.T3CodeThreadID)
	assert.Equal(initialMessageDelivered, handoff.InitialMessage.State)

	strategy, ok := capturedLaunch["workspaceStrategy"].(map[string]any)
	require.True(ok)
	assert.Equal("existing_worktree", strategy["type"])
	assert.Equal(worktree, strategy["worktreePath"])
	assert.Equal("feat/demo", strategy["branch"])
	initialMsg, ok := capturedLaunch["initialMessage"].(map[string]any)
	require.True(ok)
	assert.Equal("investigate flaky test", initialMsg["text"])

	// 1b. Launching a bare t3code session via /runtime/sessions also works.
	bareRec := do(http.MethodPost, "/api/v1/workspaces/"+wsID+"/runtime/sessions", map[string]any{
		"target_key": "t3code",
	}, nil)
	require.Equal(http.StatusOK, bareRec.Code, bareRec.Body.String())
	var bare localruntime.SessionInfo
	require.NoError(json.Unmarshal(bareRec.Body.Bytes(), &bare))
	assert.Equal(localruntime.LaunchTargetT3Code, bare.Kind)
	_, hasBareInitial := capturedLaunch["initialMessage"]
	assert.False(hasBareInitial)
	require.Equal(http.StatusNoContent, do(http.MethodDelete, "/api/v1/workspaces/"+wsID+"/runtime/sessions/"+bare.Key, nil, nil).Code)

	// 2. Listing workspace runtime returns the persisted t3code session as running.
	runtimeRec := do(http.MethodGet, "/api/v1/workspaces/"+wsID+"/runtime", nil, nil)
	require.Equal(http.StatusOK, runtimeRec.Code, runtimeRec.Body.String())
	var runtimeResp workspaceRuntimeResponse
	require.NoError(json.Unmarshal(runtimeRec.Body.Bytes(), &runtimeResp))
	require.Len(runtimeResp.Sessions, 1)
	assert.Equal(launched.Key, runtimeResp.Sessions[0].Key)
	assert.Equal(localruntime.LaunchTargetT3Code, runtimeResp.Sessions[0].Kind)
	assert.Equal(localruntime.SessionStatusRunning, runtimeResp.Sessions[0].Status)
	assert.Equal("env-test", runtimeResp.Sessions[0].T3CodeEnvironmentID)
	assert.Equal("thread-99", runtimeResp.Sessions[0].T3CodeThreadID)

	// 3. Agent hook carrying this Forge-owned T3 Code thread routes activity to
	// the Forge runtime session and does not record an external session for adoption.
	hookRec := do(http.MethodPost, "/api/v1/agent-hooks/claude", map[string]any{
		"session_id":      "claude-sub-1",
		"cwd":             worktree,
		"hook_event_name": "UserPromptSubmit",
	}, map[string]string{
		"X-Kenn-Forge-T3code-Thread": "thread-99",
	})
	require.Equal(http.StatusOK, hookRec.Code, hookRec.Body.String())

	externals, err := database.ListActiveExternalAgentSessions(ctx)
	require.NoError(err)
	assert.Empty(externals, "Forge-owned t3code thread must not be queued for external adoption")

	reports := activityStore.LiveReportsForWorkspace(worktree, []string{launched.Key})
	require.Len(reports, 1, "activity should be recorded against the Forge t3code runtime session")
	assert.Equal(launched.Key, reports[0].RuntimeSessionKey)
	assert.Equal(agentactivity.StateWorking, reports[0].State)

	// 4. Stopping the t3code session removes it from Forge without error.
	stopRec := do(http.MethodDelete, "/api/v1/workspaces/"+wsID+"/runtime/sessions/"+launched.Key, nil, nil)
	require.Equal(http.StatusNoContent, stopRec.Code, stopRec.Body.String())

	runtimeRecAfter := do(http.MethodGet, "/api/v1/workspaces/"+wsID+"/runtime", nil, nil)
	require.Equal(http.StatusOK, runtimeRecAfter.Code, runtimeRecAfter.Body.String())
	var runtimeRespAfter workspaceRuntimeResponse
	require.NoError(json.Unmarshal(runtimeRecAfter.Body.Bytes(), &runtimeRespAfter))
	assert.Empty(runtimeRespAfter.Sessions)
}
