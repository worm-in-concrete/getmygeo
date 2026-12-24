// Command getmygeo is the daemon, CLI, and rpcd shim in one binary.
//
// The binary has several modes of operation, selected by the first
// positional argument after flags:
//
//	daemon   run the long-lived daemon
//	call     send one command to a running daemon
//	rpcd     speak the rpcd JSON-RPC protocol on stdin/stdout
//	check    diagnose configuration and environment
//	version  print build information
//
// Flag precedence for paths: -c / -s on the command line, then the
// environment variables GETMYGEO_CONFIG / GETMYGEO_SOCK, then the
// compiled-in defaults. The same precedence applies to the logging
// format override.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/syslog"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"getmygeo/internal/audit"
	"getmygeo/internal/cli"
	"getmygeo/internal/getmygeo/app"
	"getmygeo/internal/getmygeo/daemon"
	"getmygeo/internal/getmygeo/event"
	"getmygeo/internal/getmygeo/list"
	"getmygeo/internal/getmygeo/meta"
	"getmygeo/internal/getmygeo/group"
	"getmygeo/internal/logging"
	"getmygeo/internal/orch"
	"getmygeo/internal/converters/pipeline"
	"getmygeo/internal/protocol/wireframe"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/store"
	"getmygeo/internal/transports/socket"
	"getmygeo/internal/transports/rpcd"
	"getmygeo/internal/uci"
)

// Build information. Filled at link time via -ldflags.
var (
	buildVersion = "dev"
	buildCommit  = "none"
	buildDate    = "unknown"
)

// Command-line flags. Parsed once in main before any mode runs.
var (
    flagConfig   = flag.String("c", "",
        "config path (default /etc/config/getmygeo or $GETMYGEO_CONFIG)")
    flagSocket   = flag.String("s", "",
        "socket path (default /var/run/getmygeo.sock or $GETMYGEO_SOCK)")
    flagDebug    = flag.Bool("debug", false,
        "force debug logging (overrides config)")
    flagFormat   = flag.String("format", "",
        "log format: text|json (overrides config)")
    flagLogFile  = flag.String("logfile", defaultLogPath,
        "log file path; '-' for syslog, 'stderr' for stderr")
    flagLogClear = flag.Bool("clear", false,
        "truncate the log file at startup")
)

const (
    defaultConfigPath = "/etc/config/getmygeo"
    defaultSocketPath = "/var/run/getmygeo.sock"
    defaultLogPath    = "/var/log/getmygeo.log"
)

func main() {
	flag.Usage = usage
	flag.Parse()

	// Apply a fallback timezone from the OpenWRT configuration
	// before any code touches time.Now. Go reads TZ from the
	// environment; on OpenWRT, TZ is usually not exported to
	// service processes, so the daemon would otherwise run in UTC
	// even though the interactive shell shows local time.
	applyTimezone()

	// Initial logger for the CLI path. Debug is controlled by
	// -debug so that a clean invocation prints only errors and
	// warnings. The daemon path re-initialises later, after the
	// config is loaded, and takes Debug from either the flag or
	// the UCI setting — whichever is on.
	//
	// This logger stays on stderr, never on stdout: the CLI prints
	// its JSON response to stdout, and mixing log lines into that
	// stream would break `getmygeo meta.version | jq`.
	logging.Init(logging.Options{
		Sink:   logging.NewStderrSink(),
		Debug:  *flagDebug,
		Format: logging.FormatText,
	})
	defer logging.Recover(context.Background())

	if flag.NArg() == 0 {
		usage()
		os.Exit(1)
	}

	cmd := flag.Arg(0)
	args := flag.Args()[1:]

	switch cmd {
	case "daemon":
		runDaemon()
	case "call":
		runCall(args)
	case "rpcd":
		runRPCd()
	case "check":
		runCheck()
	case "version":
		runVersion()
	default:
		// Everything else is treated as a tag: "meta.help",
		// "list.all", and so on. The registry built
		// from the panel decides whether the tag exists; if it
		// does not, the user sees the usage listing instead of a
		// bare error.
		//
		// This also routes the bare word "help" through the
		// registry, which recognises it and prints the full
		// command list.
		runCall(append([]string{cmd}, args...))
	}
}

