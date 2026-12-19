package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/kwt/rex"

	"github.com/stretchr/testify/require"
)

func TestTerminalBackendChoiceAppliesOnlyToNewWorkspaces(t *testing.T) {
	m := newTestManager(t, openTestDB(t), t.TempDir())
	require.Equal(t, TerminalBackendTmux, m.PreferredTerminalBackend())
	seedRepo(t, m.db, "github.com", "acme", "widget")
	existing, err := m.CreateAdHoc(t.Context(), "github", "github.com", "acme", "widget", CreateAdHocOptions{})
	require.NoError(t, err)
	m.SetTerminalConfig(TerminalBackendPtyOwner, "")
	owned, err := m.CreateAdHoc(t.Context(), "github", "github.com", "acme", "widget", CreateAdHocOptions{})
	require.NoError(t, err)
	m.SetTerminalConfig(TerminalBackendRex, "/run/rex.sock")
	ws, err := m.CreateAdHoc(t.Context(), "github", "github.com", "acme", "widget", CreateAdHocOptions{})
	require.NoError(t, err)
	stored, err := m.db.GetWorkspace(t.Context(), ws.ID)
	require.NoError(t, err)
	require.Equal(t, TerminalBackendRex, stored.TerminalBackend)
	prior, err := m.db.GetWorkspace(t.Context(), existing.ID)
	require.NoError(t, err)
	require.Equal(t, TerminalBackendTmux, prior.TerminalBackend)
	backend, err := m.WorkspaceTerminal(t.Context(), owned.ID)
	require.NoError(t, err)
	require.IsType(t, localruntime.PtyOwnerBackend{}, backend)
	backend, err = m.WorkspaceTerminal(t.Context(), prior.ID)
	require.NoError(t, err)
	require.Nil(t, backend)
}

func TestRexShellOutageRetainsOwnedBlock(t *testing.T) {
	ctx := t.Context()
	d := openTestDB(t)
	m := newTestManager(t, d, t.TempDir())
	ws := &Workspace{
		ID: "shell-a", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
		ItemType: "pull_request", ItemNumber: 1, GitHeadRef: "feature", WorktreePath: t.TempDir(), TmuxSession: "base-a", TerminalBackend: TerminalBackendRex, Status: "ready", ExternalWorktree: true,
	}
	require.NoError(t, d.InsertWorkspace(ctx, ws))
	target, err := d.ReserveRexShell(ctx, ws.ID, RexEndpoint(filepath.Join(t.TempDir(), "offline.sock")), RexSessionLabel(ws))
	require.NoError(t, err)
	target.SessionID, target.BlockID = "session:a", "block:a"
	require.NoError(t, d.SaveRexShell(ctx, ws.ID, *target))
	// A new tab or agent asks for the workspace's session. The caller must
	// learn that Rex is the cause, to answer with the Rex problem code.
	_, err = m.WorkspaceTerminal(ctx, ws.ID)
	var unavailable *localruntime.RexUnavailableError
	require.ErrorAs(t, err, &unavailable)
	require.Equal(t, localruntime.RexStateUnreachable, unavailable.Status.State)
	_, err = m.Delete(ctx, ws.ID, false, nil)
	require.Error(t, err)
	stored, err := d.WorkspaceRexShell(ctx, ws.ID)
	require.NoError(t, err)
	require.Equal(t, target, stored)
	_, err = m.Delete(ctx, ws.ID, true, nil)
	require.NoError(t, err)
	deleted, err := d.GetWorkspace(ctx, ws.ID)
	require.NoError(t, err)
	require.Nil(t, deleted)
}

