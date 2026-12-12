package kernelcmd

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/IgorCielniak/lpm/internal/build"
	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/db"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/fsx"
	"github.com/IgorCielniak/lpm/internal/kconfig"
	"github.com/IgorCielniak/lpm/internal/kernel"
	"github.com/IgorCielniak/lpm/internal/sysnap"
	"github.com/IgorCielniak/lpm/internal/ui"
	"github.com/ProtonMail/go-crypto/openpgp"
)

// Kernel management on Linux From Scratch (package kernel): kernel.org
// releases built from source, configured from a base .config and fragments,
// built as the invoking user, installed by root with snapshots around it,
// booted from lpm's own GRUB file. Test hooks: LPM_KERNEL_ROOT (a fake system
// root for /boot, the modules directory and GRUB), LPM_KERNEL_RUNNING (the
// running release), LPM_KERNEL_RELEASES_URL (releases.json), LPM_KERNEL_CDN
// (where versions not in releases.json are downloaded from).

func init() {
	cli.RegisterValueFlags("fragment", "localversion", "jobs", "build-dir")
}

type kernelCtx struct {
	a       app
	s       kernel.Settings
	p       kernel.Paths
	root    string // LPM_KERNEL_ROOT
	state   string // the state file
	keys    string // lpm's keyring directory
	running string
	dry     bool
}

func (a app) kernelCtx() (*kernelCtx, error) {
	s := kernel.DefaultSettings(a.Cfg.Paths.Cache, a.Cfg.Paths.Data)
	if err := kernel.LoadSettings(filepath.Join(a.Cfg.Paths.Config, "kernel.toml"), &s); err != nil {
		return nil, err
	}
	root := strings.TrimRight(os.Getenv("LPM_KERNEL_ROOT"), "/")
	mods := root + "/usr/lib/modules"
	if !fsx.IsDir(mods) && fsx.IsDir(root+"/lib/modules") {
		mods = root + "/lib/modules"
	}
	k := &kernelCtx{a: a, s: s, root: root,
		p:       kernel.Paths{Boot: root + "/boot", Modules: mods, GrubCfg: root + s.GrubCfg, GrubFile: root + s.GrubFile},
		state:   filepath.Join(a.Cfg.Paths.Data, "kernel", "kernels.json"),
		keys:    filepath.Join(a.Cfg.Paths.Data, "kernel", "keys"),
		running: cmp.Or(os.Getenv("LPM_KERNEL_RUNNING"), kconfig.Release()),
		dry:     a.Dry()}
	return k, nil
}

func (k *kernelCtx) loadState() (*kernel.State, error) { return kernel.LoadState(k.state) }

// menu parses grub.cfg with lpm's file spliced in (nil when there is no grub.cfg).
func (k *kernelCtx) menu() *kernel.Menu {
	cfg, err := os.ReadFile(k.p.GrubCfg)
	if err != nil {
		return nil
	}
	lpm, _ := os.ReadFile(k.p.GrubFile)
	return kernel.ParseMenu(string(cfg), filepath.Base(k.p.GrubFile), string(lpm))
}

// defaultEntry is GRUB's default entry (nil when unknown).
func (k *kernelCtx) defaultEntry(m *kernel.Menu) *kernel.MenuEntry {
	if m == nil {
		return nil
	}
	env, _ := os.ReadFile(filepath.Join(filepath.Dir(k.p.GrubCfg), "grubenv"))
	e, err := m.DefaultEntry(string(env))
	if err != nil {
		k.a.Env.Logf("GRUB default: %v", err)
		return nil
	}
	return e
}

func (k *kernelCtx) defaultRel(m *kernel.Menu) string {
	if e := k.defaultEntry(m); e != nil {
		return e.Release()
	}
	return ""
}

func (k *kernelCtx) inventory() ([]*kernel.Installed, *kernel.State, *kernel.Menu, error) {
	st, err := k.loadState()
	if err != nil {
		return nil, nil, nil, err
	}
	m := k.menu()
	inv, err := kernel.Inventory(k.p, st, m, k.running, k.defaultRel(m))
	return inv, st, m, err
}

func (k *kernelCtx) needRoot(what string) error {
	if k.dry || os.Geteuid() == 0 || k.root != "" {
		return nil
	}
	return fmt.Errorf("lpm kernel %s changes /boot and the modules directory: run it as root (sudo lpm kernel %s …); builds run as you", what, what)
}

// lock serialises lpm kernel runs that change something.
func (k *kernelCtx) lock() (func(), error) {
	if k.dry {
		return func() {}, nil
	}
	l, err := db.Acquire(filepath.Join(filepath.Dir(k.state), "lock"), 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("another lpm kernel is running: %w", err)
	}
	return l.Release, nil
}

// releases reads kernel.org's releases.json (cached; the cache is used when
// kernel.org cannot be reached).
func (k *kernelCtx) releases() ([]kernel.Release, error) {
	u := cmp.Or(os.Getenv("LPM_KERNEL_RELEASES_URL"), kernel.ReleasesURL)
	dest := filepath.Join(k.a.Cfg.Paths.Cache, "kernel", "releases.json")
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return nil, err
	}
	if _, err := k.a.Env.Fetch.Fetch(k.a.Ctx, []string{u}, dest, fetch.Opts{Conditional: true, Label: "kernel.org releases"}); err != nil {
		if _, serr := os.Stat(dest); serr != nil {
			return nil, err
		}
		ui.Warn("kernel.org releases: %v (using the copy from before)", err)
	}
	b, err := os.ReadFile(dest)
	if err != nil {
		return nil, err
	}
	return kernel.ParseReleases(b)
}

