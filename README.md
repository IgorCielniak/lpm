# getod — a universal Linux package manager

*getod: Garbage Estimated Time Of Download.* (Formerly **lpm**: an existing lpm install moves its
configuration and stores over on the first `getod` run, and `LPM_*` variables keep working.)

getod installs software from the repositories of **Alpine, Debian, Ubuntu, Arch Linux,
Arch Linux ARM, Fedora, openSUSE, Gentoo, Void and Termux**, straight from GitHub/GitLab/Codeberg
releases, or by building projects from source, on any Linux machine — x86_64, aarch64, armv7,
i686, riscv64 — and on Android inside Termux.

```console
$ getod search ripgrep
arch/ripgrep 16.0.0-1
    A search tool that combines the usability of ag with the raw speed of grep
debian/ripgrep 14.1.1-1+b4
    Recursively searches directories for a regex pattern
fedora/ripgrep 15.2.0-1.fc45
…
$ getod install arch:ripgrep          # newest build, from Arch, on any distro
$ rg --version                       # exported to ~/.local/bin
$ getod install nvidia-dkms            # drivers go to your own package manager
:: nvidia-dkms → apt (system package (*-dkms))
```

## How it works

Packages from different distributions are not binary compatible (different glibc
versions, musl, Android's bionic, different library names). getod therefore never mixes
them into `/usr`. Each source gets its own **store**: a small root filesystem that holds
the requested packages *and their full dependency closure from the same repository*,
including the C library. Programs run inside their store:

| runtime  | how                                                                 | used when |
|----------|---------------------------------------------------------------------|-----------|
| `bwrap`  | bubblewrap namespace: store as `/`, your `$HOME`, `/tmp`, Wayland/X11, audio, D-Bus, GPU bound in | default when user namespaces work |
| `proot`  | ptrace-based, same binds; no root, no namespaces                    | Android, locked-down hosts |
| `direct` | the store's own dynamic loader with an explicit library path; no isolation | fallback; fine for most CLI tools |

No bwrap and no proot? `getod doctor --fix` fetches proot from Alpine and runs it through
musl's loader — getod bootstraps its own sandbox.

Commands are exported as small shims in `~/.local/bin` and `.desktop` entries in
`~/.local/share/applications`, so installed programs behave like native ones.

**System packages go native.** Kernels, drivers, firmware, microcode, init systems,
bootloaders, PAM, display managers, audio/network daemons and anything installing kernel
modules, udev rules, systemd units or similar cannot work from a store. getod detects them
(by name, section and file list) and hands them to the host's package manager, translating
names across distributions (`nvidia-dkms` → `nvidia-kernel-dkms` on Debian,
`build-essential` → `base-devel` on Arch, `libssl-dev` → `openssl-devel` on Fedora, …).

`getod search` merges the host's packages into the results (labelled `apt/`, `pacman/`, … with
`[installed]` markers). getod reads the host's own repository metadata — apt lists, pacman sync
databases, apk/dnf/zypper/xbps caches — so this costs no network and no root; for managers
without readable metadata (emerge, nix, …) their own search command runs instead.
`--no-native` or `search_native = false` turns it off.

The native package manager is detected automatically: Termux `pkg`, apt, dnf, yum,
zypper, pacman, apk, xbps, emerge, eopkg, nix, rpm-ostree (image-based Fedora), swupd.
Privilege escalation uses sudo, doas, run0 or pkexec.

## Install

Requires Go ≥ 1.25 to build; the result is one static binary with no runtime dependencies.

```sh
make            # bin/getod
make install    # ~/.local/bin/getod   (PREFIX=/usr/local make install for system-wide)
make cross      # dist/getod-{linux-amd64,linux-arm64,linux-armv7,linux-386,linux-riscv64,android-arm64}
```

On Android: install Termux, copy `getod-linux-arm64` (or `getod-android-arm64`) into
`$PREFIX/bin/getod`, `pkg install proot` for glibc distributions, then use it as usual.

Make sure `~/.local/bin` is in `PATH`, then:

```sh
getod doctor      # what getod detected: OS, native package manager, runtimes, paths
getod update      # download package indexes (takes ~15 s the first time)
```

### Updating getod itself