// Reproduce a lost create reply using two real Rex connections. The second
// manager only knows the request key and socket. The server has no cached retry result.
func TestLiveRexRecoversUnrecordedCreate(t *testing.T) {
	socket := os.Getenv("KENN_FORGE_LIVE_REX_SOCKET")
	if socket == "" {
		t.Skip("requires a disposable Rex server")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	d := openTestDB(t)
	seedRepo(t, d, "github.com", "acme", "widget")
	// This test initializes a Git repository under the root.
	root := gitfixture.ScratchDir(t)
	m := newTestManager(t, d, root)
	m.SetTerminalConfig(TerminalBackendRex, socket)
	ws, err := m.CreateAdHoc(ctx, "github", "github.com", "acme", "widget", CreateAdHocOptions{})
	require.NoError(t, err)
	// This directory exists in both the test process and the disposable server.
	ws.WorktreePath = "/tmp"
	reservation, err := d.ReserveRexShell(ctx, ws.ID, RexEndpoint(socket), RexSessionLabel(ws))
	require.NoError(t, err)
	created, err := rex.NewWindow(ctx, RexEndpoint(socket), rex.NewWindowOptions{Cwd: ws.WorktreePath, Label: reservation.SessionLabel, BlockLabel: rexBlockLabel(reservation)})
	require.NoError(t, err)
	restarted := newTestManager(t, d, root)
	got, err := restarted.RexShell(ctx, ws)
	require.NoError(t, err)
	require.Equal(t, created.SessionID, got.SessionID)
	require.Equal(t, created.BlockID, got.BlockID)

	c, err := rex.Dial(ctx, RexEndpoint(socket))
	require.NoError(t, err)
	defer c.Close()
	destroy := func(id string) {
		params := map[string]string{"session_id": id}
		require.NoError(t, c.Call(ctx, "session.attach", params, nil))
		require.NoError(t, c.Call(ctx, "session.destroy", params, nil))
	}
	destroy(got.SessionID)
	replacement, err := restarted.RexShell(ctx, ws)
	require.NoError(t, err)
	require.NotEqual(t, got.SessionID, replacement.SessionID)
	require.NotEqual(t, got.BlockID, replacement.BlockID)
	destroy(replacement.SessionID)

	// A missing receipt without a matching live shell cannot justify creating
	// or destroying a session with the same user-editable workspace name.
	ws, err = m.CreateAdHoc(ctx, "github", "github.com", "acme", "widget", CreateAdHocOptions{})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(ws.WorktreePath, 0o700))
	runWorkspaceTestGit(t, ws.WorktreePath, "init", "-q")
	_, err = d.ReserveRexShell(ctx, ws.ID, RexEndpoint(socket), RexSessionLabel(ws))
	require.NoError(t, err)
	unrelated, err := rex.NewWindow(ctx, RexEndpoint(socket), rex.NewWindowOptions{Label: RexSessionLabel(ws)})
	require.NoError(t, err)
	_, err = restarted.RexShell(ctx, ws)
	require.ErrorContains(t, err, "cannot identify")
	_, err = restarted.Delete(ctx, ws.ID, false, nil)
	require.ErrorContains(t, err, "cannot identify")
	_, err = restarted.Delete(ctx, ws.ID, true, nil)
	require.NoError(t, err)
	destroy(unrelated.SessionID)
}

// A real shell can start before Forge records its identity. Fail that write
// once so setup and retry exercise the same unconfirmed-create state as a
// dropped reply, with a live process still using the checkout.
func TestLiveRexSetupKeepsCheckoutUntilReceiptRecovered(t *testing.T) {
	socket := os.Getenv("KENN_FORGE_LIVE_REX_SOCKET")
	if socket == "" {
		t.Skip("requires a disposable Rex server sharing the test filesystem")
	}
	require := require.New(t)
	ctx := t.Context()
	m, ws := newRexSetupWorkspace(t, socket)
	d := m.db
	_, err := d.WriteDB().ExecContext(ctx, `CREATE TRIGGER reject_rex_receipt BEFORE UPDATE OF block_id
        ON forge_workspace_rex_shells WHEN NEW.block_id != '' BEGIN SELECT RAISE(ABORT, 'receipt unavailable'); END`)
	require.NoError(err)
	require.ErrorContains(m.SetupWithOptions(ctx, ws, SetupOptions{}), "receipt unavailable")
	saved, err := d.WorkspaceRexShell(ctx, ws.ID)
	require.NoError(err)
	require.NotNil(saved)
	require.NotEmpty(saved.RequestKey)
	require.Empty(saved.BlockID)
	original, err := os.Stat(ws.WorktreePath)
	require.NoError(err, "the running shell still owns this checkout")
	c, err := rex.Dial(ctx, RexEndpoint(socket))
	require.NoError(err)
	defer c.Close()
	beforeRetry, err := c.Terminals(ctx)
	require.NoError(err)
	_, err = d.WriteDB().ExecContext(ctx, "DROP TRIGGER reject_rex_receipt")
	require.NoError(err)
	retry, started, err := m.RequestRetry(ctx, ws.ID)
	require.NoError(err)
	require.True(started)
	require.NoError(m.SetupWithOptions(ctx, retry, SetupOptions{}))
	current, err := os.Stat(ws.WorktreePath)
	require.NoError(err)
	require.True(os.SameFile(original, current), "retry replaced the shell's working directory")
	recovered, err := d.WorkspaceRexShell(ctx, ws.ID)
	require.NoError(err)
	require.NotNil(recovered)
	require.Equal(saved.RequestKey, recovered.RequestKey)
	require.True(slices.ContainsFunc(beforeRetry, func(terminal rex.Terminal) bool {
		return terminal.Label == rexBlockLabel(saved) && terminal.SessionLabel == saved.SessionLabel &&
			terminal.SessionID == recovered.SessionID && terminal.BlockID == recovered.BlockID
	}), "retry must attach to the shell that was already running")
	// Exercise the recovered shell's actual cwd, including its inode identity.
	// An unlinked checkout can still be reported as the shell's old $PWD.
	require.NoError(c.Call(ctx, "session.attach", map[string]string{"session_id": recovered.SessionID}, nil))
	require.NoError(c.BlockCall(ctx, recovered.SessionID, recovered.BlockID, "write", map[string]string{"data": "printf recovered > .rex-cwd-check\r"}, nil))
	marker := filepath.Join(ws.WorktreePath, ".rex-cwd-check")
	require.Eventually(func() bool { data, err := os.ReadFile(marker); return err == nil && string(data) == "recovered" }, 5*time.Second, 10*time.Millisecond)
	require.NoError(os.Remove(marker))
	_, err = m.Delete(ctx, ws.ID, false, nil)
	require.NoError(err)
}

