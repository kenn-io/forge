package workspaceapi

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	shellquote "github.com/kballard/go-shellquote"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/ptyowner"
	ptyownerruntime "go.kenn.io/forge/internal/ptyowner/runtime"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/internal/testutil/gitfixture"
	"go.kenn.io/forge/internal/testutil/workspacetest"
	"go.kenn.io/forge/internal/workspace"
	"go.kenn.io/forge/internal/workspace/localruntime"
	"go.kenn.io/kit/stacktest"
)

// TestResumeAgentHelper records the arguments a resume appended, in the agent's
// working directory, then waits like a running agent.
func TestResumeAgentHelper(t *testing.T) { //nolint:paralleltest // subprocess entry point
	if os.Getenv("KENN_FORGE_RESUME_AGENT_HELPER") != "1" {
		return
	}
	args := os.Args[slices.Index(os.Args, "--")+1:]
	key := os.Getenv(agentactivity.RuntimeSessionKeyEnv)
	require.NotEmpty(t, key)
	path := "args-" + key
	// Pollers wait for complete contents; writing in place permits concurrent Windows readers.
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(args, "\n")), 0o600))
	time.Sleep(time.Hour) //nolint:kennlint // sleeptest: keeps the resumed agent subprocess alive until runtime cleanup
}

func TestRestoreRuntimeSessionsResumesSavedConversationAfterPtyOwnerLoss(t *testing.T) { //nolint:paralleltest // t.Setenv writes KENN_FORGE_RESUME_AGENT_HELPER
	t.Setenv("KENN_FORGE_RESUME_AGENT_HELPER", "1")
	// "saved before upgrade" has only the activity report an agent wrote
	// before runtime rows saved conversations, and no later hook.
	for _, name := range []string{"no owner state", "stale owner state", "no saved conversation", "saved before upgrade"} {
		t.Run(name, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			ctx := t.Context()
			database := dbtest.Open(t)
			cwd := t.TempDir()
			require.NoError(database.InsertWorkspace(ctx, &db.Workspace{
				ID: "workspace", Platform: "github", PlatformHost: "github.com",
				RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc,
				ItemKey: db.AdHocWorkspaceItemKey("work/resume"), GitHeadRef: "work/resume",
				WorkspaceBranch: "work/resume", WorktreePath: cwd, Status: "ready",
			}))
			require.NoError(database.UpsertWorkspaceRuntimeSession(ctx, &db.WorkspaceRuntimeSession{
				WorkspaceID: "workspace", SessionKey: "saved-runtime", TargetKey: "custom-worker",
				Label: "Worker 2", Kind: "agent", Scope: "session",
			}))
			activity := agentactivity.NewStore(t.TempDir())
			if name != "no saved conversation" {
				require.NoError(activity.HandleEvent(t.Context(), "claude", &agentactivity.HookEvent{
					SessionID: "saved-conversation", CWD: cwd, HookEventName: "Stop",
				}, "saved-runtime"))
			}
			if name != "no saved conversation" && name != "saved before upgrade" {
				_, err := database.RecordWorkspaceRuntimeConversation(ctx, "saved-runtime", "claude", "saved-conversation")
				require.NoError(err)
			}
			ownerRoot := t.TempDir()
			if name == "stale owner state" {
				// A killed owner leaves its state and a socket nobody listens on.
				paths, err := ptyowner.NewSessionPaths(ownerRoot, "saved-runtime")
				require.NoError(err)
				require.NoError(os.MkdirAll(paths.Dir, 0o700))
				state, err := json.Marshal(map[string]string{"session": "saved-runtime", "addr": "unix://" + filepath.Join(filepath.Dir(paths.Socket), "gone", "s"), "token": "token"})
				require.NoError(err)
				require.NoError(os.WriteFile(paths.StatePath, state, 0o600))
			}
			runtime := localruntime.NewManager(localruntime.Options{
				PtyOwnerRuntime: ptyownerruntime.New(&ptyowner.Client{Root: ownerRoot, InProcess: true}, nil),
				Targets: []localruntime.LaunchTarget{{Key: "custom-worker", Kind: localruntime.LaunchTargetAgent, Available: true, Command: []string{
					os.Args[0], "-test.run=^TestResumeAgentHelper$", "--",
				}}},
			})
			t.Cleanup(func() {
				cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
				defer cancel()
				runtime.StopWorkspace(cleanupCtx, "workspace")
				runtime.Shutdown()
			})
			handler := New(Deps{DB: database, Workspaces: workspacetest.NewManager(t, database, t.TempDir()), Runtime: runtime, AgentActivity: activity})

			require.NoError(handler.RestoreRuntimeSessions(ctx))

			stored, err := database.ListAllWorkspaceRuntimeSessions(ctx)
			require.NoError(err)
			if name == "no saved conversation" {
				assert.Len(stored, 1, "the row stays as an unavailable session until the user stops it")
				assert.Empty(runtime.ListSessions("workspace"))
				return
			}
			if !assert.Eventually(func() bool {
				args, err := os.ReadFile(filepath.Join(cwd, "args-saved-runtime"))
				return err == nil && string(args) == "--resume\nsaved-conversation"
			}, 10*time.Second, 10*time.Millisecond) {
				stacktest.Dump(t)
				require.FailNow("resumed agent did not record its conversation")
			}
			require.Len(stored, 1)
			assert.Equal("saved-conversation", stored[0].ConversationID, "the row holds the conversation")
			sessions := runtime.ListSessions("workspace")
			require.Len(sessions, 1)
			assert.Equal("saved-runtime", sessions[0].Key)
		})
	}
}

