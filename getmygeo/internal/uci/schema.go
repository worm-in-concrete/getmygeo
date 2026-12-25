// Package uci parses the getmygeo UCI configuration file.
//
// The parser is schema-driven. Every recognized option is listed
// in a table (see defaultSections) with three pieces of
// information: the option key as it appears in the config file,
// the kind of value it holds, and the Go field on Config or List
// where the value belongs.
//
// Options not present in the table are logged as warnings and
// skipped. This is the security boundary: a value in the file
// can only affect the daemon if a row for its exact key exists in
// the schema.
//
// The parser is independent of libuci. It reads only the subset of
// the UCI grammar that getmygeo uses, which keeps the daemon free
// of C dependencies on OpenWRT and testable on any platform.
package uci

import (
	"fmt"
	"reflect"
)

// Kind describes how a schema Field's value is parsed and stored.
type Kind int

const (
	KindBool          Kind = iota // "1"/"true"/"on"/"yes" → true
	KindString                    // stored verbatim
	KindInt                       // positive integer, optional Min/Max bounds
	KindStringList                // comma-separated on option, append on list
	KindTimezone                  // IANA name, validated via time.LoadLocation
	KindTimeOfDay                 // "HH:MM"
	KindEnum                      // must be one of Enum
	KindRawStringList             // appended verbatim on list, single element on option (no comma split)
)

// Field binds one option key to one Go struct field.
//
// Key is the option name without its section prefix: "debug",
// "path_tmp_dir", "name". Section membership is expressed by the
// SectionSpec that contains the Field.
//
// Path is the Go field name on Config (for SectionGlobal) or on
// List (for SectionList). The parser verifies at startup that every
// Path resolves to an actual field, so a typo here fails fast with
// a clear error rather than silently dropping a value at runtime.
type Field struct {
	Key  string
	Kind Kind
	Path string
	Enum []string // KindEnum only
	Min  int      // KindInt only, 0 = no lower bound
	Max  int      // KindInt only, 0 = no upper bound
}

// SectionKind tells the parser where options inside a section go.
type SectionKind int

const (
	// SectionGlobal: every option is applied to the *Config.
	SectionGlobal SectionKind = iota

	// SectionList: each occurrence of the section appends a
	// fresh List to Config.Lists.
	SectionList

	// SectionGroup: each occurrence appends a fresh Group to
	// Config.Groups. The section name is the group name; the
	// only field is a repeating list of member names.
	SectionGroup

	// SectionHook: each occurrence appends a fresh Hook to
	// Config.Hooks. Executed only by the privileged broker.
	SectionHook
)

// SectionSpec describes one config section type and its options.
type SectionSpec struct {
	Type   string // "global", "sandbox", "database"
	Kind   SectionKind
	Fields []Field
}

