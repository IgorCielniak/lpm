package cli

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/export"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/lang"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/ui"
	"github.com/IgorCielniak/lpm/internal/version"
)

func init() {
	register(&command{Name: "remove", Dry: dryRun, Aliases: []string{"rm", "uninstall", "r"}, Lock: true,
		Args: "<package...> [--cascade] [--native] [-n] [-y]",
		Help: "Remove packages\n\n--cascade also removes packages depending on them. Unneeded dependencies are removed too (disable with --keep-deps).",
		Run:  cmdRemove})
	register(&command{Name: "autoremove", Dry: dryRun, Lock: true, Args: "[-s source]",
		Help: "Remove dependencies no explicitly installed package needs", Run: cmdAutoremove})
	register(&command{Name: "upgrade", Dry: dryRun, Aliases: []string{"up", "u"}, Lock: true, Args: "[source...] [--no-native] [--native-only] [--download-only] [-n] [-y]",
		Help: "Upgrade packages in every store and (with --native or by default) the host system\n\nRun `lpm update` first to fetch new indexes; --refresh does both.",
		Run:  cmdUpgrade})
}

// storeOf finds which store holds a package. Returns nil, nil if none.
func (a *App) storeOf(sp Spec) (*store.Store, error) {
	var found []*store.Store
	for _, s := range a.Cfg.Sources {
		if sp.Source != "" && s.Name != sp.Source {
			continue
		}
		if !store.Exists(a.Cfg.Paths, s.Name) {
			continue
		}
		st, err := store.Open(a.Env, s)
		if err != nil {
			return nil, err
		}
		if st.State.Packages[sp.Name] != nil {
			if err := st.LoadDetails(); err != nil {
				return nil, err
			}
			found = append(found, st)
		}
	}
	switch len(found) {
	case 0:
		return nil, nil
	case 1:
		return found[0], nil
	}
	var names []string
	for _, f := range found {
		names = append(names, f.Src.Name+":"+sp.Name)
	}
	return nil, fmt.Errorf("%s is installed in several stores; pick one of: %s", sp.Name, strings.Join(names, ", "))
}

