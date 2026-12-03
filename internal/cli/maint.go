package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/getod/internal/archive"
	"github.com/IgorCielniak/getod/internal/export"
	"github.com/IgorCielniak/getod/internal/fetch"
	"github.com/IgorCielniak/getod/internal/solver"
	"github.com/IgorCielniak/getod/internal/store"
	"github.com/IgorCielniak/getod/internal/ui"
)

func init() {
	register(&command{name: "verify", args: "[source | source:package | package]... [-s source]",
		help: `Check that installed files are present and of the right type

Every file and directory recorded for the packages must exist in the store
(directories as directories). Symlinks whose target is missing inside the
store are listed as warnings. Exits 1 when files are missing.`,
		run: cmdVerify})
	register(&command{name: "check", args: "[source...]",
		help: `Check dependency consistency of stores

Reports installed packages whose dependencies no installed package satisfies
(by name, version constraint, virtual provides or file), and installed
packages that conflict with each other. Exits 1 on problems.`,
		run: cmdCheck})
	register(&command{name: "gc", lock: true, args: "[--keep N] [-s source] [-n]",
		help: `Prune old generations and unreferenced cached packages

Keeps the newest N generation snapshots of every store (default 10, the
current one always) and deletes cached package files that neither the
current state nor a kept generation refers to. Rollback and undo work as far
back as the kept generations.`,
		run: cmdGC})
	register(&command{name: "mark", lock: true, args: "<package...> --explicit|--dep",
		help: `Change why a package is installed

--explicit makes it a package you asked for (autoremove keeps it); --dep makes
it a dependency that autoremove deletes once nothing needs it.`,
		run: cmdMark})
	register(&command{name: "reinstall", lock: true, args: "<package...> [--no-scripts] [-n] [-y]",
		help: `Extract installed packages again at the same version

The package files come from the cache or are downloaded again; maintainer
scripts run as for an upgrade to the same version. Modified config files are
kept (the packaged copy is saved as .getodnew).`,
		run: cmdReinstall})
	valueFlags["keep"] = true
}

// targets resolves arguments to stores and package names: a source name
// selects the whole store (nil names), anything else is a package spec.
type storeTarget struct {
	st    *store.Store
	names []string // nil = every package
}

func (a *App) targets(args []string) ([]*storeTarget, error) {
	if len(args) == 0 {
		stores, err := a.existingStores()
		if err != nil {
			return nil, err
		}
		var out []*storeTarget
		for _, st := range stores {
			out = append(out, &storeTarget{st: st})
		}
		return out, nil
	}
	byName := map[string]*storeTarget{}
	var order []string
	get := func(st *store.Store) *storeTarget {
		t := byName[st.Src.Name]
		if t == nil {
			t = &storeTarget{st: st, names: []string{}}
			byName[st.Src.Name] = t
			order = append(order, st.Src.Name)
		}
		return t
	}
	for _, arg := range args {
		if s := a.Cfg.Source(arg); s != nil && !strings.Contains(arg, ":") {
			if !store.Exists(a.Cfg.Paths, s.Name) {
				return nil, fmt.Errorf("no store %q", s.Name)
			}
			st, err := store.Open(a.Env, s)
			if err != nil {
				return nil, err
			}
			t := get(st)
			t.names = nil
			continue
		}
		pk, err := a.packageTarget(arg)
		if err != nil {
			return nil, err
		}
		if t := byName[pk.st.Src.Name]; t != nil {
			if t.names != nil {
				t.names = append(t.names, pk.name)
			}
			continue
		}
		get(pk.st).names = []string{pk.name}
	}
	var out []*storeTarget
	for _, n := range order {
		out = append(out, byName[n])
	}
	return out, nil
}

type storePkg struct {
	st   *store.Store
	name string
}

func (a *App) packageTarget(arg string) (*storePkg, error) {
	sp, err := a.spec(arg)
	if err != nil {
		return nil, err
	}
	if sp.Source == "native" {
		return nil, fmt.Errorf("%s: native packages are managed by the host package manager", arg)
	}
	st, err := a.storeOf(sp)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, fmt.Errorf("%s is not installed in any store", arg)
	}
	return &storePkg{st, sp.Name}, nil
}

