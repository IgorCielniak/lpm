package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/IgorCielniak/lpm/internal/kconfig"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	register(&command{name: "kernel", args: "check [FEATURE|OPTION...] [--config FILE] | features",
		help: "Check the kernel configuration for what lpm's features or a package need\n\n" +
			"  check                 every feature lpm knows (see `lpm kernel features`)\n" +
			"  check FEATURE...      e.g. sandbox, flatpak, appimage, snapshots, staging\n" +
			"  check OPTION...       kernel options: USER_NS, CONFIG_FUSE_FS, OVERLAY_FS=m (a module will do)\n" +
			"  --config FILE         check a .config (e.g. a kernel not built yet) instead of the running one\n\n" +
			"The running kernel's configuration comes from /proc/config.gz, /boot/config-RELEASE or the\n" +
			"build tree in /lib/modules. Runtime switches (e.g. user.max_user_namespaces = 0) are checked\n" +
			"for the running kernel too. Exits 1 when something is missing.",
		run: cmdKernel})
	valueFlags["config"] = true
}

func cmdKernel(a *App) error {
	sub, args := "check", []string(nil)
	if len(a.Opts.Pos) > 0 {
		sub, args = a.Opts.Pos[0], a.Opts.Pos[1:]
	}
	switch sub {
	case "features":
		w := ui.Table(os.Stdout)
		fmt.Fprintln(w, "FEATURE\tNEEDS\tFOR")
		for _, f := range kconfig.Features {
			var syms []string
			for _, r := range f.Reqs {
				s := r.Sym
				if r.Module {
					s += "(m)"
				}
				syms = append(syms, s)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\n", f.Name, strings.Join(syms, " "), f.Desc)
		}
		return w.Flush()
	case "check":
	default:
		return fmt.Errorf("unknown subcommand %q (lpm help kernel)", sub)
	}
	var c *kconfig.Config
	var err error
	running := a.Opts.Value("config") == ""
	if running {
		c, err = kconfig.Running()
	} else {
		c, err = kconfig.Load(a.Opts.Value("config"))
	}
	if err != nil {
		return err
	}
	fmt.Printf("configuration: %s\n", c.Path)
	feats, extra, err := kernelTargets(args)
	if err != nil {
		return err
	}
	missing := 0
	report := func(title string, rs []kconfig.Req, sysctls []string) {
		var bad []string
		for _, r := range c.Check(rs) {
			if !r.OK {
				have := "not set"
				if r.Value != "" {
					have = r.Value
				}
				bad = append(bad, fmt.Sprintf("%s (is %s)", r.Req, have))
			}
		}
		bad = append(bad, sysctls...)
		if len(bad) == 0 {
			fmt.Printf("%s %s\n", mark(true), title)
			return
		}
		missing++
		fmt.Printf("%s %s\n", mark(false), title)
		for _, b := range bad {
			fmt.Printf("    %s\n", b)
		}
	}
	for _, f := range feats {
		var sys []string
		if running {
			sys = kconfig.SysctlProblems(f, "/proc/sys")
		}
		report(f.Name+": "+f.Desc, f.Reqs, sys)
	}
	if len(extra) > 0 {
		var names []string
		for _, r := range extra {
			names = append(names, r.Sym)
		}
		report(strings.Join(names, " "), extra, nil)
	}
	if missing > 0 {
		return &exitError{code: 1}
	}
	return nil
}

// kernelTargets splits arguments into known features and option names; no
// arguments means every feature.
func kernelTargets(args []string) ([]kconfig.Feature, []kconfig.Req, error) {
	if len(args) == 0 {
		return kconfig.Features, nil, nil
	}
	var feats []kconfig.Feature
	var reqs []kconfig.Req
	for _, a := range args {
		if f, ok := kconfig.Lookup(a); ok {
			feats = append(feats, f)
			continue
		}
		r, ok := kconfig.ParseReq(a)
		if !ok {
			return nil, nil, fmt.Errorf("%q is neither a feature (lpm kernel features) nor a kernel option", a)
		}
		reqs = append(reqs, r)
	}
	return feats, reqs, nil
}

// doctorKernel prints one line about features the running kernel lacks.
func doctorKernel() {
	c, err := kconfig.Running()
	if err != nil {
		fmt.Printf("  kernel %s: configuration not found (lpm kernel check explains)\n", kconfig.Release())
		return
	}
	var lacking []string
	for _, f := range kconfig.Features {
		if f.Name == "ikconfig" { // a convenience, not something lpm needs
			continue
		}
		bad := len(kconfig.SysctlProblems(f, "/proc/sys")) > 0
		for _, r := range c.Check(f.Reqs) {
			bad = bad || !r.OK
		}
		if bad {
			lacking = append(lacking, f.Name)
		}
	}
	if len(lacking) == 0 {
		fmt.Printf("%s kernel %s: everything lpm can use\n", mark(true), kconfig.Release())
		return
	}
	fmt.Printf("  kernel %s lacks what these need: %s (lpm kernel check)\n", kconfig.Release(), strings.Join(lacking, ", "))
}

func mark(b bool) string {
	if b {
		return ui.Green("✓")
	}
	return ui.Yellow("!")
}
