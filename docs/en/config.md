# Configuration, Limits, and Service Commands

[← Back to README](../../README.md)

The main config file is `/etc/config/getmygeo` (UCI). A sample is available at [`getmygeo/openwrt/config.sample`](../../getmygeo/openwrt/config.sample). Validate manual edits with `getmygeo check`.

## UCI value types

- **bool:** `1`, `true`, `on`, `yes` → enabled; anything else (e.g. `0`) → disabled.
- **string list:** comma-separated in `option`, or repeated `list` entries.
- **raw string list:** repeated `list` entries only (never split on commas — important for `header`, `source`, `attr_filter`, `include`, `exclude`).
- **timezone:** IANA timezone name (validated via the system timezone database).
- **time of day:** exact 24-hour time `HH:MM` (e.g. `04:30`).

## `global` section

| Option | Type | Bounds | Default | Purpose |
| --- | --- | --- | --- | --- |
| `debug` | bool | — | `0` | Verbose logging |
| `auto_update` | bool | — | `1` | Scheduled automatic updates |
| `update_on_boot` | bool | — | `1` | Trigger an update check on start |
| `update_interval` | int | `>= 1` | `360` | Global update interval (minutes) |
| `timezone` | timezone | IANA | system | Default timezone |
| `proxy` | string | `http`/`https`/`socks5`/`socks5h` | — | Global proxy (no `\r`/`\n`) |
| `user_agent` | string | no `\r`/`\n` | — | `User-Agent` header |
| `daemon_user` | string | existing user | `getmygeo` | Unprivileged worker account |
| `timeout` | int | `>= 1` | `300` | HTTP request timeout (seconds) |
| `retries` | int | `0..10` | `2` | Retries on transient failures |
| `max_download_mb` | int | `>= 1` | `256` | Max source download size (MiB) |
| `max_drop_pct` | int | `1..99` | `80` | Max allowed record-count drop (%) |
| `chunk_mem_mb` | int | `1..2048` | `4` | Shared RAM budget for external sort (MiB) |
| `max_tmp_mb` | int | `>= 0` | `0` | Temp workspace cap for sorting (MiB; `0` = unlimited) |

## `sandbox` section

Multiple directories can be comma-separated or repeated `list` entries:

- `path_tmp_dir` — temp workspace and external sort (`config.sample`: `/etc/getmygeo/tmp`; on RAM-rich routers you can switch to `/tmp/getmygeo` to reduce flash wear).
- `path_output_dir` — compiled lists except `srs` (`config.sample`: `/usr/share/v2ray`).
- `path_configs_dir` — compiled `srs` files (`config.sample`: `/etc/sing-box`).
- `path_state_dir` — directory for `state.json` (default `/var/lib/getmygeo`).
- `path_input_dir` — local source files (read-only).

Changing `sandbox` paths or `daemon_user` requires `/etc/init.d/getmygeo restart`.

## `database` section (list)

| Option | Type | Bounds | Purpose |
| --- | --- | --- | --- |
| `name` | string | `[A-Za-z0-9._-]`, len `1..64`, not `.`/`..` | List name; format extension is appended when it has no dot |
| `enabled` | bool | — | Whether the list is enabled |
| `url` | string | required unless `source` is set | Primary source (HTTP(S) or `file://`) |
| `type` | enum | `ip`, `domain` | Record type |
| `output_type` | enum | `plain`, `dat`, `srs`, `mrs`, `json`, `dnsmasq`, `nftables`, `adblock`, `mihomo` | Output format |
| `path` | string | must be inside `sandbox` | Custom destination directory |
| `tag` | string | — | Section tag for `.dat` output |
| `interval` | int | `>= 0` (`0` = global) | Per-list interval (minutes) |
| `timezone` | timezone | IANA | Per-list timezone |
| `at` | time | `HH:MM` | Exact run time (overrides `interval`) |
| `proxy` | string | `http`/`https`/`socks5`/`socks5h` | Per-list proxy override |
| `user_agent` | string | no `\r`/`\n` | Per-list `User-Agent` override |
| `header` | raw list | `'Name: Value'`, RFC 9110, cannot override `Host`/`Content-Length`/`Transfer-Encoding`/`Connection` | Custom HTTP headers |
| `source` | raw list | non-empty, no control chars | Extra sources merged with `url` |
| `select_tag` | string | no control chars | Extract one tag from a `.dat` source |
| `attr_filter` | raw list | valid predicate, e.g. `@cn`, `@-ads` | v2fly attribute filter |
| `include` / `exclude` | raw list | valid `plain` rules | Local additions / exclusions |
| `aggregate` | bool | — | Merge CIDRs and deduplicate domains |
| `split_mode` | enum | `domain`, `ip` | Filter mixed lists |
| `format_version` | int | `1..3` (or unset) | Version for `srs` (default `2`) and `json` (default `3`) |
| `format_target` | string | no control chars | Format target (see [formats.md](formats.md)) |

Mutation behavior:
- **Renaming** a list updates references to it in groups and hooks automatically.
- **Deleting** a list is refused while it is actively updating or while another process holds its output file open (checked via `/proc`). If no other list references that file, it is removed softly.
- **Target overlaps:** two lists cannot write to the same resolved output file path.

## `group` section

`config group '<name>'` with repeated `list member '<list_name>'`.
Group name rules: `[A-Za-z0-9_-]`, length `1..64` — **dots are forbidden** because the group name becomes a UCI section name, and dots break `uci get` path addressing. Deleting a group leaves its lists ungrouped; renaming updates hook references automatically.

