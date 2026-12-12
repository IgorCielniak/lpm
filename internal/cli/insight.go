package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/hostindex"
	"github.com/IgorCielniak/lpm/internal/pkg"
	"github.com/IgorCielniak/lpm/internal/solver"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/ui"
	"github.com/IgorCielniak/lpm/internal/version"
)

func init() {
	// options of these commands that take a value
	for _, f := range []string{"depth", "top", "o", "output"} {
		valueFlags[f] = true
	}
	register(&command{Name: "why", Dry: readOnly, Args: "<[source:]package> [--all]",
		Help: "Show why a package is installed: the dependency chains from explicitly installed packages down to it",
		Run:  cmdWhy})
	register(&command{Name: "rdeps", Dry: readOnly, Args: "<[source:]package> [--index]",
		Help: "List installed packages that depend on a package\n\n--index searches the source's whole repository (newest version of every package) instead.",
		Run:  cmdRdeps})
	register(&command{Name: "deps", Dry: readOnly, Args: "<[source:]package> [--tree] [--depth N]",
		Help: "Show a package's dependencies from the repository index (it need not be installed)\n\nFlat list of direct dependencies by default; --depth N follows them N levels (0 = all).\n--tree prints the whole tree; packages already shown are marked (*).",
		Run:  cmdDeps})
	register(&command{Name: "graph", Dry: readOnly, Args: "<[source:]package | source> [-o file.dot]",
		Help: "Print a Graphviz dependency graph of an installed package (or of a whole store)\n\nRender with e.g.  lpm graph jq | dot -Tsvg > jq.svg",
		Run:  cmdGraph})
	register(&command{Name: "compare", Dry: readOnly, Args: "<name>",
		Help: "Show a package's newest version in every synced source and on the host, side by side",
		Run:  cmdCompare})
	register(&command{Name: "leaves", Dry: readOnly, Args: "[source...] [-s source]",
		Help: "List explicitly installed packages that no other installed package depends on", Run: cmdLeaves})
	register(&command{Name: "orphans", Dry: readOnly, Args: "[source...] [-s source]",
		Help: "List dependencies no explicitly installed package needs any more (what autoremove removes)", Run: cmdOrphans})
	register(&command{Name: "du", Dry: readOnly, Args: "[source...] [--top N]",
		Help: "Show the disk usage of stores and their biggest packages", Run: cmdDu})
	register(&command{Name: "stats", Dry: readOnly, Help: "Show counts, disk use and index ages", Run: cmdStats})
	register(&command{Name: "diff", Dry: readOnly, Args: "<source> <generation> [generation]",
		Help: "Show packages added, removed and changed between two generations of a store\n\nThe second generation defaults to the current state (see `lpm generations <source>`).",
		Run:  cmdDiff})
	register(&command{Name: "man", Dry: readOnly, Args: "[section] <command|package> [-w]",
		Help: "Show a man page shipped inside a store\n\nExported commands are looked up in their own store first. -w prints the page's path instead.",
		Run:  cmdMan})
}

// ---------------------------------------------------------------- lookup

// instHit is an installed package found in a store.
type instHit struct {
	st   *store.Store
	name string // installed package name
	via  string // virtual name it was found by ("" = its own name)
}

// findInstalled returns every store holding sp (restricted to sp.Source);
// when no store has a package of that name, installed providers of it.
func (a *App) findInstalled(sp Spec) ([]instHit, error) {
	var stores []*store.Store
	for _, s := range a.Cfg.Sources {
		if sp.Source != "" && s.Name != sp.Source || !store.Exists(a.Cfg.Paths, s.Name) {
			continue
		}
		st, err := store.Open(a.Env, s)
		if err != nil {
			return nil, err
		}
		stores = append(stores, st)
	}
	var hits []instHit
	for _, st := range stores {
		if st.State.Packages[sp.Name] != nil {
			hits = append(hits, instHit{st: st, name: sp.Name})
		}
	}
	if len(hits) > 0 {
		return hits, nil
	}
	for _, st := range stores {
		for _, n := range st.Names() {
			for _, k := range st.State.Packages[n].Pkg.ProvideKeys() {
				if k == sp.Name {
					hits = append(hits, instHit{st: st, name: n, via: sp.Name})
					break
				}
			}
		}
	}
	return hits, nil
}

func (a *App) oneArgSpec(usage string) (Spec, error) {
	if len(a.Opts.Pos) != 1 {
		return Spec{}, errors.New("usage: lpm " + usage)
	}
	return a.spec(a.Opts.Pos[0])
}

func notInstalled(sp Spec) error {
	if sp.Source != "" {
		return fmt.Errorf("%s is not installed in %s", sp.Name, sp.Source)
	}
	return fmt.Errorf("%s is not installed in any store", sp.Name)
}

// ---------------------------------------------------------------- why

