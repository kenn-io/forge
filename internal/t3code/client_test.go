package t3code

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
}

func TestNormalizeGitRemote(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "github.com/org/repo", normalizeGitRemote("https://github.com/Org/Repo.git"))
	assert.Equal(t, "github.com/org/repo", normalizeGitRemote("git@github.com:org/repo.git"))
	assert.Equal(t, "github.com/org/repo", normalizeGitRemote("ssh://git@github.com/org/repo"))
}

func TestClientLaunchThreadPairsAndUsesExistingWorktree(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	var pairCalls atomic.Int32
	var launchedPayload map[string]any
	worktreeDir := t.TempDir()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/t3/environment":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"environmentId":"env-1","orchestrationProtocolVersion":2,"serverVersion":"0.1.13"}`))
		case "/api/auth/session":
			if r.Header.Get("Cookie") == "t3_session=secret-cookie" {
				_, _ = w.Write([]byte(`{"authenticated":true}`))
				return
			}
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "/api/auth/browser-session":
			http.SetCookie(w, &http.Cookie{Name: "t3_session", Value: "secret-cookie", Path: "/"})
			w.WriteHeader(http.StatusOK)
		case "/api/projects":
			if r.Header.Get("Cookie") != "t3_session=secret-cookie" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			resp, _ := json.Marshal(map[string]any{
				"projects": []map[string]any{{
					"id":            "proj-1",
					"title":         "demo",
					"workspaceRoot": worktreeDir,
					"defaultModelSelection": map[string]any{
						"instanceId": "claude:default",
						"model":      "claude-sonnet-4-6",
					},
				}},
			})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(resp)
		case "/ws":
			if r.Header.Get("Cookie") != "t3_session=secret-cookie" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if r.URL.Query().Get("orchestrationProtocol") != "2" {
				http.Error(w, "bad protocol", http.StatusBadRequest)
				return
			}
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
			if req.Tag == "orchestration.launchThread" {
				launchedPayload = req.Payload
				reply, _ := json.Marshal(map[string]any{
					"_tag":      "Exit",
					"requestId": req.ID,
					"exit": map[string]any{
						"_tag":  "Success",
						"value": map[string]any{"threadId": "thread-42"},
					},
				})
				_ = conn.Write(r.Context(), websocket.MessageText, reply)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	sessionFile := filepath.Join(t.TempDir(), "t3code-session.json")
	client := NewClient(
		sessionFile,
		WithRuntimeStateReader(func(string) (*RuntimeState, error) {
			return &RuntimeState{Version: 1, PID: os.Getpid(), Port: 3774, Origin: srv.URL}, nil
		}),
		WithPairTokenFunc(func(context.Context, string, *RuntimeState, []string) (string, error) {
			pairCalls.Add(1)
			return "pair-token-1", nil
		}),
	)

	res, err := client.LaunchThread(ctx, LaunchThreadRequest{
		WorktreePath:   worktreeDir,
		Branch:         "feat/demo",
		Title:          "PR #42",
		InitialMessage: "fix the bug",
	})
	require.NoError(t, err)
	assert.Equal(t, "env-1", res.EnvironmentID)
	assert.Equal(t, "thread-42", res.ThreadID)
	assert.Equal(t, "proj-1", res.ProjectID)
	assert.Equal(t, int32(1), pairCalls.Load())

	strategy, ok := launchedPayload["workspaceStrategy"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "existing_worktree", strategy["type"])
	assert.Equal(t, worktreeDir, strategy["worktreePath"])
	assert.Equal(t, "feat/demo", strategy["branch"])
	initialMsg, ok := launchedPayload["initialMessage"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "fix the bug", initialMsg["text"])

	// A second launch reuses the persisted cookie without pairing again.
	res2, err := client.LaunchThread(ctx, LaunchThreadRequest{
		WorktreePath: worktreeDir,
		Title:        "Blank launch",
	})
	require.NoError(t, err)
	assert.Equal(t, "thread-42", res2.ThreadID)
	assert.Equal(t, int32(1), pairCalls.Load())
	_, hasInitial := launchedPayload["initialMessage"]
	assert.False(t, hasInitial)
}
