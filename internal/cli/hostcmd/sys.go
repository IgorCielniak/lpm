package hostcmd

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/sysstore"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	cli.Register(&cli.Command{Name: "sys", Lock: false,
		Dry: cli.ReadOnly, DrySub: map[string]cli.DryMode{"install": cli.DryRun, "adopt": cli.DryRun, "remove": cli.DryRun,
			"rm": cli.DryRun, "undo": cli.DryRun, "triggers": cli.DryRun, "site": cli.DryRun},
		Args: "[list] | info NAME | files NAME | owner PATH... | check [NAME...] | audit [NAME...] | merge-lib64 [--keep-usr-lib] | unowned [DIR...] | versions [NAME...] | triggers [--run] [NAME...] | site [add|update|forget|remote|sync] | install NAME | adopt [--again] NAME | adopt --from book|records|archive|book+archive [--again] NAME... | remove NAME... | history | undo [ID]",
		Help: "System packages: software in /usr, /etc and /var of a host without a distribution package manager\n\n" +
			"A recipe with target = \"system\" builds with PREFIX=/usr; lpm records every file it installs\n" +
			"(a manifest per package) and changes the system so that each change can be undone.\n\n" +
			"  list                  the system packages (adopted: recorded from what was installed before lpm)\n" +
			"  info NAME             version, origin, how its sources were verified, its files' count\n" +
			"  files NAME            the files of a package\n" +
			"  versions [NAME...]    the installed version of book packages next to the book's, from\n" +
			"                        their .pc files, doc directory, install record and /sources (all\n" +
			"                        present ones not adopted yet without names); -v: all the evidence\n" +
			"  owner PATH...         which package a file belongs to (through /lib → /usr/lib …)\n" +
			"  check [NAME...]       the files against the manifests: missing, changed, mode, symlinks\n" +
			"  merge-lib64           move what /usr/lib64 has into /usr/lib and make /usr/lib64 a symlink\n" +
			"                        to lib (one library directory): renames, so the same files; what both\n" +
			"                        have alike goes from lib64 (kept in the transaction's backup), what\n" +
			"                        differs stops it (--keep-usr-lib keeps /usr/lib's); the manifests\n" +
			"                        follow; the empty directory is swapped for the symlink atomically.\n" +
			"                        lpm sys undo reverts it (/lib64, the loader's directory, is not touched)\n" +
			"  audit [NAME...]       the recipes against what the installed packages show of how they\n" +
			"                        were built, without building: the version, the configure command the\n" +
			"                        software records (gcc -v, Python's CONFIG_ARGS, Perl's config_args),\n" +
			"                        static libraries against --disable-static, /usr/lib64 in .pc and .la\n" +
			"                        files, versioned doc directories, /etc and /var without --sysconfdir or\n" +
			"                        --localstatedir, paths the install steps name; exits 1 on a difference.\n" +
			"                        Only a build shows everything (lpm sys adopt NAME builds and compares)\n" +
			"                        (a changed file in /etc is reported, not an error); exits 1 on problems\n" +
			"  unowned [DIR...]      files no system package owns (default /usr /etc), with --count per\n" +
			"                        directory: what is left to adopt\n" +
			"  triggers [--run] [NAME...]  the files made from the files of many packages (ld.so.cache,\n" +
			"                        the MIME database, schemas, icon caches, udev's hwdb, man's index…):\n" +
			"                        no package's, made again after a change to what they are made from;\n" +
			"                        exits 1 when one is stale or not made; --run makes those (or the\n" +
			"                        named ones); -v: what each is and its command\n" +
			"  site                  the machine's own files (configuration written for it: fstab, hostname,\n" +
			"                        its services…) as the package site; what changed since tracked\n" +
			"  site add PATH...      track files (a directory: the files below it) as they are (in /usr,\n" +
			"                        /etc, /var, or /opt/scripts: the machine's own scripts); a file\n" +
			"                        with a secret (by its name, its mode: not everyone may read it, its\n" +
			"                        content: a private key, a passphrase; or --secret) is tracked by its\n" +
			"                        checksum only. Files a package owns or a trigger makes are skipped\n" +
			"  site update           record the tracked files that changed as they are now\n" +
			"  site forget PATH...   stop tracking them (the files stay)\n" +
			"  site remote URL [--key SSH-KEY]  keep a copy in a git repository there: each change is\n" +
			"                        committed in /var/lib/lpm/site (files/, MANIFEST) and pushed; never\n" +
			"                        the secrets, nor their checksums. site sync: copy and push now\n" +
			"  install NAME          build recipe NAME and install it: the plan (added, replaced, removed,\n" +
			"                        kept configuration) is shown first; files other packages own are\n" +
			"                        refused (--replace takes them over). Same as lpm build --native recipe:NAME.\n" +
			"                        Before anything changes (install, upgrade, remove), the library check\n" +
			"                        runs the dynamic loader (as ldd -r: every library found, every symbol\n" +
			"                        bound) over the system as the change would leave it, in a private mount\n" +
			"                        namespace: the package's programs and libraries and everything on the\n" +
			"                        system that needs a library it adds, replaces or removes. A library not\n" +
			"                        found or a symbol gone that was not so before, or a .pc file naming a\n" +
			"                        library or include directory that does not exist, stops the change\n" +
			"                        (--ignore-libs goes ahead anyway)\n" +
			"  adopt NAME            software the system has from before lpm (the LFS book, by hand): build\n" +
			"                        the recipe at the installed version and record the files of it that are\n" +
			"                        on disk as package NAME, changing nothing; later upgrades replace exactly\n" +
			"                        those files and remove the ones a new version drops\n" +
			"  adopt --from book NAME...  the same without building: the files the LFS or BLFS book lists\n" +
			"                        (programs, libraries, directories, their man and info pages, .pc files,\n" +
			"                        translations), less those another installed book package lists too and\n" +
			"                        those below its directories installed hours after its own files (other\n" +
			"                        software put them there: D-Bus's services directory), or days before\n" +
			"                        them and not in its source archive; a program's man pages are sections\n" +
			"                        1, 6 and 8 (not chown(2)); the\n" +
			"                        recipe is written from the book when there is none (--version V: the\n" +
			"                        installed version of one package). A list from the book may miss files\n" +
			"                        (they stay unowned), so an upgrade asks before removing what only the\n" +
			"                        list names. Packages adopted already are skipped: run it again after a\n" +
			"                        failure\n" +
			"  adopt --from records NAME...  the files Python or Perl software recorded installing (a\n" +
			"                        dist-info RECORD, a .packlist; Perl's own for perl): exact, and the\n" +
			"                        version is the record's\n" +
			"  adopt --again ...     record a package adopted before anew (a build, or a list): nothing on\n" +
			"                        disk changes and lpm sys undo brings its old manifest back; never a\n" +
			"                        package lpm installed (lpm sys install --rebuild builds that again).\n" +
			"                        Of a file two book lists name, a package gets the one installed within\n" +
			"                        an hour of its own files (inetutils' traceroute, not BLFS traceroute's)\n" +
			"  adopt --from archive NAME...  software that only copies files (man-pages, fonts, data):\n" +
			"                        the files of its recipe's verified source archive that the system has\n" +
			"                        with the same content (a file whose content more than one system file\n" +
			"                        has is left out)\n" +
			"  adopt --from book+archive NAME...  both: the book's lists for what is built (programs,\n" +
			"                        libraries) and the archive for what is copied (headers, data)\n" +
			"  remove NAME...        remove packages (configuration you changed stays)\n" +
			"  history               the changes, newest last\n" +
			"  undo [ID]             revert a change (default: the newest not undone): what it installed goes,\n" +
			"                        what it replaced or removed comes back from its backup; refused when its\n" +
			"                        files changed since (--force)\n\n" +
			"Configuration in /etc and /var that differs from what the package last installed is never\n" +
			"overwritten: the new version goes next to it as FILE.lpmnew. Upgrades: lpm upgrade reports new\n" +
			"releases of system recipes like /opt builds (sudo lpm upgrade --builds NAME builds them).",
		Run: func(c *cli.App) error { return cmdSys(app{c}) }})
	cli.RegisterHostPackages(cli.HostPackages{
		Prefix: "sys",
		Lookup: func(c *cli.App, spec string) (string, bool) {
			n, ok := strings.CutPrefix(spec, "sys:")
			if !ok && !c.Native().LFS { // bare names are system packages on LFS only
				return "", false
			}
			if !sysstore.ValidName(n) {
				return "", false
			}
			return n, app{c}.sysStore().Installed(n)
		},
		Remove: func(c *cli.App, names []string) error { return app{c}.sysRemove(names) },
		BuildRef: func(c *cli.App, name string) string {
			if p, err := (app{c}).sysStore().Load(name); err == nil && p.Origin != "" {
				return p.Version
			}
			return ""
		},
	})
}

