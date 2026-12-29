package fleetapi

import (
	"context"
	"runtime"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"

	"go.kenn.io/forge/internal/fleet"
)

func readHostCapacity(ctx context.Context, now time.Time) *fleet.HostCapacity {
	return sampleHostCapacity(ctx, now, runtime.GOOS, cpu.CountsWithContext, load.AvgWithContext, mem.VirtualMemoryWithContext)
}

func sampleHostCapacity(
	ctx context.Context, now time.Time, goos string,
	count func(context.Context, bool) (int, error),
	avg func(context.Context) (*load.AvgStat, error),
	memory func(context.Context) (*mem.VirtualMemoryStat, error),
) *fleet.HostCapacity {
	if goos != "linux" && goos != "darwin" {
		return nil
	}
	sample := &fleet.HostCapacity{SampledAt: now.UTC()}
	// runtime.NumCPU can reflect process affinity rather than the host.
	if n, err := count(ctx, true); err == nil {
		sample.LogicalCPUs = &n
	}
	if a, err := avg(ctx); err == nil {
		sample.Load1 = &a.Load1
	}
	if m, err := memory(ctx); err == nil {
		sample.MemoryAvailableBytes = &m.Available
		sample.MemoryTotalBytes = &m.Total
	}
	return sample.Usable()
}
