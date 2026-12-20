package localruntime

import (
	"context"
	"encoding/json/v2"
	"math"
	"net"
	"net/rpc"
	"testing"
	"testing/synctest"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func workloadManager(t *testing.T, owner any) *Manager {
	t.Helper()
	server := rpc.NewServer()
	require.NoError(t, server.RegisterName("ACP", owner))
	clientConn, serverConn := net.Pipe()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		server.ServeConn(serverConn)
	}()
	attachment := &acpAttachment{
		key: "chat", workspaceID: "ws", client: rpc.NewClient(clientConn), done: make(chan struct{}),
	}
	t.Cleanup(func() {
		attachment.Detach()
		_ = serverConn.Close()
		<-stopped
	})
	return &Manager{sessions: map[string]*session{
		"chat": {info: SessionInfo{Key: "chat", WorkspaceID: "ws", Kind: LaunchTargetACP, Status: SessionStatusRunning}, acp: attachment},
	}}
}

func TestACPWorkload(t *testing.T) {
	t.Parallel()
	const private = "PRIVATE_FIXTURE"
	agent := &ACP{terminals: map[string]bool{"command": true}, state: ACPState{
		Busy: true, Blocked: true, QueuePaused: true,
		Messages: []ACPMessage{{Text: private}}, Queue: []ACPQueuedPrompt{{Text: private}, {Text: private}},
		Turns: []ACPTurnRecord{
			{StartedAt: "2026-01-01T00:00:00Z", EndedAt: "2026-01-01T00:00:12Z", StopReason: "end_turn", Sender: ACPSender{Name: private}},
			{StartedAt: "2026-01-01T00:00:15Z", EndedAt: "2026-01-01T01:00:20+01:00", StopReason: "end_turn", Error: private},
			{StartedAt: "2026-01-01T00:00:22Z", SubmissionID: private},
		},
	}}
	m := workloadManager(t, &acpOwnerRPC{agent: agent})
	got, err := m.ACPWorkload(t.Context(), "ws", "chat")
	require.NoError(t, err)
	encoded, err := json.Marshal(got)
	require.NoError(t, err)
	assert := assert.New(t)
	assert.NotContains(string(encoded), private)
	assert.Empty(agent.state.Messages[0].ID, "reading a snapshot would initialize the transcript")
	assert.Equal([5]int{3, 1, 1, 0, 1}, [5]int{got.Sample, got.Normal, got.Errored, got.Other, got.Open})
	assert.Equal(2, got.Timed)
	assert.Equal(int64(17), got.ElapsedSeconds)
	assert.Equal("2026-01-01T00:00:20Z", got.LastEndedAt)
	assert.True(got.Busy && got.Blocked && got.Background && got.QueuePaused)
	assert.Equal(2, got.Queued)
	assert.False(got.PossiblyTruncated)
	_, err = time.Parse(time.RFC3339, got.ObservedAt)
	assert.NoError(err)
}

func TestACPWorkloadWindow(t *testing.T) {
	t.Parallel()
	a := &ACP{}
	owner := &acpOwnerRPC{agent: a}
	var got ACPWorkload
	require.NoError(t, owner.Workload(struct{}{}, &got))
	assert := assert.New(t)
	assert.Zero(got.Sample)
	assert.Empty(got.LastEndedAt)
	const start = "2026-01-01T00:00:00Z"
	a.state.Turns = make([]ACPTurnRecord, 50)
	copy(a.state.Turns, []ACPTurnRecord{
		{StartedAt: start, EndedAt: "bad", StopReason: "end_turn"},
		{StartedAt: start, EndedAt: "2025-12-31T23:59:59Z", Error: "invalid"},
		{StartedAt: start, EndedAt: "2999-01-01T00:00:00Z", StopReason: "end_turn"},
		{StartedAt: start, EndedAt: start, Error: acpExitedDuringTurn},
		{StartedAt: start, EndedAt: start, StopReason: "cancelled"},
		{StartedAt: start, EndedAt: start},
		{StartedAt: start},
	})
	require.NoError(t, owner.Workload(struct{}{}, &got))
	assert.Equal(50, got.Sample)
	assert.True(got.PossiblyTruncated)
	assert.Equal(48, got.Unknown)
	assert.Equal(1, got.Errored)
	assert.Equal(1, got.Other)
	assert.Equal(3, got.Timed)
	assert.Zero(got.ElapsedSeconds)
	assert.Equal(start, got.LastEndedAt)
}

type workloadProbe struct {
	read func()
}

func (p workloadProbe) Workload(_ struct{}, reply *ACPWorkload) error {
	p.read()
	reply.Sample = 5
	return nil
}

