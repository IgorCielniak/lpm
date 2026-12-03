# Writing a backend

A backend teaches getod one repository/package format. It lives in
`internal/backend/<name>/`, registers itself in `init`, and is imported by
`internal/backend/all`.

```go
type Backend interface {
    Name() string
    Sync(ctx context.Context, env *backend.Env, src *config.Source) (*pkg.Index, error)
    Extract(env *backend.Env, src *config.Source, p *pkg.Package, file, root string) (*backend.Extracted, error)
    BaseSet(src *config.Source) []string
}
```

## Sync

1. Build metadata URLs from `src.BaseURLs()` (primary URL first, then mirrors) and
   `src.Expand(tmpl, repo)` (substitutes `{arch}`, `{suite}`, `{repo}`).
2. Download every metadata file with `env.FetchMeta(ctx, urls, dest, fetch.Opts{…})`,
   storing it at `backend.HTTPCache(env.Paths, src.Name, name)`:
   - `Conditional: true` for files that are not covered by a checksum (ETag/Last-Modified).
   - `Checksum: "sha256:…"` for files whose hash comes from already-verified metadata.
3. If `env.Unchanged()` return `nil, backend.ErrUnchanged` — the cached index is reused.
4. Verify signatures (`verify.ClearSigned`, `verify.Detached`, `verify.AlpineSig`) unless
   `src.Verify` says otherwise; on failure delete the `.meta` sidecar so the next sync
   re-downloads.
5. Parse into `[]*pkg.Package`. For every package set `Name`, `Version` (in the
   ecosystem's own syntax), `Arch`, `Source`, `Repo`, `BaseURL` + `Filename` (download URL
   is `BaseURL/Filename`), `Checksum`, `Size`, and dependency data:
   - `Depends []pkg.Dep` — each `Dep` is a list of alternatives (`version.Constraint`).
   - `Provides`, `Conflicts`, `Replaces` — `version.Constraint` lists. Unversioned provides
     only satisfy unversioned dependencies.
   - `Files` — optional; absolute paths here also satisfy file dependencies (`/bin/sh`).
   - `Essential`, `Section`, `Origin` (source package) when available.
6. Version comparison is chosen by backend name in `version.ForBackend`; add a scheme
   there if the format compares versions differently.

## Extract

Unpack the downloaded file into `root` with an `archive.Extractor{Root: root}`. Use
`Map` to drop metadata members, `Capture` to read small members (scripts, manifests)
into memory instead of writing them. Return the extractor's `Entries`, the maintainer
scripts as `backend.Script{Phase, Body, Args}` (phases: `pre-install`, `post-install`,
`pre-upgrade`, `post-upgrade`, `pre-remove`, `post-remove`) and the package's config files.

Never write outside `root` yourself — the extractor resolves every path inside the root,
including absolute symlinks.

## BaseSet

Packages that make a store usable on their own: libc, a shell, coreutils, CA
certificates and the filesystem layout package. Names missing from the index are skipped.

## Tests

- Unit tests with small inline fixtures for the parsers (see the existing `*_test.go`).
- Add the source to `internal/livetest` and run `make live`.
