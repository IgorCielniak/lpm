package hostcmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/fsx"
	"github.com/IgorCielniak/lpm/internal/optstore"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// lpm opt: the /opt layout of Linux From Scratch systems (see package optstore).
// Compatible with the optlink tool: same directories, same link records.

func init() {
	cli.RegisterValueFlags("origin") // lpm opt adopt NAME --origin SPEC
	cli.Register(&cli.Command{Name: "opt", Dry: cli.ReadOnly, DrySub: map[string]cli.DryMode{"link": cli.DryRun, "unlink": cli.DryRun, "switch": cli.DryRun, "remove": cli.DryRun, "rm": cli.DryRun, "clean": cli.DryRun, "adopt": cli.DryRun}, Args: "<list|plan|link|unlink|switch|remove|clean|builds|adopt|files|owner|check> [args]",
		Help: "Manage the /opt software layout (Linux From Scratch)\n\n" +
			"  /opt/NAME/VERSION   one version, built with --prefix=/opt/NAME/VERSION\n" +
			"  /opt/NAME/current   the active version\n" +
			"  /opt/scripts/NAME   a local script\n\n" +
			"Commands, libraries, headers, pkg-config files, man pages, desktop files, completions,\n" +
			"schemas and icons are linked into /usr/local through /opt/NAME/current.\n" +
			"optlink.extra in a version lists \"RELATIVE-PATH /ABSOLUTE/TARGET\" links to fixed\n" +
			"system paths; optlink.skip lists paths never to link. Records: /var/lib/optlink.\n\n" +
			"  list [-v]             packages and scripts, versions, link counts (-v: every other version)\n" +
			"  plan NAME             the links NAME would get (changes nothing)\n" +
			"  link NAME...          link packages (nothing changes if a target is taken)\n" +
			"  unlink NAME...        remove the links of packages\n" +
			"  switch NAME VERSION   make VERSION current and link what it adds\n" +
			"  files NAME            the recorded links of NAME\n" +
			"  owner PATH            the package a linked path belongs to\n" +
			"  remove NAME [VERSION] delete a package (links and all versions), or one old version\n" +
			"  builds [NAME...]      lpm's builds in /opt: origin, version, how the sources were\n" +
			"                        verified; with names, everything recorded (BUILD-INFO)\n" +
			"  adopt NAME... [--origin SPEC]  record builds made before lpm recorded builds, without\n" +
			"                        building them: origin its recipe (recipe:NAME) or SPEC (blfs:ID,\n" +
			"                        github:owner/repo…), the installed version as the ref; lpm upgrade\n" +
			"                        then keeps them current\n" +
			"  clean [--keep N] [NAME...]  delete old versions: all but the current one and the N\n" +
			"                        most recently installed others (default 1); -n shows them\n" +
			"  check                 broken links, unlinked packages, missing links, programs\n" +
			"                        missing a library they need\n\n" +
			"lpm remove NAME (or opt:NAME) also removes /opt packages; lpm upgrade reports newer\n" +
			"releases of lpm's builds and lpm upgrade --builds [NAME...] rebuilds them (the old\n" +
			"version stays until removed; hold one with lpm hold opt:NAME).\n" +
			"Changes take a btrfs snapshot first (lpm help snapshots; LPM_NOSNAP=1 skips).",
		Run: func(c *cli.App) error { return cmdOpt(app{c}) }})
}

