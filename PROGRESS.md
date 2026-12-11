# lpm progress

Status of the roadmap in ROADMAP.md. Updated as work lands.

## Done and tested on x86_64 (Ubuntu 26.04 host)
- Core: arch mapping, config (TOML subset), XDG/root/Termux paths, fetch (cache, conditional GET,
  retries, mirrors, parallel, progress, Android DNS fallback), JSON db + flock lock.
- Version schemes: dpkg, rpm, alpm, apk, xbps (+ constraint matching) — unit tested.
- Backends, live-tested (`go test -tags live ./internal/livetest/`):
  - apk (Alpine) — RSA-signed APKINDEX verified, control/data hashes verified
  - deb (Debian, Ubuntu, Termux) — InRelease OpenPGP verified, Packages hash verified
  - pacman (Arch) — sha256 from repo db (db itself unsigned, fetched over HTTPS)
  - rpm (Fedora) — repomd → primary checksum, native rpm header + cpio parsing
  - xbps (Void) — plist index, sha256 per package
- Solver: backtracking with provides, alternatives, conflicts, versioned provides — unit tested.
- Stores: install/upgrade/remove, ownership tracking, conffile preservation, maintainer scripts
  (bwrap/proot fake root), triggers (ldconfig, ca-certs, schemas, fc-cache), generations + rollback,
  distro package DB emulation (dpkg status/lists, apk installed/world/repositories, pacman local db).
- Runtimes: bwrap, proot, direct (store ld.so + library path); proot auto-bootstrap from Alpine.
- Exports: command shims, .desktop files + icons.
- Native PM: detection (Termux, os-release, binary probing, rpm-ostree), 13 managers, escalation,
  routing rules (names, file paths, sections, user overrides), cross-distro name mapping.
- CLI: update search info install remove autoremove upgrade list files owns run shell export
  unexport sources rollback generations clean destroy doctor version completion.
- End-to-end: `jq` installed and run from alpine, debian, arch, fedora, void stores; Debian python3
  with ssl/sqlite; rollback restores removed packages; native detection verified inside each store.

## Since then (2026-12-01)
- Stores: sysusers.d users/groups, guaranteed /bin/sh, merged passwd/group at run time, xbps pkgdb,
  pacman sync dbs + mirrorlist, apt sources — pacman/xbps-query/dpkg work inside stores.
- Fedora: metalink mirrors (repomd sha256 from mirrors.fedoraproject.org) + updates repo;
  custom XML scanner, 10x faster, verified identical to encoding/xml on all Fedora packages.
- Sync skips parsing when metadata is unchanged; summary indexes make search ~0.3 s.
- openSUSE Tumbleweed built in (opt-in); custom sources (Debian sid, Leap) tested.
- `lpm repair`; dpkg-style conffile handling (.lpmnew/.lpmsave, restore on reinstall).
- Cross builds: linux amd64/arm64/armv7/386/riscv64 + android/arm64. The arm64 build was run under
  qemu-aarch64: synced all aarch64 sources (incl. Termux, Arch Linux ARM) and ran aarch64 jq.
- Termux behaviour checked with LPM_FAKE_TERMUX (paths, pkg detection, proot defaults, routing).
- Tests: parsers (all backends), archive confinement, store lifecycle (install/upgrade/conffiles/
  ownership/remove/rollback), export; `go test -race` clean; live tests pass for all 7 backends.
- Real-world: git, gcc (debian), neovim, nodejs (arch), htop, pip (fedora), ripgrep (void),
  fzf (alpine) install and run; recovery from transactions interrupted by a full disk works;
  a real upgrade (Alpine v3.23 → latest-stable) works.

## Since then (2026-12-01, second round)
- Package signatures: pacman %PGPSIG% (Arch, Arch Linux ARM), rpm header signatures incl. OpenPGP v3
  (Fedora, openSUSE) chained to the payload digest, xbps .sig2 (Void, fingerprint-checked key).
- `lpm provides`: command index for every source; path/glob search over Contents, .files and
  filelists (`lpm update --files`); "provided by" hints when a package name is unknown.
