package workspaceapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/projects"
	"go.kenn.io/forge/internal/t3code"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/forge/platform"
)

const inventoryThreadID = "mcp:5f0c1e2a-0b7d-4c1e-9a43-2d6f8e1b7c90"

// t3InventoryFixture is a repository with a main checkout and a linked
// worktree on feature/login, and a T3 Code server whose threads the test sets.
type t3InventoryFixture struct {
	database   *db.DB
	handler    *Handler
	mux        *http.ServeMux
	repoID     int64
	main       string
	mainBranch string
	mainHead   string
	worktree   string
	head       string
	transcript string

	mu       sync.Mutex
	threads  []map[string]any
	projects []map[string]any
	clock    time.Time
	// settled is what the fake t3 CLI answers for the thread's settled state.
	settled string
	// shellFails makes T3 Code fail to list its threads.
	shellFails bool
	snapshots  int
	stream     http.HandlerFunc
}

func newT3InventoryFixture(t *testing.T) *t3InventoryFixture {
	t.Helper()
	ctx := t.Context()
	f := &t3InventoryFixture{database: dbtest.Open(t), clock: time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)}
	var err error
	f.repoID, err = reposeed.Seed(ctx, f.database, db.RepoIdentity{
		Platform: "github", PlatformHost: "github.com", Owner: "acme", Name: "widget",
	})
	require.NoError(t, err)

	repository := gitfixture.NewRepository(t, false)
	gitfixture.Run(t, repository.Dir, "remote", "add", "origin", "git@github.com:acme/widget.git")
	f.main, err = filepath.EvalSymlinks(repository.Dir)
	require.NoError(t, err)
	f.mainBranch = strings.TrimSpace(string(gitfixture.Run(t, f.main, "branch", "--show-current")))
	f.mainHead = strings.TrimSpace(string(gitfixture.Run(t, f.main, "rev-parse", "HEAD")))
	linked := filepath.Join(gitfixture.ScratchDir(t), "login")
	gitfixture.Run(t, f.main, "worktree", "add", "-q", "-b", "feature/login", linked)
	require.NoError(t, os.WriteFile(filepath.Join(linked, "login.txt"), []byte("login\n"), 0o600))
	gitfixture.Run(t, linked, "add", "login.txt")
	gitfixture.Run(t, linked, "commit", "-q", "-m", "login")
	f.worktree, err = filepath.EvalSymlinks(linked)
	require.NoError(t, err)
	f.head = strings.TrimSpace(string(gitfixture.Run(t, f.worktree, "rev-parse", "HEAD")))
	f.transcript = filepath.Join(t.TempDir(), "session.jsonl")
	require.NoError(t, os.WriteFile(f.transcript, []byte(externalClaudeTranscript), 0o600))

	server := httptest.NewServer(http.HandlerFunc(f.serveT3))
	t.Cleanup(server.Close)
	home := t.TempDir()
	versionDir := filepath.Join(home, "runtime", "versions", "0.1.13")
	require.NoError(t, os.MkdirAll(versionDir, 0o755))
	f.settled = filepath.Join(t.TempDir(), "settled")
	require.NoError(t, os.WriteFile(f.settled, []byte("false"), 0o600))
	cli, err := os.ReadFile(filepath.Join(writeFakeT3CLI(t, f.settled, filepath.Join(t.TempDir(), "sends")), "t3"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(versionDir, "t3"), cli, 0o755))
	client := t3code.NewClient(
		filepath.Join(t.TempDir(), "t3code-session.json"),
		t3code.WithT3Home(home),
		t3code.WithRuntimeStateReader(func(string) (*t3code.RuntimeState, error) {
			return &t3code.RuntimeState{Version: 1, PID: os.Getpid(), Port: 3774, Origin: server.URL, ServerVersion: "0.1.13"}, nil
		}),
		t3code.WithPairTokenFunc(func(context.Context, string, *t3code.RuntimeState) (string, error) {
			return "pair-token", nil
		}),
	)

	resolver := stubLaunchSpecResolver{}
	manager := workspacetest.NewManager(t, f.database, t.TempDir())
	manager.SetLaunchSpecResolver(resolver)
	tmux := filepath.Join(t.TempDir(), "tmux")
	require.NoError(t, os.WriteFile(tmux, []byte("#!/bin/sh\nexit 0\n"), 0o755))
	manager.SetTmuxCommand([]string{tmux})
	enabled := true
	agents := []config.Agent{{Key: "t3code", Label: "T3 Code", Protocol: "t3code", Enabled: &enabled}}
	f.handler = New(Deps{
		DB: f.database, Workspaces: manager, LaunchSpecResolver: resolver,
		Runtime: localruntime.NewManager(localruntime.Options{
			ACPSessionsDir:  t.TempDir(),
			Targets:         localruntime.ResolveLaunchTargets(agents, nil, nil),
			T3CodeAvailable: client.CheckAvailable,
		}),
		AgentActivity:      agentactivity.NewStore(t.TempDir()),
		T3Code:             client,
		EnrichmentDisabled: true,
		Now:                f.now,
	})
	f.handler.ApplyConfig(ConfigSnapshot{
		KnownPlatformHosts:  []projects.KnownPlatformHost{{Platform: "github", Host: "github.com"}},
		AdoptExternalAgents: true,
		Agents:              agents,
	})
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		require.NoError(t, f.handler.Shutdown(shutdownCtx))
	})
	f.mux = http.NewServeMux()
	f.handler.Register(humago.NewWithPrefix(f.mux, "/api/v1", huma.DefaultConfig("workspace test", "1")))
	return f
}

func (f *t3InventoryFixture) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clock
}

