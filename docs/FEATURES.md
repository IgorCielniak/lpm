# 50 features for lpm (experimental branch)

Grouped into five slices that touch mostly separate files. Status: all 50 implemented on
`experimental` (2026-12-02); user documentation for each slice is in `docs/features/`.

## 1. Insight: what is installed and why (`internal/cli/insight.go`)

1. `lpm why <pkg>` — the dependency chain from an explicitly installed package down to `pkg`.
2. `lpm rdeps <pkg> [--index]` — installed packages that depend on `pkg`; `--index` searches
   the whole repository.
3. `lpm deps <pkg> [--tree] [--depth N]` — dependencies from the index, flat or as a tree.
4. `lpm graph <pkg|source> [-o file.dot]` — Graphviz dependency graph.
5. `lpm compare <name>` — the package's version in every source (and the host) side by side.
6. `lpm leaves` / `lpm orphans` — explicit packages nothing depends on / dependencies nothing
   needs any more.
7. `lpm du [source]` — disk usage per store and its biggest packages.
8. `lpm stats` — stores, packages, programs, disk use, cache size, index ages.
9. `lpm diff <source> <genA> [genB]` — what changed between two generations.
10. `lpm man <command|pkg>` — open a man page shipped inside a store.

## 2. History and reproducibility (`internal/cli/history.go`, `internal/cli/lock.go`)

11. Transaction log: every install / remove / upgrade / rollback / build appended to
    `history.jsonl` (from the store transaction events).
12. `lpm history [--limit N] [--json]` — show it.
13. `lpm undo` — revert the last transaction (roll its store back one generation).
14. `lpm verify [source:pkg]` — check installed files are present and of the right type.
15. `lpm check [source]` — dependency consistency: missing dependencies, broken providers.
16. `lpm freeze [-o lpm.lock]` — lockfile of installed packages (dependencies marked), versions and programs.
17. `lpm restore <lockfile>` — install exactly that set (exact versions where still available).
18. `lpm gc [--keep N]` — prune old generations and cached packages nothing refers to.
19. `lpm mark <pkg> --explicit|--dep` — change why a package is installed.
20. `lpm reinstall <pkg>` — extract the same version again.

## 3. Configuration and sources (`internal/cli/configcmd.go`)

21. `lpm config list|get|set|unset <key> [value]` — edit settings without opening the file.
22. `lpm source add <name> --from <source> [--suite S] | --backend B --url U …` — add
    sources (e.g. Debian bookworm next to trixie) from the command line.
23. `lpm source remove|enable|disable|priority <name> [n]`.
24. `lpm mirrors <source> [--rank]` — measure mirror latency, optionally reorder by it.
25. `lpm prefer <pkg> <source>` / `lpm prefer --clear <pkg>` — per-package source pinning used
    when routing.
26. `auto_update_age` setting — refresh indexes older than this before install/upgrade.
27. `--offline` — never touch the network; use cached indexes and packages only.
28. Network settings: `proxy`, `timeout`, `retries` honored by every download.
29. `lpm alias <name> <source:command>` / `lpm unalias <name>` — export a command under
    another name (two pythons side by side).
30. Plugins: an unknown subcommand `lpm foo` runs `lpm-foo` from PATH (git style).

## 4. Install workflows (`internal/cli/workflows.go`)

31. `lpm download <pkg...> [-d dir] [--deps]` — just fetch the package files.
32. `lpm install ./file.{deb,rpm,apk,pkg.tar.zst,xbps}` — local package files into the
    matching store, dependencies from the index.
33. `lpm extract <pkg> <dir> [--deps]` — unpack packages into a directory, no store.
34. `lpm try <pkg> [-- command args]` — throwaway store: install, run, delete.
35. `lpm x <command> [args]` — find the package that provides a command and run it without
    installing it permanently (`--keep` installs).
36. `lpm image <source> -o image.tar` — a store as a `docker load`/`podman load` image.
37. "Did you mean …?" suggestions for unknown package names.
38. `lpm downgrade <pkg> [--to version]` — pick an older version from the index or cache.
39. `upgrade --download-only` (install already has it).
40. Plans show the disk usage change (installed size delta) next to the download size.

## 5. Integration, security and output (`internal/cli/integrate.go`, `internal/sbom`, `internal/osv`)

41. `--json` for `list`, `info`, `search`, `outdated`.
42. `lpm sbom [source] [--format spdx|cyclonedx]` — software bill of materials.
43. `lpm audit [source]` — known vulnerabilities from OSV.dev (Debian, Ubuntu, Alpine, …).
44. `lpm licenses [source]` — licenses of installed packages.
45. User hooks: executables in `<config>/hooks/pre-transaction.d` and `post-transaction.d`
    get the transaction as JSON on stdin (a failing pre hook aborts).
46. `lpm autoupdate enable|disable|status` — systemd user timer running `lpm update` daily.
47. Dynamic shell completion of package names (`lpm __complete`).
48. `lpm doctor --fix` — repair PATH/rc setup, dangling shims, stale locks.
49. `--color=auto|always|never` (and `NO_COLOR`), `LPM_YES=1` for unattended use.
50. `lpm bundle <pkg> -o app.tar.gz` — portable bundle (store closure + lpm + launcher).
