package localruntime

import (
	"cmp"
	"container/list"
	"crypto/rand"
	"encoding/json/v2"
	"reflect"
	"slices"
)

// Each entry appears once, at its latest publication. Updating it moves that
// entry to the back without retaining earlier copies of potentially large output.
type acpMessagePosition struct{ index int }

func (a *ACP) initializeMessagesLocked() {
	if a.messageIndex != nil {
		return
	}
	a.messageIndex = make(map[string]*list.Element)
	for i := range a.state.Messages {
		a.messageCursor = max(a.messageCursor, a.state.Messages[i].Version)
	}
	order := make([]int, len(a.state.Messages))
	for i := range a.state.Messages {
		message := &a.state.Messages[i]
		if message.ID == "" {
			message.ID = rand.Text()
		}
		if i > 0 {
			message.PreviousID = a.state.Messages[i-1].ID
		} else {
			message.PreviousID = ""
		}
		if message.Version == 0 {
			a.messageCursor++
			message.Version = a.messageCursor
		}
		order[i] = i
	}
	slices.SortFunc(order, func(i, j int) int { return cmp.Compare(a.state.Messages[i].Version, a.state.Messages[j].Version) })
	for _, i := range order {
		a.messageIndex[a.state.Messages[i].ID] = a.messageChanges.PushBack(&acpMessagePosition{index: i})
	}
}

func (a *ACP) publishMessageLocked(index int) {
	a.initializeMessagesLocked()
	a.messageCursor++
	message := &a.state.Messages[index]
	message.Version = a.messageCursor
	a.messageChanges.MoveToBack(a.messageIndex[message.ID])
}

func (a *ACP) insertMessageLocked(index int, message ACPMessage) {
	a.initializeMessagesLocked()
	if message.ID == "" {
		message.ID = rand.Text()
	}
	if index > 0 {
		message.PreviousID = a.state.Messages[index-1].ID
	}
	a.state.Messages = slices.Insert(a.state.Messages, index, message)
	a.messageIndex[message.ID] = a.messageChanges.PushBack(&acpMessagePosition{index: index})
	for i := index + 1; i < len(a.state.Messages); i++ {
		entry := a.messageIndex[a.state.Messages[i].ID]
		if entry == nil {
			panic("ACP transcript entry is missing its change index")
		}
		entry.Value.(*acpMessagePosition).index = i
	}
	a.publishMessageLocked(index)
	if index+1 < len(a.state.Messages) {
		a.state.Messages[index+1].PreviousID = message.ID
		a.publishMessageLocked(index + 1)
	}
}

// replaceMessagesLocked replaces the transcript with next, keeping the
// unchanged prefix's versions intact and recording a reset when any earlier
// entry is removed so incremental readers reload their window cleanly.
func (a *ACP) replaceMessagesLocked(next []ACPMessage) {
	a.initializeMessagesLocked()
	common := 0
	for common < len(a.state.Messages) && common < len(next) && a.state.Messages[common].ID == next[common].ID {
		common++
	}
	removed := common < len(a.state.Messages)
	for i := range common {
		prev, cur := a.state.Messages[i], next[i]
		prev.Version, prev.PreviousID = 0, ""
		cur.Version, cur.PreviousID = 0, ""
		if !reflect.DeepEqual(prev, cur) {
			next[i].Version = a.state.Messages[i].Version
			next[i].PreviousID = a.state.Messages[i].PreviousID
			a.state.Messages[i] = next[i]
			a.publishMessageLocked(i)
		}
	}
	if removed {
		for i := common; i < len(a.state.Messages); i++ {
			id := a.state.Messages[i].ID
			if elem, ok := a.messageIndex[id]; ok {
				a.messageChanges.Remove(elem)
				delete(a.messageIndex, id)
			}
		}
		a.state.Messages = slices.Delete(a.state.Messages, common, len(a.state.Messages))
	}
	for i := common; i < len(next); i++ {
		msg := next[i]
		msg.Version = 0
		msg.PreviousID = ""
		a.insertMessageLocked(len(a.state.Messages), msg)
	}
	if removed {
		a.messageCursor++
		a.messageReset = a.messageCursor
	}
}

// lastTurnLocked returns the latest turn's first entry, or -1 for unmarked history.
func (a *ACP) lastTurnLocked() int {
	for i, message := range slices.Backward(a.state.Messages) {
		if message.Turn != nil {
			return i
		}
	}
	return -1
}