// defaultSections is the schema. Editing this table is the only
// place changes to the config format are made.
//
// Columns, left to right:
//
//	Key            Kind            Path            Min/Max/Enum
//
// Keys are option names as they appear under the corresponding
// config section. Paths are Go field names on Config (for global
// and sandbox) or on List (for database).
func defaultSections() []SectionSpec {
	return []SectionSpec{
		{
			Type: "global",
			Kind: SectionGlobal,
			Fields: []Field{
				{Key: "debug", Kind: KindBool, Path: "Debug"},
				{Key: "auto_update", Kind: KindBool, Path: "AutoUpdate"},
				{Key: "update_on_boot", Kind: KindBool, Path: "UpdateOnBoot"},
				{Key: "update_interval", Kind: KindInt, Path: "UpdateInterval", Min: 1},
				{Key: "timezone", Kind: KindTimezone, Path: "Timezone"},
				{Key: "proxy", Kind: KindString, Path: "Proxy"},
				{Key: "user_agent", Kind: KindString, Path: "UserAgent"},
				{Key: "daemon_user", Kind: KindString, Path: "DaemonUser"},
				{Key: "timeout", Kind: KindInt, Path: "TimeoutSec", Min: 1},
				{Key: "retries", Kind: KindInt, Path: "Retries", Min: 0, Max: 10},
				{Key: "max_download_mb", Kind: KindInt, Path: "MaxDownloadMB", Min: 1},
				{Key: "max_drop_pct", Kind: KindInt, Path: "MaxDropPct", Min: 1, Max: 99},
				{Key: "chunk_mem_mb", Kind: KindInt, Path: "ChunkMemMB", Min: 1, Max: 2048},
				{Key: "max_tmp_mb", Kind: KindInt, Path: "MaxTmpMB", Min: 0},
			},
		},
		{
			Type: "sandbox",
			Kind: SectionGlobal,
			Fields: []Field{
				{Key: "path_tmp_dir", Kind: KindStringList, Path: "TmpDirs"},
				{Key: "path_output_dir", Kind: KindStringList, Path: "OutputDirs"},
				{Key: "path_configs_dir", Kind: KindStringList, Path: "ConfigDirs"},
				{Key: "path_state_dir", Kind: KindStringList, Path: "StateDirs"},
				{Key: "path_input_dir", Kind: KindStringList, Path: "InputDirs"},
			},
		},
		{
			Type: "database",
			Kind: SectionList,
			Fields: []Field{
				{Key: "name", Kind: KindString, Path: "Name"},
				{Key: "url", Kind: KindString, Path: "URL"},
				{Key: "enabled", Kind: KindBool, Path: "Enabled"},
				{Key: "type", Kind: KindEnum, Path: "Type", Enum: []string{"ip", "domain"}},
				{Key: "output_type", Kind: KindEnum, Path: "OutType", Enum: ValidOutTypes},
				{Key: "path", Kind: KindString, Path: "Path"},
				{Key: "tag", Kind: KindString, Path: "Tag"},
				{Key: "interval", Kind: KindInt, Path: "Interval", Min: 1},
				{Key: "timezone", Kind: KindTimezone, Path: "Timezone"},
				{Key: "at", Kind: KindTimeOfDay, Path: "At"},
				{Key: "proxy", Kind: KindString, Path: "Proxy"},
				{Key: "user_agent", Kind: KindString, Path: "UserAgent"},
				{Key: "header", Kind: KindRawStringList, Path: "Headers"},
				{Key: "source", Kind: KindRawStringList, Path: "Sources"},
				{Key: "select_tag", Kind: KindString, Path: "SelectTag"},
				{Key: "attr_filter", Kind: KindRawStringList, Path: "AttrFilter"},
				{Key: "include", Kind: KindRawStringList, Path: "Include"},
				{Key: "exclude", Kind: KindRawStringList, Path: "Exclude"},
				{Key: "aggregate", Kind: KindBool, Path: "Aggregate"},
				{Key: "split_mode", Kind: KindEnum, Path: "SplitMode", Enum: ValidSplitModes},
				{Key: "format_version", Kind: KindInt, Path: "FormatVersion", Min: 1, Max: 3},
				{Key: "format_target", Kind: KindString, Path: "FormatTarget"},
			},
		},
		{
			Type: "group",
			Kind: SectionGroup,
			Fields: []Field{
				{Key: "member", Kind: KindStringList, Path: "Members"},
			},
		},
		{
			Type: "hook",
			Kind: SectionHook,
			Fields: []Field{
				{Key: "name", Kind: KindString, Path: "Name"},
				{Key: "enabled", Kind: KindBool, Path: "Enabled"},
				{Key: "type", Kind: KindEnum, Path: "Type", Enum: ValidHookTypes},
				{Key: "target", Kind: KindString, Path: "Target"},
				{Key: "action", Kind: KindEnum, Path: "Action", Enum: ValidHookActions},
				{Key: "command", Kind: KindString, Path: "Command"},
				{Key: "debounce", Kind: KindInt, Path: "Debounce", Min: 0, Max: 300},
				{Key: "list", Kind: KindStringList, Path: "Lists"},
				{Key: "group", Kind: KindStringList, Path: "Groups"},
			},
		},
	}
}

// validateSchema verifies that every Field.Path resolves to an
// actual struct field on the given sample value. A typo in the
// schema fails fast at startup, not silently at runtime.
//
// sample must be a pointer to a zero value of the struct the
// section targets: *Config for SectionGlobal, *List for SectionList.
func validateSchema(sections []SectionSpec, sample any) error {
	v := reflect.ValueOf(sample)
	if v.Kind() != reflect.Ptr || v.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("uci: validateSchema expects pointer to struct")
	}
	v = v.Elem()

	for _, sec := range sections {
		for _, f := range sec.Fields {
			field := v.FieldByName(f.Path)
			if !field.IsValid() {
				return fmt.Errorf(
					"uci: schema: section %q field %q: struct has no such field",
					sec.Type, f.Path)
			}
			if !field.CanSet() {
				return fmt.Errorf(
					"uci: schema: section %q field %q: field is not settable",
					sec.Type, f.Path)
			}
		}
	}
	return nil
}
