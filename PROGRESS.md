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

## In progress / next
See the checklist at the end of this file (kept current).
