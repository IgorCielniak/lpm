package cli

import (
	"archive/tar"
	"archive/zip"
	"cmp"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/arch"
	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/build"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/db"
	"github.com/IgorCielniak/lpm/internal/export"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/fsx"
	"github.com/IgorCielniak/lpm/internal/lang"
	"github.com/IgorCielniak/lpm/internal/pkg"
	"github.com/IgorCielniak/lpm/internal/runtime"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/ui"
	"github.com/IgorCielniak/lpm/internal/version"
)

func init() {
	register(&command{Name: "build", DryFor: Unless(dryRun, "override"),
		Args: "<github:owner/repo[@ref] | gitlab:… | codeberg:… | git+URL[@ref] | ./dir | gentoo:CAT/PN[@VER] | recipe:NAME> [--in SOURCE] [--native [--no-install] [--rebuild]] [--with pkg,…] [--keep-build] [--override] [-y]",
		Help: `Build software from source inside a store

The build system and language are detected (Cargo, Go, Meson, CMake, Autotools,
Make, Python, Node, Zig). The toolchain and the libraries named in the build files
(pkg-config modules, CMake packages, Rust -sys crates) are installed into the build
store first; --with adds packages the detection missed. The result is installed
into the store under /usr/local and its commands are exported.

gentoo:CAT/PN builds from Gentoo's ebuild repository (lpm help gentoo); recipe:NAME
from a machine recipe in <config>/recipes (lpm help recipes).

An override file changes what detection decided: the project's own
.lpm-build.toml, and yours, which wins field by field, at
~/.config/lpm/builds/<host>/<owner>/<repo>.toml (github/owner/repo.toml;
git/<host>/<path>.toml for git+URL; dir/<name>.toml for directories):

  system = "cmake"           # force a build system
  subdir = "src"             # build in this directory of the tree
  deps = ["foo"]             # extra packages of the build store
  tools = ["perl"]           # extra tools (cc, cmake, meson, autotools, git, …)
  pkgconfig = ["x11"]        # extra pkg-config modules
  pre = "./bootstrap.sh"     # before the build steps
  steps = """
  make -j"$JOBS" PREFIX="$PREFIX"
  make install DESTDIR="$DESTDIR" PREFIX="$PREFIX"
  """                        # replaces the detected steps
  post = "install -Dm644 doc/x.1 \"$DESTDIR$PREFIX/share/man/man1/x.1\""

  [distro-deps]              # by backend (deb, rpm, apk, …) or flavor
  deb = ["libfoo-dev"]
  alpine = ["foo-dev"]

  [env]
  CFLAGS = "-O2"

Steps run with set -e in the source directory; they install into
$DESTDIR$PREFIX (PREFIX=/usr/local) and can use $JOBS.

--native installs the result on the host instead, for software that cannot run
from a store (display managers, services, PAM modules) or that your package
manager does not carry. The build runs in the store of the host's own
distribution and release (e.g. the ubuntu source with suite resolute on Ubuntu
26.04), so the binaries link against the host's libraries; build tools stay in
the store. The result (PREFIX=/usr) becomes a package for the host's package
manager (a .deb on apt systems): files under /etc are conffiles, the libraries
the binaries link against become dependencies (add others with depends = [...]
in the override; package = "name" renames it), and it is installed with apt, so
'lpm remove NAME' and apt both remove it. 'lpm upgrade --builds' rebuilds it
when upstream releases. --no-install only writes the package and prints its path.

On Linux From Scratch (os-release ID lfs) --native builds with the host's own
toolchain and libraries instead (no store, no package manager): PREFIX is
/opt/NAME/VERSION, meson/cmake/autotools get libdir=lib, pkg-config and the linker
also search /usr/local and /usr/lib64, and the result is installed into the /opt
layout and linked into /usr/local (see 'lpm help opt'). Run it as root; under sudo
the build itself runs as you. Files the build puts in /etc or /var are installed
when they do not exist yet; anything else outside PREFIX stops the install.
A forge's release archive (github:, gitlab:, codeberg:) is checked first against
the distributions that package the project: Arch's PKGBUILD of that version, then
Gentoo, Fedora and the BLFS book, by the archive's hash. One that none lists is not
built (--unverified builds it anyway); with git submodules the clone must have the
checked archive's files as they are. lpm opt builds shows how each was verified.
A version that is already installed is refused; --rebuild builds it again and
swaps the new tree in for the old one (atomically on btrfs), relinking it when it
is the current version (new files linked, links to files it no longer has removed).
Several builds can run at once (in different terminals): each holds a lock for its
own build tree and /opt name, and lpm's state lock only while it installs; other
commands that change state wait for that lock instead of failing. The same build
twice at once fails at once.

--override creates your override file for the project from a commented template
(if it does not exist) and opens it in $VISUAL/$EDITOR; nothing is built.

'lpm install github:owner/repo' prefers a prebuilt release binary and falls back
to a build; 'lpm build' always builds.`,
		Run: func(a *App) error {
			if a.Opts.Bool("override") {
				return cmdBuildOverride(a)
			}
			a.Opts.Bools["build"] = true
			// on LFS, --native builds take the state lock only to install
			// (buildOnLFS), so several builds can run at once
			if !(a.Opts.Bool("native") && a.Native().LFS) {
				if _, err := a.LockState(); err != nil {
					return err
				}
			}
			return cmdForge(a, a.Opts.Pos)
		}})
	valueFlags["in"] = true
	valueFlags["with"] = true
}