// packageTargets groups package arguments by store (sharing one opened
// store per source).
func (a *App) packageTargets(args []string) ([]*storeTarget, error) {
	byName := map[string]*storeTarget{}
	var order []string
	for _, arg := range args {
		pk, err := a.packageTarget(arg)
		if err != nil {
			return nil, err
		}
		t := byName[pk.st.Src.Name]
		if t == nil {
			t = &storeTarget{st: pk.st}
			byName[pk.st.Src.Name] = t
			order = append(order, pk.st.Src.Name)
		}
		t.names = append(t.names, pk.name)
	}
	var out []*storeTarget
	for _, n := range order {
		out = append(out, byName[n])
	}
	return out, nil
}

func cmdVerify(a *App) error {
	ts, err := a.targets(a.Opts.Pos)
	if err != nil {
		return err
	}
	pkgs, paths, serious, warnings := 0, 0, 0, 0
	broken := map[string][]string{} // store -> packages with serious issues
	for _, t := range ts {
		res, err := t.st.Verify(t.names)
		if err != nil {
			return fmt.Errorf("%s: %w", t.st.Src.Name, err)
		}
		pkgs += res.Packages
		paths += res.Files
		seen := map[string]bool{}
		for _, is := range res.Issues {
			kind := ui.Red(is.Kind)
			if is.Serious() {
				serious++
				if !seen[is.Package] {
					seen[is.Package] = true
					broken[t.st.Src.Name] = append(broken[t.st.Src.Name], is.Package)
				}
			} else {
				warnings++
				if !a.Env.Verbose {
					continue
				}
				kind = ui.Yellow(is.Kind)
			}
			fmt.Printf("%s:%s\t%s\t/%s\n", t.st.Src.Name, is.Package, kind, is.Path)
		}
		if t.st.State.Pending != nil {
			ui.Warn("%s: a transaction was interrupted; run `getod repair %s`", t.st.Src.Name, t.st.Src.Name)
		}
	}
	summary := fmt.Sprintf("checked %s (%d paths) in %s", nOf(pkgs, "package"), paths, nOf(len(ts), "store"))
	if warnings > 0 {
		summary += "; " + nOf(warnings, "dangling symlink")
		if !a.Env.Verbose {
			summary += " (-v lists them)"
		}
	}
	if serious == 0 {
		ui.Info("%s: no problems", summary)
		return nil
	}
	n := 0
	var specs []string
	for _, src := range sortedKeys(broken) {
		for _, p := range broken[src] {
			n++
			specs = append(specs, src+":"+p)
		}
	}
	ui.Info("%s: %s in %s", summary, nOf(serious, "problem"), nOf(n, "package"))
	if len(specs) > 8 {
		ui.Info("restore them with `getod repair %s`", strings.Join(sortedKeys(broken), " | "))
	} else {
		ui.Info("restore them with `getod reinstall %s`", strings.Join(specs, " "))
	}
	return &exitError{code: 1}
}

func cmdCheck(a *App) error {
	stores, err := a.existingStores()
	if err != nil {
		return err
	}
	problems := 0
	for _, st := range stores {
		root := st.Root
		hasFile := func(p string) bool {
			rp, err := archive.ResolveAll(root, strings.TrimPrefix(p, "/"))
			if err != nil {
				return false
			}
			_, err = os.Lstat(rp)
			return err == nil
		}
		unmet, conflicts := solver.Check(st.Scheme, st.InstalledMap(), hasFile)
		for _, u := range unmet {
			why := "missing"
			if len(u.Near) > 0 {
				why = "installed: " + strings.Join(u.Near, ", ")
			}
			fmt.Printf("%s:%s requires %s %s\n", st.Src.Name, ui.Bold(u.Package), ui.Red(u.Dep.String()), ui.Dim("("+why+")"))
		}
		for _, c := range conflicts {
			fmt.Printf("%s:%s conflicts with %s %s\n", st.Src.Name, ui.Bold(c.A), ui.Red(c.B), ui.Dim("("+c.With.String()+")"))
		}
		problems += len(unmet) + len(conflicts)
		if st.State.Pending != nil {
			ui.Warn("%s: a transaction was interrupted; run `getod repair %s`", st.Src.Name, st.Src.Name)
		}
	}
	if problems > 0 {
		ui.Info("%s in %s; `getod install SOURCE:PKG` adds a missing dependency, `getod upgrade SOURCE` re-resolves the store", nOf(problems, "problem"), nOf(len(stores), "store"))
		return &exitError{code: 1}
	}
	ui.Info("%s consistent", nOf(len(stores), "store"))
	return nil
}

