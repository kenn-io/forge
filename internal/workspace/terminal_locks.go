package workspace

import (
	"context"
	"sync"
)

type terminalLocks struct {
	mu      sync.Mutex
	entries map[string]*terminalLock
}

type terminalLock struct {
	slot chan struct{}
	refs int
}

func (l *terminalLocks) acquire(ctx context.Context, id string) (func(), error) {
	l.mu.Lock()
	if l.entries == nil {
		l.entries = make(map[string]*terminalLock)
	}
	entry := l.entries[id]
	if entry == nil {
		entry = &terminalLock{slot: make(chan struct{}, 1)}
		l.entries[id] = entry
	}
	entry.refs++
	l.mu.Unlock()

	releaseRef := func() {
		l.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(l.entries, id)
		}
		l.mu.Unlock()
	}
	select {
	case entry.slot <- struct{}{}:
		return func() { <-entry.slot; releaseRef() }, nil
	case <-ctx.Done():
		releaseRef()
		return nil, ctx.Err()
	}
}