func cmdOpt(a app) error {
	pos := a.Opts.Pos
	if len(pos) == 0 {
		return errors.New("usage: lpm opt <list|plan|link|unlink|switch|files|owner|check> [args]")
	}
	l := a.OptLayout()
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
		_, err := a.LockState()
		return err
	}
	switch sub {
	case "list", "ls":
		return optList(l, a.Opts.Bool("v", "verbose"))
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
		if a.Dry() {
			for _, n := range args {
				r, links, _, err := l.Plan(n)
				if err != nil {
					return err
				}
				fresh := 0
				for _, k := range links {
					if dst, err := os.Readlink(k.Target); err != nil || dst != filepath.Join(r, k.Rel) {
						fmt.Printf("would link %s -> %s\n", k.Target, filepath.Join(r, k.Rel))
						fresh++
					}
				}
				ui.Info("%s: %d link(s) to make, %d in place (dry run: nothing changed)", n, fresh, len(links)-fresh)
			}
			return nil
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
		if a.Dry() {
			for _, n := range args {
				recs, err := l.Recorded(n)
				if err != nil && !os.IsNotExist(err) {
					return err
				}
				for _, r := range recs {
					fmt.Printf("would remove %s\n", r)
				}
				ui.Info("%s: %d link(s) to remove (dry run: nothing changed)", n, len(recs))
			}
			return nil
		}
		if err := root(); err != nil {
			return err
		}
		defer warnMissingLibs(l)
		for _, n := range args {
			res, err := l.Unlink(n)
			if err != nil {
				return err
			}
			cli.ShowSnapshot(res.Snapshot)
			ui.Info("%s: removed %d link(s)", n, res.Removed)
		}
		return nil
	case "remove", "rm":
		if len(args) == 2 {
			if err := l.CheckRemoveVersion(args[0], args[1]); err != nil {
				return err
			}
			fmt.Printf("  %s %s\n", ui.Red("remove"), filepath.Join(l.Opt, args[0], args[1]))
			if a.Dry() || !ui.Confirm("Proceed?") {
				return nil
			}
			if err := root(); err != nil {
				return err
			}
			res, err := l.Remove(args[0], args[1])
			if err != nil {
				return err
			}
			defer warnMissingLibs(l)
			cli.ShowSnapshot(res.Snapshot)
			ui.Info("%s: removed version %s", args[0], args[1])
			return nil
		}
		if len(args) != 1 {
			return errors.New("usage: lpm opt remove NAME [VERSION]")
		}
		return a.removeOpt(args)
	case "clean":
		return a.optClean(l, args)
	case "adopt":
		return a.optAdopt(l, args, root)
	case "builds":
		builds := optBuilds(l)
		if len(args) > 0 {
			// named: what lpm recorded about each (BUILD-INFO)
			for i, n := range args {
				var found *optBuild
				for j := range builds {
					if builds[j].Name == n {
						found = &builds[j]
					}
				}
				if found == nil {
					return fmt.Errorf("%s: not an lpm build in %s (lpm opt builds lists them)", n, l.Opt)
				}
				b, err := os.ReadFile(found.Info)
				if err != nil {
					return err
				}
				if i > 0 {
					fmt.Println()
				}
				fmt.Printf("%s %s  (%s)\n%s", ui.Bold(found.Name), found.Version, found.Info, b)
				if found.Verified == "" {
					fmt.Println(ui.Dim("(built before lpm recorded how sources were verified)"))
				}
			}
			return nil
		}
		w := ui.Table(os.Stdout)
		fmt.Fprintln(w, "NAME	VERSION	ORIGIN	REF	VERIFIED")
		for _, b := range builds {
			fmt.Fprintf(w, "%s	%s	%s	%s	%s\n", b.Name, b.Version, b.Origin, b.Ref, verifiedShort(b.Verified))
		}
		return w.Flush()
	case "switch":
		if err := need(2, "switch NAME VERSION"); err != nil {
			return err
		}
		if a.Dry() {
			links, _, err := l.PlanVersion(args[0], args[1])
			if err != nil {
				return err
			}
			recs, err := l.Recorded(args[0])
			if err != nil && !os.IsNotExist(err) {
				return err
			}
			want := map[string]bool{}
			for _, k := range links {
				want[k.Target] = true
				if !slices.Contains(recs, k.Target) {
					fmt.Printf("would link %s\n", k.Target)
				}
			}
			for _, r := range recs {
				if !want[r] {
					fmt.Printf("would remove %s\n", r)
				}
			}
			ui.Info("%s: would make %s current, with %d link(s) (dry run: nothing changed)", args[0], args[1], len(links))
			return nil
		}
		if err := root(); err != nil {
			return err
		}
		defer warnMissingLibs(l)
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

func reportLink(name string, res *optstore.LinkResult) {
	cli.ShowSnapshot(res.Snapshot)
	for _, s := range res.Skipped {
		fmt.Println(ui.Dim("skipped (optlink.skip): " + s))
	}
	ui.Info("%s: %d new link(s), %d total -> %s", name, res.Made, res.Total, res.Root)
	if res.Removed > 0 {
		ui.Info("%s: removed %d link(s) to files it no longer has", name, res.Removed)
	}
}

func optList(l *optstore.Layout, all bool) error {
	pkgs, err := l.List()
	if err != nil {
		return err
	}
	w := ui.Table(os.Stdout)
	fmt.Fprintln(w, "NAME\tCURRENT\tLINKS\tOTHER VERSIONS")
	for _, p := range pkgs {
		links := "-"
		if p.Links >= 0 {
			links = fmt.Sprint(p.Links)
		}
		switch {
		case p.Script:
			fmt.Fprintf(w, "%s\tscript\t%s\t\n", p.Name, links)
		case !p.Managed:
			fmt.Fprintf(w, "%s\t-\t-\t(not in the layout)\n", p.Name)
		default:
			cur := p.Current
			if cur == "" {
				cur = "-"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", p.Name, cur, links, otherVersions(l, p, all))
		}
	}
	return w.Flush()
}

// otherVersions lists a package's versions besides the current one, the
// most recently installed first; without all, the two newest and how many
// more there are.
func otherVersions(l *optstore.Layout, p optstore.Package, all bool) string {
	type ver struct {
		name string
		mod  time.Time
	}
	var vs []ver
	for _, v := range p.Versions {
		if v == p.Current {
			continue
		}
		var mod time.Time
		if fi, err := os.Stat(filepath.Join(l.Opt, p.Name, v)); err == nil {
			mod = fi.ModTime()
		}
		vs = append(vs, ver{v, mod})
	}
	sort.SliceStable(vs, func(i, j int) bool { return vs[i].mod.After(vs[j].mod) })
	var names []string
	for i, v := range vs {
		if !all && i == 2 && len(vs) > 3 {
			names = append(names, ui.Dim(fmt.Sprintf("+%d more (lpm opt list -v; lpm opt clean %s)", len(vs)-2, p.Name)))
			break
		}
		names = append(names, v.name)
	}
	return strings.Join(names, " ")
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

// optClean removes old versions of /opt packages (lpm opt clean).
func (a app) optClean(l *optstore.Layout, names []string) error {
	keep := 1
	if v := a.Opts.Value("keep"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return fmt.Errorf("--keep %q: want a number (0 keeps only the current version)", v)
		}
		keep = n
	}
	if len(names) == 0 {
		pkgs, err := l.List()
		if err != nil {
			return err
		}
		for _, p := range pkgs {
			if !p.Script {
				names = append(names, p.Name)
			}
		}
	}
	type job struct{ name, ver, dir string }
	var jobs []job
	var total int64
	for _, n := range names {
		old, err := l.OldVersions(n, keep)
		if err != nil {
			return err
		}
		for _, v := range old {
			d := filepath.Join(l.Opt, n, v)
			jobs = append(jobs, job{n, v, d})
			total += fsx.TreeSize(d)
		}
	}
	if len(jobs) == 0 {
		ui.Info("nothing to clean (keeping the current version and %d more of each)", keep)
		return nil
	}
	for _, j := range jobs {
		fmt.Printf("  %s %s  %s\n", j.name, j.ver, ui.Dim(fetch.HumanSize(fsx.TreeSize(j.dir))))
	}
	if a.Dry() {
		ui.Info("would remove %d old version(s), %s", len(jobs), fetch.HumanSize(total))
		return nil
	}
	if os.Geteuid() != 0 && os.Getenv("LPM_OPT_ROOT") == "" {
		return errors.New("lpm opt clean changes /opt: run it as root")
	}
	if _, err := a.LockState(); err != nil {
		return err
	}
	if !ui.Confirm(fmt.Sprintf("Remove %d old version(s) (%s)?", len(jobs), fetch.HumanSize(total))) {
		return &cli.ExitError{Code: 1}
	}
	if l.Hooks.Snapshot != nil {
		cli.ShowSnapshot(l.Hooks.Snapshot("lpm-opt-clean"))
	}
	snap := l.Hooks.Snapshot
	l.Hooks.Snapshot = nil // one snapshot for the whole clean
	defer func() { l.Hooks.Snapshot = snap }()
	for _, j := range jobs {
		if _, err := l.Remove(j.name, j.ver); err != nil {
			return err
		}
	}
	ui.Info("removed %d old version(s), %s", len(jobs), fetch.HumanSize(total))
	return nil
}

// warnMissingLibs tells, after a change in /opt, which programs and libraries
// of /opt packages no longer find a library they need (lpm opt check lists
// the same). It returns the packages concerned.
func warnMissingLibs(l *optstore.Layout) []string {
	missing, err := l.MissingLibs()
	if err != nil {
		ui.Warn("library check: %v", err)
		return nil
	}
	var pkgs []string
	seen := map[string]bool{}
	for _, m := range missing {
		ui.Warn("%s: %s needs %s, which is not found any more", m.Package, m.File, m.Lib)
		if !seen[m.Package] {
			seen[m.Package] = true
			pkgs = append(pkgs, m.Package)
		}
	}
	if len(pkgs) > 0 {
		ui.Warn("rebuild %s against the new libraries (sudo lpm build --native --rebuild recipe:NAME for recipe builds), or switch the changed package back (lpm opt switch)", strings.Join(pkgs, ", "))
	}
	return pkgs
}