// keyring returns the keys of signers from lpm's keyring directory, fetching
// missing ones (or all, with refresh) from kernel.org's Web Key Directory.
// Only keys with the pinned fingerprints are accepted.
func (k *kernelCtx) keyring(signers []kernel.Signer, refresh bool) (openpgp.EntityList, error) {
	var ring openpgp.EntityList
	for _, s := range signers {
		file := filepath.Join(k.keys, s.Local()+".pgp")
		if !refresh {
			if b, err := os.ReadFile(file); err == nil {
				if ents, err := kernel.PinnedKey(b, s.Fingerprint); err == nil {
					ring = append(ring, ents...)
					continue
				}
			}
		}
		ui.Info("fetching the key of %s <%s> (Web Key Directory)", s.Name, s.Email)
		b, err := k.a.Env.Fetch.GetBytes(k.a.Ctx, kernel.WKDURLs(s.Email))
		if err != nil {
			return nil, fmt.Errorf("key of %s: %w", s.Email, err)
		}
		ents, err := kernel.PinnedKey(b, s.Fingerprint)
		if err != nil {
			return nil, fmt.Errorf("key of %s from the Web Key Directory: %w", s.Email, err)
		}
		if err := os.MkdirAll(k.keys, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(file+".tmp", b, 0o644); err == nil {
			os.Rename(file+".tmp", file)
		}
		ring = append(ring, ents...)
	}
	return ring, nil
}

// withKeys runs check with the keys, once more with fresh keys when it fails
// (a key may have been renewed).
func (k *kernelCtx) withKeys(signers []kernel.Signer, check func(openpgp.EntityList) error) error {
	ring, err := k.keyring(signers, false)
	if err != nil {
		return err
	}
	if err = check(ring); err == nil {
		return nil
	}
	ring2, rerr := k.keyring(signers, true)
	if rerr != nil {
		return err
	}
	return check(ring2)
}

// readKernelConfig reads a .config, gzip-compressed or not.
func readKernelConfig(p string) ([]byte, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	if len(b) > 2 && b[0] == 0x1f && b[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		if b, err = io.ReadAll(zr); err != nil {
			return nil, err
		}
	}
	if len(kernel.Values(b)) == 0 {
		return nil, fmt.Errorf("%s: not a kernel configuration", p)
	}
	return b, nil
}

// baseConfig resolves --config: "running" (or nothing), an installed
// release, or a file.
func (k *kernelCtx) baseConfig(spec string) (string, []byte, error) {
	switch {
	case spec == "" || spec == "running":
		var tried []string
		for _, p := range []string{k.root + "/proc/config.gz", filepath.Join(k.p.Boot, "config-"+k.running),
			filepath.Join(k.p.Modules, k.running, "build", ".config")} {
			tried = append(tried, p)
			if b, err := readKernelConfig(p); err == nil {
				return p, b, nil
			}
		}
		return "", nil, fmt.Errorf("no configuration of the running kernel %s (looked at %s); give --config FILE or --config RELEASE", k.running, strings.Join(tried, ", "))
	case !strings.Contains(spec, "/") && fileExists(filepath.Join(k.p.Boot, "config-"+spec)):
		p := filepath.Join(k.p.Boot, "config-"+spec)
		b, err := readKernelConfig(p)
		return p, b, err
	}
	p, err := filepath.Abs(spec)
	if err != nil {
		return "", nil, err
	}
	b, err := readKernelConfig(p)
	return p, b, err
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func readFragments(paths []string) ([]*kernel.Fragment, error) {
	var out []*kernel.Fragment
	seen := map[string]bool{}
	for _, p := range paths {
		ap, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}
		if seen[ap] { // named in kernel.toml and again with --fragment
			continue
		}
		seen[ap] = true
		b, err := os.ReadFile(ap)
		if err != nil {
			return nil, fmt.Errorf("fragment: %w", err)
		}
		f, err := kernel.ParseFragment(ap, b)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

func osPrettyName(root string) string {
	f, err := os.Open(root + "/etc/os-release")
	if err != nil {
		return ""
	}
	defer f.Close()
	vals := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			vals[k] = strings.Trim(v, `"'`)
		}
	}
	if vals["NAME"] != "" && vals["VERSION_ID"] != "" {
		return vals["NAME"] + " " + vals["VERSION_ID"]
	}
	return cmp.Or(vals["PRETTY_NAME"], vals["NAME"])
}

// ---------------------------------------------------------------- available, list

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

type installReq struct {
	spec      string // version, series or track
	config    string // --config
	fragments []string
	local     *string
	llvm      string
	makeArgs  []string
	track     string
	buildDir  string
}

func (k *kernelCtx) cmdInstall(args []string) error {
	if len(args) > 1 {
		return errors.New("usage: lpm kernel install [VERSION|SERIES|stable|longterm|mainline] [options]")
	}
	req := installReq{spec: k.s.Track, config: k.a.Opts.Value("config"), llvm: k.s.LLVM, makeArgs: k.s.MakeArgs,
		buildDir: k.a.Opts.Value("build-dir")}
	if len(args) == 1 {
		req.spec = args[0]
	}
	req.fragments = append(append([]string{}, k.s.Fragments...), k.a.Opts.All("fragment")...)
	if k.a.Opts.Bool("no-fragments") {
		req.fragments = k.a.Opts.All("fragment")
	}
	if lv, ok := k.a.Opts.Values["localversion"]; ok {
		req.local = &lv
	} else if k.s.LocalSet {
		lv := k.s.LocalVersion
		req.local = &lv
	}
	switch {
	case k.a.Opts.Bool("llvm"):
		req.llvm = "yes"
	case k.a.Opts.Bool("no-llvm"):
		req.llvm = "no"
	}
	if kernel.IsTrack(req.spec) {
		req.track = req.spec
	}
	return k.install(req)
}

func (k *kernelCtx) install(req installReq) error {
	if err := k.needRoot("install"); err != nil {
		return err
	}
	if !kernel.SameDir(k.p.GrubCfg, k.p.GrubFile) {
		return fmt.Errorf("grub_file %s must be in the directory of grub_cfg %s (grub.cfg sources it from there)", k.s.GrubFile, k.s.GrubCfg)
	}
	unlock, err := k.lock()
	if err != nil {
		return err
	}
	defer unlock()
	var rels []kernel.Release
	if v := strings.TrimPrefix(req.spec, "v"); !kernel.ValidVersion(v) || (strings.Count(v, ".") < 2 && !kernel.IsRC(v)) {
		if rels, err = k.releases(); err != nil { // tracks and series need the list
			return err
		}
	}
	rel, err := kernel.Resolve(rels, cmp.Or(os.Getenv("LPM_KERNEL_CDN"), kernel.CDN), req.spec)
	if err != nil {
		return err
	}
	basePath, base, err := k.baseConfig(req.config)
	if err != nil {
		return err
	}
	frags, err := readFragments(req.fragments)
	if err != nil {
		return err
	}
	jobs := k.a.Opts.Int(k.s.Jobs, "jobs")
	if jobs <= 0 {
		jobs = k.a.BuildJobs()
	}
	verifyHow := k.s.Verify
	if k.a.Opts.Bool("unverified") {
		verifyHow = "none"
	}
	menuconfig := ""
	for _, t := range []string{"menuconfig", "nconfig", "xconfig"} {
		if k.a.Opts.Bool(t) {
			menuconfig = t
		}
	}
	spec := &kernel.InstallSpec{Release: rel, Track: req.track, SourceDir: k.s.SourceDir, BuildRoot: k.s.BuildRoot,
		BuildDir: req.buildDir, BaseConfig: basePath, Base: base, Fragments: frags, LLVM: req.llvm, Jobs: jobs,
		MakeArgs: req.makeArgs, Menuconfig: menuconfig, Initramfs: k.s.Initramfs, Verify: verifyHow,
		Snapshot: k.s.Snapshot && !k.a.Opts.Bool("no-snapshot"), Force: k.a.Opts.Bool("force", "f"), Running: k.running, Paths: k.p}
	if req.buildDir != "" {
		if spec.BuildDir, err = filepath.Abs(req.buildDir); err != nil {
			return err
		}
	}
	if req.local != nil {
		spec.LocalVersion, spec.LocalSet = *req.local, true
	}
	plan, err := kernel.PlanInstall(spec)
	if err != nil {
		return err
	}
	bu := build.Invoker()
	k.showPlan(plan, bu)
	if k.dry {
		return nil
	}
	if os.Geteuid() == 0 && !bu.Drop {
		ui.Warn("the build runs as root: no sudo, doas or pkexec user to run it as (only the install needs root)")
	}
	prepare := k.a.Opts.Bool("prepare")
	q := fmt.Sprintf("Download, build and install %s?", plan.Rel)
	if prepare {
		q = fmt.Sprintf("Download and configure %s (no build: --prepare)?", plan.Rel)
	}
	if !ui.Confirm(q) {
		return &cli.ExitError{Code: 1}
	}
	run := &kernelRun{k: k, plan: plan, bu: bu}
	start := time.Now()
	for i, s := range plan.Steps {
		ui.Info("[%d/%d] %s", i+1, len(plan.Steps), s.Title)
		if s.Kind == kernel.StepImage {
			run.installing = true
		}
		if prepare && s.Kind == kernel.StepReview {
			// --prepare: show the configuration and its changes, then stop
			if err := run.showReview(); err != nil {
				return err
			}
			ui.Info("prepared %s in %s, nothing built or installed; build it: sudo lpm kernel install %s (same options, without --prepare)",
				plan.Rel, plan.BuildDir, plan.Spec.Release.Version)
			return nil
		}
		if err := run.step(s); err != nil {
			if run.installing {
				ui.Error("%s is partly installed and has no GRUB entry; after fixing the cause, run the same command with --force (the build is reused), or remove it: sudo lpm kernel remove %s --force", plan.Rel, plan.Rel)
			}
			return fmt.Errorf("%s: %w", s.Title, err)
		}
	}
	ui.Info("installed %s in %s", plan.Rel, time.Since(start).Round(time.Second))
	k.afterInstallHints(plan.Rel)
	return nil
}

func (k *kernelCtx) showPlan(p *kernel.Plan, bu build.User) {
	r := p.Spec.Release
	what := r.Version
	if r.Moniker != "" {
		what += " (" + r.Moniker
		if r.Date != "" {
			what += ", " + r.Date
		}
		what += ")"
	}
	fmt.Printf("%s %s → %s\n", ui.Bold("linux"), ui.Green(what), ui.Bold(p.Rel))
	fmt.Printf("  base config   %s\n", p.Spec.BaseConfig)
	for _, f := range p.Spec.Fragments {
		fmt.Printf("  fragment      %s (%d options)\n", f.Path, len(f.Assigns))
	}
	fmt.Printf("  local version %q\n", strings.TrimPrefix(p.Rel, kernel.MakeVersion(r.Version)))
	tc := "gcc (make)"
	if p.LLVM {
		tc = "clang (make LLVM=1)"
	}
	fmt.Printf("  toolchain     %s\n", tc)
	fmt.Printf("  source        %s → %s\n", p.Tarball, p.SrcTree)
	fmt.Printf("  build dir     %s\n", p.BuildDir)
	if bu.Drop {
		fmt.Printf("  builds as     %s\n", bu.Name)
	}
	fmt.Printf("  installs to   %s, %s\n", k.p.Boot, filepath.Join(k.p.Modules, p.Rel))
	fmt.Printf("  settings      %s\n", cmp.Or(k.s.File, filepath.Join(k.a.Cfg.Paths.Config, "kernel.toml")+" (not there: defaults)"))
	if p.Spec.Snapshot {
		sm := k.a.Snapshots()
		fmt.Printf("  snapshots     %s (%s)\n", cmp.Or(sm.Kind, "none"), sm.Reason)
	}
	m := k.menu()
	switch {
	case m == nil:
		ui.Warn("no %s: lpm writes its entries to %s, but nothing will read them", k.p.GrubCfg, k.p.GrubFile)
	case !m.Hooked:
		fmt.Printf("  GRUB          %s does not read %s yet: the install offers to add one line (after a backup)\n", k.p.GrubCfg, filepath.Base(k.p.GrubFile))
	}
	for _, n := range p.Notes {
		ui.Warn("%s", n)
	}
	if k.dry {
		if entry, err := k.entryFor(p.Rel, p.Spec.Initramfs != ""); err != nil {
			ui.Warn("GRUB entry: %v", err)
		} else {
			fmt.Printf("GRUB entry (in %s; not the default):\n%s", k.p.GrubFile, indentLines(entry, "    "))
		}
	}
	if k.dry || k.a.Opts.Bool("v", "verbose") {
		fmt.Println("Steps:")
		for _, l := range p.Describe() {
			fmt.Println(l)
		}
	}
}

func (k *kernelCtx) afterInstallHints(rel string) {
	m := k.menu()
	if m != nil && m.Hooked {
		ui.Info("GRUB lists it as %q (id %s); it is not the default: boot it once from the menu, then `sudo lpm kernel default %s`", firstEntryTitle(m, rel), kernel.EntryID(rel), rel)
	}
}

func indentLines(s, pre string) string {
	var b strings.Builder
	for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		b.WriteString(pre + l + "\n")
	}
	return b.String()
}

