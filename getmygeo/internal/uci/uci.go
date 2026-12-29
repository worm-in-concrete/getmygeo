package uci

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"time"

	"getmygeo/internal/logging"
)

// List is one `config database` section.
type List struct {
	Section       string // label for logs: "cfg0391da" or "@database[0]"
	Name          string
	Enabled       bool
	URL           string
	OutType       string // plain | dat | srs | mrs | json | dnsmasq | nftables | adblock | mihomo
	Path          string // custom target, empty means default
	Type          string // ip | domain
	Tag           string
	Interval      int      // minutes; 0 means use the global interval
	Timezone      string   // IANA name; empty means inherit from Config
	At            string   // "HH:MM" in the list's timezone; if set, overrides Interval
	Proxy         string   // optional per-list HTTP/SOCKS5 proxy URL override
	UserAgent     string   // optional per-list User-Agent override
	Headers       []string // optional custom HTTP headers ("Name: Value")
	Sources       []string // optional extra source URLs merged with URL
	SelectTag     string   // optional category/tag extracted from multi-tag sources (.dat)
	AttrFilter    []string // optional v2fly attribute predicates ("@cn", "@-ads")
	Include       []string // optional local canonical rules appended after filtering
	Exclude       []string // optional local canonical rules removed by key
	Aggregate     bool     // merge overlapping/adjacent CIDRs and dedup domains
	SplitMode     string   // optional mixed-list filter: "" | "domain" | "ip"
	FormatVersion int      // optional output format version (1..3 for json/srs)
	FormatTarget  string   // optional format target (dnsmasq upstream/set, nft set name, mihomo behavior)
}

// Default fetch, state, and sanity check settings.
const (
	DefaultStateDir        = "/var/lib/getmygeo"
	DefaultTimeoutSec      = 300
	DefaultRetries         = 2
	DefaultMaxDownloadMB   = 256
	DefaultMaxDropPct      = 80
	DefaultHookDebounceSec = 3
	DefaultDaemonUser      = "getmygeo"
	DefaultChunkMemMB      = 4
)

// Config is everything the daemon needs from UCI.
type Config struct {
	Debug          bool
	AutoUpdate     bool
	UpdateOnBoot   bool
	UpdateInterval int
	Timezone       string

	Proxy         string // optional global HTTP/SOCKS5 proxy URL
	UserAgent     string // optional global User-Agent header
	DaemonUser    string // unprivileged user for child daemon (default DefaultDaemonUser)
	TimeoutSec    int    // HTTP request timeout in seconds; 0 means DefaultTimeoutSec
	Retries       int    // transient fetch retries (0 disables retries when explicitly set)
	MaxDownloadMB int    // max downloaded source size in MiB; 0 means DefaultMaxDownloadMB
	MaxDropPct    int    // max allowed record-count drop in percent (1..99); 0 means DefaultMaxDropPct
	ChunkMemMB    int    // shared RAM budget for chunked sorting/editing in MiB; 0 means DefaultChunkMemMB
	MaxTmpMB      int    // optional temp workspace limit in MiB for external sort (0 = unlimited)

	TmpDirs    []string
	OutputDirs []string
	ConfigDirs []string
	StateDirs  []string
	InputDirs  []string // optional read-only local source directories

	Lists  []List
	Groups []Group
	Hooks  []Hook
}

// FindList returns the list with the given name, or nil.
func (c *Config) FindList(name string) *List {
	for i := range c.Lists {
		if c.Lists[i].Name == name {
			return &c.Lists[i]
		}
	}
	return nil
}

// AllowedRoots returns every sandbox root in one slice.
func (c *Config) AllowedRoots() []string {
	var roots []string
	roots = append(roots, c.TmpDirs...)
	roots = append(roots, c.OutputDirs...)
	roots = append(roots, c.ConfigDirs...)
	roots = append(roots, c.StateDirs...)
	return roots
}

// Load reads and parses the configuration file at path.
//
// A missing or unreadable file is a hard error. Everything else —
// unknown options, malformed values — is logged and skipped,
// because a single typo in one line should not take the daemon
// down.
//
// After parsing, defaults are applied and per-list timezones are
// resolved against the global setting, which in turn falls back to
// the system zonename, and finally to UTC.
func Load(path string) (*Config, error) {
	logging.L.Debug("uci: loading config", "path", path)

	cfg := &Config{
		Retries: DefaultRetries,
	}
	if err := parseFile(path, defaultSections(), cfg); err != nil {
		logging.L.Error("uci: read failed", "path", path, "err", err)
		return nil, err
	}
	applyDefaults(cfg)

	logging.L.Debug("uci: config parsed",
		"path", path,
		"lists", len(cfg.Lists),
		"debug", cfg.Debug,
		"auto_update", cfg.AutoUpdate,
		"update_interval_min", cfg.UpdateInterval,
		"timezone", cfg.Timezone)
	return cfg, nil
}

