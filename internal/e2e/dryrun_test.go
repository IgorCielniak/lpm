package e2e

import (
	"crypto/md5"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// dryRunCases names every command (or "command subcommand") that declares a
// dry run (lpm __dry), with the test that runs it with -n against a real
// state. TestDryRunRegistry fails for a declared dry run missing here, so a
// new one cannot go untested.
var dryRunCases = map[string]string{
	"install": "TestDryRunStore", "remove": "TestDryRunStore", "upgrade": "TestDryRunStore",
	"reinstall": "TestDryRunStore", "undo": "TestDryRunStore", "gc": "TestDryRunStore",
	"restore": "TestDryRunStore", "dedupe": "TestDryRunStore", "autoremove": "TestDryRunStore",
	"rollback": "TestDryRunStore", "repair": "TestDryRunStore", "downgrade": "TestDryRunStore",
	"opt link": "TestDryRunOpt", "opt unlink": "TestDryRunOpt", "opt switch": "TestDryRunOpt",
	"opt remove": "TestDryRunOpt", "opt rm": "TestDryRunOpt", "opt clean": "TestDryRunOpt", "opt adopt": "TestDryRunOpt",
	"snapshots boot": "TestDryRunOpt", "snapshots delete": "TestDryRunOpt", "snapshots rm": "TestDryRunOpt",
	"snapshots prune": "TestDryRunOpt",
	"recipes bump":    "TestDryRunRecipes", "recipes new": "TestDryRunRecipes", "recipes audit": "TestDryRunRecipes",
	"build": "TestDryRunRecipes", "blfs install": "TestDryRunRecipes",
	"kernel install": "TestDryRunKernel", "kernel upgrade": "TestDryRunKernel", "kernel remove": "TestDryRunKernel",
	"kernel default": "TestDryRunKernel", "kernel try": "TestDryRunKernel", "kernel clean": "TestDryRunKernel",
	"kernel grub": "TestDryRunKernel",
	"sys install": "TestDryRunSys", "sys adopt": "TestDryRunSys", "sys remove": "TestDryRunSys", "sys rm": "TestDryRunSys",
	"sys undo": "TestDryRunSys", "sys triggers": "TestSysTriggers", "sys site": "TestSysSite", "recipes depends": "TestAutoDepends", "recipes repo undo": "TestRecipesRepo",
}

// tree records every file below the roots (path → type, mode, size, content
// hash or link target), leaving out caches and lock files: a dry run may
// fill a cache and take lpm's lock, and must change nothing else.
func tree(t *testing.T, roots ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, root := range roots {
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			base := filepath.Base(p)
			if d.IsDir() && (rel == "cache" || base == ".cache" || base == "locks") {
				return filepath.SkipDir
			}
			if base == "lock" || strings.HasSuffix(base, ".lock") {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return nil
			}
			v := fmt.Sprintf("%s %o", fi.Mode().Type(), fi.Mode().Perm())
			switch {
			case fi.Mode()&fs.ModeSymlink != 0:
				l, _ := os.Readlink(p)
				v += " -> " + l
			case fi.Mode().IsRegular():
				b, _ := os.ReadFile(p)
				s := sha256.Sum256(b)
				v += fmt.Sprintf(" %d %s", fi.Size(), hex.EncodeToString(s[:8]))
			}
			out[p] = v
			return nil
		})
	}
	return out
}

func treeDiff(before, after map[string]string) []string {
	var d []string
	for p, v := range before {
		if w, ok := after[p]; !ok {
			d = append(d, "removed "+p)
		} else if w != v {
			d = append(d, "changed "+p+" ("+v+" → "+w+")")
		}
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			d = append(d, "added "+p)
		}
	}
	sort.Strings(d)
	return d
}

