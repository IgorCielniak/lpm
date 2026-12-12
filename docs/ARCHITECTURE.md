# Architecture

```
cmd/lpm                  main → cli.Main
internal/cli             core commands, registry, dry-run rule, extension points (extend.go)
internal/cli/kernelcmd   lpm kernel
internal/cli/hostcmd     hosts without a package manager: opt, recipes, sys, blfs, lfs, gentoo, LFS builds
internal/sysstore        system packages in /usr, /etc, /var: manifests, transactions, undo, adopt
internal/optstore        /opt/NAME/VERSION layout, links into /usr/local and system directories, libraries
internal/recipe          recipe.toml: sources, verification, release sources, edits lpm makes
internal/blfs            the BLFS and LFS books: packages, downloads, steps
internal/kernel          kernel.org releases, configuration, GRUB entries
internal/fsx             small file helpers shared by the command packages
internal/config          lpm.toml (TOML subset), default sources per arch, XDG/root/Termux paths
internal/arch            host arch detection and per-ecosystem arch names
internal/fetch           HTTP: cache, conditional GET, retries, mirrors, parallel jobs, progress, Android DNS
internal/verify          hashes, OpenPGP (clearsigned/detached), Alpine RSA, embedded keyrings
internal/version         dpkg / rpm / alpm / apk / xbps version comparison, constraints
internal/pkg             ecosystem-neutral Package / Index / Summary
internal/backend         Backend interface + registry; apk deb pacman rpm xbps gentoo implementations,
                         optional PackageVerifier (signatures) and FileLister (file lists)
internal/forge           GitHub/GitLab/Codeberg: repo info, languages, releases, asset choice, search
internal/build           build-system/language detection, pkg-config scanning, toolchain mapping
internal/hostindex       reads the host package manager's own metadata for merged search
internal/archive         decompression (gz xz zst bz2), ar, cpio, root-confined tar extraction
internal/solver          backtracking dependency resolver, reverse deps, reachability
internal/store           per-source rootfs: install/upgrade/remove, scripts, triggers, conffiles,
                         generations, distro package-DB emulation, sysusers
internal/runtime         bwrap / proot / direct launchers, ELF interpreter lookup, library paths
internal/export          exports in shim / symlink / alias mode, .desktop entries, icons, shell hooks
internal/native          host package manager detection and drivers (13 managers), escalation
internal/route           native-vs-store routing rules, cross-distro package name mapping
internal/db              JSON state files with atomic writes, flock-based global lock
internal/ui              colours, prompts, tables
```

## Data flow of `lpm install foo`

1. **Parse specs** (`cli/install.go`): `source:name<op>version`.
2. **Route** each spec:
   - `native:` / `--native` → native manager.
   - `route.Classify(name)` matches system-package patterns → native (when `native_fallback`).
   - `prefer_native` and the native manager has the name → native.
   - Otherwise `locate` picks the highest-priority installable source whose *summary index*
     has the name (falling back to providers in full indexes), then re-classifies with
     the package metadata (file lists, section).
   - Native names are mapped with `route.Candidates` and checked with the manager's own
     query command.
3. **Plan** per store: `store.PlanInstall` adds the base set on first use (plus Debian's
   essential packages) and calls `solver.Resolve` against that source's index.
4. **Confirm**, then for each store `store.Apply`:
   download in parallel (checksums verified while caching) → journal → prepare root
   (usr-merge links) → for each package in dependency order: extract (`archive.Extractor`
   never writes outside the root, re-roots absolute symlinks), record files and
   directories, transfer ownership of shared files, delete files dropped by an upgrade,
   preserve modified conffiles → write host files, accounts, `/bin/sh`, sysusers →
   write the distribution's package DB → run post-install scripts in a fake-root sandbox →
   triggers → bump generation, snapshot state.
