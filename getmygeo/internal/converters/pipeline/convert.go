package pipeline

import (
	"context"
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
)

const convertedName = "converted.out"

// convert transforms the downloaded (or already merged) source into the
// format requested by the list, returning the staged output path and
// canonical record statistics for sanity checks and metadata.
func convert(
	ctx context.Context,
	req Request,
	srcPath string,
	srcFmt string,
	wsDir string,
	alreadyProcessed bool,
) (string, canonical.Stats, bool, error) {
	list := req.List
	outType := list.OutType
	needsTransform := !alreadyProcessed && hasCanonicalTransforms(list)

	if srcFmt == outType && !needsTransform {
		logging.L.DebugContext(ctx, "convert: skipped, formats match",
			"list", list.Name, "format", outType)
		if outType == "plain" && !alreadyProcessed {
			stats, err := countPlainRecords(req.Sandbox, srcPath)
			if err != nil {
				return "", canonical.Stats{}, false, fmt.Errorf("convert: count plain: %w", err)
			}
			return srcPath, stats, true, nil
		}
		return srcPath, canonical.Stats{}, false, nil
	}

	tag := effectiveTag(list)

	switch outType {
	case "dat":
		outPath, stats, err := convertToDat(ctx, req, srcPath, srcFmt, wsDir, tag, alreadyProcessed)
		return outPath, stats, err == nil, err
	case "plain":
		outPath, stats, err := convertToPlain(ctx, req, srcPath, srcFmt, wsDir, alreadyProcessed)
		return outPath, stats, err == nil, err
	case "srs", "mrs", "json", "dnsmasq", "nftables", "adblock", "mihomo":
		outPath, stats, err := convertViaCanonical(ctx, req, srcPath, srcFmt, wsDir, outType, alreadyProcessed)
		return outPath, stats, err == nil, err
	default:
		return "", canonical.Stats{}, false, fmt.Errorf("convert: unknown output_type %q", outType)
	}
}

// prepareCanonical stages any non-plain input as canonical plain text and
// applies per-list filters/overrides/aggregation/split when not already
// processed by mergeSources.
func prepareCanonical(
	req Request,
	srcPath string,
	srcFmt string,
	wsDir string,
	alreadyProcessed bool,
) (string, canonical.Stats, bool, error) {
	parsePath := srcPath
	if srcFmt != "plain" {
		staged, err := stageCanonicalPlain(req, srcPath, srcFmt, wsDir, stagedCanonicalName)
		if err != nil {
			return "", canonical.Stats{}, false, err
		}
		parsePath = staged
	}

	if !alreadyProcessed && hasCanonicalTransforms(req.List) {
		opts, err := listCanonicalOptions(req.List)
		if err != nil {
			return "", canonical.Stats{}, false, fmt.Errorf("convert: %w", err)
		}
		filteredPath := filepath.Join(wsDir, "filtered.txt")
		st, err := processCanonicalFile(req, wsDir, parsePath, filteredPath, opts)
		if err != nil {
			return "", st, false, fmt.Errorf("convert: canonical process: %w", err)
		}
		return filteredPath, st, true, nil
	}
	return parsePath, canonical.Stats{}, false, nil
}

// convertViaCanonical converts any supported input format into a Phase 4
// target format (srs, sing-box json, dnsmasq, nftables, adblock, mihomo)
// through the canonical plain-text pipeline.
func convertViaCanonical(
	ctx context.Context,
	req Request,
	srcPath string,
	srcFmt string,
	wsDir string,
	outType string,
	alreadyProcessed bool,
) (string, canonical.Stats, error) {
	canonPath, canonStats, _, err := prepareCanonical(req, srcPath, srcFmt, wsDir, alreadyProcessed)
	if err != nil {
		return "", canonStats, err
	}

	outPath := filepath.Join(wsDir, convertedName)
	stats, err := encodeFromCanonical(req, wsDir, canonPath, outPath, outType, alreadyProcessed)
	if err != nil {
		return "", stats, fmt.Errorf("convert: %s: %w", outType, err)
	}

	logging.L.InfoContext(ctx, "convert: encoded",
		"list", req.List.Name,
		"src_format", srcFmt,
		"out_type", outType,
		"records", stats.Total)
	return outPath, stats, nil
}

