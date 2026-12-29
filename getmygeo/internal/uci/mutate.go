package uci

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"getmygeo/internal/canonical"
)

// Мутации конфигурации. Все операции принимают *Config,
// меняют его in-memory и возвращают ошибку. Запись в файл —
// отдельный шаг (Encode + WriteAtomic), вызывающий после
// успешной мутации.
//
// Разделение существует по одной причине: тесты. Мутации
// проверяются без файловой системы, кодирование — без
// мутаций. Атомарная запись — отдельный третий слой.

// ─── Список ─────────────────────────────────────────────────

// FindGroup возвращает группу с указанным именем, или nil.
func (c *Config) FindGroup(name string) *Group {
	for i := range c.Groups {
		if c.Groups[i].Name == name {
			return &c.Groups[i]
		}
	}
	return nil
}

// AddList добавляет новую секцию database.
//
// Проверяет: имя невалидно, имя занято, поля не проходят
// ValidateList. Группа не проверяется — членство в группе
// хранится в Group.Members, не в списке, и устанавливается
// отдельным вызовом SetListGroup.
func (c *Config) AddList(l *List) error {
	if !ValidListName(l.Name) {
		return fmt.Errorf("invalid list name %q", l.Name)
	}
	if c.FindList(l.Name) != nil {
		return fmt.Errorf("list %q already exists", l.Name)
	}
	if err := ValidateList(l); err != nil {
		return err
	}
	if other, target, conflict := c.FindTargetConflict(l, ""); conflict {
		return fmt.Errorf("target path %q overlaps with list %q", target, other)
	}
	c.Lists = append(c.Lists, *l)
	return nil
}

// ReplaceList заменяет все поля списка с именем oldName на
// значения из newList.
//
// Если newList.Name отличается от oldName — это rename:
// список в cfg.Lists меняет имя, и все упоминания старого
// имени в групповых member'ах заменяются на новое. Сами
// группы при этом сохраняются, списки остаются в тех же
// группах.
//
// Проверки: oldName существует, новое имя валидно и не занято
// (кроме случая, когда это тот же список), поля проходят
// ValidateList.
func (c *Config) ReplaceList(oldName string, newList *List) error {
	i := c.indexOfList(oldName)
	if i < 0 {
		return fmt.Errorf("list %q not found", oldName)
	}
	if !ValidListName(newList.Name) {
		return fmt.Errorf("invalid list name %q", newList.Name)
	}
	if newList.Name != oldName {
		if c.FindList(newList.Name) != nil {
			return fmt.Errorf("list %q already exists", newList.Name)
		}
	}
	if err := ValidateList(newList); err != nil {
		return err
	}
	if other, target, conflict := c.FindTargetConflict(newList, oldName); conflict {
		return fmt.Errorf("target path %q overlaps with list %q", target, other)
	}

	c.Lists[i] = *newList

	if newList.Name != oldName {
		for g := range c.Groups {
			ms := c.Groups[g].Members
			for j := range ms {
				if ms[j] == oldName {
					ms[j] = newList.Name
				}
			}
		}
		for h := range c.Hooks {
			ls := c.Hooks[h].Lists
			for j := range ls {
				if ls[j] == oldName {
					ls[j] = newList.Name
				}
			}
		}
	}
	return nil
}

// RemoveList удаляет список и вычищает его имя из всех
// групп. Файл на диске не трогается: удаление конфигурации
// и удаление артефакта — разные операции.
func (c *Config) RemoveList(name string) error {
	i := c.indexOfList(name)
	if i < 0 {
		return fmt.Errorf("list %q not found", name)
	}
	c.Lists = append(c.Lists[:i], c.Lists[i+1:]...)

	for g := range c.Groups {
		ms := c.Groups[g].Members
		out := ms[:0]
		for _, m := range ms {
			if m != name {
				out = append(out, m)
			}
		}
		c.Groups[g].Members = out
	}
	for h := range c.Hooks {
		ls := c.Hooks[h].Lists
		out := ls[:0]
		for _, m := range ls {
			if m != name {
				out = append(out, m)
			}
		}
		c.Hooks[h].Lists = out
	}
	return nil
}