// dryCheck runs lpm with -n and fails the test when anything below roots
// changed, or when lpm refused the dry run. key names the dryRunCases entry
// it covers.
func (e *env) dryCheck(key string, roots []string, args ...string) string {
	e.t.Helper()
	if _, ok := dryRunCases[key]; !ok {
		e.t.Fatalf("dryCheck %q: not in dryRunCases", key)
	}
	before := tree(e.t, roots...)
	out, _ := e.try(append(args, "-n")...)
	if os.Getenv("LPM_TEST_SHOW_DRY") != "" {
		e.t.Logf("lpm %s -n:\n%s", strings.Join(args, " "), out)
	}
	if strings.Contains(out, "has no dry run") {
		e.t.Fatalf("lpm %s -n was refused:\n%s", strings.Join(args, " "), out)
	}
	if d := treeDiff(before, tree(e.t, roots...)); len(d) > 0 {
		e.t.Errorf("lpm %s -n changed things:\n  %s\noutput:\n%s", strings.Join(args, " "), strings.Join(d, "\n  "), out)
	}
	return out
}

// TestDryRunRegistry checks every command lpm has against what it declares
// (lpm __dry): one that refuses -n stops with an error and changes nothing,
// a read-only one changes nothing, and every declared dry run has a test in
// dryRunCases.
func TestDryRunRegistry(t *testing.T) {
	e := newEnv(t)
	e.run("list") // the first run creates lpm's directories; later runs must not change them
	roots := []string{e.Root}
	var refused, readOnly, dry int
	for _, line := range strings.Split(strings.TrimSpace(e.run("__dry")), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			t.Fatalf("lpm __dry: bad line %q", line)
		}
		name, sub, mode := f[0], f[1], f[2]
		args := []string{name}
		key := name
		switch sub {
		case "*":
			if mode != "depends on options" && len(e.subsOf(name)) > 0 {
				args = append(args, "zz-no-such-subcommand") // the default of a command with subcommands
			}
		case "":
		default:
			args, key = append(args, strings.Fields(sub)...), name+" "+sub
		}
		switch mode {
		case "refused":
			refused++
			before := tree(t, roots...)
			out, err := e.try(append(args, "-n")...)
			if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 2 || !strings.Contains(out, "has no dry run") {
				t.Errorf("lpm %s -n: want the dry-run refusal (exit 2), got %v:\n%s", strings.Join(args, " "), err, out)
			}
			if d := treeDiff(before, tree(t, roots...)); len(d) > 0 {
				t.Errorf("lpm %s -n (refused) changed things: %v", strings.Join(args, " "), d)
			}
		case "read-only":
			readOnly++
			if name == "__exec" || name == "__exec-root" || name == "shell" || name == "run" {
				continue
			}
			before := tree(t, roots...)
			out, _ := e.try(append(args, "-n")...)
			if d := treeDiff(before, tree(t, roots...)); len(d) > 0 {
				t.Errorf("lpm %s -n (read-only) changed things: %v\n%s", strings.Join(args, " "), d, out)
			}
		case "dry-run":
			dry++
			if sub == "*" && len(e.subsOf(name)) > 0 {
				continue // the default of a command whose subcommands are listed one by one
			}
			if _, ok := dryRunCases[key]; !ok {
				t.Errorf("lpm %s declares a dry run that no test runs (add it to dryRunCases)", key)
			}
		case "depends on options":
		default:
			t.Errorf("lpm __dry: unknown mode %q", mode)
		}
	}
	if refused == 0 || readOnly == 0 || dry == 0 {
		t.Fatalf("lpm __dry: %d refused, %d read-only, %d dry-run", refused, readOnly, dry)
	}
	// options decide for these
	for _, c := range [][]string{{"doctor", "--fix"}, {"generations", "x", "--convert"}, {"self-update"}, {"build", "./x", "--override"}, {"mirrors", "x", "--rank"}} {
		if out, _ := e.try(append(c, "-n")...); !strings.Contains(out, "has no dry run") {
			t.Errorf("lpm %s -n: want the refusal:\n%s", strings.Join(c, " "), out)
		}
	}
	for _, c := range [][]string{{"doctor"}, {"self-update", "--check", "--offline"}} {
		if out, _ := e.try(append(c, "-n")...); strings.Contains(out, "has no dry run") {
			t.Errorf("lpm %s -n was refused:\n%s", strings.Join(c, " "), out)
		}
	}
}

