package kernelcmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/fsx"
	"github.com/IgorCielniak/lpm/internal/kernel"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func (k *kernelCtx) cmdRemove(rels []string) error {
	if len(rels) == 0 {
		return errors.New("usage: lpm kernel remove RELEASE... [--purge] [--force]")
	}
	if err := k.needRoot("remove"); err != nil {
		return err
	}
	unlock, err := k.lock()
	if err != nil {
		return err
	}
	defer unlock()
	inv, st, _, err := k.inventory()
	if err != nil {
		return err
	}
	var targets []*kernel.Installed
	for _, rel := range rels {
		var found *kernel.Installed
		for _, i := range inv {
			if i.Release == rel {
				found = i
			}
		}
		if found == nil {
			if st.Find(rel) != nil { // gone by hand: forget it
				found = &kernel.Installed{Release: rel, Managed: true}
			} else {
				return fmt.Errorf("%s is not installed (lpm kernel list)", rel)
			}
		}
		found.RemoveEntries = k.a.Opts.Bool("entries")
		if err := kernel.CheckRemove(found, k.a.Opts.Bool("force", "f")); err != nil {
			return err
		}
		targets = append(targets, found)
	}
	// --entries: grub.cfg's own entries for them go too (after a backup)
	var cfgText string
	var titles []string
	for _, t := range targets {
		if !t.InGrubCfg {
			continue
		}
		if cfgText == "" {
			b, err := os.ReadFile(k.p.GrubCfg)
			if err != nil {
				return err
			}
			cfgText = string(b)
		}
		text, ts, err := kernel.RemoveEntries(cfgText, t.Release)
		if err != nil {
			return err
		}
		cfgText, titles = text, append(titles, ts...)
	}
	if cfgText != "" {
		// the default must stay the same entry (a numeric default would shift)
		m := k.menu()
		before := k.defaultEntry(m)
		lpmText, _ := os.ReadFile(k.p.GrubFile)
		after := kernel.ParseMenu(cfgText, filepath.Base(k.p.GrubFile), string(lpmText))
		env, _ := os.ReadFile(k.grubEnvPath())
		ae, err := after.DefaultEntry(string(env))
		if before == nil || err != nil || ae == nil || ae.Release() != before.Release() || ae.Title != before.Title {
			return errors.New("removing those grub.cfg entries would change GRUB's default entry (set default= by position?): lpm kernel default REL first, or edit grub.cfg by hand")
		}
	}
	return k.removeKernels(targets, st, k.a.Opts.Bool("purge"), cfgText, titles)
}

