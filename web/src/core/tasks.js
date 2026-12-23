// Tasks is the list of pending operations this client initiated.
//
// The table holds only what this client asked for. An event that
// arrives from the daemon and matches no pending task is still
// dispatched to the DOM — tiles update, indicators flash — but it
// does not create an entry here. The table is a ledger of
// outstanding requests, not a mirror of the daemon's state.
//
// # Identity
//
// A task is identified by tag and payload, independent of key
// order. Two tasks with the same tag and an equivalent payload are
// the same task. This mirrors what the daemon already does with
// its inflight map: two concurrent requests for "list.update
// discord" merge into one run. The table mirrors that rule so a
// second click on the same button does not create a phantom task
// the daemon will never answer separately.
//
// # Lifetime
//
// A task lives until it is removed by its own handler or until
// its TTL expires. The daemon bounds every pipeline run with
// runTimeout (five minutes in the orchestrator); a client task
// that has not completed in twice that time is not going to
// complete, and the entry is dead weight. Expiry is enforced
// lazily: sweepExpired runs at the start of create and size,
// and match skips expired entries even before a sweep. This
// avoids timers while keeping memory bounded — every new click
// pushes the table forward and drops whatever is stale.
//
// # Payload matching
//
// Payloads grow on the daemon side as the operation progresses.
// The client sends {"name": "discord"}; the daemon responds with
// {"name": "discord", "phase": "download", "caller": "socket(root)"}.
// Strict equality would never match them. Instead, matching is by
// subset: every field of the client payload must be present in
// the server payload with an equal value. Extra server fields are
// ignored.
//
// This is why the table does not need to know which payload
// fields are "the key". It checks every field of its own payload
// against the incoming one. An empty client payload matches every
// server payload of the same task; this is correct for commands
// like list.update_all that carry no arguments.

// DEFAULT_TTL_MS is the client-side timeout for a pending task.
//
// Chosen to be slightly longer than the orchestrator's runTimeout
// (5 minutes): a task that has not completed by then is stuck,
// and its entry is just consuming memory. Six minutes leaves a
// margin for clock skew and for events that are in flight when
// the daemon-side timeout fires.
const DEFAULT_TTL_MS = 6 * 60 * 1000;

/**
 * canonicalize produces a stable string representation of a value,
 * independent of object key order.
 *
 * Used only for task identity at create() time, not for payload
 * matching — matching uses subset(), which does not need
 * canonical strings.
 */
function canonicalize(value) {
    if (value === null) return 'null';
    if (typeof value === 'boolean') return value ? 'true' : 'false';
    if (typeof value === 'number') return String(value);
    if (typeof value === 'string') return JSON.stringify(value);
    if (Array.isArray(value)) {
        return '[' + value.map(canonicalize).join(',') + ']';
    }
    if (typeof value === 'object') {
        const keys = Object.keys(value).sort();
        const parts = new Array(keys.length);
        for (let i = 0; i < keys.length; i++) {
            parts[i] =
                JSON.stringify(keys[i]) + ':' + canonicalize(value[keys[i]]);
        }
        return '{' + parts.join(',') + '}';
    }
    return JSON.stringify(String(value));
}

/**
 * subset reports whether every field of `sub` is present in `sup`
 * with an equal value.
 */
function subset(sub, sup) {
    if (sub === sup) return true;
    if (sub === null || sup === null) return false;
    if (typeof sub !== 'object' || typeof sup !== 'object') return false;

    const subIsArray = Array.isArray(sub);
    const supIsArray = Array.isArray(sup);
    if (subIsArray !== supIsArray) return false;

    if (subIsArray) {
        if (sub.length !== sup.length) return false;
        for (let i = 0; i < sub.length; i++) {
            if (!subset(sub[i], sup[i])) return false;
        }
        return true;
    }

    for (const key of Object.keys(sub)) {
        if (sub[key] === undefined) continue;
        if (!(key in sup)) return false;
        if (!subset(sub[key], sup[key])) return false;
    }
    return true;
}

