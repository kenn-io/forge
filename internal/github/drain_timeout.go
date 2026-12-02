package github

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
)

type (
	drainTimeoutsKey    struct{}
	drainRepoTimeoutKey struct{}
	drainHostKey        string
)

type drainTimeout struct {
	repo     RepoRef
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
	key := repoFailKey(repo)
	value, _ := timeouts.LoadOrStore(key, &drainTimeout{repo: repo})
	host, _ := timeouts.LoadOrStore(drainHostKey(string(repoPlatform(repo))+"/"+repoHost(repo)), &atomic.Pointer[error]{})
	ctx = context.WithValue(ctx, drainRepoTimeoutKey{}, &value.(*drainTimeout).first)
	return context.WithValue(ctx, repoResponseTimeoutKey{}, host.(*atomic.Pointer[error]))
}

func recordWorkerTimeout(ctx context.Context, repo RepoRef, err error) {
	timeouts := ctx.Value(drainTimeoutsKey{}).(*sync.Map)
	if value, ok := timeouts.Load(repoFailKey(repo)); ok {
		entry := value.(*drainTimeout)
		if first := entry.first.Load(); first != nil && errors.Is(err, *first) {
			entry.reported.Store(true)
		}
	}
}

func (s *Syncer) recordDrainTimeouts(ctx context.Context, state *runState, results []RepoSyncResult) {
	timeouts := ctx.Value(drainTimeoutsKey{}).(*sync.Map)
	timeouts.Range(func(_, value any) bool {
		entry, ok := value.(*drainTimeout)
		if !ok {
			return true
		}
		if timeout := entry.first.Load(); timeout != nil && !entry.reported.Load() {
			s.recordRepoSync(entry.repo, *timeout)
			s.recordRunError(state, entry.repo, *timeout, (*timeout).Error())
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
