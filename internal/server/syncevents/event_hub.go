package syncevents

import (
	"context"
	"slices"
	"sort"
	"sync"
	"time"
)

// DefaultSSEBufferSize is the ring-buffer capacity used when no explicit
// size is configured. Sized to cover a typical sleep/wake window of
// burst broadcasts (a few hundred PR refreshes) without being so large
// that a maxed-out replay overwhelms a slow client.
const DefaultSSEBufferSize = 256

// DataChangedInterval is the shortest gap between data_changed events sent
// through Broadcast. The event only tells clients to re-read their
// visible lists, so a burst of detail syncs or relay refreshes needs one
// event, not one per job. Two seconds collapses such bursts while staying
// below the browser's own refresh floor, so it adds no visible latency. An
// ItemChange is not held.
const DataChangedInterval = 2 * time.Second

// ItemChange is the data_changed payload for a change to one pull request or
// issue that the provider just announced. The hub sends it at once and the
// browser refreshes without its usual wait, because the new state is already
// stored and only a delay would keep it off screen.
type ItemChange struct {
	Immediate bool `json:"immediate"`
}

// Event represents an SSE event to broadcast.
type Event struct {
	Type string
	Data any
}

// RecordedEvent is an Event stamped with its monotonically-increasing
// ID. The hub assigns the ID at broadcast time, scoped to its lifetime.
// Subscribers receive
// RecordedEvent values so the SSE handler can write the id back out on
// the wire and clients can carry it on reconnect.
type RecordedEvent struct {
	ID    uint64
	Event Event
}

// EventHub manages SSE subscribers with fan-out broadcasting, monotonic
// event ids, and a ring buffer of recent events for replay on reconnect.
type EventHub struct {
	Mu                sync.Mutex
	Subscribers       map[uint64]chan RecordedEvent
	nextSubID         uint64
	nextEventID       uint64
	lastSyncStatus    *RecordedEvent
	lastConfigStatus  *RecordedEvent
	lastHubConnection *RecordedEvent
	ring              []RecordedEvent
	ringHead          int
	ringCount         int
	done              chan struct{}
	closeOnce         sync.Once
	closed            bool // guarded by mu
	// dataChangedOpen is true while a data_changed interval is running; a
	// data_changed requested inside it sets dataChangedPending and is sent
	// when the interval ends. Both are guarded by mu. The hub's own
	// goroutine times the intervals, woken through dataChangedSent, so
	// timers belong to the hub's creator rather than to whichever goroutine
	// broadcast.
	dataChangedOpen         bool
	dataChangedPending      bool
	dataChangedRepositories []RepositoryEvent
	dataChangedUnscoped     bool
	dataChangedSent         chan struct{}
}

// NewEventHub creates a ready-to-use hub with the default ring capacity.
func NewEventHub() *EventHub {
	return NewEventHubWithCapacity(DefaultSSEBufferSize)
}

// NewEventHubWithCapacity creates a hub whose ring buffer holds at most
// capacity recent events. Capacity must be >= 1; values smaller than 1
// would mean the hub cannot replay anything and break the stale-cursor
// detection logic that needs at least one event to compare against.
func NewEventHubWithCapacity(capacity int) *EventHub {
	return newEventHubWithCapacityAndGeneration(capacity, 0)
}

func newEventHubWithCapacityAndGeneration(capacity int, generation uint64) *EventHub {
	if capacity < 1 {
		panic("server: NewEventHubWithCapacity requires capacity >= 1")
	}
	h := &EventHub{
		Subscribers:     make(map[uint64]chan RecordedEvent),
		nextEventID:     generation,
		ring:            make([]RecordedEvent, capacity),
		done:            make(chan struct{}),
		dataChangedSent: make(chan struct{}, 1),
	}
	go h.timeDataChangedIntervals()
	return h
}

// Subscribe registers a new subscriber. When injectCached is true and a
// cached sync_status exists, it is pre-loaded onto the subscriber's
// channel so a fresh client with no cursor learns the latest sync state
// without a round-trip. Callers that handle replay themselves (the
// cursor-bearing SSE path) pass false to avoid duplicating cached
// events with ring-replay copies. The latest config.changed and hub
// connection events are also pre-loaded for fresh subscribers when
// injectCached is true.
//
// Returns the event channel and the hub's done channel. If the hub is
// already closed, returns an immediately-closed channel and the closed
// done channel so callers can exit cleanly without leaking a goroutine.
func (h *EventHub) Subscribe(
	ctx context.Context, injectCached bool,
) (<-chan RecordedEvent, <-chan struct{}) {
	h.Mu.Lock()
	if h.closed {
		h.Mu.Unlock()
		ch := make(chan RecordedEvent)
		close(ch)
		return ch, h.done
	}
	id := h.nextSubID
	h.nextSubID++
	ch := make(chan RecordedEvent, 16)
	if injectCached {
		h.enqueueCachedLocked(ch)
	}
	h.Subscribers[id] = ch
	h.Mu.Unlock()

	go func() {
		<-ctx.Done()
		h.unsubscribe(id)
	}()

	return ch, h.done
}

