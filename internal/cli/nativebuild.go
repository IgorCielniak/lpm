package cli

import (
	"debug/elf"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/build"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/db"
	"github.com/IgorCielniak/lpm/internal/debpkg"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/native"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// Native builds (lpm build --native) compile a project in a store of the
// host's own distribution and release, so the result links against exactly
// the libraries the host has, then package it for the host's package manager
// (a .deb on apt systems) and install it there. Build tools stay in the
// store; only the built files and their runtime dependencies reach /usr.

// hostOSRelease is the host's os-release; LPM_OS_RELEASE points at another
// file (tests).
func hostOSRelease() native.OSRelease {
	if p := os.Getenv("LPM_OS_RELEASE"); p != "" {
		return native.ReadOSReleaseFile(p)
	}
	return native.ReadOSRelease("")
}

// matchHostSource returns the source whose distribution and release are the
// host's: flavor equal to the os-release ID and suite equal to its codename
// (or VERSION_ID), or a pocket of it (resolute-updates). Enabled sources win.
func matchHostSource(srcs []*config.Source, osr native.OSRelease) *config.Source {
	if osr.ID == "" {
		return nil
	}
	suiteOK := func(s string) bool {
		for _, want := range []string{osr.Codename, osr.VersionID} {
			if want != "" && (s == want || strings.HasPrefix(s, want+"-")) {
				return true
			}
		}
		return false
	}
	var disabled *config.Source
	for _, s := range srcs {
		if s.Flavor != osr.ID || !suiteOK(s.Suite) {
			continue
		}
		if s.Enabled {
			return s
		}
		if disabled == nil {
			disabled = s
		}
	}
	return disabled
}

// nativeBuildSource picks the build store for a native build.
func (a *App) nativeBuildSource() (*config.Source, error) {
	osr := hostOSRelease()
	src := matchHostSource(a.Cfg.Sources, osr)
	release := strings.TrimSpace(osr.ID + " " + firstNonEmpty(osr.Codename, osr.VersionID))
	if src == nil {
		return nil, fmt.Errorf("no source matches this host (%s); add one for the same distribution and release, e.g.\n"+
			"  lpm source add %s --backend deb --flavor %s --url <mirror> --suite %s --components main,universe",
			release, osr.ID, osr.ID, firstNonEmpty(osr.Codename, osr.VersionID))
	}
	if !src.Enabled {
		return nil, fmt.Errorf("the %s source matches this host (%s) but is disabled; enable it with `lpm source enable %s`", src.Name, release, src.Name)
	}
	if in := a.Opts.Value("in"); in != "" && in != src.Name {
		return nil, fmt.Errorf("--native builds in the store matching the host (%s), not %s: binaries from another distribution or release would not fit the host's libraries", src.Name, in)
	}
	return src, nil
}

func firstNonEmpty(l ...string) string {
	for _, s := range l {
		if s != "" {
			return s
		}
	}
	return ""
}

// nativePackageName is the package name of a native build: the override's
// package key, else the repository name made valid.
func nativePackageName(r *forge.Ref, ov *build.Override) (string, error) {
	if ov != nil && ov.Package != "" {
		if !debpkg.ValidName(ov.Package) {
			return "", fmt.Errorf("override: package %q is not a valid package name", ov.Package)
		}
		return ov.Package, nil
	}
	name := r.Repo
	if name == "" {
		name = filepath.Base(r.URL)
	}
	return debpkg.SanitizeName(strings.TrimSuffix(name, ".git")), nil
}

// checkNativeTarget fails early when the host cannot take the package, and
// refuses to replace a package of the same name lpm did not build.
func (a *App) checkNativeTarget(name string) error {
	if a.Opts.Bool("no-install") {
		return nil
	}
	d := a.Native()
	if d.Manager == nil {
		return errors.New("no native package manager found; use --no-install to only write the package")
	}
	if d.Manager.Family != "deb" {
		return fmt.Errorf("native builds make .deb packages; this host uses %s (use --no-install to only write the package)", d.Manager.Name)
	}
	rec := a.Global.Native[name]
	if (rec == nil || rec.Build == nil) && d.Manager.IsInstalled(name) {
		return fmt.Errorf("%s is already installed from %s; remove it first or choose another name with `package = \"…\"` in the override", name, d.Manager.Name)
	}
	if d.Manager.Has(name) {
		ui.Warn("%s also has a package named %s; its upgrades may replace this build when its version is newer", d.Manager.Name, name)
	}
	return nil
}

// elfNeeds lists the shared libraries the ELF files under dir ask for,
// minus those the tree ships itself.
func elfNeeds(dir string) (needed []string, err error) {
	want := map[string]bool{}
	own := map[string]bool{}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		own[d.Name()] = true
		if !d.Type().IsRegular() {
			return nil
		}
		f, err := elf.Open(p)
		if err != nil {
			return nil // not ELF
		}
		defer f.Close()
		libs, _ := f.ImportedLibraries()
		for _, l := range libs {
			want[l] = true
		}
		return nil
	})
	for l := range want {
		if !own[l] {
			needed = append(needed, l)
		}
	}
	sort.Strings(needed)
	return needed, err
}

