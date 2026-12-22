package workspaceapi

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/ptyowner"
	ptyownerruntime "go.kenn.io/forge/internal/ptyowner/runtime"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

func TestAllWorkspaceAgentSessions(t *testing.T) { //nolint:paralleltest // Sets the helper process environment.
	t.Setenv("KENN_FORGE_AGENT_SESSION_HELPER", "1")
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	database := dbtest.Open(t)
	runtime := localruntime.NewManager(localruntime.Options{
		Targets: []localruntime.LaunchTarget{{
			Key: "worker", Kind: localruntime.LaunchTargetAgent, Available: true,
			Command: []string{os.Args[0], "-test.run=^TestWorkspaceAgentSessionHelper$", "--", "sleep"},
		}},
		PtyOwnerRuntime: ptyownerruntime.New(&ptyowner.Client{
			Root: t.TempDir(), InProcess: true,
		}, nil),
	})
	t.Cleanup(runtime.Shutdown)
	var inputs atomic.Int32
	runtime.SetInputObserver(func(string) { inputs.Add(1) })
	reported := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	dir := t.TempDir()
	store := agentactivity.NewStoreWithClock(dir, func() time.Time { return reported })
	for _, id := range []string{"two", "one", "zero"} {
		host := id + ".example"
		_, err := reposeed.Seed(ctx, database, db.GitHubRepoIdentity(host, "acme", "widget"))
		require.NoError(err)
		path := t.TempDir()
		require.NoError(database.InsertWorkspace(ctx, &db.Workspace{
			ID: id, Platform: "github", PlatformHost: host, RepoOwner: "acme", RepoName: "widget",
			ItemType: db.WorkspaceItemTypeIssue, ItemNumber: 17, GitHeadRef: "topic", WorkspaceBranch: "topic",
			WorktreePath: path, TmuxSession: id, Status: "ready",
		}))
		if id == "zero" {
			require.NoError(database.UpsertWorkspaceRuntimeSession(ctx, &db.WorkspaceRuntimeSession{
				WorkspaceID: id, SessionKey: "saved", Scope: "session", TargetKey: "worker", Kind: "agent",
			}))
			continue
		}
		live, err := runtime.Launch(ctx, id, path, "worker")
		require.NoError(err)
		t.Cleanup(func() { runtime.StopWorkspace(context.WithoutCancel(ctx), id) })
		if id == "one" {
			require.NoError(store.Record("codex", "private", live.Key, path, agentactivity.StateWaiting))
		} else {
			require.NoError(store.Record("codex", "private", live.Key, t.TempDir(), agentactivity.StateDone))
		}
	}
	h := New(Deps{
		DB: database, Workspaces: workspacetest.NewManager(t, database, t.TempDir()),
		Runtime: runtime, AgentActivity: store,
	})
	got, err := h.ListAllWorkspaceAgentSessions(ctx)
	require.NoError(err)
	require.Len(got, 3)
	for i, id := range []string{"one", "two", "zero"} {
		assert.Equal(id, got[i].WorkspaceID)
		assert.False(got[i].Incomplete)
	}
	require.Len(got[0].Agents, 1)
	assert.Equal("codex", got[0].Agents[0].Agent)
	assert.Equal(agentactivity.StateWaiting, got[0].Agents[0].State)
	assert.Equal(reported, got[0].Agents[0].UpdatedAt)
	// Neither has a matching report; only the status tells the live agent from
	// the saved one that no longer runs.
	require.Len(got[1].Agents, 1)
	assert.NotEmpty(got[1].Agents[0].Runtime.Key)
	assert.Empty(got[1].Agents[0].State)
	assert.Equal(localruntime.SessionStatusRunning, got[1].Agents[0].Runtime.Status)
	require.Len(got[2].Agents, 1)
	assert.Equal("saved", got[2].Agents[0].Runtime.Key)
	assert.Empty(got[2].Agents[0].State)
	assert.Equal(localruntime.SessionStatusError, got[2].Agents[0].Runtime.Status)
	require.NoError(os.WriteFile(filepath.Join(dir, "bad.json"), nil, 0o600))
	got, err = h.ListAllWorkspaceAgentSessions(ctx)
	require.NoError(err)
	assert.True(got[1].Incomplete)
	assert.Equal(agentactivity.StateWaiting, got[0].Agents[0].State)
	assert.Zero(inputs.Load())
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = h.ListAllWorkspaceAgentSessions(canceled)
	require.ErrorIs(err, context.Canceled)
}