func newRexSetupWorkspace(t *testing.T, socket string) (*Manager, *Workspace) {
	t.Helper()
	require := require.New(t)
	d := openTestDB(t)
	repo, _, host := setupHTTPWorktreeBaseForWorkspaceGitTest(t, "feature/thing")
	repoID := seedRepo(t, d, host, "acme", "widget")
	seedMR(t, d, repoID, 42, "feature/thing")
	m := newTestManager(t, d, t.TempDir())
	m.SetWorktreeBasePathResolver(staticBaseResolver(repo))
	m.SetTerminalConfig(TerminalBackendRex, socket)
	ws, err := m.Create(t.Context(), "github", host, "acme", "widget", 42)
	require.NoError(err)
	return m, ws
}

func TestRexSetupRollsBackWhenCreateWasNotSent(t *testing.T) {
	ctx := t.Context()
	require := require.New(t)
	m, ws := newRexSetupWorkspace(t, filepath.Join(t.TempDir(), "offline.sock"))
	err := m.SetupWithOptions(ctx, ws, SetupOptions{})
	var unavailable *localruntime.RexUnavailableError
	require.ErrorAs(err, &unavailable)
	require.Equal(localruntime.RexStateUnreachable, unavailable.Status.State)
	// The workspace's recorded failure names Rex, not tmux.
	failed, getErr := m.db.GetWorkspace(ctx, ws.ID)
	require.NoError(getErr)
	require.NotNil(failed.ErrorMessage)
	require.Contains(*failed.ErrorMessage, "start Rex shell: cannot reach the Rex server")
	require.NoDirExists(ws.WorktreePath)
	dirty, err := m.Delete(ctx, ws.ID, false, nil)
	require.NoError(err)
	require.Empty(dirty)
	deleted, err := m.db.GetWorkspace(ctx, ws.ID)
	require.NoError(err)
	require.Nil(deleted)
}

func TestLiveRexDeleteRetriesAfterLockedCheckout(t *testing.T) {
	socket := os.Getenv("KENN_FORGE_LIVE_REX_SOCKET")
	if socket == "" {
		t.Skip("requires a disposable Rex server sharing the test filesystem")
	}
	ctx := t.Context()
	require := require.New(t)
	m, ws := newRexSetupWorkspace(t, socket)
	require.NoError(m.SetupWithOptions(ctx, ws, SetupOptions{}))
	original, err := m.db.WorkspaceRexShell(ctx, ws.ID)
	require.NoError(err)
	require.NotNil(original)
	// Keep the real shell running as a lost create response leaves it: still
	// under its request label, with only the pre-create reservation on disk.
	c, err := rex.Dial(ctx, RexEndpoint(socket))
	require.NoError(err)
	defer c.Close()
	// People and agents find the workspace in Rex by readable names.
	named, err := c.Terminal(ctx, original.BlockID)
	require.NoError(err)
	require.Equal("forge · acme/widget #42", named.SessionLabel)
	require.Equal("Workspace", named.WindowLabel)
	require.Equal("Workspace", named.Label)
	require.NoError(c.Call(ctx, "session.attach", map[string]string{"session_id": original.SessionID}, nil))
	require.NoError(c.Call(ctx, "session.set_block_label", map[string]string{
		"session_id": original.SessionID, "block_id": original.BlockID, "label": rexBlockLabel(original),
	}, nil))
	_, err = m.db.WriteDB().ExecContext(ctx, `UPDATE forge_workspace_rex_shells
		SET session_id = '', block_id = '' WHERE workspace_id = ?`, ws.ID)
	require.NoError(err)
	runWorkspaceTestGit(t, ws.WorktreePath, "worktree", "lock", ws.WorktreePath)
	_, err = m.Delete(ctx, ws.ID, false, nil)
	require.ErrorContains(err, "git has locked the worktree")

	err = c.Call(ctx, "session.attach", map[string]string{"session_id": original.SessionID}, nil)
	require.True(rex.IsCode(err, "session_not_found"), "%v", err)
	recovered, err := m.db.WorkspaceRexShell(ctx, ws.ID)
	require.NoError(err)
	require.Equal(original, recovered)

	runWorkspaceTestGit(t, ws.WorktreePath, "worktree", "unlock", ws.WorktreePath)
	dirty, err := m.Delete(ctx, ws.ID, false, nil)
	require.NoError(err)
	require.Empty(dirty)
	require.NoDirExists(ws.WorktreePath)
	deleted, err := m.db.GetWorkspace(ctx, ws.ID)
	require.NoError(err)
	require.Nil(deleted)
}

