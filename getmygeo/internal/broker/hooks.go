package broker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"getmygeo/internal/logging"
	"getmygeo/internal/uci"
)

// ErrScriptNotImplemented marks the reserved "script" hook extension point.
var ErrScriptNotImplemented = errors.New("hook type \"script\" is not implemented yet")

// CommandSpec describes one command invocation executed by a hook handler.
type CommandSpec struct {
	Path string
	Args []string
	Env  []string
}

// ExecFunc executes a prepared hook command. Tests substitute a recorder.
type ExecFunc func(ctx context.Context, spec CommandSpec) error

// HookEvent carries merged trigger context after debouncing.
type HookEvent struct {
	Hook   uci.Hook
	Lists  []string
	Groups []string
}

// HookHandler implements execution for one hook type (service, dae, shell, script).
type HookHandler func(ctx context.Context, ev HookEvent, execFn ExecFunc) error

// HookRunnerOptions configures a HookRunner.
type HookRunnerOptions struct {
	Exec            ExecFunc
	DefaultDebounce time.Duration
	MaxWait         time.Duration
	HookTimeout     time.Duration
	FileExists      func(path string) bool
	LookPath        func(name string) (string, error)
	Now             func() time.Time
}

type pendingHook struct {
	hook            uci.Hook
	timer           *time.Timer
	gen             uint64
	firstAt         time.Time
	waitingForBatch bool
	lists           map[string]struct{}
	groups          map[string]struct{}
}

// HookRunner stores trusted hook definitions from UCI, coalesces rapid
// updates with per-hook batch-aware debouncing, and serializes hook execution.
type HookRunner struct {
	execFn          ExecFunc
	defaultDebounce time.Duration
	maxWait         time.Duration
	hookTimeout     time.Duration
	fileExists      func(path string) bool
	lookPath        func(name string) (string, error)
	nowFn           func() time.Time
	handlers        map[string]HookHandler

	mu       sync.Mutex
	hooks    []uci.Hook
	pending  map[string]*pendingHook
	active   []ActiveRun
	closed   bool
	wg       sync.WaitGroup
	hookLock map[string]*sync.Mutex
}

// NewHookRunner creates a HookRunner with built-in handlers for
// "service", "dae", "shell", and the reserved "script" extension point.
func NewHookRunner(opts HookRunnerOptions) *HookRunner {
	execFn := opts.Exec
	if execFn == nil {
		execFn = defaultExec
	}
	defDeb := opts.DefaultDebounce
	if defDeb <= 0 {
		defDeb = time.Duration(uci.DefaultHookDebounceSec) * time.Second
	}
	timeout := opts.HookTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	exists := opts.FileExists
	if exists == nil {
		exists = func(p string) bool {
			info, err := os.Stat(p)
			return err == nil && !info.IsDir()
		}
	}
	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	r := &HookRunner{
		execFn:          execFn,
		defaultDebounce: defDeb,
		maxWait:         opts.MaxWait,
		hookTimeout:     timeout,
		fileExists:      exists,
		lookPath:        lookPath,
		nowFn:           nowFn,
		handlers:        make(map[string]HookHandler),
		pending:         make(map[string]*pendingHook),
		hookLock:        make(map[string]*sync.Mutex),
	}
	r.Register("service", r.runService)
	r.Register("dae", r.runDae)
	r.Register("shell", r.runShell)
	r.Register("script", runScriptStub)
	return r
}

// Register installs or replaces the handler for a hook type.
func (r *HookRunner) Register(hookType string, h HookHandler) {
	r.mu.Lock()
	r.handlers[hookType] = h
	r.mu.Unlock()
}

// SetHooks replaces the trusted hook configuration atomically.
// Invalid hook definitions are skipped and logged as warnings.
func (r *HookRunner) SetHooks(hooks []uci.Hook) int {
	valid := make([]uci.Hook, 0, len(hooks))
	for i := range hooks {
		h := hooks[i]
		if h.Action == "" {
			h.Action = "reload"
		}
		if err := uci.ValidateHook(&h); err != nil {
			logging.L.Warn("broker: invalid hook ignored",
				"hook", h.Name, "type", h.Type, "err", err)
			continue
		}
		if h.Lists != nil {
			cp := make([]string, len(h.Lists))
			copy(cp, h.Lists)
			h.Lists = cp
		}
		if h.Groups != nil {
			cp := make([]string, len(h.Groups))
			copy(cp, h.Groups)
			h.Groups = cp
		}
		valid = append(valid, h)
	}

	r.mu.Lock()
	r.hooks = valid
	r.mu.Unlock()
	return len(valid)
}

