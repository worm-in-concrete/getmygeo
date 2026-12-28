package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"getmygeo/internal/canonical"
	"getmygeo/internal/converters/pipeline"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/uci"
)

type convertOutput struct {
	TargetPath   string `json:"target_path"`
	SourceFormat string `json:"source_format"`
	OutType      string `json:"out_type"`
	Size         int64  `json:"size"`
	RecordCount  int    `json:"record_count"`
	DurationMS   int64  `json:"duration_ms"`
}

func runConvert(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("convert", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		sources  stringListFlag
		attrs    stringListFlag
		includes stringListFlag
		excludes stringListFlag
		headers  stringListFlag
	)

	inFlag := fs.String("in", "", "source file path or HTTP(S)/file:// URL (can also be positional)")
	fs.Var(&sources, "source", "additional source file path or URL for merge (repeatable)")
	outFlag := fs.String("out", "", "output file path (required)")
	outType := fs.String("to", "", "output format: "+strings.Join(uci.ValidOutTypes, " | "))
	listType := fs.String("type", "domain", "list type: domain | ip")
	tagFlag := fs.String("tag", "", "section tag for .dat output")
	selectTag := fs.String("select-tag", "", "extract one tag from multi-tag .dat source")
	fs.Var(&attrs, "attr", "v2fly attribute predicate, e.g. @cn or @-ads (repeatable)")
	fs.Var(&includes, "include", "local canonical rule to append (repeatable)")
	fs.Var(&excludes, "exclude", "local canonical rule to exclude (repeatable)")
	aggregate := fs.Bool("aggregate", false, "merge adjacent/overlapping CIDRs and dedup domains")
	splitMode := fs.String("split-mode", "", "filter mixed list: domain | ip")
	formatVer := fs.Int("format-version", 0, "output format version (e.g. 1..3 for json/srs)")
	formatTarget := fs.String("format-target", "", "format target (dnsmasq upstream/set, nft set, mihomo behavior)")
	proxyFlag := fs.String("proxy", "", "HTTP/HTTPS/SOCKS5 proxy URL")
	userAgent := fs.String("user-agent", "", "custom User-Agent header")
	fs.Var(&headers, "header", "custom HTTP header 'Name: Value' (repeatable)")
	timeoutSec := fs.Int("timeout", uci.DefaultTimeoutSec, "HTTP request timeout in seconds")
	retries := fs.Int("retries", uci.DefaultRetries, "HTTP retry count for transient failures")
	maxDownMB := fs.Int("max-download-mb", uci.DefaultMaxDownloadMB, "max source download size in MiB")
	chunkMemMB := fs.Int("chunk-mem-mb", uci.DefaultChunkMemMB, "RAM budget for chunked sorting in MiB")
	maxTmpMB := fs.Int("max-tmp-mb", 0, "temp workspace limit in MiB (0 = unlimited)")
	tmpDirFlag := fs.String("tmp-dir", "", "scratch directory (default: OS temp dir)")
	jsonFlag := fs.Bool("json", false, "print result metadata as JSON")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	rawPrimary := strings.TrimSpace(*inFlag)
	if rawPrimary == "" && fs.NArg() > 0 {
		rawPrimary = strings.TrimSpace(fs.Arg(0))
	}
	rawOut := strings.TrimSpace(*outFlag)
	rawTo := strings.ToLower(strings.TrimSpace(*outType))
	rawType := strings.ToLower(strings.TrimSpace(*listType))

	if rawPrimary == "" && len(sources) == 0 {
		fmt.Fprintln(stderr, "convert: source path or URL is required (--in or positional arg)")
		fs.Usage()
		return 2
	}
	if rawOut == "" {
		fmt.Fprintln(stderr, "convert: --out is required")
		fs.Usage()
		return 2
	}
	if rawTo == "" {
		fmt.Fprintln(stderr, "convert: --to is required")
		fs.Usage()
		return 2
	}

	absOut, err := filepath.Abs(rawOut)
	if err != nil {
		fmt.Fprintf(stderr, "convert: resolve output path: %v\n", err)
		return 1
	}
	outDir := filepath.Dir(absOut)
	outBase := filepath.Base(absOut)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		fmt.Fprintf(stderr, "convert: create output dir: %v\n", err)
		return 1
	}

	// uci.List.TargetPath appends a default extension when Name lacks a dot.
	// Stage under a dotted filename in outDir and rename to preserve exact --out.
	targetName := outBase
	stagedExact := false
	if !strings.Contains(outBase, ".") {
		targetName = fmt.Sprintf(".%s.%d.getmygeo.tmp", outBase, os.Getpid())
		stagedExact = true
	}

	var inputDirs []string
	seenInput := make(map[string]struct{})
	addInputDir := func(dir string) {
		dir = filepath.Clean(dir)
		if _, ok := seenInput[dir]; ok {
			return
		}
		seenInput[dir] = struct{}{}
		inputDirs = append(inputDirs, dir)
	}

	normalizeSource := func(raw string) (string, error) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return "", fmt.Errorf("empty source")
		}
		lower := strings.ToLower(raw)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			return raw, nil
		}
		pathPart := raw
		if strings.HasPrefix(lower, "file://") {
			pathPart = raw[len("file://"):]
		}
		abs, aerr := filepath.Abs(pathPart)
		if aerr != nil {
			return "", aerr
		}
		addInputDir(filepath.Dir(abs))
		return "file://" + abs, nil
	}

	primaryURL := ""
	if rawPrimary != "" {
		primaryURL, err = normalizeSource(rawPrimary)
		if err != nil {
			fmt.Fprintf(stderr, "convert: invalid source %q: %v\n", rawPrimary, err)
			return 2
		}
	}

	var extraSources []string
	for _, s := range sources {
		ns, nerr := normalizeSource(s)
		if nerr != nil {
			fmt.Fprintf(stderr, "convert: invalid --source %q: %v\n", s, nerr)
			return 2
		}
		extraSources = append(extraSources, ns)
	}

	list := &uci.List{
		Name:          targetName,
		Enabled:       true,
		URL:           primaryURL,
		Sources:       extraSources,
		OutType:       rawTo,
		Path:          outDir,
		Type:          rawType,
		Tag:           defaultListTag(strings.TrimSpace(*tagFlag), outBase, stagedExact),
		Proxy:         strings.TrimSpace(*proxyFlag),
		UserAgent:     strings.TrimSpace(*userAgent),
		Headers:       []string(headers),
		SelectTag:     strings.TrimSpace(*selectTag),
		AttrFilter:    []string(attrs),
		Include:       []string(includes),
		Exclude:       []string(excludes),
		Aggregate:     *aggregate,
		SplitMode:     strings.ToLower(strings.TrimSpace(*splitMode)),
		FormatVersion: *formatVer,
		FormatTarget:  strings.TrimSpace(*formatTarget),
	}
	if err := uci.ValidateList(list); err != nil {
		fmt.Fprintf(stderr, "convert: invalid options: %v\n", err)
		return 2
	}

	tmpBase := strings.TrimSpace(*tmpDirFlag)
	var ownsTmp bool
	if tmpBase == "" {
		var terr error
		tmpBase, terr = os.MkdirTemp("", "getmygeo-cli-*")
		if terr != nil {
			fmt.Fprintf(stderr, "convert: create temp dir: %v\n", terr)
			return 1
		}
		ownsTmp = true
	} else {
		tmpBase, err = filepath.Abs(tmpBase)
		if err != nil {
			fmt.Fprintf(stderr, "convert: resolve tmp dir: %v\n", err)
			return 1
		}
		if err := os.MkdirAll(tmpBase, 0o700); err != nil {
			fmt.Fprintf(stderr, "convert: create tmp dir: %v\n", err)
			return 1
		}
	}
	if ownsTmp {
		defer os.RemoveAll(tmpBase)
	}

	if *timeoutSec <= 0 {
		*timeoutSec = uci.DefaultTimeoutSec
	}
	if *retries < 0 {
		*retries = 0
	}
	if *maxDownMB <= 0 {
		*maxDownMB = uci.DefaultMaxDownloadMB
	}
	if *chunkMemMB <= 0 {
		*chunkMemMB = uci.DefaultChunkMemMB
	}

	cfg := &uci.Config{
		TimeoutSec:    *timeoutSec,
		Retries:       *retries,
		MaxDownloadMB: *maxDownMB,
		ChunkMemMB:    *chunkMemMB,
		MaxTmpMB:      *maxTmpMB,
		TmpDirs:       []string{tmpBase},
		OutputDirs:    []string{outDir},
		ConfigDirs:    []string{outDir},
		InputDirs:     inputDirs,
	}

	sb, err := sandbox.New(sandbox.Roots{
		Tmp:     cfg.TmpDirs,
		Output:  cfg.OutputDirs,
		Configs: cfg.ConfigDirs,
		Input:   cfg.InputDirs,
	})
	if err != nil {
		fmt.Fprintf(stderr, "convert: init workspace sandbox: %v\n", err)
		return 1
	}
	defer sb.Close()

	scratch, err := pipeline.NewFirstRootScratch(tmpBase)
	if err != nil {
		fmt.Fprintf(stderr, "convert: init scratch: %v\n", err)
		return 1
	}

	runCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		t := time.Duration(*timeoutSec)*time.Second + 30*time.Second
		if t < 5*time.Minute {
			t = 5 * time.Minute
		}
		runCtx, cancel = context.WithTimeout(ctx, t)
		defer cancel()
	}

	res, err := pipeline.Process(runCtx, pipeline.Request{
		List:    list,
		Config:  cfg,
		Sandbox: sb,
		Scratch: scratch,
		Budget:  canonical.NewMemoryBudget(int64(*chunkMemMB) * 1024 * 1024),
		Force:   true,
	})
	if err != nil {
		if stagedExact {
			_ = os.Remove(filepath.Join(outDir, targetName))
		}
		fmt.Fprintf(stderr, "convert: %v\n", err)
		return 1
	}

	finalPath := res.TargetPath
	if stagedExact {
		if rerr := os.Rename(res.TargetPath, absOut); rerr != nil {
			_ = os.Remove(res.TargetPath)
			fmt.Fprintf(stderr, "convert: rename output: %v\n", rerr)
			return 1
		}
		finalPath = absOut
	}

	if *jsonFlag {
		out := convertOutput{
			TargetPath:   finalPath,
			SourceFormat: res.SourceFormat,
			OutType:      rawTo,
			Size:         res.Size,
			RecordCount:  res.RecordCount,
			DurationMS:   res.Duration.Milliseconds(),
		}
		if err := writeJSON(stdout, out); err != nil {
			fmt.Fprintf(stderr, "convert: encode json: %v\n", err)
			return 1
		}
		return 0
	}

	fmt.Fprintf(stdout, "%s  format=%s->%s  size=%d  records=%d  duration=%s\n",
		finalPath, res.SourceFormat, rawTo, res.Size, res.RecordCount, res.Duration.Round(time.Millisecond))
	return 0
}

func defaultListTag(explicitTag, outBase string, stagedExact bool) string {
	if explicitTag != "" {
		return explicitTag
	}
	if stagedExact {
		return outBase
	}
	return ""
}
