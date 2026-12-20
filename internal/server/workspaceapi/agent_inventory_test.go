package workspaceapi

import (
	"context"
	"encoding/json"
	"net/http"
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
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/forge/platform"
)

func TestAgentInventory(t *testing.T) { //nolint:paralleltest // Sets the helper process environment.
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
	var first localruntime.SessionInfo
	var cwd string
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
			continue
		}
		live, err := runtime.Launch(ctx, id, path, "worker")
		require.NoError(err)
		t.Cleanup(func() { runtime.StopWorkspace(context.WithoutCancel(ctx), id) })
		if id == "one" {
			first, cwd = live, path
			require.NoError(store.Record("codex", "private", live.Key, path, agentactivity.StateWaiting))
		} else {
			require.NoError(store.Record("codex", "private", live.Key, t.TempDir(), agentactivity.StateDone))
		}
	}
	h := New(Deps{DB: database, Runtime: runtime, AgentActivity: store})
	got, err := h.AgentInventory(ctx)
	require.NoError(err)
	require.Len(got.Workspaces, 3)
	for i, id := range []string{"one", "two", "zero"} {
		w := got.Workspaces[i]
		assert.Equal(id, w.WorkspaceID)
		require.Len(w.Associations, 1)
		assert.Equal(id+".example", w.Associations[0].PlatformHost)
		assert.Equal(17, w.Associations[0].Number)
		assert.Empty(w.Unknowns)
	}
	require.Len(got.Workspaces[0].Agents, 1)
	worker := got.Workspaces[0].Agents[0]
	assert.Equal("waiting", worker.State)
	assert.Equal("forge", worker.Origin)
	assert.Equal(&reported, worker.LastActivityAt)
	require.Len(got.Workspaces[1].Agents, 1)
	beforeHook := got.Workspaces[1].Agents[0]
	assert.Equal("unknown", beforeHook.State)
	assert.Nil(beforeHook.LastActivityAt)
	assert.Equal([]string{"no_report"}, beforeHook.Unknowns)
	assert.Empty(got.Workspaces[2].Agents)
	require.NoError(store.Record("claude", "nested", first.Key, cwd, agentactivity.StateDone))
	require.NoError(os.WriteFile(filepath.Join(dir, "bad.json"), nil, 0o600))
	got, err = h.AgentInventory(ctx)
	require.NoError(err)
	assert.Equal([]string{"reports_partial"}, got.Unknowns)
	assert.Equal([]string{"ambiguous_report"}, got.Workspaces[0].Agents[0].Unknowns)
	assert.Equal([]string{"reports_partial"}, got.Workspaces[1].Agents[0].Unknowns)
	assert.FileExists(filepath.Join(dir, "bad.json"))
	assert.Zero(inputs.Load())
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = h.AgentInventory(canceled)
	require.ErrorIs(err, context.Canceled)
}