func usage() {
	fmt.Fprintln(os.Stderr,
    "Usage: getmygeo [-c config] [-s socket] [-debug] [-format text|json]")
	fmt.Fprintln(os.Stderr,
    "                 [-logfile path|-|stderr] [-clear] <command> [args]")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Daemon:")
	fmt.Fprintln(os.Stderr, "  daemon              run the daemon in the foreground")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Client:")
	fmt.Fprintln(os.Stderr, "  call <tag> [json]   send one command to a running daemon")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "rpcd:")
	fmt.Fprintln(os.Stderr, "  rpcd                speak the rpcd protocol on stdin/stdout")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Diagnostics:")
	fmt.Fprintln(os.Stderr, "  check               diagnose configuration and environment")
	fmt.Fprintln(os.Stderr, "  version             print build information")
}

// ─────────────────────────────────────────────────────────────────────────
//  Path resolution
// ─────────────────────────────────────────────────────────────────────────

// configPath returns the effective config path.
// Precedence: flag, environment, default.
func configPath() string {
	if *flagConfig != "" {
		return *flagConfig
	}
	if p := os.Getenv("GETMYGEO_CONFIG"); p != "" {
		return p
	}
	return defaultConfigPath
}

// socketPath returns the effective socket path.
// Precedence: flag, environment, default.
func socketPath() string {
	if *flagSocket != "" {
		return *flagSocket
	}
	if p := os.Getenv("GETMYGEO_SOCK"); p != "" {
		return p
	}
	return defaultSocketPath
}

// ─────────────────────────────────────────────────────────────────────────
//  Timezone
// ─────────────────────────────────────────────────────────────────────────

// applyTimezone sets time.Local from the OpenWRT zonename if the
// environment did not already provide a timezone.
//
// Go's runtime looks only at the TZ environment variable. On
// OpenWRT, TZ is not exported to service processes; the timezone is
// stored in /etc/config/system as `option zonename`. Reading it
// here makes the daemon's logs and scheduling match the operator's
// wall clock instead of UTC.
//
// This runs before any goroutine starts, so writing to the package
// level time.Local is safe. If the file is absent or unreadable —
// for example on a development host — the process stays on UTC,
// which is the same behaviour as before.
func applyTimezone() {
	if os.Getenv("TZ") != "" {
		return
	}

	if name := readSystemZonename(); name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			time.Local = loc
			return
		}
	}

	if data, err := os.ReadFile("/etc/TZ"); err == nil {
		name := trimLine(data)
		if loc, err := time.LoadLocation(name); err == nil {
			time.Local = loc
		}
	}
}

// readSystemZonename scans /etc/config/system for the zonename
// option. Returns an empty string if the file is missing, empty, or
// lacks the option.
func readSystemZonename() string {
	data, err := os.ReadFile("/etc/config/system")
	if err != nil {
		return ""
	}
	for _, line := range splitLines(data) {
		fields := splitFields(line)
		if len(fields) >= 3 &&
			fields[0] == "option" &&
			fields[1] == "zonename" {
			return fields[2]
		}
	}
	return ""
}

// trimLine returns the first line of data with whitespace removed.
func trimLine(data []byte) string {
	for i, b := range data {
		if b == '\n' || b == '\r' {
			data = data[:i]
			break
		}
	}
	return trimSpace(string(data))
}

// splitLines is a minimal line splitter for config files.
func splitLines(data []byte) []string {
	var lines []string
	start := 0
	for i, b := range data {
		if b == '\n' {
			lines = append(lines, string(data[start:i]))
			start = i + 1
		}
	}
	if start < len(data) {
		lines = append(lines, string(data[start:]))
	}
	return lines
}

// splitFields splits a line on runs of spaces and tabs, dropping
// the surrounding quotes from quoted values.
func splitFields(line string) []string {
	var out []string
	var sb []byte
	quote := byte(0)

	flush := func() {
		if len(sb) > 0 {
			out = append(out, string(sb))
			sb = sb[:0]
		}
	}

	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				sb = append(sb, c)
			}
		case c == '\'' || c == '"':
			quote = c
		case c == ' ' || c == '\t' || c == '\r':
			flush()
		case c == '#':
			i = len(line)
		default:
			sb = append(sb, c)
		}
	}
	flush()
	return out
}

func trimSpace(s string) string {
	start := 0
	for start < len(s) && (s[start] == ' ' || s[start] == '\t' ||
		s[start] == '\r' || s[start] == '\n') {
		start++
	}
	end := len(s)
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t' ||
		s[end-1] == '\r' || s[end-1] == '\n') {
		end--
	}
	return s[start:end]
}

// ─────────────────────────────────────────────────────────────────────────
//  daemon
// ─────────────────────────────────────────────────────────────────────────