func TestAllWorkspaceAgentSessionsPassive(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	ctx := t.Context()
	f, launches := launchingChat(t)
	f.saveState(`{"messages":[{"role":"user","text":"private-prompt"}]}`)
	owner := newChatOwner("generation")
	var binds atomic.Int32
	owner.bind = func() { binds.Add(1) }
	f.serve(owner)
	ws, err := f.database.GetWorkspace(ctx, "workspace")
	require.NoError(err)
	require.NotNil(ws)
	for _, session := range []db.WorkspaceRuntimeSession{
		{SessionKey: "mirror", Kind: "acp"},
		{SessionKey: "thread", Kind: "t3code", T3CodeThreadID: "private-thread", T3CodeEnvironmentID: "private-host"},
		{SessionKey: "terminal", Kind: "shell"},
		{SessionKey: "parent", Kind: "agent"},
	} {
		session.WorkspaceID, session.Scope, session.TargetKey = ws.ID, "session", session.Kind
		require.NoError(f.database.UpsertWorkspaceRuntimeSession(ctx, &session))
	}
	reported := time.Date(2025, 2, 3, 4, 5, 6, 0, time.UTC)
	store := agentactivity.NewStoreWithClock(t.TempDir(), func() time.Time { return reported })
	f.handler.agentActivity = store
	require.NoError(f.database.RecordExternalAgentSession(ctx, db.ExternalAgentSession{
		Agent: "claude", SessionID: "external", CWD: ws.WorktreePath,
	}))
	require.NoError(f.database.AdoptExternalAgentSession(ctx, "claude", "external", ws.ID, "mirror"))
	require.NoError(store.Record("claude", "external", "mirror", ws.WorktreePath, agentactivity.StateApproval))
	_, err = f.database.RecordWorkspaceRuntimeConversation(ctx, "thread", "codex", "native")
	require.NoError(err)
	require.NoError(store.Record("codex", "hook", chatKey, ws.WorktreePath, agentactivity.StateDone))
	require.NoError(store.Record("t3code", "private-thread", "thread", ws.WorktreePath, agentactivity.StateApproval))
	_, err = f.database.RecordWorkspaceRuntimeConversation(ctx, "parent", "codex", "original")
	require.NoError(err)
	require.NoError(store.Record("claude", "nested", "parent", ws.WorktreePath, agentactivity.StateDone))
	approvalAt := reported
	reported = reported.Add(time.Minute)
	require.NoError(store.Record("claude", "nested", "mirror", ws.WorktreePath, agentactivity.StateDone))
	require.NoError(store.Record("codex", "external", "mirror", ws.WorktreePath, agentactivity.StateDone))
	require.NoError(store.Record("codex", "nested", "thread", ws.WorktreePath, agentactivity.StateDone))
	require.NoError(store.Record("codex", "native", "thread", ws.WorktreePath, agentactivity.StateDone))
	type agentRow struct {
		key, agent string
		status     localruntime.SessionStatus
		state      agentactivity.State
		updatedAt  time.Time
	}
	rows := func(agents []AgentReport) []agentRow {
		out := make([]agentRow, 0, len(agents))
		for _, a := range agents {
			out = append(out, agentRow{a.Runtime.Key, a.Agent, a.Runtime.Status, a.State, a.UpdatedAt})
		}
		return out
	}
	const parked, running, unavailable = localruntime.SessionStatusParked, localruntime.SessionStatusRunning, localruntime.SessionStatusError
	before := f.storedChats()
	got, err := f.handler.ListAllWorkspaceAgentSessions(ctx)
	require.NoError(err)
	require.Len(got, 1)
	assert.False(got[0].Incomplete)
	assert.Equal([]agentRow{
		{key: chatKey, status: parked},
		{key: "mirror", agent: "claude", status: parked, state: agentactivity.StateApproval, updatedAt: approvalAt},
		{key: "parent", status: unavailable},
		{key: "thread", agent: "t3code", status: running, state: agentactivity.StateApproval, updatedAt: approvalAt},
	}, rows(got[0].Agents))
	// Without a request of its own, the thread shows its native agent's newer report.
	reported = approvalAt
	require.NoError(store.Record("t3code", "private-thread", "thread", ws.WorktreePath, agentactivity.StateWorking))
	reported = approvalAt.Add(time.Minute)
	got, err = f.handler.ListAllWorkspaceAgentSessions(ctx)
	require.NoError(err)
	assert.Contains(rows(got[0].Agents), agentRow{key: "thread", agent: "codex", status: running, state: agentactivity.StateDone, updatedAt: reported})
	require.NoError(store.Remove("codex", "native", "thread"))
	require.NoError(f.database.MarkExternalAgentSessionHandedOff(ctx, "claude", "external", reported))
	require.NoError(store.Remove("t3code", "private-thread", "thread"))
	require.NoError(store.Record("acp", "owner", chatKey, ws.WorktreePath, agentactivity.StateInput))
	got, err = f.handler.ListAllWorkspaceAgentSessions(ctx)
	require.NoError(err)
	assert.Equal([]agentRow{
		{key: chatKey, agent: "acp", status: parked, state: agentactivity.StateInput, updatedAt: reported},
		{key: "mirror", status: parked},
		{key: "parent", status: unavailable},
		{key: "thread", status: running},
	}, rows(got[0].Agents))
	assert.Empty(f.runtime.ListSessions(ws.ID))
	assert.Equal(before, f.storedChats())
	assert.Zero(binds.Load())
	assert.Zero(launches())
	pages, commands := owner.received()
	assert.Empty(pages)
	assert.Empty(commands)
}

func TestAllWorkspaceAgentSessionsUnavailable(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	f := newChatFixture(t, localruntime.Options{})
	got, err := f.handler.ListAllWorkspaceAgentSessions(ctx)
	require.NoError(err)
	require.Len(got, 1)
	assert.True(got[0].Incomplete)
	assert.Len(got[0].Agents, 1)
	f.handler.agentActivity = agentactivity.NewStore(t.TempDir())
	ws, err := f.database.GetWorkspace(ctx, "workspace")
	require.NoError(err)
	require.NotNil(ws)
	require.NoError(f.handler.agentActivity.Record("claude", "external", chatKey, ws.WorktreePath, agentactivity.StateApproval))
	_, err = f.database.WriteDB().ExecContext(ctx, "DROP TABLE forge_external_agent_sessions")
	require.NoError(err)
	_, err = f.handler.ListAllWorkspaceAgentSessions(ctx)
	require.ErrorContains(err, "read mirrored chat")
	_, err = f.database.WriteDB().ExecContext(ctx, "DROP TABLE forge_workspace_runtime_sessions")
	require.NoError(err)
	_, err = f.handler.ListAllWorkspaceAgentSessions(ctx)
	require.ErrorContains(err, "list workspace runtime sessions failed")
}