func firstEntryTitle(m *kernel.Menu, rel string) string {
	for _, e := range m.Find(rel) {
		return e.Title
	}
	return rel
}

// kernelRun carries out an install plan.
type kernelRun struct {
	k          *kernelCtx
	plan       *kernel.Plan
	bu         build.User
	sha256     string
	how        string // verified: signature | sha256 | none
	image      string // the built kernel image
	installing bool   // files have gone into /boot
}

func (r *kernelRun) chownUser(paths ...string) error {
	if !r.bu.Drop {
		return nil
	}
	for _, p := range paths {
		if err := os.Lchown(p, int(r.bu.UID), int(r.bu.GID)); err != nil {
			return err
		}
	}
	return nil
}

// userCmd prepares a command that runs as the build user with a clean
// environment.
func (r *kernelRun) userCmd(argv []string, dir string) *exec.Cmd {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.bu.Home, "USER=" + r.bu.Name, "LOGNAME=" + r.bu.Name,
		"TERM=" + cmp.Or(os.Getenv("TERM"), "dumb"), "LANG=" + cmp.Or(os.Getenv("LANG"), "C.UTF-8")}
	if r.bu.Drop {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: r.bu.UID, Gid: r.bu.GID}}
	}
	return cmd
}

func (r *kernelRun) logDir() string { return filepath.Join(r.plan.BuildDir, kernel.StateDir) }