```sh
getod self-update            # newest release from github.com/IgorCielniak/getod (SHA256SUMS-verified)
getod self-update --check    # only report whether a newer version exists
getod self-update --source   # build the newest commit (host Go, or Go installed in a store)
getod self-update --rollback # go back to the previous binary
```

The new binary is test-run before it atomically replaces the old one, which is kept as
`getod.old`. Releases are built by `.github/workflows/release.yml` when a `v*` tag is pushed.

## Usage

```
getod update [source...]              refresh indexes (--files: also file lists; --native: also the host)
getod search <query> [--exact]        search every enabled source and the host package manager
getod search --github <query>         search GitHub repositories
getod info <pkg>                      details from every source that has it
getod install <pkg...>                install (routing explained below)
getod install github:owner/repo       prebuilt release binary (or AppImage), else a source build
getod install aur:<pkg> [--review]    build from the AUR inside an Arch store
getod install flatpak:<app>           Flatpak app (host flatpak, or one getod keeps in a store)
getod install appimage:<app>|./x.AppImage   AppImage from AppImageHub or a local file
getod build <github:…|./dir>          build from source in a store (language + build system detected)
getod remove <pkg...> [--cascade]     remove, together with dependencies nobody needs
getod upgrade [--refresh] [--builds]  upgrade stores, programs, (source builds), then the host
getod outdated                        what upgrade would change
getod hold / unhold <pkg>             keep a package at its version
getod list [--explicit] [--native]    installed packages
getod run <source:cmd> [args]         run a command from a store
getod shell <source> [--root]         interactive shell inside a store
getod provides <cmd|/path|glob>       which packages ship a command or file (installed or not)
getod files <pkg> | getod owns <path>   file ownership
getod export / unexport <pkg>         manage shims and desktop entries
getod generations (gens) <source>     snapshots of a store
getod rollback <source> [--to N]      return to an earlier generation
getod source add|remove|enable|disable|priority|set|list
getod setup [--home DIR] [--export shim|symlink|alias] [--command-not-found]
getod autoremove | clean [--all] | destroy <source> | doctor [--fix] | completion <shell> | hook <shell>
getod self-update [--check] [--source] [--rollback]
```

More commands, each documented in `docs/features/`:

```
insight     why  deps [--tree]  rdeps [--index]  graph  compare  leaves  orphans  du  stats  diff  man
history     history  undo  verify  check  freeze  restore  gc  mark  reinstall
config      config list|get|set|unset  source …  mirrors [--rank]  prefer  alias / unalias  plugins (getod-<name>)
workflows   download  install ./file.{deb,rpm,apk,…}  extract  try  x <cmd>  image  downgrade  upgrade --download-only
integration --json  sbom  audit  licenses  hooks  autoupdate  __complete  doctor --fix  bundle
```

| Area | Doc |
|---|---|
| What is installed and why | [docs/features/insight.md](docs/features/insight.md) |
| History, undo, lockfiles, maintenance | [docs/features/history.md](docs/features/history.md) |
| Settings, sources, mirrors, aliases, plugins | [docs/features/config.md](docs/features/config.md) |
| Local files, try, x, images, downgrades | [docs/features/workflows.md](docs/features/workflows.md) |
| JSON output, SBOM, audit, hooks, completion, bundles | [docs/features/integration.md](docs/features/integration.md) |
| AUR, Flatpak, AppImage | [docs/features/aur-flatpak-appimage.md](docs/features/aur-flatpak-appimage.md) |

Global options (before or after the command): `-y` (yes, or `GETOD_YES=1`), `-n` (dry run),
`-q`, `-v`, `-s source[,source]`, `--json`, `--color=auto|always|never` (`--no-color`,
`NO_COLOR`), `--offline` (or `GETOD_OFFLINE=1`).

### Package specs and routing