// sysStore is the system store: / on the host, LPM_SYS_ROOT in tests (no
// snapshots or system tools then).
func (a app) sysStore() *sysstore.Store {
	root := cmp.Or(os.Getenv("LPM_SYS_ROOT"), "/")
	s := sysstore.New(root)
	s.AdoptAgain = a.Opts.Bool("again")
	opt := a.OptLayout().Opt
	s.Others = func(p string) string { // links of /opt builds (girepository, D-Bus, udev …)
		if t, err := os.Readlink(filepath.Join(s.Root, p)); err == nil && strings.HasPrefix(t, opt+"/") {
			name, _, _ := strings.Cut(strings.TrimPrefix(t, opt+"/"), "/")
			return "/opt build " + name
		}
		// the modules of a kernel in /boot are the kernel's (lpm kernel)
		if rest, ok := strings.CutPrefix(p, "/usr/lib/modules/"); ok {
			if rel, _, ok := strings.Cut(rest, "/"); ok {
				if _, err := os.Stat(filepath.Join(s.Root, "boot", "vmlinuz-"+rel)); err == nil {
					return "kernel " + rel + " (lpm kernel)"
				}
			}
		}
		return ""
	}
	if root == "/" {
		sm := a.Snapshots()
		s.Hooks.Snapshot = sm.Before
		s.Hooks.After = sysAfter
	}
	return s
}

