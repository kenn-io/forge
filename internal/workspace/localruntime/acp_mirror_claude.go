package localruntime

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
)

type claudeTranscriptReader struct{}

type claudeOrigin struct {
	Kind string `json:"kind"`
}

type claudeTranscriptRecord struct {
	Origin     claudeOrigin `json:"origin"`
	Attachment struct {
		Type        string         `json:"type"`
		CommandMode string         `json:"commandMode"`
		Origin      *claudeOrigin  `json:"origin"`
		IsMeta      bool           `json:"isMeta"`
		Prompt      jsontext.Value `json:"prompt"`
	} `json:"attachment"`
	Type             string `json:"type"`
	Timestamp        string `json:"timestamp"`
	IsMeta           bool   `json:"isMeta"`
	IsSidechain      bool   `json:"isSidechain"`
	IsCompactSummary bool   `json:"isCompactSummary"`
	Message          struct {
		ID      string         `json:"id"`
		Content jsontext.Value `json:"content"`
	} `json:"message"`
}

type claudeContentBlock struct {
	Type      string         `json:"type"`
	Text      string         `json:"text"`
	Thinking  string         `json:"thinking"`
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Input     jsontext.Value `json:"input"`
	ToolUseID string         `json:"tool_use_id"`
	Content   jsontext.Value `json:"content"`
	IsError   bool           `json:"is_error"`
	Source    struct {
		MediaType string `json:"media_type"`
		Data      string `json:"data"`
	} `json:"source"`
}

// apply reads one Claude Code transcript record. Records the agent does not
// show its user, and subagent records, have no chat entry.
func (claudeTranscriptReader) apply(offset int64, record []byte, transcript *acpMirrorTranscript) {
	var parsed claudeTranscriptRecord
	if json.Unmarshal(record, &parsed) != nil || parsed.IsSidechain || parsed.IsMeta || parsed.IsCompactSummary {
		return
	}
	transcript.createdAt = parsed.Timestamp
	switch parsed.Type {
	case "user":
		switch parsed.Origin.Kind {
		case "":
			applyClaudeUser(offset, parsed.Message.Content, "", transcript)
		case "human":
			applyClaudeUser(offset, parsed.Message.Content, "prompt", transcript)
		}
	case "attachment":
		a := parsed.Attachment
		if a.Type == "queued_command" && !a.IsMeta && (a.Origin == nil || a.Origin.Kind == "human") && (a.CommandMode == "prompt" || a.CommandMode == "bash") {
			applyClaudeUser(offset, a.Prompt, a.CommandMode, transcript)
		}
	case "assistant":
		applyClaudeAssistant(offset, parsed.Message.ID, parsed.Message.Content, transcript)
	}
}

func claudeBlocks(content jsontext.Value) ([]claudeContentBlock, string) {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return nil, text
	}
	var blocks []claudeContentBlock
	if json.Unmarshal(content, &blocks) != nil {
		return nil, ""
	}
	return blocks, ""
}

func applyClaudeUser(offset int64, content jsontext.Value, mode string, transcript *acpMirrorTranscript) {
	blocks, text := claudeBlocks(content)
	var textBuilder strings.Builder
	textBuilder.WriteString(text)
	var images []ACPContent
	for _, block := range blocks {
		switch block.Type {
		case "text":
			textBuilder.WriteString(block.Text)
		case "image":
			images = append(images, ACPContent{Type: "image", MimeType: block.Source.MediaType, Data: block.Source.Data})
		case "tool_result":
			transcript.finishTool(block.ToolUseID, block.IsError, claudeToolResultText(block.Content))
		}
	}
	text = textBuilder.String()
	switch mode {
	case "":
		text = claudeUserText(text)
	case "bash":
		if text != "" {
			text = "!" + text
		}
	}
	if text == "" && len(images) == 0 {
		return
	}
	transcript.add(acpTranscriptEntryID(offset, 0), ACPMessage{Role: "user", Text: text, Images: images})
}

// Claude Code stores command wrappers without an origin. Explicit human
// prompts can contain the same tags as literal text.
func claudeUserText(text string) string {
	if strings.HasPrefix(text, "<local-command-stdout>") {
		return ""
	}
	if command, ok := strings.CutPrefix(text, "<bash-input>"); ok {
		if command, ok = strings.CutSuffix(command, "</bash-input>"); ok {
			return "!" + command
		}
	}
	if strings.HasPrefix(text, "<bash-stdout>") && (strings.HasSuffix(text, "</bash-stdout>") || strings.HasSuffix(text, "</bash-stderr>")) ||
		strings.HasPrefix(text, "<bash-stderr>") && strings.HasSuffix(text, "</bash-stderr>") {
		return ""
	}
	name, ok := claudeTagged(text, "command-name")
	if !ok {
		return text
	}
	args, _ := claudeTagged(text, "command-args")
	return strings.TrimSpace(name + " " + args)
}

func claudeTagged(text, tag string) (string, bool) {
	_, after, ok := strings.Cut(text, "<"+tag+">")
	if !ok {
		return "", false
	}
	value, _, ok := strings.Cut(after, "</"+tag+">")
	return value, ok
}

func claudeToolResultText(content jsontext.Value) string {
	blocks, text := claudeBlocks(content)
	var textBuilder strings.Builder
	textBuilder.WriteString(text)
	for _, block := range blocks {
		if block.Type == "text" {
			textBuilder.WriteString(block.Text)
		}
	}
	return textBuilder.String()
}

func applyClaudeAssistant(offset int64, messageID string, content jsontext.Value, transcript *acpMirrorTranscript) {
	blocks, text := claudeBlocks(content)
	if text != "" {
		transcript.add(acpTranscriptEntryID(offset, 0), ACPMessage{Role: "assistant", Text: text, MessageID: messageID})
	}
	for i, block := range blocks {
		id := acpTranscriptEntryID(offset, i)
		switch block.Type {
		case "text":
			if block.Text != "" {
				transcript.add(id, ACPMessage{Role: "assistant", Text: block.Text, MessageID: messageID})
			}
		case "thinking":
			if block.Thinking != "" {
				transcript.add(id, ACPMessage{Role: "thought", Text: block.Thinking, MessageID: messageID})
			}
		case "tool_use":
			transcript.add(id, ACPMessage{
				Role: "tool", Text: claudeToolTitle(block.Name, block.Input), ToolCallID: block.ID,
				Status: "in_progress", Kind: claudeToolKind(block.Name), RawInput: string(block.Input),
				Subagent: block.Name == "Task" || block.Name == "Agent",
			})
		}
	}
}

// claudeToolTitle names a tool call by what it acts on when its input says.
func claudeToolTitle(name string, input jsontext.Value) string {
	var fields struct {
		Description string `json:"description"`
		Command     string `json:"command"`
		FilePath    string `json:"file_path"`
		Pattern     string `json:"pattern"`
		URL         string `json:"url"`
	}
	if json.Unmarshal(input, &fields) != nil {
		return name
	}
	for _, detail := range []string{fields.Description, fields.Command, fields.FilePath, fields.Pattern, fields.URL} {
		if first, _, _ := strings.Cut(detail, "\n"); first != "" {
			return name + " " + first
		}
	}
	return name
}

func claudeToolKind(name string) string {
	switch name {
	case "Bash":
		return "execute"
	case "Read":
		return "read"
	case "Edit", "Write", "NotebookEdit":
		return "edit"
	case "Grep", "Glob":
		return "search"
	case "WebFetch", "WebSearch":
		return "fetch"
	}
	return "other"
}
