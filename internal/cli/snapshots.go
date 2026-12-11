package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"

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
func (a *App) optLayout() *optstore.Layout {
	l := optstore.Default()
	if os.Getenv("LPM_OPT_ROOT") == "" {
		l.Hooks.Snapshot = func(reason string) string { return a.Snapshots().Before(reason) }
	}
	return l
}

func init() {
	register(&command{name: "snapshots", aliases: []string{"snapshot"}, args: "[list | create [REASON] | delete NAME... | prune [--keep N]]",
		help: "btrfs snapshots of the root filesystem\n\n" +
			"Before lpm changes the host (installing, removing or upgrading with the native package\n" +
			"manager, lpm opt, lpm build --native on LFS) it takes one read-only snapshot of /, when /\n" +
			"is a btrfs subvolume. It uses snap(1) when installed (LFS; snapshots appear in GRUB),\n" +
			"else snapper with a \"root\" configuration, else its own snapshots in /.lpm-snapshots\n" +
			"(settings: snapshots = auto|off, snapshot_dir, snapshot_keep; LPM_NOSNAP=1 skips once).\n\n" +
			"  list               the backend and lpm's own snapshots (snap/snapper list theirs)\n" +
			"  create [REASON]    take one now\n" +
			"  delete NAME...     delete lpm snapshots\n" +
			"  prune [--keep N]   keep the newest N lpm snapshots (default: snapshot_keep)\n\n" +
			"To get files back, copy them out of the snapshot; to return to one completely, boot it\n" +
			"(snap: GRUB menu) or make it the default subvolume with btrfs-progs.",
		run: cmdSnapshots})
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
		fmt.Printf("backend: %s\n", orStr(m.Kind, "none")+" ("+m.Reason+")")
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
		showSnapshot(msg)
		return nil
	case "delete", "rm":
		if len(args) == 0 {
			return errors.New("usage: lpm snapshots delete NAME...")
		}
		if err := needNative(); err != nil {
			return err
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
