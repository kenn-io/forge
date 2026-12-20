package localruntime

import (
	"context"
	"errors"
	"math"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
)

// ErrACPWorkloadUnavailable covers absent, replaced and incompatible owners.
var ErrACPWorkloadUnavailable = errors.New("ACP workload unavailable")

// ACPReportedCost is the last valid cumulative session cost this owner received.
// It can cover more than the retained turns and is never restored from disk.
type ACPReportedCost struct {
	Amount     float64
	Currency   string
	ReportedAt string
}

func (a *ACP) recordSessionCostLocked(cost *acpsdk.Cost) {
	if cost.Amount < 0 || math.IsNaN(cost.Amount) || math.IsInf(cost.Amount, 0) || len(cost.Currency) != 3 {
		return
	}
	for _, c := range cost.Currency {
		if c < 'A' || c > 'Z' {
			return
		}
	}
	a.reportedCost = &ACPReportedCost{Amount: cost.Amount, Currency: cost.Currency, ReportedAt: time.Now().UTC().Format(time.RFC3339)}
}

// ACPWorkload describes live owner state and the retained prompt turns.
// Autonomous work can set Background without contributing a turn.
type ACPWorkload struct {
	SessionCost               *ACPReportedCost
	ObservedAt                string
	Busy, Blocked, Background bool
	Queued                    int
	QueuePaused               bool

	Sample                                int
	PossiblyTruncated                     bool
	Open, Normal, Errored, Other, Unknown int
	Timed                                 int
	ElapsedSeconds                        int64
	LastEndedAt                           string
}

// Workload only projects counters. In particular, publishing a snapshot would
// read and index the transcript.
func (o *acpOwnerRPC) Workload(_ struct{}, reply *ACPWorkload) error {
	a := o.agent
	a.mu.Lock()
	defer a.mu.Unlock()
	select {
	case <-a.done:
		return ErrACPWorkloadUnavailable
	default:
	}
	now := time.Now().UTC()
	turns := a.state.Turns
	*reply = ACPWorkload{
		ObservedAt: now.Format(time.RFC3339),
		Busy:       a.state.Busy, Blocked: a.state.Blocked, Background: a.backgroundLocked(),
		Queued: len(a.state.Queue), QueuePaused: a.state.QueuePaused,
		Sample: len(turns), PossiblyTruncated: len(turns) >= acpTurnRecordLimit,
	}
	if a.reportedCost != nil {
		cost := *a.reportedCost
		reply.SessionCost = &cost
	}
	var latest time.Time
	for i, turn := range turns {
		start, err := time.Parse(time.RFC3339, turn.StartedAt)
		if err != nil || start.After(now) {
			reply.Unknown++
			continue
		}
		if turn.EndedAt == "" && reply.Busy && i == len(turns)-1 {
			reply.Open++
			continue
		}
		end, err := time.Parse(time.RFC3339, turn.EndedAt)
		if err != nil || end.Before(start) || end.After(now) {
			reply.Unknown++
			continue
		}
		reply.Timed++
		reply.ElapsedSeconds += end.Unix() - start.Unix()
		if reply.Timed == 1 || end.After(latest) {
			latest = end
			reply.LastEndedAt = end.UTC().Format(time.RFC3339)
		}
		switch {
		case turn.Error != "":
			reply.Errored++
		case turn.StopReason == string(acpsdk.StopReasonEndTurn):
			reply.Normal++
		case turn.StopReason != "":
			reply.Other++
		default:
			reply.Unknown++
		}
	}
	return nil
}

// ACPWorkload queries an existing attachment without opening or restoring a chat.
func (m *Manager) ACPWorkload(ctx context.Context, workspaceID, key string) (ACPWorkload, error) {
	if err := ctx.Err(); err != nil {
		return ACPWorkload{}, err
	}
	s, attachment := m.workloadOwner(workspaceID, key)
	if attachment == nil {
		return ACPWorkload{}, ErrACPWorkloadUnavailable
	}
	var reply ACPWorkload
	err := attachment.call(ctx, "ACP.Workload", struct{}{}, &reply)
	if ctx.Err() != nil {
		return ACPWorkload{}, ctx.Err()
	}
	current, owner := m.workloadOwner(workspaceID, key)
	if err != nil || current != s || owner != attachment {
		return ACPWorkload{}, ErrACPWorkloadUnavailable
	}
	return reply, nil
}

func (m *Manager) workloadOwner(workspaceID, key string) (*session, *acpAttachment) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[key]
	if s == nil {
		return nil, nil
	}
	info := s.snapshot()
	if info.WorkspaceID != workspaceID || info.Key != key || info.Kind != LaunchTargetACP || info.Status != SessionStatusRunning {
		return nil, nil
	}
	owner, _ := s.acp.(*acpAttachment)
	return s, owner
}