func (r *kernelRun) step(s kernel.Step) error {
	k, p := r.k, r.plan
	switch s.Kind {
	case kernel.StepSums:
		dest := filepath.Join(k.a.Cfg.Paths.Cache, "kernel", "sha256sums-"+path.Base(path.Dir(s.Src))+".asc")
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		if _, err := k.a.Env.Fetch.Fetch(k.a.Ctx, []string{s.Src}, dest, fetch.Opts{Conditional: true, Label: "sha256sums.asc"}); err != nil {
			return err
		}
		asc, err := os.ReadFile(dest)
		if err != nil {
			return err
		}
		var sums map[string]string
		if err := k.withKeys([]kernel.Signer{kernel.Autosigner}, func(ring openpgp.EntityList) error {
			sums, err = kernel.VerifiedSums(ring, asc)
			return err
		}); err != nil {
			return err
		}
		name := filepath.Base(p.Tarball)
		if r.sha256 = sums[name]; r.sha256 == "" {
			return fmt.Errorf("the signed sha256sums.asc does not list %s", name)
		}
		r.how = "sha256"
		ui.Info("sha256sums.asc: good signature by %s; %s %s", kernel.Autosigner.Email, name, r.sha256[:16]+"…")
	case kernel.StepDownload:
		if err := os.MkdirAll(filepath.Dir(s.Dst), 0o755); err != nil {
			return err
		}
		o := fetch.Opts{Label: filepath.Base(s.Dst)}
		if r.sha256 != "" {
			o.Checksum = "sha256:" + r.sha256
		} else {
			r.how = "none"
			ui.Warn("%s is not verified (--unverified)", filepath.Base(s.Dst))
		}
		if _, err := k.a.Env.Fetch.Fetch(k.a.Ctx, []string{s.Src}, s.Dst, o); err != nil {
			return err
		}
	case kernel.StepSignature:
		sigFile := filepath.Join(filepath.Dir(s.Dst), path.Base(s.Src))
		if _, err := k.a.Env.Fetch.Fetch(k.a.Ctx, []string{s.Src}, sigFile, fetch.Opts{Label: path.Base(s.Src)}); err != nil {
			return err
		}
		sig, err := os.ReadFile(sigFile)
		if err != nil {
			return err
		}
		if err := k.withKeys(kernel.Developers, func(ring openpgp.EntityList) error {
			return kernel.VerifyTarSign(ring, s.Dst, sig)
		}); err != nil {
			return err
		}
		r.how = "signature"
		ui.Info("%s: good signature (pinned keys of %s, %s)", path.Base(s.Src), kernel.Developers[0].Email, kernel.Developers[1].Email)
	case kernel.StepUnpack:
		return unpackKernel(s.Src, s.Dst, r.sha256)
	case kernel.StepBuildDir:
		if err := os.MkdirAll(filepath.Join(s.Dst, kernel.StateDir), 0o700); err != nil {
			return err
		}
		if err := os.Chmod(s.Dst, 0o700); err != nil {
			return err
		}
		marker := filepath.Join(s.Dst, kernel.BuildMarker)
		if err := os.WriteFile(marker, []byte("build directory of lpm kernel install\n"), 0o644); err != nil {
			return err
		}
		return r.chownUser(s.Dst, marker, filepath.Join(s.Dst, kernel.StateDir))
	case kernel.StepConfig:
		base := filepath.Join(r.logDir(), "base.config")
		if err := os.WriteFile(base, p.Spec.Base, 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(s.Dst+".lpm-tmp", p.Merged, 0o644); err != nil {
			return err
		}
		if err := os.Rename(s.Dst+".lpm-tmp", s.Dst); err != nil {
			return err
		}
		return r.chownUser(base, s.Dst)
	case kernel.StepMake:
		return r.make(s)
	case kernel.StepReview:
		return r.review()
	case kernel.StepRelease:
		return r.checkRelease()
	case kernel.StepSnapshot:
		k.snapshot(s.Src)
	case kernel.StepImage:
		return installKernelFile(r.image, s.Dst, s.Mode)
	case kernel.StepFile:
		return installKernelFile(s.Src, s.Dst, s.Mode)
	case kernel.StepModules:
		if err := installModules(s.Src, s.Dst); err != nil {
			return err
		}
		os.RemoveAll(p.Stage) // the copy in the build directory is not needed any more
	case kernel.StepDepmod:
		if _, err := exec.LookPath("depmod"); err != nil || k.root != "" {
			ui.Warn("depmod not run (not found, or a test root); run depmod %s later", p.Rel)
			return nil
		}
		return runLoud(exec.Command(s.Argv[0], s.Argv[1:]...))
	case kernel.StepInitramfs:
		cmd := exec.Command(s.Argv[0], s.Argv[1:]...)
		cmd.Env = append(os.Environ(), "KERNEL_RELEASE="+p.Rel)
		return runLoud(cmd)
	case kernel.StepRecord:
		return r.record()
	case kernel.StepGrub:
		return k.writeGrub(true)
	case kernel.StepSnapGrub:
		k.snapGrub()
	default:
		return fmt.Errorf("unknown step %q", s.Kind)
	}
	return nil
}

func runLoud(cmd *exec.Cmd) error {
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func (r *kernelRun) make(s kernel.Step) error {
	cmd := r.userCmd(s.Argv, r.plan.SrcTree)
	if s.Log == "" { // interactive (menuconfig)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return cmd.Run()
	}
	logPath := filepath.Join(r.logDir(), s.Log)
	lf, err := os.Create(logPath)
	if err != nil {
		return err
	}
	defer lf.Close()
	r.chownUser(logPath)
	fmt.Fprintf(lf, "# %s\n# %s\n", time.Now().Format(time.RFC3339), strings.Join(s.Argv, " "))
	var out io.Writer = lf
	if !ui.Quiet {
		out = io.MultiWriter(os.Stdout, lf)
	}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%v (log: %s)", err, logPath)
	}
	return nil
}

// showReview writes and shows the configuration's changes against the base and
// warns about requested options that did not stay (lpm kernel install --prepare).
func (r *kernelRun) showReview() error {
	_, err := r.reviewChanges()
	return err
}

// review shows the changes and asks whether to build with them.
func (r *kernelRun) review() error {
	p := r.plan
	unmet, err := r.reviewChanges()
	if err != nil {
		return err
	}
	q := "Build " + p.Rel + " with this configuration?"
	if len(unmet) > 0 {
		q = fmt.Sprintf("%d requested option(s) did not stay (dependencies). Build %s anyway?", len(unmet), p.Rel)
	}
	if !ui.Confirm(q) {
		return fmt.Errorf("stopped before the build; the configuration is in %s", p.BuildDir)
	}
	return nil
}

// reviewChanges writes config.diff (the final .config against the base),
// prints it and the requested options that did not stay, and checks the
// local version. It returns those options.
func (r *kernelRun) reviewChanges() ([]string, error) {
	p := r.plan
	final, err := os.ReadFile(filepath.Join(p.BuildDir, ".config"))
	if err != nil {
		return nil, err
	}
	fv := kernel.Values(final)
	changes := kernel.Diff(kernel.Values(p.Spec.Base), fv)
	var b strings.Builder
	for _, c := range changes {
		b.WriteString(c.String() + "\n")
	}
	diffPath := filepath.Join(r.logDir(), "config.diff")
	if err := os.WriteFile(diffPath, []byte(b.String()), 0o644); err != nil {
		return nil, err
	}
	r.chownUser(diffPath)
	fmt.Printf("%d change(s) against %s (all in %s):\n", len(changes), p.Spec.BaseConfig, diffPath)
	for i, c := range changes {
		if i == 60 {
			fmt.Printf("  … %d more\n", len(changes)-60)
			break
		}
		fmt.Printf("  %s\n", c)
	}
	unmet := kernel.Unmet(fv, p.Assigns)
	for _, u := range unmet {
		ui.Warn("%s", u)
	}
	if lv := kernel.StringValue(fv["LOCALVERSION"]); kernel.ReleaseName(p.Spec.Release.Version, lv) != p.Rel {
		return unmet, fmt.Errorf("the configuration's local version is now %q (menuconfig?); the plan was %s", lv, p.Rel)
	}
	return unmet, nil
}

// checkRelease compares the built release with the plan, finds the image
// and checks the space in /boot before anything is installed.
func (r *kernelRun) checkRelease() error {
	p := r.plan
	b, err := os.ReadFile(filepath.Join(p.BuildDir, "include", "config", "kernel.release"))
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(string(b)); got != p.Rel {
		return fmt.Errorf("the build made %s, not %s (a localversion file? LOCALVERSION in make_args?); nothing was installed", got, p.Rel)
	}
	var out bytes.Buffer
	cmd := r.userCmd(kernel.MakeArgv(p.SrcTree, p.BuildDir, p.LLVM, p.Spec.MakeArgs, 0, "-s", "image_name"), p.SrcTree)
	cmd.Stdout, cmd.Stderr = &out, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("make image_name: %v", err)
	}
	lines := strings.Fields(out.String()) // the last word: make may print more
	if len(lines) == 0 {
		return errors.New("make image_name printed nothing")
	}
	r.image = filepath.Join(p.BuildDir, lines[len(lines)-1])
	fi, err := os.Stat(r.image)
	if err != nil {
		return err
	}
	need := fi.Size()
	for _, f := range []string{"System.map", ".config"} {
		if fi, err := os.Stat(filepath.Join(p.BuildDir, f)); err == nil {
			need += fi.Size()
		}
	}
	var biggest int64
	for _, i := range []string{"initrd.img-", "initramfs-"} {
		matches, _ := filepath.Glob(filepath.Join(r.k.p.Boot, i+"*"))
		for _, m := range matches {
			if fi, err := os.Stat(m); err == nil && fi.Size() > biggest {
				biggest = fi.Size()
			}
		}
	}
	need += biggest + biggest/4
	var sfs syscall.Statfs_t
	if err := syscall.Statfs(r.k.p.Boot, &sfs); err == nil {
		if free := int64(sfs.Bavail) * int64(sfs.Bsize); free < need {
			return fmt.Errorf("%s has %s free, the kernel and its initramfs need about %s (lpm kernel clean, lpm kernel remove)", r.k.p.Boot, fetch.HumanSize(free), fetch.HumanSize(need))
		}
	}
	return nil
}

