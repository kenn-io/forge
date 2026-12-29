package localruntime

import (
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
)

// acpSteeringMethod is the agent extension that adds user input to a running
// turn. Agents advertise it with initialize _meta.steering.supported.
const acpSteeringMethod = "_session/steering"

type acpTurnResult struct {
	stopReason acpsdk.StopReason
	err        error
}

// submit queues prompts to busy chats. A supervised steer may only join its
// named turn, so a missing target is a refusal instead of a queued prompt.
func (a *ACP) submit(command ACPCommand) error {
	text := command.Text
	if strings.TrimSpace(text) == "" && len(command.Images) == 0 {
		return errors.New("message must not be empty")
	}
	if len(command.Images) > 0 && !a.imagesSupported {
		return errACPImagesUnsupported
	}
	switch command.Mode {
	case "", "send", "queue", "steer":
	default:
		return errors.New("prompt mode must be send, queue, or steer")
	}
	if command.AllowanceMillis < 0 {
		return errACPNegativeAllowance
	}
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	a.mu.Lock()
	sender, err := a.promptSenderLocked(command)
	if err == nil && command.AllowanceMillis > 0 && command.Generation == 0 {
		err = errACPUnsupervisedAllowance
	}
	if err != nil {
		a.mu.Unlock()
		return err
	}
	if submitted, err := a.submittedLocked(command.ID, text, command.Images); submitted || err != nil {
		a.mu.Unlock()
		return err
	}
	if !a.state.Connected || a.stopped {
		a.mu.Unlock()
		return ErrACPAgentUnavailable
	}
	a.bg.Add(1)
	defer a.bg.Done()
	prompt := ACPQueuedPrompt{
		ID: command.ID, Text: text, Images: command.Images, Sender: sender,
		Generation: command.Generation, Allowance: command.AllowanceMillis,
	}
	if command.Mode == "steer" && command.Generation != 0 {
		prompt.SteerTarget = command.SteerTarget
		if !a.canDeliverSteerLocked(prompt) {
			a.mu.Unlock()
			a.persistMu.Lock()
			a.mu.Lock()
			a.state.Withdrawn = append(a.state.Withdrawn, prompt.ID)
			if err := a.persistWithLocksHeld(); err != nil {
				a.state.Withdrawn = a.state.Withdrawn[:len(a.state.Withdrawn)-1]
				a.mu.Unlock()
				a.persistMu.Unlock()
				return err
			}
			a.changedLocked()
			a.mu.Unlock()
			a.persistMu.Unlock()
			return errACPSubmissionWithdrawn
		}
	}
	running := a.state.Busy || a.state.Steering
	if !running && len(a.state.Queue) == 0 {
		// A new message after a stop starts work again; a paused backlog
		// still waits for an explicit resume.
		a.state.QueuePaused = false
	}
	if command.Mode == "steer" && running && a.state.SteeringSupported {
		startSteer := a.acceptSteerLocked(prompt)
		a.mu.Unlock()
		a.saveTakenEffect("accepting a steer")
		if startSteer {
			a.mu.Lock()
			if !a.goLocked(a.steer) {
				a.requeueSteersLocked(false)
				a.finishSteeredPromptLocked()
				a.mu.Unlock()
				a.saveTakenEffect("queueing steers the agent did not take")
				return nil
			}
			a.mu.Unlock()
		}
		return nil
	}
	if command.Mode == "queue" || running || a.state.Configuring {
		a.enqueueLocked(prompt, false)
		a.goLocked(a.drain)
		a.mu.Unlock()
		a.saveTakenEffect("queueing a prompt")
		return nil
	}
	a.mu.Unlock()
	if a.beforePromptStart != nil {
		a.beforePromptStart()
	}
	return a.startPromptLocked(prompt, false)
}

// submittedLocked makes retried submissions idempotent across the transcript,
// the queue, and the steers.
func (a *ACP) submittedLocked(id, text string, images []ACPContent) (bool, error) {
	if id == "" {
		return false, nil
	}
	if slices.Contains(a.state.Withdrawn, id) {
		return true, errACPSubmissionWithdrawn
	}
	if slices.Contains(a.state.Uncertain, id) {
		return true, errACPSubmissionUncertain
	}
	for _, message := range a.state.Messages {
		if message.SubmissionID == id {
			if message.Text != text || !slices.Equal(message.Images, images) {
				return true, errors.New("submission ID already belongs to another message")
			}
			return true, nil
		}
	}
	for _, queued := range slices.Concat(a.state.Queue, a.state.Steers) {
		if queued.ID == id {
			if queued.Text != text || !slices.Equal(queued.Images, images) {
				return true, errors.New("submission ID already belongs to another message")
			}
			return true, nil
		}
	}
	return false, nil
}

