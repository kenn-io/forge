package main

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/fleet"
)

func runCapacity(t *testing.T, configPath string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := newRootCommand(cliOptions{Stdout: &out})
	cmd.SetArgs(append([]string{"fleet", "capacity", "--config", configPath}, args...))
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

func TestFleetCapacityProjectedWorkload(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	hubID, selfID, offlineID := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	caps := &fleet.Capabilities{Commands: fleet.CommandCapabilities{WorktreeCreate: true}}
	caps.Features.TerminalBackend = "rex"
	local := fleet.RawSnapshot{
		NodeID: fleet.NodeID(selfID), Host: fleet.RawHost{Platform: "linux"}, Capabilities: caps,
		Sessions: []fleet.RawSession{
			{ScopedKey: "1", Status: "running"},
			{ScopedKey: "2", Status: "running"},
			{ScopedKey: "3", Status: "starting"},
			{ScopedKey: "4", Status: "parked"},
			{ScopedKey: "5", Status: "exited"},
			{ScopedKey: "6", Status: "error"},
		},
	}
	devbox := fleet.RawSnapshot{NodeID: "devbox:worker", Sessions: []fleet.RawSession{{ScopedKey: "7", Status: "running"}}}
	aggregate := fleet.BuildNeutralAggregate(
		fleet.RawSnapshot{NodeID: fleet.NodeID(hubID), Host: fleet.RawHost{Capacity: &fleet.HostCapacity{
			SampledAt: time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC), Load1: new(0.0),
			MemoryAvailableBytes: new(uint64(0)), MemoryTotalBytes: new(uint64(100)),
		}}},
		[]fleet.PeerResult{
			{NodeID: "devbox:worker", Role: fleet.RoleDevbox, Reachable: true, Raw: &devbox},
			{NodeID: fleet.NodeID(offlineID), Role: fleet.RoleSpoke, Err: new("timeout")},
		},
	)
	snapshot := fleet.ProjectForObserver(aggregate, local, fleet.Observer{Role: fleet.RoleSpoke, NodeID: fleet.NodeID(selfID)})
	snapshot.AggregateIncomplete = true

	requests := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Method + " " + r.URL.RequestURI()
		assert.Equal("Bearer capacity-token", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(json.MarshalWrite(w, snapshot))
	}))
	t.Cleanup(server.Close)
	cfg := archiveCLITestConfig(t, server.URL, "/demo", "capacity-token")

	out, err := runCapacity(t, cfg, "--include-peers", "--json")
	require.NoError(err)
	var got struct {
		AggregateIncomplete bool `json:"aggregateIncomplete"`
		Hosts               []struct {
			NodeID          string         `json:"nodeID"`
			Reachable       bool           `json:"reachable"`
			TerminalBackend string         `json:"terminalBackend"`
			Workload        map[string]int `json:"workload"`
			Capacity        map[string]any `json:"capacity"`
			Operations      map[string]struct {
				Available bool   `json:"available"`
				Reason    string `json:"unavailableReason"`
			} `json:"operationAvailability"`
		} `json:"hosts"`
	}
	require.NoError(json.Unmarshal([]byte(out), &got))
	assert.True(got.AggregateIncomplete)
	require.Len(got.Hosts, 4)
	hub, worker, offline, self := got.Hosts[0], got.Hosts[1], got.Hosts[2], got.Hosts[3]

	assert.Equal(hubID, hub.NodeID)
	assert.Equal(map[string]int{"running": 0, "starting": 0}, hub.Workload)
	assert.Equal(map[string]any{
		"state": "stale", "sampledAt": "2020-01-01T12:00:00Z", "load1": 0.0,
		"memoryAvailableBytes": 0.0, "memoryTotalBytes": 100.0,
	}, hub.Capacity)

	assert.Equal("devbox:worker", worker.NodeID)
	assert.True(worker.Reachable)
	assert.Nil(worker.Workload)
	assert.Equal("This devbox is available only from the hub's Forge.", worker.Operations["workspaceRead"].Reason)

	assert.Equal(offlineID, offline.NodeID)
	assert.False(offline.Reachable)
	assert.Nil(offline.Workload)
	assert.Equal("Host is offline.", offline.Operations["workspaceWrite"].Reason)

	assert.Equal(selfID, self.NodeID)
	assert.Equal("rex", self.TerminalBackend)
	assert.Equal(map[string]int{"running": 2, "starting": 1}, self.Workload)
	assert.True(self.Operations["workspaceWrite"].Available)
	assert.False(self.Operations["sessionEnsure"].Available)
	assert.Nil(self.Capacity)

	out, err = runCapacity(t, cfg)
	require.NoError(err)
	rows := make(map[string][]string)
	for line := range strings.Lines(out) {
		if fields := strings.Fields(line); len(fields) > 0 {
			rows[fields[0]] = append(rows[fields[0]], strings.Join(fields[1:], " "))
		}
	}
	assert.Equal([]string{"fleet snapshot incomplete"}, rows["Warning:"])
	assert.Equal([]string{"remote hub ? true ? true false false 0/0", "? 0 0/100 stale 2020-01-01T12:00:00Z"}, rows[hubID])
	assert.Equal([]string{"devbox devbox ? true ? false false false ?", "? ? ?/? not reported ?"}, rows["devbox:worker"])
	assert.Equal([]string{"self spoke linux true rex true false false 2/1", "? ? ?/? not reported ?"}, rows[selfID])

	assert.Equal("GET /demo/api/v1/snapshot?include_peers=true", <-requests)
	assert.Equal("GET /demo/api/v1/snapshot?include_peers=false", <-requests)
}

func TestFleetCapacityRequestFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	out, err := runCapacity(t, archiveCLITestConfig(t, server.URL, "/", ""), "--json")
	require.ErrorContains(t, err, "403")
	assert.Empty(t, out)
}

func TestFleetCapacityFreshness(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 30, 0, time.UTC)
	for _, tc := range []struct {
		at    time.Time
		state string
	}{
		{time.Date(2026, 1, 1, 11, 59, 59, 0, time.UTC), "stale"},
		{time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC), "fresh"},
		{time.Date(2026, 1, 1, 12, 0, 35, 0, time.UTC), "fresh"},
		{time.Date(2026, 1, 1, 12, 0, 36, 0, time.UTC), "future"},
	} {
		report := capacityReportFor(&generated.Snapshot{Hosts: []generated.HostSummary{
			{Capacity: &generated.HostCapacity{SampledAt: tc.at, LogicalCPUs: new(int64(4))}},
		}}, now)
		require.Len(t, report.Hosts, 1)
		require.NotNil(t, report.Hosts[0].Capacity)
		assert.Equal(t, tc.state, report.Hosts[0].Capacity.State, tc.at)
	}
}
