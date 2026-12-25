package uci

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// roundTrip: кодирует cfg, пишет во временный файл,
// разбирает обратно. Возвращает то, что получилось.
func roundTrip(t *testing.T, cfg *Config) *Config {
	t.Helper()
	data := Encode(cfg)
	dir := t.TempDir()
	path := filepath.Join(dir, "getmygeo")
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return got
}

func TestEncode_Minimal(t *testing.T) {
	// Пустой Config кодируется в global+sandbox с дефолтами
	// и ничего больше. Проверяем, что файл валиден и
	// парсится обратно.
	cfg := &Config{
		TmpDirs:    []string{"/tmp/getmygeo"},
		OutputDirs: []string{"/etc/dae"},
		ConfigDirs: []string{"/etc/dae/config.d"},
	}
	got := roundTrip(t, cfg)
	if len(got.Lists) != 0 {
		t.Errorf("lists = %d, want 0", len(got.Lists))
	}
	if len(got.Groups) != 0 {
		t.Errorf("groups = %d, want 0", len(got.Groups))
	}
}

func TestEncode_FullConfig(t *testing.T) {
	cfg := &Config{
		Debug:          true,
		AutoUpdate:     true,
		UpdateOnBoot:   true,
		UpdateInterval: 360,
		Timezone:       "Asia/Yekaterinburg",
		TmpDirs:        []string{"/tmp/getmygeo"},
		OutputDirs:     []string{"/etc/dae"},
		ConfigDirs:     []string{"/etc/dae/config.d"},
		Lists: []List{
			{
				Name:     "discord",
				URL:      "https://raw.githubusercontent.com/itdoginfo/allow-domains/refs/heads/main/Subnets/IPv4/discord.lst",
				Enabled:  true,
				Type:     "ip",
				OutType:  "dat",
				Path:     "/etc/dae",
				Interval: 60,
			},
			{
				Name:    "disabled-list",
				URL:     "https://example.com/list.lst",
				Enabled: false,
				Type:    "domain",
				OutType: "plain",
			},
		},
		Groups: []Group{
			{
				Name:    "media",
				Members: []string{"discord", "disabled-list"},
			},
		},
	}

	got := roundTrip(t, cfg)

	if !got.Debug || !got.AutoUpdate || !got.UpdateOnBoot {
		t.Error("global booleans lost")
	}
	if got.UpdateInterval != 360 {
		t.Errorf("UpdateInterval = %d, want 360", got.UpdateInterval)
	}
	if got.Timezone != "Asia/Yekaterinburg" {
		t.Errorf("Timezone = %q", got.Timezone)
	}

	if len(got.Lists) != 2 {
		t.Fatalf("lists = %d, want 2", len(got.Lists))
	}
	d := got.FindList("discord")
	if d == nil {
		t.Fatal("discord not found")
	}
	if d.URL == "" || d.Type != "ip" || d.OutType != "dat" {
		t.Errorf("discord fields lost: %+v", d)
	}
	if !d.Enabled {
		t.Error("discord.Enabled = false")
	}
	dis := got.FindList("disabled-list")
	if dis == nil {
		t.Fatal("disabled-list not found")
	}
	if dis.Enabled {
		t.Error("disabled-list.Enabled = true, want false")
	}

	if len(got.Groups) != 1 {
		t.Fatalf("groups = %d, want 1", len(got.Groups))
	}
	if got.Groups[0].Name != "media" {
		t.Errorf("group name = %q", got.Groups[0].Name)
	}
	if len(got.Groups[0].Members) != 2 {
		t.Errorf("members = %v", got.Groups[0].Members)
	}
}

func TestEncode_QuotingInValues(t *testing.T) {
	// URL содержит ?, =, & — всё, что ломает голое значение.
	// Одинарная кавычка внутри URL — крайний случай,
	// проверяем и его.
	url := "https://example.com/api?key='abc'&x=1"
	cfg := &Config{
		TmpDirs: []string{"/tmp/getmygeo"},
		Lists: []List{
			{Name: "quoted", URL: url, Enabled: true, Type: "ip", OutType: "dat"},
		},
	}
	got := roundTrip(t, cfg)
	if got.FindList("quoted") == nil {
		t.Fatal("list lost")
	}
	if got.Lists[0].URL != url {
		t.Errorf("URL = %q, want %q", got.Lists[0].URL, url)
	}
}