5. **Export** shims/desktop files for explicitly requested packages (and same-origin
   packages, e.g. `python3` → `python3-minimal`'s binary).
6. **Native** installs run last, through the escalator, and are recorded in `db.json`.

## Indexes

`lpm update` runs each backend's `Sync`, which downloads and verifies metadata
(`Env.FetchMeta` records whether anything changed) and parses it into a `pkg.Index`.
Two files are cached per source:

- `<source>.gob` — the full index (dependencies, provides, file lists…).
- `<source>.sum` — names, newest versions and descriptions; used by `search`, `info` and
  `install` to find candidate sources without decoding full indexes.

When nothing changed upstream, parsing is skipped (`backend.ErrUnchanged`).

## Stores

`stores/<source>/state.json` holds the installed packages with their metadata, file and
directory lists, conffile hashes and maintainer scripts. `generations/N.json` snapshots it
after every transaction. `runtime/` holds the merged passwd/group bound at run time.
A non-nil `pending` journal marks an interrupted transaction; the next transaction
re-installs whatever was not recorded.

Gentoo has no maintainer scripts in its packages: the gentoo backend writes each package's
`/var/db/pkg/CATEGORY/PF` (its metadata, `CONTENTS`, `COUNTER`) as files of the package,
and turns the ebuild's pkg_postinst/pkg_prerm/pkg_postrm into bash scripts that define a
small portage emulation, source the saved build environment and call the phase
(internal/backend/gentoo/vdb.go). pkg_preinst runs in the post-install script just
before pkg_postinst (an image of the package's files, made from CONTENTS, stands in for
${ED}); pkg_config is kept as a "config" script for `lpm reconfigure`.

A backend whose parsing changes so that cached indexes are wrong implements
`backend.Revisioned`; `lpm update` re-parses an index stored with an older revision even
when the repository did not change.

## GitHub and source builds

`cli/forge.go`: a forge spec resolves to a release (`forge.LatestRelease`). If
`forge.PickAsset` finds an asset for this OS/arch/libc, it is downloaded (checksum when
published), unpacked under `<home>/programs`, its ELF executables are checked against the
host (machine type, interpreter present) and exported as *programs* (`db.Program`) that run
directly on the host. Otherwise the source is fetched (tarball, or `git clone --recursive`
in the store when submodules exist), `build.Detect` produces a plan, the toolchain and
resolved libraries are installed into the build store, the plan's steps run in the store
sandbox with `DESTDIR`, and `store.InstallTree` records the staged tree as a package
(section `lpm-build`).

## Command packages and extension points

`internal/cli` is the core: `App`, the command registry (`cli.Register`), option parsing, the dry-run rule
(every command declares `Dry`/`DrySub`/`DryFor`; one that declares nothing refuses `-n`), and the
universal commands (stores, programs, AUR, Flatpak, AppImage). Command packages register their commands
and hook into the core from their `init` functions (`internal/cli/extend.go`):

- `RegisterUpgradeStep`: a part of `lpm upgrade` (the /opt and system builds, kernels);
- `RegisterDoctorCheck`: lines of `lpm doctor`;
- `RegisterSourceHost`: a build spec whose sources lpm fetches itself (`recipe:`, `gentoo:`);
- `RegisterNativeBuilder`: `lpm build --native` on a host it knows (Linux From Scratch);
- `RegisterHostPackages`: package sets outside the stores that `remove`, `hold` and `upgrade NAME` reach
  (`opt:`, `sys:`).

`cmd/lpm` imports the command packages for their registrations:

- `internal/cli/kernelcmd`: `lpm kernel`.
- `internal/cli/hostcmd`: hosts without a package manager. That is `lpm opt`, `recipes`, `blfs`, `lfs`,
  `gentoo`, `sys`, the LFS build pipeline and the overlay installs.

The domain packages under them carry no CLI:

- `internal/sysstore`: system packages, transactions, undo;
- `internal/optstore`: /opt layout and links;
- `internal/recipe`, `internal/blfs` (both books), `internal/kernel`.

These extension points are also where plugins would attach.

## Adding things

- A new distribution with an existing format: add a default in `config/defaults.go`
  (and keys in `verify/keys` if it signs with OpenPGP).
- A new format: see [BACKENDS.md](BACKENDS.md).
- A new native package manager: add an entry to `native.managers` and its os-release IDs
  to `native.idMap`.
