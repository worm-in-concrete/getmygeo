package daemon

import (
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"

	"getmygeo/internal/converters/pipeline"
	"getmygeo/internal/getmygeo/app"
	"getmygeo/internal/logging"
	"getmygeo/internal/orch"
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
	} else {
		_ = h.app.Orch.WithEnvironment(func(env *orch.Environment) error {
			for _, ov := range env.Config.FindTargetOverlaps() {
				resp.Warnings = append(resp.Warnings, fmt.Sprintf(
					"target path %q overlaps between lists %q and %q",
					ov.Target, ov.First, ov.Second,
				))
			}
			return nil
		})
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
//  daemon.ping_proxy
// ─────────────────────────────────────────────────────────────────────────

const (
	pingProxyTimeout     = 5 * time.Second
	pingProxyExitTimeout = 8 * time.Second
	pingProxyMaxBody     = 4096
)

// proxyProbeURL is the fixed connectivity-check endpoint used to confirm
// outbound traffic actually passes through the configured proxy. Overridden
// only in unit tests so CI runs offline.
var proxyProbeURL = "https://cp.cloudflare.com/generate_204"

func roundMS(d time.Duration) float64 {
	ms := float64(d.Microseconds()) / 1000.0
	return math.Round(ms*10) / 10
}

// pingProxy validates a proxy URL, measures TCP reachability to the proxy
// listener, and then performs a bounded HTTPS probe through the pipeline
// proxy transport so the caller knows whether outbound egress actually works.
func (h *Handlers) pingProxy(
	ctx context.Context,
	caller wireframe.Caller,
	p PingProxyPayload,
) wireframe.Response {
	scheme, addr, err := parseProxyTarget(p.Proxy)
	if err != nil {
		return wireframe.NewError(err)
	}
	rawProxy := strings.TrimSpace(p.Proxy)

	dctx, cancel := context.WithTimeout(ctx, pingProxyTimeout)
	defer cancel()

	tcpStart := time.Now()
	var d net.Dialer
	conn, err := d.DialContext(dctx, "tcp", addr)
	if err != nil {
		logging.L.DebugContext(ctx, "daemon: ping_proxy tcp failed",
			"addr", addr, "scheme", scheme, "caller", caller.String(), "err", err)
		return wireframe.NewErrorf("proxy unreachable (%s): %v", addr, err)
	}
	_ = conn.Close()
	tcpDur := time.Since(tcpStart)

	out := PingProxyResponse{
		Addr:      addr,
		Scheme:    scheme,
		TCPMS:     roundMS(tcpDur),
		ProbeURL:  proxyProbeURL,
		LatencyMS: tcpDur.Milliseconds(),
	}

	client, cerr := pipeline.NewProxyHTTPClient(rawProxy, pingProxyExitTimeout)
	if cerr != nil {
		out.ExitError = cerr.Error()
		return wireframe.NewData(out)
	}

	ectx, ecancel := context.WithTimeout(ctx, pingProxyExitTimeout)
	defer ecancel()

	req, rerr := http.NewRequestWithContext(ectx, http.MethodGet, proxyProbeURL, nil)
	if rerr != nil {
		out.ExitError = rerr.Error()
		return wireframe.NewData(out)
	}
	req.Header.Set("User-Agent", "getmygeo-proxy-check")
	req.Close = true

	exitStart := time.Now()
	resp, herr := client.Do(req)
	exitDur := time.Since(exitStart)
	out.ExitMS = roundMS(exitDur)
	if herr != nil {
		out.ExitError = herr.Error()
		logging.L.DebugContext(ctx, "daemon: ping_proxy exit failed",
			"addr", addr, "scheme", scheme, "tcp_ms", out.TCPMS,
			"exit_ms", out.ExitMS, "caller", caller.String(), "err", herr)
		return wireframe.NewData(out)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, pingProxyMaxBody))

	out.StatusCode = resp.StatusCode
	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		out.ExitOK = true
		out.LatencyMS = exitDur.Milliseconds()
	} else {
		out.ExitError = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}

	logging.L.DebugContext(ctx, "daemon: ping_proxy done",
		"addr", addr, "scheme", scheme, "tcp_ms", out.TCPMS,
		"exit_ok", out.ExitOK, "exit_ms", out.ExitMS,
		"status", out.StatusCode, "caller", caller.String())
	return wireframe.NewData(out)
}

func parseProxyTarget(raw string) (scheme, addr string, err error) {
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", "", fmt.Errorf("proxy URL contains control characters")
		}
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", fmt.Errorf("proxy URL is empty")
	}

	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("invalid proxy URL: %w", err)
	}
	scheme = strings.ToLower(u.Scheme)
	var defaultPort string
	switch scheme {
	case "http":
		defaultPort = "80"
	case "https":
		defaultPort = "443"
	case "socks5", "socks5h":
		defaultPort = "1080"
	default:
		return "", "", fmt.Errorf("unsupported proxy scheme %q", u.Scheme)
	}

	host := u.Hostname()
	if host == "" {
		return "", "", fmt.Errorf("proxy URL is missing host")
	}
	port := u.Port()
	if port == "" {
		port = defaultPort
	} else {
		n, perr := strconv.Atoi(port)
		if perr != nil || n < 1 || n > 65535 {
			return "", "", fmt.Errorf("invalid proxy port %q", port)
		}
	}
	return scheme, net.JoinHostPort(host, port), nil
}
