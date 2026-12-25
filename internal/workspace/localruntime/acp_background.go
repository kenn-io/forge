package localruntime

import (
	"cmp"
	"maps"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
)

// An agent can keep working after its prompt turn ends: a command it sent to
// the background still runs, and when that command finishes the agent may
// start a turn on its own. ACP v1 has no turn for either, so the chat would
// read as idle while the agent works and could be parked under it.
//
// claude-agent-acp reports both on v1 without extensions. A backgrounded
// Bash call completes with its terminal still open and marks its result with
// claudeCode.toolResponse.backgroundTaskId; the terminal exits when the
// command ends. A turn it starts itself streams output while no prompt is
// open and ends, like every turn, with a usage update carrying the session
// cost.
//
// Claude also schedules prompts for itself, with ScheduleWakeup and
// CronCreate. The scheduler lives in the agent process, so the chat must
// outlast the next fire. claude-agent-acp reports each call's result as
// claudeCode.toolResponse, and a fired prompt starts a turn like any other.
//
// codex-acp marks nothing. Codex ends its turn while a long command still
// runs, leaving that command's tool call in progress with its terminal open,
// and completes the call with terminal_exit when the command ends.

// trackTerminalLocked follows the command terminal of tool call id through
// the Zed terminal conventions. The background marker can arrive before or
// after the result that leaves the terminal open, so it only marks a terminal
// that has not exited.
func (a *ACP) trackTerminalLocked(id string, meta map[string]any) {
	if info, _ := meta["terminal_info"].(map[string]any); info != nil {
		if _, open := a.terminals[id]; !open {
			if a.terminals == nil {
				a.terminals = make(map[string]bool)
			}
			a.terminals[id] = false
		}
	}
	if _, open := a.terminals[id]; open && backgroundTaskID(meta) != "" {
		a.terminals[id] = true
	}
	if _, exited := meta["terminal_exit"].(map[string]any); exited {
		delete(a.terminals, id)
	}
}

// backgroundRunningCommandsLocked marks the commands that outlive a turn that
// ended normally: their tool call still runs and their terminal is open. A
// stopped or failed turn marks nothing, because an agent may never report
// the exit of a command it interrupted. Only the ending turn's commands
// count, so a command an earlier stopped turn interrupted stays unmarked.
func (a *ACP) backgroundRunningCommandsLocked() {
	if len(a.terminals) == 0 {
		return
	}
	for _, message := range a.state.Messages[min(a.turnStart, len(a.state.Messages)):] {
		_, open := a.terminals[message.ToolCallID]
		running := message.Status == string(acpsdk.ToolCallStatusPending) || message.Status == string(acpsdk.ToolCallStatusInProgress)
		if open && message.Role == "tool" && running {
			a.terminals[message.ToolCallID] = true
		}
	}
}

// claudeToolResult returns the tool name and result claude-agent-acp attaches
// to a tool call.
func claudeToolResult(meta map[string]any) (string, map[string]any) {
	claude, _ := meta["claudeCode"].(map[string]any)
	tool, _ := claude["toolName"].(string)
	response, _ := claude["toolResponse"].(map[string]any)
	return tool, response
}

func backgroundTaskID(meta map[string]any) string {
	_, response := claudeToolResult(meta)
	id, _ := response["backgroundTaskId"].(string)
	return id
}

// acpWakeupSlack is how long past its due time a wake-up still counts, so the
// turn it starts has time to send output. No turn removes a wake-up: Claude
// also starts turns for other reasons, such as a background command ending.
const acpWakeupSlack = 5 * time.Minute

// claudeCronMaxAge is when Claude ends a repeating job if its result has no
// maxAgeMs, as before claude-agent-sdk 0.3.330.
const claudeCronMaxAge = 7 * 24 * time.Hour

// trackWakeupLocked follows Claude's scheduled prompts through its tool
// results. A ScheduleWakeup result has no ID and each replaces the last, so it
// is kept under the empty ID. A denied call and a progress report carry a
// response too, with no time or job ID, and change nothing.
func (a *ACP) trackWakeupLocked(meta map[string]any) {
	tool, response := claudeToolResult(meta)
	id, _ := response["id"].(string)
	if tool != "ScheduleWakeup" && id == "" {
		return
	}
	switch tool {
	case "ScheduleWakeup":
		if stopped, _ := response["stopped"].(bool); stopped {
			delete(a.wakeups, "")
		} else if at, _ := response["scheduledFor"].(float64); at > 0 {
			a.setWakeupLocked("", time.UnixMilli(int64(at)))
		}
	case "CronCreate":
		at, _ := response["nextFireAt"].(float64)
		due := time.UnixMilli(int64(at))
		if recurring, _ := response["recurring"].(bool); recurring {
			// A job's last fire follows its max age, so keep it twice that long; a reported 0 never ends.
			if maxAge, ok := response["maxAgeMs"].(float64); ok && maxAge == 0 {
				due = time.Time{}
			} else if end := time.Now().Add(2 * cmp.Or(time.Duration(maxAge)*time.Millisecond, claudeCronMaxAge)); end.After(due) {
				due = end
			}
		}
		a.setWakeupLocked(id, due)
	case "CronDelete":
		delete(a.wakeups, id)
		if ended, _ := response["endedLoopWakeup"].(bool); ended {
			delete(a.wakeups, "")
		}
	}
}

func (a *ACP) setWakeupLocked(id string, due time.Time) {
	if a.wakeups == nil {
		a.wakeups = make(map[string]time.Time)
	}
	a.wakeups[id] = due
}

// expireWakeupsLocked drops the wake-ups past their time and publishes
// the change, so an open chat stops reading as working.
func (a *ACP) expireWakeupsLocked(now time.Time) {
	count := len(a.wakeups)
	maps.DeleteFunc(a.wakeups, func(_ string, due time.Time) bool {
		return !due.IsZero() && now.Sub(due) >= acpWakeupSlack
	})
	if len(a.wakeups) < count {
		a.changedLocked()
	}
}

// agentOutputLocked notes output the agent sends. Output while no prompt turn
// runs is a turn the agent started itself. Only an agent that ends its turns
// with a cost report can end such a turn, so no other agent starts one.
// Its first output starts an unknown range unless a pending steer owns it.
func (a *ACP) agentOutputLocked() *ACPTurn {
	if !a.state.Busy && a.reportsTurnCost && !a.agentTurn {
		a.agentTurn = true
		// A stop ends the turns before it, not this one.
		a.cancelling = false
		a.changedLocked()
		if a.promptIndex == nil && !a.takeoverPending {
			return &ACPTurn{}
		}
	}
	if a.outputOpensTurnLocked() {
		return &ACPTurn{}
	}
	return nil
}

// usageLocked ends a turn the agent started itself at the cost report that
// ends every turn. It reports whether the chat changed.
func (a *ACP) usageLocked(usage *acpsdk.SessionUsageUpdate) bool {
	if usage.Cost == nil {
		return false
	}
	a.reportsTurnCost = true
	if !a.agentTurn {
		return false
	}
	a.agentTurn = false
	if !a.state.Busy && !a.state.Steering {
		a.state.Stopping = false
	}
	a.turnCompleted = true
	return true
}

// backgroundLocked reports agent work outside a prompt turn: a backgrounded
// command still runs, a scheduled prompt has yet to run, or a turn the agent
// started itself does.
func (a *ACP) backgroundLocked() bool {
	if a.agentTurn {
		return true
	}
	for _, background := range a.terminals {
		if background {
			return true
		}
	}
	return len(a.wakeups) > 0
}