// applyDefaults fills in fields the file did not set.
//
// Called after parsing so that "not set" is distinguishable from
// "set to an empty value": string lists accumulate during parsing,
// so an unset list stays nil and gets the default here.
func applyDefaults(cfg *Config) {
	if cfg.UpdateInterval <= 0 {
		cfg.UpdateInterval = 1440 // 24 hours
	}
	if cfg.TimeoutSec <= 0 {
		cfg.TimeoutSec = DefaultTimeoutSec
	}
	if cfg.MaxDownloadMB <= 0 {
		cfg.MaxDownloadMB = DefaultMaxDownloadMB
	}
	if cfg.ChunkMemMB <= 0 {
		cfg.ChunkMemMB = DefaultChunkMemMB
	}
	if cfg.MaxTmpMB < 0 {
		cfg.MaxTmpMB = 0
	}
	if cfg.Retries < 0 {
		cfg.Retries = 0
	}
	if len(cfg.TmpDirs) == 0 {
		cfg.TmpDirs = []string{"/tmp/getmygeo"}
	}
	if len(cfg.OutputDirs) == 0 {
		cfg.OutputDirs = []string{"/usr/share/v2ray"}
	}
	if len(cfg.ConfigDirs) == 0 {
		cfg.ConfigDirs = []string{"/etc/sing-box"}
	}
	if len(cfg.StateDirs) == 0 {
		cfg.StateDirs = []string{DefaultStateDir}
	}

	if cfg.Timezone == "" {
		cfg.Timezone = systemTimezone()
	}
	for i := range cfg.Lists {
		if cfg.Lists[i].Timezone == "" {
			cfg.Lists[i].Timezone = cfg.Timezone
		}
	}
}

// systemTimezone reads the `zonename` option from
// /etc/config/system and returns it, or "UTC" if the file is
// missing, unreadable, or lacks the option.
//
// This is a direct scan rather than a full parse: /etc/config/system
// contains many options getmygeo does not care about, and running
// the schema-driven parser over it would log a warning per unknown
// key.
func systemTimezone() string {
	f, err := os.Open("/etc/config/system")
	if err != nil {
		return "UTC"
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := splitArgs(strings.TrimSpace(sc.Text()))
		if len(parts) >= 3 && parts[0] == "option" && parts[1] == "zonename" {
			if _, err := time.LoadLocation(parts[2]); err == nil {
				return parts[2]
			}
		}
	}
	return "UTC"
}

// Group is one `config group` section: a named bucket of lists.
//
// A list belongs to at most one group. Membership is by name, not
// by section id, so a group survives a config rewrite as long as
// the list name does not change. A list that is not a member of
// any group has an empty group name and appears under "Ungrouped"
// in the UI.
type Group struct {
	// Section is the section label for logs: "work" or
	// "@group[0]" if the section had no name.
	Section string

	// Name is the group name shown in the UI. It equals Section
	// when the section was named, and is empty otherwise — an
	// unnamed group is a valid section but is not addressable
	// from the UI.
	Name string

	// Members are the list names in this group, in the order
	// they appeared in the config.
	Members []string
}

// Hook is one `config hook` section executed by the privileged broker
// after matching lists finish updating with changes.
type Hook struct {
	Section  string   // section label for logs
	Name     string   // hook identifier (section name or option name)
	Enabled  bool     // default true
	Type     string   // service | dae | shell | script
	Target   string   // service name (for "service") or script path (for "script")
	Action   string   // reload | restart | start | stop | reopen
	Command  string   // shell command line (for "shell", root-owned config only)
	Debounce int      // seconds to coalesce batch updates (0 = DefaultHookDebounceSec)
	Lists    []string // list names that trigger this hook ("*" matches all lists)
	Groups   []string // group names that trigger this hook ("*" matches any group)
}

// FindHook returns the hook with the given name, or nil.
func (c *Config) FindHook(name string) *Hook {
	for i := range c.Hooks {
		if c.Hooks[i].Name == name {
			return &c.Hooks[i]
		}
	}
	return nil
}

// GroupOfList returns the name of the group containing listName, or "".
func (c *Config) GroupOfList(listName string) string {
	for i := range c.Groups {
		g := &c.Groups[i]
		if g.Name == "" {
			continue
		}
		for _, m := range g.Members {
			if m == listName {
				return g.Name
			}
		}
	}
	return ""
}

// HooksFor returns enabled hooks bound to listName or groupName.
// Unbound hooks (empty Lists and empty Groups) never match; use "*" explicitly
// to match all lists or all grouped lists.
func (c *Config) HooksFor(listName, groupName string) []*Hook {
	var out []*Hook
	for i := range c.Hooks {
		h := &c.Hooks[i]
		if !h.Enabled {
			continue
		}
		if matchesHookTarget(h.Lists, listName) ||
			(groupName != "" && matchesHookTarget(h.Groups, groupName)) {
			out = append(out, h)
		}
	}
	return out
}