func cmdWhy(a *App) error {
	sp, err := a.oneArgSpec("why <[source:]package>")
	if err != nil {
		return err
	}
	hits, err := a.findInstalled(sp)
	if err != nil {
		return err
	}
	if len(hits) == 0 {
		return notInstalled(sp)
	}
	for i, h := range hits {
		if i > 0 {
			fmt.Println()
		}
		if len(hits) > 1 || h.via != "" {
			head := ui.Bold(h.st.Src.Name + ":" + h.name)
			if h.via != "" {
				head += ui.Dim(" (provides " + h.via + ")")
			}
			fmt.Println(head)
		}
		chains := h.st.WhyChains(h.name)
		if len(chains) == 0 {
			fmt.Printf("%s is not needed by any explicitly installed package (an orphan: `lpm autoremove` removes it)\n", h.name)
			continue
		}
		limit := len(chains)
		if !a.Opts.Bool("all", "a") && limit > 10 {
			limit = 10
		}
		for _, c := range chains[:limit] {
			fmt.Println(formatChain(h.st, c))
		}
		if limit < len(chains) {
			fmt.Println(ui.Dim(fmt.Sprintf("… and %d more (--all)", len(chains)-limit)))
		}
	}
	return nil
}

// formatChain renders [pkg, dependent, ..., root] as "pkg ← dependent ← root (explicit)".
func formatChain(st *store.Store, c []string) string {
	parts := make([]string, len(c))
	for i, n := range c {
		parts[i] = n
		if i == len(c)-1 {
			parts[i] = ui.Bold(n)
		}
	}
	root := st.State.Packages[c[len(c)-1]]
	why := "explicit"
	if root != nil && !root.Explicit && root.Base {
		why = "base system"
	}
	return strings.Join(parts, " ← ") + " " + ui.Green("("+why+")")
}

// ---------------------------------------------------------------- rdeps

func cmdRdeps(a *App) error {
	sp, err := a.oneArgSpec("rdeps <[source:]package> [--index]")
	if err != nil {
		return err
	}
	if a.Opts.Bool("index") {
		return a.rdepsIndex(sp)
	}
	hits, err := a.findInstalled(sp)
	if err != nil {
		return err
	}
	if len(hits) == 0 {
		return notInstalled(sp)
	}
	w := ui.Table(os.Stdout)
	n := 0
	for _, h := range hits {
		rev := store.Reverse(h.st.DepGraph(true))
		for _, d := range rev[h.name] {
			i := h.st.State.Packages[d]
			mark := ""
			if !i.Explicit {
				mark = ui.Dim(" (dep)")
			}
			fmt.Fprintf(w, "%s\t%s%s\t%s\n", ui.Magenta(h.st.Src.Name), ui.Bold(d), mark, ui.Green(i.Pkg.Version))
			n++
		}
	}
	w.Flush()
	if n == 0 {
		ui.Info("no installed package depends on %s", sp.Name)
	}
	return nil
}

// rdepsIndex lists packages of a whole repository depending on sp.
func (a *App) rdepsIndex(sp Spec) error {
	src, target, err := a.indexPackage(sp)
	if err != nil {
		// a name nothing in the given source is called or provides can
		// still be depended upon
		if src = a.Cfg.Source(sp.Source); src == nil {
			return err
		}
	}
	ix, err := a.Index(src.Name)
	if err != nil {
		return err
	}
	sch := version.ForBackend(src.Backend)
	if target == nil {
		target = &pkg.Package{Name: sp.Name}
	}
	l := RdepsInIndex(ix, sch, target)
	installed := store.InstalledVersions(a.Cfg.Paths, src.Name)
	w := ui.Table(os.Stdout)
	for _, p := range l {
		mark := ""
		if installed[p.Name] != "" {
			mark = ui.Green(" [installed]")
		}
		fmt.Fprintf(w, "%s\t%s\t%s%s\n", ui.Magenta(src.Name), ui.Bold(p.Name), ui.Green(p.Version), mark)
	}
	w.Flush()
	if len(l) == 0 {
		ui.Info("nothing in %s depends on %s", src.Name, target.Name)
	} else if !ui.Quiet {
		fmt.Fprintf(os.Stderr, "%d packages in %s depend on %s\n", len(l), src.Name, target.Name)
	}
	return nil
}