// enqueueLocked queues prompt. Callers unlock a.mu and call
// saveTakenEffect("queueing a prompt"). A queued prompt drains even if saving
// the queue fails, so the save cannot refuse it.
func (a *ACP) enqueueLocked(prompt ACPQueuedPrompt, front bool) {
	if prompt.ID == "" {
		prompt.ID = "queued-" + rand.Text()
	}
	if prompt.sendWhilePaused {
		// Preserve the order of answers even before the first send starts.
		i := 0
		for i < len(a.state.Queue) && a.state.Queue[i].sendWhilePaused {
			i++
		}
		a.state.Queue = slices.Insert(a.state.Queue, i, prompt)
	} else if front {
		a.state.Queue = slices.Insert(a.state.Queue, 0, prompt)
	} else {
		a.state.Queue = append(a.state.Queue, prompt)
	}
	a.changedLocked()
}

// errACPImagesUnsupported refuses an image prompt the agent cannot take.
var errACPImagesUnsupported = errors.New("this agent does not accept image prompts")

// errACPNotQueued refuses a change to a prompt that left the queue.
var errACPNotQueued = errors.New("message is no longer queued")

// errACPQueuedPromptSending refuses to withdraw or move a queued prompt that
// is already being sent.
var errACPQueuedPromptSending = errors.New("message is already being sent")

// queuedIndexLocked returns the queue index of the prompt id. A coordinator
// may act only on a prompt it submitted under the generation it holds. A
// prompt being sent stays at the head of the queue until its write returns,
// but the agent may already have it, so it can no longer be removed or moved.
func (a *ACP) queuedIndexLocked(id string, generation uint64) (int, error) {
	if err := a.supervisionGateLocked(generation); err != nil {
		return -1, err
	}
	index := slices.IndexFunc(a.state.Queue, func(queued ACPQueuedPrompt) bool { return queued.ID == id })
	if index < 0 {
		return -1, errACPNotQueued
	}
	if generation != 0 && a.state.Queue[index].Generation != generation {
		return -1, ErrACPNotOwned
	}
	if a.sendingLocked(id) {
		return -1, errACPQueuedPromptSending
	}
	return index, nil
}

// sendingLocked reports whether the prompt id is being written to the agent.
func (a *ACP) sendingLocked(id string) bool {
	return a.state.Sending != nil && a.state.Sending.ID == id
}

func (a *ACP) unqueue(id string, generation uint64) error {
	a.mu.Lock()
	index, err := a.queuedIndexLocked(id, generation)
	// A client that resends a removal after a reconnect learns it took effect.
	if errors.Is(err, errACPNotQueued) && slices.Contains(a.state.Withdrawn, id) {
		a.mu.Unlock()
		return nil
	}
	if err != nil {
		a.mu.Unlock()
		return err
	}
	a.state.Queue = slices.Delete(a.state.Queue, index, index+1)
	// A retry of a withdrawn submission must not run the work after all.
	a.state.Withdrawn = append(a.state.Withdrawn, id)
	if len(a.state.Queue) == 0 {
		a.state.QueuePaused = false
	}
	a.changedLocked()
	a.mu.Unlock()
	a.saveTakenEffect("unqueueing a prompt")
	return nil
}

// move puts a queued prompt at position index, clamped to the queue. Only
// people order the queue, so they can put their own work ahead of a
// coordinator's. Nothing moves ahead of a prompt being sent.
func (a *ACP) move(id string, index int, generation uint64) error {
	if err := personGate(generation); err != nil {
		return err
	}
	a.mu.Lock()
	from, err := a.queuedIndexLocked(id, 0)
	if err != nil {
		a.mu.Unlock()
		return err
	}
	prompt := a.state.Queue[from]
	a.state.Queue = slices.Delete(a.state.Queue, from, from+1)
	first := 0
	if len(a.state.Queue) > 0 && a.sendingLocked(a.state.Queue[0].ID) {
		first = 1
	}
	a.state.Queue = slices.Insert(a.state.Queue, max(first, min(index, len(a.state.Queue))), prompt)
	a.changedLocked()
	a.mu.Unlock()
	a.saveTakenEffect("reordering the queue")
	return nil
}

