package kernelcmd

import (
	"fmt"
	"os"
	"strings"

	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/kconfig"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	cli.RegisterDoctorCheck(cli.DoctorCheck{Name: "kernel", Order: 20, Run: func(*cli.App) { doctorKernel() }})
	cli.RegisterUpgradeStep(cli.UpgradeStep{Name: "kernels", Order: 20, Run: func(c *cli.App) {
		if len(c.Opts.Pos) == 0 {
			app{c}.reportKernelUpdates() // kernels lpm kernel built: reported, rebuilt by lpm kernel upgrade
		}
	}})
	cli.Register(&cli.Command{Name: "kernel", Dry: cli.ReadOnly, DrySub: map[string]cli.DryMode{"install": cli.DryRun, "upgrade": cli.DryRun, "remove": cli.DryRun, "default": cli.DryRun, "try": cli.DryRun, "clean": cli.DryRun, "grub": cli.DryRun}, Args: "check [FEATURE|OPTION...] [--config FILE] | features | available | list | install [VERSION] | upgrade | remove REL... [--entries] | default [REL] | try [REL] [--cancel] | clean | grub | settings",
		Help: "Kernels: check the configuration; build and install kernel.org releases (Linux From Scratch)\n\n" +
			"  check                 every feature lpm knows (see `lpm kernel features`)\n" +
			"  check FEATURE...      e.g. sandbox, flatpak, appimage, snapshots, staging\n" +
			"  check OPTION...       kernel options: USER_NS, CONFIG_FUSE_FS, OVERLAY_FS=m (a module will do)\n" +
			"  --config FILE         check a .config (e.g. a kernel not built yet) instead of the running one\n\n" +
			"The running kernel's configuration comes from /proc/config.gz, /boot/config-RELEASE or the\n" +
			"build tree in /lib/modules. Runtime switches (e.g. user.max_user_namespaces = 0) are checked\n" +
			"for the running kernel too. Exits 1 when something is missing.\n\n" +
			"Building kernels from source (like Ubuntu's mainline tool, but compiled here):\n" +
			"  available [--all]     kernel.org's mainline, stable and longterm releases, marked when installed\n" +
			"  list                  kernels in /boot and the modules directory: running, GRUB default, built\n" +
			"                        by lpm, in grub.cfg, sizes\n" +
			"  install [VERSION|SERIES|stable|longterm|mainline]   (default: the track in kernel.toml)\n" +
			"      --config FILE|running|RELEASE   base configuration (default: the running kernel's)\n" +
			"      --fragment FILE   options on top (CONFIG_X=y, # CONFIG_Y is not set); repeatable, after\n" +
			"                        the fragments of kernel.toml (--no-fragments: only these)\n" +
			"      --localversion -NAME   CONFIG_LOCALVERSION (default: the base configuration's)\n" +
			"      --llvm, --no-llvm make LLVM=1 (default: when the base configuration was built by clang)\n" +
			"      --menuconfig, --nconfig   edit the configuration before the build\n" +
			"      --prepare         download, verify and configure, show the changes against the base\n" +
			"                        configuration, then stop (nothing built; run again without it)\n" +
			"      --jobs N, --build-dir DIR, --force (replace an installed release, never the running\n" +
			"      one), --unverified (allow unsigned sources: release candidates), --no-snapshot\n" +
			"  upgrade [REL|-LOCAL...]   rebuild lpm's newest kernel of each local version from the newest\n" +
			"                        release of its series (or of its track when the series ended), with\n" +
			"                        the same local version, fragments and toolchain, on top of its own\n" +
			"                        /boot/config-REL; lpm upgrade only reports these\n" +
			"  remove REL... [--purge] [--entries]   remove /boot files, modules and lpm's GRUB entry (--purge:\n" +
			"                        the build directory too); never the running kernel, GRUB's default, or one\n" +
			"                        another GRUB file boots (snap's snapshot menu); one grub.cfg has entries\n" +
			"                        for only with --entries (they are removed too, after a backup, unless that\n" +
			"                        would change the default); one lpm did not build only with --force\n" +
			"  clean [--keep N]      remove lpm's older kernels, keeping N per local version (default: keep in\n" +
			"                        kernel.toml) besides the running and the default one\n" +
			"  clean --trees [REL...] remove the build directories of installed kernels (they stay\n" +
			"                        installed and bootable): all but the running and the default one's,\n" +
			"                        or those named. Without its tree a kernel's module signing key is\n" +
			"                        gone: no more modules can be built for it\n" +
			"  default [REL]         show or set GRUB's default entry (one `set default=` line in grub.cfg,\n" +
			"                        after a backup)\n" +
			"  try [REL] [--cancel]  boot REL once, at the next boot: GRUB clears it before booting it, so a\n" +
			"                        kernel that does not come up is not booted again (grubenv lpm_next; the\n" +
			"                        code is in lpm's GRUB file). Then lpm kernel default REL keeps it.\n" +
			"                        Without REL: what the next boot will be\n" +
			"  grub [--hook] [--write]   lpm's GRUB file and whether grub.cfg reads it; --hook adds the one\n" +
			"                        line that does (backup first), --write rewrites the file\n" +
			"  settings              the settings in effect, and a kernel.toml template\n\n" +
			"install downloads the tarball (kept in source_dir), checks the autosigner's signature of\n" +
			"sha256sums.asc and the tarball's SHA-256, then the .tar.sign of Linus Torvalds or Greg\n" +
			"Kroah-Hartman over the uncompressed tar (verify = \"sha256\" skips this one). Their keys come from\n" +
			"kernel.org's Web Key Directory, must match the fingerprints built into lpm, and are kept in lpm's\n" +
			"own keyring files (never ~/.gnupg). The tree is unpacked to build_root/linux-VERSION and built\n" +
			"out of tree (make O=build_root/linux-VERSION-buildLOCAL, mode 0700, logs and config.diff in its\n" +
			".lpm directory) as the user who ran sudo; the module signing key stays there. After a review\n" +
			"of the configuration (options that olddefconfig dropped, changes against the base) it builds,\n" +
			"takes a snapshot, installs vmlinuz-REL, System.map-REL, config-REL and the modules, runs the\n" +
			"initramfs hook, writes lpm's GRUB file and takes another snapshot. -n shows every step and\n" +
			"command without doing anything. grub.cfg is never rewritten: lpm's entries (copies of the\n" +
			"default entry with the new kernel and initramfs) are in grub_file, which grub.cfg reads with\n" +
			"one line; a new kernel never becomes the default by itself (lpm kernel default).\n\n" +
			"Settings: <config>/kernel.toml (/etc/lpm/kernel.toml for root), keys source_dir, build_root,\n" +
			"track, localversion, fragments, llvm, jobs, make_args, initramfs (\"mkinitramfs-luks {REL}\"),\n" +
			"grub_cfg, grub_file, cmdline, keep, snapshot, verify; see `lpm kernel settings`.",
		Run: cmdKernel})
	cli.RegisterValueFlags("config")
}

