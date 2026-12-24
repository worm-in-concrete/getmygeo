package group

import (
    "getmygeo/internal/getmygeo/app"
    "getmygeo/internal/protocol/wireframe"
)

// Register installs every group.* command into the panel.
//
// The module depends only on App.Config (through the Mutate
// hook) and App.ReloadFn. It does not touch the store, the
// orchestrator, or the sandbox: groups are pure
// configuration.
func Register(pnl *wireframe.Panel, a *app.App) {
    a.Module("group", func() {
        h := &Handlers{app: a}

        wireframe.Register[AllPayload](
            pnl,
            "group.all",
            wireframe.Spec{
                Access: wireframe.AccessRead,
                Help:   "List all configured groups and their members",
            },
            nil,
            h.all,
        )

        wireframe.Register[CreatePayload](
            pnl,
            "group.create",
            wireframe.Spec{
                Access: wireframe.AccessWrite,
                Help:   "Create a new empty group",
            },
            []wireframe.Validator[CreatePayload]{
                RequireName(func(p CreatePayload) string { return p.Name }),
                RequireUnique(a),
            },
            h.create,
        )

        wireframe.Register[SetPayload](
            pnl,
            "group.set",
            wireframe.Spec{
                Access: wireframe.AccessWrite,
                Help:   "Rename a group",
            },
            []wireframe.Validator[SetPayload]{
                RequireName(func(p SetPayload) string { return p.Name }),
                RequireExists(func(p SetPayload) string { return p.Name }, a),
                RequireNewNameValid,
                RequireNewNameFree(a),
            },
            h.set,
        )

        wireframe.Register[DeletePayload](
            pnl,
            "group.delete",
            wireframe.Spec{
                Access: wireframe.AccessWrite,
                Help:   "Delete a group; its lists become ungrouped",
            },
            []wireframe.Validator[DeletePayload]{
                RequireName(func(p DeletePayload) string { return p.Name }),
                RequireExists(func(p DeletePayload) string { return p.Name }, a),
            },
            h.delete,
        )
    })
}