## `hook` section (post-update hooks)

| Option | Type | Bounds | Default | Purpose |
| --- | --- | --- | --- | --- |
| `name` | string | `[A-Za-z0-9._-]`, len `1..64`, not `.`/`..` | — | Hook name |
| `enabled` | bool | — | `1` / `0` | Whether the hook is enabled |
| `type` | enum | `service`, `dae`, `shell`, `script` | — | Handler type |
| `target` | string | for `service`: `[A-Za-z0-9._-]`, `1..64`, no `..`, cannot start with `.`/`-` | — | Service name in `/etc/init.d/` (or path for `script`) |
| `action` | enum | `reload`, `restart`, `start`, `stop`, `reopen` (`dae` allows **only** `reload` or `restart`) | `reload` | Action |
| `command` | string | non-empty, no `\0` | — | Command for `shell` (`/bin/sh -c`) |
| `debounce` | int | `0..300` | `3` | Coalescing delay (seconds) |
| `list` / `group` | string list | names or `*` | — | Scope |

Execution details:
- **Execution timeout** per hook is `30` seconds.
- **`type = 'script'` is currently a stub** (returns `ErrScriptNotImplemented`). Use `type = 'shell'` with your script path in `command` to run a custom script.
- **`type = 'dae'`** runs `/etc/init.d/dae` if present, otherwise looks up `dae` in `PATH`.
- Environment variables passed to hooks: `GETMYGEO_HOOK`, `GETMYGEO_HOOK_TYPE`, `GETMYGEO_HOOK_ACTION`, `GETMYGEO_LIST`, `GETMYGEO_LISTS`, `GETMYGEO_GROUP`, `GETMYGEO_GROUPS`.

## `/etc/default/getmygeo` variables

Applied by `init.d` on startup (restart via `/etc/init.d/getmygeo restart`):

- `GOMEMLIMIT` — Go soft memory limit **per process** (passed to broker and forwarded to worker; not a shared cap and not inherited by `rpcd` helpers).
- `GETMYGEO_USER` — unprivileged worker user (must match `daemon_user`).
- `GETMYGEO_NO_DROP_PRIVS` — `1` to disable privilege separation.
- `GETMYGEO_RPCD_SOCK` — override `rpcd` socket path.
- `GETMYGEO_TMP_DIRS`, `GETMYGEO_STATE_DIRS` — directories chowned to `GETMYGEO_USER` on start.
- `GETMYGEO_LOGFILE` — `stderr` (routed to `logread`), `-` (syslog), or an absolute file path.
- `GETMYGEO_LOG_CLEAR` (`1` to rotate into `.old` on restart), `GETMYGEO_LOG_MAX_KB` (`1024` KiB), `GETMYGEO_LOG_OLD_MAX_KB` (`2048` KiB; `0` disables `.old`).

## `getmygeo` binary flags

- `-c <path>` — config path (default `/etc/config/getmygeo` or `$GETMYGEO_CONFIG`).
- `-s <path>` — admin socket (default `/var/run/getmygeo.sock` or `$GETMYGEO_SOCK`).
- `--rpcd-socket <path>` — `rpcd` socket (default `/var/run/getmygeo-rpcd.sock` or `$GETMYGEO_RPCD_SOCK`).
- `-logfile <path|stderr|->` — log output (default `/var/log/getmygeo.log`; `init.d` defaults to `stderr`).
- `-clear`, `-log-max-kb`, `-log-old-max-kb` — log file rotation.
- `-format <text|json>` — log format override.
- `-debug` — enable debug logging.
- `--no-drop-privs` — run in-process without spawning a child.
- `--user <name>` — override `daemon_user`.

## `state.json` fields

Stored in `path_state_dir`. Per-list fields:
`etag`, `last_modified`, `sha256`, `size`, `source_format`, `source_validators` (per-source validators for merged lists), `last_checked` (unix), `last_updated` (unix), `last_error`, `record_count`, `baseline_count` (reference count used by `max_drop_pct`), `not_modified`.

## `getmygeo call` commands

Access levels: `Read` (also allowed via `rpcd` read ACL), `Write` (allowed via `rpcd` write ACL), `Admin` (local `/var/run/getmygeo.sock` only).

- **Daemon:**
  - `daemon.reload` `[Write]` — reload config and reschedule updates.
  - `daemon.stats` `[Read]` — runtime statistics.
  - `daemon.check` `[Read]` — config and environment diagnostics.
  - `daemon.log` `[Write]` — emit diagnostic log records.
  - `daemon.ping_proxy` `[Write]` — check TCP reachability and outbound HTTPS through a proxy.
  - `daemon.shutdown` `[Admin]` — gracefully stop the daemon.
- **Lists:**
  - `list.all`, `list.get`, `list.status`, `list.inspect`, `list.inspect_tag`, `list.search`, `list.help` `[Read]`
  - `list.update`, `list.update_all`, `list.create`, `list.set`, `list.delete` `[Write]`
- **Groups:**
  - `group.all` `[Read]`
  - `group.create`, `group.set`, `group.delete` `[Write]`
- **Events:**
  - `event.snapshot`, `event.wait` `[Read]` — audit ring (non-blocking / long-poll).
- **Meta:**
  - `meta.version`, `meta.check_update`, `meta.methods`, `meta.schema`, `meta.manifest`, `meta.help` `[Read]`

Inspect any command's schema via `getmygeo call meta.schema '{"name":"list.update"}'` or `getmygeo help`.