func TestRestoreRuntimeSessionsResumesSavedConversationAfterTmuxLoss(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"ready", "creating", "error", "unavailable", "fairness", "stopped", "identity-email", "identity-helper"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			assert := assert.New(t)
			ctx := t.Context()
			database := dbtest.Open(t)
			cwd := t.TempDir()
			workspaceStatus := status
			if strings.HasPrefix(status, "identity-") {
				cwd = gitfixture.DivergenceWorktree(t)
				workspaceStatus = "ready"
			}
			require.NoError(database.InsertWorkspace(ctx, &db.Workspace{
				ID: "workspace", Platform: "github", PlatformHost: "github.com",
				RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc,
				ItemKey: db.AdHocWorkspaceItemKey("work/resume"), GitHeadRef: "work/resume",
				WorkspaceBranch: "work/resume", WorktreePath: cwd, Status: workspaceStatus, TmuxSession: "forge-base",
			}))
			require.NoError(database.UpsertWorkspaceRuntimeSession(ctx, &db.WorkspaceRuntimeSession{
				WorkspaceID: "workspace", SessionKey: "saved-runtime", TargetKey: "custom-worker",
				Label: "Worker 2", Kind: "agent", Scope: "session", TmuxSession: "gone",
				DisplayRegion: "workflow",
			}))
			activity := agentactivity.NewStore(t.TempDir())
			require.NoError(activity.HandleEvent(t.Context(), "claude", &agentactivity.HookEvent{
				SessionID: "saved-conversation", CWD: cwd, HookEventName: "Stop",
			}, "saved-runtime"))
			_, err := database.RecordWorkspaceRuntimeConversation(ctx, "saved-runtime", "claude", "saved-conversation")
			require.NoError(err)
			dir := t.TempDir()
			if privateTmuxOwner == nil {
				t.Skip("private tmux tests unsupported")
			}
			tmuxPath, err := exec.LookPath("tmux")
			require.NoError(err)
			fixture := workspacetest.NewTmuxRuntimeFixture(t, privateTmuxOwner, tmuxPath)
			tmux := fixture.ServerCommand
			blocked := filepath.Join(dir, "blocked")
			if status == "fairness" {
				wrapper := filepath.Join(dir, "tmux-wrapper")
				require.NoError(os.WriteFile(wrapper, []byte("#!/bin/sh\nif [ \"$1\" = has-session ] && [ \"$3\" = blocked ]; then\n touch "+shellquote.Join(blocked)+"\n exec sleep 60\nfi\nexec "+shellquote.Join(tmux...)+" \"$@\"\n"), 0o755))
				tmux = []string{wrapper}
			}
			agent := filepath.Join(dir, "agent")
			require.NoError(os.WriteFile(agent, []byte(`#!/bin/sh
[ "$#" = 4 ] && [ "$1" = --model ] && [ "$2" = model-a ] && [ "$3" = --resume ] && [ "$4" = saved-conversation ] || exit 42
printf '%s\n' "$@" > args.tmp && mv args.tmp args
exec sleep 60
`), 0o755))
			runtime := fixture.NewAgentManager(tmux, localruntime.Options{
				TmuxOwnerMarker: "kenn-forge:test-resume",
				Targets:         []localruntime.LaunchTarget{{Key: "custom-worker", Kind: localruntime.LaunchTargetAgent, Available: true, Command: []string{agent, "--model", "model-a"}}, {Key: "shell", Kind: localruntime.LaunchTargetShell, Available: true, Command: tmux}},
			})
			workspaces := workspacetest.NewManager(t, database, t.TempDir())
			workspaces.SetTmuxCommand(tmux)
			handler := New(Deps{DB: database, Workspaces: workspaces, Runtime: runtime, AgentActivity: activity})
			if strings.HasPrefix(status, "identity-") {
				workspaces.SetExecutionWorker(config.ExecutionWorker{
					Enabled: true, UID: 1001, GitHubUserID: 42, BrokerSocket: "/run/example/broker.sock",
					CommitName: "Developer A", CommitEmail: "42+developer-a@users.noreply.github.com",
				}, "/opt/example/bin/forge")
				gitfixture.Run(t, cwd, "config", "user.name", "Developer A")
				gitfixture.Run(t, cwd, "config", "user.email", "42+developer-a@users.noreply.github.com")
				gitfixture.Run(t, cwd, "config", "user.useConfigOnly", "true")
				gitfixture.Run(t, cwd, "config", "credential.helper", "!/opt/example/bin/forge devbox credential --socket /run/example/broker.sock")
				key, valid, invalid := "user.email", "42+developer-a@users.noreply.github.com", "wrong@example.org"
				if status == "identity-helper" {
					key, valid, invalid = "credential.helper", "!/opt/example/bin/forge devbox credential --socket /run/example/broker.sock", "!false"
				}
				gitfixture.Run(t, cwd, "config", key, invalid)
				require.NoError(handler.RestoreRuntimeSessions(ctx))
				require.Empty(runtime.ListSessions("workspace"), "recovery must reject changed execution identity")
				assert.NoFileExists(filepath.Join(cwd, "args"))
				retained, err := database.ListAllWorkspaceRuntimeSessions(ctx)
				require.NoError(err)
				assert.Len(retained, 1, "keep the saved conversation for recovery after identity is repaired")
				gitfixture.Run(t, cwd, "config", key, valid)
			}
			if status == "fairness" {
				require.NoError(database.UpdateWorkspaceStatus(ctx, "workspace", "ready", nil))
				require.NoError(database.UpsertWorkspaceRuntimeSession(ctx, &db.WorkspaceRuntimeSession{
					WorkspaceID: "workspace", SessionKey: "aaa-blocked", TargetKey: "custom-worker",
					Label: "Blocked", Kind: "agent", Scope: "session", TmuxSession: "blocked",
				}))
				handler.setRuntimeRecoveryPending("aaa-blocked", true)
				handler.setRuntimeRecoveryPending("saved-runtime", true)
				attemptCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				attempt := make(chan error, 1)
				go func() { attempt <- handler.restoreRuntimeSessions(attemptCtx, true) }()
				if !assert.Eventually(func() bool { _, err := os.Stat(blocked); return err == nil }, 5*time.Second, 10*time.Millisecond) {
					stacktest.Dump(t)
					require.FailNow("recovery did not reach the blocked session")
				}
				cancel()
				select {
				case <-attempt:
				case <-time.After(5 * time.Second):
					stacktest.Dump(t)
					require.FailNow("blocked recovery did not honor cancellation")
				}
				handler.runWorkspaceTmuxPrune(ctx)
				// The next pass must reach the healthy session before retrying
				// the blocked first record. Remove the fixture before full restore.
				require.NoError(workspaces.ForgetRuntimeSession(ctx, "workspace", "aaa-blocked"))
				handler.setRuntimeRecoveryPending("aaa-blocked", false)
			}
			if status == "unavailable" || status == "stopped" {
				require.NoError(database.UpdateWorkspaceStatus(ctx, "workspace", "ready", nil))
				targets := runtime.LaunchTargets()
				targets = append(targets, localruntime.LaunchTarget{Key: "shell", Kind: localruntime.LaunchTargetShell, Available: true, Command: tmux})
				targets[0].Available = false
				runtime.UpdateTargets(targets)
				require.NoError(handler.RestoreRuntimeSessions(ctx))
				handler.runWorkspaceTmuxPrune(ctx)
				retained, err := database.ListAllWorkspaceRuntimeSessions(ctx)
				require.NoError(err)
				require.Len(retained, 1, "failed recovery must survive periodic pruning")
				require.Len(activity.LiveReportsForWorkspace(cwd, []string{"saved-runtime"}), 1)
				assert.NoFileExists(filepath.Join(cwd, "args"))
				if status == "stopped" {
					_, err := handler.stopWorkspaceRuntimeSession(ctx, &stopWorkspaceRuntimeSessionInput{ID: "workspace", SessionKey: "saved-runtime"})
					require.NoError(err)
					targets[0].Available = true
					runtime.UpdateTargets(targets)
					handler.runWorkspaceTmuxPrune(ctx)
					retained, err := database.ListAllWorkspaceRuntimeSessions(ctx)
					require.NoError(err)
					assert.Empty(retained)
					assert.Empty(runtime.ListSessions("workspace"))
					assert.NoFileExists(filepath.Join(cwd, "args"))
					return
				}
				targets[0].Available = true
				targets[0].Command = []string{agent, "--model", "model-a"}
				runtime.UpdateTargets(targets)
			}
			if status == "unavailable" {
				done, start := handler.beginWorkspaceSetup("workspace")
				require.True(start)
				handler.runWorkspaceTmuxPrune(ctx)
				assert.NoFileExists(filepath.Join(cwd, "args"), "recovery must wait for active setup")
				handler.finishWorkspaceSetup("workspace", done)
				handler.runWorkspaceTmuxPrune(ctx)
			} else {
				require.NoError(handler.RestoreRuntimeSessions(ctx))
			}
			if !assert.Eventually(func() bool { _, err := os.Stat(filepath.Join(cwd, "args")); return err == nil }, 5*time.Second, 10*time.Millisecond) {
				stacktest.Dump(t)
				require.FailNow("resumed agent did not record its arguments")
			}
			args, err := os.ReadFile(filepath.Join(cwd, "args"))
			require.NoError(err)
			assert.Equal("--model\nmodel-a\n--resume\nsaved-conversation\n", string(args))
			sessions := runtime.ListSessions("workspace")
			require.Len(sessions, 1)
			assert.Equal("saved-runtime", sessions[0].Key)
			assert.Equal("Worker 2", sessions[0].Label)
			stored, err := database.ListAllWorkspaceRuntimeSessions(ctx)
			require.NoError(err)
			require.Len(stored, 1)
			assert.Equal("workflow", stored[0].DisplayRegion)
			require.NotEmpty(stored[0].TmuxSession)
			assert.Equal(sessions[0].TmuxSession, stored[0].TmuxSession)
			assert.NotEqual("gone", stored[0].TmuxSession)
			owner, err := procutil.CommandContext(ctx, tmux[0], append(tmux[1:], "show-options", "-qv", "-t", stored[0].TmuxSession, "@forge_owner")...).Output()
			require.NoError(err)
			assert.Equal("kenn-forge:test-resume\n", string(owner))
			assert.Len(activity.LiveReportsForWorkspace(cwd, []string{"saved-runtime"}), 1)
			require.NoError(handler.RestoreRuntimeSessions(ctx))
			assert.Len(runtime.ListSessions("workspace"), 1)
		})
	}
}