func TestACPWorkloadIdentity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	require := require.New(t)
	calls := 0
	m := workloadManager(t, workloadProbe{read: func() { calls++ }})
	s := m.sessions["chat"]
	_, err := m.ACPWorkload(ctx, "foreign", "chat")
	require.ErrorIs(err, ErrACPWorkloadUnavailable)
	s.info.Status = SessionStatusExited
	_, err = m.ACPWorkload(ctx, "ws", "chat")
	require.ErrorIs(err, ErrACPWorkloadUnavailable)
	s.info.Status = SessionStatusRunning
	s.info.Kind = LaunchTargetShell
	_, err = m.ACPWorkload(ctx, "ws", "chat")
	require.ErrorIs(err, ErrACPWorkloadUnavailable)
	s.info.Kind = LaunchTargetACP
	delete(m.sessions, "chat") // Dormant and mirrored chats have no attached session.
	_, err = m.ACPWorkload(ctx, "ws", "chat")
	require.ErrorIs(err, ErrACPWorkloadUnavailable)
	assert.Zero(t, calls)
	offline := workloadManager(t, &acpOwnerRPC{agent: &ACP{}})
	offline.sessions["chat"].acp.Detach()
	_, err = offline.ACPWorkload(ctx, "ws", "chat")
	require.ErrorIs(err, ErrACPWorkloadUnavailable)
	old := workloadManager(t, &ACPExitDuringCommand{})
	_, err = old.ACPWorkload(ctx, "ws", "chat")
	require.ErrorIs(err, ErrACPWorkloadUnavailable)
	var replaced *Manager
	replaced = workloadManager(t, workloadProbe{read: func() {
		replaced.mu.Lock()
		defer replaced.mu.Unlock()
		previous := replaced.sessions["chat"]
		replaced.sessions["chat"] = &session{info: previous.info, acp: previous.acp}
	}})
	got, err := replaced.ACPWorkload(ctx, "ws", "chat")
	require.ErrorIs(err, ErrACPWorkloadUnavailable)
	assert.Zero(t, got)
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	interrupted := workloadManager(t, workloadProbe{read: cancel})
	_, err = interrupted.ACPWorkload(cancelCtx, "ws", "chat")
	require.ErrorIs(err, context.Canceled)
}

func FuzzACPWorkload(f *testing.F) {
	f.Add("2026-01-01T00:00:00Z", "2026-01-01T00:00:01Z", "end_turn", false)
	f.Add("invalid", "", "", true)
	f.Fuzz(func(t *testing.T, start, end, reason string, busy bool) {
		owner := &acpOwnerRPC{agent: &ACP{state: ACPState{
			Busy: busy, Turns: []ACPTurnRecord{{StartedAt: start, EndedAt: end, StopReason: reason}},
		}}}
		var got ACPWorkload
		require.NoError(t, owner.Workload(struct{}{}, &got))
		assert.Equal(t, 1, got.Open+got.Normal+got.Errored+got.Other+got.Unknown)
		assert.GreaterOrEqual(t, got.ElapsedSeconds, int64(0))
		assert.Equal(t, got.Timed == 1, got.LastEndedAt != "")
	})
}

func TestACPWorkloadSessionCost(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testACPWorkloadSessionCost)
}

func testACPWorkloadSessionCost(t *testing.T) {
	t.Helper()
	require := require.New(t)
	agent := &ACP{}
	m := workloadManager(t, &acpOwnerRPC{agent: agent})
	read := func() *ACPReportedCost {
		t.Helper()
		workload, err := m.ACPWorkload(t.Context(), "ws", "chat")
		require.NoError(err)
		return workload.SessionCost
	}
	update := func(amount float64, currency string) {
		t.Helper()
		acpUpdate(t, agent, acpsdk.SessionUpdate{UsageUpdate: &acpsdk.SessionUsageUpdate{
			Cost: &acpsdk.Cost{Amount: amount, Currency: currency},
		}})
	}
	assert := assert.New(t)
	assert.Nil(read())
	update(10, "USD")
	assert.Nil(read(), "usage before the session ID arrives cannot be attributed")
	agent.sessionID = "session"
	require.NoError(agent.SessionUpdate(t.Context(), acpsdk.SessionNotification{
		SessionId: "foreign", Update: acpsdk.SessionUpdate{UsageUpdate: &acpsdk.SessionUsageUpdate{
			Cost: &acpsdk.Cost{Amount: 10, Currency: "USD"},
		}},
	}))
	assert.Nil(read())
	agent.replaying = true
	update(10, "USD")
	agent.importing = true
	update(10, "USD")
	agent.replaying = false
	agent.importing = false
	assert.Nil(read())
	update(-1, "USD")
	assert.Nil(read(), "invalid usage cannot establish an initial cost")
	update(0, "USD")
	zero := read()
	require.NotNil(zero)
	assert.Zero(zero.Amount)
	assert.Equal("USD", zero.Currency)
	_, err := time.Parse(time.RFC3339, zero.ReportedAt)
	require.NoError(err)
	time.Sleep(time.Second) // Advance the fake clock past reported_at's precision.
	update(-1, "EUR")
	assert.Equal(zero, read())
	update(1.25, "USD")
	update(1.25, "USD")
	update(2, "USD")
	acpUpdate(t, agent, acpsdk.SessionUpdate{UsageUpdate: &acpsdk.SessionUsageUpdate{}})
	latest := read()
	require.NotNil(latest)
	assert.InDelta(2, latest.Amount, 0)
	update(0.5, "EUR")
	latest = read()
	require.NotNil(latest)
	assert.Equal("EUR", latest.Currency)
	assert.InDelta(0.5, latest.Amount, 0)
	time.Sleep(time.Second)
	for _, invalid := range []acpsdk.Cost{
		{Amount: -1, Currency: "USD"},
		{Amount: math.NaN(), Currency: "USD"},
		{Amount: math.Inf(1), Currency: "USD"},
		{Amount: 1, Currency: "usd"},
		{Amount: 1, Currency: "PRIVATE_FIXTURE"},
	} {
		update(invalid.Amount, invalid.Currency)
		assert.Equal(latest, read(), "invalid usage must preserve the amount, currency and original receipt time")
	}
	update(0, "USD")
	recovered := read()
	require.NotNil(recovered)
	assert.Zero(recovered.Amount)
	assert.Equal("USD", recovered.Currency)
	assert.NotEqual(latest.ReportedAt, recovered.ReportedAt)
	m = workloadManager(t, &acpOwnerRPC{agent: &ACP{sessionID: "session"}})
	assert.Nil(read())
}
