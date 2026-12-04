package fleetapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/federation"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/fleet"
	"go.kenn.io/forge/internal/fleettunnel"
	"go.kenn.io/forge/internal/server/workspaceapi"
	"go.kenn.io/forge/internal/testutil/dbtest"
)

func TestBuildFleetSnapshotMergesMemberAndDegrades(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/snapshot/raw" {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"protocolVersion":` + strconv.Itoa(federation.ProtocolVersion) + `,"nodeID":"` + testMemberNodeID + `","baseURL":"https://untrusted.example","host":{"hostname":"mbp","platform":"macos"},"projects":[{"scopedKey":"repo:/x","name":"x","rootPath":"/x"}]}`))
	}))
	defer peer.Close()

	srv := New(Deps{DB: dbtest.Open(t)})
	configureTestMembers(t, srv, testTLSClient(t, peer),
		config.FleetMember{NodeID: testMemberNodeID, Name: "mbp", BaseURL: peer.URL},
		config.FleetMember{NodeID: "cccccccccccccccccccccccccccccccc", Name: "epyc", BaseURL: "https://127.0.0.1:1"},
	)

	snap, err := srv.buildFleetSnapshot(t.Context(), true)
	require.NoError(err)
	var reachable, down int
	for _, h := range snap.Hosts {
		assert.Equal(h.ConfigKey, h.NodeID)
		if h.NodeID == testHubNodeID {
			assert.Equal(fleet.RoleHub, h.FederationRole)
			assert.Equal("https://hub.example", h.BaseURL)
		}
		if h.NodeID == testMemberNodeID {
			assert.Equal(fleet.RoleSpoke, h.FederationRole)
			assert.Equal(peer.URL, h.BaseURL)
		}
		if h.Reachable {
			reachable++
		} else {
			down++
		}
	}
	assert.GreaterOrEqual(reachable, 2, "want self+mbp reachable, hosts=%+v", snap.Hosts)
	assert.Equal(1, down, "want 1 unreachable (epyc)")
}

func TestBuildFleetSnapshotFetchesMembersAndExecutionTargetsTogether(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	targetStarted := make(chan struct{})
	peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-targetStarted:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"protocolVersion":` + strconv.Itoa(federation.ProtocolVersion) + `,"nodeID":"` + testMemberNodeID + `","host":{"hostname":"member","platform":"linux"}}`))
	}))
	t.Cleanup(peer.Close)
	server := New(Deps{
		DB: dbtest.Open(t),
		ExecutionTargets: func(context.Context, time.Duration) []fleet.PeerResult {
			close(targetStarted)
			return []fleet.PeerResult{{
				NodeID: "devbox:compute-a", Name: "Compute A", Role: fleet.RoleDevbox, Reachable: true,
				Raw: &fleet.RawSnapshot{NodeID: "devbox:compute-a", Host: fleet.RawHost{Hostname: "worker", Platform: "linux"}},
			}}
		},
	})
	configureTestMembers(t, server, testTLSClient(t, peer), config.FleetMember{
		NodeID: testMemberNodeID, Name: "member", BaseURL: peer.URL,
	})

	snapshot, err := server.buildFleetSnapshot(t.Context(), true)
	require.NoError(err)
	require.Len(snapshot.Hosts, 3)
	for _, host := range snapshot.Hosts {
		assert.True(host.Reachable, "host %s must not time out waiting for the other batch to start", host.ConfigKey)
	}
}

func TestBuildFleetSnapshotExplainsInactivePeerFederation(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	peer := httptest.NewTLSServer(http.HandlerFunc(func(
		writer http.ResponseWriter, _ *http.Request,
	) {
		writer.Header().Set("Content-Type", "application/problem+json")
		writer.WriteHeader(http.StatusForbidden)
		_, _ = writer.Write([]byte(`{
			"title":"Forbidden",
			"status":403,
			"detail":"federation credential is not attached to an authorized enrollment",
			"code":"forbidden",
			"details":{"reason":"federationEnrollmentInactive"}
		}`))
	}))
	t.Cleanup(peer.Close)

	server := New(Deps{DB: dbtest.Open(t)})
	configureTestMembers(t, server, testTLSClient(t, peer), config.FleetMember{
		NodeID: testMemberNodeID, Name: "member", BaseURL: peer.URL,
	})

	snapshot, err := server.buildFleetSnapshot(t.Context(), true)
	require.NoError(err)
	for _, host := range snapshot.Hosts {
		if host.ConfigKey != testMemberNodeID {
			continue
		}
		require.NotNil(host.Error)
		assert.Equal(
			"peer fleet authorization is inactive; check its service startup logs and hub connectivity",
			*host.Error,
		)
		return
	}
	require.FailNow("member host missing from hub projection")
}

func TestBuildFleetSnapshotSkipsMembersWhenFederationDisabled(t *testing.T) {
	peerRequests := 0
	peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peerRequests++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"protocolVersion":` + strconv.Itoa(federation.ProtocolVersion) + `,"nodeID":"` + testMemberNodeID + `","host":{"hostname":"mbp","platform":"macos"}}`))
	}))
	defer peer.Close()

	srv := New(Deps{DB: dbtest.Open(t), NodeID: testHubNodeID})
	srv.ApplyConfig(ConfigSnapshot{Fleet: config.Fleet{
		Role:    config.FleetRoleHub,
		Members: []config.FleetMember{{NodeID: testMemberNodeID, Name: "mbp", BaseURL: peer.URL}},
	}})

	snap, err := srv.buildFleetSnapshot(t.Context(), true)
	require.NoError(t, err)
	require.Len(t, snap.Hosts, 1, "disabled federation must return local host only")
	assert.Equal(t, 0, peerRequests, "disabled federation must not fetch members")
}

