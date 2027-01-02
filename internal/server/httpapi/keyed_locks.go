package httpapi

import (
	"context"
	"fmt"
	"sync"
)

// KeyedLocks serializes work per key, such as one item's read-modify-write
// mutations. The zero value is ready to use.
type KeyedLocks struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

// keyedLock is a one-slot channel rather than a mutex, so waiting on it is
// a durable block that testing/synctest can observe.
type keyedLock struct {
	slot chan struct{}
	refs int
}

// Lock blocks until key is free and returns its release. Entries are removed
// once nothing holds or waits on them.
func (l *KeyedLocks) Lock(key string) func() {
	entry := l.acquireRef(key)
	entry.slot <- struct{}{}
	return func() { l.release(key, entry) }
}

// LockContext blocks until key is free or ctx is done, returning the release
// function or ctx.Err().
func (l *KeyedLocks) LockContext(ctx context.Context, key string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entry := l.acquireRef(key)
	select {
	case entry.slot <- struct{}{}:
		return func() { l.release(key, entry) }, nil
	case <-ctx.Done():
		l.dropRef(key, entry)
		return nil, ctx.Err()
	}
}

func (l *KeyedLocks) acquireRef(key string) *keyedLock {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.locks == nil {
		l.locks = make(map[string]*keyedLock)
	}
	entry := l.locks[key]
	if entry == nil {
		entry = &keyedLock{slot: make(chan struct{}, 1)}
		l.locks[key] = entry
	}
	entry.refs++
	return entry
}

func (l *KeyedLocks) dropRef(key string, entry *keyedLock) {
	l.mu.Lock()
	entry.refs--
	if entry.refs == 0 {
		delete(l.locks, key)
	}
	l.mu.Unlock()
}

// TryLock takes key only when it is free, and then returns its release and
// true. It never waits.
func (l *KeyedLocks) TryLock(key string) (func(), bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.locks[key] != nil {
		return nil, false
	}
	if l.locks == nil {
		l.locks = make(map[string]*keyedLock)
	}
	entry := &keyedLock{slot: make(chan struct{}, 1), refs: 1}
	entry.slot <- struct{}{}
	l.locks[key] = entry
	return func() { l.release(key, entry) }, true
}

func (l *KeyedLocks) release(key string, entry *keyedLock) {
	<-entry.slot
	l.dropRef(key, entry)
}

// membershipLocks is process-wide because several handlers read and rewrite
// an item's labels or assignees: the PR and issue label and assignee routes
// and workspace auto-assignment. They must all wait on the same lock.
var membershipLocks KeyedLocks

// LockItemMembership serializes read-modify-write changes to one field
// ("labels" or "assignees") of one PR or issue and returns the release.
// itemType keeps a pull request and an issue with the same number apart.
func LockItemMembership(itemType string, repoID int64, number int, field string) func() {
	return membershipLocks.Lock(fmt.Sprintf("%s\x00%d\x00%d\x00%s", itemType, repoID, number, field))
}