// RdepsInIndex returns the newest version of every package in ix that has a
// dependency satisfied by target, sorted by name.
func RdepsInIndex(ix *pkg.Index, sch version.Scheme, target *pkg.Package) []*pkg.Package {
	names := map[string]bool{target.Name: true}
	for _, k := range target.ProvideKeys() {
		names[k] = true
	}
	newest := map[string]*pkg.Package{}
	for _, p := range ix.All() {
		if o := newest[p.Name]; o == nil || sch.Compare(p.Version, o.Version) > 0 {
			newest[p.Name] = p
		}
	}
	var out []*pkg.Package
	for _, p := range newest {
		if p.Name == target.Name {
			continue
		}
	deps:
		for _, d := range p.Depends {
			for _, c := range d {
				if names[c.Name] && (target.Version == "" || solver.Satisfies(sch, c, target)) {
					out = append(out, p)
					break deps
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// indexPackage finds sp in the synced indexes: the source holding it and the
// matching package (providers count for bare virtual names).
func (a *App) indexPackage(sp Spec) (*config.Source, *pkg.Package, error) {
	synced, err := a.syncedSources()
	if err != nil {
		return nil, nil, err
	}
	var srcs []*config.Source
	for _, s := range synced {
		if sp.Source == "" || s.Name == sp.Source {
			srcs = append(srcs, s)
		}
	}
	if sp.Source != "" && len(srcs) == 0 {
		if a.Cfg.Source(sp.Source) == nil {
			return nil, nil, fmt.Errorf("unknown source %q", sp.Source)
		}
		return nil, nil, fmt.Errorf("no index for %s; run `lpm update %s`", sp.Source, sp.Source)
	}
	if sp.Source == "" {
		// prefer the store the package is installed in
		for _, s := range srcs {
			if store.InstalledVersions(a.Cfg.Paths, s.Name)[sp.Name] != "" {
				srcs = append([]*config.Source{s}, srcs...)
				break
			}
		}
	}
	for _, s := range srcs {
		ix, err := a.Index(s.Name)
		if err != nil {
			continue
		}
		for _, p := range ix.Lookup(sp.Name) {
			if version.Satisfied(version.ForBackend(s.Backend), p.Version, sp.Op, sp.Version) {
				return s, p, nil
			}
		}
	}
	if sp.Op == version.Any {
		for _, s := range srcs {
			if ix, err := a.Index(s.Name); err == nil {
				if pr := ix.Providers(sp.Name); len(pr) > 0 {
					return s, pr[0], nil
				}
			}
		}
	}
	if sp.Source != "" {
		return nil, nil, fmt.Errorf("%s not found in %s", sp.Raw, sp.Source)
	}
	return nil, nil, fmt.Errorf("%s not found in any synced source", sp.Raw)
}

// ---------------------------------------------------------------- deps

// depNode is one resolved dependency of a package.
type depNode struct {
	dep pkg.Dep
	p   *pkg.Package // nil: unresolvable
}

// resolveDeps resolves p's dependencies against ix (one package per
// dependency, the one the resolver would try first; duplicates merged).
func resolveDeps(ix *pkg.Index, sch version.Scheme, p *pkg.Package) []depNode {
	var out []depNode
	seen := map[string]bool{}
	for _, d := range p.Depends {
		var r *pkg.Package
		if c := solver.Candidates(ix, sch, d); len(c) > 0 {
			r = c[0]
		}
		key := d.String()
		if r != nil {
			key = r.Name
		}
		if seen[key] || (r != nil && r.Name == p.Name) {
			continue
		}
		seen[key] = true
		out = append(out, depNode{dep: d, p: r})
	}
	return out
}

func cmdDeps(a *App) error {
	sp, err := a.oneArgSpec("deps <[source:]package> [--tree] [--depth N]")
	if err != nil {
		return err
	}
	src, p, err := a.indexPackage(sp)
	if err != nil {
		return err
	}
	ix, err := a.Index(src.Name)
	if err != nil {
		return err
	}
	sch := version.ForBackend(src.Backend)
	if p.Name != sp.Name {
		ui.Info("%s is provided by %s", sp.Name, p.Name)
	}
	tree := a.Opts.Bool("tree", "t")
	def := 1
	if tree {
		def = 0
	}
	depth := a.Opts.Int(def, "depth")
	fmt.Printf("%s %s %s\n", ui.Bold(p.Name), ui.Green(p.Version), ui.Dim("("+src.Name+")"))
	if tree {
		printDepTree(os.Stdout, ix, sch, p, depth)
		return nil
	}
	return printDepList(os.Stdout, ix, sch, p, depth)
}

// depLabel is "name version" plus the dependency as written when that names
// something else (a virtual name, a library, alternatives).
func depLabel(n depNode) string {
	if n.p == nil {
		return ui.Red(n.dep.String() + " (not found)")
	}
	s := n.p.Name + " " + ui.Green(n.p.Version)
	if len(n.dep) != 1 || n.dep[0].Name != n.p.Name || n.dep[0].Op != version.Any {
		s += "  " + ui.Dim(n.dep.String())
	}
	return s
}

// printDepList prints the dependencies of p breadth-first down to depth
// levels (0 = all), each package once.
func printDepList(w io.Writer, ix *pkg.Index, sch version.Scheme, p *pkg.Package, depth int) error {
	seen := map[string]bool{p.Name: true}
	level := []*pkg.Package{p}
	n := 0
	for d := 1; len(level) > 0 && (depth <= 0 || d <= depth); d++ {
		var next []*pkg.Package
		for _, q := range level {
			for _, c := range resolveDeps(ix, sch, q) {
				key := c.dep.String()
				if c.p != nil {
					key = c.p.Name
				}
				if seen[key] {
					continue
				}
				seen[key] = true
				fmt.Fprintf(w, "  %s\n", depLabel(c))
				n++
				if c.p != nil {
					next = append(next, c.p)
				}
			}
		}
		level = next
	}
	if n == 0 {
		fmt.Fprintln(w, ui.Dim("  (no dependencies)"))
	}
	return nil
}

// printDepTree prints p's dependency tree; packages already expanded are
// marked (*) instead of being repeated.
func printDepTree(w io.Writer, ix *pkg.Index, sch version.Scheme, p *pkg.Package, depth int) {
	expanded := map[string]bool{p.Name: true}
	var walk func(q *pkg.Package, prefix string, d int)
	walk = func(q *pkg.Package, prefix string, d int) {
		kids := resolveDeps(ix, sch, q)
		for i, c := range kids {
			branch, cont := "├── ", "│   "
			if i == len(kids)-1 {
				branch, cont = "└── ", "    "
			}
			label := depLabel(c)
			expand := c.p != nil && !expanded[c.p.Name]
			if c.p != nil && expanded[c.p.Name] && len(c.p.Depends) > 0 {
				label += ui.Dim(" (*)")
			}
			if expand && depth > 0 && d >= depth {
				expand = false
				if len(c.p.Depends) > 0 {
					label += ui.Dim(" …")
				}
			}
			fmt.Fprintf(w, "%s%s%s\n", prefix, branch, label)
			if expand {
				expanded[c.p.Name] = true
				walk(c.p, prefix+cont, d+1)
			}
		}
	}
	walk(p, "", 1)
}

// ---------------------------------------------------------------- graph

func cmdGraph(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm graph <[source:]package | source> [-o file.dot]")
	}
	arg := a.Opts.Pos[0]
	var st *store.Store
	root := ""
	if s := a.Cfg.Source(arg); s != nil && store.Exists(a.Cfg.Paths, s.Name) {
		var err error
		if st, err = store.Open(a.Env, s); err != nil {
			return err
		}
	} else {
		sp, err := a.spec(arg)
		if err != nil {
			return err
		}
		hits, err := a.findInstalled(sp)
		if err != nil {
			return err
		}
		switch {
		case len(hits) == 0:
			return notInstalled(sp)
		case len(hits) > 1:
			var names []string
			for _, h := range hits {
				names = append(names, h.st.Src.Name+":"+h.name)
			}
			return fmt.Errorf("%s is installed in several stores; pick one of: %s", sp.Name, strings.Join(names, ", "))
		}
		st, root = hits[0].st, hits[0].name
	}
	var buf bytes.Buffer
	nodes, edges := writeDot(&buf, st, root)
	out := a.Opts.Value("o", "output")
	if out == "" || out == "-" {
		_, err := os.Stdout.Write(buf.Bytes())
		return err
	}
	if err := os.WriteFile(out, buf.Bytes(), 0o644); err != nil {
		return err
	}
	ui.Info("wrote %s (%d packages, %d dependencies)", out, nodes, edges)
	return nil
}

// dotQuote quotes Graphviz IDs; several strings are joined by line breaks.
func dotQuote(lines ...string) string {
	esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	for i, s := range lines {
		lines[i] = esc.Replace(s)
	}
	return `"` + strings.Join(lines, `\n`) + `"`
}

// writeDot writes the dependency graph of a store (root == "") or of root's
// closure as Graphviz. Explicitly installed packages are drawn bold.
func writeDot(w io.Writer, st *store.Store, root string) (nodes, edges int) {
	g := st.DepGraph(false)
	var keep map[string]bool
	title := st.Src.Name
	if root != "" {
		keep = store.Closure(g, root)
		title += ":" + root
	}
	fmt.Fprintf(w, "digraph %s {\n\trankdir=LR;\n\tnode [shape=box, fontname=\"sans-serif\", fontsize=10];\n", dotQuote(title))
	for _, n := range st.Names() {
		if keep != nil && !keep[n] {
			continue
		}
		i := st.State.Packages[n]
		attr := ""
		if i.Explicit {
			attr = `, style="bold,filled", fillcolor="#dde8ff"`
		}
		fmt.Fprintf(w, "\t%s [label=%s%s];\n", dotQuote(n), dotQuote(n, i.Pkg.Version), attr)
		nodes++
	}
	for _, n := range st.Names() {
		if keep != nil && !keep[n] {
			continue
		}
		for _, d := range g[n] {
			fmt.Fprintf(w, "\t%s -> %s;\n", dotQuote(n), dotQuote(d))
			edges++
		}
	}
	fmt.Fprintln(w, "}")
	return nodes, edges
}

// ---------------------------------------------------------------- compare

func cmdCompare(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm compare <name>")
	}
	name := a.Opts.Pos[0]
	srcs, err := a.syncedSources()
	if err != nil {
		return err
	}
	a.preload(srcs)
	var buf bytes.Buffer // printed only if the name exists somewhere
	w := ui.Table(&buf)
	fmt.Fprintf(w, "%s\t%s\t%s\n", ui.Bold("SOURCE"), ui.Bold("VERSION"), ui.Bold("INSTALLED"))
	found := 0
	for _, s := range srcs {
		ix, err := a.Index(s.Name)
		if err != nil {
			continue
		}
		ver := ""
		if p := ix.Newest(name); p != nil {
			ver = ui.Green(p.Version)
		} else if pr := ix.Providers(name); len(pr) > 0 {
			ver = ui.Dim("via ") + pr[0].Name + " " + ui.Green(pr[0].Version)
		}
		inst := store.InstalledVersions(a.Cfg.Paths, s.Name)[name]
		if ver == "" && inst == "" {
			fmt.Fprintf(w, "%s\t%s\t\n", ui.Magenta(s.Name), ui.Dim("-"))
			continue
		}
		found++
		if ver == "" {
			ver = ui.Dim("(not in index)")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", ui.Magenta(s.Name), ver, ui.Yellow(inst))
	}
	if d := a.Native(); d.Manager != nil && a.nativeSelected() {
		host := "host (" + d.Manager.Name + ")"
		if sm := a.nativeSummary(); sm != nil {
			ver := ui.Dim("-")
			if p := sm.Newest(name); p != nil {
				ver = ui.Green(p.Version)
				found++
			}
			inst := ""
			if hostindex.InstalledCached(d.Manager, a.Cfg.Paths)[name] {
				inst = ui.Yellow("yes")
			}
			fmt.Fprintf(w, "%s\t%s\t%s\n", ui.Magenta(host), ver, inst)
		}
	}
	w.Flush()
	if found == 0 {
		return fmt.Errorf("%s was not found in any source", name)
	}
	_, err = os.Stdout.Write(buf.Bytes())
	return err
}

// ---------------------------------------------------------------- leaves / orphans

func (a *App) printStoreList(what string, list func(*store.Store) ([]string, error)) error {
	stores, err := a.existingStores()
	if err != nil {
		return err
	}
	w := ui.Table(os.Stdout)
	n := 0
	for _, st := range stores {
		names, err := list(st)
		if err != nil {
			return fmt.Errorf("%s: %w", st.Src.Name, err)
		}
		for _, name := range names {
			fmt.Fprintf(w, "%s\t%s\t%s\n", ui.Magenta(st.Src.Name), ui.Bold(name), ui.Green(st.State.Packages[name].Pkg.Version))
			n++
		}
	}
	w.Flush()
	if n == 0 {
		ui.Info("no %s", what)
	}
	return nil
}

func cmdLeaves(a *App) error {
	return a.printStoreList("leaves", func(st *store.Store) ([]string, error) { return st.Leaves(), nil })
}

func cmdOrphans(a *App) error {
	return a.printStoreList("orphans", (*store.Store).Orphans)
}

// ---------------------------------------------------------------- du / stats

// diskUsage walks dir without following symbolic links and returns the disk
// space it uses (allocated blocks; hard links counted once). fn, if set, gets
// every entry's path relative to dir and its usage.
func diskUsage(dir string, fn func(rel string, size int64)) int64 {
	return diskUsageSeen(dir, map[inode]bool{}, fn)
}

type inode struct{ dev, ino uint64 }

// diskUsageSeen is diskUsage counting hard-linked files already in seen
// (e.g. shared with another store by lpm dedupe) as 0.
func diskUsageSeen(dir string, seen map[inode]bool, fn func(rel string, size int64)) int64 {
	var total int64
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		fi, err := d.Info() // lstat: links are not followed
		if err != nil {
			return nil
		}
		size := fi.Size()
		if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
			size = int64(sys.Blocks) * 512
			if sys.Nlink > 1 && !fi.IsDir() {
				k := inode{uint64(sys.Dev), uint64(sys.Ino)}
				if seen[k] {
					size = 0
				}
				seen[k] = true
			}
		}
		total += size
		if fn != nil {
			rel, _ := filepath.Rel(dir, p)
			fn(rel, size)
		}
		return nil
	})
	return total
}

type pkgSize struct {
	src, name string
	size      int64
}

// storeUsage returns a store's disk use and the size of each package (the
// sum of its recorded files).
func storeUsage(st *store.Store, seen map[inode]bool) (int64, []pkgSize, error) {
	if err := st.LoadDetails(); err != nil {
		return 0, nil, err
	}
	sizes := map[string]int64{}
	total := diskUsageSeen(st.Dir, seen, func(rel string, size int64) {
		if r, ok := strings.CutPrefix(rel, "root"+string(filepath.Separator)); ok {
			sizes[r] = size
		}
	})
	var pk []pkgSize
	for n, i := range st.State.Packages {
		var sum int64
		for _, f := range i.Files {
			sum += sizes[strings.TrimPrefix(filepath.Clean(f), "/")]
		}
		pk = append(pk, pkgSize{st.Src.Name, n, sum})
	}
	return total, pk, nil
}

func cmdDu(a *App) error {
	stores, err := a.existingStores()
	if err != nil {
		return err
	}
	if len(stores) == 0 {
		ui.Info("no stores")
		return nil
	}
	var all []pkgSize
	var total int64
	w := ui.Table(os.Stdout)
	fmt.Fprintf(w, "%s\t%s\t%s\n", ui.Bold("STORE"), ui.Bold("SIZE"), ui.Bold("PACKAGES"))
	seen := map[inode]bool{} // files shared between stores count once, in the first
	for _, st := range stores {
		t, pk, err := storeUsage(st, seen)
		if err != nil {
			return fmt.Errorf("%s: %w", st.Src.Name, err)
		}
		total += t
		all = append(all, pk...)
		fmt.Fprintf(w, "%s\t%s\t%d\n", ui.Magenta(st.Src.Name), fetch.HumanSize(t), len(st.State.Packages))
	}
	if len(stores) > 1 {
		fmt.Fprintf(w, "%s\t%s\t\n", ui.Bold("total"), fetch.HumanSize(total))
	}
	w.Flush()
	top := a.Opts.Int(10, "top")
	if top <= 0 || len(all) == 0 {
		return nil
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].size != all[j].size {
			return all[i].size > all[j].size
		}
		return all[i].src+":"+all[i].name < all[j].src+":"+all[j].name
	})
	if len(all) > top {
		all = all[:top]
	}
	fmt.Printf("\n%s\n", ui.Bold("Biggest packages"))
	w = ui.Table(os.Stdout)
	for _, p := range all {
		fmt.Fprintf(w, "  %s\t%s\t%s\n", fetch.HumanSize(p.size), ui.Magenta(p.src), p.name)
	}
	return w.Flush()
}

