package hostcmd

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/IgorCielniak/lpm/internal/build"
	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/db"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/fsx"
	"github.com/IgorCielniak/lpm/internal/optstore"
	"github.com/IgorCielniak/lpm/internal/sysstore"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// Native builds on Linux From Scratch (lpm build --native on a host whose
// os-release ID is lfs). There is no distribution store to build in and no
// package manager to hand the result to, so the project is built with the
// host's own toolchain and libraries into a staging directory with
// PREFIX=/opt/NAME/VERSION, and installed into the /opt layout (lpm opt):
// copied to /opt/NAME/VERSION, made current, linked into /usr/local. Run as
// root; under sudo the build itself runs as the invoking user.

// lfsToolBins maps the abstract build tools to the commands that provide them.
var lfsToolBins = map[string][]string{
	"cc":        {"cc", "gcc", "clang"},
	"cmake":     {"cmake"},
	"ninja":     {"ninja", "samu"},
	"meson":     {"meson"},
	"pkgconf":   {"pkg-config", "pkgconf"},
	"autotools": {"autoreconf"},
	"make":      {"make"},
	"git":       {"git"},
	"cargo":     {"cargo"},
	"go":        {"go"},
	"python":    {"python3"},
	"node":      {"npm"},
	"zig":       {"zig"},
	"perl":      {"perl"},
}

// missingTools lists the tools of a plan that are not in PATH. autotools is
// only needed when the tree has no configure script yet.
func missingTools(tools []string, srcDir string) []string {
	var missing []string
	seen := map[string]bool{}
	for _, t := range tools {
		if seen[t] {
			continue
		}
		seen[t] = true
		if t == "autotools" {
			if fi, err := os.Stat(filepath.Join(srcDir, "configure")); err == nil && fi.Mode()&0o111 != 0 {
				continue
			}
		}
		bins := lfsToolBins[t]
		if bins == nil {
			bins = []string{t}
		}
		found := false
		for _, b := range bins {
			if _, err := exec.LookPath(b); err == nil {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, t+" ("+strings.Join(bins, "/")+")")
		}
	}
	return missing
}

var badVersionChars = regexp.MustCompile(`[^A-Za-z0-9._+~-]+`)

// optVersion turns a ref or version (v1.2.3, main@abc1234) into a version
// directory name (1.2.3, main-abc1234).
func optVersion(v string) string {
	if len(v) > 1 && (v[0] == 'v' || v[0] == 'V') && v[1] >= '0' && v[1] <= '9' {
		v = v[1:]
	}
	v = strings.Trim(badVersionChars.ReplaceAllString(v, "-"), "-._+~")
	if v == "" || v == "current" {
		v = time.Now().Format("20060102")
	}
	return v
}