// resumeQueue runs a paused queue again. Queued work pauses after a stop or
// a failed turn, so only a person decides that it runs.
func (a *ACP) resumeQueue(generation uint64) error {
	if err := personGate(generation); err != nil {
		return err
	}
	a.mu.Lock()
	a.state.QueuePaused = false
	for i := range a.state.Queue {
		a.state.Queue[i].Refused = ""
	}
	a.changedLocked()
	a.goLocked(a.drain)
	a.mu.Unlock()
	return nil
}

func (a *ACP) pauseQueueLocked() {
	a.state.QueuePaused = true
	for i := range a.state.Queue {
		a.state.Queue[i].sendWhilePaused = false
	}
}

// Read the current head again at send reservation in case Stop intervened.
func (a *ACP) queueReadyLocked() bool {
	return len(a.state.Queue) > 0 && (!a.state.QueuePaused || a.state.Queue[0].sendWhilePaused)
}

// drain sends the head of the queue when the chat is idle. It sends one
// prompt; the end of that turn drains the next. A head withdrawn or moved
// back while drain was reading it is skipped for the new head.
func (a *ACP) drain() {
	a.turnMu.Lock()
	defer a.turnMu.Unlock()
	for {
		a.mu.Lock()
		dropped := a.dropUnrunnableQueueHeadLocked()
		idle := !a.state.Connected || a.state.Busy || a.state.Configuring || a.state.Steering || !a.queueReadyLocked()
		var next ACPQueuedPrompt
		if !idle {
			next = a.state.Queue[0]
		}
		a.mu.Unlock()
		if dropped {
			if err := a.persist(); err != nil {
				a.mu.Lock()
				a.setErrorLocked(err)
				a.changedLocked()
				a.mu.Unlock()
			}
		}
		if idle {
			return
		}
		err := a.startPromptLocked(next, true)
		if errors.Is(err, errACPQueueChanged) {
			continue
		}
		if err != nil && !errors.Is(err, errACPNotIdle) {
			a.mu.Lock()
			// The refused prompt carries the reason in the conversation.
			a.setErrorLocked(nil)
			if len(a.state.Queue) > 0 && a.state.Queue[0].ID == next.ID {
				a.state.Queue[0].Refused = acpRefusedReason(next.ID, err)
			}
			a.pauseQueueLocked()
			a.changedLocked()
			a.mu.Unlock()
		}
		return
	}
}

// acpRefusedReason says why a queued prompt was not sent. Only a limit of the
// agent means anything to the person reading the chat; the rest goes to the log.
func acpRefusedReason(id string, err error) string {
	if errors.Is(err, errACPImagesUnsupported) {
		return err.Error()
	}
	slog.Warn("ACP queued prompt not sent", "submission_id", id, "err", err)
	return "could not send this message to the agent"
}

// finishTurn records the end of a prompt turn. Only a normal end_turn keeps
// the queue running; cancellation, refusal, limits, and errors pause it so
// queued work never runs after the user stopped or the agent failed.
func (a *ACP) finishTurn(completed <-chan acpTurnResult) {
	result := <-completed
	a.mu.Lock()
	if result.err != nil {
		a.setErrorLocked(result.err)
	}
	if result.err != nil || result.stopReason != acpsdk.StopReasonEndTurn {
		a.pauseQueueLocked()
	}
	if a.external != nil && (result.err != nil || result.stopReason != acpsdk.StopReasonEndTurn) {
		// A stop or failure ends the agent's own turn too; waiting for an
		// idle that may never come would leave the chat busy.
		a.external = nil
	}
	a.takeoverPending = a.takeoverPending && result.err == nil && result.stopReason == acpsdk.StopReasonEndTurn
	if a.external != nil {
		// A turn the agent started after a steer is still running.
		a.external.promptDone = true
		a.reconcileExternalTurnLocked(a.threadStatus)
		a.releaseHeldTextLocked()
		a.changedLocked()
		a.mu.Unlock()
		_ = a.persist()
		return
	}
	if a.promptIndex != nil && len(a.state.Steers) > 0 && a.state.Steers[0].SteerTarget != "" {
		// The native prompt ended while the steering request was in flight.
		// Keep its record and reservation until the steer returns an outcome.
		a.steerPromptResult = &result
		a.state.Busy = false
		a.clearPendingLocked()
		a.releaseHeldTextLocked()
		a.changedLocked()
		a.mu.Unlock()
		_ = a.persist()
		return
	}
	a.endTurnLocked(string(result.stopReason), result.err)
	a.mu.Unlock()
	_ = a.persist()
	a.drain()
}

