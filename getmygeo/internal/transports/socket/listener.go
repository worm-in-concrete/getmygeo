// Package socket реализует транспортный слой для wireframe-панели:
// приём запросов по unix-сокету, их парсинг в wireframe.Request,
// вызов Panel.Execute и отправку ответа обратно.
//
// Файл listener.go отвечает только за жизненный цикл сокета:
// создание, проверку конфликтов, удаление при закрытии.
// Парсинг запросов и вызов панели живут в отдельных файлах пакета.
package socket

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"getmygeo/internal/logging"
)

const (
	// defaultMode — права на сокет-файл. 0660 означает «владелец
	// и группа», что исключает подключение посторонних процессов
	// от имени других пользователей. На OpenWRT демон и rpcd
	// работают от root — им это не мешает.
	defaultMode os.FileMode = 0660

	// dirMode — права на директорию, если её приходится создавать.
	dirMode os.FileMode = 0755

	// staleCheckTimeout — сколько ждать на Dial при проверке
	// существующего сокет-файла. Слишком маленькое значение
	// может дать ложное «мёртвый сокет», слишком большое —
	// замедлит старт демона. 200 мс достаточно для локального
	// unix-соединения, даже на медленном роутере.
	staleCheckTimeout = 200 * time.Millisecond
)

// ListenerConfig — параметры открытия сокета.
type ListenerConfig struct {
	// Path — путь к unix-сокету. Обязателен.
	Path string

	// Mode — права на сокет-файл. Если 0 — используется defaultMode.
	Mode os.FileMode

	// Chown enables explicit ownership assignment after bind.
	Chown    bool
	OwnerUID int
	OwnerGID int
}

// Listener управляет жизненным циклом unix-сокета.
//
// Он не обрабатывает соединения: метод Accept возвращает net.Conn,
// а что с ним делать — забота вызывающего кода (обычно Serve
// запускает горутину serveConn на каждое соединение).
//
// Listener идемпотентен по Close: повторный вызов не паникует
// и не возвращает ошибку.
type Listener struct {
	path     string
	mode     os.FileMode
	chown    bool
	ownerUID int
	ownerGID int
	ownsFile bool
	ln       *net.UnixListener

	mu     sync.Mutex
	closed bool
}

// NewListener создаёт Listener, но не открывает сокет.
// Для открытия нужно вызвать Open.
//
// Panics on empty Path: это ошибка программиста, обнаруженная
// до старта accept-loop, а не рантайм-ситуация.
func NewListener(cfg ListenerConfig) *Listener {
	if cfg.Path == "" {
		panic("socket: NewListener with empty path")
	}
	mode := cfg.Mode
	if mode == 0 {
		mode = defaultMode
	}
	return &Listener{
		path:     cfg.Path,
		mode:     mode,
		chown:    cfg.Chown,
		ownerUID: cfg.OwnerUID,
		ownerGID: cfg.OwnerGID,
		ownsFile: true,
	}
}

// NewListenerFromFile wraps an inherited Unix listener descriptor passed by
// the parent broker. Closing it does not unlink the socket path.
func NewListenerFromFile(f *os.File, path string) (*Listener, error) {
	if f == nil {
		return nil, fmt.Errorf("socket: nil listener file")
	}
	ln, err := net.FileListener(f)
	_ = f.Close()
	if err != nil {
		return nil, fmt.Errorf("socket: file listener %s: %w", path, err)
	}
	uln, ok := ln.(*net.UnixListener)
	if !ok {
		_ = ln.Close()
		return nil, fmt.Errorf("socket: inherited fd for %s is not a unix listener", path)
	}
	uln.SetUnlinkOnClose(false)
	return &Listener{
		path:     path,
		ln:       uln,
		ownsFile: false,
	}, nil
}

