# Insight: what is installed and why

Read-only commands that explain the contents of your stores. None of them
change anything or need the lock, so they are safe to run at any time.

Package arguments accept `source:name` to pick a store (`alpine:jq`); a bare
name searches every store. Virtual names work too: `lpm why so:libonig.so.5`
answers for the package that provides it.

## `lpm why <package>`

The dependency chains from explicitly installed packages down to a package.

```
$ lpm why oniguruma
oniguruma ← jq (explicit)
$ lpm why musl
musl (base system)
musl ← git (explicit)
musl ← jq (explicit)
musl ← busybox ← busybox-binsh (base system)
```

One chain per explicit (or base system) package that needs it, shortest
first; `--all` shows more than ten. A package nothing needs is reported as an
orphan. Dependencies are resolved the same way `lpm autoremove` resolves them.

## `lpm rdeps <package> [--index]`

Installed packages that depend on a package. With `--index`, every package in
the source's repository (newest versions) that depends on it, installed ones
marked:

```
$ lpm rdeps alpine:oniguruma --index
alpine  bat   0.26.1-r0
alpine  jq    1.8.2-r0 [installed]
…
17 packages in alpine depend on oniguruma
```

## `lpm deps <package> [--tree] [--depth N]`

Dependencies from the repository index; the package need not be installed.
Each line shows the package a dependency resolves to and, dimmed, the
dependency as written when it names something else (a library, a virtual
name, alternatives `a | b`):

```
$ lpm deps jq
jq 1.8.2-r0 (alpine)
  musl 1.2.6-r3  so:libc.musl-x86_64.so.1
  oniguruma 6.9.10-r0  so:libonig.so.5
```

The flat list shows direct dependencies; `--depth N` follows them N levels
(`--depth 0`: the whole closure). `--tree` prints a tree; packages already
expanded are marked `(*)`, and `--depth` cuts the tree (`…` marks the cut).

## `lpm graph <package | source> [-o file.dot]`

A Graphviz graph of an installed package's dependency closure, or of a whole
store when given a source name. Explicit packages are drawn bold.

```
lpm graph jq | dot -Tsvg > jq.svg
lpm graph alpine -o alpine.dot
```

## `lpm compare <name>`

The newest version of a package in every synced source and on the host
(from the native package manager's metadata), with installed versions:

```
$ lpm compare jq
SOURCE      VERSION           INSTALLED
arch        1.8.2-1
debian      1.7.1-6+deb13u4
alpine      1.8.2-r0          1.8.2-r0
host (apt)  1.8.1-4ubuntu2.1  yes
```

`-s source` restricts the sources (`-s native` for the host only).

## `lpm leaves` / `lpm orphans`

`leaves`: explicitly installed packages no other installed package depends on
(the "top" of each store). `orphans`: dependencies no explicit package needs
any more — exactly what `lpm autoremove` would remove. Both take store names or
`-s source`.

## `lpm du [source...] [--top N]`

Disk use of each store (allocated blocks, symbolic links not followed, hard
links counted once, also across stores: a file `lpm dedupe` shared counts in the
first store only) and the N biggest packages (default 10; `--top 0` hides them).
A package's size is the sum of the files it installed.

## `lpm dedupe [source...] [-n] [--no-hardlinks] [--min-size BYTES]`

Stores identical files of different stores (or of packages within one) once.
Only files packages installed under `usr/`, `bin/`, `sbin/`, `lib*/` and `opt/`
with the same content, mode and owner are candidates; configuration files and
setuid/setgid programs are never touched, nor files under 4 KiB (`--min-size`).

On filesystems with reflinks (btrfs, XFS, bcachefs) duplicates become
copy-on-write clones: every store keeps its own file. Elsewhere they become hard
links to one file whose write permission is removed; lpm never writes into an
installed file (upgrades put a new file in its place), so an upgrade in one store
leaves the others alone. `--no-hardlinks` uses reflinks only; `-n` shows what
would be saved.

## `lpm stats`

Counts of stores, packages (explicit / dependencies), host programs, exported
commands and native installs; disk use of the data and cache directories; and
per source: packages, store size, index size and when the index was last
updated.

## `lpm diff <source> <generation> [generation]`

Packages added (`+`), removed (`-`) and changed (`~`) between two generations
of a store (see `lpm generations <source>`). The second generation defaults to
the current state; `current` names it explicitly.

```
$ lpm diff alpine 1
alpine: generation 1 → current (3)
+ less 702-r0 (explicit)
+ libncursesw 6.6_p20260516-r0
- jq 1.8.2-r0
2 added, 1 removed, 0 changed
```

## `lpm man [section] <command | package>`

Shows a man page shipped inside a store. An exported command's own store is
searched first, then every store; given a package name without a page of that
name, the package's first page is shown. Compressed pages (gz, bz2, xz, zstd),
`.so` includes and symbolic links inside the store are handled. The page is
rendered with the host's `man -l`; without `man`, the raw page goes to
`$PAGER` (on a terminal) or stdout. `-w` prints the page's path instead.

Alpine and some other distributions ship man pages in separate packages
(`alpine:jq-doc`).