func (r *kernelRun) record() error {
	k, p := r.k, r.plan
	st, err := k.loadState()
	if err != nil {
		return err
	}
	entry, err := k.entryFor(p.Rel, false)
	if err != nil {
		return err
	}
	var frags []string
	for _, f := range p.Spec.Fragments {
		frags = append(frags, f.Path)
	}
	st.Put(kernel.Record{Release: p.Rel, Version: p.Spec.Release.Version, LocalVersion: strings.TrimPrefix(p.Rel, kernel.MakeVersion(p.Spec.Release.Version)),
		Track: p.Spec.Track, ConfigSource: p.Spec.BaseConfig, Fragments: frags, LLVM: p.LLVM, MakeArgs: p.Spec.MakeArgs,
		SourceTree: p.SrcTree, BuildDir: p.BuildDir, Tarball: p.Tarball, SHA256: r.sha256, Verified: cmp.Or(r.how, "none"),
		BuiltAs: r.bu.Name, Installed: time.Now().UTC().Truncate(time.Second), Entry: entry})
	return st.Save(k.state)
}

// entryFor makes the GRUB menu entry of an installed release, from GRUB's
// default entry (or the first one that boots a kernel).
func (k *kernelCtx) entryFor(rel string, assumeInitrd bool) (string, error) {
	m := k.menu()
	tmpl := k.defaultEntry(m)
	if tmpl != nil && tmpl.Image == "" {
		tmpl = nil
	}
	if tmpl == nil && m != nil {
		for _, e := range m.Entries {
			if e.Image != "" && e.File == "grub.cfg" {
				tmpl = e
				break
			}
		}
	}
	cmdline := k.s.Cmdline
	bootPrefix := "/boot"
	if !sameDevice(k.p.Boot, filepath.Dir(k.p.Boot)) { // /boot is a partition of its own
		bootPrefix = ""
	}
	if tmpl == nil && cmdline == "" {
		if b, err := os.ReadFile("/proc/cmdline"); err == nil {
			var keep []string
			for _, a := range strings.Fields(string(b)) {
				if !strings.HasPrefix(a, "BOOT_IMAGE=") && !strings.HasPrefix(a, "initrd=") {
					keep = append(keep, a)
				}
			}
			cmdline = strings.Join(keep, " ")
			ui.Warn("no menu entry in %s to copy: the new entry uses the running kernel's command line", k.p.GrubCfg)
		}
	}
	initrd := "initrd.img-" + rel
	if tmpl != nil && len(tmpl.Initrd) > 0 {
		last := path.Base(tmpl.Initrd[len(tmpl.Initrd)-1])
		if old := tmpl.Release(); old != "" && strings.Contains(last, old) {
			initrd = strings.Replace(last, old, rel, 1)
		}
	}
	if !assumeInitrd && !fileExists(filepath.Join(k.p.Boot, initrd)) {
		if tmpl != nil && len(tmpl.Initrd) > 0 {
			ui.Warn("%s does not exist, but the entry it is copied from loads an initramfs: the new entry has none and may not boot (set initramfs in kernel.toml)", filepath.Join(k.p.Boot, initrd))
		}
		initrd = ""
	}
	title := kernel.EntryTitle(tmpl, rel, osPrettyName(k.root))
	return kernel.NewEntry(tmpl, rel, title, cmdline, initrd, bootPrefix)
}

func sameDevice(a, b string) bool {
	var x, y syscall.Stat_t
	if syscall.Stat(a, &x) != nil || syscall.Stat(b, &y) != nil {
		return true
	}
	return x.Dev == y.Dev
}

// writeGrub rewrites lpm's GRUB file from the state, checked with
// grub-script-check; offer says whether to offer adding the hook line.
func (k *kernelCtx) writeGrub(offer bool) error {
	st, err := k.loadState()
	if err != nil {
		return err
	}
	return k.writeGrubState(st, offer)
}

