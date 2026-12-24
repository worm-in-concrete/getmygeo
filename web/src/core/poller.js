// Poller drives the long-poll loop against the daemon's event ring.
//
// The daemon exposes event.wait, which blocks until at least one
// new entry is available for the caller's session or until a
// timeout elapses. The poller calls it in a loop: wait, hand the
// batch to onBatch, wait again. This is the long-poll pattern; the
// daemon does the blocking, the client does not sleep.
//
// The poller does not know what a transport is. It receives a
// `wait` function as a dependency and calls it with two arguments:
// a session identifier and a timeout in seconds. The transport
// underneath — a Unix socket, ubus, fetch — is the caller's
// business. This keeps the poller testable in Node without any
// socket or HTTP machinery.

import { decode } from './envelope.js';

const DEFAULT_MIN_BACKOFF = 1000;
const DEFAULT_MAX_BACKOFF = 16000;
const DEFAULT_TIMEOUT_SECONDS = 10;

/**
 * createPoller returns a poller that runs the long-poll loop.
 *
 * Parameters:
 *
 *   wait       — async (sessionID, timeoutSeconds) → { entries, newSession }
 *                Required. Called on every iteration. Must reject on
 *                transport failure; must resolve with the batch on
 *                success, including the case of an empty batch.
 *
 *   onBatch    — (events) → void
 *                Called with an array of decoded events whenever a
 *                non-empty batch arrives. Not called for empty
 *                batches: the long-poll pattern produces them
 *                routinely on timeout, and the caller does not
 *                need to know about each one.
 *
 *   onError    — (err) → void
 *                Called on every transport failure. Optional.
 *
 *   timeout    — number of seconds to pass to wait. Default 10.
 *   minBackoff — initial delay after a failure, in milliseconds.
 *   maxBackoff — ceiling for the exponential backoff.
 *
 * The returned object has three methods:
 *
 *   start()           begin the loop; idempotent while running.
 *   stop()            cancel the loop; idempotent.
 *   setSession(id)    install the session identifier passed to
 *                     wait. Set before start; changing while
 *                     running takes effect on the next iteration.
 */
export function createPoller({
    wait,
    onBatch,
    onError,
    onNewSession,
    timeout = DEFAULT_TIMEOUT_SECONDS,
    minBackoff = DEFAULT_MIN_BACKOFF,
    maxBackoff = DEFAULT_MAX_BACKOFF,
}) {
    if (typeof wait !== 'function') {
        throw new TypeError('poller: wait must be a function');
    }
    if (typeof onBatch !== 'function') {
        throw new TypeError('poller: onBatch must be a function');
    }

    let active = false;
    let backoff = minBackoff;
    let timer = null;
    let sessionID = 0;

    // Generation counter.
    //
    // stop() followed by start() must not leave the old loop
    // running in parallel with the new one. An in-flight wait()
    // cannot be cancelled — the transports in this project do not
    // all support it cleanly — so the old loop will eventually
    // resolve, but it must then notice that it belongs to a
    // previous generation and exit without scheduling anything.
    //
    // Every start() and every stop() bumps the counter. A loop
    // captures its generation on entry and checks it at each
    // suspension point.
    let generation = 0;

    async function loop(gen) {
        if (!active || gen !== generation) return;

        let result;
        try {
            result = await wait(sessionID, timeout);
        } catch (err) {
            if (!active || gen !== generation) return;
            if (onError) onError(err);
            backoff = Math.min(backoff * 2, maxBackoff);
            timer = setTimeout(() => loop(gen), backoff);
            return;
        }

        if (!active || gen !== generation) return;

        // Successful call: reset the backoff. A transport that
        // recovered should not keep paying for the failure that
        // preceded it.
        backoff = minBackoff;

        if (result && result.newSession && typeof onNewSession === 'function') {
            try {
                onNewSession();
            } catch (err) {
                if (onError) onError(err);
            }
        }

        const entries = result && Array.isArray(result.entries) ? result.entries : [];
        if (entries.length > 0) {
            // Decode one by one. A single malformed entry should
            // not discard the whole batch; it is reported and
            // skipped, the rest goes through. This matters when
            // the daemon is mid-deploy and a client with a stale
            // build is reading the ring.
            const events = [];
            for (let i = 0; i < entries.length; i++) {
                try {
                    events.push(decode(entries[i]));
                } catch (err) {
                    if (onError) onError(err);
                }
            }
            if (events.length > 0) onBatch(events);
        }

        loop(gen);
    }

    function start() {
        if (active) return;
        active = true;
        generation++;
        backoff = minBackoff;
        loop(generation);
    }

    function stop() {
        active = false;
        generation++;
        if (timer !== null) {
            clearTimeout(timer);
            timer = null;
        }
    }

    function setSession(id) {
        sessionID = id;
    }

    return { start, stop, setSession };
}