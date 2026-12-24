package mcpserver

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/testutil/dbtest"
	"go.kenn.io/forge/platform"
)

const testDispatchID = "e1685351-ee01-4c45-b377-77afd3c772b4"

func dispatchInput() spawnWorkspaceWithAgentInput {
	in := prSpawnInput("private fixture prompt\r\nline")
	in.DispatchID = new(testDispatchID)
	in.AgentTarget = ""
	return in
}

func TestAgentDispatchRaceAndLostReply(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "dispatch.db")
	database := dbtest.OpenAt(t, path)
	b := successfulSpawnBackend("ws", "runtime", "session")
	b.dispatchStore = database
	var creates, launches, submits atomic.Int32
	targets, create, launch, submit := b.listLaunchTargetsFn, b.createPullWorkspaceFn, b.launchWorkspaceRuntimeFn, b.submitInitialMessageFn
	// Both contenders miss the receipt, then validate their targets together.
	ready, release := make(chan struct{}, 2), make(chan struct{})
	b.listLaunchTargetsFn = func(ctx context.Context) ([]LaunchTarget, error) {
		ready <- struct{}{}
		select {
		case <-release:
			return targets(ctx)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	b.createPullWorkspaceFn = func(ctx context.Context, item ItemIdentity, suppress bool) (Workspace, error) {
		creates.Add(1)
		return create(ctx, item, suppress)
	}
	resume := make(chan struct{})
	b.launchWorkspaceRuntimeFn = func(ctx context.Context, w, k, msg string) (RuntimeSession, error) {
		launches.Add(1)
		select {
		case <-resume:
			return launch(ctx, w, k, msg)
		case <-ctx.Done():
			return RuntimeSession{}, ctx.Err()
		}
	}
	b.submitInitialMessageFn = func(ctx context.Context, req InitialMessageRequest) (InitialMessageStatus, error) {
		submits.Add(1)
		return submit(ctx, req)
	}
	done := make(chan error, 2)
	for range 2 {
		s := newMCPTestServer(t, b)
		go func() { _, err := s.spawnWorkspaceWithAgent(ctx, dispatchInput()); done <- err }()
	}
	for range 2 {
		select {
		case <-ready:
		case err := <-done:
			require.FailNow(t, "spawn exited before target validation", "%v", err)
		}
	}
	close(release)
	err := <-done
	close(resume)
	require.NoError(t, <-done)
	var pending *Error
	require.ErrorAs(t, err, &pending)
	assert.True(t, pending.Ambiguous)
	assert.Equal(t, "dispatchUnconfirmed", pending.Code)
	require.NoError(t, database.Close())
	b.dispatchStore = dbtest.OpenPreparedAt(t, path)
	b.listLaunchTargetsFn = func(context.Context) ([]LaunchTarget, error) { return nil, errors.New("target removed") }
	b.getWorkspaceRuntimeFn = nil
	in := dispatchInput()
	in.Source.Item.Name = "renamed"
	in.InitialMessage = "private fixture prompt\nline"
	in.Timeout = "1m"
	replay, err := newMCPTestServer(t, b).spawnWorkspaceWithAgent(ctx, in)
	require.NoError(t, err)
	require.True(t, replay.Replayed)
	require.Equal(t, "runtime", replay.Runtime.SessionKey)
	assert.Equal(t, []int32{1, 1, 1}, []int32{creates.Load(), launches.Load(), submits.Load()})
}

func TestAgentDispatchIdentity(t *testing.T) {
	b := successfulSpawnBackend("ws", "runtime", "session")
	b.dispatchStore = dbtest.Open(t)
	b.resolveRepositoryRouteFn = func(context.Context, RepositoryIdentity) (RepositoryIdentity, error) {
		repo := testRepository()
		repo.Key = platform.RepositoryIDKey(42)
		return repo, nil
	}
	s := newMCPTestServer(t, b)
	_, err := s.spawnWorkspaceWithAgent(t.Context(), dispatchInput())
	require.NoError(t, err)
	for name, change := range map[string]func(*spawnWorkspaceWithAgentInput){
		"message":         func(in *spawnWorkspaceWithAgentInput) { in.InitialMessage += "!" },
		"target":          func(in *spawnWorkspaceWithAgentInput) { in.AgentTarget = "codex" },
		"issue":           func(in *spawnWorkspaceWithAgentInput) { in.Source.Item.Type = "issue" },
		"number":          func(in *spawnWorkspaceWithAgentInput) { in.Source.Item.Number++ },
		"new route owner": func(in *spawnWorkspaceWithAgentInput) { in.Source.Item.PlatformRepoID = 0 },
		"host":            func(in *spawnWorkspaceWithAgentInput) { in.Source.Item.PlatformHost = "github.example.com" },
		"UUID": func(in *spawnWorkspaceWithAgentInput) {
			item := in.Source.Item
			item.Provider = "bitbucket"
			item.PlatformRepoID = 0
			item.BitbucketRepositoryUUID = "ee93a910-c711-49b1-8aa8-f0a781b7fe65"
		},
	} {
		t.Run(name, func(t *testing.T) {
			in := dispatchInput()
			change(&in)
			_, err := s.spawnWorkspaceWithAgent(t.Context(), in)
			var conflict *Error
			require.ErrorAs(t, err, &conflict)
			assert.Equal(t, "dispatchConflict", conflict.Code)
			assert.NotContains(t, conflict.Details, "workspace_id")
		})
	}
}

func TestAgentDispatchIdentityBitbucketCloudUUID(t *testing.T) {
	t.Parallel()
	b := successfulSpawnBackend("ws", "runtime", "session")
	b.dispatchStore = dbtest.Open(t)
	launch := b.launchWorkspaceRuntimeFn
	launches := 0
	b.launchWorkspaceRuntimeFn = func(ctx context.Context, workspace, target, message string) (RuntimeSession, error) {
		launches++
		return launch(ctx, workspace, target, message)
	}
	s := newMCPTestServer(t, b)
	request := func(repoUUID string) spawnWorkspaceWithAgentInput {
		in := dispatchInput()
		item := in.Source.Item
		item.Provider = "bitbucket"
		item.PlatformHost = "bitbucket.org"
		item.PlatformRepoID = 0
		item.BitbucketRepositoryUUID = repoUUID
		return in
	}
	_, err := s.spawnWorkspaceWithAgent(t.Context(), request("ee93a910-c711-49b1-8aa8-f0a781b7fe65"))
	require.NoError(t, err)
	_, err = s.spawnWorkspaceWithAgent(t.Context(), request("ee93a910-c711-49b1-8aa8-f0a781b7fe66"))
	var conflict *Error
	require.ErrorAs(t, err, &conflict)
	assert.Equal(t, "dispatchConflict", conflict.Code)
	assert.NotContains(t, conflict.Details, "workspace_id")
	assert.Equal(t, 1, launches)
}

func TestAgentDispatchValidation(t *testing.T) {
	t.Parallel()
	b := successfulSpawnBackend("ws", "runtime", "session")
	b.dispatchStore = dbtest.Open(t)
	b.listLaunchTargetsFn = func(context.Context) ([]LaunchTarget, error) {
		assert.Fail(t, "invalid dispatch reached target selection")
		return nil, nil
	}
	client := connectMCPTestSession(t, newMCPTestServer(t, b))
	for _, id := range []any{"", "  ", "bad", "00000000-0000-0000-0000-000000000000", testDispatchID} {
		args := map[string]any{"initial_message": "review", "dispatch_id": id, "source": dispatchInput().Source}
		if id == testDispatchID {
			delete(args, "source")
			args["resume"] = agentHandoffResume{WorkspaceID: "ws", RuntimeSessionKey: "runtime"}
			args["agent_target"] = "codex"
		}
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "kenn_forge_spawn_workspace_with_agent", Arguments: args})
		require.True(t, err != nil || result.IsError, "id %v", id)
	}
}