// Open создаёт unix-сокет и начинает принимать входящие соединения.
//
// Последовательность:
//  1. Создаётся родительская директория, если её нет.
//  2. Проверяется, не занят ли путь живым сокетом.
//     - Если Dial успешен — возвращается «daemon already running».
//     - Если файл существует, но Dial не проходит — это stale
//     файл от прошлого краха. Он удаляется.
//     - Если файл существует, но это не сокет — ошибка (чтобы
//     не снести случайно чужой файл).
//  3. Выполняется net.Listen("unix", path).
//  4. Устанавливаются права на сокет-файл.
//
// Open нельзя вызывать дважды на одном Listener без Close между
// вызовами. Повторный вызов вернёт ошибку.
func (l *Listener) Open() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.ln != nil {
		return fmt.Errorf("socket: already open on %s", l.path)
	}

	logging.L.Debug("socket: opening listener", "path", l.path, "mode", l.mode)

	// Директория: /var/run/getmygeo.sock требует, чтобы /var/run
	// существовал. На dev-хосте он может отсутствовать; на OpenWRT
	// есть всегда, но проверка стоит копейки.
	if dir := filepath.Dir(l.path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, dirMode); err != nil {
			logging.L.Error("socket: cannot create parent dir",
				"dir", dir, "err", err)
			return fmt.Errorf("socket: mkdir %s: %w", dir, err)
		}
	}

	if err := l.probeStale(); err != nil {
		return err
	}

	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: l.path, Net: "unix"})
	if err != nil {
		logging.L.Error("socket: listen failed", "path", l.path, "err", err)
		return fmt.Errorf("socket: listen %s: %w", l.path, err)
	}

	if l.chown {
		if err := os.Chown(l.path, l.ownerUID, l.ownerGID); err != nil {
			logging.L.Warn("socket: chown failed",
				"path", l.path, "uid", l.ownerUID, "gid", l.ownerGID, "err", err)
		}
	}

	if err := os.Chmod(l.path, l.mode); err != nil {
		// Chmod не критичен для работы, но важен для безопасности.
		// Логируем Warn и продолжаем — сокет уже создан, закрывать
		// его из-за прав было бы хуже.
		logging.L.Warn("socket: chmod failed",
			"path", l.path, "mode", l.mode, "err", err)
	}

	l.ln = ln
	logging.L.Info("socket: listening", "path", l.path, "mode", l.mode)
	return nil
}

// File returns a duplicated *os.File for passing this listener to a child
// process via exec.Cmd.ExtraFiles.
func (l *Listener) File() (*os.File, error) {
	l.mu.Lock()
	ln := l.ln
	l.mu.Unlock()
	if ln == nil {
		return nil, net.ErrClosed
	}
	return ln.File()
}

// probeStale проверяет, не занят ли путь живым процессом.
//
// Вызывается под l.mu, поэтому не должен трогать поля Listener
// иначе как через уже захваченный замок.
func (l *Listener) probeStale() error {
	info, err := os.Stat(l.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("socket: stat %s: %w", l.path, err)
	}

	// Защита от «снести чужой файл». Если по этому пути лежит
	// что-то, что не сокет — вероятно, ошибка конфигурации или
	// конфликт с другим сервисом. Удалять такое нельзя.
	if info.Mode()&os.ModeSocket == 0 {
		logging.L.Error("socket: path occupied by non-socket",
			"path", l.path, "mode", info.Mode())
		return fmt.Errorf("socket: %s exists but is not a socket", l.path)
	}

	logging.L.Debug("socket: file exists, probing", "path", l.path)

	conn, err := net.DialTimeout("unix", l.path, staleCheckTimeout)
	if err == nil {
		conn.Close()
		logging.L.Error("socket: daemon already running", "path", l.path)
		return fmt.Errorf("socket: %s is alive (daemon already running)", l.path)
	}

	logging.L.Warn("socket: removing stale file",
		"path", l.path, "dial_err", err)
	if err := os.Remove(l.path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("socket: remove stale %s: %w", l.path, err)
	}
	return nil
}

// Accept принимает одно входящее соединение.
//
// Возвращает net.Conn или ошибку. После Close возвращает
// net.ErrClosed — это нормальный признак того, что accept-loop
// должен завершиться.
func (l *Listener) Accept() (net.Conn, error) {
	l.mu.Lock()
	ln := l.ln
	l.mu.Unlock()

	if ln == nil {
		return nil, net.ErrClosed
	}

	conn, err := ln.Accept()
	if err != nil {
		return nil, err
	}

	logging.L.Debug("socket: accepted connection",
		"remote", conn.RemoteAddr().String())
	return conn, nil
}

// Close закрывает listener и удаляет сокет-файл.
//
// Идемпотентен: повторный вызов возвращает nil.
//
// Удаление файла формально делает сам net.UnixListener
// (unlink-on-close включён по умолчанию), но мы дублируем
// операцию явно — на случай, если кто-то в будущем вызовет
// SetUnlinkOnClose(false) или пересоздаст listener из
// существующего файла через FileListener.
func (l *Listener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed {
		return nil
	}
	l.closed = true

	var firstErr error

	if l.ln != nil {
		if err := l.ln.Close(); err != nil {
			firstErr = err
		}
		l.ln = nil
	}

	if l.ownsFile {
		if err := os.Remove(l.path); err != nil && !os.IsNotExist(err) {
			if firstErr == nil {
				firstErr = err
			}
		}
	}

	logging.L.Info("socket: closed", "path", l.path)
	return firstErr
}

// Path возвращает путь к сокету.
func (l *Listener) Path() string {
	return l.path
}
