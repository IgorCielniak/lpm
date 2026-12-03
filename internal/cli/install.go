package cli

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/db"
	"github.com/IgorCielniak/lpm/internal/export"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/lang"
	"github.com/IgorCielniak/lpm/internal/pkg"
	"github.com/IgorCielniak/lpm/internal/route"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/ui"
	"github.com/IgorCielniak/lpm/internal/version"
)

func init() {
	register(&command{name: "install", aliases: []string{"i", "add"}, lock: true,
		args: "<package...> [--native|--foreign] [-s source] [--no-scripts] [--no-export] [--download-only] [-n] [-y]",
		help: `Install packages, release binaries or source builds

  lpm install htop arch:neovim native:nvidia-dkms
  lpm install github:BurntSushi/ripgrep     prebuilt release binary (else a source build)
  lpm install github:owner/repo --build      always build from source (see 'lpm help build')
  lpm install aur:yay [--review]            build from the AUR inside an Arch store
  lpm install flatpak:gimp                  Flatpak app (ID or name; host flatpak, or one lpm keeps)
  lpm install appimage:obsidian             AppImage from AppImageHub (GitHub releases)
  lpm install ./App.AppImage [--extract]    a local AppImage (--extract: unpack, no FUSE needed)
  lpm install pip:httpie npm:prettier cargo:ripgrep [--in SOURCE]
                                            from PyPI, npm or crates.io, with pip/npm/cargo
                                            inside a store (name@version pins a version)

Bare names are routed automatically:
  * system packages (kernels, drivers, firmware, services, …) go to the native package manager
  * with prefer_native = true, names the native manager knows go there too
  * otherwise the highest-priority source that has the package wins
Use source:name to pick a source, native:name to force the host manager.

AUR, Flatpak and AppImage installs are documented in docs/features/aur-flatpak-appimage.md;
--as NAME exports a Flatpak or AppImage under another command name.`,
		run: cmdInstall})
}

// Spec is a parsed package argument.
type Spec struct {
	Raw     string
	Source  string
	Name    string
	Op      version.Op
	Version string
}

func (s Spec) Constraint() version.Constraint {
	return version.Constraint{Name: s.Name, Op: s.Op, Version: s.Version}
}

func parseSpec(arg string) (Spec, error) { return parseSpecKnown(arg, nil) }

func parseSpecKnown(arg string, known func(string) bool) (Spec, error) {
	sp := Spec{Raw: arg}
	rest := arg
	if i := strings.IndexByte(arg, ':'); i > 0 {
		pre := arg[:i]
		if pre == "native" || (known != nil && known(pre)) || (known == nil && !strings.ContainsAny(pre, "<>=")) {
			sp.Source, rest = pre, arg[i+1:]
		}
	}
	c := version.ParseAtom(rest)
	sp.Name, sp.Op, sp.Version = c.Name, c.Op, c.Version
	if sp.Name == "" {
		return sp, fmt.Errorf("invalid package spec %q", arg)
	}
	return sp, nil
}

func (a *App) spec(arg string) (Spec, error) {
	return parseSpecKnown(arg, func(s string) bool { return a.Cfg.Source(s) != nil })
}

type nativeReq struct {
	name   string
	asked  string
	reason string
}

type foreignReq struct {
	src   *config.Source
	specs []Spec
}

// locate finds the best source for a bare name.
func (a *App) locate(sp Spec, srcs []*config.Source) (*config.Source, *pkg.Package) {
	for _, s := range srcs {
		if !s.Installable(a.Cfg.Paths.Termux) {
			continue
		}
		if ix, err := a.Index(s.Name); err != nil || !ix.HasName(sp.Name) {
			continue
		}
		ix, err := a.Index(s.Name)
		if err != nil {
			continue
		}
		for _, p := range ix.Lookup(sp.Name) {
			if version.Satisfied(version.ForBackend(s.Backend), p.Version, sp.Op, sp.Version) {
				return s, p
			}
		}
	}
	// virtual names / provides (needs the full indexes)
	a.preload(srcs)
	for _, s := range srcs {
		if !s.Installable(a.Cfg.Paths.Termux) {
			continue
		}
		ix, err := a.Index(s.Name)
		if err != nil {
			continue
		}
		if pr := ix.Providers(sp.Name); len(pr) > 0 && sp.Op == version.Any {
			return s, pr[0]
		}
	}
	return nil, nil
}

