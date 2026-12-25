package localruntime

import (
	"fmt"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/agentactivity"
)

// The updates below follow what claude-agent-acp 0.94.0 sent a client with
// Forge's capabilities for a Bash call with run_in_background: the call
// completes with its terminal open, the turn ends, the terminal exits when
// the command does, and then Claude starts a turn of its own.

func acpActivity(agent *ACP) agentactivity.State {
	agent.mu.Lock()
	defer agent.mu.Unlock()
	return agent.activityLocked()
}

func acpParkable(agent *ACP) bool {
	agent.mu.Lock()
	defer agent.mu.Unlock()
	return agent.idleLocked()
}

func acpTurnCost(t *testing.T, agent *ACP) {
	t.Helper()
	acpUpdate(t, agent, acpsdk.SessionUpdate{UsageUpdate: &acpsdk.SessionUsageUpdate{Used: 1, Size: 10, Cost: &acpsdk.Cost{Amount: 0.5, Currency: "USD"}}})
}

func acpTerminalCall(t *testing.T, agent *ACP, id string) {
	t.Helper()
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
		ToolCallId: acpsdk.ToolCallId(id), Title: "Terminal", Kind: acpsdk.ToolKindExecute, Status: acpsdk.ToolCallStatusPending,
		Meta: map[string]any{"claudeCode": map[string]any{"toolName": "Bash"}, "terminal_info": map[string]any{"terminal_id": id}},
	}})
}

func acpBackgrounded(t *testing.T, agent *ACP, id string) {
	t.Helper()
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
		ToolCallId: acpsdk.ToolCallId(id),
		Meta:       map[string]any{"claudeCode": map[string]any{"toolName": "Bash", "toolResponse": map[string]any{"backgroundTaskId": "task-" + id}}},
	}})
}

func acpTerminalStatus(t *testing.T, agent *ACP, id string, exited bool) {
	t.Helper()
	completed := acpsdk.ToolCallStatusCompleted
	meta := map[string]any{"claudeCode": map[string]any{"toolName": "Bash"}}
	if exited {
		meta["terminal_exit"] = map[string]any{"terminal_id": id, "exit_code": nil, "signal": nil}
	}
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{ToolCallId: acpsdk.ToolCallId(id), Status: &completed, Meta: meta}})
}

func acpTerminalExit(t *testing.T, agent *ACP, id string) {
	t.Helper()
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
		ToolCallId: acpsdk.ToolCallId(id),
		Meta:       map[string]any{"terminal_exit": map[string]any{"terminal_id": id, "exit_code": nil, "signal": nil}},
	}})
}

func TestACPWaitsWhileABackgroundCommandRunsAndWorksInTheTurnItStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		recordPath := filepath.Join(t.TempDir(), "chat.json")
		agent, peer := newScriptedACP(t)
		// A saved, loadable session is what lets an idle chat park.
		agent.loadSession = true
		agent.recordPath = recordPath
		require.True(t, acpParkable(agent))
		require.NoError(t, agent.Prompt("run the tests in the background", ACPSender{Kind: ACPSenderUser}))
		acpTerminalCall(t, agent, "bg")
		acpBackgrounded(t, agent, "bg")
		acpTerminalStatus(t, agent, "bg", false)
		acpText(t, agent, "Waiting for the background job.")
		acpTurnCost(t, agent)
		peer.endTurn(acpsdk.StopReasonEndTurn)
		synctest.Wait()

		state := publishedACPState(t, agent)
		assert.False(t, state.Busy, "the prompt turn ended")
		assert.True(t, state.Background, "the command still runs")
		assert.Equal(t, agentactivity.StateWaiting, acpActivity(agent))
		assert.False(t, acpParkable(agent), "parking would stop the command")

		acpTerminalExit(t, agent, "bg")
		assert.False(t, publishedACPState(t, agent).Background)
		assert.Equal(t, agentactivity.StateDone, acpActivity(agent))
		assert.True(t, acpParkable(agent))

		// Claude answers the finished command in a turn it started itself.
		acpText(t, agent, "Job done.")
		assert.True(t, publishedACPState(t, agent).Background)
		assert.True(t, publishedACPState(t, agent).AgentTurn, "the turn can be stopped")
		assert.Equal(t, agentactivity.StateWorking, acpActivity(agent))
		assert.False(t, acpParkable(agent), "parking would stop the turn")
		acpTurnCost(t, agent)
		assert.False(t, publishedACPState(t, agent).Background)
		assert.False(t, publishedACPState(t, agent).AgentTurn)
		assert.Equal(t, agentactivity.StateDone, acpActivity(agent))
		assert.True(t, acpParkable(agent))
	})
}

