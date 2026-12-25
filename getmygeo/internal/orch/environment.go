package orch

import (
	"sync"
	"sync/atomic"

	"getmygeo/internal/canonical"
	"getmygeo/internal/converters/pipeline"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/uci"
)

// Environment is a consistent snapshot of everything the pipeline
// needs to run: the parsed configuration, the sandbox roots, and
// the scratch directory allocator.
//
// These three must travel together. If reload replaces the config
// but keeps the old sandbox, a list whose target path moved outside
// the previously allowed roots would fail with a sandbox rejection
// — the config would look valid but the sandbox would disagree.
// Swapping all three atomically removes that class of bug.
//
// # Lifetime
//
// A goroutine that wants to use an Environment calls Acquire before
// it touches anything, and Release when it is done. A reload swaps
// in a new Environment and schedules the old one for destruction;
// the destruction waits until the reference count reaches zero, so
// in-flight pipeline runs never see a closed sandbox.
//
// An Environment must not be used without Acquire. Holding a bare
// pointer across an operation is unsafe: reload does not know about
// your reference and may close the sandbox underneath you.
type Environment struct {
	Config  *uci.Config
	Sandbox *sandbox.Sandbox
	Scratch pipeline.Scratch
	Budget  *canonical.MemoryBudget

	refs    atomic.Int64
	drained chan struct{}
	once    sync.Once
}

// NewEnvironment builds an Environment from its three components.
// The caller is responsible for keeping the configuration, sandbox,
// and scratch consistent with one another — the usual source is a
// fresh uci.Load plus a fresh sandbox.New.
func NewEnvironment(cfg *uci.Config, sb *sandbox.Sandbox, sc pipeline.Scratch) *Environment {
	var budgetBytes int64
	if cfg != nil && cfg.ChunkMemMB > 0 {
		budgetBytes = int64(cfg.ChunkMemMB) << 20
	}
	return &Environment{
		Config:  cfg,
		Sandbox: sb,
		Scratch: sc,
		Budget:  canonical.NewMemoryBudget(budgetBytes),
		drained: make(chan struct{}),
	}
}

// Acquire registers a user. Must be paired with Release. Acquire
// never blocks.
func (e *Environment) Acquire() {
	e.refs.Add(1)
}

// Release unregisters a user. When the last user releases, the
// environment is considered drained and the drained channel is
// closed exactly once.
func (e *Environment) Release() {
	if e.refs.Add(-1) == 0 {
		e.once.Do(func() { close(e.drained) })
	}
}

// drainedAndClosed blocks until every user of this Environment has
// released it, then closes the sandbox and returns.
//
// Called by the orchestrator after SetEnvironment has swapped in a
// replacement, in a background goroutine so that reload itself
// returns without waiting for in-flight pipeline runs.
//
// # The zero-reference fast path
//
// A freshly built Environment that is replaced before any run has
// acquired it will have a reference count of zero and a drained
// channel that nobody will ever close. Waiting on that channel
// would leak this goroutine forever, once per reload. The check
// below closes the sandbox immediately in that case.
//
// The check is not racy with the wait. The only path to Acquire
// is through Orch.acquireEnvironment, which reads o.env under
// o.muEnv. SetEnvironment takes the same lock while swapping in
// the replacement. By the time this function runs, no future
// Acquire can target this Environment: either the count is already
// zero and will stay there, or it is positive and the matching
// Release calls will close drained.
//
// Close is idempotent. On daemon shutdown, Wait may also reach
// this sandbox; the second call is a no-op.
func (e *Environment) drainedAndClosed() {
	if e.refs.Load() > 0 {
		<-e.drained
	}
	_ = e.Sandbox.Close()
}

// internal/orch/environment.go

// WithEnvironment runs fn with a reference held on the current
// environment. The reference is released when fn returns.
//
// fn must not retain the environment or anything obtained from
// it — the sandbox will be closed once the last reference is
// released, and reload may close it while fn is still running if
// fn does not release in time.
//
// Intended for short, bounded operations. Anything that could run
// for more than a few milliseconds should go through a pipeline
// run instead, which holds its own environment reference for the
// whole run.
func (o *Orch) WithEnvironment(fn func(env *Environment) error) error {
	env := o.acquireEnvironment()
	defer env.Release()
	return fn(env)
}
