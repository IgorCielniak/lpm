# getod progress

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
- `getod repair`; dpkg-style conffile handling (.getodnew/.getodsave, restore on reinstall).
- Cross builds: linux amd64/arm64/armv7/386/riscv64 + android/arm64. The arm64 build was run under
  qemu-aarch64: synced all aarch64 sources (incl. Termux, Arch Linux ARM) and ran aarch64 jq.
- Termux behaviour checked with GETOD_FAKE_TERMUX (paths, pkg detection, proot defaults, routing).
- Tests: parsers (all backends), archive confinement, store lifecycle (install/upgrade/conffiles/
  ownership/remove/rollback), export; `go test -race` clean; live tests pass for all 7 backends.
- Real-world: git, gcc (debian), neovim, nodejs (arch), htop, pip (fedora), ripgrep (void),
  fzf (alpine) install and run; recovery from transactions interrupted by a full disk works;
  a real upgrade (Alpine v3.23 → latest-stable) works.

## Since then (2026-12-01, second round)
- Package signatures: pacman %PGPSIG% (Arch, Arch Linux ARM), rpm header signatures incl. OpenPGP v3
  (Fedora, openSUSE) chained to the payload digest, xbps .sig2 (Void, fingerprint-checked key).
- `getod provides`: command index for every source; path/glob search over Contents, .files and
  filelists (`getod update --files`); "provided by" hints when a package name is unknown.
- `getod search` merges the host package manager's packages (read from its own metadata).
- Code review: 11 fixes (whole-store resolution, script sandbox under root, stalled downloads,
  packages dropped upstream, partial-state saving, hardlink confinement, script timeouts, no host
  command shadowing, apk `~`, dry-run side effects, fd leak).

## Since then (2026-12-01/02, third round)
- `home` setting + `getod setup --home /opt/getod` (creates the directory with sudo if needed,
  moves existing data); `bin_dir`.
- Export modes: shim | symlink (multicall: getod dispatches on argv[0]) | alias (aliases.sh/fish
  sourced from shell rc); `getod setup --export`.
- GitHub/GitLab/Codeberg: `getod install github:owner/repo` (prebuilt release asset → host
  program), `getod build` (source build in a store: cargo, go, meson, cmake, autotools, make,
  python, node, zig; pkg-config/CMake/-sys dependency resolution), `getod info github:…`,
  `getod search --github`, upgrades follow releases. Built and ran md4c, nnn, fzf, hexyl.
- Gentoo binhost backend (GPKG, signed Manifest, SHA-512), opt-in.
- Holds, `getod outdated`, command-not-found hook, downgrade protection, portable URL
  placeholders, self-locating shims, format-correct upgrade script arguments, host package
  removal only via `native:`.
- Fixes: rpm cpio hard links (empty files), Fedora merged sbin layout, ldconfig lookup,
  /usr/local in store loader paths, locale generation for stores without compiled locales.

## Since then (2026-12-02, fourth round: self-update and speed)
- `getod self-update`: newest GitHub release binary (SHA256SUMS-verified, test-run, atomic
  swap, `--rollback`) or `--source` build of the newest commit; release and CI workflows.
- Index format "lix": memory-mapped, records decoded on demand, binary-searched names,
  hash-table provides. `info`/`install -n` went from ~1.3 s / 430 ms to ~20 ms; search
  scans names and descriptions in place.
- Store state split: state.json holds only package records (1.1 MB → 15 KB for a python3
  store); file lists and scripts load lazily from details.gob; installed.tsv for lookups.
- Installs: parallel staged extraction, system `xz` when present (3x faster than pure Go),
  klauspost gzip, all maintainer scripts and triggers in one sandbox start. Fresh
  python3 (76 packages, cached downloads): 6.2 s → 2.3 s.
- `getod update`: repositories fetched and parsed concurrently; rpm primary.xml and deb
  Packages parsed in chunks on all CPUs (Fedora 4.9 s → 1.9 s).
- Exported commands: no store state read, bwrap probe cached (28 → 16 ms).
- Startup: regular expressions compile on first use.
- Profiling: `GETOD_TRACE=1` (phase timings), `GETOD_CPUPROFILE=file` (pprof).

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
doctor --fix, --color/GETOD_YES, portable bundles). Not yet exercised: host-program and
native paths of history/restore (need GitHub / a host package manager), `docker load` of
images, zsh/fish completion scripts, `bundle --from-store`, Gentoo local packages.

## Open (priority order)
1. Real-hardware testing: Android/Termux phone and an arm64 board.
2. Offline end-to-end CLI tests (fixture repos via httptest).
3. Release pipeline: signature and install.sh (binaries + checksums are done).
4. Restore file ownership after a takeover is undone.
5. Harden proot script runs when getod is real root.
6. Cross-store file dedupe.
7. Gentoo: /var/db/pkg emulation and pkg_postinst phases.
8. Source builds: a per-project override file (extra deps, custom steps), AUR PKGBUILDs.
Ideas are tracked in the "getod — open work and ideas" doc.