func TestEncode_DefaultsOmitted(t *testing.T) {
	// Enabled=true, Type="ip", OutType="dat" — дефолты.
	// После кодирования файл не должен содержать этих
	// ключей: их подставит парсер.
	cfg := &Config{
		TmpDirs: []string{"/tmp/getmygeo"},
		Lists: []List{
			{Name: "x", URL: "https://example.com", Enabled: true, Type: "ip", OutType: "dat"},
		},
	}
	data := string(Encode(cfg))

	// Ищем ключи внутри блока database. Проверяем
	// отсутствие всех трёх.
	for _, key := range []string{"enabled", "output_type"} {
		if containsOption(data, key) {
			t.Errorf("default option %q should be omitted", key)
		}
	}
	// type 'ip' — дефолт, но 'ip' может встретиться в URL.
	// Проверяем точный шаблон "\toption type 'ip'".
	if containsExactLine(data, "\toption type 'ip'") {
		t.Errorf("default type 'ip' should be omitted")
	}
}

func TestWriteAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cfg")

	if err := WriteAtomic(path, []byte("first")); err != nil {
		t.Fatalf("write 1: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "first" {
		t.Errorf("content = %q, want first", got)
	}

	// Перезапись: содержимое меняется целиком.
	if err := WriteAtomic(path, []byte("second")); err != nil {
		t.Fatalf("write 2: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "second" {
		t.Errorf("content = %q, want second", got)
	}

	// Временные файлы не остаются.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.Name() != "cfg" {
			t.Errorf("leftover file: %s", e.Name())
		}
	}
}

// ─── helpers ─────────────────────────────────────────────────

func containsOption(data, key string) bool {
	return containsExactLine(data, "\toption "+key+" ")
}

func containsExactLine(data, line string) bool {
	for _, l := range strings.Split(data, "\n") {
		if l == line {
			return true
		}
	}
	return false
}

func TestEncode_FetchAndStateOptions(t *testing.T) {
	cfg := &Config{
		Proxy:         "socks5h://127.0.0.1:1080",
		UserAgent:     "getmygeo/test",
		TimeoutSec:    120,
		Retries:       4,
		MaxDownloadMB: 128,
		TmpDirs:       []string{"/tmp/getmygeo"},
		OutputDirs:    []string{"/etc/dae"},
		ConfigDirs:    []string{"/etc/dae/config.d"},
		StateDirs:     []string{"/var/lib/getmygeo-custom"},
		Lists: []List{
			{
				Name:      "geosite",
				URL:       "https://example.com/geosite.dat",
				Enabled:   true,
				Type:      "domain",
				OutType:   "dat",
				Proxy:     "http://127.0.0.1:8080",
				UserAgent: "custom-ua",
				Headers: []string{
					"Authorization: Bearer tok",
					"Accept: application/octet-stream, */*",
				},
			},
		},
	}

	got := roundTrip(t, cfg)

	if got.Proxy != cfg.Proxy || got.UserAgent != cfg.UserAgent {
		t.Errorf("global proxy/ua lost: %+v", got)
	}
	if got.TimeoutSec != 120 || got.Retries != 4 || got.MaxDownloadMB != 128 {
		t.Errorf("global fetch ints lost: timeout=%d retries=%d maxMB=%d",
			got.TimeoutSec, got.Retries, got.MaxDownloadMB)
	}
	if len(got.StateDirs) != 1 || got.StateDirs[0] != "/var/lib/getmygeo-custom" {
		t.Errorf("StateDirs lost: %v", got.StateDirs)
	}
	l := got.FindList("geosite")
	if l == nil {
		t.Fatal("geosite missing")
	}
	if l.Proxy != "http://127.0.0.1:8080" || l.UserAgent != "custom-ua" {
		t.Errorf("list proxy/ua lost: %+v", l)
	}
	if len(l.Headers) != 2 || l.Headers[1] != "Accept: application/octet-stream, */*" {
		t.Errorf("list headers lost or comma-split: %q", l.Headers)
	}
}

func TestEncode_RetriesZeroPreserved(t *testing.T) {
	cfg := &Config{
		Retries: 0,
		TmpDirs: []string{"/tmp/getmygeo"},
	}
	got := roundTrip(t, cfg)
	if got.Retries != 0 {
		t.Errorf("Retries = %d, want 0", got.Retries)
	}
}