// cacheSidecars are files kept next to a cached package.
var cacheSidecars = []string{".sig", ".sig2", ".meta"}

// unreferencedCache lists files under dir that refs does not keep.
func unreferencedCache(dir string, refs map[string]bool) (files []string, size int64) {
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if refs[p] {
			return nil
		}
		for _, sfx := range cacheSidecars {
			if strings.HasSuffix(p, sfx) && refs[strings.TrimSuffix(p, sfx)] {
				return nil
			}
		}
		if fi, err := d.Info(); err == nil {
			size += fi.Size()
		}
		files = append(files, p)
		return nil
	})
	return files, size
}

func cmdGC(a *App) error {
	keep := a.Opts.Int(10, "keep")
	if keep < 1 {
		return errors.New("--keep must be at least 1")
	}
	dry := a.Opts.Bool("dry-run", "n")
	stores, err := a.existingStores()
	if err != nil {
		return err
	}
	verb := "freed"
	if dry {
		verb = "would free"
	}
	refs := map[string]bool{}
	var genFreed int64
	genCount := 0
	for _, st := range stores {
		prune := st.PrunableGenerations(keep)
		skip := map[int]bool{}
		for _, g := range prune {
			skip[g] = true
			if fi, err := os.Stat(st.GenerationPath(g)); err == nil {
				genFreed += fi.Size()
			}
			if !dry {
				if err := st.RemoveGeneration(g); err != nil {
					return err
				}
			}
		}
		if len(prune) > 0 {
			genCount += len(prune)
			ui.Info("%s: %s generations %s", st.Src.Name, map[bool]string{true: "would prune", false: "pruned"}[dry], genRanges(prune))
		}
		st.CacheRefs(refs, skip)
	}
	// cache directories to scan: the selected stores' (with -s), else all
	cache := a.Cfg.Paths.PkgCacheDir()
	var dirs []string
	if a.Opts.Value("s", "source") != "" {
		for _, st := range stores {
			dirs = append(dirs, filepath.Join(cache, st.Src.Name))
		}
	} else {
		ents, _ := os.ReadDir(cache)
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			if e.Name() == "programs" && a.Cfg.Source("programs") == nil {
				for _, pr := range a.Global.Programs {
					if r, ok := parseProgramKey(pr.Key); ok && pr.Asset != "" {
						refs[filepath.Join(cache, "programs", r, pr.Asset)] = true
					}
				}
			}
			dirs = append(dirs, filepath.Join(cache, e.Name()))
		}
	}
	var files []string
	var cacheFreed int64
	for _, d := range dirs {
		f, n := unreferencedCache(d, refs)
		files = append(files, f...)
		cacheFreed += n
	}
	sort.Strings(files)
	for _, f := range files {
		a.Env.Logf("%s %s", map[bool]string{true: "would delete", false: "deleting"}[dry], f)
		if !dry {
			os.Remove(f)
		}
	}
	if !dry {
		for _, d := range dirs {
			removeEmptyDirs(d)
		}
	}
	ui.Info("%s %s: %s, %s", verb, fetch.HumanSize(genFreed+cacheFreed), nOf(genCount, "generation snapshot"), nOf(len(files), "cached file"))
	return nil
}

