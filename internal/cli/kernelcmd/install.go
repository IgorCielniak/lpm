package kernelcmd

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/IgorCielniak/lpm/internal/build"
	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/fsx"
	"github.com/IgorCielniak/lpm/internal/kernel"
	"github.com/IgorCielniak/lpm/internal/ui"
	"github.com/ProtonMail/go-crypto/openpgp"
)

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