// humanAge formats a duration coarsely ("3m", "5h", "2d").
func humanAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

func cmdStats(a *App) error {
	p := a.Cfg.Paths
	perStore := map[string]int64{}
	storesDir := p.StoresDir()
	data := diskUsage(p.Data, func(rel string, size int64) {
		abs := filepath.Join(p.Data, rel)
		if r, ok := strings.CutPrefix(abs, storesDir+string(filepath.Separator)); ok {
			name, _, _ := strings.Cut(r, string(filepath.Separator))
			perStore[name] += size
		}
	})
	cache := diskUsage(p.Cache, nil)

	type row struct {
		src                    *config.Source
		store                  bool
		pkgs, explicit, indexN int
		index                  time.Time
	}
	var rows []row
	nStores, nPkgs, nExplicit := 0, 0, 0
	for _, s := range a.Cfg.Sources {
		r := row{src: s}
		if store.Exists(p, s.Name) {
			st, err := store.Open(a.Env, s)
			if err != nil {
				return err
			}
			r.store = true
			nStores++
			for _, i := range st.State.Packages {
				r.pkgs++
				if i.Explicit {
					r.explicit++
				}
			}
			nPkgs += r.pkgs
			nExplicit += r.explicit
		}
		if fi, err := os.Stat(backend.IndexPath(p, s.Name)); err == nil {
			r.index = fi.ModTime()
			if ix, err := a.Index(s.Name); err == nil {
				r.indexN = ix.Len()
			}
		}
		rows = append(rows, r)
	}
	w := ui.Table(os.Stdout)
	fmt.Fprintf(w, "Stores\t%d\n", nStores)
	fmt.Fprintf(w, "Packages\t%d (%d explicit, %d dependencies)\n", nPkgs, nExplicit, nPkgs-nExplicit)
	fmt.Fprintf(w, "Host programs\t%d\n", len(a.Global.Programs))
	fmt.Fprintf(w, "Exported commands\t%d\n", len(a.Global.Shims))
	fmt.Fprintf(w, "Native installs\t%d\n", len(a.Global.Native))
	fmt.Fprintf(w, "Data\t%s\t%s\n", fetch.HumanSize(data), ui.Dim(p.Data))
	fmt.Fprintf(w, "Cache\t%s\t%s\n", fetch.HumanSize(cache), ui.Dim(p.Cache))
	w.Flush()
	fmt.Println()
	w = ui.Table(os.Stdout)
	fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", ui.Bold("SOURCE"), ui.Bold("PACKAGES"), ui.Bold("EXPLICIT"),
		ui.Bold("STORE SIZE"), ui.Bold("INDEX"), ui.Bold("UPDATED"))
	now := time.Now()
	for _, r := range rows {
		name := ui.Magenta(r.src.Name)
		if !r.src.Enabled {
			name += ui.Dim(" (disabled)")
		}
		pk, ex, sz := ui.Dim("-"), ui.Dim("-"), ui.Dim("-")
		if r.store {
			pk, ex, sz = strconv.Itoa(r.pkgs), strconv.Itoa(r.explicit), fetch.HumanSize(perStore[r.src.Name])
		}
		idx, upd := ui.Dim("-"), ui.Dim("never")
		if !r.index.IsZero() {
			idx = strconv.Itoa(r.indexN)
			upd = humanAge(now.Sub(r.index))
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", name, pk, ex, sz, idx, upd)
	}
	return w.Flush()
}