// finishSteeredPromptLocked settles the original prompt after a steer that
// did not start a tracked continuation.
func (a *ACP) finishSteeredPromptLocked() {
	if result := a.steerPromptResult; result != nil {
		a.steerPromptResult = nil
		a.endTurnLocked(string(result.stopReason), result.err)
	}
}

// endTurnLocked settles what a finished turn leaves behind: its record ends,
// open questions are cancelled, and held text becomes visible. Callers unlock
// a.mu and call persist().
func (a *ACP) endTurnLocked(stopReason string, err error) {
	a.endTurnRecordLocked(stopReason, err)
	// An empty stop reason is a Codex turn that ended with its idle thread,
	// which is also how a stopped takeover ends. A stop counts until the next
	// prompt or self-started turn, because a takeover can start after the
	// stopped prompt ended.
	if err == nil && !a.cancelling && (stopReason == "" || stopReason == string(acpsdk.StopReasonEndTurn)) {
		a.backgroundRunningCommandsLocked()
	}
	a.state.Busy = false
	a.state.Stopping = false
	a.turnCompleted = err == nil
	a.clearPendingLocked()
	a.releaseHeldTextLocked()
	a.changedLocked()
}

// clearPendingLocked cancels pending RPCs. A lost connection leaves Claude's
// unanswered questions in the conversation for the next owner.
func (a *ACP) clearPendingLocked() {
	for id, response := range a.permissions {
		response <- acpsdk.NewRequestPermissionOutcomeCancelled()
		delete(a.permissions, id)
	}
	a.state.Permissions = nil
	a.state.Elicitations = slices.DeleteFunc(a.state.Elicitations, func(e ACPElicitation) bool {
		return !a.keepQuestionLocked(e)
	})
	for id, response := range a.elicitations {
		response <- acpsdk.NewUnstableCreateElicitationResponseCancel()
		delete(a.elicitations, id)
	}
	a.refreshBlockedLocked()
}

// setErrorLocked records err for the chat and keeps JSON-RPC error details.
func (a *ACP) setErrorLocked(err error) {
	a.state.Error, a.state.ErrorCode, a.state.ErrorData = "", nil, ""
	if err == nil {
		return
	}
	a.state.Error = err.Error()
	if requestErr, ok := errors.AsType[*acpsdk.RequestError](err); ok {
		a.state.Error = requestErr.Message
		a.state.ErrorCode = &requestErr.Code
		if requestErr.Data != nil {
			// Details can quote raw output, so accept text that is not UTF-8.
			data, err := json.Marshal(requestErr.Data, jsontext.WithIndent("  "), jsontext.AllowInvalidUTF8(true))
			if err != nil {
				data = fmt.Appendf(nil, "cannot show error details: %v", err)
			}
			a.state.ErrorData = string(data)
		}
	}
}

// canDeliverSteerLocked checks the target before acceptance and again before
// dispatch. A later turn under the same supervision is a different target.
func (a *ACP) canDeliverSteerLocked(prompt ACPQueuedPrompt) bool {
	if !a.state.Connected || !a.state.Busy || a.state.Stopping || !a.state.SteeringSupported ||
		!a.heldAtLocked(prompt.Generation) {
		return false
	}
	turn := a.runningTurnRecordLocked()
	return turn != nil && turn.Generation == prompt.Generation && turn.Sender == prompt.Sender &&
		turn.SubmissionID == prompt.SteerTarget
}

// acceptSteerLocked accepts a prompt to steer the running turn and reports
// whether the caller should start the steering loop. Callers unlock a.mu and
// call saveTakenEffect("accepting a steer").
func (a *ACP) acceptSteerLocked(prompt ACPQueuedPrompt) bool {
	if prompt.ID == "" {
		prompt.ID = "steer-" + rand.Text()
	}
	a.state.Steers = append(a.state.Steers, prompt)
	a.state.Steering = true
	a.changedLocked()
	return len(a.state.Steers) == 1
}

