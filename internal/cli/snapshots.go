package cli

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/IgorCielniak/lpm/internal/native"
	"github.com/IgorCielniak/lpm/internal/optstore"
	"github.com/IgorCielniak/lpm/internal/sysnap"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// Snapshots returns the btrfs snapshot manager for the host's root filesystem.
func (a *App) Snapshots() *sysnap.Manager {
	if a.snaps == nil {
		esc, _ := native.Escalator(a.Cfg.Settings.Escalate)
		a.snaps = sysnap.Detect(sysnap.Options{Mode: a.Cfg.Settings.Snapshots, Dir: a.Cfg.Settings.SnapshotDir,
			Keep: a.Cfg.Settings.SnapshotKeep, Escalate: esc})
	}
	return a.snaps
}

// optLayout is the /opt layout with lpm's snapshot hook.
func (a *App) OptLayout() *optstore.Layout {
	l := optstore.Default()
	if os.Getenv("LPM_OPT_ROOT") == "" {
		l.Hooks.Snapshot = func(reason string) string { return a.Snapshots().Before(reason) }
	}
	return l
}

func init() {
	register(&command{Name: "snapshots", Dry: readOnly, DrySub: map[string]dryMode{"boot": dryRun, "create": dryRefused, "delete": dryRun, "rm": dryRun, "prune": dryRun}, Aliases: []string{"snapshot"}, Args: "[list | diff NAME [PATH...] | boot NAME | create [REASON] | delete NAME... | prune [--keep N]]",
		Help: "btrfs snapshots of the root filesystem\n\n" +
			"Before lpm changes the host (installing, removing or upgrading with the native package\n" +
			"manager, lpm opt, lpm build --native on LFS) it takes one read-only snapshot of /, when /\n" +
			"is a btrfs subvolume. It uses snap(1) when installed (LFS; snapshots appear in GRUB),\n" +
			"else snapper with a \"root\" configuration, else its own snapshots in /.lpm-snapshots\n" +
			"(settings: snapshots = auto|off, snapshot_dir, snapshot_keep; LPM_NOSNAP=1 skips once).\n\n" +
			"  list               the backend and lpm's own snapshots (snap/snapper list theirs)\n" +
			"  diff NAME          packages added, removed or changed since snapshot NAME (/opt, dpkg,\n" +
			"                     pacman, apk, xbps, rpm); NAME may be any snapshot in /.snapshots or a path\n" +
			"  diff NAME PATH...  files added (A), deleted (D) or modified (M) under PATH since then\n" +
			"  boot NAME          make lpm's snapshot NAME bootable from GRUB: a writable copy (lpm-boot)\n" +
			"                     and a menu entry cloned from the running kernel's (--clear removes them)\n" +
			"  create [REASON]    take one now\n" +
			"  delete NAME...     delete lpm snapshots\n" +
			"  prune [--keep N]   keep the newest N lpm snapshots (default: snapshot_keep)\n\n" +
			"To get files back, copy them out of the snapshot; to return to one completely, boot it\n" +
			"(lpm snapshots boot, or snap's GRUB menu) and, if it is right, make it the default\n" +
			"subvolume with btrfs-progs.",
		Run: cmdSnapshots})
}