// enqueueCachedLocked preloads cached status events in monotonic ID order.
// Caller must hold mu.
func (h *EventHub) enqueueCachedLocked(ch chan<- RecordedEvent) {
	var cached []RecordedEvent
	if h.lastSyncStatus != nil {
		cached = append(cached, *h.lastSyncStatus)
	}
	// Replay the latest config event so a client connecting after a
	// parse error still learns the daemon is running on stale config.
	if h.lastConfigStatus != nil {
		cached = append(cached, *h.lastConfigStatus)
	}
	if h.lastHubConnection != nil {
		cached = append(cached, *h.lastHubConnection)
	}
	sort.Slice(cached, func(i, j int) bool { return cached[i].ID < cached[j].ID })
	for _, rec := range cached {
		ch <- rec
	}
}

// unsubscribeLocked removes and closes the subscriber channel.
// Caller must hold mu.
func (h *EventHub) unsubscribeLocked(id uint64) {
	if ch, ok := h.Subscribers[id]; ok {
		delete(h.Subscribers, id)
		close(ch)
	}
}

// unsubscribe is the locking wrapper for context-cancel cleanup.
func (h *EventHub) unsubscribe(id uint64) {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	h.unsubscribeLocked(id)
}

// Broadcast sends an event to all subscribers, stamps it with the next
// monotonic id, records it in the ring buffer, and updates cached
// latest-status pointers for event types that fresh subscribers need.
// Slow consumers (full channel) are evicted. Returns the assigned id,
// which is useful for tests and for callers that need to correlate the
// broadcast with downstream state.
//
// data_changed is coalesced: at most one is sent per DataChangedInterval.
// The first after a quiet interval is sent at once; later ones inside the
// interval collapse into one sent when it ends, and Broadcast returns 0 for
// them because no ID is assigned yet. An ItemChange is always sent at once.
func (h *EventHub) Broadcast(event Event) uint64 {
	if event.Type == "data_changed" {
		return h.broadcastDataChanged(event)
	}
	return h.BroadcastBuild(func(uint64) Event { return event })
}

// BroadcastBuild assigns the next event ID while holding the hub lock, then
// builds and publishes the event with that ID available to its payload. This
// keeps cursor-bearing JSON data identical to the SSE id on the wire. It
// never coalesces, so callers that need a data_changed ID use it.
func (h *EventHub) BroadcastBuild(build func(uint64) Event) uint64 {
	return h.BroadcastBuildAtLeast(0, build)
}

// BroadcastBuildAtLeast publishes one event whose ID is strictly greater than
// floor. It is used when an authority moves to a replacement hub but browser
// cursors must remain monotonic across the handoff.
func (h *EventHub) BroadcastBuildAtLeast(floor uint64, build func(uint64) Event) uint64 {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return h.broadcastLocked(floor, build)
}

func (h *EventHub) broadcastDataChanged(event Event) uint64 {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	if change, ok := event.Data.(ItemChange); ok && change.Immediate {
		return h.broadcastLocked(0, func(uint64) Event { return event })
	}
	if h.dataChangedOpen {
		h.dataChangedPending = true
		if changes, ok := event.Data.(RepositoryChanges); ok && len(changes.Repositories) > 0 {
			for _, repo := range changes.Repositories {
				if !slices.Contains(h.dataChangedRepositories, repo) {
					h.dataChangedRepositories = append(h.dataChangedRepositories, repo)
				}
			}
		} else {
			h.dataChangedUnscoped = true
		}
		return 0
	}
	h.dataChangedOpen = true
	h.dataChangedSent <- struct{}{}
	return h.broadcastLocked(0, func(uint64) Event { return event })
}

// timeDataChangedIntervals runs one interval after each immediate
// data_changed, then sends the data_changed collapsed into it, if any, and
// times another interval after that. It exits when the hub closes.
func (h *EventHub) timeDataChangedIntervals() {
	for {
		select {
		case <-h.done:
			return
		case <-h.dataChangedSent:
		}
		for open := true; open; {
			interval := time.NewTimer(DataChangedInterval)
			select {
			case <-h.done:
				interval.Stop()
				return
			case <-interval.C:
			}
			h.Mu.Lock()
			if h.dataChangedPending {
				h.dataChangedPending = false
				var data any = struct{}{}
				if !h.dataChangedUnscoped {
					data = RepositoryChanges{Repositories: h.dataChangedRepositories}
				}
				h.dataChangedRepositories = nil
				h.dataChangedUnscoped = false
				h.broadcastLocked(0, func(uint64) Event { return Event{Type: "data_changed", Data: data} })
			} else {
				h.dataChangedOpen = false
				open = false
			}
			h.Mu.Unlock()
		}
	}
}

