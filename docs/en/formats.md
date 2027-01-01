# Formats and List Processing

[← Back to README](../../README.md)

`getmygeo` normalizes input lists into an internal plain-text representation (`plain`), applies filters, local overrides, merging, and aggregation, and then encodes the result into the chosen output format.

## Output path resolution

- If a list `name` in UCI has **no dot**, the extension from the table below is appended automatically (for example, `discord` + `dat` → `discord.dat`). If it already contains a dot (for example, `my.rules`), the name is kept as is.
- If `path` is empty: `srs` defaults to the first directory in `path_configs_dir`; all other formats use the first directory in `path_output_dir`.
- Two lists cannot resolve to the same output file path — conflicting edits are rejected.

## Output formats (`output_type`)

| `output_type` | Extension | Default version | Supported versions (`format_version`) | Notes and limits |
| --- | --- | --- | --- | --- |
| `dat` | `.dat` | — | — | V2Ray GeoIP / Geosite (protobuf); section name set via `tag` |
| `plain` | `.txt` | — | — | Internal plain-text format (one rule per line) |
| `srs` | `.srs` | `2` | `1`–`3` | Binary rule-set for sing-box |
| `mrs` | `.mrs` | `1` | — | Binary rule-set for Mihomo (`domain` or `ipcidr`) |
| `json` | `.json` | `3` | `1`–`3` | JSON rule-set for sing-box (`{ "version": N, "rules": [...] }`) |
| `dnsmasq` | `.conf` | — | — | Domain rules only (`domain`, `full`); CIDR, keyword, and regexp are skipped |
| `nftables` | `.nft` | — | — | `nftables` set definition |
| `adblock` | `.txt` | — | — | Domain rules only as <code>&#124;&#124;domain^</code>; CIDR, keyword, and regexp are skipped |
| `mihomo` | `.yaml` | — | — | Mihomo YAML `payload:` rule list (written with stdlib, no external YAML library) |

Input format is detected automatically from HTTP headers, file contents (magic bytes / structure), or URL extension.

## Internal plain-text format (`plain`)

Supported rule lines:

- `domain:example.com` — domain and all subdomains (default for bare domains).
- `full:example.com` — exact domain match.
- `keyword:tracker` — substring match.
- `regexp:^ad\..*\.com$` — regular expression (Go syntax).
- `cidr:1.2.3.0/24` — IPv4/IPv6 address or subnet (default for bare IPs and CIDRs).

Optional trailing v2fly-style attributes (`@cn`, `@ads`, etc.) are preserved sorted and deduplicated.

## `format_target` options

- **`dnsmasq`:** `<directive>:<target>`, where directive is `server`, `address`, `nftset`, or `ipset` (for example, `nftset:4#inet#fw#vpn`). Without a recognized directive prefix, the whole string is treated as the target for `server`. When empty: `server` with `127.0.0.1` (`0.0.0.0` for `address`).
- **`nftables`:** set name. Defaults to `getmygeo`.
- **`mihomo`:** behavior:
  - `domain` — `+.example.com` (suffix) and `api.example.com` (exact match).
  - `ipcidr` — `10.0.0.0/24`.
  - `classical` (default) — `DOMAIN-SUFFIX,...`, `DOMAIN,...`, `DOMAIN-KEYWORD,...`, `IP-CIDR,...`, `IP-CIDR6,...`.

## Filtering, merging, and aggregation

- **`source` / `--source`:** additional sources (HTTP(S) or `file://`) merged with the primary `url`.
- **`select_tag` / `--select-tag`:** extract a single tag from a multi-tag `.dat` file (for example, `category-ru` from `dlc.dat`).
- **`attr_filter` / `--attr`:** filter by v2fly attributes (`@cn` to include, `@-ads` to exclude).
- **`include` / `exclude`:** add or remove specific rules in `plain` format (validated when saved).
- **`split_mode`:** `domain` or `ip` — filter a mixed list down to one record type.
- **`aggregate`:** merge overlapping/adjacent CIDRs and deduplicate domains.
