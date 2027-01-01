# Конфигурация, ограничения и команды сервиса

[← К README](../../README.ru.md)

Основная конфигурация хранится в `/etc/config/getmygeo` (UCI). Готовый пример — [`getmygeo/openwrt/config.sample`](../../getmygeo/openwrt/config.sample). После ручной правки проверьте файл командой `getmygeo check`.

## Типы значений UCI

- **bool:** `1`, `true`, `on`, `yes` → включено; остальные значения (например, `0`) → выключено.
- **string list:** через запятую в `option` либо повторяющимися строками `list`.
- **raw string list:** только повторяющиеся строки `list` (значение не режется по запятым — важно для `header`, `source`, `attr_filter`, `include`, `exclude`).
- **timezone:** имя часового пояса IANA (проверяется через системную базу часовых поясов).
- **time of day:** точное время в формате `ЧЧ:ММ` (24-часовой формат, например `04:30`).

## Секция `global`

| Параметр | Тип | Ограничения | По умолчанию | Назначение |
| --- | --- | --- | --- | --- |
| `debug` | bool | — | `0` | Отладочные логи |
| `auto_update` | bool | — | `1` | Автоматическое обновление по расписанию |
| `update_on_boot` | bool | — | `1` | Запуск проверки обновлений при старте |
| `update_interval` | int | `>= 1` | `360` | Интервал обновления (минуты) |
| `timezone` | timezone | IANA | системный | Часовой пояс по умолчанию |
| `proxy` | string | `http`/`https`/`socks5`/`socks5h` | — | Глобальный прокси (без `\r`/`\n`) |
| `user_agent` | string | без `\r`/`\n` | — | Заголовок `User-Agent` |
| `daemon_user` | string | существующий пользователь | `getmygeo` | Пользователь рабочего процесса |
| `timeout` | int | `>= 1` | `300` | Таймаут HTTP-запроса (секунды) |
| `retries` | int | `0..10` | `2` | Число повторов при временных сбоях |
| `max_download_mb` | int | `>= 1` | `256` | Лимит размера скачиваемого источника (MiB) |
| `max_drop_pct` | int | `1..99` | `80` | Порог отклонения при падении числа записей (%) |
| `chunk_mem_mb` | int | `1..2048` | `4` | Бюджет ОЗУ для внешней сортировки (MiB) |
| `max_tmp_mb` | int | `>= 0` | `0` | Лимит временных файлов при сортировке (MiB; `0` — без лимита) |

## Секция `sandbox`

Несколько каталогов задаются через запятую или повторяющимися `list`:

- `path_tmp_dir` — временные файлы и сортировка (в `config.sample`: `/etc/getmygeo/tmp`; на роутерах с запасом ОЗУ можно указать `/tmp/getmygeo`, чтобы беречь флеш-память).
- `path_output_dir` — готовые файлы списков, кроме `srs` (в `config.sample`: `/usr/share/v2ray`).
- `path_configs_dir` — готовые файлы `srs` (в `config.sample`: `/etc/sing-box`).
- `path_state_dir` — каталог для `state.json` (по умолчанию `/var/lib/getmygeo`).
- `path_input_dir` — локальные исходные файлы (только чтение).

После изменения путей `sandbox` или `daemon_user` требуется перезапуск службы (`/etc/init.d/getmygeo restart`).

## Секция `database` (список)

