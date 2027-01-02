package localruntime

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
)

type claudeTranscriptReader struct {
	entries    []claudeStoredRecord
	byUUID     map[string]int
	activeLeaf string
}

type claudeStoredRecord struct {
	offset int64
	record claudeTranscriptRecord
}

type claudeOrigin struct {
	Kind string `json:"kind"`
}

type claudeTranscriptRecord struct {
	UUID              string       `json:"uuid"`
	ParentUUID        string       `json:"parentUuid"`
	LogicalParentUUID string       `json:"logicalParentUuid"`
	Origin            claudeOrigin `json:"origin"`
	Attachment        struct {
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

func (r claudeTranscriptRecord) parent() string {
	if r.ParentUUID != "" {
		return r.ParentUUID
	}
	return r.LogicalParentUUID
}

func (r claudeTranscriptRecord) isQueuedPrompt() bool {
	if r.Type != "attachment" || r.IsSidechain || r.IsMeta || r.IsCompactSummary {
		return false
	}
	a := r.Attachment
	return a.Type == "queued_command" && !a.IsMeta && (a.Origin == nil || a.Origin.Kind == "human") && a.CommandMode == "prompt"
}

func (r claudeTranscriptRecord) isConversationLeaf() bool {
	if r.IsSidechain || r.IsMeta || r.IsCompactSummary {
		return false
	}
	switch r.Type {
	case "user", "assistant":
		return true
	case "attachment":
		return r.isQueuedPrompt()
	}
	return false
}

// isPrompt reports whether a record is a human prompt (ordinary or queued)
// rather than a tool result or injected meta record.
func (r claudeTranscriptRecord) isPrompt() bool {
	if r.isQueuedPrompt() {
		return true
	}
	if r.Type != "user" || r.IsSidechain || r.IsMeta || r.IsCompactSummary {
		return false
	}
	blocks, _ := claudeBlocks(r.Message.Content)
	for _, block := range blocks {
		if block.Type == "tool_result" {
			return false
		}
	}
	return true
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
// show its user, and subagent records, have no chat entry. When records carry
// uuid/parentUuid links, a /rewind starts a new branch and drops the abandoned
// turns from the transcript.
func (r *claudeTranscriptReader) apply(offset int64, record []byte, transcript *acpMirrorTranscript) {
	var parsed claudeTranscriptRecord
	if json.Unmarshal(record, &parsed, jsontext.AllowInvalidUTF8(true)) != nil || parsed.IsSidechain {
		return
	}
	// Records without a uuid (metadata lines, or fixtures that omit uuids)
	// cannot participate in branching.
	if parsed.UUID == "" {
		if len(r.entries) > 0 {
			r.entries = append(r.entries, claudeStoredRecord{offset: offset, record: parsed})
		}
		applyClaudeRecord(offset, parsed, transcript)
		return
	}
	if r.byUUID == nil {
		r.byUUID = make(map[string]int)
	}
	idx := len(r.entries)
	r.entries = append(r.entries, claudeStoredRecord{offset: offset, record: parsed})
	r.byUUID[parsed.UUID] = idx

	if !parsed.isConversationLeaf() {
		return
	}
	if r.activeLeaf == "" || r.extendsActiveLeaf(parsed) {
		r.activeLeaf = parsed.UUID
		applyClaudeRecord(offset, parsed, transcript)
		return
	}
	r.activeLeaf = parsed.UUID
	r.rebuildActiveBranch(transcript)
}

// extendsActiveLeaf reports whether record continues from r.activeLeaf directly
// or through non-conversation bridge records (such as compact boundaries or
// meta records).
func (r *claudeTranscriptReader) extendsActiveLeaf(record claudeTranscriptRecord) bool {
	seen := make(map[string]struct{})
	for cur := record.parent(); cur != ""; {
		if cur == r.activeLeaf {
			return true
		}
		if _, dup := seen[cur]; dup {
			return false
		}
		seen[cur] = struct{}{}
		idx, ok := r.byUUID[cur]
		if !ok {
			return false
		}
		parent := r.entries[idx].record
		if parent.isConversationLeaf() {
			return false
		}
		cur = parent.parent()
	}
	return false
}

// rebuildActiveBranch computes the active conversation branch ending at
// r.activeLeaf (including sibling tool_use/tool_result branches of each model
// reply in the chain) and replaces the transcript with it.
func (r *claudeTranscriptReader) rebuildActiveBranch(transcript *acpMirrorTranscript) {
	inChain := make(map[string]bool)
	activeReplies := make(map[string]bool)
	for cur := r.activeLeaf; cur != "" && !inChain[cur]; {
		inChain[cur] = true
		idx, ok := r.byUUID[cur]
		if !ok {
			break
		}
		rec := r.entries[idx].record
		if rec.Type == "assistant" && rec.Message.ID != "" {
			activeReplies[rec.Message.ID] = true
		}
		cur = rec.parent()
	}

	// Build parent -> children links and group assistant records by active
	// reply in a single pass so sibling tool branches of an active reply stay
	// in the transcript while branches leading to another reply or an
	// abandoned prompt stay out.
	children := make(map[string][]string, len(r.entries))
	replyRecords := make(map[string][]string, len(activeReplies))
	for _, entry := range r.entries {
		rec := entry.record
		if rec.UUID == "" {
			continue
		}
		if parent := rec.parent(); parent != "" {
			children[parent] = append(children[parent], rec.UUID)
		}
		if rec.Type == "assistant" && activeReplies[rec.Message.ID] {
			replyRecords[rec.Message.ID] = append(replyRecords[rec.Message.ID], rec.UUID)
		}
	}

	active := make(map[string]bool, len(inChain))
	for id := range inChain {
		active[id] = true
	}
	// Seed every assistant record belonging to an active reply (parallel tool
	// calls share message.id) and walk its non-diverging descendants.
	for replyID, seeds := range replyRecords {
		queue := make([]string, 0, len(seeds))
		for _, uuid := range seeds {
			active[uuid] = true
			queue = append(queue, uuid)
		}
		diverges := make(map[string]bool)
		visited := make(map[string]bool)
		var branchDiverges func(uuid string) bool
		branchDiverges = func(uuid string) bool {
			if res, ok := diverges[uuid]; ok {
				return res
			}
			if visited[uuid] {
				return false
			}
			visited[uuid] = true
			idx, ok := r.byUUID[uuid]
			if !ok {
				return false
			}
			rec := r.entries[idx].record
			if rec.Type == "assistant" && rec.Message.ID != "" && rec.Message.ID != replyID {
				diverges[uuid] = true
				return true
			}
			if !inChain[uuid] && rec.isPrompt() {
				diverges[uuid] = true
				return true
			}
			if slices.ContainsFunc(children[uuid], branchDiverges) {
				diverges[uuid] = true
				return true
			}
			diverges[uuid] = false
			return false
		}
		for len(queue) > 0 {
			uuid := queue[0]
			queue = queue[1:]
			for _, child := range children[uuid] {
				if active[child] {
					continue
				}
				idx, ok := r.byUUID[child]
				if !ok {
					continue
				}
				rec := r.entries[idx].record
				if rec.Type == "assistant" && rec.Message.ID != "" && rec.Message.ID != replyID {
					continue
				}
				if !inChain[child] && (rec.isPrompt() || branchDiverges(child)) {
					continue
				}
				active[child] = true
				queue = append(queue, child)
			}
		}
	}

	rebuiltView := &ACP{}
	rebuilt := acpMirrorTranscript{view: rebuiltView}
	for _, entry := range r.entries {
		if entry.record.UUID == "" || active[entry.record.UUID] {
			applyClaudeRecord(entry.offset, entry.record, &rebuilt)
		}
	}
	transcript.view.replaceMessagesLocked(rebuiltView.state.Messages)
}

func applyClaudeRecord(offset int64, parsed claudeTranscriptRecord, transcript *acpMirrorTranscript) {
	if parsed.IsSidechain || parsed.IsMeta || parsed.IsCompactSummary {
		return
	}
	transcript.createdAt = parsed.Timestamp
	switch parsed.Type {
	case "user":
		if parsed.Origin.Kind == "" || parsed.Origin.Kind == "human" {
			applyClaudeUser(offset, parsed.Message.Content, transcript)
		}
	case "attachment":
		if parsed.isQueuedPrompt() {
			applyClaudeUser(offset, parsed.Attachment.Prompt, transcript)
		}
	case "assistant":
		applyClaudeAssistant(offset, parsed.Message.ID, parsed.Message.Content, transcript)
	}
}

func claudeBlocks(content jsontext.Value) ([]claudeContentBlock, string) {
	var text string
	if json.Unmarshal(content, &text, jsontext.AllowInvalidUTF8(true)) == nil {
		return nil, text
	}
	var blocks []claudeContentBlock
	if json.Unmarshal(content, &blocks, jsontext.AllowInvalidUTF8(true)) != nil {
		return nil, ""
	}
	return blocks, ""
}

func applyClaudeUser(offset int64, content jsontext.Value, transcript *acpMirrorTranscript) {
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
	text = claudeUserText(textBuilder.String())
	if text == "" && len(images) == 0 {
		return
	}
	transcript.add(acpTranscriptEntryID(offset, 0), ACPMessage{Role: "user", Text: text, Images: images})
}

func claudeUserText(text string) string {
	switch {
	case strings.HasPrefix(text, "<local-command-stdout>"):
		return ""
	case strings.HasPrefix(text, "<bash-input>") && strings.HasSuffix(text, "</bash-input>"):
		return "!" + strings.TrimSuffix(strings.TrimPrefix(text, "<bash-input>"), "</bash-input>")
	case strings.HasPrefix(text, "<bash-stderr>Command failed: ") && strings.HasSuffix(text, "</bash-stderr>"):
		return strings.TrimSuffix(strings.TrimPrefix(text, "<bash-stderr>"), "</bash-stderr>")
	case strings.HasPrefix(text, "<bash-stdout>") && strings.Contains(text, "</bash-stdout><bash-stderr>") && strings.HasSuffix(text, "</bash-stderr>"):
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
				Status: "in_progress", Kind: claudeToolKind(block.Name),
				RawInput: strings.ToValidUTF8(string(block.Input), "\uFFFD"),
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
	if json.Unmarshal(input, &fields, jsontext.AllowInvalidUTF8(true)) != nil {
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
