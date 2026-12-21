package kata

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/kata"
	katagenerated "go.kenn.io/kata/pkg/client/generated"
)

// WorklistCheck names a provider subject and the exact direct link to inspect.
type WorklistCheck struct {
	Subject  db.WorkspaceSubjectKey
	DaemonID string
	Task     kata.TaskKey
	Requires []kata.TaskKey
}

// CheckWorklist returns observations in request order. Neither worklist marks
// nor provider state establish anything about Kata readiness.
func (h *Handler) CheckWorklist(ctx context.Context, checks []WorklistCheck) []kata.WorklistEvidence {
	ctx, cancel := context.WithTimeout(ctx, kataLinkHydrationTimeout)
	defer cancel()
	out := make([]kata.WorklistEvidence, len(checks))
	groups := make(map[string][]int)
	for i, check := range checks {
		out[i] = kata.UnknownWorklistEvidence("unavailable", check.Requires)
		if check.Subject.RepoID == 0 {
			continue
		}
		matches, err := h.matchesWorklistLink(ctx, check)
		if err != nil || ctx.Err() != nil {
			continue
		}
		if !matches {
			out[i].UnknownReason = "link_mismatch"
			continue
		}
		groups[check.DaemonID] = append(groups[check.DaemonID], i)
	}
	var wg sync.WaitGroup
	for daemonID, indices := range groups {
		wg.Go(func() {
			global, local := h.kataLinkHydrationSlots(daemonID)
			if !acquireKataHydrationSlot(ctx, local) {
				return
			}
			defer func() { <-local }()
			if !acquireKataHydrationSlot(ctx, global) {
				return
			}
			defer func() { <-global }()
			client, problem := h.kataClientForDaemon(daemonID)
			if problem != nil {
				return
			}
			health, err := client.Health(ctx)
			if err != nil || health.State != "connected" {
				return
			}
			reads := worklistReads{
				client:  client,
				details: make(map[string]*worklistObservation),
				ready:   make(map[int64]map[kata.TaskKey]int64),
			}
			for _, i := range indices {
				if ctx.Err() != nil {
					break
				}
				reads.observe(ctx, checks[i].Task, &out[i])
			}
			// A later task may expose a contradictory peer status for a
			// previously read prerequisite. Publish its facts only once
			// all of the daemon's observations have been reconciled.
			for _, observed := range reads.details {
				if observed != nil {
					for _, dst := range observed.dependents {
						*dst = observed.closure
					}
				}
			}
		})
	}
	wg.Wait()
	return out
}

func (h *Handler) matchesWorklistLink(ctx context.Context, check WorklistCheck) (bool, error) {
	var kind db.KataLinkSubjectKind
	switch check.Subject.ItemType {
	case "issue":
		kind = db.KataLinkSubjectIssue
	case "pr":
		kind = db.KataLinkSubjectPullRequest
	default:
		return false, fmt.Errorf("unsupported worklist item type %q", check.Subject.ItemType)
	}
	subject, err := h.providerSubjectByRepoID(ctx, kind, check.Subject.RepoID, check.Subject.ItemNumber)
	if err != nil {
		return false, err
	}
	links, err := h.db.ListKataIssueLinks(ctx, subject)
	if err != nil {
		return false, err
	}
	matches := 0
	for _, link := range links {
		if link.DaemonID == check.DaemonID && link.ProjectUID == check.Task.ProjectUID && link.IssueUID == check.Task.IssueUID {
			matches++
		}
	}
	return matches == 1, nil
}

// Store only the projection for this request, including negative lookups.
// Detail reads are by UID; check the expected project on every use.
type worklistReads struct {
	client  *kataDaemonClient
	details map[string]*worklistObservation
	ready   map[int64]map[kata.TaskKey]int64
}

type worklistIssue struct {
	UID        string  `json:"uid"`
	ProjectUID string  `json:"project_uid"`
	ProjectID  int64   `json:"project_id"`
	Revision   int64   `json:"revision"`
	Status     string  `json:"status"`
	DeletedAt  *string `json:"deleted_at"`
}

func (i worklistIssue) valid() bool {
	return i.UID != "" && i.ProjectUID != "" && i.ProjectID > 0 && i.Revision > 0 && i.DeletedAt == nil && (i.Status == "open" || i.Status == "closed")
}

