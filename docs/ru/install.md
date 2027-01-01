# Установка и первый запуск на OpenWrt

[← К README](../../README.ru.md)

## Поддерживаемые ветки и архитектуры

В GitHub Actions (`.github/workflows/openwrt-package.yml`) собираются пакеты под:

- `openwrt-24.10` (`.ipk`)
- `openwrt-25.12` (`.apk`)

Архитектуры:
`aarch64_generic`, `aarch64_cortex-a53`, `x86_64`, `arm_cortex-a9`, `arm_cortex-a7_neon-vfpv4`, `arm_cortex-a15_neon-vfpv4`, `mipsel_24kc`, `mips_24kc`.

Пакет `luci-app-getmygeo` имеет `PKGARCH=all` и зависит от `getmygeo` и `luci-base`.

## Установка пакетов

Скачайте `getmygeo` и `luci-app-getmygeo` под вашу ветку и архитектуру (сверьте `SHA256SUMS`) и скопируйте на роутер.

OpenWrt 24.10 (`opkg`):

```sh
opkg install ./getmygeo_*.ipk ./luci-app-getmygeo_*.ipk
```

OpenWrt 25.12 (`apk`):

```sh
apk add --allow-untrusted ./getmygeo-*.apk ./luci-app-getmygeo-*.apk
```

Проверка и запуск службы:

```sh
getmygeo check
/etc/init.d/getmygeo enable
/etc/init.d/getmygeo start
/etc/init.d/rpcd reload
```

Веб-интерфейс появится в **Services → GetMyGeo**. Если меню не обновилось сразу — перезапустите `uhttpd` или обновите страницу без кэша браузера.

## Что происходит при старте сервиса

1. `init.d` (`START=90`, `USE_PROCD=1`) читает `/etc/default/getmygeo` и при включённом разделении привилегий восстанавливает права `0640 root:<группа>` на `/etc/config/getmygeo` (только если это обычный файл, не симлинк).
2. `getmygeo daemon` проверяет конфигурацию и запускает брокер (или работает в одном процессе при `--no-drop-privs`).
3. Брокер открывает каталоги песочницы, запускает непривилегированный рабочий процесс (по умолчанию пользователь `getmygeo`), поднимает сокеты `/var/run/getmygeo.sock` и `/var/run/getmygeo-rpcd.sock`.
4. При `auto_update=1` и `update_on_boot=1` планировщик запускает проверку обновлений при старте.

## Ориентир по потреблению ОЗУ

Реальный замер на OpenWrt (режим с разделением процессов):

| Процесс | `Name` в `/proc` | `VmRSS` | `VmHWM` (пик) |
| --- | --- | --- | --- |
| Брокер (родитель) | `getmygeo` | ~9.5 MiB | ~12.4 MiB |
| Рабочий процесс (дочерний) | `7` (fd) | ~13.7 MiB | ~16.1 MiB |
| Запрос / long-poll от `rpcd` (пока открыта вкладка LuCI) | `getmygeo` | ~7.4–7.7 MiB каждый | ~7.4–7.7 MiB |

- В простое два процесса сервиса занимают **~23 MiB RSS** (пик **~28.5 MiB**).
- При открытии LuCI запускается long-poll (`event.wait`, таймаут `5` сек, backoff при ошибке `1`–`16` сек) и обычные RPC-вызовы через `/usr/libexec/rpcd/getmygeo`; на время выполнения каждого запроса появляется дополнительный короткоживущий процесс `getmygeo`.
- Ориентировочный пик при одновременном обновлении (до 2 параллельных списков, `chunk_mem_mb=4` MiB), `path_tmp_dir` в `/tmp` (`max_tmp_mb=6` MiB) и открытой вкладке LuCI (2 активных процесса `rpcd`) — **~53–73 MiB** ОЗУ (без LuCI — **~38–58 MiB**).
- `GOMEMLIMIT` в `/etc/default/getmygeo` применяется **отдельно** к брокеру и к дочернему рабочему процессу (не общий лимит и не распространяется на процессы `rpcd`). При жёсткой нехватке ОЗУ можно также вынести `path_tmp_dir` из RAM или включить `GETMYGEO_NO_DROP_PRIVS=1` (останется один процесс демона).

## Ручное копирование файлов

| Источник | Назначение |
| --- | --- |
| `getmygeo/dist/linux_<arch>/getmygeo` | `/usr/bin/getmygeo` |
| `getmygeo/openwrt/init.d/getmygeo` | `/etc/init.d/getmygeo` |
| `getmygeo/openwrt/rpcd/getmygeo` | `/usr/libexec/rpcd/getmygeo` |
| `getmygeo/openwrt/config.sample` | `/etc/config/getmygeo` |
| `getmygeo/openwrt/default/getmygeo` | `/etc/default/getmygeo` |
| `web/dist/api.js` | `/www/luci-static/resources/getmygeo/api.js` |
| `web/src/luci/modal*.js` | `/www/luci-static/resources/getmygeo/` |
| `web/src/style/*.css` | `/www/luci-static/resources/getmygeo/` |
| `web/src/luci/view/*.js` | `/www/luci-static/resources/view/getmygeo/` |
| `web/openwrt/acl.d/luci-app-getmygeo.json` | `/usr/share/rpcd/acl.d/luci-app-getmygeo.json` |
| `web/openwrt/menu/luci-app-getmygeo.json` | `/usr/share/luci/menu.d/luci-app-getmygeo.json` |

После ручного копирования выставите `chown root:getmygeo /etc/config/getmygeo && chmod 0640 /etc/config/getmygeo`, проверьте `getmygeo check`, перезапустите `getmygeo`, `rpcd` и `uhttpd`.

## Обновление пакетов

`/etc/config/getmygeo` и `/etc/default/getmygeo` отмечены как `conffiles` и сохраняются при обновлении. `postinst` пакета `luci-app-getmygeo` очищает `/tmp/luci-indexcache*` и `/tmp/luci-modulecache/*` и перезагружает `rpcd`.