// SetListGroup устанавливает членство списка в группе.
//
//   - groupName == ""  — список убирается из всех групп;
//   - groupName != ""  — список убирается из всех групп и
//     добавляется в указанную. Группа должна существовать.
//
// Идемпотентна: повторный вызов с тем же значением не меняет
// состояние.
func (c *Config) SetListGroup(listName, groupName string) error {
	if c.FindList(listName) == nil {
		return fmt.Errorf("list %q not found", listName)
	}
	if groupName != "" && c.FindGroup(groupName) == nil {
		return fmt.Errorf("group %q not found", groupName)
	}

	// Сначала убираем из всех групп.
	for g := range c.Groups {
		ms := c.Groups[g].Members
		out := ms[:0]
		for _, m := range ms {
			if m != listName {
				out = append(out, m)
			}
		}
		c.Groups[g].Members = out
	}

	if groupName == "" {
		return nil
	}

	g := c.FindGroup(groupName)
	g.Members = append(g.Members, listName)
	return nil
}

func (c *Config) indexOfList(name string) int {
	for i := range c.Lists {
		if c.Lists[i].Name == name {
			return i
		}
	}
	return -1
}

// ─── Группа ─────────────────────────────────────────────────

// AddGroup добавляет новую секцию group с пустым составом.
// Проверяет: имя валидно, имя не занято.
func (c *Config) AddGroup(g *Group) error {
	if !ValidGroupName(g.Name) {
		return fmt.Errorf("invalid group name %q", g.Name)
	}
	if c.FindGroup(g.Name) != nil {
		return fmt.Errorf("group %q already exists", g.Name)
	}
	if g.Members == nil {
		g.Members = []string{}
	}
	c.Groups = append(c.Groups, *g)
	return nil
}

// ReplaceGroup переименовывает группу. Состав (Members)
// остаётся у неё же: rename не двигает списки.
//
// Пустое newName запрещено: анонимная группа недоступна по
// имени, а после перезаписи конфига потеряла бы связь со
// своими member'ами.
func (c *Config) ReplaceGroup(oldName, newName string) error {
	i := c.indexOfGroup(oldName)
	if i < 0 {
		return fmt.Errorf("group %q not found", oldName)
	}
	if !ValidGroupName(newName) {
		return fmt.Errorf("invalid group name %q", newName)
	}
	if newName != oldName {
		if c.FindGroup(newName) != nil {
			return fmt.Errorf("group %q already exists", newName)
		}
	}
	c.Groups[i].Name = newName
	if newName != oldName {
		for h := range c.Hooks {
			gs := c.Hooks[h].Groups
			for j := range gs {
				if gs[j] == oldName {
					gs[j] = newName
				}
			}
		}
	}
	return nil
}

// RemoveGroup удаляет группу. Списки, которые в неё входили,
// остаются в конфиге и становятся Ungrouped — их имена
// просто перестают упоминаться в любом Group.Members.
//
// Явной очистки member'ов не требуется: удаляемая группа
// уносит свой список с собой.
func (c *Config) RemoveGroup(name string) error {
	i := c.indexOfGroup(name)
	if i < 0 {
		return fmt.Errorf("group %q not found", name)
	}
	c.Groups = append(c.Groups[:i], c.Groups[i+1:]...)
	for h := range c.Hooks {
		gs := c.Hooks[h].Groups
		out := gs[:0]
		for _, m := range gs {
			if m != name {
				out = append(out, m)
			}
		}
		c.Hooks[h].Groups = out
	}
	return nil
}

func (c *Config) indexOfGroup(name string) int {
	for i := range c.Groups {
		if c.Groups[i].Name == name {
			return i
		}
	}
	return -1
}

// ─── Валидация ──────────────────────────────────────────────

// Списки допустимых значений вынесены в переменные, чтобы
// использовать их и в schema.go, и в ValidateList ниже.
// Дублирование строк рано или поздно расходится.
var (
	ValidListTypes   = []string{"ip", "domain"}
	ValidOutTypes    = []string{"plain", "dat", "srs", "mrs", "json", "dnsmasq", "nftables", "adblock", "mihomo"}
	ValidSplitModes  = []string{"domain", "ip"}
	ValidHookTypes   = []string{"service", "dae", "shell", "script"}
	ValidHookActions = []string{"reload", "restart", "start", "stop", "reopen"}
)

