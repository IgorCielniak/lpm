package cli

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/IgorCielniak/lpm/internal/arch"
	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/export"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/native"
	"github.com/IgorCielniak/lpm/internal/runtime"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/sysnap"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	register(&command{Name: "list", Dry: readOnly, Aliases: []string{"ls", "l"}, Args: "[-s source] [--all] [--native] [--json]",
		Help: "List installed packages (stores, plus packages lpm installed natively, plus /opt on Linux From Scratch)\n\n" +
			"Only the packages you installed are shown; -a/--all (or --deps) adds the dependencies\n" +
			"they pulled in, marked (dep).", Run: cmdList})
	register(&command{Name: "files", Dry: readOnly, Args: "<package>", Help: "List files installed by a package", Run: cmdFiles})
	register(&command{Name: "owns", Dry: readOnly, Aliases: []string{"which"}, Args: "<path|command>",
		Help: "Find which store package owns a file or provides a command", Run: cmdOwns})
	register(&command{Name: "sources", Dry: dryRefused, DrySub: map[string]dryMode{"": readOnly, "list": readOnly, "ls": readOnly}, Aliases: []string{"repos"}, Lock: true,
		Args: "[list | enable <name> | disable <name> | rm <name> | add <name> --backend B --url U [--suite S] [--components a,b] [--priority N] [--flavor F] [--keys k1.asc,k2.asc] [--insecure] | set <name> key=value...]",
		Help: "Show or edit package sources", Run: cmdSources})
	register(&command{Name: "rollback", Dry: dryRun, Lock: true, Args: "<source> [--to N]",
		Help: "Return a store to its previous generation (packages come from the download cache)", Run: cmdRollback})
	register(&command{Name: "generations", DryFor: Unless(readOnly, "convert"), Aliases: []string{"gens"}, Lock: true, Args: "<source> [--convert]",
		Help: "List saved generations of a store\n\n" +
			"On btrfs a store root is a subvolume and every generation keeps a read-only snapshot of\n" +
			"it (marked \"snapshot\"): rolling back to one swaps the trees instantly, without the\n" +
			"package cache. Stores created before lpm did this are converted with --convert (a copy\n" +
			"with reflinks; earlier generations get no snapshot). LPM_STORE_SUBVOLUMES=0 turns it off.",
		Run: cmdGenerations})
	register(&command{Name: "repair", Dry: dryRun, Lock: true, Args: "<source> [--scripts]",
		Help: "Re-extract every package of a store (after an interrupted transaction or damaged files)\n\nPackages come from the cache or are downloaded again. Maintainer scripts are not re-run unless --scripts is given.",
		Run:  cmdRepair})
	register(&command{Name: "clean", Lock: true, Args: "[--all]",
		Help: "Delete cached package files (--all also drops indexes and metadata)", Run: cmdClean})
	register(&command{Name: "destroy", Lock: true, Args: "<source>",
		Help: "Delete a store with everything installed in it", Run: cmdDestroy})
	register(&command{Name: "doctor", DryFor: Unless(readOnly, "fix", "proot"), Aliases: []string{"status"}, Lock: true, Args: "[--fix] [--proot]", Help: "Check the environment and show what lpm detected\n\n--fix fetches proot when no isolating runtime exists, rewrites shims, adds the bin directory to\nPATH in your shell startup files, removes exports of removed packages and stale temporary files,\nand downloads missing indexes; --proot forces fetching proot.", Run: cmdDoctor})
	register(&command{Name: "version", Dry: readOnly, Help: "Print the version", Run: func(a *App) error {
		// a binary named getod… (v0.3.x) says so: its self-update only
		// accepts a new binary printing "getod …"
		name := "lpm"
		if strings.HasPrefix(filepath.Base(os.Args[0]), "getod") {
			name = "getod"
		}
		fmt.Printf("%s %s (%s)\n", name, Version, arch.Host())
		return nil
	}})
	register(&command{Name: "completion", Dry: readOnly, Args: "<bash|zsh|fish>", Help: "Print a shell completion script", Run: cmdCompletion})
}

