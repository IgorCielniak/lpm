# Integration, security and output

## Machine-readable output (`--json`)

`getod list`, `getod info`, `getod search` and `getod outdated` take `--json`. Stdout then holds exactly one
JSON document (an array, `[]` when empty); progress and notes go to stderr.

| command    | fields |
|------------|--------|
| `list`     | `source`, `name`, `version`, `explicit` (source is a store, `native` or `program`) |
| `search`   | `source`, `name`, `version`, `description`, `installed` |
| `info`     | `source`, `flavor`, `backend`, `name`, `version`, `description`, `arch`, `repository`, `url`, `license`, `section`, `maintainer`, `source_package`, `download_size`, `installed_size`, `depends`, `provides`, `conflicts`, `installed`, `installed_version`, `explicit` |
| `outdated` | `source` (store or `program`), `name`, `installed`, `available`, `held` |
| `licenses` | `{"packages": [{source, name, version, license, from}], "summary": [{license, packages}]}` |
| `audit`    | per store: `source`, `ecosystem`, `covered`, `packages_checked`, `affected[]` (`name`, `version`, `source_package`, `available`, `vulns[]`: `id`, `aliases`, `summary`, `severity`, `fixed`, `fix_available`), `error` |

```sh
getod list --json | jq -r '.[] | select(.explicit) | "\(.source):\(.name)"'
```

## Software bill of materials

```sh
getod sbom                                  # SPDX 2.3 JSON of every store (+ GitHub programs)
getod sbom debian --format cyclonedx -o bom.json
```

Each package carries name, version, supplier (the distribution), license and a
[package URL](https://github.com/package-url/purl-spec): `pkg:deb/debian/jq@1.7.1-6?arch=amd64&distro=trixie`,
`pkg:apk/alpine/…`, `pkg:rpm/fedora/…` (epoch as a qualifier), `pkg:alpm/arch/…`; Void and Gentoo packages,
which have no purl type, use `pkg:generic/<name>@<version>?distro=void`. Licenses that are valid SPDX
expressions go into `licenseDeclared`; others (e.g. Debian's `GPL-2+`) are kept as free text.

## Vulnerability audit

```sh
getod audit                 # every store
getod audit debian --fixable
```

Installed packages are checked against [OSV.dev](https://osv.dev) (one batched query, then the
advisories in parallel; records are cached in `<cache>/osv`). Covered: Debian (`Debian:13`), Ubuntu,
Alpine (`Alpine:v3.22`) and openSUSE; the release comes from the store's `/etc/os-release`. Debian,
Ubuntu and Alpine advisories are looked up by source package. Arch, Fedora, Void and Gentoo stores are
reported as not covered. For each hit getod shows the id, a summary, the fixed version and whether the
synced index already has it (`getod upgrade` then fixes it). Exit status 1 means vulnerabilities were found.

## Licenses

`getod licenses [source...] [--json]` lists each installed package's license and a count of packages per
license. Licenses come from the index; Debian/Ubuntu indexes have none, so getod reads the package's
machine-readable `/usr/share/doc/<pkg>/copyright` inside the store.

## Transaction hooks

Executables in `<config>/hooks/pre-transaction.d/` and `<config>/hooks/post-transaction.d/`
(`~/.config/getod/hooks/…`, or `$GETOD_ROOT/etc/hooks/…`) run in name order around every store change
(install, upgrade, remove, rollback, repair, build). They get the transaction as JSON on stdin

```json
{"store":"alpine","op":"install","changes":[{"name":"jq","to":"1.8.1-r0"}],"generation":3,"start":"…","end":"…"}
```

and the environment `GETOD_HOOK=pre|post`, `GETOD_STORE`, `GETOD_OP`, `GETOD_STORE_ROOT`. A failing pre hook
aborts the transaction (its output is shown); a failing post hook only warns. Each hook may run for
`GETOD_HOOK_TIMEOUT` seconds (default 120). Files starting with `.` and non-executables are ignored.

## Automatic index refresh

```sh
getod autoupdate enable --interval daily    # hourly | daily | weekly
getod autoupdate status
getod autoupdate disable
```

Installs `getod-update.service` and `getod-update.timer` as systemd user units in
`$XDG_CONFIG_HOME/systemd/user`; the service runs `getod update -q` with the absolute path of the getod binary
(and `GETOD_ROOT` when set). Without systemd (Termux, containers) getod prints a crontab line instead. With
`GETOD_ROOT` set the units go to `$GETOD_ROOT/systemd-user/` and the `systemctl` calls are only printed.

## Shell completion

```sh
source <(getod completion bash)     # zsh: source <(getod completion zsh); fish: getod completion fish | source
```

The scripts call `getod __complete`, which completes commands, options, source names, package names from
the synced indexes (`getod install jq<Tab>`, `getod install alpine:jq<Tab>`), installed packages for
`remove`/`files`/`hold`/…, and exported commands for `run`. It answers in a few milliseconds and returns
at most 200 candidates.

## `getod doctor --fix`

Besides the checks, `--fix` repairs what it can and prints each fix:

* shim directory not on `PATH`: adds a line to existing `~/.bashrc`, `~/.zshrc`, `~/.profile` and fish's
  `conf.d` (alias export mode: also sources the alias file). With `GETOD_ROOT` set, `$GETOD_ROOT/home` is
  used instead of your home directory.
* exported commands and desktop entries of packages that no longer exist are removed;
* leftover temporary files of interrupted writes are deleted (the lock is an `flock`, which the
  kernel releases when getod exits, so it never goes stale);
* interrupted transactions are reported with the `getod repair` command to run;
* enabled sources without an index are synced.

## Colours and unattended use

`--color=auto|always|never` overrides the `color` setting. `NO_COLOR` turns colours off unless
`--color=always` is given. `GETOD_YES=1` answers yes to every prompt, like `-y`.

## Portable bundles

```sh
getod bundle alpine:jq -o jq.tar.gz
tar xzf jq.tar.gz && ./jq-1.8.1-r0/run.sh --version
```

The tarball contains `root/` (the package and its dependencies, installed into a temporary store;
`--from-store` packs the existing store instead), a copy of getod and `run.sh`, which runs the package's
main command (`--cmd` chooses another when bundling; `GETOD_BUNDLE_CMD` at run time) through
`getod __exec-root <root> <command>` with bubblewrap or proot, whichever the target machine has. The bundle
keeps getod's state in `.getod/` next to `run.sh` (or in `$TMPDIR` when that directory is read-only).
