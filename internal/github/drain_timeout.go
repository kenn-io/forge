package github

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
)

type (
	drainTimeoutsKey     struct{}
	drainTimeoutEntryKey struct{}
)

type drainTimeout struct {
	repo     RepoRef
	resolved atomic.Pointer[RepoRef]
	first    atomic.Pointer[error]
	reported atomic.Bool
}

func withDrainTimeouts(ctx context.Context) context.Context {
	return context.WithValue(ctx, drainTimeoutsKey{}, &sync.Map{})
}

func withDrainRepoTimeout(ctx context.Context, repo RepoRef) context.Context {
	timeouts, ok := ctx.Value(drainTimeoutsKey{}).(*sync.Map)
	if !ok {
		return ctx
	}
	value, _ := timeouts.LoadOrStore(mergeQueueRepoKey(repo), &drainTimeout{repo: repo})
	entry := value.(*drainTimeout)
	ctx = context.WithValue(ctx, drainTimeoutEntryKey{}, entry)
	return context.WithValue(ctx, repoResponseTimeoutKey{}, &entry.first)
}

// Move a route-only entry to the provider key once identity resolution succeeds.
func promoteDrainRepoTimeout(ctx context.Context, repo RepoRef) {
	timeouts, ok := ctx.Value(drainTimeoutsKey{}).(*sync.Map)
	if !ok {
		return
	}
	entry, ok := ctx.Value(drainTimeoutEntryKey{}).(*drainTimeout)
	if !ok {
		return
	}
	oldKey, newKey := mergeQueueRepoKey(entry.repo), mergeQueueRepoKey(repo)
	entry.resolved.Store(&repo)
	if oldKey != newKey {
		timeouts.Store(newKey, entry)
		timeouts.Delete(oldKey)
	}
}

func hostTimedOut(ctx context.Context, repo RepoRef) bool {
	timeouts, ok := ctx.Value(drainTimeoutsKey{}).(*sync.Map)
	if !ok {
		return false
	}
	timedOut := false
	timeouts.Range(func(_, value any) bool {
		entry := value.(*drainTimeout)
		if repoPlatform(entry.repo) == repoPlatform(repo) && repoHost(entry.repo) == repoHost(repo) && entry.first.Load() != nil {
			timedOut = true
			return false
		}
		return true
	})
	return timedOut
}

func recordWorkerTimeout(ctx context.Context, err error) {
	if entry, ok := ctx.Value(drainTimeoutEntryKey{}).(*drainTimeout); ok {
		if first := entry.first.Load(); first != nil && errors.Is(err, *first) {
			entry.reported.Store(true)
		}
	}
}

func (s *Syncer) recordDrainTimeouts(ctx context.Context, state *runState, results []RepoSyncResult) {
	timeouts := ctx.Value(drainTimeoutsKey{}).(*sync.Map)
	timeouts.Range(func(_, value any) bool {
		entry := value.(*drainTimeout)
		if timeout := entry.first.Load(); timeout != nil && !entry.reported.Load() {
			repo := entry.repo
			if resolved := entry.resolved.Load(); resolved != nil {
				repo = *resolved
			}
			s.recordRepoSync(repo, *timeout)
			s.recordRunError(state, repo, *timeout, (*timeout).Error())
			ref := repoResult(entry.repo)
			for i := range results {
				result := &results[i]
				if result.Platform == ref.Platform && result.PlatformHost == ref.PlatformHost && result.Owner == ref.Owner && result.Name == ref.Name && result.Error == "" {
					result.Error = (*timeout).Error()
				}
			}
		}
		return true
	})
}

func repoTimedOut(ctx context.Context, err error) bool {
	first, ok := ctx.Value(repoResponseTimeoutKey{}).(*atomic.Pointer[error])
	if !ok {
		return false
	}
	timeout := first.Load()
	return timeout != nil && errors.Is(err, *timeout)
}