// parseProgramKey maps "github:owner/repo" to the cache path "github/owner/repo".
func parseProgramKey(key string) (string, bool) {
	host, rest, ok := strings.Cut(key, ":")
	if !ok || !strings.Contains(rest, "/") {
		return "", false
	}
	return filepath.Join(host, rest), true
}

// removeEmptyDirs deletes empty directories below and including dir.
func removeEmptyDirs(dir string) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if e.IsDir() {
			removeEmptyDirs(filepath.Join(dir, e.Name()))
		}
	}
	os.Remove(dir) // fails unless empty
}

// genRanges renders sorted ints compactly: 1-4, 7, 9-10.
func genRanges(l []int) string {
	var parts []string
	for i := 0; i < len(l); {
		j := i
		for j+1 < len(l) && l[j+1] == l[j]+1 {
			j++
		}
		if j > i {
			parts = append(parts, fmt.Sprintf("%d-%d", l[i], l[j]))
		} else {
			parts = append(parts, fmt.Sprint(l[i]))
		}
		i = j + 1
	}
	return strings.Join(parts, ", ")
}

func cmdMark(a *App) error {
	exp, dep := a.Opts.Bool("explicit"), a.Opts.Bool("dep", "dependency", "auto")
	if len(a.Opts.Pos) == 0 || exp == dep {
		return errors.New("usage: getod mark <package...> --explicit|--dep")
	}
	ts, err := a.packageTargets(a.Opts.Pos)
	if err != nil {
		return err
	}
	what := map[bool]string{true: "explicitly installed", false: "a dependency"}[exp]
	for _, t := range ts {
		changed, err := t.st.SetExplicit(t.names, exp)
		if err != nil {
			return err
		}
		for _, n := range t.names {
			if hasString(changed, n) {
				ui.Info("%s:%s marked as %s", t.st.Src.Name, n, what)
			} else {
				ui.Info("%s:%s is already %s", t.st.Src.Name, n, what)
			}
		}
	}
	if dep {
		ui.Info("`getod autoremove` deletes dependencies nothing needs any more")
	}
	return nil
}

func hasString(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func cmdReinstall(a *App) error {
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: getod reinstall <package...>")
	}
	ts, err := a.packageTargets(a.Opts.Pos)
	if err != nil {
		return err
	}
	type rtx struct {
		st   *store.Store
		plan *store.Plan
	}
	var txs []rtx
	for _, t := range ts {
		plan, err := t.st.PlanReinstall(t.names)
		if err != nil {
			return err
		}
		txs = append(txs, rtx{t.st, plan})
		if !ui.Quiet {
			fmt.Println(ui.Bold(t.st.Src.Name))
			for _, p := range plan.Install {
				fmt.Printf("  %s %s %s\n", ui.Cyan("reinstall"), p.Name, p.Version)
			}
		}
	}
	if a.Opts.Bool("dry-run", "n") {
		return nil
	}
	if !ui.Confirm("Proceed?") {
		return &exitError{code: 1}
	}
	o := store.ApplyOpts{NoScripts: a.Opts.Bool("no-scripts"), Parallel: a.Cfg.Settings.Parallel, Progress: !ui.Quiet, Op: "reinstall"}
	for _, t := range txs {
		if err := t.st.Apply(a.Ctx, t.plan, o); err != nil {
			return fmt.Errorf("%s: %w", t.st.Src.Name, err)
		}
		for _, p := range t.plan.Install {
			if inst := t.st.State.Packages[p.Name]; inst != nil && inst.Explicit {
				export.Shims(a.Global, a.Cfg.Paths, a.Cfg.Settings.ExportMode, t.st.Src.Name, p.Name, export.Commands(commandFiles(t.st, inst)), false)
			}
		}
		ui.Info("%s: reinstalled %s", t.st.Src.Name, nOf(len(t.plan.Install), "package"))
	}
	return a.saveGlobal()
}

// nOf renders a count with its noun: "1 package", "3 packages".
func nOf(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