// subsOf lists the subcommands lpm __dry names for a command.
func (e *env) subsOf(name string) []string {
	var subs []string
	for _, line := range strings.Split(e.run("__dry"), "\n") {
		if f := strings.Split(line, "\t"); len(f) == 3 && f[0] == name && f[1] != "*" {
			subs = append(subs, f[1])
		}
	}
	return subs
}

// TestDryRunStore: the store commands with -n change no store, database or
// export, in the state where each would do something.
func TestDryRunStore(t *testing.T) {
	r := newAPKRepo(t, apkArch())
	r.Publish(helloPkg("1.0", "r0"), greetPkg("1.0-r0", "from greet 1"))
	e := setup(t, r)
	e.run("update", "fix")
	e.run("install", "-y", "fix:hello")
	lock := filepath.Join(e.Home, "lpm.lock")
	e.run("freeze", "-o", lock)
	r.Publish(helloPkg("2.0", "r0"), greetPkg("2.0-r0", "from greet 2"))
	e.run("update", "fix")
	roots := []string{e.Root}

	extra := apkPkg{Name: "extra", Version: "1.0-r0", Files: []file{{Name: "usr/"}, {Name: "usr/bin/"}, {Name: "usr/bin/extra", Body: []byte("#!/bin/sh\necho extra\n"), Mode: 0o755}}}
	r.Publish(extra)
	e.run("update", "fix")
	mustContain(t, e.dryCheck("install", roots, "install", "fix:extra"), "extra")
	mustContain(t, e.dryCheck("remove", roots, "remove", "fix:hello"), "remove")
	mustContain(t, e.dryCheck("upgrade", roots, "upgrade", "fix"), "1.0-r0 → 2.0-r0")
	mustContain(t, e.dryCheck("reinstall", roots, "reinstall", "fix:hello"), "reinstall hello")
	mustContain(t, e.dryCheck("repair", roots, "repair", "fix"), "re-extracting")
	e.dryCheck("dedupe", roots, "dedupe")
	mustContain(t, e.dryCheck("restore", roots, "restore", lock), "is installed")

	// after an upgrade: a generation to go back to, a history entry to undo, old files to collect
	e.run("upgrade", "-y", "fix")
	mustLack(t, e.dryCheck("rollback", roots, "rollback", "fix"), "error")
	mustLack(t, e.dryCheck("undo", roots, "undo"), "error")
	mustContain(t, e.dryCheck("gc", roots, "gc", "--keep", "1"), "would free")
	mustContain(t, e.dryCheck("downgrade", roots, "downgrade", "fix:hello", "--to", "1.0-r0"), "2.0-r0 → 1.0-r0")
	mustContain(t, e.dryCheck("restore", roots, "restore", lock), "1.0-r0") // now it would go back to 1.0
	e.run("mark", "fix:hello", "--dep")
	mustContain(t, e.dryCheck("autoremove", roots, "autoremove"), "hello")
}

// TestDryRunOpt: lpm opt and lpm snapshots with -n change nothing in /opt,
// /usr/local or the link records.
func TestDryRunOpt(t *testing.T) {
	e := newEnv(t)
	opt := filepath.Join(e.Root, "optroot")
	for _, v := range []string{"1.0", "2.0"} {
		d := filepath.Join(opt, "opt", "foo", v)
		os.MkdirAll(filepath.Join(d, "bin"), 0o755)
		os.WriteFile(filepath.Join(d, "bin", "foo"), []byte("#!/bin/sh\necho "+v+"\n"), 0o755)
		os.MkdirAll(filepath.Join(d, "share", "man", "man1"), 0o755)
		os.WriteFile(filepath.Join(d, "share", "man", "man1", "foo-"+v+".1"), []byte(v), 0o644)
	}
	e.run("opt", "switch", "foo", "1.0")
	roots := []string{e.Root}
	out := e.dryCheck("opt switch", roots, "opt", "switch", "foo", "2.0")
	mustContain(t, out, "would make 2.0 current")
	mustContain(t, out, "foo-2.0.1")
	e.dryCheck("opt link", roots, "opt", "link", "foo")
	mustContain(t, e.dryCheck("opt unlink", roots, "opt", "unlink", "foo"), "would remove")
	e.dryCheck("opt remove", roots, "opt", "remove", "foo", "2.0")
	e.dryCheck("opt rm", roots, "opt", "rm", "foo")
	e.dryCheck("opt clean", roots, "opt", "clean", "foo", "--keep", "0")
	mustContain(t, e.dryCheck("opt adopt", roots, "opt", "adopt", "foo", "--origin", "github:someone/foo"), "would record it")
	// no snapshot manager here (LPM_NOSNAP): the commands stop early, still changing nothing
	e.dryCheck("snapshots boot", roots, "snapshots", "boot", "lpm-2026-01-01_000000-x")
	e.dryCheck("snapshots delete", roots, "snapshots", "delete", "lpm-2026-01-01_000000-x")
	e.dryCheck("snapshots rm", roots, "snapshots", "rm", "lpm-2026-01-01_000000-x")
	e.dryCheck("snapshots prune", roots, "snapshots", "prune")
}

