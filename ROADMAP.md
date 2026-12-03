# getod — Universal Linux Package Manager: Roadmap

getod installs packages from the repositories of many distributions (Alpine, Debian/Ubuntu,
Arch/Arch Linux ARM, Fedora, Void, Termux) on any Linux machine (x86_64, aarch64, armv7)
and on Android (Termux). Foreign packages live in isolated per-source *stores* (a rootfs with
the package's full dependency closure from its own repo) and are run through bubblewrap,
proot or directly; system-level packages (drivers, kernels, services, firmware…) are routed
to the host's *native* package manager, which getod auto-detects.

Language: **Go**, `CGO_ENABLED=0`, one static binary per arch.

Time estimates are "agent time" (already scaled down — roughly 1/5 of human time).
Total budget ≈ 8h.

---

## Phase 0 — Project bootstrap (15 min)
- [x] `git init`, `.gitignore`, `go.mod` (`github.com/IgorCielniak/getod`)
- [x] Layout:
  ```
  cmd/getod/                 main
  internal/cli/            command parsing + commands
  internal/arch/           CPU arch detection + per-ecosystem name mapping
  internal/config/         TOML-ish config, default sources, paths (XDG / Termux aware)
  internal/fetch/          HTTP client: cache, ETag/If-Modified-Since, retries, parallel, progress, Android DNS
  internal/verify/         sha256/sha512/sha1/md5, OpenPGP detached+clearsigned, Alpine RSA
  internal/version/        dpkg, rpm, alpm, apk, xbps version comparison
  internal/pkg/            common package model (Package, Dep, Constraint, Index)
  internal/backend/        Backend interface + registry
  internal/backend/{apk,deb,pacman,rpm,xbps,native}/
  internal/archive/        ar, tar(.gz/.xz/.zst/.bz2), cpio, apk multi-stream, rpm payload
  internal/solver/         dependency resolver (backtracking, provides, alternatives, conflicts)
  internal/store/          store lifecycle, extraction, file db, scripts, generations
  internal/runtime/        bwrap / proot / direct launchers, shims, desktop export
  internal/route/          native-vs-foreign routing rules + cross-distro name mapping
  internal/db/             installed-state DB (JSON, atomic writes, flock)
  internal/ui/             colors, tables, progress bars, prompts
  ```
- [x] Makefile: `build`, `test`, `cross` (linux/amd64, linux/arm64, linux/arm v7, android/arm64), `lint`(vet)

## Phase 1 — Core infrastructure (40 min)
- [x] **arch**: detect via `uname` machine (`runtime.GOARCH` + `/proc/cpuinfo` for armv7 vs armv6); map to
  each ecosystem: deb (`amd64/arm64/armhf/i386`), arch (`x86_64/aarch64/armv7h`), rpm (`x86_64/aarch64/armv7hl`),
  apk (`x86_64/aarch64/armv7/armhf/x86`), xbps (`x86_64/aarch64/armv7l`), termux (`x86_64/aarch64/arm/i686`).
  Unit tests.
- [x] **paths**: root mode (`/var/lib/getod`, `/etc/getod`, `/var/cache/getod`) vs user mode (XDG dirs) vs Termux
  (`$PREFIX/var/lib/getod`). `GETOD_ROOT` override for tests.
- [x] **config**: simple TOML subset parser (no deps) — `[settings]`, `[[source]]` tables with
  name/backend/url/suite/components/arch/priority/enabled/keys/runtime. Built-in defaults for every
  supported distro+arch (Alpine edge/stable, Debian stable/testing, Ubuntu LTS, Arch, ALARM, Fedora,
  Void glibc/musl, Termux main/x11/root). `getod sources` add/remove/enable/disable/list.
- [x] **fetch**: HTTP client with on-disk cache keyed by URL, conditional GET (ETag/Last-Modified),
  retries w/ backoff, mirror fallback list, parallel download pool, progress bar, size+hash check while
  streaming, `User-Agent: getod/<ver>`. Android: custom `net.Resolver` reading `$PREFIX/etc/resolv.conf`
  or falling back to 1.1.1.1/8.8.8.8 when `/etc/resolv.conf` is missing.
- [x] **ui**: color (respects `NO_COLOR`/tty), tables, y/N prompt, `--yes`, `--quiet`, `--json` output.
- [x] **db**: JSON installed-db with flock-based global lock, atomic rename writes.

## Phase 2 — Version comparison (25 min)
- [x] dpkg (`epoch:upstream-revision`, `~` sorting) — tests from dpkg test-suite cases
- [x] rpmvercmp (+ epoch/release, `~` and `^`) — tests from rpm test-suite cases
- [x] alpm vercmp (pacman: rpmvercmp-based with epoch/pkgrel) — tests
- [x] apk version (`1.2.3_alpha4-r5`, suffix ordering) — tests
- [x] xbps (`foo-1.2_3`) — tests
- [x] Constraint parsing & matching: `=`, `<`, `<=`, `>`, `>=`, `<<`, `>>`, `~` (apk fuzzy)

## Phase 3 — Repo index backends (100 min)
Common: `Backend` interface
```go
type Backend interface {
    Name() string
    Sync(ctx, *Source, *fetch.Client) (*pkg.Index, error)   // download + verify + parse
    VersionCompare(a, b string) int
    Fetch(ctx, *Source, *pkg.Package, *fetch.Client) (path string, err error)
    Extract(pkgFile, root string) (files []string, meta *ExtractMeta, err error)
    Scripts(pkgFile) (*Scripts, error)
}
```
Parsed indexes are cached as gob (`$cache/index/<source>.gob`) so search is fast.
- [x] **apk** (Alpine/postmarketOS): `APKINDEX.tar.gz` (multi gzip stream, `.SIGN.RSA*` signature verified
  with bundled Alpine keys), fields P V A S I T U L o m t c D p i k; package format = 3 concatenated gzip
  streams (sig, control `.PKGINFO`, data) → extract; `.pre-install/.post-install` scripts.
- [x] **deb** (Debian/Ubuntu): `InRelease` (clearsigned, OpenPGP verify with bundled archive keys) →
  `SHA256` list → `main/binary-<arch>/Packages.xz` (fallback `.gz`) verified by hash; RFC822 stanza parser;
  Depends/Pre-Depends/Provides/Conflicts/Breaks/Replaces with alternatives `|` and arch qualifiers `:any`;
  `.deb` = ar(`debian-binary`,`control.tar.*`,`data.tar.*`) with xz/zst/gz.
  - [x] `Contents-<arch>` for searching files that are not installed (`getod provides`)
- [x] **termux**: deb variant — repo `https://packages-cf.termux.dev/apt/termux-main` suite `stable`
  component `main`, arch names termux-style, install prefix `/data/data/com.termux/files/usr`.
- [x] **pacman** (Arch, Arch Linux ARM, others): `<repo>.db` (tar.gz/zst of `name-ver/desc`), fields
  `%NAME% %VERSION% %DEPENDS% %PROVIDES% %CONFLICTS% %REPLACES% %CSIZE% %ISIZE% %SHA256SUM% %FILENAME%`
  etc; package `.pkg.tar.zst/.xz` with `.PKGINFO`, `.INSTALL`, `.MTREE`; sha256 always.
  - [x] `.sig` package signature verification (also rpm header signatures and xbps `.sig2`)
  - [x] `.files` db for file lists (`getod provides`)
- [x] **rpm** (Fedora, openSUSE…): `repodata/repomd.xml` → `primary.xml.{zst,gz,xz}` (verified by checksum);
  requires/provides/conflicts/obsoletes with `rpmlib(...)` filtering and file-path provides (`/bin/sh`);
  package = lead + signature header + header + cpio payload (zstd/xz/gz) → extract; scriptlets from header.
- [x] **xbps** (Void): `<arch>-repodata` (zstd tar containing `index.plist` XML plist) → parse dict;
  package `.xbps` = zstd tar with `props.plist`, `files.plist`, `INSTALL`/`REMOVE` scripts.
- [x] Live-repo smoke tests behind `-tags live`.

## Phase 4 — Dependency resolver (45 min)
- [x] Provider map: name → packages, including `provides` (versioned + unversioned) and file provides.
- [x] Backtracking resolver: request set → install set; picks newest satisfying candidate, prefers
  already-installed in the store, honours alternatives (`a | b`) left-to-right, conflicts/breaks, virtual
  packages; detects cycles; clear error explanations ("foo requires libbar>=2, only 1.9 available").
- [x] Topological install order (deps first; Pre-Depends hard edges).
- [x] Upgrade planning (diff installed vs. resolved), removal planning with reverse-dep check + orphan
  detection (`autoremove`).
- [x] Tests with synthetic indexes (diamond deps, alternatives, conflicts, virtuals, cycles, unsatisfiable).

## Phase 5 — Stores (50 min)
- [x] Store = `$data/stores/<source>/` containing `root/` (the rootfs), `state.json` (installed pkgs, file
  lists, explicit/auto flag), `generations/`.
- [x] Bootstrap: install a minimal base set per backend (alpine: `alpine-baselayout busybox musl
  ca-certificates-bundle`; debian: `base-files libc6 dash coreutils ca-certificates`; arch:
  `filesystem glibc bash coreutils ca-certificates`; fedora: `filesystem glibc bash coreutils`; void:
  `base-files glibc/musl bash coreutils`). Create `/etc/resolv.conf`, `/etc/passwd`, `/etc/group`,
  `/etc/hosts` copies from host.
- [x] Extraction with path-safety (no `..`, no absolute symlink escape when writing), hardlinks, symlinks,
  permissions, setuid stripped; usrmerge handling for debian (`/bin → usr/bin`).
- [x] Conflict detection: two packages owning same file in a store → error unless `--overwrite`.
- [x] Maintainer scripts: run inside the store via runtime (bwrap/proot) with `--no-scripts` opt-out;
  trigger emulation: `ldconfig`, `update-ca-certificates`, glib schemas, icon cache, desktop db when present.
- [x] Removal: delete owned files (keep modified config files → `.getodsave`), remove empty dirs.
- [x] Download cache dedupe + `getod clean`.
- [x] Generations: snapshot `state.json` + file manifest; `getod rollback` restores previous package set
  (re-extract from cache).

## Phase 6 — Runtime / exports (40 min)
- [x] Runtime selection: `native` (store == host, or Termux on Termux), `bwrap` (userns available),
  `proot` (fallback, Android), `direct` (ld.so + `--library-path` for simple binaries), configurable per source.
- [x] bwrap launcher: store root as `/`, bind host `/home`, `/tmp`, `/run/user/$UID` (Wayland, Pulse, D-Bus),
  `/dev`, `/proc`, `/sys`, `/etc/resolv.conf`, `/etc/hosts`, `/etc/localtime`, X11 socket, GPU `/dev/dri`,
  cwd preserved, env passthrough + `PATH` adjusted, `--share-net`.
- [x] proot launcher: same binds with `-r root -b ... -w cwd`, `--link2symlink`, `-0` for scripts.
- [x] Shims: `$bin/<cmd>` → `#!/bin/sh\nexec getod run --source X -- <cmd> "$@"`, created for every
  executable the package puts in `usr/bin`, `bin`, `usr/sbin`; collision handling (priority / `--as`).
- [x] `.desktop` export to `~/.local/share/applications/getod-<source>-<name>.desktop` with rewritten
  `Exec=` and icons copied to `~/.local/share/icons`.
- [x] `getod run <source>:<cmd>` and `getod shell <source>` (interactive shell in store).
- [x] `getod doctor`: checks userns, bwrap, proot, PATH contains shim dir, native PM, sudo/doas.

## Phase 7 — Native package manager integration (45 min)
- [x] Detection order: Termux env → `/etc/os-release` `ID`/`ID_LIKE` → binary probing (apt-get, dnf,
  yum, zypper, pacman, apk, xbps-install, emerge, eopkg, nix-env, rpm-ostree, swupd, pkg). Immutable distro
  detection (Silverblue/Kinoite via rpm-ostree, NixOS, SteamOS read-only `/usr`).
- [x] Per-PM adapters: install/remove/search/info/upgrade/is-installed command lines, non-interactive flags,
  privilege escalation (`sudo` → `doas` → `run0` → `pkexec`; none needed on Termux or when root).
- [x] Native `search`/`info` by shelling out (apt-cache, pacman -Ss, dnf search, …)
  - [x] merged native search results (host metadata read with getod's own parsers, `internal/hostindex`)
- [x] **Routing** (`internal/route`): a package is forced native when
  - name matches patterns: `linux`, `linux-*`, `linux-image-*`, `linux-headers*`, `kernel*`, `*-dkms`,
    `nvidia*`, `*-firmware`, `firmware-*`, `linux-firmware*`, `mesa*`, `vulkan-*driver*`, `xorg-server*`,
    `xserver-xorg*`, `systemd*`, `udev`, `grub*`, `*-bootloader`, `pam*`, `sudo`, `polkit*`,
    `networkmanager*`, `pipewire`/`pulseaudio` daemons, `*-microcode`, `dbus`, display managers, `snapd`, `flatpak`
  - or its file list touches `/boot`, `/lib/modules`, `/usr/lib/modules`, `/usr/lib/firmware`, `/lib/firmware`,
    `/usr/lib/systemd/system`, `/etc/systemd/system`, `/etc/pam.d`, `/usr/lib/udev/rules.d`,
    `/etc/X11/xorg.conf.d`, `/usr/share/dbus-1/system.d`, `/etc/modprobe.d`, `/usr/lib/sysusers.d`
  - or category/section is kernel/drivers/admin-boot
  - user flags `--native` / `--foreign` override; config `[route]` allow/deny lists.
- [x] **Name mapping**: native name lookup order exact → provides → binary/file path → bundled alias table
  (common packages across debian/arch/fedora/alpine/void/termux: e.g. `nvidia-dkms`↔`nvidia-kernel-dkms`,
  `build-essential`↔`base-devel`↔`@development-tools`, `python3`↔`python`, `openssh-client`↔`openssh`…)
  → interactive pick from fuzzy candidates.
- [x] Native installs are recorded in getod db as `source=native` so `list`/`remove`/`upgrade` cover them.
- [x] Detection + command generation tested by running getod *inside* alpine/arch/void/debian/fedora stores
  (Docker was not available; stores give the same coverage).

## Phase 8 — CLI (40 min)
```
getod update [source...]                 sync indexes
getod search <q> [-s source] [--all]     search all sources, grouped & ranked
getod info <pkg>                         details from every source that has it
getod install <pkg|src:pkg>... [--native|--foreign] [--source s] [--no-scripts] [--dry-run] [-y]
getod remove <pkg>... [--purge]          getod autoremove
getod upgrade [pkg...]                   foreign stores + native PM
getod list [--source s] [--explicit]     getod files <pkg>   getod owns <path>
getod run <src:cmd> [-- args]            getod shell <source>
getod export <pkg> / unexport            getod sources [list|add|rm|enable|disable]
getod rollback [source]                  getod generations
getod clean                              getod doctor          getod version     getod completion <bash|zsh|fish>
```
- [x] Package spec parser: `name`, `name=ver`, `name>=ver`, `source:name`, `source/suite:name`.
- [x] Source-pick strategy for bare names: routing → native if forced → else highest-priority source that
  has it (prefer host-compatible: same libc/arch) → show alternatives in `--dry-run`.
- [x] Transaction summary table (source, package, version, size, action) + confirmation.
- [x] `--json` for search/info/list.

## Phase 9 — Android / Termux (20 min)
- [x] Termux detection, Termux prefix-aware paths, no root needed, `pkg` as native PM.
- [x] Glibc distros on Android via proot (defaults switch to proot under Termux).
  - [ ] Test on a real Android device
- [x] DNS resolver fix (Phase 1); `linux/arm64` build run under qemu-aarch64 (fetched by getod from Alpine):
  synced all aarch64 sources incl. Termux and Arch Linux ARM, installed and ran aarch64 jq.

## Phase 10 — Testing & hardening (40 min)
- [x] Unit tests for all parsers with captured fixtures (`testdata/`).
- [x] Live integration (`-tags live`): `update` + `search` + `install` of a small package
  (`alpine:jq`, `debian:jq`, `arch:jq`, `fedora:jq`, `void:jq`) into a temp `GETOD_ROOT`, run it via bwrap,
  check output.
- [x] Native detection e2e inside distro stores (see Phase 7).
- [x] Cross-compile matrix builds clean; `go vet` clean.
- [x] Concurrency: global lock; journal marks interrupted transactions (re-run completes them).
  - [x] `getod repair` to re-extract every package of a store

## Phase 11 — Docs & polish (20 min)
- [x] README: concept, install, usage, architecture, supported sources table, limitations.
- [x] `docs/ARCHITECTURE.md`, `docs/BACKENDS.md` (how to add a backend).
- [x] Shell completions, `make install`.
  - [ ] `install.sh` + release binaries
- [x] PROGRESS.md: what is done / tested / known broken.

## Beyond the original plan (done)
- [x] Fedora metalink mirrors with repomd checksum, Fedora updates repo, openSUSE (opt-in)
- [x] 10x faster rpm-md parser (custom XML scanner, cross-checked against encoding/xml)
- [x] Skip re-parsing unchanged metadata; summary indexes for fast search/info
- [x] Distro package DB emulation in stores (dpkg, apk, pacman, xbps) so native tools work inside stores
- [x] sysusers.d emulation, merged passwd/group at run time, guaranteed /bin/sh
- [x] proot bootstrap from Alpine for hosts without bwrap/proot

## Non-goals (v1)
Kernel/driver/service packages from foreign distros (routed native instead), AUR builds, Flatpak/AppImage/Nix,
language PMs, GUI. Listed as future work.
