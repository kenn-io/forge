package localruntime

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func savedBytes(t *testing.T, recordPath string) int64 {
	t.Helper()
	var total int64
	for _, path := range []string{recordPath, acpJournalPath(recordPath)} {
		info, err := os.Stat(path)
		if os.IsNotExist(err) {
			continue
		}
		require.NoError(t, err)
		total += info.Size()
	}
	return total
}

func savedToolStatuses(t *testing.T, recordPath string) map[string]string {
	t.Helper()
	statuses := map[string]string{}
	for _, message := range readSavedSession(t, recordPath).State.Messages {
		if message.ToolCallID != "" {
			statuses[message.ToolCallID] = message.Status
		}
	}
	return statuses
}

// waitQueuedSave waits for a session update's background save while a turn,
// which waitBackground would also wait for, is still running.
func waitQueuedSave(t *testing.T, agent *ACP) {
	t.Helper()
	require.Eventually(t, func() bool {
		agent.persistMu.Lock()
		defer agent.persistMu.Unlock()
		agent.mu.Lock()
		defer agent.mu.Unlock()
		return !agent.saveQueued
	}, 2*time.Second, 5*time.Millisecond)
}

// Saving a tool update in a long chat writes the update, not the transcript.
// A chat that had read large tool output used to rewrite all of it on every
// update and saturate the disk.
func TestACPSaveWritesWhatChangedNotTheTranscript(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		recordPath := filepath.Join(t.TempDir(), "session.json")
		agent, peer := newScriptedACP(t)
		agent.recordPath = recordPath
		require.NoError(t, agent.Prompt("work", ACPSender{Kind: ACPSenderUser}))
		acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
			ToolCallId: "big", Title: string(bytes.Repeat([]byte("x"), 4<<20)),
		}})
		// The journal now outgrows the snapshot, so this save folds it in.
		acpToolStatus(t, agent, "big", acpsdk.ToolCallStatusCompleted)
		synctest.Wait()
		before := savedBytes(t, agent.recordPath)

		for _, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
			acpToolCall(t, agent, id, acpsdk.ToolCallStatusInProgress)
			acpToolStatus(t, agent, id, acpsdk.ToolCallStatusCompleted)
			synctest.Wait()
		}
		data, err := os.ReadFile(agent.recordPath)
		require.NoError(t, err)
		var snapshot acpSavedSession
		require.NoError(t, json.Unmarshal(data, &snapshot))
		for _, message := range snapshot.State.Messages {
			assert.NotEqual(t, "h", message.ToolCallID, "small updates do not rewrite the four-megabyte snapshot")
		}
		assert.Less(t, savedBytes(t, agent.recordPath)-before, int64(64<<10),
			"sixteen small updates to a four-megabyte chat append kilobytes")

		statuses := savedToolStatuses(t, agent.recordPath)
		assert.Len(t, statuses, 9)
		assert.Equal(t, "completed", statuses["h"], "the latest version of each entry is saved")
		peer.endTurn(acpsdk.StopReasonEndTurn)
		synctest.Wait()
	})
}

// The saved transcript reads back exactly as the chat holds it, and the
// journal is folded into a new snapshot once it outgrows the old one.
func TestACPSavedChatReadsBackAfterJournalAndCompaction(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		recordPath := filepath.Join(t.TempDir(), "session.json")
		agent, peer := newScriptedACP(t)
		agent.recordPath = recordPath
		require.NoError(t, agent.Prompt("work", ACPSender{Kind: ACPSenderUser}))
		output := string(bytes.Repeat([]byte("y"), 300<<10))
		for _, id := range []string{"one", "two", "three", "four", "five"} {
			acpUpdate(t, agent, acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{ToolCallId: acpsdk.ToolCallId(id), Title: id + output}})
			acpToolStatus(t, agent, id, acpsdk.ToolCallStatusCompleted)
		}
		acpText(t, agent, "All done.")
		peer.endTurn(acpsdk.StopReasonEndTurn)
		synctest.Wait()

		journal, err := os.Stat(acpJournalPath(agent.recordPath))
		if err == nil {
			assert.Less(t, journal.Size(), int64(1<<20), "a journal past its threshold was folded into a snapshot")
		} else {
			require.ErrorIs(t, err, os.ErrNotExist)
		}
		// Saving round-trips through JSON, which keeps no difference between
		// an empty and an absent list, so compare the encodings.
		agent.mu.Lock()
		want, err := json.Marshal(agent.state.Messages)
		agent.mu.Unlock()
		require.NoError(t, err)
		got, err := json.Marshal(readSavedSession(t, agent.recordPath).State.Messages)
		require.NoError(t, err)
		assert.True(t, bytes.Equal(want, got), "the saved transcript reads back as the chat holds it")
	})
}