// ValidListName проверяет имя списка. Правила совпадают с
// тем, что в schema: буквы, цифры, точка, дефис,
// подчёркивание; длина 1–64.
func ValidListName(name string) bool {
	if len(name) == 0 || len(name) > 64 || name == "." || name == ".." {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !isIdentChar(name[i]) {
			return false
		}
	}
	return true
}

// ValidGroupName проверяет имя группы. Отличие от
// ValidListName — запрет на точку: имя группы попадает в
// синтаксис UCI как имя секции (config group 'media'), а
// точка в имени секции разрывает path-адресацию uci get.
// Буквы, цифры, дефис, подчёркивание; длина 1–64.
func ValidGroupName(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '.' {
			return false
		}
		if !isIdentChar(c) {
			return false
		}
	}
	return true
}

func isIdentChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z',
		c >= 'A' && c <= 'Z',
		c >= '0' && c <= '9',
		c == '.', c == '_', c == '-':
		return true
	}
	return false
}

// ValidateList проверяет поля списка без привязки к UCI.
// Используется в CRUD-операциях: клиент прислал payload, его
// поля нужно проверить теми же правилами, что применяет
// парсер при чтении конфига.
//
// URL проверяется только на непустоту — синтаксический разбор
// URL делает сам pipeline при fetch. Ранняя проверка тут
// могла бы отвергнуть file:// или относительный путь, которые
// pipeline поддерживает.
func ValidateList(l *List) error {
	if strings.TrimSpace(l.URL) == "" && len(l.Sources) == 0 {
		return fmt.Errorf("url is required")
	}
	if l.Type != "" && !contains(ValidListTypes, l.Type) {
		return fmt.Errorf("invalid type %q", l.Type)
	}
	if l.OutType != "" && !contains(ValidOutTypes, l.OutType) {
		return fmt.Errorf("invalid output_type %q", l.OutType)
	}
	if l.SplitMode != "" && !contains(ValidSplitModes, l.SplitMode) {
		return fmt.Errorf("invalid split_mode %q", l.SplitMode)
	}
	if l.Interval < 0 {
		return fmt.Errorf("interval must be >= 0")
	}
	if l.At != "" {
		if _, err := time.Parse("15:04", l.At); err != nil {
			return fmt.Errorf("invalid at %q: expected HH:MM", l.At)
		}
	}
	if l.Timezone != "" {
		if _, err := time.LoadLocation(l.Timezone); err != nil {
			return fmt.Errorf("invalid timezone %q", l.Timezone)
		}
	}
	if err := ValidateProxy(l.Proxy); err != nil {
		return err
	}
	if err := ValidateUserAgent(l.UserAgent); err != nil {
		return err
	}
	if err := ValidateHeaders(l.Headers); err != nil {
		return err
	}
	if err := validateNoControl("select_tag", l.SelectTag); err != nil {
		return err
	}
	for _, s := range l.Sources {
		if strings.TrimSpace(s) == "" {
			return fmt.Errorf("invalid source: empty entry")
		}
		if err := validateNoControl("source", s); err != nil {
			return err
		}
	}
	if _, err := canonical.ParseAttrFilter(l.AttrFilter); err != nil {
		return err
	}
	for _, line := range l.Include {
		if _, _, err := canonical.ParseLine(line); err != nil {
			return fmt.Errorf("invalid include rule %q: %w", line, err)
		}
	}
	for _, line := range l.Exclude {
		if _, _, err := canonical.ParseLine(line); err != nil {
			return fmt.Errorf("invalid exclude rule %q: %w", line, err)
		}
	}
	if l.FormatVersion != 0 && (l.FormatVersion < 1 || l.FormatVersion > 3) {
		return fmt.Errorf("invalid format_version %d: want 1..3", l.FormatVersion)
	}
	if err := validateNoControl("format_target", l.FormatTarget); err != nil {
		return err
	}
	return nil
}

func validateNoControl(field, s string) error {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return fmt.Errorf("invalid %s: contains control character", field)
		}
	}
	return nil
}

