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
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"getmygeo/internal/converters/pipeline"
	"getmygeo/internal/logging"
	"getmygeo/internal/version"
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
	case "check-update":
		code = runCheckUpdate(ctx, args, os.Stdout, os.Stderr)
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
	fmt.Fprintln(os.Stderr, "  inspect      inspect .dat tags/rules or search rules across supported formats")
	fmt.Fprintln(os.Stderr, "  convert      fetch/convert/merge geo lists directly via pipeline")
	fmt.Fprintln(os.Stderr, "  fetch        download a URL to a file or stdout with size limit")
	fmt.Fprintln(os.Stderr, "  ping-proxy   check proxy TCP reachability and outbound HTTPS probe")
	fmt.Fprintln(os.Stderr, "  check-update check GitHub Releases for a newer version")
	fmt.Fprintln(os.Stderr, "  version      print build information")
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "Run 'getmygeo-cli <command> -h' for command flags.")
}

func runVersion(out io.Writer) int {
	fmt.Fprintf(out, "getmygeo-cli %s\n", buildVersion)
	fmt.Fprintf(out, "commit:  %s\n", buildCommit)
	fmt.Fprintf(out, "built:   %s\n", buildDate)
	fmt.Fprintf(out, "repo:    %s\n", version.RepoURL)
	fmt.Fprintf(out, "issues:  %s\n", version.IssuesURL)
	return 0
}

func runCheckUpdate(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check-update", flag.ContinueOnError)
	fs.SetOutput(stderr)
	proxyURL := fs.String("proxy", "", "optional outbound proxy URL")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var (
		client *http.Client
		err    error
	)
	if p := strings.TrimSpace(*proxyURL); p != "" {
		client, err = pipeline.NewProxyHTTPClient(p, version.DefaultTimeout)
		if err != nil {
			fmt.Fprintf(stderr, "getmygeo-cli check-update: proxy error: %v\n", err)
			return 1
		}
	} else {
		client = &http.Client{Timeout: version.DefaultTimeout}
	}
	info, err := version.CheckLatest(ctx, client, buildVersion)
	if err != nil {
		fmt.Fprintf(stderr, "getmygeo-cli check-update: %v\n", err)
		return 1
	}
	if *asJSON {
		if err := writeJSON(stdout, info); err != nil {
			fmt.Fprintf(stderr, "getmygeo-cli check-update: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprintf(stdout, "current: %s\n", info.Current)
	preTag := ""
	if info.IsPrerelease {
		preTag = " (pre-release)"
	}
	switch {
	case info.NoReleases:
		fmt.Fprintf(stdout, "status:  no releases published yet\n")
	case info.IsDev:
		fmt.Fprintf(stdout, "latest:  v%s%s\n", info.Latest, preTag)
		fmt.Fprintf(stdout, "status:  dev build\n")
	case info.UpdateAvailable && info.IsPrerelease:
		fmt.Fprintf(stdout, "latest:  v%s%s\n", info.Latest, preTag)
		fmt.Fprintf(stdout, "status:  update available (warning: pre-release build)\n")
	case info.UpdateAvailable:
		fmt.Fprintf(stdout, "latest:  v%s\n", info.Latest)
		fmt.Fprintf(stdout, "status:  update available\n")
	default:
		fmt.Fprintf(stdout, "latest:  v%s%s\n", info.Latest, preTag)
		fmt.Fprintf(stdout, "status:  up to date\n")
	}
	if info.ReleaseURL != "" {
		fmt.Fprintf(stdout, "release: %s\n", info.ReleaseURL)
	}
	fmt.Fprintf(stdout, "issues:  %s\n", info.IssuesURL)
	return 0
}

func writeJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
