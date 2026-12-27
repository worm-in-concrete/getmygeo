// Package daemon implements the daemon.* namespace: lifecycle
// commands that affect the running process as a whole.
//
// Everything here is about the daemon itself, not about lists or
// jobs. Reload re-reads the configuration and rebuilds the
// internal environment. Shutdown stops the process. Stats reports
// runtime counters. Check runs diagnostics. Log emits test records
// to verify the logging chain.
//
// The module depends on app.App for everything it needs: the
// store (for stats), the configuration (for check), the build
// info (for stats and check), the reload and shutdown hooks
// (supplied by main). Nothing else.
package daemon

// ─── daemon.reload ───────────────────────────────────────────────────────

// ReloadPayload is empty.
type ReloadPayload struct{}

// ReloadResponse reports the outcome of a reload.
type ReloadResponse struct {
	// Lists is the number of lists in the freshly loaded
	// configuration. A change from the previous count is the
	// usual sign that a reload actually did something.
	Lists int `json:"lists"`
}

// ─── daemon.shutdown ─────────────────────────────────────────────────────

// ShutdownPayload is empty.
type ShutdownPayload struct{}

// ShutdownResponse acknowledges that the shutdown has been
// scheduled. The process will exit shortly after this response
// reaches the client.
type ShutdownResponse struct {
	Status string `json:"status"`
}

// ─── daemon.stats ────────────────────────────────────────────────────────

// StatsPayload is empty.
type StatsPayload struct{}

// StatsResponse reports the daemon's current runtime state.
type StatsResponse struct {
	// Uptime is the number of seconds since the process started.
	Uptime int64 `json:"uptime"`

	// RingSize is the total number of slots in the audit ring.
	RingSize int `json:"ring_size"`

	// RingLen is the number of entries currently stored.
	RingLen int `json:"ring_len"`

	// Sessions is the number of sessions the store is currently
	// tracking — that is, clients whose last poll is still
	// inside the ring.
	Sessions int `json:"sessions"`

	// Goroutines is the current number of live goroutines.
	Goroutines int `json:"goroutines"`

	// Modules lists the names of every installed module, sorted
	// alphabetically. It duplicates daemon.check's module list on
	// purpose: stats is a snapshot command, useful on its own
	// without a second call.
	Modules []string `json:"modules"`
}

// ─── daemon.check ────────────────────────────────────────────────────────

// CheckPayload is empty.
type CheckPayload struct{}

// CheckResponse summarises the daemon's environment.
//
// This is the RPC form of the "getmygeo check" command: a
// quick diagnostic that a front-end or an operator can inspect
// without scraping the process's stderr. It reports what the
// daemon knows about itself and flags obvious problems in
// Warnings.
type CheckResponse struct {
	// ConfigPath is the file the daemon loaded its settings from.
	ConfigPath string `json:"config_path,omitempty"`

	// Lists is the number of lists in the current configuration.
	Lists int `json:"lists"`

	// Timezone is the effective local timezone as the daemon
	// sees it — the resolved IANA name, not the raw setting.
	// Scheduling decisions are made in this timezone.
	Timezone string `json:"timezone,omitempty"`

	// Modules lists installed module names, sorted.
	Modules []string `json:"modules"`

	// Build is the version string injected at link time.
	Build string `json:"build,omitempty"`

	// Warnings lists non-fatal issues the operator may want to
	// look at: no modules installed, no lists configured, and so
	// on. An empty slice means no problems were detected.
	Warnings []string `json:"warnings,omitempty"`
}

// ─── daemon.log ──────────────────────────────────────────────────────────

// LogPayload requests the daemon to emit diagnostic log records.
//
// This is a debugging tool, not a query interface. It exists so
// that an operator who has just deployed the daemon can confirm
// that the logging chain — level filter, format, sink — behaves as
// expected without waiting for real traffic.
type LogPayload struct {
	// Level selects what to emit:
	//
	//	"debug" — one Debug record
	//	"info"  — one Info record
	//	"warn"  — one Warn record
	//	"error" — one Error record
	//	"panic" — one recovered panic with stack trace
	//	"all"   — one record of each level above
	//
	// Empty is equivalent to "info".
	Level string `json:"level,omitempty" cli:"--level" help:"debug|info|warn|error|panic|all"`

	// Msg is the message text. Empty selects a default per level.
	Msg string `json:"msg,omitempty" cli:"--msg" help:"custom message text"`
}

// LogResponse reports what was emitted.
type LogResponse struct {
	Emitted []string `json:"emitted"`
}

// ─── daemon.ping_proxy ───────────────────────────────────────────────────

// PingProxyPayload requests a quick TCP reachability check for a proxy URL.
type PingProxyPayload struct {
	Proxy string `json:"proxy" cli:"--proxy" help:"proxy URL (http|https|socks5|socks5h)"`
}

// PingProxyResponse reports both TCP reachability to the proxy listener and
// the end-to-end outbound probe performed through the proxy.
type PingProxyResponse struct {
	Addr       string  `json:"addr"`
	Scheme     string  `json:"scheme"`
	TCPMS      float64 `json:"tcp_ms"`
	ExitOK     bool    `json:"exit_ok"`
	ExitMS     float64 `json:"exit_ms,omitempty"`
	StatusCode int     `json:"status_code,omitempty"`
	ProbeURL   string  `json:"probe_url,omitempty"`
	ExitError  string  `json:"exit_error,omitempty"`
	LatencyMS  int64   `json:"latency_ms"`
}
