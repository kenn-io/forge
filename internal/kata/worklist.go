package kata

// TaskKey pins a task to its expected project on one daemon.
type TaskKey struct {
	ProjectUID string `json:"project_uid"`
	IssueUID   string `json:"issue_uid"`
}

// WorklistEvidence describes one fresh read. A nil fact is unknown or
// inapplicable, never an implied false. Only caller-supplied keys are returned.
type WorklistEvidence struct {
	ObservedAt      string                 `json:"observed_at"`
	UnknownReason   string                 `json:"unknown_reason,omitempty"`
	Status          string                 `json:"status,omitempty"`
	Revision        int64                  `json:"revision,omitempty"`
	Ready           *bool                  `json:"ready,omitempty"`
	ReadyRevision   int64                  `json:"ready_revision,omitempty"`
	SameRevision    *bool                  `json:"same_revision,omitempty"`
	Owned           *bool                  `json:"owned,omitempty"`
	Claimed         *bool                  `json:"claimed,omitempty"`
	PendingClaim    *bool                  `json:"pending_claim,omitempty"`
	Attention       string                 `json:"attention,omitempty"`
	LinksMatch      *bool                  `json:"links_match,omitempty"`
	UnexpectedLinks *int                   `json:"unexpected_links,omitempty"`
	Requires        []PrerequisiteEvidence `json:"requires"`
}

type PrerequisiteEvidence struct {
	TaskKey
	Linked          *bool  `json:"linked,omitempty"`
	Status          string `json:"status,omitempty"`
	ClosedReason    string `json:"closed_reason,omitempty"`
	EvidencePresent *bool  `json:"evidence_present,omitempty"`
	Contested       *bool  `json:"contested,omitempty"`
	UnknownReason   string `json:"unknown_reason,omitempty"`
}

func UnknownWorklistEvidence(reason string, requires []TaskKey) WorklistEvidence {
	out := WorklistEvidence{UnknownReason: reason, Requires: make([]PrerequisiteEvidence, len(requires))}
	for i, key := range requires {
		out.Requires[i].TaskKey = key
	}
	return out
}