func cmdRemove(a *App) error {
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: lpm remove <package...>")
	}
	byStore := map[string][]string{}
	stores := map[string]*store.Store{}
	var natives []string
	hosts := map[*HostPackages][]string{} // host packages (/opt on LFS …) to remove
	removeHost := func() error {
		for i := range hostPackages {
			h := &hostPackages[i]
			if names := hosts[h]; len(names) > 0 {
				if err := h.Remove(a, names); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, arg := range a.Opts.Pos {
		if pre, _, ok := strings.Cut(arg, ":"); ok && a.isHostPrefix(pre) {
			h, n, ok := a.hostPackage(arg)
			if !ok {
				return fmt.Errorf("%s is not installed", arg)
			}
			hosts[h] = append(hosts[h], n)
			continue
		}
		if kind, name, _, ok := lang.Parse(arg); ok {
			arg = lang.Key(kind, name) // lives in a store under its key
		}
		if kind, name, ok := extSpec(arg); ok {
			if kind == "aur" {
				rec := a.Global.AUR[name]
				if rec == nil {
					return fmt.Errorf("%s was not built from the AUR by lpm", name)
				}
				arg = rec.Store + ":" + name // an AUR package lives in its Arch store
			} else if key := a.extProgramKey(kind, name); key != "" {
				if err := a.removeProgram(key); err != nil {
					return err
				}
				continue
			} else {
				return fmt.Errorf("%s is not installed", arg)
			}
		}
		if r, ok := forge.Parse(arg); ok && a.Global.Programs[r.Key()] != nil {
			if err := a.removeProgram(r.Key()); err != nil {
				return err
			}
			continue
		} else if ok {
			arg = r.Key() // a source build lives in a store under its key
		}
		sp, err := a.spec(arg)
		if err != nil {
			return err
		}
		if sp.Source == "native" || a.Opts.Bool("native") {
			natives = append(natives, sp.Name)
			continue
		}
		st, err := a.storeOf(sp)
		if err != nil {
			return err
		}
		if st == nil {
			if h, n, ok := a.hostPackage(arg); ok { // Linux From Scratch: /opt is the system's package layout
				hosts[h] = append(hosts[h], n)
				continue
			}
			if rec := a.Global.Native[sp.Name]; rec != nil {
				natives = append(natives, sp.Name)
				continue
			}
			if d := a.Native(); d.Manager != nil && d.Manager.IsInstalled(sp.Name) {
				// lpm did not install it: touching the host system needs an explicit request
				return fmt.Errorf("%s was not installed by lpm (it belongs to %s); remove it with `lpm remove native:%s` if you really mean to", sp.Name, d.Manager.Name, sp.Name)
			}
			return fmt.Errorf("%s is not installed", sp.Name)
		}
		stores[st.Src.Name] = st
		byStore[st.Src.Name] = append(byStore[st.Src.Name], sp.Name)
	}
	type rmtx struct {
		st   *store.Store
		plan *store.Plan
	}
	var txs []rmtx
	for name, pkgs := range byStore {
		st := stores[name]
		plan, err := st.PlanRemove(pkgs, a.Opts.Bool("cascade"), !a.Opts.Bool("keep-deps"))
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		// never auto-remove base packages unless the store becomes empty
		txs = append(txs, rmtx{st, plan})
	}
	if len(txs) == 0 && len(natives) == 0 && len(hosts) > 0 {
		return removeHost() // shows the plan and asks itself
	}
	sort.Slice(txs, func(i, j int) bool { return txs[i].st.Src.Name < txs[j].st.Src.Name })
	if !ui.Quiet {
		for _, t := range txs {
			fmt.Printf("%s\n", ui.Bold(t.st.Src.Name))
			for _, n := range t.plan.Remove {
				fmt.Printf("  %s\t%s %s\n", ui.Red("remove"), n, ui.Dim(t.st.State.Packages[n].Pkg.Version))
			}
			if d := sizeDelta(t.st, t.plan); d != 0 {
				fmt.Printf("  disk: %s\n", ui.Bold(signedSize(d)))
			}
		}
		if len(natives) > 0 {
			fmt.Printf("%s\n", ui.Bold("native"))
			for _, n := range natives {
				fmt.Printf("  %s\t%s\n", ui.Red("remove"), n)
			}
		}
	}
	if a.dry() {
		return nil
	}
	if !ui.Confirm("Proceed?") {
		return &ExitError{Code: 1}
	}
	o := store.ApplyOpts{NoScripts: a.Opts.Bool("no-scripts")}
	for _, t := range txs {
		for _, n := range t.plan.Remove {
			export.RemoveShims(a.Global, a.Cfg.Paths, t.st.Src.Name, n)
			export.RemoveDesktop(a.Global, t.st.Src.Name, n)
		}
		if err := t.st.Remove(t.plan, o); err != nil {
			return err
		}
		if len(t.st.State.Packages) > 0 && onlyBase(t.st) && !ui.Quiet {
			ui.Info("%s store only holds base packages now; `lpm destroy %s` frees the space", t.st.Src.Name, t.st.Src.Name)
		}
	}
	if err := a.saveGlobal(); err != nil {
		return err
	}
	if len(natives) > 0 {
		r, err := a.nativeRunner()
		if err != nil {
			return err
		}
		r.Yes = true
		if err := r.Run("remove", natives...); err != nil {
			return err
		}
		a.noteNative("remove", natives)
		for _, n := range natives {
			delete(a.Global.Native, n)
		}
		if err := a.saveGlobal(); err != nil {
			return err
		}
	}
	return removeHost()
}

func onlyBase(st *store.Store) bool {
	for _, i := range st.State.Packages {
		if i.Explicit {
			return false
		}
	}
	return true
}

// existingStores opens the stores named by the positional arguments (or
// -s), or every existing store.
func (a *App) existingStores() ([]*store.Store, error) { return a.storesNamed(a.Opts.Pos) }

func (a *App) storesNamed(names []string) ([]*store.Store, error) {
	srcs, err := a.sourcesWithStores(names)
	if err != nil {
		return nil, err
	}
	var out []*store.Store
	for _, s := range srcs {
		st, err := store.Open(a.Env, s)
		if err != nil {
			if !s.Enabled {
				continue // a broken store of a disabled source is not fatal
			}
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// sourcesWithStores selects sources like storesNamed, keeping those that
// have a store, without opening them.
func (a *App) sourcesWithStores(names []string) ([]*config.Source, error) {
	srcs, err := a.sourcesFor()
	if err != nil {
		return nil, err
	}
	if len(names) > 0 && (a.Opts.Value("s", "source") == "") {
		srcs = nil
		for _, n := range names {
			s := a.Cfg.Source(n)
			if s == nil {
				return nil, fmt.Errorf("unknown source %q", n)
			}
			srcs = append(srcs, s)
		}
	}
	var out []*config.Source
	for _, s := range srcs {
		if store.Exists(a.Cfg.Paths, s.Name) {
			out = append(out, s)
		}
	}
	// include stores of disabled sources too when not filtered
	if a.Opts.Value("s", "source") == "" && len(names) == 0 {
		for _, s := range a.Cfg.Sources {
			if !s.Enabled && store.Exists(a.Cfg.Paths, s.Name) {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

func cmdAutoremove(a *App) error {
	stores, err := a.existingStores()
	if err != nil {
		return err
	}
	any := false
	for _, st := range stores {
		plan, err := st.PlanRemove(nil, false, true)
		if err != nil {
			return err
		}
		if len(plan.Remove) == 0 {
			continue
		}
		any = true
		fmt.Printf("%s: %s\n", ui.Bold(st.Src.Name), strings.Join(plan.Remove, " "))
		if a.dry() || !ui.Confirm("Remove these?") {
			continue
		}
		if err := st.Remove(plan, store.ApplyOpts{NoScripts: a.Opts.Bool("no-scripts")}); err != nil {
			return err
		}
	}
	if !any {
		ui.Info("Nothing to remove")
	}
	return nil
}

func cmdUpgrade(a *App) error {
	a.refreshStaleStores() // auto_update_age
	if a.Opts.Bool("refresh", "r") {
		srcs, _ := a.sourcesFor()
		var with []*config.Source
		for _, s := range srcs {
			if store.Exists(a.Cfg.Paths, s.Name) {
				with = append(with, s)
			}
		}
		if len(with) > 0 {
			if err := a.syncSources(with); err != nil {
				ui.Warn("%v", err)
			}
		}
	}
	// lpm upgrade NAME… where every NAME is an /opt package (opt:NAME, or a
	// package in /opt on LFS) concerns only /opt builds, not package sources
	optOnly := len(a.Opts.Pos) > 0
	for _, n := range a.Opts.Pos {
		if _, _, ok := a.hostPackage(n); !ok {
			optOnly = false
		}
	}
	if !a.Opts.Bool("native-only") && !optOnly {
		stores, err := a.existingStores()
		if err != nil {
			return err
		}
		for _, st := range stores {
			ix, err := a.Index(st.Src.Name)
			if err != nil {
				ui.Warn("%s: %v", st.Src.Name, err)
				continue
			}
			a.applyHolds(st)
			st.AllowDowngrade = a.Opts.Bool("allow-downgrade")
			plan, err := st.PlanInstall(ix, nil, true)
			if err != nil {
				ui.Error("%s: %v", st.Src.Name, err)
				continue
			}
			a.upgradeBuilds(st, a.Opts.Bool("builds"))
			if len(plan.Install) == 0 {
				ui.Info("%s: up to date", st.Src.Name)
				continue
			}
			fmt.Printf("%s\n", ui.Bold(st.Src.Name))
			var dl int64
			for _, p := range plan.Install {
				from := ui.Green("new")
				if old := st.State.Packages[p.Name]; old != nil {
					from = old.Pkg.Version
				}
				fmt.Printf("  %-30s %s → %s\n", p.Name, ui.Dim(from), ui.Green(p.Version))
				dl += p.Size
			}
			fmt.Printf("  download: %s%s\n", fetch.HumanSize(dl), diskNote(sizeDelta(st, plan)))
			if a.dry() || !ui.Confirm("Upgrade "+st.Src.Name+"?") {
				continue
			}
			if err := st.Apply(a.Ctx, plan, store.ApplyOpts{NoScripts: a.Opts.Bool("no-scripts"),
				Parallel: a.Cfg.Settings.Parallel, Progress: !ui.Quiet, DownloadOnly: a.Opts.Bool("download-only"), Op: "upgrade"}); err != nil {
				return fmt.Errorf("%s: %w", st.Src.Name, err)
			}
			if a.Opts.Bool("download-only") {
				ui.Info("%s: downloaded %d packages; `lpm upgrade` installs them from the cache", st.Src.Name, len(plan.Install))
				continue
			}
			// refresh exports (new commands may appear)
			for _, inst := range st.State.Packages {
				if inst.Explicit {
					export.Shims(a.Global, a.Cfg.Paths, a.Cfg.Settings.ExportMode, st.Src.Name, inst.Pkg.Name, export.Commands(commandFiles(st, inst)), false)
				}
			}
			a.saveGlobal()
		}
	}
	if a.Opts.Bool("download-only") { // programs and the host system are not prefetched
		return nil
	}
	if !a.Opts.Bool("native-only") && len(a.Opts.Pos) == 0 && a.Opts.Value("s", "source") == "" && len(a.Global.Programs) > 0 {
		a.upgradePrograms()
	}
	if !a.Opts.Bool("native-only") && len(a.Opts.Pos) == 0 && a.Opts.Value("s", "source") == "" && len(a.Global.AUR) > 0 && !a.Opts.Bool("no-aur") {
		a.upgradeAUR(a.dry())
	}
	if !a.Opts.Bool("native-only") && len(a.Opts.Pos) == 0 && a.Opts.Value("s", "source") == "" && a.hasNativeBuilds() {
		a.upgradeNativeBuilds(a.Opts.Bool("builds") && !a.dry())
	}
	if !a.Opts.Bool("native-only") && a.Opts.Value("s", "source") == "" {
		for _, s := range upgradeSteps { // the /opt builds of an LFS host, kernels lpm built, …
			s.Run(a)
		}
	}
	if !a.Opts.Bool("no-native") && len(a.Opts.Pos) == 0 && a.Opts.Value("s", "source") == "" {
		r, err := a.nativeRunner()
		if err != nil {
			a.Env.Logf("%v", err)
			return nil
		}
		if a.dry() {
			argv, _ := r.Command("upgrade")
			fmt.Println("would run:", strings.Join(argv, " "))
			return nil
		}
		if !ui.Confirm("Upgrade the host system with " + r.M.Name + "?") {
			return nil
		}
		r.Yes = true
		if r.M.Name == "apt" || r.M.Name == "pkg" {
			if err := r.Run("update"); err != nil {
				return err
			}
		}
		return r.Run("upgrade")
	}
	return nil
}

// sort helper for deterministic output
func sortedKeys[V any](m map[string]V) []string {
	k := make([]string, 0, len(m))
	for x := range m {
		k = append(k, x)
	}
	sort.Strings(k)
	return k
}

var _ = version.Any
var _ = os.Stdout