// TestDryRunRecipes: recipe changes, recipe builds and BLFS installs with -n
// write no recipe, /opt build or index.
func TestDryRunRecipes(t *testing.T) {
	for _, tool := range []string{"tar", "make", "sh"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	t10 := tgz(t, "tool-1.0", map[string]string{"version": "1.0\n"})
	t11 := tgz(t, "tool-1.1", map[string]string{"version": "1.1\n"})
	o10 := tgz(t, "other-1.0", map[string]string{"x": "1\n"})
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/tool-1.0.tar.gz":
			w.Write(t10)
		case "/dl/tool-1.1.tar.gz":
			w.Write(t11)
		case "/dl/other-1.0.tar.gz":
			w.Write(o10)
		case "/fedora/tool/raw/rawhide/f/sources":
			fmt.Fprintf(w, "SHA512 (tool-1.0.tar.gz) = %s\nSHA512 (tool-1.1.tar.gz) = %s\n", sha512hex(t10), sha512hex(t11))
		case "/fedora/other/raw/rawhide/f/sources":
			fmt.Fprintf(w, "SHA512 (other-1.0.tar.gz) = %s\n", sha512hex(o10))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_FEDORA_SRC="+srv.URL+"/fedora", "LPM_GENTOO_SEARCH="+srv.URL+"/nothing")
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\nVERSION_ID=13.1\n"), 0o644)
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))
	rdir := filepath.Join(e.Root, "etc", "recipes", "tool")
	os.MkdirAll(rdir, 0o755)
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(`version = "1.0"
source = "`+srv.URL+`/dl/tool-1.0.tar.gz"
sha256 = "`+sum(t10)+`"
`), 0o644)
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte(`steps = """
mkdir -p $DESTDIR$PREFIX/bin
printf '#!/bin/sh\necho %s\n' "$(cat version)" > $DESTDIR$PREFIX/bin/tool
chmod 755 $DESTDIR$PREFIX/bin/tool
"""
`), 0o644)
	e.run("list") // lpm's own directories and settings, made on the first run
	roots := []string{e.Root}
	e.dryCheck("build", roots, "build", "--native", "recipe:tool")
	e.run("build", "--native", "recipe:tool", "-y")
	mustContain(t, e.dryCheck("recipes audit", roots, "recipes", "audit", "--apply"), "would be fixed (dry run")
	e.run("recipes", "audit", "--apply")
	e.dryCheck("recipes bump", roots, "recipes", "bump", "tool", "1.1")
	e.dryCheck("recipes new", roots, "recipes", "new", "other", srv.URL+"/dl/other-1.0.tar.gz")

	// a BLFS book with one package (current parser: no re-parse)
	bdir := filepath.Join(e.Root, "cache", "blfs")
	os.MkdirAll(bdir, 0o755)
	writeBLFSIndex(t, bdir, srv.URL+"/dl/other-1.0.tar.gz", o10)
	e.dryCheck("blfs install", roots, "blfs", "install", "other")
}