type worklistDetail struct {
	Issue struct {
		worklistIssue
		Owner        string `json:"owner"`
		ClosedReason string `json:"closed_reason"`
		Metadata     struct {
			Attention string `json:"work.attention"`
		} `json:"metadata"`
	} `json:"issue"`
	Links []struct {
		Type string `json:"type"`
		From struct {
			UID    string `json:"uid"`
			Status string `json:"status"`
		} `json:"from"`
		To struct {
			UID string `json:"uid"`
		} `json:"to"`
	} `json:"links"`
	Claim         *struct{}                        `json:"claim"`
	Lease         *struct{}                        `json:"lease"`
	PendingClaims []struct{}                       `json:"pending_claims"`
	PendingLeases []struct{}                       `json:"pending_leases"`
	CloseEventUID string                           `json:"close_event_uid"`
	CloseEvidence []katagenerated.RetainedEvidence `json:"close_evidence"`
	Verification  *struct {
		OpenRefutations []struct{} `json:"open_refutations"`
	} `json:"verification"`
}

type worklistObservation struct {
	worklistIssue
	owned, claimed, pending bool
	attention               string
	incoming                map[string]string
	closure                 kata.PrerequisiteEvidence
	dependents              []*kata.PrerequisiteEvidence
}

func (r *worklistReads) detail(ctx context.Context, key kata.TaskKey) *worklistObservation {
	d, ok := r.details[key.IssueUID]
	if !ok {
		var detail worklistDetail
		raw, err := r.client.IssueDetail(ctx, key.IssueUID)
		if err == nil && json.Unmarshal(raw, &detail) == nil && detail.Issue.valid() && detail.Issue.UID == key.IssueUID {
			d = &worklistObservation{
				worklistIssue: detail.Issue.worklistIssue,
				owned:         detail.Issue.Owner != "",
				claimed:       detail.Lease != nil || detail.Claim != nil,
				pending:       len(detail.PendingLeases)+len(detail.PendingClaims) > 0,
				attention:     detail.Issue.Metadata.Attention,
				incoming:      detail.incoming(),
			}
			detail.closure(&d.closure)
		}
		r.details[key.IssueUID] = d
	}
	if d == nil || d.ProjectUID != key.ProjectUID {
		return nil
	}
	return d
}

func (c *kataDaemonClient) readyRevisions(ctx context.Context, id int64, projectUID string) map[kata.TaskKey]int64 {
	result, err := c.get(ctx, fmt.Sprintf("/api/v1/projects/%d/ready", id), nil, maxKataDaemonReadBytes)
	if err != nil || result.status != http.StatusOK {
		return nil
	}
	var payload struct {
		Issues []worklistIssue `json:"issues"`
	}
	if json.Unmarshal(result.body, &payload) != nil || payload.Issues == nil {
		return nil
	}
	out := make(map[kata.TaskKey]int64, len(payload.Issues))
	for _, issue := range payload.Issues {
		key := kata.TaskKey{ProjectUID: issue.ProjectUID, IssueUID: issue.UID}
		if !issue.valid() || issue.ProjectID != id || issue.ProjectUID != projectUID || issue.Status != "open" || out[key] != 0 {
			return nil
		}
		out[key] = issue.Revision
	}
	return out
}

func (r *worklistReads) observe(ctx context.Context, key kata.TaskKey, out *kata.WorklistEvidence) {
	d := r.detail(ctx, key)
	if d == nil {
		return
	}
	issue := d.worklistIssue
	out.UnknownReason = ""
	out.Status, out.Revision = issue.Status, issue.Revision
	out.Owned = new(d.owned)
	// Insecure read-only daemons can omit claim hydration altogether.
	if d.claimed {
		out.Claimed = new(true)
	}
	if d.pending {
		out.PendingClaim = new(true)
	}
	switch d.attention {
	case "", "ok", "needs-human", "stuck":
		out.Attention = d.attention
	default:
		out.UnknownReason = "attention_unknown"
	}
	ready, ok := r.ready[issue.ProjectID]
	if !ok {
		ready = r.client.readyRevisions(ctx, issue.ProjectID, key.ProjectUID)
		r.ready[issue.ProjectID] = ready
	}
	if ready == nil {
		out.UnknownReason = "ready_unknown"
	} else {
		revision, found := ready[key]
		out.Ready = new(found)
		if found {
			out.ReadyRevision = revision
			out.SameRevision = new(revision == issue.Revision)
		}
		if found && (revision != issue.Revision || issue.Status != "open") {
			out.UnknownReason = "revision_mismatch"
		}
	}
	r.observeLinks(ctx, d.incoming, out)
}