// ValidServiceName verifies that an init.d service name contains only safe
// identifier characters and cannot traverse paths.
func ValidServiceName(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	if strings.Contains(name, "..") || name[0] == '.' || name[0] == '-' {
		return false
	}
	for i := 0; i < len(name); i++ {
		if !isIdentChar(name[i]) {
			return false
		}
	}
	return true
}

// ValidateHook verifies a hook section before execution or persistence.
func ValidateHook(h *Hook) error {
	if !ValidListName(h.Name) {
		return fmt.Errorf("invalid hook name %q", h.Name)
	}
	if !contains(ValidHookTypes, h.Type) {
		return fmt.Errorf("invalid hook type %q", h.Type)
	}
	action := h.Action
	if action == "" {
		action = "reload"
	}
	if !contains(ValidHookActions, action) {
		return fmt.Errorf("invalid hook action %q", action)
	}
	if h.Debounce < 0 || h.Debounce > 300 {
		return fmt.Errorf("invalid hook debounce %d: want 0..300", h.Debounce)
	}
	switch h.Type {
	case "service":
		if !ValidServiceName(h.Target) {
			return fmt.Errorf("invalid service target %q", h.Target)
		}
	case "dae":
		if action != "reload" && action != "restart" {
			return fmt.Errorf("invalid dae hook action %q: want reload or restart", action)
		}
	case "shell":
		if strings.TrimSpace(h.Command) == "" {
			return fmt.Errorf("shell hook command is required")
		}
		if strings.ContainsRune(h.Command, 0) {
			return fmt.Errorf("invalid shell hook command: contains NUL byte")
		}
	case "script":
		if strings.TrimSpace(h.Target) == "" {
			return fmt.Errorf("script hook target is required")
		}
		if strings.ContainsRune(h.Target, 0) {
			return fmt.Errorf("invalid script hook target: contains NUL byte")
		}
	}
	return nil
}

// ValidateProxy checks an optional HTTP/HTTPS/SOCKS5 proxy URL.
func ValidateProxy(raw string) error {
	if raw == "" {
		return nil
	}
	if strings.ContainsAny(raw, "\r\n") {
		return fmt.Errorf("invalid proxy URL: contains newline")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid proxy URL %q: %w", raw, err)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
	default:
		return fmt.Errorf("unsupported proxy scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("invalid proxy URL %q: missing host", raw)
	}
	return nil
}

// ValidateUserAgent rejects control characters that could inject headers.
func ValidateUserAgent(ua string) error {
	if strings.ContainsAny(ua, "\r\n") {
		return fmt.Errorf("invalid user_agent: contains newline")
	}
	return nil
}

// ParseHeaderLine parses a "Name: Value" HTTP header line and rejects
// CRLF injection, invalid header token characters, and unsafe hop-by-hop
// or framing overrides.
func ParseHeaderLine(line string) (name, value string, err error) {
	if strings.ContainsAny(line, "\r\n") {
		return "", "", fmt.Errorf("invalid header: contains newline")
	}
	k, v, ok := strings.Cut(line, ":")
	if !ok {
		return "", "", fmt.Errorf("invalid header %q: expected Name: Value", line)
	}
	name = strings.TrimSpace(k)
	value = strings.TrimSpace(v)
	if name == "" {
		return "", "", fmt.Errorf("invalid header %q: empty name", line)
	}
	for i := 0; i < len(name); i++ {
		if !isHTTPTokenChar(name[i]) {
			return "", "", fmt.Errorf("invalid header name %q", name)
		}
	}
	switch strings.ToLower(name) {
	case "host", "content-length", "transfer-encoding", "connection":
		return "", "", fmt.Errorf("header %q cannot be overridden", name)
	}
	return name, value, nil
}

// ValidateHeaders validates all configured custom HTTP header lines.
func ValidateHeaders(headers []string) error {
	for _, line := range headers {
		if _, _, err := ParseHeaderLine(line); err != nil {
			return err
		}
	}
	return nil
}

// isHTTPTokenChar matches RFC 9110 tchar bytes.
func isHTTPTokenChar(c byte) bool {
	if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
		return true
	}
	switch c {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
