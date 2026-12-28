package meta

import (
	"getmygeo/internal/getmygeo/app"
	"getmygeo/internal/getmygeo/help"
	"getmygeo/internal/protocol/wireframe"
)

// Register installs every meta.* command into the panel.
//
// meta does not depend on any other module. It is the smallest
// module in the project — three read-only commands, no state, no
// filesystem access — and the best reference for how a new
// module should be shaped.
func Register(pnl *wireframe.Panel, a *app.App) {
	a.Module("meta", func() {
		h := &Handlers{build: a.Build, config: a.Config}

		wireframe.Register[VersionPayload](
			pnl,
			"meta.version",
			wireframe.Spec{
				Access: wireframe.AccessRead,
				Help:   "Report build and platform information",
			},
			nil,
			h.version,
		)

		wireframe.Register[CheckUpdatePayload](
			pnl,
			"meta.check_update",
			wireframe.Spec{
				Access: wireframe.AccessRead,
				Help:   "Check GitHub Releases for a newer version",
			},
			nil,
			h.checkUpdate,
		)

		wireframe.Register[MethodsPayload](
			pnl,
			"meta.methods",
			wireframe.Spec{
				Access: wireframe.AccessRead,
				Help:   "List every registered command with its help string",
			},
			nil,
			h.methods(pnl),
		)

		wireframe.Register[SchemaPayload](
			pnl,
			"meta.schema",
			wireframe.Spec{
				Access: wireframe.AccessRead,
				Help:   "Describe the payload fields of one command",
			},
			nil,
			h.schema(pnl),
		)

		wireframe.Register[ManifestPayload](
			pnl,
			"meta.manifest",
			wireframe.Spec{
				Access: wireframe.AccessRead,
				Help:   "Describe every registered command with its payload schema",
			},
			nil,
			h.manifest(pnl),
		)

		// meta.help is the root of the help aspect: it exposes
		// every command in the panel, with no namespace filter.
		// Because it declares the "help" aspect, the suffix
		// becomes available for Lookup fallback across the whole
		// panel — a client can ask for "list.discord.help" and be
		// resolved to "list.help", provided list.help is
		// registered.
		//
		// The KindAspect marking does not prevent meta.help from
		// being a normal, callable command. A client that asks for
		// meta.help directly gets the full catalogue.
		wireframe.Register[help.Payload](
			pnl,
			"meta.help",
			wireframe.Spec{
				Kind:    wireframe.KindAspect,
				Access:  wireframe.AccessRead,
				Aspects: []string{"help"},
				Help:    "Show help for every registered command",
			},
			nil,
			help.Handler(pnl, ""),
		)
	})
}