// steer hands the accepted steers to the agent, oldest first, while the turn
// runs. A person's undelivered steer goes to the front of the queue. A
// supervised steer can only join its target, so Forge records a miss for the
// supervisor to handle. A lost reply never proves that the agent missed it.
func (a *ACP) steer() {
	defer a.drain()
	for {
		a.mu.Lock()
		if !a.state.Connected || !a.state.Busy {
			// The turn ended before this steer reached the agent.
			a.requeueSteersLocked(false)
			a.mu.Unlock()
			a.saveTakenEffect("queueing steers the agent did not take")
			return
		}
		prompt := a.state.Steers[0]
		if prompt.SteerTarget != "" && !a.canDeliverSteerLocked(prompt) {
			done := a.withdrawSteerLocked(prompt.ID)
			a.mu.Unlock()
			a.saveTakenEffect("withdrawing a steer after its target ended")
			if done {
				return
			}
			continue
		}
		// Output that arrives while the agent takes the text follows it.
		a.releaseHeldTextLocked()
		a.promptIndex = new(len(a.state.Messages))
		// A new takeover needs fresh status. An existing takeover keeps its
		// status until the original prompt response lets it settle.
		if a.external == nil {
			a.threadStatus = ""
		}
		a.changedLocked()
		a.mu.Unlock()
		if a.beforePromptWrite != nil {
			a.beforePromptWrite()
		}
		if prompt.SteerTarget != "" {
			a.mu.Lock()
			if !a.canDeliverSteerLocked(prompt) {
				a.promptIndex = nil
				done := a.withdrawSteerLocked(prompt.ID)
				a.mu.Unlock()
				a.saveTakenEffect("withdrawing a steer after its target ended")
				if done {
					return
				}
				continue
			}
			a.mu.Unlock()
		}
		var result struct {
			Outcome string `json:"outcome"`
		}
		var err error
		var completed <-chan acpTurnResult
		if a.promptSteering {
			completed, err = a.sendSteerPrompt(prompt)
			result.Outcome = "startedNewTurn"
		} else {
			var raw jsontext.Value
			raw, err = a.client.CallExtension(context.Background(), acpSteeringMethod, map[string]any{
				"sessionId": a.sessionID,
				"prompt":    acpPromptContent(prompt.Text, prompt.Images),
				// An agent whose turn already ended asks for an ordinary prompt
				// instead of silently starting one Forge cannot track.
				"_meta": map[string]any{
					"steering":   map[string]any{"idleBehavior": "promptRequired"},
					acpForgeMeta: acpPromptMeta(prompt),
				},
			})
			if err == nil {
				err = json.Unmarshal(raw, &result)
			}
		}
		// A turn the agent starts here begins under turnMu, as every turn does.
		a.turnMu.Lock()
		a.mu.Lock()
		index := min(*a.promptIndex, len(a.state.Messages))
		a.promptIndex = nil
		if err != nil || (result.Outcome != "injected" && result.Outcome != "startedNewTurn") {
			if err != nil || result.Outcome != "promptRequired" {
				slog.Warn("ACP agent did not confirm a steer",
					"submission_id", prompt.ID, "outcome", result.Outcome, "error", err)
			}
			a.requeueSteersLocked(err != nil || result.Outcome != "promptRequired")
			a.finishSteeredPromptLocked()
			a.mu.Unlock()
			a.saveTakenEffect("queueing steers the agent did not take")
			a.turnMu.Unlock()
			return
		}
		a.state.Steers = a.state.Steers[1:]
		a.state.Steering = len(a.state.Steers) > 0
		a.insertMessageLocked(index, promptMessage(prompt))
		var cancelReplacement bool
		if result.Outcome == "startedNewTurn" {
			original := acpTurnResult{stopReason: acpsdk.StopReasonEndTurn}
			if a.steerPromptResult != nil {
				original = *a.steerPromptResult
			}
			cancelReplacement = prompt.SteerTarget != "" &&
				(a.state.Stopping || original.err != nil || original.stopReason != acpsdk.StopReasonEndTurn)
			// The agent owns this turn; it ends when the thread goes idle,
			// whether or not the original prompt has completed yet. Until a
			// thread status confirms it, the turn only waits for one: an agent
			// that never reports status ends it with the prompt rather than
			// leaving the chat busy for good.
			if a.reportsThreadStatus || a.promptSteering {
				if a.takeoverPending {
					a.beginExternalTurnLocked(ACPQueuedPrompt{Sender: ACPSender{Kind: ACPSenderUser}}, a.lastTurnLocked())
				} else {
					a.beginExternalTurnLocked(prompt, index)
				}
				if prompt.SteerTarget != "" {
					a.steerPromptResult = nil
					a.external.result = original
				}
				a.reconcileExternalTurnLocked(a.threadStatus)
				if completed != nil {
					// A steer prompt's response is its turn's idle status.
					a.goLocked(func() { a.finishSteerPrompt(prompt.ID, completed) })
				}
			} else if !a.takeoverPending {
				a.takeoverPending = true
				a.state.Messages[index].Turn = &ACPTurn{}
				a.publishMessageLocked(index)
			}
			if a.state.Stopping && prompt.SteerTarget == "" {
				// A stop requested during the steer applies to the new turn too.
				a.goLocked(func() {
					_ = a.client.Cancel(context.Background(), acpsdk.CancelNotification{SessionId: acpsdk.SessionId(a.sessionID)})
				})
			}
		}
		if cancelReplacement {
			// Keep turnMu through the cancel so it cannot reach a later
			// prompt. The original turn still owns the continuation.
			a.mu.Unlock()
			if err := a.sendCancel(); err != nil {
				slog.Warn("ACP could not cancel a replaced turn", "submission_id", prompt.ID, "error", err)
			}
			a.mu.Lock()
		}
		a.finishSteeredPromptLocked()
		a.changedLocked()
		done := !a.state.Steering
		a.mu.Unlock()
		a.saveTakenEffect("steering")
		a.turnMu.Unlock()
		if done {
			return
		}
	}
}