func cmdSnapshots(a *App) error {
	m := a.Snapshots()
	sub, args := "list", []string(nil)
	if len(a.Opts.Pos) > 0 {
		sub, args = a.Opts.Pos[0], a.Opts.Pos[1:]
	}
	needNative := func() error {
		if m.Kind == sysnap.None {
			return errors.New("no snapshots: " + m.Reason)
		}
		if m.Kind != sysnap.Native {
			return fmt.Errorf("snapshots are managed by %s here; use it to %s them", m.Kind, sub)
		}
		if os.Geteuid() != 0 {
			return fmt.Errorf("lpm snapshots %s needs root", sub)
		}
		return nil
	}
	switch sub {
	case "list", "ls":
		fmt.Printf("backend: %s\n", cmp.Or(m.Kind, "none")+" ("+m.Reason+")")
		switch m.Kind {
		case sysnap.Snap:
			return passthrough(m.Kind, "/usr/local/bin/snap", "list")
		case sysnap.Snapper:
			return passthrough(m.Kind, "snapper", "-c", "root", "list")
		case sysnap.None:
			return nil
		}
		list, err := m.List()
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Println("no lpm snapshots yet")
			return nil
		}
		w := ui.Table(os.Stdout)
		fmt.Fprintln(w, "NAME\tTAKEN\tREASON")
		for _, s := range list {
			fmt.Fprintf(w, "%s\t%s\t%s\n", s.Name, s.Time.Format("2006-01-02 15:04:05"), s.Reason)
		}
		return w.Flush()
	case "diff":
		if len(args) == 0 {
			return errors.New("usage: lpm snapshots diff NAME [PATH...]")
		}
		snap, err := m.Resolve(args[0])
		if err != nil {
			return err
		}
		if len(args) == 1 {
			changes := sysnap.DiffPackages(sysnap.ReadPackages(snap), sysnap.ReadPackages(m.Root))
			if len(changes) == 0 {
				ui.Info("no package changes since %s", args[0])
				return nil
			}
			fmt.Printf("packages, %s → now:\n", args[0])
			w := ui.Table(os.Stdout)
			for _, c := range changes {
				switch {
				case c.From == "":
					fmt.Fprintf(w, "  %s\t%s\t%s\t%s\n", c.DB, ui.Green("+"), c.Name, c.To)
				case c.To == "":
					fmt.Fprintf(w, "  %s\t%s\t%s\t%s\n", c.DB, ui.Red("-"), c.Name, c.From)
				default:
					fmt.Fprintf(w, "  %s\t%s\t%s\t%s → %s\n", c.DB, ui.Cyan("~"), c.Name, c.From, c.To)
				}
			}
			return w.Flush()
		}
		total := 0
		for _, p := range args[1:] {
			fc, err := sysnap.DiffFiles(snap, m.Root, p)
			if err != nil {
				return err
			}
			for _, c := range fc {
				col := map[byte]func(string) string{'A': ui.Green, 'D': ui.Red, 'M': ui.Cyan}[c.Kind]
				how := ""
				if c.How != "" {
					how = ui.Dim(" (" + c.How + ")")
				}
				fmt.Printf("%s %s%s\n", col(string(c.Kind)), c.Path, how)
			}
			total += len(fc)
		}
		if total == 0 {
			ui.Info("no changes under %s since %s", strings.Join(args[1:], " "), args[0])
		}
		return nil
	case "boot":
		bp := sysnap.DefaultBootPaths()
		if a.Opts.Bool("clear") {
			if err := needNative(); err != nil {
				return err
			}
			if err := m.ClearBoot(bp); err != nil {
				return err
			}
			ui.Info("removed the boot copy and its GRUB entry")
			return nil
		}
		if len(args) != 1 {
			return errors.New("usage: lpm snapshots boot NAME | --clear")
		}
		p, err := m.PlanBoot(args[0], bp)
		if err != nil {
			return err
		}
		if err := needNative(); err != nil {
			return err
		}
		fmt.Printf("Boot %s:\n", args[0])
		fmt.Printf("  writable copy  %s (subvol=%s; replaces an earlier one)\n", p.Copy, p.SubvolPath)
		fmt.Printf("  GRUB entry     %s, from the running kernel's entry in %s:\n", p.CfgFile, p.GrubCfg)
		for _, l := range strings.Split(strings.TrimRight(p.Entry, "\n"), "\n") {
			fmt.Printf("      %s\n", ui.Dim(l))
		}
		if p.HookFile != "" {
			fmt.Printf("  GRUB hook      %s (sources the entry; run update-grub or grub-mkconfig once after this)\n", p.HookFile)
		}
		for _, w := range p.Warnings {
			ui.Warn("%s", w)
		}
		if a.dry() || !ui.Confirm("Proceed?") {
			return nil
		}
		if err := m.Boot(p, bp); err != nil {
			return err
		}
		switch {
		case p.Hooked:
			ui.Info("ready: choose \"lpm snapshot %s\" in the GRUB menu at the next boot", args[0])
		case p.HookFile != "":
			ui.Info("run `update-grub` (or `grub-mkconfig -o %s`) once; then choose \"lpm snapshot %s\" in the GRUB menu", p.GrubCfg, args[0])
		default:
			ui.Info("%s does not read %s yet; add these lines to it once (lpm does not edit it):\n\n%s\n", p.GrubCfg, sysnap.BootCfg, sysnap.GrubHook)
		}
		ui.Info("the snapshot runs as a writable copy: changes there are lost with the next `lpm snapshots boot`; the normal entry boots the system as it was")
		return nil
	case "create":
		if m.Kind == sysnap.None {
			return errors.New("no snapshots: " + m.Reason)
		}
		reason := "manual"
		if len(args) > 0 {
			reason = args[0]
		}
		msg, err := m.Create(reason)
		if err != nil {
			return err
		}
		ShowSnapshot(msg)
		return nil
	case "delete", "rm":
		if len(args) == 0 {
			return errors.New("usage: lpm snapshots delete NAME...")
		}
		if err := needNative(); err != nil {
			return err
		}
		if a.dry() {
			if err := m.CheckDelete(args...); err != nil {
				return err
			}
			for _, n := range args {
				fmt.Printf("would delete %s\n", n)
			}
			return nil
		}
		if err := m.Delete(args...); err != nil {
			return err
		}
		ui.Info("deleted %d snapshot(s)", len(args))
		return nil
	case "prune":
		if err := needNative(); err != nil {
			return err
		}
		if a.dry() {
			old, err := m.PruneCandidates(a.Opts.Int(m.Keep, "keep"))
			for _, s := range old {
				fmt.Printf("would delete %s\n", s.Name)
			}
			if err == nil && len(old) == 0 {
				ui.Info("nothing to prune")
			}
			return err
		}
		gone, err := m.Prune(a.Opts.Int(m.Keep, "keep"))
		for _, g := range gone {
			ui.Info("deleted %s", g)
		}
		if err == nil && len(gone) == 0 {
			ui.Info("nothing to prune")
		}
		return err
	}
	return fmt.Errorf("unknown subcommand %q (lpm help snapshots)", sub)
}

func passthrough(name, bin string, args ...string) error {
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// ShowSnapshot prints what the snapshot hook said (dimmed), if anything.
func ShowSnapshot(msg string) {
	for _, line := range strings.Split(msg, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			fmt.Println(ui.Dim(line))
		}
	}
}
