package list

type Handlers struct {
    config app.ConfigProvider
    files  app.FilesProvider
}

func (h *Handlers) all(ctx context.Context, c wireframe.Caller, p ListAllPayload) wireframe.Response { ... }
func (h *Handlers) get(...) { ... }
func (h *Handlers) status(...) { ... }