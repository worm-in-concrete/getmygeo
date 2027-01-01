# Консольная утилита `getmygeo-cli`

[← К README](../../README.ru.md)

`getmygeo-cli` — автономный бинарник без демона, сокетов, UCI, планировщика, постхуков и `state.json`. Общий флаг перед командой: `-debug` (подробные логи в `stderr`).

## `convert`

Скачивает или читает один или несколько источников, объединяет, фильтрует и записывает результат в любой из 9 выходных форматов.

Основные флаги:

- `--in <путь|URL>` — основной источник (можно передать позиционным аргументом).
- `--source <путь|URL>` — дополнительный источник для слияния (можно повторять).
- `--out <путь>` — выходной файл (обязательно).
- `--to <формат>` — `plain`, `dat`, `srs`, `mrs`, `json`, `dnsmasq`, `nftables`, `adblock`, `mihomo` (обязательно).
- `--type <domain|ip>` — тип списка (по умолчанию `domain`).
- `--tag <имя>` — тег секции для выходного `.dat`.
- `--select-tag <тег>` — извлечь тег из многотегового `.dat`.
- `--attr <правило>` — фильтр атрибутов, например `@cn`, `@-ads` (повторяемый).
- `--include <правило>` / `--exclude <правило>` — добавить или исключить правило (повторяемые).
- `--aggregate` — объединить CIDR и удалить дубликаты доменов.
- `--split-mode <domain|ip>` — оставить только домены или только IP/CIDR.
- `--format-version <1..3>`, `--format-target <значение>` — настройки формата (см. [formats.md](formats.md)).
- `--proxy <URL>`, `--user-agent <строка>`, `--header 'Name: Value'` — сетевые параметры.
- `--timeout <сек>` (`300`), `--retries <N>` (`2`), `--max-download-mb <MiB>` (`256`).
- `--chunk-mem-mb <MiB>` (`4`), `--max-tmp-mb <MiB>` (`0` — без лимита), `--tmp-dir <каталог>`.
- `--json` — вывести метаданные результата в JSON.

Примеры:

```sh
getmygeo-cli convert --in ./domains.txt --to srs --format-version 2 --out ./ru.srs
getmygeo-cli convert \
  --in https://github.com/v2fly/domain-list-community/releases/latest/download/dlc.dat \
  --select-tag category-ru --attr @-ads --to mrs --out ./ru.mrs
```

## `inspect`

Показывает теги `.dat`, извлекает правила по одному/нескольким тегам или ищет правило по файлам любых поддерживаемых форматов.

Флаги:

- `--in <путь>` — файл (можно передавать позиционными аргументами; с `--find` поддерживается несколько файлов).
- `--format <auto|geosite|geoip|dat|srs|mrs|json|dnsmasq|nftables|adblock|mihomo|plain>` (по умолчанию `auto`).
- `--tag <t1,t2>` — выгрузить правила из `.dat` для указанных тегов (не сочетается с `--find`).
- `--canonical` — выводить канонические префиксы и `@attr` (только для `geosite`).
- `--search <подстрока>` — фильтр по именам тегов.
- `--sort <tag|count|size>` — сортировка списка тегов.
- `--find <запрос>` — поиск домена, IP, CIDR, подстроки или regex.
- `--mode <auto|substring|exact|regex>` — режим совпадения для `--find`.
- `--limit <N>` — ограничение строк/совпадений (`0` — без лимита для `--tag`, для `--find` по умолчанию `100`, максимум `500`).
- `--json` — вывод в JSON.

Примеры:

```sh
getmygeo-cli inspect ./geosite.dat --sort count
getmygeo-cli inspect --tag youtube,openai ./geosite.dat
getmygeo-cli inspect --find music.youtube.com ./geosite.dat ./ru.srs ./rules.txt
```

## `fetch`

Скачивает HTTP(S) URL на диск (атомарно через временный файл) или в `stdout` (`-`) с лимитом размера.

Флаги: `--url` (или позиционный аргумент), `--out` (по умолчанию `-`), `--proxy`, `--user-agent`, `--header`, `--timeout` (`300`), `--max-mb` (`256`).

```sh
getmygeo-cli fetch --max-mb 64 --out ./list.txt https://example.com/list.txt
```

## `ping-proxy`

Проверяет TCP-доступность прокси и делает тестовый HTTPS-запрос (по умолчанию на `https://cp.cloudflare.com/generate_204`).

Флаги: `--proxy` (или позиционный аргумент), `--probe-url`, `--tcp-timeout` (`5s`), `--exit-timeout` (`8s`), `--json`.

```sh
getmygeo-cli ping-proxy socks5h://127.0.0.1:1080
```

## `check-update` и `version`

- `getmygeo-cli check-update [--proxy <URL>] [--json]` — проверяет последний релиз на GitHub.
- `getmygeo-cli version` — выводит версию, commit, дату сборки и ссылки на репозиторий.
