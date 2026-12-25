// Package pipeline implements the update process for one list:
// download the source, convert it to the target format, and
// atomically place the result where the VPN core will find it.
//
// A pipeline run is composed of three phases, executed in order:
//
//	download  — fetch the source URL into the workspace
//	convert   — transform the downloaded bytes into the target format
//	deploy    — atomically move the converted file into place
//
// Each phase may be skipped or short-circuited: if the source
// format already matches the target, convert is a no-op; if the
// download fails, the later phases never run. The orchestrator
// observes phase transitions through the Progress callback and
// records them in the audit ring.
//
// The pipeline does not know about the store, the panel, or the
// daemon. It receives a Request, uses the sandbox and scratch
// provided in it, and returns a Result. Side effects outside the
// filesystem (audit entries, notifications) are the caller's
// responsibility.
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"getmygeo/internal/canonical"
	"getmygeo/internal/logging"
	"getmygeo/internal/sandbox"
	"getmygeo/internal/state"
	"getmygeo/internal/uci"
)

// Phase names used in Progress callbacks and audit entries.
const (
	PhaseDownload = "download"
	PhaseConvert  = "convert"
	PhaseDeploy   = "deploy"
)

// State names used in Progress callbacks.
const (
	StateRunning = "running"
	StateSuccess = "success"
	StateError   = "error"
)

// Phase describes one observable moment in a pipeline run.
type Phase struct {
	Name  string // PhaseDownload | PhaseConvert | PhaseDeploy
	State string // StateRunning | StateSuccess | StateError
	Msg   string // optional human-readable detail
}

// ProgressFunc is called for every phase transition. It must not
// block: the pipeline calls it inline on the request goroutine.
// A nil ProgressFunc is allowed and disables callbacks.
type ProgressFunc func(Phase)

// Request carries everything one pipeline run needs.
//
// List, Config, and Meta are read-only; the pipeline never mutates them.
// Sandbox and Scratch are shared across concurrent runs and are safe
// for concurrent use. Progress is optional.
type Request struct {
	List     *uci.List
	Config   *uci.Config
	Sandbox  *sandbox.Sandbox
	Scratch  Scratch
	Budget   *canonical.MemoryBudget
	Force    bool
	Meta     *state.Entry
	Progress ProgressFunc
}

// Result reports what the pipeline produced.
type Result struct {
	// TargetPath is the absolute path where the compiled file now
	// lives. Same as List.TargetPath(cfg).
	TargetPath string

	// Size is the size in bytes of the deployed file.
	Size int64

	// SourceFormat is what sniffing decided the downloaded source
	// was: "plain", "dat", "srs", "json".
	SourceFormat string

	// Duration is the wall time of the whole run.
	Duration time.Duration

	// Skipped is true when the run completed without replacing the
	// deployed target (for example on HTTP 304 Not Modified).
	Skipped bool

	// NotModified is true when the origin confirmed the remote source
	// has not changed since the last fetch.
	NotModified bool

	// Metadata captured from the HTTP response and streaming download.
	ETag             string
	LastModified     string
	SHA256           string
	SourceValidators map[string]state.SourceValidator
	RecordCount      int
}

