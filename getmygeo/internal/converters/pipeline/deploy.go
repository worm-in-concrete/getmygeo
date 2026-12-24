package pipeline

import (
	"context"
	"fmt"

	"getmygeo/internal/logging"
	"getmygeo/internal/sandbox"
)

// deploy streams the converted file from the workspace into its
// final location without buffering the entire artifact in RAM.
//
// The final location is one of two categories:
//
//   - Output  for .dat, .plain, and .txt files that a VPN core reads;
//   - Configs for .srs files, which live in the core's config tree.
//
// The choice is derived from list.OutType. It is the deploy step's
// job, not the caller's: the caller supplies the list and the
// path, deploy figures out which sandbox category that path
// belongs to.
//
// The write is atomic: readers never see a partially written
// target file.
func deploy(ctx context.Context, req Request, srcPath, finalPath string) (int64, error) {
	list := req.List

	src, err := req.Sandbox.Open(sandbox.Tmp, srcPath)
	if err != nil {
		return 0, fmt.Errorf("deploy: open converted: %w", err)
	}
	defer src.Close()

	cat := targetCategory(list.OutType)

	size, err := req.Sandbox.WriteStreamAtomic(cat, finalPath, src)
	if err != nil {
		logging.L.ErrorContext(ctx, "deploy: write failed",
			"list", list.Name,
			"target", finalPath,
			"category", cat.String(),
			"err", err)
		return 0, fmt.Errorf("deploy: %w", err)
	}

	logging.L.InfoContext(ctx, "deploy: done",
		"list", list.Name,
		"target", finalPath,
		"category", cat.String(),
		"size", size)

	return size, nil
}

// targetCategory maps an output format to the sandbox category
// the resulting file belongs to.
func targetCategory(outType string) sandbox.Category {
	switch outType {
	case "srs":
		return sandbox.Configs
	default:
		return sandbox.Output
	}
}
