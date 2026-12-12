package kernelcmd

import (
	"fmt"
	"os"
	"strings"

	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/kernel"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func (k *kernelCtx) cmdAvailable() error {
	rels, err := k.releases()
	if err != nil {
		return err
	}
	inv, _, _, _ := k.inventory()
	kernel.SortReleases(rels)
	w := ui.Table(os.Stdout)
	fmt.Fprintln(w, "TRACK\tVERSION\tRELEASED\t")
	all := k.a.Opts.Bool("all", "a")
	for _, r := range rels {
		if !all && (r.EOL || r.Moniker == "linux-next") {
			continue
		}
		var notes []string
		mv := kernel.MakeVersion(r.Version)
		for _, i := range inv {
			if v, _ := kernel.VersionOfRelease(i.Release); v == r.Version || strings.HasPrefix(i.Release, mv+"-") || i.Release == mv {
				n := "installed " + i.Release
				if i.Running {
					n = "running " + i.Release
				}
				notes = append(notes, n)
			}
		}
		if r.EOL {
			notes = append(notes, "end of life")
		}
		if r.Source == "" {
			notes = append(notes, "no tarball")
		} else if kernel.SumsURL(r.Source) == "" {
			notes = append(notes, "unsigned (git snapshot)")
		}
		ver := r.Version
		if len(notes) > 0 && strings.Contains(notes[0], "running") {
			ver = ui.Green(ver)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.Moniker, ver, r.Date, ui.Dim(strings.Join(notes, ", ")))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if !all {
		fmt.Println(ui.Dim("(--all adds end-of-life series and linux-next; any version can be installed: lpm kernel install 7.3.4)"))
	}
	return nil
}

func (k *kernelCtx) cmdList() error {
	inv, st, m, err := k.inventory()
	if err != nil {
		return err
	}
	if len(inv) == 0 {
		ui.Info("no kernels in %s or %s", k.p.Boot, k.p.Modules)
		return nil
	}
	w := ui.Table(os.Stdout)
	fmt.Fprintln(w, "RELEASE\tSIZE\tSTATUS\tBUILT")
	for _, i := range inv {
		var flags []string
		if i.Running {
			flags = append(flags, ui.Green("running"))
		}
		if i.Default {
			flags = append(flags, ui.Cyan("default"))
		}
		if i.Managed {
			flags = append(flags, "lpm")
		}
		if i.InGrubCfg {
			flags = append(flags, "grub.cfg")
		} else if i.Managed && m != nil && m.Hooked {
			flags = append(flags, "lpm entry")
		}
		if !i.Image {
			flags = append(flags, ui.Yellow("no image"))
		}
		if i.Modules == "" {
			flags = append(flags, ui.Dim("no modules"))
		}
		built := ""
		if r := st.Find(i.Release); r != nil {
			built = r.Installed.Format("2006-01-02") + " " + r.BuildDir
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", ui.Bold(i.Release), fetch.HumanSize(i.Size), strings.Join(flags, ", "), ui.Dim(built))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	for _, r := range st.Kernels {
		found := false
		for _, i := range inv {
			found = found || i.Release == r.Release
		}
		if !found {
			ui.Warn("lpm's list has %s, which is not installed any more (lpm kernel remove %s forgets it)", r.Release, r.Release)
		}
	}
	if m == nil {
		ui.Info("no %s: the GRUB default is unknown", k.p.GrubCfg)
	} else if len(st.Kernels) > 0 && !m.Hooked {
		ui.Warn("%s does not read %s: lpm's kernels are not in the GRUB menu (lpm kernel grub)", k.p.GrubCfg, k.p.GrubFile)
	}
	return nil
}

// ---------------------------------------------------------------- install