func (f *t3InventoryFixture) serveT3(w http.ResponseWriter, r *http.Request) {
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
	case "/ws":
		f.stream(w, r)
	case "/api/orchestration/shell":
		if r.Header.Get("Cookie") != "t3_session=cookie-1" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.snapshots++
		body, err := json.Marshal(map[string]any{"snapshotSequence": 7, "threads": f.threads, "archivedThreads": []any{}, "projects": f.projects})
		if f.shellFails {
			err = errors.New("snapshot unavailable")
		}
		f.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(body)
	default:
		http.NotFound(w, r)
	}
}

// setThread makes T3 Code report one thread in worktree, with fields
// overriding an open, top-level thread's.
func (f *t3InventoryFixture) setThread(worktree string, fields map[string]any) {
	thread := map[string]any{
		"id": inventoryThreadID, "projectId": "proj-test", "title": "Fix login", "status": "completed",
		"branch": "feature/login", "worktreePath": worktree,
		"lineage":         map[string]any{"parentThreadId": nil, "relationshipToParent": nil, "rootThreadId": inventoryThreadID},
		"settledOverride": nil, "settledAt": nil, "snoozedUntil": nil, "pendingRuntimeRequest": nil,
		"archivedAt": nil, "deletedAt": nil, "updatedAt": "2026-01-15T11:00:00Z",
	}
	maps.Copy(thread, fields)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.threads = []map[string]any{thread}
}

func (f *t3InventoryFixture) openPull(t *testing.T, branch, head string) {
	t.Helper()
	now := time.Now().UTC()
	_, err := f.database.UpsertMergeRequest(t.Context(), &db.MergeRequest{
		RepoID: f.repoID, PlatformID: 4200, Number: 42, URL: "https://github.com/acme/widget/pull/42",
		Title: "Fix login", Author: "alice", State: "open", HeadBranch: branch, BaseBranch: "main",
		HeadRepoCloneURL: "https://github.com/acme/widget.git", PlatformHeadSHA: head,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	})
	require.NoError(t, err)
}

// hook posts a prompt hook from the thread's agent, with headers naming the
// agent's process and thread.
func (f *t3InventoryFixture) hook(t *testing.T, headers map[string]string) {
	t.Helper()
	f.hookEvent(t, "UserPromptSubmit", headers)
}

func (f *t3InventoryFixture) hookEvent(t *testing.T, event string, headers map[string]string) {
	t.Helper()
	f.hookEventWith(t, event, nil, headers)
}

func (f *t3InventoryFixture) hookEventWith(t *testing.T, event string, fields, headers map[string]string) {
	t.Helper()
	payload := map[string]any{
		"session_id": "session-1", "cwd": f.worktree, "hook_event_name": event, "transcript_path": f.transcript,
	}
	for name, value := range fields {
		payload[name] = value
	}
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/agent-hooks/claude", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	f.mux.ServeHTTP(recorder, req)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
}

// pass runs a fresh inventory against the current T3 Code snapshot.
func (f *t3InventoryFixture) pass(t *testing.T) {
	t.Helper()
	f.mu.Lock()
	f.clock = f.clock.Add(t3CodeInventoryInterval)
	f.mu.Unlock()
	f.handler.runT3CodeThreadInventory(t.Context(), nil)
}

// sessions returns every workspace with its runtime sessions, waiting for a new
// workspace's setup to finish.
func (f *t3InventoryFixture) sessions(t *testing.T) map[string][]db.WorkspaceRuntimeSession {
	t.Helper()
	workspaces, err := f.database.ListWorkspaces(t.Context())
	require.NoError(t, err)
	out := make(map[string][]db.WorkspaceRuntimeSession, len(workspaces))
	for _, ws := range workspaces {
		require.Eventually(t, func() bool {
			f.handler.workspaceSetupMu.Lock()
			defer f.handler.workspaceSetupMu.Unlock()
			_, settingUp := f.handler.workspaceSetupDone[ws.ID]
			return !settingUp
		}, 5*time.Second, 10*time.Millisecond, "setup never finished")
		rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), ws.ID)
		require.NoError(t, err)
		out[ws.ID] = rows
	}
	return out
}

func TestT3CodeThreadWithAnOpenPullRequestGetsAWorkspace(t *testing.T) {
	f := newT3InventoryFixture(t)
	f.setThread(f.worktree, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	inventory := f.handler.runT3CodeThreadInventory(ctx, nil)
	require.NotNil(t, inventory)

	ready := make(chan struct{})
	f.stream = func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer conn.CloseNow()
		var req struct{ ID string }
		if !assert.NoError(t, wsjson.Read(ctx, conn, &req)) {
			return
		}
		// The reader hands off events one at a time. Acknowledging the
		// cursor means the watcher has finished the synchronization pass.
		chunk := map[string]any{"_tag": "Chunk", "requestId": req.ID, "values": []any{
			map[string]any{"kind": "synchronized", "throughSequence": 7},
			map[string]any{"kind": "cursor", "sequence": 8},
		}}
		var ack map[string]string
		if !assert.NoError(t, wsjson.Write(ctx, conn, chunk)) || !assert.NoError(t, wsjson.Read(ctx, conn, &ack)) {
			return
		}
		close(ready)
		<-conn.CloseRead(ctx).Done()
	}
	ticks := make(chan time.Time)
	require.True(t, f.handler.runBackground(func(context.Context) {
		f.handler.watchT3CodeThreads(ctx, inventory, ticks)
	}))
	select {
	case <-ready:
	case <-ctx.Done():
		require.NoError(t, ctx.Err())
	}
	require.Empty(t, f.sessions(t), "no pull request, so no workspace")
	f.openPull(t, "feature/login", f.head)
	// The second tick cannot be received until the first pass completes.
	for range 2 {
		select {
		case ticks <- f.now():
		case <-ctx.Done():
			require.NoError(t, ctx.Err())
		}
	}
	f.mu.Lock()
	assert.Equal(t, 1, f.snapshots)
	f.mu.Unlock()

	workspaces, err := f.database.ListWorkspaces(t.Context())
	require.NoError(t, err)
	require.Len(t, workspaces, 1)
	ws := workspaces[0]
	assert.True(t, ws.ExternalWorktree)
	assert.Equal(t, f.worktree, ws.WorktreePath)
	assert.Equal(t, 42, ws.ItemNumber)
	rows := f.sessions(t)[ws.ID]
	require.Len(t, rows, 1, "a later pass adds no second session")
	assert.Equal(t, string(localruntime.LaunchTargetT3Code), rows[0].Kind)
	assert.Equal(t, "t3code", rows[0].TargetKey)
	assert.Equal(t, inventoryThreadID, rows[0].T3CodeThreadID)
	assert.Equal(t, "env-test", rows[0].T3CodeEnvironmentID)
	// Forge did not launch the thread, so it does not count as a launch.
	_, counted, err := f.database.PreferredWorkspaceAgentTarget(t.Context(), time.Time{}, []string{"t3code"})
	require.NoError(t, err)
	assert.False(t, counted)
}

