package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"getmygeo/internal/canonical"
	"getmygeo/internal/converters/dat"
	"getmygeo/internal/converters/mrs"
	"getmygeo/internal/converters/srs"
	"getmygeo/internal/converters/textfmt"
	"getmygeo/internal/logging"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/state"
	"getmygeo/internal/uci"
)

const (
	stagedCanonicalName = "canonical.txt"
	mergedCanonicalName = "merged.txt"
)

// hasCanonicalTransforms reports whether the list configures any Phase 3
// canonical filtering, extraction, override, aggregation, or split step.
func hasCanonicalTransforms(list *uci.List) bool {
	if list == nil {
		return false
	}
	return len(list.AttrFilter) > 0 ||
		len(list.Include) > 0 ||
		len(list.Exclude) > 0 ||
		list.Aggregate ||
		list.SplitMode != "" ||
		len(list.Sources) > 0 ||
		list.SelectTag != ""
}

func effectiveTag(list *uci.List) string {
	if list.Tag != "" {
		return list.Tag
	}
	return list.Name
}

func effectiveSelectTag(list *uci.List) string {
	if list.SelectTag != "" {
		return list.SelectTag
	}
	return effectiveTag(list)
}

func listCanonicalOptions(list *uci.List) (canonical.Options, error) {
	af, err := canonical.ParseAttrFilter(list.AttrFilter)
	if err != nil {
		return canonical.Options{}, err
	}
	mode := canonical.ModeAll
	switch list.SplitMode {
	case "domain":
		mode = canonical.ModeDomain
	case "ip":
		mode = canonical.ModeIP
	case "":
	default:
		return canonical.Options{}, fmt.Errorf("invalid split_mode %q", list.SplitMode)
	}
	return canonical.Options{
		Mode:       mode,
		AttrFilter: af,
		Include:    list.Include,
		Exclude:    list.Exclude,
		Aggregate:  list.Aggregate,
	}, nil
}

// stageCanonicalPlain ensures srcPath is readable as canonical plain text.
// Plain sources are returned unchanged; .dat sources have effectiveSelectTag
// extracted into a workspace file with attributes preserved.
func stageCanonicalPlain(
	req Request,
	srcPath string,
	srcFmt string,
	wsDir string,
	outName string,
) (string, error) {
	if srcFmt == "plain" {
		return srcPath, nil
	}

	outPath := filepath.Join(wsDir, outName)

	switch srcFmt {
	case "dat":
		tag := effectiveSelectTag(req.List)
		idxPath := filepath.Join(wsDir, outName+".idx")
		if _, err := extractDatTagToSandbox(req.Sandbox, srcPath, outPath, idxPath, req.List.Type, tag, true); err != nil {
			return "", err
		}
		return outPath, nil

	case "srs":
		return streamDecodeToSandbox(req.Sandbox, srcPath, outPath, func(r io.Reader, w io.Writer) error {
			_, _, err := srs.Decode(r, w)
			return err
		})
	case "mrs":
		return streamDecodeToSandbox(req.Sandbox, srcPath, outPath, func(r io.Reader, w io.Writer) error {
			_, err := mrs.Decode(r, w)
			return err
		})
	case "json":
		return streamDecodeToSandbox(req.Sandbox, srcPath, outPath, func(r io.Reader, w io.Writer) error {
			_, err := textfmt.DecodeSingBoxJSON(r, w)
			return err
		})
	case "dnsmasq":
		return streamDecodeToSandbox(req.Sandbox, srcPath, outPath, func(r io.Reader, w io.Writer) error {
			_, err := textfmt.DecodeDnsmasq(r, w)
			return err
		})
	case "nftables":
		return streamDecodeToSandbox(req.Sandbox, srcPath, outPath, func(r io.Reader, w io.Writer) error {
			_, err := textfmt.DecodeNftables(r, w)
			return err
		})
	case "adblock":
		return streamDecodeToSandbox(req.Sandbox, srcPath, outPath, func(r io.Reader, w io.Writer) error {
			_, err := textfmt.DecodeAdBlock(r, w)
			return err
		})
	case "mihomo":
		return streamDecodeToSandbox(req.Sandbox, srcPath, outPath, func(r io.Reader, w io.Writer) error {
			_, err := textfmt.DecodeMihomoYAML(r, w)
			return err
		})
	default:
		return "", fmt.Errorf("unsupported source format %q", srcFmt)
	}
}

