package pipeline

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"getmygeo/internal/canonical"
	"getmygeo/internal/converters/dat"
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
	case "srs":
		return "", canonical.Stats{}, false, fmt.Errorf("convert: plain->srs not implemented yet")
	default:
		return "", canonical.Stats{}, false, fmt.Errorf("convert: unknown output_type %q", outType)
	}
}

// convertToDat produces a v2ray-compatible .dat file from a plain source
// (or from a .dat source when canonical extraction/filtering is enabled).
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
	if srcFmt != "plain" && !(srcFmt == "dat" && hasCanonicalTransforms(list)) {
		return "", canonical.Stats{}, fmt.Errorf("convert: %s->dat not supported", srcFmt)
	}

	parsePath := srcPath
	var (
		stats    canonical.Stats
		hasStats bool
	)

	if srcFmt == "dat" {
		staged, err := stageCanonicalPlain(req, srcPath, srcFmt, wsDir, stagedCanonicalName)
		if err != nil {
			return "", canonical.Stats{}, err
		}
		parsePath = staged
	}

	if !alreadyProcessed && hasCanonicalTransforms(list) {
		opts, err := listCanonicalOptions(list)
		if err != nil {
			return "", canonical.Stats{}, fmt.Errorf("convert: %w", err)
		}
		filteredPath := filepath.Join(wsDir, "filtered.txt")
		st, err := processCanonicalFile(req.Sandbox, parsePath, filteredPath, opts)
		if err != nil {
			return "", st, fmt.Errorf("convert: canonical process: %w", err)
		}
		parsePath = filteredPath
		stats = st
		hasStats = true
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

// convertToPlain extracts a tag payload from .dat or runs canonical
// transforms on a plain-text source, writing plain text to outPath.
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

	if srcFmt != "dat" {
		return "", canonical.Stats{}, fmt.Errorf("convert: %s->plain not supported", srcFmt)
	}

	extractTag := effectiveSelectTag(req.List)
	needsTransform := !alreadyProcessed && hasCanonicalTransforms(req.List)

	data, err := req.Sandbox.ReadFile(sandbox.Tmp, srcPath)
	if err != nil {
		return "", canonical.Stats{}, fmt.Errorf("convert: read source: %w", err)
	}

	stagePath := outPath
	if needsTransform {
		stagePath = filepath.Join(wsDir, stagedCanonicalName)
	}

	var rawStats canonical.Stats
	if req.List.Type == "ip" {
		sections, err := dat.DecodeGeoIPFile(data)
		if err != nil {
			return "", canonical.Stats{}, fmt.Errorf("convert: decode geoip: %w", err)
		}
		if err := dat.WriteGeoIPPlain(sections, stagePath, extractTag, req.Sandbox); err != nil {
			return "", canonical.Stats{}, err
		}
		count := len(sections[strings.ToUpper(extractTag)])
		rawStats = canonical.Stats{Total: count, CIDRs: count}
	} else {
		sections, err := dat.DecodeGeositeFile(data)
		if err != nil {
			return "", canonical.Stats{}, fmt.Errorf("convert: decode geosite: %w", err)
		}
		if needsTransform {
			if err := dat.WriteGeositeCanonical(sections, stagePath, extractTag, req.Sandbox); err != nil {
				return "", canonical.Stats{}, err
			}
		} else {
			if err := dat.WriteGeositePlain(sections, stagePath, extractTag, req.Sandbox); err != nil {
				return "", canonical.Stats{}, err
			}
		}
		count := len(sections[strings.ToUpper(extractTag)])
		rawStats = canonical.Stats{Total: count, Domains: count}
	}

	if needsTransform {
		opts, err := listCanonicalOptions(req.List)
		if err != nil {
			return "", canonical.Stats{}, fmt.Errorf("convert: %w", err)
		}
		stats, err := processCanonicalFile(req.Sandbox, stagePath, outPath, opts)
		if err != nil {
			return "", stats, fmt.Errorf("convert: canonical process: %w", err)
		}
		logging.L.InfoContext(ctx, "convert: plain extracted and filtered",
			"list", req.List.Name, "tag", extractTag, "records", stats.Total)
		return outPath, stats, nil
	}

	logging.L.InfoContext(ctx, "convert: plain written",
		"list", req.List.Name, "tag", extractTag, "records", rawStats.Total)
	return outPath, rawStats, nil
}
