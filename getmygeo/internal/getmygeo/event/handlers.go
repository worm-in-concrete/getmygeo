package event

import (
	"context"
	"time"

	"getmygeo/internal/getmygeo/app"
	"getmygeo/internal/logging"
	"getmygeo/internal/protocol/wireframe"
)

// Handlers holds the single dependency the event namespace needs:
// App, through which it reaches the store and the poll-timeout
// configuration.
type Handlers struct {
	app *app.App
}

// snapshot returns the entire audit ring without blocking.
//
// Anonymous by design: Poll(0) returns everything and records no
// session position. This lets a client resynchronise after losing
// its session, or start fresh after a page reload, without having
// to coordinate with whatever session it used to hold.
func (h *Handlers) snapshot(
	ctx context.Context,
	caller wireframe.Caller,
	_ SnapshotPayload,
) wireframe.Response {
	res := h.app.Store.Poll(0)

	logging.L.DebugContext(ctx, "event: snapshot",
		"entries", len(res.Entries),
	)

	return wireframe.NewData(SnapshotResponse{Entries: res.Entries})
}

// wait blocks until new entries appear, the timeout fires, or the
// request context is cancelled.
//
// The timeout is clamped from both ends:
//
//   - a non-positive value selects the configured default;
//   - a value above the configured maximum is reduced to it.
//
// The maximum exists because transports impose their own
// deadlines. rpcd, for example, terminates its exec of the shim
// after a fixed interval; a long-poll longer than that would
// leave LuCI with a broken connection instead of a clean timeout.
func (h *Handlers) wait(
	ctx context.Context,
	caller wireframe.Caller,
	p WaitPayload,
) wireframe.Response {
	timeout := time.Duration(p.Timeout) * time.Second
	if timeout <= 0 {
		timeout = h.app.Config.DefaultPollTimeout()
	}
	if max := h.app.Config.MaxPollTimeout(); timeout > max {
		timeout = max
	}

	start := time.Now()
	res := h.app.Store.Wait(ctx, p.SessionID, timeout)
	elapsed := time.Since(start)

	logging.L.DebugContext(ctx, "event: wait",
		"session", p.SessionID,
		"timeout", timeout,
		"elapsed", elapsed,
		"entries", len(res.Entries),
		"new_session", res.NewSession,
	)

	return wireframe.NewData(WaitResponse{
		Entries:    res.Entries,
		NewSession: res.NewSession,
	})
}