package main

import (
	"bufio"
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"getmygeo/internal/converters/dat"
	"getmygeo/internal/converters/search"
)

type inspectSection struct {
	Tag    string `json:"tag"`
	Count  int    `json:"count"`
	Length int64  `json:"length"`
}

type inspectOutput struct {
	File       string           `json:"file"`
	Format     string           `json:"format"`
	SourceSize int64            `json:"source_size"`
	TotalTags  int              `json:"total_tags"`
	TotalRules int              `json:"total_rules"`
	Sections   []inspectSection `json:"sections"`
}

type inspectFindOutput struct {
	Query     string         `json:"query"`
	Mode      string         `json:"mode"`
	Files     int            `json:"files"`
	Truncated bool           `json:"truncated"`
	Matches   []search.Match `json:"matches"`
}

func runInspect(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	fs.SetOutput(stderr)

	fileFlag := fs.String("in", "", "path to file (positional args are also accepted; multiple files supported with --find)")
	formatFlag := fs.String("format", "auto", "format: auto | geosite | geoip | dat | srs | mrs | json | dnsmasq | nftables | adblock | mihomo | plain")
	tagFlag := fs.String("tag", "", "extract rules for one or more comma-separated tags from .dat")
	findFlag := fs.String("find", "", "search for a domain, IP, CIDR, substring, or regex across one or more files")
	modeFlag := fs.String("mode", "auto", "match mode for --find: auto | substring | exact | regex")
	canonicalFlag := fs.Bool("canonical", false, "emit canonical rule prefixes and @attr (geosite only)")
	searchFlag := fs.String("search", "", "case-insensitive substring filter for tag names")
	sortFlag := fs.String("sort", "tag", "sort order: tag | count | size")
	limitFlag := fs.Int("limit", 0, "max lines/matches to output (0 = unlimited for --tag, default 100 for --find)")
	jsonFlag := fs.Bool("json", false, "print output as JSON")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *limitFlag < 0 {
		fmt.Fprintln(stderr, "inspect: --limit must be >= 0")
		return 2
	}

	var targets []string
	if first := strings.TrimSpace(*fileFlag); first != "" {
		targets = append(targets, first)
	}
	for _, a := range fs.Args() {
		if s := strings.TrimSpace(a); s != "" {
			targets = append(targets, s)
		}
	}
	if len(targets) == 0 {
		fmt.Fprintln(stderr, "inspect: path to file is required")
		fs.Usage()
		return 2
	}

	findQuery := strings.TrimSpace(*findFlag)
	wantTag := strings.TrimSpace(*tagFlag)
	if findQuery != "" && wantTag != "" {
		fmt.Fprintln(stderr, "inspect: --tag and --find cannot be combined")
		return 2
	}
	if findQuery != "" {
		return runInspectFind(targets, *formatFlag, findQuery, *modeFlag, *limitFlag, *jsonFlag, stdout, stderr)
	}

	absPath, err := filepath.Abs(targets[0])
	if err != nil {
		fmt.Fprintf(stderr, "inspect: resolve path: %v\n", err)
		return 1
	}

	f, err := os.Open(absPath)
	if err != nil {
		fmt.Fprintf(stderr, "inspect: open %s: %v\n", absPath, err)
		return 1
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		fmt.Fprintf(stderr, "inspect: stat %s: %v\n", absPath, err)
		return 1
	}

	idx, err := search.BuildDatIndexAuto(f, absPath, info.Size(), info.ModTime().UnixNano(), strings.ToLower(strings.TrimSpace(*formatFlag)))
	if err != nil {
		fmt.Fprintf(stderr, "inspect: %v\n", err)
		return 1
	}

	if wantTag != "" {
		return writeInspectTag(f, idx, wantTag, *canonicalFlag, *limitFlag, *jsonFlag, stdout, stderr)
	}

	sections := aggregateSections(idx, *searchFlag, *sortFlag)
	totalRules := 0
	for _, s := range sections {
		totalRules += s.Count
	}

	if *jsonFlag {
		out := inspectOutput{
			File:       absPath,
			Format:     idx.Format,
			SourceSize: idx.SourceSize,
			TotalTags:  len(sections),
			TotalRules: totalRules,
			Sections:   sections,
		}
		if err := writeJSON(stdout, out); err != nil {
			fmt.Fprintf(stderr, "inspect: encode json: %v\n", err)
			return 1
		}
		return 0
	}

	fmt.Fprintf(stdout, "%s  format=%s  size=%d  tags=%d  rules=%d\n",
		absPath, idx.Format, idx.SourceSize, len(sections), totalRules)
	for _, s := range sections {
		fmt.Fprintf(stdout, "%-28s  %8d rules  %10d bytes\n", s.Tag, s.Count, s.Length)
	}
	return 0
}

