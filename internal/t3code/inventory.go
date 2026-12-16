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

// ThreadShell is the part of T3 Code's OrchestrationV2ThreadShell that Forge
// reads to match a thread with a workspace.
type ThreadShell struct {
	ID                string  `json:"id"`
	ProjectID         string  `json:"projectId"`
	Status            string  `json:"status"`
	ActivityRunStatus string  `json:"activityRunStatus"`
	WorktreePath      *string `json:"worktreePath"`
	// Dir is the folder the thread runs in: its worktree, or its project's
	// root when it has none, as T3 Code resolves it. The inventory resolves it.
	Dir     string `json:"-"`
	Lineage struct {
		RelationshipToParent *string `json:"relationshipToParent"`
		SideChat             bool    `json:"sideChat,omitempty"`
		WorkflowStep         bool    `json:"workflowStep,omitempty"`
	} `json:"lineage"`
	// DelegatedFrom names the linked environment that delegated the thread.
	DelegatedFrom *struct{} `json:"delegatedFrom,omitempty"`
	Handoff       *struct {
		State string `json:"state"`
	} `json:"handoff,omitempty"`
	SettledOverride          *string                `json:"settledOverride"`
	SnoozedUntil             *time.Time             `json:"snoozedUntil,omitempty"`
	SnoozedAt                *time.Time             `json:"snoozedAt,omitempty"`
	LatestRunCompletedAt     *time.Time             `json:"latestRunCompletedAt,omitempty"`
	PendingRuntimeRequest    *RuntimeRequestSummary `json:"pendingRuntimeRequest"`
	PendingGuestMessageCount int                    `json:"pendingGuestMessageCount,omitempty"`
	ArchivedAt               *time.Time             `json:"archivedAt"`
	DeletedAt                *time.Time             `json:"deletedAt"`
}

// RuntimeRequestSummary is a request the thread's agent is waiting on, such as
// a question for the user or an approval.
type RuntimeRequestSummary struct {
	Kind      string    `json:"kind"`
	CreatedAt time.Time `json:"createdAt"`
}

// WorkspaceActivity follows T3 Code's resolveThreadAwarenessPhaseV2 for live
// runs and requests on threads Forge maps. A waiting run can still be working.
func (t *ThreadShell) WorkspaceActivity(now time.Time) string {
	if t == nil || !t.Mappable(now) {
		return ""
	}
	if req := t.PendingRuntimeRequest; req != nil && req.Kind != "auth_refresh" {
		if req.Kind == "user_input" {
			return "input"
		}
		return "approval"
	}
	switch cmp.Or(t.ActivityRunStatus, t.Status) {
	case "preparing", "starting", "running", "waiting":
		return "working"
	}
	return ""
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
		(req.Kind != "user_input" || t.SnoozedAt == nil || req.CreatedAt.After(*t.SnoozedAt)) {
		return false
	}
	wokeOnError := t.Status == "failed" &&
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

type shellProject struct {
	ID            string `json:"id"`
	WorkspaceRoot string `json:"workspaceRoot"`
}

type shellSnapshot struct {
	Sequence int64          `json:"snapshotSequence"`
	Threads  []ThreadShell  `json:"threads"`
	Projects []shellProject `json:"projects"`
}

// ThreadInventory holds the rows at Sequence for one T3 Code environment.
type ThreadInventory struct {
	EnvironmentID string
	Sequence      int64
	Threads       map[string]*ThreadShell
	roots         map[string]string
}

func (i *ThreadInventory) replace(snapshot *shellSnapshot) {
	i.Sequence = snapshot.Sequence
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

// ShellUpdate is one item from orchestration.subscribeShell.
type ShellUpdate struct {
	environmentID   string
	Kind            string         `json:"kind"`
	Sequence        int64          `json:"sequence"`
	ThroughSequence int64          `json:"throughSequence"`
	Snapshot        *shellSnapshot `json:"snapshot"`
	ResolvedRoots   []string       `json:"resolvedRepositoryIdentityRoots"`
	Project         shellProject   `json:"project"`
	ProjectID       string         `json:"projectId"`
	Thread          *ThreadShell   `json:"thread"`
	ThreadID        string         `json:"threadId"`
	Location        string         `json:"location"`
	Patch           jsontext.Value `json:"patch"`
}

// Apply returns the thread ID when its workspace activity changes. A marked snapshot only enriches
// repository identities and must never replace rows or advance the cursor.
func (i *ThreadInventory) Apply(update *ShellUpdate, now time.Time) (string, error) {
	if update.Kind == "snapshot" {
		if update.ResolvedRoots == nil {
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
	case "project.updated", "project.removed":
		projectID := update.ProjectID
		if update.Kind == "project.updated" {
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
	case "thread.updated", "thread.patched", "thread.removed":
		id = update.ThreadID
		if update.Kind == "thread.updated" {
			if update.Thread == nil {
				return "", errors.New("missing updated T3 Code thread")
			}
			id = update.Thread.ID
		}
		before := i.Threads[id].WorkspaceActivity(now)
		switch {
		case update.Kind == "thread.removed" || update.Location == "archive":
			delete(i.Threads, id)
		case update.Kind == "thread.patched":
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
		if before == i.Threads[id].WorkspaceActivity(now) {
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
	const tag = "orchestration.subscribeShell"
	payload := map[string]any{
		"omitIdleSubagents": true, "omitOlderSettled": true,
		"requestCompletionMarker": true, "acceptShellDeltas": true,
	}
	if session.EnvironmentID == environmentID {
		payload["afterSequence"] = after
	}
	startCtx, cancel := context.WithTimeout(ctx, rpcTimeout)
	conn, id, err := c.startWSRPC(startCtx, session, tag, payload)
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
