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
// mutations. Advanced fetch/pipeline options stay owned by root UCI config
// and are preserved on list.set.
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
			// Preserve advanced fetch and pipeline options configured in
			// UCI when editing basic fields via list.set.
			newList.Proxy = existing.Proxy
			newList.UserAgent = existing.UserAgent
			if len(existing.Headers) > 0 {
				newList.Headers = append([]string(nil), existing.Headers...)
			}
			if len(existing.Sources) > 0 {
				newList.Sources = append([]string(nil), existing.Sources...)
			}
			newList.SelectTag = existing.SelectTag
			if len(existing.AttrFilter) > 0 {
				newList.AttrFilter = append([]string(nil), existing.AttrFilter...)
			}
			if len(existing.Include) > 0 {
				newList.Include = append([]string(nil), existing.Include...)
			}
			if len(existing.Exclude) > 0 {
				newList.Exclude = append([]string(nil), existing.Exclude...)
			}
			newList.Aggregate = existing.Aggregate
			newList.SplitMode = existing.SplitMode
			newList.FormatVersion = existing.FormatVersion
			newList.FormatTarget = existing.FormatTarget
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
	return &List{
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