type listRow struct {
	Source   string `json:"source"`
	Name     string `json:"name"`
	Version  string `json:"version"`
	Explicit bool   `json:"explicit"`
}

func cmdList(a *App) error {
	var rows []listRow
	all := a.Opts.Bool("all", "a") || a.Opts.Bool("deps")
	hidden := 0
	if !a.Opts.Bool("native") {
		srcs, err := a.sourcesWithStores(nil)
		if err != nil {
			return err
		}
		for _, s := range srcs {
			if inst, ok := store.InstalledList(a.Cfg.Paths, s.Name); ok {
				for _, i := range inst {
					if i.Explicit || all {
						rows = append(rows, listRow{s.Name, i.Name, i.Version, i.Explicit})
					} else {
						hidden++
					}
				}
				continue
			}
			st, err := store.Open(a.Env, s)
			if err != nil {
				return err
			}
			for _, n := range st.Names() {
				i := st.State.Packages[n]
				if !all && !i.Explicit {
					hidden++
					continue
				}
				rows = append(rows, listRow{st.Src.Name, n, i.Pkg.Version, i.Explicit})
			}
		}
	}
	if a.Opts.Value("s", "source") == "" {
		for _, r := range a.Global.SortedNative() {
			rows = append(rows, listRow{"native", r.Name, r.Manager, true})
		}
		keys := make([]string, 0, len(a.Global.Programs))
		for k := range a.Global.Programs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			rows = append(rows, listRow{"program", k, a.Global.Programs[k].Version, true})
		}
		if a.Native().LFS && !a.Opts.Bool("native") {
			if pkgs, err := a.OptLayout().List(); err == nil {
				for _, p := range pkgs {
					switch {
					case p.Script:
						rows = append(rows, listRow{"opt", "scripts/" + p.Name, "script", true})
					case p.Managed:
						rows = append(rows, listRow{"opt", p.Name, p.Current, true})
					}
				}
			}
		}
	}
	if a.Opts.Bool("json") {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(append([]listRow{}, rows...)) // [] rather than null
	}
	if len(rows) == 0 && hidden == 0 {
		ui.Info("Nothing installed yet")
		return nil
	}
	w := ui.Table(os.Stdout)
	for _, r := range rows {
		mark := ""
		if !r.Explicit {
			mark = ui.Dim(" (dep)")
		}
		fmt.Fprintf(w, "%s\t%s%s\t%s\n", ui.Magenta(r.Source), ui.Bold(r.Name), mark, ui.Green(r.Version))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if hidden > 0 && !ui.Quiet {
		what := "1 dependency"
		if hidden != 1 {
			what = fmt.Sprintf("%d dependencies", hidden)
		}
		fmt.Println(ui.Dim("(" + what + " not shown; lpm list --all shows them)"))
	}
	return nil
}

func cmdFiles(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm files <package>")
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
	files := append([]string{}, inst.Files...)
	sort.Strings(files)
	host := a.Opts.Bool("host")
	for _, f := range files {
		if host {
			fmt.Println(filepath.Join(st.Root, f))
		} else {
			fmt.Println("/" + f)
		}
	}
	return nil
}

func cmdOwns(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm owns <path|command>")
	}
	q := a.Opts.Pos[0]
	if sh := a.Global.Shims[q]; sh != nil {
		fmt.Printf("%s is exported from %s:%s\n", q, sh.Source, sh.Package)
		return nil
	}
	stores, err := a.storesNamed(nil) // the argument is a path, not a source
	if err != nil {
		return err
	}
	found := false
	for _, st := range stores {
		rel := q
		if abs, err := filepath.Abs(q); err == nil && strings.HasPrefix(abs, st.Root+"/") {
			rel = strings.TrimPrefix(abs, st.Root)
		}
		if !strings.Contains(rel, "/") {
			for _, d := range []string{"usr/bin/", "bin/", "usr/sbin/", "sbin/"} {
				if o := st.Owner(d + rel); o != "" {
					fmt.Printf("%s:%s provides /%s%s\n", st.Src.Name, o, d, rel)
					found = true
				}
			}
			continue
		}
		if o := st.Owner(rel); o != "" {
			fmt.Printf("%s is owned by %s:%s\n", q, st.Src.Name, o)
			found = true
		}
	}
	if !found {
		return fmt.Errorf("no store package owns %s", q)
	}
	return nil
}