func TestAgentInventoryPassive(t *testing.T) {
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
		{SessionKey: "adopted", Kind: "acp"},
		{SessionKey: "thread", Kind: "t3code", T3CodeThreadID: "private-thread", T3CodeEnvironmentID: "private-host"},
		{SessionKey: "terminal", Kind: "shell"},
	} {
		session.WorkspaceID, session.Scope, session.TargetKey = ws.ID, "session", session.Kind
		require.NoError(f.database.UpsertWorkspaceRuntimeSession(ctx, &session))
	}
	require.NoError(f.database.RecordExternalAgentSession(ctx, db.ExternalAgentSession{
		Agent: "claude", SessionID: "private-external", CWD: ws.WorktreePath, TranscriptPath: "private-transcript",
	}))
	require.NoError(f.database.AdoptExternalAgentSession(ctx, "claude", "private-external", ws.ID, "adopted"))
	reported := time.Date(2025, 2, 3, 4, 5, 6, 0, time.UTC)
	store := agentactivity.NewStoreWithClock(t.TempDir(), func() time.Time { return reported })
	require.NoError(store.Record("claude", "private-external", "adopted", ws.WorktreePath, agentactivity.StateWaiting))
	require.NoError(store.Record("claude", "nested", "adopted", ws.WorktreePath, agentactivity.StateIdle))
	require.NoError(store.Record("t3code", "private-thread", "thread", ws.WorktreePath, agentactivity.StateApproval))
	before := f.storedChats()
	for range 2 {
		h := New(Deps{DB: f.database, Runtime: f.runtime, Workspaces: f.handler.workspaces, AgentActivity: store})
		got, err := h.AgentInventory(ctx)
		require.NoError(err)
		require.Len(got.Workspaces, 1)
		agents := got.Workspaces[0].Agents
		require.Len(agents, 3)
		for _, a := range agents {
			assert.Equal("unknown", a.Status)
			switch a.RuntimeSessionKey {
			case "adopted":
				assert.Equal("external", a.Origin)
				assert.Equal("waiting", a.State)
			case "thread":
				assert.Equal("t3code", a.Origin)
				assert.Equal("approval", a.State)
				assert.Equal(&reported, a.LastActivityAt)
			case chatKey:
				assert.Equal("unknown", a.State)
				assert.Contains(a.Unknowns, "stored_only")
			default:
				assert.Fail("unexpected runtime", a.RuntimeSessionKey)
			}
		}
		data, err := json.Marshal(got)
		require.NoError(err)
		assert.NotContains(string(data), "private-")
		assert.NotContains(string(data), ws.WorktreePath)
	}
	assert.Empty(f.runtime.ListSessions(ws.ID))
	assert.Equal(before, f.storedChats())
	require.NoError(f.database.MarkExternalAgentSessionEnded(ctx, "claude", "private-external", reported))
	f.handler.agentActivity = store
	ended, err := f.handler.AgentInventory(ctx)
	require.NoError(err)
	require.Equal("adopted", ended.Workspaces[0].Agents[0].RuntimeSessionKey)
	assert.Equal("external", ended.Workspaces[0].Agents[0].Origin)
	require.NoError(f.database.MarkExternalAgentSessionHandedOff(ctx, "claude", "private-external", reported))
	handedOff, err := f.handler.AgentInventory(ctx)
	require.NoError(err)
	assert.NotEqual("external", handedOff.Workspaces[0].Agents[0].Origin)
	assert.Equal("unknown", handedOff.Workspaces[0].Agents[0].State)
	assert.Zero(binds.Load())
	assert.Zero(launches())
	pages, commands := owner.received()
	assert.Empty(pages)
	assert.Empty(commands)
}

func TestAgentInventoryAvailability(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	f := newChatFixture(t, localruntime.Options{})
	_, err := f.database.WriteDB().ExecContext(ctx, "DROP TABLE forge_external_agent_sessions")
	require.NoError(err)
	got, err := f.handler.AgentInventory(ctx)
	require.NoError(err)
	assert.Equal([]string{"adoptions_unavailable", "reports_unavailable"}, got.Unknowns)
	require.Len(got.Workspaces, 1)
	assert.Contains(got.Workspaces[0].Unknowns, "reports_unavailable")
	require.Len(got.Workspaces[0].Agents, 1)
	assert.Equal("unknown", got.Workspaces[0].Agents[0].Origin)
	_, err = f.database.WriteDB().ExecContext(ctx, "DROP TABLE forge_workspace_runtime_sessions")
	require.NoError(err)
	got, err = f.handler.AgentInventory(ctx)
	require.NoError(err)
	require.Len(got.Workspaces, 1)
	assert.Contains(got.Workspaces[0].Unknowns, "stored_unavailable")
	assert.Empty(got.Workspaces[0].Agents)
}

func TestAgentInventoryVisibility(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	related := 42
	ws := db.WorkspaceSummary{
		Workspace: db.Workspace{ItemType: db.WorkspaceItemTypeIssue, ItemNumber: 17, AssociatedPRNumber: &related},
		RepoKey:   platform.RepositoryIDKey(101), SourceItemVisible: true, AssociatedPRVisible: true,
	}
	refs := inventoryAssociations(ws, false)
	require.Len(t, refs, 2)
	assert.Equal("issue", refs[0].Type)
	assert.Equal(17, refs[0].Number)
	assert.Equal("pr", refs[1].Type)
	assert.Equal(42, refs[1].Number)
	assert.Empty(inventoryAssociations(ws, true))
	ws.SourceItemVisible = false
	ws.AssociatedPRVisible = false
	assert.Empty(inventoryAssociations(ws, false))
	ws.ItemType = db.WorkspaceItemTypeKataTask
	ws.KataMetadata = &db.WorkspaceKataMetadata{DaemonID: "daemon", ProjectUID: "project", IssueUID: "task", Title: "private-title"}
	refs = inventoryAssociations(ws, false)
	require.Len(t, refs, 1)
	assert.Equal("kata", refs[0].Type)
	assert.Equal("task", refs[0].IssueUID)
}

func TestAgentInventoryStarting(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	info := localruntime.SessionInfo{Kind: localruntime.LaunchTargetAgent, Key: "new", TargetKey: "/private/command", Status: localruntime.SessionStatusStarting}
	agent := observeAgent(t.TempDir(), info, "forge", db.RuntimeConversation{}, nil, "")
	assert.Equal("starting", agent.Status)
	assert.Equal("unknown", agent.State)
	assert.Equal([]string{"no_report"}, agent.Unknowns)
	assert.Empty(agent.TargetKey)
	assert.Nil(agent.LastActivityAt)
}

func TestAgentInventoryDurableReports(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	ctx := t.Context()
	f, launches := launchingChat(t)
	owner := newChatOwner("generation")
	var binds atomic.Int32
	owner.bind = func() { binds.Add(1) }
	f.serve(owner)
	ws, err := f.database.GetWorkspace(ctx, "workspace")
	require.NoError(err)
	require.NotNil(ws)
	for _, session := range []db.WorkspaceRuntimeSession{
		{SessionKey: "parent", Kind: "agent"},
		{SessionKey: "t3", Kind: "t3code", T3CodeThreadID: "thread-id", T3CodeEnvironmentID: "environment"},
	} {
		session.WorkspaceID, session.Scope, session.TargetKey = ws.ID, "session", session.Kind
		require.NoError(f.database.UpsertWorkspaceRuntimeSession(ctx, &session))
	}
	updated, err := f.database.RecordWorkspaceRuntimeConversation(ctx, "parent", "codex", "parent-id")
	require.NoError(err)
	require.True(updated)
	when := time.Date(2025, 2, 3, 4, 5, 6, 0, time.UTC)
	store := agentactivity.NewStoreWithClock(t.TempDir(), func() time.Time { return when })
	f.handler.agentActivity = store
	require.NoError(store.Record("codex", "parent-id", "parent", ws.WorktreePath, agentactivity.StateWaiting))
	require.NoError(store.Record("codex", "native", "t3", ws.WorktreePath, agentactivity.StateWorking))
	when = when.Add(time.Minute)
	require.NoError(store.Record("claude", "nested", "parent", ws.WorktreePath, agentactivity.StateDone))
	require.NoError(store.Record("t3code", "thread-id", "t3", ws.WorktreePath, agentactivity.StateApproval))
	require.NoError(store.Record("acp", "owner-id", chatKey, ws.WorktreePath, agentactivity.StateApproval))
	inventory, err := f.handler.AgentInventory(ctx)
	require.NoError(err)
	require.Len(inventory.Workspaces, 1)
	agents := inventory.Workspaces[0].Agents
	require.Len(agents, 3)
	for _, a := range agents {
		assert.Equal("unknown", a.Status)
		assert.Contains(a.Unknowns, "stored_only")
		if a.RuntimeSessionKey != "t3" {
			assert.Equal("forge", a.Origin)
		}
		switch a.RuntimeSessionKey {
		case "parent":
			assert.Equal("waiting", a.State)
			assert.Equal("codex", a.Agent)
		case "t3", chatKey:
			assert.Equal("approval", a.State, a.RuntimeSessionKey)
			assert.Equal(&when, a.LastActivityAt)
		}
	}
	require.NoError(store.Remove("codex", "parent-id", "parent"))
	inventory, err = f.handler.AgentInventory(ctx)
	require.NoError(err)
	for _, a := range inventory.Workspaces[0].Agents {
		if a.RuntimeSessionKey == "parent" {
			assert.Equal("unknown", a.State)
			assert.Nil(a.LastActivityAt)
		}
	}
	assert.Zero(binds.Load())
	assert.Zero(launches())
}

func TestAgentInventoryParked(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t, localruntime.Options{})
	f.save(false)
	owner := newChatOwner("generation")
	owner.parked = true
	f.serve(owner)
	status, body := f.do(http.MethodGet, chatKey+"/chat", "")
	require.Equal(t, http.StatusOK, status, string(body))
	owner.exit()
	require.Eventually(t, f.recoveryPending, 5*time.Second, 10*time.Millisecond)
	got, err := f.handler.AgentInventory(t.Context())
	require.NoError(t, err)
	require.Len(t, got.Workspaces, 1)
	require.Len(t, got.Workspaces[0].Agents, 1)
	assert.Equal(t, "parked", got.Workspaces[0].Agents[0].Status)
	assert.Empty(t, f.runtime.ListSessions("workspace"))
}
