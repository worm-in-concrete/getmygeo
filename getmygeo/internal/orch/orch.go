// Package orch runs list updates in the background.
//
// The orchestrator sits between the panel's update handlers and the
// pipeline. Its responsibilities are:
//
//   - deduplication: two concurrent requests for the same list
//     result in one run, not two;
//
//   - concurrency limits: a semaphore caps how many runs happen at
//     the same time;
//
//   - auditing: every phase transition reported by the pipeline is
//     turned into an audit entry and pushed into the store;
//
//   - scheduling: automatic updates fire on their own timer when
//     auto-update is enabled;
//
//   - environment management: reload atomically swaps the config,
//     sandbox, and scratch allocator without interrupting in-flight
//     runs or leaking directory handles.
//
// The orchestrator does not know about the panel, the socket, the
// rpcd shim, or any transport. It receives calls from handlers and
// writes entries to the store, nothing more.
package orch

import (
	"context"
	"fmt"
	"sync"
	"time"

	"getmygeo/internal/audit"
	"getmygeo/internal/converters/pipeline"
	"getmygeo/internal/logging"
	"getmygeo/internal/protocol/wireframe"
	"getmygeo/internal/state"
	"getmygeo/internal/store"
	"getmygeo/internal/uci"
)

// defaultParallel is the number of concurrent pipeline runs when
// the caller does not specify one.
const defaultParallel = 2

// runTimeout bounds one whole pipeline run — download, convert,
// deploy. Five minutes is generous even for large lists on a slow
// link, and short enough that a hung request does not hold a
// semaphore slot forever.
const runTimeout = 5 * time.Minute

// ActiveRun identifies one in-flight list update for batch-aware hook debouncing.
type ActiveRun struct {
	List  string
	Group string
}

// ActiveSyncer receives snapshots of currently running list updates so
// debounced post-update hooks can wait until matching batch runs complete.
type ActiveSyncer interface {
	SyncActiveRuns(ctx context.Context, runs []ActiveRun) error
}

// HookTrigger notifies the broker (or in-process hook runner) that a list
// update deployed new content so matching post-hooks can run debounced.
type HookTrigger interface {
	TriggerHook(ctx context.Context, listName, groupName string, changed bool) error
}

// Orch runs list updates in the background.
//
// Orch is safe for concurrent use. Update may be called from any
// goroutine. StartScheduler, SetEnvironment, and Wait are expected
// to be called from the daemon's main goroutine or from a small
// number of dedicated goroutines.
type Orch struct {
	store *store.Store[audit.Entry]

	// meta holds persistent per-list metadata (state.json). Optional:
	// nil disables metadata persistence (useful in lightweight tests).
	muMeta sync.RWMutex
	meta   *state.Store

	// hooks receives post-update notifications for debounced hook execution.
	muHook sync.RWMutex
	hooks  HookTrigger

	// env is the current consistent snapshot of config, sandbox,
	// and scratch. It is read on every run and replaced on reload.
	//
	// muEnv guards the pointer for the duration of Load-plus-Acquire
	// in acquireEnvironment. It is never held across pipeline work.
	muEnv sync.RWMutex
	env   *Environment

	// sem caps the number of concurrent pipeline runs. Acquiring a
	// slot is cancellable via the run context: on shutdown,
	// goroutines waiting for a slot exit instead of proceeding.
	sem chan struct{}

	// inflight prevents two runs of the same list. Keyed by list
	// name; value is a zero-size struct.
	inflight sync.Map

	// active tracks the list→group pairs of in-flight updates for
	// batch-aware hook debouncing. syncMu serializes snapshots sent
	// to ActiveSyncer so broker IPC always observes monotonic state.
	muActive sync.Mutex
	active   map[string]string
	syncMu   sync.Mutex

	// wg tracks running goroutines so that Wait can block until
	// they all finish.
	wg sync.WaitGroup

	rootCtx context.Context

	// next maps a list name to the time of its next scheduled run.
	// Populated by the scheduler; updated after a successful run so
	// that manual updates push the automatic deadline forward.
	muNext sync.Mutex
	next   map[string]scheduled

	// wake is a one-slot channel used to nudge the scheduler loop
	// when the schedule changes — after a reload or after a manual
	// update changes a deadline. It is buffered so that a signal
	// sent when the loop is busy does not block; a pending signal
	// is preserved and the loop will recompute on its next
	// iteration.
	wake chan struct{}
}

