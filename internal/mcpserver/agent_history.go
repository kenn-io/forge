package mcpserver

type AgentHistory struct {
	Status       string             `json:"status"`
	Measurements *AgentMeasurements `json:"measurements,omitempty"`
}

// AgentSessionCost is the last valid cumulative cost reported to this owner.
// ReportedAt is when the owner received that report.
type AgentSessionCost struct {
	Amount     float64 `json:"amount"`
	Currency   string  `json:"currency"`
	ReportedAt string  `json:"reported_at"`
}

type AgentMeasurements struct {
	SessionCost *AgentSessionCost `json:"session_cost,omitempty"`
	ObservedAt  string            `json:"observed_at"`
	Busy        bool              `json:"busy"`
	Blocked     bool              `json:"blocked"`
	Background  bool              `json:"background"`
	Queued      int               `json:"queued"`
	QueuePaused bool              `json:"queue_paused"`

	Sample            int    `json:"sample"`
	PossiblyTruncated bool   `json:"possibly_truncated"`
	Open              int    `json:"open"`
	Normal            int    `json:"normal"`
	Errored           int    `json:"errored"`
	Other             int    `json:"other"`
	Unknown           int    `json:"unknown"`
	Timed             int    `json:"timed"`
	ElapsedSeconds    int64  `json:"elapsed_seconds"`
	LastEndedAt       string `json:"last_ended_at,omitempty"`
}
