// Package store implements a bounded ring of arbitrary entries with
// session tracking for long-polling clients.
//
// Store is generic over the entry type T. It knows nothing about
// what an entry represents — no timestamps, no states, no field
// names. Its job is to hold the N most recent entries, advance a
// write cursor, and remember which sessions have read up to which
// position.
//
// The wire format of an entry is decided by the caller. The store
// never inspects T; a concrete type with its own MarshalJSON is
// what consumers will see on the wire.
//
// # Session lifetime
//
// A session represents a client that has polled at least once and
// has not yet fallen out of the ring. Sessions are recorded in a
// hashmap keyed by an opaque uint64 identifier; the value is the
// ring position of the last entry the session has read.
//
// A parallel structure, owners, records for each ring position
// which sessions currently point there. Append looks up the slot
// it is about to overwrite and, in the same operation, deletes
// every session whose cursor is there. No scanning of the session
// map, no timers, no generation counter.
//
// The lifetime of a session is bounded by the same event that
// bounds the lifetime of an entry: overwrite by the write cursor.
//
// # Delivery semantics
//
// Delivery is at-most-once per session. Once a session has advanced
// past an entry, the store will not return that entry to that
// session again. A client that misses a response must recover by
// resynchronising with the producer of the data.
package store

import (
	"context"
	"sync"
	"time"

	"getmygeo/internal/logging"
)

// DefaultSize is the number of slots in the ring when no other size
// is specified.
const DefaultSize = 512

// Result is what Poll and Wait return.
//
// Entries is the batch the session had not yet seen, in
// chronological order. NewSession is true if the session was not
// known to Store at the time of the call — the caller should treat
// the batch as authoritative from scratch rather than merging it
// with local state.
type Result[T any] struct {
	Entries    []T
	NewSession bool
}

// Store is the ring plus its session table.
//
// Store is safe for concurrent use. It is created once at daemon
// startup and lives for the process lifetime.
type Store[T any] struct {
	// slots is the ring. Pre-allocated, never resized. The zero
	// value of T is a valid empty slot.
	slots    []T
	writePos int // index of the next slot to write
	count    int // number of live entries, 0..len(slots)

	// sessions maps a session identifier to the ring position of
	// the last entry that session has read.
	sessions map[uint64]int

	// owners is the reverse index: for each ring position, the
	// list of sessions currently pinned there. Consulted by Append
	// to expire sessions in constant time.
	owners [][]uint64

	// notify is closed and replaced on every Append. Waiters read
	// the current channel under the lock, then wait on it without
	// the lock; this guarantees no lost wakeups.
	notify chan struct{}

	mu sync.Mutex
}

// New returns a Store with DefaultSize slots.
func New[T any]() *Store[T] { return NewWithSize[T](DefaultSize) }

// NewWithSize returns a Store with the given number of slots.
// A size of zero or less selects DefaultSize.
func NewWithSize[T any](size int) *Store[T] {
	if size <= 0 {
		size = DefaultSize
	}
	s := &Store[T]{
		slots:    make([]T, size),
		sessions: make(map[uint64]int),
		owners:   make([][]uint64, size),
		notify:   make(chan struct{}),
	}
	logging.L.Info("store: initialized", "size", size)
	return s
}

// ─────────────────────────────────────────────────────────────────────────
//  Write path
// ─────────────────────────────────────────────────────────────────────────

// Append writes an entry to the ring.
//
// Append advances the write cursor. Any session whose cursor
// pointed at the slot being overwritten is removed from the session
// table in the same operation — that is the only place sessions are
// expired.
//
// Append is O(K), where K is the number of sessions pinned at the
// position being overwritten. K is bounded by the number of
// simultaneous pollers.
func (s *Store[T]) Append(e T) {
	s.mu.Lock()

	pos := s.writePos

	// Expire sessions pinned at this position. The reverse index
	// lets us find them without scanning the whole session map.
	//
	// The list is copied before iteration because forgetLocked
	// mutates owners[pos] through unpinLocked; walking the live
	// slice while it shrinks would skip elements. In the common
	// case len(list) is 0 or 1, so the copy is cheap.
	if list := s.owners[pos]; len(list) > 0 {
		expired := make([]uint64, len(list))
		copy(expired, list)
		for _, sid := range expired {
			logging.L.Debug("store: session expired",
				"session", sid,
				"position", pos)
			s.forgetLocked(sid)
		}
	}

	s.slots[pos] = e

	s.writePos = (pos + 1) % len(s.slots)
	if s.count < len(s.slots) {
		s.count++
	}

	old := s.notify
	s.notify = make(chan struct{})

	s.mu.Unlock()

	// Broadcast after releasing the lock. Waiters are not reading
	// the store during this call; they only wake up and re-check.
	close(old)

	logging.L.Debug("store: appended", "position", pos)
}

// ─────────────────────────────────────────────────────────────────────────
//  Read path
// ─────────────────────────────────────────────────────────────────────────

// Poll returns everything the session has not yet seen, without
// blocking.
//
// A session identifier of 0 means "anonymous caller": the store
// returns the entire ring and does not track the caller.
func (s *Store[T]) Poll(sessionID uint64) Result[T] {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pollLocked(sessionID)
}

