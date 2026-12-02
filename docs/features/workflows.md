# Install workflows

Commands for getting packages without a full install, trying them out, and
moving between versions.

## Download package files

```sh
lpm download htop debian:hello          # into the current directory
lpm download alpine:htop --deps -d pkgs # with every dependency
```

Files are fetched into lpm's package cache (checksums and, for strict sources,
signatures are verified as for an install) and hard-linked or copied into
`-d dir`. `--deps` adds the dependency closure of the requested packages, as an
empty store would resolve it, without the store's base set. One path per file
is printed on stdout.

## Install a package file

```sh
lpm install ./hello_2.10-5_amd64.deb
lpm install ~/Downloads/tool-1.0-1-x86_64.pkg.tar.zst -s arch
```

An argument that contains `/`, or ends in `.deb`, `.rpm`, `.apk`, `.xbps`,
`.pkg.tar.*` or `.gpkg.tar`, and exists on disk is a local package file. lpm
detects the format from the file's contents, picks the highest-priority synced
source with that format (or the one given with `-s`), reads the package's own
metadata (name, version, dependencies, provides, conflicts) and resolves its
dependencies from that source's index. The package is installed as explicitly
requested and its commands are exported as usual.

Signature verification does not apply to local files: lpm installs what you
give it. Dependencies from the repository are still verified. A copy of the
file is kept in the package cache (as `local-<file name>`) so that `lpm repair`
and rollbacks can re-install it.

## Extract packages into a directory

```sh
lpm extract busybox ./bb
lpm extract alpine:htop --deps ./htop-root
lpm extract ./foo.deb ./foo
```

Unpacks packages into a plain directory, without a store and without running
maintainer scripts. The last argument is the directory; it must be empty
unless `--force` is given.

## Try a package without installing it

```sh
lpm try cowsay -- cowsay hello
lpm try alpine:htop                   # runs htop
lpm try -s alpine python3             # several commands: opens a shell
```

`try` installs the packages into a throwaway store, runs the command after
`--` (by default the package's own command, or a shell inside the store when
there is no single one), and deletes the store when the command exits, also on
Ctrl-C, SIGTERM or a closed terminal. Package files stay in the cache, so
trying again is fast. A store left behind by a killed lpm is removed by the
next `try`. All packages of one `try` come from one source.

## Run a command without installing it

```sh
lpm x rg --version          # finds ripgrep, runs it once
lpm x -y -s alpine jq .     # no prompt, only alpine
lpm x --keep fd             # install for good, then run
```

`lpm x` looks the command up in the command index of every source (highest
priority first; `lpm update --files` gives complete indexes), asks for
confirmation (`-y` skips it), then runs it like `lpm try`. Commands that are
already installed run directly. Options go before the command; everything
after it is passed on. (`x` used to be an alias of `run`; use `lpm run` for
commands of installed packages.)

## Container images

```sh
lpm image alpine -o tools.tar --tag tools:1 --cmd "htop"
docker load -i tools.tar      # or: podman load -i tools.tar
docker run -it --rm tools:1
```

Writes the store's root filesystem as a one-layer image, in the format
`docker save` produces (an OCI image layout plus Docker's `manifest.json`).
Symlinks, hard links and permission bits are kept; files are owned by root.
lpm's own runtime files (the copied `/etc/resolv.conf` and `/etc/hosts`,
`/var/lib/lpm`, the contents of `/tmp`, `/var/tmp` and `/run`) are left out.
The tag defaults to `lpm-<source>:latest`, the command to the store's shell.

## Downgrade

```sh
lpm downgrade htop                 # choose from a list
lpm downgrade alpine:htop --to 3.5.2-r0 -y
```

Lists the older versions of an installed package that the source's index
offers, plus package files of that name in the cache the index no longer lists,
and installs the chosen one (dependencies follow as needed). Whether the
package was explicitly installed is kept. Afterwards `lpm hold <pkg>` keeps
`lpm upgrade` from moving it forward again.

## Download upgrades ahead of time

```sh
lpm upgrade --download-only    # fetch now
lpm upgrade                    # install later, from the cache
```

Only stores are prefetched; programs and the host system are left alone.

## Disk usage in plans

Install, upgrade, downgrade and remove plans show how the installed size
changes next to the download size:

```
Total download: 1.4 MiB  ·  disk: +2.6 MiB
```

Sizes come from the repository metadata (Gentoo binhosts do not publish them).

## "Did you mean"

When `install` or `info` cannot find a name, lpm suggests up to three close
names (edit distance with transpositions, case-insensitive):

```
error: package "htpo" not found; did you mean htop or htp? (try `lpm search htpo` …)
```