type failingDispatchStore struct {
	DispatchStore
	failAt int
	calls  int
}

func (s *failingDispatchStore) ReserveAgentDispatch(ctx context.Context, row db.AgentDispatch) (bool, error) {
	if s.failAt == 0 {
		return false, errors.New("failed reservation")
	}
	return s.DispatchStore.ReserveAgentDispatch(ctx, row)
}

func (s *failingDispatchStore) SaveAgentDispatch(ctx context.Context, row db.AgentDispatch) error {
	s.calls++
	if s.calls == s.failAt {
		return errors.New("failed checkpoint")
	}
	return s.DispatchStore.SaveAgentDispatch(ctx, row)
}

func TestAgentDispatchInterrupted(t *testing.T) {
	t.Parallel()
	for i, stage := range []string{"", "reserved", "workspace_created", "workspace_ready", "runtime_launched", "message_delivered"} {
		t.Run("after "+stage, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "dispatch.db")
			database := dbtest.OpenAt(t, path)
			b := successfulSpawnBackend("ws", "runtime", "session")
			b.dispatchStore = &failingDispatchStore{DispatchStore: database, failAt: i}
			var calls, inputs []string
			// Model a native runtime that consumes the prompt during launch.
			// The daemon remembers delivery only until it restarts.
			var delivered string
			b.listLaunchTargetsFn = func(context.Context) ([]LaunchTarget, error) {
				return []LaunchTarget{{Key: "codex", Kind: "acp", Available: true}}, nil
			}
			b.createPullWorkspaceFn = func(context.Context, ItemIdentity, bool) (Workspace, error) {
				calls = append(calls, "create")
				return Workspace{ID: "ws", Status: "ready"}, nil
			}
			b.launchWorkspaceRuntimeFn = func(_ context.Context, _, _, msg string) (RuntimeSession, error) {
				calls = append(calls, "launch")
				inputs = append(inputs, msg)
				delivered = msg
				return RuntimeSession{Key: "runtime", TargetKey: "codex", Kind: "acp", Status: "running"}, nil
			}
			b.submitInitialMessageFn = func(_ context.Context, req InitialMessageRequest) (InitialMessageStatus, error) {
				calls = append(calls, "submit")
				if delivered != req.Message {
					inputs = append(inputs, req.Message)
					delivered = req.Message
				}
				return InitialMessageStatus{State: "delivered"}, nil
			}
			_, err := newMCPTestServer(t, b).spawnWorkspaceWithAgent(t.Context(), dispatchInput())
			var unavailable *Error
			require.ErrorAs(t, err, &unavailable)
			require.Equal(t, "dispatchUnavailable", unavailable.Code)
			if i > 0 {
				require.True(t, unavailable.Ambiguous)
				require.NoError(t, database.Close())
				delivered = ""
				b.dispatchStore = dbtest.OpenPreparedAt(t, path)
				row, err := b.dispatchStore.GetAgentDispatch(t.Context(), testDispatchID)
				require.NoError(t, err)
				assert.NotContains(t, string(row.Receipt), "private fixture prompt")
				_, err = newMCPTestServer(t, b).spawnWorkspaceWithAgent(t.Context(), dispatchInput())
				var replay *Error
				require.ErrorAs(t, err, &replay)
				require.Equal(t, "dispatchUnconfirmed", replay.Code)
				assert.True(t, replay.Ambiguous)
				require.Equal(t, stage, replay.Details["last_completed_stage"])
			}
			if i >= 3 {
				require.Equal(t, []string{"private fixture prompt\nline"}, inputs)
			} else {
				require.Empty(t, inputs)
			}
			wantCalls := [][]string{nil, {"create"}, {"create"}, {"create", "launch"}, {"create", "launch", "submit"}, {"create", "launch", "submit"}}
			assert.Equal(t, wantCalls[i], calls)
		})
	}
}

