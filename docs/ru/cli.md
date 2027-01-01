# Консольная утилита `getmygeo-cli`

[← К README](../../README.ru.md)

`getmygeo-cli` — автономный бинарник без демона, сокетов, UCI, планировщика, постхуков и `state.json`. Общий флаг перед именем команды: `-debug` (подробные логи в `stderr`).

Коды возврата:
- `0` — команда выполнена успешно.
- `1` — ошибка времени выполнения (сеть, файл, невалидный формат, недоступный прокси).
- `2` — ошибка аргументов / флагов / валидации.

## `convert`

Скачивает или читает локальные источники, объединяет, фильтрует и записывает результат в любой из 9 выходных форматов. Если путь `--out` не содержит точки, запись сначала идёт во временный файл с точкой в том же каталоге и затем атомарно переименовывается в точное имя `--out`.

Флаги:

| Флаг | По умолчанию | Описание |
| --- | --- | --- |
| `--in <путь\|URL>` | — | Основной источник (можно позиционным аргументом; локальный путь превращается в `file://`) |
| `--source <путь\|URL>` | — | Дополнительный источник для слияния (можно повторять) |
| `--out <путь>` | обязательно | Итоговый файл |
| `--to <формат>` | обязательно | `plain`, `dat`, `srs`, `mrs`, `json`, `dnsmasq`, `nftables`, `adblock`, `mihomo` |
| `--type <domain\|ip>` | `domain` | Тип списка |
| `--tag <имя>` | имя файла (если без точки) | Имя секции для выходного `.dat` |
| `--select-tag <тег>` | — | Извлечь одну секцию из многотегового `.dat` |
| `--attr <предикат>` | — | Фильтр атрибутов v2fly (`@cn`, `@-ads`; повторяемый) |
| `--include <правило>` / `--exclude <правило>` | — | Локальные правила в формате `plain` (повторяемые) |
| `--aggregate` | `false` | Объединять CIDR и удалять дубликаты доменов |
| `--split-mode <domain\|ip>` | — | Отфильтровать смешанный список |
| `--format-version <1..3>` | `0` (умолч. формата) | Версия для `srs` (`2`) / `json` (`3`) |
| `--format-target <значение>` | — | Цель формата (см. [formats.md](formats.md)) |
| `--proxy <URL>` | — | `http://`, `https://`, `socks5://`, `socks5h://` |
| `--user-agent <строка>` | — | Заголовок `User-Agent` |
| `--header 'Name: Value'` | — | HTTP-заголовок (повторяемый) |
| `--timeout <сек>` | `300` | Таймаут HTTP-запроса |
| `--retries <N>` | `2` | Число повторов при временных сбоях |
| `--max-download-mb <MiB>` | `256` | Лимит размера скачивания |
| `--chunk-mem-mb <MiB>` | `4` | Бюджет ОЗУ для внешней сортировки |
| `--max-tmp-mb <MiB>` | `0` | Лимит временных файлов (`0` — без лимита) |
| `--tmp-dir <каталог>` | системный temp | Временный каталог (если не задан — создаётся и удаляется сам) |
| `--json` | `false` | Вывести метаданные результата (`target_path`, `source_format`, `out_type`, `size`, `record_count`, `duration_ms`) в JSON |

Примеры:

```sh
getmygeo-cli convert --in ./domains.txt --to srs --format-version 2 --out ./ru.srs
getmygeo-cli convert \
  --in https://github.com/v2fly/domain-list-community/releases/latest/download/dlc.dat \
  --select-tag category-ru --attr @-ads --to mrs --out ./ru.mrs
```

## `inspect`

Работает в трёх режимах: список тегов в `.dat`, выгрузка правил по тегам (`--tag`) и поиск правил по одному или нескольким файлам любого поддерживаемого формата (`--find`). Флаги `--tag` и `--find` несовместимы.

Флаги:

- `--in <путь>` — путь к файлу (также принимаются позиционные аргументы; с `--find` можно передать несколько файлов).
- `--format` — `auto` (по ум.), `geosite`, `geoip`, `dat`, `srs`, `mrs`, `json`, `dnsmasq`, `nftables`, `adblock`, `mihomo`, `plain`.
- `--tag <t1,t2>` — извлечь правила указанных тегов из `.dat`.
- `--canonical` — выводить префиксы `plain` и `@attr` (только для `geosite`).
- `--search <подстрока>` — регистронезависимый фильтр по именам тегов.
- `--sort <tag|count|size>` — сортировка списка тегов (по умолчанию `tag`).
- `--find <запрос>` — поиск домена, IP, CIDR, подстроки или regex.
- `--mode <auto|substring|exact|regex>` — режим совпадения для `--find` (по умолчанию `auto`).
- `--limit <N>` — предел строк/совпадений: для `--tag` `0` означает без лимита; для `--find` `0` подставляет `100`, максимум ограничен `500`.
- `--json` — вывод в JSON.

Примеры:

```sh
getmygeo-cli inspect ./geosite.dat --sort count
getmygeo-cli inspect --tag youtube,openai ./geosite.dat
getmygeo-cli inspect --find music.youtube.com ./geosite.dat ./ru.srs ./rules.txt
```

## `fetch`

Скачивает HTTP(S) URL в `stdout` (`-`) или в файл (атомарно через временный файл в том же каталоге и `rename`) с жёстким лимитом размера.

Флаги: `--url` (или позиционный аргумент), `--out` (по ум. `-`), `--proxy`, `--user-agent`, `--header`, `--timeout` (`300`), `--max-mb` (`256`).

```sh
getmygeo-cli fetch --max-mb 64 --out ./list.txt https://example.com/list.txt
```

## `ping-proxy`

Сначала проверяет TCP-соединение до прокси (по умолчанию порт `80`/`443`/`1080` по схеме), затем делает исходящий HTTPS-запрос через него (считает успешным HTTP-код `200..399`).

Флаги: `--proxy` (или позиционный аргумент), `--probe-url` (по ум. `https://cp.cloudflare.com/generate_204`), `--tcp-timeout` (`5s`), `--exit-timeout` (`8s`), `--json`.

```sh
getmygeo-cli ping-proxy socks5h://127.0.0.1:1080
```

## `check-update` и `version`

- `getmygeo-cli check-update [--proxy <URL>] [--json]` — проверяет последний релиз на GitHub.
- `getmygeo-cli version` — выводит версию, commit, дату сборки и ссылки на репозиторий.
