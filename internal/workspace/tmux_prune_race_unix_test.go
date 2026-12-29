//go:build !windows

package workspace

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/kit/stacktest"
)

type lockWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (ctx *lockWaitContext) Done() <-chan struct{} {
	ctx.once.Do(func() { close(ctx.waiting) })
	return ctx.Context.Done()
}

func TestPruneKeepsSessionsStartedAfterTmuxList(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"creating", "ready"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			d := openTestDB(t)
			mgr := newTestManager(t, d, t.TempDir())
			ctx := t.Context()
			require.NoError(d.InsertWorkspace(ctx, &Workspace{
				ID: "new-workspace", PlatformHost: "github.com", RepoOwner: "acme",
				RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc,
				ItemKey: "adhoc:new", WorktreePath: t.TempDir(),
				TmuxSession: "new-workspace", Status: status,
			}))
			result := make(chan error, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Capture the old list, then start the sessions before returning it.
				listed := "other-session\n"
				err := d.UpdateWorkspaceStatus(r.Context(), "new-workspace", "ready", nil)
				if err == nil {
					err = d.UpsertWorkspaceRuntimeSession(r.Context(), &db.WorkspaceRuntimeSession{
						WorkspaceID: "new-workspace", SessionKey: "new-agent", TargetKey: "agent",
						Label: "agent", Kind: "agent", Scope: "session", TmuxSession: "new-agent",
					})
				}
				result <- err
				_, _ = fmt.Fprint(w, listed)
			}))
			t.Cleanup(server.Close)
			host, port, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
			require.NoError(err)
			script := fmt.Sprintf(`if [[ "$0" == has-session ]]; then exit 0; fi
exec 3<>/dev/tcp/%s/%s
printf 'GET / HTTP/1.0\r\nHost: localhost\r\n\r\n' >&3
while IFS= read -r line <&3; do [[ "$line" == $'\r' ]] && break; done
cat <&3`, host, port)
			mgr.SetTmuxCommand([]string{"bash", "-c", script})

			_, err = mgr.PruneMissingTmuxSessions(ctx, TmuxPruneHooks{})
			require.NoError(err)
			select {
			case err := <-result:
				require.NoError(err)
			default:
				require.FailNow("terminal list was not requested")
			}
			ws, err := d.GetWorkspace(ctx, "new-workspace")
			require.NoError(err)
			require.NotNil(ws)
			assert.Equal(t, "ready", ws.Status)
			sessions, err := d.ListWorkspaceRuntimeTmuxSessions(ctx, "new-workspace")
			require.NoError(err)
			require.Len(sessions, 1)
			require.Equal("new-agent", sessions[0].SessionKey)
		})
	}
}

func TestEnsureWorkspaceTmuxRejectsStaleReadyWorkspace(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := openTestDB(t)
	mgr := newTestManager(t, d, t.TempDir())
	ws := &Workspace{
		ID: "workspace", PlatformHost: "github.com", RepoOwner: "acme",
		RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc,
		ItemKey: "adhoc:work", WorktreePath: t.TempDir(),
		TmuxSession: "workspace", Status: "ready",
	}
	require.NoError(d.InsertWorkspace(t.Context(), ws))
	require.NoError(d.UpdateWorkspaceStatus(t.Context(), ws.ID, "error", nil))

	require.ErrorIs(mgr.EnsureWorkspaceTmux(t.Context(), ws), ErrWorkspaceInvalidState)
}

func TestPruneCompletesBeforeWaitingTerminalAttach(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	d := openTestDB(t)
	mgr := newTestManager(t, d, t.TempDir())
	ws := &Workspace{
		ID: "workspace", PlatformHost: "github.com", RepoOwner: "acme",
		RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc,
		ItemKey: "adhoc:work", WorktreePath: t.TempDir(),
		TmuxSession: "workspace", Status: "ready",
	}
	require.NoError(d.InsertWorkspace(t.Context(), ws))
	checking := make(chan struct{})
	resume := make(chan struct{})
	var resumeOnce sync.Once
	var checkingOnce sync.Once
	resumeCheck := func() { resumeOnce.Do(func() { close(resume) }) }
	defer resumeCheck()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/has-session" {
			checkingOnce.Do(func() { close(checking) })
			<-resume
		}
		_, _ = fmt.Fprint(w, "other-session\n")
	}))
	t.Cleanup(server.Close)
	host, port, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	require.NoError(err)
	script := fmt.Sprintf(`exec 3<>/dev/tcp/%s/%s
printf 'GET /%%s HTTP/1.0\r\nHost: localhost\r\n\r\n' "$0" >&3
while IFS= read -r line <&3; do [[ "$line" == $'\r' ]] && break; done
cat <&3
if [[ "$0" == has-session ]]; then echo "can't find session" >&2; exit 1; fi`, host, port)
	mgr.SetTmuxCommand([]string{"bash", "-c", script})
	pruned := make(chan error, 1)
	go func() {
		_, err := mgr.PruneMissingTmuxSessions(t.Context(), TmuxPruneHooks{})
		pruned <- err
	}()
	select {
	case <-checking:
	case err := <-pruned:
		require.FailNow("prune finished before checking the missing session", "%v", err)
	}
	waitCtx, cancelWait := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancelWait()
	attachCtx := &lockWaitContext{Context: waitCtx, waiting: make(chan struct{})}
	attached := make(chan error, 1)
	go func() {
		attached <- mgr.EnsureWorkspaceTmux(attachCtx, ws)
	}()
	select {
	case <-attachCtx.waiting:
	case err := <-attached:
		require.FailNow("attach finished before waiting for the terminal lock", "%v", err)
	case <-waitCtx.Done():
		stacktest.Dump(t)
		require.NoError(waitCtx.Err())
	}
	mgr.terminalLocks.mu.Lock()
	entry := mgr.terminalLocks.entries[ws.ID]
	refs := 0
	if entry != nil {
		refs = entry.refs
	}
	mgr.terminalLocks.mu.Unlock()
	require.Equal(2, refs, "the prune and attach must both hold a reference to the lock")
	select {
	case err := <-attached:
		require.FailNow("attach finished while the prune held the terminal lock", "%v", err)
	default:
	}
	resumeCheck()
	require.NoError(<-pruned)
	require.ErrorIs(<-attached, ErrWorkspaceInvalidState)
	current, err := d.GetWorkspace(t.Context(), ws.ID)
	require.NoError(err)
	require.NotNil(current)
	require.Equal("error", current.Status)
}

func TestTerminalLockAllowsCancelledWaiterToLeave(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	var locks terminalLocks
	release, err := locks.acquire(t.Context(), "workspace")
	require.NoError(err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = locks.acquire(ctx, "workspace")
	require.ErrorIs(err, context.Canceled)
	release()
	release, err = locks.acquire(t.Context(), "workspace")
	require.NoError(err)
	release()
}