// libOwners maps library sonames to the store packages that ship them in a
// linker directory.
func libOwners(st *store.Store) map[string]string {
	m := map[string]string{}
	for _, n := range st.Names() {
		for _, f := range st.State.Packages[n].Files {
			f = strings.TrimPrefix(f, "/")
			dir, base := path.Split(f)
			if !strings.Contains(base, ".so") || !strings.Contains(dir, "lib") {
				continue
			}
			if _, ok := m[base]; !ok {
				m[base] = n
			}
		}
	}
	return m
}

// nativeDepends turns the libraries the built files link against into
// package names of the build store, which are the host's own names.
func nativeDepends(st *store.Store, stage string, extra []string) (deps, unresolved []string, err error) {
	needed, err := elfNeeds(stage)
	if err != nil {
		return nil, nil, err
	}
	if err := st.LoadDetails(); err != nil { // file lists are loaded lazily
		return nil, nil, err
	}
	owners := libOwners(st)
	set := map[string]bool{}
	for _, so := range needed {
		if p, ok := owners[so]; ok {
			set[p] = true
		} else {
			unresolved = append(unresolved, so)
		}
	}
	for _, e := range extra {
		if e = strings.TrimSpace(e); e != "" {
			set[e] = true
		}
	}
	for p := range set {
		deps = append(deps, p)
	}
	sort.Strings(deps)
	return deps, unresolved, nil
}

// installNativeBuild packages the staged tree and installs it with the host's
// package manager (or only writes the package with --no-install).
func (a *App) installNativeBuild(st *store.Store, r *forge.Ref, info *forge.Repo, ref, name string, ov *build.Override, stage string) error {
	deps, unresolved, err := nativeDepends(st, stage, ov.Depends)
	if err != nil {
		return err
	}
	if len(unresolved) > 0 {
		ui.Warn("no package in the %s store ships %s; add the right package with `depends = [...]` in the override", st.Src.Name, strings.Join(unresolved, ", "))
	}
	c := debpkg.Control{Package: name, Version: debpkg.Version(ref, time.Now()), Arch: debpkg.Arch(),
		Summary: "built from source by lpm (" + r.Key() + ")", Depends: deps}
	if info != nil && info.Description != "" {
		c.Summary = info.Description
	}
	c.Homepage = forgeHomepage(r)
	c.Long = []string{"Built from source by lpm from " + r.Key() + " " + ref + " in the " + st.Src.Name + " store."}
	out := filepath.Join(a.Cfg.Paths.Cache, "native", c.FileName())
	res, err := debpkg.Build(stage, c, out)
	if err != nil {
		return fmt.Errorf("packaging: %w", err)
	}
	if !ui.Quiet {
		fmt.Printf("  package       %s %s (%d files, %d KiB)\n", name, c.Version, len(res.Files), res.SizeKiB)
		if len(deps) > 0 {
			fmt.Printf("  depends       %s\n", strings.Join(deps, ", "))
		}
		switch n := len(res.Conffiles); {
		case n > 0 && n <= 4:
			fmt.Printf("  conffiles     %s\n", strings.Join(res.Conffiles, " "))
		case n > 4:
			fmt.Printf("  conffiles     %d files under /etc (kept on upgrades when you edit them)\n", n)
		}
	}
	if a.Opts.Bool("no-install") {
		fmt.Println(out)
		return nil
	}
	runner, err := a.nativeRunner()
	if err != nil {
		return err
	}
	runner.Yes = true
	ui.Info("installing %s with %s", filepath.Base(out), runner.M.Name)
	pkgPath, cleanup, err := readableCopy(out)
	if err != nil {
		return err
	}
	err = runner.Run("install", pkgPath)
	cleanup()
	if err != nil {
		return fmt.Errorf("%w\n(the package is kept at %s)", err, out)
	}
	a.Global.Native[name] = &db.NativeRecord{Name: name, Manager: runner.M.Name, Requested: r.Key(), Time: time.Now(),
		Build: &db.NativeBuild{Origin: r.Key(), Ref: ref, Version: c.Version, Store: st.Src.Name}}
	a.noteNative("install", []string{name})
	if res.Systemd {
		ui.Info("%s ships systemd units; enabling them is up to you (systemctl enable …)", name)
	}
	return a.saveGlobal()
}