// installSystemBuild installs (or with adopt, records) a system recipe's
// staging tree as package name, showing the plan and asking first.
func (a app) installSystemBuild(name, ver, origin, stage string, adopt bool) error {
	s := a.sysStore()
	release, err := a.LockState()
	if err != nil {
		return err
	}
	defer release()
	pkg := &sysstore.Package{Name: name, Version: ver, Origin: origin, Verified: verifiedHow}
	if adopt {
		rep, tx, err := s.Adopt(pkg, stage)
		if rep != nil {
			for _, d := range rep.Differ {
				ui.Info("differs from the build (the installed file is recorded): %s", d)
			}
			for _, m := range rep.Missing {
				a.Env.Logf("not installed (left out): %s", m)
			}
			if len(rep.Missing) > 0 {
				ui.Info("%s the build has are not on this system (left out of the manifest)", ui.NOf(len(rep.Missing), "file"))
			}
			for _, o := range rep.Owned {
				ui.Warn("another package owns %s (left out)", o)
			}
			if len(rep.Generated) > 0 {
				ui.Info("%s a trigger makes (%s…): no package's, left out (lpm sys triggers)", ui.NOf(len(rep.Generated), "file"), rep.Generated[0])
			}
		}
		if err != nil {
			return err
		}
		ui.Info("adopted %s %s: %s recorded (transaction %s; lpm sys files %s)", name, ver, ui.NOf(rep.Recorded, "path"), tx.ID, name)
		return nil
	}
	if critical[name] && s.Root == "/" && !a.Opts.Bool("force") {
		return fmt.Errorf("%s holds the dynamic loader and C library every program needs: replacing them file by file on the running system "+
			"can leave a new loader with an old libc for a moment. Do it from a snapshot or rescue boot, or with --force "+
			"(a snapshot is taken first; lpm sys undo goes back)", name)
	}
	plan, err := s.PlanInstall(pkg, stage, sysstore.PlanOptions{Replace: a.Opts.Bool("replace")})
	if err != nil {
		return err
	}
	showSysPlan(plan, a.Opts.Bool("v", "verbose"))
	// an older copy the loader finds first would go on being used: stop
	// before anything changes (one the book's list of the old version names
	// may still be removed below)
	uncertain := map[string]bool{}
	for _, e := range plan.Uncertain {
		uncertain[e.Path] = true
	}
	var hidden []sysstore.Shadow
	for _, h := range s.Shadowed(plan) {
		if !uncertain[h.Old] {
			hidden = append(hidden, h)
		}
	}
	if err := shadowError(s, hidden); err != nil {
		return err
	}
	if !plan.Changes() && plan.Old != nil && plan.Old.Version == ver {
		ui.Info("%s %s: the system has these files already", name, ver)
	}
	if !ui.Confirm("Apply these changes to the system (a backup of what is replaced or removed is kept for lpm sys undo)?") {
		return &cli.ExitError{Code: 1}
	}
	if len(plan.Uncertain) > 0 {
		n := ui.NOf(len(plan.Uncertain), "file")
		if ui.ConfirmRisky(fmt.Sprintf("Also remove the %s only the book's list of %s %s names (the new version does not have them)?", n, name, plan.Old.Version)) {
			plan.RemoveUncertain()
		} else {
			ui.Info("kept the %s (no package owns them now: lpm sys unowned lists them)", n)
		}
	}
	if err := shadowError(s, s.Shadowed(plan)); err != nil {
		return err
	}
	if err := a.checkLibs(s, planLibChange(plan)); err != nil {
		return err
	}
	tx, err := s.Apply(plan)
	if tx != nil {
		cli.ShowSnapshot(tx.Snapshot)
	}
	if err != nil {
		return err
	}
	for _, p := range tx.LpmNew {
		ui.Warn("kept your %s; the new version is %s.lpmnew (compare and merge them)", p, p)
	}
	verb := "installed"
	if tx.From != "" {
		verb = "upgraded " + tx.From + " →"
	}
	ui.Info("%s %s %s (transaction %s: `lpm sys undo %s` goes back)", name, verb, ver, tx.ID, tx.ID)
	return nil
}