func streamDecodeToSandbox(
	sb *sandbox.Sandbox,
	srcPath string,
	outPath string,
	decode func(io.Reader, io.Writer) error,
) (string, error) {
	rc, err := sb.Open(sandbox.Tmp, srcPath)
	if err != nil {
		return "", err
	}
	defer rc.Close()

	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		derr := decode(rc, pw)
		_ = pw.CloseWithError(derr)
		errCh <- derr
	}()

	writeErr := sb.WriteStream(sandbox.Tmp, outPath, pr)
	_ = pr.Close()
	decErr := <-errCh
	if writeErr != nil {
		return "", writeErr
	}
	if decErr != nil {
		return "", decErr
	}
	return outPath, nil
}

// extractDatTagToSandbox builds a temporary section index inside
// sandbox.Tmp (within the run workspace so defer cleanup removes it),
// seeks directly to the requested tag, and streams decoded records to
// outPath with O(1) memory.
func extractDatTagToSandbox(
	sb *sandbox.Sandbox,
	srcPath string,
	outPath string,
	idxPath string,
	listType string,
	tag string,
	canonicalOut bool,
) (int, error) {
	format := "geosite"
	if listType == "ip" {
		format = "geoip"
	}

	info, err := sb.Stat(sandbox.Tmp, srcPath)
	if err != nil {
		return 0, fmt.Errorf("decode %s: stat: %w", format, err)
	}

	rs, err := sb.OpenReadSeek(sandbox.Tmp, srcPath)
	if err != nil {
		return 0, fmt.Errorf("decode %s: open: %w", format, err)
	}
	defer rs.Close()

	idx, err := dat.BuildIndex(rs, format, info.Size(), info.ModTime().UnixNano(), "")
	if err != nil {
		return 0, fmt.Errorf("decode %s: index: %w", format, err)
	}
	if err := dat.SaveIndex(sb, sandbox.Tmp, idxPath, idx); err != nil {
		return 0, fmt.Errorf("decode %s: save temp index: %w", format, err)
	}

	pr, pw := io.Pipe()
	type extRes struct {
		count int
		err   error
	}
	resCh := make(chan extRes, 1)
	go func() {
		var (
			n    int
			eerr error
		)
		if format == "geoip" {
			n, eerr = dat.ExtractGeoIPPlainStream(rs, idx, tag, pw)
		} else {
			n, eerr = dat.ExtractGeositeStream(rs, idx, tag, pw, canonicalOut)
		}
		_ = pw.CloseWithError(eerr)
		resCh <- extRes{count: n, err: eerr}
	}()

	writeErr := sb.WriteStream(sandbox.Tmp, outPath, pr)
	_ = pr.Close()
	er := <-resCh
	if writeErr != nil {
		return er.count, writeErr
	}
	if er.err != nil {
		return er.count, er.err
	}
	return er.count, nil
}

