# AUR, Flatpak and AppImage

Three more places software can come from, next to distribution repositories
and GitHub releases. All of them work with `install`, `remove`, `upgrade`,
`outdated`, `info`, `search`, `list`, `history`, `freeze`/`restore`.

| Spec | What getod does | Where it lives |
|---|---|---|
| `aur:<pkg>` | builds the PKGBUILD with makepkg inside an Arch store, installs the result into it | the Arch store |
| `flatpak:<app>` | installs with flatpak into the user installation | flatpak's user directory |
| `appimage:<app>` | finds the app in the AppImageHub catalog, downloads its AppImage from GitHub | `programs/appimage/…` |
| `./File.AppImage` | installs a local AppImage | `programs/appimage/…` |

## AUR

```
getod install aur:pfetch            build and install (dependencies from the AUR are built first)
getod install aur:octopi --review   print every PKGBUILD before anything runs
getod search --aur fetch            search (exact name first, then by votes)
getod info aur:paru                 maintainer, votes, out-of-date flag, dependencies
getod aur pkgbuild yay              read a PKGBUILD
getod remove aur:pfetch             (same as getod remove arch:pfetch)
```

- Dependencies are resolved like an AUR helper does: whatever the Arch
  repositories (or the store) satisfy comes from there, the rest is looked
  up in the AUR, by name and then by `provides`, recursively. Package bases
  are built dependencies first; a dependency cycle or a dependency found
  nowhere stops before anything is built.
- The build runs `makepkg --nodeps` in the store's sandbox (no host files,
  no home directory, network allowed for sources). `base-devel` and the
  build dependencies are installed into the store as dependencies;
  `getod autoremove -s arch` removes them when you no longer build.
- Sources are verified against the PKGBUILD's checksums. PGP signatures of
  sources are not checked (`--skippgpcheck`): there is no keyring to trust.
  AUR packages are user-submitted; use `--review` for anything you do not
  know.
- Tests are skipped unless `--check`. Debug packages are never built.
- `getod upgrade` asks the AUR (one request) for newer versions of everything
  getod built and rebuilds those, keeping whether each was explicit; held
  packages stay. `--no-aur` skips this. `getod outdated` lists them.
- `getod freeze` marks AUR packages and `getod restore` rebuilds them (the AUR
  only has the newest version).
- The Arch source used is the one earlier AUR packages went to, else the
  first enabled Arch source; `--in <source>` picks another pacman source.

## Flatpak

```
getod install flatpak:gimp                 by name (or ID: flatpak:org.gimp.GIMP)
getod install flatpak:nvim --as nvim-fp    export under another command name
getod search --flatpak inkscape
getod info flatpak:org.inkscape.Inkscape
getod remove flatpak:gimp                  also removes runtimes nothing needs any more
getod upgrade                              updates every app and runtime (flatpak update)
getod flatpak <args>                       the flatpak getod uses, for anything else
```

- Apps come from Flathub (added to the user installation when missing).
  Names are resolved through flatpak's search data, refreshed once a day; an
  ambiguous name lists the candidates with their IDs.
- Each app gets a command (the last part of its ID, lower-cased: `gimp`,
  `nvim`) and its desktop entry and icon.
- **The host's flatpak is used when there is one.** Otherwise getod installs
  flatpak into a store (Arch preferred, it asks first) and runs it directly
  on the host, using the host's bubblewrap for the app sandbox. Flatpak
  cannot run inside getod's own sandbox: hosts that restrict user namespaces
  (Ubuntu 24.04+ with AppArmor's bwrap profile) forbid a sandbox inside a
  sandbox. Without a working host bubblewrap, `getod install native:flatpak`
  is the way.
- Everything goes into the normal user installation
  (`~/.local/share/flatpak`), so a flatpak installed later on the host, or a
  software center, sees the same apps.
- Command shims and desktop entries call a small wrapper script
  (`<data>/flatpak-getod/flatpak`), not getod, so starting an app costs nothing
  extra.

## AppImage

```
getod install appimage:neovim              from the AppImageHub catalog
getod install github:owner/repo            uses the AppImage when a release has no plain binary
getod install ./Obsidian-1.5.3.AppImage    a local file (command: obsidian)
getod install appimage:neovim --extract    unpack instead of keeping one file
getod search --appimage editor
```

- An AppImage is kept as one file and mounted with FUSE when run — if FUSE
  works here: `/dev/fuse` and `fusermount` exist, and the classic runtime
  (dynamically linked) also needs the host's `libfuse.so.2`; the newer
  static runtime does not. Otherwise getod unpacks it once (`--appimage-extract`,
  no FUSE needed) and runs `AppRun` directly, which also starts faster.
  `--extract` / `--no-extract` override the choice.
- The command name comes from the AppImage's desktop entry (`nvim`, not
  `neovim`); its desktop entry and largest icon are exported.
- `getod upgrade` / `outdated` follow the GitHub releases of catalog and
  `github:` AppImages; local files are not updated.