- `lpm search` merges the host package manager's packages (read from its own metadata).
- Code review: 11 fixes (whole-store resolution, script sandbox under root, stalled downloads,
  packages dropped upstream, partial-state saving, hardlink confinement, script timeouts, no host
  command shadowing, apk `~`, dry-run side effects, fd leak).

## Since then (2026-12-01/02, third round)
- `home` setting + `lpm setup --home /opt/lpm` (creates the directory with sudo if needed,
  moves existing data); `bin_dir`.
- Export modes: shim | symlink (multicall: lpm dispatches on argv[0]) | alias (aliases.sh/fish
  sourced from shell rc); `lpm setup --export`.
- GitHub/GitLab/Codeberg: `lpm install github:owner/repo` (prebuilt release asset → host
  program), `lpm build` (source build in a store: cargo, go, meson, cmake, autotools, make,
  python, node, zig; pkg-config/CMake/-sys dependency resolution), `lpm info github:…`,
  `lpm search --github`, upgrades follow releases. Built and ran md4c, nnn, fzf, hexyl.
- Gentoo binhost backend (GPKG, signed Manifest, SHA-512), opt-in.
- Holds, `lpm outdated`, command-not-found hook, downgrade protection, portable URL
  placeholders, self-locating shims, format-correct upgrade script arguments, host package
  removal only via `native:`.
- Fixes: rpm cpio hard links (empty files), Fedora merged sbin layout, ldconfig lookup,
  /usr/local in store loader paths, locale generation for stores without compiled locales.

## Since then (2026-12-02, fourth round: self-update and speed)
- `lpm self-update`: newest GitHub release binary (SHA256SUMS-verified, test-run, atomic
  swap, `--rollback`) or `--source` build of the newest commit; release and CI workflows.
- Index format "lix": memory-mapped, records decoded on demand, binary-searched names,
  hash-table provides. `info`/`install -n` went from ~1.3 s / 430 ms to ~20 ms; search
  scans names and descriptions in place.
- Store state split: state.json holds only package records (1.1 MB → 15 KB for a python3
  store); file lists and scripts load lazily from details.gob; installed.tsv for lookups.
- Installs: parallel staged extraction, system `xz` when present (3x faster than pure Go),
  klauspost gzip, all maintainer scripts and triggers in one sandbox start. Fresh
  python3 (76 packages, cached downloads): 6.2 s → 2.3 s.
- `lpm update`: repositories fetched and parsed concurrently; rpm primary.xml and deb
  Packages parsed in chunks on all CPUs (Fedora 4.9 s → 1.9 s).
- Exported commands: no store state read, bwrap probe cached (28 → 16 ms).
- Startup: regular expressions compile on first use.
- Profiling: `LPM_TRACE=1` (phase timings), `LPM_CPUPROFILE=file` (pprof).

- `list` and `info` read installed.tsv (with install times) instead of opening stores
  (28M → 8M and 26M → 6M instructions); placement caches resolved parent directories
  (half the stat calls per install).

## Experimental branch (2026-12-02): 50 features
All of docs/FEATURES.md, in five slices merged into `experimental`: insight (why, deps,
rdeps, graph, compare, leaves/orphans, du, stats, diff, man), history (transaction log,
history, undo, verify, check, freeze/restore, gc, mark, reinstall), configuration (config,
source add/remove/…, mirrors, prefer, auto_update_age, offline mode, proxy/timeout/retries,
aliases, plugins), workflows (download, local package files, extract, try, x, OCI images,
did-you-mean, downgrade, download-only upgrades, disk deltas) and integration (--json,
SBOM, OSV audit, licenses, transaction hooks, autoupdate timer, dynamic completion,
doctor --fix, --color/LPM_YES, portable bundles). Not yet exercised: host-program and
native paths of history/restore (need GitHub / a host package manager), `docker load` of
images, zsh/fish completion scripts, `bundle --from-store`, Gentoo local packages.

## AUR, Flatpak and AppImage (2026-12-02, released in v0.2.0)
`aur:<pkg>` (RPC resolver, makepkg in the Arch store's sandbox, `--review`, upgrades and
freeze/restore), `flatpak:<app>` (host flatpak, else flatpak from a store with the host's
bubblewrap; appstream names) and `appimage:<app>` (AppImageHub, local files, GitHub
releases; FUSE or unpacked). Released in v0.2.0; the project was called getod for
v0.3.x and went back to lpm in v0.4.0.

