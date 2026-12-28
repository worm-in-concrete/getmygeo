// Command getmygeo-cli provides direct one-shot CLI tools for inspecting,
// converting, fetching, and checking proxies without the getmygeo daemon,
// broker, UNIX sockets, scheduler, hooks, or state persistence.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"getmygeo/internal/logging"
)

// Build metadata injected via -ldflags.
var (
	buildVersion = "dev"
	buildCommit  = "none"
	buildDate    = "unknown"
)

type stringListFlag []string

func (f *stringListFlag) String() string {
	return strings.Join(*f, ",")
}

func (f *stringListFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

func main() {
	debug := flag.Bool("debug", false, "enable debug logging on stderr")
	flag.Usage = usage
	flag.Parse()

	logging.Init(logging.Options{
		Sink:   logging.NewStderrSink(),
		Debug:  *debug,
		Format: logging.FormatText,
	})

	if flag.NArg() == 0 {
		usage()
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cmd := flag.Arg(0)
	args := flag.Args()[1:]

	var code int
	switch cmd {
	case "inspect":
		code = runInspect(args, os.Stdout, os.Stderr)
	case "convert":
		code = runConvert(ctx, args, os.Stdout, os.Stderr)
	case "fetch":
		code = runFetch(ctx, args, os.Stdout, os.Stderr)
	case "ping-proxy":
		code = runPingProxy(ctx, args, os.Stdout, os.Stderr)
	case "version":
		code = runVersion(os.Stdout)
	case "help", "-h", "--help":
		usage()
		code = 0
	default:
		fmt.Fprintf(os.Stderr, "getmygeo-cli: unknown command %q\n\n", cmd)
		usage()
		code = 2
	}
	os.Exit(code)
}

func usage() {
	fmt.Fprintln(os.Stderr, "Usage: getmygeo-cli [-debug] <command> [flags]")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Standalone one-shot tool (no daemon, sockets, hooks, or state.json):")
	fmt.Fprintln(os.Stderr, "  inspect      inspect tags or extract rules from a .dat file")
	fmt.Fprintln(os.Stderr, "  convert      fetch/convert/merge geo lists directly via pipeline")
	fmt.Fprintln(os.Stderr, "  fetch        download a URL to a file or stdout with size limit")
	fmt.Fprintln(os.Stderr, "  ping-proxy   check proxy TCP reachability and outbound HTTPS probe")
	fmt.Fprintln(os.Stderr, "  version      print build information")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Run 'getmygeo-cli <command> -h' for command flags.")
}

func runVersion(out io.Writer) int {
	fmt.Fprintf(out, "getmygeo-cli %s\n", buildVersion)
	fmt.Fprintf(out, "commit:  %s\n", buildCommit)
	fmt.Fprintf(out, "built:   %s\n", buildDate)
	return 0
}

func writeJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
