package hostcmd

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/blfs"
	"github.com/IgorCielniak/lpm/internal/build"
	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/fsx"
	"github.com/IgorCielniak/lpm/internal/kconfig"
	"github.com/IgorCielniak/lpm/internal/optstore"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// Beyond Linux From Scratch as a source of recipes: the book's commands,
// run in a mount namespace over an overlay of / so that whatever they write
// outside the build tree is caught and ends up in /opt.

func init() {
	cli.RegisterValueFlags("skip")
	cli.RegisterValueFlags("release")
	cli.Register(&cli.Command{Name: "blfs", Dry: cli.ReadOnly, DrySub: map[string]cli.DryMode{"sync": cli.DryRefused, "install": cli.DryRun}, Args: "sync | search TERM... | info PKG | install PKG [--skip N,…] [--test] [-n]",
		Help: "Beyond Linux From Scratch packages, built from the book's instructions into /opt\n\n" +
			"  sync [--release R]   fetch the single-page book (13.1, 13.1-systemd, …; default: the\n" +
			"                       release in /etc/os-release, the plain then the systemd edition)\n" +
			"  search TERM...       packages whose name or chapter has every term\n" +
			"  info PKG             download, dependencies (installed or not), kernel options (checked\n" +
			"                       against the running kernel) and the numbered steps\n" +
			"  install PKG          download and check the MD5 sum, then run the steps: yours as you\n" +
			"                       (the sudo user), root's as root, all in a private mount namespace\n" +
			"                       over an overlay of /. --prefix=/usr and the like become\n" +
			"                       /opt/PKG/VERSION; anything else a step writes under /usr is moved\n" +
			"                       there, new files in /etc and /var are installed if missing, and\n" +
			"                       the package is linked into /usr/local like other /opt builds. The\n" +
			"                       system itself is never written by the steps: files they change or\n" +
			"                       delete outside the prefix are reported and left alone.\n" +
			"    --skip 3,5         leave steps out (see info); needed for steps with text to fill in\n" +
			"    --test             also run the test-suite steps\n" +
			"    -n, --dry-run      show what would run\n\n" +
			"The book has no signature: it comes over HTTPS from linuxfromscratch.org, and the\n" +
			"downloads are checked against its MD5 sums. Configuration sections are not run.",
		Run: func(c *cli.App) error { return cmdBLFS(app{c}) }})
}

func (a app) blfsDir() string { return filepath.Join(a.Cfg.Paths.Cache, "blfs") }

func (a app) blfsSync() (*blfs.Book, error) {
	rels := []string{a.Opts.Value("release")}
	if rels[0] == "" {
		v := cli.OSRelease("/")["VERSION_ID"]
		if v == "" {
			return nil, errors.New("no VERSION_ID in /etc/os-release: name the book with --release 13.1")
		}
		rels = []string{v, v + "-systemd"}
	}
	dir := a.blfsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var lastErr error
	for _, rel := range rels {
		xz := filepath.Join(dir, "BLFS-BOOK-"+rel+"-nochunks.html.xz")
		if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{blfs.BookURL(rel)}, xz, fetch.Opts{Conditional: true, Label: "BLFS " + rel}); err != nil {
			lastErr = err
			continue
		}
		b, err := parseBookFile(xz, rel)
		if err != nil {
			return nil, err
		}
		if err := b.Save(filepath.Join(dir, "index.gob.gz")); err != nil {
			return nil, err
		}
		ui.Info("BLFS %s: %d packages", rel, len(b.Pkgs))
		return b, nil
	}
	return nil, fmt.Errorf("no BLFS book for %s: %v (--release names another)", strings.Join(rels, " or "), lastErr)
}

// parseBookFile parses a downloaded single-page book (.html.xz) of release rel.
func parseBookFile(xz, rel string) (*blfs.Book, error) {
	f, err := os.Open(xz)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r, err := archive.Decompress(f)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(r)
	r.Close()
	if err != nil {
		return nil, err
	}
	b, err := blfs.Parse(string(data))
	if err != nil {
		return nil, err
	}
	b.Release = rel
	return b, nil
}