// lfsSearchPaths returns PKG_CONFIG_PATH and LIBRARY_PATH for builds on LFS:
// /usr/local (where lpm opt links libraries and .pc files) and /usr/lib64
// (where some BLFS packages install), which pkg-config and the linker do not
// search by default.
// lfsDataDirs is XDG_DATA_DIRS for builds: /usr/local/share before the
// system's, plus what the caller already had.
func lfsDataDirs() string {
	dirs := []string{"/usr/local/share", "/usr/share"}
	for _, d := range strings.Split(os.Getenv("XDG_DATA_DIRS"), ":") {
		if d != "" && !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	return strings.Join(dirs, ":")
}

func lfsSearchPaths() (pkgConfigPath, libraryPath string) {
	var pc, lib []string
	for _, d := range []string{"/usr/local/lib/pkgconfig", "/usr/local/share/pkgconfig", "/usr/lib64/pkgconfig"} {
		if fsx.IsDir(d) {
			pc = append(pc, d)
		}
	}
	for _, d := range []string{"/usr/local/lib", "/usr/lib64"} {
		if fsx.IsDir(d) {
			lib = append(lib, d)
		}
	}
	if v := os.Getenv("PKG_CONFIG_PATH"); v != "" {
		pc = append(pc, v)
	}
	if v := os.Getenv("LIBRARY_PATH"); v != "" {
		lib = append(lib, v)
	}
	return strings.Join(pc, ":"), strings.Join(lib, ":")
}

// missingPkgConfig lists the pkg-config modules pkg-config cannot find.
func missingPkgConfig(mods []string, pcPath string) []string {
	pc := ""
	for _, b := range []string{"pkg-config", "pkgconf"} {
		if p, err := exec.LookPath(b); err == nil {
			pc = p
			break
		}
	}
	if pc == "" {
		return nil
	}
	var missing []string
	for _, m := range mods {
		cmd := exec.Command(pc, "--exists", m)
		cmd.Env = append(os.Environ(), "PKG_CONFIG_PATH="+pcPath)
		if cmd.Run() != nil {
			missing = append(missing, m)
		}
	}
	return missing
}

// strayFiles lists staged paths outside PREFIX, /etc and /var.
func strayFiles(stage, prefix string) ([]string, error) {
	var stray []string
	allowed := []string{prefix + "/", "/etc/", "/var/"}
	// not system files: temporary and runtime directories, and the build tree
	// itself (steps that add $DESTDIR to a path that already has it)
	denied := []string{"/var/tmp/", "/var/run/", "/var/lock/", strings.TrimSuffix(cli.BuildRoot, "/") + "/"}
	err := filepath.WalkDir(stage, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel := strings.TrimPrefix(p, stage)
		for _, a := range denied {
			if strings.HasPrefix(rel, a) {
				stray = append(stray, rel)
				return nil
			}
		}
		for _, a := range allowed {
			if strings.HasPrefix(rel, a) {
				return nil
			}
		}
		stray = append(stray, rel)
		return nil
	})
	sort.Strings(stray)
	return stray, err
}

// systemdOnly are system paths only systemd reads: units, presets,
// sysusers.d and tmpfiles.d snippets, its own configuration.
var systemdOnly = []string{"/usr/lib/systemd/", "/lib/systemd/", "/usr/lib/sysusers.d/", "/usr/lib/tmpfiles.d/",
	"/usr/lib/userdb/", "/etc/systemd/", "/usr/share/user-tmpfiles.d/"}

// hostRunsSystemd reports whether systemd is the init (LPM_HOST_SYSTEMD=0|1 overrides: tests).
func hostRunsSystemd() bool {
	switch os.Getenv("LPM_HOST_SYSTEMD") {
	case "0":
		return false
	case "1":
		return true
	}
	return fsx.IsDir("/run/systemd/system")
}

// dropSystemdFiles removes a build's systemd-only files outside its prefix
// from the stage (a dinit system has no use for them) and returns them.
func dropSystemdFiles(stage string) ([]string, error) {
	var dropped []string
	for _, d := range systemdOnly {
		dir := filepath.Join(stage, d)
		if !fsx.IsDir(dir) {
			continue
		}
		err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() {
				dropped = append(dropped, strings.TrimPrefix(p, stage))
			}
			return err
		})
		if err != nil {
			return dropped, err
		}
		if err := os.RemoveAll(dir); err != nil {
			return dropped, err
		}
	}
	// directories the removal emptied (usr/lib, usr, etc)
	for _, d := range []string{"usr/lib", "usr", "lib", "etc"} {
		os.Remove(filepath.Join(stage, d))
	}
	sort.Strings(dropped)
	return dropped, nil
}

// installSystemFiles copies staged /etc and /var files that do not exist yet;
// existing ones (your configuration, state) are kept and reported. Staged
// directories that do not exist yet are created with their staged mode, so an
// empty state directory (/var/lib/NAME, often 0700) is not lost.
func installSystemFiles(stage string) (installed, kept []string, err error) {
	for _, top := range []string{"etc", "var"} {
		base := filepath.Join(stage, top)
		if !fsx.IsDir(base) {
			continue
		}
		err = filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if p == base {
					return nil
				}
				dest := strings.TrimPrefix(p, stage)
				if _, err := os.Lstat(dest); err == nil {
					return nil
				}
				fi, err := d.Info()
				if err != nil {
					return err
				}
				mode := fi.Mode().Perm()
				if err := os.Mkdir(dest, mode); err != nil {
					return err
				}
				if err := os.Chmod(dest, mode); err != nil { // umask
					return err
				}
				if err := os.Lchown(dest, 0, 0); err != nil {
					return err
				}
				installed = append(installed, dest+"/")
				return nil
			}
			dest := strings.TrimPrefix(p, stage)
			if _, err := os.Lstat(dest); err == nil {
				kept = append(kept, dest)
				return nil
			}
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return err
			}
			if out, err := exec.Command("cp", "-a", "--", p, dest).CombinedOutput(); err != nil {
				return fmt.Errorf("installing %s: %v: %s", dest, err, strings.TrimSpace(string(out)))
			}
			if out, err := exec.Command("chown", "-h", "0:0", "--", dest).CombinedOutput(); err != nil {
				return fmt.Errorf("chown %s: %v: %s", dest, err, strings.TrimSpace(string(out)))
			}
			installed = append(installed, dest)
			return nil
		})
		if err != nil {
			return
		}
	}
	return
}

