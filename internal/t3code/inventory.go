package t3code

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket/wsjson"
)

// shellSnapshotLimit bounds the shell snapshot body. T3 Code sends every
// thread shell, including recently settled ones, so a long-lived install is
// large.
const shellSnapshotLimit = 64 << 20

//go:generate node generate-shell.mjs

// WorkspaceActivity follows T3 Code's resolveThreadAwarenessPhaseV2 for live
// runs and requests on threads Forge maps. A waiting run can still be working.
func (t *ThreadShell) WorkspaceActivity(now time.Time) string {
	if t == nil || !t.Mappable(now) {
		return ""
	}
	if req := t.PendingRuntimeRequest; req != nil && req.Kind != RequestAuthRefresh {
		if req.Kind == RequestUserInput {
			return "input"
		}
		return "approval"
	}
	switch cmp.Or(t.ActivityRunStatus, t.Status) {
	case ThreadStatusPreparing, ThreadStatusStarting, ThreadStatusRunning, ThreadStatusWaiting:
		return "working"
	case ThreadStatusCompleted:
		return "done"
	}
	return ""
}

// CompletionTime returns the latest run's completion time, or zero if T3 omitted it.
func (t *ThreadShell) CompletionTime() time.Time {
	if t == nil || t.LatestRunCompletedAt == nil {
		return time.Time{}
	}
	return *t.LatestRunCompletedAt
}

// Settled reports whether the user or T3 Code settled the thread. T3 Code's
// own list treats only settledOverride "settled" as settled.
func (t *ThreadShell) Settled() bool {
	return t.SettledOverride != nil && *t.SettledOverride == "settled"
}

// Snoozed reports whether the thread is snoozed as T3 Code's sidebar shows it
// (isSnoozed in T3 Code's ThreadSettlementService). A snooze that has not run
// out still ends early for a waiting guest message, for a request other than
// a question the user had before snoozing, and for a failure after it.
func (t *ThreadShell) Snoozed(now time.Time) bool {
	if t.SnoozedUntil == nil || !t.SnoozedUntil.After(now) {
		return false
	}
	if t.PendingGuestMessageCount > 0 {
		return false
	}
	if req := t.PendingRuntimeRequest; req != nil &&
		(req.Kind != RequestUserInput || t.SnoozedAt == nil || req.CreatedAt.After(*t.SnoozedAt)) {
		return false
	}
	wokeOnError := t.Status == ThreadStatusFailed &&
		(t.SnoozedAt == nil || (t.LatestRunCompletedAt != nil && t.LatestRunCompletedAt.After(*t.SnoozedAt)))
	return !wokeOnError
}

// Mappable reports whether Forge may map the thread to a workspace: a live
// thread T3 Code lists on its own, that the user drives here, that is neither
// settled nor snoozed, and that runs in a known folder.
func (t *ThreadShell) Mappable(now time.Time) bool {
	if t.DeletedAt != nil || t.ArchivedAt != nil || t.Settled() || t.Snoozed(now) {
		return false
	}
	// T3 Code lists subagents, side chats, and workflow steps under another
	// thread (isListedThreadLineage), and another agent drives a delegated
	// thread (isDelegatedAppThread).
	if rel := t.Lineage.RelationshipToParent; (rel != nil && *rel == "subagent") ||
		t.Lineage.SideChat || t.Lineage.WorkflowStep || t.DelegatedFrom != nil {
		return false
	}
	// A thread handed off to another machine no longer runs here, or leaves
	// once its turn ends ("pending" means the user accepted the handoff).
	if t.Handoff != nil && (t.Handoff.State == "pending" || t.Handoff.State == "departing" || t.Handoff.State == "departed") {
		return false
	}
	return strings.TrimSpace(t.Dir) != ""
}