// The updates below follow what codex-acp 2.3.0 sent Forge for a command that
// outlived its turn: the call stays in progress with its terminal open after
// end_turn, and completes with terminal_exit when the command exits.

func acpCodexCommand(t *testing.T, agent *ACP, id string) {
	t.Helper()
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
		ToolCallId: acpsdk.ToolCallId(id), Title: "make lint", Kind: acpsdk.ToolKindExecute, Status: acpsdk.ToolCallStatusInProgress,
		Meta: map[string]any{"terminal_info": map[string]any{"cwd": "/work", "terminal_id": id}},
	}})
}

func acpCodexCommandExit(t *testing.T, agent *ACP, id string) {
	t.Helper()
	completed := acpsdk.ToolCallStatusCompleted
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
		ToolCallId: acpsdk.ToolCallId(id), Status: &completed,
		Meta: map[string]any{"terminal_exit": map[string]any{"terminal_id": id, "exit_code": 0, "signal": nil}},
	}})
}

func TestACPWaitsWhileACodexCommandOutlivesItsTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		recordPath := filepath.Join(t.TempDir(), "chat.json")
		agent, peer := newScriptedACP(t)
		agent.loadSession = true
		agent.recordPath = recordPath
		require.NoError(t, agent.Prompt("push the branch", ACPSender{Kind: ACPSenderUser}))
		acpCodexCommand(t, agent, "push")
		acpCodexCommand(t, agent, "quick")
		acpCodexCommandExit(t, agent, "quick")
		// A finished call whose terminal never reported an exit runs nothing.
		acpTerminalCall(t, agent, "finished")
		acpTerminalStatus(t, agent, "finished", false)
		acpText(t, agent, "The push is still running its checks.")
		peer.endTurn(acpsdk.StopReasonEndTurn)
		synctest.Wait()

		state := publishedACPState(t, agent)
		assert.False(t, state.Busy, "the prompt turn ended")
		assert.True(t, state.Background, "the push still runs")
		assert.Equal(t, agentactivity.StateWaiting, acpActivity(agent))
		assert.False(t, acpParkable(agent), "parking would stop the push")

		acpCodexCommandExit(t, agent, "push")
		assert.False(t, publishedACPState(t, agent).Background)
		assert.Equal(t, agentactivity.StateDone, acpActivity(agent))
		assert.True(t, acpParkable(agent))
	})
}

func TestACPCancelledTurnLeavesNothingInTheBackground(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agent, peer := newScriptedACP(t)
		require.NoError(t, agent.Prompt("push the branch", ACPSender{Kind: ACPSenderUser}))
		acpCodexCommand(t, agent, "push")
		peer.endTurn(acpsdk.StopReasonCancelled)
		synctest.Wait()

		assert.False(t, publishedACPState(t, agent).Background, "a cancelled command may never report its exit")
		assert.Equal(t, agentactivity.StateDone, acpActivity(agent))

		// The next turn that ends normally leaves the interrupted command alone.
		require.NoError(t, agent.Prompt("try again", ACPSender{Kind: ACPSenderUser}))
		acpText(t, agent, "Done.")
		peer.endTurn(acpsdk.StopReasonEndTurn)
		synctest.Wait()

		assert.False(t, publishedACPState(t, agent).Background)
		assert.Equal(t, agentactivity.StateDone, acpActivity(agent))
	})
}