// A failed append can leave a partial record that hides every record after
// it, so the save after a failure writes a full snapshot instead.
func TestACPSaveAfterAFailedAppendKeepsEverything(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		recordPath := filepath.Join(t.TempDir(), "session.json")
		agent, peer := newScriptedACP(t)
		agent.recordPath = recordPath
		require.NoError(t, agent.Prompt("work", ACPSender{Kind: ACPSenderUser}))
		// One append succeeds, so the failing one appends to a started
		// journal rather than starting it over.
		acpToolCall(t, agent, "saved", acpsdk.ToolCallStatusCompleted)
		synctest.Wait()
		journal := acpJournalPath(agent.recordPath)
		require.FileExists(t, journal)
		// A directory where the journal goes makes the next append fail;
		// it then leaves the partial record an interrupted write would.
		require.NoError(t, os.Remove(journal))
		require.NoError(t, os.Mkdir(journal, 0o700))
		acpToolCall(t, agent, "lost-append", acpsdk.ToolCallStatusCompleted)
		synctest.Wait()
		require.NoError(t, os.Remove(journal))
		require.NoError(t, os.WriteFile(journal, []byte(`{"Base":"`), 0o600))
		acpToolCall(t, agent, "next", acpsdk.ToolCallStatusCompleted)
		synctest.Wait()

		statuses := savedToolStatuses(t, agent.recordPath)
		assert.Contains(t, statuses, "saved")
		assert.Contains(t, statuses, "lost-append")
		assert.Contains(t, statuses, "next")
		peer.endTurn(acpsdk.StopReasonEndTurn)
		synctest.Wait()
	})
}

// Removing the old journal is cleanup: once the new snapshot is published
// the save has happened, even when the removal fails.
func TestACPSnapshotSaveSucceedsWhenTheOldJournalStays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		recordPath := filepath.Join(t.TempDir(), "session.json")
		agent, _ := newScriptedACP(t)
		agent.recordPath = recordPath
		journal := acpJournalPath(agent.recordPath)
		require.NoError(t, os.Mkdir(journal, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(journal, "keep"), nil, 0o600))

		err := agent.persist()
		require.NoError(t, err)
		data, err := os.ReadFile(agent.recordPath)
		require.NoError(t, err)
		var snapshot acpSavedSession
		require.NoError(t, json.Unmarshal(data, &snapshot), "the snapshot was published")
		assert.NotEmpty(t, snapshot.Base)
	})
}

// A journal a failed removal left behind can end in a partial record. Saves
// after the new snapshot replace it rather than append behind that record.
func TestACPSavesAfterASnapshotReplaceAnOldJournal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		recordPath := filepath.Join(t.TempDir(), "session.json")
		agent, peer := newScriptedACP(t)
		agent.recordPath = recordPath
		require.NoError(t, agent.Prompt("work", ACPSender{Kind: ACPSenderUser}))
		// The state a snapshot whose journal removal failed leaves behind.
		stale, err := json.Marshal(acpJournalRecord{Base: "old"})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(acpJournalPath(agent.recordPath), append(append(stale, '\n'), `{"Base":"`...), 0o600))

		acpToolCall(t, agent, "first", acpsdk.ToolCallStatusCompleted)
		acpToolCall(t, agent, "second", acpsdk.ToolCallStatusCompleted)
		synctest.Wait()
		statuses := savedToolStatuses(t, agent.recordPath)
		assert.Contains(t, statuses, "first")
		assert.Contains(t, statuses, "second")
		peer.endTurn(acpsdk.StopReasonEndTurn)
		synctest.Wait()
	})
}