// blfsIndex loads the BLFS index. One saved by an older parser is parsed
// again from the book downloaded with it (no download) and saved, so
// packages the old parser missed are found; when that fails the old index is
// used, with a warning.
func (a app) blfsIndex() (*blfs.Book, error) {
	idx := filepath.Join(a.blfsDir(), "index.gob.gz")
	b, err := blfs.Load(idx)
	if err != nil || !b.Stale() {
		return b, err
	}
	xz := filepath.Join(a.blfsDir(), "BLFS-BOOK-"+b.Release+"-nochunks.html.xz")
	nb, perr := parseBookFile(xz, b.Release)
	if perr != nil {
		ui.Warn("the BLFS index was made by an older lpm and could not be parsed again (%v): lpm blfs sync", perr)
		return b, nil
	}
	if serr := nb.Save(idx); serr != nil {
		a.Env.Logf("BLFS index: %v (the new parse is used for this run)", serr)
	} else {
		ui.Info("BLFS %s: index parsed again by this lpm (%d packages, was %d)", nb.Release, len(nb.Pkgs), len(b.Pkgs))
	}
	return nb, nil
}

func (a app) blfsBook() (*blfs.Book, error) {
	b, err := a.blfsIndex()
	if err == nil {
		return b, nil
	}
	if a.Opts.Bool("offline") || a.Cfg.Settings.Offline {
		return nil, errors.New("no BLFS book yet and offline (lpm blfs sync)")
	}
	ui.Info("fetching the BLFS book (about 1 MB, once; lpm blfs sync refreshes it)")
	return a.blfsSync()
}

// blfsHave guesses whether a BLFS package is installed: in /opt, as a
// pkg-config module, as one of its programs, or as a library in /usr/lib.
func blfsHave(p *blfs.Package, pcPath string) (bool, string) {
	name := strings.ToLower(p.ID)
	if fsx.IsDir(filepath.Join("/opt", name)) {
		return true, "/opt/" + name
	}
	for _, m := range []string{p.ID, strings.ToLower(p.Name)} {
		cmd := exec.Command("pkg-config", "--exists", m)
		cmd.Env = append(os.Environ(), "PKG_CONFIG_PATH="+pcPath)
		if cmd.Run() == nil {
			return true, "pkg-config " + m
		}
	}
	if len(p.Programs) > 0 { // the first: later ones are often aliases other packages have too
		if path, err := exec.LookPath(p.Programs[0]); err == nil {
			return true, path
		}
	}
	lib := strings.ToLower(p.Name)
	if !strings.HasPrefix(lib, "lib") {
		lib = "lib" + lib
	}
	// the book's own list first (mesa installs libGL.so, not libmesa.so), then the name
	libs := p.Libraries
	if len(libs) > 1 {
		libs = libs[:1] // the first: later ones are often plugins or shared with others
	}
	for _, l := range append(libs, lib+".so") {
		for _, d := range []string{"/usr/lib64", "/usr/lib", "/lib64", "/usr/local/lib"} {
			if _, err := os.Stat(filepath.Join(d, l)); err == nil {
				return true, filepath.Join(d, l)
			}
		}
	}
	return false, ""
}

func (a app) blfsDeps(b *blfs.Book, kind string, ids []string, pcPath string) (missing []string) {
	if len(ids) == 0 {
		return nil
	}
	var parts []string
	for _, id := range ids {
		d := b.Pkgs[id]
		if d == nil {
			parts = append(parts, id)
			continue
		}
		if ok, _ := blfsHave(d, pcPath); ok {
			parts = append(parts, ui.Green(id))
		} else {
			parts = append(parts, ui.Yellow(id+"?"))
			missing = append(missing, id)
		}
	}
	fmt.Printf("  %-12s %s\n", kind, strings.Join(parts, " "))
	return missing
}

