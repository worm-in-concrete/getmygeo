package uci

import (
	"bytes"
	"strconv"
	"strings"
)

// Encode сериализует Config обратно в UCI-текст.
//
// Формат совпадает с тем, что читает parseFile: те же ключи,
// тот же синтаксис. Порядок опций внутри секции — по схеме
// (defaultSections), чтобы вывод был детерминированным для
// одинакового конфига. Это важно для диффов в git и для
// тестов на round-trip.
//
// # Формат секций
//
// global и sandbox записываются с фиксированными именами —
// "main" и "limits" — потому что эти секции единственные
// в своём роде и их удобно адресовать через uci get.
//
// database пишутся анонимно (config database без имени).
// Идентичность — option name внутри. Это позволяет
// переименовывать список, не пересоздавая секцию, и не
// ограничивает имя списка синтаксисом UCI-секции.
//
// group пишутся с именем, равным имени группы. Имя группы
// должно проходить validGroupName (буквы, цифры, дефис,
// подчёркивание; без точек). Это требование UCI-секции:
// точка в имени секции — разделитель пути.
//
// # Что теряется
//
// Поле List.Section и Group.Section игнорируются: они были
// метками исходных секций (cfg0391da, @database[0]) и в
// новом файле не имеют смысла. Комментарии и пустые строки
// исходного файла тоже теряются — Encode строит файл заново.
// После первой записи через UI конфиг принадлежит демону,
// а не ручному редактору.
//
// # Компактность
//
// Поля, равные дефолту, не пишутся. Дефолты заданы в
// parse.go (при создании List) и в applyDefaults (для
// Config). Так файл не раздувается значениями, которые и
// так подставляются при чтении.
func Encode(cfg *Config) []byte {
	var b bytes.Buffer

	writeGlobal(&b, cfg)
	writeSandbox(&b, cfg)

	for i := range cfg.Lists {
		writeList(&b, &cfg.Lists[i])
	}
	for i := range cfg.Groups {
		writeGroup(&b, &cfg.Groups[i])
	}
	for i := range cfg.Hooks {
		writeHook(&b, &cfg.Hooks[i])
	}

	return b.Bytes()
}

// ─── Секции ──────────────────────────────────────────────────

func writeGlobal(b *bytes.Buffer, cfg *Config) {
	b.WriteString("config global 'main'\n")

	// Булевы поля: пишем только true. False — дефолт, при
	// чтении не заданное поле станет false.
	if cfg.Debug {
		writeOption(b, "debug", "1")
	}
	if cfg.AutoUpdate {
		writeOption(b, "auto_update", "1")
	}
	if cfg.UpdateOnBoot {
		writeOption(b, "update_on_boot", "1")
	}
	if cfg.UpdateInterval > 0 {
		writeOption(b, "update_interval", strconv.Itoa(cfg.UpdateInterval))
	}
	if cfg.Timezone != "" {
		writeOption(b, "timezone", cfg.Timezone)
	}
	if cfg.Proxy != "" {
		writeOption(b, "proxy", cfg.Proxy)
	}
	if cfg.UserAgent != "" {
		writeOption(b, "user_agent", cfg.UserAgent)
	}
	if cfg.DaemonUser != "" && cfg.DaemonUser != DefaultDaemonUser {
		writeOption(b, "daemon_user", cfg.DaemonUser)
	}
	if cfg.TimeoutSec > 0 && cfg.TimeoutSec != DefaultTimeoutSec {
		writeOption(b, "timeout", strconv.Itoa(cfg.TimeoutSec))
	}
	if cfg.Retries != DefaultRetries {
		writeOption(b, "retries", strconv.Itoa(cfg.Retries))
	}
	if cfg.MaxDownloadMB > 0 && cfg.MaxDownloadMB != DefaultMaxDownloadMB {
		writeOption(b, "max_download_mb", strconv.Itoa(cfg.MaxDownloadMB))
	}
	if cfg.MaxDropPct > 0 && cfg.MaxDropPct != DefaultMaxDropPct {
		writeOption(b, "max_drop_pct", strconv.Itoa(cfg.MaxDropPct))
	}
	if cfg.ChunkMemMB > 0 && cfg.ChunkMemMB != DefaultChunkMemMB {
		writeOption(b, "chunk_mem_mb", strconv.Itoa(cfg.ChunkMemMB))
	}
	if cfg.MaxTmpMB > 0 {
		writeOption(b, "max_tmp_mb", strconv.Itoa(cfg.MaxTmpMB))
	}

	b.WriteByte('\n')
}

func writeSandbox(b *bytes.Buffer, cfg *Config) {
	b.WriteString("config sandbox 'limits'\n")

	// Списки путей в UCI хранятся либо как одна строка через
	// запятую (option), либо как повторяющиеся list-строки.
	// Используем option: splitComma на входе одинаково
	// обрабатывает оба варианта, а option компактнее.
	if len(cfg.TmpDirs) > 0 {
		writeOption(b, "path_tmp_dir", strings.Join(cfg.TmpDirs, ","))
	}
	if len(cfg.OutputDirs) > 0 {
		writeOption(b, "path_output_dir", strings.Join(cfg.OutputDirs, ","))
	}
	if len(cfg.ConfigDirs) > 0 {
		writeOption(b, "path_configs_dir", strings.Join(cfg.ConfigDirs, ","))
	}
	if len(cfg.StateDirs) > 0 {
		writeOption(b, "path_state_dir", strings.Join(cfg.StateDirs, ","))
	}
	if len(cfg.InputDirs) > 0 {
		writeOption(b, "path_input_dir", strings.Join(cfg.InputDirs, ","))
	}

	b.WriteByte('\n')
}