func TestBuildFleetSnapshotLocalOnly(t *testing.T) {
	srv := &Handler{db: dbtest.Open(t), config: ConfigSnapshot{}}
	snap, err := srv.buildFleetSnapshot(t.Context(), false)
	require.NoError(t, err)
	require.Len(t, snap.Hosts, 1, "local-only build must yield exactly one self host")
	assert.True(t, snap.Hosts[0].Reachable, "self host must be reachable")
}

func TestBuildFleetSnapshotDefaultsToFleetNamespace(t *testing.T) {
	// The snapshot derives IDs under the default fleet namespace and the
	// daemon's stable node ID, so output is byte-stable.
	require := require.New(t)
	assert := assert.New(t)
	srv := New(Deps{DB: dbtest.Open(t), NodeID: testHubNodeID})

	snap, err := srv.buildFleetSnapshot(t.Context(), false)
	require.NoError(err)
	require.Len(snap.Hosts, 1)
	assert.Equal(testHubNodeID, snap.Hosts[0].ConfigKey)
	assert.Equal(fleet.DefaultIdentity().HostID(testHubNodeID), snap.Hosts[0].ID)
}

func TestHubProjectionKeepsDirectMemberWorkspaceRouting(t *testing.T) {
	peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"protocolVersion":` + strconv.Itoa(federation.ProtocolVersion) + `,"nodeID":"` +
			testMemberNodeID + `","host":{"hostname":"mbp","platform":"macos"}}`))
	}))
	defer peer.Close()

	server := New(Deps{DB: dbtest.Open(t)})
	configureTestMembers(t, server, testTLSClient(t, peer), config.FleetMember{
		NodeID: testMemberNodeID, Name: "mbp", BaseURL: peer.URL,
	})
	snapshot, err := server.buildFleetSnapshot(t.Context(), true)
	require.NoError(t, err)
	for _, host := range snapshot.Hosts {
		if host.ConfigKey == testMemberNodeID {
			assert.True(t, host.OperationAvailability[fleet.OpWorkspaceWrite].Available)
			return
		}
	}
	require.FailNow(t, "member host missing from hub projection")
}

