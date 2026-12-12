package cli

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/arch"
	"github.com/IgorCielniak/lpm/internal/export"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	register(&command{Name: "hold", Lock: true, Args: "[source:package | github:owner/repo]...",
		Help: "Keep packages at their installed version through upgrades (no arguments: list holds)", Run: cmdHold})
	register(&command{Name: "unhold", Lock: true, Args: "<source:package | github:owner/repo>...",
		Help: "Allow held packages to be upgraded again", Run: cmdUnhold})
	register(&command{Name: "outdated", Dry: readOnly, Aliases: []string{"updates"}, Args: "[-s source] [--json]",
		Help: "List packages, programs and source builds with newer versions available (run `lpm update` first)",
		Run:  cmdOutdated})
	register(&command{Name: "hook", Dry: readOnly, Args: "<bash|zsh|fish>",
		Help: "Print a command-not-found hook that suggests lpm packages\n\nAdd to your shell startup, e.g.  eval \"$(lpm hook bash)\"  (or run `lpm setup --command-not-found`).",
		Run:  cmdHook})
	register(&command{Name: "__cnf", Dry: readOnly, Stop: true, Args: "<command>", Help: "internal: command-not-found handler", Run: cmdCNF})
}

// holdKey returns the db key for a hold spec and the version to pin.
func (a *App) holdKey(arg string) (key, ver string, err error) {
	if rec := a.Global.Native[strings.TrimPrefix(arg, "native:")]; rec != nil && rec.Build != nil {
		return "native:" + rec.Name, rec.Build.Ref, nil
	}
	if pre, _, ok := strings.Cut(arg, ":"); ok && a.isHostPrefix(pre) {
		if h, n, ok := a.hostPackage(arg); ok {
			if ref := h.BuildRef(a, n); ref != "" {
				return h.Prefix + ":" + n, ref, nil
			}
			return "", "", fmt.Errorf("%s was not built by lpm; nothing upgrades it", arg)
		}
		return "", "", fmt.Errorf("%s is not installed", arg)
	}
	if r, ok := forge.Parse(arg); ok {
		if pr := a.Global.Programs[r.Key()]; pr != nil {
			return r.Key(), pr.Version, nil
		}
		arg = r.Key()
	}
	sp, err := a.spec(arg)
	if err != nil {
		return "", "", err
	}
	st, err := a.storeOf(sp)
	if err != nil {
		return "", "", err
	}
	if st == nil {
		return "", "", fmt.Errorf("%s is not installed", arg)
	}
	return st.Src.Name + ":" + sp.Name, st.State.Packages[sp.Name].Pkg.Version, nil
}

func cmdHold(a *App) error {
	if len(a.Opts.Pos) == 0 {
		keys := make([]string, 0, len(a.Global.Holds))
		for k := range a.Global.Holds {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Printf("%s\t%s\n", k, a.Global.Holds[k])
		}
		return nil
	}
	for _, arg := range a.Opts.Pos {
		k, v, err := a.holdKey(arg)
		if err != nil {
			return err
		}
		a.Global.Holds[k] = v
		ui.Info("holding %s at %s", k, v)
	}
	return a.saveGlobal()
}

func cmdUnhold(a *App) error {
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: lpm unhold <package>...")
	}
	for _, arg := range a.Opts.Pos {
		k, _, err := a.holdKey(arg)
		if err != nil {
			return err
		}
		if _, ok := a.Global.Holds[k]; !ok {
			return fmt.Errorf("%s is not held", k)
		}
		delete(a.Global.Holds, k)
		ui.Info("released %s", k)
	}
	return a.saveGlobal()
}

// applyHolds gives a store its pinned versions.
func (a *App) applyHolds(st *store.Store) {
	st.Holds = map[string]string{}
	prefix := st.Src.Name + ":"
	for k, v := range a.Global.Holds {
		if strings.HasPrefix(k, prefix) {
			st.Holds[strings.TrimPrefix(k, prefix)] = v
		}
	}
}

