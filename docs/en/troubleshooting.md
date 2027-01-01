# Troubleshooting

[← Back to README](../../README.md)

Start with configuration diagnostics and logs:

```sh
getmygeo check
logread -e getmygeo
```

## Multiple processes in `pidof getmygeo` and `Name: 7`

This is expected:
- With privilege separation enabled, **two processes** stay running: the parent broker (`Name: getmygeo`, ~9.5 MiB RSS) and the unprivileged worker (`Name: 7`, ~13.7 MiB RSS). `7` is the `/proc/self/fd/7` file descriptor used to exec the worker.
- While LuCI is open, `rpcd` spawns `/usr/bin/getmygeo rpcd` helpers for RPC calls and `event.wait` long-polling (`5`s timeout) — roughly ~7.4–7.7 MiB RSS each until the request finishes.

Check actual RAM usage:

```sh
for p in $(pidof getmygeo); do echo "=== PID $p ==="; grep -iE "Name|VmHWM|VmRSS" /proc/$p/status 2>/dev/null; done
```

## `permission denied` reading `/etc/config/getmygeo`

When LuCI saves settings via `uci.apply()`, OpenWrt replaces `/etc/config/getmygeo` and resets ownership/mode to `root:root 0600`. Current versions restore `root:<group> 0640` automatically in the daemon and `init.d`. On older builds:

```sh
chown root:getmygeo /etc/config/getmygeo
chmod 0640 /etc/config/getmygeo
/etc/init.d/getmygeo restart
```

## `script` hook returns an error

`type = 'script'` is currently a stub (`ErrScriptNotImplemented`). To run a custom script, use `type = 'shell'` and put the script path in `command` (note the `30`-second timeout).

## Cannot delete a list (`target in use` / update running)

Deletion is refused when:
- the list is actively updating (wait for it to finish);
- another process (for example, a VPN core) holds the output file open (checked via `/proc/*/fd` and `/proc/*/maps`).

## Update rejected due to record-count drop

If the new list shrinks past `max_drop_pct` (default `80%`) relative to `baseline_count` in `state.json`, the update is rejected. Inspect the upstream response with `getmygeo-cli fetch`, and adjust `max_drop_pct` in `global` if the drop is expected.

## Proxy or download issues

```sh
getmygeo-cli ping-proxy socks5h://127.0.0.1:1080
```

This tests both TCP connectivity and an outbound HTTPS request through the proxy. For slow or large sources, increase `timeout`, `retries`, or `max_download_mb`.

## Low RAM or temporary space

- Set `GOMEMLIMIT` in `/etc/default/getmygeo` (remember it applies **separately** to the broker and child worker, not as a shared cap, and does not apply to `rpcd` helpers).
- Lower `chunk_mem_mb` (e.g. `2`–`4` MiB).
- Move `path_tmp_dir` off `/tmp` (RAM) to persistent storage, or set `max_tmp_mb`.
- As a last resort, disable privilege separation (`GETMYGEO_NO_DROP_PRIVS=1` in `/etc/default/getmygeo`) to remove the second Go process.

## LuCI UI did not refresh after upgrade

```sh
rm -rf /tmp/luci-indexcache* /tmp/luci-modulecache/*
/etc/init.d/rpcd reload
/etc/init.d/uhttpd restart
```

Then hard-refresh the browser (`Ctrl+F5`).