func runInspectFind(
	targets []string,
	formatFlag, query, mode string,
	limit int,
	asJSON bool,
	stdout, stderr io.Writer,
) int {
	m, err := search.NewMatcher(query, mode)
	if err != nil {
		fmt.Fprintf(stderr, "inspect: %v\n", err)
		return 2
	}
	if limit == 0 {
		limit = search.DefaultLimit
	}
	if limit > search.MaxLimit {
		limit = search.MaxLimit
	}

	out := inspectFindOutput{
		Query:   m.Query(),
		Mode:    string(m.Mode()),
		Matches: make([]search.Match, 0),
	}

	for _, target := range targets {
		absPath, err := filepath.Abs(target)
		if err != nil {
			fmt.Fprintf(stderr, "inspect: resolve path: %v\n", err)
			return 1
		}

		fmtName := strings.ToLower(strings.TrimSpace(formatFlag))
		if fmtName == "" || fmtName == "auto" {
			fmtName = search.DetectFormat(absPath)
		}

		f, err := os.Open(absPath)
		if err != nil {
			fmt.Fprintf(stderr, "inspect: open %s: %v\n", absPath, err)
			return 1
		}

		remaining := limit - len(out.Matches)
		probeOnly := remaining <= 0
		reqLimit := remaining
		if probeOnly {
			reqLimit = 1
		}

		var (
			sub      []search.Match
			subTrunc bool
			serr     error
		)
		if fmtName == "dat" || fmtName == "geoip" || fmtName == "geosite" {
			info, stErr := f.Stat()
			if stErr != nil {
				_ = f.Close()
				fmt.Fprintf(stderr, "inspect: stat %s: %v\n", absPath, stErr)
				return 1
			}
			idx, ierr := search.BuildDatIndexAuto(f, absPath, info.Size(), info.ModTime().UnixNano(), fmtName)
			if ierr != nil {
				_ = f.Close()
				fmt.Fprintf(stderr, "inspect: %s: %v\n", absPath, ierr)
				return 1
			}
			sub, subTrunc, serr = search.SearchDat(context.Background(), f, idx, "", absPath, m, reqLimit)
		} else {
			sub, subTrunc, serr = search.SearchStream(context.Background(), f, fmtName, "", absPath, m, reqLimit)
		}
		_ = f.Close()
		if serr != nil {
			fmt.Fprintf(stderr, "inspect: search %s: %v\n", absPath, serr)
			return 1
		}

		out.Files++
		if probeOnly {
			if len(sub) > 0 || subTrunc {
				out.Truncated = true
				break
			}
			continue
		}
		out.Matches = append(out.Matches, sub...)
		if subTrunc {
			out.Truncated = true
			break
		}
	}

	if asJSON {
		if err := writeJSON(stdout, out); err != nil {
			fmt.Fprintf(stderr, "inspect: encode json: %v\n", err)
			return 1
		}
		return 0
	}

	fmt.Fprintf(stdout, "query=%q  mode=%s  files=%d  matches=%d",
		out.Query, out.Mode, out.Files, len(out.Matches))
	if out.Truncated {
		fmt.Fprint(stdout, "  truncated=true")
	}
	fmt.Fprintln(stdout)
	for _, match := range out.Matches {
		if match.Tag != "" {
			fmt.Fprintf(stdout, "%s [%s:%s]  %s\n", match.File, match.OutType, match.Tag, match.Rule)
		} else {
			fmt.Fprintf(stdout, "%s [%s]  %s\n", match.File, match.OutType, match.Rule)
		}
	}
	return 0
}

