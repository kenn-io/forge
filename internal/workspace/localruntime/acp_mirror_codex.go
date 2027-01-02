package localruntime

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type codexTranscriptReader struct{}

type codexTranscriptRecord struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Payload   struct {
		Type string         `json:"type"`
		Item jsontext.Value `json:"item"`
	} `json:"payload"`
}

type codexFileChange struct {
	MovePath string `json:"move_path"`
}

type codexReviewOutput struct {
	Findings           []codexReviewFinding `json:"findings"`
	OverallCorrectness string               `json:"overall_correctness"`
	OverallExplanation string               `json:"overall_explanation"`
}

type codexReviewFinding struct {
	Title        string `json:"title"`
	Body         string `json:"body"`
	CodeLocation struct {
		AbsoluteFilePath string `json:"absolute_file_path"`
		LineRange        struct {
			Start int `json:"start"`
			End   int `json:"end"`
		} `json:"line_range"`
	} `json:"code_location"`
}

type codexItem struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Text    string `json:"text"`
	Content []struct {
		Text string `json:"text"`
	} `json:"content"`
	SummaryText      []string                   `json:"summary_text"`
	Command          []string                   `json:"command"`
	AggregatedOutput string                     `json:"aggregated_output"`
	ExitCode         *int                       `json:"exit_code"`
	Status           string                     `json:"status"`
	Changes          map[string]codexFileChange `json:"changes"`
	Stderr           string                     `json:"stderr"`
	Server           string                     `json:"server"`
	Tool             string                     `json:"tool"`
	Arguments        jsontext.Value             `json:"arguments"`
	Result           jsontext.Value             `json:"result"`
	Query            string                     `json:"query"`
	Path             string                     `json:"path"`
	RevisedPrompt    string                     `json:"revised_prompt"`
	SavedPath        string                     `json:"saved_path"`
	ReviewOutput     *codexReviewOutput         `json:"review_output"`
}

func (item codexItem) text() string {
	parts := make([]string, 0, len(item.Content))
	for _, part := range item.Content {
		parts = append(parts, part.Text)
	}
	return strings.Join(parts, "")
}

func (r *codexReviewOutput) markdown() string {
	if r == nil {
		return ""
	}
	var sections []string
	correctness := strings.TrimSpace(r.OverallCorrectness)
	explanation := strings.TrimSpace(r.OverallExplanation)
	if correctness != "" {
		sections = append(sections, correctness)
	}
	if explanation != "" && explanation != correctness {
		sections = append(sections, explanation)
	}
	for _, finding := range r.Findings {
		var parts []string
		title := strings.TrimSpace(finding.Title)
		loc := finding.CodeLocation.AbsoluteFilePath
		if loc != "" && finding.CodeLocation.LineRange.Start > 0 {
			if finding.CodeLocation.LineRange.End > finding.CodeLocation.LineRange.Start {
				loc = fmt.Sprintf("%s:%d-%d", loc, finding.CodeLocation.LineRange.Start, finding.CodeLocation.LineRange.End)
			} else {
				loc = fmt.Sprintf("%s:%d", loc, finding.CodeLocation.LineRange.Start)
			}
		}
		switch {
		case title != "" && loc != "":
			parts = append(parts, fmt.Sprintf("- **%s** (`%s`)", title, loc))
		case title != "":
			parts = append(parts, fmt.Sprintf("- **%s**", title))
		case loc != "":
			parts = append(parts, fmt.Sprintf("- `%s`", loc))
		}
		if body := strings.TrimSpace(finding.Body); body != "" {
			if len(parts) > 0 {
				parts = append(parts, "  "+body)
			} else {
				parts = append(parts, "- "+body)
			}
		}
		if len(parts) > 0 {
			sections = append(sections, strings.Join(parts, "\n"))
		}
	}
	return strings.Join(sections, "\n\n")
}

