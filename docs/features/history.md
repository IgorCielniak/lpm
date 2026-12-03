# History and reproducibility

## Transaction log

Every store transaction (install, upgrade, remove, rollback, undo, repair,
reinstall, source build) is appended as one JSON line to `history.jsonl` in the
lpm data directory (`~/.local/share/lpm`, `/var/lib/lpm` as root, `$LPM_ROOT/data`).
Host programs (`github:owner/repo` release binaries) and packages lpm installed or
removed through the native package manager are recorded too, under the pseudo
stores `program` and `native`.

Each line holds the store, the operation, the changed packages (`name`, `from`,
`to`), the store generation afterwards, start and end time, the error if the
transaction failed, and the lpm command line. An entry's ID is its line number.

```
lpm history                 # newest first, 25 entries
lpm history --limit 0       # everything
lpm history -s alpine       # one store (comma list allowed)
lpm history 12              # one entry in full, with versions and command
lpm history --json          # machine-readable
```

Changes read `+new`, `-removed`, `name 1.0→1.1`, `~reinstalled`; failed
transactions are marked `✗ failed`, reverted ones `(undone)`.

## Undo

```
lpm undo [-s source] [-n] [-y] [--no-scripts]
```

Reverts the most recent store transaction by returning its store to the generation
before it, re-extracting packages from the download cache (like `lpm rollback`).
Running `undo` again walks further back: undos and transactions already undone are
skipped, as are failed transactions and those that changed no versions (repair,
reinstall). Host programs and native packages are not reverted.

Undo refuses, saying why, when the generation snapshot was pruned (`lpm gc`), the
package files are no longer cached (`lpm clean`), the transaction created the store
(use `lpm destroy`), or the store changed without being recorded.

## Verify and check

```
lpm verify [source | source:pkg | pkg]...    # all stores without arguments
lpm check [source...]
```

`verify` checks that every file and directory recorded for the packages exists in
the store with the right type (usr-merge symlinks are followed). Symlinks whose
target is missing inside the store are counted as warnings (`-v` lists them);
targets in `/proc`, `/dev`, `/sys`, `/run` and `/tmp` are not judged. Missing files
make it exit 1 and suggest `lpm reinstall …` (or `lpm repair SOURCE`).

`check` verifies dependency consistency: every installed package's dependencies
must be satisfied by installed packages — by name and version constraint, by
alternatives, by virtual provides or, for file dependencies such as `/bin/sh`, by
the file existing in the store. Installed packages that conflict with each other
are reported too. Exit 1 on problems.

## Lockfiles

```
lpm freeze [-o lpm.lock] [-s source]     # stdout without -o
lpm restore lpm.lock [-n] [-y]
```

The lockfile is JSON:

```json
{
  "format": 2,
  "lpm": "0.1.0",
  "arch": "x86_64",
  "created": "2026-12-02T21:30:41Z",
  "stores": [
    {"source": "alpine", "backend": "apk", "flavor": "alpine", "suite": "latest-stable",
     "packages": [{"name": "jq", "version": "1.8.2-r0"},
                  {"name": "oniguruma", "version": "6.9.10-r0", "dep": true},
                  {"name": "github:owner/tool", "version": "v1.2", "built": true}]}
  ],
  "programs": [{"key": "github:BurntSushi/ripgrep", "version": "14.1.1"}],
  "holds": {"alpine:jq": "1.8.2-r0"}
}
```

Every installed package is listed; dependencies carry `"dep": true`, so a restore
reproduces the whole set at the frozen versions, and they stay dependencies (removed
by `lpm autoremove` once nothing needs them). Format 1 files (lpm ≤ 0.4, explicit
packages only) are still read; their dependencies are resolved again. With `-s`,
programs and the holds of other stores are left out.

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
lpm gc [--keep N] [-s source] [-n]
```

Keeps the newest N generation snapshots per store (default 10; the current one
always) and deletes cached package files that neither the current state nor a kept
generation refers to, plus downloads of host programs no longer installed. `-n`
shows what would be freed (`-v` lists the files). Rollback and undo work as far back
as the kept generations. `lpm clean` still deletes the whole cache.

## Marking and reinstalling

```
lpm mark <pkg...> --explicit|--dep
lpm reinstall <pkg...> [--no-scripts] [-n] [-y]
```

`mark --explicit` makes a dependency a package you asked for (autoremove keeps it); `mark --dep` turns it into a dependency that `lpm autoremove`
deletes once nothing needs it.

`reinstall` extracts the named packages again at their installed version, from the
cache or downloaded again, and runs maintainer scripts as for an upgrade to the same
version. Config files you modified are kept (the packaged copy is saved as
`.lpmnew`). Source builds are rebuilt with `lpm build` instead.

`lpm generations` lost its `history` alias to the new command (its short alias is
now `gens`).
