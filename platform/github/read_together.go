package github

import (
	"context"
	"sync"
)

type (
	sequentialReadsKey  struct{}
	overlappingReadsKey struct{}
)

// WithSequentialReads makes ReadTogether run its reads in turn under ctx.
// Scheduled passes need that: they refresh many items that nobody is waiting
// for, and GitHub limits requests per minute. Archive work also charges each
// request by how far the quota fell since the request was sent, which counts
// requests sent beside it too.
func WithSequentialReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, sequentialReadsKey{}, true)
}

// SequentialReads reports whether WithSequentialReads applies to ctx.
func SequentialReads(ctx context.Context) bool {
	return ctx.Value(sequentialReadsKey{}) != nil
}

// OverlappingReads reports a request that ReadTogether sent beside others, so
// the quota drop its response shows is not the cost of that request alone.
func OverlappingReads(ctx context.Context) bool {
	return ctx.Value(overlappingReadsKey{}) != nil
}

// ReadTogether runs reads that do not need each other's answers at once and
// waits for all of them. Each read must keep its own result and error.
func ReadTogether(ctx context.Context, reads ...func(context.Context)) {
	if SequentialReads(ctx) {
		for _, read := range reads {
			read(ctx)
		}
		return
	}
	ctx = context.WithValue(ctx, overlappingReadsKey{}, true)
	var group sync.WaitGroup
	for _, read := range reads {
		group.Go(func() { read(ctx) })
	}
	group.Wait()
}