| spec              | meaning |
|-------------------|---------|
| `htop`            | automatic: system packages → native; with `prefer_native` names the native manager knows → native; otherwise the highest-priority source that has it |
| `arch:htop`       | from the `arch` source |
| `htop>=3.3`       | version constraint (any ecosystem's syntax works: `=`, `<`, `<=`, `>`, `>=`, `<<`, `>>`) |
| `native:htop`     | always the host package manager |
| `--foreign`       | never route to the native manager |

Default priorities: arch 70, archarm 70, termux 80 (Android), debian 60, fedora 50,
ubuntu 45 and opensuse 45 (both opt-in), alpine 40, void 35. Change them with
`getod sources set debian priority=90`, or turn off native preference with
`prefer_native = false` in the config.

## Sources

| source  | distribution | backend | architectures | verification |
|---------|--------------|---------|---------------|--------------|
| alpine  | Alpine (latest-stable) | apk | x86_64 aarch64 armv7 armhf x86 riscv64 | RSA-signed index; per-package control + data hashes |
| debian  | Debian stable | deb | amd64 arm64 armhf i386 riscv64 | OpenPGP `InRelease` → SHA256 of indexes → SHA256 of packages |
| ubuntu  | Ubuntu 26.04 (opt-in) | deb | amd64 i386 / arm64 armhf riscv64 (ports) | OpenPGP, as Debian |
| arch    | Arch Linux | pacman | x86_64 | per-package OpenPGP signature (archlinux-keyring, revoked keys removed) + SHA256 |
| archarm | Arch Linux ARM | pacman | aarch64 armv7h | per-package OpenPGP signature (Arch Linux ARM build key) + SHA256 |
| fedora  | Fedora 45 + updates | rpm | x86_64 aarch64 | metalink (HTTPS) → repomd → primary → package SHA256; rpm header signature → payload digest |
| opensuse | openSUSE Tumbleweed (opt-in) | rpm | x86_64 aarch64 | SHA256 from repomd/primary; rpm header signature (v3) → payload digest |
| void    | Void Linux (glibc) | xbps | x86_64 aarch64 armv7l i686 | per-package `.sig2` (RSA-4096, fingerprint 60:ae:0c:d6:…) + SHA256 |
| termux  | Termux (Android only) | deb | aarch64 arm x86_64 i686 | OpenPGP `InRelease` |
| gentoo  | Gentoo binhost (opt-in) | gentoo (GPKG) | amd64 arm64 | per-package OpenPGP-signed Manifest (releng key) → SHA-512 of every part |

Signing keys are embedded in the binary (`internal/verify/keys`); `verify = "strict"` (the
default) requires valid signatures, `"hash"` checks only repository checksums. Extra keys for a
source: `keys = ["/path/key.asc"]` or `getod sources add … --keys key.asc`. Add your own sources,
e.g. Debian unstable or openSUSE Leap:

```sh
getod sources add sid --backend deb --flavor debian --url https://deb.debian.org/debian --suite sid --components main
getod sources add leap --backend rpm --url https://download.opensuse.org/distribution/leap/16.0/repo/oss --insecure
getod sources enable opensuse   # built in, opt-in
```

## GitHub, GitLab, Codeberg and source builds

```sh
getod install github:BurntSushi/ripgrep      # prebuilt release binary for this machine
getod install github:junegunn/fzf@v0.56.0    # a specific release
getod build github:jarun/nnn                 # always build from source
getod build ./my-project --in arch           # a local directory, built in the arch store
getod info github:sharkdp/hexyl              # language, latest release, which asset would be used
getod search --github "terminal file manager"
```

**Prebuilt binaries.** getod picks the release asset matching your OS, CPU and libc
(static musl builds preferred), verifies the checksum GitHub publishes, unpacks it into
`<home>/programs/<host>/<owner>/<repo>/<tag>`, checks that each ELF binary can run on this
machine, and exports its commands. `getod upgrade` follows new releases; `getod hold` pins one.

**Source builds.** Without a usable asset (or with `getod build`), getod downloads the source,
detects the build system — Cargo, Go, Meson, CMake, Autotools, Make, Python, Node, Zig — and
the language, and builds inside a store (`build_source`, default Fedora) so nothing touches
your system. The toolchain is installed into that store, and library dependencies are found
from the build files: pkg-config modules (Meson, CMake, configure.ac, Makefiles), CMake
`find_package` names and Rust `-sys` crates, mapped to packages through Fedora's
`pkgconfig()` / Alpine's `pc:` metadata, file lists, or name heuristics. `--with pkg,…` adds
anything the detection missed. Projects with git submodules are cloned with git. The result
is installed under `/usr/local` in the store, tracked like a package (remove, rollback,
`getod files`), and its commands are exported. Tested with CMake (md4c), Make + ncurses (nnn),
Go (fzf) and Rust (hexyl).

## Install location and how commands appear

```sh
getod setup --home /opt/getod          # stores, cache and programs under /opt/getod (created with sudo,
                                   # owned by you); existing data is moved there
getod setup --export symlink         # or: shim (default) | alias
getod setup --command-not-found      # suggest `getod install …` for unknown commands
```

| export mode | what getod creates | notes |
|-------------|------------------|-------|
| `shim`    | a small script per command in `~/.local/bin` | works everywhere, including scripts and cron |
| `symlink` | `~/.local/bin/<cmd>` → the getod binary (getod dispatches on the name it was run as); programs link straight to their binary | no per-command scripts |
| `alias`   | `alias cmd='getod __exec …'` lines in `~/.config/getod/aliases.sh` (+ fish), sourced from `.bashrc`/`.zshrc` | interactive shells only; nothing added to PATH |

getod never shadows a command your system already has unless you pass `--force-export`
(`getod run arch:cmd` always works).

## Finding packages by file

`getod provides rg` answers instantly from a command index built during `update` (from file
lists where downloaded, rpm metadata, and the `cmd:` provides of Alpine and Void). Searching
paths (`getod provides /usr/bin/rg`, `bin/rg`, `'*/libssl.so*'`) needs the repositories' file
lists: `getod update --files` downloads them once (~150 MB for Arch + Debian + Fedora) and they
are refreshed on later updates. Debian, Ubuntu, Termux, Arch, Arch Linux ARM, Fedora and
openSUSE publish file lists; Alpine and Void do not. When a package name is not found,
`getod install` suggests packages that ship a command of that name.

## Files

| what    | user mode | root mode | Termux |
|---------|-----------|-----------|--------|
| config  | `~/.config/getod/getod.toml` | `/etc/getod/getod.toml` | `$PREFIX/etc/getod/getod.toml` |
| stores  | `~/.local/share/getod/stores/<source>/root` | `/var/lib/getod/stores` | `$PREFIX/var/lib/getod/stores` |
| cache   | `~/.cache/getod` | `/var/cache/getod` | `$PREFIX/var/cache/getod` |
| shims   | `~/.local/bin` | `/usr/local/bin` | `$PREFIX/bin` |

`GETOD_ROOT=/some/dir` puts everything under one directory (portable installs, tests).
`GETOD_TRACE=1` prints phase timings; `GETOD_CPUPROFILE=file` writes a pprof CPU profile;
`GETOD_PURE_GO=1` avoids the system `xz`.

## Inside a store

Each store keeps the distribution's own package database up to date (dpkg status and file
lists, apk `installed`/`world`, pacman local db + sync dbs, xbps pkgdb), so the
distribution's tools work inside it and maintainer scripts find what they expect:

```sh
getod run debian:dpkg -l
getod run arch:pacman -Qo /usr/bin/jq
getod shell debian --root     # then: apt-get install … (fake root via user namespace)
```

Maintainer scripts run as fake root in the store (bwrap/proot), followed by ldconfig,
CA-certificate, GLib schema and font-cache triggers. Users and groups declared in
`sysusers.d` are created, Debian's essential packages are part of every Debian store.
Config files you edited are preserved across upgrades (`.getodnew`) and removals (`.getodsave`).

Every transaction creates a **generation**; `getod rollback` restores the previous package set
from the download cache.

## Limitations

- Things that need the real system (services started at boot, kernel modules, PAM,
  setuid helpers) do not work from a store — that is what native routing is for.
- Maintainer scripts run rootless: `chown` to non-root users fails harmlessly; rpm Lua
  scriptlets are skipped.
- Termux packages are built for Android's bionic libc and only run on Android; on Termux
  they are installed through `pkg`.
- Gentoo binpkg maintainer phases (pkg_postinst) are not run, and `/var/db/pkg` is not
  written; most programs do not need either.
- Source builds need bubblewrap or proot, and a build-store toolchain that can build the
  project; unusual build systems need `--with` or a manual `getod shell <store>`.
- Upgrades refuse to move a package to an older version (a stale or tampered mirror) unless
  `--allow-downgrade` is given.
- Stores duplicate base libraries (a Debian store with python3 is ~130 MB).
- No AUR, Flatpak, AppImage, Nix or language package managers yet.

## Development

```sh
make test   # unit tests (version schemes, solver, parsers, archive confinement, store lifecycle)
make live   # live tests against the real repositories (network)
make vet
```

See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) and [docs/BACKENDS.md](docs/BACKENDS.md).