// acpPromptSteeringRelease is the first Antigravity release whose ACP server
// takes a session/prompt sent during a turn as a steer. Earlier releases
// queue it behind the turn.
var acpPromptSteeringRelease = []int{1, 5, 0}

// acpAntigravityVersion matches the versions Antigravity reports, such as
// 1.5.20, v1.5.20, and agy_acp_server_1.5.20.
var acpAntigravityVersion = regexp.MustCompile(`^(?:v|agy_acp_server_)?(\d+)\.(\d+)\.(\d+)`)

// acpSteersWithPrompt reports an agent that steers its running turn with the
// next session/prompt. An unknown version keeps prompts queued.
func acpSteersWithPrompt(info *acpsdk.Implementation) bool {
	if info == nil || info.Name != "Antigravity ACP Server" {
		return false
	}
	match := acpAntigravityVersion.FindStringSubmatch(strings.TrimSpace(info.Version))
	if match == nil {
		return false
	}
	version := make([]int, 3)
	for i, part := range match[1:] {
		number, err := strconv.Atoi(part)
		if err != nil {
			return false
		}
		version[i] = number
	}
	return slices.Compare(version, acpPromptSteeringRelease) >= 0
}

// sendSteerPrompt hands a steer to an agent that steers with session/prompt.
// The agent answers the running prompt end_turn as soon as it takes the steer
// and carries the turn on under the steer, so the turn becomes one the agent
// owns until finishSteerPrompt. It never cancels: that would stop the agent's
// tools and subagents. A failed write means the agent's pipe closed, and
// wait() ends the turn.
func (a *ACP) sendSteerPrompt(prompt ACPQueuedPrompt) (<-chan acpTurnResult, error) {
	written := make(chan error, 1)
	a.mu.Lock()
	// Set before the write: the response to the prompt this steer replaces
	// can arrive before the write returns.
	if a.external == nil {
		a.external = &acpExternalTurn{promptDone: !a.state.Busy}
	}
	a.promptSteer = prompt.ID
	a.threadStatus = "active"
	a.promptWritten = written
	a.mu.Unlock()
	completed, err := a.writePrompt(prompt, written)
	if err != nil {
		a.mu.Lock()
		a.promptWritten = nil
		a.mu.Unlock()
	}
	return completed, err
}

