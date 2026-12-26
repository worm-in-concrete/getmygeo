# getmygeo

[Русская версия](README.ru.md)

Daemon, CLI, `rpcd` shim, and LuCI web interface for fetching, converting, and deploying geo-routing lists on OpenWrt.

## Components

- `getmygeo/` — Go binary (`daemon`, `call`, `rpcd`, `check`, `version`).
- `web/` — LuCI frontend built around a core/UI/LuCI wrapper layout (`src/core` -> `src/ui` -> `src/luci`).

## Supported Formats

| `output_type` | Extension | Description |
| --- | --- | --- |
| `dat` | `.dat` | V2Ray GeoIP / Geosite protobuf |
| `plain` | `.txt` | Canonical plain-text rules |
| `srs` | `.srs` | sing-box binary rule-set (v1/v2, stored under `path_configs_dir`) |
| `mrs` | `.mrs` | Mihomo binary rule-set v1 (`domain` and `ipcidr`) |
| `json` | `.json` | sing-box JSON rule-set |
| `dnsmasq` | `.conf` | dnsmasq configuration rules |
| `nftables` | `.nft` | nftables set definitions |
| `adblock` | `.txt` | AdBlock filter syntax (`||domain^`) |
| `mihomo` | `.yaml` | Mihomo YAML rule-provider |

Input format is detected from headers, magic bytes, or URL extension. When `database.name` contains no `.`, the target filename is `<path>/<name>.<ext>`.

## Privilege Separation

By default, the daemon starts as a privileged parent broker and spawns an unprivileged worker process running as `daemon_user` (default: `getmygeo`):

- Parent executes configured `hook` entries and applies validated list/group mutations over IPC.
- Worker handles network fetches, conversions, and sandboxed file I/O.
- Filesystem access is restricted to configured `sandbox` directories (`path_tmp_dir`, `path_output_dir`, `path_configs_dir`, `path_state_dir`, read-only `path_input_dir`).
- Admin socket (`/var/run/getmygeo.sock`) carries `AccessAdmin` commands (including `daemon.shutdown`).
- `rpcd` socket (`/var/run/getmygeo-rpcd.sock`) excludes `AccessAdmin` commands.

Pass `--no-drop-privs` to run in-process without spawning the child worker.

## Building

### Backend (Go)

Requirements: Go `1.27+`.

```sh
cd getmygeo
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o dist/linux_arm64/getmygeo ./cmd/getmygeo
```

On Windows, `getmygeo/build.ps1` builds into `dist/<os>_<arch>/` with version metadata injected via `-ldflags`:

```powershell
cd getmygeo
.\build.ps1 -TargetList linux/arm64
```

### Frontend (LuCI / Web)

Requirements: Node.js `22+` and `npm`.

```sh
cd web
npm ci
npm run test:all
npm run build
```

Built assets are written to `web/dist/`.

## Deployment

### Manual installation on OpenWrt

Copy the following files to the router:

| Source | Target |
| --- | --- |
| `getmygeo/dist/linux_<arch>/getmygeo` | `/usr/bin/getmygeo` |
| `getmygeo/openwrt/init.d/getmygeo` | `/etc/init.d/getmygeo` |
| `getmygeo/openwrt/config.sample` | `/etc/config/getmygeo` (initial setup) |
| `web/dist/api.js` | `/www/luci-static/resources/getmygeo/api.js` |
| `web/src/luci/modal*.js` | `/www/luci-static/resources/getmygeo/` |
| `web/src/style/*.css` | `/www/luci-static/resources/getmygeo/` |
| `web/src/luci/view/*.js` | `/www/luci-static/resources/view/getmygeo/` |
| `web/openwrt/acl.d/luci-app-getmygeo.json` | `/usr/share/rpcd/acl.d/luci-app-getmygeo.json` |
| `web/openwrt/menu/luci-app-getmygeo.json` | `/usr/share/luci/menu.d/luci-app-getmygeo.json` |