// An entry inserted before another reads back in its place, though the
// journal records it after the entry it precedes.
func TestACPJournalRestoresInsertedEntriesInPlace(t *testing.T) {
	saved := acpSavedSession{Base: "snapshot", State: ACPState{Messages: []ACPMessage{
		{ID: "a", Version: 1, Text: "a"},
		{ID: "b", PreviousID: "a", Version: 2, Text: "b"},
	}}}
	record := acpJournalRecord{Base: "snapshot", Messages: []ACPMessage{
		{ID: "b", PreviousID: "c", Version: 4, Text: "b"},
		{ID: "c", PreviousID: "a", Version: 3, Text: "c"},
	}}
	line, err := json.Marshal(record)
	require.NoError(t, err)
	applyACPJournal(&saved, append(line, '\n'))
	var order []string
	for _, message := range saved.State.Messages {
		order = append(order, message.ID)
	}
	assert.Equal(t, []string{"a", "c", "b"}, order)
}

// A crash can leave journal records of an older snapshot, when it struck
// between writing a snapshot and removing the journal, or a half-written last
// record. Neither changes the saved chat.
func TestACPJournalSkipsWhatACrashLeftBehind(t *testing.T) {
	saved := acpSavedSession{Base: "new", State: ACPState{Messages: []ACPMessage{{ID: "a", Version: 5, Text: "current"}}}}
	stale, err := json.Marshal(acpJournalRecord{Base: "old", Messages: []ACPMessage{{ID: "a", Version: 2, Text: "stale"}}})
	require.NoError(t, err)
	current, err := json.Marshal(acpJournalRecord{Base: "new", Messages: []ACPMessage{{ID: "b", PreviousID: "a", Version: 6, Text: "kept"}}})
	require.NoError(t, err)
	torn, err := json.Marshal(acpJournalRecord{Base: "new", Messages: []ACPMessage{{ID: "c", PreviousID: "b", Version: 7, Text: "torn"}}})
	require.NoError(t, err)
	journal := string(stale) + "\n" + string(current) + "\n" + string(torn[:len(torn)/2])

	applyACPJournal(&saved, []byte(journal))
	var texts []string
	for _, message := range saved.State.Messages {
		texts = append(texts, message.Text)
	}
	assert.Equal(t, []string{"current", "kept"}, texts)
}

// Disk persistence must not hold a.mu: a slow journal write or snapshot
// compaction during streaming must never block RequestPermission or Updates.
func TestACPRequestPermissionAndUpdatesDoNotWaitOnPersistWrite(t *testing.T) {
	recordPath := filepath.Join(t.TempDir(), "session.json")
	agent, peer := newScriptedACP(t)
	agent.recordPath = recordPath
	require.NoError(t, agent.Prompt("work", ACPSender{Kind: ACPSenderUser}))

	initial, err := agent.Updates(0)
	require.NoError(t, err)
	cursor := initial.MessageCursor

	writeStarted := make(chan struct{})
	releaseWrite := make(chan struct{})
	var blocked atomic.Bool
	agent.beforePersistWrite = func() {
		if blocked.CompareAndSwap(false, true) {
			close(writeStarted)
			<-releaseWrite
		}
	}

	updateDone := make(chan error, 1)
	go func() {
		updateDone <- agent.SessionUpdate(t.Context(), acpsdk.SessionNotification{
			SessionId: acpsdk.SessionId(agent.sessionID),
			Update: acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
				ToolCallId: "edit", Title: "Update workspace file", Status: acpsdk.ToolCallStatusPending,
			}},
		})
	}()
	select {
	case <-writeStarted:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "timed out waiting for SessionUpdate to enter disk write")
	}

	title := "Update workspace file"
	permDone := make(chan acpsdk.RequestPermissionResponse, 1)
	go func() {
		resp, reqErr := agent.RequestPermission(t.Context(), acpsdk.RequestPermissionRequest{
			SessionId: acpsdk.SessionId(agent.sessionID),
			ToolCall:  acpsdk.ToolCallUpdate{ToolCallId: "edit", Title: &title},
			Options:   []acpsdk.PermissionOption{{OptionId: "allow", Name: "Allow once", Kind: acpsdk.PermissionOptionKindAllowOnce}},
		})
		assert.NoError(t, reqErr)
		permDone <- resp
	}()

	var permID string
	require.Eventually(t, func() bool {
		batch, batchErr := agent.Updates(cursor)
		if batchErr != nil {
			return false
		}
		var frame struct {
			Updates ACPChanges `json:"updates"`
		}
		if json.Unmarshal(batch.Data, &frame) != nil {
			return false
		}
		if len(frame.Updates.Permissions) == 1 && frame.Updates.Permissions[0].Options[0].Name == "Allow once" {
			permID = frame.Updates.Permissions[0].ID
			return true
		}
		return false
	}, 2*time.Second, 5*time.Millisecond, "RequestPermission and Updates must not block on a slow disk persist")

	answerDone := make(chan error, 1)
	go func() {
		answerDone <- agent.Command(ACPCommand{Type: "permission", ID: permID, OptionID: "allow"})
	}()
	select {
	case resp := <-permDone:
		require.NotNil(t, resp.Outcome.Selected)
		assert.Equal(t, acpsdk.PermissionOptionId("allow"), resp.Outcome.Selected.OptionId)
	case <-time.After(2 * time.Second):
		require.FailNow(t, "permission response blocked on in-flight disk persist")
	}

	close(releaseWrite)
	require.NoError(t, <-updateDone)
	require.NoError(t, <-answerDone)
	peer.endTurn(acpsdk.StopReasonEndTurn)
	require.Eventually(t, func() bool { return !publishedACPState(t, agent).Busy }, 2*time.Second, 5*time.Millisecond)
	assert.Equal(t, "pending", savedToolStatuses(t, agent.recordPath)["edit"])
}

