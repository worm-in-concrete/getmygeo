# `getmygeo-cli` Reference

[← Back to README](../../README.md)

`getmygeo-cli` is a standalone binary with no daemon, sockets, UCI, scheduler, hooks, or `state.json`. Global flag before the subcommand: `-debug` (debug logs on `stderr`).

Exit codes:
- `0` — success.
- `1` — runtime failure (network, file, invalid format, unreachable proxy).
- `2` — invalid arguments, flags, or validation error.

## `convert`

Fetches or reads local sources, merges, filters, and writes any of the 9 output formats. When `--out` has no dot, output is staged under a hidden dotted temp filename in the same directory and atomically renamed to the exact `--out` path.

| Flag | Default | Description |
| --- | --- | --- |
| `--in <path\|URL>` | — | Primary source (also accepted positionally; local paths become `file://`) |
| `--source <path\|URL>` | — | Additional source for merging (repeatable) |
| `--out <path>` | required | Output file path |
| `--to <format>` | required | `plain`, `dat`, `srs`, `mrs`, `json`, `dnsmasq`, `nftables`, `adblock`, `mihomo` |
| `--type <domain\|ip>` | `domain` | List type |
| `--tag <name>` | output basename (if no dot) | Section tag for `.dat` output |
| `--select-tag <tag>` | — | Extract one tag from a multi-tag `.dat` source |
| `--attr <predicate>` | — | v2fly attribute filter (`@cn`, `@-ads`; repeatable) |
| `--include <rule>` / `--exclude <rule>` | — | Local `plain` rules (repeatable) |
| `--aggregate` | `false` | Merge CIDRs and deduplicate domains |
| `--split-mode <domain\|ip>` | — | Filter mixed lists |
| `--format-version <1..3>` | `0` (format default) | Version for `srs` (`2`) / `json` (`3`) |
| `--format-target <value>` | — | Format target (see [formats.md](formats.md)) |
| `--proxy <URL>` | — | `http://`, `https://`, `socks5://`, `socks5h://` |
| `--user-agent <string>` | — | Custom `User-Agent` |
| `--header 'Name: Value'` | — | Custom HTTP header (repeatable) |
| `--timeout <sec>` | `300` | HTTP request timeout |
| `--retries <N>` | `2` | Retries on transient failures |
| `--max-download-mb <MiB>` | `256` | Max download size |
| `--chunk-mem-mb <MiB>` | `4` | RAM budget for external sorting |
| `--max-tmp-mb <MiB>` | `0` | Temp workspace cap (`0` = unlimited) |
| `--tmp-dir <dir>` | OS temp dir | Scratch directory (auto-created and cleaned if omitted) |
| `--json` | `false` | Output result metadata (`target_path`, `source_format`, `out_type`, `size`, `record_count`, `duration_ms`) as JSON |

Examples:

```sh
getmygeo-cli convert --in ./domains.txt --to srs --format-version 2 --out ./ru.srs
getmygeo-cli convert \
  --in https://github.com/v2fly/domain-list-community/releases/latest/download/dlc.dat \
  --select-tag category-ru --attr @-ads --to mrs --out ./ru.mrs
```

## `inspect`

Three modes: list tags in a `.dat` file, extract rules for tags (`--tag`), or search rules across one or more files of any supported format (`--find`). `--tag` and `--find` cannot be combined.

- `--in <path>` — input file (positional args also accepted; multiple files allowed with `--find`).
- `--format` — `auto` (default), `geosite`, `geoip`, `dat`, `srs`, `mrs`, `json`, `dnsmasq`, `nftables`, `adblock`, `mihomo`, `plain`.
- `--tag <t1,t2>` — extract rules for the given comma-separated `.dat` tags.
- `--canonical` — emit `plain` prefixes and `@attr` (`geosite` only).
- `--search <substr>` — case-insensitive substring filter for tag names.
- `--sort <tag|count|size>` — tag sort order (default `tag`).
- `--find <query>` — search for a domain, IP, CIDR, substring, or regex.
- `--mode <auto|substring|exact|regex>` — match mode for `--find` (default `auto`).
- `--limit <N>` — output cap: `0` means unlimited for `--tag`; for `--find`, `0` selects `100` and max is `500`.
- `--json` — output JSON.

Examples:

```sh
getmygeo-cli inspect ./geosite.dat --sort count
getmygeo-cli inspect --tag youtube,openai ./geosite.dat
getmygeo-cli inspect --find music.youtube.com ./geosite.dat ./ru.srs ./rules.txt
```

## `fetch`

Downloads an HTTP(S) URL to `stdout` (`-`) or to a file (atomically via a temp file in the same directory and `rename`) with a hard size limit.

Flags: `--url` (or positional), `--out` (default `-`), `--proxy`, `--user-agent`, `--header`, `--timeout` (`300`), `--max-mb` (`256`).

```sh
getmygeo-cli fetch --max-mb 64 --out ./list.txt https://example.com/list.txt
```

## `ping-proxy`

Checks TCP reachability to the proxy (default ports `80`/`443`/`1080` by scheme) and then performs an outbound HTTPS probe (HTTP `200..399` counts as OK).

Flags: `--proxy` (or positional), `--probe-url` (default `https://cp.cloudflare.com/generate_204`), `--tcp-timeout` (`5s`), `--exit-timeout` (`8s`), `--json`.

```sh
getmygeo-cli ping-proxy socks5h://127.0.0.1:1080
```

## `check-update` and `version`

- `getmygeo-cli check-update [--proxy <URL>] [--json]` — checks GitHub Releases for a newer version.
- `getmygeo-cli version` — prints version, commit, build date, and repo URLs.
