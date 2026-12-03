package localruntime

import (
	"encoding/json/v2"
	"slices"
	"strings"

	acpsdk "github.com/coder/acp-go-sdk"
)

// Antigravity (agy acp) reports some activity in tool call shapes of its own.
// Each mapping here keys on fields only agy sends, so other agents' tool calls
// pass through unchanged.

// antigravityStepsLocked turns agy's update_steps checklist into the chat's
// plan. agy never sends ACP plan updates; it calls update_steps with the whole
// checklist instead, and later updates name that call only by ID, so the ID is
// remembered until the call completes or fails. It reports whether the update
// belongs to such a call, which the chat then does not show as a tool row, and
// whether the plan changed.
func (a *ACP) antigravityStepsLocked(u acpsdk.SessionUpdate) (consumed, changed bool) {
	var id, title, kind, status string
	var rawInput any
	switch {
	case u.ToolCall != nil:
		call := u.ToolCall
		id, title, kind, status, rawInput = string(call.ToolCallId), call.Title, string(call.Kind), string(call.Status), call.RawInput
	case u.ToolCallUpdate != nil:
		update := u.ToolCallUpdate
		id, title, rawInput = string(update.ToolCallId), deref(update.Title), update.RawInput
		kind, status = string(deref(update.Kind)), string(deref(update.Status))
	default:
		return false, false
	}
	if title == "Run update_steps" && (kind == "" || kind == string(acpsdk.ToolKindOther)) {
		if a.stepsCalls == nil {
			a.stepsCalls = make(map[string]bool)
		}
		a.stepsCalls[id] = true
	}
	if !a.stepsCalls[id] {
		return false, false
	}
	if status == string(acpsdk.ToolCallStatusCompleted) || status == string(acpsdk.ToolCallStatusFailed) {
		delete(a.stepsCalls, id)
	}
	input, _ := rawInput.(map[string]any)
	steps, ok := input["steps"].([]any)
	if !ok {
		return true, false
	}
	plan := make([]ACPPlanEntry, 0, len(steps))
	for _, step := range steps {
		fields, _ := step.(map[string]any)
		content, ok := fields["title"].(string)
		if !ok {
			continue
		}
		entry := ACPPlanEntry{Content: content, Priority: string(acpsdk.PlanEntryPriorityMedium), Status: string(acpsdk.PlanEntryStatusPending)}
		if status, ok := fields["status"].(string); ok {
			entry.Status = status
			if status == "done" {
				entry.Status = string(acpsdk.PlanEntryStatusCompleted)
			}
		}
		plan = append(plan, entry)
	}
	a.state.Plan = plan
	return true, true
}

// applyAntigravityCommand shows an agy command like any other shell command:
// the command line becomes the execute row's title, and the combined output
// and exit code become its terminal output. agy names the command
// CommandLine, command_line, or commandLine, or command beside a working
// directory; output reports it again when input is gone. A report may carry
// only the exit code, so the terminal row in previous, the content before an
// update replaced it, keeps the output already shown.
func applyAntigravityCommand(item *ACPMessage, previous []ACPToolContent, rawInput, rawOutput any) {
	input, _ := rawInput.(map[string]any)
	output, _ := rawOutput.(map[string]any)
	command := antigravityCommandLine(input, output)
	if command != "" && (item.Kind == "" || item.Kind == string(acpsdk.ToolKindExecute)) {
		item.Kind = string(acpsdk.ToolKindExecute)
		item.Text = command
	}
	text, hasText := output["combinedOutput"].(string)
	if !hasText {
		text, hasText = output["combined_output"].(string)
	}
	code, hasCode := firstNumber(output, "exitCode", "exit_code")
	// Other agents report exit codes too; only agy's command line or combined
	// output marks one as agy's.
	if command == "" && !hasText {
		return
	}
	own := func(c ACPToolContent) bool { return c.Type == "terminal" && c.TerminalID == item.ToolCallID }
	index := slices.IndexFunc(item.ToolContent, own)
	if index < 0 {
		terminal, kept := ACPToolContent{Type: "terminal", TerminalID: item.ToolCallID}, false
		for _, content := range previous {
			if own(content) {
				terminal, kept = content, true
				break
			}
		}
		if !kept && !hasText && !hasCode {
			return
		}
		item.ToolContent = append(item.ToolContent, terminal)
		index = len(item.ToolContent) - 1
	}
	terminal := &item.ToolContent[index]
	if hasText {
		// Each report carries the whole output so far.
		terminal.Output = text
	}
	if hasCode {
		value := int(code)
		terminal.ExitCode = &value
	}
}

func antigravityCommandLine(input, output map[string]any) string {
	if command, ok := firstString(input, "CommandLine", "command_line", "commandLine"); ok {
		return command
	}
	// Claude's Bash input also names a command, but never a working directory.
	if _, cwd := firstString(input, "Cwd", "WorkingDirectory", "working_dir", "workingDir", "cwd"); cwd {
		if command, ok := firstString(input, "command"); ok {
			return command
		}
	}
	command, _ := firstString(output, "commandLine", "command_line")
	return command
}

// firstString returns the first of keys that holds a non-blank string,
// trimmed.
func firstString(fields map[string]any, keys ...string) (string, bool) {
	for _, key := range keys {
		if value, _ := fields[key].(string); strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value), true
		}
	}
	return "", false
}

func firstNumber(fields map[string]any, keys ...string) (float64, bool) {
	for _, key := range keys {
		if value, ok := fields[key].(float64); ok {
			return value, true
		}
	}
	return 0, false
}

// storedRawJSON decodes raw tool input or output the chat already holds.
func storedRawJSON(text string) any {
	var value any
	if text == "" || json.Unmarshal([]byte(text), &value) != nil {
		return nil
	}
	return value
}

var antigravitySubagentTitles = []string{
	"Running start_subagent", "Run start_subagent?",
	"Running invoke_subagent", "Run invoke_subagent?", "Run invoke_subagent",
}

// antigravitySubagentLaunch reports an agy native subagent launch or a swarm
// call that adds a worker. agy does not stream the child's tool calls into
// this session, so only the launch row is marked. MCP tools that happen to
// share these names are not launches.
func antigravitySubagentLaunch(title, kind string, meta map[string]any, rawInput any) bool {
	if kind != "" && kind != string(acpsdk.ToolKindOther) {
		return false
	}
	if mcp, _ := meta["is_mcp_tool_call"].(bool); mcp {
		return false
	}
	antigravity, _ := meta["antigravity"].(map[string]any)
	if swarm, _ := antigravity["swarm"].(map[string]any); swarm != nil {
		if tool, _ := swarm["tool"].(string); tool == "swarm" {
			action, _ := swarm["action"].(string)
			if strings.TrimSpace(action) == "" {
				input, _ := rawInput.(map[string]any)
				action, _ = input["action"].(string)
			}
			return strings.EqualFold(strings.TrimSpace(action), "add")
		}
	}
	return slices.Contains(antigravitySubagentTitles, title)
}