// showSysPlan prints what an install changes.
func showSysPlan(p *sysstore.Plan, verbose bool) {
	if ui.Quiet {
		return
	}
	from := ""
	if p.Old != nil {
		from = p.Old.Version + " → "
		if p.Old.Adopted {
			from = p.Old.Version + " (adopted) → "
		}
	}
	n := p.Count()
	fmt.Printf("%s %s%s: %d added, %d replaced, %d unchanged, %d removed",
		ui.Bold(p.Pkg.Name), from, p.Pkg.Version, n[sysstore.Add], n[sysstore.Replace], n[sysstore.Same], n["remove"])
	if n[sysstore.Keep] > 0 {
		fmt.Printf(", %d configuration file(s) kept", n[sysstore.Keep])
	}
	fmt.Println()
	shown := 0
	for _, a := range p.Actions {
		var line string
		switch a.Kind {
		case sysstore.Replace:
			line = "  replace " + a.Path
			if a.Unowned {
				line += ui.Dim(" (installed before lpm)")
			}
		case sysstore.Keep:
			line = "  keep    " + a.Path + ui.Dim(" (changed; the new one goes to "+filepath.Base(a.Path)+".lpmnew)")
		case sysstore.Add:
			if !verbose {
				continue
			}
			line = "  add     " + a.Path
		default:
			continue
		}
		if shown++; shown > 40 && !verbose {
			continue
		}
		fmt.Println(line)
	}
	for _, e := range p.Remove {
		if shown++; shown > 40 && !verbose {
			continue
		}
		fmt.Println("  " + ui.Red("remove") + "  " + e.Path)
	}
	if shown > 40 && !verbose {
		fmt.Printf("  … %d more (-v lists every file)\n", shown-40)
	}
	for _, k := range p.KeptConfig {
		fmt.Printf("  keep    %s %s\n", k, ui.Dim("(configuration the new version drops; you changed it)"))
	}
	if len(p.Generated) > 0 {
		fmt.Printf("  %s the build made that a trigger makes from every package's files (%s…): left out, the\n  trigger runs after the install (lpm sys triggers)\n",
			ui.NOf(len(p.Generated), "file"), p.Generated[0])
	}
	if len(p.Uncertain) > 0 {
		fmt.Printf("  %s the new version does not have; %s %s's list of them is the book's, not a build's, so they are removed only if you say so:\n",
			ui.NOf(len(p.Uncertain), "file"), p.Old.Name, p.Old.Version)
		for i, e := range p.Uncertain {
			if i == 20 && !verbose {
				fmt.Printf("    … %d more (-v lists every file)\n", len(p.Uncertain)-20)
				break
			}
			fmt.Println("    " + e.Path)
		}
	}
}

