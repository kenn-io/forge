package github

import (
	"context"
	"sync"
	"sync/atomic"
)

type drainTimeoutsKey struct{}

func withDrainTimeouts(ctx context.Context) context.Context {
	return context.WithValue(ctx, drainTimeoutsKey{}, &sync.Map{})
}

func withDrainRepoTimeout(ctx context.Context, repo RepoRef) context.Context {
	timeouts, ok := ctx.Value(drainTimeoutsKey{}).(*sync.Map)
	if !ok {
		return ctx
	}
	key := repoFailKey(repo)
	value, _ := timeouts.LoadOrStore(key, &atomic.Pointer[error]{})
	return context.WithValue(ctx, repoResponseTimeoutKey{}, value.(*atomic.Pointer[error]))
}
