package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/db"
	"github.com/IgorCielniak/lpm/internal/export"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/pkg"
	"github.com/IgorCielniak/lpm/internal/runtime"
	"github.com/IgorCielniak/lpm/internal/solver"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/ui"
	"github.com/IgorCielniak/lpm/internal/version"
)

func init() {
	for _, f := range []string{"d", "dir", "o", "output", "tag", "cmd"} {
		valueFlags[f] = true
	}
	register(&command{name: "download", lock: true, args: "<package...> [-d dir] [--deps] [-s source]",
		help: `Download package files without installing them

Files land in the package cache and are linked (or copied) into -d dir (default:
the current directory). --deps adds every dependency the package needs.`,
		run: cmdDownload})
	register(&command{name: "extract", lock: true, args: "<package|file...> <dir> [--deps] [--force]",
		help: `Unpack packages into a plain directory (no store, no scripts)

  lpm extract busybox ./bb            alpine:busybox's files in ./bb
  lpm extract ./foo.deb ./foo         a package file from disk
The directory must be empty unless --force is given.`,
		run: cmdExtract})
	register(&command{name: "try", args: "<package...> [-s source] [-- command args...]",
		help: `Install packages into a throwaway store, run a command, delete the store

The command defaults to the package's own command (or a shell when it has
several). The store is removed when the command exits, also on Ctrl-C.`,
		run: cmdTry})
	register(&command{name: "x", stop: true, args: "[-y] [--keep] [-s source] <command> [args...]",
		help: `Run a command from whichever package provides it, without installing it

lpm looks the command up in the command index of every source (highest
priority first), installs the package into a throwaway store, runs the
command and deletes the store. --keep installs the package for good.
Options must come before the command.`,
		run: cmdX})
	register(&command{name: "downgrade", lock: true, args: "<package> [--to version] [-y]",
		help: `Replace an installed package with an older version

Older versions come from the source's index and from the package cache.
Without --to you pick one from a list.`,
		run: cmdDowngrade})
}

// ---------------------------------------------------------------- disk usage

// sizeDelta is the change in installed size a plan causes in st: new
// versions add, replaced versions and removed packages subtract.
func sizeDelta(st *store.Store, plan *store.Plan) int64 {
	var d int64
	for _, p := range plan.Install {
		d += p.InstalledSize
		if old := st.State.Packages[p.Name]; old != nil && old.Pkg != nil {
			d -= old.Pkg.InstalledSize
		}
	}
	for _, n := range plan.Remove {
		if old := st.State.Packages[n]; old != nil && old.Pkg != nil {
			d -= old.Pkg.InstalledSize
		}
	}
	return d
}

// signedSize formats a size change as "+1.2 MiB" / "-300 KiB".
func signedSize(d int64) string {
	if d < 0 {
		return "-" + fetch.HumanSize(-d)
	}
	return "+" + fetch.HumanSize(d)
}

// diskNote is appended to download totals: "  ·  disk: +12.0 MiB" ("" when
// nothing changes or the index has no sizes).
func diskNote(d int64) string {
	if d == 0 {
		return ""
	}
	return "  " + ui.Dim("·") + "  disk: " + ui.Bold(signedSize(d))
}

func txsDelta(txs []txn) int64 {
	var d int64
	for _, t := range txs {
		d += sizeDelta(t.st, t.plan)
	}
	return d
}

// ---------------------------------------------------------------- did you mean

// didYouMean returns "; did you mean x, y or z?" for a package name that no
// source has, or "". Only called on the error path: it scans every name.
func (a *App) didYouMean(name string, srcs []*config.Source) string {
	seen := map[string]bool{}
	var names []string
	for _, s := range srcs {
		ix, err := a.Index(s.Name)
		if err != nil {
			continue
		}
		for _, n := range suggestNames(name, ix.EachName, 3) {
			if !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
	}
	return formatSuggestions(rankSuggestions(name, names, 3))
}

// posHint suggests names for the first package argument (info's error).
func (a *App) posHint() string {
	if len(a.Opts.Pos) == 0 {
		return ""
	}
	sp, err := a.spec(a.Opts.Pos[0])
	if err != nil || sp.Source == "native" {
		return ""
	}
	srcs, err := a.syncedSources()
	if err != nil {
		return ""
	}
	if s := a.Cfg.Source(sp.Source); s != nil {
		srcs = []*config.Source{s}
	}
	return a.didYouMean(sp.Name, srcs)
}

// missingHint suggests names for requested specs that ix does not have.
func (a *App) missingHint(ix *pkg.Index, specs []Spec) string {
	for _, sp := range specs {
		if !ix.HasName(sp.Name) && len(ix.Providers(sp.Name)) == 0 {
			return formatSuggestions(suggestNames(sp.Name, ix.EachName, 3))
		}
	}
	return ""
}

func formatSuggestions(l []string) string {
	switch len(l) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("; did you mean %s?", l[0])
	}
	return fmt.Sprintf("; did you mean %s or %s?", strings.Join(l[:len(l)-1], ", "), l[len(l)-1])
}

