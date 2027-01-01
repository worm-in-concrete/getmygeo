# Installation and First Run on OpenWrt

[← Back to README](../../README.md)

## Supported branches and architectures

GitHub Actions (`.github/workflows/openwrt-package.yml`) builds packages for:

- `openwrt-24.10` (`.ipk`)
- `openwrt-25.12` (`.apk`)

Architectures:
`aarch64_generic`, `aarch64_cortex-a53`, `x86_64`, `arm_cortex-a9`, `arm_cortex-a7_neon-vfpv4`, `arm_cortex-a15_neon-vfpv4`, `mipsel_24kc`, `mips_24kc`.

`luci-app-getmygeo` is architecture-independent (`PKGARCH=all`) and depends on `getmygeo` and `luci-base`.

## Package installation

Download `getmygeo` and `luci-app-getmygeo` for your branch and architecture (verify `SHA256SUMS`) and copy them to the router.

OpenWrt 24.10 (`opkg`):

```sh
opkg install ./getmygeo_*.ipk ./luci-app-getmygeo_*.ipk
```

OpenWrt 25.12 (`apk`):

```sh
apk add --allow-untrusted ./getmygeo-*.apk ./luci-app-getmygeo-*.apk
```

Verify and start the service:

```sh
getmygeo check
/etc/init.d/getmygeo enable
/etc/init.d/getmygeo start
/etc/init.d/rpcd reload
```

The web UI appears under **Services → GetMyGeo**. If the menu entry does not appear right away, restart `uhttpd` or hard-refresh the browser.

## What happens on service start

1. `init.d` (`START=90`, `USE_PROCD=1`) loads `/etc/default/getmygeo` and, with privilege separation enabled, restores `0640 root:<group>` on `/etc/config/getmygeo` (regular non-symlink file only).
2. `getmygeo daemon` validates the configuration and starts the broker (or runs in-process with `--no-drop-privs`).
3. The broker opens the sandbox directories, spawns the unprivileged worker (default user `getmygeo`), and opens `/var/run/getmygeo.sock` and `/var/run/getmygeo-rpcd.sock`.
4. With `auto_update=1` and `update_on_boot=1`, the scheduler triggers an initial update check.

## RAM usage guidelines

Measured on OpenWrt (with privilege separation):

| Process | `Name` in `/proc` | `VmRSS` | `VmHWM` (peak) |
| --- | --- | --- | --- |
| Broker (parent) | `getmygeo` | ~9.5 MiB | ~12.4 MiB |
| Worker (child) | `7` (fd) | ~13.7 MiB | ~16.1 MiB |
| `rpcd` request / long-poll (while LuCI is open) | `getmygeo` | ~7.4–7.7 MiB each | ~7.4–7.7 MiB |

- At idle, the two daemon processes use **~23 MiB RSS** (peak **~28.5 MiB**).
- While LuCI is open, it runs `event.wait` long-polling (`5`s timeout, `1`–`16`s backoff on error) and regular RPC calls via `/usr/libexec/rpcd/getmygeo`; each active call spawns a short-lived `getmygeo` process.
- Estimated peak during updates (up to 2 parallel pipelines, `chunk_mem_mb=4` MiB) with `path_tmp_dir` on `/tmp` (`max_tmp_mb=6` MiB) and LuCI open (2 active `rpcd` calls): **~53–73 MiB** total RAM (**~38–58 MiB** without LuCI).
- `GOMEMLIMIT` in `/etc/default/getmygeo` applies **per process** to the broker and child worker (not a shared cap, and not inherited by `rpcd` helpers). On tight-RAM routers you can also move `path_tmp_dir` off RAM or set `GETMYGEO_NO_DROP_PRIVS=1` to run as a single daemon process.

## Manual file installation

| Source | Destination |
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

After copying manually, run `chown root:getmygeo /etc/config/getmygeo && chmod 0640 /etc/config/getmygeo`, verify with `getmygeo check`, and restart `getmygeo`, `rpcd`, and `uhttpd`.

## Upgrades

`/etc/config/getmygeo` and `/etc/default/getmygeo` are marked as `conffiles` and preserved on upgrade. The `postinst` script for `luci-app-getmygeo` clears `/tmp/luci-indexcache*` and `/tmp/luci-modulecache/*` and reloads `rpcd`.