func TestT3CodeThreadsForgeLeavesUnmapped(t *testing.T) {
	future := "2026-02-01T00:00:00Z"
	cases := []struct {
		name  string
		setup func(t *testing.T, f *t3InventoryFixture)
	}{
		{"settled", func(t *testing.T, f *t3InventoryFixture) {
			t.Helper()
			f.setThread(f.worktree, map[string]any{"settledOverride": "settled"})
		}},
		{"snoozed", func(t *testing.T, f *t3InventoryFixture) {
			t.Helper()
			f.setThread(f.worktree, map[string]any{"snoozedUntil": future, "snoozedAt": "2026-01-15T10:00:00Z"})
		}},
		{"archived", func(t *testing.T, f *t3InventoryFixture) {
			t.Helper()
			f.setThread(f.worktree, map[string]any{"archivedAt": "2026-01-15T10:00:00Z"})
		}},
		{"subagent", func(t *testing.T, f *t3InventoryFixture) {
			t.Helper()
			f.setThread(f.worktree, map[string]any{"lineage": map[string]any{"relationshipToParent": "subagent"}})
		}},
		{"unlinked when its workspace was deleted", func(t *testing.T, f *t3InventoryFixture) {
			t.Helper()
			f.setThread(f.worktree, nil)
			require.NoError(t, f.database.UnlinkT3CodeThread(t.Context(), inventoryThreadID, time.Now()))
		}},
		{"in the main checkout", func(t *testing.T, f *t3InventoryFixture) {
			t.Helper()
			f.setThread(f.main, map[string]any{"branch": f.mainBranch})
			f.openPull(t, f.mainBranch, f.mainHead)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newT3InventoryFixture(t)
			f.openPull(t, "feature/login", f.head)
			tc.setup(t, f)
			f.pass(t)
			assert.Empty(t, f.sessions(t))
		})
	}
}

// T3 Code wakes a snoozed thread for a waiting guest message, so its sidebar
// shows the thread as active, and Forge maps it the same way.
func TestSnoozedT3CodeThreadThatT3CodeWokeGetsAWorkspace(t *testing.T) {
	f := newT3InventoryFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.setThread(f.worktree, map[string]any{
		"snoozedUntil": "2026-02-01T00:00:00Z", "snoozedAt": "2026-01-15T10:00:00Z", "pendingGuestMessageCount": 1,
	})
	f.pass(t)
	assert.Len(t, f.sessions(t), 1)
}

// A thread in a worktree Forge made joins that worktree's workspace, which
// already belongs to its pull request or task, even from a folder inside the
// worktree. A workspace that failed or is being deleted takes no thread.
func TestT3CodeThreadJoinsTheWorkspaceOnItsWorktree(t *testing.T) {
	for status, joins := range map[string]bool{"ready": true, "deleting": false, "deletion_failed": false, "error": false} {
		t.Run(status, func(t *testing.T) {
			f := newT3InventoryFixture(t)
			require.NoError(t, f.database.InsertWorkspace(t.Context(), &db.Workspace{
				ID: "ws-forge", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
				ItemType: db.WorkspaceItemTypePullRequest, ItemKey: "pr:7", ItemNumber: 7,
				GitHeadRef: "feature/login", WorkspaceBranch: "feature/login", WorktreePath: f.worktree, Status: status,
			}))
			frontend := filepath.Join(f.worktree, "frontend")
			require.NoError(t, os.MkdirAll(frontend, 0o755))
			f.setThread(frontend, nil)
			f.pass(t)

			rows, err := f.database.ListWorkspaceRuntimeSessions(t.Context(), "ws-forge")
			require.NoError(t, err)
			if !joins {
				assert.Empty(t, rows)
				return
			}
			require.Len(t, rows, 1)
			assert.Equal(t, inventoryThreadID, rows[0].T3CodeThreadID)
		})
	}
}

// T3 Code runs a thread with no worktree in its project's root, and Forge can
// file a project under a linked worktree, so such a thread maps too.
func TestT3CodeThreadInAProjectRootWorktreeGetsAWorkspace(t *testing.T) {
	f := newT3InventoryFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.projects = []map[string]any{{"id": "proj-test", "title": "widget", "workspaceRoot": f.worktree}}
	f.setThread(f.worktree, map[string]any{"worktreePath": nil})
	f.pass(t)
	assert.Len(t, f.sessions(t), 1)
}

// Deleting the workspace stops the thread and unlinks it, so a later pass
// never gives it a workspace again.
func TestDeletedT3CodeThreadWorkspaceStaysDeleted(t *testing.T) {
	f := newT3InventoryFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.setThread(f.worktree, nil)
	f.pass(t)
	sessions := f.sessions(t)
	require.Len(t, sessions, 1)

	// The thread is already settled, so stopping it asks T3 Code nothing more.
	require.NoError(t, os.WriteFile(f.settled, []byte("true"), 0o600))
	for id := range sessions {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/workspaces/"+id, nil)
		recorder := httptest.NewRecorder()
		f.mux.ServeHTTP(recorder, req)
		require.Equal(t, http.StatusNoContent, recorder.Code, recorder.Body.String())
	}
	f.pass(t)

	workspaces, err := f.database.ListWorkspaces(t.Context())
	require.NoError(t, err)
	assert.Empty(t, workspaces)
}

