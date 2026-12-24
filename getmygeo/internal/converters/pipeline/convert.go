package pipeline

import (
	"context"
	"fmt"
	"path/filepath"

	"getmygeo/internal/converters/dat"
	"getmygeo/internal/logging"
	"getmygeo/internal/sandbox"
)

const convertedName = "converted.out"

// convert transforms the downloaded source into the format
// requested by the list.
//
// The transformation is driven by two facts: the source format
// (from sniffing) and the target format (list.OutType). When the
// two match, convert is a no-op and the source path is returned
// unchanged.
//
// Only plain-text sources are currently converted; .dat and .srs
// pass through. If list.OutType requests a format that cannot be
// produced from the source, an error is returned and the caller
// reports it in the convert phase.
func convert(ctx context.Context, req Request, srcPath, srcFmt, wsDir string) (string, error) {
	list := req.List
	outType := list.OutType

	if srcFmt == outType {
		logging.L.DebugContext(ctx, "convert: skipped, formats match",
			"list", list.Name, "format", outType)
		return srcPath, nil
	}

	tag := list.Tag
	if tag == "" {
		tag = list.Name
	}

	switch outType {
	case "dat":
		return convertToDat(ctx, req, srcPath, srcFmt, wsDir, tag)
	case "plain":
		return convertToPlain(ctx, req, srcPath, srcFmt, wsDir, tag)
	case "srs":
		return "", fmt.Errorf("convert: plain->srs not implemented yet")
	default:
		return "", fmt.Errorf("convert: unknown output_type %q", outType)
	}
}

// convertToDat produces a v2ray-compatible .dat file from a plain
// source. The source is parsed either as GeoIP (if list.Type says
// ip) or as Geosite (domain rules), then encoded.
func convertToDat(ctx context.Context, req Request, srcPath, srcFmt, wsDir, tag string) (string, error) {
	list := req.List
	if srcFmt != "plain" {
		return "", fmt.Errorf("convert: %s->dat not supported", srcFmt)
	}

	outPath := filepath.Join(wsDir, convertedName)

	if list.Type == "ip" {
		sections, err := dat.ParseGeoIPText(req.Sandbox, sandbox.Tmp, srcPath, tag)
		if err != nil {
			return "", fmt.Errorf("convert: parse geoip: %w", err)
		}
		if len(sections) == 0 {
			return "", fmt.Errorf("convert: parse geoip: no entries for list %q", list.Name)
		}
		if err := dat.EncodeGeoIPFile(sections, outPath, req.Sandbox); err != nil {
			return "", fmt.Errorf("convert: encode geoip: %w", err)
		}
		logging.L.InfoContext(ctx, "convert: geoip encoded",
			"list", list.Name, "tag", tag)
		return outPath, nil
	}

	sections, err := dat.ParseGeositeText(req.Sandbox, sandbox.Tmp, srcPath, tag)
	if err != nil {
		return "", fmt.Errorf("convert: parse geosite: %w", err)
	}
	if err := dat.EncodeGeositeFile(sections, outPath, req.Sandbox); err != nil {
		return "", fmt.Errorf("convert: encode geosite: %w", err)
	}
	logging.L.InfoContext(ctx, "convert: geosite encoded",
		"list", list.Name, "tag", tag)
	return outPath, nil
}

// convertToPlain extracts the tag payload from a .dat file and
// writes it as plain text. Useful for reverse-engineering and for
// feeding other tools that do not understand .dat.
func convertToPlain(ctx context.Context, req Request, srcPath, srcFmt, wsDir, tag string) (string, error) {
	if srcFmt != "dat" {
		return "", fmt.Errorf("convert: %s->plain not supported", srcFmt)
	}

	outPath := filepath.Join(wsDir, convertedName)

	// Read the source once. The decoders below take bytes, not
	// paths, so there is no need to stage an intermediate file
	// inside the workspace before parsing.
	data, err := req.Sandbox.ReadFile(sandbox.Tmp, srcPath)
	if err != nil {
		return "", fmt.Errorf("convert: read source: %w", err)
	}

	if req.List.Type == "ip" {
		sections, err := dat.DecodeGeoIPFile(data)
		if err != nil {
			return "", fmt.Errorf("convert: decode geoip: %w", err)
		}
		if err := dat.WriteGeoIPPlain(sections, outPath, tag, req.Sandbox); err != nil {
			return "", err
		}
	} else {
		sections, err := dat.DecodeGeositeFile(data)
		if err != nil {
			return "", fmt.Errorf("convert: decode geosite: %w", err)
		}
		if err := dat.WriteGeositePlain(sections, outPath, tag, req.Sandbox); err != nil {
			return "", err
		}
	}

	logging.L.InfoContext(ctx, "convert: plain written",
		"list", req.List.Name, "tag", tag)
	return outPath, nil
}