// suggestNames returns up to max names from each that are within a small
// edit distance of name (case-insensitive), closest first.
func suggestNames(name string, each func(func(name, version, desc string) bool), max int) []string {
	q := strings.ToLower(name)
	maxD := 1
	switch {
	case len(q) > 8:
		maxD = 3
	case len(q) > 4:
		maxD = 2
	}
	type hit struct {
		name string
		d    int
	}
	var best []hit
	row := make([]int, 0, 64)
	var qh [128]int8 // the query's letters, for a cheap lower bound
	for i := 0; i < len(q); i++ {
		if q[i] < 128 && qh[q[i]] < 127 {
			qh[q[i]]++
		}
	}
	each(func(c, _, _ string) bool {
		if c == name || abs(len(c)-len(q)) > maxD {
			return true
		}
		limit := maxD
		if len(best) == max {
			limit = best[len(best)-1].d - 1 // only better hits can enter
		}
		if limit < 0 || letterBound(&qh, len(q), c) > limit {
			return true
		}
		d := osaDistance(q, c, limit, &row)
		if d > limit {
			return true
		}
		h := hit{strings.Clone(c), d}
		i := sort.Search(len(best), func(i int) bool { return best[i].d > d })
		best = append(best, hit{})
		copy(best[i+1:], best[i:])
		best[i] = h
		if len(best) > max {
			best = best[:max]
		}
		return true
	})
	out := make([]string, len(best))
	for i, h := range best {
		out[i] = h.name
	}
	return out
}

// rankSuggestions orders names gathered from several sources by distance.
func rankSuggestions(name string, names []string, max int) []string {
	q := strings.ToLower(name)
	var row []int
	sort.SliceStable(names, func(i, j int) bool {
		return osaDistance(q, names[i], 99, &row) < osaDistance(q, names[j], 99, &row)
	})
	if len(names) > max {
		names = names[:max]
	}
	return names
}

