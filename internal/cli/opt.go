package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/IgorCielniak/lpm/internal/optstore"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// lpm opt: the /opt layout of Linux From Scratch systems (see package optstore).
// Compatible with the optlink tool: same directories, same link records.

func init() {
	register(&command{name: "opt", args: "<list|plan|link|unlink|switch|remove|builds|files|owner|check> [args]",
		help: "Manage the /opt software layout (Linux From Scratch)\n\n" +
			"  /opt/NAME/VERSION   one version, built with --prefix=/opt/NAME/VERSION\n" +
			"  /opt/NAME/current   the active version\n" +
			"  /opt/scripts/NAME   a local script\n\n" +
			"Commands, libraries, headers, pkg-config files, man pages, desktop files, completions,\n" +
			"schemas and icons are linked into /usr/local through /opt/NAME/current.\n" +
			"optlink.extra in a version lists \"RELATIVE-PATH /ABSOLUTE/TARGET\" links to fixed\n" +
			"system paths; optlink.skip lists paths never to link. Records: /var/lib/optlink.\n\n" +
			"  list                  packages and scripts, versions, link counts\n" +
			"  plan NAME             the links NAME would get (changes nothing)\n" +
			"  link NAME...          link packages (nothing changes if a target is taken)\n" +
			"  unlink NAME...        remove the links of packages\n" +
			"  switch NAME VERSION   make VERSION current and link what it adds\n" +
			"  files NAME            the recorded links of NAME\n" +
			"  owner PATH            the package a linked path belongs to\n" +
			"  remove NAME [VERSION] delete a package (links and all versions), or one old version\n" +
			"  builds                packages lpm built (lpm build --native) and their origin\n" +
			"  check                 broken links, unlinked packages, missing links\n\n" +
			"lpm remove NAME (or opt:NAME) also removes /opt packages; lpm upgrade reports newer\n" +
			"releases of lpm's builds and lpm upgrade --builds [NAME...] rebuilds them (the old\n" +
			"version stays until removed; hold one with lpm hold opt:NAME).\n" +
			"Changes take a btrfs snapshot first (lpm help snapshots; LPM_NOSNAP=1 skips).",
		run: cmdOpt})
}

func cmdOpt(a *App) error {
	pos := a.Opts.Pos
	if len(pos) == 0 {
		return errors.New("usage: lpm opt <list|plan|link|unlink|switch|files|owner|check> [args]")
	}
	l := a.optLayout()
	sub, args := pos[0], pos[1:]
	need := func(n int, usage string) error {
		if len(args) != n {
			return errors.New("usage: lpm opt " + usage)
		}
		return nil
	}
	// root: for the subcommands that change /opt and /usr/local, which also
	// take lpm's state lock (an install by lpm build must not run meanwhile)
	root := func() error {
		if os.Geteuid() != 0 && os.Getenv("LPM_OPT_ROOT") == "" {
			return errors.New("lpm opt " + sub + " changes /opt and /usr/local: run it as root")
		}
		_, err := a.lockState()
		return err
	}
	switch sub {
	case "list", "ls":
		return optList(l)
	case "plan":
		if err := need(1, "plan NAME"); err != nil {
			return err
		}
		r, links, skipped, err := l.Plan(args[0])
		if err != nil {
			return err
		}
		for _, k := range links {
			fmt.Printf("%s -> %s/%s\n", k.Target, r, k.Rel)
		}
		for _, s := range skipped {
			fmt.Println(ui.Dim("skipped (optlink.skip): " + s))
		}
		return nil
	case "link":
		if len(args) == 0 {
			return errors.New("usage: lpm opt link NAME...")
		}
		if err := root(); err != nil {
			return err
		}
		for _, n := range args {
			res, err := l.Link(n)
			if err != nil {
				return err
			}
			reportLink(n, res)
		}
		return nil
	case "unlink":
		if len(args) == 0 {
			return errors.New("usage: lpm opt unlink NAME...")
		}
		if err := root(); err != nil {
			return err
		}
		for _, n := range args {
			res, err := l.Unlink(n)
			if err != nil {
				return err
			}
			showSnapshot(res.Snapshot)
			ui.Info("%s: removed %d link(s)", n, res.Removed)
		}
		return nil
	case "remove", "rm":
		if len(args) == 2 {
			if err := root(); err != nil {
				return err
			}
			res, err := l.Remove(args[0], args[1])
			if err != nil {
				return err
			}
			showSnapshot(res.Snapshot)
			ui.Info("%s: removed version %s", args[0], args[1])
			return nil
		}
		if len(args) != 1 {
			return errors.New("usage: lpm opt remove NAME [VERSION]")
		}
		return a.removeOpt(args)
	case "builds":
		w := ui.Table(os.Stdout)
		fmt.Fprintln(w, "NAME	VERSION	ORIGIN	REF")
		for _, b := range optBuilds(l) {
			fmt.Fprintf(w, "%s	%s	%s	%s\n", b.Name, b.Version, b.Origin, b.Ref)
		}
		return w.Flush()
	case "switch":
		if err := need(2, "switch NAME VERSION"); err != nil {
			return err
		}
		if err := root(); err != nil {
			return err
		}
		res, err := l.Switch(args[0], args[1])
		if err != nil {
			return err
		}
		ui.Info("%s: current -> %s", args[0], args[1])
		reportLink(args[0], res)
		return optCheck(l, true)
	case "files":
		if err := need(1, "files NAME"); err != nil {
			return err
		}
		rec, err := l.Recorded(args[0])
		if err != nil {
			return fmt.Errorf("%s: no links recorded", args[0])
		}
		for _, t := range rec {
			dest, err := os.Readlink(t)
			if err != nil {
				dest = ui.Red("MISSING")
			}
			fmt.Printf("%s -> %s\n", t, dest)
		}
		return nil
	case "owner":
		if err := need(1, "owner PATH"); err != nil {
			return err
		}
		name, script, err := l.Owner(args[0])
		if err != nil {
			return err
		}
		if script {
			fmt.Println("script:", name)
		} else {
			fmt.Println("package:", name)
		}
		return nil
	case "check":
		return optCheck(l, false)
	}
	return fmt.Errorf("unknown subcommand %q (lpm help opt)", sub)
}

