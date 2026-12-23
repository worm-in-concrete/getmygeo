// Package core is the client-side application logic for getmygeo:
// the poll loop, the pending task table, the event router, and the
// envelope codec.
//
// The package is deliberately free of DOM references and of any
// dependency on a specific transport. It runs in a browser, in
// Node for tests, and — if a future need arises — in a web worker
// or a non-LuCI host. The host supplies a `wait` function (the
// transport) and a `sink` (the DOM adapter); everything else comes
// from here.
//
// The package's shape mirrors the daemon's: a static registry of
// what can be dispatched is on the server (Panel), a dynamic table
// of what has been dispatched is on the client (tasks), and events
// flow back through the same envelope format on both sides
// (audit.Entry in Go, envelope.js here).

export { ENVELOPE, decode, encode } from './envelope.js';
export { createPoller } from './poller.js';
export { createTasks } from './tasks.js';
export { createEngine } from './engine.js';
export * as log from './log.js';