// outputOpensTurnLocked separates idle output from a turn with a known outcome.
func (a *ACP) outputOpensTurnLocked() bool {
	if a.state.Busy || a.promptIndex != nil || a.takeoverPending {
		return false
	}
	first := a.lastTurnLocked()
	return first >= 0 && *a.state.Messages[first].Turn != (ACPTurn{})
}

// firstChangeAfterLocked returns the oldest change entry that may be newer
// than after; callers skip entries at or below it. Walking backwards stops at
// unchanged history. A coalesced old tool edit is at the tail, so finding it
// does not scan the rest of the transcript.
func (a *ACP) firstChangeAfterLocked(after uint64) *list.Element {
	first := a.messageChanges.Back()
	for first != nil && a.state.Messages[first.Value.(*acpMessagePosition).index].Version > after {
		previous := first.Prev()
		if previous == nil || a.state.Messages[previous.Value.(*acpMessagePosition).index].Version <= after {
			break
		}
		first = previous
	}
	return first
}

// ACPChanges carries latest versions, not positional replacements. More keeps
// a client reading even when the agent has exited while this batch was pending.
type ACPChanges struct {
	ACPState
	More bool `json:"more"`
}

// ACPBatch owns its encoded frame so RPC and websocket writers never access
// mutable message or metadata slices after the owner lock is released.
type ACPBatch struct {
	Data          []byte
	MessageCursor uint64
	More          bool
}

func encodeACPBatch(state ACPState, more bool) (ACPBatch, error) {
	// Match snapshots: form fields use property order, so metadata-only
	// updates must not reshuffle an unchanged schema.
	data, err := json.Marshal(struct {
		Updates ACPChanges `json:"updates"`
	}{ACPChanges{ACPState: state, More: more}}, json.Deterministic(true))
	return ACPBatch{Data: data, MessageCursor: state.MessageCursor, More: more}, err
}

// Updates sizes and encodes its batch without mu: a large tool output takes
// long enough to encode that the agent's updates would queue up behind it.
func (a *ACP) Updates(after uint64) (ACPBatch, error) {
	state, changed, cursor, reset := a.copyChanges(after)
	if reset {
		data, err := json.Marshal(state, json.Deterministic(true))
		return ACPBatch{Data: data, MessageCursor: cursor, More: false}, err
	}
	bytes := 2
	for _, message := range changed {
		data, err := json.Marshal(message)
		if err != nil {
			return ACPBatch{}, err
		}
		if len(state.Messages) > 0 && bytes+len(data)+1 > acpMessageBatchBytes {
			return encodeACPBatch(state, true)
		}
		bytes += len(data) + 1
		state.Messages = append(state.Messages, message)
		state.MessageCursor = message.Version
	}
	state.MessageCursor = cursor
	return encodeACPBatch(state, false)
}

func clonePublishedState(state ACPState) ACPState {
	state.Elicitations = slices.Clone(state.Elicitations)
	state.Queue = slices.Clone(state.Queue)
	state.Steers = slices.Clone(state.Steers)
	state.Turns = slices.Clone(state.Turns)
	state.Withdrawn = slices.Clone(state.Withdrawn)
	state.Uncertain = slices.Clone(state.Uncertain)
	state.Notices = slices.Clone(state.Notices)
	if state.Messages != nil {
		messages := slices.Clone(state.Messages)
		for i := range messages {
			messages[i].ToolContent = slices.Clone(messages[i].ToolContent)
			messages[i].Locations = slices.Clone(messages[i].Locations)
			messages[i].Images = slices.Clone(messages[i].Images)
		}
		state.Messages = messages
	}
	return state
}

// copyChanges returns the published metadata, the published messages changed
// since after, the current cursor, and whether a transcript reset requires a
// full snapshot frame. Nothing it returns changes once mu is released, so it
// clones whatever is edited in place.
func (a *ACP) copyChanges(after uint64) (ACPState, []ACPMessage, uint64, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.messageReset > after {
		state := clonePublishedState(a.publishedStateLocked())
		return state, nil, state.MessageCursor, true
	}
	state := clonePublishedState(a.publishedMetadataLocked())
	state.MessageCursor = after
	var changed []ACPMessage
	for entry := a.firstChangeAfterLocked(after); entry != nil; entry = entry.Next() {
		index := entry.Value.(*acpMessagePosition).index
		// The last message is left out while all of its text is held.
		if a.state.Messages[index].Version <= after || index >= state.MessageCount {
			continue
		}
		message := a.publishedMessageLocked(index)
		message.ToolContent = slices.Clone(message.ToolContent)
		message.Locations = slices.Clone(message.Locations)
		message.Images = slices.Clone(message.Images)
		changed = append(changed, message)
	}
	return state, changed, a.messageCursor, false
}