func showSnapshot(msg string) {
	for _, line := range strings.Split(msg, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			fmt.Println(ui.Dim(line))
		}
	}
}

func reportLink(name string, res *optstore.LinkResult) {
	showSnapshot(res.Snapshot)
	for _, s := range res.Skipped {
		fmt.Println(ui.Dim("skipped (optlink.skip): " + s))
	}
	ui.Info("%s: %d new link(s), %d total -> %s", name, res.Made, res.Total, res.Root)
	if res.Removed > 0 {
		ui.Info("%s: removed %d link(s) to files it no longer has", name, res.Removed)
	}
}

func optList(l *optstore.Layout) error {
	pkgs, err := l.List()
	if err != nil {
		return err
	}
	w := ui.Table(os.Stdout)
	fmt.Fprintln(w, "NAME\tCURRENT\tVERSIONS\tLINKS")
	for _, p := range pkgs {
		links := "-"
		if p.Links >= 0 {
			links = fmt.Sprint(p.Links)
		}
		switch {
		case p.Script:
			fmt.Fprintf(w, "%s\tscript\t-\t%s\n", p.Name, links)
		case !p.Managed:
			fmt.Fprintf(w, "%s\t-\t(not in the layout)\t-\n", p.Name)
		default:
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", p.Name, p.Current, strings.Join(p.Versions, " "), links)
		}
	}
	return w.Flush()
}

func optCheck(l *optstore.Layout, quiet bool) error {
	probs, err := l.Check()
	if err != nil {
		return err
	}
	if len(probs) == 0 {
		if !quiet {
			ui.Info("everything consistent")
		}
		return nil
	}
	for _, p := range probs {
		fmt.Println(p)
	}
	return fmt.Errorf("%d problem(s)", len(probs))
}

// doctorOpt summarizes the /opt layout for lpm doctor on LFS.
func doctorOpt() {
	l := optstore.Default()
	pkgs, err := l.List()
	if err != nil {
		fmt.Printf("  %s /opt: %v\n", ui.Red("✗"), err)
		return
	}
	n, scripts := 0, 0
	for _, p := range pkgs {
		switch {
		case p.Script:
			scripts++
		case p.Managed:
			n++
		}
	}
	probs, err := l.Check()
	switch {
	case err != nil:
		fmt.Printf("  /opt layout: %d packages, %d scripts; check failed: %v\n", n, scripts, err)
	case len(probs) > 0:
		fmt.Printf("  /opt layout: %d packages, %d scripts; %s (lpm opt check)\n", n, scripts, ui.Yellow(fmt.Sprintf("%d problem(s)", len(probs))))
	default:
		fmt.Printf("  /opt layout: %d packages, %d scripts, links consistent\n", n, scripts)
	}
}
