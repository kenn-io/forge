package github

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"go.kenn.io/forge/platform"
)

func TestSyncBudgetBasics(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	b := NewSyncBudget(100)

	assert.Equal(100, b.Limit())
	assert.Equal(0, b.Spent())
	assert.Equal(100, b.Remaining())
	assert.True(b.CanSpend(6))

	b.Spend(50)
	assert.Equal(50, b.Spent())
	assert.Equal(50, b.Remaining())
	assert.True(b.CanSpend(6))
	assert.False(b.CanSpend(51))

	b.Reset()
	assert.Equal(0, b.Spent())
	assert.Equal(100, b.Remaining())
}

func TestSyncBudgetPacesOptionalAdmissionThroughTheWindow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		elapsed, lead     time.Duration
		reset             bool
		spent             int
		admitted, refused int
	}{
		{"start", 0, 10 * time.Minute, false, 0, 18, 19},
		{"spent", 0, 10 * time.Minute, false, 10, 8, 9},
		{"half hour", 30 * time.Minute, 10 * time.Minute, false, 0, 72, 73},
		{"local roll", time.Hour, 10 * time.Minute, false, 0, 18, 19},
		{"provider reset", 30 * time.Minute, 10 * time.Minute, true, 0, 18, 19},
		{"lead cap", 0, time.Hour, false, 0, 54, 55},
		{"lead floor", 0, 0, false, 0, 9, 10},
	} {
		b := NewSyncBudgetWithEssentialReserve(120)
		now := b.windowStart.Add(tc.elapsed)
		b.now = func() time.Time { return now }
		b.setPaceLead(tc.lead)
		if tc.reset {
			b.Reset()
		}
		b.trySpendForTransport(tc.spent, SyncSpendWatchedPRRefresh, false, 0)
		assert.True(t, b.CanSpendPaced(tc.admitted), tc.name)
		assert.False(t, b.CanSpendPaced(tc.refused), tc.name)
	}
	for _, tc := range []struct {
		name  string
		spend func(*SyncBudget, int) (BudgetWindow, bool)
	}{
		{"discovery", (*SyncBudget).TrySpendEssential},
		{"archive", (*SyncBudget).TrySpendArchive},
	} {
		t.Run(tc.name+" spend preserves live pace and flat ceiling", func(t *testing.T) {
			t.Parallel()
			assert := assert.New(t)
			b := NewSyncBudgetWithEssentialReserve(500)
			now := b.windowStart.Add(10 * time.Minute)
			b.now = func() time.Time { return now }
			b.setPaceLead(time.Hour)
			_, ok := tc.spend(b, 300)
			assert.True(ok)
			assert.True(b.CanSpendPaced(22), "other work leaves the live pace available")
			assert.True(b.CanSpendPaced(150))
			assert.False(b.CanSpendPaced(151), "total spend still respects the optional ceiling")
		})
	}
}

func TestSyncBudgetEssentialReserve(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)

	// A tenth of the limit is held back for essential spend.
	b := NewSyncBudgetWithEssentialReserve(100)
	_, ok := b.TrySpend(90)
	assert.True(ok, "optional spend may use the limit minus the reserve")
	_, ok = b.TrySpend(1)
	assert.False(ok, "optional spend must stop at the essential reserve")

	_, ok = b.TrySpendEssential(10)
	assert.True(ok, "essential spend may consume the reserved headroom")
	_, ok = b.TrySpendEssential(1)
	assert.False(ok, "essential spend must stop at the full limit")
}

