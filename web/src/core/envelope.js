// Envelope is the fixed outer shape of every log entry produced by
// the getmygeo daemon and consumed by any client.
//
// On the wire, an entry is a single JSON object with exactly four
// fields:
//
//     {"ts": 1790096063,
//      "state": "running",
//      "task": "list.update",
//      "payload": {"name": "discord", "phase": "download"}}
//
// Everything the daemon wants to say about a specific event lives
// inside payload. The envelope carries only structural information
// — when the event happened, what state it describes, and which
// task it belongs to. Nothing else.
//
// The four field names are a contract between the Go side (where
// audit.Entry defines them) and every client. There is no code
// generation: if Go adds a fifth field, the client will not know
// until it is updated. That is deliberate — the envelope is small
// enough that keeping it in sync by hand is cheaper than any
// machinery that would automate it. The comment above audit.Entry
// in internal/audit/entry.go is the canonical definition; this
// file mirrors it.
import * as log from './log.js';

// ENVELOPE lists the fields that every event must carry. Order
// matters only for the error messages and for the encode output;
// JSON parsers read by name, not by position.
export const ENVELOPE = ['ts', 'state', 'task', 'payload'];

const ENVELOPE_FIELDS = new Set(ENVELOPE);

// warnedFields remembers which unexpected field names have already
// produced a warning. A daemon that adds a new field, or a client
// that decodes a long batch with a stale envelope, would otherwise
// flood the console with duplicates of the same message. The set
// grows only with distinct names, so its size is bounded by the
// number of unique fields ever seen — not by the number of events.
const warnedFields = new Set();

function warnUnknownField(name) {
    if (warnedFields.has(name)) return;
    warnedFields.add(name);
    log.warn('envelope: unknown field ignored', name);
}

// decode takes a parsed JSON value from the daemon and returns an
// event with exactly the four envelope fields.
//
// Unknown top-level fields are ignored with a one-time warning.
// This is forward-compatible: a daemon that starts sending a fifth
// field will not break a client that has not been updated. The
// warning surfaces the mismatch during development without
// requiring a hard failure.
//
// A malformed envelope — missing a structural field, wrong type,
// payload not an object — throws. This is a programming error or
// a wire-format violation, not a recoverable condition. The
// caller decides what to do: skip the event, log it, disconnect.
export function decode(raw) {
    if (raw === null || typeof raw !== 'object' || Array.isArray(raw)) {
        throw new TypeError('envelope: expected object');
    }

    for (const key of Object.keys(raw)) {
        if (!ENVELOPE_FIELDS.has(key)) {
            warnUnknownField(key);
        }
    }

    for (const field of ENVELOPE) {
        if (!(field in raw)) {
            throw new Error(
                'envelope: missing field ' + JSON.stringify(field)
            );
        }
    }

    if (typeof raw.ts !== 'number') {
        throw new TypeError('envelope: ts must be a number');
    }
    if (typeof raw.state !== 'string') {
        throw new TypeError('envelope: state must be a string');
    }
    if (typeof raw.task !== 'string') {
        throw new TypeError('envelope: task must be a string');
    }
    if (
        raw.payload !== null &&
        (typeof raw.payload !== 'object' || Array.isArray(raw.payload))
    ) {
        throw new TypeError('envelope: payload must be an object or null');
    }

    return {
        ts: raw.ts,
        state: raw.state,
        task: raw.task,
        payload: raw.payload === null ? {} : raw.payload,
    };
}

// encode is the inverse of decode.
//
// Used by tests and by any local producer — a mock transport, a
// development tool — that needs to put an event onto the same
// shape the daemon would. Production code on the client side never
// encodes; the daemon is the only producer.
export function encode(event) {
    if (event === null || typeof event !== 'object') {
        throw new TypeError('envelope: expected object');
    }
    return {
        ts: event.ts,
        state: event.state,
        task: event.task,
        payload: event.payload === undefined ? {} : event.payload,
    };
}