// Saving Sending with Busy already set keeps metadata stable until Sending is
// cleared, so an early SessionUpdate appends only its own entry instead of
// rewriting a large Sending prompt into the journal.
func TestACPSessionUpdateDuringSendingDoesNotRewriteSendingPayload(t *testing.T) {
	recordPath := filepath.Join(t.TempDir(), "session.json")
	agent, peer := newScriptedACP(t)
	agent.recordPath = recordPath
	require.NoError(t, agent.Prompt("seed", ACPSender{Kind: ACPSenderUser}))
	peer.endTurn(acpsdk.StopReasonEndTurn)
	require.Eventually(t, func() bool { return !publishedACPState(t, agent).Busy }, 2*time.Second, 5*time.Millisecond)

	var beforeUpdate, afterUpdate int64
	agent.beforePromptWrite = func() {
		agent.beforePromptWrite = nil
		beforeUpdate = savedBytes(t, agent.recordPath)
		acpText(t, agent, "Working now.\n\n")
		waitQueuedSave(t, agent)
		afterUpdate = savedBytes(t, agent.recordPath)
	}

	large := strings.Repeat(`"`, 256<<10)
	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", ID: "large-sub", Text: large}))
	assert.Less(t, afterUpdate-beforeUpdate, int64(16<<10),
		"SessionUpdate while Sending is set must not re-journal the 512 KiB Sending payload")

	peer.endTurn(acpsdk.StopReasonEndTurn)
	require.Eventually(t, func() bool { return !publishedACPState(t, agent).Busy }, 2*time.Second, 5*time.Millisecond)
}

func TestACPCommandOutputAfterDisconnect(t *testing.T) {
	agent := newDetachedACP(t)
	agent.recordPath = filepath.Join(t.TempDir(), "session.json")
	acpToolCall(t, agent, "cmd", acpsdk.ToolCallStatusInProgress)
	require.NoError(t, agent.waitBackground(t.Context()))
	agent.mu.Lock()
	agent.stopped = true
	agent.state.Connected = false
	agent.mu.Unlock()
	require.NoError(t, agent.persist())

	// The SDK can drain accepted notifications after the disconnect save.
	acpUpdate(t, agent, commandOutputDelta("last\n"))
	saved, err := readACPSaved(agent.recordPath)
	require.NoError(t, err)
	require.Len(t, saved.State.Messages[0].ToolContent, 1)
	require.Equal(t, "last\n", saved.State.Messages[0].ToolContent[0].Output)
}

