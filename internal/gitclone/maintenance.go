package gitclone

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// defaultGCAutoPackLimit matches Git's gc.autoPackLimit default.
	// Managed Git commands run with gc.auto=0 through kit/git/cmd so detached
	// background GC never races short-lived commands or test cleanup; this
	// threshold decides when Forge runs synchronous, lock-guarded maintenance.
	defaultGCAutoPackLimit = 50
	// defaultGCAutoLooseThreshold matches Git's gc.auto default. Git estimates
	// total loose objects from objects/17 alone.
	defaultGCAutoLooseThreshold = 6700
	// defaultGCCooldown bounds how often one clone attempts maintenance, even
	// if a repository stays above threshold or a GC attempt fails.
	defaultGCCooldown = time.Hour
)

func (m *Manager) gcPackLimit() int {
	if m.gcAutoPackLimit > 0 {
		return m.gcAutoPackLimit
	}
	return defaultGCAutoPackLimit
}

func (m *Manager) gcLooseThreshold() int {
	if m.gcAutoLooseThreshold > 0 {
		return m.gcAutoLooseThreshold
	}
	return defaultGCAutoLooseThreshold
}

func (m *Manager) gcCooldownDuration() time.Duration {
	if m.gcCooldown > 0 {
		return m.gcCooldown
	}
	return defaultGCCooldown
}

func (m *Manager) gcClock() time.Time {
	if m.gcNow != nil {
		return m.gcNow()
	}
	return time.Now()
}

func (m *Manager) maintenanceCoolingDown(clonePath string, now time.Time, cooldown time.Duration) bool {
	key := filepath.Clean(clonePath)
	m.gcMu.Lock()
	defer m.gcMu.Unlock()
	last, ok := m.gcLastAttempt[key]
	return ok && now.Sub(last) < cooldown
}

func (m *Manager) recordMaintenanceAttempt(clonePath string, at time.Time) {
	key := filepath.Clean(clonePath)
	m.gcMu.Lock()
	defer m.gcMu.Unlock()
	if m.gcLastAttempt == nil {
		m.gcLastAttempt = make(map[string]time.Time)
	}
	m.gcLastAttempt[key] = at
}

func (m *Manager) clearMaintenanceAttempt(clonePath string) {
	key := filepath.Clean(clonePath)
	m.gcMu.Lock()
	defer m.gcMu.Unlock()
	delete(m.gcLastAttempt, key)
}

// cloneNeedsMaintenance checks Git's own gc --auto thresholds in process so
// ordinary fetches avoid acquiring the clone lock or spawning a git subprocess.
func cloneNeedsMaintenance(clonePath string, packLimit, looseThreshold int) bool {
	if packLimit > 0 {
		if entries, err := os.ReadDir(filepath.Join(clonePath, "objects", "pack")); err == nil {
			if countUnkeptPacks(entries) > packLimit {
				return true
			}
		}
	}
	if looseThreshold > 0 {
		// Git's builtin/gc.c estimates total loose objects from objects/17
		// and triggers once entries exceed ceil(gc.auto / 256).
		bucketLimit := (looseThreshold + 255) / 256
		if entries, err := os.ReadDir(filepath.Join(clonePath, "objects", "17")); err == nil {
			loose := 0
			for _, entry := range entries {
				if entry.IsDir() {
					continue
				}
				name := entry.Name()
				if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "tmp_") {
					continue
				}
				loose++
				if loose > bucketLimit {
					return true
				}
			}
		}
	}
	return false
}

func countUnkeptPacks(entries []os.DirEntry) int {
	var kept map[string]struct{}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if stem, ok := strings.CutSuffix(entry.Name(), ".keep"); ok {
			if kept == nil {
				kept = make(map[string]struct{})
			}
			kept[stem] = struct{}{}
		}
	}
	packs := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		stem, ok := strings.CutSuffix(entry.Name(), ".pack")
		if !ok {
			continue
		}
		if _, isKept := kept[stem]; isKept {
			continue
		}
		packs++
	}
	return packs
}

// maybeRunMaintenance runs synchronous git gc --auto under the clone's
// worktree lock when packfile or loose-object counts exceed Git's auto
// thresholds and the per-clone cooldown has elapsed. Failures are logged and
// never fail the preceding fetch.
func (m *Manager) maybeRunMaintenance(ctx context.Context, clonePath string) {
	if ctx.Err() != nil {
		return
	}
	packLimit := m.gcPackLimit()
	looseThreshold := m.gcLooseThreshold()
	cooldown := m.gcCooldownDuration()
	if m.maintenanceCoolingDown(clonePath, m.gcClock(), cooldown) {
		return
	}
	if !cloneNeedsMaintenance(clonePath, packLimit, looseThreshold) {
		return
	}
	_, err := withCloneWorktreeLock(ctx, clonePath, func() ([]byte, error) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if m.maintenanceCoolingDown(clonePath, m.gcClock(), cooldown) {
			return nil, nil
		}
		if !cloneNeedsMaintenance(clonePath, packLimit, looseThreshold) {
			return nil, nil
		}
		runner := newGitRunner().
			WithConfig("gc.auto", strconv.Itoa(looseThreshold)).
			WithConfig("gc.autoPackLimit", strconv.Itoa(packLimit)).
			WithConfig("gc.autoDetach", "false").
			WithConfig("maintenance.auto", "false")
		_, stderr, runErr := runGitCommand(ctx, runner, clonePath, nil, "gc", "--auto", "--quiet")
		if ctx.Err() == nil {
			m.recordMaintenanceAttempt(clonePath, m.gcClock())
		}
		if runErr != nil {
			return nil, wrapGitError(runErr, stderr)
		}
		return nil, nil
	})
	if err != nil && ctx.Err() == nil {
		slog.Warn("bare clone maintenance failed", "path", clonePath, "err", err)
	}
}
