# lpm — Universal Linux Package Manager: Roadmap

lpm installs packages from the repositories of many distributions (Alpine, Debian/Ubuntu,
Arch/Arch Linux ARM, Fedora, Void, Termux) on any Linux machine (x86_64, aarch64, armv7)
and on Android (Termux). Foreign packages live in isolated per-source *stores* (a rootfs with
the package's full dependency closure from its own repo) and are run through bubblewrap,
proot or directly; system-level packages (drivers, kernels, services, firmware…) are routed
to the host's *native* package manager, which lpm auto-detects.

Language: **Go**, `CGO_ENABLED=0`, one static binary per arch.

Time estimates are "agent time" (already scaled down — roughly 1/5 of human time).
Total budget ≈ 8h.

---

## Phase 0 — Project bootstrap (15 min)
- [ ] `git init`, `.gitignore`, `go.mod` (`github.com/IgorCielniak/lpm`)
- [ ] Layout:
  ```
  cmd/lpm/                 main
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
- [ ] Makefile: `build`, `test`, `cross` (linux/amd64, linux/arm64, linux/arm v7, android/arm64), `lint`(vet)

## Phase 1 — Core infrastructure (40 min)
- [ ] **arch**: detect via `uname` machine (`runtime.GOARCH` + `/proc/cpuinfo` for armv7 vs armv6); map to
  each ecosystem: deb (`amd64/arm64/armhf/i386`), arch (`x86_64/aarch64/armv7h`), rpm (`x86_64/aarch64/armv7hl`),
  apk (`x86_64/aarch64/armv7/armhf/x86`), xbps (`x86_64/aarch64/armv7l`), termux (`x86_64/aarch64/arm/i686`).
  Unit tests.
- [ ] **paths**: root mode (`/var/lib/lpm`, `/etc/lpm`, `/var/cache/lpm`) vs user mode (XDG dirs) vs Termux
  (`$PREFIX/var/lib/lpm`). `LPM_ROOT` override for tests.
- [ ] **config**: simple TOML subset parser (no deps) — `[settings]`, `[[source]]` tables with
  name/backend/url/suite/components/arch/priority/enabled/keys/runtime. Built-in defaults for every
  supported distro+arch (Alpine edge/stable, Debian stable/testing, Ubuntu LTS, Arch, ALARM, Fedora,
  Void glibc/musl, Termux main/x11/root). `lpm sources` add/remove/enable/disable/list.
- [ ] **fetch**: HTTP client with on-disk cache keyed by URL, conditional GET (ETag/Last-Modified),
  retries w/ backoff, mirror fallback list, parallel download pool, progress bar, size+hash check while
  streaming, `User-Agent: lpm/<ver>`. Android: custom `net.Resolver` reading `$PREFIX/etc/resolv.conf`
  or falling back to 1.1.1.1/8.8.8.8 when `/etc/resolv.conf` is missing.
- [ ] **ui**: color (respects `NO_COLOR`/tty), tables, y/N prompt, `--yes`, `--quiet`, `--json` output.
- [ ] **db**: JSON installed-db with flock-based global lock, atomic rename writes.

## Phase 2 — Version comparison (25 min)
- [ ] dpkg (`epoch:upstream-revision`, `~` sorting) — tests from dpkg test-suite cases
- [ ] rpmvercmp (+ epoch/release, `~` and `^`) — tests from rpm test-suite cases
- [ ] alpm vercmp (pacman: rpmvercmp-based with epoch/pkgrel) — tests
- [ ] apk version (`1.2.3_alpha4-r5`, suffix ordering) — tests
- [ ] xbps (`foo-1.2_3`) — tests
- [ ] Constraint parsing & matching: `=`, `<`, `<=`, `>`, `>=`, `<<`, `>>`, `~` (apk fuzzy)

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
- [ ] **apk** (Alpine/postmarketOS): `APKINDEX.tar.gz` (multi gzip stream, `.SIGN.RSA*` signature verified
  with bundled Alpine keys), fields P V A S I T U L o m t c D p i k; package format = 3 concatenated gzip
  streams (sig, control `.PKGINFO`, data) → extract; `.pre-install/.post-install` scripts.
- [ ] **deb** (Debian/Ubuntu): `InRelease` (clearsigned, OpenPGP verify with bundled archive keys) →
  `SHA256` list → `main/binary-<arch>/Packages.xz` (fallback `.gz`) verified by hash; RFC822 stanza parser;
  Depends/Pre-Depends/Provides/Conflicts/Breaks/Replaces with alternatives `|` and arch qualifiers `:any`;
  `.deb` = ar(`debian-binary`,`control.tar.*`,`data.tar.*`) with xz/zst/gz.  `Contents-<arch>` optional
  for file search.
- [ ] **termux**: deb variant — repo `https://packages-cf.termux.dev/apt/termux-main` suite `stable`
  component `main`, arch names termux-style, install prefix `/data/data/com.termux/files/usr`.
- [ ] **pacman** (Arch, Arch Linux ARM, others): `<repo>.db` (tar.gz/zst of `name-ver/desc`), fields
  `%NAME% %VERSION% %DEPENDS% %PROVIDES% %CONFLICTS% %REPLACES% %CSIZE% %ISIZE% %SHA256SUM% %FILENAME%`
  etc; `.files` db for file lists (optional); package `.pkg.tar.zst/.xz` with `.PKGINFO`, `.INSTALL`,
  `.MTREE`; `.sig` verification optional (keys bundled for Arch where feasible, TOFU otherwise, sha256 always).
- [ ] **rpm** (Fedora, openSUSE…): `repodata/repomd.xml` → `primary.xml.{zst,gz,xz}` (verified by checksum);
  requires/provides/conflicts/obsoletes with `rpmlib(...)` filtering and file-path provides (`/bin/sh`);
  package = lead + signature header + header + cpio payload (zstd/xz/gz) → extract; scriptlets from header.
- [ ] **xbps** (Void): `<arch>-repodata` (zstd tar containing `index.plist` XML plist) → parse dict;
  package `.xbps` = zstd tar with `props.plist`, `files.plist`, `INSTALL`/`REMOVE` scripts.
- [ ] Live-repo smoke tests behind `-tags live`.

## Phase 4 — Dependency resolver (45 min)
- [ ] Provider map: name → packages, including `provides` (versioned + unversioned) and file provides.
- [ ] Backtracking resolver: request set → install set; picks newest satisfying candidate, prefers
  already-installed in the store, honours alternatives (`a | b`) left-to-right, conflicts/breaks, virtual
  packages; detects cycles; clear error explanations ("foo requires libbar>=2, only 1.9 available").
- [ ] Topological install order (deps first; Pre-Depends hard edges).
- [ ] Upgrade planning (diff installed vs. resolved), removal planning with reverse-dep check + orphan
  detection (`autoremove`).
- [ ] Tests with synthetic indexes (diamond deps, alternatives, conflicts, virtuals, cycles, unsatisfiable).

## Phase 5 — Stores (50 min)
- [ ] Store = `$data/stores/<source>/` containing `root/` (the rootfs), `state.json` (installed pkgs, file
  lists, explicit/auto flag), `generations/`.
- [ ] Bootstrap: install a minimal base set per backend (alpine: `alpine-baselayout busybox musl
  ca-certificates-bundle`; debian: `base-files libc6 dash coreutils ca-certificates`; arch:
  `filesystem glibc bash coreutils ca-certificates`; fedora: `filesystem glibc bash coreutils`; void:
  `base-files glibc/musl bash coreutils`). Create `/etc/resolv.conf`, `/etc/passwd`, `/etc/group`,
  `/etc/hosts` copies from host.
- [ ] Extraction with path-safety (no `..`, no absolute symlink escape when writing), hardlinks, symlinks,
  permissions, setuid stripped; usrmerge handling for debian (`/bin → usr/bin`).
- [ ] Conflict detection: two packages owning same file in a store → error unless `--overwrite`.
- [ ] Maintainer scripts: run inside the store via runtime (bwrap/proot) with `--no-scripts` opt-out;
  trigger emulation: `ldconfig`, `update-ca-certificates`, glib schemas, icon cache, desktop db when present.
- [ ] Removal: delete owned files (keep modified config files → `.lpmsave`), remove empty dirs.
- [ ] Download cache dedupe + `lpm clean`.
- [ ] Generations: snapshot `state.json` + file manifest; `lpm rollback` restores previous package set
  (re-extract from cache).

## Phase 6 — Runtime / exports (40 min)
- [ ] Runtime selection: `native` (store == host, or Termux on Termux), `bwrap` (userns available),
  `proot` (fallback, Android), `direct` (ld.so + `--library-path` for simple binaries), configurable per source.
- [ ] bwrap launcher: store root as `/`, bind host `/home`, `/tmp`, `/run/user/$UID` (Wayland, Pulse, D-Bus),
  `/dev`, `/proc`, `/sys`, `/etc/resolv.conf`, `/etc/hosts`, `/etc/localtime`, X11 socket, GPU `/dev/dri`,
  cwd preserved, env passthrough + `PATH` adjusted, `--share-net`.
- [ ] proot launcher: same binds with `-r root -b ... -w cwd`, `--link2symlink`, `-0` for scripts.
- [ ] Shims: `$bin/<cmd>` → `#!/bin/sh\nexec lpm run --source X -- <cmd> "$@"`, created for every
  executable the package puts in `usr/bin`, `bin`, `usr/sbin`; collision handling (priority / `--as`).
- [ ] `.desktop` export to `~/.local/share/applications/lpm-<source>-<name>.desktop` with rewritten
  `Exec=` and icons copied to `~/.local/share/icons`.
- [ ] `lpm run <source>:<cmd>` and `lpm shell <source>` (interactive shell in store).
- [ ] `lpm doctor`: checks userns, bwrap, proot, PATH contains shim dir, native PM, sudo/doas.

## Phase 7 — Native package manager integration (45 min)
- [ ] Detection order: Termux env → `/etc/os-release` `ID`/`ID_LIKE` → binary probing (apt-get, dnf,
  yum, zypper, pacman, apk, xbps-install, emerge, eopkg, nix-env, rpm-ostree, swupd, pkg). Immutable distro
  detection (Silverblue/Kinoite via rpm-ostree, NixOS, SteamOS read-only `/usr`).
- [ ] Per-PM adapters: install/remove/search/info/upgrade/is-installed command lines, non-interactive flags,
  privilege escalation (`sudo` → `doas` → `run0` → `pkexec`; none needed on Termux or when root).
- [ ] Native as a full backend for `search`/`info` by shelling out (apt-cache, pacman -Ss, dnf search, …)
  or — better — by reusing the matching index backend with the host's own repo config
  (parse `/etc/apt/sources.list(.d)`, `/etc/pacman.conf`, `/etc/yum.repos.d`, `/etc/apk/repositories`).
- [ ] **Routing** (`internal/route`): a package is forced native when
  - name matches patterns: `linux`, `linux-*`, `linux-image-*`, `linux-headers*`, `kernel*`, `*-dkms`,
    `nvidia*`, `*-firmware`, `firmware-*`, `linux-firmware*`, `mesa*`, `vulkan-*driver*`, `xorg-server*`,
    `xserver-xorg*`, `systemd*`, `udev`, `grub*`, `*-bootloader`, `pam*`, `sudo`, `polkit*`,
    `networkmanager*`, `pipewire`/`pulseaudio` daemons, `*-microcode`, `dbus`, display managers, `snapd`, `flatpak`
  - or its file list touches `/boot`, `/lib/modules`, `/usr/lib/modules`, `/usr/lib/firmware`, `/lib/firmware`,
    `/usr/lib/systemd/system`, `/etc/systemd/system`, `/etc/pam.d`, `/usr/lib/udev/rules.d`,
    `/etc/X11/xorg.conf.d`, `/usr/share/dbus-1/system.d`, `/etc/modprobe.d`, `/usr/lib/sysusers.d`
  - or category/section is kernel/drivers/admin-boot
  - user flags `--native` / `--foreign` override; config `[route]` allow/deny lists.
- [ ] **Name mapping**: native name lookup order exact → provides → binary/file path → bundled alias table
  (common packages across debian/arch/fedora/alpine/void/termux: e.g. `nvidia-dkms`↔`nvidia-kernel-dkms`,
  `build-essential`↔`base-devel`↔`@development-tools`, `python3`↔`python`, `openssh-client`↔`openssh`…)
  → interactive pick from fuzzy candidates.
- [ ] Native installs are recorded in lpm db as `source=native` so `list`/`remove`/`upgrade` cover them.
- [ ] Docker-based tests of detection + command generation on ubuntu, debian, archlinux, fedora, alpine,
  opensuse, void images (dry-run).

## Phase 8 — CLI (40 min)
```
lpm update [source...]                 sync indexes
lpm search <q> [-s source] [--all]     search all sources, grouped & ranked
lpm info <pkg>                         details from every source that has it
lpm install <pkg|src:pkg>... [--native|--foreign] [--source s] [--no-scripts] [--dry-run] [-y]
lpm remove <pkg>... [--purge]          lpm autoremove
lpm upgrade [pkg...]                   foreign stores + native PM
lpm list [--source s] [--explicit]     lpm files <pkg>   lpm owns <path>
lpm run <src:cmd> [-- args]            lpm shell <source>
lpm export <pkg> / unexport            lpm sources [list|add|rm|enable|disable]
lpm rollback [source]                  lpm generations
lpm clean                              lpm doctor          lpm version     lpm completion <bash|zsh|fish>
```
- [ ] Package spec parser: `name`, `name=ver`, `name>=ver`, `source:name`, `source/suite:name`.
- [ ] Source-pick strategy for bare names: routing → native if forced → else highest-priority source that
  has it (prefer host-compatible: same libc/arch) → show alternatives in `--dry-run`.
- [ ] Transaction summary table (source, package, version, size, action) + confirmation.
- [ ] `--json` for search/info/list.

## Phase 9 — Android / Termux (20 min)
- [ ] Termux detection, Termux prefix-aware paths, no root needed, `pkg` as native PM.
- [ ] Glibc distros on Android via proot (bundled binds for `/proc` fakes not required initially).
- [ ] DNS resolver fix (Phase 1) + `android/arm64` and `linux/arm64` builds both tested to start
  under `qemu-aarch64` if available.

## Phase 10 — Testing & hardening (40 min)
- [ ] Unit tests for all parsers with captured fixtures (`testdata/`).
- [ ] Live integration (`-tags live`): `update` + `search` + `install` of a small package
  (`alpine:jq`, `debian:jq`, `arch:jq`, `fedora:jq`, `void:jq`) into a temp `LPM_ROOT`, run it via bwrap,
  check output.
- [ ] Docker e2e matrix for native detection (dry-run).
- [ ] Cross-compile matrix builds clean; `go vet` clean.
- [ ] Concurrency: global lock, interrupted install recovery (journal file).

## Phase 11 — Docs & polish (20 min)
- [ ] README: concept, install, usage, architecture, supported sources table, limitations.
- [ ] `docs/ARCHITECTURE.md`, `docs/BACKENDS.md` (how to add a backend).
- [ ] Shell completions, `install.sh`.
- [ ] PROGRESS.md: what is done / tested / known broken.

## Non-goals (v1)
Kernel/driver/service packages from foreign distros (routed native instead), AUR builds, Flatpak/AppImage/Nix,
language PMs, GUI. Listed as future work.