// Process runs the full update pipeline for one list.
//
// Returns a Result on success. On failure, returns an error and
// whatever partial Result describes the furthest phase reached;
// the caller may use it for logging but should not treat it as a
// valid deployment.
//
// Process is safe for concurrent use: concurrent calls for
// different lists (or even the same list, if the caller does not
// deduplicate) do not interfere. Each call creates and removes its
// own workspace.
func Process(ctx context.Context, req Request) (Result, error) {
	if req.List == nil {
		return Result{}, errors.New("pipeline: nil list")
	}
	if req.Config == nil {
		return Result{}, errors.New("pipeline: nil config")
	}
	if req.Sandbox == nil {
		return Result{}, errors.New("pipeline: nil sandbox")
	}
	if req.Scratch == nil {
		return Result{}, errors.New("pipeline: nil scratch")
	}

	start := time.Now()
	name := req.List.Name

	logging.L.DebugContext(ctx, "pipeline: start",
		"list", name,
		"url", req.List.URL,
		"out_type", req.List.OutType,
	)

	// Workspace: one directory for the whole run. All intermediate
	// files live here; on return, the directory is removed. If the
	// process crashes mid-run, the directory leaks — but it lives
	// under Tmp, which is cleared on reboot on any sane system.
	wsDir, err := req.Scratch.Allocate(name)
	if err != nil {
		return Result{}, fmt.Errorf("pipeline: allocate workspace: %w", err)
	}
	defer cleanupWorkspace(ctx, req.Sandbox, wsDir)

	if err := CheckFreeSpace(wsDir, 1<<20); err != nil {
		return Result{Duration: time.Since(start)}, err
	}

	progress(ctx, req.Progress, PhaseDownload, StateRunning, "")

	var (
		fr               fetchResult
		mergedStats      canonical.Stats
		sourceValidators map[string]state.SourceValidator
		alreadyProcessed bool
	)

	if len(req.List.Sources) > 0 {
		mergedPath, mStats, shaHex, vals, notMod, merr := mergeSources(ctx, req, wsDir)
		if merr != nil {
			progress(ctx, req.Progress, PhaseDownload, StateError, merr.Error())
			return Result{Duration: time.Since(start)}, merr
		}
		if notMod {
			progress(ctx, req.Progress, PhaseDownload, StateSuccess, "not modified")
			res := Result{
				TargetPath:       req.List.TargetPath(req.Config),
				Duration:         time.Since(start),
				Skipped:          true,
				NotModified:      true,
				SourceValidators: vals,
			}
			logging.L.InfoContext(ctx, "pipeline: skipped multi-source (not modified)",
				"list", name,
				"duration", res.Duration,
			)
			return res, nil
		}
		fr = fetchResult{
			path:   mergedPath,
			format: "plain",
			sha256: shaHex,
		}
		mergedStats = mStats
		sourceValidators = vals
		alreadyProcessed = true
		progress(ctx, req.Progress, PhaseDownload, StateSuccess, "merged")
	} else {
		var ferr error
		fr, ferr = fetch(ctx, req, wsDir)
		if ferr != nil {
			progress(ctx, req.Progress, PhaseDownload, StateError, ferr.Error())
			return Result{Duration: time.Since(start)}, ferr
		}
		if fr.notModified {
			progress(ctx, req.Progress, PhaseDownload, StateSuccess, "not modified")
			res := Result{
				TargetPath:   req.List.TargetPath(req.Config),
				Duration:     time.Since(start),
				Skipped:      true,
				NotModified:  true,
				ETag:         fr.etag,
				LastModified: fr.lastModified,
			}
			logging.L.InfoContext(ctx, "pipeline: skipped (not modified)",
				"list", name,
				"duration", res.Duration,
			)
			return res, nil
		}
		progress(ctx, req.Progress, PhaseDownload, StateSuccess, fr.format)
	}

	progress(ctx, req.Progress, PhaseConvert, StateRunning, fr.format+"->"+req.List.OutType)

	outPath, convStats, hasConvStats, err := convert(ctx, req, fr.path, fr.format, wsDir, alreadyProcessed)
	if err != nil {
		progress(ctx, req.Progress, PhaseConvert, StateError, err.Error())
		return Result{
			SourceFormat: fr.format,
			Duration:     time.Since(start),
			ETag:         fr.etag,
			LastModified: fr.lastModified,
			SHA256:       fr.sha256,
		}, err
	}

	stats := convStats
	hasStats := hasConvStats
	if alreadyProcessed {
		stats = mergedStats
		hasStats = true
	}

	if hasStats {
		prevBaseline := 0
		if req.Meta != nil {
			prevBaseline = req.Meta.BaselineCount
		}
		if serr := canonical.CheckSanity(stats, prevBaseline, canonical.SanityOptions{
			Force:      req.Force,
			MaxDropPct: req.Config.MaxDropPct,
		}); serr != nil {
			progress(ctx, req.Progress, PhaseConvert, StateError, serr.Error())
			return Result{
				SourceFormat: fr.format,
				Duration:     time.Since(start),
				ETag:         fr.etag,
				LastModified: fr.lastModified,
				SHA256:       fr.sha256,
				RecordCount:  stats.Total,
			}, serr
		}
	}
	progress(ctx, req.Progress, PhaseConvert, StateSuccess, "")

	progress(ctx, req.Progress, PhaseDeploy, StateRunning, "")

	finalPath := req.List.TargetPath(req.Config)
	size, err := deploy(ctx, req, outPath, finalPath)
	if err != nil {
		progress(ctx, req.Progress, PhaseDeploy, StateError, err.Error())
		return Result{
			SourceFormat: fr.format,
			Duration:     time.Since(start),
			ETag:         fr.etag,
			LastModified: fr.lastModified,
			SHA256:       fr.sha256,
			RecordCount:  stats.Total,
		}, err
	}
	progress(ctx, req.Progress, PhaseDeploy, StateSuccess, "updated")

	res := Result{
		TargetPath:       finalPath,
		Size:             size,
		SourceFormat:     fr.format,
		Duration:         time.Since(start),
		ETag:             fr.etag,
		LastModified:     fr.lastModified,
		SHA256:           fr.sha256,
		SourceValidators: sourceValidators,
		RecordCount:      stats.Total,
	}

	logging.L.InfoContext(ctx, "pipeline: complete",
		"list", name,
		"target", finalPath,
		"size", size,
		"records", stats.Total,
		"src_format", fr.format,
		"sha256", fr.sha256,
		"duration", res.Duration,
	)
	return res, nil
}

// progress invokes the callback if one was provided.
func progress(ctx context.Context, fn ProgressFunc, name, state, msg string) {
	if fn == nil {
		return
	}
	logging.L.DebugContext(ctx, "pipeline: phase",
		"phase", name, "state", state, "msg", msg)
	fn(Phase{Name: name, State: state, Msg: msg})
}

// cleanupWorkspace removes the workspace directory and everything
// in it. Failures are logged but not propagated: the pipeline has
// already produced its result and cannot undo it.
func cleanupWorkspace(ctx context.Context, sb *sandbox.Sandbox, dir string) {
	if err := sb.RemoveAll(sandbox.Tmp, dir); err != nil {
		logging.L.WarnContext(ctx, "pipeline: workspace cleanup failed",
			"dir", dir, "err", err)
		return
	}
	logging.L.DebugContext(ctx, "pipeline: workspace removed", "dir", dir)
}

// osErrMessage returns a compact one-line message from an error.
// Used when a phase message should fit on a single log line.
func osErrMessage(err error) string {
	if err == nil {
		return ""
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Op + " " + pathErr.Path + ": " + pathErr.Err.Error()
	}
	return err.Error()
}