## Since v0.4.0 (2026-12-03)
- Offline end-to-end tests (internal/e2e): the real binary against signed fixture apk
  repositories served by httptest: install, run, upgrade, history, rollback, undo,
  remove, freeze/restore, bad signatures, tampered packages, offline mode, self-update
  signatures, install.sh, takeovers, the root sandbox, dedupe and build overrides.
- install.sh (`curl -fsSL …/releases/latest/download/install.sh | sh`) and signed
  releases: `make release` signs SHA256SUMS with Ed25519 (openssl); self-update and
  install.sh refuse unsigned or badly signed releases (`--allow-unsigned`).
- Taken-over files are given back: when the package that took over a file drops it, the
  previous owner gets its own version back from its cached package.
- Scripts under proot as real root run through `lpm __root-sandbox`: new mount, PID, IPC
  and UTS namespaces, a fresh /proc with sys and sysrq-trigger read-only, a minimal /dev,
  every mount but the store read-only, a reduced capability set and no_new_privs.
- `lpm dedupe`: identical files of different stores are stored once (reflinks where the
  filesystem has them, else read-only hard links; conffiles and setuid programs excluded);
  `du` counts shared files once. The reflink path is untested here (ext4/tmpfs only).
- Gentoo: `/var/db/pkg` entries (metadata, CONTENTS, COUNTER) are written as part of each
  package; pkg_postinst/pkg_prerm/pkg_postrm run through a small portage emulation.
- Source build override files (`.lpm-build.toml` in the project,
  `~/.config/lpm/builds/<host>/<owner>/<repo>.toml` from the user).

## Since v0.4.1 (2026-12-03)
- Gentoo against the real binhost (28+ packages): the builder's locale is dropped from
  the saved environment, get_libdir exists, the base set has sed/gawk/findutils/grep;
  pkg_preinst runs late against a hard-link image of the package (xdg eclass hand-off
  checked with xterm + desktop-file-utils); `lpm reconfigure` runs pkg_config (checked with
  timezone-data); USE-conditional blockers no longer block (timezone-data vs glibc), with
  a parser revision so cached indexes are parsed again.
- dedupe recognises reflinked files (FIEMAP) and does not clone them again.
- `lpm build <spec> --override` writes a commented template and opens it.
- `pip:`, `npm:` and `cargo:` packages: installed with pip (one venv each), npm or cargo
  inside a store, recorded as built packages; info, remove, upgrade (--builds), pinning,
  freeze/restore and override files work. Checked with pip:cowsay, npm:http-server,
  cargo:hexyl in an Alpine store.

## Since v0.4.2 (2026-12-04): native builds
- `lpm build <repo> --native`: builds in the store matching the host's distribution and release
  (os-release ID + VERSION_CODENAME against a source's flavor + suite), installs into
  PREFIX=/usr, packages the tree as a .deb (internal/debpkg: ar + control/data tar.gz written
  directly, root ownership, /etc conffiles, md5sums, ldconfig / systemd daemon-reload scripts),
  derives Depends from the ELF DT_NEEDED sonames via the build store's file lists, installs it
  with apt and records it (`lpm remove`, `lpm hold`, `lpm outdated`, `lpm upgrade --builds`).
  `--no-install` only writes the package. Override keys `package` and `depends`.
  Real-world test: ly 1.5.0 from Codeberg (Zig 0.17 fetched in the override) built in the
  ubuntu/resolute store, linked against the host's libpam/libxcb, installed with apt.
- deb stores: control files dpkg keeps in /var/lib/dpkg/info (scripts, debconf templates and
  config, triggers, shlibs, symbols) are written there, and maintainer scripts run from there,
  so debconf finds a package's templates. Before, every postinst using debconf failed (e.g.
  ca-certificates exited 10 and left no CA bundle, so curl had no TLS in Debian/Ubuntu
  stores). Existing stores: `lpm reinstall <source>:<pkg>` (or `lpm repair <source>`).