// New constructs an orchestrator around an initial Environment.
//
// The environment is expected to already carry a parsed config, an
// opened sandbox, and a scratch allocator. It will be closed by
// Wait on shutdown, or earlier if SetEnvironment swaps in a
// replacement.
//
// parallel is the maximum number of concurrent pipeline runs.
// Values below one select defaultParallel.
func New(
	rootCtx context.Context,
	st *store.Store[audit.Entry],
	initial *Environment,
	parallel int,
) *Orch {
	if parallel < 1 {
		parallel = defaultParallel
	}
	return &Orch{
		store:   st,
		env:     initial,
		sem:     make(chan struct{}, parallel),
		active:  make(map[string]string),
		rootCtx: rootCtx,
		next:    make(map[string]scheduled),
		wake:    make(chan struct{}, 1),
	}
}

// SetMetaStore attaches the persistent metadata store (state.json).
func (o *Orch) SetMetaStore(ms *state.Store) {
	o.muMeta.Lock()
	o.meta = ms
	o.muMeta.Unlock()
}

// MetaStore returns the attached metadata store, or nil.
func (o *Orch) MetaStore() *state.Store {
	o.muMeta.RLock()
	defer o.muMeta.RUnlock()
	return o.meta
}

// SetHookTrigger attaches a post-update hook trigger (broker IPC or in-process).
func (o *Orch) SetHookTrigger(ht HookTrigger) {
	o.muHook.Lock()
	o.hooks = ht
	o.muHook.Unlock()
}

// HookTrigger returns the attached post-update hook trigger, or nil.
func (o *Orch) HookTrigger() HookTrigger {
	o.muHook.RLock()
	defer o.muHook.RUnlock()
	return o.hooks
}

// IsListActive reports whether name currently has an update run queued or
// executing in the orchestrator.
func (o *Orch) IsListActive(name string) bool {
	if o == nil || name == "" {
		return false
	}
	_, busy := o.inflight.Load(name)
	return busy
}

func (o *Orch) markActive(name, group string) {
	o.muActive.Lock()
	if o.active == nil {
		o.active = make(map[string]string)
	}
	o.active[name] = group
	o.muActive.Unlock()
}

func (o *Orch) unmarkActive(name string) {
	o.muActive.Lock()
	delete(o.active, name)
	o.muActive.Unlock()
}

func (o *Orch) syncActiveRuns() {
	if o.rootCtx != nil && o.rootCtx.Err() != nil {
		return
	}
	syncer, ok := o.HookTrigger().(ActiveSyncer)
	if !ok {
		return
	}
	o.syncMu.Lock()
	defer o.syncMu.Unlock()

	o.muActive.Lock()
	var snap []ActiveRun
	if len(o.active) > 0 {
		snap = make([]ActiveRun, 0, len(o.active))
		for listName, groupName := range o.active {
			snap = append(snap, ActiveRun{List: listName, Group: groupName})
		}
	}
	o.muActive.Unlock()

	ctx, cancel := context.WithTimeout(o.rootCtx, 2*time.Second)
	defer cancel()
	if err := syncer.SyncActiveRuns(ctx, snap); err != nil {
		logging.L.Debug("orch: hook active sync failed", "err", err)
	}
}

// ─────────────────────────────────────────────────────────────────────────
//  Environment access
// ─────────────────────────────────────────────────────────────────────────

// acquireEnvironment returns the current Environment with its
// reference count incremented. The caller must Release it when
// done.
//
// The environment lock is held only for the Load-plus-Acquire
// pair, which is a few atomic operations. It is never held across
// pipeline work, so a slow pipeline run cannot block a reload.
func (o *Orch) acquireEnvironment() *Environment {
	o.muEnv.Lock()
	env := o.env
	env.Acquire()
	o.muEnv.Unlock()
	return env
}

// configSnapshot returns the current configuration without taking
// a reference.
//
// Safe for callers that only read scalar fields — the scheduler
// and its helpers are the main users. Callers that touch the
// sandbox or scratch must go through acquireEnvironment instead.
func (o *Orch) configSnapshot() *uci.Config {
	o.muEnv.RLock()
	cfg := o.env.Config
	o.muEnv.RUnlock()
	return cfg
}

