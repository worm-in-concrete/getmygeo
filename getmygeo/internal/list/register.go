package list

import (
    "getmygeo/internal/getmygeo/app"
    "getmygeo/internal/getmygeo/help"
    "getmygeo/internal/protocol/wireframe"
)

func Register(pnl *wireframe.Panel, a *app.App) {
    a.Module("list", func() {
        h := &Handlers{config: a.Config, files: a.Files}

        wireframe.Register[ListAllPayload](pnl, "list.all",
            wireframe.Spec{Help: "List configured lists with their on-disk state"},
            nil, h.all)

        wireframe.Register[ListGetPayload](pnl, "list.get",
            wireframe.Spec{Help: "Fetch a single list by name"},
            []wireframe.Validator[ListGetPayload]{RequireName},
            h.get)

        wireframe.Register[help.Payload](pnl, "list.help",
            wireframe.Spec{
                Kind:    wireframe.KindAspect,
                Aspects: []string{"help"},
                Help:    "Show help for the list namespace",
            },
            nil, help.Handler(pnl, "list."))

        wireframe.Register[ListStatusPayload](pnl, "list.status",
            wireframe.Spec{
                Kind:    wireframe.KindAspect,
                Aspects: []string{"status"},
                Help:    "Aggregated status of all configured lists",
            },
            nil, h.status)

        wireframe.Register[InspectPayload](pnl, "list.inspect",
            wireframe.Spec{Help: "Decode a .dat file and return tags (TODO)"},
            nil, NotImplemented[InspectPayload]("list.inspect"))
    })
}