// broadcastLocked implements BroadcastBuildAtLeast. Caller must hold mu.
func (h *EventHub) broadcastLocked(floor uint64, build func(uint64) Event) uint64 {
	if h.nextEventID < floor {
		h.nextEventID = floor
	}
	h.nextEventID++
	event := build(h.nextEventID)
	rec := RecordedEvent{ID: h.nextEventID, Event: event}

	switch event.Type {
	case "sync_status":
		copyRec := rec
		h.lastSyncStatus = &copyRec
	case "config.changed":
		copyRec := rec
		h.lastConfigStatus = &copyRec
	case "hub_connection_changed":
		copyRec := rec
		h.lastHubConnection = &copyRec
	}

	h.ringStoreLocked(rec)

	for id, ch := range h.Subscribers {
		select {
		case ch <- rec:
		default:
			// Slow consumer — evict
			h.unsubscribeLocked(id)
		}
	}

	return rec.ID
}

// Generation returns the current monotonic event counter without
// emitting an event. Safe to call from read-only request handlers.
func (h *EventHub) Generation() uint64 {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return h.nextEventID
}

// LatestHubConnection returns the cached hub availability
// event, if one has been observed in this hub lifetime.
func (h *EventHub) LatestHubConnection() (Event, bool) {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	if h.lastHubConnection == nil {
		return Event{}, false
	}
	return h.lastHubConnection.Event, true
}

// ringStoreLocked appends rec to the ring buffer, overwriting the oldest
// slot once full. Caller must hold mu.
func (h *EventHub) ringStoreLocked(rec RecordedEvent) {
	capacity := len(h.ring)
	if h.ringCount < capacity {
		h.ring[(h.ringHead+h.ringCount)%capacity] = rec
		h.ringCount++
		return
	}
	h.ring[h.ringHead] = rec
	h.ringHead = (h.ringHead + 1) % capacity
}

// RingSnapshotSince returns the recorded events with ID greater than
// cursor in chronological order, plus a stale flag.
//
//	stale=true  : the cursor cannot be verified against this hub's
//	              retained history. It either predates the ring's
//	              oldest event or points beyond this hub lifetime's
//	              last assigned event. The caller should emit a
//	              reconnect.stale frame and skip replay.
//	stale=false : the returned slice is the (possibly empty) replay.
//	              Empty means the cursor is at or ahead of head.
func (h *EventHub) RingSnapshotSince(
	cursor uint64,
) (events []RecordedEvent, stale bool) {
	h.Mu.Lock()
	defer h.Mu.Unlock()

	return h.ringSnapshotSinceLocked(cursor)
}

// ReplaySnapshotSince returns either the replay snapshot for cursor or,
// when the cursor is stale, an already-assigned synthetic event id for a
// reconnect.stale frame. The stale decision and synthetic id assignment
// happen under the same hub lock so no real broadcast can receive an id
// lower than the stale frame after stale has been observed.
func (h *EventHub) ReplaySnapshotSince(
	cursor uint64,
) (events []RecordedEvent, staleID uint64, stale bool) {
	h.Mu.Lock()
	defer h.Mu.Unlock()

	events, stale = h.ringSnapshotSinceLocked(cursor)
	if !stale {
		return events, 0, false
	}
	h.nextEventID++
	return nil, h.nextEventID, true
}

// ringSnapshotSinceLocked is the lock-held implementation of
// RingSnapshotSince. Caller must hold mu.
func (h *EventHub) ringSnapshotSinceLocked(
	cursor uint64,
) (events []RecordedEvent, stale bool) {
	if h.ringCount == 0 {
		if cursor > h.nextEventID {
			return nil, true
		}
		return nil, false
	}
	if cursor > h.nextEventID {
		return nil, true
	}

	oldest := h.ring[h.ringHead].ID
	if cursor+1 < oldest {
		return nil, true
	}

	out := make([]RecordedEvent, 0, h.ringCount)
	for i := range h.ringCount {
		rec := h.ring[(h.ringHead+i)%len(h.ring)]
		if rec.ID > cursor {
			out = append(out, rec)
		}
	}
	return out, false
}

// AssignSyntheticID consumes one event id without recording an entry in
// the ring or updating the cached sync_status. Used by the SSE handler
// to label the synthetic reconnect.stale frame so client cursors remain
// monotonic across stale boundaries.
func (h *EventHub) AssignSyntheticID() uint64 {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	h.nextEventID++
	return h.nextEventID
}

// SubscriberCount returns the current number of live subscribers.
// Useful for tests that need to synchronize broadcasts with subscriber
// registration.
func (h *EventHub) SubscriberCount() int {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	return len(h.Subscribers)
}

// Close shuts down the hub: closes the done channel so SSE handlers
// exit, marks the hub closed so future Subscribe calls fail fast,
// then cleans up all subscriber channels.
func (h *EventHub) Close() {
	h.closeOnce.Do(func() {
		close(h.done)
		h.Mu.Lock()
		defer h.Mu.Unlock()
		h.closed = true
		for id := range h.Subscribers {
			h.unsubscribeLocked(id)
		}
	})
}
