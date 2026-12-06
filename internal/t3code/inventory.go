package t3code

import (
	"context"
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
// thread shell, including settled ones, so a long-lived install is large.
const shellSnapshotLimit = 64 << 20

// ThreadShell is the part of T3 Code's OrchestrationV2ThreadShell that Forge
// reads to match a thread with a workspace.
type ThreadShell struct {
	ID           string  `json:"id"`
	ProjectID    string  `json:"projectId"`
	Title        string  `json:"title"`
	Status       string  `json:"status"`
	Branch       *string `json:"branch"`
	WorktreePath *string `json:"worktreePath"`
	Lineage      struct {
		RelationshipToParent *string `json:"relationshipToParent"`
	} `json:"lineage"`
	SettledOverride *string    `json:"settledOverride"`
	SnoozedUntil    *time.Time `json:"snoozedUntil,omitempty"`
	ArchivedAt      *time.Time `json:"archivedAt"`
	DeletedAt       *time.Time `json:"deletedAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

// Settled reports whether the user or T3 Code settled the thread. T3 Code's
// own list treats only settledOverride "settled" as settled.
func (t *ThreadShell) Settled() bool {
	return t.SettledOverride != nil && *t.SettledOverride == "settled"
}

// Snoozed reports whether the thread has a snooze that has not run out. T3
// Code also wakes a snoozed thread early for a guest message, a new request,
// or a failure; Forge ignores those, so a woken thread stays out of mapping
// until its snooze runs out or the user clears it.
func (t *ThreadShell) Snoozed(now time.Time) bool {
	return t.SnoozedUntil != nil && t.SnoozedUntil.After(now)
}

// Mappable reports whether Forge may map the thread to a workspace: a live,
// top-level thread that is neither settled nor snoozed and runs in a worktree.
func (t *ThreadShell) Mappable(now time.Time) bool {
	if t.DeletedAt != nil || t.ArchivedAt != nil || t.Settled() || t.Snoozed(now) {
		return false
	}
	if rel := t.Lineage.RelationshipToParent; rel != nil && *rel == "subagent" {
		return false
	}
	return t.WorktreePath != nil && strings.TrimSpace(*t.WorktreePath) != ""
}

// ListThreadShells returns every active (non-archived) thread shell on the
// host's T3 Code server, from its HTTP shell snapshot.
func (c *Client) ListThreadShells(ctx context.Context) ([]ThreadShell, error) {
	session, err := c.EnsureSession(ctx, false)
	if err != nil {
		return nil, err
	}
	endpoint, err := url.JoinPath(session.Origin, "api", "orchestration", "shell")
	if err != nil {
		return nil, err
	}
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
		Threads []ThreadShell `json:"threads"`
	}
	if err := json.Unmarshal(body, &snapshot); err != nil {
		return nil, fmt.Errorf("decode T3 Code shell snapshot: %w", err)
	}
	return snapshot.Threads, nil
}