func (a *App) ForgeClient() *forge.Client { return &forge.Client{F: a.Env.Fetch} }

// splitForge separates forge specs from package specs.
func splitForge(args []string) (forgeArgs, rest []string) {
	for _, s := range args {
		if _, ok := forge.Parse(s); ok {
			forgeArgs = append(forgeArgs, s)
		} else {
			rest = append(rest, s)
		}
	}
	return
}

func cmdForge(a *App, specs []string) error {
	if len(specs) == 0 {
		return errors.New("usage: lpm build <github:owner/repo | ./dir | …>")
	}
	for _, s := range specs {
		r, ok := forge.Parse(s)
		if !ok {
			return fmt.Errorf("%q is not a repository or directory (try github:owner/repo)", s)
		}
		if err := a.InstallForge(r); err != nil {
			return fmt.Errorf("%s: %w", r.Key(), err)
		}
	}
	return nil
}

// installForge installs one repository: a prebuilt release binary when
// available (and not --build), else a source build.
func (a *App) InstallForge(r *forge.Ref) error {
	if h, ok := sourceHosts[r.Host]; ok { // recipe:, gentoo:
		if h.Prebuilt != nil && !a.Opts.Bool("build") && !a.Opts.Bool("native") {
			p, err := h.Prebuilt(a, r)
			if err != nil {
				return err
			}
			if p != nil {
				return a.installPrebuilt(r, p)
			}
		}
		desc, err := h.Describe(a, r)
		if err != nil {
			return err
		}
		return a.buildFromSource(r, &forge.Repo{Description: desc}, nil)
	}
	c := a.ForgeClient()
	var info *forge.Repo
	var rel *forge.Release
	if r.Host == "github" || r.Host == "gitlab" || r.Host == "codeberg" {
		var err error
		if info, err = c.Info(a.Ctx, r); err != nil {
			return err
		}
		rel, err = c.LatestRelease(a.Ctx, r, r.Ref)
		if err != nil {
			a.Env.Logf("releases: %v", err)
		}
		if !a.Opts.Bool("build") && !a.Opts.Bool("native") && rel != nil {
			asset, why := forge.PickAsset(rel.Assets, arch.Host(), a.Cfg.Paths.Termux)
			a.Env.Logf("assets: %s", strings.Join(why, ", "))
			if asset != nil {
				return a.installProgram(r, info, rel, asset)
			}
			if ai := appImageAsset(rel); ai != nil && !a.Opts.Bool("build") {
				desc := ""
				if info != nil {
					desc = info.Description
				}
				ui.Info("%s %s ships an AppImage; installing that", r.Key(), rel.Tag)
				return a.installAppImageRelease(r.Key(), r, desc)
			}
			ui.Info("%s %s has no prebuilt binary for %s; building from source", r.Key(), rel.Tag, arch.Host())
		}
	}
	return a.buildFromSource(r, info, rel)
}

// ---------------------------------------------------------------- programs

func (a *App) programDir(r *forge.Ref, ver string) string {
	return filepath.Join(a.Cfg.Paths.ProgramsDir(), r.Host, r.Owner, r.Repo, strings.ReplaceAll(ver, "/", "_"))
}