func TestSyncBudgetSetLimitAppliesToCurrentWindow(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)

	b := NewSyncBudgetWithEssentialReserve(100)
	_, ok := b.TrySpend(90)
	assert.True(ok)
	_, ok = b.TrySpendEssential(10)
	assert.True(ok)
	_, ok = b.TrySpendEssential(1)
	assert.False(ok, "the original ceiling is exhausted")

	b.SetLimit(200)
	assert.Equal(200, b.Limit())
	assert.Equal(100, b.Spent(), "raising the ceiling keeps spend already recorded")
	assert.Equal(180, b.BackgroundLimit(), "the essential reserve resizes with the ceiling")
	_, ok = b.TrySpend(80)
	assert.True(ok, "a raised ceiling releases optional work in the same window")
	_, ok = b.TrySpend(1)
	assert.False(ok)

	b.SetLimit(150)
	assert.Equal(0, b.Remaining(), "a ceiling lowered below spend leaves nothing to spend")
	_, ok = b.TrySpendEssential(1)
	assert.False(ok)
}

func TestSyncBudgetSetLimitKeepsReserveDisabled(t *testing.T) {
	t.Parallel()

	b := NewSyncBudget(100)
	b.SetLimit(200)
	_, ok := b.TrySpend(200)
	assert.True(t, ok, "budgets built without a reserve stay without one")
}

func TestSyncBudgetEssentialReserveBoundsArchiveSpend(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)

	b := NewSyncBudgetWithEssentialReserve(100)
	_, ok := b.TrySpendArchive(91)
	assert.False(ok, "archive spend must not consume the essential reserve")
	_, ok = b.TrySpendArchive(90)
	assert.True(ok)
}

func TestSyncBudgetDefaultConstructorHasNoReserve(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)

	b := NewSyncBudget(100)
	_, ok := b.TrySpend(100)
	assert.True(ok, "budgets without an essential reserve keep full-limit spend")
}

func TestArchiveLiveFloorReservesWorstCaseWireAttempts(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	assert.Equal(30, archiveLiveFloor(platform.KindGitHub))
	assert.Equal(26, archiveLiveFloor(platform.KindGitLab))
	assert.Equal(22, archiveLiveFloor(platform.KindGitea))
	assert.Equal(22, archiveLiveFloor(platform.KindForgejo))
}

func TestLocalArchiveSpendAvailablePreservesLiveFloor(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	now := time.Date(2026, 7, 16, 12, 0, 0, 0, time.UTC)
	budget := NewSyncBudget(50)
	budget.windowStart = now
	budget.now = func() time.Time { return now }

	assert.Equal(28, budget.LocalArchiveSpendAvailable(22))
	budget.SpendArchive(27)
	assert.Equal(1, budget.LocalArchiveSpendAvailable(22))
	budget.SpendArchive(1)
	assert.Zero(budget.LocalArchiveSpendAvailable(22))
	assert.Equal(22, budget.Remaining())

	// Rolling past the local hourly window restores the local archive budget
	// even when no live sync request has rolled the window yet.
	now = now.Add(time.Hour)
	assert.Equal(28, budget.LocalArchiveSpendAvailable(22))
}

func TestSyncBudgetArchiveAdmissionRampsTowardReset(t *testing.T) { //nolint:tparallel // Subtests spend one shared budget in order before the parent checks its accumulated total.
	t.Parallel()

	assert := assert.New(t)
	budget := NewSyncBudget(100)
	reset := time.Date(2026, 7, 16, 13, 0, 0, 0, time.UTC)
	liveFloor := 20

	tests := []struct {
		name        string
		now         time.Time
		wantCeiling int
		wantSpend   int
	}{
		{name: "start", now: reset.Add(-time.Hour), wantCeiling: 0},
		{name: "half", now: reset.Add(-30 * time.Minute), wantCeiling: 20, wantSpend: 20},
		{name: "three quarters", now: reset.Add(-15 * time.Minute), wantCeiling: 45, wantSpend: 25},
		{name: "reset", now: reset, wantCeiling: 80, wantSpend: 35},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(test.wantCeiling, budget.ArchiveSpendCeiling(test.now, &reset, liveFloor))
			if test.wantSpend == 0 {
				assert.False(budget.CanSpendArchive(1, test.now, &reset, liveFloor))
				return
			}
			assert.True(budget.CanSpendArchive(test.wantSpend, test.now, &reset, liveFloor))
			budget.SpendArchive(test.wantSpend)
		})
	}
	assert.Equal(80, budget.ArchiveSpent())
	assert.Equal(20, budget.Remaining())
}