// TestDryRunKernel: every kernel subcommand that changes things, with -n,
// leaves /boot, the modules, GRUB's files and lpm's kernel state alone.
func TestDryRunKernel(t *testing.T) {
	for _, tool := range []string{"make", "tar", "xz", "sed", "cp"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	ko := &kernelOrg{tarballs: map[string][]byte{"7.3.8": fakeKernelTarball(t, "7.3.8"), "7.3.9": fakeKernelTarball(t, "7.3.9")}, stable: "7.3.8"}
	ko.srv = httptest.NewServer(http.HandlerFunc(ko.handler))
	defer ko.srv.Close()
	sys := t.TempDir()
	boot := filepath.Join(sys, "boot")
	os.MkdirAll(filepath.Join(boot, "grub"), 0o755)
	os.MkdirAll(filepath.Join(sys, "usr/lib/modules/7.3.4-luks-next/kernel"), 0o755)
	for _, f := range []string{"vmlinuz-", "initrd.img-", "System.map-"} {
		os.WriteFile(filepath.Join(boot, f+"7.3.4-luks-next"), []byte("old"), 0o644)
	}
	os.WriteFile(filepath.Join(boot, "config-7.3.4-luks-next"), []byte("CONFIG_LOCALVERSION=\"-luks-next\"\nCONFIG_MODULES=y\nCONFIG_CC_IS_GCC=y\n"), 0o644)
	os.WriteFile(filepath.Join(boot, "grub/grub.cfg"), []byte(fakeGrubCfg), 0o644)
	sources := filepath.Join(sys, "sources")
	e := newEnv(t, "LPM_KERNEL_ROOT="+sys, "LPM_KERNEL_RUNNING=7.3.4-luks-next",
		"LPM_KERNEL_RELEASES_URL="+ko.srv.URL+"/releases.json", "LPM_KERNEL_CDN="+ko.srv.URL)
	os.MkdirAll(filepath.Join(e.Root, "etc"), 0o755)
	os.WriteFile(filepath.Join(e.Root, "etc", "kernel.toml"), []byte(fmt.Sprintf("source_dir = %q\nbuild_root = %q\ninitramfs = \"echo initramfs > %s/initrd.img-{REL}\"\nkeep = 1\n", sources, sources, boot)), 0o644)
	e.run("list") // lpm's own directories and settings, made on the first run
	roots := []string{e.Root, sys}

	e.dryCheck("kernel install", roots, "kernel", "install", "7.3.8", "--unverified")
	e.run("kernel", "install", "7.3.8", "-y", "--unverified")
	e.dryCheck("kernel grub", roots, "kernel", "grub", "--write", "--hook")
	e.dryCheck("kernel default", roots, "kernel", "default", "7.3.8-luks-next")
	e.dryCheck("kernel try", roots, "kernel", "try", "7.3.8-luks-next")
	e.dryCheck("kernel remove", roots, "kernel", "remove", "7.3.8-luks-next", "--purge")
	e.dryCheck("kernel clean", roots, "kernel", "clean", "--trees", "7.3.8-luks-next")
	ko.mu.Lock()
	ko.stable = "7.3.9"
	ko.mu.Unlock()
	e.dryCheck("kernel upgrade", roots, "kernel", "upgrade", "--unverified")
	e.run("kernel", "upgrade", "-y", "--unverified")
	e.dryCheck("kernel clean", roots, "kernel", "clean", "--purge")
}

func sha512hex(b []byte) string {
	s := sha512.Sum512(b)
	return hex.EncodeToString(s[:])
}

// writeBLFSIndex saves a BLFS index (current parser) with one package,
// "other", downloaded from url.
func writeBLFSIndex(t *testing.T, dir, url string, tarball []byte) string {
	t.Helper()
	m := md5.Sum(tarball)
	b := &blfs.Book{Release: "13.1", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"other": {ID: "other", Name: "other", Version: "1.0", URL: url, MD5: hex.EncodeToString(m[:]),
			Steps: []blfs.Step{{Cmd: "./configure --prefix=/usr\nmake"}, {Root: true, Cmd: "make install"}}},
	}}
	p := filepath.Join(dir, "index.gob.gz")
	if err := b.Save(p); err != nil {
		t.Fatal(err)
	}
	return p
}
