package localruntime

import (
	"encoding/json/v2"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// The q request kind identifies a Claude question across owner generations.
// Its form survives session/load, but its original RPC never does.
func (e ACPElicitation) isClaudeQuestion() bool {
	_, kind, _ := strings.Cut(e.ID, "-")
	return strings.HasPrefix(kind, "q")
}

// keepQuestionLocked distinguishes a lost connection from a withdrawal on
// a live one. The SDK cancels the request context in both cases.
func (a *ACP) keepQuestionLocked(e ACPElicitation) bool {
	if !e.isClaudeQuestion() {
		return false
	}
	if _, live := a.elicitations[e.ID]; !live {
		return true // already restored, independent of the current turn
	}
	select {
	case <-a.client.Done():
		return e.questionTool(a.state.Messages, nil) >= 0
	default:
		return false
	}
}

// The Go SDK does not expose the form's toolCallId. Claude repeats the
// question in its tool input and in the form (the first field's description
// for a multi-question form).
func (e ACPElicitation) questionTool(messages []ACPMessage, matched map[string]bool) int {
	if !e.isClaudeQuestion() {
		return -1
	}
	field, _ := e.Schema.Properties["question_0"].(map[string]any)
	text, _ := field["description"].(string)
	if text == "" {
		text = e.Message
	}
	for i, m := range slices.Backward(messages) {
		if m.Role != "tool" || m.RawInput == "" || matched[m.ToolCallID] {
			continue
		}
		switch m.Status {
		case "pending", "in_progress", "cancelled":
		default:
			continue
		}
		var input struct {
			Questions []struct {
				Question string `json:"question"`
			} `json:"questions"`
		}
		if json.Unmarshal([]byte(m.RawInput), &input) == nil && len(input.Questions) > 0 && input.Questions[0].Question == text {
			return i
		}
	}
	return -1
}

// An answer after session/load is a new user message in the same conversation.
// Remove the form and enqueue its answer under one lock so retries see the
// answer ledger and a save cannot separate the two.
func (a *ACP) answerRestoredQuestionLocked(command ACPCommand, e ACPElicitation, content map[string]any, key string) error {
	if err := personGate(command.Generation); err != nil {
		return err
	}
	if !a.state.Connected || a.stopped {
		return ErrACPAgentUnavailable
	}
	if command.Action == "accept" {
		var text strings.Builder
		for i := 0; ; i++ {
			name := "question_" + strconv.Itoa(i)
			field, ok := e.Schema.Properties[name].(map[string]any)
			if !ok {
				break
			}
			question, _ := field["description"].(string)
			if question == "" {
				question = e.Message
			}
			var answers []string
			switch choice := content[name].(type) {
			case string:
				answers = append(answers, choice)
			case []any:
				for _, value := range choice {
					if label, ok := value.(string); ok {
						answers = append(answers, label)
					}
				}
			}
			if other, ok := content[name+"_custom"].(string); ok {
				answers = append(answers, other)
			}
			if len(answers) > 0 {
				fmt.Fprintf(&text, "For %q, my answer is %s\n", question, strings.Join(answers, ", "))
			}
		}
		if text.Len() > 0 {
			// An answer is a new send. Leave any older paused work alone.
			idle := !a.state.Busy && !a.state.Steering && !a.state.Configuring
			if idle && len(a.state.Queue) == 0 {
				a.state.QueuePaused = false
			}
			front := idle && a.state.QueuePaused
			a.enqueueLocked(ACPQueuedPrompt{Text: strings.TrimSpace(text.String()), Sender: ACPSender{Kind: ACPSenderUser}}, front)
			if front {
				id := a.state.Queue[0].ID
				a.goLocked(func() { a.drainQueue(id) })
			} else {
				a.goLocked(a.drain)
			}
		}
	}
	a.state.Elicitations = slices.DeleteFunc(a.state.Elicitations, func(q ACPElicitation) bool { return q.ID == e.ID })
	a.recordAnswerLocked(e.ID, key)
	a.changedLocked()
	return nil
}