Then validate the configuration and restart services:

```sh
getmygeo check
/etc/init.d/getmygeo enable
/etc/init.d/getmygeo restart
/etc/init.d/rpcd restart
/etc/init.d/uhttpd restart
```

### PowerShell helper scripts

`web/deploy.ps1` builds the frontend, stages the OpenWrt directory layout in `web/dist/stage`, uploads via `scp`, verifies `api.js` by MD5, and restarts `rpcd` and `uhttpd`:

```powershell
.\web\deploy.ps1 -RemoteUser root -RemoteHost rt
```

`getmygeo/deploy.ps1` cross-compiles the binary for `linux/arm64`, uploads `/usr/bin/getmygeo`, verifies the MD5 hash, and restarts the service.

## CLI Usage

```sh
getmygeo [flags] <command> [args...]
```

Common flags:

- `-c <path>` — config path (default `/etc/config/getmygeo`, env `GETMYGEO_CONFIG`).
- `-s <path>` — admin socket path (default `/var/run/getmygeo.sock`, env `GETMYGEO_SOCK`).
- `--rpcd-socket <path>` — `rpcd` socket path (default `/var/run/getmygeo-rpcd.sock`, env `GETMYGEO_RPCD_SOCK`).
- `-logfile <path|stderr|->` — log output (`-` selects syslog; default `/var/log/getmygeo.log`; `init.d` defaults to `stderr`).
- `-format <text|json>` — log format override.
- `-debug` — enable debug logging.
- `--no-drop-privs` — disable parent/child privilege separation.
- `--user <name>` — override `daemon_user`.

Commands:

- `daemon` — run the background service.
- `call <method> [args]` — invoke an RPC method over the local socket.
- `rpcd` — run the `rpcd` JSON-RPC shim on stdin/stdout.
- `check` — validate configuration, sandbox access, privilege separation, and hooks.
- `version` — print build information.

## Configuration

Configuration is stored in `/etc/config/getmygeo` (UCI format). See [`getmygeo/openwrt/config.sample`](getmygeo/openwrt/config.sample) for a complete example.

Main sections:

- `config global` — scheduling (`auto_update`, `update_on_boot`, `update_interval`, `timezone`), network (`proxy`, `user_agent`, `timeout`, `retries`, `max_download_mb`), processing limits (`max_drop_pct`, `chunk_mem_mb`, `max_tmp_mb`), and `daemon_user`.
- `config sandbox` — allowed roots: `path_tmp_dir`, `path_output_dir`, `path_configs_dir`, `path_state_dir`, and optional read-only `path_input_dir`. Multiple paths may be separated by commas or repeated `list` entries.
- `config database` — list definitions (`name`, `enabled`, `url`, `type`, `output_type`, `path`, `tag`, `interval`, `timezone`, `at`) and optional processing options (`proxy`, `user_agent`, `header`, `source`, `select_tag`, `attr_filter`, `include`, `exclude`, `aggregate`, `split_mode`, `format_version`, `format_target`).
- `config group` — named groups (`list member`).
- `config hook` — post-update actions (`service`, `dae`, `shell`, `script`). Managed in root-owned UCI configuration.

Metadata (ETag, Last-Modified, SHA-256, source format, record counts, timestamps, last error) is persisted in `state.json` under `path_state_dir`. List bodies are not cached in `state.json`.

## Web Interface

Menu paths in LuCI:

- `Services -> GetMyGeo -> Lists` — list status, manual updates, list creation/editing, and group editing.
- `Services -> GetMyGeo -> Configuration` — global settings, sandbox paths, post-update hooks, and daemon version. Changes are staged/applied through LuCI UCI and trigger `daemon.reload`. Changing sandbox paths or `daemon_user` requires restarting the `getmygeo` service.

## License

[GNU General Public License v3.0](LICENSE)