func cmdSources(a *App) error {
	sub := "list"
	if len(a.Opts.Pos) > 0 {
		sub = a.Opts.Pos[0]
	}
	args := a.Opts.Pos
	if len(args) > 0 {
		args = args[1:]
	}
	need := func() (*config.Source, error) {
		if len(args) == 0 {
			return nil, fmt.Errorf("usage: lpm sources %s <name>", sub)
		}
		s := a.Cfg.Source(args[0])
		if s == nil {
			return nil, fmt.Errorf("unknown source %q", args[0])
		}
		return s, nil
	}
	switch sub {
	case "list", "ls":
		w := ui.Table(os.Stdout)
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", ui.Bold("NAME"), ui.Bold("STATUS"), ui.Bold("BACKEND"), ui.Bold("PRIO"), ui.Bold("PACKAGES"), ui.Bold("URL"))
		for _, s := range a.Cfg.Sources {
			status := ui.Green("enabled")
			if !s.Enabled {
				status = ui.Dim("disabled")
			}
			n := ui.Dim("not synced")
			if ix, err := a.Index(s.Name); err == nil {
				n = strconv.Itoa(ix.Len())
			}
			if store.Exists(a.Cfg.Paths, s.Name) {
				n += ui.Cyan(" (store)")
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\n", s.Name, status, s.Backend, s.Priority, n, ui.Dim(s.Expand(s.URL, "{repo}")))
		}
		return w.Flush()
	case "enable", "disable":
		s, err := need()
		if err != nil {
			return err
		}
		s.Enabled = sub == "enable"
		if s.Enabled && s.ArchName() == "" {
			ui.Warn("%s does not publish packages for %s", s.Name, arch.Host())
		}
		return a.Cfg.Save()
	case "rm", "remove":
		s, err := need()
		if err != nil {
			return err
		}
		if store.Exists(a.Cfg.Paths, s.Name) {
			return fmt.Errorf("source %s still has a store; run `lpm destroy %s` first", s.Name, s.Name)
		}
		var out []*config.Source
		for _, x := range a.Cfg.Sources {
			if x != s {
				out = append(out, x)
			}
		}
		a.Cfg.Sources = out
		os.Remove(backend.IndexPath(a.Cfg.Paths, s.Name))
		return a.Cfg.Save()
	case "add":
		if len(args) == 0 {
			return errors.New("usage: lpm sources add <name> --backend B --url U [...]")
		}
		if a.Cfg.Source(args[0]) != nil {
			return fmt.Errorf("source %s already exists", args[0])
		}
		s := &config.Source{Name: args[0], Backend: a.Opts.Value("backend"), URL: a.Opts.Value("url"),
			Suite: a.Opts.Value("suite"), Flavor: a.Opts.Value("flavor"), Arch: a.Opts.Value("arch"),
			Priority: a.Opts.Int(50, "priority"), Enabled: true, Runtime: "auto", Verify: "strict"}
		if c := a.Opts.Value("components"); c != "" {
			s.Components = strings.Split(c, ",")
		}
		if k := a.Opts.Value("keys"); k != "" {
			for _, f := range strings.Split(k, ",") {
				abs, err := filepath.Abs(f)
				if err != nil {
					return err
				}
				if _, err := os.Stat(abs); err != nil {
					return fmt.Errorf("key file: %w", err)
				}
				s.Keys = append(s.Keys, abs)
			}
		}
		if s.Flavor == "" {
			s.Flavor = s.Name
		}
		if _, err := backend.Get(s.Backend); err != nil || s.URL == "" {
			return fmt.Errorf("--backend (one of %s) and --url are required", strings.Join(backend.Names(), ", "))
		}
		if a.Opts.Bool("insecure") {
			s.Verify = "hash"
		}
		a.Cfg.Sources = append(a.Cfg.Sources, s)
		if err := a.Cfg.Save(); err != nil {
			return err
		}
		ui.Info("added %s; run `lpm update %s`", s.Name, s.Name)
		return nil
	case "set":
		s, err := need()
		if err != nil {
			return err
		}
		for _, kv := range args[1:] {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				return fmt.Errorf("expected key=value, got %q", kv)
			}
			switch k {
			case "url":
				s.URL = v
			case "suite":
				s.Suite = v
			case "priority":
				n, err := strconv.Atoi(v)
				if err != nil {
					return err
				}
				s.Priority = n
			case "components":
				s.Components = strings.Split(v, ",")
			case "runtime":
				s.Runtime = v
			case "verify":
				s.Verify = v
			case "arch":
				s.Arch = v
			case "mirrors":
				s.Mirrors = strings.Split(v, ",")
			case "keys":
				s.Keys = strings.Split(v, ",")
			default:
				return fmt.Errorf("unknown key %q", k)
			}
		}
		return a.Cfg.Save()
	}
	return fmt.Errorf("unknown sources subcommand %q", sub)
}

