package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"getmygeo/internal/converters/dat"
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

func runInspect(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	fs.SetOutput(stderr)

	fileFlag := fs.String("in", "", "path to .dat file (can also be passed as positional arg)")
	formatFlag := fs.String("format", "auto", "format: auto | geosite | geoip")
	tagFlag := fs.String("tag", "", "extract rules for a single tag instead of listing tags")
	canonicalFlag := fs.Bool("canonical", false, "emit canonical rule prefixes and @attr (geosite only)")
	searchFlag := fs.String("search", "", "case-insensitive substring filter for tag names")
	sortFlag := fs.String("sort", "tag", "sort order: tag | count | size")
	limitFlag := fs.Int("limit", 0, "max lines to output when --tag is set (0 = unlimited)")
	jsonFlag := fs.Bool("json", false, "print output as JSON")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	target := strings.TrimSpace(*fileFlag)
	if target == "" && fs.NArg() > 0 {
		target = fs.Arg(0)
	}
	if target == "" {
		fmt.Fprintln(stderr, "inspect: path to .dat file is required")
		fs.Usage()
		return 2
	}
	if *limitFlag < 0 {
		fmt.Fprintln(stderr, "inspect: --limit must be >= 0")
		return 2
	}

	absPath, err := filepath.Abs(target)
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

	idx, err := buildDatIndexAuto(f, absPath, info.Size(), info.ModTime().UnixNano(), strings.ToLower(strings.TrimSpace(*formatFlag)))
	if err != nil {
		fmt.Fprintf(stderr, "inspect: %v\n", err)
		return 1
	}

	if wantTag := strings.TrimSpace(*tagFlag); wantTag != "" {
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

func buildDatIndexAuto(rs io.ReadSeeker, path string, size, mtime int64, format string) (*dat.Index, error) {
	switch format {
	case "geosite", "geoip":
		return dat.BuildIndex(rs, format, size, mtime, "")
	case "", "auto":
		base := strings.ToLower(filepath.Base(path))
		candidates := []string{"geosite", "geoip"}
		if strings.Contains(base, "geoip") {
			candidates = []string{"geoip", "geosite"}
		}
		var lastErr error
		for _, cand := range candidates {
			if _, err := rs.Seek(0, io.SeekStart); err != nil {
				return nil, err
			}
			idx, err := dat.BuildIndex(rs, cand, size, mtime, "")
			if err == nil && len(idx.Sections) > 0 {
				return idx, nil
			}
			if err != nil {
				lastErr = err
			}
		}
		if lastErr != nil {
			return nil, fmt.Errorf("auto-detect failed: %w", lastErr)
		}
		return dat.BuildIndex(rs, candidates[0], size, mtime, "")
	default:
		return nil, fmt.Errorf("unsupported format %q (want auto, geosite, or geoip)", format)
	}
}

func aggregateSections(idx *dat.Index, search, sortBy string) []inspectSection {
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

	needle := strings.ToLower(strings.TrimSpace(search))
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
			Tag:       strings.ToUpper(wantTag),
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
