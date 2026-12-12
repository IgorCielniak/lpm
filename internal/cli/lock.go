package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/arch"
	"github.com/IgorCielniak/lpm/internal/db"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/lang"
	"github.com/IgorCielniak/lpm/internal/pkg"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	register(&command{Name: "freeze", Dry: readOnly, Args: "[-o lpm.lock] [-s source]",
		Help: `Write a lockfile of explicitly installed packages and programs

The lockfile (JSON) lists, per store, the source with its backend, flavor and
suite and the explicitly installed packages with exact versions, plus host
programs with their release tags and holds. It goes to stdout without -o.
Recreate the set elsewhere with 'lpm restore'.`,
		Run: cmdFreeze})
	register(&command{Name: "restore", Dry: dryRun, Lock: true, Args: "<lockfile> [-n] [-y]",
		Help: `Install everything listed in a lockfile

Each package is requested at its locked version; when the repository no
longer has that version the newest one is installed instead (with a
warning). Programs are reinstalled at their locked release tag and holds are
set again. Packages installed but not in the lockfile are left alone.`,
		Run: cmdRestore})
	valueFlags["o"] = true
	valueFlags["output"] = true
}

// lockFormat is the lockfile format version. 2 also lists dependencies
// (Dep), so a restore reproduces the whole set; format 1 files are read too.
const lockFormat = 2

type lockFile struct {
	Format   int               `json:"format"`
	Lpm      string            `json:"lpm"`
	Arch     string            `json:"arch"`
	Created  time.Time         `json:"created"`
	Stores   []lockStore       `json:"stores"`
	Programs []lockProgram     `json:"programs,omitempty"`
	Holds    map[string]string `json:"holds,omitempty"`
}

type lockStore struct {
	Source   string    `json:"source"`
	Backend  string    `json:"backend"`
	Flavor   string    `json:"flavor,omitempty"`
	Suite    string    `json:"suite,omitempty"`
	Packages []lockPkg `json:"packages"`
}

type lockPkg struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Built   bool   `json:"built,omitempty"` // built from source: Name is the repository key
	AUR     bool   `json:"aur,omitempty"`   // built from the AUR
	Dep     bool   `json:"dep,omitempty"`   // installed as a dependency
}

type lockProgram struct {
	Key     string `json:"key"`
	Version string `json:"version"`
}

// freezeStore records the explicit packages of a store.
func freezeStore(st *store.Store, aurPkgs map[string]*db.AURRecord) lockStore {
	ls := lockStore{Source: st.Src.Name, Backend: st.Src.Backend, Flavor: st.Src.Flavor, Suite: st.Src.Suite, Packages: []lockPkg{}}
	for _, n := range st.Names() {
		i := st.State.Packages[n]
		ls.Packages = append(ls.Packages, lockPkg{Name: n, Version: i.Pkg.Version, Built: i.IsBuilt(),
			AUR: aurPkgs[n] != nil && aurPkgs[n].Store == st.Src.Name, Dep: !i.Explicit})
	}
	return ls
}

