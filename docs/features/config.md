# Configuration and sources

Everything below edits `getod.toml` (`getod config path` shows where it is) **in place**: the
line that changes is rewritten with its trailing comment kept, new keys go to the end
of their table, and your other content and comments stay as they are. Every edit is checked
by loading the result before the file is replaced, so a bad value never reaches the file.

## Settings: `getod config`

```sh
getod config                      # every setting, its effective value, and which are defaults
getod config get parallel
getod config set parallel 8
getod config set auto_update_age 7d
getod config unset proxy          # back to the default
```

Values are type-checked (booleans accept `true/false/yes/no/on/off`, durations accept
`30s`, `10m`, `24h`, `7d`, `2w`). `home`, `bin_dir` and `export_mode` are better changed with
`getod setup`, which also moves existing data; `getod config set` refuses them without `--force`.

| key | default | meaning |
|---|---|---|
| `offline` | `false` | never touch the network (also `--offline`, `GETOD_OFFLINE=1`) |
| `proxy` | `""` | `http://`, `https://` or `socks5://` proxy for every download; empty = `https_proxy`/`http_proxy`/`no_proxy` from the environment |
| `timeout` | `""` | connect, TLS handshake, response-header and stall timeout; large downloads that keep receiving data are never cut off |
| `retries` | `3` | retries per URL before falling over to the next mirror |
| `auto_update_age` | `""` (off) | before `install`/`upgrade`, refresh the involved sources' indexes when they are older than this |

## Sources: `getod source`

```sh
# Debian bookworm next to the default (stable) debian source
getod source add bookworm --from debian --suite bookworm --priority 55
getod update bookworm
getod install bookworm:python3

# a custom repository
getod source add myrepo --backend deb --url https://example.org/debian --suite stable \
    --components main,contrib [--flavor debian] [--arch amd64] [--verify strict|hash|none] [--keys key.asc]

getod source disable bookworm      # enable / disable
getod source priority bookworm 65  # show (no number) or set; higher wins for bare names
getod source set myrepo suite=testing mirrors=https://a/debian,https://b/debian
getod source remove myrepo         # refuses while the source has a store
getod source remove myrepo --force # removes only the configuration (and its exports);
                                 # the store directory is kept
getod source list                  # same as getod sources
```

`--from` copies a configured source, or a built-in one you removed, and applies the options
given. Names must be unique and cannot be `native`, `program`, `github`, … (spec prefixes).
The older `getod sources add/rm/set` still work but rewrite the whole file.

## Mirrors: `getod mirrors`

```sh
getod mirrors arch           # latency of the URL and each mirror (a HEAD of a metadata file)
getod mirrors arch --rank    # also reorder: fastest becomes url, the rest mirrors
```

Unreachable URLs are listed with the reason and ranked last. Fedora-style sources also pick
mirrors from their metalink at sync time.

## Per-package source: `getod prefer`

```sh
getod prefer python3 debian   # `getod install python3` now means debian:python3
getod prefer htop native      # always the host package manager
getod prefer                  # list
getod prefer --clear python3
```

Stored in a `[prefer]` table. `source:name`, `-s`, `--native` and `--foreign` on the command
line still win.

## Offline mode

`getod --offline <command>` (or `getod <command> --offline`, `offline = true`, `GETOD_OFFLINE=1`)
never opens a network connection: `getod update` and `getod mirrors` refuse, installs use cached
indexes and package files, and a download that is not cached fails immediately with
`not in the cache: offline mode`. Calls to the host package manager (`native:`) are not
covered.

## Aliases: `getod alias`

```sh
getod alias python3.12 alpine:python3   # export a store command under another name
getod alias py2 debian:python2.7
getod alias rgrep rg                    # another name for something getod already exports
getod alias                             # list
getod unalias python3.12
```

Aliases work in every export mode (shim script, symlink to getod, shell alias) and survive
`getod setup --export`. They belong to the target's package: removing or unexporting the
package removes them. An existing export, a file getod did not create, or (without `--force`)
a host command of the same name is never replaced.

## Plugins

An unknown command `getod foo args…` runs `getod-foo args…` from `PATH`, like git. The plugin
gets `GETOD_BIN` (the getod binary, to call back into getod), `GETOD_VERSION`, `GETOD_CONFIG`,
`GETOD_DATA`, `GETOD_CACHE` and `GETOD_BIN_DIR`; `GETOD_ROOT` and `GETOD_OFFLINE` pass through.
`getod help` lists the plugins it finds. Built-in commands always take precedence.