// SetEnvironment installs a new Environment and schedules the old
// one for destruction once every user has released it.
//
// Called by the reload path; safe to call from any goroutine. The
// new environment takes effect for every subsequent acquire. The
// old environment keeps its sandbox open until the last pipeline
// run that started under it has returned.
//
// SetEnvironment also reschedules automatic updates, because the
// schedule is derived from the configuration that just changed.
func (o *Orch) SetEnvironment(newEnv *Environment) {
	o.muEnv.Lock()
	old := o.env
	o.env = newEnv
	o.muEnv.Unlock()

	logging.L.Info("orch: environment swapped",
		"lists", len(newEnv.Config.Lists),
		"tmp_dirs", newEnv.Config.TmpDirs,
	)

	// Close the old sandbox once its users have drained. Runs in
	// its own goroutine so that the reload call returns without
	// waiting for in-flight pipeline runs.
	if old != nil {
		o.wg.Add(1)
		go func() {
			defer o.wg.Done()
			old.drainedAndClosed()
		}()
	}

	o.replan()
}

// ─────────────────────────────────────────────────────────────────────────
//  Update
// ─────────────────────────────────────────────────────────────────────────

// UpdateOptions controls per-run update behavior.
type UpdateOptions struct {
	// Force bypasses HTTP caching (If-None-Match/If-Modified-Since, 304)
	// and sanity checks, while never bypassing sandbox confinement.
	Force bool
}

// Update queues one list for update and returns immediately.
//
// The return value is a short status string suitable for a
// response body: "started" when a new run was scheduled, or
// "already_running" when the same list is already being updated.
func (o *Orch) Update(caller wireframe.Caller, name string) string {
	return o.UpdateWithOptions(caller, name, UpdateOptions{})
}

// UpdateWithOptions queues one list for update with explicit options.
func (o *Orch) UpdateWithOptions(caller wireframe.Caller, name string, opts UpdateOptions) string {
	if _, busy := o.inflight.LoadOrStore(name, struct{}{}); busy {
		logging.L.Debug("orch: update skipped, already running",
			"list", name,
			"caller", caller.String())
		return "already_running"
	}

	groupName := ""
	if cfg := o.configSnapshot(); cfg != nil {
		groupName = cfg.GroupOfList(name)
	}
	o.markActive(name, groupName)
	o.syncActiveRuns()

	o.wg.Add(1)
	go func() {
		defer o.wg.Done()
		defer func() {
			o.unmarkActive(name)
			o.syncActiveRuns()
		}()
		defer o.inflight.Delete(name)
		defer logging.Recover(o.rootCtx)
		o.run(caller, name, opts)
	}()

	logging.L.Info("orch: update queued",
		"list", name,
		"force", opts.Force,
		"caller", caller.String())
	return "started"
}

// UpdateAll queues every enabled list and returns the number of
// runs started. Lists already inflight are counted as skipped.
func (o *Orch) UpdateAll(caller wireframe.Caller) (started, skipped int) {
	return o.UpdateAllWithOptions(caller, UpdateOptions{})
}

// UpdateAllWithOptions queues every enabled list with explicit options.
func (o *Orch) UpdateAllWithOptions(caller wireframe.Caller, opts UpdateOptions) (started, skipped int) {
	cfg := o.configSnapshot()

	for i := range cfg.Lists {
		l := &cfg.Lists[i]
		if !l.Enabled || l.Name == "" {
			continue
		}
		if o.UpdateWithOptions(caller, l.Name, opts) == "started" {
			started++
		} else {
			skipped++
		}
	}

	logging.L.Info("orch: update_all queued",
		"started", started,
		"skipped", skipped,
		"force", opts.Force,
		"caller", caller.String())
	return started, skipped
}