func encodeFromCanonical(req Request, wsDir, canonPath, outPath, outType string, alreadyProcessed bool) (canonical.Stats, error) {
	chunkMemBytes := int64(req.Config.ChunkMemMB) << 20
	maxTmpBytes := int64(req.Config.MaxTmpMB) << 20

	// nftables streams <name>_v4 then <name>_v6 in O(1) RAM when fed
	// sorted and aggregated CIDRs.
	if outType == "nftables" && (!alreadyProcessed || !req.List.Aggregate) {
		sortedPath := filepath.Join(wsDir, "nft-sorted.txt")
		defer func() { _ = req.Sandbox.Remove(sandbox.Tmp, sortedPath) }()
		if _, err := processCanonicalFile(req, wsDir, canonPath, sortedPath, canonical.Options{
			Mode:      canonical.ModeIP,
			Aggregate: true,
			SkipBad:   true,
		}); err != nil {
			return canonical.Stats{}, err
		}
		canonPath = sortedPath
	}

	rc, err := req.Sandbox.Open(sandbox.Tmp, canonPath)
	if err != nil {
		return canonical.Stats{}, err
	}
	defer rc.Close()

	pr, pw := io.Pipe()
	type encRes struct {
		stats canonical.Stats
		err   error
	}
	resCh := make(chan encRes, 1)

	go func() {
		var (
			st  canonical.Stats
			err error
		)
		switch outType {
		case "srs":
			st, err = srs.EncodeStream(req.Sandbox, wsDir, rc, pw, req.List.FormatVersion, req.Budget, chunkMemBytes, maxTmpBytes)
		case "mrs":
			behavior := req.List.FormatTarget
			if behavior == "" && req.List.Type == "ip" {
				behavior = "ipcidr"
			}
			st, err = mrs.Encode(rc, pw, behavior)
		case "json":
			st, err = textfmt.EncodeSingBoxJSONStream(req.Sandbox, wsDir, rc, pw, req.List.FormatVersion)
		case "dnsmasq":
			st, err = textfmt.EncodeDnsmasq(rc, pw, textfmt.ParseDnsmasqTarget(req.List.FormatTarget))
		case "nftables":
			st, err = textfmt.EncodeNftablesFromSorted(rc, pw, req.List.FormatTarget)
		case "adblock":
			st, err = textfmt.EncodeAdBlock(rc, pw)
		case "mihomo":
			behavior := req.List.FormatTarget
			if behavior == "" && req.List.Type == "ip" {
				behavior = "ipcidr"
			}
			st, err = textfmt.EncodeMihomoYAML(rc, pw, behavior)
		default:
			err = fmt.Errorf("unsupported target format %q", outType)
		}
		_ = pw.CloseWithError(err)
		resCh <- encRes{stats: st, err: err}
	}()

	writeErr := req.Sandbox.WriteStream(sandbox.Tmp, outPath, pr)
	_ = pr.Close()
	er := <-resCh
	if writeErr != nil {
		return er.stats, writeErr
	}
	return er.stats, er.err
}

// convertToDat produces a v2ray-compatible .dat file from canonical plain
// text (decoding non-plain inputs first when needed).
func convertToDat(
	ctx context.Context,
	req Request,
	srcPath string,
	srcFmt string,
	wsDir string,
	tag string,
	alreadyProcessed bool,
) (string, canonical.Stats, error) {
	list := req.List
	parsePath, stats, hasStats, err := prepareCanonical(req, srcPath, srcFmt, wsDir, alreadyProcessed)
	if err != nil {
		return "", stats, err
	}

	outPath := filepath.Join(wsDir, convertedName)

	maxTmpBytes := int64(req.Config.MaxTmpMB) << 20

	if list.Type == "ip" {
		if !alreadyProcessed {
			sortedPath := filepath.Join(wsDir, "geoip-sorted.txt")
			defer func() { _ = req.Sandbox.Remove(sandbox.Tmp, sortedPath) }()
			st, serr := processCanonicalFile(req, wsDir, parsePath, sortedPath, canonical.Options{
				Mode:      canonical.ModeIP,
				Dedup:     true,
				Aggregate: list.Aggregate,
			})
			if serr != nil {
				return "", stats, fmt.Errorf("convert: geoip sort/dedup: %w", serr)
			}
			parsePath = sortedPath
			stats = st
			hasStats = true
		}
		rc, oerr := req.Sandbox.Open(sandbox.Tmp, parsePath)
		if oerr != nil {
			return "", stats, fmt.Errorf("convert: open geoip source: %w", oerr)
		}
		count, err := dat.EncodeGeoIPStream(req.Sandbox, wsDir, rc, outPath, tag, maxTmpBytes)
		_ = rc.Close()
		if err != nil {
			return "", stats, fmt.Errorf("convert: encode geoip: %w", err)
		}
		if !hasStats {
			stats = canonical.Stats{Total: count, CIDRs: count}
		}
		logging.L.InfoContext(ctx, "convert: geoip encoded",
			"list", list.Name, "tag", tag, "records", stats.Total)
		return outPath, stats, nil
	}

	hasDir, err := dat.HasGeositeDirectives(req.Sandbox, sandbox.Tmp, parsePath)
	if err != nil {
		return "", stats, fmt.Errorf("convert: scan geosite directives: %w", err)
	}
	if !hasDir {
		if !alreadyProcessed {
			sortedPath := filepath.Join(wsDir, "geosite-sorted.txt")
			defer func() { _ = req.Sandbox.Remove(sandbox.Tmp, sortedPath) }()
			st, serr := processCanonicalFile(req, wsDir, parsePath, sortedPath, canonical.Options{
				Mode:  canonical.ModeDomain,
				Dedup: true,
			})
			if serr != nil {
				return "", stats, fmt.Errorf("convert: geosite sort/dedup: %w", serr)
			}
			parsePath = sortedPath
			stats = st
			hasStats = true
		}
		rc, oerr := req.Sandbox.Open(sandbox.Tmp, parsePath)
		if oerr != nil {
			return "", stats, fmt.Errorf("convert: open geosite source: %w", oerr)
		}
		count, err := dat.EncodeGeositeStream(req.Sandbox, wsDir, rc, outPath, tag, maxTmpBytes)
		_ = rc.Close()
		if err != nil {
			return "", stats, fmt.Errorf("convert: encode geosite: %w", err)
		}
		if !hasStats {
			stats = canonical.Stats{Total: count, Domains: count}
		}
		logging.L.InfoContext(ctx, "convert: geosite encoded",
			"list", list.Name, "tag", tag, "records", stats.Total)
		return outPath, stats, nil
	}

	sections, err := dat.ParseGeositeText(req.Sandbox, sandbox.Tmp, parsePath, tag)
	if err != nil {
		return "", stats, fmt.Errorf("convert: parse geosite: %w", err)
	}
	if !hasStats {
		count := len(sections[strings.ToUpper(tag)])
		stats = canonical.Stats{Total: count, Domains: count}
	}
	if err := dat.EncodeGeositeFile(sections, outPath, req.Sandbox); err != nil {
		return "", stats, fmt.Errorf("convert: encode geosite: %w", err)
	}
	logging.L.InfoContext(ctx, "convert: geosite encoded",
		"list", list.Name, "tag", tag, "records", stats.Total)
	return outPath, stats, nil
}

