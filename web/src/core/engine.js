// Engine routes each incoming event to two independent destinations:
// every DOM element that declared interest in this (task, payload)
// pair, and the pending task that matches it.
//
// The two are not the same. A DOM element is a passive viewer: it
// updates its own appearance and does not own the event. A pending
// task is a specific request the user made; when the event matches,
// the task's handler runs so that the code that dispatched the
// request can react — dismiss a spinner, show a toast, refresh.
//
// The same event may match both, neither, or one. A tile listening
// for list.update on "discord" fires even when the update was
// started by the scheduler or another client — that is correct, the
// tile is a view of daemon state, not of this user's actions. A
// pending task on "discord" exists only if this client clicked
// Update; when it fires, both the tile and the task handler see
// the event.
//
// # Dispatch contract
//
// The engine calls sink.dispatch and task.handler synchronously,
// in the order events appear in the batch. A batch from the
// poller is processed event by event, and the poller processes
// batches in the order the daemon produced them. The engine
// therefore guarantees that the adapter sees events in the same
// order a reader of the daemon's ring would see them.
//
// What the engine does NOT guarantee is the ordering of anything
// the adapter does asynchronously inside dispatch. If dispatch
// starts an animation and returns before it finishes, a later
// event's dispatch may run while the earlier animation is still
// playing. The engine cannot fix this — it does not know that
// the adapter has any async state.
//
// Adapters that need to survive overlapping async work have two
// options:
//
//   - Keep dispatch synchronous. Update text and classes, let the
//     browser handle CSS transitions. This covers every case in
//     the LuCI front-end and needs no coordination.
//
//   - Guard with a per-element generation counter: increment on
//     each dispatch, check the counter after any await, bail if
//     a newer event has arrived. This is the adapter's own
//     bookkeeping; the engine provides the ordering, the adapter
//     provides the serialization.
//
// The engine does not know what a DOM is. It receives a `sink` —
// an object with two methods, match and dispatch — and calls them
// without ever touching a document. The adapter provides the sink.

/**
 * createEngine returns an engine bound to a task table and a sink.
 *
 * Parameters:
 *
 *   tasks   — the task table from createTasks().
 *
 *   sink    — the DOM-side adapter:
 *               match(task, payload) → Element[]
 *               dispatch(element, event) → void
 *
 *   onError — (err, context) → void. Optional. Called when a
 *             dispatch or a task handler throws. The engine keeps
 *             processing the rest of the batch; a single bad
 *             element or a buggy handler does not lose the events
 *             that follow. context is { kind: 'dispatch' | 'handler',
 *             element, task, event } so a caller can log enough to
 *             diagnose.
 *
 * Returned object:
 *
 *   handleBatch(events) — process an array of decoded events.
 *       Called by the poller via its onBatch callback. Exposed
 *       separately so tests can inject events directly without a
 *       poller.
 *
 *   handleEvent(event) — process a single event.
 */
export function createEngine({ tasks, sink, onError }) {
    if (!tasks || typeof tasks.match !== 'function') {
        throw new TypeError('engine: tasks is required');
    }
    if (
        !sink ||
        typeof sink.match !== 'function' ||
        typeof sink.dispatch !== 'function'
    ) {
        throw new TypeError('engine: sink with match and dispatch is required');
    }

    function safeDispatch(el, event) {
        try {
            sink.dispatch(el, event);
        } catch (err) {
            if (onError) {
                onError(err, {
                    kind: 'dispatch',
                    element: el,
                    event,
                });
            }
        }
    }

    function safeHandle(task, event) {
        try {
            task.handler(task, event);
        } catch (err) {
            if (onError) {
                onError(err, {
                    kind: 'handler',
                    task,
                    event,
                });
            }
        }
    }

    function handleEvent(event) {
        // DOM first. Even if no pending task matches, every DOM
        // element that cares about this (task, payload) should
        // update. Tiles are mirrors of daemon state; they do not
        // depend on this client having initiated the operation.
        const elements = sink.match(event.task, event.payload);
        for (let i = 0; i < elements.length; i++) {
            safeDispatch(elements[i], event);
        }

        // Pending task second. Only one task can match a given
        // (task, payload) pair — the table deduplicates at create
        // time — so a single lookup is enough.
        const task = tasks.match(event.task, event.payload);
        if (task !== null) {
            safeHandle(task, event);
        }
    }

    function handleBatch(events) {
        if (!Array.isArray(events)) return;
        for (let i = 0; i < events.length; i++) {
            handleEvent(events[i]);
        }
    }

    return { handleEvent, handleBatch };
}