func kernelMarks(p *blfs.Package) (lines []string, missing []string) {
	if len(p.Kernel) == 0 {
		return nil, nil
	}
	cfg, err := kconfig.Running()
	for _, k := range p.Kernel {
		r := kconfig.Req{Sym: k.Sym, Module: k.Module}
		switch {
		case err != nil:
			lines = append(lines, r.String()+" (no configuration of the running kernel to check)")
		default:
			if ok, v := cfg.Met(r); ok {
				lines = append(lines, ui.Mark(true)+" "+r.String())
			} else {
				if v == "" {
					v = "not set"
				}
				lines = append(lines, ui.Mark(false)+" "+r.String()+" ("+v+")")
				missing = append(missing, r.String())
			}
		}
	}
	return lines, missing
}

// blfsSteps picks the steps to run (tests only with --test, --skip leaves
// steps out) and relocates them into prefix.
func (a app) blfsSteps(p *blfs.Package, prefix string) ([]int, error) {
	skip := map[int]bool{}
	for _, f := range strings.FieldsFunc(a.Opts.Value("skip"), func(r rune) bool { return r == ',' || r == ' ' }) {
		n, err := strconv.Atoi(f)
		if err != nil || n < 1 || n > len(p.Steps) {
			return nil, fmt.Errorf("--skip %s: steps are numbered 1 to %d (lpm blfs info %s)", f, len(p.Steps), p.ID)
		}
		skip[n] = true
	}
	var run []int
	for i, s := range p.Steps {
		n := i + 1
		if skip[n] || (s.Test && !a.Opts.Bool("test")) {
			continue
		}
		if s.Placeholder {
			return nil, fmt.Errorf("step %d has text to fill in, which lpm cannot do:\n%s\n(--skip %d leaves it out; do it by hand afterwards)", n, indent(s.Cmd), n)
		}
		if strings.Contains(s.Cmd, "pip3 install") || strings.Contains(s.Cmd, "pip3 wheel") {
			return nil, fmt.Errorf("%s is a Python module (pip): lpm blfs installs into /opt, outside Python's search path", p.ID)
		}
		run = append(run, i)
	}
	if len(run) == 0 {
		return nil, errors.New("no steps to run")
	}
	return run, nil
}

func indent(s string) string { return "    " + strings.ReplaceAll(s, "\n", "\n    ") }

func (a app) blfsInfo(b *blfs.Book, p *blfs.Package, prefix string, run []int) {
	pcPath, _ := lfsSearchPaths()
	fmt.Printf("%s  %s\n  %s\n", ui.Bold(p.Title), ui.Dim("("+p.ID+", BLFS "+b.Release+")"), p.Chapter)
	if p.URL != "" {
		fmt.Printf("  download     %s\n", p.URL)
	}
	for _, e := range p.Extra {
		fmt.Printf("  also         %s\n", e)
	}
	if ok, where := blfsHave(p, pcPath); ok {
		fmt.Printf("  installed?   %s\n", ui.Green("probably ("+where+")"))
	}
	a.blfsDeps(b, "required", p.Required, pcPath)
	if len(p.External) > 0 {
		fmt.Printf("  %-12s %s\n", "(not BLFS)", strings.Join(p.External, ", "))
	}
	a.blfsDeps(b, "recommended", p.Recommended, pcPath)
	a.blfsDeps(b, "optional", p.Optional, pcPath)
	lines, _ := kernelMarks(p)
	for i, l := range lines {
		head := ""
		if i == 0 {
			head = "kernel"
		}
		fmt.Printf("  %-12s %s\n", head, l)
	}
	if prefix != "" {
		fmt.Printf("  installs to  %s (linked into /usr/local)\n", prefix)
	}
	will := map[int]bool{}
	for _, i := range run {
		will[i] = true
	}
	for i, s := range p.Steps {
		who := "as you"
		if s.Root {
			who = "as root"
		}
		var notes []string
		if s.Test {
			notes = append(notes, "tests")
		}
		if s.Placeholder {
			notes = append(notes, "text to fill in")
		}
		if run != nil && !will[i] {
			notes = append(notes, "skipped")
		}
		note := ""
		if len(notes) > 0 {
			note = " (" + strings.Join(notes, ", ") + ")"
		}
		cmd := s.Cmd
		if prefix != "" {
			cmd = blfs.Relocate(cmd, prefix)
		}
		fmt.Printf("%s\n%s\n", ui.Bold(fmt.Sprintf("  step %d, %s%s:", i+1, who, note)), ui.Dim(indent(cmd)))
	}
}