func (a *App) installProgram(r *forge.Ref, info *forge.Repo, rel *forge.Release, asset *forge.Asset) error {
	key := r.Key()
	if old := a.Global.Programs[key]; old != nil && old.Version == rel.Tag && !a.Opts.Bool("reinstall") {
		ui.Info("%s %s is already installed", key, rel.Tag)
		return nil
	}
	if !ui.Quiet {
		fmt.Printf("%s %s %s\n", ui.Bold(key), ui.Green(rel.Tag), ui.Dim("(prebuilt release binary)"))
		if info != nil && info.Description != "" {
			fmt.Printf("  %s\n", info.Description)
		}
		size := ""
		if asset.Size > 0 {
			size = " · " + fetch.HumanSize(asset.Size)
		}
		fmt.Printf("  asset  %s%s\n", asset.Name, size)
		if asset.Digest == "" {
			fmt.Printf("  %s\n", ui.Dim("no checksum published for this asset; integrity relies on HTTPS"))
		}
	}
	if a.dry() {
		return nil
	}
	if !ui.Confirm("Install?") {
		return &ExitError{Code: 1}
	}
	dl := filepath.Join(a.Cfg.Paths.PkgCacheDir(), "programs", r.Host, r.Owner, r.Repo, asset.Name)
	if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{asset.URL}, dl, fetch.Opts{Checksum: asset.Digest, Size: asset.Size, Label: asset.Name}); err != nil {
		return err
	}
	dir := a.programDir(r, rel.Tag)
	os.RemoveAll(dir + ".tmp")
	if err := UnpackAsset(dl, asset.Name, dir+".tmp", r.Repo); err != nil {
		return fmt.Errorf("unpacking %s: %w", asset.Name, err)
	}
	cmds, warn := findExecutables(dir+".tmp", r.Repo)
	for _, w := range warn {
		ui.Warn("%s", w)
	}
	if len(cmds) == 0 {
		os.RemoveAll(dir + ".tmp")
		return errors.New("no runnable executables in the release asset (try `lpm build`)")
	}
	os.RemoveAll(dir)
	if err := os.Rename(dir+".tmp", dir); err != nil {
		return err
	}
	for c, p := range cmds {
		cmds[c] = filepath.Join(dir, strings.TrimPrefix(p, dir+".tmp"))
	}
	if old := a.Global.Programs[key]; old != nil && old.Dir != dir {
		export.RemoveShims(a.Global, a.Cfg.Paths, "program", key)
		os.RemoveAll(old.Dir)
	}
	a.noteProgram(key, a.Global.Programs[key], rel.Tag)
	a.Global.Programs[key] = &db.Program{Key: key, Version: rel.Tag, Dir: dir, Commands: cmds, Asset: asset.Name, Installed: time.Now()}
	res := export.ProgramShims(a.Global, a.Cfg.Paths, a.Cfg.Settings.ExportMode, key, cmds, a.Opts.Bool("force-export"))
	a.reportExport(res, key)
	ui.Info("installed %s %s → %s", key, rel.Tag, dir)
	return a.saveGlobal()
}

func (a *App) reportExport(res export.Result, what string) {
	if len(res.Created) > 0 && !ui.Quiet {
		fmt.Printf("%s exported %s\n", ui.Green("→"), strings.Join(res.Created, ", "))
	}
	if len(res.Skipped) > 0 {
		var names []string
		for n, why := range res.Skipped {
			names = append(names, n)
			a.Env.Logf("not exporting %s: %s", n, why)
		}
		sort.Strings(names)
		ui.Warn("not exported (name already taken on this system): %s — use --force-export to shadow", strings.Join(names, ", "))
	}
	if len(res.Created) > 0 && export.Mode(a.Cfg.Settings.ExportMode) != "alias" && !inPath(a.Cfg.Paths.Bin) {
		ui.Warn("%s is not in your PATH; add it to use exported commands", a.Cfg.Paths.Bin)
	}
}

// UnpackAsset extracts an archive (or places a single binary) into dir,
// stripping a single top-level directory.
func UnpackAsset(file, name, dir, repo string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".zip"):
		zr, err := zip.OpenReader(file)
		if err != nil {
			return err
		}
		defer zr.Close()
		x := &archive.Extractor{Root: dir, KeepTimes: true}
		for _, f := range zr.File {
			rc, err := f.Open()
			if err != nil {
				return err
			}
			typ := byte(tar.TypeReg)
			if f.FileInfo().IsDir() {
				typ = tar.TypeDir
			}
			err = x.Add(f.Name, f.Mode(), typ, "", rc)
			rc.Close()
			if err != nil {
				return err
			}
			if typ == tar.TypeReg {
				x.SetTime(f.Name, f.Modified)
			}
		}
	case strings.Contains(lower, ".tar") || strings.HasSuffix(lower, ".tgz") || strings.HasSuffix(lower, ".tbz") ||
		strings.HasSuffix(lower, ".crate"): // a crates.io package is a gzip-compressed tar
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		x := &archive.Extractor{Root: dir, KeepTimes: true}
		if err := x.Tar(f, nil); err != nil {
			return err
		}
	default: // a bare (possibly compressed) binary
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		r, err := archive.Decompress(f)
		if err != nil {
			return err
		}
		defer r.Close()
		out, err := os.OpenFile(filepath.Join(dir, repo), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, r); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	}
	return stripTopDir(dir)
}

// stripTopDir moves the contents of a single top-level directory up.
func stripTopDir(dir string) error {
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) != 1 || !ents[0].IsDir() {
		return err
	}
	top := filepath.Join(dir, ents[0].Name())
	inner, err := os.ReadDir(top)
	if err != nil {
		return err
	}
	tmp := top + ".lpmstrip"
	if err := os.Rename(top, tmp); err != nil {
		return err
	}
	for _, e := range inner {
		if err := os.Rename(filepath.Join(tmp, e.Name()), filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return os.Remove(tmp)
}

var hostMachine = map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64, "arm": elf.EM_ARM, "386": elf.EM_386, "riscv64": elf.EM_RISCV}