// Wait is Poll with a deadline. It blocks until at least one new
// entry is available for the session, until the timeout elapses,
// or until ctx is cancelled.
func (s *Store[T]) Wait(ctx context.Context, sessionID uint64, timeout time.Duration) Result[T] {
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	for {
		s.mu.Lock()
		res := s.pollLocked(sessionID)
		hasEntries := len(res.Entries) > 0
		// Capture the current notify channel under the same lock
		// that observed the empty result. This closes the window
		// between checking for entries and starting to wait.
		ch := s.notify
		s.mu.Unlock()

		if hasEntries {
			return res
		}

		select {
		case <-ch:
		case <-timer.C:
			return res
		case <-ctx.Done():
			return res
		}
	}
}

// pollLocked is the shared implementation of Poll and Wait.
// Called under s.mu.
func (s *Store[T]) pollLocked(sessionID uint64) Result[T] {
	// Anonymous caller: full ring, no tracking.
	if sessionID == 0 {
		res := Result[T]{NewSession: true}
		if s.count == 0 {
			return res
		}
		oldest := s.oldestLocked()
		res.Entries = make([]T, 0, s.count)
		for k := 0; k < s.count; k++ {
			res.Entries = append(res.Entries, s.slots[(oldest+k)%len(s.slots)])
		}
		logging.L.Debug("store: poll (anonymous)",
			"entries", len(res.Entries))
		return res
	}

	cursor, known := s.sessions[sessionID]
	res := Result[T]{NewSession: !known}

	if s.count == 0 {
		return res
	}

	oldest := s.oldestLocked()

	if !known {
		// Fresh session: read the entire live window.
		res.Entries = make([]T, 0, s.count)
		for k := 0; k < s.count; k++ {
			res.Entries = append(res.Entries, s.slots[(oldest+k)%len(s.slots)])
		}
		newPos := (oldest + s.count - 1) % len(s.slots)
		s.pinLocked(sessionID, newPos, -1)
		logging.L.Debug("store: poll (new session)",
			"session", sessionID,
			"entries", len(res.Entries),
			"pinned_at", newPos)
		return res
	}

	// Known session: walk from cursor+1 forward until writePos.
	i := (cursor + 1) % len(s.slots)
	for i != s.writePos {
		res.Entries = append(res.Entries, s.slots[i])
		i = (i + 1) % len(s.slots)
	}

	if len(res.Entries) == 0 {
		// Session is caught up; nothing to advance.
		return res
	}

	newPos := (s.writePos - 1 + len(s.slots)) % len(s.slots)
	if newPos != cursor {
		s.pinLocked(sessionID, newPos, cursor)
	}
	logging.L.Debug("store: poll (known session)",
		"session", sessionID,
		"entries", len(res.Entries),
		"pinned_at", newPos)
	return res
}

// ─────────────────────────────────────────────────────────────────────────
//  Session management
// ─────────────────────────────────────────────────────────────────────────

// Forget removes a session from the store.
//
// Calling Forget for a session that was never polled, or was
// already expired by the write cursor, is a no-op.
func (s *Store[T]) Forget(sessionID uint64) {
	if sessionID == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.sessions[sessionID]; ok {
		logging.L.Debug("store: session forgotten", "session", sessionID)
	}
	s.forgetLocked(sessionID)
}

// Known reports whether the session is currently pinned inside
// the ring.
func (s *Store[T]) Known(sessionID uint64) bool {
	if sessionID == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.sessions[sessionID]
	return ok
}

// ─────────────────────────────────────────────────────────────────────────
//  Introspection
// ─────────────────────────────────────────────────────────────────────────

// Size returns the total number of slots in the ring.
func (s *Store[T]) Size() int { return len(s.slots) }

// Len returns the number of entries currently stored.
func (s *Store[T]) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count
}

// SessionCount returns the number of tracked sessions.
func (s *Store[T]) SessionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

// ─────────────────────────────────────────────────────────────────────────
//  Internal helpers (called under s.mu)
// ─────────────────────────────────────────────────────────────────────────

// oldestLocked returns the ring position of the oldest live entry.
func (s *Store[T]) oldestLocked() int {
	return (s.writePos - s.count + len(s.slots)) % len(s.slots)
}

// forgetLocked removes a session from the store.
//
// Single point of removal: both Forget (client-initiated) and
// Append (cursor-initiated expiry) go through here.
func (s *Store[T]) forgetLocked(sessionID uint64) {
	pos, ok := s.sessions[sessionID]
	if !ok {
		return
	}
	s.unpinLocked(pos, sessionID)
	delete(s.sessions, sessionID)
}

// pinLocked records that a session's cursor is now at newPos.
//
// prev < 0 means "session was fresh". Calling with newPos == prev
// is a no-op, avoiding an allocation on every poll of a caught-up
// session.
func (s *Store[T]) pinLocked(sessionID uint64, newPos, prev int) {
	if prev >= 0 {
		if prev == newPos {
			return
		}
		s.unpinLocked(prev, sessionID)
	}
	s.sessions[sessionID] = newPos
	s.owners[newPos] = append(s.owners[newPos], sessionID)
}

// unpinLocked removes a session from the owner list of a position.
//
// When the list becomes empty, the reference to its backing array
// is dropped. Keeping it as list[:0] would leave the array alive
// until the process exits if the list ever grew large.
func (s *Store[T]) unpinLocked(pos int, sessionID uint64) {
	list := s.owners[pos]
	for i, id := range list {
		if id == sessionID {
			list[i] = list[len(list)-1]
			list = list[:len(list)-1]
			if len(list) == 0 {
				s.owners[pos] = nil
			} else {
				s.owners[pos] = list
			}
			return
		}
	}
}