package localruntime

import (
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func acpToolMessages(t *testing.T, agent *ACP) map[string]ACPMessage {
	t.Helper()
	tools := map[string]ACPMessage{}
	for _, message := range publishedACPState(t, agent).Messages {
		if message.Role == "tool" {
			tools[message.ToolCallID] = message
		}
	}
	return tools
}

func agySteps(steps ...[2]string) map[string]any {
	items := make([]any, 0, len(steps))
	for _, step := range steps {
		item := map[string]any{"title": step[0]}
		if step[1] != "" {
			item["status"] = step[1]
		}
		items = append(items, item)
	}
	return map[string]any{"steps": items}
}

// agy reports its checklist as update_steps tool calls, never as ACP plan
// updates. The chat shows it as the plan, not as tool rows.
func TestACPAntigravityUpdateStepsBecomePlan(t *testing.T) {
	agent := newDetachedACP(t)
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
		ToolCallId: "steps-1", Title: "Run update_steps", Kind: acpsdk.ToolKindOther, Status: acpsdk.ToolCallStatusInProgress,
		RawInput: agySteps([2]string{"Write a.txt", "done"}, [2]string{"Write b.txt", "in_progress"}, [2]string{"Review", ""}),
	}})
	state := publishedACPState(t, agent)
	assert.Equal(t, []ACPPlanEntry{
		{Content: "Write a.txt", Priority: "medium", Status: "completed"},
		{Content: "Write b.txt", Priority: "medium", Status: "in_progress"},
		{Content: "Review", Priority: "medium", Status: "pending"},
	}, state.Plan)
	assert.Empty(t, state.Messages, "an update_steps call is not a tool row")

	// Follow-up updates name the call only by ID.
	inProgress, completed := acpsdk.ToolCallStatusInProgress, acpsdk.ToolCallStatusCompleted
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{ToolCallId: "steps-1", Status: &inProgress}})
	assert.Len(t, publishedACPState(t, agent).Plan, 3, "an update without steps keeps the plan")
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
		ToolCallId: "steps-1", Status: &completed,
		RawInput: agySteps([2]string{"Write a.txt", "done"}, [2]string{"Write b.txt", "done"}),
	}})
	state = publishedACPState(t, agent)
	assert.Equal(t, []ACPPlanEntry{
		{Content: "Write a.txt", Priority: "medium", Status: "completed"},
		{Content: "Write b.txt", Priority: "medium", Status: "completed"},
	}, state.Plan)
	assert.Empty(t, state.Messages)

	// A later call without a kind replaces the plan again.
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
		ToolCallId: "steps-2", Title: "Run update_steps", Status: acpsdk.ToolCallStatusInProgress,
		RawInput: agySteps([2]string{"Ship", "pending"}),
	}})
	state = publishedACPState(t, agent)
	assert.Equal(t, []ACPPlanEntry{{Content: "Ship", Priority: "medium", Status: "pending"}}, state.Plan)
	assert.Empty(t, state.Messages)
}