func family(backendName, flavor string) string {
	if flavor == "termux" {
		return "termux"
	}
	return backendName
}

// mapNative finds the native name for a package.
func (a *App) mapNative(name, fromFamily string) (string, []string) {
	m := a.Native().Manager
	cands := route.Candidates(name, fromFamily, m.Family)
	sm := a.nativeSummary()
	for _, c := range cands {
		if strings.HasPrefix(c, "@") && m.Name == "dnf" { // dnf groups
			return c, cands
		}
		// fast path: the host's own metadata; the manager's query also
		// resolves virtual names, so a miss falls back to it
		if (sm != nil && sm.HasName(c)) || m.Has(c) {
			return c, cands
		}
	}
	return "", cands
}

func cmdInstall(a *App) error {
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: lpm install <package...>")
	}
	for _, s := range a.Opts.Pos {
		if _, _, _, ok := lang.Parse(s); !ok && isLangSpec(s) {
			return fmt.Errorf("%q is not a valid package name", s)
		}
	}
	if langArgs, rest := splitLang(a.Opts.Pos); len(langArgs) > 0 { // pip:, npm:, cargo:
		if err := a.installLangSpecs(langArgs); err != nil {
			return err
		}
		if len(rest) == 0 {
			return nil
		}
		a.Opts.Pos = rest
	}
	if ext, rest := splitExt(a.Opts.Pos); len(ext) > 0 { // aur:, flatpak:, appimage:, ./x.AppImage
		if err := a.installExt(ext); err != nil {
			return err
		}
		if len(rest) == 0 {
			return nil
		}
		a.Opts.Pos = rest
	}
	if forgeArgs, rest := splitForge(a.Opts.Pos); len(forgeArgs) > 0 {
		if err := cmdForge(a, forgeArgs); err != nil {
			return err
		}
		if len(rest) == 0 {
			return nil
		}
		a.Opts.Pos = rest
	}
	forceNative := a.Opts.Bool("native")
	forceForeign := a.Opts.Bool("foreign") || a.Opts.Value("s", "source") != ""
	if forceNative && forceForeign {
		return errors.New("--native and --foreign/-s are mutually exclusive")
	}
	det := a.Native()
	haveNative := det.Manager != nil
	rules := route.Rules{ForceNative: a.Cfg.Route.ForceNative, ForceForeign: a.Cfg.Route.ForceForeign}
	var natives []nativeReq
	foreign := map[string]*foreignReq{}
	var order []string
	addForeign := func(s *config.Source, sp Spec) {
		fr := foreign[s.Name]
		if fr == nil {
			fr = &foreignReq{src: s}
			foreign[s.Name] = fr
			order = append(order, s.Name)
		}
		fr.specs = append(fr.specs, sp)
	}
	toNative := func(sp Spec, fromFamily, why string) error {
		if !haveNative {
			return fmt.Errorf("%s should be installed with the native package manager (%s), but none was detected", sp.Name, why)
		}
		name := sp.Name
		if n, c := a.mapNative(sp.Name, fromFamily); n != "" {
			name = n
		} else {
			msg := fmt.Sprintf("%s: not found in %s repositories", sp.Name, det.Manager.Name)
			if len(c) > 1 {
				msg += " (tried " + strings.Join(c, ", ") + ")"
			}
			// An explicit native request is passed through: the native
			// manager may know better (stale metadata, groups, globs).
			// For automatic routing a miss is an error, except in a dry run.
			if !forceNative && sp.Source != "native" && !a.Opts.Bool("dry-run", "n") {
				return errors.New(msg)
			}
			ui.Warn("%s", msg)
			why += ", not found in repositories"
		}
		natives = append(natives, nativeReq{name: name, asked: sp.Name, reason: why})
		return nil
	}

	var srcs []*config.Source
	var err error
	if !forceNative {
		srcs, err = a.syncedSources()
		if err != nil {
			return err
		}
	}
	for _, arg := range a.Opts.Pos {
		if s, sp, ok, err := a.localSpec(arg); ok || err != nil { // ./file.deb etc.
			if err != nil {
				return err
			}
			addForeign(s, sp)
			continue
		}
		sp, err := a.spec(arg)
		if err != nil {
			return err
		}
		a.applyPrefer(&sp, forceNative)
		if sp.Source == "native" || forceNative {
			if err := toNative(sp, "", "requested"); err != nil {
				return err
			}
			continue
		}
		if sp.Source != "" {
			s := a.Cfg.Source(sp.Source)
			if s.Flavor == "termux" && a.Cfg.Paths.Termux && haveNative {
				if err := toNative(sp, "termux", "Termux packages are managed by pkg"); err != nil {
					return err
				}
				continue
			}
			if !s.Enabled {
				ui.Warn("source %s is disabled; using it anyway", s.Name)
			}
			if d := route.Classify(sp.Name, nil, rules); d.Native {
				ui.Warn("%s looks like a system package (%s); it may not work from a store. Consider native:%s", sp.Name, d.Reason, sp.Name)
			}
			addForeign(s, sp)
			continue
		}
		if !forceForeign && a.Cfg.Settings.NativeFallback && haveNative {
			if d := route.Classify(sp.Name, nil, rules); d.Native {
				ui.Info("%s → %s (%s)", sp.Name, det.Manager.Name, d.Reason)
				if err := toNative(sp, "", d.Reason); err != nil {
					return err
				}
				continue
			}
		}
		if !forceForeign && a.Cfg.Settings.PreferNative && haveNative && a.nativeHas(sp.Name) {
			natives = append(natives, nativeReq{name: sp.Name, asked: sp.Name, reason: "available natively"})
			continue
		}
		s, p := a.locate(sp, srcs)
		if s == nil {
			if !forceForeign && haveNative {
				if n, _ := a.mapNative(sp.Name, ""); n != "" {
					natives = append(natives, nativeReq{name: n, asked: sp.Name, reason: "not found in any lpm source"})
					continue
				}
			}
			if hint := a.commandHint(sp.Name, srcs); hint != "" {
				return fmt.Errorf("package %q not found; %s", sp.Name, hint)
			}
			return fmt.Errorf("package %q not found%s (try `lpm search %s` or `lpm provides %s`)", sp.Name, a.didYouMean(sp.Name, srcs), sp.Name, sp.Name)
		}
		if p.Name != sp.Name {
			ui.Info("%s is provided by %s:%s", sp.Name, s.Name, p.Name)
			sp.Name = p.Name
			sp.Op, sp.Version = version.Any, ""
		}
		if !forceForeign && a.Cfg.Settings.NativeFallback && haveNative {
			if d := route.Classify(p.Name, p, rules); d.Native {
				ui.Info("%s → %s (%s)", sp.Name, det.Manager.Name, d.Reason)
				if err := toNative(sp, family(s.Backend, s.Flavor), d.Reason); err != nil {
					return err
				}
				continue
			}
		}
		addForeign(s, sp)
	}

	a.refreshStale(order) // auto_update_age

	// Plan foreign transactions.
	var txs []txn
	var totalDL int64
	for _, name := range order {
		fr := foreign[name]
		ix, err := a.Index(name)
		if err != nil {
			return err
		}
		st, err := store.Open(a.Env, fr.src)
		if err != nil {
			return err
		}
		if st.State.Pending != nil {
			ui.Warn("%s: a previous transaction was interrupted; if things misbehave run `lpm repair %s`", name, name)
		}
		var reqs []version.Constraint
		for _, sp := range fr.specs {
			reqs = append(reqs, sp.Constraint())
		}
		a.applyHolds(st)
		st.AllowDowngrade = a.Opts.Bool("allow-downgrade")
		plan, err := st.PlanInstall(ix, reqs, false)
		if err != nil {
			return fmt.Errorf("%s: %w%s", name, err, a.missingHint(ix, fr.specs))
		}
		// already-installed explicit requests that need no change: just mark
		// explicit (not in a dry run)
		if !a.Opts.Bool("dry-run", "n") {
			for _, sp := range fr.specs {
				if inst := st.State.Packages[sp.Name]; inst != nil && !inst.Explicit {
					inst.Explicit = true
					st.Save()
				}
			}
		}
		for _, p := range plan.Install {
			totalDL += p.Size
		}
		txs = append(txs, txn{st, plan})
	}

	// Summary.
	nothing := len(natives) == 0
	for _, t := range txs {
		if !t.plan.Empty() {
			nothing = false
		}
	}
	if nothing {
		for _, t := range txs {
			for _, sp := range foreign[t.st.Src.Name].specs {
				ui.Info("%s:%s is already installed", t.st.Src.Name, sp.Name)
			}
		}
		if a.Opts.Bool("dry-run", "n") {
			return nil
		}
		return a.exportAll(txs2stores(txs), foreign)
	}
	printPlan := func() {
		for _, t := range txs {
			if t.plan.Empty() {
				continue
			}
			fmt.Printf("%s %s\n", ui.Bold(t.st.Src.Name), ui.Dim("("+t.st.Src.Flavor+", store)"))
			w := ui.Table(os.Stdout)
			for _, p := range t.plan.Install {
				action := ui.Green("install")
				if old := t.st.State.Packages[p.Name]; old != nil {
					action = ui.Cyan("upgrade") + " " + ui.Dim(old.Pkg.Version+" →")
				}
				tag := ""
				if t.plan.Explicit[p.Name] {
					tag = ui.Bold(" *")
				} else if t.plan.Base[p.Name] {
					tag = ui.Dim(" (base)")
				}
				fmt.Fprintf(w, "  %s\t%s%s\t%s\t%s\n", action, p.Name, tag, p.Version, fetch.HumanSize(p.Size))
			}
			w.Flush()
		}
		if len(natives) > 0 {
			fmt.Printf("%s %s\n", ui.Bold("native"), ui.Dim("("+det.Manager.Name+")"))
			for _, n := range natives {
				extra := ""
				if n.asked != n.name {
					extra = ui.Dim(" (for " + n.asked + ")")
				}
				fmt.Printf("  %s\t%s%s  %s\n", ui.Green("install"), n.name, extra, ui.Dim(n.reason))
			}
			if det.Manager.Note != "" {
				ui.Warn("%s", det.Manager.Note)
			}
		}
		if totalDL > 0 {
			fmt.Printf("\nTotal download: %s%s\n", ui.Bold(fetch.HumanSize(totalDL)), diskNote(txsDelta(txs)))
		}
	}
	if !ui.Quiet {
		printPlan()
	}
	if a.Opts.Bool("dry-run", "n") {
		if len(natives) > 0 {
			r, _ := a.nativeRunner()
			var names []string
			for _, n := range natives {
				names = append(names, n.name)
			}
			if argv, err := r.Command("install", names...); err == nil {
				fmt.Println("would run:", strings.Join(argv, " "))
			}
		}
		return nil
	}
	if !ui.Confirm("Proceed?") {
		return &exitError{code: 1}
	}

	opts := store.ApplyOpts{NoScripts: a.Opts.Bool("no-scripts"), DownloadOnly: a.Opts.Bool("download-only"),
		Parallel: a.Cfg.Settings.Parallel, Progress: !ui.Quiet}
	for _, t := range txs {
		if t.plan.Empty() {
			continue
		}
		start := time.Now()
		if err := a.applyPlan(t.st, t.plan, opts); err != nil {
			return fmt.Errorf("%s: %w", t.st.Src.Name, err)
		}
		if !opts.DownloadOnly {
			ui.Info("%s: installed %d packages in %s", t.st.Src.Name, len(t.plan.Install), time.Since(start).Round(100*time.Millisecond))
			for _, p := range t.plan.Install {
				if t.plan.Explicit[p.Name] {
					if sys, why := route.ClassifyFiles(t.st.State.Packages[p.Name].Files); sys {
						ui.Warn("%s installs %s, which only takes effect when installed natively", p.Name, why)
					}
				}
			}
		}
	}
	if !opts.DownloadOnly {
		if err := a.exportAll(txs2stores(txs), foreign); err != nil {
			return err
		}
	}
	if len(natives) > 0 && !opts.DownloadOnly {
		r, err := a.nativeRunner()
		if err != nil {
			return err
		}
		r.Yes = true // already confirmed
		var names []string
		for _, n := range natives {
			names = append(names, n.name)
		}
		ui.Info("Installing with %s: %s", r.M.Name, strings.Join(names, " "))
		if err := r.Run("install", names...); err != nil {
			return err
		}
		a.noteNative("install", names)
		for _, n := range natives {
			a.Global.Native[n.name] = &db.NativeRecord{Name: n.name, Manager: r.M.Name, Requested: n.asked, Time: time.Now()}
		}
		return a.saveGlobal()
	}
	return nil
}