func TestAgentDispatchSourceIdentity(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"adhoc", "kata"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			b := successfulSpawnBackend("ws", "runtime", "session")
			b.dispatchStore = dbtest.Open(t)
			var created int
			b.createAdHocWorkspaceFn = func(context.Context, RepositoryIdentity, string) (Workspace, error) {
				created++
				return Workspace{ID: "ws", GitHeadRef: "generated"}, nil
			}
			b.createKataWorkspaceFn = func(context.Context, WorkspaceKataTarget) (Workspace, error) {
				created++
				return Workspace{ID: "ws"}, nil
			}
			s := newMCPTestServer(t, b)
			request := func(change string) spawnWorkspaceWithAgentInput {
				in := dispatchInput()
				in.Source = &workspaceSourceInput{Type: kind}
				if kind == "adhoc" {
					in.Source.AdHoc = &adHocWorkspaceSource{Repo: spawnRepoInput(testRepository()), Branch: change}
				} else {
					in.Source.Kata = &kataWorkspaceSource{DaemonID: "node" + change, ProjectUID: "project", IssueUID: "task"}
				}
				return in
			}
			first, err := s.spawnWorkspaceWithAgent(t.Context(), request(""))
			require.NoError(t, err)
			if kind == "adhoc" {
				require.Equal(t, "generated", first.Source.AdHoc.Branch)
			}
			replay, err := s.spawnWorkspaceWithAgent(t.Context(), request(""))
			require.NoError(t, err)
			require.True(t, replay.Replayed)
			require.Equal(t, first.Source, replay.Source)
			_, err = s.spawnWorkspaceWithAgent(t.Context(), request("generated"))
			var conflict *Error
			require.ErrorAs(t, err, &conflict)
			assert.Equal(t, "dispatchConflict", conflict.Code)
			assert.Equal(t, 1, created)
		})
	}
}