// runDaemon starts the long-lived server.
//
// Sequence:
//
//  1. Load the configuration. A failure here is fatal: without
//     config there is nothing to serve.
//  2. Rebuild the logging chain around what the config asked for.
//  3. Build the initial Environment: config, sandbox, scratch.
//  4. Construct the store, orchestrator, and the App context.
//  5. Install every handler module through its Register.
//  6. Open the socket, start the accept loop.
//  7. On signal, cancel the context, drain pipelines, close sinks.
func runDaemon() {
	ctx, stop := signal.NotifyContext(context.Background(),
		os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := uci.Load(configPath())
	if err != nil {
		logging.L.Error("fatal: cannot load config",
			"path", configPath(),
			"err", err,
		)
		os.Exit(1)
	}

	// Rebuild the logging chain around the loaded config. The old
	// sink from main is a stderr WriterSink with a no-op Close, so
	// dropping the reference to it leaks nothing.
	sink := pickSink()
	defer sink.Close()

	logging.Init(logging.Options{
		Sink:   sink,
		Debug:  *flagDebug || cfg.Debug,
		Format: pickFormat(cfg),
	})

	logging.L.Info("daemon starting",
		"config", configPath(),
		"socket", socketPath(),
		"version", buildVersion,
		"commit", buildCommit,
		"go", runtime.Version(),
	)
	logging.L.Info("config loaded",
		"path", configPath(),
		"lists", len(cfg.Lists),
		"debug", cfg.Debug,
		"auto_update", cfg.AutoUpdate,
		"update_interval_min", cfg.UpdateInterval,
		"timezone", cfg.Timezone,
		"tmp_dirs", cfg.TmpDirs,
		"output_dirs", cfg.OutputDirs,
		"config_dirs", cfg.ConfigDirs,
	)

	// Build the initial environment before anything else touches
	// the sandbox. If this fails, no partial state is created.
	env, err := buildEnvironment(cfg)
	if err != nil {
		logging.L.Error("fatal: cannot build environment", "err", err)
		os.Exit(1)
	}

	ring := store.New[audit.Entry]()

	orchestrator := orch.New(ctx, ring, env, 2)
	orchestrator.StartScheduler()

	state := newAppState(configPath(), cfg)

	// The App is the single dependency container every handler
	// module reads from. Fields are populated once, before any
	// module is installed; after this point, modules only read.
	a := &app.App{
		Store:  ring,
		Orch:   orchestrator,
		Config: state,
		Files:  state,

		ReloadFn: func() error {
			return reloadAll(configPath(), state, orchestrator)
		},
		ShutdownFn: stop,

		Build: app.BuildInfo{
			Version: buildVersion,
			Commit:  buildCommit,
			Date:    buildDate,
		},
		StartedAt: time.Now(),
	}

	// The panel carries the global policy. Each module may add a
	// command-level policy on top; both are consulted. For now,
	// the global policy allows everything — access control is
	// delegated to whatever the transport enforces (rpcd ACLs,
	// socket uid) and to per-command policies as they appear.
	pnl := wireframe.NewPanel(wireframe.AllowAllPolicy{})

	// Install modules. Order does not matter for correctness:
	// each Register is idempotent through a.Module, and module
	// dependencies (when they exist) pull each other in
	// transitively. The list below is the complete set of
	// top-level namespaces.
	meta.Register(pnl, a)
	daemon.Register(pnl, a)
	list.Register(pnl, a)
	group.Register(pnl, a)
	event.Register(pnl, a)

	logging.L.Info("modules installed",
		"modules", a.Modules(),
	)

	listener := socket.NewListener(socket.ListenerConfig{Path: socketPath()})
	if err := listener.Open(); err != nil {
		logging.L.Error("fatal: cannot open socket",
			"path", socketPath(),
			"err", err,
		)
		os.Exit(1)
	}
	defer listener.Close()

	srv := socket.NewServer(listener, socket.ServerOptions{})

	// Serve blocks until ctx is cancelled and every connection
	// drains. After it returns, no new requests can arrive, but
	// pipeline goroutines may still be running.
	if err := srv.Serve(ctx, pnl); err != nil {
		logging.L.Error("serve failed", "err", err)
		os.Exit(1)
	}

	// Drain in-flight pipeline runs before closing the sink. The
	// order matters: orchestrator.Wait blocks until every running
	// run has appended its final audit entry, and only then does
	// sink.Close stop accepting writes. If the order were
	// reversed, the last few entries would be written to a closed
	// syslog and lost.
	logging.L.Info("daemon draining orchestrator")
	orchestrator.Wait()
	logging.L.Info("daemon stopped")
}

// buildEnvironment assembles a fresh Environment from a config.
//
// On any failure the partially built resources are released and
// the original error is returned. This is the only place sandbox
// and scratch are constructed, so the reload path and the initial
// startup produce identical environments from identical configs.
func buildEnvironment(cfg *uci.Config) (*orch.Environment, error) {
	sb, err := sandbox.New(sandbox.Roots{
		Tmp:     cfg.TmpDirs,
		Output:  cfg.OutputDirs,
		Configs: cfg.ConfigDirs,
	})
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}

	if len(cfg.TmpDirs) == 0 {
		sb.Close()
		return nil, fmt.Errorf("no tmp directories configured")
	}

	scratch, err := pipeline.NewFirstRootScratch(cfg.TmpDirs[0])
	if err != nil {
		sb.Close()
		return nil, fmt.Errorf("scratch: %w", err)
	}

	return orch.NewEnvironment(cfg, sb, scratch), nil
}