// findExecutables returns runnable ELF executables (command -> path) and
// warnings about ones that cannot run on this host.
// installPrebuilt installs a recipe's ready-to-run program (program = NAME)
// as installProgram does a release binary: under programs, checked against
// this machine, exported as its command.
func (a *App) installPrebuilt(r *forge.Ref, p *Prebuilt) error {
	key := r.Key()
	if old := a.Global.Programs[key]; old != nil && old.Version == p.Version && !a.Opts.Bool("reinstall") {
		ui.Info("%s %s is already installed", key, p.Version)
		return nil
	}
	if !ui.Quiet {
		fmt.Printf("%s %s %s\n", ui.Bold(key), ui.Green(p.Version), ui.Dim("(prebuilt program of the recipe)"))
		if p.Description != "" {
			fmt.Printf("  %s\n", p.Description)
		}
		fmt.Printf("  source  %s\n  check   %s\n  command %s\n", p.Source, p.Check, p.Command)
	}
	if a.dry() {
		return nil
	}
	if !ui.Confirm("Install?") {
		return &ExitError{Code: 1}
	}
	dir := a.programDir(r, p.Version)
	os.RemoveAll(dir + ".tmp")
	if err := p.Fetch(dir + ".tmp"); err != nil {
		os.RemoveAll(dir + ".tmp")
		return err
	}
	cmds, warn := findExecutables(dir+".tmp", p.Command)
	for _, w := range warn {
		ui.Warn("%s", w)
	}
	exe, ok := cmds[p.Command]
	if !ok {
		os.RemoveAll(dir + ".tmp")
		return fmt.Errorf("%s: the recipe's source has no %s that runs on this machine", key, p.Command)
	}
	os.RemoveAll(dir)
	if err := os.Rename(dir+".tmp", dir); err != nil {
		return err
	}
	cmds = map[string]string{p.Command: filepath.Join(dir, strings.TrimPrefix(exe, dir+".tmp"))}
	if old := a.Global.Programs[key]; old != nil && old.Dir != dir {
		export.RemoveShims(a.Global, a.Cfg.Paths, "program", key)
		os.RemoveAll(old.Dir)
	}
	a.noteProgram(key, a.Global.Programs[key], p.Version)
	a.Global.Programs[key] = &db.Program{Key: key, Version: p.Version, Dir: dir, Commands: cmds, Asset: p.Asset, Installed: time.Now()}
	res := export.ProgramShims(a.Global, a.Cfg.Paths, a.Cfg.Settings.ExportMode, key, cmds, a.Opts.Bool("force-export"))
	a.reportExport(res, key)
	ui.Info("installed %s %s → %s", key, p.Version, dir)
	return a.saveGlobal()
}

func findExecutables(dir, repo string) (map[string]string, []string) {
	cmds := map[string]string{}
	var warns []string
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		name := d.Name()
		if strings.Contains(name, ".so") || strings.HasSuffix(name, ".a") || strings.HasSuffix(name, ".o") {
			return nil
		}
		f, err := elf.Open(p)
		if err != nil {
			return nil // not ELF: scripts are left alone
		}
		defer f.Close()
		if f.Type != elf.ET_EXEC && f.Type != elf.ET_DYN {
			return nil
		}
		if f.Type == elf.ET_DYN && f.Section(".interp") == nil && f.Entry == 0 {
			return nil // a shared library
		}
		if f.Machine != hostMachine[goruntime.GOARCH] {
			warns = append(warns, fmt.Sprintf("%s is built for %s, not this machine", name, f.Machine))
			return nil
		}
		if interp, _ := runtime.ElfInterp(p); interp != "" {
			if _, err := os.Stat(interp); err != nil {
				warns = append(warns, fmt.Sprintf("%s needs %s, which this system lacks (try `lpm build`)", name, interp))
				return nil
			}
		}
		os.Chmod(p, info.Mode().Perm()|0o755)
		if old, ok := cmds[name]; !ok || len(p) < len(old) {
			cmds[name] = p
		}
		return nil
	})
	return cmds, warns
}

func (a *App) removeProgram(key string) error {
	pr := a.Global.Programs[key]
	if pr == nil {
		return fmt.Errorf("%s is not installed", key)
	}
	fmt.Printf("%s %s %s\n", ui.Red("remove"), key, ui.Dim(pr.Version))
	if a.dry() || !ui.Confirm("Proceed?") {
		return nil
	}
	if pr.Kind == "flatpak" {
		if err := a.removeFlatpak(pr); err != nil {
			return err
		}
	}
	export.RemoveShims(a.Global, a.Cfg.Paths, "program", key)
	export.RemoveDesktop(a.Global, "program", key)
	if err := os.RemoveAll(pr.Dir); err != nil {
		return err
	}
	for d := filepath.Dir(pr.Dir); strings.HasPrefix(d, a.Cfg.Paths.ProgramsDir()+"/"); d = filepath.Dir(d) {
		if os.Remove(d) != nil { // stops at the first directory still in use
			break
		}
	}
	a.noteProgram(key, pr, "")
	delete(a.Global.Programs, key)
	return a.saveGlobal()
}

// ---------------------------------------------------------------- source builds

// BuildRoot holds the temporary build trees (removed after each build unless
// --keep-build); LPM_BUILD_ROOT moves it (tests).
var BuildRoot = func() string {
	if d := os.Getenv("LPM_BUILD_ROOT"); d != "" {
		return d
	}
	return "/var/tmp/lpm-build"
}()