// Only the inventory gives a T3 Code thread a workspace. A thread it leaves
// unmapped gets none from its agent's hooks, even in a pull request's worktree.
func TestT3CodeThreadHooksGiveItNoWorkspace(t *testing.T) {
	for name, setup := range map[string]func(f *t3InventoryFixture){
		"snoozed thread": func(f *t3InventoryFixture) {
			f.setThread(f.worktree, map[string]any{"snoozedUntil": "2026-02-01T00:00:00Z", "snoozedAt": "2026-01-15T10:00:00Z"})
		},
		"unreadable threads": func(f *t3InventoryFixture) {
			f.setThread(f.worktree, nil)
			f.mu.Lock()
			f.shellFails = true
			f.mu.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newT3InventoryFixture(t)
			f.openPull(t, "feature/login", f.head)
			setup(f)
			f.hook(t, t3CodeHeaders())
			f.pass(t)
			f.handler.runExternalAgentSessionPass(t.Context())
			assert.Empty(t, f.sessions(t))
		})
	}
}

// Once the inventory maps a thread, its agent's hooks report to the thread's
// T3 Code session, and its SessionEnd clears that report.
func TestMappedT3CodeThreadReportsActivityFromItsHooks(t *testing.T) {
	f := newT3InventoryFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.setThread(f.worktree, nil)
	f.hook(t, t3CodeHeaders())
	f.pass(t)
	sessions := f.sessions(t)
	require.Len(t, sessions, 1)
	var key string
	for _, rows := range sessions {
		require.Len(t, rows, 1)
		assert.Equal(t, string(localruntime.LaunchTargetT3Code), rows[0].Kind)
		key = rows[0].SessionKey
	}

	f.hook(t, t3CodeHeaders())
	f.setThread(f.worktree, map[string]any{"status": "running"})
	f.pass(t)
	_, reported := f.handler.agentActivity.ReportUpdatedAt("claude", "session-1", key)
	require.True(t, reported)
	f.hookEvent(t, "SessionEnd", t3CodeHeaders())
	assert.Empty(t, f.handler.agentActivity.LiveReportsForWorkspace(f.worktree, []string{key}),
		"the snapshot must not duplicate the hook and keep the ended agent working")
}

func TestMappedT3CodeThreadShowsWorkWithoutHooks(t *testing.T) {
	f := newT3InventoryFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.setThread(f.worktree, map[string]any{"activityRunStatus": "running"})
	f.pass(t)
	require.Len(t, f.sessions(t), 1)

	list, err := f.handler.listWorkspaces(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, list.Body.Workspaces, 1)
	require.Equal(t, "working", derefString(list.Body.Workspaces[0].AgentState))

	f.setThread(f.worktree, nil)
	f.pass(t)
	list, err = f.handler.listWorkspaces(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, list.Body.Workspaces, 1)
	require.Equal(t, "done", derefString(list.Body.Workspaces[0].AgentState))
	completedAt := list.Body.Workspaces[0].AgentStateUpdatedAt
	require.NotNil(t, completedAt)

	// A periodic refresh must not make an acknowledged completion look new.
	f.pass(t)
	list, err = f.handler.listWorkspaces(t.Context(), nil)
	require.NoError(t, err)
	require.Len(t, list.Body.Workspaces, 1)
	assert.Equal(t, "done", derefString(list.Body.Workspaces[0].AgentState))
	assert.Equal(t, completedAt, list.Body.Workspaces[0].AgentStateUpdatedAt)
}

func TestT3CodeCompletionWhileForgeWasStopped(t *testing.T) {
	f := newT3InventoryFixture(t)
	f.openPull(t, "feature/login", f.head)
	root := t.TempDir()
	completion := func() string {
		t.Helper()
		f.handler.agentActivity = agentactivity.NewStoreWithClock(root, f.now)
		f.pass(t)
		require.Len(t, f.sessions(t), 1)
		list, err := f.handler.listWorkspaces(t.Context(), nil)
		require.NoError(t, err)
		require.Len(t, list.Body.Workspaces, 1)
		ws := list.Body.Workspaces[0]
		require.Equal(t, "done", derefString(ws.AgentState))
		return derefString(ws.AgentStateUpdatedAt)
	}
	f.setThread(f.worktree, map[string]any{"latestRunCompletedAt": f.now()})
	first := completion()
	require.NotEmpty(t, first)
	require.Equal(t, first, completion(), "reloading the same turn preserves its acknowledgement")

	// Forge never saw this turn running and received no hooks.
	completedAt := f.now()
	f.setThread(f.worktree, map[string]any{"latestRunCompletedAt": completedAt})
	second := completion()
	require.NotEqual(t, first, second, "a new completion needs a new sidebar acknowledgement")
	require.Equal(t, formatAgentActivityUpdatedAt(completedAt), second)
	require.Equal(t, second, completion())
}