func TestSpokeProjectionConsumesHubAggregateAndRefreshesSelf(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	hubID := fleet.NodeID(testHubNodeID)
	nodeID := fleet.NodeID(testMemberNodeID)
	siblingID := fleet.NodeID("cccccccccccccccccccccccccccccccc")
	aggregate := fleet.NeutralSnapshot{
		ProtocolVersion: federation.ProtocolVersion,
		Hosts: []fleet.NeutralHost{
			{
				NodeID: hubID, FederationRole: fleet.RoleHub,
				Name: "hub", BaseURL: "https://hub.example", Reachable: true,
			},
			{
				NodeID: nodeID, FederationRole: fleet.RoleSpoke,
				Name: "stale-spoke", BaseURL: "https://spoke.example", Reachable: true,
			},
			{
				NodeID: siblingID, FederationRole: fleet.RoleSpoke,
				Name: "sibling", BaseURL: "https://sibling.example", Reachable: true,
			},
		},
		Workspaces: []fleet.RawWorkspace{
			{HostKey: string(hubID), ID: "ws-hub", Status: "ready"},
			{HostKey: string(nodeID), ID: "ws-stale-self", Status: "ready"},
			{HostKey: string(siblingID), ID: "ws-sibling", Status: "ready"},
		},
	}
	token := "spoke-calls-hub-token-000000000000000"
	hub := httptest.NewTLSServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		request *http.Request,
	) {
		assert.Equal("/api/v1/snapshot/aggregate", request.URL.Path)
		assert.Equal("Bearer "+token, request.Header.Get("Authorization"))
		writer.Header().Set("Content-Type", "application/json")
		assert.NoError(json.NewEncoder(writer).Encode(aggregate))
	}))
	defer hub.Close()

	credentials, err := federationauth.Open(filepath.Join(
		t.TempDir(), "federation-credentials.json",
	))
	require.NoError(err)
	require.NoError(credentials.StoreOutbound(
		testHubNodeID, token, federationauth.SpokeToHubScopes(),
	))
	server := New(Deps{
		DB: dbtest.Open(t), NodeID: testMemberNodeID,
		FederationActive: true,
		Credentials:      credentials, FederationHTTPClient: testTLSClient(t, hub),
		Config: ConfigSnapshot{Fleet: config.Fleet{
			Enabled: true, Role: config.FleetRoleSpoke,
			BaseURL: "https://spoke.example",
			Hub: &config.FleetHub{
				NodeID: testHubNodeID, Name: "hub", BaseURL: hub.URL,
			},
		}},
		WorkspaceSnapshot: func(context.Context) (workspaceapi.FleetSnapshot, error) {
			return workspaceapi.FleetSnapshot{Workspaces: []fleet.RawWorkspace{{
				ID: "ws-fresh-self", Status: "ready",
			}}}, nil
		},
	})

	snapshot, err := server.buildFleetSnapshot(t.Context(), true)
	require.NoError(err)
	assert.False(snapshot.AggregateIncomplete)
	workspaceIDs := make(map[string]bool)
	for _, workspace := range snapshot.Workspaces {
		workspaceIDs[workspace.ID] = true
	}
	assert.True(workspaceIDs["ws-fresh-self"])
	assert.True(workspaceIDs["ws-hub"], "a spoke lists the whole fleet's workspaces")
	assert.True(workspaceIDs["ws-sibling"])
	assert.False(workspaceIDs["ws-stale-self"])
	assert.Len(snapshot.Hosts, 3)
	for _, host := range snapshot.Hosts {
		assert.Equal(host.ConfigKey, host.NodeID)
		if host.ConfigKey == testMemberNodeID {
			assert.Equal(fleet.RoleSpoke, host.FederationRole)
			assert.Equal("https://spoke.example", host.BaseURL)
		}
		if host.ConfigKey == testHubNodeID {
			assert.Equal(fleet.RoleHub, host.FederationRole)
			assert.Equal("https://hub.example", host.BaseURL)
			availability := host.OperationAvailability[fleet.OpWorkspaceWrite]
			if availability.UnavailableReason != nil {
				assert.NotEqual(fleet.ReasonSummaryOnly, *availability.UnavailableReason,
					"a spoke routes hub workspace operations through the hub")
			}
			return
		}
	}
	require.FailNow("hub host missing from spoke projection")
}

// newProviderStateSpoke builds an active spoke whose hub serves hubHandler and
// whose provider-state lookup is pull. The spoke owns one workspace, ws-merged.
func newProviderStateSpoke(
	t *testing.T,
	hubHandler http.HandlerFunc,
	peerTimeout string,
	pull func(context.Context, []fleet.RawWorkspace) ([]fleet.RawWorkspace, error),
) *Handler {
	t.Helper()
	hub := httptest.NewTLSServer(hubHandler)
	t.Cleanup(hub.Close)
	credentials, err := federationauth.Open(filepath.Join(
		t.TempDir(), "federation-credentials.json",
	))
	require.NoError(t, err)
	require.NoError(t, credentials.StoreOutbound(
		testHubNodeID, "spoke-calls-hub-token-000000000000000", federationauth.SpokeToHubScopes(),
	))
	return New(Deps{
		DB: dbtest.Open(t), NodeID: testMemberNodeID,
		FederationActive: true,
		Credentials:      credentials, FederationHTTPClient: testTLSClient(t, hub),
		Config: ConfigSnapshot{Fleet: config.Fleet{
			Enabled: true, Role: config.FleetRoleSpoke, PeerTimeout: peerTimeout,
			BaseURL: "https://spoke.example",
			Hub: &config.FleetHub{
				NodeID: testHubNodeID, Name: "hub", BaseURL: hub.URL,
			},
		}},
		WorkspaceSnapshot: func(context.Context) (workspaceapi.FleetSnapshot, error) {
			return workspaceapi.FleetSnapshot{Workspaces: []fleet.RawWorkspace{{
				ID: "ws-merged", Status: "ready", ItemType: "pull_request", ItemNumber: 7,
			}}}, nil
		},
		WorkspaceProviderState: pull,
	})
}

