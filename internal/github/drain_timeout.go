package github

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
)

type (
	drainTimeoutsKey       struct{}
	hostResponseTimeoutKey struct{}
)

type drainTimeouts struct {
	repos sync.Map
	hosts sync.Map
}

type drainTimeout struct {
	repo     RepoRef
	first    atomic.Pointer[error]
	reported atomic.Bool
}

func withDrainTimeouts(ctx context.Context) context.Context {
	return context.WithValue(ctx, drainTimeoutsKey{}, &drainTimeouts{})
}

func withDrainRepoTimeout(ctx context.Context, repo RepoRef) context.Context {
	timeouts, ok := ctx.Value(drainTimeoutsKey{}).(*drainTimeouts)
	if !ok {
		return ctx
	}
	key := repoFailKey(repo)
	value, _ := timeouts.repos.LoadOrStore(key, &drainTimeout{repo: repo})
	host, _ := timeouts.hosts.LoadOrStore(string(repoPlatform(repo))+"/"+repoHost(repo), &atomic.Pointer[error]{})
	ctx = context.WithValue(ctx, hostResponseTimeoutKey{}, host.(*atomic.Pointer[error]))
	return context.WithValue(ctx, repoResponseTimeoutKey{}, &value.(*drainTimeout).first)
}

func recordWorkerTimeout(ctx context.Context, repo RepoRef, err error) {
	timeouts := ctx.Value(drainTimeoutsKey{}).(*drainTimeouts)
	if value, ok := timeouts.repos.Load(repoFailKey(repo)); ok {
		entry := value.(*drainTimeout)
		if first := entry.first.Load(); first != nil && errors.Is(err, *first) {
			entry.reported.Store(true)
		}
	}
}

func (s *Syncer) recordDrainTimeouts(ctx context.Context, state *runState) {
	timeouts := ctx.Value(drainTimeoutsKey{}).(*drainTimeouts)
	timeouts.repos.Range(func(_, value any) bool {
		entry := value.(*drainTimeout)
		if timeout := entry.first.Load(); timeout != nil && !entry.reported.Load() {
			s.recordRepoSync(entry.repo, *timeout)
			s.recordRunError(state, entry.repo, *timeout, (*timeout).Error())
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