// readableCopy returns a path to the package that every user can read. apt
// downloads local packages as the unprivileged _apt user and falls back to
// doing it as root (with a warning) when it cannot reach the file, which is
// the case under a private home directory such as ~/.cache. When needed the
// package is copied into a fresh world-readable directory; cleanup removes it.
func readableCopy(pkg string) (string, func(), error) {
	if worldReadable(pkg) {
		return pkg, func() {}, nil
	}
	for _, base := range []string{os.TempDir(), "/tmp", "/var/tmp"} {
		if !worldReadable(base) {
			continue
		}
		dir, err := os.MkdirTemp(base, "lpm-native-")
		if err != nil {
			continue
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			os.RemoveAll(dir)
			continue
		}
		dst := filepath.Join(dir, filepath.Base(pkg))
		err = copyFile(pkg, dst)
		if err == nil {
			err = os.Chmod(dst, 0o644) // umask may have masked bits off
		}
		if err != nil {
			os.RemoveAll(dir)
			return "", nil, err
		}
		return dst, func() { os.RemoveAll(dir) }, nil
	}
	return pkg, func() {}, nil // nothing better: apt still installs it, as root
}

// worldReadable reports whether any user can reach path: every directory
// above it searchable by others, and path itself readable (or, for a
// directory, searchable) by others.
func worldReadable(p string) bool {
	abs, err := filepath.Abs(p)
	if err != nil {
		return false
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return false
	}
	want := fs.FileMode(0o004)
	if fi.IsDir() {
		want = 0o001
	}
	if fi.Mode().Perm()&want == 0 {
		return false
	}
	for d := filepath.Dir(abs); ; d = filepath.Dir(d) {
		di, err := os.Stat(d)
		if err != nil || di.Mode().Perm()&0o001 == 0 {
			return false
		}
		if d == filepath.Dir(d) {
			return true
		}
	}
}

// upgradeNativeBuilds reports (or, with rebuild, rebuilds) native builds
// whose upstream has a newer release or commit.
func (a *App) upgradeNativeBuilds(rebuild bool) {
	c := a.forgeClient()
	for _, n := range sortedKeys(a.Global.Native) {
		rec := a.Global.Native[n]
		if rec.Build == nil {
			continue
		}
		r, ok := forge.Parse(rec.Build.Origin)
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
		if latest == "" || latest == rec.Build.Ref {
			continue
		}
		if _, held := a.Global.Holds["native:"+n]; held {
			ui.Info("%s: held at %s", n, rec.Build.Ref)
			continue
		}
		if !rebuild {
			ui.Info("%s (native build): %s → %s available (run `lpm upgrade --builds` or `lpm build %s --native`)", n, rec.Build.Ref, latest, rec.Build.Origin)
			continue
		}
		a.Opts.Bools["build"] = true
		a.Opts.Bools["native"] = true
		if err := a.installForge(r); err != nil {
			ui.Error("%s: %v", n, err)
		}
	}
}

// forgeHomepage is the web page of a forge repository ("" for git URLs and
// directories).
func forgeHomepage(r *forge.Ref) string {
	host := map[string]string{"github": "github.com", "gitlab": "gitlab.com", "codeberg": "codeberg.org"}[r.Host]
	if host == "" {
		return ""
	}
	return "https://" + host + "/" + r.Owner + "/" + r.Repo
}

func (a *App) hasNativeBuilds() bool {
	for _, rec := range a.Global.Native {
		if rec.Build != nil {
			return true
		}
	}
	return false
}