func TestACPStoppedTakeoverLeavesNothingInTheBackground(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agent, peer := newScriptedACP(t)
		agent.state.SteeringSupported = true
		agent.reportsThreadStatus = true
		require.NoError(t, agent.Prompt("work", ACPSender{Kind: ACPSenderUser}))
		steered := make(chan error, 1)
		go func() {
			steered <- agent.Command(ACPCommand{Type: "prompt", Mode: "steer", Text: "adjust", ID: "steer"})
		}()
		synctest.Wait()
		peer.answer(acpSteeringMethod, `{"outcome":"startedNewTurn"}`)
		require.NoError(t, <-steered)
		synctest.Wait()
		peer.endTurn(acpsdk.StopReasonEndTurn)
		synctest.Wait()
		require.True(t, publishedACPState(t, agent).Busy, "the agent's own turn runs on")

		acpCodexCommand(t, agent, "push")
		require.NoError(t, agent.Command(ACPCommand{Type: "cancel"}))
		acpThreadStatus(t, agent, "idle")

		state := publishedACPState(t, agent)
		assert.False(t, state.Busy)
		assert.False(t, state.Background, "a stopped command may never report its exit")
		assert.Equal(t, agentactivity.StateDone, acpActivity(agent))
	})
}

// A stop pressed while a steer waits for its answer ends the prompt first;
// the takeover the agent then reports was stopped too.
func TestACPTakeoverAfterAStoppedPromptLeavesNothingInTheBackground(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agent, peer := newScriptedACP(t)
		agent.state.SteeringSupported = true
		agent.reportsThreadStatus = true
		require.NoError(t, agent.Prompt("work", ACPSender{Kind: ACPSenderUser}))
		steered := make(chan error, 1)
		go func() {
			steered <- agent.Command(ACPCommand{Type: "prompt", Mode: "steer", Text: "adjust", ID: "steer"})
		}()
		synctest.Wait()
		require.NoError(t, agent.Command(ACPCommand{Type: "cancel"}))
		peer.endTurn(acpsdk.StopReasonCancelled)
		synctest.Wait()
		peer.answer(acpSteeringMethod, `{"outcome":"startedNewTurn"}`)
		require.NoError(t, <-steered)
		synctest.Wait()
		require.True(t, publishedACPState(t, agent).Busy, "the agent's own turn runs")

		acpCodexCommand(t, agent, "push")
		acpThreadStatus(t, agent, "idle")

		state := publishedACPState(t, agent)
		assert.False(t, state.Busy)
		assert.False(t, state.Background, "a stopped command may never report its exit")
		assert.Equal(t, agentactivity.StateDone, acpActivity(agent))
	})
}

func TestACPForegroundCommandsLeaveNothingInTheBackground(t *testing.T) {
	agent := newDetachedACP(t)
	acpTerminalCall(t, agent, "fg")
	acpTerminalStatus(t, agent, "fg", true)
	// A marker that arrives after the command exited marks nothing.
	acpTerminalCall(t, agent, "fast")
	acpTerminalStatus(t, agent, "fast", true)
	acpBackgrounded(t, agent, "fast")

	assert.False(t, publishedACPState(t, agent).Background)
	assert.Equal(t, agentactivity.StateIdle, acpActivity(agent))
}

// An agent that reports no turn cost could never end a turn it started, so
// late output from it must not leave the chat working.
func TestACPOutputBetweenTurnsNeedsATurnCostReport(t *testing.T) {
	agent := newDetachedACP(t)
	acpText(t, agent, "late output")

	assert.False(t, publishedACPState(t, agent).Background)
	assert.Equal(t, agentactivity.StateIdle, acpActivity(agent))
}