func (a *App) buildFromSource(r *forge.Ref, info *forge.Repo, rel *forge.Release) error {
	if a.Opts.Bool("native") {
		for _, b := range nativeBuilders { // Linux From Scratch: into /opt
			if handled, err := b(a, r, info, rel); handled {
				return err
			}
		}
	}
	c := a.ForgeClient()
	nativeBuild := a.Opts.Bool("native")
	srcName := a.Opts.Value("in")
	if srcName == "" {
		srcName = a.buildSourceName()
	}
	if nativeBuild {
		s, err := a.nativeBuildSource()
		if err != nil {
			return err
		}
		srcName = s.Name
	}
	src := a.Cfg.Source(srcName)
	if src == nil {
		return fmt.Errorf("no build source (set one with `lpm setup --build-source NAME`)")
	}
	if !src.Installable(a.Cfg.Paths.Termux) {
		return fmt.Errorf("source %s cannot run on this machine", srcName)
	}
	if runtime.ChooseForScripts() == "" {
		return errors.New("source builds need bubblewrap or proot (`lpm doctor --fix` installs proot)")
	}
	// which revision
	ref, version := r.Ref, r.Ref
	if ref == "" && rel != nil {
		ref, version = rel.Tag, rel.Tag
	}
	if ref == "" && info != nil {
		ref = info.DefaultBranch
		if sha, err := c.Commit(a.Ctx, r, ref); err == nil && len(sha) >= 7 {
			version = ref + "@" + sha[:7]
		} else {
			version = ref
		}
	}
	if version == "" {
		version = time.Now().Format("20060102")
	}
	if _, err := os.Stat(backend.IndexPath(a.Cfg.Paths, srcName)); err != nil {
		if err := a.syncSources(sourceSlice(src)); err != nil {
			return err
		}
	}
	ix, err := a.Index(srcName)
	if err != nil {
		return err
	}
	st, err := store.Open(a.Env, src)
	if err != nil {
		return err
	}
	// 1. sources
	id := strings.NewReplacer("/", "-", ":", "-", "@", "-").Replace(r.Key())
	work := filepath.Join(BuildRoot, id)
	hostWork := filepath.Join(st.Root, strings.TrimPrefix(work, "/"))
	srcDir := filepath.Join(hostWork, "src")
	os.RemoveAll(hostWork)
	if err := os.MkdirAll(hostWork, 0o755); err != nil {
		return err
	}
	needGit := false
	switch r.Host {
	case "dir":
		cmd := exec.Command("cp", "-a", r.URL+"/.", srcDir)
		os.MkdirAll(srcDir, 0o755)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("copying %s: %v: %s", r.URL, err, out)
		}
	case "git":
		needGit = true
	default:
		if h, ok := sourceHosts[r.Host]; ok { // recipe:, gentoo:
			if err := h.Fetch(a, r, work, srcDir); err != nil {
				return err
			}
			break
		}
		tgz := filepath.Join(a.Cfg.Paths.BuildDir(), id+"-"+strings.ReplaceAll(ref, "/", "_")+".tar.gz")
		ui.Info("downloading %s %s", r.Key(), ref)
		if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{r.Tarball(ref)}, tgz, fetch.Opts{Label: r.Key()}); err != nil {
			return err
		}
		if err := UnpackAsset(tgz, "src.tar.gz", srcDir, r.Repo); err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(srcDir, ".gitmodules")); err == nil {
			ui.Info("the project uses git submodules; cloning instead of using the archive")
			os.RemoveAll(srcDir)
			needGit = true
		}
	}
	// 2. detect (a git checkout needs git in the store first)
	var plan *build.Plan
	if needGit {
		if err := a.ensureStorePackages(st, ix, build.ToolPackages(src.Backend, []string{"git"}), nil); err != nil {
			return err
		}
		branch := ""
		if ref != "" {
			branch = "--branch " + shellQuote(ref)
		}
		script := fmt.Sprintf("git clone --depth 1 --recursive --shallow-submodules %s %s %s", branch, shellQuote(r.CloneURL()), shellQuote(filepath.Join(work, "src")))
		if code, err := a.runInStore(st, "/", script, nil); err != nil || code != 0 {
			return fmt.Errorf("git clone failed (exit %d): %v", code, err)
		}
	}
	userOverride := build.UserOverridePath(a.Cfg.Paths.Config, r.Key())
	ov, err := build.LoadOverride(filepath.Join(srcDir, build.TreeOverrideFile), userOverride)
	if err != nil {
		return err
	}
	plan, err = ov.Plan(srcDir)
	if err != nil {
		return fmt.Errorf("%w\n(an override file can name the build system or the steps: %s)", err, userOverride)
	}
	if info != nil && info.MainLanguage() != "" {
		plan.Language = info.MainLanguage()
	}
	nativeName := ""
	if nativeBuild {
		if nativeName, err = NativePackageName(r, ov); err != nil {
			return err
		}
		if err := a.checkNativeTarget(nativeName); err != nil {
			return err
		}
	}
	// 3. dependencies
	tools := build.ToolPackages(src.Backend, plan.Tools)
	libs, unresolved := a.resolvePkgConfig(src, ix, plan.PkgConfig)
	libs = append(libs, ov.DepsFor(src.Backend, src.Flavor)...)
	for _, w := range strings.Split(a.Opts.Value("with"), ",") {
		if w = strings.TrimSpace(w); w != "" {
			libs = append(libs, w)
		}
	}
	if !ui.Quiet {
		fmt.Printf("%s %s %s\n", ui.Bold(r.Key()), ui.Green(version), ui.Dim("(source build in the "+srcName+" store)"))
		if info != nil && info.Description != "" {
			fmt.Printf("  %s\n", info.Description)
		}
		fmt.Printf("  language      %s\n", plan.Language)
		fmt.Printf("  build system  %s\n", plan.System)
		for _, f := range ov.Files {
			fmt.Printf("  override      %s\n", f)
		}
		fmt.Printf("  toolchain     %s\n", strings.Join(tools, " "))
		if len(plan.PkgConfig) > 0 {
			fmt.Printf("  pkg-config    %s\n", strings.Join(plan.PkgConfig, " "))
		}
		if len(libs) > 0 {
			fmt.Printf("  libraries     %s\n", strings.Join(libs, " "))
		}
		if len(unresolved) > 0 {
			ui.Warn("no %s package found for pkg-config module(s) %s; add them with --with if the build fails", srcName, strings.Join(unresolved, ", "))
		}
		if nativeBuild {
			target := "host package " + nativeName
			if d := a.Native(); d.Manager != nil && !a.Opts.Bool("no-install") {
				target += " (installed with " + d.Manager.Name + ")"
			} else {
				target += " (written, not installed)"
			}
			fmt.Printf("  native        %s\n", target)
		}
	}
	if a.dry() {
		os.RemoveAll(hostWork)
		return nil
	}
	question := "Build and install?"
	if nativeBuild && !a.Opts.Bool("no-install") {
		question = "Build and install on the host system?"
	}
	if !ui.Confirm(question) {
		os.RemoveAll(hostWork)
		return &ExitError{Code: 1}
	}
	if err := a.ensureStorePackages(st, ix, tools, libs); err != nil {
		return err
	}
	// 4. build
	stage := filepath.Join(work, "stage")
	prefix := "/usr/local"
	if nativeBuild {
		prefix = "/usr"
	}
	env := append(buildEnv(stage, prefix), ov.Environ()...)
	ui.Info("building %s with %s", r.Key(), plan.System)
	start := time.Now()
	code, err := a.runInStore(st, filepath.Join(work, "src", ov.Subdir), "set -e\n"+plan.Steps, env)
	if err != nil || code != 0 {
		return fmt.Errorf("build failed (exit %d); the tree is kept at %s for inspection\n(extra packages or steps go in %s, see `lpm help build`)",
			code, filepath.Join(hostWork, "src"), userOverride)
	}
	hostStage := filepath.Join(hostWork, "stage")
	if fsx.NoFiles(hostStage) {
		return fmt.Errorf("the build installed nothing (tree kept at %s)", filepath.Join(hostWork, "src"))
	}
	// 5. install natively, or into the store
	if nativeBuild {
		err := a.installNativeBuild(st, r, info, version, nativeName, ov, hostStage)
		if err == nil && !a.Opts.Bool("keep-build") {
			os.RemoveAll(hostWork)
		}
		if err == nil {
			ui.Info("built %s %s in %s", r.Key(), version, time.Since(start).Round(time.Second))
		}
		return err
	}
	p := &pkg.Package{Name: r.Key(), Version: version, Origin: r.Key(), Arch: src.ArchName()}
	if info != nil {
		p.Description, p.License = info.Description, info.License
	}
	for _, l := range libs {
		p.Depends = append(p.Depends, pkg.Dep{{Name: l}})
	}
	inst, err := st.InstallTree(hostStage, p)
	if err != nil {
		return err
	}
	if !a.Opts.Bool("keep-build") {
		os.RemoveAll(hostWork)
	}
	ui.Info("built and installed %s %s in %s (%d files)", r.Key(), version, time.Since(start).Round(time.Second), len(inst.Files))
	a.exportPackage(st, inst, a.Opts.Bool("force-export"))
	return a.saveGlobal()
}