func cmdKernel(a *cli.App) error {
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
	case "available", "list", "installed", "install", "upgrade", "remove", "default", "try", "clean", "grub", "settings":
		k, err := app{a}.kernelCtx()
		if err != nil {
			return err
		}
		switch sub {
		case "available":
			return k.cmdAvailable()
		case "list", "installed":
			return k.cmdList()
		case "install":
			return k.cmdInstall(args)
		case "upgrade":
			return k.cmdUpgrade(args)
		case "remove":
			return k.cmdRemove(args)
		case "default":
			return k.cmdDefault(args)
		case "try":
			return k.cmdTry(args)
		case "clean":
			if a.Opts.Bool("trees") {
				return k.cmdCleanTrees(args)
			}
			return k.cmdClean()
		case "grub":
			return k.cmdGrub()
		}
		return k.cmdSettings()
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
			fmt.Printf("%s %s\n", ui.Mark(true), title)
			return
		}
		missing++
		fmt.Printf("%s %s\n", ui.Mark(false), title)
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
		return &cli.ExitError{Code: 1}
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
		fmt.Printf("%s kernel %s: everything lpm can use\n", ui.Mark(true), kconfig.Release())
		return
	}
	fmt.Printf("  kernel %s lacks what these need: %s (lpm kernel check)\n", kconfig.Release(), strings.Join(lacking, ", "))
}
