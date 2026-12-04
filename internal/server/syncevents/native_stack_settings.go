package syncevents

import (
	"context"
	"log/slog"
	"sync/atomic"

	"go.kenn.io/forge/internal/stacks"
	"go.kenn.io/forge/platform"
)

var beforeRestoreBranchDerivedStacksForTest atomic.Pointer[func(context.Context)]

// SetBeforeRestoreBranchDerivedStacksForTest installs a hook called at the
// start of RestoreBranchDerivedStackProjections and returns a restore function.
func SetBeforeRestoreBranchDerivedStacksForTest(fn func(context.Context)) func() {
	var prev *func(context.Context)
	if fn != nil {
		prev = beforeRestoreBranchDerivedStacksForTest.Swap(&fn)
	} else {
		prev = beforeRestoreBranchDerivedStacksForTest.Swap(nil)
	}
	return func() { beforeRestoreBranchDerivedStacksForTest.Store(prev) }
}

// swapGitHubNativeStackPreferenceLocked publishes the preference while the
// caller still holds cfgMu, so the order the syncer observes matches the order
// the config was persisted in. Applying it after the unlock let two concurrent
// writers with opposite values land out of order and leave the runtime
// preference disagreeing with the saved config.
//
// It returns the previous value. Reconciliation keys on that transition rather
// than on a config snapshot read earlier: concurrent writers each hold their own
// snapshot, and reconciling from those could run the restore twice or skip it.
func (s *Handlers) SwapGitHubNativeStackPreferenceLocked(enabled bool) bool {
	if (*s.Syncer) == nil {
		return false
	}
	return (*s.Syncer).SetPreferGitHubNativeStacks(enabled)
}

// reconcileGitHubNativeStackProjection restores branch-derived projections after
// the preference was swapped off. It runs after cfgMu is released and must not
// borrow the request context: the setting is already persisted and the syncer
// already switched, so a client that disconnects mid-request would otherwise
// leave native ordering in place until some later sync happened to re-detect.
func (s *Handlers) ReconcileGitHubNativeStackProjection(previous, enabled bool) {
	if (*s.Syncer) == nil || !previous || enabled {
		return
	}
	s.RestoreBranchDerivedStackProjections()
}

// restoreBranchDerivedStackProjections re-derives every stored GitHub
// repository's stacks from branch relationships. Callers must have established
// that the preview is off; the projection lock then keeps that decision stable
// for the whole sweep.
func (s *Handlers) RestoreBranchDerivedStackProjections() {
	if (*s.Syncer) == nil {
		return
	}
	ctx := s.BgCtx
	if hook := beforeRestoreBranchDerivedStacksForTest.Load(); hook != nil {
		(*hook)(ctx)
	}

	// Serialize per repository with sync hooks and on-demand merge checks:
	// an in-flight sync that captured the preview as enabled must not write
	// native ordering after this reconciliation restores branch inference,
	// and an early merge on one repository must not wait for every other
	// repository in the sweep.
	reconciled := false
	for _, repoID := range s.nativeStackProjectionRepoIDs(ctx) {
		if ctx.Err() != nil {
			break
		}
		stopped := false
		(*s.Syncer).RunUnderStackProjection(func() {
			// A later enable may have already landed and projected while this
			// reconciliation waited for the lock. Replaying the older disable would
			// overwrite the current preference's projection with branch inference.
			if (*s.Syncer).PrefersGitHubNativeStacks() {
				stopped = true
				return
			}
			if err := stacks.RunDetection(ctx, s.Db, repoID); err != nil {
				if ctx.Err() != nil {
					stopped = true
					return
				}
				slog.Warn("reconcile stacks after disabling github native metadata",
					"repo_id", repoID, "err", err)
				return
			}
			reconciled = true
		})
		if stopped {
			break
		}
	}
	if reconciled {
		(*s.Hub).Broadcast(Event{Type: "data_changed", Data: struct{}{}})
	}
}

// nativeStackProjectionRepoIDs returns every stored GitHub repository. The
// preview may have written native ordering into any of them, and the evidence
// that it did is not reliable to scan for: a repository can be dropped from
// config so no sync revisits it, and its cached native rows can be deleted
// independently of the projection they produced. Re-deriving branch inference
// for a repository the preview never touched is a no-op, so reconciliation
// covers the whole set rather than guessing which rows are native.
func (s *Handlers) nativeStackProjectionRepoIDs(ctx context.Context) []int64 {
	repos, err := s.Db.ListRepos(ctx)
	if err != nil {
		slog.Warn("list repos to reconcile after disabling github native metadata",
			"err", err)
		return nil
	}
	repoIDs := make([]int64, 0, len(repos))
	for _, repo := range repos {
		kind, err := platform.NormalizeKind(repo.Platform)
		if err != nil || kind != platform.KindGitHub {
			continue
		}
		repoIDs = append(repoIDs, repo.ID)
	}
	return repoIDs
}