// buildEnv is the environment of build steps that install into stage.
func buildEnv(stage, prefix string) []string {
	return []string{"PREFIX=" + prefix, "DESTDIR=" + stage, fmt.Sprintf("JOBS=%d", goruntime.NumCPU()),
		fmt.Sprintf("MAKEFLAGS=-j%d", goruntime.NumCPU()), "HOME=/root", "CARGO_HOME=/root/.cargo",
		"GOPATH=/root/go", "GOCACHE=/root/.cache/go-build", "GOTOOLCHAIN=local", "npm_config_cache=/root/.npm",
		"PIP_DISABLE_PIP_VERSION_CHECK=1", "PYTHONDONTWRITEBYTECODE=1", "CMAKE_BUILD_PARALLEL_LEVEL=" + fmt.Sprint(goruntime.NumCPU())}
}

func sourceSlice(s *config.Source) []*config.Source { return []*config.Source{s} }

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// runInStore runs a shell script in the store (no fake root), streaming its
// output to the terminal.
func (a *App) runInStore(st *store.Store, dir, script string, env []string) (int, error) {
	kind := runtime.ChooseForScripts()
	return runtime.Run(kind, runtime.Spec{Root: st.Root, Argv: []string{"/bin/sh", "-c", script}, Isolate: true,
		Dir: dir, Env: env, Termux: a.Cfg.Paths.Termux, Stdin: devNullFile(), Stdout: os.Stdout, Stderr: os.Stderr})
}