func serveHubAggregate(t *testing.T, aggregate fleet.NeutralSnapshot) http.HandlerFunc {
	t.Helper()

	return func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.NewEncoder(writer).Encode(aggregate))
	}
}

func hubOnlyAggregate(workspaces ...fleet.RawWorkspace) fleet.NeutralSnapshot {
	return fleet.NeutralSnapshot{
		ProtocolVersion: federation.ProtocolVersion,
		Hosts: []fleet.NeutralHost{{
			NodeID: fleet.NodeID(testHubNodeID), FederationRole: fleet.RoleHub,
			Name: "hub", BaseURL: "https://hub.example", Reachable: true,
		}},
		Workspaces: workspaces,
	}
}

func pullMerged(_ context.Context, workspaces []fleet.RawWorkspace) ([]fleet.RawWorkspace, error) {
	out := append([]fleet.RawWorkspace(nil), workspaces...)
	for index := range out {
		out[index].MRState = new("merged")
		out[index].MRTitle = new("Merged change")
	}
	return out, nil
}

func snapshotWorkspaceState(t *testing.T, snapshot fleet.Snapshot) string {
	t.Helper()
	require.Len(t, snapshot.Workspaces, 1)
	require.Equal(t, "ws-merged", snapshot.Workspaces[0].ID)
	require.NotNil(t, snapshot.Workspaces[0].MRState)
	return *snapshot.Workspaces[0].MRState
}

func TestSpokeShowsPulledProviderStateWhenHubCannotReachIt(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	// An outbound-disabled spoke is absent from the hub aggregate, so the
	// aggregate carries no provider state for the spoke's workspaces.
	server := newProviderStateSpoke(t, serveHubAggregate(t, hubOnlyAggregate()), "", pullMerged)

	snapshot, err := server.buildFleetSnapshot(t.Context(), true)
	require.NoError(err)
	assert.Equal("merged", snapshotWorkspaceState(t, snapshot))
	require.NotNil(snapshot.Workspaces[0].MRTitle)
	assert.Equal("Merged change", *snapshot.Workspaces[0].MRTitle)

	raw, err := server.buildLocalRaw(t.Context())
	require.NoError(err)
	require.Len(raw.Workspaces, 1)
	assert.Nil(raw.Workspaces[0].MRState, "raw snapshots carry only producer-local facts")
}

func TestSpokeFallsBackToAggregateProviderStateWhenPullFails(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	aggregate := hubOnlyAggregate(fleet.RawWorkspace{
		HostKey: testMemberNodeID, ID: "ws-merged", Status: "ready",
		MRState: new("merged"),
	})
	var (
		pullDeadline  time.Time
		pullRemaining time.Duration
		hasDeadline   bool
		pullErr       error
	)
	stalledPull := func(ctx context.Context, _ []fleet.RawWorkspace) ([]fleet.RawWorkspace, error) {
		pullDeadline, hasDeadline = ctx.Deadline()
		if hasDeadline {
			pullRemaining = time.Until(pullDeadline)
		}
		<-ctx.Done()
		pullErr = ctx.Err()
		return nil, pullErr
	}
	server := newProviderStateSpoke(t, serveHubAggregate(t, aggregate), "50ms", stalledPull)
	callerCtx, cancelCaller := context.WithTimeout(t.Context(), time.Hour)
	defer cancelCaller()
	callerDeadline, _ := callerCtx.Deadline()

	snapshot, err := server.buildFleetSnapshot(callerCtx, true)
	require.NoError(err)
	require.True(hasDeadline, "a stalled pull must carry a snapshot budget deadline")
	assert.True(pullDeadline.Before(callerDeadline), "a stalled pull must stay within the snapshot budget")
	assert.LessOrEqual(pullRemaining, 100*time.Millisecond,
		"a stalled pull budget must not exceed 2x peer_timeout")
	require.ErrorIs(pullErr, context.DeadlineExceeded)
	require.NoError(callerCtx.Err())
	assert.False(snapshot.AggregateIncomplete)
	assert.Equal("merged", snapshotWorkspaceState(t, snapshot))
}

