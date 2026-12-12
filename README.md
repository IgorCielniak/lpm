# lpm — a universal Linux package manager

lpm installs software from the repositories of **Alpine, Debian, Ubuntu, Arch Linux,
Arch Linux ARM, Fedora, openSUSE, Gentoo, Void and Termux**, straight from GitHub/GitLab/Codeberg
releases, or by building projects from source, on any Linux machine — x86_64, aarch64, armv7,
i686, riscv64 — and on Android inside Termux.

```console
$ lpm search ripgrep
arch/ripgrep 16.0.0-1
    A search tool that combines the usability of ag with the raw speed of grep
debian/ripgrep 14.1.1-1+b4
    Recursively searches directories for a regex pattern
fedora/ripgrep 15.2.0-1.fc45
…
$ lpm install arch:ripgrep          # newest build, from Arch, on any distro
$ rg --version                       # exported to ~/.local/bin
$ lpm install nvidia-dkms            # drivers go to your own package manager
:: nvidia-dkms → apt (system package (*-dkms))
```

## How it works

Packages from different distributions are not binary compatible (different glibc
versions, musl, Android's bionic, different library names). lpm therefore never mixes
them into `/usr`. Each source gets its own **store**: a small root filesystem that holds
the requested packages *and their full dependency closure from the same repository*,
including the C library. Programs run inside their store:

| runtime  | how                                                                 | used when |
|----------|---------------------------------------------------------------------|-----------|
| `bwrap`  | bubblewrap namespace: store as `/`, your `$HOME`, `/tmp`, Wayland/X11, audio, D-Bus, GPU bound in | default when user namespaces work |
| `proot`  | ptrace-based, same binds; no root, no namespaces                    | Android, locked-down hosts |
| `direct` | the store's own dynamic loader with an explicit library path; no isolation | fallback; fine for most CLI tools |

No bwrap and no proot? `lpm doctor --fix` fetches proot from Alpine and runs it through
musl's loader — lpm bootstraps its own sandbox.

Commands are exported as small shims in `~/.local/bin` and `.desktop` entries in
`~/.local/share/applications`, so installed programs behave like native ones.

**System packages go native.** Kernels, drivers, firmware, microcode, init systems,
bootloaders, PAM, display managers, audio/network daemons and anything installing kernel
modules, udev rules, systemd units or similar cannot work from a store. lpm detects them
(by name, section and file list) and hands them to the host's package manager, translating
names across distributions (`nvidia-dkms` → `nvidia-kernel-dkms` on Debian,
`build-essential` → `base-devel` on Arch, `libssl-dev` → `openssl-devel` on Fedora, …).

`lpm search` merges the host's packages into the results (labelled `apt/`, `pacman/`, … with
`[installed]` markers). lpm reads the host's own repository metadata — apt lists, pacman sync
databases, apk/dnf/zypper/xbps caches — so this costs no network and no root; for managers
without readable metadata (emerge, nix, …) their own search command runs instead.
`--no-native` or `search_native = false` turns it off.

The native package manager is detected automatically: Termux `pkg`, apt, dnf, yum,
zypper, pacman, apk, xbps, emerge, eopkg, nix, rpm-ostree (image-based Fedora), swupd.
Privilege escalation uses sudo, doas, run0 or pkexec.

## Install

```sh
curl -fsSL https://github.com/IgorCielniak/lpm/releases/latest/download/install.sh | sh
```

The installer picks the binary for this machine (x86_64, aarch64, armv7, i686, riscv64;
Android in Termux), checks the release's Ed25519 signature (with openssl 3) and the binary's
SHA-256, and installs it to `~/.local/bin` (`/usr/local/bin` as root, `$PREFIX/bin` in
Termux). `sh install.sh --version v0.4.1 --dir DIR` picks a release and a directory.

From source (Go ≥ 1.25; the result is one static binary with no runtime dependencies):

```sh
make            # bin/lpm
make install    # ~/.local/bin/lpm   (PREFIX=/usr/local make install for system-wide)
make cross      # dist/lpm-{linux-amd64,linux-arm64,linux-armv7,linux-386,linux-riscv64,android-arm64}
make release    # cross + SHA256SUMS + SHA256SUMS.sig (signed with SIGNING_KEY) + install.sh
```

On Android: install Termux, run the installer there (or copy `lpm-android-arm64` into
`$PREFIX/bin/lpm`), `pkg install proot` for glibc distributions, then use it as usual.

Make sure `~/.local/bin` is in `PATH`, then:

```sh
lpm doctor      # what lpm detected: OS, native package manager, runtimes, paths
lpm update      # download package indexes (takes ~15 s the first time)
```

### Updating lpm itself

```sh
lpm self-update            # newest release from github.com/IgorCielniak/lpm (signature + SHA-256 checked)
lpm self-update --check    # only report whether a newer version exists
lpm self-update --source   # build the newest commit (host Go, or Go installed in a store)
lpm self-update --rollback # go back to the previous binary
```

Releases from v0.4.1 on are signed: `SHA256SUMS.sig` is an Ed25519 signature over
`SHA256SUMS`, made with the project's release key, whose public half is built into lpm and
`install.sh`. A release without a valid signature is refused (`--allow-unsigned` accepts the
unsigned v0.4.0 and older on their checksums alone). The new binary is test-run before it
atomically replaces the old one, which is kept as `lpm.old`. Releases are built by
`.github/workflows/release.yml` when a `v*` tag is pushed (it signs when the repository has
an `LPM_SIGNING_KEY` secret), or locally with `make release`.
v0.3.0 and v0.3.1 were released under the name getod; `getod self-update` brings those installs
back to lpm, and their configuration and stores move back on the first run.

## Usage

```
lpm update [source...]              refresh indexes (--files: also file lists; --native: also the host)
lpm search <query> [--exact]        search every enabled source and the host package manager
lpm search --github <query>         search GitHub repositories
lpm info <pkg>                      details from every source that has it
lpm install <pkg...>                install (routing explained below)
lpm install github:owner/repo       prebuilt release binary (or AppImage), else a source build
lpm install aur:<pkg> [--review]    build from the AUR inside an Arch store
lpm install flatpak:<app>           Flatpak app (host flatpak, or one lpm keeps in a store)
lpm install appimage:<app>|./x.AppImage   AppImage from AppImageHub or a local file
lpm install pip:<pkg> npm:<pkg> cargo:<crate>   from PyPI, npm or crates.io, inside a store
lpm build <github:…|./dir>          build from source in a store (language + build system detected)
lpm build <github:…> --native       build for the host: a .deb installed with apt (display managers, services)
lpm remove <pkg...> [--cascade]     remove, together with dependencies nobody needs
lpm upgrade [--refresh] [--builds]  upgrade stores, programs, (source builds), then the host
lpm outdated                        what upgrade would change
lpm hold / unhold <pkg>             keep a package at its version
lpm list [--explicit] [--native]    installed packages
lpm run <source:cmd> [args]         run a command from a store
lpm shell <source> [--root]         interactive shell inside a store
lpm provides <cmd|/path|glob>       which packages ship a command or file (installed or not)
lpm files <pkg> | lpm owns <path>   file ownership
lpm export / unexport <pkg>         manage shims and desktop entries
lpm generations (gens) <source>     snapshots of a store
lpm rollback <source> [--to N]      return to an earlier generation
lpm source add|remove|enable|disable|priority|set|list
lpm setup [--home DIR] [--export shim|symlink|alias] [--command-not-found]
lpm autoremove | clean [--all] | destroy <source> | doctor [--fix] | completion <shell> | hook <shell>
lpm self-update [--check] [--source] [--rollback]
```

More commands, each documented in `docs/features/`:

```
insight     why  deps [--tree]  rdeps [--index]  graph  compare  leaves  orphans  du  dedupe  stats  diff  man
history     history  undo  verify  check  freeze  restore  gc  mark  reinstall  reconfigure
config      config list|get|set|unset  source …  mirrors [--rank]  prefer  alias / unalias  plugins (lpm-<name>)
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

Global options (before or after the command): `-y` (yes, or `LPM_YES=1`), `-n` (dry run),
`-q`, `-v`, `-s source[,source]`, `--json`, `--color=auto|always|never` (`--no-color`,
`NO_COLOR`), `--offline` (or `LPM_OFFLINE=1`).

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
`lpm sources set debian priority=90`, or turn off native preference with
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
source: `keys = ["/path/key.asc"]` or `lpm sources add … --keys key.asc`. Add your own sources,
e.g. Debian unstable or openSUSE Leap:

```sh
lpm sources add sid --backend deb --flavor debian --url https://deb.debian.org/debian --suite sid --components main
lpm sources add leap --backend rpm --url https://download.opensuse.org/distribution/leap/16.0/repo/oss --insecure
lpm sources enable opensuse   # built in, opt-in
```

## GitHub, GitLab, Codeberg and source builds

```sh
lpm install github:BurntSushi/ripgrep      # prebuilt release binary for this machine
lpm install github:junegunn/fzf@v0.56.0    # a specific release
lpm build github:jarun/nnn                 # always build from source
lpm build ./my-project --in arch           # a local directory, built in the arch store
lpm info github:sharkdp/hexyl              # language, latest release, which asset would be used
lpm search --github "terminal file manager"
```

**Prebuilt binaries.** lpm picks the release asset matching your OS, CPU and libc
(static musl builds preferred), verifies the checksum GitHub publishes, unpacks it into
`<home>/programs/<host>/<owner>/<repo>/<tag>`, checks that each ELF binary can run on this
machine, and exports its commands. `lpm upgrade` follows new releases; `lpm hold` pins one.

**Source builds.** Without a usable asset (or with `lpm build`), lpm downloads the source,
detects the build system — Cargo, Go, Meson, CMake, Autotools, Make, Python, Node, Zig — and
the language, and builds inside a store (`build_source`, default Fedora) so nothing touches
your system. The toolchain is installed into that store, and library dependencies are found
from the build files: pkg-config modules (Meson, CMake, configure.ac, Makefiles), CMake
`find_package` names and Rust `-sys` crates, mapped to packages through Fedora's
`pkgconfig()` / Alpine's `pc:` metadata, file lists, or name heuristics. `--with pkg,…` adds
anything the detection missed. Projects with git submodules are cloned with git. The result
is installed under `/usr/local` in the store, tracked like a package (remove, rollback,
`lpm files`), and its commands are exported. Tested with CMake (md4c), Make + ncurses (nnn),
Go (fzf) and Rust (hexyl).

When detection gets a project wrong, an override file fixes it for good: the project's own
`.lpm-build.toml`, or yours (which wins) at `~/.config/lpm/builds/github/owner/repo.toml`.
It can force the build system, build in a subdirectory, add packages (also per distribution),
tools, pkg-config modules and environment variables, and replace the build steps or add
steps before and after them:

```toml
system = "cmake"
deps = ["perl"]
post = 'install -Dm644 doc/tool.1 "$DESTDIR$PREFIX/share/man/man1/tool.1"'

[distro-deps]
rpm = ["libX11-devel"]
deb = ["libx11-dev"]

[env]
CFLAGS = "-O2 -fcommon"
```

`lpm build github:owner/repo --override` creates your file from a commented template and
opens it in `$EDITOR`; `lpm help build` lists every key, and a failed build prints the path
of the file to create.

**Native builds.** Some software cannot run from a store — display managers, services, PAM
modules — and some is simply missing from your distribution. `lpm build <repo> --native`
builds it in the store of **the host's own distribution and release** (on Ubuntu 26.04: a
deb source with flavor `ubuntu` and suite `resolute`, which you enable once with
`lpm source enable ubuntu`), so the binaries link against exactly the libraries the host
has, while compilers and `-dev` packages stay in the store. The result is installed with
`PREFIX=/usr`, packaged for the host's package manager and installed through it:

```sh
lpm build codeberg:fairyglade/ly --native        # build, package, install with apt
lpm build github:owner/tool --native --no-install  # only write the .deb, print its path
lpm remove ly                                    # removed through apt (apt remove works too)
lpm upgrade --builds                             # rebuild when upstream releases
```

On apt hosts the package is a `.deb`: every file under `/etc` is a conffile (your edits
survive upgrades), the shared libraries the binaries link against become `Depends`
(mapped to the packages of the build store, i.e. the host's package names), packages
that ship systemd units or libraries reload systemd / run ldconfig, and services are
never enabled for you. Two override keys are for native builds: `package = "name"`
(default: the repository name) and `depends = [...]` for runtime packages the binaries
do not link against. lpm refuses to replace a package of the same name it did not build.

## Python, Node and Rust packages

`lpm install pip:httpie`, `npm:prettier` and `cargo:ripgrep` install from PyPI, npm and
crates.io with the ecosystem's own tool, run inside a store (`--in SOURCE`, default the build
store) with its python, node or cargo, never the host's. A pip package gets its own virtual
environment (`/opt/lpm-lang/pip/<name>-<version>` in the store); npm and cargo install under
`/usr/local`. The result is a package of that store named `pip:httpie` (`lpm files`,
`remove`, `rollback`, `freeze`/`restore` and `lpm run` work as for any package) and its
commands are exported. `pip:black@24.1.0` pins a version; `lpm upgrade` reports newer
releases and `lpm upgrade --builds` installs them. Packages that compile native code take
extra libraries from `--with` or an override file: `lpm build pip:<name> --override` opens
`~/.config/lpm/builds/pip/<name>.toml` (deps, tools, env, pre, steps and post apply).

## Install location and how commands appear

```sh
lpm setup --home /opt/lpm          # stores, cache and programs under /opt/lpm (created with sudo,
                                   # owned by you); existing data is moved there