// ---------------------------------------------------------------- diff

// genChange is one difference between two package sets.
type genChange struct {
	Name     string
	Old, New string // versions ("" = absent)
}

// diffStates compares two package sets by name.
func diffStates(a, b map[string]*store.Installed) (added, removed, changed []genChange) {
	for n, ib := range b {
		if ia := a[n]; ia == nil {
			added = append(added, genChange{n, "", ib.Pkg.Version})
		} else if ia.Pkg.Version != ib.Pkg.Version {
			changed = append(changed, genChange{n, ia.Pkg.Version, ib.Pkg.Version})
		}
	}
	for n, ia := range a {
		if b[n] == nil {
			removed = append(removed, genChange{n, ia.Pkg.Version, ""})
		}
	}
	for _, l := range [][]genChange{added, removed, changed} {
		sort.Slice(l, func(i, j int) bool { return l[i].Name < l[j].Name })
	}
	return added, removed, changed
}

func cmdDiff(a *App) error {
	if len(a.Opts.Pos) < 2 || len(a.Opts.Pos) > 3 {
		return errors.New("usage: lpm diff <source> <generation> [generation]")
	}
	s := a.Cfg.Source(a.Opts.Pos[0])
	if s == nil || !store.Exists(a.Cfg.Paths, s.Name) {
		return fmt.Errorf("no store %q", a.Opts.Pos[0])
	}
	st, err := store.Open(a.Env, s)
	if err != nil {
		return err
	}
	load := func(arg string) (*store.State, string, error) {
		if arg == "current" || arg == "now" {
			return st.State, fmt.Sprintf("current (%d)", st.State.Generation), nil
		}
		n, err := strconv.Atoi(arg)
		if err != nil {
			return nil, "", fmt.Errorf("invalid generation %q (see `lpm generations %s`)", arg, s.Name)
		}
		gs, err := st.LoadGeneration(n)
		if err != nil {
			return nil, "", fmt.Errorf("%v (see `lpm generations %s`)", err, s.Name)
		}
		return gs, strconv.Itoa(n), nil
	}
	ga, la, err := load(a.Opts.Pos[1])
	if err != nil {
		return err
	}
	bArg := "current"
	if len(a.Opts.Pos) == 3 {
		bArg = a.Opts.Pos[2]
	}
	gb, lb, err := load(bArg)
	if err != nil {
		return err
	}
	added, removed, changed := diffStates(ga.Packages, gb.Packages)
	fmt.Println(ui.Bold(fmt.Sprintf("%s: generation %s → %s", s.Name, la, lb)))
	for _, c := range added {
		mark := ""
		if gb.Packages[c.Name].Explicit {
			mark = ui.Dim(" (explicit)")
		}
		fmt.Printf("%s %s %s%s\n", ui.Green("+"), c.Name, ui.Green(c.New), mark)
	}
	for _, c := range removed {
		fmt.Printf("%s %s %s\n", ui.Red("-"), c.Name, ui.Dim(c.Old))
	}
	for _, c := range changed {
		dir := "→"
		if st.Scheme.Compare(c.New, c.Old) < 0 {
			dir = ui.Yellow("↓")
		}
		fmt.Printf("%s %s %s %s %s\n", ui.Yellow("~"), c.Name, ui.Dim(c.Old), dir, ui.Green(c.New))
	}
	if len(added)+len(removed)+len(changed) == 0 {
		fmt.Println("no differences")
	} else if !ui.Quiet {
		fmt.Printf("%d added, %d removed, %d changed\n", len(added), len(removed), len(changed))
	}
	return nil
}

