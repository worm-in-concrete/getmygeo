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