lpm setup --export symlink         # or: shim (default) | alias
lpm setup --command-not-found      # suggest `lpm install …` for unknown commands
```

| export mode | what lpm creates | notes |
|-------------|------------------|-------|
| `shim`    | a small script per command in `~/.local/bin` | works everywhere, including scripts and cron |
| `symlink` | `~/.local/bin/<cmd>` → the lpm binary (lpm dispatches on the name it was run as); programs link straight to their binary | no per-command scripts |
| `alias`   | `alias cmd='lpm __exec …'` lines in `~/.config/lpm/aliases.sh` (+ fish), sourced from `.bashrc`/`.zshrc` | interactive shells only; nothing added to PATH |

lpm never shadows a command your system already has unless you pass `--force-export`
(`lpm run arch:cmd` always works).

## Finding packages by file

`lpm provides rg` answers instantly from a command index built during `update` (from file
lists where downloaded, rpm metadata, and the `cmd:` provides of Alpine and Void). Searching
paths (`lpm provides /usr/bin/rg`, `bin/rg`, `'*/libssl.so*'`) needs the repositories' file
lists: `lpm update --files` downloads them once (~150 MB for Arch + Debian + Fedora) and they
are refreshed on later updates. Debian, Ubuntu, Termux, Arch, Arch Linux ARM, Fedora and
openSUSE publish file lists; Alpine and Void do not. When a package name is not found,
`lpm install` suggests packages that ship a command of that name.

## Files

| what    | user mode | root mode | Termux |
|---------|-----------|-----------|--------|
| config  | `~/.config/lpm/lpm.toml` | `/etc/lpm/lpm.toml` | `$PREFIX/etc/lpm/lpm.toml` |
| stores  | `~/.local/share/lpm/stores/<source>/root` | `/var/lib/lpm/stores` | `$PREFIX/var/lib/lpm/stores` |
| cache   | `~/.cache/lpm` | `/var/cache/lpm` | `$PREFIX/var/cache/lpm` |
| shims   | `~/.local/bin` | `/usr/local/bin` | `$PREFIX/bin` |

`LPM_ROOT=/some/dir` puts everything under one directory (portable installs, tests).
`LPM_TRACE=1` prints phase timings; `LPM_CPUPROFILE=file` writes a pprof CPU profile;
`LPM_PURE_GO=1` avoids the system `xz`.

## Inside a store

Each store keeps the distribution's own package database up to date (dpkg status and file
lists, apk `installed`/`world`, pacman local db + sync dbs, xbps pkgdb), so the
distribution's tools work inside it and maintainer scripts find what they expect:

```sh
lpm run debian:dpkg -l
lpm run arch:pacman -Qo /usr/bin/jq
lpm shell debian --root     # then: apt-get install … (fake root via user namespace)
```

Maintainer scripts run as fake root in the store (bwrap/proot), followed by ldconfig,
CA-certificate, GLib schema and font-cache triggers. Users and groups declared in
`sysusers.d` are created, Debian's essential packages are part of every Debian store.
Config files you edited are preserved across upgrades (`.lpmnew`) and removals (`.lpmsave`).

Scripts never run with real root powers over the host. As a normal user they run in a user
namespace. When lpm itself runs as root, bwrap drops every capability; without bwrap, proot
runs inside a helper with its own mount, PID, IPC and UTS namespaces, a fresh `/proc` with
`/proc/sys` read-only, a `/dev` with only null/zero/full/random/urandom/tty, every mount
except the store read-only, and only the capabilities scripts need (file ownership,
setuid/setgid, chroot, file capabilities) with `no_new_privs` set.

Every transaction creates a **generation**; `lpm rollback` restores the previous package set
from the download cache.

## Hosts without a package manager (Linux From Scratch)

On a system without a distribution package manager, lpm manages the host's own software too:
everything is built from source, every download is verified, and every change can be undone.

| part of the system | lpm | what it does |
|---|---|---|
| `/opt/NAME/VERSION` | `lpm build --native`, `lpm opt` | builds from recipes, forges, Gentoo or the BLFS book side by side; `current` and the links in `/usr/local` switch atomically (`lpm opt switch`) |
| `/usr`, `/etc`, `/var` | `lpm sys` | system packages: a manifest of every file, installs that swap files in by rename, a backup of what they replace (`lpm sys undo`), configuration you changed is kept (`FILE.lpmnew`), `check`, `owner`, `unowned` |
| kernels | `lpm kernel` | kernel.org releases checked against their signatures, built with your configuration and fragments, installed with their GRUB entries; `try` boots one once |
| the base system | `lpm lfs`, `lpm blfs` | the LFS and BLFS books' packages and steps; `lpm recipes new NAME --from lfs:gzip` turns a book package into a system recipe |
| snapshots | `lpm snapshots` | a btrfs snapshot before every change |

**Recipes** (`/etc/lpm/recipes/NAME/{recipe.toml,build.toml}`) say where a package comes from and how it is built:

```toml
version = "15.2.0"
source = "https://github.com/harfbuzz/harfbuzz/releases/download/15.2.0/harfbuzz-15.2.0.tar.xz"
sha256 = "…"
target = "system"                 # /usr (lpm sys); without it: /opt/NAME/VERSION
checksums = "fedora:harfbuzz"     # a new release is verified against Fedora's sources
upstream = "github:harfbuzz/harfbuzz"
```

- `lpm upgrade` reports new releases. `lpm upgrade --builds` then builds them: download, verify, build,
  install, in dependency order.
- A release is verified against an independent list:
  - `gentoo:CAT/PN` or `fedora:PKG` (the distributions' SHA512 sums);
  - `blfs:ID` or `lfs:ID` (the books);
  - a checksum list, plain or JSON (go.dev, crates.io, signed manifests);
  - an OpenPGP `signature` by a pinned `signing_key` (with `signing_key_url` where the project publishes it).
- Release sources:
  - forges (`github:`, `gitlab:`, `codeberg:`), `gentoo:` and the books;
  - `golang:` and `crates:NAME`;
  - `version:URL` (a file naming the latest version);
  - `follows = NAME`: the version of another package, as introspection data follows its library.
- `depends` orders builds. Every build adds the recipes whose libraries it links.
- `lpm recipes audit` finds recipes that cannot be verified, and the distributions' lines for them.
- `lpm recipes repo init` makes the recipes a git repository: every change lpm makes to a recipe is a commit,
  and `lpm recipes repo sync` keeps a copy on a forge.

**Adopting what was there before lpm.** `lpm sys adopt NAME` builds the installed version of a system
recipe and records the files of it that are on disk as package NAME, changing nothing. Upgrades then replace
exactly those files and remove the ones a new version drops. With `lpm recipes new NAME --from lfs:NAME`, the
whole LFS base system can be adopted package by package. Its install steps run as root over an overlay of `/`,
so the book's commands run as written and only what they install is recorded. `lpm sys unowned --count` shows
what is left.

Every command that changes something has a dry run (`-n`), or refuses `-n` rather than ignoring it.

## Limitations

- Things that need the real system (services started at boot, kernel modules, PAM,
  setuid helpers) do not work from a store — that is what native routing is for.
- Maintainer scripts run rootless: `chown` to non-root users fails harmlessly; rpm Lua
  scriptlets are skipped.
- Termux packages are built for Android's bionic libc and only run on Android; on Termux
  they are installed through `pkg`.
- Gentoo binpkg phases run with a small portage emulation (einfo, use, has_version,
  ver_test, get_libdir, …); phases calling deeper portage internals may fail (the failure
  is reported, the install goes on). pkg_preinst runs late, right before pkg_postinst,
  against an image of the installed files; pkg_config runs with `lpm reconfigure <pkg>`.
  Blockers with USE dependencies (`!sys-libs/glibc[vanilla]`) are ignored.
- Source builds need bubblewrap or proot, and a build-store toolchain that can build the
  project; unusual build systems need an override file with their steps.
- Upgrades refuse to move a package to an older version (a stale or tampered mirror) unless
  `--allow-downgrade` is given.
- Stores duplicate base libraries (a Debian store with python3 is ~130 MB); `lpm dedupe`
  shares identical files between stores of the same distribution.
- No Nix. pip, npm and cargo packages are installed per package, not resolved together:
  two pip packages each get their own virtual environment, and a pip environment needs
  reinstalling (`lpm install pip:<name> --reinstall`) after the store's Python changes
  minor version.

## Development

```sh
make test   # unit tests (version schemes, solver, parsers, archive confinement, store lifecycle)
make live   # live tests against the real repositories (network)
make vet
```

See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) and [docs/BACKENDS.md](docs/BACKENDS.md).