| Параметр | Тип | Ограничения | Назначение |
| --- | --- | --- | --- |
| `name` | string | `[A-Za-z0-9._-]`, длина `1..64`, не `.`/`..` | Имя списка; если без точки — добавится расширение формата |
| `enabled` | bool | — | Включён ли список |
| `url` | string | обязателен, если не задан `source` | Основной источник (HTTP(S) или `file://`) |
| `type` | enum | `ip`, `domain` | Тип записей |
| `output_type` | enum | `plain`, `dat`, `srs`, `mrs`, `json`, `dnsmasq`, `nftables`, `adblock`, `mihomo` | Выходной формат |
| `path` | string | должен входить в `sandbox` | Пользовательский каталог назначения |
| `tag` | string | — | Имя тега для выходного `.dat` |
| `interval` | int | `>= 0` (`0` = глобальный) | Индивидуальный интервал (минуты) |
| `timezone` | timezone | IANA | Индивидуальный часовой пояс |
| `at` | time | `ЧЧ:ММ` | Точное время запуска (переопределяет `interval`) |
| `proxy` | string | `http`/`https`/`socks5`/`socks5h` | Переопределение глобального прокси |
| `user_agent` | string | без `\r`/`\n` | Переопределение `User-Agent` |
| `header` | raw list | `'Name: Value'`, RFC 9110, без `Host`/`Content-Length`/`Transfer-Encoding`/`Connection` | Дополнительные HTTP-заголовки |
| `source` | raw list | непустые, без управляющих символов | Дополнительные источники для слияния |
| `select_tag` | string | без управляющих символов | Извлечь один тег из `.dat` |
| `attr_filter` | raw list | валидный предикат, напр. `@cn`, `@-ads` | Фильтр атрибутов v2fly |
| `include` / `exclude` | raw list | валидные строки формата `plain` | Локальные добавления / исключения |
| `aggregate` | bool | — | Объединять CIDR и дедуплицировать домены |
| `split_mode` | enum | `domain`, `ip` | Фильтр смешанных списков |
| `format_version` | int | `1..3` (или не задан) | Версия для `srs` (по ум. `2`) и `json` (по ум. `3`) |
| `format_target` | string | без управляющих символов | Цель формата (см. [formats.md](formats.md)) |

Поведение при изменениях:
- При **переименовании** списка ссылки на него в группах и постхуках обновляются автоматически.
- При **удалении** списка операция отклоняется, если список прямо сейчас обновляется или если его выходной файл открыт другим процессом (проверка по `/proc`). Если другие списки не ссылаются на этот файл, он удаляется мягко.
- Конфликт путей: два списка не могут писать в один и тот же итоговый файл.

## Секция `group`

`config group '<имя>'` с повторяющимися `list member '<имя_списка>'`.
Ограничения на имя группы: `[A-Za-z0-9_-]`, длина `1..64` — **точка запрещена**, потому что имя группы становится именем секции UCI, а точка ломает адресацию `uci get`. При удалении группы входящие в неё списки сохраняются и становятся без группы; при переименовании ссылки в постхуках обновляются автоматически.

## Секция `hook` (постхуки)

| Параметр | Тип | Ограничения | По умолчанию | Назначение |
| --- | --- | --- | --- | --- |
| `name` | string | `[A-Za-z0-9._-]`, длина `1..64`, не `.`/`..` | — | Имя постхука |
| `enabled` | bool | — | `1` / `0` | Включён ли постхук |
| `type` | enum | `service`, `dae`, `shell`, `script` | — | Тип обработчика |
| `target` | string | для `service`: `[A-Za-z0-9._-]`, `1..64`, без `..`, не начинается с `.`/`-` | — | Имя службы в `/etc/init.d/` (или путь для `script`) |
| `action` | enum | `reload`, `restart`, `start`, `stop`, `reopen` (для `dae` — **только** `reload` или `restart`) | `reload` | Действие |
| `command` | string | непустая, без `\0` | — | Команда для `shell` (`/bin/sh -c`) |
| `debounce` | int | `0..300` | `3` | Пауза для объединения серии обновлений (секунды) |
| `list` / `group` | string list | имена или `*` | — | К каким спискам/группам привязан постхук |

Важные детали исполнения:
- **Таймаут выполнения** одного постхука — `30` секунд.
- **Тип `script` сейчас является заглушкой** (возвращает ошибку `ErrScriptNotImplemented`). Для запуска своего скрипта используйте `type = 'shell'` и укажите путь к скрипту в `command`.
- **Тип `dae`** вызывает `/etc/init.d/dae`, если он существует, иначе ищет бинарник `dae` в `PATH`.
- При запуске команды передаются переменные окружения: `GETMYGEO_HOOK`, `GETMYGEO_HOOK_TYPE`, `GETMYGEO_HOOK_ACTION`, `GETMYGEO_LIST`, `GETMYGEO_LISTS`, `GETMYGEO_GROUP`, `GETMYGEO_GROUPS`.

## Переменные в `/etc/default/getmygeo`