// reloadAll re-reads the configuration, builds a fresh Environment,
// and swaps it into both the orchestrator and the panel's view.
//
// On any error, the previous state is preserved: the daemon
// continues running with the configuration it had before. The
// sandbox built here is closed by the orchestrator once the last
// pipeline run that acquired the previous environment has finished.
func reloadAll(path string, state *appState, o *orch.Orch) error {
	cfg, err := uci.Load(path)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	env, err := buildEnvironment(cfg)
	if err != nil {
		return err
	}

	// Two updates, both effectively atomic. The panel sees the
	// new config the moment it is stored; the orchestrator sees
	// the new environment the moment SetEnvironment returns.
	// Neither can fail after this point, so ordering here is a
	// matter of taste — the panel first means a panic inside
	// SetEnvironment would leave the panel on the old config.
	state.Store(cfg)
	o.SetEnvironment(env)

	return nil
}

// pickSink selects the logging destination.
func pickSink() logging.Sink {
    switch *flagLogFile {
    case "-":
        if *flagLogClear {
            logging.L.Warn("--clear ignored with --logfile=-")
        }
        sink, err := logging.NewSyslogSink("getmygeo", syslog.LOG_DAEMON)
        if err != nil {
            fmt.Fprintf(os.Stderr,
                "syslog unavailable: %v. Falling back to stderr.\n", err)
            return logging.NewStderrSink()
        }
        return sink

    case "stderr":
        if *flagLogClear {
            logging.L.Warn("--clear ignored with --logfile=stderr")
        }
        return logging.NewStderrSink()
    }

    flags := os.O_CREATE | os.O_WRONLY
    if *flagLogClear {
        flags |= os.O_TRUNC
    } else {
        flags |= os.O_APPEND
    }

    file, err := os.OpenFile(*flagLogFile, flags, 0644)
    if err != nil {
        fmt.Fprintf(os.Stderr,
            "cannot open %s: %v. Falling back to stderr.\n",
            *flagLogFile, err)
        return logging.NewStderrSink()
    }
    return logging.NewOwnedWriterSink(file)
}

// pickFormat selects the log format.
// Precedence: flag, then "text in debug, json otherwise".
func pickFormat(cfg *uci.Config) logging.Format {
	switch *flagFormat {
	case "text":
		return logging.FormatText
	case "json":
		return logging.FormatJSON
	}
	if cfg.Debug {
		return logging.FormatText
	}
	return logging.FormatJSON
}

// ─────────────────────────────────────────────────────────────────────────
//  call
// ─────────────────────────────────────────────────────────────────────────

// runCall sends one command to a running daemon.
//
// The command name is the first argument. Everything after it is
// parsed according to the command's payload description, which is
// derived from the same panel that the daemon uses. The CLI does
// not know what any command does — it knows only the metadata the
// panel exposes.
//
// Exit codes come from the registry; see Registry.Run for the
// full list.
func runCall(args []string) {
	registry := buildCLIRegistry()

	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()

	client := cli.New(socketPath(), nil)

	code := registry.Run(ctx, args, client.Call, os.Stdout, os.Stderr)
	os.Exit(code)
}