func cmdBLFS(a app) error {
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: lpm blfs sync | search TERM... | info PKG | install PKG")
	}
	sub, args := a.Opts.Pos[0], a.Opts.Pos[1:]
	if sub == "sync" {
		_, err := a.blfsSync()
		return err
	}
	b, err := a.blfsBook()
	if err != nil {
		return err
	}
	switch sub {
	case "search":
		if len(args) == 0 {
			return errors.New("usage: lpm blfs search TERM...")
		}
		w := ui.Table(os.Stdout)
		for _, p := range b.Search(args) {
			fmt.Fprintf(w, "%s\t%s\t%s\n", p.ID, p.Version, ui.Dim(p.Chapter))
		}
		return w.Flush()
	case "info":
		if len(args) != 1 {
			return errors.New("usage: lpm blfs info PKG")
		}
		p, err := b.Find(args[0])
		if err != nil {
			return err
		}
		a.blfsInfo(b, p, "", nil)
		return nil
	case "install":
		if len(args) != 1 {
			return errors.New("usage: lpm blfs install PKG (one at a time: each is confirmed)")
		}
		p, err := b.Find(args[0])
		if err != nil {
			return err
		}
		return a.blfsInstall(b, p)
	}
	return fmt.Errorf("unknown subcommand %q (lpm help blfs)", sub)
}