Применяются init-скриптом при старте (после правки нужен `/etc/init.d/getmygeo restart`):

- `GOMEMLIMIT` — мягкий лимит памяти Go **на каждый процесс** (передаётся брокеру и пробрасывается рабочему процессу; не общий лимит и не действует на временные процессы `rpcd`).
- `GETMYGEO_USER` — пользователь рабочего процесса (должен совпадать с `daemon_user`).
- `GETMYGEO_NO_DROP_PRIVS` — `1`, чтобы отключить разделение процессов.
- `GETMYGEO_RPCD_SOCK` — путь к сокету `rpcd`.
- `GETMYGEO_TMP_DIRS`, `GETMYGEO_STATE_DIRS` — каталоги, которым init-скрипт назначает владельца `GETMYGEO_USER`.
- `GETMYGEO_LOGFILE` — `stderr` (уходит в `logread`), `-` (syslog) или абсолютный путь к файлу.
- `GETMYGEO_LOG_CLEAR` (`1` — переносить существующий лог в `.old` при рестарте), `GETMYGEO_LOG_MAX_KB` (`1024` KiB), `GETMYGEO_LOG_OLD_MAX_KB` (`2048` KiB; `0` отключает `.old`).

## Флаги бинарника `getmygeo`

- `-c <путь>` — файл конфигурации (по умолчанию `/etc/config/getmygeo` или `$GETMYGEO_CONFIG`).
- `-s <путь>` — административный сокет (по умолчанию `/var/run/getmygeo.sock` или `$GETMYGEO_SOCK`).
- `--rpcd-socket <путь>` — сокет `rpcd` (по умолчанию `/var/run/getmygeo-rpcd.sock` или `$GETMYGEO_RPCD_SOCK`).
- `-logfile <путь|stderr|->` — куда писать логи (по умолчанию `/var/log/getmygeo.log`; в `init.d` по умолчанию `stderr`).
- `-clear`, `-log-max-kb`, `-log-old-max-kb` — ротация лог-файла.
- `-format <text|json>` — формат записей лога.
- `-debug` — включить отладочные логи.
- `--no-drop-privs` — не порождать дочерний процесс.
- `--user <имя>` — переопределить `daemon_user`.

## Формат `state.json`

Файл хранится в `path_state_dir`. Для каждого списка сохраняются поля:
`etag`, `last_modified`, `sha256`, `size`, `source_format`, `source_validators` (валидаторы для нескольких источников), `last_checked` (unix-время), `last_updated` (unix-время), `last_error`, `record_count`, `baseline_count` (опорное число записей для проверки `max_drop_pct`), `not_modified`.

## Команды `getmygeo call`

Уровни доступа: `Read` (доступно и через `rpcd` read ACL), `Write` (доступно через `rpcd` write ACL), `Admin` (только локальный `/var/run/getmygeo.sock`).

- **Сервис:**
  - `daemon.reload` `[Write]` — перечитать конфиг и пересчитать расписание.
  - `daemon.stats` `[Read]` — статистика работы демона.
  - `daemon.check` `[Read]` — диагностика конфига и окружения.
  - `daemon.log` `[Write]` — запись тестового сообщения в лог-цепочку.
  - `daemon.ping_proxy` `[Write]` — проверка TCP и исходящего HTTPS через прокси.
  - `daemon.shutdown` `[Admin]` — корректная остановка демона.
- **Списки:**
  - `list.all`, `list.get`, `list.status`, `list.inspect`, `list.inspect_tag`, `list.search`, `list.help` `[Read]`
  - `list.update`, `list.update_all`, `list.create`, `list.set`, `list.delete` `[Write]`
- **Группы:**
  - `group.all` `[Read]`
  - `group.create`, `group.set`, `group.delete` `[Write]`
- **События:**
  - `event.snapshot`, `event.wait` `[Read]` — кольцевой буфер событий (без ожидания / long-poll).
- **Метаданные:**
  - `meta.version`, `meta.check_update`, `meta.methods`, `meta.schema`, `meta.manifest`, `meta.help` `[Read]`

Схему аргументов любой команды можно посмотреть через `getmygeo call meta.schema '{"name":"list.update"}'` или `getmygeo help`.