func TestSyncBudgetArchiveAdmissionPreservesLiveFloor(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	budget := NewSyncBudget(50)
	reset := time.Date(2026, 7, 16, 13, 0, 0, 0, time.UTC)

	assert.False(budget.CanSpendArchive(1, reset, &reset, 50))
	assert.False(budget.CanSpendArchive(1, reset, &reset, 60))
	assert.True(budget.CanSpendArchive(37, reset, &reset, 13))
	budget.SpendArchive(37)
	assert.Equal(13, budget.Remaining())
	assert.False(budget.CanSpendArchive(1, reset, &reset, 13))
}

func TestSyncBudgetArchiveAdmissionRequiresPlausibleReset(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	budget := NewSyncBudget(100)
	now := time.Date(2026, 7, 16, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Second)
	tooFar := now.Add(time.Hour + time.Second)

	assert.Zero(budget.ArchiveSpendCeiling(now, nil, 20))
	assert.Zero(budget.ArchiveSpendCeiling(now, &past, 20))
	assert.Zero(budget.ArchiveSpendCeiling(now, &tooFar, 20))
	assert.False(budget.CanSpendArchive(1, now, nil, 20))
}

func TestSyncBudgetResetClearsSpendByKind(t *testing.T) {
	t.Parallel()

	budget := NewSyncBudget(100)
	for kind := range numSyncSpendKinds {
		_, ok, _ := budget.trySpendForTransport(1, kind, false, 0)
		assert.True(t, ok)
	}
	budget.Reset()
	assert.Equal(t, SyncSpendByKind{}, budget.Snapshot().SpentByKind)

	assert.Zero(t, budget.Spent())
}

func TestSyncBudgetRollsWindowWithoutProviderResponse(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	budget := NewSyncBudget(2)
	clock := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	budget.now = func() time.Time { return clock }
	budget.windowStart = clock
	spend := func(n int) bool {
		_, ok := budget.TrySpend(n)
		return ok
	}

	assert.True(spend(2))
	assert.False(spend(1))
	assert.Zero(budget.Remaining())

	// Still inside the window: the ceiling must hold.
	clock = clock.Add(59 * time.Minute)
	assert.False(spend(1))
	assert.Zero(budget.Remaining())

	// The window elapsed. Nothing observed a provider response in between, so
	// only the budget's own clock can release the ceiling.
	clock = clock.Add(time.Minute)
	assert.Equal(2, budget.Remaining())
	assert.True(spend(1))
	assert.Equal(1, budget.Spent())
}

func TestSyncBudgetReportsOwnResetAt(t *testing.T) {
	t.Parallel()

	budget := NewSyncBudget(2)
	clock := time.Date(2026, 8, 7, 12, 30, 0, 0, time.UTC)
	budget.now = func() time.Time { return clock }
	budget.windowStart = clock

	assert.Equal(t, clock.Add(time.Hour), budget.ResetAt())

	clock = clock.Add(time.Hour)
	assert.Equal(t, clock.Add(time.Hour), budget.ResetAt(),
		"reading the reset time must roll an elapsed local window")
}

func TestSyncBudgetRollsArchiveSpendWithWindow(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	budget := NewSyncBudget(4)
	clock := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	budget.now = func() time.Time { return clock }
	budget.windowStart = clock
	spendArchive := func(n int) bool {
		_, ok := budget.TrySpendArchive(n)
		return ok
	}

	assert.True(spendArchive(4))
	assert.Equal(4, budget.ArchiveSpent())
	assert.False(spendArchive(1))

	clock = clock.Add(time.Hour)
	assert.Zero(budget.ArchiveSpent())
	assert.Zero(budget.Spent())
	assert.True(spendArchive(1))
}