func aggregateSections(idx *dat.Index, searchStr, sortBy string) []inspectSection {
	merged := make(map[string]inspectSection, len(idx.Sections))
	for _, sec := range idx.Sections {
		tag := strings.ToUpper(strings.TrimSpace(sec.Tag))
		if tag == "" {
			continue
		}
		cur := merged[tag]
		cur.Tag = tag
		cur.Count += sec.Count
		cur.Length += sec.Length
		merged[tag] = cur
	}

	needle := strings.ToLower(strings.TrimSpace(searchStr))
	out := make([]inspectSection, 0, len(merged))
	for _, sec := range merged {
		if needle != "" && !strings.Contains(strings.ToLower(sec.Tag), needle) {
			continue
		}
		out = append(out, sec)
	}

	switch strings.ToLower(strings.TrimSpace(sortBy)) {
	case "count", "rules":
		sort.Slice(out, func(i, j int) bool {
			if out[i].Count != out[j].Count {
				return out[i].Count > out[j].Count
			}
			return out[i].Tag < out[j].Tag
		})
	case "size", "length", "bytes":
		sort.Slice(out, func(i, j int) bool {
			if out[i].Length != out[j].Length {
				return out[i].Length > out[j].Length
			}
			return out[i].Tag < out[j].Tag
		})
	default:
		sort.Slice(out, func(i, j int) bool {
			return out[i].Tag < out[j].Tag
		})
	}
	return out
}

func writeInspectTag(
	rs io.ReadSeeker,
	idx *dat.Index,
	wantTag string,
	canonical bool,
	limit int,
	asJSON bool,
	stdout, stderr io.Writer,
) int {
	if limit == 0 && !asJSON {
		var err error
		if idx.Format == "geoip" {
			_, err = dat.ExtractGeoIPPlainStream(rs, idx, wantTag, stdout)
		} else {
			_, err = dat.ExtractGeositeStream(rs, idx, wantTag, stdout, canonical)
		}
		if err != nil {
			fmt.Fprintf(stderr, "inspect: %v\n", err)
			return 1
		}
		return 0
	}

	// Stream via pipe so extraction stops once limit is reached without
	// buffering the entire section in memory.
	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		var err error
		if idx.Format == "geoip" {
			_, err = dat.ExtractGeoIPPlainStream(rs, idx, wantTag, pw)
		} else {
			_, err = dat.ExtractGeositeStream(rs, idx, wantTag, pw, canonical)
		}
		_ = pw.CloseWithError(err)
		errCh <- err
	}()

	lines := make([]string, 0)
	written := 0
	truncated := false
	br := bufio.NewReader(pr)
	bw := bufio.NewWriter(stdout)

	for {
		line, rerr := br.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := string(bytes.TrimRight(line, "\r\n"))
			if asJSON {
				if limit > 0 && len(lines) >= limit {
					truncated = true
					_ = pr.Close()
					break
				}
				lines = append(lines, trimmed)
				written++
			} else {
				_, _ = bw.WriteString(trimmed)
				_ = bw.WriteByte('\n')
				written++
				if limit > 0 && written >= limit {
					truncated = true
					_ = pr.Close()
					break
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			fmt.Fprintf(stderr, "inspect: read stream: %v\n", rerr)
			_ = pr.Close()
			<-errCh
			return 1
		}
	}

	extractErr := <-errCh
	if extractErr != nil && !truncated {
		fmt.Fprintf(stderr, "inspect: %v\n", extractErr)
		return 1
	}

	if asJSON {
		out := struct {
			Format    string   `json:"format"`
			Tag       string   `json:"tag"`
			Count     int      `json:"count"`
			Truncated bool     `json:"truncated"`
			Lines     []string `json:"lines"`
		}{
			Format:    idx.Format,
			Tag:       strings.Join(dat.ParseTagList(wantTag), ","),
			Count:     written,
			Truncated: truncated,
			Lines:     lines,
		}
		if err := writeJSON(stdout, out); err != nil {
			fmt.Fprintf(stderr, "inspect: encode json: %v\n", err)
			return 1
		}
		return 0
	}

	if err := bw.Flush(); err != nil {
		fmt.Fprintf(stderr, "inspect: flush output: %v\n", err)
		return 1
	}
	return 0
}
