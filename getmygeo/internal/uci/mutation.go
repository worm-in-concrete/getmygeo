package uci

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Supported typed config mutations allowed across the broker IPC boundary.
// Privileged sections (hook, global, sandbox, daemon_user) are intentionally
// excluded and can only be edited directly by root.
const (
	MutateListCreate  = "list.create"
	MutateListSet     = "list.set"
	MutateListDelete  = "list.delete"
	MutateGroupCreate = "group.create"
	MutateGroupSet    = "group.set"
	MutateGroupDelete = "group.delete"
)

// ListFields carries the editable list fields allowed via typed RPC/IPC
// mutations. Phase 2-4 options use pointers so legacy clients that omit
// them preserve existing UCI values on list.set, while non-nil values
// (including empty strings/slices, false, or 0) explicitly overwrite them.
type ListFields struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Enabled  bool   `json:"enabled"`
	Type     string `json:"type,omitempty"`
	OutType  string `json:"output_type,omitempty"`
	Path     string `json:"path,omitempty"`
	Tag      string `json:"tag,omitempty"`
	Interval int    `json:"interval,omitempty"`
	Timezone string `json:"timezone,omitempty"`
	At       string `json:"at,omitempty"`

	Proxy         *string   `json:"proxy,omitempty"`
	UserAgent     *string   `json:"user_agent,omitempty"`
	Headers       *[]string `json:"headers,omitempty"`
	Sources       *[]string `json:"sources,omitempty"`
	SelectTag     *string   `json:"select_tag,omitempty"`
	AttrFilter    *[]string `json:"attr_filter,omitempty"`
	Include       *[]string `json:"include,omitempty"`
	Exclude       *[]string `json:"exclude,omitempty"`
	Aggregate     *bool     `json:"aggregate,omitempty"`
	SplitMode     *string   `json:"split_mode,omitempty"`
	FormatVersion *int      `json:"format_version,omitempty"`
	FormatTarget  *string   `json:"format_target,omitempty"`
}

// ConfigMutation describes one narrow, schema-validated list or group change.
type ConfigMutation struct {
	Kind    string      `json:"kind"`
	Name    string      `json:"name,omitempty"`
	NewName string      `json:"new_name,omitempty"`
	Group   string      `json:"group,omitempty"`
	List    *ListFields `json:"list,omitempty"`
}

// ApplyMutation validates and applies a typed ConfigMutation to cfg in memory.
// It enforces sandbox root confinement for custom list paths and preserves
// root-managed advanced list options when updating an existing list.
func ApplyMutation(cfg *Config, mut ConfigMutation) error {
	if cfg == nil {
		return fmt.Errorf("config is nil")
	}

	switch mut.Kind {
	case MutateListCreate:
		if mut.List == nil {
			return fmt.Errorf("list payload is required")
		}
		newList := listFromFields(mut.List)
		if newList.OutType == "" {
			newList.OutType = "dat"
		}
		if err := ValidateSandboxPath(cfg, newList.OutType, newList.Path); err != nil {
			return err
		}
		if err := cfg.AddList(newList); err != nil {
			return err
		}
		return cfg.SetListGroup(newList.Name, mut.Group)

	case MutateListSet:
		if mut.List == nil {
			return fmt.Errorf("list payload is required")
		}
		newList := listFromFields(mut.List)
		if err := ValidateSandboxPath(cfg, newList.OutType, newList.Path); err != nil {
			return err
		}
		target := mut.Name
		if target == "" {
			target = newList.Name
		}
		if existing := cfg.FindList(target); existing != nil {
			// Preserve advanced fetch and pipeline options when omitted
			// (nil) by the caller, then apply any explicit overrides.
			copyAdvancedListFields(newList, existing)
			applyOptionalListFields(newList, mut.List)
		}
		if err := cfg.ReplaceList(target, newList); err != nil {
			return err
		}
		return cfg.SetListGroup(newList.Name, mut.Group)

	case MutateListDelete:
		return cfg.RemoveList(mut.Name)

	case MutateGroupCreate:
		return cfg.AddGroup(&Group{Name: mut.Name})

	case MutateGroupSet:
		return cfg.ReplaceGroup(mut.Name, mut.NewName)

	case MutateGroupDelete:
		return cfg.RemoveGroup(mut.Name)

	default:
		return fmt.Errorf("unknown config mutation kind %q", mut.Kind)
	}
}