func TestAgentDispatchFailure(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"runtime_launched", "message_delivered", "coding_session_observed"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			b := successfulSpawnBackend("ws", "runtime", "session")
			b.dispatchStore = dbtest.Open(t)
			var launches, posts int
			launch := b.launchWorkspaceRuntimeFn
			b.launchWorkspaceRuntimeFn = func(ctx context.Context, w, k, msg string) (RuntimeSession, error) {
				launches++
				if stage == "runtime_launched" {
					cancel()
					return RuntimeSession{}, ctx.Err()
				}
				return launch(ctx, w, k, msg)
			}
			b.submitInitialMessageFn = func(context.Context, InitialMessageRequest) (InitialMessageStatus, error) {
				posts++
				if posts == 1 {
					return InitialMessageStatus{}, &Error{Kind: "unavailable", Code: ErrorCodeInitialMessageInputModeNotReady, Retryable: true}
				}
				if stage == "message_delivered" {
					return InitialMessageStatus{}, &Error{Kind: "internal_error", Code: "interrupted", Message: "private fixture prompt", Details: map[string]any{"message": "private fixture prompt"}, Ambiguous: true}
				}
				return InitialMessageStatus{State: "delivered"}, nil
			}
			b.listWorkspaceAgentSessionsFn = func(context.Context, string) ([]WorkspaceAgentSession, error) { return nil, context.DeadlineExceeded }
			s := newMCPTestServer(t, b)
			_, err := s.spawnWorkspaceWithAgent(ctx, dispatchInput())
			var first *Error
			require.ErrorAs(t, err, &first)
			row, err := b.dispatchStore.GetAgentDispatch(t.Context(), testDispatchID)
			require.NoError(t, err)
			require.NotContains(t, string(row.Receipt), "private fixture prompt")
			_, err = s.spawnWorkspaceWithAgent(t.Context(), dispatchInput())
			var replay *Error
			require.ErrorAs(t, err, &replay)
			require.Equal(t, stage, replay.Details["failed_stage"])
			require.Equal(t, first.Kind, replay.Kind)
			require.Equal(t, first.Code, replay.Code)
			require.Equal(t, stage != "coding_session_observed", replay.Ambiguous)
			require.NotContains(t, replay.Message, "private fixture prompt")
			require.Equal(t, 1, launches)
			if stage != "runtime_launched" {
				require.Equal(t, 2, posts)
			}
		})
	}
}

