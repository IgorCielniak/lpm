# Integration, security and output

## Machine-readable output (`--json`)

`lpm list`, `lpm info`, `lpm search` and `lpm outdated` take `--json`. Stdout then holds exactly one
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
lpm list --json | jq -r '.[] | select(.explicit) | "\(.source):\(.name)"'
```

## Software bill of materials

```sh
lpm sbom                                  # SPDX 2.3 JSON of every store (+ GitHub programs)
lpm sbom debian --format cyclonedx -o bom.json
```

Each package carries name, version, supplier (the distribution), license and a
[package URL](https://github.com/package-url/purl-spec): `pkg:deb/debian/jq@1.7.1-6?arch=amd64&distro=trixie`,
`pkg:apk/alpine/…`, `pkg:rpm/fedora/…` (epoch as a qualifier), `pkg:alpm/arch/…`; Void and Gentoo packages,
which have no purl type, use `pkg:generic/<name>@<version>?distro=void`. Licenses that are valid SPDX
expressions go into `licenseDeclared`; others (e.g. Debian's `GPL-2+`) are kept as free text.

## Vulnerability audit

```sh
lpm audit                 # every store
lpm audit debian --fixable
```

Installed packages are checked against [OSV.dev](https://osv.dev) (one batched query, then the
advisories in parallel; records are cached in `<cache>/osv`). Covered: Debian (`Debian:13`), Ubuntu,
Alpine (`Alpine:v3.22`) and openSUSE; the release comes from the store's `/etc/os-release`. Debian,
Ubuntu and Alpine advisories are looked up by source package. Arch, Fedora, Void and Gentoo stores are
reported as not covered. For each hit lpm shows the id, a summary, the fixed version and whether the
synced index already has it (`lpm upgrade` then fixes it). Exit status 1 means vulnerabilities were found.

## Licenses

`lpm licenses [source...] [--json]` lists each installed package's license and a count of packages per
license. Licenses come from the index; Debian/Ubuntu indexes have none, so lpm reads the package's
machine-readable `/usr/share/doc/<pkg>/copyright` inside the store.

## Transaction hooks

Executables in `<config>/hooks/pre-transaction.d/` and `<config>/hooks/post-transaction.d/`
(`~/.config/lpm/hooks/…`, or `$LPM_ROOT/etc/hooks/…`) run in name order around every store change
(install, upgrade, remove, rollback, repair, build). They get the transaction as JSON on stdin

```json
{"store":"alpine","op":"install","changes":[{"name":"jq","to":"1.8.1-r0"}],"generation":3,"start":"…","end":"…"}
```

and the environment `LPM_HOOK=pre|post`, `LPM_STORE`, `LPM_OP`, `LPM_STORE_ROOT`. A failing pre hook
aborts the transaction (its output is shown); a failing post hook only warns. Each hook may run for
`LPM_HOOK_TIMEOUT` seconds (default 120). Files starting with `.` and non-executables are ignored.

## Automatic index refresh

```sh
lpm autoupdate enable --interval daily    # hourly | daily | weekly
lpm autoupdate status
lpm autoupdate disable
```

Installs `lpm-update.service` and `lpm-update.timer` as systemd user units in
`$XDG_CONFIG_HOME/systemd/user`; the service runs `lpm update -q` with the absolute path of the lpm binary
(and `LPM_ROOT` when set). Without systemd (Termux, containers) lpm prints a crontab line instead. With
`LPM_ROOT` set the units go to `$LPM_ROOT/systemd-user/` and the `systemctl` calls are only printed.

## Shell completion

```sh
source <(lpm completion bash)     # zsh: source <(lpm completion zsh); fish: lpm completion fish | source
```

The scripts call `lpm __complete`, which completes commands, options, source names, package names from
the synced indexes (`lpm install jq<Tab>`, `lpm install alpine:jq<Tab>`), installed packages for
`remove`/`files`/`hold`/…, and exported commands for `run`. It answers in a few milliseconds and returns
at most 200 candidates.

## `lpm doctor --fix`

Besides the checks, `--fix` repairs what it can and prints each fix:

* shim directory not on `PATH`: adds a line to existing `~/.bashrc`, `~/.zshrc`, `~/.profile` and fish's
  `conf.d` (alias export mode: also sources the alias file). With `LPM_ROOT` set, `$LPM_ROOT/home` is
  used instead of your home directory.
* exported commands and desktop entries of packages that no longer exist are removed;
* leftover temporary files of interrupted writes are deleted (the lock is an `flock`, which the
  kernel releases when lpm exits, so it never goes stale);
* interrupted transactions are reported with the `lpm repair` command to run;
* enabled sources without an index are synced.

## Colours and unattended use

`--color=auto|always|never` overrides the `color` setting. `NO_COLOR` turns colours off unless
`--color=always` is given. `LPM_YES=1` answers yes to every prompt, like `-y`.

## Portable bundles

```sh
lpm bundle alpine:jq -o jq.tar.gz
tar xzf jq.tar.gz && ./jq-1.8.1-r0/run.sh --version
```

The tarball contains `root/` (the package and its dependencies, installed into a temporary store;
`--from-store` packs the existing store instead), a copy of lpm and `run.sh`, which runs the package's
main command (`--cmd` chooses another when bundling; `LPM_BUNDLE_CMD` at run time) through
`lpm __exec-root <root> <command>` with bubblewrap or proot, whichever the target machine has. The bundle
keeps lpm's state in `.lpm/` next to `run.sh` (or in `$TMPDIR` when that directory is read-only).
