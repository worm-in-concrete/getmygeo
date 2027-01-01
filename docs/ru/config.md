# Конфигурация и команды сервиса

[← К README](../../README.ru.md)

Основная конфигурация хранится в `/etc/config/getmygeo` (формат UCI). Готовый пример лежит в [`getmygeo/openwrt/config.sample`](../../getmygeo/openwrt/config.sample). После ручной правки проверьте файл командой `getmygeo check`.

## Секция `global`

| Параметр | По умолчанию | Описание |
| --- | --- | --- |
| `debug` | `0` | Подробное логирование |
| `auto_update` | `1` | Автоматическое обновление по расписанию |
| `update_on_boot` | `1` | Запуск проверки обновлений при старте |
| `update_interval` | `360` | Глобальный интервал обновления (в минутах, ≥ 1) |
| `timezone` | — | Часовой пояс IANA (например, `Europe/Moscow`) |
| `proxy` | — | Глобальный прокси (`http://`, `https://`, `socks5://`, `socks5h://`) |
| `user_agent` | — | Пользовательский заголовок `User-Agent` |
| `daemon_user` | `getmygeo` | Непривилегированный пользователь рабочего процесса |
| `timeout` | `300` | Таймаут HTTP-запроса (секунды, ≥ 1) |
| `retries` | `2` | Число повторов при временных сбоях (0–10) |
| `max_download_mb` | `256` | Максимальный размер загрузки источника (MiB, ≥ 1) |
| `max_drop_pct` | `80` | Максимально допустимое падение числа записей (1–99%) |
| `chunk_mem_mb` | `4` | Бюджет ОЗУ для внешней сортировки (1–2048 MiB) |
| `max_tmp_mb` | `0` | Лимит временных файлов при сортировке (MiB; `0` — без лимита) |

## Секция `sandbox`

Несколько путей задаются через запятую или повторяющимися строками `list`:

- `path_tmp_dir` — временные файлы и сортировка.
- `path_output_dir` — готовые файлы списков (кроме `srs`).
- `path_configs_dir` — готовые файлы `srs`.
- `path_state_dir` — каталог для `state.json` (по умолчанию `/var/lib/getmygeo`).
- `path_input_dir` — локальные входные файлы (только чтение).

После изменения путей `sandbox` или `daemon_user` нужен перезапуск службы (`/etc/init.d/getmygeo restart`).

## Секция `database` (список)

| Параметр | Описание |
| --- | --- |
| `name` | Имя списка (если без точки — расширение подставится по `output_type`) |
| `enabled` | Включён ли список (`1` / `0`) |
| `url` | Основной источник (HTTP(S) или `file://`) |
| `type` | Тип списка: `ip` или `domain` |
| `output_type` | Формат вывода (`dat`, `plain`, `srs`, `mrs`, `json`, `dnsmasq`, `nftables`, `adblock`, `mihomo`) |
| `path` | Необязательный каталог назначения (должен входить в `sandbox`) |
| `tag` | Имя тега для выходного `.dat` |
| `interval` | Индивидуальный интервал (минуты; переопределяет глобальный) |
| `timezone` | Часовой пояс IANA для этого списка |
| `at` | Время запуска `ЧЧ:ММ` (если задано — переопределяет `interval`) |
| `proxy` / `user_agent` | Переопределение глобальных значений |
| `header` | Дополнительный заголовок `'Name: Value'` (можно несколько `list header`) |
| `source` | Дополнительные источники для слияния (`list source`) |
| `select_tag` | Извлечь один тег из многотегового `.dat` |
| `attr_filter` | Фильтр атрибутов v2fly, например `@cn` или `@-ads` (`list attr_filter`) |
| `include` / `exclude` | Локальные правила для добавления / исключения |
| `aggregate` | Объединять соседние/пересекающиеся CIDR и удалять дубликаты доменов |
| `split_mode` | Фильтр смешанных списков: `domain` или `ip` |
| `format_version` | Версия формата для `srs` / `json` (1–3) |
| `format_target` | Цель формата (`dnsmasq`, `nftables`, `mihomo`) |

