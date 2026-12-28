package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"getmygeo/internal/converters/search"
	"getmygeo/internal/logging"
	"getmygeo/internal/orch"
	"getmygeo/internal/sandbox"
)

const searchTimeout = 15 * time.Second

// SearchResult aggregates matches returned by App.SearchRules.
type SearchResult struct {
	Query     string
	Mode      string
	Searched  int
	Skipped   int
	Truncated bool
	Matches   []search.Match
}

// SearchRules streams through one configured list (when listName != "") or all
// configured lists with compiled files on disk and returns up to limit matches.
func (a *App) SearchRules(ctx context.Context, listName, query, modeRaw string, limit int) (*SearchResult, error) {
	if a.Orch == nil {
		return nil, fmt.Errorf("app: no orchestrator configured")
	}
	if a.Config == nil {
		return nil, fmt.Errorf("app: no configuration available")
	}

	m, err := search.NewMatcher(query, modeRaw)
	if err != nil {
		return nil, err
	}

	if limit <= 0 {
		limit = search.DefaultLimit
	}
	if limit > search.MaxLimit {
		limit = search.MaxLimit
	}

	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, searchTimeout)
		defer cancel()
	}

	nameFilter := strings.TrimSpace(listName)
	allLists := a.Config.Lists()
	var targets []ListInfo
	if nameFilter != "" {
		for _, l := range allLists {
			if l.Name == nameFilter {
				targets = append(targets, l)
				break
			}
		}
		if len(targets) == 0 {
			return nil, fmt.Errorf("list %q not found", nameFilter)
		}
	} else {
		targets = allLists
	}

	out := &SearchResult{
		Query:   m.Query(),
		Mode:    string(m.Mode()),
		Matches: make([]search.Match, 0),
	}

	for _, l := range targets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if l.Target == "" {
			out.Skipped++
			continue
		}
		outType := l.OutType
		if outType == "" {
			outType = "dat"
		}

		remaining := limit - len(out.Matches)
		probeOnly := remaining <= 0
		reqLimit := remaining
		if probeOnly {
			reqLimit = 1
		}

		var (
			subMatches []search.Match
			subTrunc   bool
			notPresent bool
		)
		err := a.Orch.WithEnvironment(func(env *orch.Environment) error {
			if outType == "dat" {
				format := "geosite"
				if l.Type == "ip" {
					format = "geoip"
				}
				idx, ierr := loadOrBuildDatIndex(env, l.Name, l.Target, format)
				if ierr != nil {
					if errors.Is(ierr, os.ErrNotExist) {
						notPresent = true
						return nil
					}
					return ierr
				}
				rs, oerr := env.Sandbox.OpenReadSeek(sandbox.Output, l.Target)
				if oerr != nil {
					if errors.Is(oerr, os.ErrNotExist) {
						notPresent = true
						return nil
					}
					return oerr
				}
				defer rs.Close()
				subMatches, subTrunc, ierr = search.SearchDat(ctx, rs, idx, l.Name, "", m, reqLimit)
				return ierr
			}

			cat := sandbox.Output
			if outType == "srs" {
				cat = sandbox.Configs
			}
			rc, oerr := env.Sandbox.Open(cat, l.Target)
			if oerr != nil {
				if errors.Is(oerr, os.ErrNotExist) {
					notPresent = true
					return nil
				}
				return oerr
			}
			defer rc.Close()

			var serr error
			subMatches, subTrunc, serr = search.SearchStream(ctx, rc, outType, l.Name, "", m, reqLimit)
			return serr
		})
		if err != nil {
			if nameFilter != "" {
				return nil, err
			}
			logging.L.DebugContext(ctx, "app: list search skipped list",
				"list", l.Name, "format", outType, "err", err)
			out.Skipped++
			continue
		}
		if notPresent {
			if nameFilter != "" {
				return nil, fmt.Errorf("compiled file for list %q is not present on disk", l.Name)
			}
			out.Skipped++
			continue
		}

		if probeOnly {
			if len(subMatches) > 0 || subTrunc {
				out.Truncated = true
				break
			}
			out.Searched++
			continue
		}

		out.Searched++
		out.Matches = append(out.Matches, subMatches...)
		if subTrunc {
			out.Truncated = true
			break
		}
	}

	return out, nil
}