func TestACPAutonomousOutputStartsAnUnknownTurn(t *testing.T) {
	for _, reportsCost := range []bool{false, true} {
		t.Run(fmt.Sprintf("reports cost=%t", reportsCost), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				agent, peer := newScriptedACP(t)
				require.NoError(t, agent.Prompt("question", ACPSender{Kind: ACPSenderUser}))
				acpText(t, agent, "Prompt reply.")
				if reportsCost {
					acpTurnCost(t, agent)
				}
				peer.endTurn(acpsdk.StopReasonEndTurn)
				synctest.Wait()
				acpUpdate(t, agent, acpChunk("First autonomous ", ""))
				acpUpdate(t, agent, acpChunk("reply.", ""))
				if reportsCost {
					acpTurnCost(t, agent)
					acpUpdate(t, agent, acpChunk("Second autonomous reply.", ""))
					acpTurnCost(t, agent)
				}
				advance(2 * minTextDeliveryInterval)
				state := publishedACPState(t, agent)
				if reportsCost {
					require.Len(t, state.Messages, 4)
					assert.Equal(t, "Second autonomous reply.", state.Messages[3].Text)
					assert.Equal(t, &ACPTurn{}, state.Messages[3].Turn)
				} else {
					require.Len(t, state.Messages, 3)
				}
				assert.Equal(t, "Prompt reply.", state.Messages[1].Text)
				assert.Equal(t, "First autonomous reply.", state.Messages[2].Text)
				assert.Equal(t, &ACPTurn{}, state.Messages[2].Turn)
			})
		})
	}
}

// The results below follow what claude-agent-acp 0.119.2 sent for Claude
// Code's scheduling tools.

func acpToolResult(t *testing.T, agent *ACP, tool string, response map[string]any) {
	t.Helper()
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
		ToolCallId: "schedule",
		Meta:       map[string]any{"claudeCode": map[string]any{"toolName": tool, "toolResponse": response}},
	}})
}

func acpIn(delay time.Duration) float64 { return float64(time.Now().Add(delay).UnixMilli()) }

func TestACPWaitsForAScheduledWakeupUntilItRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		recordPath := filepath.Join(t.TempDir(), "chat.json")
		agent, peer := newScriptedACP(t)
		agent.loadSession = true
		agent.recordPath = recordPath
		require.NoError(t, agent.Prompt("check CI in 40 minutes", ACPSender{Kind: ACPSenderUser}))
		acpToolResult(t, agent, "ScheduleWakeup", map[string]any{"scheduledFor": acpIn(40 * time.Minute)})
		acpTurnCost(t, agent)
		peer.endTurn(acpsdk.StopReasonEndTurn)
		synctest.Wait()

		advance(40 * time.Minute)
		assert.False(t, agent.parkIfIdle(time.Now(), acpOwnerIdleTimeout), "parking would drop the wake-up")
		assert.True(t, publishedACPState(t, agent).Background)
		assert.Equal(t, agentactivity.StateWaiting, acpActivity(agent))

		acpText(t, agent, "CI passed.")
		acpTurnCost(t, agent)
		advance(acpWakeupSlack)
		agent.parkIfIdle(time.Now(), acpOwnerIdleTimeout)
		assert.False(t, publishedACPState(t, agent).Background)
		assert.Equal(t, agentactivity.StateDone, acpActivity(agent))
		assert.True(t, acpParkable(agent))
	})
}

func TestACPKeepsAWakeupThroughAnUnrelatedTurnJustBeforeIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agent, peer := newScriptedACP(t)
		agent.loadSession = true
		agent.recordPath = filepath.Join(t.TempDir(), "chat.json")
		require.NoError(t, agent.Prompt("build, and check CI in 40 minutes", ACPSender{Kind: ACPSenderUser}))
		acpTerminalCall(t, agent, "build")
		acpBackgrounded(t, agent, "build")
		acpToolResult(t, agent, "ScheduleWakeup", map[string]any{"scheduledFor": acpIn(40 * time.Minute)})
		acpTurnCost(t, agent)
		peer.endTurn(acpsdk.StopReasonEndTurn)
		synctest.Wait()

		advance(36 * time.Minute)
		acpTerminalExit(t, agent, "build")
		acpText(t, agent, "Build finished.")
		acpTurnCost(t, agent)
		advance(time.Minute)

		assert.Equal(t, agentactivity.StateWaiting, acpActivity(agent))
		assert.False(t, acpParkable(agent), "parking would drop the wake-up")
	})
}