func cmdFreeze(a *App) error {
	stores, err := a.existingStores()
	if err != nil {
		return err
	}
	lf := lockFile{Format: lockFormat, Lpm: Version, Arch: string(arch.Host()), Created: time.Now().UTC().Truncate(time.Second), Stores: []lockStore{}}
	sort.Slice(stores, func(i, j int) bool { return stores[i].Src.Name < stores[j].Src.Name })
	sel := a.Opts.Value("s", "source")
	for _, st := range stores {
		if ls := freezeStore(st, a.Global.AUR); len(ls.Packages) > 0 {
			lf.Stores = append(lf.Stores, ls)
		}
	}
	if sel == "" {
		for _, k := range sortedKeys(a.Global.Programs) {
			lf.Programs = append(lf.Programs, lockProgram{Key: k, Version: a.Global.Programs[k].Version})
		}
	}
	for k, v := range a.Global.Holds {
		src, _, isPkg := strings.Cut(k, ":")
		if _, isForge := forge.Parse(k); isForge {
			isPkg = false
		}
		if sel == "" || (isPkg && inSelection(sel, src)) {
			if lf.Holds == nil {
				lf.Holds = map[string]string{}
			}
			lf.Holds[k] = v
		}
	}
	b, err := json.MarshalIndent(lf, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	out := a.Opts.Value("o", "output")
	if out == "" || out == "-" {
		_, err := os.Stdout.Write(b)
		return err
	}
	if err := db.WriteFileAtomic(out, b); err != nil {
		return err
	}
	n := 0
	for _, s := range lf.Stores {
		n += len(s.Packages)
	}
	ui.Info("wrote %s: %d packages in %d stores, %d programs", out, n, len(lf.Stores), len(lf.Programs))
	return nil
}

func readLockFile(path string) (*lockFile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var lf lockFile
	if err := json.Unmarshal(b, &lf); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if lf.Format == 0 || lf.Format > lockFormat {
		return nil, fmt.Errorf("%s: unsupported lockfile format %d (this lpm reads format %d)", path, lf.Format, lockFormat)
	}
	return &lf, nil
}

// lockSpec picks the install spec for a locked package: the exact version
// when the index (or the store) still has it, else the newest with a warning.
// ok is false when the package is gone altogether.
func lockSpec(src string, p lockPkg, ix *pkg.Index, installed map[string]string) (spec, warn string, ok bool) {
	exact := src + ":" + p.Name + "=" + p.Version
	if installed[p.Name] == p.Version {
		return exact, "", true
	}
	cands := ix.Lookup(p.Name)
	for _, c := range cands {
		if c.Version == p.Version {
			return exact, "", true
		}
	}
	if len(cands) == 0 {
		return "", fmt.Sprintf("%s:%s %s is no longer available", src, p.Name, p.Version), false
	}
	return src + ":" + p.Name, fmt.Sprintf("%s:%s %s is no longer available; installing %s", src, p.Name, p.Version, ix.Newest(p.Name).Version), true
}

func cmdRestore(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm restore <lockfile>")
	}
	file := a.Opts.Pos[0]
	lf, err := readLockFile(file)
	if err != nil {
		return err
	}
	if lf.Arch != "" && lf.Arch != string(arch.Host()) {
		ui.Warn("the lockfile was written on %s; this machine is %s", lf.Arch, arch.Host())
	}
	var specs, problems, extPrograms []string
	type build struct{ src, key, ref string }
	var builds []build
	deps := map[string][]string{} // source → dependencies this restore installs
	for _, ls := range lf.Stores {
		src := a.Cfg.Source(ls.Source)
		if src == nil {
			problems = append(problems, fmt.Sprintf("source %s (%s) is not configured; add it with `lpm sources add %s --backend %s --url …`", ls.Source, ls.Backend, ls.Source, ls.Backend))
			continue
		}
		if src.Backend != ls.Backend {
			problems = append(problems, fmt.Sprintf("source %s uses %s here but %s in the lockfile; skipped", ls.Source, src.Backend, ls.Backend))
			continue
		}
		if ls.Suite != "" && src.Suite != "" && src.Suite != ls.Suite {
			ui.Warn("%s: lockfile suite %s, configured suite %s; exact versions may be missing", ls.Source, ls.Suite, src.Suite)
		}
		ix, err := a.Index(src.Name)
		if err != nil {
			if serr := a.syncSources(sourceSlice(src)); serr != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", src.Name, serr))
				continue
			}
			if ix, err = a.Index(src.Name); err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", src.Name, err))
				continue
			}
		}
		installed := map[string]string{}
		explicit := map[string]bool{}
		if store.Exists(a.Cfg.Paths, src.Name) {
			st, err := store.Open(a.Env, src)
			if err != nil {
				return err
			}
			for n, i := range st.State.Packages {
				installed[n], explicit[n] = i.Pkg.Version, i.Explicit
			}
		}
		for _, p := range ls.Packages {
			if p.Dep {
				// pinned like the rest, then marked as a dependency again;
				// AUR and source-built dependencies come with their parent
				if installed[p.Name] == p.Version || p.AUR || p.Built {
					continue
				}
				spec, warn, ok := lockSpec(src.Name, p, ix, installed)
				if warn != "" {
					ui.Warn("%s", warn) // the solver picks a provider instead
				}
				if ok {
					specs = append(specs, spec)
					if installed[p.Name] == "" {
						deps[src.Name] = append(deps[src.Name], p.Name)
					}
				}
				continue
			}
			if explicit[p.Name] && installed[p.Name] == p.Version {
				continue // already as locked
			}
			if p.AUR {
				if installed[p.Name] == "" {
					extPrograms = append(extPrograms, "aur:"+p.Name) // the AUR keeps only the newest version
				}
				continue
			}
			if p.Built {
				if installed[p.Name] != p.Version {
					builds = append(builds, build{src.Name, p.Name, buildRef(p.Version)})
				}
				continue
			}
			spec, warn, ok := lockSpec(src.Name, p, ix, installed)
			if warn != "" {
				if ok {
					ui.Warn("%s", warn)
				} else {
					problems = append(problems, warn)
				}
			}
			if ok {
				specs = append(specs, spec)
			}
		}
	}
	var programs []string
	for _, p := range lf.Programs {
		if cur := a.Global.Programs[p.Key]; cur != nil && cur.Version == p.Version {
			continue
		}
		if strings.HasPrefix(p.Key, "flatpak:") || (strings.HasPrefix(p.Key, "appimage:") && !strings.HasPrefix(p.Version, "local")) {
			extPrograms = append(extPrograms, p.Key) // newest version: flatpak and AppImageHub have no old ones to pick
			continue
		}
		if r, ok := forge.Parse(p.Key); !ok || r.Host == "git" || r.Host == "dir" {
			problems = append(problems, fmt.Sprintf("program %s cannot be restored automatically", p.Key))
			continue
		}
		programs = append(programs, p.Key+"@"+p.Version)
	}
	dry := a.dry()
	if len(specs) > 0 {
		a.Opts.Pos = specs
		a.Opts.Bools["allow-downgrade"] = true // the lockfile asks for these versions
		if err := cmdInstall(a); err != nil {
			return err
		}
		if !dry {
			for name, ns := range deps {
				st, err := store.Open(a.Env, a.Cfg.Source(name))
				if err != nil {
					return err
				}
				var have []string
				for _, n := range ns {
					if st.State.Packages[n] != nil {
						have = append(have, n)
					}
				}
				if _, err := st.SetExplicit(have, false); err != nil {
					return err
				}
			}
		}
	}
	if len(programs) > 0 || len(builds) > 0 {
		if dry {
			for _, p := range programs {
				fmt.Printf("would install program %s\n", p)
			}
			for _, b := range builds {
				fmt.Printf("would build %s@%s in %s\n", b.key, b.ref, b.src)
			}
		} else {
			for _, p := range programs {
				if err := cmdForge(a, []string{p}); err != nil {
					problems = append(problems, err.Error())
				}
			}
			for _, b := range builds {
				if kind, name, _, ok := lang.Parse(b.key); ok {
					if err := a.installLang(kind, name, b.ref, b.src); err != nil {
						problems = append(problems, err.Error())
					}
					continue
				}
				a.Opts.Values["in"] = b.src
				a.Opts.Bools["build"] = true
				if err := cmdForge(a, []string{b.key + "@" + b.ref}); err != nil {
					problems = append(problems, err.Error())
				}
			}
		}
	}
	if len(extPrograms) > 0 {
		if dry {
			for _, k := range extPrograms {
				fmt.Printf("would install %s\n", k)
			}
		} else if err := a.installExt(extPrograms); err != nil {
			problems = append(problems, err.Error())
		}
	}
	if !dry && len(lf.Holds) > 0 {
		n := 0
		for k, v := range lf.Holds {
			if a.Global.Holds[k] != v {
				a.Global.Holds[k] = v
				n++
			}
		}
		if n > 0 {
			ui.Info("set %d holds", n)
			if err := a.saveGlobal(); err != nil {
				return err
			}
		}
	}
	if len(specs) == 0 && len(programs) == 0 && len(extPrograms) == 0 && len(builds) == 0 && len(problems) == 0 {
		ui.Info("everything in %s is installed", file)
	}
	for _, p := range problems {
		ui.Warn("%s", p)
	}
	if len(problems) > 0 {
		return &ExitError{Code: 1}
	}
	return nil
}

// buildRef turns a recorded build version ("v1.2", "main@abc1234") into a
// ref to check out.
func buildRef(v string) string {
	if _, sha, ok := strings.Cut(v, "@"); ok {
		return sha
	}
	return v
}
