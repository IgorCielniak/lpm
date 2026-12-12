package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/build"
	"github.com/IgorCielniak/lpm/internal/fsx"
	"github.com/IgorCielniak/lpm/internal/lang"
	"github.com/IgorCielniak/lpm/internal/pkg"
	"github.com/IgorCielniak/lpm/internal/runtime"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// splitLang separates pip:, npm: and cargo: specs from the rest.
func splitLang(args []string) (langArgs, rest []string) {
	for _, s := range args {
		if _, _, _, ok := lang.Parse(s); ok {
			langArgs = append(langArgs, s)
		} else {
			rest = append(rest, s)
		}
	}
	return
}

// isLangSpec reports whether s looks like a language spec (valid or not),
// so that an invalid name gets a clear error rather than a lookup.
func isLangSpec(s string) bool {
	for _, k := range lang.Kinds {
		if strings.HasPrefix(s, k+":") {
			return true
		}
	}
	return false
}

func (a *App) installLangSpecs(specs []string) error {
	for _, s := range specs {
		kind, name, ver, _ := lang.Parse(s)
		if err := a.installLang(kind, name, ver, a.Opts.Value("in")); err != nil {
			return fmt.Errorf("%s: %w", lang.Key(kind, name), err)
		}
	}
	return nil
}

// langStore finds the store a language package was installed into.
func (a *App) langStore(key string) (*store.Store, error) {
	stores, err := a.storesNamed(nil) // every store (existingStores filters by the arguments)
	if err != nil {
		return nil, err
	}
	for _, st := range stores {
		if st.State.Packages[key] != nil {
			return st, nil
		}
	}
	return nil, nil
}

// installLang installs a package of a language registry with its own tool
// (pip in a virtual environment, npm, cargo) inside a store, and records the
// result there as the built package kind:name.
func (a *App) installLang(kind, name, ver, srcName string) error {
	key := lang.Key(kind, name)
	info, err := lang.Latest(a.Ctx, a.Env.Fetch.Get, kind, name)
	if err != nil {
		if ver == "" {
			return err
		}
		info = &lang.Info{Kind: kind, Name: name} // a pinned version can do without the metadata
	}
	if ver == "" {
		ver = info.Version
	}
	if !lang.ValidVersion(ver) {
		return fmt.Errorf("bad version %q", ver)
	}
	if srcName == "" {
		if st, err := a.langStore(key); err == nil && st != nil {
			srcName = st.Src.Name // upgrades stay in the store of the first install
		} else {
			srcName = a.buildSourceName()
		}
	}
	src := a.Cfg.Source(srcName)
	if src == nil {
		return fmt.Errorf("no build source (set one with `lpm setup --build-source NAME`)")
	}
	if !src.Installable(a.Cfg.Paths.Termux) {
		return fmt.Errorf("source %s cannot run on this machine", srcName)
	}
	if runtime.ChooseForScripts() == "" {
		return errors.New("installing from " + kind + " needs bubblewrap or proot (`lpm doctor --fix` installs proot)")
	}
	if _, err := os.Stat(backend.IndexPath(a.Cfg.Paths, srcName)); err != nil {
		if err := a.syncSources(sourceSlice(src)); err != nil {
			return err
		}
	}
	ix, err := a.Index(srcName)
	if err != nil {
		return err
	}
	st, err := store.Open(a.Env, src)
	if err != nil {
		return err
	}
	if cur := st.State.Packages[key]; cur != nil && cur.Pkg.Version == ver && !a.Opts.Bool("reinstall") {
		ui.Info("%s %s is already installed in the %s store", key, ver, srcName)
		return nil
	}
	userOverride := build.UserOverridePath(a.Cfg.Paths.Config, key)
	ov, err := build.LoadOverride(userOverride)
	if err != nil {
		return err
	}
	tools := build.ToolPackages(src.Backend, append(lang.Tools(kind), ov.Tools...))
	libs := ov.DepsFor(src.Backend, src.Flavor)
	for _, w := range strings.Split(a.Opts.Value("with"), ",") {
		if w = strings.TrimSpace(w); w != "" {
			libs = append(libs, w)
		}
	}
	// what the installed program needs at run time (the rest of the
	// toolchain may go with autoremove)
	var runtimeDeps []string
	switch kind {
	case "pip":
		runtimeDeps = build.ToolPackages(src.Backend, []string{"python"})[:1]
	case "npm":
		runtimeDeps = build.ToolPackages(src.Backend, []string{"node"})[:1]
	}
	if !ui.Quiet {
		fmt.Printf("%s %s %s\n", ui.Bold(key), ui.Green(ver), ui.Dim("(installed with "+kind+" in the "+srcName+" store)"))
		if info.Description != "" {
			fmt.Printf("  %s\n", info.Description)
		}
		fmt.Printf("  toolchain     %s\n", strings.Join(tools, " "))
		if len(libs) > 0 {
			fmt.Printf("  libraries     %s\n", strings.Join(libs, " "))
		}
		for _, f := range ov.Files {
			fmt.Printf("  override      %s\n", f)
		}
	}
	if a.dry() {
		return nil
	}
	if !ui.Confirm("Install?") {
		return &ExitError{Code: 1}
	}
	if err := a.ensureStorePackages(st, ix, tools, libs); err != nil {
		return err
	}
	id := strings.NewReplacer("/", "-", "@", "", ":", "-").Replace(key)
	work := filepath.Join(BuildRoot, id)
	hostWork := filepath.Join(st.Root, strings.TrimPrefix(work, "/"))
	os.RemoveAll(hostWork)
	if err := os.MkdirAll(filepath.Join(hostWork, "stage"), 0o755); err != nil {
		return err
	}
	stage := filepath.Join(work, "stage")
	steps := lang.Steps(kind, name, ver)
	if ov.Steps != "" {
		steps = ov.Steps
	}
	if ov.Pre != "" {
		steps = ov.Pre + "\n" + steps
	}
	if ov.Post != "" {
		steps += "\n" + ov.Post
	}
	env := append(buildEnv(stage, "/usr/local"), ov.Environ()...)
	env = append(env, "LPM_LANG_NAME="+name, "LPM_LANG_VERSION="+ver)
	ui.Info("installing %s %s with %s", key, ver, kind)
	start := time.Now()
	code, err := a.runInStore(st, work, "set -e\n"+steps, env)
	if err != nil || code != 0 {
		return fmt.Errorf("%s failed (exit %d); the work tree is kept at %s\n(extra packages or steps go in %s, see `lpm help build`)",
			kind, code, hostWork, userOverride)
	}
	hostStage := filepath.Join(hostWork, "stage")
	if fsx.NoFiles(hostStage) {
		return fmt.Errorf("%s installed nothing (work tree kept at %s)", kind, hostWork)
	}
	p := &pkg.Package{Name: key, Version: ver, Origin: key, Arch: src.ArchName(), Description: info.Description,
		License: info.License, URL: info.Homepage}
	for _, d := range append(runtimeDeps, libs...) {
		p.Depends = append(p.Depends, pkg.Dep{{Name: d}})
	}
	inst, err := st.InstallTree(hostStage, p)
	if err != nil {
		return err
	}
	os.RemoveAll(hostWork)
	ui.Info("installed %s %s in %s (%d files)", key, ver, time.Since(start).Round(time.Second), len(inst.Files))
	a.exportPackage(st, inst, a.Opts.Bool("force-export"))
	return a.saveGlobal()
}