func (a app) buildOnLFS(r *forge.Ref, info *forge.Repo, rel *forge.Release) error {
	c := a.ForgeClient()
	dry := a.Dry()
	// a system recipe (target = "system") installs into /usr, /etc and /var
	// as a system package (lpm sys); lpm sys adopt records what is installed
	system, adopt := false, a.Opts.Bool("adopt")
	if r.Host == "recipe" {
		rec, err := a.loadRecipe(r)
		if err != nil {
			return err
		}
		system = rec.Target == "system"
	}
	if adopt && !system {
		return fmt.Errorf("%s is not a system recipe (target = \"system\"): only those are adopted", r.Key())
	}
	switch {
	case dry:
	case system && os.Geteuid() != 0 && os.Getenv("LPM_SYS_ROOT") == "": // LPM_SYS_ROOT: a private root (tests)
		return errors.New("a system recipe installs into /usr: run it as root (sudo lpm sys install …); the build itself runs as you")
	case !system && os.Geteuid() != 0 && os.Getenv("LPM_OPT_ROOT") == "": // LPM_OPT_ROOT: a private /opt (tests)
		return errors.New("lpm build --native installs into /opt on Linux From Scratch: run it as root (sudo lpm build --native …); the build itself runs as you")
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
	bu := build.Invoker()
	if os.Geteuid() == 0 && !bu.Drop && !dry {
		ui.Warn("the build runs as root: no sudo, doas or pkexec user to run it as (only the install needs root)")
	}
	// 1. sources
	// Builds run side by side: each holds a lock for its build tree (and below
	// one for its /opt name) and takes lpm's state lock only to install.
	id := strings.NewReplacer("/", "-", ":", "-", "@", "-").Replace(r.Key())
	if !dry {
		if err := checkBuildRoot(); err != nil {
			return err
		}
		l, err := a.buildLock("build-"+id, r.Key())
		if err != nil {
			return err
		}
		defer l.Release()
	}
	work := filepath.Join(cli.BuildRoot, id)
	if dry {
		// the sources are unpacked to show the build system; a dry run leaves
		// no build tree (and no build root) behind
		tmp, err := os.MkdirTemp("", "lpm-dry-"+id+"-")
		if err != nil {
			return err
		}
		work = tmp
	}
	srcDir := filepath.Join(work, "src")
	os.RemoveAll(work)
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	cleanup := func() {
		if dry || !a.Opts.Bool("keep-build") {
			os.RemoveAll(work)
		}
	}
	needGit, archived := false, ""
	verifiedHow = ""
	switch r.Host {
	case "dir":
		verifiedHow = "a local directory (" + r.URL + "), not verified"
		os.MkdirAll(srcDir, 0o755)
		if out, err := exec.Command("cp", "-a", r.URL+"/.", srcDir).CombinedOutput(); err != nil {
			return fmt.Errorf("copying %s: %v: %s", r.URL, err, out)
		}
	case "git":
		needGit = true
	case "gentoo":
		if err := a.gentooSources(r, work, srcDir); err != nil {
			return err
		}
		verifiedHow = "distfiles checked against Gentoo's Manifest (BLAKE2B/SHA512)"
	case "recipe":
		if err := a.recipeSources(r, work, srcDir); err != nil {
			return err
		}
	default:
		tgz := filepath.Join(a.Cfg.Paths.BuildDir(), id+"-"+strings.ReplaceAll(ref, "/", "_")+".tar.gz")
		ui.Info("downloading %s %s", r.Key(), ref)
		if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{r.Tarball(ref)}, tgz, fetch.Opts{Label: r.Key()}); err != nil {
			return err
		}
		how, err := a.verifyForgeArchive(r, ref, tgz)
		if err != nil {
			os.Remove(tgz)
			return err
		}
		if err := cli.UnpackAsset(tgz, "src.tar.gz", srcDir, r.Repo); err != nil {
			return err
		}
		verifiedHow = how
		if _, err := os.Stat(filepath.Join(srcDir, ".gitmodules")); err == nil {
			// the clone must have the checked archive's files as they are;
			// the submodules are what the clone adds (not checked)
			ui.Info("the project uses git submodules; cloning instead of using the archive")
			archived = srcDir + ".archive"
			os.RemoveAll(archived)
			if err := os.Rename(srcDir, archived); err != nil {
				return err
			}
			defer os.RemoveAll(archived)
			needGit = true
		}
	}
	if needGit {
		if _, err := exec.LookPath("git"); err != nil {
			return errors.New("this build needs git, which is not installed")
		}
		args := []string{"clone", "--depth", "1", "--recursive", "--shallow-submodules"}
		if ref != "" {
			args = append(args, "--branch", ref)
		}
		cmd := exec.Command("git", append(args, r.CloneURL(), srcDir)...)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("git clone failed: %v", err)
		}
		clone := "git clone of " + cmp.Or(ref, "the default branch") + " from " + r.CloneURL() + " over HTTPS"
		if out, err := exec.Command("git", "-C", srcDir, "rev-parse", "HEAD").Output(); err == nil {
			clone += " (commit " + strings.TrimSpace(string(out)) + ")"
		}
		if archived != "" {
			if diff := treeDiffers(archived, srcDir); diff != "" {
				if !a.Opts.Bool("unverified") {
					return fmt.Errorf("the clone of %s differs from its checked archive (%s): not built (--unverified builds it anyway)", ref, diff)
				}
				ui.Warn("the clone of %s differs from its checked archive (%s); building it anyway (--unverified)", ref, diff)
				verifiedHow = clone + "; differs from the checked archive (" + diff + "), --unverified"
			} else {
				verifiedHow += "; the " + clone + " has the archive's files as they are, its submodules are not checked"
			}
		} else {
			verifiedHow = clone + "; not signature-checked"
		}
	}
	// 2. detect
	userOverride := build.UserOverridePath(a.Cfg.Paths.Config, r.Key())
	ov, err := build.LoadOverride(filepath.Join(srcDir, build.TreeOverrideFile), userOverride)
	if err != nil {
		return err
	}
	plan, err := ov.Plan(srcDir)
	if err != nil {
		return fmt.Errorf("%w\n(an override file can name the build system or the steps: %s)", err, userOverride)
	}
	if info != nil && info.MainLanguage() != "" {
		plan.Language = info.MainLanguage()
	}
	name, err := cli.NativePackageName(r, ov)
	if err != nil {
		return err
	}
	// a system package is named by its recipe (wpa_supplicant: the Debian
	// rules NativePackageName follows would make it wpa-supplicant, another
	// package than the one installed or adopted)
	if system && r.Host == "recipe" && sysstore.ValidName(r.Repo) && (ov == nil || ov.Package == "") {
		name = r.Repo
	}
	if !optstore.ValidName(name) {
		return fmt.Errorf("%q cannot be a name in /opt; set package = \"…\" in %s", name, userOverride)
	}
	ver := optVersion(version)
	if !dry {
		lock, what := "opt-"+name, "/opt/"+name
		if system {
			lock, what = "sys-"+name, "system package "+name
		}
		nl, err := a.buildLock(lock, what)
		if err != nil {
			cleanup()
			return err
		}
		defer nl.Release()
	}
	l := a.OptLayout()
	prefix := filepath.Join(l.Opt, name, ver)
	rebuild := false
	if system {
		prefix = "/usr"
		s := a.sysStore()
		if adopt && s.Installed(name) && !a.Opts.Bool("again") {
			cleanup()
			return fmt.Errorf("%s is a system package already: nothing to adopt (lpm sys info %s; --again builds and records it again)", name, name)
		}
		if pk, err := s.Load(name); err == nil && pk.Version == ver && !adopt && !a.Opts.Bool("rebuild") {
			cleanup()
			return fmt.Errorf("%s %s is installed already (--rebuild builds and installs it again)", name, ver)
		}
	} else if _, err := os.Lstat(prefix); err == nil {
		if !a.Opts.Bool("rebuild") {
			cleanup()
			return fmt.Errorf("%s is already installed (lpm opt switch %s %s makes it current; --rebuild builds it again and replaces it)", prefix, name, ver)
		}
		rebuild = true
	}
	// a system package's libraries go to /usr/lib (meson and CMake may pick
	// lib64); checked before the build, not after it
	if system && !adopt {
		if bad := libdirMissing(plan.Steps + "\n" + ov.Install); len(bad) > 0 {
			cleanup()
			where := userOverride
			if r.Host == "recipe" {
				if rec, err := a.findRecipe(r.Repo); err == nil {
					where = filepath.Join(rec.Dir, "build.toml")
				}
			}
			return fmt.Errorf("the steps leave the library directory to the build tool, which may pick /usr/lib64; a system package's libraries go to /usr/lib. "+
				"Name it (meson setup --libdir=lib, cmake -D CMAKE_INSTALL_LIBDIR=lib) in %s:\n  %s",
				where, strings.Join(bad, "\n  "))
		}
	}
	pcPath, libPath := lfsSearchPaths()
	tools := plan.Tools
	if ov.Steps != "" && ov.System == "" {
		// explicit steps without a system: the detected build system's tools
		// (node for a package.json, cargo for a Cargo.toml…) may not be used
		// at all; require the basics and what the override lists in tools
		tools = append([]string{"cc", "make", "pkgconf"}, ov.Tools...)
	}
	missing := missingTools(tools, filepath.Join(srcDir, ov.Subdir))
	missingPC := missingPkgConfig(plan.PkgConfig, pcPath)
	if !ui.Quiet {
		fmt.Printf("%s %s %s\n", ui.Bold(r.Key()), ui.Green(version), ui.Dim("(native build on Linux From Scratch)"))
		if info != nil && info.Description != "" {
			fmt.Printf("  %s\n", info.Description)
		}
		fmt.Printf("  language      %s\n", plan.Language)
		fmt.Printf("  build system  %s\n", plan.System)
		for _, f := range ov.Files {
			fmt.Printf("  override      %s\n", f)
		}
		if len(plan.PkgConfig) > 0 {
			fmt.Printf("  pkg-config    %s\n", strings.Join(plan.PkgConfig, " "))
		}
		switch {
		case adopt:
			fmt.Printf("  adopts        the installed files of %s %s as a system package (nothing on the system changes)\n", name, ver)
		case system:
			fmt.Printf("  installs to   /usr, /etc, /var (system package %s %s; lpm sys undo goes back)\n", name, ver)
		default:
			fmt.Printf("  installs to   %s (linked into /usr/local)\n", prefix)
		}
		if bu.Drop {
			fmt.Printf("  builds as     %s\n", bu.Name)
		}
	}
	if len(missing) > 0 {
		cleanup()
		return fmt.Errorf("missing build tools: %s\n(install them first; on LFS they come from BLFS)", strings.Join(missing, ", "))
	}
	if len(missingPC) > 0 {
		ui.Warn("pkg-config cannot find %s; the build may fail (detection can also name optional modules)", strings.Join(missingPC, ", "))
	}
	if dry {
		cleanup()
		return nil
	}
	question := "Build and install into " + prefix + "?"
	switch {
	case adopt:
		question = "Build " + name + " " + ver + " and adopt what of it is installed?"
	case system:
		question = "Build " + name + " " + ver + " and install it into the system (the changes are shown first)?"
	}
	if !ui.Confirm(question) {
		cleanup()
		return &cli.ExitError{Code: 1}
	}
	// 3. build
	stage := filepath.Join(work, "stage")
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return err
	}
	if bu.Drop {
		if out, err := exec.Command("chown", "-R", fmt.Sprintf("%d:%d", bu.UID, bu.GID), "--", work).CombinedOutput(); err != nil {
			return fmt.Errorf("chown %s: %v: %s", work, err, out)
		}
	}
	jobs := a.BuildJobs()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + bu.Home, "USER=" + bu.Name, "LOGNAME=" + bu.Name,
		"TERM=" + os.Getenv("TERM"), "LANG=" + cmp.Or(os.Getenv("LANG"), "C.UTF-8"),
		"PREFIX=" + prefix, "DESTDIR=" + stage, "LPM_LIBDIR=lib",
		// the BLFS book's Xorg variables (set on its "Xorg build environment" page)
		"XORG_PREFIX=" + prefix, "XORG_CONFIG=" + xorgConfig(prefix),
		fmt.Sprintf("JOBS=%d", jobs), fmt.Sprintf("MAKEFLAGS=-j%d", jobs),
		fmt.Sprintf("CMAKE_BUILD_PARALLEL_LEVEL=%d", jobs),
		"GOTOOLCHAIN=local", "PIP_DISABLE_PIP_VERSION_CHECK=1", "PYTHONDONTWRITEBYTECODE=1",
		// every build goes into a new /opt/NAME/VERSION: pip must not uninstall the version in
		// use (it finds it through /usr/local and fails on the read-only /opt tree)
		"PIP_IGNORE_INSTALLED=1"}
	if pcPath != "" {
		env = append(env, "PKG_CONFIG_PATH="+pcPath)
	}
	if libPath != "" {
		env = append(env, "LIBRARY_PATH="+libPath)
	}
	// data other /opt packages link into /usr/local/share (gettext ITS rules, GObject
	// introspection .gir files, …): tools like msgfmt only search it when XDG_DATA_DIRS
	// names it (gettext 1.0 has no such default)
	env = append(env, "XDG_DATA_DIRS="+lfsDataDirs())
	if system && ov.Install != "" {
		// the install steps install over / in the overlay: a DESTDIR the build
		// recorded (bc's configure writes it into its Makefile) would send the
		// install past the overlay, into the staging tree
		env = slices.DeleteFunc(env, func(e string) bool { return strings.HasPrefix(e, "DESTDIR=") })
	}
	env = append(env, ov.Environ()...)
	ui.Info("building %s with %s", r.Key(), plan.System)
	start := time.Now()
	script := "set -e\n" + plan.Steps // plan includes the override's pre and post
	cwdFile := filepath.Join(work, "cwd-build")
	if system && ov.Install != "" {
		// the install steps start where the build ended (cd build …)
		script = "trap 'pwd > " + cwdFile + "' EXIT\n" + script
	}
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.Dir = filepath.Join(srcDir, ov.Subdir)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, os.Stdout, os.Stderr
	if bu.Drop {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: bu.UID, Gid: bu.GID}}
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("build failed (%v); the tree is kept at %s for inspection\n(extra steps or environment go in %s, see `lpm help build`)", err, srcDir, userOverride)
	}
	if system && ov.Install != "" {
		// 3b. the install steps, as root over an overlay of / (they install
		// with absolute paths, as the books' instructions do)
		if os.Geteuid() != 0 {
			return errors.New("install steps run as root in a private namespace: run lpm as root")
		}
		from := filepath.Join(srcDir, ov.Subdir)
		if b, err := os.ReadFile(cwdFile); err == nil && strings.TrimSpace(string(b)) != "" {
			from = strings.TrimSpace(string(b))
		}
		rootEnv := []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin", "HOME=/root", "USER=root", "LOGNAME=root",
			"TERM=" + cmp.Or(os.Getenv("TERM"), "dumb"), "LANG=" + cmp.Or(os.Getenv("LANG"), "C.UTF-8"), "PREFIX=/usr",
			"XORG_PREFIX=/usr", "XORG_CONFIG=" + xorgConfig("/usr"),
			fmt.Sprintf("MAKEFLAGS=-j%d", jobs), fmt.Sprintf("JOBS=%d", jobs)}
		rootEnv = append(rootEnv, ov.Environ()...)
		// the documentation no other package has is not there for them: what
		// they make of it shows (a man page link made only when missing)
		hide, err := a.sysStore().Hideable(name, sysstore.DocDirs)
		if err != nil {
			return err
		}
		upper, err := runInOverlay(work, from, []overlayStep{{Label: "install", Root: true, Cmd: ov.Install}}, bu, nil, rootEnv, hide)
		if err != nil {
			return fmt.Errorf("the install steps failed (%v); nothing was installed (tree kept at %s)", err, work)
		}
		deleted, err := systemUpper(upper, work)
		for _, d := range deleted {
			ui.Warn("the install steps deleted %s; lpm leaves it", d)
		}
		if err != nil {
			return fmt.Errorf("%w\n(nothing was installed; tree kept at %s)", err, work)
		}
		if fsx.NoFiles(upper) {
			return fmt.Errorf("the install steps installed nothing (tree kept at %s)", work)
		}
		if !hostRunsSystemd() {
			if dropped, err := dropSystemdFiles(upper); err != nil {
				return err
			} else if len(dropped) > 0 {
				ui.Info("left out %d systemd-only file(s) (this system does not run systemd): %s", len(dropped), strings.Join(dropped, ", "))
			}
		}
		if err := a.installSystemBuild(name, ver, r.Key(), upper, adopt); err != nil {
			return fmt.Errorf("%w\n(the build is kept at %s)", err, work)
		}
		if r.Host == "recipe" {
			a.autoDepends(r.Repo, true)
			a.autoPushRecipes()
		}
		cleanup()
		ui.Info("built %s %s in %s", r.Key(), version, time.Since(start).Round(time.Second))
		return nil
	}
	// 4. check what was installed
	staged := stage + prefix
	if !fsx.IsDir(staged) || fsx.NoFiles(staged) {
		return fmt.Errorf("the build installed nothing under %s (tree kept at %s)", prefix, srcDir)
	}
	if system {
		if lib64 := filepath.Join(stage, "usr", "lib64"); !adopt && fsx.IsDir(lib64) && !fsx.NoFiles(lib64) {
			return fmt.Errorf("the build installed into /usr/lib64; a system package's libraries go to /usr/lib: name the library directory "+
				"in the steps (meson --libdir=lib, cmake -D CMAKE_INSTALL_LIBDIR=lib, configure --libdir=/usr/lib)\n(tree kept at %s)", srcDir)
		}
		if !hostRunsSystemd() {
			if dropped, err := dropSystemdFiles(stage); err != nil {
				return err
			} else if len(dropped) > 0 {
				ui.Info("left out %d systemd-only file(s) (this system does not run systemd): %s", len(dropped), strings.Join(dropped, ", "))
			}
		}
		// runtime and temporary directories (sudo makes /run/sudo): made at run
		// time, not the package's; the overlay install leaves them out the same way
		for _, d := range []string{"run", "tmp", "var/run", "var/tmp", "var/lock"} {
			if p := filepath.Join(stage, d); fsx.IsDir(p) {
				os.RemoveAll(p)
				ui.Info("left out /%s (made at run time)", d)
			}
		}
		if err := a.installSystemBuild(name, ver, r.Key(), stage, adopt); err != nil {
			return fmt.Errorf("%w\n(the build is kept at %s)", err, work)
		}
		if r.Host == "recipe" {
			a.autoDepends(r.Repo, true)
			a.autoPushRecipes()
		}
		cleanup()
		ui.Info("built %s %s in %s", r.Key(), version, time.Since(start).Round(time.Second))
		return nil
	}
	if !hostRunsSystemd() {
		dropped, err := dropSystemdFiles(stage)
		if err != nil {
			return err
		}
		if len(dropped) > 0 {
			ui.Info("left out %d systemd-only file(s) (this system does not run systemd): %s", len(dropped), strings.Join(dropped, ", "))
		}
	}
	stray, err := strayFiles(stage, prefix)
	if err != nil {
		return err
	}
	if len(stray) > 0 {
		if len(stray) > 10 {
			stray = append(stray[:10], fmt.Sprintf("… and %d more", len(stray)-10))
		}
		return fmt.Errorf("the build installed files outside %s, /etc and /var (it may ignore PREFIX; fix the steps in %s):\n  %s\n(tree kept at %s)",
			prefix, userOverride, strings.Join(stray, "\n  "), srcDir)
	}
	// libraries in lib64 would install fine but never be linked into
	// /usr/local/lib (optlink links PREFIX/lib): stop with the fix instead
	if fi, err := os.Stat(filepath.Join(staged, "lib64")); err == nil && fi.IsDir() {
		return fmt.Errorf("the build installed into %s/lib64, which optlink does not link: pass the library directory "+
			"in the steps (meson --libdir=lib, cmake -DCMAKE_INSTALL_LIBDIR=lib, configure --libdir=$PREFIX/lib; $LPM_LIBDIR is \"lib\")\n(tree kept at %s)",
			prefix, srcDir)
	}
	infoText := fmt.Sprintf("built by lpm build --native on %s\norigin   %s\nref      %s\nsystem   %s\nbuilt as %s\n",
		time.Now().Format(time.RFC3339), r.Key(), version, plan.System, bu.Name)
	for _, f := range ov.Files {
		infoText += "override " + f + "\n"
	}
	if verifiedHow != "" {
		infoText += "verified " + verifiedHow + "\n"
	}
	if err := os.WriteFile(filepath.Join(staged, "BUILD-INFO"), []byte(infoText), 0o644); err != nil {
		return err
	}
	// 5. install into /opt, holding the state lock (other builds wait here
	// for seconds, not for this build)
	release, err := a.LockState()
	if err != nil {
		return fmt.Errorf("%w\n(the build is kept at %s)", err, work)
	}
	defer release()
	if _, err := os.Lstat(prefix); err != nil && rebuild {
		rebuild = false // removed while it was building
	}
	if rebuild {
		res, err := l.Reinstall(name, ver, staged, bu.Drop)
		if err != nil {
			return fmt.Errorf("%w\n(tree kept at %s)", err, work)
		}
		if res != nil {
			reportLink(name, res)
		} else {
			ui.Info("%s: replaced %s (not the current version: nothing to link)", name, prefix)
		}
	} else {
		res, err := l.Install(name, ver, staged, bu.Drop)
		if err != nil {
			return fmt.Errorf("%w\n(tree kept at %s)", err, work)
		}
		reportLink(name, res)
	}
	installed, kept, err := installSystemFiles(stage)
	for _, f := range installed {
		ui.Info("installed %s", f)
	}
	for _, f := range kept {
		ui.Info("kept existing %s (the build's version: %s%s)", f, stage, f)
	}
	if err != nil {
		return err
	}
	release()
	if len(kept) == 0 {
		cleanup()
	}
	ui.Info("built %s %s in %s → %s", r.Key(), version, time.Since(start).Round(time.Second), prefix)
	brokenByInstall = warnMissingLibs(l)
	if r.Host == "recipe" {
		a.autoDepends(r.Repo, false)
		a.autoPushRecipes()
	}
	return nil
}

// buildLock takes the lock locks/NAME.lock without waiting: the same build
// (or two builds of one /opt package) twice at a time fails at once instead.
func (a app) buildLock(name, what string) (*db.Lock, error) {
	l, err := db.TryAcquire(filepath.Join(a.Cfg.Paths.Data, "locks", name+".lock"), "lpm build "+what)
	if errors.Is(err, db.ErrLocked) {
		return nil, fmt.Errorf("%s is already being built: %v", what, err)
	}
	return l, err
}

// checkBuildRoot refuses a build root root did not make: a user who created
// /var/tmp/lpm-build (world-writable /var/tmp) could change a build tree
// between the build and root copying it into /opt.
func checkBuildRoot() error {
	if os.Geteuid() != 0 {
		return nil
	}
	if err := os.MkdirAll(cli.BuildRoot, 0o755); err != nil {
		return err
	}
	fi, err := os.Lstat(cli.BuildRoot)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || !ok || st.Uid != 0 || fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s must be a directory owned by root and writable only by root (%s): another user could change what is installed; remove it and build again", cli.BuildRoot, fi.Mode())
	}
	return nil
}