/**
 * createTasks returns a new task table.
 *
 * Parameters:
 *
 *   ttl      — task lifetime in milliseconds. Default 6 minutes.
 *              A task older than this is dropped on the next
 *              sweep, and is never matched even before a sweep.
 *
 *   onExpire — (task) → void. Optional. Called when a task is
 *              dropped by a sweep. The adapter uses this to clear
 *              any UI state (spinner, disabled button) that was
 *              tied to the task.
 *
 *   now      — () → number. Optional. Time source in milliseconds.
 *              Defaults to Date.now. Overridden in tests to make
 *              TTL deterministic.
 *
 * Methods:
 *
 *   create(tag, payload, handler)
 *       Registers a pending task. If a task with the same tag and
 *       an equivalent payload is already pending, its TTL is
 *       refreshed and the existing task is returned; the new
 *       handler is ignored. handler is called with (task, event)
 *       for every event the engine matches to this task.
 *
 *   remove(task)
 *       Removes a task. Idempotent.
 *
 *   match(tag, payload)
 *       Returns the pending, unexpired task with this tag whose
 *       payload is a subset of `payload`, or null.
 *
 *   size()
 *       Number of unexpired tasks after a sweep.
 *
 *   sweep()
 *       Forces expiry of any task past its TTL, calling onExpire
 *       for each. Normally not needed — create and size call it
 *       automatically — but exposed for an adapter that wants to
 *       run its own periodic cleanup.
 */
export function createTasks({
    ttl = DEFAULT_TTL_MS,
    onExpire,
    now = Date.now,
} = {}) {
    if (typeof ttl !== 'number' || ttl <= 0) {
        throw new TypeError('tasks: ttl must be a positive number');
    }
    if (now !== Date.now && typeof now !== 'function') {
        throw new TypeError('tasks: now must be a function');
    }

    const byKey = new Map();

    function keyOf(tag, payload) {
        return tag + '\x00' + canonicalize(payload);
    }

    // sweepExpired drops every task whose expiresAt is at or before
    // the current time. Called from create and size, and exposed
    // as sweep() for adapters that want periodic cleanup.
    //
    // The iteration deletes from byKey while walking it, which is
    // safe in JavaScript Map: deletion of the current key does not
    // disturb the iteration order or skip entries.
    function sweepExpired() {
        if (byKey.size === 0) return;
        const cutoff = now();
        for (const [key, task] of byKey) {
            if (task.expiresAt <= cutoff) {
                byKey.delete(key);
                if (onExpire) onExpire(task);
            }
        }
    }

    function create(tag, payload, handler) {
        sweepExpired();
        const key = keyOf(tag, payload);
        const existing = byKey.get(key);
        const at = now();
        if (existing !== undefined) {
            // The user re-issued the same request while the first
            // is still pending. Refresh the deadline so the wait
            // continues from the latest click, not the earliest.
            // Without this, a task about to expire would be
            // returned with seconds of life left.
            existing.expiresAt = at + ttl;
            return existing;
        }
        const task = {
            tag,
            payload,
            handler,
            createdAt: at,
            expiresAt: at + ttl,
        };
        byKey.set(key, task);
        return task;
    }

    function remove(task) {
        const key = keyOf(task.tag, task.payload);
        if (byKey.get(key) === task) {
            byKey.delete(key);
        }
    }

    function match(tag, payload) {
        const cutoff = now();
        for (const task of byKey.values()) {
            // Expired but not yet swept. Skipping here means a
            // stale task never triggers its handler, even if the
            // table has not been touched since it expired.
            if (task.expiresAt <= cutoff) continue;
            if (task.tag !== tag) continue;
            if (subset(task.payload, payload)) return task;
        }
        return null;
    }

    function size() {
        sweepExpired();
        return byKey.size;
    }

    return { create, remove, match, size, sweep: sweepExpired };
}