func TestSpokePullsProviderStateWhenAggregateFails(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	failingHub := func(writer http.ResponseWriter, _ *http.Request) {
		http.Error(writer, "aggregate unavailable", http.StatusBadGateway)
	}
	server := newProviderStateSpoke(t, failingHub, "", pullMerged)

	snapshot, err := server.buildFleetSnapshot(t.Context(), true)
	require.NoError(err)
	assert.True(snapshot.AggregateIncomplete)
	assert.Equal("merged", snapshotWorkspaceState(t, snapshot))
}

func TestSpokeAggregateAllowsHubMemberFanoutToReachItsOwnDeadline(t *testing.T) {
	require := require.New(t)
	aggregate := fleet.NeutralSnapshot{
		ProtocolVersion: federation.ProtocolVersion,
		Hosts: []fleet.NeutralHost{{
			NodeID: fleet.NodeID(testHubNodeID), Reachable: true,
		}},
	}
	body, err := json.Marshal(aggregate)
	require.NoError(err)
	var remaining time.Duration
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		deadline, ok := request.Context().Deadline()
		require.True(ok)
		remaining = time.Until(deadline)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(bytes.NewReader(body)),
		}, nil
	})}
	credentials, err := federationauth.Open(filepath.Join(t.TempDir(), "credentials.json"))
	require.NoError(err)
	require.NoError(credentials.StoreOutbound(
		testHubNodeID, "spoke-calls-hub-token",
		federationauth.SpokeToHubScopes(),
	))
	server := New(Deps{
		DB: dbtest.Open(t), NodeID: testMemberNodeID, FederationActive: true,
		Credentials: credentials, FederationHTTPClient: client,
		Config: ConfigSnapshot{Fleet: config.Fleet{
			Enabled: true, Role: config.FleetRoleSpoke, PeerTimeout: "1s",
			Hub: &config.FleetHub{
				NodeID: testHubNodeID, BaseURL: "https://hub.example",
			},
		}},
	})

	snapshot, err := server.buildFleetSnapshot(t.Context(), true)
	require.NoError(err)
	assert.Greater(t, remaining, time.Second)
	assert.LessOrEqual(t, remaining, 2*time.Second)
	require.True(slices.ContainsFunc(snapshot.Hosts, func(host fleet.HostSummary) bool {
		return host.ConfigKey == testHubNodeID && host.Reachable
	}))
	assert.False(t, snapshot.AggregateIncomplete)
}

func TestSpokeAggregateNegotiatesHubMemberTimeout(t *testing.T) {
	require := require.New(t)
	const siblingNodeID = "cccccccccccccccccccccccccccccccc"
	member := httptest.NewTLSServer(http.HandlerFunc(func(
		writer http.ResponseWriter, request *http.Request,
	) {
		select {
		case <-time.After(2 * time.Second):
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(`{"protocolVersion":` + strconv.Itoa(federation.ProtocolVersion) + `,"nodeID":"` +
				siblingNodeID + `","host":{"hostname":"member","platform":"linux"}}`))
		case <-request.Context().Done():
		}
	}))
	defer member.Close()

	hub := newTestHandler(t, dbtest.Open(t), config.Fleet{})
	configureTestMembers(t, hub, testTLSClient(t, member), config.FleetMember{
		NodeID: siblingNodeID, Name: "member", BaseURL: member.URL,
	})
	hubConfig := hub.configSnapshot()
	hubConfig.Fleet.PeerTimeout = "3s"
	hub.ApplyConfig(hubConfig)
	hubServer := httptest.NewTLSServer(hub.localHandler())
	defer hubServer.Close()

	credentials, err := federationauth.Open(filepath.Join(t.TempDir(), "credentials.json"))
	require.NoError(err)
	require.NoError(credentials.StoreOutbound(
		testHubNodeID, "spoke-calls-hub-token",
		federationauth.SpokeToHubScopes(),
	))
	spoke := New(Deps{
		DB: dbtest.Open(t), NodeID: testMemberNodeID, FederationActive: true,
		Credentials: credentials, FederationHTTPClient: testTLSClient(t, hubServer),
		Config: ConfigSnapshot{Fleet: config.Fleet{
			Enabled: true, Role: config.FleetRoleSpoke, PeerTimeout: "500ms",
			Hub: &config.FleetHub{
				NodeID: testHubNodeID, BaseURL: hubServer.URL,
			},
		}},
	})

	snapshot, err := spoke.buildFleetSnapshot(t.Context(), true)

	require.NoError(err)
	assert.False(t, snapshot.AggregateIncomplete)
	require.True(slices.ContainsFunc(snapshot.Hosts, func(host fleet.HostSummary) bool {
		return host.ConfigKey == testHubNodeID && host.Reachable
	}))
	require.True(slices.ContainsFunc(snapshot.Hosts, func(host fleet.HostSummary) bool {
		return host.ConfigKey == siblingNodeID && !host.Reachable
	}))
}

