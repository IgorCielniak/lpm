package kernel

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// Marker files: a source tree lpm unpacked, a build directory lpm made.
const (
	TreeMarker  = ".lpm-tree"
	BuildMarker = ".lpm-build"
	// StateDir is lpm's directory inside a build directory (logs, the
	// configuration diff, staged modules).
	StateDir = ".lpm"
)

// InstallSpec is what to install and how; PlanInstall checks it and turns
// it into steps.
type InstallSpec struct {
	Release      Release
	Track        string // the track it was asked by ("" for a version or series)
	SourceDir    string
	BuildRoot    string
	BuildDir     string // "" = BuildRoot/linux-VERSION-buildLOCALVERSION
	BaseConfig   string // file the base configuration came from
	Base         []byte // its text (uncompressed)
	Fragments    []*Fragment
	LocalVersion string
	LocalSet     bool
	LLVM         string // auto | yes | no
	Jobs         int
	MakeArgs     []string
	Menuconfig   string // "", menuconfig, nconfig
	Initramfs    string // hook template
	Verify       string // signature | sha256 | none
	Snapshot     bool
	Force        bool
	Running      string
	Paths        Paths
}

// Step kinds.
const (
	StepSums      = "sums"      // fetch sha256sums.asc, check its signature
	StepDownload  = "download"  // fetch the tarball, check its sha256
	StepSignature = "signature" // check the .tar.sign of the uncompressed tar
	StepUnpack    = "unpack"    // unpack the tarball into the source tree
	StepBuildDir  = "builddir"  // create the build directory (mode 0700, the build user's)
	StepConfig    = "config"    // base configuration plus fragments → .config
	StepMake      = "make"      // a make command as the build user
	StepReview    = "review"    // requested values kept? diff against the base; confirm
	StepRelease   = "release"   // the release the build made must be the planned one
	StepSnapshot  = "snapshot"  // a snapshot of /
	StepImage     = "image"     // install the kernel image
	StepFile      = "file"      // install a file into /boot
	StepModules   = "modules"   // install the staged modules
	StepDepmod    = "depmod"    // depmod REL
	StepInitramfs = "initramfs" // the initramfs hook
	StepRecord    = "record"    // remember the kernel
	StepGrub      = "grub"      // write lpm's GRUB file
	StepSnapGrub  = "snapgrub"  // snap grub (the snapshot menu) when snap(1) makes the snapshots
)

// Step is one step of an install.
type Step struct {
	Kind  string
	Title string
	Argv  []string // the command, for make and the hook
	User  bool     // runs as the build user (else as root)
	Src   string
	Dst   string
	Log   string // log file of a make step
	Mode  os.FileMode
}

// Plan is a checked install.
type Plan struct {
	Spec     *InstallSpec
	Rel      string
	Tarball  string
	SrcTree  string
	BuildDir string
	Stage    string // modules_install's INSTALL_MOD_PATH
	LLVM     bool
	Modules  bool // CONFIG_MODULES=y
	Assigns  []Assign
	Merged   []byte // base + fragments, before olddefconfig
	Notes    []string
	Steps    []Step
}

// MakeArgv is a make command for the kernel tree src built in build.
// LOCALVERSION= keeps the release exactly CONFIG_LOCALVERSION (no "+" when
// the tree happens to be inside a git repository).
func MakeArgv(src, build string, llvm bool, extra []string, jobs int, targets ...string) []string {
	argv := []string{"make", "-C", src, "O=" + build, "LOCALVERSION="}
	if llvm {
		argv = append(argv, "LLVM=1")
	}
	argv = append(argv, extra...)
	if jobs > 0 {
		argv = append(argv, "-j"+strconv.Itoa(jobs))
	}
	return append(argv, targets...)
}

// TreeFor picks the directory of the unpacked source: root/linux-VERSION,
// unless something lpm did not unpack is there already.
func TreeFor(root, version string) string {
	p := filepath.Join(root, "linux-"+version)
	if _, err := os.Stat(p); err == nil {
		if _, err := os.Stat(filepath.Join(p, TreeMarker)); err != nil {
			return p + "-lpm"
		}
	}
	return p
}

// BuildDirFor is the default build directory of a release.
func BuildDirFor(root, version, localversion string) string {
	return filepath.Join(root, "linux-"+version+"-build"+localversion)
}