func (a app) blfsInstall(b *blfs.Book, p *blfs.Package) error {
	dry := a.Dry()
	if !a.Native().LFS {
		return errors.New("BLFS instructions are for Linux From Scratch (this system is not)")
	}
	if p.URL == "" || p.Version == "" {
		return fmt.Errorf("%s has no single download and version (a group of packages or an overview): build its parts", p.ID)
	}
	name, ver := strings.ToLower(p.ID), optVersion(p.Version)
	if !optstore.ValidName(name) {
		return fmt.Errorf("%q cannot be a name in /opt", name)
	}
	l := a.OptLayout()
	prefix := filepath.Join(l.Opt, name, ver)
	if _, err := os.Lstat(prefix); err == nil {
		return fmt.Errorf("%s is already installed (lpm opt switch %s %s makes it current)", prefix, name, ver)
	}
	run, err := a.blfsSteps(p, prefix)
	if err != nil {
		return err
	}
	bu := build.Invoker()
	if !ui.Quiet {
		a.blfsInfo(b, p, prefix, run)
		if bu.Drop {
			fmt.Printf("  your steps run as %s\n", bu.Name)
		}
	}
	pcPath, libPath := lfsSearchPaths()
	if _, missing := kernelMarks(p); len(missing) > 0 {
		ui.Warn("the running kernel lacks %s: the package installs, but needs a kernel with it to work", strings.Join(missing, ", "))
	}
	for _, id := range p.Required {
		if d := b.Pkgs[id]; d != nil {
			if ok, _ := blfsHave(d, pcPath); !ok {
				ui.Warn("required %s was not found (lpm guesses from /opt, pkg-config, programs and libraries; the build may fail)", id)
			}
		}
	}
	if dry {
		return nil
	}
	if os.Geteuid() != 0 {
		return errors.New("lpm blfs install needs root (sudo lpm blfs install …); your steps run as you")
	}
	if !bu.Drop {
		ui.Warn("no sudo, doas or pkexec user: the build steps run as root")
	}
	if !ui.Confirm(fmt.Sprintf("Run %d step(s) and install into %s?", len(run), prefix)) {
		return &cli.ExitError{Code: 1}
	}
	start := time.Now()
	// 1. sources
	srcs := filepath.Join(a.blfsDir(), "sources")
	os.MkdirAll(srcs, 0o755)
	main := filepath.Join(srcs, filepath.Base(p.URL))
	opts := fetch.Opts{Label: filepath.Base(p.URL)}
	if p.MD5 != "" {
		opts.Checksum = "md5:" + p.MD5
	} else {
		ui.Warn("the book gives no MD5 sum for %s", filepath.Base(p.URL))
	}
	if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{p.URL}, main, opts); err != nil {
		return err
	}
	if err := checkBuildRoot(); err != nil {
		return err
	}
	bl, err := a.buildLock("blfs-"+name, "blfs:"+p.ID)
	if err != nil {
		return err
	}
	defer bl.Release()
	nl, err := a.buildLock("opt-"+name, "/opt/"+name)
	if err != nil {
		return err
	}
	defer nl.Release()
	work := filepath.Join(cli.BuildRoot, "blfs-"+name)
	srcDir := filepath.Join(work, "src")
	os.RemoveAll(work)
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	keep := false
	defer func() {
		if !keep && !a.Opts.Bool("keep-build") {
			os.RemoveAll(work)
		}
	}()
	if err := cli.UnpackAsset(main, filepath.Base(p.URL), srcDir, name); err != nil {
		return err
	}
	for _, e := range p.Extra { // the book's commands find them in the parent directory
		dest := filepath.Join(srcs, filepath.Base(e))
		if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{e}, dest, fetch.Opts{Label: filepath.Base(e)}); err != nil {
			return err
		}
		if err := fsx.CopyFile(dest, filepath.Join(work, filepath.Base(e))); err != nil {
			return err
		}
	}
	// 2. the steps and the script that runs them in the namespace
	stepsDir := filepath.Join(work, "steps")
	os.MkdirAll(stepsDir, 0o755)
	cwdFile := filepath.Join(work, "cwd")
	if err := os.WriteFile(cwdFile, []byte(srcDir+"\n"), 0o644); err != nil {
		return err
	}
	if bu.Drop {
		if out, err := exec.Command("chown", "-R", fmt.Sprintf("%d:%d", bu.UID, bu.GID), "--", work).CombinedOutput(); err != nil {
			return fmt.Errorf("chown %s: %v: %s", work, err, out)
		}
	}
	n := a.BuildJobs()
	common := []string{"TERM=" + cmp.Or(os.Getenv("TERM"), "dumb"), "LANG=" + cmp.Or(os.Getenv("LANG"), "C.UTF-8"),
		fmt.Sprintf("MAKEFLAGS=-j%d", n), fmt.Sprintf("NINJAJOBS=%d", n), fmt.Sprintf("CMAKE_BUILD_PARALLEL_LEVEL=%d", n),
		"XORG_PREFIX=" + prefix, "XORG_CONFIG=--prefix=" + prefix + " --sysconfdir=/etc --localstatedir=/var --disable-static"}
	if pcPath != "" {
		common = append(common, "PKG_CONFIG_PATH="+pcPath)
	}
	if libPath != "" {
		common = append(common, "LIBRARY_PATH="+libPath)
	}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	envArgs := func(env []string) string {
		var out []string
		for _, e := range env {
			out = append(out, q(e))
		}
		return strings.Join(out, " ")
	}
	userEnv := append([]string{"PATH=/usr/local/bin:/usr/bin", "HOME=" + bu.Home, "USER=" + bu.Name, "LOGNAME=" + bu.Name}, common...)
	rootEnv := append([]string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin", "HOME=/root", "USER=root", "LOGNAME=root"}, common...)
	tmp, err := os.MkdirTemp("/run", "lpm-blfs-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	upperCopy := filepath.Join(work, "upper")
	var sh strings.Builder
	fmt.Fprintf(&sh, `set -e
T=%s W=%s
mount -t tmpfs -o mode=0755 lpm-blfs "$T"
mkdir "$T/upper" "$T/work" "$T/m"
mount -t overlay lpm-blfs -o lowerdir=/,upperdir="$T/upper",workdir="$T/work" "$T/m"
for d in dev proc sys tmp home; do
	if mountpoint -q "/$d"; then mount --rbind "/$d" "$T/m/$d"; fi
done
mount -t tmpfs -o mode=0755 lpm-run "$T/m/run"
mount --bind "$W" "$T/m$W"
`, q(tmp), q(work))
	for _, i := range run {
		s := p.Steps[i]
		file := filepath.Join(stepsDir, strconv.Itoa(i+1)+".sh")
		body := fmt.Sprintf("cd \"$(cat %s)\"\ntrap 'pwd > %s' EXIT\nset -e\n%s\n", q(cwdFile), q(cwdFile), blfs.Relocate(s.Cmd, prefix))
		if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
			return err
		}
		who, chroot, env := "you", `chroot "$T/m"`, rootEnv
		if s.Root {
			who = "root"
		} else if bu.Drop {
			chroot = fmt.Sprintf(`chroot --userspec=%d:%d "$T/m"`, bu.UID, bu.GID)
			env = userEnv
		}
		fmt.Fprintf(&sh, "echo %s\n%s /usr/bin/env -i %s /bin/bash %s\n",
			q(ui.Bold(fmt.Sprintf(":: step %d (as %s)", i+1, who))), chroot, envArgs(env), q(file))
	}
	fmt.Fprintf(&sh, "mkdir %s\ncp -a \"$T/upper/.\" %s/\n", q(upperCopy), q(upperCopy))
	cmd := exec.Command("/bin/bash", "-c", sh.String())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, os.Stdout, os.Stderr
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Unshareflags: syscall.CLONE_NEWNS}
	if err := cmd.Run(); err != nil {
		keep = true
		return fmt.Errorf("a step failed (%v); nothing was installed. The tree is kept at %s\n(lpm blfs info %s numbers the steps; --skip leaves some out)", err, work, p.ID)
	}
	// 3. sort out what the steps wrote
	staged := upperCopy + prefix
	if !fsx.IsDir(staged) {
		os.MkdirAll(staged, 0o755)
	}
	rep, err := collectUpper(upperCopy, staged, prefix, work)
	if err != nil {
		keep = true
		return fmt.Errorf("%w\n(nothing was installed; the tree is kept at %s)", err, work)
	}
	for _, s := range rep.moved {
		a.Env.Logf("moved %s into %s", s, prefix)
	}
	if len(rep.moved) > 0 {
		ui.Info("%s written under /usr moved into %s", ui.NOf(len(rep.moved), "file"), prefix)
	}
	for _, s := range rep.untouched {
		ui.Info("left alone: %s", s)
	}
	if fsx.NoFiles(staged) {
		keep = true
		return fmt.Errorf("the steps installed nothing (tree kept at %s)", work)
	}
	verified := "MD5 " + p.MD5 + " from the BLFS " + b.Release + " book"
	if p.MD5 == "" {
		verified = "not verified (the BLFS book gives no MD5 sum)"
	}
	info := fmt.Sprintf("built by lpm blfs install on %s\norigin   blfs:%s\nref      %s\nsystem   BLFS %s steps %s\nbuilt as %s\nverified %s\n",
		time.Now().Format(time.RFC3339), p.ID, p.Version, b.Release, stepList(run), bu.Name, verified)
	if err := os.WriteFile(filepath.Join(staged, "BUILD-INFO"), []byte(info), 0o644); err != nil {
		return err
	}
	// 4. install, holding lpm's state lock
	release, err := a.LockState()
	if err != nil {
		keep = true
		return fmt.Errorf("%w\n(nothing was installed; the tree is kept at %s)", err, work)
	}
	defer release()
	res, err := l.Install(name, ver, staged, true)
	if err != nil {
		keep = true
		return fmt.Errorf("%w\n(tree kept at %s)", err, work)
	}
	reportLink(name, res)
	installed, kept, err := installSystemFiles(upperCopy)
	for _, f := range installed {
		ui.Info("installed %s", f)
	}
	for _, f := range kept {
		ui.Info("kept existing %s (the steps' version: %s%s)", f, upperCopy, f)
		keep = true
	}
	if err != nil {
		return err
	}
	ui.Info("installed %s %s from BLFS in %s → %s", p.ID, p.Version, time.Since(start).Round(time.Second), prefix)
	return nil
}

