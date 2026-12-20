package workspaceapi

import (
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

func TestExternalRegistrationBlocksAdoptionAndResume(t *testing.T) {
	f := newExternalSessionFixture(t)
	ctx := t.Context()
	dir := f.worktree
	dirty := filepath.Join(dir, "login.txt")
	require.NoError(t, os.WriteFile(dirty, []byte("unfinished\n"), 0o600))
	snapshot := func() []string {
		content, err := os.ReadFile(dirty)
		require.NoError(t, err)
		return []string{string(content), string(gitfixture.Run(t, dir, "rev-parse", "HEAD")), string(gitfixture.Run(t, dir, "show-ref")), string(gitfixture.Run(t, dir, "ls-files", "--stage"))}
	}
	before := snapshot()
	f.hook(t, "claude", "native", "UserPromptSubmit", herdrHeaders(filepath.Join(t.TempDir(), "missing.sock")))
	candidate, err := f.database.GetExternalAgentSession(ctx, "claude", "native")
	require.NoError(t, err)
	require.NotNil(t, candidate)
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	_, err = f.database.RegisterExternalAgent(ctx, "claude", "native", repo.Identity())
	require.NoError(t, err)
	f.openPull(t, "feature/login", f.head)
	require.NoError(t, f.handler.adoptExternalSession(ctx, candidate, nil))
	res := f.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", map[string]any{"session_id": "native", "cwd": dir, "hook_event_name": "SessionEnd"}, false)
	require.Equal(t, http.StatusOK, res.Code)
	ended, err := f.database.GetExternalAgentSession(ctx, "claude", "native")
	require.NoError(t, err)
	require.NotNil(t, ended)
	require.NotNil(t, ended.EndedAt)
	f.pass(t)
	workspaces, err := f.database.ListWorkspaces(ctx)
	require.NoError(t, err)
	require.Empty(t, workspaces)
	rows, err := f.database.ListAllWorkspaceRuntimeSessions(ctx)
	require.NoError(t, err)
	require.Empty(t, rows)
	require.Equal(t, before, snapshot())
	require.NoError(t, f.database.DeleteEndedUnadoptedExternalAgentSessions(ctx, time.Now().Add(time.Hour)))
	f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{{Key: "claude-chat", Kind: localruntime.LaunchTargetACP, Available: true, Command: []string{"never-launched"}}})
	readyPath := t.TempDir()
	require.NoError(t, f.database.InsertWorkspace(ctx, &db.Workspace{ID: "ready", RepoID: f.repoID, Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey("feature"), WorktreePath: readyPath, Status: "ready", CreatedAt: time.Now().UTC()}))
	_, err = f.handler.launchWorkspaceRuntimeService(ctx, "ready", "claude-chat", "", "", nil, "native")
	require.ErrorContains(t, err, "outside Forge")
	// A known external owner still blocks before preparing the checkout.
	require.NoError(t, f.database.RecordExternalAgentSession(ctx, db.ExternalAgentSession{
		Agent: "claude", SessionID: "native", HookRepoID: f.repoID,
		CWD: readyPath, T3CodeThreadID: "thread",
	}))
	_, err = f.handler.launchWorkspaceRuntimeService(ctx, "ready", "claude-chat", "", "", nil, "native")
	require.ErrorContains(t, err, "T3 Code")
	rows, err = f.database.ListAllWorkspaceRuntimeSessions(ctx)
	require.NoError(t, err)
	require.Empty(t, rows)
	// Failed registry reads cannot turn a stale candidate into an adoption.
	require.NoError(t, f.database.ReadDB().Close())
	require.Error(t, f.handler.adoptExternalSession(ctx, candidate, nil))
	res = f.directRequest(t, http.MethodGet, registrationURL, nil, false)
	require.Equal(t, http.StatusInternalServerError, res.Code)
	require.NotContains(t, res.Body.String(), "native")
}

func TestExternalRegistrationScopesPickerToProviderAndAgent(t *testing.T) {
	f := newExternalSessionFixture(t)
	ctx := t.Context()
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{
		{Key: "claude-chat", Kind: localruntime.LaunchTargetACP, Available: true, Command: []string{"example"}},
		{Key: "codex-chat", Kind: localruntime.LaunchTargetACP, Available: true, Command: []string{"example"}},
	})
	r, err := f.database.RegisterExternalAgent(ctx, "claude", "native", repo.Identity())
	require.NoError(t, err)
	ws := &db.WorkspaceSummary{ID: "ready", Platform: "github", PlatformHost: "github.com", WorktreePath: f.worktree, RepoKey: repo.Key}
	held := func(target string) bool {
		chats, err := f.handler.heldWorkspaceChats(ctx, ws, target)
		require.NoError(t, err)
		_, ok := chats.External["native"]
		return ok
	}
	require.True(t, held("claude-chat"))
	require.False(t, held("codex-chat"))
	ws.PlatformHost = "second.example"
	require.True(t, held("claude-chat"), "the checkout still identifies the registered repository")
	ws.WorktreePath = t.TempDir()
	require.False(t, held("claude-chat"))
	ws.WorktreePath = f.worktree
	ws.PlatformHost = "github.com"
	require.NoError(t, f.database.RecordExternalAgentSession(ctx, db.ExternalAgentSession{Agent: "claude", SessionID: "native", CWD: f.worktree, HookRepoID: f.repoID}))
	require.False(t, held("codex-chat"))
	require.NoError(t, f.database.MarkExternalAgentSessionEnded(ctx, "claude", "native", time.Now()))
	require.True(t, held("claude-chat"))
	require.NoError(t, f.database.DeleteExternalAgentRegistration(ctx, r.ID))
	require.False(t, held("claude-chat"))

	// A thread link learned later also respects the agent family. Removing
	// the registration restores T3 Code's independent hold after exit.
	r, err = f.database.RegisterExternalAgent(ctx, "claude", "native", repo.Identity())
	require.NoError(t, err)
	require.NoError(t, f.database.RecordExternalAgentSession(ctx, db.ExternalAgentSession{Agent: "claude", SessionID: "native", CWD: f.worktree, HookRepoID: f.repoID, T3CodeThreadID: "linked"}))
	require.True(t, held("claude-chat"))
	require.False(t, held("codex-chat"))
	require.NoError(t, f.database.MarkExternalAgentSessionEnded(ctx, "claude", "native", time.Now()))
	require.NoError(t, f.database.DeleteExternalAgentRegistration(ctx, r.ID))
	require.True(t, held("claude-chat"))
}

func TestExternalRegistrationBlocksInheritedRuntimeAndRecovery(t *testing.T) {
	f := newExternalSessionFixture(t)
	ctx := t.Context()
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	r, err := f.database.RegisterExternalAgent(ctx, "claude", "native", repo.Identity())
	require.NoError(t, err)
	require.NoError(t, f.database.InsertWorkspace(ctx, &db.Workspace{ID: "existing", RepoID: f.repoID, Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: "feature", Status: "ready", WorktreePath: f.worktree}))
	stored := db.WorkspaceRuntimeSession{WorkspaceID: "existing", SessionKey: "terminal", TargetKey: "claude", Label: "Claude", Kind: "agent", Scope: "session", DisplayRegion: "terminal", CreatedAt: time.Now().UTC()}
	require.NoError(t, f.database.UpsertWorkspaceRuntimeSession(ctx, &stored))
	hook := map[string]any{"session_id": "native", "cwd": f.worktree, "hook_event_name": "UserPromptSubmit"}
	headers := map[string]string{"X-Kenn-Forge-Runtime-Session-Key": "terminal"}
	res := f.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", hook, false, headers)
	require.Equal(t, http.StatusOK, res.Code)
	require.Empty(t, f.handler.agentActivity.LiveReportsForWorkspace(f.worktree, []string{"terminal"}))
	_, err = reposeed.Seed(ctx, f.database, db.GitHubRepoIdentity("github.com", "acme", "other"))
	require.NoError(t, err)
	gitfixture.Run(t, f.worktree, "remote", "set-url", "origin", "git@github.com:acme/other.git")
	res = f.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", hook, false, headers)
	require.Equal(t, http.StatusOK, res.Code)
	require.Empty(t, f.handler.agentActivity.LiveReportsForWorkspace(f.worktree, []string{"terminal"}))
	report := agentactivity.HookEvent{SessionID: "native", CWD: f.worktree, HookEventName: "UserPromptSubmit"}
	require.NoError(t, f.handler.agentActivity.HandleEvent(ctx, "claude", &report, "terminal"))
	f.handler.importEarlyConversation(ctx, "existing", "terminal")
	recovered := f.handler.importReportedConversation(ctx, stored, f.worktree)
	require.Empty(t, recovered.ConversationID)
	saved, ok, err := f.database.RuntimeSessionConversation(ctx, "terminal")
	require.NoError(t, err)
	require.True(t, ok)
	require.Empty(t, saved.ID)
	require.NoError(t, f.database.DeleteExternalAgentRegistration(ctx, r.ID))
	recovered = f.handler.importReportedConversation(ctx, stored, f.worktree)
	require.Equal(t, "native", recovered.ConversationID)
}

func TestExternalRegistrationDoesNotMixReusedSessions(t *testing.T) {
	f := newExternalSessionFixture(t)
	ctx := t.Context()
	repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
	require.NoError(t, err)
	_, err = f.database.RegisterExternalAgent(ctx, "claude", "native", repo.Identity())
	require.NoError(t, err)
	other := db.RepoIdentity{Platform: "github", PlatformHost: "second.example", Owner: "acme", Name: "widget", Key: repo.Key}
	otherID, err := reposeed.Seed(ctx, f.database, other)
	require.NoError(t, err)
	require.NoError(t, f.database.RecordExternalAgentSession(ctx, db.ExternalAgentSession{
		Agent: "claude", SessionID: "native", CWD: f.worktree, HookRepoID: f.repoID, Prompted: true, TranscriptPath: f.transcript, ProcessID: 999, ProcessStart: "1", HerdrPaneID: "p1",
	}))
	require.NoError(t, f.database.RecordExternalAgentSession(ctx, db.ExternalAgentSession{
		Agent: "claude", SessionID: "native", CWD: f.worktree, HookRepoID: otherID,
	}))
	session, err := f.database.GetExternalAgentSession(ctx, "claude", "native")
	require.NoError(t, err)
	require.NotNil(t, session)
	require.False(t, session.Prompted)
	require.Empty(t, session.TranscriptPath)
	require.Zero(t, session.ProcessID)
	require.Empty(t, session.ProcessStart)
	// Another conversation in the same pane never inherits a registration.
	require.NoError(t, f.database.RecordExternalAgentSession(ctx, db.ExternalAgentSession{Agent: "claude", SessionID: "native", CWD: f.worktree, HookRepoID: f.repoID, HerdrPaneID: "p1", Prompted: true}))
	f.hook(t, "claude", "another", "UserPromptSubmit", map[string]string{"X-Kenn-Forge-Herdr-Pane": "p1"})
	f.openPull(t, "feature/login", f.head)
	f.pass(t)
	_, rows := f.adopted(t)
	require.Len(t, rows, 1)
	mirrored, err := f.database.GetExternalAgentSessionByRuntimeKey(ctx, rows[0].SessionKey)
	require.NoError(t, err)
	require.NotNil(t, mirrored)
	require.Equal(t, "another", mirrored.SessionID)
}

func registrationProject(t *testing.T, database *db.DB, link sql.NullInt64, root, worktree string) *db.WorkspaceSummary {
	t.Helper()
	ctx := t.Context()
	project, err := database.CreateProject(ctx, db.CreateProjectInput{
		DisplayName: "Local", LocalPath: root, RepoID: link,
	})
	require.NoError(t, err)
	require.NoError(t, database.InsertWorkspace(ctx, &db.Workspace{
		ID: "local", ProjectID: project.ID, RepoName: project.DisplayName, WorktreePath: worktree,
		ItemType: db.WorkspaceItemTypeAdHoc, ItemKey: db.AdHocWorkspaceItemKey("feature"), Status: "ready",
	}))
	summary, err := database.GetWorkspaceSummary(ctx, "local")
	require.NoError(t, err)
	require.Zero(t, summary.RepoID)
	return summary
}

func TestExternalRegistrationLocalProject(t *testing.T) {
	for name, linked := range map[string]bool{"linked": true, "checkout only": false} {
		t.Run(name, func(t *testing.T) {
			f := newExternalSessionFixture(t)
			ctx := t.Context()
			repo, err := f.database.GetActiveRepoByID(ctx, f.repoID)
			require.NoError(t, err)
			summary := registrationProject(t, f.database, sql.NullInt64{Int64: f.repoID, Valid: linked}, f.worktree, f.worktree)
			f.handler.runtime.UpdateTargets([]localruntime.LaunchTarget{
				{Key: "claude-chat", Kind: localruntime.LaunchTargetACP, Available: true, Command: []string{"never-launched"}},
			})
			post := func(session string) int {
				return f.directRequest(t, http.MethodPost, registrationURL, map[string]any{
					"agent": "claude", "session_id": session, "repo": repo.Identity(),
				}, false).Code
			}
			require.NoError(t, f.database.UpsertWorkspaceRuntimeSession(ctx, &db.WorkspaceRuntimeSession{
				WorkspaceID: "local", SessionKey: "terminal", TargetKey: "claude", Label: "Claude", Kind: "agent",
				Scope: "session", DisplayRegion: "terminal", CreatedAt: time.Now().UTC(),
			}))
			_, err = f.database.RecordWorkspaceRuntimeConversation(ctx, "terminal", "claude", "owned")
			require.NoError(t, err)
			require.Equal(t, http.StatusConflict, post("owned"))
			require.Equal(t, http.StatusOK, post("outside"))
			res := f.directRequest(t, http.MethodPost, "/api/v1/agent-hooks/claude", map[string]any{
				"session_id": "outside", "cwd": f.worktree, "hook_event_name": "SessionEnd",
			}, false)
			require.Equal(t, http.StatusOK, res.Code)
			checkHeld := func() {
				t.Helper()
				chats, err := f.handler.heldWorkspaceChats(ctx, summary, "claude-chat")
				require.NoError(t, err)
				require.Contains(t, chats.External, "outside")
				_, err = f.handler.launchWorkspaceRuntimeService(ctx, "local", "claude-chat", "", "", nil, "outside")
				require.ErrorContains(t, err, "outside Forge")
			}
			checkHeld()
			if linked {
				// A changed Git origin must not erase the project's persisted link.
				gitfixture.Run(t, f.worktree, "remote", "remove", "origin")
				checkHeld()
			}
		})
	}
}