// sysRemove removes system packages after showing what goes and asking.
func (a app) sysRemove(names []string) error {
	s := a.sysStore()
	var plans []*sysstore.RemovePlan
	var approx []string
	for _, n := range names {
		rp, err := s.PlanRemove(strings.TrimPrefix(n, "sys:"))
		if err != nil {
			return err
		}
		plans = append(plans, rp)
		fmt.Printf("%s %s %s: %s", ui.Red("remove"), ui.Bold(rp.Pkg.Name), rp.Pkg.Version, ui.NOf(len(rp.Remove), "file"))
		if len(rp.KeptConfig) > 0 {
			fmt.Printf(", keeping %s you changed", ui.NOf(len(rp.KeptConfig), "configuration file"))
		}
		if len(rp.Shared) > 0 {
			fmt.Printf(", %d another package owns", len(rp.Shared))
		}
		fmt.Println()
		if rp.Pkg.Adopted {
			ui.Warn("%s was installed before lpm (adopted): removing it removes those files", rp.Pkg.Name)
		}
		if rp.Pkg.Approximate() {
			ui.Warn("%s's list of files is the book's, not a build's: it may name a file that is really another program's (lpm sys files %s lists them)", rp.Pkg.Name, rp.Pkg.Name)
			approx = append(approx, rp.Pkg.Name)
		}
	}
	if a.Dry() || !ui.Confirm("Remove (a backup is kept for lpm sys undo)?") {
		return nil
	}
	if len(approx) > 0 && !ui.ConfirmRisky("Remove "+strings.Join(approx, ", ")+" although the list of files is the book's?") {
		return &cli.ExitError{Code: 1}
	}
	if err := a.checkLibs(s, removeLibChange(plans)); err != nil {
		return err
	}
	release, err := a.LockState()
	if err != nil {
		return err
	}
	defer release()
	for _, rp := range plans {
		tx, err := s.Remove(rp)
		if tx != nil {
			cli.ShowSnapshot(tx.Snapshot)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", rp.Pkg.Name, err)
		}
		ui.Info("removed %s (transaction %s: `lpm sys undo %s` puts it back)", rp.Pkg.Name, tx.ID, tx.ID)
	}
	return nil
}

