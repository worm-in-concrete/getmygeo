# Сборка из исходников

[← К README](../../README.ru.md)

## Бэкенд и `getmygeo-cli` (Go)

Требуется Go `1.27+`.

Сборка сервиса `getmygeo`:

```sh
cd getmygeo
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o dist/linux_arm64/getmygeo ./cmd/getmygeo
```

Сборка автономного `getmygeo-cli` (пример для Linux `amd64`):

```sh
cd getmygeo
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist-cli/getmygeo-cli ./cmd/getmygeo-cli
```

Для `armv7` укажите `GOOS=linux GOARCH=arm GOARM=7`, для `mipsle` / `mips` — `GOMIPS=softfloat`. На Windows доступен скрипт `getmygeo/build.ps1` (например, `.\build.ps1 -TargetList linux/arm64`).

Примечание: теги сборки `-tags utls` и `-tags mihomo` сейчас являются заглушками (внешние зависимости `utls` и `yaml/v3` в `go.mod` не подключены); YAML-поддержка Mihomo работает на стандартной библиотеке Go без дополнительных тегов.

## Веб-интерфейс LuCI

Требуются Node.js `22+` и `npm`.

```sh
cd web
npm ci
npm run test:all
npm run build
```

Готовый бандл записывается в `web/dist/`.

## Скрипты развёртывания (PowerShell)

- `web/deploy.ps1` — собирает фронтенд, формирует дерево файлов OpenWrt в `web/dist/stage`, копирует по `scp`, сверяет MD5 и перезапускает `rpcd` и `uhttpd`.
- `getmygeo/deploy.ps1` — собирает бинарник под `linux/arm64`, загружает `/usr/bin/getmygeo`, сверяет MD5 и перезапускает сервис.

## Пакеты OpenWrt и готовые релизы в CI

В репозитории настроены ручные GitHub Actions workflow:

- `.github/workflows/openwrt-package.yml` — собирает `.ipk` (`openwrt-24.10`) и `.apk` (`openwrt-25.12`) под 8 архитектур OpenWrt (по умолчанию `all`).
- `.github/workflows/cli-build.yml` — собирает `getmygeo-cli` под 9 целей (`linux`, `darwin`, `windows`, по умолчанию `all`) с контрольными суммами `SHA256SUMS-cli`.
