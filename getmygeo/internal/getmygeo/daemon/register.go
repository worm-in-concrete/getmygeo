package daemon

import (
	"getmygeo/internal/getmygeo/app"
	"getmygeo/internal/protocol/wireframe"
)

// Register installs every daemon.* command into the panel.
//
// The module depends only on App. Reload and shutdown are
// delegated to hooks that main supplies at startup: without those
// hooks, the corresponding commands respond with a clear "not
// configured" error rather than silently doing nothing.
//
// Like every other module, the body is wrapped in a.Module so
// that a second call from a composition module is a no-op. In
// practice daemon is installed once from main, but the guard
// costs nothing and keeps the contract uniform.
func Register(pnl *wireframe.Panel, a *app.App) {
	a.Module("daemon", func() {
		h := &Handlers{app: a}

		wireframe.Register[ReloadPayload](
			pnl,
			"daemon.reload",
			wireframe.Spec{
				Access: wireframe.AccessWrite,
				Help:   "Re-read the configuration and reschedule automatic updates",
			},
			nil,
			h.reload,
		)

		wireframe.Register[ShutdownPayload](
			pnl,
			"daemon.shutdown",
			wireframe.Spec{
				Access: wireframe.AccessAdmin,
				Help:   "Gracefully stop the daemon",
			},
			nil,
			h.shutdown,
		)

		wireframe.Register[StatsPayload](
			pnl,
			"daemon.stats",
			wireframe.Spec{
				Access: wireframe.AccessRead,
				Help:   "Report daemon runtime statistics",
			},
			nil,
			h.stats,
		)

		wireframe.Register[CheckPayload](
			pnl,
			"daemon.check",
			wireframe.Spec{
				Access: wireframe.AccessRead,
				Help:   "Run diagnostics on configuration and environment",
			},
			nil,
			h.check,
		)

		wireframe.Register[LogPayload](
			pnl,
			"daemon.log",
			wireframe.Spec{
				Access: wireframe.AccessWrite,
				Help:   "Emit diagnostic log records for verifying the log chain",
			},
			nil,
			h.log,
		)

		wireframe.Register[PingProxyPayload](
			pnl,
			"daemon.ping_proxy",
			wireframe.Spec{
				Access: wireframe.AccessWrite,
				Help:   "Check TCP reachability and outbound exit through a proxy URL",
			},
			nil,
			h.pingProxy,
		)
	})
}
