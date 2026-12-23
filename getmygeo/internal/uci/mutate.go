package uci

import (
	"fmt"
	"strings"
	"time"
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
	ValidListTypes = []string{"ip", "domain"}
	ValidOutTypes  = []string{"plain", "dat", "srs"}
)

// ValidListName проверяет имя списка. Правила совпадают с
// тем, что в schema: буквы, цифры, точка, дефис,
// подчёркивание; длина 1–64.
func ValidListName(name string) bool {
	if len(name) == 0 || len(name) > 64 {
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
	if strings.TrimSpace(l.URL) == "" {
		return fmt.Errorf("url is required")
	}
	if l.Type != "" && !contains(ValidListTypes, l.Type) {
		return fmt.Errorf("invalid type %q", l.Type)
	}
	if l.OutType != "" && !contains(ValidOutTypes, l.OutType) {
		return fmt.Errorf("invalid output_type %q", l.OutType)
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
	return nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}