# Диагностика и частые проблемы

[← К README](../../README.ru.md)

Начните с проверки конфигурации и окружения:

```sh
getmygeo check
logread -e getmygeo
```

## `permission denied` при чтении `/etc/config/getmygeo`

При сохранении настроек через LuCI (`uci.apply()`) OpenWrt заменяет файл `/etc/config/getmygeo`, из-за чего владелец и права могут сброситься на `root:root 0600`. В актуальных версиях сервис и `init.d` восстанавливают `root:<группа> 0640` автоматически; если ошибка осталась на старой сборке, выполните:

```sh
chown root:getmygeo /etc/config/getmygeo
chmod 0640 /etc/config/getmygeo
/etc/init.d/getmygeo restart
```

## Обновление отклоняется из-за резкого падения записей

Если новый список сильно меньше предыдущего и превышает порог `max_drop_pct` (по умолчанию `80%`), сервис отклоняет обновление, чтобы не заменить рабочий файл пустым или сломанным ответом. Проверьте источник (например, через `getmygeo-cli fetch`) и при необходимости скорректируйте `max_drop_pct` в секции `global`.

## Проблемы с прокси или загрузкой

Проверьте доступность прокси и выходной HTTPS-запрос:

```sh
getmygeo-cli ping-proxy socks5h://127.0.0.1:1080
```

При таймаутах или больших списках увеличьте `timeout` (секунды), `retries` или `max_download_mb` (MiB).

## Нехватка ОЗУ или места во временном каталоге

- Уменьшите `chunk_mem_mb` (например, до `2`–`4` MiB).
- В `/etc/default/getmygeo` задайте `GOMEMLIMIT` (например, `64MiB`).
- Если `path_tmp_dir` указывает на `/tmp` (RAM), перенесите его на постоянное хранилище или задайте `max_tmp_mb`.

## После обновления не обновился интерфейс LuCI

Сбросьте кэш LuCI и перезагрузите `rpcd`:

```sh
rm -rf /tmp/luci-indexcache* /tmp/luci-modulecache/*
/etc/init.d/rpcd reload
/etc/init.d/uhttpd restart
```

Затем обновите страницу в браузере с очисткой кэша (`Ctrl+F5`).