func (k *kernelCtx) writeGrubState(st *kernel.State, offer bool) error {
	entries := st.Entries()
	text := kernel.GrubFile(entries)
	if len(entries) > 0 { // grub-script-check rejects a file of comments only
		if ran, err := kernel.ScriptCheck(text); err != nil {
			return fmt.Errorf("the generated %s does not pass: %w", k.p.GrubFile, err)
		} else if !ran {
			k.a.Env.Logf("grub-script-check is not installed; %s is not checked", k.p.GrubFile)
		}
	}
	if k.dry {
		fmt.Printf("would write %s:\n%s", k.p.GrubFile, text)
	} else {
		if err := os.MkdirAll(filepath.Dir(k.p.GrubFile), 0o755); err != nil {
			return err
		}
		if err := writeFileAtomic(k.p.GrubFile, []byte(text), 0o644); err != nil {
			return err
		}
	}
	cfg, err := os.ReadFile(k.p.GrubCfg)
	if err != nil {
		ui.Warn("no %s: lpm's entries are in %s, which nothing reads", k.p.GrubCfg, k.p.GrubFile)
		return nil
	}
	name := filepath.Base(k.p.GrubFile)
	if kernel.HookedName(string(cfg), name) {
		return nil
	}
	fmt.Printf("%s does not read %s yet. This line at its end adds lpm's kernels to the menu:\n\n  %s\n\n", k.p.GrubCfg, name, kernel.HookLine(name))
	if !offer || k.dry {
		fmt.Println("(sudo lpm kernel grub --hook adds it, after a backup)")
		return nil
	}
	if !ui.Confirm("Add it to " + k.p.GrubCfg + " (a backup is made first)?") {
		fmt.Println("(sudo lpm kernel grub --hook adds it later)")
		return nil
	}
	return k.addHook()
}

func (k *kernelCtx) addHook() error {
	cfg, err := os.ReadFile(k.p.GrubCfg)
	if err != nil {
		return err
	}
	name := filepath.Base(k.p.GrubFile)
	if kernel.HookedName(string(cfg), name) {
		ui.Info("%s reads %s already", k.p.GrubCfg, name)
		return nil
	}
	return k.changeGrubCfg(kernel.AddHook(string(cfg), name), "added the line that reads "+name)
}

// changeGrubCfg replaces grub.cfg after checking the new text and backing up
// the old one.
func (k *kernelCtx) changeGrubCfg(text, what string) error {
	if ran, err := kernel.ScriptCheck(text); err != nil {
		return fmt.Errorf("the changed grub.cfg does not pass (nothing written): %w", err)
	} else if !ran {
		ui.Warn("grub-script-check is not installed: the change to grub.cfg is not checked")
	}
	if k.dry {
		fmt.Printf("would change %s: %s\n", k.p.GrubCfg, what)
		return nil
	}
	fi, err := os.Stat(k.p.GrubCfg)
	if err != nil {
		return err
	}
	backup := k.p.GrubCfg + ".lpm-" + time.Now().Format("20060102-150405")
	if err := fsx.CopyFile(k.p.GrubCfg, backup); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	os.Chmod(backup, fi.Mode().Perm())
	if err := writeFileAtomic(k.p.GrubCfg, []byte(text), fi.Mode().Perm()); err != nil {
		return err
	}
	ui.Info("%s: %s (backup: %s)", k.p.GrubCfg, what, backup)
	return nil
}

func writeFileAtomic(p string, data []byte, mode os.FileMode) error {
	tmp := p + ".lpm-tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	f.Close()
	os.Chmod(tmp, mode)
	return os.Rename(tmp, p)
}

// installKernelFile copies a build product into /boot, root's, atomically.
func installKernelFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".lpm-tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	out.Close()
	os.Chmod(tmp, mode)
	if os.Geteuid() == 0 {
		os.Chown(tmp, 0, 0)
	}
	return os.Rename(tmp, dst)
}