## Секции `group` и `hook`

- **`config group '<имя>'`** — объединяет списки с помощью `list member '<имя_списка>'`.
- **`config hook '<имя>'`** — постхуки после обновления списков:
  - `enabled` (`1` / `0`)
  - `type`: `service`, `dae`, `shell` или `script`
  - `target`: имя сервиса (для `service`/`dae`) или путь к скрипту (для `script`)
  - `action`: `reload`, `restart`, `start`, `stop` или `reopen`
  - `command`: строка команды (для `shell`)
  - `debounce`: задержка объединения повторных срабатываний (0–300 сек, по умолчанию `3`)
  - `list` / `group`: привязка к конкретным спискам, группам или `*`

## Переменные в `/etc/default/getmygeo`

Необязательные переопределения для init-скрипта (после правки — `/etc/init.d/getmygeo restart`):

- `GOMEMLIMIT` — мягкий лимит памяти Go (например, `64MiB`).
- `GETMYGEO_USER` — имя пользователя рабочего процесса.
- `GETMYGEO_NO_DROP_PRIVS` — `1` для запуска без разделения процессов.
- `GETMYGEO_RPCD_SOCK` — путь к сокету `rpcd`.
- `GETMYGEO_TMP_DIRS`, `GETMYGEO_STATE_DIRS` — каталоги, для которых init-скрипт выставляет владельца `GETMYGEO_USER`.
- `GETMYGEO_LOGFILE` — `stderr` (в `logread`), `-` (syslog) или путь к файлу.
- `GETMYGEO_LOG_CLEAR`, `GETMYGEO_LOG_MAX_KB`, `GETMYGEO_LOG_OLD_MAX_KB` — ротация лог-файла (`1`, `1024`, `2048` по умолчанию).

## Флаги запуска бинарника `getmygeo`

- `-c <путь>` — путь к конфигурации (`/etc/config/getmygeo` или `GETMYGEO_CONFIG`).
- `-s <путь>` — административный сокет (`/var/run/getmygeo.sock` или `GETMYGEO_SOCK`).
- `--rpcd-socket <путь>` — сокет `rpcd` (`/var/run/getmygeo-rpcd.sock` или `GETMYGEO_RPCD_SOCK`).
- `-logfile <путь|stderr|->` — вывод логов (по умолчанию `/var/log/getmygeo.log`, в `init.d` — `stderr`).
- `-clear`, `-log-max-kb`, `-log-old-max-kb` — параметры ротации файла логов.
- `-format <text|json>` — формат логов.
- `-debug` — отладочный уровень логов.
- `--no-drop-privs` — отключение разделения процессов.
- `--user <имя>` — переопределение `daemon_user`.

## Файл состояния (`state.json`)

Хранится в `path_state_dir` и содержит метаданные по каждому списку: `ETag`, `Last-Modified`, хэш, исходный формат, число записей, время последнего обновления и последнюю ошибку.

## Команды для `getmygeo call`

- **Сервис (`daemon.*`):** `daemon.reload`, `daemon.stats`, `daemon.check`, `daemon.log`, `daemon.ping_proxy`, `daemon.shutdown` (только через административный сокет).
- **Списки (`list.*`):** `list.all`, `list.get`, `list.status`, `list.inspect`, `list.inspect_tag`, `list.search`, `list.update`, `list.update_all`, `list.create`, `list.set`, `list.delete`, `list.help`.
- **Группы (`group.*`):** `group.all`, `group.create`, `group.set`, `group.delete`.
- **События (`event.*`):** `event.snapshot`, `event.wait`.
- **Метаданные (`meta.*`):** `meta.version`, `meta.check_update`, `meta.methods`, `meta.schema`, `meta.manifest`, `meta.help`.

Подробности по аргументам любой команды можно получить через `getmygeo call meta.schema '{"name":"list.update"}'` или `getmygeo help`.