func cmdGenerations(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm generations <source>")
	}
	s := a.Cfg.Source(a.Opts.Pos[0])
	if s == nil || !store.Exists(a.Cfg.Paths, a.Opts.Pos[0]) {
		return fmt.Errorf("no store %q", a.Opts.Pos[0])
	}
	st, err := store.Open(a.Env, s)
	if err != nil {
		return err
	}
	if a.Opts.Bool("convert") {
		if st.Subvolume() {
			ui.Info("%s: the store root is already a btrfs subvolume", s.Name)
			return nil
		}
		if err := st.ConvertToSubvolume(); err != nil {
			return err
		}
		ui.Info("%s: the store root is now a btrfs subvolume; generation %d has a snapshot", s.Name, st.State.Generation)
		return nil
	}
	snaps := map[int]bool{}
	for _, g := range st.SnapshotGenerations() {
		snaps[g] = true
	}
	for _, g := range st.Generations() {
		gs, err := st.LoadGeneration(g)
		if err != nil {
			continue
		}
		var exp []string
		for n, i := range gs.Packages {
			if i.Explicit {
				exp = append(exp, n)
			}
		}
		sort.Strings(exp)
		cur := ""
		if g == st.State.Generation {
			cur = ui.Green(" (current)")
		}
		snap := ""
		if snaps[g] {
			snap = ui.Cyan("  snapshot")
		}
		fmt.Printf("%4d%s%s  %d packages  %s\n", g, cur, snap, len(gs.Packages), ui.Dim(strings.Join(exp, " ")))
	}
	return nil
}

func cmdRollback(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm rollback <source> [--to N]")
	}
	s := a.Cfg.Source(a.Opts.Pos[0])
	if s == nil || !store.Exists(a.Cfg.Paths, a.Opts.Pos[0]) {
		return fmt.Errorf("no store %q", a.Opts.Pos[0])
	}
	st, err := store.Open(a.Env, s)
	if err != nil {
		return err
	}
	target := a.Opts.Int(st.State.Generation-1, "to")
	if target < 1 {
		return errors.New("no earlier generation")
	}
	plan, err := st.PlanRollback(target)
	if err != nil {
		return err
	}
	if plan.Empty() {
		ui.Info("generation %d has the same packages", target)
		return nil
	}
	how := "packages from the cache"
	if st.CanRestore(target) {
		how = "btrfs snapshot, instant"
	}
	fmt.Printf("Rolling %s back to generation %d (%s):\n", s.Name, target, how)
	for _, p := range plan.Install {
		fmt.Printf("  %s %s %s\n", ui.Green("install"), p.Name, p.Version)
	}
	for _, n := range plan.Remove {
		fmt.Printf("  %s %s\n", ui.Red("remove"), n)
	}
	if a.dry() || !ui.Confirm("Proceed?") {
		return nil
	}
	return a.applyRollback(st, plan, "rollback")
}