// An agy command shows its command line, output, and exit code like any
// other agent's shell command.
func TestACPAntigravityCommandShowsAsShellCommand(t *testing.T) {
	agent := newDetachedACP(t)
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
		ToolCallId: "cmd-1", Title: "run_command", Kind: acpsdk.ToolKindExecute, Status: acpsdk.ToolCallStatusInProgress,
		RawInput: map[string]any{"CommandLine": "cat notes.txt", "Cwd": "/work"},
	}})
	tool := acpToolMessages(t, agent)["cmd-1"]
	assert.Equal(t, "cat notes.txt", tool.Text)
	assert.Equal(t, "execute", tool.Kind)
	assert.Empty(t, tool.ToolContent, "a running command has no output yet")

	completed := acpsdk.ToolCallStatusCompleted
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
		ToolCallId: "cmd-1", Status: &completed,
		RawOutput: map[string]any{"commandLine": "cat notes.txt", "workingDir": "/work", "exitCode": float64(0), "combinedOutput": "hello\n"},
	}})
	tool = acpToolMessages(t, agent)["cmd-1"]
	assert.Equal(t, "cat notes.txt", tool.Text)
	require.Equal(t, []ACPToolContent{{Type: "terminal", TerminalID: "cmd-1", Output: "hello\n", ExitCode: new(0)}}, tool.ToolContent)

	// A later title or content update does not hide the command or its output.
	title := "run_command"
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
		ToolCallId: "cmd-1", Title: &title,
		Content: []acpsdk.ToolCallContent{acpsdk.ToolContent(acpsdk.TextBlock("done"))},
	}})
	tool = acpToolMessages(t, agent)["cmd-1"]
	assert.Equal(t, "cat notes.txt", tool.Text)
	assert.Equal(t, []ACPToolContent{
		{Type: "content", Content: &ACPContent{Type: "text", Text: "done"}},
		{Type: "terminal", TerminalID: "cmd-1", Output: "hello\n", ExitCode: new(0)},
	}, tool.ToolContent)
}

// agy may name the command only when the call starts and report the exit
// code alone when it ends.
func TestACPAntigravityCommandAcrossSplitUpdates(t *testing.T) {
	agent := newDetachedACP(t)
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
		ToolCallId: "cmd-1", Title: "Run command", Status: acpsdk.ToolCallStatusInProgress,
		RawInput: map[string]any{"command": "test -f missing.txt", "cwd": "/work"},
	}})
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
		ToolCallId: "cmd-1", RawOutput: map[string]any{"combined_output": "checking\n"},
	}})
	failed := acpsdk.ToolCallStatusFailed
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
		ToolCallId: "cmd-1", Status: &failed, RawOutput: map[string]any{"exit_code": float64(1)},
	}})
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
		ToolCallId: "cmd-1", Content: []acpsdk.ToolCallContent{acpsdk.ToolContent(acpsdk.TextBlock("not found"))},
	}})
	tool := acpToolMessages(t, agent)["cmd-1"]
	assert.Equal(t, "test -f missing.txt", tool.Text)
	assert.Equal(t, []ACPToolContent{
		{Type: "content", Content: &ACPContent{Type: "text", Text: "not found"}},
		{Type: "terminal", TerminalID: "cmd-1", Output: "checking\n", ExitCode: new(1)},
	}, tool.ToolContent, "a later content update keeps the output already shown")
}

func TestACPAntigravityCommandAliases(t *testing.T) {
	for name, fields := range map[string]struct{ input, output map[string]any }{
		"snake case": {
			input:  map[string]any{"command_line": "test -f missing.txt", "working_dir": "/work"},
			output: map[string]any{"combined_output": "", "exit_code": float64(1)},
		},
		"command beside cwd": {
			input:  map[string]any{"command": "test -f missing.txt", "cwd": "/work"},
			output: map[string]any{"exit_code": float64(1)},
		},
		"output only": {
			output: map[string]any{"command_line": "test -f missing.txt", "working_dir": "/work", "combined_output": "", "exit_code": float64(1)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			agent := newDetachedACP(t)
			call := &acpsdk.SessionUpdateToolCall{ToolCallId: "cmd-1", Title: "Run command", Status: acpsdk.ToolCallStatusCompleted, RawOutput: fields.output}
			if fields.input != nil {
				call.RawInput = fields.input
			}
			acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: call})
			tool := acpToolMessages(t, agent)["cmd-1"]
			assert.Equal(t, "test -f missing.txt", tool.Text)
			assert.Equal(t, "execute", tool.Kind, "a native command line makes a call without a kind a command")
			assert.Equal(t, []ACPToolContent{{Type: "terminal", TerminalID: "cmd-1", ExitCode: new(1)}}, tool.ToolContent)
		})
	}
}