func TestSpokeSnapshotMarksHubAggregateFailureIncomplete(t *testing.T) {
	require := require.New(t)
	credentials, err := federationauth.Open(filepath.Join(t.TempDir(), "credentials.json"))
	require.NoError(err)
	require.NoError(credentials.StoreOutbound(
		testHubNodeID, "spoke-calls-hub-token",
		federationauth.SpokeToHubScopes(),
	))
	server := New(Deps{
		DB: dbtest.Open(t), NodeID: testMemberNodeID, FederationActive: true,
		Credentials: credentials,
		Config: ConfigSnapshot{Fleet: config.Fleet{
			Enabled: true, Role: config.FleetRoleSpoke, PeerTimeout: "10ms",
			Hub: &config.FleetHub{
				NodeID: testHubNodeID, BaseURL: "https://127.0.0.1:1",
			},
		}},
	})

	snapshot, err := server.buildFleetSnapshot(t.Context(), true)

	require.NoError(err)
	assert.True(t, snapshot.AggregateIncomplete)
}

func TestInactiveSpokeSnapshotMarksAggregateIncomplete(t *testing.T) {
	server := New(Deps{
		DB: dbtest.Open(t), NodeID: testMemberNodeID,
		FederationUnavailableReason: "hub activation required",
		Config: ConfigSnapshot{Fleet: config.Fleet{
			Enabled: true, Role: config.FleetRoleSpoke,
			Hub: &config.FleetHub{
				NodeID: testHubNodeID, BaseURL: "https://hub.example",
			},
		}},
	})

	snapshot, err := server.buildFleetSnapshot(t.Context(), true)

	require.NoError(t, err)
	assert.True(t, snapshot.AggregateIncomplete)
}