// mergeSources is a thin orchestrator wrapper over fetchURL and
// canonical.MergeStreams. It fetches all configured source URLs using
// the exact same proxy/header/retry/sandbox logic, converts binary .dat
// sources into canonical plain text with attributes intact, and streams
// them through one canonical merge pass into mergedCanonicalName.
func mergeSources(
	ctx context.Context,
	req Request,
	wsDir string,
) (mergedPath string, stats canonical.Stats, shaHex string, validators map[string]state.SourceValidator, notModified bool, err error) {
	urls := make([]string, 0, 1+len(req.List.Sources))
	if strings.TrimSpace(req.List.URL) != "" {
		urls = append(urls, req.List.URL)
	}
	for _, s := range req.List.Sources {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			urls = append(urls, trimmed)
		}
	}
	if len(urls) == 0 {
		return "", canonical.Stats{}, "", nil, false, fmt.Errorf("merge: list %q has no source URLs", req.List.Name)
	}

	opts, err := listCanonicalOptions(req.List)
	if err != nil {
		return "", canonical.Stats{}, "", nil, false, fmt.Errorf("merge: %w", err)
	}

	canCheck304 := !req.Force && req.Meta != nil && len(req.Meta.SourceValidators) > 0 && targetExists(req.Sandbox, req.List, req.Config)
	if canCheck304 {
		for _, rawURL := range urls {
			if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
				canCheck304 = false
				break
			}
			v, ok := req.Meta.SourceValidators[rawURL]
			if !ok || (v.ETag == "" && v.LastModified == "") {
				canCheck304 = false
				break
			}
		}
	}

	results := make([]fetchResult, len(urls))
	validators = make(map[string]state.SourceValidator, len(urls))
	anyModified := false
	var notModIdx []int

	for i, rawURL := range urls {
		srcName := fmt.Sprintf("source-%d.src", i+1)
		var valPtr *state.SourceValidator
		if canCheck304 {
			v := req.Meta.SourceValidators[rawURL]
			valPtr = &v
		}
		fr, ferr := fetchURLWithValidator(ctx, req, rawURL, wsDir, srcName, canCheck304, valPtr)
		if ferr != nil {
			return "", canonical.Stats{}, "", nil, false, fmt.Errorf("merge source %d: %w", i+1, ferr)
		}
		results[i] = fr
		if fr.notModified {
			notModIdx = append(notModIdx, i)
			validators[rawURL] = state.SourceValidator{
				ETag:         fr.etag,
				LastModified: fr.lastModified,
				SHA256:       req.Meta.SourceValidators[rawURL].SHA256,
			}
		} else {
			anyModified = true
			if fr.etag != "" || fr.lastModified != "" || fr.sha256 != "" {
				validators[rawURL] = state.SourceValidator{
					ETag:         fr.etag,
					LastModified: fr.lastModified,
					SHA256:       fr.sha256,
				}
			}
		}
	}

	if canCheck304 && !anyModified {
		return "", canonical.Stats{}, "", validators, true, nil
	}

	// If at least one source changed, re-fetch the 304 ones unconditionally
	// so we can merge complete bodies without persisting raw caches on disk.
	for _, i := range notModIdx {
		rawURL := urls[i]
		srcName := fmt.Sprintf("source-%d.src", i+1)
		fr, ferr := fetchURLWithValidator(ctx, req, rawURL, wsDir, srcName, false, nil)
		if ferr != nil {
			return "", canonical.Stats{}, "", nil, false, fmt.Errorf("merge source %d refetch: %w", i+1, ferr)
		}
		results[i] = fr
		if fr.etag != "" || fr.lastModified != "" || fr.sha256 != "" {
			validators[rawURL] = state.SourceValidator{
				ETag:         fr.etag,
				LastModified: fr.lastModified,
				SHA256:       fr.sha256,
			}
		}
	}

	var (
		readers []io.Reader
		closers []io.Closer
	)
	defer func() {
		for _, c := range closers {
			_ = c.Close()
		}
	}()

	for i, fr := range results {
		plainPath, serr := stageCanonicalPlain(req, fr.path, fr.format, wsDir, fmt.Sprintf("source-%d.txt", i+1))
		if serr != nil {
			return "", canonical.Stats{}, "", nil, false, fmt.Errorf("merge source %d: %w", i+1, serr)
		}
		rc, oerr := req.Sandbox.Open(sandbox.Tmp, plainPath)
		if oerr != nil {
			return "", canonical.Stats{}, "", nil, false, fmt.Errorf("merge source %d open: %w", i+1, oerr)
		}
		closers = append(closers, rc)
		readers = append(readers, rc)
	}

	mergedPath = filepath.Join(wsDir, mergedCanonicalName)
	stats, shaHex, err = streamMergeToSandbox(req, wsDir, mergedPath, readers, opts)
	if err != nil {
		return "", stats, "", nil, false, fmt.Errorf("merge: %w", err)
	}

	logging.L.InfoContext(ctx, "merge: complete",
		"list", req.List.Name,
		"sources", len(urls),
		"records", stats.Total,
		"domains", stats.Domains,
		"cidrs", stats.CIDRs,
		"dropped_attr", stats.DroppedByAttr,
		"dropped_exclude", stats.DroppedByExclude,
	)
	return mergedPath, stats, shaHex, validators, false, nil
}