// finishSteerPrompt ends the turn a steer prompt carried on when its response
// arrives. The agent answers each earlier prompt end_turn once it takes the
// next steer, so only the newest steer's response ends the turn.
func (a *ACP) finishSteerPrompt(id string, completed <-chan acpTurnResult) {
	result := <-completed
	a.mu.Lock()
	if a.external == nil || id != a.promptSteer {
		a.mu.Unlock()
		return
	}
	if result.err != nil {
		a.setErrorLocked(result.err)
	}
	if result.err != nil || result.stopReason != acpsdk.StopReasonEndTurn {
		a.pauseQueueLocked()
	}
	a.external.result = result
	a.threadStatus = "idle"
	ended := a.reconcileExternalTurnLocked(a.threadStatus)
	a.mu.Unlock()
	if ended {
		_ = a.persist()
	}
}

// withdrawSteerLocked removes the head before it reaches the agent. Later
// steers still get to check their own targets. Callers unlock a.mu and call
// saveTakenEffect("withdrawing a steer after its target ended").
func (a *ACP) withdrawSteerLocked(id string) bool {
	a.state.Withdrawn = append(a.state.Withdrawn, id)
	a.state.Steers = a.state.Steers[1:]
	a.state.Steering = len(a.state.Steers) > 0
	if !a.state.Busy && !a.state.Steering {
		a.state.Stopping = false
	}
	a.finishSteeredPromptLocked()
	a.changedLocked()
	return !a.state.Steering
}

// requeueSteersLocked puts people's undelivered steers first in the queue.
// The supervisor learns the outcome of each steer separately. Callers unlock
// a.mu and call saveTakenEffect("queueing steers the agent did not take").
func (a *ACP) requeueSteersLocked(headMayHaveRun bool) {
	queue, withdrawn, uncertain := partitionSteers(a.state.Steers, headMayHaveRun)
	a.state.Queue = slices.Insert(a.state.Queue, 0, queue...)
	a.state.Withdrawn = append(a.state.Withdrawn, withdrawn...)
	a.state.Uncertain = append(a.state.Uncertain, uncertain...)
	a.state.Steers = nil
	a.state.Steering = false
	if !a.state.Busy {
		// A stop pressed after the turn ended was waiting only on the steer.
		a.state.Stopping = false
	}
	if !a.state.Connected {
		a.pauseQueueLocked()
	}
	a.changedLocked()
}

// partitionSteers separates people's queued fallback from the supervised
// results. Only the head could have been sent because steering is serial.
func partitionSteers(steers []ACPQueuedPrompt, headMayHaveRun bool) (queue []ACPQueuedPrompt, withdrawn, uncertain []string) {
	for index, prompt := range steers {
		switch {
		case prompt.SteerTarget == "":
			queue = append(queue, prompt)
		case index == 0 && headMayHaveRun:
			uncertain = append(uncertain, prompt.ID)
		default:
			withdrawn = append(withdrawn, prompt.ID)
		}
	}
	return queue, withdrawn, uncertain
}

// acpForgeMeta is the _meta key under which Forge describes a prompt to the
// agent. ACP has no notion of several senders, so it names who sent it.
const acpForgeMeta = "forge"

// acpPromptMeta describes prompt under acpForgeMeta.
func acpPromptMeta(prompt ACPQueuedPrompt) map[string]any {
	meta := map[string]any{"sender": prompt.Sender.Kind}
	if prompt.Sender.Name != "" {
		meta["senderName"] = prompt.Sender.Name
	}
	if prompt.ID != "" {
		meta["submissionId"] = prompt.ID
	}
	return meta
}

// promptMessage is the transcript entry of a prompt the agent received.
func promptMessage(prompt ACPQueuedPrompt) ACPMessage {
	sender := prompt.Sender
	return ACPMessage{
		Role: "user", Text: prompt.Text, Images: prompt.Images, SubmissionID: prompt.ID,
		Sender: &sender, CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
}

// acpPromptContent keeps pasted images with the text in prompts and steers.
func acpPromptContent(text string, images []ACPContent) []acpsdk.ContentBlock {
	blocks := make([]acpsdk.ContentBlock, 0, 1+len(images))
	if strings.TrimSpace(text) != "" {
		blocks = append(blocks, acpsdk.TextBlock(text))
	}
	for _, image := range images {
		blocks = append(blocks, acpsdk.ImageBlock(image.Data, image.MimeType))
	}
	return blocks
}