func TestRestoreRuntimeSessionsLeavesPtyOwnerBaseTerminalToAttach(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	ctx := t.Context()
	database := dbtest.Open(t)
	require.NoError(database.InsertWorkspace(ctx, &db.Workspace{
		ID: "workspace", Platform: "github", PlatformHost: "github.com",
		RepoOwner: "acme", RepoName: "widget", ItemType: db.WorkspaceItemTypeAdHoc,
		ItemKey: db.AdHocWorkspaceItemKey("work/lazy"), GitHeadRef: "work/lazy",
		WorkspaceBranch: "work/lazy", WorktreePath: t.TempDir(), Status: "ready",
		TmuxSession: "forge-base", TerminalBackend: workspace.TerminalBackendPtyOwner,
	}))
	client := &ptyowner.Client{Root: t.TempDir(), InProcess: true}
	runtime := localruntime.NewManager(localruntime.Options{PtyOwnerRuntime: ptyownerruntime.New(client, nil)})
	t.Cleanup(runtime.Shutdown)
	workspaces := workspacetest.NewManager(t, database, t.TempDir())
	workspaces.SetPtyOwnerClient(client)
	handler := New(Deps{DB: database, Workspaces: workspaces, Runtime: runtime})

	require.NoError(handler.RestoreRuntimeSessions(ctx))
	require.False(client.HasState("forge-base"), "startup must leave the base shell for the attach path")
}