func TestACPAntigravityMarksSubagentLaunches(t *testing.T) {
	agent := newDetachedACP(t)
	call := func(id, title string, kind acpsdk.ToolKind, meta map[string]any, input any) {
		acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
			ToolCallId: acpsdk.ToolCallId(id), Title: title, Kind: kind, Status: acpsdk.ToolCallStatusInProgress, Meta: meta, RawInput: input,
		}})
	}
	swarm := func(action string, mcp bool) map[string]any {
		meta := map[string]any{"antigravity": map[string]any{"swarm": map[string]any{"tool": "swarm", "action": action}}}
		if mcp {
			meta["is_mcp_tool_call"] = true
		}
		return meta
	}
	call("start", "Running start_subagent", "", nil, map[string]any{"task": "Review the parser"})
	call("ask", "Run invoke_subagent?", acpsdk.ToolKindOther, nil, nil)
	call("auto", "Run invoke_subagent", acpsdk.ToolKindOther, nil, nil)
	call("swarm-add", "Add swarm worker", acpsdk.ToolKindOther, swarm("add", false), nil)
	call("swarm-input-add", "Run swarm", acpsdk.ToolKindOther, swarm("", false), map[string]any{"action": "add", "name": "worker"})
	call("swarm-status", "Run swarm", acpsdk.ToolKindOther, swarm("status", false), nil)
	call("mcp-start", "Running start_subagent", acpsdk.ToolKindOther, map[string]any{"is_mcp_tool_call": true}, nil)
	call("mcp-swarm", "Run swarm", acpsdk.ToolKindOther, swarm("add", true), nil)
	call("other-kind", "Running start_subagent", acpsdk.ToolKindExecute, nil, nil)
	completed := acpsdk.ToolCallStatusCompleted
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{ToolCallId: "start", Status: &completed}})
	// An update that repeats the launch title without the MCP marker does not
	// make an MCP tool a subagent.
	title := "Running start_subagent"
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{ToolCallId: "mcp-start", Title: &title, Status: &completed}})

	tools := acpToolMessages(t, agent)
	for _, id := range []string{"start", "ask", "auto", "swarm-add", "swarm-input-add"} {
		assert.True(t, tools[id].Subagent, id)
	}
	assert.Equal(t, "completed", tools["start"].Status, "a status update keeps the subagent marker")
	for _, id := range []string{"swarm-status", "mcp-start", "mcp-swarm", "other-kind"} {
		assert.False(t, tools[id].Subagent, id)
	}
}

// Claude's calls never carry agy's fields; they keep their title, content,
// and subagent markers.
func TestACPAntigravityMappingLeavesClaudeCallsAlone(t *testing.T) {
	agent := newDetachedACP(t)
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
		ToolCallId: "bash-1", Title: "Terminal", Kind: acpsdk.ToolKindExecute, Status: acpsdk.ToolCallStatusInProgress,
		Meta:     map[string]any{"claudeCode": map[string]any{"toolName": "Bash"}},
		RawInput: map[string]any{"command": "ls", "description": "List files"},
	}})
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
		ToolCallId: "agent-1", Title: "Review the parser", Kind: acpsdk.ToolKindThink, Status: acpsdk.ToolCallStatusInProgress,
		Meta: map[string]any{"claudeCode": map[string]any{"toolName": "Agent"}},
	}})
	completed := acpsdk.ToolCallStatusCompleted
	acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{
		ToolCallId: "bash-1", Status: &completed,
		Content:   []acpsdk.ToolCallContent{acpsdk.ToolContent(acpsdk.TextBlock("a.txt\n"))},
		RawOutput: map[string]any{"stdout": "a.txt\n", "exitCode": float64(0)},
	}})

	tools := acpToolMessages(t, agent)
	bash := tools["bash-1"]
	assert.Equal(t, "Terminal", bash.Text)
	assert.Equal(t, []ACPToolContent{{Type: "content", Content: &ACPContent{Type: "text", Text: "a.txt\n"}}}, bash.ToolContent)
	assert.False(t, bash.Subagent)
	assert.True(t, tools["agent-1"].Subagent)
}
