package fleet

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildNeutralAggregateStampsNodeIDsAndRetainsDegradedMembers(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	localID := NodeID("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	memberID := NodeID("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	downID := NodeID("cccccccccccccccccccccccccccccccc")
	local := RawSnapshot{
		ProtocolVersion: 3, NodeID: localID,
		Host:     RawHost{Hostname: "studio", Capacity: &HostCapacity{LogicalCPUs: new(2)}},
		Projects: []RawProject{{ScopedKey: "repo:/a", Name: "a"}},
	}
	member := RawSnapshot{
		ProtocolVersion: 3, NodeID: memberID,
		Host:     RawHost{Hostname: "mbp", Capacity: &HostCapacity{LogicalCPUs: new(4)}},
		Projects: []RawProject{{ScopedKey: "repo:/b", Name: "b"}},
	}
	timeout := "timeout"
	aggregate := BuildNeutralAggregate(local, []PeerResult{
		{NodeID: memberID, Name: "mbp", Reachable: true, Raw: &member},
		{NodeID: downID, Name: "epyc", Reachable: false, Err: &timeout},
		{NodeID: memberID, Name: "duplicate", Reachable: true, Raw: &member},
	})

	assert.Empty(local.Projects[0].HostKey)
	assert.Empty(member.Projects[0].HostKey)
	require.Len(aggregate.Projects, 2)
	assert.Equal(string(localID), aggregate.Projects[0].HostKey)
	assert.Equal(string(memberID), aggregate.Projects[1].HostKey)
	require.Len(aggregate.Hosts, 4)
	assert.Equal(local.Host.Capacity, aggregate.Hosts[0].Capacity)
	assert.Nil(aggregate.Hosts[1].Capacity, "neither duplicate can supply measurements")
	assert.Nil(aggregate.Hosts[2].Capacity)
	assert.Nil(aggregate.Hosts[3].Capacity)
	assert.False(aggregate.Hosts[2].Reachable)
	assert.Equal("timeout", *aggregate.Hosts[2].Error)
	assert.False(aggregate.Hosts[3].Reachable)
	assert.Contains(*aggregate.Hosts[3].Error, "duplicate node ID")
}

func TestBuildNeutralAggregateRejectsSelfReportedNodeMismatch(t *testing.T) {
	assert := assert.New(t)
	localID := NodeID("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	enrolledID := NodeID("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	reportedID := NodeID("cccccccccccccccccccccccccccccccc")
	member := RawSnapshot{
		ProtocolVersion: 3, NodeID: reportedID, Host: RawHost{Capacity: &HostCapacity{LogicalCPUs: new(6)}},
		Projects: []RawProject{{ScopedKey: "repo:/member"}},
	}
	aggregate := BuildNeutralAggregate(
		RawSnapshot{ProtocolVersion: 3, NodeID: localID},
		[]PeerResult{{NodeID: enrolledID, Reachable: true, Raw: &member}},
	)

	require.Len(t, aggregate.Hosts, 2)
	assert.False(aggregate.Hosts[1].Reachable)
	assert.Contains(*aggregate.Hosts[1].Error, "does not match enrollment")
	assert.Empty(aggregate.Projects)
	assert.Nil(aggregate.Hosts[1].Capacity)
}

func TestBuildNeutralAggregatePreservesMemberTerminalFacts(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	localID := NodeID("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	memberID := NodeID("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	member := RawSnapshot{
		ProtocolVersion: 3, NodeID: memberID,
		Host: RawHost{
			Hostname: "mbp", Version: "9.9.9",
			TmuxLastPolledAt: "2026-05-31T10:00:00Z",
			TmuxProbeError:   "inventory failed", TmuxMetricsError: "ps failed",
			TmuxSessions: []TmuxSessionInfo{{Name: "w-1", Managed: true}},
		},
		Worktrees: []RawWorktree{{
			ScopedKey: "worktree:/b", SessionBackend: SessionBackendLocalPTY,
		}},
	}
	aggregate := BuildNeutralAggregate(
		RawSnapshot{ProtocolVersion: 3, NodeID: localID},
		[]PeerResult{{NodeID: memberID, Reachable: true, Raw: &member}},
	)

	require.Len(aggregate.Hosts, 2)
	host := aggregate.Hosts[1]
	assert.Equal("9.9.9", host.Version)
	assert.Equal("2026-05-31T10:00:00Z", host.TmuxLastPolledAt)
	assert.Equal("inventory failed", host.TmuxProbeError)
	assert.Equal("ps failed", host.TmuxMetricsError)
	require.Len(host.TmuxSessions, 1)
	require.Len(aggregate.Worktrees, 1)
	assert.Equal(SessionBackendLocalPTY, aggregate.Worktrees[0].SessionBackend)
	assert.Equal(string(memberID), aggregate.Worktrees[0].HostKey)
}

func TestHostCapacityRejectsUntrustedSources(t *testing.T) {
	local := RawSnapshot{NodeID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	for _, tc := range []struct {
		name string
		id   NodeID
		role Role
		err  *string
	}{
		{"devbox", "devbox:test", RoleDevbox, nil},
		{"invalid", "hostname", RoleSpoke, nil},
		{"error", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", RoleSpoke, new("failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := RawSnapshot{NodeID: tc.id, Host: RawHost{Capacity: &HostCapacity{LogicalCPUs: new(4)}}}
			aggregate := BuildNeutralAggregate(local, []PeerResult{{NodeID: tc.id, Role: tc.role, Err: tc.err, Reachable: true, Raw: &raw}})
			require.Len(t, aggregate.Hosts, 2)
			assert.Nil(t, aggregate.Hosts[1].Capacity)
			aggregate.Hosts[1].Capacity = raw.Host.Capacity
			view := ProjectForObserver(aggregate, local, Observer{Role: RoleSpoke, NodeID: local.NodeID})
			require.Len(t, view.Hosts, 2)
			assert.Nil(t, view.Hosts[1].Capacity)
		})
	}
}