// PlanInstall checks a spec against the system and returns the steps.
func PlanInstall(s *InstallSpec) (*Plan, error) {
	r := s.Release
	if r.Source == "" {
		return nil, fmt.Errorf("kernel.org has no source tarball for %s", r.Version)
	}
	if len(s.Base) == 0 {
		return nil, errors.New("no base configuration")
	}
	p := &Plan{Spec: s}
	p.Tarball = filepath.Join(s.SourceDir, path.Base(r.Source))
	p.SrcTree = TreeFor(s.BuildRoot, r.Version)
	if _, err := os.Stat(p.SrcTree); err == nil {
		if _, err := os.Stat(filepath.Join(p.SrcTree, TreeMarker)); err != nil {
			return nil, fmt.Errorf("%s exists and lpm did not unpack it; move it away", p.SrcTree)
		}
	}
	var extra []Assign
	if s.LocalSet {
		if err := CheckLocalVersion(s.LocalVersion); err != nil {
			return nil, err
		}
		extra = append(extra, LocalVersionAssign(s.LocalVersion))
	}
	p.Assigns, p.Notes = Flatten(s.Fragments, extra...)
	p.Merged = Merge(s.Base, p.Assigns)
	vals := Values(p.Merged)
	lv := StringValue(vals["LOCALVERSION"])
	if err := CheckLocalVersion(lv); err != nil {
		return nil, err
	}
	p.Rel = ReleaseName(r.Version, lv)
	p.Modules = vals["MODULES"] == "y"
	switch s.LLVM {
	case "yes":
		p.LLVM = true
	case "auto", "":
		p.LLVM = Values(s.Base)["CC_IS_CLANG"] == "y"
	}
	p.BuildDir = s.BuildDir
	if p.BuildDir == "" {
		p.BuildDir = BuildDirFor(s.BuildRoot, r.Version, lv)
		if _, err := os.Stat(p.BuildDir); err == nil {
			if _, err := os.Stat(filepath.Join(p.BuildDir, BuildMarker)); err != nil {
				return nil, fmt.Errorf("%s exists and lpm did not make it; remove it or pass --build-dir", p.BuildDir)
			}
		}
	}
	p.Stage = filepath.Join(p.BuildDir, StateDir, "modules")

	// what is there already
	if p.Rel == s.Running {
		return nil, fmt.Errorf("%s is the running kernel: it is never replaced (choose another --localversion)", p.Rel)
	}
	var there []string
	for _, f := range []string{filepath.Join(s.Paths.Boot, "vmlinuz-"+p.Rel), filepath.Join(s.Paths.Modules, p.Rel)} {
		if _, err := os.Lstat(f); err == nil {
			there = append(there, f)
		}
	}
	if len(there) > 0 && !s.Force {
		return nil, fmt.Errorf("%s is installed already (%s); --force replaces it", p.Rel, strings.Join(there, ", "))
	}
	if len(there) > 0 {
		p.Notes = append(p.Notes, fmt.Sprintf("replaces the installed %s (--force)", p.Rel))
	}

	// download and check
	verifyHow := s.Verify
	if SumsURL(r.Source) == "" && verifyHow != "none" {
		return nil, fmt.Errorf("kernel.org publishes no signed checksum for %s (%s); --unverified builds it anyway", r.Version, r.Source)
	}
	if verifyHow != "none" {
		p.add(Step{Kind: StepSums, Title: "check the autosigner's signature of " + SumsURL(r.Source), Src: SumsURL(r.Source)})
	}
	p.add(Step{Kind: StepDownload, Title: "download " + r.Source + " (kept in " + s.SourceDir + ")", Src: r.Source, Dst: p.Tarball})
	if verifyHow == "signature" && r.PGP != "" {
		p.add(Step{Kind: StepSignature, Title: "check " + path.Base(r.PGP) + " (Linus Torvalds' or Greg Kroah-Hartman's key) over the uncompressed tar", Src: r.PGP, Dst: p.Tarball})
	}
	if _, err := os.Stat(filepath.Join(p.SrcTree, TreeMarker)); err != nil {
		p.add(Step{Kind: StepUnpack, Title: "unpack into " + p.SrcTree, Src: p.Tarball, Dst: p.SrcTree})
	}

	// configure and build, as the user
	p.add(Step{Kind: StepBuildDir, Title: "build directory " + p.BuildDir + " (mode 0700: the module signing key stays private)", Dst: p.BuildDir})
	cfgTitle := "base configuration " + s.BaseConfig
	if len(s.Fragments) > 0 {
		var fs []string
		for _, f := range s.Fragments {
			fs = append(fs, f.Path)
		}
		cfgTitle += " + " + strings.Join(fs, " + ")
	}
	if s.LocalSet {
		cfgTitle += fmt.Sprintf(" + CONFIG_LOCALVERSION=%q", s.LocalVersion)
	}
	p.add(Step{Kind: StepConfig, Title: cfgTitle + " → .config", Src: s.BaseConfig, Dst: filepath.Join(p.BuildDir, ".config")})
	mk := func(title, log string, jobs int, targets ...string) {
		p.add(Step{Kind: StepMake, Title: title, Argv: MakeArgv(p.SrcTree, p.BuildDir, p.LLVM, s.MakeArgs, jobs, targets...), User: true, Log: log})
	}
	mk("complete the configuration", "config.log", 0, "olddefconfig")
	if s.Menuconfig != "" {
		mk("edit the configuration", "", 0, s.Menuconfig)
	}
	p.add(Step{Kind: StepReview, Title: "check the requested options, show the changes against the base (" + filepath.Join(p.BuildDir, StateDir, "config.diff") + ")"})
	jobs := s.Jobs
	if jobs <= 0 {
		jobs = runtime.NumCPU()
	}
	mk("build", "build.log", jobs)
	p.add(Step{Kind: StepRelease, Title: "the build's kernel release must be " + p.Rel})
	if p.Modules {
		p.add(Step{Kind: StepMake, Title: "stage the modules (signed here when module signing is on)", User: true, Log: "modules_install.log",
			Argv: MakeArgv(p.SrcTree, p.BuildDir, p.LLVM, append(append([]string{}, s.MakeArgs...), "INSTALL_MOD_PATH="+p.Stage), 0, "modules_install")})
	}

	// install, as root
	if s.Snapshot {
		p.add(Step{Kind: StepSnapshot, Title: "snapshot before the install", Src: "kernel-install-" + p.Rel})
	}
	boot := s.Paths.Boot
	p.add(Step{Kind: StepImage, Title: "install the kernel image (make image_name) as " + filepath.Join(boot, "vmlinuz-"+p.Rel), Dst: filepath.Join(boot, "vmlinuz-"+p.Rel), Mode: 0o644})
	p.add(Step{Kind: StepFile, Title: "install System.map (readable by root only)", Src: filepath.Join(p.BuildDir, "System.map"), Dst: filepath.Join(boot, "System.map-"+p.Rel), Mode: 0o600})
	p.add(Step{Kind: StepFile, Title: "install .config", Src: filepath.Join(p.BuildDir, ".config"), Dst: filepath.Join(boot, "config-"+p.Rel), Mode: 0o644})
	if p.Modules {
		p.add(Step{Kind: StepModules, Title: "install the modules", Src: filepath.Join(p.Stage, "lib", "modules", p.Rel), Dst: filepath.Join(s.Paths.Modules, p.Rel)})
		p.add(Step{Kind: StepDepmod, Title: "module dependencies", Argv: []string{"depmod", p.Rel}})
	}
	if s.Initramfs != "" {
		p.add(Step{Kind: StepInitramfs, Title: "initramfs hook", Argv: []string{"/bin/sh", "-c", HookCommand(s.Initramfs, p.Rel)}})
	} else {
		p.Notes = append(p.Notes, "no initramfs hook (initramfs in kernel.toml): the entry gets an initrd line only if "+filepath.Join(boot, "initrd.img-"+p.Rel)+" exists")
	}
	p.add(Step{Kind: StepRecord, Title: "record the kernel in lpm's kernel list"})
	p.add(Step{Kind: StepGrub, Title: "write " + s.Paths.GrubFile + " (lpm's menu entries; grub.cfg is not changed)", Dst: s.Paths.GrubFile})
	if s.Snapshot {
		p.add(Step{Kind: StepSnapshot, Title: "snapshot after the install", Src: "kernel-installed-" + p.Rel})
		p.add(Step{Kind: StepSnapGrub, Title: "snap grub (the snapshot menu), when snap(1) makes the snapshots"})
	}
	return p, nil
}

func (p *Plan) add(s Step) { p.Steps = append(p.Steps, s) }

// Describe is the steps as text, one per line, with their commands.
func (p *Plan) Describe() []string {
	var out []string
	for i, s := range p.Steps {
		who := "root"
		if s.User {
			who = "user"
		}
		out = append(out, fmt.Sprintf("%2d. [%s] %s", i+1, who, s.Title))
		if len(s.Argv) > 0 {
			q := make([]string, len(s.Argv))
			for j, a := range s.Argv {
				q[j] = ShellQuote(a)
			}
			if s.Kind == StepInitramfs {
				q = []string{s.Argv[2]}
			}
			out = append(out, "      $ "+strings.Join(q, " "))
		}
	}
	return out
}