func TestEncode_Phase3Options(t *testing.T) {
	cfg := &Config{
		MaxDropPct: 85,
		TmpDirs:    []string{"/tmp/getmygeo"},
		Lists: []List{
			{
				Name:       "ru-merged",
				URL:        "https://example.com/a.txt",
				Sources:    []string{"https://example.com/b.txt", "https://example.com/c.dat"},
				SelectTag:  "category-ru",
				AttrFilter: []string{"@cn", "@-ads"},
				Include:    []string{"full:keep.example", "cidr:10.0.0.0/24"},
				Exclude:    []string{"domain:drop.example"},
				Aggregate:  true,
				SplitMode:  "domain",
				Enabled:    true,
				Type:       "domain",
				OutType:    "plain",
			},
		},
	}

	got := roundTrip(t, cfg)
	if got.MaxDropPct != 85 {
		t.Errorf("MaxDropPct = %d, want 85", got.MaxDropPct)
	}
	l := got.FindList("ru-merged")
	if l == nil {
		t.Fatal("ru-merged missing")
	}
	if len(l.Sources) != 2 || l.Sources[1] != "https://example.com/c.dat" {
		t.Errorf("Sources = %v", l.Sources)
	}
	if l.SelectTag != "category-ru" || !l.Aggregate || l.SplitMode != "domain" {
		t.Errorf("unexpected scalar Phase 3 fields: %+v", l)
	}
	if len(l.AttrFilter) != 2 || l.AttrFilter[1] != "@-ads" {
		t.Errorf("AttrFilter = %v", l.AttrFilter)
	}
	if len(l.Include) != 2 || l.Include[1] != "cidr:10.0.0.0/24" {
		t.Errorf("Include = %v", l.Include)
	}
	if len(l.Exclude) != 1 || l.Exclude[0] != "domain:drop.example" {
		t.Errorf("Exclude = %v", l.Exclude)
	}
}

func TestEncode_Phase4FormatOptions(t *testing.T) {
	cfg := &Config{
		TmpDirs:    []string{"/tmp/getmygeo"},
		OutputDirs: []string{"/usr/share/v2ray"},
		ConfigDirs: []string{"/etc/sing-box"},
		Lists: []List{
			{
				Name:          "dm-list",
				URL:           "https://example.com/list.txt",
				Enabled:       true,
				Type:          "domain",
				OutType:       "dnsmasq",
				FormatVersion: 3,
				FormatTarget:  "address:0.0.0.0",
			},
		},
	}

	got := roundTrip(t, cfg)
	l := got.FindList("dm-list")
	if l == nil {
		t.Fatal("dm-list missing")
	}
	if l.OutType != "dnsmasq" || l.FormatVersion != 3 || l.FormatTarget != "address:0.0.0.0" {
		t.Errorf("unexpected Phase 4 fields: %+v", l)
	}
	if want := "/usr/share/v2ray/dm-list.conf"; l.TargetPath(got) != want {
		t.Errorf("TargetPath = %q, want %q", l.TargetPath(got), want)
	}
}

func TestEncode_Phase5HookAndDaemonUser(t *testing.T) {
	cfg := &Config{
		DaemonUser: "gmguser",
		TmpDirs:    []string{"/tmp/getmygeo"},
		Hooks: []Hook{
			{
				Name:     "reload_dae",
				Enabled:  true,
				Type:     "dae",
				Action:   "restart",
				Debounce: 5,
				Groups:   []string{"vpn"},
			},
			{
				Name:    "reload_dns",
				Enabled: false,
				Type:    "service",
				Target:  "dnsmasq",
				Action:  "reload",
				Lists:   []string{"ads", "ru"},
			},
		},
	}

	got := roundTrip(t, cfg)
	if got.DaemonUser != "gmguser" {
		t.Errorf("DaemonUser = %q, want gmguser", got.DaemonUser)
	}
	if len(got.Hooks) != 2 {
		t.Fatalf("hooks = %d, want 2", len(got.Hooks))
	}
	h1 := got.FindHook("reload_dae")
	if h1 == nil || !h1.Enabled || h1.Type != "dae" || h1.Action != "restart" || h1.Debounce != 5 {
		t.Errorf("unexpected h1: %+v", h1)
	}
	h2 := got.FindHook("reload_dns")
	if h2 == nil || h2.Enabled || h2.Type != "service" || h2.Target != "dnsmasq" || len(h2.Lists) != 2 {
		t.Errorf("unexpected h2: %+v", h2)
	}
	if matched := got.HooksFor("ads", ""); len(matched) != 0 {
		t.Errorf("disabled hook should not match: %+v", matched)
	}
	if matched := got.HooksFor("anything", "vpn"); len(matched) != 1 || matched[0].Name != "reload_dae" {
		t.Errorf("unexpected group hook match: %+v", matched)
	}
}

func TestWriteAtomic_PreservesPermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "getmygeo")

	if err := os.WriteFile(path, []byte("initial"), 0640); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatalf("chmod seed: %v", err)
	}
	if err := WriteAtomic(path, []byte("updated")); err != nil {
		t.Fatalf("WriteAtomic: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0640 {
		t.Errorf("mode = %04o, want 0640", perm)
	}
}

func TestEncode_MemoryAndTmpLimitsRoundTrip(t *testing.T) {
	cfg := &Config{
		ChunkMemMB: 8,
		MaxTmpMB:   64,
		TmpDirs:    []string{"/tmp/getmygeo"},
	}
	got := roundTrip(t, cfg)
	if got.ChunkMemMB != 8 {
		t.Errorf("ChunkMemMB = %d, want 8", got.ChunkMemMB)
	}
	if got.MaxTmpMB != 64 {
		t.Errorf("MaxTmpMB = %d, want 64", got.MaxTmpMB)
	}
}