func cmdOutdated(a *App) error {
	stores, err := a.existingStores()
	if err != nil {
		return err
	}
	var rows []outdatedRow // --json (integrate.go)
	w := ui.Table(tableOut(a))
	n := 0
	for _, st := range stores {
		ix, err := a.Index(st.Src.Name)
		if err != nil {
			continue
		}
		a.applyHolds(st)
		st.AllowDowngrade = a.Opts.Bool("allow-downgrade")
		plan, err := st.PlanInstall(ix, nil, true)
		if err != nil {
			ui.Warn("%s: %v", st.Src.Name, err)
			continue
		}
		for _, p := range plan.Install {
			old := st.State.Packages[p.Name]
			if old == nil {
				continue
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t→ %s\n", ui.Magenta(st.Src.Name), p.Name, ui.Dim(old.Pkg.Version), ui.Green(p.Version))
			rows = append(rows, outdatedRow{Source: st.Src.Name, Name: p.Name, Installed: old.Pkg.Version, Available: p.Version})
			n++
		}
		for name, v := range st.Holds {
			if ip := ix.Newest(name); ip != nil && ip.Version != v {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", ui.Magenta(st.Src.Name), name, ui.Dim(v), ui.Yellow("held (newest "+ip.Version+")"))
				rows = append(rows, outdatedRow{Source: st.Src.Name, Name: name, Installed: v, Available: ip.Version, Held: true})
			}
		}
	}
	c := a.ForgeClient()
	keys := make([]string, 0, len(a.Global.Programs))
	for k := range a.Global.Programs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		pr := a.Global.Programs[k]
		origin := k
		switch {
		case pr.Kind == "flatpak":
			continue // below, in one query
		case pr.Kind == "appimage" && !strings.HasPrefix(k, "github:"):
			origin = pr.Origin
		}
		r, ok := forge.Parse(origin)
		if !ok {
			continue
		}
		rel, err := c.LatestRelease(a.Ctx, r, "")
		if err != nil || rel == nil || rel.Tag == pr.Version {
			continue
		}
		note := ""
		if _, held := a.Global.Holds[k]; held {
			note = ui.Yellow(" (held)")
		} else if pr.Kind == "appimage" {
			if appImageAsset(rel) == nil {
				note = ui.Dim(" (no AppImage for this machine)")
			}
		} else if asset, _ := forge.PickAsset(rel.Assets, arch.Host(), a.Cfg.Paths.Termux); asset == nil {
			note = ui.Dim(" (no prebuilt binary; lpm build)")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t→ %s%s\n", ui.Magenta("program"), k, ui.Dim(pr.Version), ui.Green(rel.Tag), note)
		_, held := a.Global.Holds[k]
		rows = append(rows, outdatedRow{Source: "program", Name: k, Installed: pr.Version, Available: rel.Tag, Held: held})
		n++
	}
	for _, pr := range a.Global.Programs {
		if pr.Kind != "flatpak" {
			continue
		}
		if r, err := a.flatpakRunner(false); err == nil {
			if ups, err := r.Updates(a.Ctx); err == nil {
				for _, u := range ups {
					k := "flatpak:" + u.ID
					cur := ""
					if p := a.Global.Programs[k]; p != nil {
						cur = p.Version
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t→ %s\n", ui.Magenta("program"), k, ui.Dim(cur), ui.Green(u.Version))
					rows = append(rows, outdatedRow{Source: "program", Name: k, Installed: cur, Available: u.Version})
					n++
				}
			}
		}
		break
	}
	if ups, err := a.aurOutdated(); err != nil {
		ui.Warn("AUR: %v", err)
	} else {
		for _, p := range ups {
			rec := a.Global.AUR[p.Name]
			fmt.Fprintf(w, "%s\t%s\t%s\t→ %s\n", ui.Magenta("aur"), p.Name, ui.Dim(rec.Version), ui.Green(p.Version))
			rows = append(rows, outdatedRow{Source: "aur", Name: p.Name, Installed: rec.Version, Available: p.Version})
			n++
		}
	}
	w.Flush()
	if a.Opts.Bool("json") {
		return writeJSON(append([]outdatedRow{}, rows...))
	}
	for _, st := range stores {
		a.upgradeBuilds(st, false)
	}
	if a.hasNativeBuilds() {
		a.upgradeNativeBuilds(false)
	}
	if n == 0 {
		ui.Info("everything is up to date")
	}
	return nil
}

func cmdHook(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm hook <bash|zsh|fish>")
	}
	lpm := shellQuote(export.Exe())
	switch a.Opts.Pos[0] {
	case "bash":
		fmt.Printf(`# lpm command-not-found hook (keeps an existing handler)
if declare -f command_not_found_handle >/dev/null && ! declare -f __lpm_prev_cnf >/dev/null; then
  eval "$(declare -f command_not_found_handle | sed '1s/command_not_found_handle/__lpm_prev_cnf/')"
fi
command_not_found_handle() {
  %s __cnf "$1"
  if declare -f __lpm_prev_cnf >/dev/null; then __lpm_prev_cnf "$@"; return $?; fi
  printf 'bash: %%s: command not found\n' "$1" >&2
  return 127
}
`, lpm)
	case "zsh":
		fmt.Printf(`# lpm command-not-found hook
command_not_found_handler() {
  %s __cnf "$1"
  printf 'zsh: command not found: %%s\n' "$1" >&2
  return 127
}
`, lpm)
	case "fish":
		fmt.Printf(`# lpm command-not-found hook
function fish_command_not_found
    %s __cnf $argv[1]
    __fish_default_command_not_found_handler $argv
end
`, lpm)
	default:
		return fmt.Errorf("unsupported shell %q", a.Opts.Pos[0])
	}
	return nil
}

// cmdCNF prints install suggestions for an unknown command; it never fails
// loudly (it runs from shell hooks).
func cmdCNF(a *App) error {
	if len(a.Opts.Pos) == 0 {
		return nil
	}
	cmd := a.Opts.Pos[0]
	if sh := a.Global.Shims[cmd]; sh != nil {
		fmt.Fprintf(os.Stderr, "lpm: %s is exported by lpm but not on PATH; add %s to PATH\n", cmd, a.Cfg.Paths.Bin)
		return nil
	}
	var hits []string
	for _, s := range a.Cfg.EnabledSources() {
		if !s.Installable(a.Cfg.Paths.Termux) {
			continue
		}
		for _, p := range a.commandProviders(s, cmd) {
			hits = append(hits, s.Name+":"+p)
		}
		if len(hits) >= 6 {
			break
		}
	}
	if len(hits) == 0 {
		return nil
	}
	fmt.Fprintf(os.Stderr, "lpm: %q can be installed with:\n", cmd)
	for _, h := range hits {
		fmt.Fprintf(os.Stderr, "  lpm install %s\n", h)
	}
	return nil
}