func TestRexDeleteKeepsWorkspaceWhenDirtyCheckIsInconclusive(t *testing.T) {
	for _, tc := range []struct {
		name         string
		recreatePath bool
	}{
		{name: "pending create with missing checkout"},
		{name: "refused create with files at checkout path", recreatePath: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			require := require.New(t)
			socket := filepath.Join(t.TempDir(), "offline.sock")
			m, ws := newRexSetupWorkspace(t, socket)
			if tc.recreatePath {
				var unavailable *localruntime.RexUnavailableError
				require.ErrorAs(m.SetupWithOptions(ctx, ws, SetupOptions{}), &unavailable)
				require.NoError(os.MkdirAll(ws.WorktreePath, 0o700))
				require.NoError(os.WriteFile(filepath.Join(ws.WorktreePath, "local.txt"), []byte("local work"), 0o600))
			} else {
				_, err := m.db.ReserveRexShell(ctx, ws.ID, RexEndpoint(socket), RexSessionLabel(ws))
				require.NoError(err)
			}
			dirty, err := m.Delete(ctx, ws.ID, false, nil)
			require.NoError(err)
			require.NotEmpty(dirty)
			stored, err := m.db.GetWorkspace(ctx, ws.ID)
			require.NoError(err)
			require.NotNil(stored)
			if tc.recreatePath {
				require.FileExists(filepath.Join(ws.WorktreePath, "local.txt"))
			}
		})
	}
}

func TestRexSessionLabelNamesTheWorkspace(t *testing.T) {
	tests := []struct {
		name string
		ws   Workspace
		want string
	}{
		{name: "pull request", ws: Workspace{RepoOwner: "acme", RepoName: "widget", ItemNumber: 42, WorkspaceBranch: "feature/thing"}, want: "forge · acme/widget #42"},
		{name: "branch workspace", ws: Workspace{RepoOwner: "acme", RepoName: "widget", WorkspaceBranch: "spike/rex"}, want: "forge · acme/widget · spike/rex"},
		{name: "local workspace", ws: Workspace{RepoName: "widget", WorkspaceBranch: "spike/rex"}, want: "forge · widget · spike/rex"},
		{name: "branch not known until setup", ws: Workspace{RepoOwner: "acme", RepoName: "widget", WorkspaceBranch: workspaceBranchUnknown, GitHeadRef: "main"}, want: "forge · acme/widget · main"},
		{name: "no branch", ws: Workspace{RepoOwner: "acme", RepoName: "widget"}, want: "forge · acme/widget"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, RexSessionLabel(&tt.ws))
		})
	}
}

func TestActivitySamplingCoversRexTabsAndSkipsOwnerOnlyRuntimes(t *testing.T) {
	ctx := t.Context()
	d := openTestDB(t)
	m := newTestManager(t, d, t.TempDir())
	ws := &Workspace{
		ID: "ws-activity", Platform: "github", PlatformHost: "github.com", RepoOwner: "acme", RepoName: "widget",
		ItemType: "pull_request", ItemNumber: 3, GitHeadRef: "feature", WorktreePath: t.TempDir(), TmuxSession: "base-activity",
		TerminalBackend: TerminalBackendRex, Status: "ready", ExternalWorktree: true,
	}
	require.NoError(t, d.InsertWorkspace(ctx, ws))
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for i, row := range []db.WorkspaceRuntimeSession{
		{SessionKey: "ws-activity_agent", Kind: "agent", RexBlockID: "block:agent"},
		{SessionKey: "ws-activity_chat", Kind: "acp"},
		{SessionKey: "ws-activity_tmux", Kind: "agent", TmuxSession: "runtime-tmux"},
	} {
		row.WorkspaceID, row.TargetKey, row.Scope = ws.ID, "target", "session"
		row.CreatedAt = created.Add(time.Duration(i) * time.Second)
		require.NoError(t, d.UpsertWorkspaceRuntimeSession(ctx, &row))
	}

	sampled, err := m.TmuxSessionsForWorkspace(ctx, ws.ID, ws.TmuxSession)

	require.NoError(t, err)
	require.Equal(t, []string{"base-activity", "rex:block:agent", "runtime-tmux"}, sampled)
}