func devNullFile() *os.File {
	f, _ := os.Open(os.DevNull)
	return f
}

// ensureStorePackages installs packages (by name) into a store as
// non-explicit dependencies; names missing from the index are skipped.
func (a *App) ensureStorePackages(st *store.Store, ix *pkg.Index, tools, libs []string) error {
	var reqs []version.Constraint
	var missing []string
	for _, n := range append(append([]string{}, tools...), libs...) {
		if st.State.Packages[n] != nil {
			continue
		}
		if ix.Newest(n) == nil && len(ix.Providers(n)) == 0 {
			missing = append(missing, n)
			continue
		}
		reqs = append(reqs, version.Constraint{Name: n})
	}
	if len(missing) > 0 {
		ui.Warn("not in %s: %s", st.Src.Name, strings.Join(missing, " "))
	}
	if len(reqs) == 0 && st.State.Bootstrapped {
		return nil
	}
	plan, err := st.PlanInstall(ix, reqs, false)
	if err != nil {
		return err
	}
	for _, r := range reqs {
		delete(plan.Explicit, r.Name) // build dependencies, not user requests
	}
	if plan.Empty() {
		return nil
	}
	ui.Info("installing %d package(s) into the %s store for the build", len(plan.Install), st.Src.Name)
	return st.Apply(a.Ctx, plan, store.ApplyOpts{NoScripts: a.Opts.Bool("no-scripts"), Parallel: a.Cfg.Settings.Parallel, Progress: !ui.Quiet})
}

// resolvePkgConfig maps pkg-config module names to packages of a source.
func (a *App) resolvePkgConfig(src *config.Source, ix *pkg.Index, modules []string) (pkgs, unresolved []string) {
	seen := map[string]bool{}
	add := func(n string) {
		if !seen[n] {
			seen[n] = true
			pkgs = append(pkgs, n)
		}
	}
	var fileIndex map[string]string // module -> package, from file lists
	for _, m := range modules {
		if v := build.PkgConfigProvide(src.Backend, m); v != "" {
			if pr := ix.Providers(v); len(pr) > 0 {
				add(pr[0].Name)
				continue
			}
		}
		if fileIndex == nil {
			fileIndex = a.pkgConfigFiles(src)
		}
		if p := fileIndex[m]; p != "" {
			add(p)
			continue
		}
		found := false
		for _, g := range build.PkgConfigGuesses(src.Backend, m) {
			if ix.Newest(g) != nil {
				add(g)
				found = true
				break
			}
		}
		if !found {
			unresolved = append(unresolved, m)
		}
	}
	return
}

// pkgConfigFiles maps module names to packages using downloaded file lists.
func (a *App) pkgConfigFiles(src *config.Source) map[string]string {
	out := map[string]string{}
	files, ok := backend.LoadFileLists(a.Cfg.Paths, src.Name)
	if !ok {
		return out
	}
	b, _ := backend.Get(src.Backend)
	fl, ok := b.(backend.FileLister)
	if !ok {
		return out
	}
	fl.ScanFiles(src, files, func(p, f string) bool {
		if strings.HasSuffix(f, ".pc") && strings.Contains(f, "/pkgconfig/") {
			m := strings.TrimSuffix(filepath.Base(f), ".pc")
			if _, dup := out[m]; !dup {
				out[m] = p
			}
		}
		return true
	})
	return out
}

