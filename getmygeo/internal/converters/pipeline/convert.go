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
	case "srs", "json", "dnsmasq", "nftables", "adblock", "mihomo":
		outPath, stats, err := convertViaCanonical(ctx, req, srcPath, srcFmt, wsDir, outType, alreadyProcessed)
		return outPath, stats, err == nil, err
	case "mrs":
		return "", canonical.Stats{}, false, mrs.ErrUnsupported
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
		st, err := processCanonicalFile(req.Sandbox, parsePath, filteredPath, opts)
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
	canonPath, canonStats, hasCanonStats, err := prepareCanonical(req, srcPath, srcFmt, wsDir, alreadyProcessed)
	if err != nil {
		return "", canonStats, err
	}

	outPath := filepath.Join(wsDir, convertedName)
	encStats, err := encodeFromCanonical(req, canonPath, outPath, outType)
	if err != nil {
		return "", encStats, fmt.Errorf("convert: %s: %w", outType, err)
	}

	// Prefer the encoder's emitted record count when it filtered rule kinds
	// (e.g. dnsmasq skipping CIDRs, nftables skipping domains).
	stats := encStats
	if hasCanonStats && stats.Total == 0 && canonStats.Total == 0 {
		stats = canonStats
	}

	logging.L.InfoContext(ctx, "convert: encoded",
		"list", req.List.Name,
		"src_format", srcFmt,
		"out_type", outType,
		"records", stats.Total)
	return outPath, stats, nil
}

func encodeFromCanonical(req Request, canonPath, outPath, outType string) (canonical.Stats, error) {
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
			st, err = srs.Encode(rc, pw, req.List.FormatVersion)
		case "json":
			st, err = textfmt.EncodeSingBoxJSON(rc, pw, req.List.FormatVersion)
		case "dnsmasq":
			st, err = textfmt.EncodeDnsmasq(rc, pw, textfmt.ParseDnsmasqTarget(req.List.FormatTarget))
		case "nftables":
			st, err = textfmt.EncodeNftables(rc, pw, req.List.FormatTarget)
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

	if list.Type == "ip" {
		sections, err := dat.ParseGeoIPText(req.Sandbox, sandbox.Tmp, parsePath, tag)
		if err != nil {
			return "", stats, fmt.Errorf("convert: parse geoip: %w", err)
		}
		if len(sections) == 0 {
			return "", stats, fmt.Errorf("convert: parse geoip: no entries for list %q", list.Name)
		}
		if !hasStats {
			count := len(sections[strings.ToUpper(tag)])
			stats = canonical.Stats{Total: count, CIDRs: count}
		}
		if err := dat.EncodeGeoIPFile(sections, outPath, req.Sandbox); err != nil {
			return "", stats, fmt.Errorf("convert: encode geoip: %w", err)
		}
		logging.L.InfoContext(ctx, "convert: geoip encoded",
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
		stats, err := processCanonicalFile(req.Sandbox, srcPath, outPath, opts)
		if err != nil {
			return "", stats, fmt.Errorf("convert: canonical process: %w", err)
		}
		logging.L.InfoContext(ctx, "convert: plain processed",
			"list", req.List.Name, "records", stats.Total)
		return outPath, stats, nil
	}

	needsTransform := !alreadyProcessed && hasCanonicalTransforms(req.List)

	// Keep legacy bare-domain WriteGeositePlain when decoding .dat without
	// Phase 3 canonical transforms.
	if srcFmt == "dat" && !needsTransform {
		extractTag := effectiveSelectTag(req.List)
		data, err := req.Sandbox.ReadFile(sandbox.Tmp, srcPath)
		if err != nil {
			return "", canonical.Stats{}, fmt.Errorf("convert: read source: %w", err)
		}
		var rawStats canonical.Stats
		if req.List.Type == "ip" {
			sections, err := dat.DecodeGeoIPFile(data)
			if err != nil {
				return "", canonical.Stats{}, fmt.Errorf("convert: decode geoip: %w", err)
			}
			if err := dat.WriteGeoIPPlain(sections, outPath, extractTag, req.Sandbox); err != nil {
				return "", canonical.Stats{}, err
			}
			count := len(sections[strings.ToUpper(extractTag)])
			rawStats = canonical.Stats{Total: count, CIDRs: count}
		} else {
			sections, err := dat.DecodeGeositeFile(data)
			if err != nil {
				return "", canonical.Stats{}, fmt.Errorf("convert: decode geosite: %w", err)
			}
			if err := dat.WriteGeositePlain(sections, outPath, extractTag, req.Sandbox); err != nil {
				return "", canonical.Stats{}, err
			}
			count := len(sections[strings.ToUpper(extractTag)])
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
	stats, err := processCanonicalFile(req.Sandbox, stagePath, outPath, opts)
	if err != nil {
		return "", stats, fmt.Errorf("convert: canonical process: %w", err)
	}
	logging.L.InfoContext(ctx, "convert: plain decoded and filtered",
		"list", req.List.Name, "src_format", srcFmt, "records", stats.Total)
	return outPath, stats, nil
}