## Since v0.5.0 (2026-12-04)
- Native builds: apt gets the package from a world-readable place. apt reads local packages as
  the unprivileged _apt user; under a private home (~/.cache, mode 750) it could not, and fell
  back to root with "Download is performed unsandboxed as root". lpm now installs from a 0644
  copy in a fresh 0755 temporary directory when the cached package is not reachable, and
  removes it afterwards. The e2e stand-in for apt-get checks the whole path.

## Linux From Scratch (2026-12-11)
- `lpm opt`: the /opt layout of LFS systems (/opt/NAME/VERSION, current, /opt/scripts/NAME)
  linked into /usr/local; same records as the optlink shell tool (plans match optlink's
  records for all 50 packages of a real LFS 13.1); snapshots through snap(1).
- Native detection knows `ID=lfs`; `lpm doctor` reports the /opt layout.
- `lpm build --native` on LFS: host toolchain, PREFIX=/opt/NAME/VERSION, libdir=lib
  (`LPM_LIBDIR` in the meson/cmake/autotools steps; unset elsewhere, so store builds are
  unchanged), PKG_CONFIG_PATH/LIBRARY_PATH with /usr/local and /usr/lib64, the build runs as
  the sudo user, strays outside PREFIX//etc//var stop the install, /etc and /var files only
  when missing, install with rollback when a link target is taken. Tested end to end in the
  LFS with a meson project (library, header, .pc, program, /etc file).
- btrfs (package `btrfs`: subvolume create/snapshot/delete by ioctl, no btrfs-progs):
  - one read-only snapshot of / per lpm run before host changes (native installs/removals/
    upgrades, `lpm opt`, LFS builds) via snap(1), snapper or lpm's own /.lpm-snapshots;
    `lpm snapshots`; settings `snapshots`, `snapshot_dir`, `snapshot_keep`; `LPM_NOSNAP=1`.
  - store roots are subvolumes and every generation keeps a snapshot: rollback/undo swap
    trees instantly (no package cache needed); `lpm generations SRC --convert` for old stores.
  - /opt installs copy with reflinks; staged files enter subvolume roots by FICLONE.
  - Found by running the whole suite with TMPDIR on btrfs: EXDEV renames into subvolume
    roots, dedupe grouping by st_dev (differs per subvolume; now the btrfs FSID).
  - Test on a real btrfs: `LPM_BTRFS_TEST_DIR=/some/btrfs/dir go test ./internal/btrfs
    ./internal/sysnap ./internal/store` (as a user and as root), and the whole suite with
    `TMPDIR` on btrfs.