// letterBound is a lower bound of the edit distance between the query
// (letter counts qh, length n) and c: every letter one side has in surplus
// needs an edit (transpositions keep the letters, so the bound holds for OSA).
func letterBound(qh *[128]int8, n int, c string) int {
	h := *qh
	extra := 0
	for i := 0; i < len(c); i++ {
		b := lower(c[i])
		if b < 128 && h[b] > 0 {
			h[b]--
		} else {
			extra++
		}
	}
	missing := n - (len(c) - extra)
	if missing > extra {
		return missing
	}
	return extra
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func lower(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// osaDistance is the optimal-string-alignment (Damerau-Levenshtein with
// adjacent transpositions) distance between a (already lower case) and b,
// compared case-insensitively. It stops early and returns limit+1 once the
// distance must exceed limit. row is scratch space reused between calls.
func osaDistance(a, b string, limit int, row *[]int) int {
	n, m := len(a), len(b)
	if abs(n-m) > limit {
		return limit + 1
	}
	// three rows: prev2, prev, cur
	need := 3 * (m + 1)
	if cap(*row) < need {
		*row = make([]int, need)
	}
	r := (*row)[:need]
	prev2, prev, cur := r[:m+1], r[m+1:2*(m+1)], r[2*(m+1):]
	for j := 0; j <= m; j++ {
		prev[j] = j
	}
	for i := 1; i <= n; i++ {
		cur[0] = i
		rowMin := cur[0]
		for j := 1; j <= m; j++ {
			cost := 1
			if a[i-1] == lower(b[j-1]) {
				cost = 0
			}
			v := prev[j-1] + cost
			if x := prev[j] + 1; x < v {
				v = x
			}
			if x := cur[j-1] + 1; x < v {
				v = x
			}
			if i > 1 && j > 1 && a[i-1] == lower(b[j-2]) && a[i-2] == lower(b[j-1]) {
				if x := prev2[j-2] + 1; x < v {
					v = x
				}
			}
			cur[j] = v
			if v < rowMin {
				rowMin = v
			}
		}
		if rowMin > limit {
			return limit + 1
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[m]
}

// ---------------------------------------------------------------- local package files

// localFiles maps packages read from files on disk to those files; such
// packages are copied into the package cache instead of being downloaded.
var localFiles = map[*pkg.Package]string{}

// isLocalFile reports whether arg names a package file on disk: a path
// (contains "/") or a name with a package extension, that exists.
func isLocalFile(arg string) bool {
	if !strings.Contains(arg, "/") && backend.FormatByName(arg) == "" {
		return false
	}
	fi, err := os.Stat(arg)
	return err == nil && fi.Mode().IsRegular()
}

// localSource picks the source a package file of format backendName goes
// to: the -s source, else the highest-priority synced source using it.
func (a *App) localSource(file, backendName string) (*config.Source, error) {
	srcs, err := a.syncedSources()
	if err != nil {
		return nil, err
	}
	var any []string
	for _, s := range srcs {
		if s.Backend != backendName {
			continue
		}
		if s.Installable(a.Cfg.Paths.Termux) {
			return s, nil
		}
		any = append(any, s.Name)
	}
	if len(any) > 0 {
		return nil, fmt.Errorf("%s: the %s sources (%s) cannot run on this host", file, backendName, strings.Join(any, ", "))
	}
	return nil, fmt.Errorf("%s is a %s package, but no synced source uses that format (see `lpm sources`; -s picks one)", file, backendName)
}

// readLocal detects the format of a package file, picks its source and
// reads its metadata. The package is added to the source's in-memory index
// so that it can be planned like a repository package.
func (a *App) readLocal(file string) (*config.Source, *pkg.Package, error) {
	b := backend.DetectFormat(file)
	if b == "" {
		return nil, nil, fmt.Errorf("%s: unknown package format", file)
	}
	s, err := a.localSource(file, b)
	if err != nil {
		return nil, nil, err
	}
	be, err := backend.Get(b)
	if err != nil {
		return nil, nil, err
	}
	lr, ok := be.(backend.LocalReader)
	if !ok {
		return nil, nil, fmt.Errorf("%s: reading %s package files is not supported", file, b)
	}
	p, err := lr.ReadPackage(file)
	if err != nil {
		return nil, nil, err
	}
	abs, err := filepath.Abs(file)
	if err != nil {
		return nil, nil, err
	}
	ix, err := a.Index(s.Name)
	if err != nil {
		return nil, nil, err
	}
	p.Source, p.Repo, p.BaseURL = s.Name, "local", ""
	// a distinct cache name, so a repository file of the same name is never
	// replaced by the local one
	p.Filename = "local-" + filepath.Base(abs)
	ix.AddLocal(p)
	localFiles[p] = abs
	return s, p, nil
}

// localSpec handles an install argument that is a package file: it returns
// the source and an exact spec for the package, ok=false for other args.
func (a *App) localSpec(arg string) (*config.Source, Spec, bool, error) {
	if !isLocalFile(arg) {
		return nil, Spec{}, false, nil
	}
	s, p, err := a.readLocal(arg)
	if err != nil {
		return nil, Spec{}, true, err
	}
	ui.Info("%s: %s %s for %s (local file: no signature verification applies)", arg, p.Name, p.Version, s.Name)
	return s, Spec{Raw: arg, Source: s.Name, Name: p.Name, Op: version.EQ, Version: p.Version}, true, nil
}

// applyPlan is store.Apply that also installs packages read from local
// files: repository packages are downloaded (and verified), local ones are
// copied into the package cache, then the cached files are applied.
func (a *App) applyPlan(st *store.Store, plan *store.Plan, o store.ApplyOpts) error {
	var remote, local []*pkg.Package
	for _, p := range plan.Install {
		if localFiles[p] != "" {
			local = append(local, p)
		} else {
			remote = append(remote, p)
		}
	}
	if len(local) == 0 {
		return st.Apply(a.Ctx, plan, o)
	}
	if _, err := st.Download(a.Ctx, remote, o); err != nil {
		return err
	}
	if o.DownloadOnly {
		return nil
	}
	for _, p := range local {
		dst := backend.CacheFile(a.Cfg.Paths, st.Src.Name, p)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := copyFile(localFiles[p], dst); err != nil {
			return err
		}
	}
	return st.ApplyCached(plan, o)
}

// copyFile copies src to dst atomically (no-op when they are the same file).
func copyFile(src, dst string) error {
	if si, err := os.Stat(src); err == nil {
		if di, err := os.Stat(dst); err == nil && os.SameFile(si, di) {
			return nil
		}
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// linkOrCopy hard-links src to dst, copying when linking is not possible.
func linkOrCopy(src, dst string) error {
	if si, err := os.Stat(src); err == nil {
		if di, err := os.Stat(dst); err == nil && os.SameFile(si, di) {
			return nil
		}
	}
	os.Remove(dst)
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	return copyFile(src, dst)
}

// ---------------------------------------------------------------- resolving without a store

// pkgGroup is a set of packages of one source.
type pkgGroup struct {
	src  *config.Source
	ix   *pkg.Index
	pkgs []*pkg.Package
}

// findPackage resolves one spec to a source and package.
func (a *App) findPackage(sp Spec, srcs []*config.Source) (*config.Source, *pkg.Package, error) {
	if sp.Source == "native" {
		return nil, nil, fmt.Errorf("%s: native packages belong to the host package manager", sp.Raw)
	}
	if sp.Source != "" {
		s := a.Cfg.Source(sp.Source)
		ix, err := a.Index(s.Name)
		if err != nil {
			return nil, nil, err
		}
		for _, p := range ix.Lookup(sp.Name) {
			if version.Satisfied(version.ForBackend(s.Backend), p.Version, sp.Op, sp.Version) {
				return s, p, nil
			}
		}
		if pr := ix.Providers(sp.Name); len(pr) > 0 && sp.Op == version.Any {
			return s, pr[0], nil
		}
		return nil, nil, fmt.Errorf("package %q not found in %s%s", sp.Name, s.Name, a.didYouMean(sp.Name, []*config.Source{s}))
	}
	s, p := a.locate(sp, srcs)
	if s == nil {
		return nil, nil, fmt.Errorf("package %q not found%s", sp.Name, a.didYouMean(sp.Name, srcs))
	}
	return s, p, nil
}

// resolveGroups maps package arguments to packages grouped by source; with
// deps every group is closed over its dependencies (as an empty store would
// resolve them, without the store's base set). allowLocal accepts package
// files from disk.
func (a *App) resolveGroups(args []string, deps, allowLocal bool) ([]*pkgGroup, error) {
	srcs, err := a.syncedSources()
	if err != nil {
		return nil, err
	}
	var groups []*pkgGroup
	byName := map[string]*pkgGroup{}
	for _, arg := range args {
		var s *config.Source
		var p *pkg.Package
		if allowLocal && isLocalFile(arg) {
			if s, p, err = a.readLocal(arg); err != nil {
				return nil, err
			}
		} else {
			sp, err := a.spec(arg)
			if err != nil {
				return nil, err
			}
			if s, p, err = a.findPackage(sp, srcs); err != nil {
				return nil, err
			}
		}
		g := byName[s.Name]
		if g == nil {
			ix, err := a.Index(s.Name)
			if err != nil {
				return nil, err
			}
			g = &pkgGroup{src: s, ix: ix}
			byName[s.Name] = g
			groups = append(groups, g)
		}
		g.pkgs = append(g.pkgs, p)
	}
	if !deps {
		return groups, nil
	}
	for _, g := range groups {
		var reqs []version.Constraint
		for _, p := range g.pkgs {
			reqs = append(reqs, version.Constraint{Name: p.Name, Op: version.EQ, Version: p.Version})
		}
		res, err := solver.Resolve(g.ix, version.ForBackend(g.src.Backend), reqs, solver.Options{})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", g.src.Name, err)
		}
		g.pkgs = res.Packages
	}
	return groups, nil
}

// fetchGroup downloads a group's packages into the cache (verifying them like
// an install does) and returns name -> file.
func (a *App) fetchGroup(g *pkgGroup) (map[string]string, error) {
	st, err := store.Open(a.Env, g.src)
	if err != nil {
		return nil, err
	}
	var remote []*pkg.Package
	files := map[string]string{}
	for _, p := range g.pkgs {
		if f := localFiles[p]; f != "" {
			files[p.Name] = f
		} else {
			remote = append(remote, p)
		}
	}
	got, err := st.Download(a.Ctx, remote, store.ApplyOpts{Parallel: a.Cfg.Settings.Parallel, Progress: !ui.Quiet})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", g.src.Name, err)
	}
	for n, f := range got {
		files[n] = f
	}
	return files, nil
}

// ---------------------------------------------------------------- download

func cmdDownload(a *App) error {
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: lpm download <package...> [-d dir] [--deps]")
	}
	dir := a.Opts.Value("d", "dir")
	if dir == "" {
		dir = "."
	}
	groups, err := a.resolveGroups(a.Opts.Pos, a.Opts.Bool("deps"), false)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	n := 0
	var total int64
	for _, g := range groups {
		files, err := a.fetchGroup(g)
		if err != nil {
			return err
		}
		for _, p := range g.pkgs {
			dst := filepath.Join(dir, filepath.Base(files[p.Name]))
			if err := linkOrCopy(files[p.Name], dst); err != nil {
				return err
			}
			fmt.Println(dst)
			n++
			total += p.Size
		}
	}
	ui.Info("Downloaded %d package file%s (%s) to %s", n, plural(n), fetch.HumanSize(total), dir)
	return nil
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// ---------------------------------------------------------------- extract

func cmdExtract(a *App) error {
	if len(a.Opts.Pos) < 2 {
		return errors.New("usage: lpm extract <package|file...> <dir> [--deps] [--force]")
	}
	dir := a.Opts.Pos[len(a.Opts.Pos)-1]
	if ents, err := os.ReadDir(dir); err == nil && len(ents) > 0 && !a.Opts.Bool("force", "f") {
		return fmt.Errorf("%s is not empty (use --force to extract into it anyway)", dir)
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	groups, err := a.resolveGroups(a.Opts.Pos[:len(a.Opts.Pos)-1], a.Opts.Bool("deps"), true)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	n, files, scripts := 0, 0, 0
	for _, g := range groups {
		paths, err := a.fetchGroup(g)
		if err != nil {
			return err
		}
		b, err := backend.Get(g.src.Backend)
		if err != nil {
			return err
		}
		for _, p := range g.pkgs {
			ex, err := b.Extract(a.Env, g.src, p, paths[p.Name], root)
			if err != nil {
				return err
			}
			n++
			files += len(ex.Entries)
			scripts += len(ex.Scripts)
			for _, s := range ex.Skipped {
				a.Env.Logf("%s: skipped %s", p.Name, s)
			}
			if !ui.Quiet {
				fmt.Printf("%s %s %s\n", ui.Green("extracted"), p.Name, ui.Dim(p.Version))
			}
		}
	}
	msg := fmt.Sprintf("Extracted %d package%s (%d entries) into %s", n, plural(n), files, dir)
	if scripts > 0 {
		msg += fmt.Sprintf("; %d maintainer script%s not run", scripts, plural(scripts))
	}
	ui.Info("%s", msg)
	return nil
}

// ---------------------------------------------------------------- try / x

// locked runs fn holding lpm's global lock (unless the command already does).
func (a *App) locked(fn func() error) error {
	if a.lock != nil {
		return fn()
	}
	l, err := db.Acquire(a.Cfg.Paths.LockFile(), 30*time.Second)
	if err != nil {
		return err
	}
	defer l.Release()
	return fn()
}

// removeTree deletes a directory tree, making read-only directories
// writable first (packages ship some).
func removeTree(dir string) error {
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.IsDir() && fi.Mode().Perm()&0o700 != 0o700 {
			os.Chmod(p, 0o755)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// tryDir is where throwaway stores live: <cache>/try/<source>-<pid>-<rand>.
func (a *App) tryDir() string { return filepath.Join(a.Cfg.Paths.Cache, "try") }

// cleanStaleTries removes throwaway stores whose lpm process is gone (killed
// with SIGKILL, machine crashed).
func cleanStaleTries(base string) {
	ents, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range ents {
		parts := strings.Split(e.Name(), "-")
		if len(parts) < 3 {
			continue
		}
		pid, err := strconv.Atoi(parts[len(parts)-2])
		if err != nil || pid <= 0 || pid == os.Getpid() {
			continue
		}
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			removeTree(filepath.Join(base, e.Name()))
		}
	}
}

// tempStore opens an empty store for src in a temporary directory. Package
// files still go through the shared cache; the index is the source's own.
func (a *App) tempStore(src *config.Source) (*store.Store, func(), error) {
	base := a.tryDir()
	if err := os.MkdirAll(base, 0o755); err != nil {
		return nil, nil, err
	}
	cleanStaleTries(base)
	dir, err := os.MkdirTemp(base, fmt.Sprintf("%s-%d-", src.Name, os.Getpid()))
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() {
		if err := removeTree(dir); err != nil {
			ui.Warn("could not remove the temporary store %s: %v", dir, err)
		}
	}
	env := *a.Env
	env.Paths.Data = dir // stores live under Data: this store is private to us
	st, err := store.Open(&env, src)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return st, cleanup, nil
}

// mainCommand guesses the command a package is about: the one named like
// the package, else its only command. "" when there is no single one.
func mainCommand(st *store.Store, name string) (string, []string) {
	inst := st.State.Packages[name]
	if inst == nil {
		return "", nil
	}
	cmds := export.Commands(commandFiles(st, inst))
	for _, c := range cmds {
		if c == name {
			return c, cmds
		}
	}
	if len(cmds) == 1 {
		return cmds[0], cmds
	}
	return "", cmds
}

func storeShell(root string) string {
	for _, c := range []string{"/bin/bash", "/usr/bin/bash", "/bin/sh"} {
		if _, err := runtime.Which(root, c); err == nil {
			return c
		}
	}
	return "/bin/sh"
}

// tryRun installs specs (all of src) into a throwaway store, runs argv (or
// the package's main command, or a shell) and deletes the store again.
func (a *App) tryRun(src *config.Source, specs []Spec, argv []string) error {
	// the store must go away whatever happens: Ctrl-C and SIGTERM already
	// cancel a.Ctx instead of killing lpm; a closed terminal must not kill
	// lpm before the command's exit either
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)

	ix, err := a.Index(src.Name)
	if err != nil {
		return err
	}
	st, cleanup, err := a.tempStore(src)
	if err != nil {
		return err
	}
	defer cleanup()
	var reqs []version.Constraint
	var names []string
	for _, sp := range specs {
		reqs = append(reqs, sp.Constraint())
		names = append(names, sp.Name)
	}
	plan, err := st.PlanInstall(ix, reqs, false)
	if err != nil {
		return fmt.Errorf("%s: %w%s", src.Name, err, a.missingHint(ix, specs))
	}
	var dl int64
	for _, p := range plan.Install {
		dl += p.Size
	}
	ui.Info("Installing %s into a temporary %s store (%d packages, %s download, %s on disk)",
		strings.Join(names, " "), src.Name, len(plan.Install), fetch.HumanSize(dl), fetch.HumanSize(sizeDelta(st, plan)))
	err = a.locked(func() error {
		return a.applyPlan(st, plan, store.ApplyOpts{NoScripts: a.Opts.Bool("no-scripts"), Parallel: a.Cfg.Settings.Parallel,
			Progress: !ui.Quiet, Op: "try"})
	})
	if err == nil {
		err = a.Ctx.Err() // interrupted while unpacking
	}
	if err != nil {
		return err
	}
	if len(argv) == 0 {
		cmd, cmds := "", []string(nil)
		for _, sp := range specs {
			c, l := mainCommand(st, sp.Name)
			if c != "" {
				cmd = c
				break
			}
			cmds = append(cmds, l...)
		}
		if cmd != "" {
			argv = []string{cmd}
		} else {
			if len(cmds) > 0 {
				ui.Info("commands: %s", strings.Join(cmds, " "))
			}
			argv = []string{storeShell(st.Root)}
			os.Setenv("PS1", fmt.Sprintf("[lpm try:%s] \\w \\$ ", src.Name))
		}
	}
	kind, err := a.runtimeFor(src)
	if err != nil {
		return err
	}
	if kind != runtime.Direct && !strings.Contains(argv[0], "/") {
		if _, err := runtime.Which(st.Root, argv[0]); err != nil {
			return err
		}
	}
	ui.Info("Running %s (the store is deleted when it exits)", strings.Join(argv, " "))
	code, err := runtime.Run(kind, runtime.Spec{Root: st.Root, Argv: argv, Termux: a.Cfg.Paths.Termux})
	if err != nil {
		return err
	}
	if code != 0 {
		return &exitError{code: code}
	}
	return nil
}

func cmdTry(a *App) error {
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: lpm try <package...> [-- command args...]")
	}
	srcs, err := a.syncedSources()
	if err != nil {
		return err
	}
	var src *config.Source
	var specs []Spec
	for _, arg := range a.Opts.Pos {
		sp, err := a.spec(arg)
		if err != nil {
			return err
		}
		s, p, err := a.findPackage(sp, srcs)
		if err != nil {
			return err
		}
		if src != nil && s != src {
			return fmt.Errorf("%s is from %s but %s is from %s; try packages of one source at a time (use source:name)",
				p.Name, s.Name, specs[0].Name, src.Name)
		}
		src = s
		specs = append(specs, Spec{Raw: arg, Source: s.Name, Name: p.Name, Op: version.EQ, Version: p.Version})
	}
	return a.tryRun(src, specs, a.Opts.Trailing)
}

// commandPackage finds the package providing command cmd: the
// highest-priority source with a provider, preferring a package named like
// the command.
func (a *App) commandPackage(cmd string) (*config.Source, string, error) {
	srcs, err := a.syncedSources()
	if err != nil {
		return nil, "", err
	}
	for _, s := range srcs {
		if !s.Installable(a.Cfg.Paths.Termux) {
			continue
		}
		provs := a.commandProviders(s, cmd)
		if len(provs) == 0 {
			continue
		}
		best := provs[0]
		for _, p := range provs {
			if p == cmd {
				best = p
				break
			}
		}
		return s, best, nil
	}
	return nil, "", fmt.Errorf("no package in any source provides the command %q (try `lpm update --files` for complete file lists)", cmd)
}

// xKeepFlags re-parses x's arguments when --keep was taken as a value
// option ("lpm gc --keep N" registers it as one): for x it is a switch, and
// the word after it is the command.
func xKeepFlags(a *App, argv []string) {
	if _, ok := a.Opts.Values["keep"]; !ok || len(argv) < 2 || findCommand(argv[0]) == nil || findCommand(argv[0]).name != "x" {
		return
	}
	delete(valueFlags, "keep")
	fl, err := parseFlags(argv[1:], true)
	valueFlags["keep"] = true
	if err != nil {
		return
	}
	fl.Bools["keep"] = true
	a.Opts = fl
	if fl.Bool("y", "yes") {
		ui.Yes = true
	}
}

func cmdX(a *App) error {
	if len(os.Args) > 1 {
		xKeepFlags(a, os.Args[1:])
	}
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: lpm x <command> [args...]")
	}
	cmd := a.Opts.Pos[0]
	args := a.Opts.Trailing
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	argv := append([]string{cmd}, args...)
	if sh := a.Global.Shims[cmd]; sh != nil { // installed already: just run it
		a.Env.Logf("%s is installed from %s:%s", cmd, sh.Source, sh.Package)
		if sh.Path != "" {
			return syscall.Exec(sh.Path, argv, os.Environ())
		}
		if s := a.Cfg.Source(sh.Source); s != nil {
			if sh.Target != "" {
				argv[0] = sh.Target
			}
			return a.execIn(s, argv, false)
		}
	}
	if srcs, err := a.sourcesFor(); err == nil { // installed but not exported
		for _, s := range srcs {
			root := filepath.Join(a.Cfg.Paths.StoreDir(s.Name), "root")
			if _, err := runtime.Which(root, cmd); err == nil {
				a.Env.Logf("%s is installed in the %s store", cmd, s.Name)
				return a.execIn(s, argv, false)
			}
		}
	}
	src, name, err := a.commandPackage(cmd)
	if err != nil {
		return err
	}
	keep := a.Opts.Bool("keep")
	q := fmt.Sprintf("Run %s from %s:%s in a temporary store?", cmd, src.Name, name)
	if keep {
		q = fmt.Sprintf("Install %s:%s and run %s?", src.Name, name, cmd)
	}
	if !ui.Confirm(q) {
		return &exitError{code: 1}
	}
	if !keep {
		return a.tryRun(src, []Spec{{Raw: name, Source: src.Name, Name: name}}, argv)
	}
	ui.Yes = true // confirmed above
	a.Opts.Pos = []string{src.Name + ":" + name}
	if err := a.locked(func() error { return cmdInstall(a) }); err != nil {
		return err
	}
	return a.execIn(src, argv, false)
}

// ---------------------------------------------------------------- downgrade

type downgradeCand struct {
	p      *pkg.Package
	file   string // a cached file not in the index ("" = from the index)
	cached bool
}

// olderVersions lists versions of name older than cur, newest first: from
// the index, plus package files in the cache the index no longer lists.
func olderVersions(st *store.Store, ix *pkg.Index, cacheDir, name, cur string) []downgradeCand {
	var out []downgradeCand
	have := map[string]bool{}
	for _, p := range ix.Lookup(name) {
		if st.Scheme.Compare(p.Version, cur) >= 0 || have[p.Version] {
			continue
		}
		have[p.Version] = true
		_, err := os.Stat(backend.CacheFile(st.Env.Paths, st.Src.Name, p))
		out = append(out, downgradeCand{p: p, cached: err == nil})
	}
	lr, ok := st.B.(backend.LocalReader)
	ents, _ := os.ReadDir(cacheDir)
	for _, e := range ents {
		n := e.Name()
		if !ok || !strings.HasPrefix(n, name) || len(n) == len(name) || !strings.ContainsRune("-_", rune(n[len(name)])) {
			continue
		}
		if backend.FormatByName(n) == "" {
			continue
		}
		f := filepath.Join(cacheDir, n)
		p, err := lr.ReadPackage(f)
		if err != nil || p.Name != name || have[p.Version] || st.Scheme.Compare(p.Version, cur) >= 0 {
			continue
		}
		have[p.Version] = true
		p.Source, p.Filename = st.Src.Name, n
		out = append(out, downgradeCand{p: p, file: f, cached: true})
	}
	sort.SliceStable(out, func(i, j int) bool { return st.Scheme.Compare(out[i].p.Version, out[j].p.Version) > 0 })
	return out
}

func cmdDowngrade(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm downgrade <package> [--to version]")
	}
	sp, err := a.spec(a.Opts.Pos[0])
	if err != nil {
		return err
	}
	st, err := a.storeOf(sp)
	if err != nil {
		return err
	}
	if st == nil {
		return fmt.Errorf("%s is not installed in any store", sp.Name)
	}
	inst := st.State.Packages[sp.Name]
	ix, err := a.Index(st.Src.Name)
	if err != nil {
		return err
	}
	a.applyHolds(st)
	if v, held := st.Holds[sp.Name]; held {
		return fmt.Errorf("%s:%s is held at %s; `lpm unhold %s:%s` first", st.Src.Name, sp.Name, v, st.Src.Name, sp.Name)
	}
	cands := olderVersions(st, ix, filepath.Join(a.Cfg.Paths.PkgCacheDir(), st.Src.Name), sp.Name, inst.Pkg.Version)
	if len(cands) == 0 {
		return fmt.Errorf("no version of %s older than %s in the %s index or the package cache", sp.Name, inst.Pkg.Version, st.Src.Name)
	}
	pick := -1
	if to := a.Opts.Value("to"); to != "" {
		for i, c := range cands {
			if c.p.Version == to {
				pick = i
			}
		}
		if pick < 0 {
			var vs []string
			for _, c := range cands {
				vs = append(vs, c.p.Version)
			}
			return fmt.Errorf("%s %s is not available; older versions: %s", sp.Name, to, strings.Join(vs, ", "))
		}
	} else {
		var opts []string
		for _, c := range cands {
			o := c.p.Version
			switch {
			case c.file != "":
				o += ui.Dim("  (package cache)")
			case c.cached:
				o += ui.Dim("  (index, cached)")
			default:
				o += ui.Dim("  (index)")
			}
			opts = append(opts, o)
		}
		pick = ui.Choose(fmt.Sprintf("Downgrade %s:%s %s to:", st.Src.Name, sp.Name, inst.Pkg.Version), opts)
		if pick < 0 {
			return &exitError{code: 1}
		}
	}
	c := cands[pick]
	if c.file != "" {
		ix.AddLocal(c.p)
		localFiles[c.p] = c.file
	}
	st.AllowDowngrade = true
	plan, err := st.PlanInstall(ix, []version.Constraint{{Name: sp.Name, Op: version.EQ, Version: c.p.Version}}, false)
	if err != nil {
		return fmt.Errorf("%s: %w", st.Src.Name, err)
	}
	var dl int64
	for _, p := range plan.Install {
		from := ui.Green("new")
		if old := st.State.Packages[p.Name]; old != nil {
			from = old.Pkg.Version
		}
		fmt.Printf("  %-30s %s → %s\n", p.Name, ui.Dim(from), ui.Yellow(p.Version))
		dl += p.Size
	}
	fmt.Printf("  download: %s%s\n", fetch.HumanSize(dl), diskNote(sizeDelta(st, plan)))
	if a.Opts.Bool("dry-run", "n") {
		return nil
	}
	if !ui.Confirm("Proceed?") {
		return &exitError{code: 1}
	}
	wasExplicit := inst.Explicit
	if err := a.applyPlan(st, plan, store.ApplyOpts{NoScripts: a.Opts.Bool("no-scripts"),
		Parallel: a.Cfg.Settings.Parallel, Progress: !ui.Quiet, Op: "downgrade"}); err != nil {
		return fmt.Errorf("%s: %w", st.Src.Name, err)
	}
	if now := st.State.Packages[sp.Name]; now != nil && now.Explicit != wasExplicit {
		now.Explicit = wasExplicit
		if err := st.Save(); err != nil {
			return err
		}
	}
	ui.Info("%s:%s is now %s; `lpm hold %s:%s` keeps upgrades from replacing it", st.Src.Name, sp.Name, c.p.Version, st.Src.Name, sp.Name)
	return nil
}