// apply reads one Codex rollout record. Finished items are the rollout's
// conversation; its other records repeat them for the model with injected
// context mixed in, so a tool call appears once it finishes.
func (codexTranscriptReader) apply(offset int64, record []byte, transcript *acpMirrorTranscript) {
	var parsed codexTranscriptRecord
	if json.Unmarshal(record, &parsed, jsontext.AllowInvalidUTF8(true)) != nil || parsed.Type != "event_msg" ||
		parsed.Payload.Type != "item_completed" || len(parsed.Payload.Item) == 0 || string(parsed.Payload.Item) == "null" {
		return
	}
	var header struct {
		Type   string `json:"type"`
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if json.Unmarshal(parsed.Payload.Item, &header, jsontext.AllowInvalidUTF8(true)) != nil || header.Type == "" {
		return
	}
	transcript.createdAt = parsed.Timestamp
	id := acpTranscriptEntryID(offset, 0)
	addRawItem := func() {
		status := "completed"
		if header.Status == "failed" || header.Status == "declined" {
			status = "failed"
		}
		transcript.add(id, ACPMessage{
			Role: "tool", Text: header.Type, ToolCallID: header.ID, Status: status, Kind: "other",
			RawOutput: strings.ToValidUTF8(string(parsed.Payload.Item), "\uFFFD"),
		})
	}
	switch header.Type {
	case "ContextCompaction", "HookPrompt":
		// Internal housekeeping and injected hook prompts are not shown.
		return
	case "UserMessage", "AgentMessage", "Plan", "Reasoning", "CommandExecution",
		"FileChange", "McpToolCall", "WebSearch", "ImageView", "ImageGeneration",
		"ExitedReviewMode":
	default:
		addRawItem()
		return
	}
	var item codexItem
	if json.Unmarshal(parsed.Payload.Item, &item, jsontext.AllowInvalidUTF8(true)) != nil {
		addRawItem()
		return
	}
	switch item.Type {
	case "UserMessage":
		transcript.add(id, ACPMessage{Role: "user", Text: item.text()})
	case "AgentMessage":
		transcript.add(id, ACPMessage{Role: "assistant", Text: item.text(), MessageID: item.ID})
	case "Plan":
		if item.Text != "" {
			transcript.add(id, ACPMessage{Role: "assistant", Text: item.Text, MessageID: item.ID})
		}
	case "Reasoning":
		if summary := strings.Join(item.SummaryText, "\n\n"); summary != "" {
			transcript.add(id, ACPMessage{Role: "thought", Text: summary, MessageID: item.ID})
		}
	case "CommandExecution":
		command := ""
		if len(item.Command) > 0 {
			command = item.Command[len(item.Command)-1]
		}
		failed := item.Status == "failed" || item.Status == "declined" || (item.ExitCode != nil && *item.ExitCode != 0)
		transcript.add(id, ACPMessage{Role: "tool", Text: command, ToolCallID: item.ID, Status: "in_progress", Kind: "execute"})
		transcript.finishTool(item.ID, failed, item.AggregatedOutput)
	case "FileChange":
		paths := slices.Sorted(maps.Keys(item.Changes))
		for i, path := range paths {
			if dest := item.Changes[path].MovePath; dest != "" {
				paths[i] += " → " + dest
			}
		}
		title := "Edit " + strings.Join(paths, ", ")
		transcript.add(id, ACPMessage{Role: "tool", Text: title, ToolCallID: item.ID, Status: "in_progress", Kind: "edit"})
		transcript.finishTool(item.ID, item.Status == "failed" || item.Status == "declined", item.Stderr)
	case "McpToolCall":
		transcript.add(id, ACPMessage{
			Role: "tool", Text: item.Server + " " + item.Tool, ToolCallID: item.ID, Status: "in_progress",
			Kind: "other", RawInput: strings.ToValidUTF8(string(item.Arguments), "\uFFFD"),
			RawOutput: strings.ToValidUTF8(string(item.Result), "\uFFFD"),
		})
		transcript.finishTool(item.ID, item.Status == "failed", "")
	case "WebSearch":
		title := "Web search"
		if query := strings.TrimSpace(item.Query); query != "" {
			title += " " + query
		}
		transcript.add(id, ACPMessage{Role: "tool", Text: title, ToolCallID: item.ID, Status: "completed", Kind: "fetch"})
	case "ImageView":
		title := "View image"
		if path := strings.TrimSpace(item.Path); path != "" {
			title += " " + path
		}
		transcript.add(id, ACPMessage{Role: "tool", Text: title, ToolCallID: item.ID, Status: "completed", Kind: "read"})
	case "ImageGeneration":
		title := "Generate image"
		if path := strings.TrimSpace(item.SavedPath); path != "" {
			title += " " + path
		} else if first, _, _ := strings.Cut(strings.TrimSpace(item.RevisedPrompt), "\n"); first != "" {
			title += " " + first
		}
		status := "completed"
		if item.Status == "failed" {
			status = "failed"
		}
		transcript.add(id, ACPMessage{Role: "tool", Text: title, ToolCallID: item.ID, Status: status, Kind: "other"})
	case "ExitedReviewMode":
		if text := item.ReviewOutput.markdown(); text != "" {
			transcript.add(id, ACPMessage{Role: "assistant", Text: text, MessageID: item.ID})
		} else {
			addRawItem()
		}
	}
}