func TestAgentDispatchRecordsRuntimeAfterCallerDisconnects(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b := successfulSpawnBackend("ws", "runtime", "session")
	b.dispatchStore = dbtest.Open(t)
	launch := b.launchWorkspaceRuntimeFn
	b.launchWorkspaceRuntimeFn = func(ctx context.Context, w, k, msg string) (RuntimeSession, error) {
		defer cancel()
		return launch(ctx, w, k, msg)
	}
	b.submitInitialMessageFn = func(ctx context.Context, _ InitialMessageRequest) (InitialMessageStatus, error) {
		return InitialMessageStatus{}, ctx.Err()
	}
	s := newMCPTestServer(t, b)
	_, err := s.spawnWorkspaceWithAgent(ctx, dispatchInput())
	require.ErrorContains(t, err, "canceled")
	out, err := s.lookupAgentDispatch(t.Context(), testDispatchID)
	require.NoError(t, err)
	assert.Equal(t, "failed", out.Dispatch.Outcome)
	assert.Equal(t, "runtime_launched", out.Dispatch.Stage)
	assert.Equal(t, "runtime", out.Dispatch.Runtime.SessionKey)
	require.NotNil(t, out.Dispatch.Failure)
	assert.True(t, out.Dispatch.Failure.Ambiguous)
}

func TestAgentDispatchRetryAfterRouteDisappears(t *testing.T) {
	t.Parallel()
	b := successfulSpawnBackend("ws", "runtime", "session")
	b.dispatchStore = dbtest.Open(t)
	routeErr := error(nil)
	b.resolveRepositoryRouteFn = func(context.Context, RepositoryIdentity) (RepositoryIdentity, error) {
		return testRepository(), routeErr
	}
	s := newMCPTestServer(t, b)
	request := func(id string) spawnWorkspaceWithAgentInput {
		in := dispatchInput()
		in.DispatchID = &id
		in.Source.Item.PlatformRepoID = 0
		return in
	}
	_, err := s.spawnWorkspaceWithAgent(t.Context(), request(testDispatchID))
	require.NoError(t, err)
	routeErr = &Error{Kind: "not_found", Message: "repository not found"}

	_, err = s.spawnWorkspaceWithAgent(t.Context(), request(testDispatchID))
	var recorded *Error
	require.ErrorAs(t, err, &recorded)
	assert.Equal(t, "dispatchSourceUnresolved", recorded.Code)
	assert.True(t, recorded.Ambiguous)
	assert.Equal(t, testDispatchID, recorded.Details["dispatch_id"])

	_, err = s.spawnWorkspaceWithAgent(t.Context(), request("dd470b66-379f-409e-bf3e-17cba4768015"))
	var unused *Error
	require.ErrorAs(t, err, &unused)
	assert.Equal(t, "not_found", unused.Kind)
	assert.False(t, unused.Ambiguous)
}

func TestAgentDispatchInvalidReceipt(t *testing.T) {
	t.Parallel()
	b := successfulSpawnBackend("ws", "runtime", "session")
	b.dispatchStore = dbtest.Open(t)
	s := newMCPTestServer(t, b)
	_, err := s.spawnWorkspaceWithAgent(t.Context(), dispatchInput())
	require.NoError(t, err)
	row, err := b.dispatchStore.GetAgentDispatch(t.Context(), testDispatchID)
	require.NoError(t, err)
	for _, bad := range []string{"{", `{"version":3,"dispatch_id":"` + testDispatchID + `","outcome":"complete"}`, `{"version":1,"dispatch_id":"other","outcome":"complete"}`} {
		row.Receipt = []byte(bad)
		require.NoError(t, b.dispatchStore.SaveAgentDispatch(t.Context(), row))
		_, err = s.spawnWorkspaceWithAgent(t.Context(), dispatchInput())
		var unavailable *Error
		require.ErrorAs(t, err, &unavailable)
		assert.Equal(t, "dispatchUnavailable", unavailable.Code)
	}
}