- From the btrfs review (all tested in the LFS chroot):
  - /opt builds: `lpm upgrade` reports, `upgrade --builds` rebuilds, `lpm remove opt:NAME`,
    `lpm opt remove NAME [VERSION]`, holds as `opt:NAME`.
  - `lpm kernel check|features` (package kconfig; /proc/config.gz, /boot/config-*), in doctor.
  - `lpm snapshots diff` (package DBs and files) and `lpm snapshots boot` (GRUB entry for
    lpm's own snapshots: hook script in /etc/grub.d plus a cfg file; never edits grub.cfg).
  - Gentoo: `lpm gentoo sync|search|info`, `lpm build gentoo:CAT/PN[@VER]` (package
    gentoorepo: signed snapshot, md5-cache index, SRC_URI evaluation, Manifest checks,
    patches from files/). Source archives keep their mtimes (automake reruns otherwise).
  - BLFS: `lpm blfs sync|search|info|install` (package blfs: single-page book parser;
    install runs the steps in a mount namespace over an overlay of / and sorts the upper
    layer into /opt; see the commit message of 5ad82f6 for the rules).
  - `lpm list` shows explicit packages; `--all` adds dependencies.
  - Machine recipes: `lpm recipes list|show|check`, `lpm build --native recipe:NAME`
    (package recipe). `<config>/recipes/NAME/recipe.toml` pins the source (archive +
    sha256 + local copy, or a git commit) and lists the machine's patches, files and
    extra archives; `build.toml` is an ordinary build override. `lpm upgrade` reports a
    recipe whose version differs from the /opt build. Used on the T430 for the 22 build
    trees that were deleted from /sources.
- Kernel management (package `kernel`, `lpm kernel available|list|install|upgrade|remove|
  default|clean|grub|settings`; `check`/`features` unchanged): kernel.org releases.json;
  install VERSION|SERIES|stable|longterm|mainline downloads into source_dir (/sources on
  LFS), checks the autosigner's clearsigned sha256sums.asc and the tarball's SHA-256, then
  the developer's .tar.sign over the uncompressed tar (xz -dc piped into go-crypto); keys
  from kernel.org's WKD, pinned fingerprints, lpm's own keyring files. Base config (running,
  /boot/config-REL or a file) + fragments merged like merge_config.sh, olddefconfig, optional
  menuconfig/nconfig, review (dropped options, diffconfig-style diff), out-of-tree build as
  the sudo user in a 0700 build dir (LLVM=1 when the base was built by clang; signing key
  stays there), modules_install staged as the user, snapshot, install as root, initramfs
  hook (`{REL}`), lpm's own GRUB file (copies of grub.cfg's default entry; grub.cfg is only
  changed on request: the one hook line, or `set default=` via `lpm kernel default`, each
  after a backup and grub-script-check), snapshot, `snap grub`. Never replaces or removes
  the running kernel or GRUB's default; `upgrade` rebuilds per local version from
  /boot/config-REL; `lpm upgrade` reports. Settings in <config>/kernel.toml (unknown keys are
  errors). Tested: unit tests (real sha256sums.asc + autosigner key, generated keys for the
  failure cases, GRUB parsing/generation checked with grub-script-check, plans and refusals
  on a fake root) and an e2e install/default/upgrade/clean/remove with a fake kbuild tree;
  the real 7.3.8 .tar.sign verified once by hand. Not yet run on the LFS.
- Recipes follow upstream: git recipes take `upstream`, `track` (branch) and
  `upgrade = "manual"`; `git` may be a bare (optionally shallow) mirror in /sources.
  `lpm upgrade` asks upstream (git ls-remote) and reports a newer commit; `lpm upgrade
  --builds [NAME]` fetches it into the mirror as the mirror's owner, rewrites only the
  `commit`/`version` lines of recipe.toml (recipe.toml.prev kept; `-SHORTHASH` versions
  keep their base), builds into /opt/NAME/NEW (current; old version kept) and puts the
  recipe back if the build fails. `lpm upgrade NAME` with /opt package names no longer
  takes them for package sources. Test hooks LPM_NATIVE=lfs, LPM_BUILD_ROOT; private
  LPM_OPT_ROOT builds need no root. Tested: unit tests and an e2e (report, build, manual,
  named, failed build) on a faked LFS with a private /opt.
- LFS builds: a build that stages libraries into PREFIX/lib64 (meson/cmake defaults in
  hand-written steps) is refused before installing, with the --libdir fix; explicit
  steps without `system` require only cc/make/pkgconf plus the override's `tools`, not
  the toolchain detection guessed (node for a package.json, zig for a build.zig…). e2e.
- optlink: header directories under include/ are linked per file (real directories in
  /usr/local/include), so packages can share X11/, xcb/, libdrm/…; an old whole-directory
  link in the way is split into per-file links for its owner (record updated); optlink.skip
  may name a directory; unlink prunes header directories it emptied. Tested (optstore).
- Next ideas: soname tracking and rebuilds for /opt; BLFS dependency resolution (install
  required deps first); Gentoo USE flags for configure options.

## Open (priority order)
1. Real-hardware testing: Android/Termux phone and an arm64 board.
2. Reflink dedupe on a real btrfs/XFS filesystem (needs root to mount one here).
3. Run CI with act (`sudo docker pull catthehacker/ubuntu:act-latest` first) and, once
   the GitHub account's billing lock is lifted, on GitHub.
4. Live test: Alpine `jq-1.8.2-r0.apk` fails with "control checksum mismatch" (also on v0.4.2,
   so not caused by the native-build work); look at the apk control hash handling.
5. A rare e2e flake: TestOffline once saw "data hash mismatch" during a full `go test
   ./...` (about 1 in 30 runs, not reproduced since).
Ideas are tracked in the "lpm — open work and ideas" doc.
