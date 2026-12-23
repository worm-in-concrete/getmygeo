package uci

import (
	"fmt"
	"os"
	"path/filepath"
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
// Явный chmod 0644 нужен, чтобы файл читался не только
// владельцем — конфиг читают разные утилиты и LuCI.
//
// Владелец наследуется от процесса: на OpenWRT демон
// работает от root, файл остаётся root:root. Смена владельца
// на лету не нужна — демон пишет свои же файлы.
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
	if err := os.Chmod(tmpName, 0644); err != nil {
		return fmt.Errorf("uci: chmod temp: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("uci: rename: %w", err)
	}

	success = true
	return nil
}