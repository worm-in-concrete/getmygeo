package meta

import (
	"context"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"getmygeo/internal/converters/pipeline"
	"getmygeo/internal/getmygeo/app"
	"getmygeo/internal/logging"
	"getmygeo/internal/protocol/wireframe"
	"getmygeo/internal/version"
)

const updateCacheTTL = 3 * time.Minute

type proxyProvider interface {
	GlobalProxy() string
}

// Handlers holds the dependencies the meta namespace needs.
type Handlers struct {
	build  app.BuildInfo
	config app.ConfigProvider

	cacheMu     sync.Mutex
	cachedInfo  version.UpdateInfo
	cachedUntil time.Time
}

// version reports build and platform information.
//
// The Go version and platform are read at call time rather than
// captured at startup: they never change, and reading them here
// keeps BuildInfo limited to values that are actually injected
// by the linker.
func (h *Handlers) version(
	ctx context.Context,
	caller wireframe.Caller,
	_ VersionPayload,
) wireframe.Response {
	return wireframe.NewData(VersionResponse{
		Version:   h.build.Version,
		Commit:    h.build.Commit,
		Date:      h.build.Date,
		Go:        runtime.Version(),
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		RepoURL:   version.RepoURL,
		IssuesURL: version.IssuesURL,
	})
}

func (h *Handlers) checkUpdate(
	ctx context.Context,
	caller wireframe.Caller,
	p CheckUpdatePayload,
) wireframe.Response {
	if !p.Force {
		h.cacheMu.Lock()
		if !h.cachedUntil.IsZero() && time.Now().Before(h.cachedUntil) {
			info := h.cachedInfo
			h.cacheMu.Unlock()
			return wireframe.NewData(CheckUpdateResponse{
				Current:         info.Current,
				Latest:          info.Latest,
				UpdateAvailable: info.UpdateAvailable,
				IsPrerelease:    info.IsPrerelease,
				IsDev:           info.IsDev,
				NoReleases:      info.NoReleases,
				ReleaseURL:      info.ReleaseURL,
				PublishedAt:     info.PublishedAt,
				RepoURL:         info.RepoURL,
				IssuesURL:       info.IssuesURL,
				CheckedAt:       info.CheckedAt,
				Cached:          true,
			})
		}
		h.cacheMu.Unlock()
	}

	proxyURL := ""
	if pp, ok := h.config.(proxyProvider); ok {
		proxyURL = strings.TrimSpace(pp.GlobalProxy())
	}
	var (
		client *http.Client
		err    error
	)
	if proxyURL != "" {
		client, err = pipeline.NewProxyHTTPClient(proxyURL, version.DefaultTimeout)
		if err != nil {
			return wireframe.NewErrorf("proxy configuration error: %v", err)
		}
	} else {
		client = &http.Client{Timeout: version.DefaultTimeout}
	}

	info, err := version.CheckLatest(ctx, client, h.build.Version)
	if err != nil {
		logging.L.DebugContext(ctx, "meta: check_update failed",
			"caller", caller.String(), "err", err)
		return wireframe.NewError(err)
	}

	h.cacheMu.Lock()
	h.cachedInfo = info
	h.cachedUntil = time.Now().Add(updateCacheTTL)
	h.cacheMu.Unlock()

	return wireframe.NewData(CheckUpdateResponse{
		Current:         info.Current,
		Latest:          info.Latest,
		UpdateAvailable: info.UpdateAvailable,
		IsPrerelease:    info.IsPrerelease,
		IsDev:           info.IsDev,
		NoReleases:      info.NoReleases,
		ReleaseURL:      info.ReleaseURL,
		PublishedAt:     info.PublishedAt,
		RepoURL:         info.RepoURL,
		IssuesURL:       info.IssuesURL,
		CheckedAt:       info.CheckedAt,
	})
}

// methods builds a handler bound to the panel, so that it can
// enumerate every registered command regardless of namespace.
//
// The handler is created once, at registration, and captures the
// panel by pointer. The panel's own read lock protects the
// enumeration; the handler does not hold any state.
func (h *Handlers) methods(pnl *wireframe.Panel) wireframe.Handler[MethodsPayload] {
	return func(ctx context.Context, caller wireframe.Caller, _ MethodsPayload) wireframe.Response {
		cmds := pnl.Commands()
		out := make([]MethodInfo, 0, len(cmds))
		for _, cmd := range cmds {
			out = append(out, MethodInfo{
				Tag:     cmd.Tag,
				Help:    cmd.Help,
				Kind:    kindName(cmd.Kind),
				Aspects: cmd.Aspects,
			})
		}
		return wireframe.NewData(MethodsResponse{Methods: out})
	}
}

// kindName renders a wireframe.Kind as a short lowercase string.
// Kept local so that help output for meta.methods and for
// help.Response stay in sync.
func kindName(k wireframe.Kind) string {
	switch k {
	case wireframe.KindAspect:
		return "aspect"
	case wireframe.KindAction:
		return "action"
	default:
		return ""
	}
}