// HookCount returns the number of loaded valid hooks.
func (r *HookRunner) HookCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.hooks)
}

// Trigger matches hooks bound to listName/groupName and schedules them with
// per-hook debouncing. It returns how many hooks were scheduled.
func (r *HookRunner) Trigger(listName, groupName string, changed bool) (int, error) {
	if !changed {
		return 0, nil
	}
	if err := validateNameField("list", listName); err != nil {
		return 0, err
	}
	if err := validateNameField("group", groupName); err != nil {
		return 0, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0, nil
	}

	scheduled := 0
	for i := range r.hooks {
		h := r.hooks[i]
		if !h.Enabled {
			continue
		}
		if !hookMatches(&h, listName, groupName) {
			continue
		}
		r.scheduleLocked(h, listName, groupName)
		scheduled++
	}
	return scheduled, nil
}

// TriggerHook adapts HookRunner to orch.HookTrigger for in-process mode.
func (r *HookRunner) TriggerHook(_ context.Context, listName, groupName string, changed bool) error {
	_, err := r.Trigger(listName, groupName, changed)
	return err
}

// SyncActive updates the snapshot of in-flight list updates so pending hooks
// wait for matching batch runs to finish (bounded by maxWait) before starting
// their quiet-window debounce timer.
func (r *HookRunner) SyncActive(active []ActiveRun) error {
	if len(active) > MaxActiveRuns {
		return fmt.Errorf("broker: active run list exceeds maximum (%d)", MaxActiveRuns)
	}
	cp := make([]ActiveRun, len(active))
	for i, run := range active {
		if err := validateNameField("list", run.List); err != nil {
			return err
		}
		if err := validateNameField("group", run.Group); err != nil {
			return err
		}
		cp[i] = run
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.active = cp
	now := r.nowFn()
	for name, p := range r.pending {
		waiting := r.hasActiveMatchLocked(&p.hook)
		delay := r.delayForLocked(p.hook)
		maxWait := r.maxWaitForLocked(delay)
		remaining := maxWait - now.Sub(p.firstAt)
		if remaining < 0 {
			remaining = 0
		}
		if p.waitingForBatch && !waiting {
			p.waitingForBatch = false
			wait := delay
			if remaining < wait {
				wait = remaining
			}
			r.resetTimerLocked(name, p, wait)
		} else if !p.waitingForBatch && waiting && remaining > 0 {
			p.waitingForBatch = true
			r.resetTimerLocked(name, p, remaining)
		}
	}
	return nil
}

// Flush immediately dispatches any pending debounced hooks and waits for all
// active hook executions to complete (or ctx to expire).
func (r *HookRunner) Flush(ctx context.Context) error {
	var due []HookEvent

	r.mu.Lock()
	for name, p := range r.pending {
		p.timer.Stop()
		due = append(due, buildHookEvent(p))
		delete(r.pending, name)
	}
	r.mu.Unlock()

	for _, ev := range due {
		r.wg.Add(1)
		go func(ev HookEvent) {
			defer r.wg.Done()
			r.execute(ctx, ev)
		}(ev)
	}

	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close stops accepting new triggers, flushes pending debounced hooks, and
// waits for all hook executions to finish (or ctx to expire).
func (r *HookRunner) Close(ctx context.Context) error {
	var due []HookEvent

	r.mu.Lock()
	r.closed = true
	for name, p := range r.pending {
		p.timer.Stop()
		due = append(due, buildHookEvent(p))
		delete(r.pending, name)
	}
	r.mu.Unlock()

	for _, ev := range due {
		r.wg.Add(1)
		go func(ev HookEvent) {
			defer r.wg.Done()
			r.execute(ctx, ev)
		}(ev)
	}

	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *HookRunner) delayForLocked(h uci.Hook) time.Duration {
	if h.Debounce > 0 {
		return time.Duration(h.Debounce) * time.Second
	}
	return r.defaultDebounce
}

func (r *HookRunner) maxWaitForLocked(delay time.Duration) time.Duration {
	if r.maxWait > 0 {
		return r.maxWait
	}
	const (
		minMaxWait = 30 * time.Second
		maxMaxWait = 5 * time.Minute
	)
	mw := delay * 6
	if mw < minMaxWait {
		mw = minMaxWait
	}
	if mw > maxMaxWait {
		mw = maxMaxWait
	}
	return mw
}

func (r *HookRunner) hasActiveMatchLocked(h *uci.Hook) bool {
	for i := range r.active {
		if hookMatches(h, r.active[i].List, r.active[i].Group) {
			return true
		}
	}
	return false
}

func (r *HookRunner) resetTimerLocked(name string, p *pendingHook, wait time.Duration) {
	if p.timer != nil {
		p.timer.Stop()
	}
	p.gen++
	gen := p.gen
	p.timer = time.AfterFunc(wait, func() {
		r.fire(name, gen)
	})
}

func (r *HookRunner) scheduleLocked(h uci.Hook, listName, groupName string) {
	now := r.nowFn()
	delay := r.delayForLocked(h)
	maxWait := r.maxWaitForLocked(delay)
	waiting := r.hasActiveMatchLocked(&h)

	p, exists := r.pending[h.Name]
	if !exists {
		p = &pendingHook{
			hook:    h,
			firstAt: now,
			lists:   make(map[string]struct{}),
			groups:  make(map[string]struct{}),
		}
		r.pending[h.Name] = p
	} else {
		p.hook = h
	}
	if listName != "" {
		p.lists[listName] = struct{}{}
	}
	if groupName != "" {
		p.groups[groupName] = struct{}{}
	}

	remaining := maxWait - now.Sub(p.firstAt)
	if remaining < 0 {
		remaining = 0
	}
	wait := delay
	if waiting && remaining > 0 {
		p.waitingForBatch = true
		wait = remaining
	} else {
		p.waitingForBatch = false
		if remaining < wait {
			wait = remaining
		}
	}
	r.resetTimerLocked(h.Name, p, wait)
}

func (r *HookRunner) fire(name string, gen uint64) {
	r.mu.Lock()
	p, ok := r.pending[name]
	if !ok || p.gen != gen {
		r.mu.Unlock()
		return
	}
	delete(r.pending, name)
	ev := buildHookEvent(p)
	r.wg.Add(1)
	r.mu.Unlock()

	defer r.wg.Done()
	ctx, cancel := context.WithTimeout(context.Background(), r.hookTimeout)
	defer cancel()
	r.execute(ctx, ev)
}

func (r *HookRunner) execute(ctx context.Context, ev HookEvent) {
	r.mu.Lock()
	handler := r.handlers[ev.Hook.Type]
	hl := r.hookLock[ev.Hook.Name]
	if hl == nil {
		hl = &sync.Mutex{}
		r.hookLock[ev.Hook.Name] = hl
	}
	r.mu.Unlock()

	if handler == nil {
		logging.L.Warn("broker: no handler for hook type",
			"hook", ev.Hook.Name, "type", ev.Hook.Type)
		return
	}

	hl.Lock()
	defer hl.Unlock()

	logging.L.Info("broker: running hook",
		"hook", ev.Hook.Name,
		"type", ev.Hook.Type,
		"lists", strings.Join(ev.Lists, ","),
		"groups", strings.Join(ev.Groups, ","),
	)

	if err := handler(ctx, ev, r.execFn); err != nil {
		logging.L.Error("broker: hook failed",
			"hook", ev.Hook.Name,
			"type", ev.Hook.Type,
			"err", err,
		)
		return
	}
	logging.L.Info("broker: hook completed",
		"hook", ev.Hook.Name,
		"type", ev.Hook.Type,
	)
}

func (r *HookRunner) runService(ctx context.Context, ev HookEvent, execFn ExecFunc) error {
	if !uci.ValidServiceName(ev.Hook.Target) {
		return fmt.Errorf("invalid service name %q", ev.Hook.Target)
	}
	action := ev.Hook.Action
	if action == "" {
		action = "reload"
	}
	switch action {
	case "reload", "restart", "start", "stop", "reopen":
	default:
		return fmt.Errorf("invalid service action %q", action)
	}

	script := filepath.Join("/etc/init.d", ev.Hook.Target)
	if !r.fileExists(script) {
		return fmt.Errorf("service script %s not found", script)
	}
	return execFn(ctx, CommandSpec{
		Path: script,
		Args: []string{action},
		Env:  hookEnv(ev, action),
	})
}

func (r *HookRunner) runDae(ctx context.Context, ev HookEvent, execFn ExecFunc) error {
	action := ev.Hook.Action
	if action == "" {
		action = "reload"
	}
	if action != "reload" && action != "restart" {
		return fmt.Errorf("invalid dae action %q", action)
	}
	if initScript := "/etc/init.d/dae"; r.fileExists(initScript) {
		return execFn(ctx, CommandSpec{
			Path: initScript,
			Args: []string{action},
			Env:  hookEnv(ev, action),
		})
	}
	bin, err := r.lookPath("dae")
	if err != nil {
		return fmt.Errorf("dae executable not found: %w", err)
	}
	return execFn(ctx, CommandSpec{
		Path: bin,
		Args: []string{action},
		Env:  hookEnv(ev, action),
	})
}

func (r *HookRunner) runShell(ctx context.Context, ev HookEvent, execFn ExecFunc) error {
	if strings.TrimSpace(ev.Hook.Command) == "" {
		return errors.New("shell command is empty")
	}
	return execFn(ctx, CommandSpec{
		Path: "/bin/sh",
		Args: []string{"-c", ev.Hook.Command},
		Env:  hookEnv(ev, ev.Hook.Action),
	})
}

func runScriptStub(_ context.Context, _ HookEvent, _ ExecFunc) error {
	return ErrScriptNotImplemented
}

func defaultExec(ctx context.Context, spec CommandSpec) error {
	cmd := exec.CommandContext(ctx, spec.Path, spec.Args...)
	cmd.Env = append(os.Environ(), spec.Env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("%s %v: %w (%s)", spec.Path, spec.Args, err, msg)
		}
		return fmt.Errorf("%s %v: %w", spec.Path, spec.Args, err)
	}
	return nil
}

func hookEnv(ev HookEvent, action string) []string {
	firstList := ""
	if len(ev.Lists) > 0 {
		firstList = ev.Lists[0]
	}
	firstGroup := ""
	if len(ev.Groups) > 0 {
		firstGroup = ev.Groups[0]
	}
	return []string{
		"GETMYGEO_HOOK=" + ev.Hook.Name,
		"GETMYGEO_HOOK_TYPE=" + ev.Hook.Type,
		"GETMYGEO_HOOK_ACTION=" + action,
		"GETMYGEO_LIST=" + firstList,
		"GETMYGEO_LISTS=" + strings.Join(ev.Lists, ","),
		"GETMYGEO_GROUP=" + firstGroup,
		"GETMYGEO_GROUPS=" + strings.Join(ev.Groups, ","),
	}
}

func buildHookEvent(p *pendingHook) HookEvent {
	lists := make([]string, 0, len(p.lists))
	for k := range p.lists {
		lists = append(lists, k)
	}
	sort.Strings(lists)

	groups := make([]string, 0, len(p.groups))
	for k := range p.groups {
		groups = append(groups, k)
	}
	sort.Strings(groups)

	return HookEvent{
		Hook:   p.hook,
		Lists:  lists,
		Groups: groups,
	}
}

func hookMatches(h *uci.Hook, listName, groupName string) bool {
	for _, e := range h.Lists {
		if e == "*" || e == listName {
			return true
		}
	}
	if groupName != "" {
		for _, e := range h.Groups {
			if e == "*" || e == groupName {
				return true
			}
		}
	}
	return false
}