func TestT3CodeSnapshotWorkEnds(t *testing.T) {
	setup := func(t *testing.T) (*t3InventoryFixture, string) {
		t.Helper()
		f := newT3InventoryFixture(t)
		f.openPull(t, "feature/login", f.head)
		f.setThread(f.worktree, map[string]any{"status": "running"})
		f.pass(t)
		sessions := f.sessions(t)
		require.Len(t, sessions, 1)
		var key string
		for _, rows := range sessions {
			require.Len(t, rows, 1)
			key = rows[0].SessionKey
		}
		snapshot, ok := f.handler.agentActivity.SnapshotForWorkspace(f.worktree, []string{key})
		require.True(t, ok)
		require.Equal(t, agentactivity.StateWorking, snapshot.State)
		return f, key
	}
	t.Run("hook finishes before the next refresh", func(t *testing.T) {
		f, key := setup(t)
		f.hookEvent(t, "PreToolUse", t3CodeHeaders())
		f.hookEvent(t, "Stop", t3CodeHeaders())
		snapshot, ok := f.handler.agentActivity.SnapshotForWorkspace(f.worktree, []string{key})
		require.True(t, ok)
		assert.Equal(t, agentactivity.StateDone, snapshot.State)

		f.setThread(f.worktree, nil)
		f.pass(t)
		list, err := f.handler.listWorkspaces(t.Context(), nil)
		require.NoError(t, err)
		require.Len(t, list.Body.Workspaces, 1)
		ws := list.Body.Workspaces[0]
		require.Equal(t, "done", derefString(ws.AgentState))
		assert.Equal(t, formatAgentActivityUpdatedAt(snapshot.UpdatedAt), derefString(ws.AgentStateUpdatedAt))

		// An older Stop must not hide a later turn that has no hooks.
		f.setThread(f.worktree, map[string]any{"status": "running"})
		f.pass(t)
		f.setThread(f.worktree, nil)
		f.pass(t)
		next, ok := f.handler.agentActivity.SnapshotForWorkspace(f.worktree, []string{key})
		require.True(t, ok)
		assert.Equal(t, agentactivity.StateDone, next.State)
		assert.True(t, next.UpdatedAt.After(snapshot.UpdatedAt))
	})
	t.Run("session end preserves the acknowledged Stop", func(t *testing.T) {
		f, key := setup(t)
		f.hookEvent(t, "Stop", t3CodeHeaders())
		stop, ok := f.handler.agentActivity.SnapshotForWorkspace(f.worktree, []string{key})
		require.True(t, ok)
		require.Equal(t, agentactivity.StateDone, stop.State)
		f.setThread(f.worktree, map[string]any{
			"latestRunStartedAt":   stop.UpdatedAt.Add(-time.Minute),
			"latestRunCompletedAt": stop.UpdatedAt.Add(time.Second),
		})
		f.pass(t)
		f.hookEvent(t, "SessionEnd", t3CodeHeaders())
		f.pass(t)
		after, ok := f.handler.agentActivity.SnapshotForWorkspace(f.worktree, []string{key})
		require.True(t, ok)
		require.Equal(t, stop, after)
	})
	t.Run("server gone after a temporary failure", func(t *testing.T) {
		f, key := setup(t)
		f.mu.Lock()
		f.shellFails = true
		f.mu.Unlock()
		f.pass(t)
		_, ok := f.handler.agentActivity.ReportUpdatedAt("t3code", inventoryThreadID, key)
		require.True(t, ok)
		f.hookEvent(t, "PermissionRequest", t3CodeHeaders())
		f.handler.t3Code = t3code.NewClient("", t3code.WithT3Home(t.TempDir()))
		f.pass(t)
		reports := f.handler.agentActivity.LiveReportsForWorkspace(f.worktree, []string{key})
		require.Len(t, reports, 1)
		assert.Equal(t, agentactivity.StateApproval, reports[0].State)
	})
}

// An agent waiting on a person sends no more hooks, so a request it made
// before Forge mapped its thread shows from T3 Code's snapshot until T3 Code
// no longer shows it.
func TestMappedT3CodeThreadShowsTheRequestItWaitsOn(t *testing.T) {
	approval := map[string]any{"pendingRuntimeRequest": map[string]any{
		"id": "request-1", "kind": "command", "createdAt": "2026-01-15T11:30:00Z",
	}}
	state := func(t *testing.T, f *t3InventoryFixture, key string) agentactivity.State {
		t.Helper()
		snapshot, ok := f.handler.agentActivity.SnapshotForWorkspace(f.worktree, []string{key})
		if !ok {
			return ""
		}
		return snapshot.State
	}
	newFixture := func(t *testing.T) (*t3InventoryFixture, string) {
		t.Helper()
		f := newT3InventoryFixture(t)
		f.openPull(t, "feature/login", f.head)
		f.setThread(f.worktree, approval)
		// The agent's approval hook came before Forge mapped the thread.
		f.hookEvent(t, "PermissionRequest", t3CodeHeaders())
		f.pass(t)
		var key string
		for _, rows := range f.sessions(t) {
			require.Len(t, rows, 1)
			key = rows[0].SessionKey
		}
		require.Equal(t, agentactivity.StateApproval, state(t, f, key))
		return f, key
	}

	t.Run("until T3 Code no longer shows it", func(t *testing.T) {
		f, key := newFixture(t)
		// The agent asks again once mapped, and the person answers while
		// Forge is stopped, so no hook says so.
		f.hookEvent(t, "PermissionRequest", t3CodeHeaders())
		f.setThread(f.worktree, map[string]any{"status": "idle"})
		f.pass(t)
		assert.Empty(t, state(t, f, key))
	})
	t.Run("until T3 Code snoozes the thread", func(t *testing.T) {
		f, key := newFixture(t)
		f.hookEvent(t, "PermissionRequest", t3CodeHeaders())
		// A question asked before the snooze leaves the thread snoozed.
		f.setThread(f.worktree, map[string]any{
			"snoozedUntil": "2026-02-01T00:00:00Z", "snoozedAt": "2026-01-15T11:45:00Z",
			"pendingRuntimeRequest": map[string]any{"id": "request-2", "kind": "user_input", "createdAt": "2026-01-15T11:40:00Z"},
		})
		f.pass(t)
		assert.Empty(t, state(t, f, key))
	})
	t.Run("until the thread leaves the snapshot", func(t *testing.T) {
		f, key := newFixture(t)
		// T3 Code's snapshot leaves out an archived thread.
		f.mu.Lock()
		f.threads = nil
		f.mu.Unlock()
		f.pass(t)
		assert.Empty(t, state(t, f, key))
	})
	t.Run("with adoption turned off", func(t *testing.T) {
		f, key := newFixture(t)
		config := f.handler.configSnapshot()
		config.AdoptExternalAgents = false
		f.handler.ApplyConfig(config)
		f.setThread(f.worktree, map[string]any{"status": "idle"})
		f.pass(t)
		assert.Empty(t, state(t, f, key))
	})
	t.Run("with the T3 Code agent turned off", func(t *testing.T) {
		f, key := newFixture(t)
		f.handler.runtime.UpdateTargets(nil)
		f.setThread(f.worktree, map[string]any{"status": "idle"})
		f.pass(t)
		assert.Empty(t, state(t, f, key))
	})
	t.Run("through hooks from before the request", func(t *testing.T) {
		f, key := newFixture(t)
		// Hooks Forge sees may be older than the request, and Claude's idle
		// notice says the agent waits, not what for.
		f.hookEvent(t, "PreToolUse", t3CodeHeaders())
		assert.Equal(t, agentactivity.StateApproval, state(t, f, key))
		f.hookEventWith(t, "Notification", map[string]string{"notification_type": "idle_prompt"}, t3CodeHeaders())
		assert.Equal(t, agentactivity.StateApproval, state(t, f, key))
		f.pass(t)
		assert.Equal(t, agentactivity.StateApproval, state(t, f, key))
		// Once T3 Code no longer shows the request, the hooks report the agent.
		f.setThread(f.worktree, nil)
		f.pass(t)
		assert.Equal(t, agentactivity.StateDone, state(t, f, key))
	})
}