// ---------------------------------------------------------------- man

var manDirs = []string{"usr/share/man", "usr/man", "usr/local/share/man"}

// splitManFile splits a man page file name into page name and section
// ("jq.1.gz" -> "jq", "1"); ok is false for other files.
func splitManFile(base string) (name, sec string, ok bool) {
	for _, ext := range []string{".gz", ".bz2", ".xz", ".zst", ".lzma", ".Z"} {
		if r, cut := strings.CutSuffix(base, ext); cut {
			base = r
			break
		}
	}
	i := strings.LastIndexByte(base, '.')
	if i <= 0 || i == len(base)-1 {
		return "", "", false
	}
	name, sec = base[:i], base[i+1:]
	if c := sec[0]; !(c >= '0' && c <= '9' || c == 'n' || c == 'l') {
		return "", "", false
	}
	return name, sec, true
}

// manSection returns the section of a man page file for page name
// ("jq.1.gz" -> "1"), or "" if base is not a page of that name.
func manSection(base, name string) string {
	if n, sec, ok := splitManFile(base); ok && n == name {
		return sec
	}
	return ""
}

// manTitle turns a page file name into "name(section)".
func manTitle(base string) string {
	n, sec, _ := splitManFile(base)
	return n + "(" + sec + ")"
}

// sectionRank orders sections the way man does by default.
func sectionRank(sec string) int {
	order := "18623457"
	if i := strings.IndexByte(order, sec[0]); i >= 0 {
		return i
	}
	return len(order)
}

func globEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(s)
}

// findManPages returns store-relative paths of man pages called name in a
// store root (section "" = any), best first.
func findManPages(root, name, section string) []string {
	type page struct {
		rel, sec string
	}
	var pages []page
	for _, d := range manDirs {
		dir := "man*"
		if section != "" {
			dir = "man" + globEscape(section) + "*"
		}
		hits, _ := filepath.Glob(filepath.Join(root, d, dir, globEscape(name)+".*"))
		for _, h := range hits {
			sec := manSection(filepath.Base(h), name)
			if sec == "" || section != "" && !strings.HasPrefix(sec, section) {
				continue
			}
			rel, _ := filepath.Rel(root, h)
			pages = append(pages, page{rel, sec})
		}
	}
	sort.SliceStable(pages, func(i, j int) bool { return sectionRank(pages[i].sec) < sectionRank(pages[j].sec) })
	out := make([]string, len(pages))
	for i, p := range pages {
		out[i] = p.rel
	}
	return out
}

// packageManPages returns the man pages a package installed, best first.
func packageManPages(inst *store.Installed, section string) []string {
	type page struct {
		rel, sec string
	}
	var pages []page
	for _, f := range inst.Files {
		f = strings.TrimPrefix(f, "/")
		for _, d := range manDirs {
			r, ok := strings.CutPrefix(f, d+"/man")
			if !ok || !strings.Contains(r, "/") {
				continue
			}
			_, sec, ok := splitManFile(filepath.Base(f))
			if !ok || section != "" && !strings.HasPrefix(sec, section) {
				continue
			}
			pages = append(pages, page{f, sec})
		}
	}
	sort.SliceStable(pages, func(i, j int) bool {
		if ri, rj := sectionRank(pages[i].sec), sectionRank(pages[j].sec); ri != rj {
			return ri < rj
		}
		return pages[i].rel < pages[j].rel
	})
	out := make([]string, len(pages))
	for i, p := range pages {
		out[i] = p.rel
	}
	return out
}

// resolveInStore follows symbolic links of a store-relative path inside the
// store root (absolute targets are relative to the root).
func resolveInStore(root, rel string) (string, error) {
	p := filepath.Join(root, rel)
	for i := 0; i < 20; i++ {
		fi, err := os.Lstat(p)
		if err != nil {
			return "", err
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			return p, nil
		}
		t, err := os.Readlink(p)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(t) {
			p = filepath.Join(root, t)
		} else {
			p = filepath.Join(filepath.Dir(p), t)
		}
		if !strings.HasPrefix(p, root+string(filepath.Separator)) {
			return "", fmt.Errorf("%s points outside the store", rel)
		}
	}
	return "", fmt.Errorf("%s: too many levels of symbolic links", rel)
}