func TestOutboundDisabledSpokeIsNotContactedOrReportedOffline(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var calls atomic.Int32
	peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"protocolVersion":` + strconv.Itoa(federation.ProtocolVersion) + `,"nodeID":"` + testMemberNodeID + `","host":{"hostname":"spoke"}}`))
	}))
	t.Cleanup(peer.Close)
	srv := New(Deps{DB: dbtest.Open(t)})
	configureTestMembers(t, srv, testTLSClient(t, peer), config.FleetMember{
		NodeID: testMemberNodeID, BaseURL: peer.URL, OutboundDisabled: true,
	})

	snapshot, err := srv.buildFleetSnapshot(t.Context(), true)
	require.NoError(err)
	require.Len(snapshot.Hosts, 1)
	assert.Equal(testHubNodeID, snapshot.Hosts[0].NodeID)
	_, reachable := srv.resolveFleetHostTarget(testMemberNodeID)
	assert.False(reachable)

	// The spoke's own view still adds its local authority to the hub directory.
	local := fleet.RawSnapshot{NodeID: fleet.NodeID(testMemberNodeID)}
	hub, err := srv.buildLocalRaw(t.Context())
	require.NoError(err)
	aggregate, err := srv.buildHubAggregate(
		t.Context(), hub, srv.fetchPeerResults(t.Context(), srv.configSnapshot().Fleet, time.Second),
	)
	require.NoError(err)
	view := fleet.ProjectForObserver(aggregate, local, fleet.Observer{NodeID: local.NodeID, Role: fleet.RoleSpoke})
	require.Len(view.Hosts, 2)
	assert.True(view.Hosts[1].Reachable)
	assert.Equal(testMemberNodeID, view.Hosts[1].NodeID)

	// Re-enabling access takes effect without enrollment or a restart.
	cfg := srv.configSnapshot()
	cfg.Fleet.Members[0].OutboundDisabled = false
	srv.ApplyConfig(cfg)
	snapshot, err = srv.buildFleetSnapshot(t.Context(), true)
	require.NoError(err)
	assert.Len(snapshot.Hosts, 2)
	assert.Equal(int32(1), calls.Load())

	cfg.Fleet.Members[0].OutboundDisabled = true
	srv.ApplyConfig(cfg)
	enrollment, ok := srv.enrollments.EnrollmentForSpoke(testMemberNodeID)
	require.True(ok)
	_, err = srv.revokeEnrollment(t.Context(), &revokeEnrollmentInput{EnrollmentID: enrollment.ID})
	require.NoError(err)
	assert.Equal(int32(1), calls.Load(), "revocation must not contact an outbound-disabled spoke")
}

func TestManualRevocationOfUnreachableDeclaredSpokeKeepsItsNotice(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	srv := New(Deps{DB: dbtest.Open(t), Tunnels: fleettunnel.NewRegistry()})
	configureTestMembers(t, srv, http.DefaultClient, config.FleetMember{
		NodeID: testMemberNodeID, BaseURL: "https://spoke.example", OutboundDisabled: true,
	})
	enrollment, ok := srv.enrollments.EnrollmentForSpoke(testMemberNodeID)
	require.True(ok)
	require.NoError(srv.enrollments.MarkDeclared(t.Context(), enrollment.ID))
	spokeToHub, err := srv.credentials.MintInbound(testMemberNodeID, federationauth.SpokeToHubScopes())
	require.NoError(err)

	// The spoke's tunnel is down, so the hub cannot tell it. The operator
	// revokes again to finish cleanup.
	for range 2 {
		_, err = srv.revokeEnrollment(t.Context(), &revokeEnrollmentInput{EnrollmentID: enrollment.ID})
		require.NoError(err)
	}
	kept, ok := srv.credentials.Authenticate(spokeToHub)
	require.True(ok, "the spoke keeps a credential that reaches the route reporting the revocation")
	assert.Equal([]federationauth.Scope{federationauth.ScopeEnrollmentActivate}, slices.Collect(maps.Keys(kept.Scopes)))
}

func TestRepeatedRevocationLeavesTheNodesNewerEnrollment(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	srv := New(Deps{DB: dbtest.Open(t), Tunnels: fleettunnel.NewRegistry()})
	configureTestMembers(t, srv, http.DefaultClient, config.FleetMember{
		NodeID: testMemberNodeID, BaseURL: "https://spoke.example", OutboundDisabled: true,
	})
	old, ok := srv.enrollments.EnrollmentForSpoke(testMemberNodeID)
	require.True(ok)
	_, err := srv.revokeEnrollment(t.Context(), &revokeEnrollmentInput{EnrollmentID: old.ID})
	require.NoError(err)

	// The same spoke enrolls again.
	token, err := srv.enrollments.CreateOneTimeToken(federation.Identity{
		NodeID: testHubNodeID, BaseURL: "https://hub.example",
	}, time.Now().Add(time.Hour))
	require.NoError(err)
	rejoined, err := srv.enrollments.Begin(t.Context(), token.Token, federation.JoinRequest{
		EnrollmentID: "cccccccccccccccccccccccccccccccc", NodeID: testMemberNodeID,
		Platform: "linux", BaseURL: "https://spoke.example",
		ProtocolVersion: federation.ProtocolVersion, HubCredential: strings.Repeat("d", 48),
	})
	require.NoError(err)
	require.NoError(srv.enrollments.Activate(t.Context(), rejoined.ID, time.Now().Add(time.Hour)))
	spokeToHub, err := srv.credentials.MintInbound(testMemberNodeID, federationauth.SpokeToHubScopes())
	require.NoError(err)

	_, err = srv.revokeEnrollment(t.Context(), &revokeEnrollmentInput{EnrollmentID: old.ID})
	require.NoError(err)
	kept, ok := srv.credentials.Authenticate(spokeToHub)
	require.True(ok, "revoking the old enrollment again leaves the new one's credential")
	assert.Contains(kept.Scopes, federationauth.ScopeProviderRead)
}

func TestOutboundDisabledSpokeIsReachedThroughItsTunnel(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	var direct atomic.Int32
	unreachable := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		direct.Add(1)
		http.Error(w, "the hub cannot reach this spoke", http.StatusBadGateway)
	}))
	t.Cleanup(unreachable.Close)
	var tunneled sync.Map
	spoke := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tunneled.Store(r.Method+" "+r.URL.Path, true)
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"protocolVersion":` + strconv.Itoa(federation.ProtocolVersion) + `,"nodeID":"` + testMemberNodeID + `","host":{"hostname":"spoke"}}`))
	})
	tunnels := fleettunnel.NewRegistry()
	hubEnd, spokeEnd := net.Pipe()
	go func() { _ = fleettunnel.Serve(t.Context(), spokeEnd, spoke) }()
	go func() { _ = tunnels.Serve(t.Context(), testMemberNodeID, hubEnd) }()
	require.Eventually(func() bool { return tunnels.Connected(testMemberNodeID) },
		5*time.Second, 5*time.Millisecond)

	srv := New(Deps{DB: dbtest.Open(t), Tunnels: tunnels})
	configureTestMembers(t, srv, testTLSClient(t, unreachable), config.FleetMember{
		NodeID: testMemberNodeID, BaseURL: unreachable.URL, OutboundDisabled: true,
	})

	snapshot, err := srv.buildFleetSnapshot(t.Context(), true)
	require.NoError(err)
	require.Len(snapshot.Hosts, 2)
	assert.True(snapshot.Hosts[1].Reachable)
	_, reachable := srv.resolveFleetHostTarget(testMemberNodeID)
	assert.True(reachable, "remote operations may target the tunneled spoke")

	enrollment, ok := srv.enrollments.EnrollmentForSpoke(testMemberNodeID)
	require.True(ok)
	_, err = srv.revokeEnrollment(t.Context(), &revokeEnrollmentInput{EnrollmentID: enrollment.ID})
	require.NoError(err)
	_, revoked := tunneled.Load(http.MethodDelete + " /api/v1/fleet/enrollments/" + enrollment.ID)
	assert.True(revoked, "revocation reaches the spoke through its tunnel")
	_, snapshotRead := tunneled.Load(http.MethodGet + " /api/v1/snapshot/raw")
	assert.True(snapshotRead)
	assert.Zero(direct.Load(), "an outbound-disabled spoke is never dialed directly")
}

