package uci

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// WriteAtomic записывает data в path атомарно: временный файл
// в той же директории, fsync, rename.
//
// # Гарантия
//
// Читатель видит либо старую версию файла, либо новую целиком.
// Промежуточное состояние (файл записан наполовину, обрезан
// из-за нехватки места, оставлен после kill) недостижимо,
// потому что видимое имя path меняется одним неделимым
// вызовом rename. Rename атомарен на любой POSIX-ФС при
// условии, что источник и цель в одном томе — а они в одной
// директории, значит в одном томе.
//
// # fsync
//
// Перед rename содержимое временного файла синхронизируется
// с диском. Без этого ядро могло бы применить rename
// (метаданные синхронизируются быстрее) до того, как блоки
// данных окажутся на носителе — и после внезапного
// выключения файл был бы с правильным именем, но с мусором
// внутри. fsync снимает эту гонку.
//
// # Права и владелец
//
// Временный файл создаётся os.CreateTemp с правами 0600.
// Если целевой файл уже существует, сохраняются его права
// доступа и владелец (на Unix при запуске от root), чтобы
// защищённый конфиг (например 0640 root:getmygeo) не стал
// снова world-readable после перезаписи. Для нового файла
// используется 0644.
func WriteAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("uci: mkdir %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".getmygeo-*.tmp")
	if err != nil {
		return fmt.Errorf("uci: create temp: %w", err)
	}
	tmpName := tmp.Name()

	// На любом выходе с ошибкой временный файл удаляется.
	// На успешном — переименован, удалять нечего.
	success := false
	defer func() {
		if !success {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("uci: write temp: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("uci: sync temp: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("uci: close temp: %w", err)
	}
	if err := preserveFileMeta(path, tmpName); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("uci: rename: %w", err)
	}

	success = true
	return nil
}

// CleanTempFiles removes orphaned .getmygeo-*.tmp files left beside configPath
// after an unclean shutdown. Non-matching files and directories are left untouched.
func CleanTempFiles(configPath string) int {
	if configPath == "" {
		return 0
	}
	dir := filepath.Dir(configPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, ".getmygeo-") || !strings.HasSuffix(name, ".tmp") {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err == nil {
			removed++
		}
	}
	return removed
}