func (k *kernelCtx) removeKernels(targets []*kernel.Installed, st *kernel.State, purge bool, cfgText string, cfgTitles []string) error {
	fmt.Println("Remove:")
	var builds []string
	for _, t := range targets {
		fmt.Printf("  %s %s\n", ui.Red("remove"), ui.Bold(t.Release))
		for _, f := range t.Files {
			fmt.Printf("      %s\n", f)
		}
		if t.Modules != "" {
			fmt.Printf("      %s/\n", t.Modules)
		}
		if r := st.Find(t.Release); r != nil {
			if r.Entry != "" {
				fmt.Printf("      its entry in %s\n", k.p.GrubFile)
			}
			if purge && r.BuildDir != "" && fsx.IsDir(r.BuildDir) && !buildDirShared(st, r) {
				fmt.Printf("      %s/ (build directory, with its module signing key)\n", r.BuildDir)
				builds = append(builds, r.BuildDir)
			}
		}
	}
	for _, title := range cfgTitles {
		fmt.Printf("      grub.cfg's entry %q\n", title)
	}
	if k.dry || !ui.Confirm("Proceed?") {
		return nil
	}
	k.snapshot("kernel-remove-" + targets[0].Release)
	// the menu entries go first, so GRUB never offers a kernel that is gone
	if cfgText != "" {
		if err := k.changeGrubCfg(cfgText, fmt.Sprintf("removed %d entr%s", len(cfgTitles), map[bool]string{true: "y", false: "ies"}[len(cfgTitles) == 1])); err != nil {
			return err
		}
	}
	for _, t := range targets {
		st.Remove(t.Release)
	}
	if err := k.writeGrubState(st, false); err != nil {
		return err
	}
	for _, t := range targets {
		for _, f := range t.Files {
			if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		if t.Modules != "" {
			if err := os.RemoveAll(t.Modules); err != nil {
				return err
			}
		}
		ui.Info("removed %s", t.Release)
	}
	if err := st.Save(k.state); err != nil {
		return err
	}
	for _, b := range builds {
		if err := os.RemoveAll(b); err != nil {
			return err
		}
		ui.Info("removed %s", b)
	}
	k.snapGrub()
	return nil
}

// buildDirShared reports whether another record uses r's build directory.
func buildDirShared(st *kernel.State, r *kernel.Record) bool {
	for _, o := range st.Kernels {
		if o.Release != r.Release && o.BuildDir == r.BuildDir {
			return true
		}
	}
	return false
}

// cmdCleanTrees removes the build directories of installed lpm kernels: by
// default all but the running and the default kernel's, or the named ones.
// The kernels stay installed; their records forget the directory.
func (k *kernelCtx) cmdCleanTrees(rels []string) error {
	if err := k.needRoot("clean"); err != nil {
		return err
	}
	unlock, err := k.lock()
	if err != nil {
		return err
	}
	defer unlock()
	st, err := k.loadState()
	if err != nil {
		return err
	}
	for _, rel := range rels {
		if st.Find(rel) == nil {
			return fmt.Errorf("%s is not a kernel lpm installed (lpm kernel list)", rel)
		}
	}
	def := k.defaultRel(k.menu())
	var drop []*kernel.Record
	var total int64
	for i := range st.Kernels {
		r := &st.Kernels[i]
		if r.BuildDir == "" || !fsx.IsDir(r.BuildDir) {
			continue
		}
		if len(rels) > 0 && !slices.Contains(rels, r.Release) {
			continue
		}
		if len(rels) == 0 && (r.Release == k.running || r.Release == def) {
			ui.Info("keeping %s (the %s kernel's)", r.BuildDir, map[bool]string{true: "running", false: "default"}[r.Release == k.running])
			continue
		}
		if _, err := os.Stat(filepath.Join(r.BuildDir, kernel.BuildMarker)); err != nil {
			ui.Info("keeping %s: lpm did not make it", r.BuildDir)
			continue
		}
		shared := false
		for _, o := range st.Kernels {
			if o.Release != r.Release && o.BuildDir == r.BuildDir && !(len(rels) > 0 && slices.Contains(rels, o.Release)) {
				shared = true
			}
		}
		if shared {
			ui.Info("keeping %s: another kernel's build directory too", r.BuildDir)
			continue
		}
		n := fsx.TreeSize(r.BuildDir)
		total += n
		fmt.Printf("  %s %s/ (%s's build directory, %s, with its module signing key)\n", ui.Red("remove"), r.BuildDir, ui.Bold(r.Release), fetch.HumanSize(n))
		drop = append(drop, r)
	}
	if len(drop) == 0 {
		ui.Info("no build directory to remove")
		return nil
	}
	if k.dry || !ui.Confirm(fmt.Sprintf("Remove %d build director%s (%s; the kernels stay installed)?", len(drop), map[bool]string{true: "y", false: "ies"}[len(drop) == 1], fetch.HumanSize(total))) {
		return nil
	}
	for _, r := range drop {
		dir := r.BuildDir
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		r.BuildDir = ""
		if err := st.Save(k.state); err != nil {
			return err
		}
		ui.Info("removed %s", dir)
	}
	return nil
}

func (k *kernelCtx) cmdClean() error {
	if err := k.needRoot("clean"); err != nil {
		return err
	}
	unlock, err := k.lock()
	if err != nil {
		return err
	}
	defer unlock()
	inv, st, m, err := k.inventory()
	if err != nil {
		return err
	}
	keep := k.a.Opts.Int(k.s.Keep, "keep")
	if keep < 1 {
		return errors.New("--keep must be at least 1")
	}
	var targets []*kernel.Installed
	for _, r := range kernel.CleanCandidates(st, keep, k.running, k.defaultRel(m)) {
		t := &kernel.Installed{Release: r.Release, Managed: true}
		for _, i := range inv {
			if i.Release == r.Release {
				t = i
			}
		}
		if err := kernel.CheckRemove(t, false); err != nil {
			ui.Info("keeping %s: %v", r.Release, err)
			continue
		}
		targets = append(targets, t)
	}
	if len(targets) == 0 {
		ui.Info("nothing to clean: at most %d lpm kernel(s) per local version besides the running and the default one", keep)
		return nil
	}
	return k.removeKernels(targets, st, k.a.Opts.Bool("purge"), "", nil)
}
