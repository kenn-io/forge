package fleetapi

import (
	"context"
	"math"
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
	if ctx.Err() != nil || (goos != "linux" && goos != "darwin") {
		return nil
	}
	sample := &fleet.HostCapacity{SampledAt: now.UTC().Format(time.RFC3339Nano)}
	// runtime.NumCPU can reflect process affinity rather than the host.
	if n, err := count(ctx, true); err == nil && n > 0 {
		sample.LogicalCPUs = &n
	}
	if ctx.Err() != nil {
		return nil
	}
	if a, err := avg(ctx); err == nil && a != nil && a.Load1 >= 0 && !math.IsInf(a.Load1, 1) {
		sample.Load1 = &a.Load1
	}
	if ctx.Err() != nil {
		return nil
	}
	if m, err := memory(ctx); err == nil && m != nil && m.Total > 0 && m.Available <= m.Total {
		sample.MemoryAvailableBytes = &m.Available
		sample.MemoryTotalBytes = &m.Total
	}
	if ctx.Err() != nil || (sample.LogicalCPUs == nil && sample.Load1 == nil && sample.MemoryTotalBytes == nil) {
		return nil
	}
	return sample
}
