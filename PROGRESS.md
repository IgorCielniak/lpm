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

## Open (priority order)
1. Real-hardware testing: Android/Termux phone and an arm64 board.
2. Offline end-to-end CLI tests (fixture repos via httptest).
3. Release pipeline: binaries, checksums, signature, install.sh.
4. Format-correct upgrade arguments for maintainer scripts.
5. Downgrade protection for unsigned Arch/Void databases.
6. `lpm remove` should require `native:`/--native for host packages.
7. Harden proot script runs when lpm is real root.
8. Restore file ownership after a takeover is undone.
9. Resolve arch-specific source URLs at run time (portable config).
10. Self-locating shims; 11. leaner full indexes; 12. cross-store file dedupe.
Ideas (command-not-found hook, lpm outdated, holds, lockfile, AUR, Flatpak/AppImage, TUI, qemu for
x86 apps on ARM, more sources, …) are tracked in the "lpm — open work and ideas" doc.
