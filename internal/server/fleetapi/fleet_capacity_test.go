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
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.FixedZone("test", 3600))
	var calls int
	var cpuErr, loadErr, memErr error
	avg := load.AvgStat{}
	vm := mem.VirtualMemoryStat{Total: 100}
	read := func(ctx context.Context, platform string) *fleet.HostCapacity {
		return sampleHostCapacity(ctx, now, platform,
			func(_ context.Context, logical bool) (int, error) { calls++; assert.True(t, logical); return 4, cpuErr },
			func(context.Context) (*load.AvgStat, error) { calls++; return &avg, loadErr },
			func(context.Context) (*mem.VirtualMemoryStat, error) { calls++; return &vm, memErr })
	}
	assert.Nil(t, read(t.Context(), "windows"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assert.Nil(t, read(ctx, "linux"))
	assert.Zero(t, calls)
	sample := read(t.Context(), "linux")
	require.NotNil(t, sample)
	assert.Equal(t, "2026-01-01T11:00:00Z", sample.SampledAt)
	assert.Equal(t, new(4), sample.LogicalCPUs)
	assert.Equal(t, new(0.0), sample.Load1)
	assert.Equal(t, new(uint64(0)), sample.MemoryAvailableBytes)
	assert.Equal(t, new(uint64(100)), sample.MemoryTotalBytes)
	cpuErr = errors.New("cpu failed")
	sample = read(t.Context(), "linux")
	require.NotNil(t, sample)
	assert.Nil(t, sample.LogicalCPUs)
	assert.NotNil(t, sample.Load1)
	assert.NotNil(t, sample.MemoryTotalBytes)
	cpuErr = nil
	loadErr = errors.New("load failed")
	sample = read(t.Context(), "darwin")
	require.NotNil(t, sample)
	assert.Nil(t, sample.Load1)
	assert.NotNil(t, sample.MemoryAvailableBytes)
	loadErr = nil
	memErr = errors.New("memory failed")
	sample = read(t.Context(), "linux")
	require.NotNil(t, sample)
	assert.NotNil(t, sample.Load1)
	assert.Nil(t, sample.MemoryAvailableBytes)
	memErr = nil
	vm.Available = 101
	for _, bad := range []float64{-1, math.NaN(), math.Inf(1)} {
		avg.Load1 = bad
		sample = read(t.Context(), "linux")
		require.NotNil(t, sample)
		assert.Nil(t, sample.Load1)
		assert.Nil(t, sample.MemoryAvailableBytes)
		assert.Nil(t, sample.MemoryTotalBytes)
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