// schema reports the payload description of one command.
//
// The handler captures the panel at registration time, mirroring
// meta.methods. It holds no state of its own — the panel's read
// lock protects every enumeration.
//
// The response is deliberately narrow: meta.schema answers exactly
// one question, "what does the payload of this tag look like?".
// The list of tags is meta.methods' job; the full help catalogue
// is meta.help's. Splitting these three means each has one mode,
// one shape, and no branch that a caller has to interpret.
//
// Two failures are treated as client errors, not as empty
// responses:
//
//   - an empty tag, because the request asked nothing;
//   - an unknown tag, because the client believes in a command
//     that does not exist.
//
// Both return ok:false with a message naming the tag. Silence on
// either would leave a client guessing whether its request was
// understood.
func (h *Handlers) schema(pnl *wireframe.Panel) wireframe.Handler[SchemaPayload] {
	return func(ctx context.Context, caller wireframe.Caller, p SchemaPayload) wireframe.Response {
		// An empty tag means the client sent "{}" or omitted the
		// field. Not an unknown command — a malformed request.
		// Log at Debug: the caller gets a clear error, and the
		// operator does not need an Error-level entry for what is
		// almost certainly a client bug that will be fixed once.
		if p.Tag == "" {
			logging.L.DebugContext(ctx, "meta: schema without tag",
				"caller", caller.String(),
			)
			return wireframe.NewErrorf("tag is required")
		}

		// Exact match only. Aspect fallback would turn a typo like
		// "list.discord.help" into a silent answer for "list.help",
		// which is the opposite of what a schema client wants: it
		// wants to know whether its tag is real.
		cmd, ok := pnl.Command(p.Tag)
		if !ok {
			// Warn, not Debug: an unknown tag usually means the
			// client is out of sync with the panel — either a bug
			// in the client, or a new tag that was never deployed.
			// Both are worth seeing in the log.
			logging.L.WarnContext(ctx, "meta: schema for unknown tag",
				"tag", p.Tag,
				"caller", caller.String(),
			)
			return wireframe.NewErrorf("unknown tag: %q", p.Tag)
		}

		// Collect fields, skipping those the author hid from CLI
		// parsers. A field with cli:"-" still travels on the wire,
		// but its presence is not part of the public payload
		// contract, so a schema client does not need to see it.
		fields := make([]SchemaField, 0, len(cmd.Payload))
		for _, f := range cmd.Payload {
			if f.Skip {
				continue
			}
			fields = append(fields, SchemaField{
				Name:     f.Name,
				JSON:     f.JSON,
				Type:     f.Type,
				Required: f.Required,
				Help:     f.Help,
			})
		}

		// Debug, not Info: schema requests are cheap and often
		// repeated by clients during development. Info-level
		// logging would flood the journal on a router where the
		// UI polls the panel on every page load.
		logging.L.DebugContext(ctx, "meta: schema",
			"tag", cmd.Tag,
			"fields", len(fields),
			"caller", caller.String(),
		)

		return wireframe.NewData(SchemaResponse{
			Tag:     cmd.Tag,
			Payload: fields,
		})
	}
}

// manifest returns the complete machine-readable description of
// every registered command.
//
// The handler captures the panel at registration time, mirroring
// meta.methods and meta.schema. It holds no state; the panel's
// read lock protects the enumeration.
//
// The manifest is the single query an external consumer needs to
// learn the entire RPC surface. The rpcd layer uses it to answer
// the protocol's `list` request, which must be produced before
// any `call` arrives — at that moment the daemon may not be
// reachable for individual schema queries, and issuing N+1
// requests to build the list would make startup latency depend
// on the number of tags.
func (h *Handlers) manifest(pnl *wireframe.Panel) wireframe.Handler[ManifestPayload] {
	return func(ctx context.Context, caller wireframe.Caller, _ ManifestPayload) wireframe.Response {
		cmds := pnl.Commands()
		out := make([]ManifestCommand, 0, len(cmds))

		for _, cmd := range cmds {
			if cmd.Access == wireframe.AccessInternal && caller.Transport != "internal" {
				continue
			}
			if cmd.Access == wireframe.AccessAdmin && caller.Transport == "rpcd" {
				continue
			}
			// Skip only fields the author explicitly hid from
			// public interfaces. Every other field is part of
			// the wire contract and belongs in the manifest.
			fields := make([]SchemaField, 0, len(cmd.Payload))
			for _, f := range cmd.Payload {
				if f.Skip {
					continue
				}
				fields = append(fields, SchemaField{
					Name:     f.Name,
					JSON:     f.JSON,
					Type:     f.Type,
					Required: f.Required,
					Help:     f.Help,
				})
			}

			out = append(out, ManifestCommand{
				Tag:     cmd.Tag,
				Help:    cmd.Help,
				Kind:    kindName(cmd.Kind),
				Aspects: cmd.Aspects,
				Payload: fields,
			})
		}

		// Debug, not Info: manifest is fetched by tooling
		// (rpcd on startup, a documentation generator, a client
		// building its own catalog) rather than by every user
		// action. A repeated fetch means the tool was restarted;
		// the log entry is useful for diagnosis, not for
		// monitoring normal operation.
		logging.L.DebugContext(ctx, "meta: manifest",
			"commands", len(out),
			"caller", caller.String(),
		)

		return wireframe.NewData(ManifestResponse{Commands: out})
	}
}
