package daemon

import (
	"context"
	"runtime"
	"time"

	"getmygeo/internal/getmygeo/app"
	"getmygeo/internal/logging"
	"getmygeo/internal/protocol/wireframe"
)

// Handlers holds the single dependency the daemon namespace needs:
// App, through which it reaches the store, the configuration, the
// build info, and the reload and shutdown hooks.
type Handlers struct {
	app *app.App
}

// ─────────────────────────────────────────────────────────────────────────
//  daemon.reload
// ─────────────────────────────────────────────────────────────────────────

// reload re-reads the configuration and swaps in a fresh
// environment: new sandbox, new scratch allocator, rescheduled
// automatic updates.
//
// The actual work is delegated to App.ReloadFn, which main
// supplies. This handler does not know how the reload is
// implemented — it only knows that a nil hook means the daemon
// was not wired for reloading, which is a configuration error
// reported back to the caller.
func (h *Handlers) reload(
	ctx context.Context,
	caller wireframe.Caller,
	_ ReloadPayload,
) wireframe.Response {
	if h.app.ReloadFn == nil {
		return wireframe.NewErrorf("reload not configured")
	}
	if err := h.app.ReloadFn(); err != nil {
		logging.L.ErrorContext(ctx, "daemon: reload failed",
			"err", err,
		)
		return wireframe.NewError(err)
	}

	lists := 0
	if h.app.Config != nil {
		lists = len(h.app.Config.Lists())
	}

	logging.L.InfoContext(ctx, "daemon: reloaded",
		"lists", lists,
	)

	return wireframe.NewData(ReloadResponse{Lists: lists})
}

// ─────────────────────────────────────────────────────────────────────────
//  daemon.shutdown
// ─────────────────────────────────────────────────────────────────────────

// shutdown schedules a graceful stop and returns immediately.
//
// The stop itself is deferred by a short delay so that this
// response has time to reach the client before the context is
// cancelled. If the delay were zero, Serve could exit and close
// the transport before the client reads the acknowledgement — the
// caller would see a broken connection instead of "shutting down".
//
// The goroutine is launched through wireframe.SafeGo so that a
// panic in the shutdown path is logged and contained rather than
// crashing the process mid-stop.
func (h *Handlers) shutdown(
	ctx context.Context,
	caller wireframe.Caller,
	_ ShutdownPayload,
) wireframe.Response {
	if h.app.ShutdownFn == nil {
		return wireframe.NewErrorf("shutdown not configured")
	}

	logging.L.InfoContext(ctx, "daemon: shutdown requested")

	wireframe.SafeGo(ctx, func() {
		time.Sleep(150 * time.Millisecond)
		h.app.ShutdownFn()
	})

	return wireframe.NewData(ShutdownResponse{Status: "shutting down"})
}

// ─────────────────────────────────────────────────────────────────────────
//  daemon.stats
// ─────────────────────────────────────────────────────────────────────────

// stats reports runtime counters.
//
// Intended for diagnosis, not for polling: the numbers change
// slowly and there is no reason to call this on a timer. The
// module list is included so that a single call answers both
// "what is the daemon doing" and "what is the daemon made of".
func (h *Handlers) stats(
	ctx context.Context,
	caller wireframe.Caller,
	_ StatsPayload,
) wireframe.Response {
	resp := StatsResponse{
		Uptime:     int64(time.Since(h.app.StartedAt).Seconds()),
		Goroutines: runtime.NumGoroutine(),
		Modules:    h.app.Modules(),
	}

	if h.app.Store != nil {
		resp.RingSize = h.app.Store.Size()
		resp.RingLen = h.app.Store.Len()
		resp.Sessions = h.app.Store.SessionCount()
	}

	return wireframe.NewData(resp)
}

// ─────────────────────────────────────────────────────────────────────────
//  daemon.check
// ─────────────────────────────────────────────────────────────────────────

