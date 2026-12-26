# getmygeo

[English version](README.md)

> **Дисклеймер:** Весь код и документация в этом репозитории написаны с помощью ИИ — без ручного ревью и вычитки человеком.

Демон, CLI, прослойка `rpcd` и веб-интерфейс LuCI для загрузки, конвертации и размещения списков гео-маршрутизации на OpenWrt.

## Компоненты

- `getmygeo/` — бинарник на Go (`daemon`, `call`, `rpcd`, `check`, `version`).
- `web/` — фронтенд LuCI с разделением на слои обёртки (`src/core` -> `src/ui` -> `src/luci`).

## Поддерживаемые форматы

| `output_type` | Расширение | Описание |
| --- | --- | --- |
| `dat` | `.dat` | Бинарный V2Ray GeoIP / Geosite (protobuf) |
| `plain` | `.txt` | Канонические текстовые правила |
| `srs` | `.srs` | Бинарный rule-set sing-box (v1/v2, каталог `path_configs_dir`) |
| `mrs` | `.mrs` | Бинарный rule-set Mihomo v1 (`domain` и `ipcidr`) |
| `json` | `.json` | Rule-set sing-box в формате JSON |
| `dnsmasq` | `.conf` | Правила конфигурации dnsmasq |
| `nftables` | `.nft` | Определения наборов nftables |
| `adblock` | `.txt` | Синтаксис фильтров AdBlock (<code>&#124;&#124;domain^</code>) |
| `mihomo` | `.yaml` | Rule-provider Mihomo в формате YAML |

Входной формат определяется по заголовкам, сигнатурам байтов или расширению URL. Если `database.name` не содержит точку, итоговый путь формируется как `<path>/<name>.<ext>`.

## Разделение привилегий

По умолчанию демон запускается как привилегированный родительский процесс-брокер и порождает непривилегированный рабочий процесс от пользователя `daemon_user` (по умолчанию `getmygeo`):

- Родительский процесс получает от рабочего проверенные обновления списков и групп (через внутренний канал IPC), применяет их в системе и запускает команды из секций `hook`.
- Рабочий процесс выполняет загрузку, конвертацию и файловый ввод-вывод внутри песочницы.
- Доступ к файловой системе ограничен каталогами из секции `sandbox` (`path_tmp_dir`, `path_output_dir`, `path_configs_dir`, `path_state_dir`, а также `path_input_dir` только для чтения).
- Admin-сокет (`/var/run/getmygeo.sock`) обслуживает команды уровня `AccessAdmin` (включая `daemon.shutdown`).
- Сокет `rpcd` (`/var/run/getmygeo-rpcd.sock`) не принимает команды уровня `AccessAdmin`.

Флаг `--no-drop-privs` запускает демон в одном процессе без порождения рабочего процесса.

## Сборка

### Бэкенд (Go)

Требуется Go `1.27+`.

```sh
cd getmygeo
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o dist/linux_arm64/getmygeo ./cmd/getmygeo
```

В Windows скрипт `getmygeo/build.ps1` собирает бинарник в `dist/<os>_<arch>/` и передаёт версию через `-ldflags`:

```powershell
cd getmygeo
.\build.ps1 -TargetList linux/arm64
```

### Фронтенд (LuCI / Web)

Требуются Node.js `22+` и `npm`.

```sh
cd web
npm ci
npm run test:all
npm run build
```

Собранные файлы записываются в `web/dist/`.

## Установка и развёртывание

### Ручное копирование на OpenWrt

| Источник | Назначение |
| --- | --- |
| `getmygeo/dist/linux_<arch>/getmygeo` | `/usr/bin/getmygeo` |
| `getmygeo/openwrt/init.d/getmygeo` | `/etc/init.d/getmygeo` |
| `getmygeo/openwrt/config.sample` | `/etc/config/getmygeo` (начальная настройка) |
| `web/dist/api.js` | `/www/luci-static/resources/getmygeo/api.js` |
| `web/src/luci/modal*.js` | `/www/luci-static/resources/getmygeo/` |
| `web/src/style/*.css` | `/www/luci-static/resources/getmygeo/` |
| `web/src/luci/view/*.js` | `/www/luci-static/resources/view/getmygeo/` |
| `web/openwrt/acl.d/luci-app-getmygeo.json` | `/usr/share/rpcd/acl.d/luci-app-getmygeo.json` |
| `web/openwrt/menu/luci-app-getmygeo.json` | `/usr/share/luci/menu.d/luci-app-getmygeo.json` |

После копирования проверьте конфигурацию и перезапустите службы:

```sh
getmygeo check
/etc/init.d/getmygeo enable
/etc/init.d/getmygeo restart
/etc/init.d/rpcd restart
/etc/init.d/uhttpd restart
```

### Скрипты PowerShell

`web/deploy.ps1` собирает фронтенд, формирует дерево файлов OpenWrt в `web/dist/stage`, загружает его по `scp`, сверяет MD5 для `api.js` и перезапускает `rpcd` и `uhttpd`:

```powershell
.\web\deploy.ps1 -RemoteUser root -RemoteHost rt
```

`getmygeo/deploy.ps1` собирает бинарник под `linux/arm64`, загружает `/usr/bin/getmygeo`, проверяет MD5 и перезапускает службу.

## Использование CLI

```sh
getmygeo [флаги] <команда> [аргументы...]
```

Основные флаги:

- `-c <путь>` — путь к конфигурации (по умолчанию `/etc/config/getmygeo`, переменная `GETMYGEO_CONFIG`).
- `-s <путь>` — путь к admin-сокету (по умолчанию `/var/run/getmygeo.sock`, переменная `GETMYGEO_SOCK`).
- `--rpcd-socket <путь>` — путь к сокету `rpcd` (по умолчанию `/var/run/getmygeo-rpcd.sock`, переменная `GETMYGEO_RPCD_SOCK`).
- `-logfile <путь|stderr|->` — вывод логов (`-` для syslog; по умолчанию `/var/log/getmygeo.log`; в `init.d` по умолчанию `stderr`).
- `-format <text|json>` — переопределение формата логов.
- `-debug` — включение отладочного уровня логов.
- `--no-drop-privs` — отключение разделения привилегий.
- `--user <имя>` — переопределение `daemon_user`.

Команды:

- `daemon` — запуск фоновой службы.
- `call <метод> [аргументы]` — вызов RPC-метода через локальный сокет.
- `rpcd` — работа в режиме JSON-RPC для `rpcd` через stdin/stdout.
- `check` — проверка конфигурации, доступа к каталогам песочницы, разделения привилегий и хуков.
- `version` — вывод сведений о сборке.

## Конфигурация

Конфигурация хранится в `/etc/config/getmygeo` (формат UCI). Пример приведён в [`getmygeo/openwrt/config.sample`](getmygeo/openwrt/config.sample).

Основные секции:

- `config global` — расписание (`auto_update`, `update_on_boot`, `update_interval`, `timezone`), сеть (`proxy`, `user_agent`, `timeout`, `retries`, `max_download_mb`), лимиты обработки (`max_drop_pct`, `chunk_mem_mb`, `max_tmp_mb`) и `daemon_user`.
- `config sandbox` — разрешённые каталоги: `path_tmp_dir`, `path_output_dir`, `path_configs_dir`, `path_state_dir` и опциональный `path_input_dir` (только для чтения). Несколько путей задаются через запятую или повторяющимися строками `list`.
- `config database` — описание списков (`name`, `enabled`, `url`, `type`, `output_type`, `path`, `tag`, `interval`, `timezone`, `at`) и дополнительные параметры (`proxy`, `user_agent`, `header`, `source`, `select_tag`, `attr_filter`, `include`, `exclude`, `aggregate`, `split_mode`, `format_version`, `format_target`).
- `config group` — именованные группы (`list member`).
- `config hook` — действия после обновления (`service`, `dae`, `shell`, `script`). Редактируются в UCI с правами `root`.

Метаданные (ETag, Last-Modified, SHA-256, исходный формат, счётчики записей, временные метки, последняя ошибка) сохраняются в `state.json` внутри `path_state_dir`. Содержимое списков в `state.json` не кэшируется.

## Веб-интерфейс

Разделы меню LuCI:

- `Services -> GetMyGeo -> Lists` — состояние списков, ручное обновление, создание и редактирование списков, управление группами.
- `Services -> GetMyGeo -> Configuration` — общие настройки, каталоги песочницы, хуки и версия демона. Изменения сохраняются через LuCI UCI с вызовом `daemon.reload`. После изменения путей песочницы или `daemon_user` требуется перезапуск службы `getmygeo`.

## Лицензия

[GNU General Public License v3.0](LICENSE)
