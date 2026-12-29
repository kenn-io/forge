package localruntime

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func acpUserTexts(state ACPState) []string {
	var texts []string
	for _, message := range state.Messages {
		if message.Role == "user" {
			texts = append(texts, message.Text)
		}
	}
	return texts
}

func acpFixtureResponses(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "responses"))
	require.NoError(t, err)
	return string(data)
}

// Antigravity 1.5 steers with a session/prompt sent during the turn. It answers
// each earlier prompt end_turn at once, so only the newest steer's response
// ends the turn, and queued work waits for it.
func TestACPAntigravitySteersWithAPrompt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	agent := newInProcessChat(t, map[string]string{"KENN_FORGE_ACP_CONTINUE_DIR": dir, "KENN_FORGE_ACP_ANTIGRAVITY_VERSION": "1.5.20"}).start(nil)
	snapshot := func() ACPState { return publishedACPState(t, agent) }
	require.True(t, snapshot().SteeringSupported)

	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "wait", ID: "turn"}))
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "queue", Text: "queued", ID: "queued"}))
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "steer", Text: "adjust", ID: "steer-1"}))
	require.Eventually(t, func() bool {
		agent.mu.Lock()
		defer agent.mu.Unlock()
		return !agent.state.Steering && agent.external != nil && agent.external.promptDone
	}, 5*time.Second, 10*time.Millisecond, "the agent took the steer and answered the original prompt")
	state := snapshot()
	assert.True(t, state.Busy, "the original prompt's end_turn does not end the steered turn")
	assert.Equal(t, []string{"wait", "adjust"}, acpUserTexts(state))
	assert.Equal(t, []ACPQueuedPrompt{{ID: "queued", Text: "queued", Sender: ACPSender{Kind: ACPSenderUser}}}, state.Queue)

	// The agent answers the first steer end_turn as it takes the second, which
	// still holds the turn open.
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "steer", Text: "adjust", ID: "steer-2"}))
	require.Eventually(t, func() bool {
		return !snapshot().Steering && acpFixtureResponses(t, dir) == "prompt:wait\nprompt-steer:adjust\nprompt-steer:adjust\n"
	}, 5*time.Second, 10*time.Millisecond)
	// The agent answers the second steer end_turn as it takes "done", then ends the turn.
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "steer", Text: "done", ID: "steer-3"}))
	require.Eventually(t, func() bool {
		state = snapshot()
		return !state.Busy && len(state.Queue) == 0 && len(acpUserTexts(state)) == 5
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, []string{"wait", "adjust", "adjust", "done", "queued"}, acpUserTexts(state))
	assert.Empty(t, state.Error)
	assert.Equal(t, "prompt:wait\nprompt-steer:adjust\nprompt-steer:adjust\nprompt-steer:done\nprompt:queued\n", acpFixtureResponses(t, dir),
		"steers go out as prompts during the turn, and the queued prompt only after it")
	agent.mu.Lock()
	turns := agent.state.Turns
	agent.mu.Unlock()
	require.Len(t, turns, 2, "every steer joined the first turn")
	assert.Equal(t, "turn", turns[0].SubmissionID)
	assert.Equal(t, string(acpsdk.StopReasonEndTurn), turns[0].StopReason)
	assert.Equal(t, "queued", turns[1].SubmissionID)
}

// Older or unrecognized Antigravity versions queue a prompt behind the running
// turn, so Forge queues the steer instead of sending it.
func TestACPAntigravityBeforePromptSteeringQueuesSteers(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"1.4.9", "development"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			agent := newInProcessChat(t, map[string]string{"KENN_FORGE_ACP_CONTINUE_DIR": dir, "KENN_FORGE_ACP_ANTIGRAVITY_VERSION": version}).start(nil)
			snapshot := func() ACPState { return publishedACPState(t, agent) }
			require.False(t, snapshot().SteeringSupported)

			require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "wait", ID: "turn"}))
			require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "steer", Text: "follow up", ID: "steer"}))
			state := snapshot()
			assert.True(t, state.Busy)
			assert.False(t, state.Steering)
			assert.Equal(t, []ACPQueuedPrompt{{ID: "steer", Text: "follow up", Sender: ACPSender{Kind: ACPSenderUser}}}, state.Queue)

			// The queued steer runs as the next turn once this one ends.
			require.NoError(t, agent.Command(ACPCommand{Type: "cancel"}))
			require.Eventually(t, func() bool { return !snapshot().Busy }, 5*time.Second, 10*time.Millisecond)
			require.NoError(t, agent.Command(ACPCommand{Type: "resume"}))
			require.Eventually(t, func() bool {
				state = snapshot()
				return !state.Busy && len(state.Queue) == 0
			}, 5*time.Second, 10*time.Millisecond)
			assert.Equal(t, "prompt:wait\nprompt:follow up\n", acpFixtureResponses(t, dir), "the steer reached the agent only after the turn")
		})
	}
}

// An agent that advertises the steering extension keeps it, even when it is
// an Antigravity release that would take a steer as a prompt.
func TestACPSteeringExtensionWinsOverPromptSteering(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	agent, snapshot := setupACPSteerTakeover(t, map[string]string{"KENN_FORGE_ACP_CONTINUE_DIR": dir, "KENN_FORGE_ACP_ANTIGRAVITY_VERSION": "1.5.20"})
	require.True(t, snapshot().SteeringSupported)

	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Text: "wait", ID: "turn"}))
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", Mode: "steer", Text: "adjust", ID: "steer"}))
	var state ACPState
	require.Eventually(t, func() bool { state = snapshot(); return !state.Steering }, 5*time.Second, 10*time.Millisecond)
	assert.True(t, state.Busy, "an injected steer belongs to the running turn")
	assert.Equal(t, []string{"wait", "adjust"}, acpUserTexts(state))
	assert.Equal(t, "prompt:wait\nsteer:adjust\n", acpFixtureResponses(t, dir), "the steer went through _session/steering")

	require.NoError(t, agent.Command(ACPCommand{Type: "cancel"}))
	require.Eventually(t, func() bool { return !snapshot().Busy }, 5*time.Second, 10*time.Millisecond)
}

func TestACPSteersWithPromptDetectsAntigravityVersions(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		want          bool
	}{
		{"Antigravity ACP Server", "1.5.0", true},
		{"Antigravity ACP Server", "1.5.20", true},
		{"Antigravity ACP Server", "v2.0.1", true},
		{"Antigravity ACP Server", "agy_acp_server_1.6.3", true},
		{"Antigravity ACP Server", "1.4.12", false},
		{"Antigravity ACP Server", "1.5", false},
		{"Antigravity ACP Server", "", false},
		{"Other ACP Server", "1.5.20", false},
	} {
		assert.Equal(t, tc.want, acpSteersWithPrompt(&acpsdk.Implementation{Name: tc.name, Version: tc.version}), "%s %s", tc.name, tc.version)
	}
	assert.False(t, acpSteersWithPrompt(nil))
}
