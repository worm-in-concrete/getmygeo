package list

import (
	"context"
	"fmt"
	"strings"

	"getmygeo/internal/getmygeo/app"
	"getmygeo/internal/protocol/wireframe"
	"getmygeo/internal/uci"
)

// ListRegistry is the narrow view of the configuration that list
// validators need: given a name, is there a list with that name?
//
// app.App implements this through its HasList method. Tests can
// fake it with a map.
type ListRegistry interface {
	HasList(name string) bool
}

// ─── Общие валидаторы имени ─────────────────────────────────────────────

// RequireName rejects requests whose name field is empty or
// contains characters that would be unsafe downstream.
//
// Generic with an extractor: list.get, list.inspect, list.delete,
// list.set all carry a name but their payload structs differ.
// Один экстрактор на тип — вызывающий передаёт функцию,
// достающую имя из конкретного payload'а.
//
// Проверка только формы строки. Существование списка —
// задача RequireExists / RequireUniqueList.
func RequireName[P any](extract func(P) string) wireframe.Validator[P] {
	return func(_ context.Context, _ wireframe.Caller, p P) error {
		name := extract(p)
		if name == "" {
			return fmt.Errorf("list name is required")
		}
		if !validListName(name) {
			return fmt.Errorf("list name contains unsupported characters")
		}
		return nil
	}
}

// RequireExists rejects requests for a list that is not in the
// current configuration.
//
// The extractor parameter lets the same factory serve several
// payload types: list.get and list.inspect both carry a Name, but
// their payload structs are different.
//
// The check runs against the live configuration on every call.
// A list that existed at daemon startup but was removed through
// LuCI and reload is not found here — which is the correct
// behaviour for a lookup command.
func RequireExists[P any](
	extract func(P) string,
	reg ListRegistry,
) wireframe.Validator[P] {
	return func(_ context.Context, _ wireframe.Caller, p P) error {
		name := extract(p)
		if !reg.HasList(name) {
			return fmt.Errorf("list %q not found", name)
		}
		return nil
	}
}

// ─── CRUD-валидаторы ────────────────────────────────────────────────────

// RequireUniqueList rejects list.create for a name that is
// already present in the configuration.
//
// AddList's duplicate check would also catch this, but it runs
// inside the mutator — after the config has been loaded and
// modified. Failing at the validator layer keeps the error
// close to the request and avoids a config round-trip for a
// request that cannot succeed.
func RequireUniqueList(a *app.App) wireframe.Validator[SetPayload] {
	return func(_ context.Context, _ wireframe.Caller, p SetPayload) error {
		if a.HasList(p.Name) {
			return fmt.Errorf("list %q already exists", p.Name)
		}
		return nil
	}
}

// RequireUniqueTarget rejects list.create or list.set when the resulting
// compiled target path collides with another configured list.
func RequireUniqueTarget(a *app.App, isCreate bool) wireframe.Validator[SetPayload] {
	return func(_ context.Context, _ wireframe.Caller, p SetPayload) error {
		if a.Config == nil {
			return nil
		}
		var outDirs, cfgDirs []string
		if p.OutType == "srs" {
			cfgDirs = a.SandboxRoots("srs")
		} else {
			outDirs = a.SandboxRoots(p.OutType)
		}
		targetRaw := uci.ResolveTargetPath(p.Name, p.OutType, p.Path, outDirs, cfgDirs)
		candCanon := uci.CanonicalTargetPath(targetRaw)
		if candCanon == "" {
			return nil
		}
		for _, existing := range a.Config.Lists() {
			if !isCreate && existing.Name == p.Name {
				continue
			}
			if existing.Target == "" {
				continue
			}
			if uci.CanonicalTargetPath(existing.Target) == candCanon {
				return fmt.Errorf("target path %q overlaps with list %q", targetRaw, existing.Name)
			}
		}
		return nil
	}
}

// RequireDeleteExists rejects list.delete for a list that is
// not in the configuration.
//
// Separate from the generic RequireExists because the payload
// type differs; the rule is the same.
func RequireDeleteExists(a *app.App) wireframe.Validator[DeletePayload] {
	return func(_ context.Context, _ wireframe.Caller, p DeletePayload) error {
		if !a.HasList(p.Name) {
			return fmt.Errorf("list %q not found", p.Name)
		}
		return nil
	}
}