// The real shell stream delivers replay and live updates in acknowledged
// chunks. Disconnect after each batch to exercise resumption from its cursor.
func TestT3CodeSubscriptionTracksActivityAcrossReconnects(t *testing.T) {
	f := newT3InventoryFixture(t)
	f.openPull(t, "feature/login", f.head)
	f.setThread(f.worktree, nil)
	f.stream = func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		var req struct {
			ID      string
			Tag     string
			Payload struct {
				AfterSequence           int
				AcceptShellDeltas       bool
				RequestCompletionMarker bool
			}
		}
		if !assert.NoError(t, wsjson.Read(ctx, conn, &req)) {
			return
		}
		assert.Equal(t, "t3_session=cookie-1", r.Header.Get("Cookie"))
		assert.Equal(t, "orchestration.subscribeShell", req.Tag)
		assert.True(t, req.Payload.AcceptShellDeltas)
		assert.True(t, req.Payload.RequestCompletionMarker)
		chunk := func(items ...any) {
			err := wsjson.Write(ctx, conn, map[string]any{"_tag": "Chunk", "requestId": req.ID, "values": items})
			if !assert.NoError(t, err) {
				return
			}
			var ack map[string]string
			assert.NoError(t, wsjson.Read(ctx, conn, &ack))
			assert.Equal(t, map[string]string{"_tag": "Ack", "requestId": req.ID}, ack)
		}
		switch req.Payload.AfterSequence {
		case 7:
			chunk(map[string]any{
				"kind": "snapshot", "resolvedRepositoryIdentityRoots": []string{f.worktree},
				"snapshot": map[string]any{"snapshotSequence": 100, "threads": []any{}},
			},
				map[string]any{"kind": "synchronized", "throughSequence": 8})
			chunk(map[string]any{
				"kind": "thread.patched", "location": "active", "threadId": inventoryThreadID, "sequence": 9,
				"patch": map[string]any{"status": "running"},
			})
		case 9:
			chunk(map[string]any{
				"kind": "thread.updated", "sequence": 10, "location": "active",
				"thread": map[string]any{
					"id": inventoryThreadID, "worktreePath": f.worktree, "status": "waiting",
					"pendingRuntimeRequest": map[string]any{"kind": "user_input"},
				},
			},
				map[string]any{"kind": "synchronized", "throughSequence": 11})
		case 11:
			chunk(map[string]any{"kind": "synchronized"},
				map[string]any{"kind": "thread.removed", "location": "active", "threadId": inventoryThreadID, "sequence": 12})
		case 12:
			// A cursor outside the replay window gets a new authoritative snapshot.
			chunk(map[string]any{
				"kind": "snapshot", "snapshot": map[string]any{
					"snapshotSequence": 20, "threads": []any{map[string]any{
						"id": inventoryThreadID, "worktreePath": f.worktree, "status": "running",
					}},
				},
			}, map[string]any{"kind": "synchronized"})
		default:
			assert.Fail(t, "unexpected cursor", "%d", req.Payload.AfterSequence)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	inventory := f.handler.runT3CodeThreadInventory(ctx, nil)
	require.NotNil(t, inventory)
	require.Len(t, f.sessions(t), 1)
	for _, want := range []string{"working", "input", "", "working"} {
		inventory = f.handler.watchT3CodeThreads(ctx, inventory, nil)
		require.NotNil(t, inventory)
		list, err := f.handler.listWorkspaces(ctx, nil)
		require.NoError(t, err)
		require.Len(t, list.Body.Workspaces, 1)
		require.Equal(t, want, derefString(list.Body.Workspaces[0].AgentState))
	}
	assert.Equal(t, int64(20), inventory.Sequence)
	// Local adoption passes also use the inventory while the socket is idle.
	require.NotNil(t, f.handler.runT3CodeThreadInventory(ctx, inventory))
	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Equal(t, 1, f.snapshots)
}

func TestExternalRegistrationT3CodeEnabledAfterIdleHook(t *testing.T) {
	f := newT3InventoryFixture(t)
	ctx := t.Context()
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	cfg := f.handler.configSnapshot()
	cfg.AdoptExternalAgents = false
	f.handler.ApplyConfig(cfg)
	api := externalSessionFixture{mux: f.mux}
	f.setThread(f.worktree, map[string]any{"status": "idle"})
	hook := map[string]any{"session_id": "native", "cwd": f.worktree, "hook_event_name": "Stop"}
	res := api.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", hook, false, map[string]string{"X-Kenn-Forge-T3code-Thread": inventoryThreadID})
	require.Equal(t, http.StatusOK, res.Code)
	saved, err := f.database.GetExternalAgentSession(ctx, "claude", "native")
	require.NoError(t, err)
	require.Nil(t, saved, "adoption off must not retain unrelated hooks")
	res = api.directRequest(t, http.MethodPost, registrationURL, map[string]any{
		"agent": "claude", "session_id": "native", "repo": repo.Identity(),
	}, false)
	require.Equal(t, http.StatusOK, res.Code)
	var receipt ExternalAgentRegistrationResponse
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &receipt))
	f.openPull(t, "feature/login", f.head)
	cfg.AdoptExternalAgents = true
	f.handler.ApplyConfig(cfg)
	f.pass(t)
	require.Empty(t, f.sessions(t))
	// A pending observation for the same route on another host cannot
	// delay this repository once its own registration is removed.
	other := db.RepoIdentity{Platform: "github", PlatformHost: "second.example", Owner: "acme", Name: "widget", Key: repo.Key}
	_, err = reposeed.Seed(ctx, f.database, other)
	require.NoError(t, err)
	_, err = f.database.RegisterExternalAgent(ctx, "claude", "unrelated", other.ProviderIdentity())
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, api.directRequest(t, http.MethodDelete, registrationURL+"/"+receipt.ID, nil, false).Code)
	f.pass(t)
	require.Len(t, f.sessions(t), 1)
}