// A reservation made before a rollover must not be credited back into the new
// window: the roll already cleared it, so refunding again would let the new
// window spend past its ceiling.
func TestSyncBudgetDropsRefundFromElapsedWindow(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	budget := NewSyncBudget(2)
	clock := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	budget.now = func() time.Time { return clock }
	budget.windowStart = clock

	stale, ok := budget.TrySpend(1)
	assert.True(ok)

	clock = clock.Add(time.Hour)
	// Fill the new window to its ceiling.
	_, ok = budget.TrySpend(2)
	assert.True(ok)
	assert.Equal(2, budget.Spent())

	// The old window's 304 lands now. It must be ignored.
	budget.refundKind(stale, 1, SyncSpendDetail)
	assert.Equal(2, budget.Spent())
	assert.Equal(SyncSpendByKind{Detail: 2}, budget.Snapshot().SpentByKind)
	_, ok = budget.TrySpend(1)
	assert.False(ok)

	// A refund from the current window still applies.
	current, ok := budget.TrySpend(0)
	assert.True(ok)
	budget.refundKind(current, 1, SyncSpendDetail)
	assert.Equal(1, budget.Spent())
	assert.Equal(SyncSpendByKind{Detail: 1}, budget.Snapshot().SpentByKind)
}

// Reset starts a fresh window too, so an in-flight reservation from before a
// provider-driven reset cannot credit the cleared window either.
func TestSyncBudgetResetDropsInFlightRefund(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	budget := NewSyncBudget(2)

	stale, ok := budget.TrySpend(1)
	assert.True(ok)
	budget.Reset()
	_, ok = budget.TrySpend(2)
	assert.True(ok)

	budget.refundKind(stale, 1, SyncSpendDetail)
	assert.Equal(2, budget.Spent())
}

// The archive reserve holds back a fifth of the provider limit for live and
// essential work, never dropping below the global rate reserve buffer.
func TestArchiveProviderReserveHoldsBackFifthOfLimit(t *testing.T) {
	t.Parallel()

	assert := assert.New(t)
	assert.Equal(1000, ArchiveProviderReserve(5000))
	assert.Equal(300, ArchiveProviderReserve(1500))
	assert.Equal(RateReserveBuffer, ArchiveProviderReserve(500))
	assert.Equal(RateReserveBuffer, ArchiveProviderReserve(0))
	assert.Equal(RateReserveBuffer, ArchiveProviderReserve(-100))
}

func TestSetBudgetLimitAsksForEachProvider(t *testing.T) {
	assert := assert.New(t)
	d := openTestDB(t)
	gitHubKey := RateBucketKey("github", "github.com", "user-a")
	gitLabKey := RateBucketKey("gitlab", "gitlab.example.com", "host")
	gitHub, gitLab := NewSyncBudgetWithEssentialReserve(1000), NewSyncBudgetWithEssentialReserve(1000)
	syncer := NewSyncer(nil, d, nil, nil, time.Minute, map[string]*RateTracker{
		gitHubKey: NewPlatformRateTracker(d, "github", "github.com", "user-a", "rest"),
		gitLabKey: NewPlatformRateTracker(d, "gitlab", "gitlab.example.com", "host", "rest"),
	}, map[string]*SyncBudget{gitHubKey: gitHub, gitLabKey: gitLab})
	limits := func(gitHub, other int) func(platform.Kind) int {
		return func(kind platform.Kind) int {
			if kind == platform.KindGitHub {
				return gitHub
			}
			return other
		}
	}

	assert.True(syncer.SetBudgetLimit(limits(2500, 500)))
	assert.Equal([]int{2500, 500}, []int{gitHub.Limit(), gitLab.Limit()})
	assert.False(syncer.SetBudgetLimit(limits(800, 500)), "no budget was raised")
	assert.True(syncer.SetBudgetLimit(limits(800, 800)))
}
