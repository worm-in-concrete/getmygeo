# Установка и первый запуск на OpenWrt

[← К README](../../README.ru.md)

## Поддерживаемые ветки и архитектуры

В GitHub Actions пакеты собираются под:

- `openwrt-24.10` (формат `.ipk`)
- `openwrt-25.12` (формат `.apk`)

Архитектуры:

`aarch64_generic`, `aarch64_cortex-a53`, `x86_64`, `arm_cortex-a9`, `arm_cortex-a7_neon-vfpv4`, `arm_cortex-a15_neon-vfpv4`, `mipsel_24kc`, `mips_24kc`.

Пакет `luci-app-getmygeo` архитектурно независим (`PKGARCH=all`) и зависит от `getmygeo` и `luci-base`.

## Установка пакетов

Скачайте `getmygeo` и `luci-app-getmygeo` для вашей архитектуры и ветки OpenWrt (при необходимости проверьте `SHA256SUMS`) и скопируйте на роутер.

Для OpenWrt 24.10 (`opkg` / `.ipk`):

```sh
opkg install ./getmygeo_*.ipk ./luci-app-getmygeo_*.ipk
```

Для OpenWrt 25.12 (`apk`):

```sh
apk add --allow-untrusted ./getmygeo-*.apk ./luci-app-getmygeo-*.apk
```

После установки проверьте конфигурацию и запустите сервис:

```sh
getmygeo check
/etc/init.d/getmygeo enable
/etc/init.d/getmygeo start
/etc/init.d/rpcd reload
```

Веб-интерфейс появится в LuCI в разделе **Services → GetMyGeo**. Если пункт меню не появился сразу, перезапустите `uhttpd` или обновите страницу без кэша.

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

После ручного копирования выставите права `0640` и владельца `root:getmygeo` на `/etc/config/getmygeo`, проверьте конфигурацию через `getmygeo check`, затем перезапустите `getmygeo`, `rpcd` и `uhttpd`.

## Обновление

При обновлении пакетов `/etc/config/getmygeo` и `/etc/default/getmygeo` помечены как `conffiles` и сохраняются. Скрипт `postinst` у `luci-app-getmygeo` сам очищает кэш LuCI (`/tmp/luci-indexcache*`, `/tmp/luci-modulecache/*`) и перезагружает `rpcd`.

## Первый запуск на роутерах с малой ОЗУ

- В `/etc/default/getmygeo` можно задать `GOMEMLIMIT` (например, `64MiB`).
- В `/etc/config/getmygeo` уменьшите `chunk_mem_mb` при необходимости (по умолчанию `4` MiB).
- Для `path_tmp_dir` по умолчанию в `config.sample` используется постоянное хранилище (`/etc/getmygeo/tmp`); если свободной ОЗУ достаточно и нужно беречь флеш-память, его можно переключить на `/tmp/getmygeo`.