func TestACPScheduledPromptsAreForgotten(t *testing.T) {
	wakeup := func(t *testing.T, agent *ACP) {
		t.Helper()
		acpToolResult(t, agent, "ScheduleWakeup", map[string]any{"scheduledFor": acpIn(time.Hour)})
	}
	job := func(id string, delay, maxAge time.Duration, recurring bool) func(*testing.T, *ACP) {
		return func(t *testing.T, agent *ACP) {
			t.Helper()
			acpToolResult(t, agent, "CronCreate", map[string]any{
				"id": id, "recurring": recurring, "nextFireAt": acpIn(delay), "maxAgeMs": float64(maxAge.Milliseconds()),
			})
		}
	}
	cron := func(recurring bool) func(*testing.T, *ACP) {
		return job("job", time.Hour, 24*time.Hour, recurring)
	}
	// ageless is a repeating job from a Claude that reports no maxAgeMs.
	ageless := func(t *testing.T, agent *ACP) {
		t.Helper()
		acpToolResult(t, agent, "CronCreate", map[string]any{"id": "job", "recurring": true, "nextFireAt": acpIn(time.Hour)})
	}
	// turn is one Claude starts by itself.
	turn := func(t *testing.T, agent *ACP) {
		t.Helper()
		acpTurnCost(t, agent)
		acpText(t, agent, "Checking.")
		acpTurnCost(t, agent)
	}
	result := func(tool string, response map[string]any) func(*testing.T, *ACP) {
		return func(t *testing.T, agent *ACP) {
			t.Helper()
			acpToolResult(t, agent, tool, response)
		}
	}
	// denied is what claude-agent-acp sends for a call the user refused.
	denied := func(tool string) func(*testing.T, *ACP) {
		return result(tool, map[string]any{"decisionReasonType": "rule"})
	}
	after := func(delay time.Duration) func(*testing.T, *ACP) {
		return func(*testing.T, *ACP) { advance(delay) }
	}
	tests := []struct {
		name    string
		steps   []func(*testing.T, *ACP)
		pending bool
	}{
		{"a stopped loop", []func(*testing.T, *ACP){wakeup, result("ScheduleWakeup", map[string]any{"scheduledFor": float64(0), "stopped": true})}, false},
		{"a wake-up after a denied wake-up", []func(*testing.T, *ACP){wakeup, denied("ScheduleWakeup")}, true},
		{"a wake-up after a denied job", []func(*testing.T, *ACP){wakeup, denied("CronCreate")}, true},
		{"a wake-up after a denied delete", []func(*testing.T, *ACP){wakeup, denied("CronDelete")}, true},
		{"a wake-up that never ran", []func(*testing.T, *ACP){wakeup, after(2 * time.Hour)}, false},
		{"a deleted job", []func(*testing.T, *ACP){cron(true), result("CronDelete", map[string]any{"id": "job"})}, false},
		{"a wake-up deleted as a job", []func(*testing.T, *ACP){wakeup, result("CronDelete", map[string]any{"id": "loop", "endedLoopWakeup": true})}, false},
		{"a one-shot job past its time", []func(*testing.T, *ACP){cron(false), after(2 * time.Hour)}, false},
		{"a recurring job between fires", []func(*testing.T, *ACP){cron(true), after(2 * time.Hour)}, true},
		{"a recurring job run before its end", []func(*testing.T, *ACP){cron(true), after(2 * time.Hour), turn}, true},
		{"an expired recurring job before its last run", []func(*testing.T, *ACP){cron(true), after(25 * time.Hour)}, true},
		{"a recurring job after an unrelated turn past its end", []func(*testing.T, *ACP){cron(true), after(25 * time.Hour), turn}, true},
		{
			"two jobs ending hours apart after a turn past both ends",
			[]func(*testing.T, *ACP){job("a", time.Hour, 24*time.Hour, true), job("b", time.Hour, 30*time.Hour, true), after(31 * time.Hour), turn},
			true,
		},
		{"a recurring job past twice its age", []func(*testing.T, *ACP){cron(true), after(49 * time.Hour)}, false},
		{"a recurring job first run after twice its age", []func(*testing.T, *ACP){job("job", 72*time.Hour, 24*time.Hour, true), after(60 * time.Hour)}, true},
		{"a recurring job with no end", []func(*testing.T, *ACP){job("job", time.Hour, 0, true), after(30 * 24 * time.Hour), turn}, true},
		{"a recurring job with no reported age before twice 7 days", []func(*testing.T, *ACP){ageless, after(13 * 24 * time.Hour)}, true},
		{"a recurring job with no reported age past twice 7 days", []func(*testing.T, *ACP){ageless, after(15 * 24 * time.Hour)}, false},
		{"a one-shot job that just ran", []func(*testing.T, *ACP){cron(false), after(time.Hour), turn}, true},
		{"a one-shot job that ran, past the slack", []func(*testing.T, *ACP){cron(false), after(time.Hour), turn, after(acpWakeupSlack)}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				agent := newDetachedACP(t)
				for _, step := range test.steps {
					step(t, agent)
				}
				// The owner's idle check drops expired wake-ups.
				agent.parkIfIdle(time.Now(), acpOwnerIdleTimeout)
				assert.Equal(t, test.pending, publishedACPState(t, agent).Background)
			})
		})
	}
}