func matchesHookTarget(entries []string, name string) bool {
	for _, e := range entries {
		if e == "*" || e == name {
			return true
		}
	}
	return false
}

// ─────────────────────────────────────────────────────────────────────────
//  Helpers
// ─────────────────────────────────────────────────────────────────────────

func isTrue(v string) bool {
	return v == "1" || v == "true" || v == "on" || v == "yes"
}

func splitComma(v string) []string {
	raw := strings.Split(v, ",")
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, strings.TrimSuffix(p, "/"))
		}
	}
	return out
}

// TargetPath returns the on-disk path of the compiled file for this
// list, honoring the custom path option when present.
func (l *List) TargetPath(c *Config) string {
	if l == nil {
		return ""
	}
	var outputDirs, configDirs []string
	if c != nil {
		outputDirs = c.OutputDirs
		configDirs = c.ConfigDirs
	}
	return ResolveTargetPath(l.Name, l.OutType, l.Path, outputDirs, configDirs)
}

// ResolveTargetPath computes the destination file path for a list given its
// name, output format, optional custom directory override, and sandbox roots.
func ResolveTargetPath(name, outType, customPath string, outputDirs, configDirs []string) string {
	if name == "" {
		return ""
	}
	base := customPath
	if base == "" {
		if outType == "srs" {
			if len(configDirs) > 0 {
				base = configDirs[0]
			}
		} else {
			if len(outputDirs) > 0 {
				base = outputDirs[0]
			}
		}
	}
	base = strings.TrimSuffix(strings.TrimSuffix(base, "/"), "\\")
	if base == "" {
		return ""
	}

	if !strings.Contains(name, ".") {
		switch outType {
		case "", "dat":
			name = name + ".dat"
		case "srs":
			name = name + ".srs"
		case "mrs":
			name = name + ".mrs"
		case "json":
			name = name + ".json"
		case "dnsmasq":
			name = name + ".conf"
		case "nftables":
			name = name + ".nft"
		case "mihomo":
			name = name + ".yaml"
		case "plain", "adblock":
			name = name + ".txt"
		}
	}
	return base + "/" + name
}

// TargetOverlap describes two lists whose resolved target paths collide on disk.
type TargetOverlap struct {
	First  string
	Second string
	Target string
}

// CanonicalTargetPath normalizes a target path lexically and resolves symlinks
// along any existing parent directory so symlinked directory aliases pointing
// at the same artifact are treated as identical.
func CanonicalTargetPath(p string) string {
	if p == "" {
		return ""
	}
	cleaned := filepath.Clean(p)
	dir := filepath.Dir(cleaned)
	base := filepath.Base(cleaned)
	if resolvedDir := evalExistingDir(dir); resolvedDir != "" {
		return filepath.Clean(filepath.Join(resolvedDir, base))
	}
	return cleaned
}

func evalExistingDir(dir string) string {
	var tail []string
	cur := filepath.Clean(dir)
	for cur != "" && cur != "." && cur != string(filepath.Separator) {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
	if cur != "" {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved
		}
	}
	return ""
}

// FindTargetConflict returns the conflicting list name and target path if
// candidate resolves to the same on-disk artifact as another list in c
// (skipping excludeName).
func (c *Config) FindTargetConflict(candidate *List, excludeName string) (otherName, target string, ok bool) {
	if c == nil || candidate == nil {
		return "", "", false
	}
	candRaw := candidate.TargetPath(c)
	candCanon := CanonicalTargetPath(candRaw)
	if candCanon == "" {
		return "", "", false
	}
	for i := range c.Lists {
		other := &c.Lists[i]
		if excludeName != "" && other.Name == excludeName {
			continue
		}
		otherRaw := other.TargetPath(c)
		if otherRaw == "" {
			continue
		}
		if CanonicalTargetPath(otherRaw) == candCanon {
			return other.Name, candRaw, true
		}
	}
	return "", "", false
}

// FindTargetOverlaps returns every pair of lists in c whose resolved output
// paths collide.
func (c *Config) FindTargetOverlaps() []TargetOverlap {
	if c == nil || len(c.Lists) < 2 {
		return nil
	}
	seen := make(map[string]string, len(c.Lists))
	var overlaps []TargetOverlap
	for i := range c.Lists {
		l := &c.Lists[i]
		raw := l.TargetPath(c)
		canon := CanonicalTargetPath(raw)
		if canon == "" {
			continue
		}
		if prev, exists := seen[canon]; exists {
			overlaps = append(overlaps, TargetOverlap{
				First:  prev,
				Second: l.Name,
				Target: raw,
			})
			continue
		}
		seen[canon] = l.Name
	}
	return overlaps
}