// installModules copies the staged modules directory into place, root's;
// an existing one (--force) is replaced only after the copy succeeded.
func installModules(src, dst string) error {
	if !fsx.IsDir(src) {
		return fmt.Errorf("no staged modules in %s", src)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".lpm-new"
	os.RemoveAll(tmp)
	args := []string{"-a"}
	if os.Geteuid() == 0 {
		args = append(args, "--no-preserve=ownership")
	}
	if out, err := exec.Command("cp", append(args, "--", src, tmp)...).CombinedOutput(); err != nil {
		os.RemoveAll(tmp)
		return fmt.Errorf("cp %s: %v: %s", src, err, strings.TrimSpace(string(out)))
	}
	if _, err := os.Lstat(dst); err == nil {
		old := dst + ".lpm-old"
		os.RemoveAll(old)
		if err := os.Rename(dst, old); err != nil {
			return err
		}
		defer os.RemoveAll(old)
	}
	return os.Rename(tmp, dst)
}

// unpackKernel unpacks a tarball into tree (via a temporary directory next
// to it) and marks it as lpm's.
func unpackKernel(tarball, tree, sha string) error {
	parent := filepath.Dir(tree)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, ".lpm-unpack-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	os.Chmod(tmp, 0o755)
	if out, err := exec.Command("tar", "-xf", tarball, "-C", tmp, "--no-same-owner").CombinedOutput(); err != nil {
		return fmt.Errorf("tar: %v: %s", err, strings.TrimSpace(string(out)))
	}
	ents, err := os.ReadDir(tmp)
	if err != nil {
		return err
	}
	if len(ents) != 1 || !ents[0].IsDir() {
		return fmt.Errorf("%s does not hold one directory", tarball)
	}
	src := filepath.Join(tmp, ents[0].Name())
	if err := os.WriteFile(filepath.Join(src, kernel.TreeMarker), []byte("unpacked by lpm kernel from "+filepath.Base(tarball)+" sha256 "+sha+"\n"), 0o644); err != nil {
		return err
	}
	if _, err := os.Lstat(tree); err == nil {
		return fmt.Errorf("%s exists and lpm did not unpack it", tree)
	}
	return os.Rename(src, tree)
}

// snapshot takes a snapshot of / (not fatal: the old kernels stay as the
// way back).
func (k *kernelCtx) snapshot(reason string) {
	if !k.s.Snapshot || k.a.Opts.Bool("no-snapshot") {
		return
	}
	m := k.a.Snapshots()
	if m.Kind == sysnap.None {
		ui.Info("no snapshot: %s", m.Reason)
		return
	}
	if k.dry {
		fmt.Printf("would take a snapshot (%s): %s\n", m.Kind, reason)
		return
	}
	msg, err := m.Create(reason)
	if err != nil {
		ui.Warn("snapshot failed, continuing: %v", err)
		return
	}
	cli.ShowSnapshot(msg)
}

// snapGrub refreshes snap(1)'s snapshot menu.
func (k *kernelCtx) snapGrub() {
	if k.a.Snapshots().Kind != sysnap.Snap || k.dry {
		return
	}
	if out, err := exec.Command("/usr/local/bin/snap", "grub").CombinedOutput(); err != nil {
		ui.Warn("snap grub: %v: %s", err, strings.TrimSpace(string(out)))
	}
}

// ---------------------------------------------------------------- remove, clean, default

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

func (k *kernelCtx) cmdDefault(args []string) error {
	m := k.menu()
	if m == nil {
		return fmt.Errorf("no %s", k.p.GrubCfg)
	}
	if len(args) == 0 {
		e := k.defaultEntry(m)
		if e == nil {
			return errors.New("GRUB's default entry is not known")
		}
		fmt.Printf("%s (%q, entry %s, %s)\n", ui.Bold(cmp.Or(e.Release(), "?")), e.Title, e.Index, e.File)
		return nil
	}
	if len(args) != 1 {
		return errors.New("usage: lpm kernel default [RELEASE]")
	}
	if err := k.needRoot("default"); err != nil {
		return err
	}
	rel := args[0]
	e, err := k.menuEntryFor(m, rel)
	if err != nil {
		return err
	}
	value := cmp.Or(e.ID, e.Path)
	cfg, err := os.ReadFile(k.p.GrubCfg)
	if err != nil {
		return err
	}
	text, err := kernel.SetDefault(string(cfg), value)
	if err != nil {
		return err
	}
	if cur := k.defaultEntry(m); cur != nil && cur.Release() == rel && m.Default == value {
		ui.Info("%s is the default already", rel)
		return nil
	}
	fmt.Printf("GRUB default → %s (set default=%s in %s)\n", ui.Bold(rel), kernel.GrubQuote(value), k.p.GrubCfg)
	if k.dry || !ui.Confirm("Change it (a backup is made first)?") {
		return nil
	}
	return k.changeGrubCfg(text, "default is now "+value)
}

// menuEntryFor finds the GRUB menu entry that boots rel (lpm's own first) and
// checks its kernel image is there.
func (k *kernelCtx) menuEntryFor(m *kernel.Menu, rel string) (*kernel.MenuEntry, error) {
	entries := m.Find(rel)
	if len(entries) == 0 {
		if st, err := k.loadState(); err == nil && st.Find(rel) != nil && !m.Hooked {
			return nil, fmt.Errorf("%s's entry is in %s, which grub.cfg does not read yet (sudo lpm kernel grub --hook)", rel, k.p.GrubFile)
		}
		return nil, fmt.Errorf("no GRUB menu entry boots %s (lpm kernel list)", rel)
	}
	e := entries[0]
	for _, x := range entries { // lpm's entry first, then the first in grub.cfg
		if x.ID == kernel.EntryID(rel) {
			e = x
		}
	}
	if len(entries) > 1 {
		ui.Info("%d entries boot %s; using %q", len(entries), rel, e.Title)
	}
	if !fileExists(filepath.Join(k.p.Boot, "vmlinuz-"+rel)) {
		return nil, fmt.Errorf("%s has no kernel image in %s", rel, k.p.Boot)
	}
	return e, nil
}

func (k *kernelCtx) cmdGrub() error {
	m := k.menu()
	if m == nil {
		return fmt.Errorf("no %s", k.p.GrubCfg)
	}
	st, err := k.loadState()
	if err != nil {
		return err
	}
	name := filepath.Base(k.p.GrubFile)
	fmt.Printf("grub.cfg   %s\n", k.p.GrubCfg)
	fmt.Printf("lpm's file %s (%d entr%s)\n", k.p.GrubFile, len(st.Entries()), map[bool]string{true: "y", false: "ies"}[len(st.Entries()) == 1])
	if m.Hooked {
		fmt.Printf("hooked     %s grub.cfg reads it\n", ui.Mark(true))
	} else {
		fmt.Printf("hooked     %s grub.cfg does not read it; the line to add:\n  %s\n", ui.Mark(false), kernel.HookLine(name))
	}
	if e := k.defaultEntry(m); e != nil {
		fmt.Printf("default    %s (%q)\n", cmp.Or(e.Release(), "?"), e.Title)
	}
	w := ui.Table(os.Stdout)
	for _, e := range m.Entries {
		fmt.Fprintf(w, "  %s\t%s\t%s\t%s\n", e.Index, e.Title, cmp.Or(e.Release(), "-"), ui.Dim(e.File))
	}
	w.Flush()
	if err := k.needRoot("grub"); err != nil {
		if k.a.Opts.Bool("hook") || k.a.Opts.Bool("write") {
			return err
		}
		return nil
	}
	if k.a.Opts.Bool("write") {
		if err := k.writeGrub(false); err != nil {
			return err
		}
	}
	if k.a.Opts.Bool("hook") {
		if !m.Hooked {
			fmt.Printf("Add to the end of %s:\n  %s\n", k.p.GrubCfg, kernel.HookLine(name))
			if !k.dry && !ui.Confirm("Proceed (a backup is made first)?") {
				return nil
			}
		}
		return k.addHook()
	}
	return nil
}

func (k *kernelCtx) cmdSettings() error {
	fmt.Printf("settings file  %s\n", cmp.Or(k.s.File, filepath.Join(k.a.Cfg.Paths.Config, "kernel.toml")+" (not there: defaults)"))
	s := k.s
	rows := [][2]string{{"source_dir", s.SourceDir}, {"build_root", s.BuildRoot}, {"track", s.Track},
		{"localversion", map[bool]string{true: fmt.Sprintf("%q", s.LocalVersion), false: "(the base configuration's)"}[s.LocalSet]},
		{"fragments", strings.Join(s.Fragments, " ")}, {"llvm", s.LLVM}, {"jobs", fmt.Sprint(s.Jobs)},
		{"make_args", strings.Join(s.MakeArgs, " ")}, {"initramfs", s.Initramfs}, {"grub_cfg", s.GrubCfg},
		{"grub_file", s.GrubFile}, {"cmdline", cmp.Or(s.Cmdline, "(copied from grub.cfg's default entry)")},
		{"keep", fmt.Sprint(s.Keep)}, {"snapshot", fmt.Sprint(s.Snapshot)}, {"verify", s.Verify}}
	w := ui.Table(os.Stdout)
	for _, r := range rows {
		fmt.Fprintf(w, "  %s\t%s\n", r[0], r[1])
	}
	w.Flush()
	fmt.Printf("state          %s\nkeys           %s\n", k.state, k.keys)
	if k.s.File == "" {
		fmt.Printf("\nA template (save it as %s):\n\n%s", filepath.Join(k.a.Cfg.Paths.Config, "kernel.toml"), k.s.Template())
	}
	return nil
}

// ---------------------------------------------------------------- upgrade

type kernelUpgrade struct {
	from kernel.Record
	to   kernel.Release
}

// kernelUpgrades pairs lpm's newest kernel of each local version with the
// release it would move to.
func (k *kernelCtx) kernelUpgrades(rels []kernel.Release, st *kernel.State, only []string) []kernelUpgrade {
	var out []kernelUpgrade
	for _, r := range st.Newest() {
		if len(only) > 0 && !slices.Contains(only, r.Release) && !slices.Contains(only, r.LocalVersion) {
			continue
		}
		if t, ok := kernel.UpgradeTarget(rels, r.Version, cmp.Or(r.Track, k.s.Track)); ok {
			out = append(out, kernelUpgrade{r, t})
		}
	}
	return out
}

func (k *kernelCtx) cmdUpgrade(only []string) error {
	st, err := k.loadState()
	if err != nil {
		return err
	}
	if len(st.Kernels) == 0 {
		ui.Info("no kernels installed by lpm kernel yet (lpm kernel install builds one; --config RELEASE starts from an installed kernel's configuration)")
		return nil
	}
	rels, err := k.releases()
	if err != nil {
		return err
	}
	ups := k.kernelUpgrades(rels, st, only)
	if len(ups) == 0 {
		ui.Info("lpm's kernels are up to date")
		return nil
	}
	for _, u := range ups {
		r, t := u.from, u.to
		ui.Info("%s: %s → %s", r.Release, r.Version, t.Version)
		base := filepath.Join(k.p.Boot, "config-"+r.Release)
		if !fileExists(base) {
			base = r.ConfigSource
		}
		if c := k.a.Opts.Value("config"); c != "" {
			base = c
		}
		lv := r.LocalVersion
		llvm := map[bool]string{true: "yes", false: "no"}[r.LLVM]
		req := installReq{spec: t.Version, config: base, fragments: r.Fragments, local: &lv, llvm: llvm, makeArgs: r.MakeArgs, track: r.Track}
		if err := k.install(req); err != nil {
			return fmt.Errorf("%s: %w", r.Release, err)
		}
	}
	return nil
}

// reportKernelUpdates is lpm upgrade's note about newer releases for lpm's
// kernels (nothing is built).
func (a app) reportKernelUpdates() {
	k, err := a.kernelCtx()
	if err != nil {
		return
	}
	st, err := k.loadState()
	if err != nil || len(st.Kernels) == 0 {
		return
	}
	rels, err := k.releases()
	if err != nil {
		a.Env.Logf("kernel releases: %v", err)
		return
	}
	for _, u := range k.kernelUpgrades(rels, st, nil) {
		r, t := u.from, u.to
		ui.Info("kernel %s: %s available (sudo lpm kernel upgrade)", r.Release, t.Version)
	}
}

// grubEnvPath is grubenv next to grub.cfg (GRUB's ${prefix}/grubenv).
func (k *kernelCtx) grubEnvPath() string { return filepath.Join(filepath.Dir(k.p.GrubCfg), "grubenv") }

// cmdTry boots a kernel once (lpm kernel try REL): grubenv's lpm_next names
// its entry; lpm's GRUB file makes it the default and clears it in grubenv
// before booting it.
func (k *kernelCtx) cmdTry(args []string) error {
	m := k.menu()
	if m == nil {
		return fmt.Errorf("no %s", k.p.GrubCfg)
	}
	envPath := k.grubEnvPath()
	envB, _ := os.ReadFile(envPath)
	next := kernel.EnvGet(string(envB), "lpm_next")
	if len(args) == 0 && !k.a.Opts.Bool("cancel") {
		if next == "" {
			fmt.Println("the next boot is GRUB's default (no lpm kernel try pending)")
		} else {
			fmt.Printf("the next boot is %s, once (lpm kernel try --cancel undoes it)\n", ui.Bold(next))
		}
		return nil
	}
	if err := k.needRoot("try"); err != nil {
		return err
	}
	if k.a.Opts.Bool("cancel") {
		if next == "" {
			ui.Info("no lpm kernel try pending")
			return nil
		}
		return k.writeGrubEnv(envPath, string(envB), "", "no kernel try pending; the next boot is GRUB's default")
	}
	if len(args) != 1 {
		return errors.New("usage: lpm kernel try [RELEASE] [--cancel]")
	}
	rel := args[0]
	if !m.Hooked {
		return fmt.Errorf("grub.cfg does not read %s, where the code that boots a kernel once is (sudo lpm kernel grub --hook)", filepath.Base(k.p.GrubFile))
	}
	gf, err := os.ReadFile(k.p.GrubFile)
	if err != nil || !strings.Contains(string(gf), "load_env lpm_next") {
		return fmt.Errorf("%s does not have the code that boots a kernel once yet (sudo lpm kernel grub --write)", k.p.GrubFile)
	}
	if k.root == "" { // a fake system (tests) is wherever the test's temporary directory is
		if err := grubCanWrite(filepath.Dir(envPath)); err != nil {
			return err
		}
	}
	e, err := k.menuEntryFor(m, rel)
	if err != nil {
		return err
	}
	value := cmp.Or(e.ID, e.Path)
	if cur := k.defaultEntry(m); cur != nil && cur.Release() == rel {
		ui.Info("%s is GRUB's default already: it boots anyway", rel)
		return nil
	}
	fmt.Printf("next boot only → %s (%q); the boot after it is GRUB's default again\n", ui.Bold(rel), e.Title)
	if k.dry || !ui.Confirm("Boot it once at the next boot?") {
		return nil
	}
	return k.writeGrubEnv(envPath, string(envB), value, "the next boot is "+rel+", once (then lpm kernel default "+rel+" keeps it)")
}

func (k *kernelCtx) writeGrubEnv(path, env, value, done string) error {
	text, err := kernel.EnvSet(env, "lpm_next", value)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := writeFileAtomic(path, []byte(text), mode); err != nil {
		return err
	}
	ui.Info("%s", done)
	return nil
}

// grubCanWrite refuses directories where GRUB's save_env cannot write grubenv
// (btrfs, or a device-mapper, RAID or LVM device): lpm_next would never be
// cleared, and the kernel tried would stay the default.
func grubCanWrite(dir string) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return err
	}
	const btrfsMagic, zfsMagic = 0x9123683E, 0x2FC12FC1
	if st.Type == btrfsMagic || st.Type == zfsMagic {
		return fmt.Errorf("%s is on btrfs or ZFS, where GRUB cannot write grubenv: lpm kernel try needs /boot on a plain filesystem", dir)
	}
	if src := mountSource(dir); strings.HasPrefix(src, "/dev/mapper/") || strings.HasPrefix(src, "/dev/dm-") || strings.HasPrefix(src, "/dev/md") {
		return fmt.Errorf("%s is on %s (device-mapper/RAID), where GRUB cannot write grubenv: lpm kernel try needs /boot on a plain partition", dir, src)
	}
	return nil
}

// mountSource is the device of the mount that holds dir (/proc/self/mountinfo).
func mountSource(dir string) string {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	dir, _ = filepath.EvalSymlinks(dir)
	best, src := "", ""
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 10 {
			continue
		}
		mp := f[4]
		sep := 6
		for sep < len(f) && f[sep] != "-" {
			sep++
		}
		if sep+2 >= len(f) {
			continue
		}
		if (dir == mp || strings.HasPrefix(dir, strings.TrimSuffix(mp, "/")+"/")) && len(mp) >= len(best) {
			best, src = mp, f[sep+2]
		}
	}
	return src
}