func TestACPPublishesAWakeupThatExpiresWithoutRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agent := newDetachedACP(t)
		acpToolResult(t, agent, "ScheduleWakeup", map[string]any{"scheduledFor": acpIn(40 * time.Minute)})
		defer agent.viewing()()
		updates, unsubscribe := agent.Subscribe()
		defer unsubscribe()
		<-updates

		advance(46 * time.Minute)
		assert.False(t, agent.parkIfIdle(time.Now(), acpOwnerIdleTimeout), "an open chat must not park")
		assert.Len(t, updates, 1, "the open chat must hear that it stopped working")
		assert.False(t, publishedACPState(t, agent).Background)
	})
}

func TestACPStopOfASelfStartedTurnEndsWithThatTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agent, peer := newScriptedACP(t)
		require.NoError(t, agent.Prompt("build, then deploy", ACPSender{Kind: ACPSenderUser}))
		acpTurnCost(t, agent)
		peer.endTurn(acpsdk.StopReasonEndTurn)
		synctest.Wait()
		asked := func() {
			go func() {
				_, _ = agent.RequestPermission(t.Context(), acpsdk.RequestPermissionRequest{
					ToolCall: acpsdk.ToolCallUpdate{ToolCallId: "deploy"},
					Options:  []acpsdk.PermissionOption{{OptionId: "allow", Name: "Allow", Kind: acpsdk.PermissionOptionKindAllowOnce}},
				})
			}()
			synctest.Wait()
		}

		acpText(t, agent, "Deploying now.")
		require.NoError(t, agent.Command(ACPCommand{Type: "cancel"}))
		assert.True(t, publishedACPState(t, agent).Stopping)
		asked()
		assert.Empty(t, publishedACPState(t, agent).Permissions, "the turn is stopping")
		acpTurnCost(t, agent)
		assert.False(t, publishedACPState(t, agent).Stopping)

		acpText(t, agent, "The wake-up fired.")
		asked()
		assert.Len(t, publishedACPState(t, agent).Permissions, 1, "an earlier stop refuses nothing here")
		require.NoError(t, agent.Command(ACPCommand{Type: "cancel"}))
		require.NoError(t, agent.Prompt("try again", ACPSender{Kind: ACPSenderUser}))
		assert.False(t, publishedACPState(t, agent).Stopping, "the new prompt was not stopped")
		peer.endTurn(acpsdk.StopReasonEndTurn)
		synctest.Wait()
	})
}