// processCanonicalFile streams srcPath through canonical.MergeStreams
// (or canonical.ProcessChunked when Dedup/Aggregate is enabled) into
// outPath inside sandbox.Tmp with bounded memory.
func processCanonicalFile(
	req Request,
	wsDir string,
	srcPath string,
	outPath string,
	opts canonical.Options,
) (canonical.Stats, error) {
	rc, err := req.Sandbox.Open(sandbox.Tmp, srcPath)
	if err != nil {
		return canonical.Stats{}, err
	}
	defer rc.Close()

	stats, _, err := streamMergeToSandbox(req, wsDir, outPath, []io.Reader{rc}, opts)
	return stats, err
}

func streamMergeToSandbox(
	req Request,
	wsDir string,
	outPath string,
	readers []io.Reader,
	opts canonical.Options,
) (canonical.Stats, string, error) {
	pr, pw := io.Pipe()
	hasher := sha256.New()
	tee := io.TeeReader(pr, hasher)

	type mergeResult struct {
		stats canonical.Stats
		err   error
	}
	resCh := make(chan mergeResult, 1)
	go func() {
		var (
			st  canonical.Stats
			err error
		)
		if opts.Dedup || opts.Aggregate {
			st, err = canonical.ProcessChunked(readers, pw, canonical.ChunkOptions{
				Sandbox:       req.Sandbox,
				WorkDir:       wsDir,
				Budget:        req.Budget,
				ChunkMemBytes: int64(req.Config.ChunkMemMB) << 20,
				MaxTmpBytes:   int64(req.Config.MaxTmpMB) << 20,
				Mode:          opts.Mode,
				AttrFilter:    opts.AttrFilter,
				Include:       opts.Include,
				Exclude:       opts.Exclude,
				Dedup:         opts.Dedup,
				Aggregate:     opts.Aggregate,
				SkipBad:       opts.SkipBad,
			})
		} else {
			st, err = canonical.MergeStreams(readers, pw, opts)
		}
		_ = pw.CloseWithError(err)
		resCh <- mergeResult{stats: st, err: err}
	}()

	writeErr := req.Sandbox.WriteStream(sandbox.Tmp, outPath, tee)
	_ = pr.Close()
	mr := <-resCh
	if writeErr != nil {
		return mr.stats, "", writeErr
	}
	if mr.err != nil {
		return mr.stats, "", mr.err
	}
	return mr.stats, hex.EncodeToString(hasher.Sum(nil)), nil
}

// countPlainRecords counts valid canonical rules in a plain-text file
// using constant memory.
func countPlainRecords(sb *sandbox.Sandbox, path string) (canonical.Stats, error) {
	rc, err := sb.Open(sandbox.Tmp, path)
	if err != nil {
		return canonical.Stats{}, err
	}
	defer rc.Close()
	return canonical.ProcessStream(rc, io.Discard, canonical.Options{SkipBad: true})
}