// ValidateListPayload applies the same field rules the UCI parser
// uses when reading the config: name format, URL non-empty,
// type/output_type enumeration, at and timezone formats,
// interval sign.
//
// Реализация — на стороне uci.ValidateList, чтобы правила
// существовали в одном месте. Здесь только сборка временного
// *uci.List из payload'а и передача в валидатор.
//
// Не проверяет существование списка, не проверяет path на
// принадлежность sandbox'у, не проверяет группу: всё это
// отдельные валидаторы в цепочке.
func ValidateListPayload(_ context.Context, _ wireframe.Caller, p SetPayload) error {
	if !uci.ValidListName(p.Name) {
		return fmt.Errorf("invalid list name %q", p.Name)
	}
	l := &uci.List{
		Name:     p.Name,
		URL:      p.URL,
		Type:     p.Type,
		OutType:  p.OutType,
		Path:     p.Path,
		Tag:      p.Tag,
		Interval: p.Interval,
		Timezone: p.Timezone,
		At:       p.At,
	}
	if p.Proxy != nil {
		l.Proxy = *p.Proxy
	}
	if p.UserAgent != nil {
		l.UserAgent = *p.UserAgent
	}
	if p.Headers != nil {
		l.Headers = *p.Headers
	}
	if p.Sources != nil {
		l.Sources = *p.Sources
	}
	if p.SelectTag != nil {
		l.SelectTag = *p.SelectTag
	}
	if p.AttrFilter != nil {
		l.AttrFilter = *p.AttrFilter
	}
	if p.Include != nil {
		l.Include = *p.Include
	}
	if p.Exclude != nil {
		l.Exclude = *p.Exclude
	}
	if p.Aggregate != nil {
		l.Aggregate = *p.Aggregate
	}
	if p.SplitMode != nil {
		l.SplitMode = *p.SplitMode
	}
	if p.FormatVersion != nil {
		l.FormatVersion = *p.FormatVersion
	}
	if p.FormatTarget != nil {
		l.FormatTarget = *p.FormatTarget
	}
	return uci.ValidateList(l)
}

// RequireSandboxPath rejects a custom path that lies outside the
// sandbox roots for the requested output type.
//
// Корни запрашиваются у App на каждый вызов: конфиг может
// поменяться между валидацией и записью, но для пользователя
// разница незаметна — актуальные на момент проверки корни.
//
// Пустой path валиден: значит «использовать дефолт».
//
// Проверка лексическая: путь сравнивается с корнем по
// префиксу. Что файл действительно окажется внутри после
// создания — гарантирует sandbox в момент записи, не этот
// валидатор.
func RequireSandboxPath(a *app.App) wireframe.Validator[SetPayload] {
	return func(_ context.Context, _ wireframe.Caller, p SetPayload) error {
		if p.Path == "" {
			return nil
		}
		if !strings.HasPrefix(p.Path, "/") {
			return fmt.Errorf("path %q must be absolute", p.Path)
		}
		roots := a.SandboxRoots(p.OutType)
		clean := strings.TrimRight(p.Path, "/")
		for _, r := range roots {
			rr := strings.TrimRight(r, "/")
			if rr == "" {
				continue
			}
			if clean == rr || strings.HasPrefix(clean, rr+"/") {
				return nil
			}
		}
		return fmt.Errorf("path %q is outside sandbox: allowed %v",
			p.Path, roots)
	}
}

// ─── Вспомогательное ────────────────────────────────────────────────────

// validListName reports whether a name uses only the character
// set that is safe in file names, log entries, and map keys.
//
// The allowed set matches what the UCI schema accepts in the
// config. Keeping the two identical means the CLI cannot construct
// a name that the config layer would reject.
//
// Duplicate of uci.ValidListName — exists as a local helper so
// this file doesn't need to import uci just for one predicate.
// Если правила разойдутся, победит uci.ValidListName, потому
// что именно он применяется на входе файла.
func validListName(name string) bool {
	if len(name) == 0 || len(name) > 64 || name == "." || name == ".." {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z',
			c >= 'A' && c <= 'Z',
			c >= '0' && c <= '9',
			c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}