// check summarises the daemon's environment.
//
// The RPC form of the "getmygeo check" command: it reports what
// the daemon knows about itself and flags obvious problems. It
// does not probe the filesystem beyond what Files already
// exposes — a full "is this directory writable" test would need
// sandbox access, which handlers do not have. For deep
// diagnostics, the CLI check command remains the right tool.
func (h *Handlers) check(
	ctx context.Context,
	caller wireframe.Caller,
	_ CheckPayload,
) wireframe.Response {
	resp := CheckResponse{
		Timezone: time.Local.String(),
		Modules:  h.app.Modules(),
		Build:    h.app.Build.Version,
	}

	if h.app.Config != nil {
		resp.ConfigPath = h.app.Config.Path()
		resp.Lists = len(h.app.Config.Lists())
	}

	if len(resp.Modules) == 0 {
		resp.Warnings = append(resp.Warnings, "no modules installed")
	}
	if resp.Lists == 0 {
		resp.Warnings = append(resp.Warnings, "no lists configured")
	}
	if h.app.Orch == nil {
		resp.Warnings = append(resp.Warnings, "orchestrator not wired")
	}

	logging.L.DebugContext(ctx, "daemon: check",
		"lists", resp.Lists,
		"modules", len(resp.Modules),
		"warnings", len(resp.Warnings),
	)

	return wireframe.NewData(resp)
}

// ─────────────────────────────────────────────────────────────────────────
//  daemon.log
// ─────────────────────────────────────────────────────────────────────────

// log emits diagnostic records through the daemon's logging chain.
//
// The purpose is verification: an operator who has just deployed
// the daemon can invoke this tag and then check logread (or the
// terminal, or the journal) to confirm that levels, formatting,
// and the sink are behaving as expected.
//
// The panic branch is wrapped in logging.Recover, so it produces
// a genuine recovered-panic record with a stack trace without
// terminating the daemon. This is the same code path that a real
// panic in a handler would take.
func (h *Handlers) log(
	ctx context.Context,
	caller wireframe.Caller,
	p LogPayload,
) wireframe.Response {
	level := p.Level
	if level == "" {
		level = "info"
	}

	emitted := make([]string, 0, 5)

	emit := func(name string) {
		msg := p.Msg
		if msg == "" {
			msg = "daemon: logcheck " + name
		}
		switch name {
		case "debug":
			logging.L.DebugContext(ctx, msg, "caller", caller.String())
		case "info":
			logging.L.InfoContext(ctx, msg, "caller", caller.String())
		case "warn":
			logging.L.WarnContext(ctx, msg, "caller", caller.String())
		case "error":
			logging.L.ErrorContext(ctx, msg, "caller", caller.String())
		case "panic":
			emitPanic(ctx, msg)
		}
		emitted = append(emitted, name)
	}

	if level == "all" {
		for _, l := range []string{"debug", "info", "warn", "error", "panic"} {
			emit(l)
		}
	} else {
		switch level {
		case "debug", "info", "warn", "error", "panic":
			emit(level)
		default:
			return wireframe.NewErrorf("unknown log level %q", level)
		}
	}

	return wireframe.NewData(LogResponse{Emitted: emitted})
}

// emitPanic triggers a recovered panic so that the log chain sees
// a real "panic recovered" record. The panic is raised and
// recovered in a nested function so that it does not propagate
// into the caller's stack.
func emitPanic(ctx context.Context, msg string) {
	func() {
		defer logging.Recover(ctx)
		panic(msg)
	}()
}

// ─────────────────────────────────────────────────────────────────────────
//  daemon.hook_trigger
// ─────────────────────────────────────────────────────────────────────────

func (h *Handlers) hookTrigger(
	ctx context.Context,
	caller wireframe.Caller,
	p HookTriggerPayload,
) wireframe.Response {
	if h.app.Orch == nil {
		return wireframe.NewErrorf("orchestrator not configured")
	}
	ht := h.app.Orch.HookTrigger()
	if ht == nil {
		return wireframe.NewErrorf("hook trigger not configured")
	}
	if err := ht.TriggerHook(ctx, p.List, p.Group, p.Changed); err != nil {
		logging.L.WarnContext(ctx, "daemon: hook trigger failed",
			"list", p.List, "group", p.Group, "caller", caller.String(), "err", err)
		return wireframe.NewError(err)
	}
	return wireframe.NewData(HookTriggerResponse{Triggered: p.Changed})
}