func cmdSys(a app) error {
	pos := a.Opts.Pos
	sub := "list"
	if len(pos) > 0 {
		sub, pos = pos[0], pos[1:]
	}
	s := a.sysStore()
	needRoot := func() error {
		if !a.Dry() && os.Geteuid() != 0 && os.Getenv("LPM_SYS_ROOT") == "" {
			return fmt.Errorf("lpm sys %s changes the system: run it as root", sub)
		}
		return nil
	}
	one := func(usage string) (string, error) {
		if len(pos) != 1 {
			return "", errors.New("usage: lpm sys " + usage)
		}
		return pos[0], nil
	}
	switch sub {
	case "list", "ls":
		pkgs, err := s.List()
		if err != nil {
			return err
		}
		if len(pkgs) == 0 {
			ui.Info("no system packages yet (lpm sys install NAME, lpm sys adopt NAME)")
			return nil
		}
		w := ui.Table(os.Stdout)
		fmt.Fprintln(w, "NAME\tVERSION\tORIGIN\tINSTALLED\tFILES")
		for _, p := range pkgs {
			when := p.Installed.Format("2006-01-02")
			if p.Adopted {
				when += " (adopted)"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\n", p.Name, p.Version, cmp.Or(p.Origin, "-"), when, len(p.Entries))
		}
		return w.Flush()
	case "versions":
		return a.sysVersions(pos)
	case "info":
		n, err := one("info NAME")
		if err != nil {
			return err
		}
		p, err := s.Load(n)
		if err != nil {
			return err
		}
		files := 0
		var size int64
		for _, e := range p.Entries {
			if e.Type != "d" {
				files++
				size += e.Size
			}
		}
		fmt.Printf("%s %s\n", ui.Bold(p.Name), p.Version)
		fmt.Printf("  origin     %s\n", cmp.Or(p.Origin, "-"))
		fmt.Printf("  verified   %s\n", cmp.Or(p.Verified, "-"))
		fmt.Printf("  installed  %s", p.Installed.Format("2006-01-02 15:04"))
		if p.Adopted {
			fmt.Print(" (adopted: recorded from what was installed before lpm)")
		}
		fmt.Printf("\n  files      %d (%s), listed from %s\n", files, fetch.HumanSize(size), p.SourceName())
		return nil
	case "files":
		n, err := one("files NAME")
		if err != nil {
			return err
		}
		p, err := s.Load(n)
		if err != nil {
			return err
		}
		for _, e := range p.Entries {
			switch e.Type {
			case "d":
				if a.Opts.Bool("v", "verbose") {
					fmt.Println(e.Path + "/")
				}
			case "l":
				fmt.Printf("%s -> %s\n", e.Path, e.Target)
			default:
				fmt.Println(e.Path)
			}
		}
		return nil
	case "owner", "owns":
		if len(pos) == 0 {
			return errors.New("usage: lpm sys owner PATH...")
		}
		bad := false
		for _, p := range pos {
			abs, _ := filepath.Abs(p)
			if c, err := s.Canonical(abs); err == nil {
				abs = c // /lib/libx.so is /usr/lib/libx.so
			}
			if o, err := s.Owner(abs); err == nil {
				fmt.Printf("%s: %s\n", abs, o)
			} else {
				fmt.Printf("%s: %v\n", abs, err)
				bad = true
			}
		}
		if bad {
			return &cli.ExitError{Code: 1}
		}
		return nil
	case "audit":
		return a.sysAudit(pos)
	case "merge-lib64":
		if err := needRoot(); err != nil {
			return err
		}
		return a.sysMergeLib64()
	case "check", "verify":
		names := pos
		if len(names) == 0 {
			pkgs, err := s.List()
			if err != nil {
				return err
			}
			for _, p := range pkgs {
				names = append(names, p.Name)
			}
		}
		problems := 0
		for _, n := range names {
			probs, err := s.Verify(n)
			if err != nil {
				return err
			}
			for _, p := range probs {
				if p.What == "config" {
					fmt.Printf("%s: %s %s\n", n, p.Path, ui.Dim("(configuration you changed)"))
					continue
				}
				problems++
				fmt.Printf("%s: %s %s\n", n, p.Path, ui.Yellow(p.What))
			}
		}
		if problems > 0 {
			ui.Warn("%s in %s", ui.NOf(problems, "problem"), ui.NOf(len(names), "package"))
			return &cli.ExitError{Code: 1}
		}
		ui.Info("%s: every file as installed", ui.NOf(len(names), "package"))
		return nil
	case "triggers":
		return a.sysTriggers(s, pos, needRoot)
	case "site":
		return a.sysSite(s, pos, needRoot)
	case "unowned":
		dirs := pos
		if len(dirs) == 0 {
			dirs = []string{"/usr", "/etc"}
		}
		files, err := s.Unowned(dirs)
		if err != nil {
			return err
		}
		if a.Opts.Bool("count") {
			counts := unownedByDir(files)
			keys := make([]string, 0, len(counts))
			for k := range counts {
				keys = append(keys, k)
			}
			sort.Slice(keys, func(i, j int) bool { return counts[keys[i]] > counts[keys[j]] })
			for _, k := range keys {
				fmt.Printf("%7d  %s\n", counts[k], k)
			}
		} else {
			for _, f := range files {
				fmt.Println(f)
			}
		}
		ui.Info("%s no system package owns", ui.NOf(len(files), "file"))
		return nil
	case "install", "adopt":
		if from := a.Opts.Value("from"); sub == "adopt" && from != "" {
			if len(pos) == 0 {
				return errors.New("usage: lpm sys adopt --from book|records|archive NAME...")
			}
			if err := needRoot(); err != nil {
				return err
			}
			switch from {
			case "book", "records", "archive", "book+archive", "archive+book":
				return a.sysAdopt(from, pos)
			}
			return fmt.Errorf("--from %q: book (the LFS and BLFS books' lists), records (what Python and Perl software recorded installing) or archive (the files of its source archive found on the system)", from)
		}
		n, err := one(sub + " NAME")
		if err != nil {
			return err
		}
		if err := needRoot(); err != nil {
			return err
		}
		rec, err := a.findRecipe(n)
		if err != nil {
			return err
		}
		if rec.Target != "system" {
			return fmt.Errorf("recipe %s builds into /opt (lpm build --native recipe:%s); a system package needs target = \"system\" in its recipe.toml", n, n)
		}
		r, _ := forge.Parse("recipe:" + n)
		a.Opts.Bools["native"], a.Opts.Bools["build"] = true, true
		if sub == "adopt" {
			a.Opts.Bools["adopt"] = true
		}
		return a.InstallForge(r)
	case "remove", "rm":
		if len(pos) == 0 {
			return errors.New("usage: lpm sys remove NAME...")
		}
		if err := needRoot(); err != nil {
			return err
		}
		return a.sysRemove(pos)
	case "history":
		txs, err := s.History()
		if err != nil {
			return err
		}
		w := ui.Table(os.Stdout)
		fmt.Fprintln(w, "ID\tACTION\tPACKAGE\tVERSIONS\tFILES\t")
		for _, tx := range txs {
			vers := tx.To
			if tx.From != "" {
				vers = tx.From + " → " + cmp.Or(tx.To, "-")
			}
			state := ""
			if tx.Undone != nil {
				state = ui.Dim("undone " + tx.Undone.Format("2006-01-02 15:04"))
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\n", tx.ID, tx.Action, tx.Name, vers, len(tx.Created)+len(tx.Backed), state)
		}
		return w.Flush()
	case "undo":
		if err := needRoot(); err != nil {
			return err
		}
		id := ""
		if len(pos) == 1 {
			id = pos[0]
		} else if len(pos) > 1 {
			return errors.New("usage: lpm sys undo [ID]")
		} else {
			txs, err := s.History()
			if err != nil {
				return err
			}
			for i := len(txs) - 1; i >= 0; i-- {
				if txs[i].Undone == nil {
					id = txs[i].ID
					break
				}
			}
			if id == "" {
				return errors.New("nothing to undo (lpm sys history)")
			}
		}
		tx, err := s.LoadTx(id)
		if err != nil {
			return err
		}
		what := tx.Action + " of " + tx.Name
		switch {
		case tx.Action == "remove":
			what += " " + tx.From + ": it comes back"
		case tx.Action == "track" || tx.Action == "untrack":
			what += ": what is tracked goes back to before it (the files stay as they are)"
		case tx.From != "":
			what += " " + tx.From + " → " + tx.To + ": back to " + tx.From
		default:
			what += " " + tx.To + ": it goes"
		}
		fmt.Printf("undo %s (%s; %d paths)\n", tx.ID, what, len(tx.Created)+len(tx.Backed))
		if a.Dry() || !ui.Confirm("Undo it?") {
			return nil
		}
		release, err := a.LockState()
		if err != nil {
			return err
		}
		defer release()
		if _, err := s.Undo(id, a.Opts.Bool("force")); err != nil {
			return err
		}
		ui.Info("undone: %s", what)
		return nil
	}
	return fmt.Errorf("unknown subcommand %q (lpm help sys)", sub)
}

// sysBuilds are the system packages built from recipes, for lpm upgrade.
func (a app) sysBuilds() []optBuild {
	pkgs, err := a.sysStore().List()
	if err != nil {
		return nil
	}
	var out []optBuild
	for _, p := range pkgs {
		if strings.HasPrefix(p.Origin, "recipe:") {
			out = append(out, optBuild{Name: p.Name, Version: p.Version, Origin: p.Origin, Ref: p.Version, Verified: p.Verified})
		}
	}
	return out
}

// critical packages are installed only with --force on the running system
// (adopting them changes nothing and needs none).
var critical = map[string]bool{"glibc": true}

// shadowError explains files an install would put where an older copy
// searched first hides them.
func shadowError(s *sysstore.Store, hidden []sysstore.Shadow) error {
	if len(hidden) == 0 {
		return nil
	}
	lines := make([]string, 0, len(hidden))
	for _, h := range hidden {
		owner := "no package"
		if o, err := s.Owner(h.Old); err == nil && o != "" {
			owner = o
		}
		lines = append(lines, h.New+" (hidden by "+h.Old+", owned by "+owner+")")
	}
	if len(lines) > 12 {
		lines = append(lines[:12], fmt.Sprintf("… and %d more", len(hidden)-12))
	}
	return fmt.Errorf("the older copies in /usr/lib64 would hide what this installs into /usr/lib (/etc/ld.so.conf and "+
		"PKG_CONFIG_PATH search /usr/lib64 first): the loader would go on using them. Nothing was changed. "+
		"Move or remove the old copies first (lpm sys files OWNER; the planned move of /usr/lib64 into /usr/lib does it for all):\n  %s",
		strings.Join(lines, "\n  "))
}