func TestReconcileDeclaredSpokesReloadDeliversOverLiveTunnelBeforeClosing(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	var direct atomic.Int32
	unreachable := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		direct.Add(1)
		http.Error(w, "the hub cannot reach this spoke directly", http.StatusBadGateway)
	}))
	t.Cleanup(unreachable.Close)

	var tunneledDelete atomic.Bool
	spoke := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/api/v1/fleet/enrollments/") {
			tunneledDelete.Store(true)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	})

	tunnelCtx, cancelTunnel := context.WithCancel(t.Context())
	t.Cleanup(cancelTunnel)
	tunnels := fleettunnel.NewRegistry()
	hubEnd, spokeEnd := net.Pipe()
	go func() { _ = fleettunnel.Serve(tunnelCtx, spokeEnd, spoke) }()
	go func() { _ = tunnels.Serve(tunnelCtx, testMemberNodeID, hubEnd) }()
	require.Eventually(func() bool { return tunnels.Connected(testMemberNodeID) },
		5*time.Second, 5*time.Millisecond)

	var streamsCanceled atomic.Bool
	srv := New(Deps{
		DB:      dbtest.Open(t),
		Tunnels: tunnels,
		CancelEventStreams: func(nodeID string) {
			if nodeID == testMemberNodeID {
				streamsCanceled.Store(true)
				cancelTunnel()
			}
		},
	})
	configureTestMembers(t, srv, testTLSClient(t, unreachable), config.FleetMember{
		NodeID: testMemberNodeID, BaseURL: unreachable.URL, OutboundDisabled: true,
	})

	enrollment, ok := srv.enrollments.EnrollmentForSpoke(testMemberNodeID)
	require.True(ok)
	require.NoError(srv.enrollments.MarkDeclared(t.Context(), enrollment.ID))
	require.NoError(srv.credentials.StoreInbound(testMemberNodeID, "tunneled-inbound-token", federationauth.SpokeToHubScopes()))

	// Reload removes the declared spoke from fleet.declared_spokes while its
	// tunnel is still open: ReconcileDeclaredSpokes must deliver the DELETE
	// over the live tunnel before CancelEventStreams closes it.
	require.NoError(srv.ReconcileDeclaredSpokes(t.Context()))
	assert.True(tunneledDelete.Load(), "reload revocation must deliver DELETE over the live tunnel before closing it")
	assert.True(streamsCanceled.Load(), "revocation must still close the spoke's tunnel afterward")
	assert.Zero(direct.Load(), "outbound-disabled spoke must not be dialed directly")
	_, stillAuth := srv.credentials.Authenticate("tunneled-inbound-token")
	assert.False(stillAuth, "confirmed tunneled revocation must drop the narrowed notice credential")
}