type txn struct {
	st   *store.Store
	plan *store.Plan
}

func txs2stores(txs []txn) []*store.Store {
	var out []*store.Store
	for _, t := range txs {
		out = append(out, t.st)
	}
	return out
}

// exportAll creates shims and desktop entries for explicitly requested packages.
func (a *App) exportAll(stores []*store.Store, foreign map[string]*foreignReq) error {
	if a.Opts.Bool("no-export") {
		return nil
	}
	force := a.Opts.Bool("force-export")
	for _, st := range stores {
		fr := foreign[st.Src.Name]
		if fr == nil {
			continue
		}
		for _, sp := range fr.specs {
			inst := st.State.Packages[sp.Name]
			if inst == nil {
				continue
			}
			a.exportPackage(st, inst, force)
		}
	}
	return a.saveGlobal()
}

func (a *App) exportPackage(st *store.Store, inst *store.Installed, force bool) {
	st.LoadDetails()
	cmds := export.Commands(commandFiles(st, inst))
	res := export.Shims(a.Global, a.Cfg.Paths, a.Cfg.Settings.ExportMode, st.Src.Name, inst.Pkg.Name, cmds, force)
	if len(res.Created) > 0 && !ui.Quiet {
		fmt.Printf("%s exported %s\n", ui.Green("→"), strings.Join(res.Created, ", "))
	}
	if len(res.Skipped) > 0 {
		var names []string
		for n := range res.Skipped {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			a.Env.Logf("not exporting %s: %s", n, res.Skipped[n])
		}
		if !a.Env.Verbose {
			shown := names
			if len(shown) > 5 {
				shown = append(shown[:5:5], fmt.Sprintf("… %d more", len(names)-5))
			}
			ui.Warn("not exported (name already taken on this system): %s — use `lpm run %s:<cmd>`, or --force-export to shadow (-v for details)",
				strings.Join(shown, ", "), st.Src.Name)
		}
	}
	if a.Cfg.Settings.ExportDesktop {
		if d := export.Desktop(a.Global, a.Cfg.Paths, st.Root, st.Src.Name, inst.Pkg.Name, inst.Files); len(d) > 0 && !ui.Quiet {
			fmt.Printf("%s exported %d desktop entr%s\n", ui.Green("→"), len(d), map[bool]string{true: "y", false: "ies"}[len(d) == 1])
		}
	}
	if len(res.Created) > 0 && !inPath(a.Cfg.Paths.Bin) {
		ui.Warn("%s is not in your PATH; add it to use exported commands", a.Cfg.Paths.Bin)
	}
}

func inPath(dir string) bool {
	for _, d := range strings.Split(os.Getenv("PATH"), ":") {
		if d == dir {
			return true
		}
	}
	return false
}

// commandFiles returns the files whose commands should be exported for an
// explicitly installed package: its own, plus those of installed packages
// built from the same source package (e.g. python3 -> python3-minimal).
func commandFiles(st *store.Store, inst *store.Installed) []string {
	st.LoadDetails()
	files := append([]string{}, inst.Files...)
	if inst.Pkg.Origin == "" {
		return files
	}
	for _, d := range inst.Pkg.Depends {
		for _, c := range d {
			if o := st.State.Packages[c.Name]; o != nil && o.Pkg.Origin == inst.Pkg.Origin && o != inst {
				files = append(files, o.Files...)
			}
		}
	}
	return files
}

// nativeHas reports whether the native repositories have name.
func (a *App) nativeHas(name string) bool {
	if sm := a.nativeSummary(); sm != nil && sm.HasName(name) {
		return true
	}
	return a.Native().Manager.Has(name)
}
