package main

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/apiclient/generated"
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
	requests := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Method + " " + r.URL.RequestURI()
		assert.Equal(t, "Bearer capacity-token", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"aggregateIncomplete":true,"hosts":[
  {"id":"b","nodeID":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","kind":"remote","federationRole":"hub","name":"same","reachable":true},
  {"id":"a","nodeID":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","kind":"self","federationRole":"spoke","name":"same","reachable":true,"tmuxLastPolledAt":"2020-01-01T00:00:00Z","operationAvailability":{"sessionEnsure":{"available":false},"workspaceWrite":{"available":true}}},
  {"id":"c","nodeID":"cccccccccccccccccccccccccccccccc","kind":"remote","reachable":false,"error":"/private/canary"},
  {"id":"d","nodeID":"devbox:worker","kind":"devbox","federationRole":"devbox","reachable":true,"tmuxLastPolledAt":"2021-01-01T00:00:00Z"}],
  "sessions":[{"hostID":"a","id":"1","status":"running","scopedKey":"/private/canary%s"},
  {"hostID":"a","id":"1","status":"running"},{"hostID":"a","id":"2","status":"parked"},
  {"hostID":"a","id":"3","status":"exited"},{"hostID":"b","id":"1","status":"starting"}]}`, strings.Repeat("x", 1<<20))
	}))
	t.Cleanup(server.Close)
	cfg := archiveCLITestConfig(t, server.URL, "/demo", "capacity-token")
	out, err := runCapacity(t, cfg, "--include-peers", "--json")
	require.NoError(t, err)
	assert.NotContains(t, out, "canary")
	var got struct {
		AggregateIncomplete bool `json:"aggregateIncomplete"`
		Hosts               []struct {
			NodeID     string           `json:"nodeID"`
			Workload   any              `json:"workload"`
			Reason     string           `json:"reason"`
			Operations map[string]*bool `json:"operationAvailability"`
			TmuxState  string           `json:"tmuxState"`
		} `json:"hosts"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	require.Len(t, got.Hosts, 4)
	assert.True(t, got.AggregateIncomplete)
	a, b, c, d := got.Hosts[0], got.Hosts[1], got.Hosts[2], got.Hosts[3]
	assert.Equal(t, strings.Repeat("a", 32), a.NodeID)
	assert.Equal(t, map[string]any{"running": 1.0, "starting": 0.0, "other": 0.0}, a.Workload)
	assert.Equal(t, map[string]any{"running": 0.0, "starting": 1.0, "other": 0.0}, b.Workload)
	assert.Nil(t, c.Workload)
	assert.Equal(t, "offline", c.Reason)
	assert.Nil(t, d.Workload)
	assert.Equal(t, "summaryOnly", d.Reason)
	assert.Equal(t, "unknown", d.TmuxState)
	assert.Equal(t, "stale", a.TmuxState)
	assert.Equal(t, map[string]*bool{"workspaceWrite": new(true), "sessionEnsure": new(false), "worktreeCreate": nil}, a.Operations)
	out, err = runCapacity(t, cfg)
	require.NoError(t, err)
	assert.Contains(t, out, "incomplete")
	assert.NotContains(t, out, "canary")
	assert.NotContains(t, out, b.NodeID)
	require.Len(t, requests, 2)
	assert.Equal(t, "GET /demo/api/v1/snapshot?include_peers=true", <-requests)
	assert.Equal(t, "GET /demo/api/v1/snapshot", <-requests)
}

func TestFleetCapacityAmbiguous(t *testing.T) {
	a := generated.HostSummary{Kind: "self", ID: "one", NodeID: strings.Repeat("a", 32), Reachable: true}
	b := generated.HostSummary{Kind: "remote", ID: "two", NodeID: a.NodeID, Reachable: true}
	mismatch := a
	mismatch.ConfigKey = strings.Repeat("b", 32)
	for _, s := range []generated.Snapshot{
		{Hosts: []generated.HostSummary{mismatch}},
		{Hosts: []generated.HostSummary{a, b}},
		{Hosts: []generated.HostSummary{a}, Sessions: []generated.SessionSummary{{ID: "x", HostID: "one", Status: "running"}, {ID: "x", HostID: "one", Status: "error"}}},
	} {
		got, err := capacityReportFor(s, time.Now(), true)
		require.NoError(t, err)
		require.Len(t, got.Hosts, len(s.Hosts))
		for _, h := range got.Hosts {
			assert.Nil(t, h.Workload)
			assert.Equal(t, "ambiguous", h.Reason)
		}
	}
}

func TestFleetCapacityFailure(t *testing.T) {
	var redirects atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirects.Add(1) }))
	t.Cleanup(other.Close)
	for _, tc := range []struct {
		name string
		code int
		body string
	}{
		{"403", http.StatusForbidden, `{"detail":"/private/canary"}`},
		{"302", http.StatusFound, ""},
		{"decode", http.StatusOK, "/private/canary"},
		{"self", http.StatusOK, `{"hosts":[]}`},
		{"timeout", http.StatusOK, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.name == "timeout" {
					<-r.Context().Done()
					return
				}
				w.Header().Set("Location", other.URL)
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(server.Close)
			cfg := archiveCLITestConfig(t, server.URL, "/", "")
			args := []string{"--json"}
			if tc.name == "timeout" {
				args = append(args, "--timeout", "100ms")
			}
			out, err := runCapacity(t, cfg, args...)
			require.ErrorContains(t, err, tc.name)
			assert.NotContains(t, err.Error(), "canary")
			assert.Empty(t, out)
		})
	}
	assert.Zero(t, redirects.Load())
}

func TestFleetCapacityMissingObservations(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	self := generated.HostSummary{
		ID: "one", NodeID: strings.Repeat("a", 32), Kind: "self", Reachable: true, FederationRole: "hub",
		Platform:     "/private/canary",
		Capabilities: &generated.Capabilities{Features: generated.FeatureCapabilities{TerminalBackend: new("\033[31mcanary")}},
	}
	snapshot := generated.Snapshot{Hosts: []generated.HostSummary{self}}
	report, err := capacityReportFor(snapshot, now, false)
	require.NoError(t, err)
	require.Len(t, report.Hosts, 1)
	assert.Nil(t, report.Hosts[0].Workload)
	assert.Equal(t, "missing", report.Hosts[0].Reason)
	for _, asJSON := range []bool{false, true} {
		var buf bytes.Buffer
		require.NoError(t, writeCapacity(&buf, report, asJSON))
		assert.NotContains(t, buf.String(), "canary")
	}
	snapshot.Sessions = []generated.SessionSummary{}
	for _, poll := range []string{"2026-01-01T12:00:01Z", "bad", ""} {
		snapshot.Hosts[0].TmuxLastPolledAt = &poll
		report, err = capacityReportFor(snapshot, now, false)
		require.NoError(t, err)
		assert.Equal(t, "unknown", report.Hosts[0].TmuxState)
		assert.Nil(t, report.Hosts[0].TmuxPolledAt)
		assert.Equal(t, &visibleWorkload{}, report.Hosts[0].Workload)
	}
	snapshot.Hosts[0].ErrorData = new("failed")
	report, err = capacityReportFor(snapshot, now, false)
	require.NoError(t, err)
	assert.Nil(t, report.Hosts[0].Workload)
	assert.Equal(t, "error", report.Hosts[0].Reason)
}
