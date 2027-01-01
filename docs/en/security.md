# Security, Limitations, and Memory

[← Back to README](../../README.md)

## Dependencies

- **Backend (Go, `CGO_ENABLED=0`):** single external dependency — `github.com/klauspost/compress` (compression). No C code or assembly.
- **Frontend (LuCI):** zero runtime dependencies. `webpack` and `webpack-cli` are build-time only.

## Directory isolation (sandbox)

On Linux, every directory in `sandbox` is opened via `os.Root` (kernel-level `openat` confinement):

- `path_tmp_dir` — temporary files and external sort (read/write).
- `path_output_dir` — compiled lists except `srs` (read/write).
- `path_configs_dir` — compiled `srs` files (read/write).
- `path_state_dir` — `state.json` (read/write; default `/var/lib/getmygeo`).
- `path_input_dir` — local source files (read-only).

Operations inside the sandbox cannot escape the root or traverse symlinks outside it (symlink and TOCTOU protection).

## Process privilege separation

By default, `getmygeo daemon` runs as two processes:

- **Parent broker (`root`):** reads `/etc/config/getmygeo`, holds trusted hook definitions, restores config read permissions (`0640 root:<group>`, opening only a regular non-symlink file with `O_NOFOLLOW`), opens sandbox roots, and passes directory file descriptors to the worker.
- **Unprivileged worker** (user from `daemon_user`, default `getmygeo`): handles networking, conversion, search, and file writes inside the granted sandbox descriptors.

**Why `pidof getmygeo` shows `Name: 7`:** when `/proc/self/fd` is available, the broker execs the worker from an already-opened descriptor (`/proc/self/fd/7`) to prevent binary replacement between open and exec and avoid depending on parent directory traversal permissions. The kernel displays the descriptor number in `/proc/<pid>/status` under `Name:`.

Worker↔broker IPC is restricted to 8 operations:
`ping`, `hook.trigger`, `hook.sync`, `reload`, `config.mutate`, `sandbox.open_root`, `sandbox.check_in_use`, `config.ensure_access`.

Pass `--no-drop-privs` (or set `GETMYGEO_NO_DROP_PRIVS=1` in `/etc/default/getmygeo`) to run in a single process without spawning a child.

## Sockets and LuCI ACLs

- `/var/run/getmygeo.sock` — admin socket for `getmygeo call`. Serves all commands including `AccessAdmin` (`daemon.shutdown`).
- `/var/run/getmygeo-rpcd.sock` — socket for `rpcd` / LuCI. `AccessAdmin` commands are excluded.

ACL roles in `/usr/share/rpcd/acl.d/luci-app-getmygeo.json`:

- `luci-app-getmygeo` — menu entry access (`admin/services/getmygeo`).
- `luci-app-getmygeo-read` — read-only lists, metadata, diagnostics, event ring, and search (`uci` read: `getmygeo`, `system`).
- `luci-app-getmygeo-write` — triggering updates, editing lists/groups, `daemon.reload`, `daemon.log`, `daemon.ping_proxy`, and `uci` writes (`set`, `add`, `delete`, `apply`, `confirm`, `revert` on `getmygeo`).

## Hooks and end-to-end injection protection

Injection checks are applied at every stage of the pipeline:

1. **Config and HTTP fetches:**
   - `proxy`, `user_agent`, `header`: `\r`/`\n` rejected (CRLF injection). Header names are validated against RFC 9110; overriding `Host`, `Content-Length`, `Transfer-Encoding`, or `Connection` is blocked.
   - `select_tag`, `source`, `format_target`: control characters (`< 0x20` or `0x7f`) rejected.
   - List, hook, and service names: allowlist `[A-Za-z0-9._-]`, length `1..64`, no `..` (path traversal). Group names additionally forbid `.` (UCI section syntax).
   - Download size is capped by `max_download_mb` (default `256` MiB) with a `+1`-byte overflow check.
2. **Intermediate format parser (`plain`):**
   - Lines containing forbidden control characters are rejected; newlines and control bytes never pass into normalized output.
   - Invalid domains, CIDRs, and regular expressions are rejected. Regular expressions compile with Go's `regexp` (`RE2` — linear time, ReDoS-safe).