func listFromFields(f *ListFields) *List {
	l := &List{
		Name:     f.Name,
		URL:      f.URL,
		Enabled:  f.Enabled,
		Type:     f.Type,
		OutType:  f.OutType,
		Path:     f.Path,
		Tag:      f.Tag,
		Interval: f.Interval,
		Timezone: f.Timezone,
		At:       f.At,
	}
	applyOptionalListFields(l, f)
	return l
}

func cloneStrings(src []string) []string {
	if len(src) == 0 {
		return nil
	}
	return append([]string(nil), src...)
}

func copyAdvancedListFields(dst, src *List) {
	dst.Proxy = src.Proxy
	dst.UserAgent = src.UserAgent
	dst.Headers = cloneStrings(src.Headers)
	dst.Sources = cloneStrings(src.Sources)
	dst.SelectTag = src.SelectTag
	dst.AttrFilter = cloneStrings(src.AttrFilter)
	dst.Include = cloneStrings(src.Include)
	dst.Exclude = cloneStrings(src.Exclude)
	dst.Aggregate = src.Aggregate
	dst.SplitMode = src.SplitMode
	dst.FormatVersion = src.FormatVersion
	dst.FormatTarget = src.FormatTarget
}

func applyOptionalListFields(dst *List, f *ListFields) {
	if f.Proxy != nil {
		dst.Proxy = *f.Proxy
	}
	if f.UserAgent != nil {
		dst.UserAgent = *f.UserAgent
	}
	if f.Headers != nil {
		dst.Headers = cloneStrings(*f.Headers)
	}
	if f.Sources != nil {
		dst.Sources = cloneStrings(*f.Sources)
	}
	if f.SelectTag != nil {
		dst.SelectTag = *f.SelectTag
	}
	if f.AttrFilter != nil {
		dst.AttrFilter = cloneStrings(*f.AttrFilter)
	}
	if f.Include != nil {
		dst.Include = cloneStrings(*f.Include)
	}
	if f.Exclude != nil {
		dst.Exclude = cloneStrings(*f.Exclude)
	}
	if f.Aggregate != nil {
		dst.Aggregate = *f.Aggregate
	}
	if f.SplitMode != nil {
		dst.SplitMode = *f.SplitMode
	}
	if f.FormatVersion != nil {
		dst.FormatVersion = *f.FormatVersion
	}
	if f.FormatTarget != nil {
		dst.FormatTarget = *f.FormatTarget
	}
}

// ValidateSandboxPath verifies that an optional custom output path is clean,
// absolute, free of control characters, and lexically contained within the
// allowed roots for outType (ConfigDirs for srs, OutputDirs otherwise).
func ValidateSandboxPath(cfg *Config, outType, rawPath string) error {
	if rawPath == "" {
		return nil
	}
	if err := validateNoControl("path", rawPath); err != nil {
		return err
	}
	if !strings.HasPrefix(rawPath, "/") {
		return fmt.Errorf("path %q must be absolute", rawPath)
	}
	clean := filepath.Clean(rawPath)
	if !strings.HasPrefix(clean, "/") {
		return fmt.Errorf("path %q must be absolute", rawPath)
	}

	roots := cfg.OutputDirs
	if outType == "srs" {
		roots = cfg.ConfigDirs
	}
	for _, r := range roots {
		if r == "" {
			continue
		}
		rr := filepath.Clean(r)
		if rr == "/" {
			if strings.HasPrefix(clean, "/") {
				return nil
			}
			continue
		}
		if clean == rr || strings.HasPrefix(clean, rr+"/") {
			return nil
		}
	}
	return fmt.Errorf("path %q is outside sandbox: allowed %v", rawPath, roots)
}