// ListThreadShells returns the active (non-archived) thread shells on the
// host's T3 Code server, from its HTTP shell snapshot. The snapshot leaves out
// idle subagents and older settled threads, which Forge never maps.
func (c *Client) ListThreadShells(ctx context.Context) (*ThreadInventory, error) {
	session, err := c.EnsureSession(ctx, false)
	if err != nil {
		return nil, err
	}
	endpoint, err := url.JoinPath(session.Origin, "api", "orchestration", "shell")
	if err != nil {
		return nil, err
	}
	endpoint += "?" + url.Values{"omitIdleSubagents": {"1"}, "omitOlderSettled": {"1"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Cookie", session.CookieHeader())
	req.Header.Set("X-T3-Orchestration-Protocol", strconv.Itoa(supportedProtocolVersion))
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("read T3 Code shell snapshot: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		c.InvalidateSession(session.CookieValue)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("read T3 Code shell snapshot returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, shellSnapshotLimit+1))
	if err != nil {
		return nil, err
	}
	if len(body) > shellSnapshotLimit {
		return nil, fmt.Errorf("T3 Code shell snapshot exceeds %d bytes", shellSnapshotLimit)
	}
	var snapshot shellSnapshot
	// A lone surrogate in a title must not hide every thread.
	if err := json.Unmarshal(body, &snapshot, jsontext.AllowInvalidUTF8(true)); err != nil {
		return nil, fmt.Errorf("decode T3 Code shell snapshot: %w", err)
	}
	inventory := &ThreadInventory{EnvironmentID: session.EnvironmentID}
	inventory.replace(&snapshot)
	return inventory, nil
}

// ThreadInventory holds the rows at Sequence for one T3 Code environment.
type ThreadInventory struct {
	EnvironmentID string
	Sequence      int64
	Threads       map[string]*ThreadShell
	roots         map[string]string
}

func (i *ThreadInventory) replace(snapshot *shellSnapshot) {
	i.Sequence = snapshot.SnapshotSequence
	i.roots = make(map[string]string, len(snapshot.Projects))
	for _, project := range snapshot.Projects {
		i.roots[project.ID] = project.WorkspaceRoot
	}
	i.Threads = make(map[string]*ThreadShell, len(snapshot.Threads))
	for index := range snapshot.Threads {
		i.put(&snapshot.Threads[index])
	}
}

func (i *ThreadInventory) put(thread *ThreadShell) {
	thread.Dir = i.roots[thread.ProjectID]
	if thread.WorktreePath != nil && strings.TrimSpace(*thread.WorktreePath) != "" {
		thread.Dir = *thread.WorktreePath
	}
	i.Threads[thread.ID] = thread
}

// Apply returns the thread ID when its workspace activity changes. A marked snapshot only enriches
// repository identities and must never replace rows or advance the cursor.
func (i *ThreadInventory) Apply(update *ShellUpdate, now time.Time) (string, error) {
	if update.Kind == ShellSnapshot {
		if update.ResolvedRepositoryIdentityRoots == nil {
			if update.Snapshot == nil {
				return "", errors.New("missing T3 Code shell snapshot")
			}
			i.EnvironmentID = update.environmentID
			i.replace(update.Snapshot)
		}
		return "", nil
	}
	var id string
	switch update.Kind {
	case ShellProjectUpdated, ShellProjectRemoved:
		projectID := update.ProjectID
		if update.Kind == ShellProjectUpdated {
			projectID = update.Project.ID
			i.roots[projectID] = update.Project.WorkspaceRoot
		} else {
			delete(i.roots, projectID)
		}
		for _, thread := range i.Threads {
			if thread.ProjectID == projectID {
				i.put(thread)
			}
		}
	case ShellThreadUpdated, ShellThreadPatched, ShellThreadRemoved:
		id = update.ThreadID
		if update.Kind == ShellThreadUpdated {
			if update.Thread == nil {
				return "", errors.New("missing updated T3 Code thread")
			}
			id = update.Thread.ID
		}
		before := i.Threads[id].WorkspaceActivity(now)
		completedAt := i.Threads[id].CompletionTime()
		switch {
		case update.Kind == ShellThreadRemoved || update.Location == "archive":
			delete(i.Threads, id)
		case update.Kind == ShellThreadPatched:
			thread := i.Threads[id]
			if thread == nil {
				return "", fmt.Errorf("missing T3 Code thread %q for patch", id)
			}
			if err := json.Unmarshal(update.Patch, thread, jsontext.AllowInvalidUTF8(true)); err != nil {
				return "", err
			}
			i.put(thread)
		default:
			i.put(update.Thread)
		}
		// Message and usage updates need no workspace database lookup.
		// A complete turn may have passed between two "done" updates.
		if before == i.Threads[id].WorkspaceActivity(now) &&
			(before != "done" || completedAt.Equal(i.Threads[id].CompletionTime())) {
			id = ""
		}
	}
	i.Sequence = max(i.Sequence, update.Sequence, update.ThroughSequence)
	return id, nil
}

// SubscribeShell streams changes after the snapshot. T3 sends a replacement
// snapshot on this socket if the cursor is too old for replay.
func (c *Client) SubscribeShell(ctx context.Context, environmentID string, after int64, updates chan<- ShellUpdate) error {
	session, err := c.EnsureSession(ctx, false)
	if err != nil {
		return err
	}
	payload := subscribeShellInput{
		OmitIdleSubagents: true, OmitOlderSettled: true,
		RequestCompletionMarker: true, AcceptShellDeltas: true,
	}
	if session.EnvironmentID == environmentID {
		payload.AfterSequence = &after
	}
	startCtx, cancel := context.WithTimeout(ctx, rpcTimeout)
	conn, id, err := c.startWSRPC(startCtx, session, subscribeShellMethod, payload)
	cancel()
	if err != nil {
		return err
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(shellSnapshotLimit)
	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		var frame struct {
			Tag       string        `json:"_tag"`
			RequestID string        `json:"requestId"`
			Values    []ShellUpdate `json:"values"`
		}
		if err := json.Unmarshal(raw, &frame, jsontext.AllowInvalidUTF8(true)); err != nil {
			return err
		}
		if frame.RequestID != id {
			continue
		}
		if frame.Tag != "Chunk" {
			return fmt.Errorf("T3 Code shell subscription ended with %s", frame.Tag)
		}
		for _, update := range frame.Values {
			update.environmentID = session.EnvironmentID
			select {
			case updates <- update:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if err := wsjson.Write(ctx, conn, map[string]string{"_tag": "Ack", "requestId": id}); err != nil {
			return err
		}
	}
}
