package event

import (
	"getmygeo/internal/getmygeo/app"
	"getmygeo/internal/protocol/wireframe"
)

// Register installs every event.* command into the panel.
//
// The module depends only on App: it reads the store through
// App.Store and the timeout configuration through App.Config.
// Nothing else.
func Register(pnl *wireframe.Panel, a *app.App) {
	a.Module("event", func() {
		h := &Handlers{app: a}

		wireframe.Register[SnapshotPayload](
			pnl,
			"event.snapshot",
			wireframe.Spec{
				Access: wireframe.AccessRead,
				Help:   "Return the entire audit ring without blocking",
			},
			nil,
			h.snapshot,
		)

		wireframe.Register[WaitPayload](
			pnl,
			"event.wait",
			wireframe.Spec{
				Access: wireframe.AccessRead,
				Help:   "Long-poll the audit ring for new entries",
			},
			nil,
			h.wait,
		)
	})
}