// infoLang prints what the registry says and where the package is installed.
func (a *App) infoLang(kind, name string) error {
	key := lang.Key(kind, name)
	row := func(k, v string) {
		if v != "" {
			fmt.Printf("%-15s: %s\n", ui.Bold(k), v)
		}
	}
	info, err := lang.Latest(a.Ctx, a.Env.Fetch.Get, kind, name)
	if err != nil {
		return err
	}
	row("Package", key)
	row("Latest", info.Version)
	row("Description", info.Description)
	row("License", info.License)
	row("Homepage", info.Homepage)
	if st, err := a.langStore(key); err == nil && st != nil {
		row("Installed", st.State.Packages[key].Pkg.Version+" in the "+st.Src.Name+" store")
	}
	return nil
}

// upgradeLang checks (and with rebuild, installs) newer registry versions
// of the language packages of st.
func (a *App) upgradeLang(st *store.Store, inst *store.Installed, rebuild bool) {
	kind, name, _, ok := lang.Parse(inst.Pkg.Origin)
	if !ok {
		return
	}
	key := inst.Pkg.Name
	info, err := lang.Latest(a.Ctx, a.Env.Fetch.Get, kind, name)
	if err != nil {
		a.Env.Logf("%s: %v", key, err)
		return
	}
	if info.Version == inst.Pkg.Version {
		return
	}
	if !rebuild {
		ui.Info("%s: %s → %s available (run `lpm upgrade --builds` or `lpm install %s`)", key, inst.Pkg.Version, info.Version, key)
		return
	}
	if err := a.installLang(kind, name, "", st.Src.Name); err != nil {
		ui.Error("%s: %v", key, err)
	}
}
