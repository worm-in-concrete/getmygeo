package list

import (
	"getmygeo/internal/getmygeo/app"
	"getmygeo/internal/getmygeo/help"
	"getmygeo/internal/protocol/wireframe"
)

// Register installs every list.* command into the panel.
//
// The module has no dependencies on other modules. It reads from
// app.App, which is populated by main before Register runs.
func Register(pnl *wireframe.Panel, a *app.App) {
	a.Module("list", func() {
		h := &Handlers{app: a}

		wireframe.Register[ListAllPayload](
			pnl,
			"list.all",
			wireframe.Spec{
				Access: wireframe.AccessRead,
				Help:   "List configured lists with their on-disk state",
			},
			nil,
			h.all,
		)

		wireframe.Register[ListGetPayload](
			pnl,
			"list.get",
			wireframe.Spec{
				Access: wireframe.AccessRead,
				Help:   "Fetch a single list by name",
			},
			[]wireframe.Validator[ListGetPayload]{
				RequireName(func(p ListGetPayload) string { return p.Name }),
				RequireExists(func(p ListGetPayload) string { return p.Name }, a),
			},
			h.get,
		)

		wireframe.Register[ListStatusPayload](
			pnl,
			"list.status",
			wireframe.Spec{
				Kind:    wireframe.KindAspect,
				Access:  wireframe.AccessRead,
				Aspects: []string{"status"},
				Help:    "Aggregated status of all configured lists",
			},
			nil,
			h.status,
		)

		wireframe.Register[InspectPayload](
			pnl,
			"list.inspect",
			wireframe.Spec{
				Access: wireframe.AccessRead,
				Help:   "Decode a compiled file and return the tags it contains",
			},
			[]wireframe.Validator[InspectPayload]{
				RequireExists(func(p InspectPayload) string { return p.Name }, a),
			},
			h.inspect,
		)

		wireframe.Register[InspectTagPayload](
			pnl,
			"list.inspect_tag",
			wireframe.Spec{
				Access: wireframe.AccessRead,
				Help:   "Preview rules inside one section tag of a compiled .dat file",
			},
			[]wireframe.Validator[InspectTagPayload]{
				RequireExists(func(p InspectTagPayload) string { return p.Name }, a),
			},
			h.inspectTag,
		)

		wireframe.Register[SearchPayload](
			pnl,
			"list.search",
			wireframe.Spec{
				Access: wireframe.AccessRead,
				Help:   "Search rules across compiled lists by domain, IP, CIDR, substring, or regex",
			},
			nil,
			h.searchRules,
		)

		wireframe.Register[UpdatePayload](
			pnl,
			"list.update",
			wireframe.Spec{
				Access: wireframe.AccessWrite,
				Help:   "Queue an update for one list",
			},
			[]wireframe.Validator[UpdatePayload]{
				RequireName(func(p UpdatePayload) string { return p.Name }),
				RequireExists(func(p UpdatePayload) string { return p.Name }, a),
			},
			h.update,
		)

		wireframe.Register[UpdateAllPayload](
			pnl,
			"list.update_all",
			wireframe.Spec{
				Access: wireframe.AccessWrite,
				Help:   "Queue updates for every enabled list",
			},
			nil,
			h.updateAll,
		)

		wireframe.Register[SetPayload](
			pnl,
			"list.set",
			wireframe.Spec{
				Access: wireframe.AccessWrite,
				Help:   "Update an existing list",
			},
			[]wireframe.Validator[SetPayload]{
				ValidateListPayload,
				RequireExists(func(p SetPayload) string { return p.Name }, a),
				RequireSandboxPath(a),
				RequireUniqueTarget(a, false),
			},
			h.set,
		)

		wireframe.Register[SetPayload](
			pnl,
			"list.create",
			wireframe.Spec{
				Access: wireframe.AccessWrite,
				Help:   "Create a new list",
			},
			[]wireframe.Validator[SetPayload]{
				ValidateListPayload,
				RequireUniqueList(a),
				RequireSandboxPath(a),
				RequireUniqueTarget(a, true),
			},
			h.create,
		)

		wireframe.Register[DeletePayload](
			pnl,
			"list.delete",
			wireframe.Spec{
				Access: wireframe.AccessWrite,
				Help:   "Delete a list",
			},
			[]wireframe.Validator[DeletePayload]{
				RequireName(func(p DeletePayload) string { return p.Name }),
				RequireDeleteExists(a),
			},
			h.remove,
		)

		// The list.help aspect: declares the "help" suffix for the
		// list namespace. Once registered, "list.<anything>.help"
		// resolves to "list.help" through the panel's aspect
		// fallback, without the intermediate namespace having to
		// register its own handler.
		wireframe.Register[help.Payload](
			pnl,
			"list.help",
			wireframe.Spec{
				Kind:    wireframe.KindAspect,
				Access:  wireframe.AccessRead,
				Aspects: []string{"help"},
				Help:    "Show help for the list namespace",
			},
			nil,
			help.Handler(pnl, "list."),
		)
	})
}