// readManPage returns the decompressed page at rel, following roff ".so"
// includes (pages that only point at another page) inside the store.
func readManPage(root, rel string) ([]byte, error) {
	for i := 0; i < 5; i++ {
		p, err := resolveInStore(root, rel)
		if err != nil {
			return nil, err
		}
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		r, err := archive.Decompress(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(r, 64<<20))
		r.Close()
		f.Close()
		if err != nil {
			return nil, err
		}
		line, _, _ := bytes.Cut(bytes.TrimSpace(b), []byte("\n"))
		target, ok := bytes.CutPrefix(line, []byte(".so "))
		if !ok || bytes.Count(bytes.TrimSpace(b), []byte("\n")) > 2 {
			return b, nil
		}
		// ".so man1/other.1" is relative to the man directory
		t := strings.TrimSpace(string(target))
		mandir := filepath.Dir(filepath.Dir(rel))
		next := filepath.Join(mandir, t)
		if _, err := os.Lstat(filepath.Join(root, next)); err != nil {
			// compressed target
			matches, _ := filepath.Glob(filepath.Join(root, globEscape(next)+".*"))
			if len(matches) == 0 {
				return b, nil
			}
			next, _ = filepath.Rel(root, matches[0])
		}
		rel = next
	}
	return nil, fmt.Errorf("%s: too many .so includes", rel)
}

func cmdMan(a *App) error {
	pos := a.Opts.Pos
	section := ""
	if len(pos) == 2 && pos[0] != "" && (pos[0][0] >= '0' && pos[0][0] <= '9' || pos[0] == "n" || pos[0] == "l") {
		section, pos = pos[0], pos[1:]
	}
	if len(pos) != 1 {
		return errors.New("usage: lpm man [section] <command|package>")
	}
	sp, err := a.spec(pos[0])
	if err != nil {
		return err
	}
	name := sp.Name
	// stores to search: the exporting store first
	var srcs []*config.Source
	if sh := a.Global.Shims[name]; sh != nil && sp.Source == "" {
		if s := a.Cfg.Source(sh.Source); s != nil {
			srcs = append(srcs, s)
		}
	}
	for _, s := range a.Cfg.Sources {
		if (sp.Source == "" || s.Name == sp.Source) && (len(srcs) == 0 || srcs[0] != s) {
			srcs = append(srcs, s)
		}
	}
	var stores []*store.Store
	for _, s := range srcs {
		if !store.Exists(a.Cfg.Paths, s.Name) {
			continue
		}
		st, err := store.Open(a.Env, s)
		if err != nil {
			return err
		}
		stores = append(stores, st)
	}
	var st *store.Store
	var rel string
	for _, x := range stores {
		if pages := findManPages(x.Root, name, section); len(pages) > 0 {
			st, rel = x, pages[0]
			break
		}
	}
	if st == nil {
		// a package name: its first page
		for _, x := range stores {
			inst := x.State.Packages[name]
			if inst == nil {
				continue
			}
			if err := x.LoadDetails(); err != nil {
				return err
			}
			if pages := packageManPages(inst, section); len(pages) > 0 {
				st, rel = x, pages[0]
				if len(pages) > 1 && !ui.Quiet {
					var other []string
					for _, p := range pages[1:] {
						other = append(other, manTitle(filepath.Base(p)))
					}
					ui.Info("%s also has: %s", name, strings.Join(other, " "))
				}
				break
			}
		}
	}
	if st == nil {
		what := name
		if section != "" {
			what += " in section " + section
		}
		hint := ""
		for _, x := range stores {
			if x.Src.Backend == "apk" {
				hint = " (Alpine ships man pages in -doc packages, e.g. " + x.Src.Name + ":" + name + "-doc)"
			}
		}
		return fmt.Errorf("no man page for %s in any store%s", what, hint)
	}
	if a.Opts.Bool("w", "path") {
		fmt.Println(filepath.Join(st.Root, rel))
		return nil
	}
	text, err := readManPage(st.Root, rel)
	if err != nil {
		return err
	}
	return showManPage(name, text)
}

// showManPage displays roff source with the host's man, or prints it raw
// (through $PAGER on a terminal) when man is missing.
func showManPage(name string, text []byte) error {
	if manBin, err := exec.LookPath("man"); err == nil {
		f, err := os.CreateTemp("", "lpm-man-*."+strings.NewReplacer("/", "_").Replace(name))
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		if _, err := f.Write(text); err != nil {
			f.Close()
			return err
		}
		f.Close()
		cmd := exec.Command(manBin, "-l", f.Name())
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				return &ExitError{ee.ExitCode()}
			}
			return err
		}
		return nil
	}
	if pager := os.Getenv("PAGER"); pager != "" && isTerminal(os.Stdout) {
		cmd := exec.Command("/bin/sh", "-c", pager)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(text), os.Stdout, os.Stderr
		if err := cmd.Run(); err == nil {
			return nil
		}
	}
	_, err := os.Stdout.Write(text)
	return err
}

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