// Wait blocks until every running pipeline goroutine has finished,
// then closes the sandbox belonging to the current environment.
//
// Called from the daemon's shutdown path, after the root context
// has been cancelled. Environments replaced earlier by reload have
// their own Close calls scheduled and are unaffected.
func (o *Orch) Wait() {
	o.wg.Wait()

	o.muEnv.Lock()
	env := o.env
	o.muEnv.Unlock()

	if env != nil {
		// No run holds a reference: wg.Wait guarantees the last
		// Release already happened. Close directly rather than
		// routing through drainedAndClosed, because the drained
		// channel is only closed by Release, and there will be no
		// further releases.
		if err := env.Sandbox.Close(); err != nil {
			logging.L.Warn("orch: sandbox close failed", "err", err)
		}
	}
}

// ─────────────────────────────────────────────────────────────────────────
//  One pipeline run
// ─────────────────────────────────────────────────────────────────────────

// run performs a single list update. It is always called from a
// goroutine spawned by UpdateWithOptions, so it owns its own timeout
// and its own slice of the inflight map.
func (o *Orch) run(caller wireframe.Caller, name string, opts UpdateOptions) {
	ctx, cancel := context.WithTimeout(o.rootCtx, runTimeout)
	defer cancel()

	// Take a reference on the environment before touching anything
	// derived from it. This keeps the sandbox alive even if a
	// reload happens while we are waiting for a semaphore slot, and
	// guarantees that the config and sandbox we use belong to the
	// same generation.
	env := o.acquireEnvironment()
	defer env.Release()

	cfg := env.Config

	list := cfg.FindList(name)
	if list == nil {
		o.emit(ctx, name, "config", audit.StateFailure,
			"list not found in configuration", caller)
		return
	}
	if !list.Enabled {
		o.emit(ctx, name, "config", audit.StateFailure,
			"list is disabled", caller)
		return
	}
	if other, target, conflict := cfg.FindTargetConflict(list, list.Name); conflict {
		o.emit(ctx, name, "config", audit.StateFailure,
			fmt.Sprintf("target path %q overlaps with list %q", target, other), caller)
		return
	}

	// Acquire a slot. Waiting for one is cancellable: on shutdown
	// we do not want goroutines to linger indefinitely.
	select {
	case o.sem <- struct{}{}:
		defer func() { <-o.sem }()
	case <-ctx.Done():
		o.emit(ctx, name, "queue", audit.StateFailure,
			"cancelled while waiting for a slot", caller)
		return
	}

	ms := o.MetaStore()
	var metaSnap *state.Entry
	if ms != nil {
		if e, ok := ms.Get(name); ok {
			cp := e
			metaSnap = &cp
		}
	}

	req := pipeline.Request{
		List:     list,
		Config:   cfg,
		Sandbox:  env.Sandbox,
		Scratch:  env.Scratch,
		Budget:   env.Budget,
		Force:    opts.Force,
		Meta:     metaSnap,
		Progress: o.progressFn(ctx, name, caller),
	}

	res, err := pipeline.Process(ctx, req)
	now := time.Now().Unix()
	if err != nil {
		if ms != nil {
			ms.Update(name, func(e *state.Entry) {
				e.LastChecked = now
				e.LastError = err.Error()
			})
			if saveErr := ms.Save(env.Sandbox); saveErr != nil {
				logging.L.WarnContext(ctx, "orch: state save failed",
					"list", name, "err", saveErr)
			}
		}
		// pipeline.Process already emitted phase transitions with
		// StateError for the phase that failed. Emitting a final
		// entry here makes the error visible even if the phase
		// callback was skipped by a bug upstream.
		o.emit(ctx, name, "pipeline", audit.StateFailure,
			err.Error(), caller)
		return
	}

	if ms != nil {
		if res.NotModified {
			ms.Update(name, func(e *state.Entry) {
				e.LastChecked = now
				e.LastError = ""
				e.NotModified = true
				if res.ETag != "" {
					e.ETag = res.ETag
				}
				if res.LastModified != "" {
					e.LastModified = res.LastModified
				}
				if len(res.SourceValidators) > 0 {
					e.SourceValidators = res.SourceValidators
				}
			})
		} else {
			ms.Update(name, func(e *state.Entry) {
				e.LastChecked = now
				e.LastUpdated = now
				e.LastError = ""
				e.NotModified = false
				e.ETag = res.ETag
				e.LastModified = res.LastModified
				e.SHA256 = res.SHA256
				e.Size = res.Size
				e.SourceFormat = res.SourceFormat
				e.SourceValidators = res.SourceValidators
				if res.RecordCount > 0 {
					e.RecordCount = res.RecordCount
					if !opts.Force || e.BaselineCount == 0 || res.RecordCount > e.BaselineCount {
						e.BaselineCount = res.RecordCount
					}
				}
			})
		}
		if saveErr := ms.Save(env.Sandbox); saveErr != nil {
			logging.L.WarnContext(ctx, "orch: state save failed",
				"list", name, "err", saveErr)
		}
	}

	// Emit a terminal pipeline event after state.json is persisted so
	// clients refreshing via list.get observe the updated metadata.
	doneMsg := "updated"
	if res.NotModified {
		doneMsg = "not modified"
	} else if res.Skipped {
		doneMsg = "skipped"
	}
	o.emit(ctx, name, "pipeline", audit.StateSuccess, doneMsg, caller)

	if !res.NotModified && !res.Skipped {
		if ht := o.HookTrigger(); ht != nil {
			groupName := cfg.GroupOfList(name)
			if err := ht.TriggerHook(ctx, name, groupName, true); err != nil {
				logging.L.WarnContext(ctx, "orch: hook trigger failed",
					"list", name, "group", groupName, "err", err)
			}
		}
	}

	// Schedule the next automatic run for this list, if auto-update
	// is enabled. The calculation belongs to the scheduler's world,
	// but doing it here keeps the deadline updated whenever a
	// manual run finishes too.
	o.setNext(name, nextRunTime(list, cfg, time.Now()), scheduleKey(list))

	logging.L.InfoContext(ctx, "orch: run complete",
		"list", name,
		"size", res.Size,
		"skipped", res.Skipped,
		"duration", res.Duration,
		"caller", caller.String())
}

