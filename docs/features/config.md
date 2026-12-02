# Configuration and sources

Everything below edits `lpm.toml` (`lpm config path` shows where it is) **in place**: the
line that changes is rewritten with its trailing comment kept, new keys go to the end
of their table, and your other content and comments stay as they are. Every edit is checked
by loading the result before the file is replaced, so a bad value never reaches the file.

## Settings: `lpm config`

```sh
lpm config                      # every setting, its effective value, and which are defaults
lpm config get parallel
lpm config set parallel 8
lpm config set auto_update_age 7d
lpm config unset proxy          # back to the default
```

Values are type-checked (booleans accept `true/false/yes/no/on/off`, durations accept
`30s`, `10m`, `24h`, `7d`, `2w`). `home`, `bin_dir` and `export_mode` are better changed with
`lpm setup`, which also moves existing data; `lpm config set` refuses them without `--force`.

| key | default | meaning |
|---|---|---|
| `offline` | `false` | never touch the network (also `--offline`, `LPM_OFFLINE=1`) |
| `proxy` | `""` | `http://`, `https://` or `socks5://` proxy for every download; empty = `https_proxy`/`http_proxy`/`no_proxy` from the environment |
| `timeout` | `""` | connect, TLS handshake, response-header and stall timeout; large downloads that keep receiving data are never cut off |
| `retries` | `3` | retries per URL before falling over to the next mirror |
| `auto_update_age` | `""` (off) | before `install`/`upgrade`, refresh the involved sources' indexes when they are older than this |

## Sources: `lpm source`

```sh
# Debian bookworm next to the default (stable) debian source
lpm source add bookworm --from debian --suite bookworm --priority 55
lpm update bookworm
lpm install bookworm:python3

# a custom repository
lpm source add myrepo --backend deb --url https://example.org/debian --suite stable \
    --components main,contrib [--flavor debian] [--arch amd64] [--verify strict|hash|none] [--keys key.asc]

lpm source disable bookworm      # enable / disable
lpm source priority bookworm 65  # show (no number) or set; higher wins for bare names
lpm source set myrepo suite=testing mirrors=https://a/debian,https://b/debian
lpm source remove myrepo         # refuses while the source has a store
lpm source remove myrepo --force # removes only the configuration (and its exports);
                                 # the store directory is kept
lpm source list                  # same as lpm sources
```

`--from` copies a configured source, or a built-in one you removed, and applies the options
given. Names must be unique and cannot be `native`, `program`, `github`, … (spec prefixes).
The older `lpm sources add/rm/set` still work but rewrite the whole file.

## Mirrors: `lpm mirrors`

```sh
lpm mirrors arch           # latency of the URL and each mirror (a HEAD of a metadata file)
lpm mirrors arch --rank    # also reorder: fastest becomes url, the rest mirrors
```

Unreachable URLs are listed with the reason and ranked last. Fedora-style sources also pick
mirrors from their metalink at sync time.

## Per-package source: `lpm prefer`

```sh
lpm prefer python3 debian   # `lpm install python3` now means debian:python3
lpm prefer htop native      # always the host package manager
lpm prefer                  # list
lpm prefer --clear python3
```

Stored in a `[prefer]` table. `source:name`, `-s`, `--native` and `--foreign` on the command
line still win.

## Offline mode

`lpm --offline <command>` (or `lpm <command> --offline`, `offline = true`, `LPM_OFFLINE=1`)
never opens a network connection: `lpm update` and `lpm mirrors` refuse, installs use cached
indexes and package files, and a download that is not cached fails immediately with
`not in the cache: offline mode`. Calls to the host package manager (`native:`) are not
covered.

## Aliases: `lpm alias`

```sh
lpm alias python3.12 alpine:python3   # export a store command under another name
lpm alias py2 debian:python2.7
lpm alias rgrep rg                    # another name for something lpm already exports
lpm alias                             # list
lpm unalias python3.12
```

Aliases work in every export mode (shim script, symlink to lpm, shell alias) and survive
`lpm setup --export`. They belong to the target's package: removing or unexporting the
package removes them. An existing export, a file lpm did not create, or (without `--force`)
a host command of the same name is never replaced.

## Plugins

An unknown command `lpm foo args…` runs `lpm-foo args…` from `PATH`, like git. The plugin
gets `LPM_BIN` (the lpm binary, to call back into lpm), `LPM_VERSION`, `LPM_CONFIG`,
`LPM_DATA`, `LPM_CACHE` and `LPM_BIN_DIR`; `LPM_ROOT` and `LPM_OFFLINE` pass through.
`lpm help` lists the plugins it finds. Built-in commands always take precedence.
