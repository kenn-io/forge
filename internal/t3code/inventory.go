package t3code

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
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
	// root when it has none, as T3 Code resolves it. ListThreadShells sets it.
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

// ActivityState follows T3 Code's resolveThreadAwarenessPhaseV2 for live runs
// and requests. A waiting run is still working unless it needs the user.
func (t *ThreadShell) ActivityState() string {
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
func (c *Client) ListThreadShells(ctx context.Context) ([]ThreadShell, error) {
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
	var snapshot struct {
		Threads  []ThreadShell `json:"threads"`
		Projects []struct {
			ID            string `json:"id"`
			WorkspaceRoot string `json:"workspaceRoot"`
		} `json:"projects"`
	}
	// One bad string in a field Forge does not read, such as a lone surrogate
	// in a title, must not hide every thread.
	if err := json.Unmarshal(body, &snapshot, jsontext.AllowInvalidUTF8(true)); err != nil {
		return nil, fmt.Errorf("decode T3 Code shell snapshot: %w", err)
	}
	roots := make(map[string]string, len(snapshot.Projects))
	for _, project := range snapshot.Projects {
		roots[project.ID] = project.WorkspaceRoot
	}
	for i := range snapshot.Threads {
		thread := &snapshot.Threads[i]
		if thread.WorktreePath != nil && strings.TrimSpace(*thread.WorktreePath) != "" {
			thread.Dir = *thread.WorktreePath
		} else {
			thread.Dir = roots[thread.ProjectID]
		}
	}
	return snapshot.Threads, nil
}