3. **Output format encoders:**
   - `dnsmasq`: rejects `/`, `\r`, and `\n` in both `target` and domain values.
   - `nftables`: validates the set name with an allowlist (`set <name> { ... }`); elements are validated CIDRs.
   - `mihomo` (YAML): all values are quoted as single-quoted YAML strings.
   - `sing-box` JSON: strings are safely JSON-escaped.
   - `adblock`: skips lines containing `/`, `*`, `?`, or `^`.
4. **Inspector and search:**
   - Queries reject control characters (`< 0x20` or `0x7f`) and are capped at `256` characters.
   - Scanned lines are capped at `64` KiB; results default to `100` (max `500`).
   - `regex` mode uses Go `RE2` (linear time, ReDoS-safe).
5. **LuCI web UI:**
   - No `eval`, `new Function`, `document.write`, `outerHTML`, or `insertAdjacentHTML`.
   - `innerHTML` is used only to clear containers (`el.innerHTML = ''`); all data and rules render as safe DOM nodes (XSS protection).
6. **Broker, hooks, and logs:**
   - The worker has no RPC commands to edit or run hooks directly — it only notifies the broker which lists changed.
   - Hooks are defined in `/etc/config/getmygeo` (via terminal or LuCI with `luci-app-getmygeo-write`) and executed by the broker.
   - `service` and `dae` run via `exec` without a shell (`/bin/sh -c` is used only for explicit `shell` hooks, which reject `\0`).
   - Only an allowlisted set of environment variables is passed to the child worker.
   - Sensitive values in logs (such as session tokens) are hashed with SHA-256 using a per-run random salt (correlatable within one process lifetime, unrecoverable afterward).

## Update and deletion safeguards

- Output files are replaced atomically (temp file + rename).
- If the upstream returns `HTTP 304` (`ETag` / `Last-Modified`), re-downloading and rewriting are skipped.
- If the new record count drops by more than `max_drop_pct` (`1..99%`, default `80%`), the update is rejected.
- Downloads are capped at `max_download_mb` (default `256` MiB).
- Deleting a list is refused while it is updating or while another process holds the target file open (checked via `/proc/*/fd` and `/proc/*/maps`).

## Memory usage and `GOMEMLIMIT`

**How `GOMEMLIMIT` works:** it is a soft memory limit **per Go process**, not a shared cap across all `getmygeo` processes.
- `init.d` passes `GOMEMLIMIT` to the parent broker via `procd` environment.
- The broker explicitly forwards `GOMEMLIMIT` to the child worker. Setting `GOMEMLIMIT=64MiB` therefore applies ~64 MiB to the broker and ~64 MiB to the worker separately (up to ~128 MiB combined for the pair).
- Short-lived `/usr/bin/getmygeo rpcd` processes spawned by `rpcd` for LuCI requests **do not inherit** the `getmygeo` service environment, so `GOMEMLIMIT` does not apply to them.

**Measured usage and peak RAM estimate** (privilege separation enabled, default 2 concurrent pipelines, `chunk_mem_mb=4` MiB, and `path_tmp_dir='/tmp/getmygeo'` in RAM with `max_tmp_mb=6` MiB):

- **Idle (LuCI closed):** broker **~9.5 MiB RSS** (`VmHWM` ~12.4 MiB) + worker `Name: 7` **~13.7 MiB RSS** (`VmHWM` ~16.1 MiB) = **~23 MiB RSS** (observed peak **~28.5 MiB**).
- **During updates (LuCI closed):** up to 2 lists run concurrently (sharing the `chunk_mem_mb=4` MiB sort budget) plus download/decode buffers and GC — roughly **+10–25 MiB** on the worker, plus up to **`6` MiB** in `/tmp/getmygeo` (tmpfs = RAM). Estimated total: **~38–58 MiB**.
- **Worst-case simultaneous peak (update + LuCI open):** add 1–2 short-lived `/usr/bin/getmygeo rpcd` helpers (**~7.4–7.7 MiB RSS** each, including `event.wait` long-poll with a `5`s timeout). Estimated total: **~53–73 MiB**.

On tight-RAM routers: move `path_tmp_dir` off `/tmp` (RAM) to persistent storage, lower `chunk_mem_mb` (e.g. `2` MiB), size `GOMEMLIMIT` accounting for per-process behavior, or disable privilege separation (`GETMYGEO_NO_DROP_PRIVS=1`).

## Out of scope

- Root access or a LuCI user with `luci-app-getmygeo-write` can define arbitrary `shell` hooks (which run as `root` via `/bin/sh -c`).
- Upstream trust: list contents depend on what the configured URL serves.