// dirSize adds up regular files, leaving out store generation snapshots
// (generations/N.root), which share their data with the store.
func dirSize(p string) int64 {
	var n int64
	filepath.Walk(p, func(path string, fi os.FileInfo, err error) error {
		if err == nil && fi.IsDir() && strings.HasSuffix(path, ".root") && filepath.Base(filepath.Dir(path)) == "generations" {
			return filepath.SkipDir
		}
		if err == nil && fi.Mode().IsRegular() {
			n += fi.Size()
		}
		return nil
	})
	return n
}

func cmdClean(a *App) error {
	dirs := []string{a.Cfg.Paths.PkgCacheDir()}
	if a.Opts.Bool("all") {
		dirs = append(dirs, a.Cfg.Paths.HTTPCacheDir(), a.Cfg.Paths.IndexDir())
	}
	var freed int64
	for _, d := range dirs {
		freed += dirSize(d)
		if err := os.RemoveAll(d); err != nil {
			return err
		}
	}
	ui.Info("freed %s", fetch.HumanSize(freed))
	ui.Info("note: `lpm rollback` needs cached packages; old generations without a btrfs snapshot can no longer be restored")
	return nil
}

func cmdDestroy(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm destroy <source>")
	}
	s := a.Cfg.Source(a.Opts.Pos[0])
	if s == nil || !store.Exists(a.Cfg.Paths, a.Opts.Pos[0]) {
		return fmt.Errorf("no store %q", a.Opts.Pos[0])
	}
	st, err := store.Open(a.Env, s)
	if err != nil {
		return err
	}
	size := dirSize(st.Dir)
	if !ui.Confirm(fmt.Sprintf("Delete the %s store (%d packages, %s)?", s.Name, len(st.State.Packages), fetch.HumanSize(size))) {
		return &ExitError{Code: 1}
	}
	export.RemoveShims(a.Global, a.Cfg.Paths, s.Name, "")
	export.RemoveDesktop(a.Global, s.Name, "")
	if err := st.Destroy(); err != nil {
		return err
	}
	return a.saveGlobal()
}

