package semantic

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
)

// Live owns the provider's current index and its refresh loop.
type Live struct {
	ctx     context.Context
	current atomic.Pointer[liveIndex]
	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
}

type liveIndex struct {
	index  *Indexer
	failed bool
}

func NewLive(ctx context.Context, index *Indexer, failed bool) *Live {
	l := &Live{ctx: ctx}
	l.start(index, failed)
	return l
}

func (l *Live) start(index *Indexer, failed bool) {
	l.current.Store(&liveIndex{index, failed})
	if index == nil {
		return
	}
	ctx, cancel := context.WithCancel(l.ctx)
	l.cancel = cancel
	l.done = make(chan struct{})
	go func() {
		defer close(l.done)
		index.Run(ctx)
	}()
}

// Current reports the index and whether it failed to open.
func (l *Live) Current() (*Indexer, bool) {
	if l == nil {
		return nil, false
	}
	state := l.current.Load()
	return state.index, state.failed
}

func (l *Live) Wake() {
	if index, _ := l.Current(); index != nil {
		index.Wake()
	}
}

// Replace closes the sidecar before open can rebuild it for another model.
// Keep the old snapshot visible until the new one is ready.
func (l *Live) Replace(open func() (*Indexer, error)) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if index, _ := l.Current(); index != nil {
		l.cancel()
		<-l.done
		if err := index.Close(); err != nil {
			slog.Warn("close semantic index", "err", err)
			if open == nil {
				return err
			}
		}
	}
	var index *Indexer
	var err error
	if open != nil {
		index, err = open()
	}
	l.start(index, err != nil)
	return err
}

func (l *Live) Close() error { return l.Replace(nil) }