func TestACPUpdatesDoNotWaitForDisk(t *testing.T) {
	completed := acpsdk.ToolCallStatusCompleted
	text := acpsdk.SessionUpdate{AgentMessageChunk: &acpsdk.SessionUpdateAgentMessageChunk{Content: acpsdk.TextBlock("Done.\n\n")}}
	steps := acpsdk.SessionUpdate{ToolCall: &acpsdk.SessionUpdateToolCall{
		ToolCallId: "steps", Title: "Run update_steps",
		RawInput: map[string]any{"steps": []any{map[string]any{"title": "Test"}}},
	}}
	idle := acpsdk.SessionUpdate{SessionInfoUpdate: &acpsdk.SessionSessionInfoUpdate{
		Meta: map[string]any{"codex": map[string]any{"threadStatus": map[string]any{"type": "idle"}}},
	}}
	path := filepath.Join(t.TempDir(), "session.json")
	agent := newDetachedACP(t)
	agent.recordPath = path
	// An external turn whose prompt finished ends, and is saved, on idle.
	agent.state.Busy = true
	agent.threadStatus = "active"
	agent.external = &acpExternalTurn{promptDone: true}

	// Keep the writer busy while the SDK delivers consecutive updates.
	agent.persistMu.Lock()
	done := make(chan error, 1)
	go func() {
		for _, update := range []acpsdk.SessionUpdate{
			{ToolCall: &acpsdk.SessionUpdateToolCall{ToolCallId: "cmd", Title: "go test", Status: acpsdk.ToolCallStatusInProgress}},
			commandOutputDelta("first\n"),
			commandOutputDelta("last\n"),
			{ToolCallUpdate: &acpsdk.SessionToolCallUpdate{ToolCallId: "cmd", Status: &completed}},
			text, steps, idle,
		} {
			err := agent.SessionUpdate(t.Context(), acpsdk.SessionNotification{SessionId: "session", Update: update})
			if err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		agent.persistMu.Unlock()
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		agent.persistMu.Unlock()
		<-done
		require.FailNow(t, "an update blocked behind a disk write")
	}
	require.NoError(t, agent.waitBackground(t.Context()))
	saved, err := readACPSaved(path)
	require.NoError(t, err)
	require.Len(t, saved.State.Messages, 2)
	assert.Equal(t, "completed", saved.State.Messages[0].Status)
	assert.Equal(t, "first\nlast\n", saved.State.Messages[0].ToolContent[0].Output)
	assert.Equal(t, "Done.\n\n", saved.State.Messages[1].Text)
	assert.Len(t, saved.State.Plan, 1)
	assert.False(t, saved.State.Busy, "the ended turn is saved")
}

// lockProbe reports whether the chat lock is free while it is being encoded.
type lockProbe struct {
	mu   *sync.Mutex
	free *bool
}

func (p lockProbe) MarshalJSON() ([]byte, error) {
	if p.mu.TryLock() {
		*p.free = true
		p.mu.Unlock()
	}
	return []byte("{}"), nil
}

// Encoding a large tool output must not hold up the agent's next update.
func TestACPUpdatesEncodeWithoutTheChatLock(t *testing.T) {
	agent := newDetachedACP(t)
	acpToolCall(t, agent, "cmd", acpsdk.ToolCallStatusInProgress)
	free := false
	agent.mu.Lock()
	agent.state.Elicitations = []ACPElicitation{{ID: "e", Schema: ACPElicitationSchema{
		Properties: map[string]any{"probe": lockProbe{mu: &agent.mu, free: &free}},
	}}}
	agent.mu.Unlock()

	_, err := agent.Updates(0)
	require.NoError(t, err)
	assert.True(t, free, "the batch was encoded while holding the chat lock")
}

type encodingProbe chan struct{}

func (p encodingProbe) MarshalJSON() ([]byte, error) {
	close(p)
	return []byte("{}"), nil
}

// Updates reads Sending after encoding elicitations, while the writer can reset the turn allowance.
func TestACPUpdatesWhileSendingPrompt(t *testing.T) {
	agent, peer := newScriptedACP(t)
	entered := make(encodingProbe)
	done := make(chan error, 1)
	agent.mu.Lock()
	agent.state.Elicitations = []ACPElicitation{{ID: "e", Schema: ACPElicitationSchema{
		Properties: map[string]any{"probe": entered},
	}}}
	agent.mu.Unlock()
	agent.beforePromptWrite = func() {
		go func() {
			_, err := agent.Updates(0)
			done <- err
		}()
		<-entered
	}

	require.NoError(t, agent.Command(ACPCommand{Type: "prompt", ID: "s", Text: "hi"}))
	require.NoError(t, <-done)
	peer.endTurn(acpsdk.StopReasonEndTurn)
}