func TestExternalRegistrationT3CodeDirectLinkSurvivesRestart(t *testing.T) {
	f := newT3InventoryFixture(t)
	ctx := t.Context()
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	cfg := f.handler.configSnapshot()
	cfg.AdoptExternalAgents = false
	previous := New(Deps{DB: f.database, AgentActivity: agentactivity.NewStore(t.TempDir()), Config: cfg})
	api := externalSessionFixture{mux: http.NewServeMux()}
	previous.Register(humago.NewWithPrefix(api.mux, "/api/v1", huma.DefaultConfig("previous", "1")))
	res := api.directRequest(t, http.MethodPost, registrationURL, map[string]any{
		"agent": "claude", "session_id": "native", "repo": repo.Identity(),
	}, false)
	require.Equal(t, http.StatusOK, res.Code)
	hook := map[string]any{"session_id": "native", "cwd": f.worktree, "hook_event_name": "SessionEnd"}
	res = api.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", hook, false, map[string]string{"X-Kenn-Forge-T3code-Thread": inventoryThreadID})
	require.Equal(t, http.StatusOK, res.Code)
	require.NoError(t, previous.Shutdown(ctx))

	// A fresh handler knows only the persisted registration and direct link.
	f.openPull(t, "feature/login", f.head)
	f.setThread(f.worktree, nil)
	f.pass(t)
	require.Empty(t, f.sessions(t))
	f.setThread(f.worktree, map[string]any{"id": "other-thread"})
	f.pass(t)
	workspaces := f.sessions(t)
	require.Len(t, workspaces, 1)
	for _, rows := range workspaces {
		require.Len(t, rows, 1)
		require.Equal(t, "other-thread", rows[0].T3CodeThreadID)
	}
}

func TestExternalRegistrationT3CodeProjectWithoutOrigin(t *testing.T) {
	f := newT3InventoryFixture(t)
	ctx := t.Context()
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	registrationProject(t, f.database, sql.NullInt64{Int64: f.repoID, Valid: true}, f.main, f.worktree)
	r, err := f.database.RegisterExternalAgent(ctx, "claude", "unknown", repo.Identity())
	require.NoError(t, err)
	gitfixture.Run(t, f.worktree, "remote", "remove", "origin")
	f.setThread(f.worktree, nil)
	f.pass(t)
	require.Empty(t, f.sessions(t)["local"])
	require.NoError(t, f.database.DeleteExternalAgentRegistration(ctx, r.ID))
	f.pass(t)
	require.Len(t, f.sessions(t)["local"], 1)
}

func TestExternalRegistrationT3CodeRepositoryUnion(t *testing.T) {
	for _, source := range []string{"project", "workspace", "inactive workspace", "pull request"} {
		t.Run(source, func(t *testing.T) {
			f := newT3InventoryFixture(t)
			ctx := t.Context()
			repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
			require.NoError(t, err)
			other := db.RepoIdentity{Platform: "github", PlatformHost: "second.example", Owner: "acme", Name: "widget", Key: repo.Key}
			_, err = reposeed.Seed(ctx, f.database, other)
			require.NoError(t, err)
			cfg := f.handler.configSnapshot()
			cfg.KnownPlatformHosts = append(cfg.KnownPlatformHosts, projects.KnownPlatformHost{Platform: "github", Host: "second.example"})
			f.handler.ApplyConfig(cfg)
			r, err := f.database.RegisterExternalAgent(ctx, "claude", "pending", repo.Identity())
			require.NoError(t, err)
			switch source {
			case "project":
				registrationProject(t, f.database, sql.NullInt64{Int64: f.repoID, Valid: true}, f.main, f.worktree)
			case "workspace", "inactive workspace":
				require.NoError(t, f.database.InsertWorkspace(ctx, &db.Workspace{
					ID: "local", RepoID: f.repoID, Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
					ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: "feature", Status: "ready", WorktreePath: f.worktree,
				}))
				if source == "inactive workspace" {
					replacement := db.GitHubRepoIdentity("github.com", "acme", "widget")
					replacement.Key = platform.RepositoryIDKey(88)
					_, err = reposeed.Seed(ctx, f.database, replacement)
					require.NoError(t, err)
				}
			case "pull request":
				f.openPull(t, "feature/login", f.head)
				gitfixture.Run(t, f.worktree, "remote", "add", "upstream", "git@github.com:acme/widget.git")
			}
			gitfixture.Run(t, f.worktree, "remote", "set-url", "origin", "git@second.example:acme/widget.git")
			f.setThread(f.worktree, nil)
			check := func() {
				t.Helper()
				f.pass(t)
				if source == "pull request" {
					require.Empty(t, f.sessions(t))
				} else {
					require.Empty(t, f.sessions(t)["local"])
				}
			}
			check()
			b, err := f.database.RegisterExternalAgent(ctx, "claude", "other", other.ProviderIdentity())
			require.NoError(t, err)
			require.NoError(t, f.database.DeleteExternalAgentRegistration(ctx, r.ID))
			check()
			require.NoError(t, f.database.DeleteExternalAgentRegistration(ctx, b.ID))
			f.pass(t)
			sessions := f.sessions(t)
			require.Len(t, sessions, 1)
			for _, rows := range sessions {
				require.Len(t, rows, 1)
			}
		})
	}
}