func (r *worklistReads) observeLinks(ctx context.Context, incoming map[string]string, out *kata.WorklistEvidence) {
	if incoming == nil {
		out.UnknownReason = "links_unknown"
		return
	}
	unexpected := len(incoming)
	missing, unverified := false, false
	for i := range out.Requires {
		dep := &out.Requires[i]
		peerStatus, linked := incoming[dep.IssueUID]
		if !linked {
			dep.Linked = new(false)
			missing = true
			dep.UnknownReason = "link_missing"
			continue
		}
		unexpected--
		p := r.detail(ctx, dep.TaskKey)
		if p == nil {
			dep.UnknownReason = "unavailable"
			unverified = true
			continue
		}
		if peerStatus != "" && peerStatus != p.Status {
			p.closure = kata.PrerequisiteEvidence{TaskKey: dep.TaskKey, Linked: new(true), UnknownReason: "status_conflict"}
		}
		p.dependents = append(p.dependents, dep)
	}
	switch {
	case missing || unexpected != 0:
		out.LinksMatch = new(false)
	case !unverified:
		out.LinksMatch = new(true)
	}
	out.UnexpectedLinks = new(unexpected)
}

func (d *worklistDetail) incoming() map[string]string {
	if d.Links == nil {
		return nil
	}
	incoming := map[string]string{}
	for _, link := range d.Links {
		if link.Type == "" {
			return nil
		}
		if link.Type != "blocks" {
			continue
		}
		from, to := link.From.UID, link.To.UID
		if from == "" || to == "" || from == to || (from != d.Issue.UID && to != d.Issue.UID) {
			return nil
		}
		if to == d.Issue.UID {
			if _, duplicate := incoming[from]; duplicate {
				return nil
			}
			incoming[from] = link.From.Status
		}
	}
	return incoming
}

func (d *worklistDetail) closure(out *kata.PrerequisiteEvidence) {
	out.TaskKey = kata.TaskKey{ProjectUID: d.Issue.ProjectUID, IssueUID: d.Issue.UID}
	out.Linked = new(true)
	out.Status = d.Issue.Status
	if out.Status != "closed" {
		return
	}
	switch d.Issue.ClosedReason {
	case "done", "wontfix", "duplicate", "superseded", "audit-no-change":
		out.ClosedReason = d.Issue.ClosedReason
	default:
		out.UnknownReason = "reason_unknown"
	}
	if strings.TrimSpace(d.CloseEventUID) == "" || d.CloseEvidence == nil {
		out.UnknownReason = "evidence_unknown"
		return
	}
	contested := d.Verification != nil && len(d.Verification.OpenRefutations) > 0
	for _, e := range d.CloseEvidence {
		if !populatedEvidence(e) {
			out.UnknownReason = "evidence_unknown"
			return
		}
		contested = contested || e.Type == "refuted"
	}
	out.Contested = new(contested)
	out.EvidencePresent = new(len(d.CloseEvidence) > 0)
}

func populatedEvidence(e katagenerated.RetainedEvidence) bool {
	var value *string
	switch e.Type {
	case "commit":
		value = e.Sha
	case "pr":
		value = e.URL
	case "test":
		value = e.Command
	case "external":
		value = e.Account
	case "duplicate-of", "superseded-by":
		value = e.IssueRef
	case "no-change-audit":
		value = e.Rationale
	case "confirmed", "refuted":
		value = e.Comment
	case "attachment":
		value = e.AttachmentID
	case "file":
		return e.File != nil && strings.TrimSpace(e.File.Source) != "" && strings.TrimSpace(e.File.Path) != ""
	case "reviewed-paths":
		for _, path := range e.Paths {
			if strings.TrimSpace(path) == "" {
				return false
			}
		}
		return len(e.Paths) > 0
	}
	return value != nil && strings.TrimSpace(*value) != ""
}