func cmdDoctor(a *App) error {
	ok := func(b bool) string {
		if b {
			return ui.Green("✓")
		}
		return ui.Yellow("!")
	}
	osr := native.ReadOSRelease("")
	fmt.Printf("%s lpm %s on %s (%s)\n", ok(true), Version, cmp.Or(osr.PrettyName, "unknown OS"), arch.Host())
	if a.Cfg.Paths.Termux {
		fmt.Printf("%s Termux detected (prefix %s)\n", ok(true), a.Cfg.Paths.TermuxPrefix)
	}
	d := a.Native()
	if d.Manager != nil {
		fmt.Printf("%s native package manager: %s (%s)\n", ok(true), d.Manager.Name, d.Reason)
		if d.Manager.Note != "" {
			fmt.Printf("  %s\n", ui.Yellow(d.Manager.Note))
		}
		if d.Manager.NeedsRoot {
			esc, err := native.Escalator(a.Cfg.Settings.Escalate)
			if err != nil {
				fmt.Printf("%s privilege escalation: %v\n", ok(false), err)
			} else if len(esc) > 0 {
				fmt.Printf("%s privilege escalation: %s\n", ok(true), esc[0])
			} else {
				fmt.Printf("%s running as root\n", ok(true))
			}
		}
	} else if d.LFS {
		fmt.Printf("%s Linux From Scratch: no distribution package manager; system software lives in /opt\n", ok(true))
	} else {
		fmt.Printf("%s native package manager: none (%s)\n", ok(false), d.Reason)
	}
	for _, c := range doctorChecks { // /opt on an LFS host, the kernel's features, …
		c.Run(a)
	}
	if sm := a.Snapshots(); sm.Kind != sysnap.None {
		fmt.Printf("%s snapshots before host changes: %s (%s)\n", ok(true), sm.Kind, sm.Reason)
	} else {
		fmt.Printf("  snapshots before host changes: none (%s)\n", sm.Reason)
	}
	info := runtime.Info()
	avail := runtime.Available()
	fmt.Printf("%s runtimes: %v (default %s)\n", ok(avail[0] != runtime.Direct), avail, avail[0])
	for _, k := range []string{"bwrap", "proot"} {
		fmt.Printf("    %-6s %s\n", k, info[k])
	}
	if avail[0] == runtime.Direct || a.Opts.Bool("proot") {
		if a.Opts.Bool("fix") || a.Opts.Bool("proot") {
			if err := a.ensureProot(); err != nil {
				fmt.Printf("%s could not install proot: %v\n", ok(false), err)
			} else {
				fmt.Printf("%s proot installed to %s\n", ok(true), filepath.Join(a.Cfg.Paths.Data, "tools", "proot"))
			}
		} else {
			fmt.Println("    install bubblewrap or proot, or run `lpm doctor --fix` to fetch proot automatically")
		}
	}
	fmt.Printf("%s shim directory %s %s\n", ok(inPath(a.Cfg.Paths.Bin)), a.Cfg.Paths.Bin,
		map[bool]string{true: "is in PATH", false: "is NOT in PATH"}[inPath(a.Cfg.Paths.Bin)])
	fmt.Printf("%s config %s\n", ok(true), a.Cfg.Paths.ConfigFile())
	fmt.Printf("%s data   %s (%s)\n", ok(true), a.Cfg.Paths.Data, fetch.HumanSize(dirSize(a.Cfg.Paths.StoresDir())))
	fmt.Printf("%s cache  %s (%s)\n", ok(true), a.Cfg.Paths.Cache, fetch.HumanSize(dirSize(a.Cfg.Paths.Cache)))
	n := 0
	for _, s := range a.Cfg.Sources {
		if s.Enabled {
			n++
		}
	}
	fmt.Printf("%s %d of %d sources enabled for %s\n", ok(n > 0), n, len(a.Cfg.Sources), arch.Host())
	if err := a.doctorRepairs(a.Opts.Bool("fix")); err != nil { // PATH, dangling shims, temp files, indexes
		return err
	}
	if fixed := export.RewriteShims(a.Global, a.Cfg.Paths); fixed > 0 && a.Opts.Bool("fix") {
		fmt.Printf("%s rewrote %d shims\n", ok(true), fixed)
	}
	return nil
}

func cmdCompletion(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm completion <bash|zsh|fish>")
	}
	s, err := completionScript(a.Opts.Pos[0]) // dynamic: calls `lpm __complete`
	if err != nil {
		return err
	}
	fmt.Print(s)
	return nil
}

func cmdRepair(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm repair <source>")
	}
	s := a.Cfg.Source(a.Opts.Pos[0])
	if s == nil || !store.Exists(a.Cfg.Paths, a.Opts.Pos[0]) {
		return fmt.Errorf("no store %q", a.Opts.Pos[0])
	}
	st, err := store.Open(a.Env, s)
	if err != nil {
		return err
	}
	plan := st.PlanRepair()
	if st.State.Pending != nil {
		ui.Info("%s: finishing interrupted transaction from %s", s.Name, st.State.Pending.Started.Format("2006-01-02 15:04"))
	}
	ui.Info("re-extracting %d packages into %s", len(plan.Install), st.Root)
	if a.dry() || !ui.Confirm("Proceed?") {
		return nil
	}
	o := store.ApplyOpts{Repair: true, NoScripts: !a.Opts.Bool("scripts"), Parallel: a.Cfg.Settings.Parallel, Progress: !ui.Quiet}
	if err := st.Apply(a.Ctx, plan, o); err != nil {
		return err
	}
	for _, inst := range st.State.Packages {
		if inst.Explicit {
			export.Shims(a.Global, a.Cfg.Paths, a.Cfg.Settings.ExportMode, s.Name, inst.Pkg.Name, export.Commands(commandFiles(st, inst)), false)
		}
	}
	ui.Info("%s repaired", s.Name)
	return a.saveGlobal()
}