func writeList(b *bytes.Buffer, l *List) {
	b.WriteString("config database\n")

	if l.Name != "" {
		writeOption(b, "name", l.Name)
	}
	if l.URL != "" {
		writeOption(b, "url", l.URL)
	}
	// Enabled default = true (задан в parse.go). Пишем
	// только false — иначе парсер подставит true.
	if !l.Enabled {
		writeOption(b, "enabled", "0")
	}
	// Type default = "ip". Пишем только не-дефолт.
	if l.Type != "" && l.Type != "ip" {
		writeOption(b, "type", l.Type)
	}
	// OutType default = "dat".
	if l.OutType != "" && l.OutType != "dat" {
		writeOption(b, "output_type", l.OutType)
	}
	if l.Path != "" {
		writeOption(b, "path", l.Path)
	}
	if l.Tag != "" {
		writeOption(b, "tag", l.Tag)
	}
	if l.Interval > 0 {
		writeOption(b, "interval", strconv.Itoa(l.Interval))
	}
	if l.Timezone != "" {
		writeOption(b, "timezone", l.Timezone)
	}
	if l.At != "" {
		writeOption(b, "at", l.At)
	}
	if l.Proxy != "" {
		writeOption(b, "proxy", l.Proxy)
	}
	if l.UserAgent != "" {
		writeOption(b, "user_agent", l.UserAgent)
	}
	for _, h := range l.Headers {
		writeListOption(b, "header", h)
	}
	for _, s := range l.Sources {
		writeListOption(b, "source", s)
	}
	if l.SelectTag != "" {
		writeOption(b, "select_tag", l.SelectTag)
	}
	for _, a := range l.AttrFilter {
		writeListOption(b, "attr_filter", a)
	}
	for _, inc := range l.Include {
		writeListOption(b, "include", inc)
	}
	for _, exc := range l.Exclude {
		writeListOption(b, "exclude", exc)
	}
	if l.Aggregate {
		writeOption(b, "aggregate", "1")
	}
	if l.SplitMode != "" {
		writeOption(b, "split_mode", l.SplitMode)
	}
	if l.FormatVersion > 0 {
		writeOption(b, "format_version", strconv.Itoa(l.FormatVersion))
	}
	if l.FormatTarget != "" {
		writeOption(b, "format_target", l.FormatTarget)
	}

	b.WriteByte('\n')
}

func writeGroup(b *bytes.Buffer, g *Group) {
	// Анонимная группа в модели — валидное состояние, но
	// после перезаписи она становится недоступна по имени.
	// Пропускаем: такие группы появляются только из ручных
	// правок, а сохранение через UI создаёт их всегда
	// именованными.
	if g.Name == "" {
		return
	}

	b.WriteString("config group '")
	b.WriteString(g.Name)
	b.WriteString("'\n")

	for _, m := range g.Members {
		writeListOption(b, "member", m)
	}

	b.WriteByte('\n')
}

func writeHook(b *bytes.Buffer, h *Hook) {
	if h.Name != "" && ValidGroupName(h.Name) {
		b.WriteString("config hook '")
		b.WriteString(h.Name)
		b.WriteString("'\n")
	} else {
		b.WriteString("config hook\n")
		if h.Name != "" {
			writeOption(b, "name", h.Name)
		}
	}

	if !h.Enabled {
		writeOption(b, "enabled", "0")
	}
	if h.Type != "" {
		writeOption(b, "type", h.Type)
	}
	if h.Target != "" {
		writeOption(b, "target", h.Target)
	}
	if h.Action != "" && h.Action != "reload" {
		writeOption(b, "action", h.Action)
	}
	if h.Command != "" {
		writeOption(b, "command", h.Command)
	}
	if h.Debounce > 0 {
		writeOption(b, "debounce", strconv.Itoa(h.Debounce))
	}
	for _, l := range h.Lists {
		writeListOption(b, "list", l)
	}
	for _, g := range h.Groups {
		writeListOption(b, "group", g)
	}

	b.WriteByte('\n')
}

// ─── Опции ───────────────────────────────────────────────────

func writeOption(b *bytes.Buffer, key, value string) {
	b.WriteString("\toption ")
	b.WriteString(key)
	b.WriteByte(' ')
	b.WriteString(quoteSingle(value))
	b.WriteByte('\n')
}

func writeListOption(b *bytes.Buffer, key, value string) {
	b.WriteString("\tlist ")
	b.WriteString(key)
	b.WriteByte(' ')
	b.WriteString(quoteSingle(value))
	b.WriteByte('\n')
}

// quoteSingle экранирует значение одинарными кавычками.
//
// UCI использует шелл-подобный синтаксис: значение в одинарных
// кавычках — литерал, кроме символа ', который экранируется
// как '\”. Это позволяет безопасно писать URL с ?, &, =, %,
// пробелы, любые управляющие символы.
//
// Квотим всегда, даже простые значения вроде '1' — так файл
// выглядит одинаково, и не нужно думать о том, какие символы
// безопасны в голом виде.
func quoteSingle(v string) string {
	var b strings.Builder
	b.Grow(len(v) + 2)
	b.WriteByte('\'')
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == '\'' {
			// Закрыть кавычки, экранированный апостроф,
			// открыть снова.
			b.WriteString(`'\''`)
		} else {
			b.WriteByte(c)
		}
	}
	b.WriteByte('\'')
	return b.String()
}