// progressFn returns a pipeline.ProgressFunc bound to this run.
//
// The closure captures the run's name and caller so that every
// phase transition is attributed correctly even if several runs
// overlap.
func (o *Orch) progressFn(ctx context.Context, name string, caller wireframe.Caller) pipeline.ProgressFunc {
	return func(p pipeline.Phase) {
		o.emit(ctx, name, p.Name, auditState(p.State), p.Msg, caller)
	}
}

// emit turns one phase transition into an audit entry and appends
// it to the store.
//
// The orchestrator does not know the wire shape of an entry. It
// supplies a task tag ("list.update" — the only operation this
// orchestrator runs) and a payload map, and audit.New wraps them
// into the fixed envelope. Everything the entry carries besides
// ts, state, task, and payload lives inside the payload object.
//
// A marshal failure is logged and the entry is dropped. This is
// the right choice for a log: the alternative would be to abort
// the pipeline run because an audit record could not be built,
// which would trade a missing log line for a missing update. The
// error is loud enough at Error level that an operator sees it.
func (o *Orch) emit(
	ctx context.Context,
	name, phase string,
	state audit.State,
	msg string,
	caller wireframe.Caller,
) {
	if o.store == nil {
		return
	}
	// The payload is a plain map because audit does not know any
	// task-specific shape, and orch does not need a type for it —
	// nothing reads these fields back on the server side. They
	// travel to the client, which knows what list.update means.
	payload := map[string]any{
		"name":  name,
		"phase": phase,
	}
	if msg != "" {
		payload["msg"] = msg
	}
	if s := caller.String(); s != "" {
		payload["caller"] = s
	}

	e, err := audit.New(state, "list.update", payload)
	if err != nil {
		logging.L.ErrorContext(ctx, "orch: audit marshal failed",
			"list", name, "phase", phase, "err", err)
		return
	}
	o.store.Append(e)

	logging.L.DebugContext(ctx, "orch: audit appended",
		"list", name, "phase", phase, "state", string(state))
}

// auditState converts a pipeline state name into an audit.State.
//
// The two vocabularies differ in one place: the pipeline calls a
// failed phase "error", while the audit trail calls it "failure".
func auditState(pipelineState string) audit.State {
	switch pipelineState {
	case pipeline.StateRunning:
		return audit.StateRunning
	case pipeline.StateSuccess:
		return audit.StateSuccess
	case pipeline.StateError:
		return audit.StateFailure
	default:
		return audit.State(pipelineState)
	}
}
