# History and reproducibility

## Transaction log

Every store transaction (install, upgrade, remove, rollback, undo, repair,
reinstall, source build) is appended as one JSON line to `history.jsonl` in the
getod data directory (`~/.local/share/getod`, `/var/lib/getod` as root, `$GETOD_ROOT/data`).
Host programs (`github:owner/repo` release binaries) and packages getod installed or
removed through the native package manager are recorded too, under the pseudo
stores `program` and `native`.

Each line holds the store, the operation, the changed packages (`name`, `from`,
`to`), the store generation afterwards, start and end time, the error if the
transaction failed, and the getod command line. An entry's ID is its line number.

```
getod history                 # newest first, 25 entries
getod history --limit 0       # everything
getod history -s alpine       # one store (comma list allowed)
getod history 12              # one entry in full, with versions and command
getod history --json          # machine-readable
```

Changes read `+new`, `-removed`, `name 1.0→1.1`, `~reinstalled`; failed
transactions are marked `✗ failed`, reverted ones `(undone)`.

## Undo

```
getod undo [-s source] [-n] [-y] [--no-scripts]
```

Reverts the most recent store transaction by returning its store to the generation
before it, re-extracting packages from the download cache (like `getod rollback`).
Running `undo` again walks further back: undos and transactions already undone are
skipped, as are failed transactions and those that changed no versions (repair,
reinstall). Host programs and native packages are not reverted.

Undo refuses, saying why, when the generation snapshot was pruned (`getod gc`), the
package files are no longer cached (`getod clean`), the transaction created the store
(use `getod destroy`), or the store changed without being recorded.

## Verify and check

```
getod verify [source | source:pkg | pkg]...    # all stores without arguments
getod check [source...]
```

`verify` checks that every file and directory recorded for the packages exists in
the store with the right type (usr-merge symlinks are followed). Symlinks whose
target is missing inside the store are counted as warnings (`-v` lists them);
targets in `/proc`, `/dev`, `/sys`, `/run` and `/tmp` are not judged. Missing files
make it exit 1 and suggest `getod reinstall …` (or `getod repair SOURCE`).

`check` verifies dependency consistency: every installed package's dependencies
must be satisfied by installed packages — by name and version constraint, by
alternatives, by virtual provides or, for file dependencies such as `/bin/sh`, by
the file existing in the store. Installed packages that conflict with each other
are reported too. Exit 1 on problems.

## Lockfiles

```
getod freeze [-o getod.lock] [-s source]     # stdout without -o
getod restore getod.lock [-n] [-y]
```

The lockfile is JSON:

```json
{
  "format": 1,
  "getod": "0.1.0",
  "arch": "x86_64",
  "created": "2026-12-02T21:30:41Z",
  "stores": [
    {"source": "alpine", "backend": "apk", "flavor": "alpine", "suite": "latest-stable",
     "packages": [{"name": "jq", "version": "1.8.2-r0"},
                  {"name": "github:owner/tool", "version": "v1.2", "built": true}]}
  ],
  "programs": [{"key": "github:BurntSushi/ripgrep", "version": "14.1.1"}],
  "holds": {"alpine:jq": "1.8.2-r0"}
}
```

Only explicitly installed packages are listed; dependencies are resolved again on
restore. With `-s`, programs and the holds of other stores are left out.

`restore` installs every listed package at its locked version (`source:name=version`,
downgrades allowed) through the normal install path, so you see one plan and
confirm once. When the repository no longer carries that version, the newest is
installed with a warning; packages gone altogether, unknown sources and backend
mismatches are reported at the end (exit 1). Programs are reinstalled at their
locked release tag, source builds are rebuilt at their tag or commit, and holds are
set again. Packages already installed explicitly at the locked version are skipped;
installed packages not in the lockfile are left alone.

## Garbage collection

```
getod gc [--keep N] [-s source] [-n]
```

Keeps the newest N generation snapshots per store (default 10; the current one
always) and deletes cached package files that neither the current state nor a kept
generation refers to, plus downloads of host programs no longer installed. `-n`
shows what would be freed (`-v` lists the files). Rollback and undo work as far back
as the kept generations. `getod clean` still deletes the whole cache.

## Marking and reinstalling

```
getod mark <pkg...> --explicit|--dep
getod reinstall <pkg...> [--no-scripts] [-n] [-y]
```

`mark --explicit` makes a dependency a package you asked for (autoremove keeps it,
`freeze` lists it); `mark --dep` turns it into a dependency that `getod autoremove`
deletes once nothing needs it.

`reinstall` extracts the named packages again at their installed version, from the
cache or downloaded again, and runs maintainer scripts as for an upgrade to the same
version. Config files you modified are kept (the packaged copy is saved as
`.getodnew`). Source builds are rebuilt with `getod build` instead.

`getod generations` lost its `history` alias to the new command (its short alias is
now `gens`).
