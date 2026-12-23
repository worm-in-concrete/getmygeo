
// Package event implements the event.* namespace: reading the
// audit ring, either in one shot or by long-polling.
//
// The two commands here are the read side of the store. The write
// side is everywhere else — pipeline runs, config changes,
// scheduler ticks all append to the same ring, and event.snapshot
// and event.wait let a client see what has been written.
//
// The package knows the store's shape only through the methods it
// calls: Poll and Wait. It does not know what an entry contains
// beyond "it is something JSON-serializable", and it never writes.
package event

import (
	"getmygeo/internal/audit"
)

// ─── event.snapshot ──────────────────────────────────────────────────────

// SnapshotPayload is empty.
//
// Snapshot is always anonymous: it returns the entire ring without
// touching any session's cursor. A client that wants to
// resynchronise after losing its session calls snapshot, gets the
// whole picture, and continues polling from there.
type SnapshotPayload struct{}

// SnapshotResponse carries every live entry in the ring, in
// chronological order.
type SnapshotResponse struct {
	Entries []audit.Entry `json:"entries"`
}

// ─── event.wait ──────────────────────────────────────────────────────────

// WaitPayload requests long-polling on the audit ring.
type WaitPayload struct {
	// SessionID identifies the caller across polls. The store
	// tracks, per session, the position of the last entry that
	// session has read; subsequent polls return only what has
	// arrived since. Zero means "anonymous": the ring is returned
	// in full and no position is recorded.
	//
	// SessionID is derived by the caller from whatever the
	// transport offers — for LuCI, a hash of ubus_rpc_session.
	// The panel treats it as an opaque number.
	SessionID uint64 `json:"session_id,omitempty"`

	// Timeout is the maximum number of seconds to wait for new
	// entries. Zero selects the daemon-configured default; values
	// above the configured maximum are clamped to it. The maximum
	// exists because transports have their own timeouts: an rpcd
	// exec, for example, dies if the shim does not finish in time.
	Timeout int `json:"timeout,omitempty" cli:"--timeout" help:"seconds to wait; 0 means use the default"`
}

// WaitResponse is the reply for event.wait.
type WaitResponse struct {
	// Entries is what the session had not yet seen. Empty when
	// the wait timed out without new entries.
	Entries []audit.Entry `json:"entries"`

	// NewSession is true when the session was not known to the
	// store at the time of the call. A new session receives the
	// whole ring, so the caller may treat the batch as a fresh
	// starting point rather than a delta.
	NewSession bool `json:"new_session,omitempty"`
}