func TestApplyMutation_SandboxAndAdvancedPreservation(t *testing.T) {
	cfg := &Config{
		TmpDirs:    []string{"/tmp/getmygeo"},
		OutputDirs: []string{"/usr/share/v2ray"},
		ConfigDirs: []string{"/etc/sing-box"},
		Lists: []List{
			{
				Name:      "ru",
				URL:       "https://example.com/ru.txt",
				Enabled:   true,
				Type:      "ip",
				OutType:   "dat",
				Proxy:     "socks5h://127.0.0.1:1080",
				Aggregate: true,
				Include:   []string{"cidr:10.0.0.0/24"},
			},
		},
	}

	// Reject paths outside allowed roots, prefix confusion, and traversal.
	for _, bad := range []string{
		"relative/dir",
		"/etc/cron.d",
		"/usr/share/v2ray2",
		"/usr/share/v2ray/../../etc",
		"/etc/sing-box",
	} {
		err := ApplyMutation(cfg, ConfigMutation{
			Kind: MutateListCreate,
			List: &ListFields{
				Name:    "evil",
				URL:     "https://example.com/evil.txt",
				Enabled: true,
				Type:    "ip",
				OutType: "dat",
				Path:    bad,
			},
		})
		if err == nil {
			t.Errorf("expected sandbox rejection for path %q", bad)
		}
	}

	// Valid list.set preserves advanced root-managed options.
	if err := ApplyMutation(cfg, ConfigMutation{
		Kind: MutateListSet,
		Name: "ru",
		List: &ListFields{
			Name:    "ru",
			URL:     "https://example.com/ru-v2.txt",
			Enabled: true,
			Type:    "ip",
			OutType: "dat",
			Path:    "/usr/share/v2ray/custom",
		},
	}); err != nil {
		t.Fatalf("list.set failed: %v", err)
	}
	l := cfg.FindList("ru")
	if l == nil || l.Proxy != "socks5h://127.0.0.1:1080" || !l.Aggregate || len(l.Include) != 1 {
		t.Fatalf("advanced options lost after ApplyMutation: %+v", l)
	}
}

func TestConfigSampleLoads(t *testing.T) {
	samplePath := filepath.Join("..", "..", "openwrt", "config.sample")
	raw, err := os.ReadFile(samplePath)
	if err != nil {
		t.Fatalf("read config.sample: %v", err)
	}
	if strings.Contains(string(raw), "\r") {
		t.Fatalf("openwrt/config.sample must use LF line endings")
	}
	cfg, err := Load(samplePath)
	if err != nil {
		t.Fatalf("uci.Load(config.sample): %v", err)
	}
	if len(cfg.Lists) < 2 {
		t.Fatalf("expected at least 2 lists in config.sample, got %d", len(cfg.Lists))
	}
	for i := range cfg.Lists {
		if err := ValidateList(&cfg.Lists[i]); err != nil {
			t.Fatalf("ValidateList(%s): %v", cfg.Lists[i].Name, err)
		}
	}
}

func TestEncode_InputDirsAndMultiPath(t *testing.T) {
	cfg := &Config{
		TmpDirs:    []string{"/tmp/getmygeo"},
		OutputDirs: []string{"/usr/share/v2ray", "/etc/dae"},
		ConfigDirs: []string{"/etc/sing-box"},
		StateDirs:  []string{"/var/lib/getmygeo"},
		InputDirs:  []string{"/etc/getmygeo/input", "/srv/geo-local"},
	}

	got := roundTrip(t, cfg)
	if len(got.OutputDirs) != 2 || got.OutputDirs[1] != "/etc/dae" {
		t.Fatalf("OutputDirs = %v", got.OutputDirs)
	}
	if len(got.InputDirs) != 2 || got.InputDirs[0] != "/etc/getmygeo/input" || got.InputDirs[1] != "/srv/geo-local" {
		t.Fatalf("InputDirs = %v", got.InputDirs)
	}

	// Verify repeated `list` syntax also works for path_input_dir.
	dir := t.TempDir()
	path := filepath.Join(dir, "getmygeo")
	raw := "config sandbox 'limits'\n\tlist path_input_dir '/etc/getmygeo/input'\n\tlist path_input_dir '/opt/lists'\n"
	if err := os.WriteFile(path, []byte(raw), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	parsed, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(parsed.InputDirs) != 2 || parsed.InputDirs[0] != "/etc/getmygeo/input" || parsed.InputDirs[1] != "/opt/lists" {
		t.Fatalf("parsed InputDirs = %v", parsed.InputDirs)
	}
}