// convertToPlain extracts or decodes any supported source format into
// plain text and applies canonical transforms when configured.
func convertToPlain(
	ctx context.Context,
	req Request,
	srcPath string,
	srcFmt string,
	wsDir string,
	alreadyProcessed bool,
) (string, canonical.Stats, error) {
	outPath := filepath.Join(wsDir, convertedName)

	if srcFmt == "plain" {
		if alreadyProcessed {
			return srcPath, canonical.Stats{}, nil
		}
		opts, err := listCanonicalOptions(req.List)
		if err != nil {
			return "", canonical.Stats{}, fmt.Errorf("convert: %w", err)
		}
		stats, err := processCanonicalFile(req, wsDir, srcPath, outPath, opts)
		if err != nil {
			return "", stats, fmt.Errorf("convert: canonical process: %w", err)
		}
		logging.L.InfoContext(ctx, "convert: plain processed",
			"list", req.List.Name, "records", stats.Total)
		return outPath, stats, nil
	}

	needsTransform := !alreadyProcessed && hasCanonicalTransforms(req.List)

	// Stream legacy bare-domain / CIDR extraction via a temporary .idx
	// in sandbox.Tmp so large .dat files are never loaded whole into RAM.
	if srcFmt == "dat" && !needsTransform {
		extractTag := effectiveSelectTag(req.List)
		idxPath := filepath.Join(wsDir, "extract.idx")
		count, err := extractDatTagToSandbox(req.Sandbox, srcPath, outPath, idxPath, req.List.Type, extractTag, false)
		if err != nil {
			return "", canonical.Stats{}, err
		}
		var rawStats canonical.Stats
		if req.List.Type == "ip" {
			rawStats = canonical.Stats{Total: count, CIDRs: count}
		} else {
			rawStats = canonical.Stats{Total: count, Domains: count}
		}
		logging.L.InfoContext(ctx, "convert: plain written",
			"list", req.List.Name, "tag", extractTag, "records", rawStats.Total)
		return outPath, rawStats, nil
	}

	stagePath, err := stageCanonicalPlain(req, srcPath, srcFmt, wsDir, stagedCanonicalName)
	if err != nil {
		return "", canonical.Stats{}, fmt.Errorf("convert: decode %s: %w", srcFmt, err)
	}
	if !needsTransform {
		stats, err := countPlainRecords(req.Sandbox, stagePath)
		if err != nil {
			return "", canonical.Stats{}, fmt.Errorf("convert: count plain: %w", err)
		}
		return stagePath, stats, nil
	}

	opts, err := listCanonicalOptions(req.List)
	if err != nil {
		return "", canonical.Stats{}, fmt.Errorf("convert: %w", err)
	}
	stats, err := processCanonicalFile(req, wsDir, stagePath, outPath, opts)
	if err != nil {
		return "", stats, fmt.Errorf("convert: canonical process: %w", err)
	}
	logging.L.InfoContext(ctx, "convert: plain decoded and filtered",
		"list", req.List.Name, "src_format", srcFmt, "records", stats.Total)
	return outPath, stats, nil
}
