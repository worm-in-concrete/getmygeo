# Building from Source

[← Back to README](../../README.md)

## Backend and `getmygeo-cli` (Go)

Requires Go `1.27+`. There is no C code or assembly (`CGO_ENABLED=0`), so the source builds for any Go target architecture.

Build the `getmygeo` service:

```sh
cd getmygeo
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o dist/linux_arm64/getmygeo ./cmd/getmygeo
```

Build standalone `getmygeo-cli`:

```sh
cd getmygeo
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o dist-cli/getmygeo-cli ./cmd/getmygeo-cli
```

Cross-compilation flags:
- ARMv7: `GOOS=linux GOARCH=arm GOARM=7`
- MIPS little-endian / big-endian (softfloat): `GOOS=linux GOARCH=mipsle GOMIPS=softfloat` / `GOARCH=mips GOMIPS=softfloat`
- Windows / macOS (`getmygeo-cli`): `GOOS=windows GOARCH=amd64` / `GOOS=darwin GOARCH=arm64`

On Windows, use `getmygeo/build.ps1` (for example, `.\build.ps1 -TargetList linux/arm64`).

Note: build tags `-tags utls` and `-tags mihomo` are currently stubs — neither `utls` nor `yaml/v3` is in `go.mod`; Mihomo YAML support uses the Go standard library.

## LuCI web interface

Requires Node.js `22+` and `npm`. `webpack` and `webpack-cli` are build-time only; the compiled bundle has zero runtime dependencies.

```sh
cd web
npm ci
npm run test:all
npm run build
```

Output goes to `web/dist/`.

## PowerShell deploy scripts

- `web/deploy.ps1` — builds the frontend, stages the OpenWrt file tree in `web/dist/stage`, uploads via `scp`, verifies MD5, and restarts `rpcd` and `uhttpd`.
- `getmygeo/deploy.ps1` — cross-compiles `getmygeo` for `linux/arm64`, uploads `/usr/bin/getmygeo`, verifies MD5, and restarts the service.

## CI package and release builds

- `.github/workflows/openwrt-package.yml` — manual workflow for `.ipk` (`openwrt-24.10`) and `.apk` (`openwrt-25.12`) across 8 OpenWrt architectures (default `all`).
- `.github/workflows/cli-build.yml` — manual workflow for `getmygeo-cli` across 9 targets (`linux`, `darwin`, `windows`, default `all`) with `SHA256SUMS-cli`.