func TestExternalRegistrationT3CodeNeedsExactLink(t *testing.T) {
	f := newT3InventoryFixture(t)
	ctx := t.Context()
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	api := externalSessionFixture{mux: f.mux}
	cfg := f.handler.configSnapshot()
	cfg.AdoptExternalAgents = false
	f.handler.ApplyConfig(cfg)
	r, err := f.database.RegisterExternalAgent(ctx, "claude", "native", repo.Identity())
	require.NoError(t, err)
	report := func(event, thread string) {
		t.Helper()
		res := api.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", map[string]any{
			"session_id": "native", "cwd": f.worktree, "hook_event_name": event,
		}, false, map[string]string{"X-Kenn-Forge-T3code-Thread": thread})
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	}
	report("UserPromptSubmit", "")
	f.openPull(t, "feature/login", f.head)
	cfg.AdoptExternalAgents = true
	f.handler.ApplyConfig(cfg)
	f.setThread(f.worktree, nil)
	f.pass(t)
	require.Empty(t, f.sessions(t), "a direct hook alone cannot identify the thread")
	report("SessionEnd", "  ")
	f.pass(t)
	require.Empty(t, f.sessions(t), "a blank exit hook cannot identify the thread either")
	report("SessionStart", inventoryThreadID)
	report("Stop", "")
	f.pass(t)
	require.Empty(t, f.sessions(t))
	saved, err := f.database.GetExternalAgentSession(ctx, "claude", "native")
	require.NoError(t, err)
	require.Equal(t, inventoryThreadID, saved.T3CodeThreadID)
	f.setThread(f.worktree, map[string]any{"id": "other-thread"})
	f.pass(t)
	sessions := f.sessions(t)
	require.Len(t, sessions, 1)
	for _, rows := range sessions {
		require.Len(t, rows, 1)
		require.Equal(t, "other-thread", rows[0].T3CodeThreadID)
	}
	require.Equal(t, http.StatusNoContent, api.directRequest(t, http.MethodDelete, registrationURL+"/"+r.ID, nil, false).Code)
	f.setThread(f.worktree, nil)
	f.pass(t)
	sessions = f.sessions(t)
	require.Len(t, sessions, 1)
	for _, rows := range sessions {
		require.Len(t, rows, 2)
	}
}

func TestExternalRegistrationT3CodeConflictingLinks(t *testing.T) {
	f := newT3InventoryFixture(t)
	ctx := t.Context()
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	r, err := f.database.RegisterExternalAgent(ctx, "claude", "native", repo.Identity())
	require.NoError(t, err)
	api := externalSessionFixture{mux: f.mux}
	hook := map[string]any{"session_id": "native", "cwd": f.worktree, "hook_event_name": "UserPromptSubmit"}
	for _, thread := range []string{inventoryThreadID, "changed-thread"} {
		res := api.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", hook, false, map[string]string{"X-Kenn-Forge-T3code-Thread": thread})
		require.Equal(t, http.StatusOK, res.Code)
	}
	f.openPull(t, "feature/login", f.head)
	for _, thread := range []string{inventoryThreadID, "changed-thread"} {
		f.setThread(f.worktree, map[string]any{"id": thread})
		f.pass(t)
		require.Empty(t, f.sessions(t), "conflicting hooks cannot grant control over either thread")
	}
	require.Contains(t, api.directRequest(t, http.MethodGet, registrationURL, nil, false).Body.String(), "stale")
	require.Equal(t, http.StatusNoContent, api.directRequest(t, http.MethodDelete, registrationURL+"/"+r.ID, nil, false).Code)
	f.pass(t)
	require.Len(t, f.sessions(t), 1)
}

func TestExternalRegistrationT3CodeUnrelatedOrigin(t *testing.T) {
	f := newT3InventoryFixture(t)
	ctx := t.Context()
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	other := db.RepoIdentity{Platform: "github", PlatformHost: "second.example", Owner: "acme", Name: "widget", Key: repo.Key}
	_, err = reposeed.Seed(ctx, f.database, other)
	require.NoError(t, err)
	_, err = f.database.RegisterExternalAgent(ctx, "claude", "native", other.ProviderIdentity())
	require.NoError(t, err)
	api := externalSessionFixture{mux: f.mux}
	hook := map[string]any{"session_id": "native", "cwd": f.worktree, "hook_event_name": "Stop"}
	for _, thread := range []string{inventoryThreadID, "changed-thread"} {
		res := api.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", hook, false, map[string]string{"X-Kenn-Forge-T3code-Thread": thread})
		require.Equal(t, http.StatusOK, res.Code)
	}
	f.openPull(t, "feature/login", f.head)
	f.setThread(f.worktree, nil)
	f.pass(t)
	require.Len(t, f.sessions(t), 1, "a registration on another host cannot hold this thread")
}