// buildCLIRegistry assembles a local panel with every module and
// turns it into a CLI registry.
//
// The App passed to Register is empty: modules read its fields
// only when their handlers run, and handlers do not run in the
// CLI process — the request is sent to the daemon over the
// socket. What the CLI needs from the modules is their metadata:
// tags, help strings, payload descriptions, aspect declarations.
// Those are captured during registration and do not depend on App
// being populated.
//
// The module list here must match the one in runDaemon. If a
// module is added to the daemon but not here, the CLI simply will
// not know about its tags; the daemon still accepts them when the
// tag is typed explicitly.
func buildCLIRegistry() *cli.Registry {
	pnl := wireframe.NewPanel(wireframe.AllowAllPolicy{})
	a := &app.App{}

	meta.Register(pnl, a)
	daemon.Register(pnl, a)
	list.Register(pnl, a)
	group.Register(pnl, a)
	event.Register(pnl, a)

	return cli.Build(pnl)
}

// ─────────────────────────────────────────────────────────────────────────
//  rpcd
// ─────────────────────────────────────────────────────────────────────────

// runRPCd speaks the rpcd executable-plugin protocol on
// stdin/stdout, proxying each call to the running daemon over its
// unix socket.
//
// The process exits with the code Serve returns: zero when a
// well-formed answer was produced, non-zero when the daemon could
// not be reached or the request could not be formed. See the rpcd
// package for the full contract.
func runRPCd() {
	args := flag.Args()[1:]
	os.Exit(rpcd.Serve(socketPath(), args))
}

// ─────────────────────────────────────────────────────────────────────────
//  check
// ─────────────────────────────────────────────────────────────────────────

// runCheck diagnoses configuration and environment.
//
// Deliberately does not touch the logging chain: check is an
// interactive command whose output goes to stdout for a human.
// Adding structured logs on top would add noise, not signal.
//
// The daemon.check RPC tag exposes a narrower version of the same
// information for programmatic callers; this command remains the
// right tool for deep diagnostics on a live system, because it can
// probe the filesystem without going through the sandbox.
func runCheck() {
	cfg, err := uci.Load(configPath())
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: FAIL: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("config:    OK (%s)\n", configPath())
	fmt.Printf("lists:     %d\n", len(cfg.Lists))
	fmt.Printf("auto:      update=%v on_boot=%v interval=%dm\n",
		cfg.AutoUpdate, cfg.UpdateOnBoot, cfg.UpdateInterval)
	fmt.Printf("timezone:  %s\n", cfg.Timezone)

	fmt.Println()
	fmt.Println("sandbox roots:")
	for _, r := range cfg.TmpDirs {
		fmt.Printf("  [tmp]     %s\n", r)
	}
	for _, r := range cfg.OutputDirs {
		fmt.Printf("  [output]  %s\n", r)
	}
	for _, r := range cfg.ConfigDirs {
		fmt.Printf("  [configs] %s\n", r)
	}

	fmt.Println()
	fmt.Println("sandbox write access:")
	for _, r := range cfg.AllowedRoots() {
		if err := probeWritable(r); err != nil {
			fmt.Printf("  FAIL  %-30s %v\n", r, err)
			continue
		}
		fmt.Printf("  OK    %s\n", r)
	}

	fmt.Println()
	fmt.Println("lists:")
	for i := range cfg.Lists {
		l := &cfg.Lists[i]
		state := "on "
		if !l.Enabled {
			state = "off"
		}
		when := fmt.Sprintf("%dm", l.Interval)
		if l.Interval == 0 {
			when = "default"
		}
		if l.At != "" {
			when = "at " + l.At + " " + l.Timezone
		}
		fmt.Printf("  [%s] %-16s type=%-6s out=%-5s every=%-20s -> %s\n",
			state, l.Name, l.Type, l.OutType, when, l.TargetPath(cfg))
	}
}

// probeWritable attempts to create and remove a file inside dir.
// Returns the error from the failed operation, or nil on success.
func probeWritable(dir string) error {
	probe := dir + "/.getmygeo_check"
	f, err := os.Create(probe)
	if err != nil {
		return err
	}
	f.Close()
	if err := os.Remove(probe); err != nil {
		return fmt.Errorf("cleanup: %w", err)
	}
	return nil
}

// ─────────────────────────────────────────────────────────────────────────
//  version
// ─────────────────────────────────────────────────────────────────────────

// runVersion prints build information.
func runVersion() {
	fmt.Printf("getmygeo %s\n", buildVersion)
	fmt.Printf("commit:  %s\n", buildCommit)
	fmt.Printf("built:   %s\n", buildDate)
	fmt.Printf("go:      %s %s/%s\n",
		runtime.Version(), runtime.GOOS, runtime.GOARCH)
}