// upgradePrograms reinstalls host programs whose latest release changed.
func (a *App) upgradePrograms() {
	c := a.ForgeClient()
	keys := make([]string, 0, len(a.Global.Programs))
	for k := range a.Global.Programs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		pr := a.Global.Programs[k]
		if _, held := a.Global.Holds[k]; held {
			ui.Info("%s: held at %s", k, pr.Version)
			continue
		}
		switch pr.Kind {
		case "flatpak":
			continue // all at once below
		case "appimage":
			a.upgradeAppImage(pr, a.dry())
			continue
		}
		r, ok := forge.Parse(k)
		if !ok {
			continue
		}
		if h, ok := sourceHosts[r.Host]; ok { // a recipe's program: the recipe's version
			if h.Prebuilt == nil {
				continue
			}
			p, err := h.Prebuilt(a, r)
			if err != nil || p == nil {
				ui.Warn("%s: %v", k, cmp.Or(err, errors.New("the recipe no longer names a program (lpm remove it, or lpm build it)")))
				continue
			}
			if p.Version == pr.Version {
				ui.Info("%s: up to date (%s)", k, pr.Version)
				continue
			}
			fmt.Printf("%-30s %s → %s\n", k, ui.Dim(pr.Version), ui.Green(p.Version))
			if err := a.installPrebuilt(r, p); err != nil {
				ui.Error("%s: %v", k, err)
			}
			continue
		}
		rel, err := c.LatestRelease(a.Ctx, r, "")
		if err != nil || rel == nil {
			a.Env.Logf("%s: %v", k, err)
			continue
		}
		if rel.Tag == pr.Version {
			ui.Info("%s: up to date (%s)", k, pr.Version)
			continue
		}
		asset, _ := forge.PickAsset(rel.Assets, arch.Host(), a.Cfg.Paths.Termux)
		if asset == nil {
			ui.Warn("%s %s has no prebuilt binary for this machine; run `lpm build %s`", k, rel.Tag, k)
			continue
		}
		fmt.Printf("%-30s %s → %s\n", k, ui.Dim(pr.Version), ui.Green(rel.Tag))
		info, _ := c.Info(a.Ctx, r)
		if err := a.installProgram(r, info, rel, asset); err != nil {
			ui.Error("%s: %v", k, err)
		}
	}
	a.upgradeFlatpaks(a.dry())
}

// upgradeBuilds rebuilds source builds whose upstream moved on.
func (a *App) upgradeBuilds(st *store.Store, rebuild bool) {
	c := a.ForgeClient()
	for _, n := range st.Names() {
		inst := st.State.Packages[n]
		if !inst.IsBuilt() {
			continue
		}
		if _, _, _, ok := lang.Parse(inst.Pkg.Origin); ok {
			a.upgradeLang(st, inst, rebuild)
			continue
		}
		r, ok := forge.Parse(inst.Pkg.Origin)
		if !ok || r.Host == "dir" || r.Host == "git" {
			continue
		}
		latest := ""
		if rel, err := c.LatestRelease(a.Ctx, r, ""); err == nil && rel != nil {
			latest = rel.Tag
		} else if info, err := c.Info(a.Ctx, r); err == nil {
			if sha, err := c.Commit(a.Ctx, r, info.DefaultBranch); err == nil && len(sha) >= 7 {
				latest = info.DefaultBranch + "@" + sha[:7]
			}
		}
		if latest == "" || latest == inst.Pkg.Version {
			continue
		}
		if !rebuild {
			ui.Info("%s: %s → %s available (run `lpm upgrade --builds` or `lpm build %s`)", n, inst.Pkg.Version, latest, n)
			continue
		}
		a.Opts.Bools["build"] = true
		if err := a.InstallForge(r); err != nil {
			ui.Error("%s: %v", n, err)
		}
	}
}

// forgeInfo prints repository details, the release asset lpm would use and,
// for local directories, the detected build.
func (a *App) forgeInfo(r *forge.Ref) error {
	c := a.ForgeClient()
	row := func(k, v string) {
		if v != "" {
			fmt.Printf("%-15s: %s\n", ui.Bold(k), v)
		}
	}
	row("Repository", r.Key())
	if r.Host == "dir" {
		ov, err := build.LoadOverride(filepath.Join(r.URL, build.TreeOverrideFile),
			build.UserOverridePath(a.Cfg.Paths.Config, r.Key()))
		if err != nil {
			return err
		}
		plan, err := ov.Plan(r.URL)
		if err != nil {
			return err
		}
		row("Language", plan.Language)
		row("Build system", plan.System)
		row("pkg-config", strings.Join(plan.PkgConfig, " "))
		row("Override", strings.Join(ov.Files, " "))
		return nil
	}
	if r.Host == "git" {
		return nil
	}
	info, err := c.Info(a.Ctx, r)
	if err != nil {
		return err
	}
	row("Description", info.Description)
	row("Language", info.MainLanguage())
	row("License", info.License)
	if info.Stars > 0 {
		row("Stars", fmt.Sprint(info.Stars))
	}
	row("Default branch", info.DefaultBranch)
	rel, err := c.LatestRelease(a.Ctx, r, r.Ref)
	if err == nil && rel != nil {
		row("Latest release", rel.Tag)
		if asset, _ := forge.PickAsset(rel.Assets, arch.Host(), a.Cfg.Paths.Termux); asset != nil {
			row("Prebuilt", asset.Name)
		} else {
			row("Prebuilt", "none for "+string(arch.Host())+" (installs build from source)")
		}
	} else {
		row("Latest release", "none (installs build the default branch)")
	}
	if pr := a.Global.Programs[r.Key()]; pr != nil {
		row("Installed", pr.Version+" (program, "+pr.Dir+")")
	}
	fmt.Println()
	return nil
}