func stepList(run []int) string {
	var s []string
	for _, i := range run {
		s = append(s, strconv.Itoa(i+1))
	}
	return strings.Join(s, ",")
}

type upperReport struct {
	moved     []string // /usr paths moved into the prefix
	untouched []string // changes to the system that were not applied
}

// ignoredUpper are files steps change as a side effect (caches, indexes):
// lpm regenerates what it needs when it links the package.
func ignoredUpper(rel string) bool {
	for _, p := range []string{"root/", "var/tmp/", "var/cache/", "var/log/", "run/", "tmp/", "home/", "dev/", "proc/", "sys/"} {
		if strings.HasPrefix(rel+"/", p) {
			return true
		}
	}
	base := filepath.Base(rel)
	switch {
	case rel == "etc/ld.so.cache", rel == "usr/share/info/dir", strings.HasSuffix(base, ".cache"),
		strings.HasPrefix(rel, "usr/share/mime/") && !strings.HasPrefix(rel, "usr/share/mime/packages/"),
		base == "gschemas.compiled", rel == "usr/lib/locale/locale-archive":
		return true
	}
	return false
}

// collectUpper turns the overlay's upper layer into the staged prefix:
// files under /usr move into it (symlinks into /usr that point at moved
// files follow them), deletions of files the package itself installed are
// applied to the prefix, and /etc and /var stay for installSystemFiles.
// Everything else is an error.
func collectUpper(upper, staged, prefix, work string) (*upperReport, error) {
	rep := &upperReport{}
	prefRel := strings.TrimPrefix(prefix, "/")
	workRel := strings.TrimPrefix(work, "/")
	var stray []string
	type mv struct{ from, rel string }
	var moves []mv
	err := filepath.WalkDir(upper, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(upper, path)
		if rel == "." {
			return nil
		}
		if rel == prefRel || rel == workRel {
			return filepath.SkipDir
		}
		if d.IsDir() {
			if ignoredUpper(rel) {
				os.RemoveAll(path)
				return filepath.SkipDir
			}
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeCharDevice != 0 { // an overlay whiteout: the steps deleted /rel
			os.Remove(path)
			if r, ok := strings.CutPrefix(rel, "usr/"); ok {
				if t := filepath.Join(staged, r); exists(t) {
					os.RemoveAll(t) // e.g. rm /usr/lib/libfoo.a after the install put it in the prefix
					return nil
				}
			}
			if !ignoredUpper(rel) {
				rep.untouched = append(rep.untouched, "/"+rel+" (the steps deleted it)")
			}
			return nil
		}
		if ignoredUpper(rel) {
			os.Remove(path)
			return nil
		}
		switch {
		case strings.HasPrefix(rel, "usr/"):
			moves = append(moves, mv{path, strings.TrimPrefix(rel, "usr/")})
		case strings.HasPrefix(rel, "etc/"), strings.HasPrefix(rel, "var/"):
			// installSystemFiles installs these when missing
		default:
			stray = append(stray, "/"+rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(stray) > 0 {
		sort.Strings(stray)
		if len(stray) > 10 {
			stray = append(stray[:10], fmt.Sprintf("… and %d more", len(stray)-10))
		}
		return nil, fmt.Errorf("the steps wrote outside /usr, /etc, /var and the prefix:\n  %s", strings.Join(stray, "\n  "))
	}
	movedSet := map[string]bool{}
	for _, m := range moves {
		movedSet[m.rel] = true
	}
	for _, m := range moves {
		dest := filepath.Join(staged, m.rel)
		if _, err := os.Lstat(dest); err == nil {
			rep.untouched = append(rep.untouched, "/usr/"+m.rel+" (the prefix has its own)")
			continue
		}
		if fi, err := os.Lstat(m.from); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			if t, err := os.Readlink(m.from); err == nil && strings.HasPrefix(t, "/usr/") && movedSet[strings.TrimPrefix(t, "/usr/")] {
				os.Remove(m.from)
				if err := os.Symlink(filepath.Join(prefix, strings.TrimPrefix(t, "/usr/")), m.from); err != nil {
					return nil, err
				}
			}
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return nil, err
		}
		if err := os.Rename(m.from, dest); err != nil {
			return nil, err
		}
		rep.moved = append(rep.moved, "/usr/"+m.rel)
	}
	// what is left of usr/ are directories
	os.RemoveAll(filepath.Join(upper, "usr"))
	return rep, nil
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }
