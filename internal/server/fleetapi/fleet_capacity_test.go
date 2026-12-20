package fleetapi

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/fleet"
	"go.kenn.io/forge/internal/testutil/dbtest"
)

func TestHostCapacityOptIn(t *testing.T) {
	h := New(Deps{DB: dbtest.Open(t), NodeID: testHubNodeID})
	var calls int
	h.readHostCapacity = func(context.Context, time.Time) *fleet.HostCapacity {
		calls++
		return &fleet.HostCapacity{LogicalCPUs: new(8)}
	}
	for _, tc := range []struct{ enabled, report, want bool }{
		{false, true, false}, {true, false, false}, {true, true, true}, {true, false, false},
	} {
		h.ApplyConfig(ConfigSnapshot{Fleet: config.Fleet{Enabled: tc.enabled, ReportHostCapacity: tc.report}})
		raw, err := h.buildLocalRaw(t.Context())
		require.NoError(t, err)
		assert.Equal(t, tc.want, raw.Host.Capacity != nil)
	}
	assert.Equal(t, 1, calls)
}

func TestHostCapacitySample(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	now, err := time.Parse(time.RFC3339, "2026-01-01T12:00:00+01:00")
	require.NoError(err)
	var calls int
	var cpuErr, loadErr, memErr error
	avg := load.AvgStat{}
	vm := mem.VirtualMemoryStat{Total: 100}
	read := func(ctx context.Context, platform string) *fleet.HostCapacity {
		return sampleHostCapacity(ctx, now, platform,
			func(_ context.Context, logical bool) (int, error) { calls++; assert.True(logical); return 4, cpuErr },
			func(context.Context) (*load.AvgStat, error) { calls++; return &avg, loadErr },
			func(context.Context) (*mem.VirtualMemoryStat, error) { calls++; return &vm, memErr })
	}
	assert.Nil(read(t.Context(), "windows"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assert.Nil(read(ctx, "linux"))
	assert.Zero(calls)
	sample := read(t.Context(), "linux")
	require.NotNil(sample)
	assert.Equal("2026-01-01T11:00:00Z", sample.SampledAt)
	assert.Equal(new(4), sample.LogicalCPUs)
	assert.Equal(new(0.0), sample.Load1)
	assert.Equal(new(uint64(0)), sample.MemoryAvailableBytes)
	assert.Equal(new(uint64(100)), sample.MemoryTotalBytes)
	cpuErr = errors.New("cpu failed")
	sample = read(t.Context(), "linux")
	require.NotNil(sample)
	assert.Nil(sample.LogicalCPUs)
	assert.NotNil(sample.Load1)
	assert.NotNil(sample.MemoryTotalBytes)
	cpuErr = nil
	loadErr = errors.New("load failed")
	sample = read(t.Context(), "darwin")
	require.NotNil(sample)
	assert.Nil(sample.Load1)
	assert.NotNil(sample.MemoryAvailableBytes)
	loadErr = nil
	memErr = errors.New("memory failed")
	sample = read(t.Context(), "linux")
	require.NotNil(sample)
	assert.NotNil(sample.Load1)
	assert.Nil(sample.MemoryAvailableBytes)
	memErr = nil
	vm.Available = 101
	for _, bad := range []float64{-1, math.NaN(), math.Inf(1)} {
		avg.Load1 = bad
		sample = read(t.Context(), "linux")
		require.NotNil(sample)
		assert.Nil(sample.Load1)
		assert.Nil(sample.MemoryAvailableBytes)
		assert.Nil(sample.MemoryTotalBytes)
	}
}

func TestHostCapacityUnenrolledMember(t *testing.T) {
	h := New(Deps{DB: dbtest.Open(t), NodeID: testHubNodeID})
	h.ApplyConfig(ConfigSnapshot{Fleet: config.Fleet{
		Enabled: true, Members: []config.FleetMember{{NodeID: testMemberNodeID, BaseURL: "https://member.example"}},
	}})
	snapshot, err := h.buildFleetSnapshot(t.Context(), true)
	require.NoError(t, err)
	require.Len(t, snapshot.Hosts, 2)
	member := snapshot.Hosts[1]
	assert.Equal(t, testMemberNodeID, member.NodeID)
	assert.False(t, member.Reachable)
	assert.Nil(t, member.Capacity)
}
