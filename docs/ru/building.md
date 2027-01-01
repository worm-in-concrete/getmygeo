# Сборка из исходников

[← К README](../../README.ru.md)

## Бэкенд и `getmygeo-cli` (Go)

Требуется Go `1.27+`. В проекте нет C-кода и ассемблера (`CGO_ENABLED=0`), поэтому исходники собираются под любую архитектуру Go.

Сборка сервиса `getmygeo`:

```sh
cd getmygeo
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o dist/linux_arm64/getmygeo ./cmd/getmygeo
```

Сборка автономного `getmygeo-cli`:

```sh
cd getmygeo
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist-cli/getmygeo-cli ./cmd/getmygeo-cli
```

Примеры флагов кросс-компиляции:
- ARMv7: `GOOS=linux GOARCH=arm GOARM=7`
- MIPS little-endian / big-endian (softfloat): `GOOS=linux GOARCH=mipsle GOMIPS=softfloat` / `GOARCH=mips GOMIPS=softfloat`
- Windows / macOS (для `getmygeo-cli`): `GOOS=windows GOARCH=amd64` / `GOOS=darwin GOARCH=arm64`

На Windows есть скрипт `getmygeo/build.ps1` (например, `.\build.ps1 -TargetList linux/arm64`).

Примечание: теги сборки `-tags utls` и `-tags mihomo` сейчас являются заглушками — внешние зависимости `utls` и `yaml/v3` в `go.mod` не добавлены; YAML для Mihomo работает на стандартной библиотеке Go.

## Веб-интерфейс LuCI

Требуются Node.js `22+` и `npm`. `webpack` и `webpack-cli` используются только на этапе сборки; готовый бандл не имеет runtime-зависимостей.

```sh
cd web
npm ci
npm run test:all
npm run build
```

Результат записывается в `web/dist/`.

## Скрипты развёртывания (PowerShell)

- `web/deploy.ps1` — собирает фронтенд, готовит дерево файлов OpenWrt в `web/dist/stage`, загружает по `scp`, сверяет MD5 и перезапускает `rpcd` и `uhttpd`.
- `getmygeo/deploy.ps1` — кросс-компилирует `getmygeo` под `linux/arm64`, загружает `/usr/bin/getmygeo`, сверяет MD5 и перезапускает службу.

## Сборка пакетов и релизов в CI

- `.github/workflows/openwrt-package.yml` — ручной workflow для `.ipk` (`openwrt-24.10`) и `.apk` (`openwrt-25.12`) под 8 архитектур OpenWrt (значение по умолчанию — `all`).
- `.github/workflows/cli-build.yml` — ручной workflow для `getmygeo-cli` под 9 целей (`linux`, `darwin`, `windows`, по умолчанию `all`) с отдельным файлом `SHA256SUMS-cli`.
