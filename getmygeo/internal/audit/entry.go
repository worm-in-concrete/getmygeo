// Package audit defines the log entry shape used by getmygeo.
//
// Store (internal/store) is generic over the entry type; it decides
// nothing about what an entry contains. This package provides the
// concrete type getmygeo stores.
//
// # Wire shape
//
// Every entry on the wire is a single JSON object with exactly four
// top-level fields:
//
//	{"ts": 1737000000,
//	 "state": "success",
//	 "task": "list.update",
//	 "payload": {"name": "discord", "phase": "deploy"}}
//
// The envelope — ts, state, task, payload — is fixed and known to
// both the daemon and every client. Its shape is defined here and
// nowhere else: producers supply a task tag and a payload object,
// and this package wraps them. A producer never assembles the
// envelope itself, and a consumer never has to guess which fields
// are structural and which belong to the payload.
//
// # Why four fields and not more
//
// Earlier versions of this package spliced a producer-supplied
// object at the top level, so an entry could carry arbitrary keys
// alongside ts and state:
//
//	{"ts": ..., "state": ..., "name": "discord", "phase": "deploy"}
//
// That made the wire shape depend on the producer, which made it
// impossible for a generic consumer — a poller, a store, a schema
// validator — to know what it was looking at. The current shape
// separates the envelope from the payload. Everything a producer
// wants to say about an event goes into Payload; nothing goes
// into the envelope except the four fields above.
package audit

import (
	"bytes"
	"encoding/json"
	"strconv"
	"time"
)

// State describes the outcome of an operation.
//
// The set of values is a contract with log consumers: adding new
// states is safe, but changing the meaning of an existing one
// breaks every dashboard that relies on it.
type State string

const (
	StateInfo    State = "info"    // informational, no outcome yet
	StateRunning State = "running" // in progress
	StateSuccess State = "success" // completed successfully
	StateFailure State = "failure" // completed with an error
)

// Entry is one audit record.
//
// Every field corresponds to exactly one key of the envelope. Payload
// is stored as raw JSON rather than a typed value so that this
// package does not need to know the shape of any particular event:
// the producer decides what goes into it, and the codec writes the
// bytes unchanged.
//
// The zero value is a valid Entry: no payload, no task, no state,
// ts at Unix epoch. It will marshal to a well-formed object, though
// an entry in that shape carries no useful information. Producers
// should always go through New.
type Entry struct {
	// Ts is the Unix time the entry was created, in seconds.
	//
	// Seconds, not milliseconds or nanoseconds: the log is read by
	// humans in logread and by simple dashboards that do not need
	// sub-second precision. Second granularity also keeps the
	// wire form compact, which matters on a router where the ring
	// can hold hundreds of entries.
	Ts int64

	// State is the outcome of the operation the entry describes.
	State State

	// Task is the command tag this entry belongs to: "list.update",
	// "meta.version", or any other tag registered in the panel.
	//
	// An empty Task is legal at the type level but should never
	// appear in practice: every entry is produced in the context
	// of some operation, and that operation has a tag. A consumer
	// that needs to route entries by task (the poller, the
	// schema-driven UI) treats an empty Task as a malformed entry
	// and drops it.
	Task string

	// Payload is the producer's data for this entry, stored raw.
	//
	// When non-nil it must be a JSON object; when nil, the marshalled
	// form uses an empty object. A non-object payload (array, string,
	// number) is not rejected here — this package does not inspect
	// the bytes — but every consumer in the project assumes an
	// object, so producing anything else is a bug in the caller.
	//
	// The bytes are written to the wire unchanged: no merging, no
	// splicing, no key rearrangement. This is deliberate. The whole
	// point of the envelope is that the payload is opaque to
	// everything except the producer and the code that understands
	// that particular task.
	Payload json.RawMessage
}

// New builds an Entry from a state, a task tag, and a payload value.
//
// The payload is marshalled immediately, so the returned Entry holds
// a private copy and can safely outlive the caller's data. If
// marshalling fails, the error is returned and no Entry is produced.
//
// A nil payload is normalised to an empty object rather than left
// nil. This keeps the invariant that Entry.Payload is always valid
// JSON of the expected shape, so MarshalJSON can write it without a
// second check. It also means the wire form is uniform: every entry
// has a payload key, even if it is empty.
//
// If payload is already a json.RawMessage, it is passed through
// without re-marshalling — json.Marshal recognises the type and
// copies the bytes. This lets a producer that has already serialised
// its data avoid a redundant round-trip.
func New(state State, task string, payload any) (Entry, error) {
	raw := json.RawMessage("{}")
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return Entry{}, err
		}
		raw = b
	}
	return Entry{
		Ts:      time.Now().Unix(),
		State:   state,
		Task:    task,
		Payload: raw,
	}, nil
}

// MarshalJSON produces the wire shape.
//
// The output is a single JSON object with exactly four keys in a
// fixed order: ts, state, task, payload. Field order is not
// significant in JSON — every parser reads by name — but keeping
// it stable makes log lines easier to scan and diffs between
// captures easier to read.
//
// No splicing, no merging, no conditional shape. Every entry
// marshals the same way; the only variable is the contents of
// Payload.
func (e Entry) MarshalJSON() ([]byte, error) {
	// Rough sizing: envelope overhead is under 64 bytes, payload
	// dominates. A single Grow call avoids repeated reallocation
	// while the four pieces are written.
	var b bytes.Buffer
	b.Grow(len(e.Payload) + 96)

	b.WriteString(`{"ts":`)
	b.WriteString(strconv.FormatInt(e.Ts, 10))

	b.WriteString(`,"state":`)
	b.WriteString(strconv.Quote(string(e.State)))

	b.WriteString(`,"task":`)
	b.WriteString(strconv.Quote(e.Task))

	b.WriteString(`,"payload":`)
	if len(e.Payload) == 0 {
		// A zero Payload marshals as an empty object, matching the
		// normalisation in New. This path exists for Entries built
		// without the constructor — for example, a zero Entry in a
		// test — and never appears in production.
		b.WriteString("{}")
	} else {
		b.Write(e.Payload)
	}

	b.WriteByte('}')
	return b.Bytes(), nil
}