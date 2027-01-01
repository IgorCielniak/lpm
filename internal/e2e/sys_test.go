package e2e

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// sysEnv is an LFS host whose system directories are a private root
// (LPM_SYS_ROOT), with recipes whose releases Gentoo's Manifest lists.
type sysEnv struct {
	*env
	root  string            // the system's /
	mu    sync.Mutex        // dist is read by the server's goroutines while a test adds releases
	dist  map[string][]byte // file name → content served under /dl/ and listed in Gentoo's Manifest
	srv   *httptest.Server
	rdirs string
}

func newSysEnv(t *testing.T) *sysEnv {
	t.Helper()
	for _, tool := range []string{"tar", "sh"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	s := &sysEnv{dist: map[string][]byte{}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/gentoo/") && strings.HasSuffix(r.URL.Path, "/Manifest") {
			for name, b := range s.dist {
				h := sha512.Sum512(b)
				fmt.Fprintf(w, "DIST %s %d BLAKE2B 00 SHA512 %s\n", name, len(b), hex.EncodeToString(h[:]))
			}
			return
		}
		if b, ok := s.dist[strings.TrimPrefix(r.URL.Path, "/dl/")]; ok {
			w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(s.srv.Close)
	s.root = t.TempDir()
	for _, d := range []string{"usr/bin", "usr/lib", "usr/share", "etc", "var/lib"} {
		os.MkdirAll(filepath.Join(s.root, d), 0o755)
	}
	os.Symlink("usr/bin", filepath.Join(s.root, "bin"))
	os.Symlink("usr/lib", filepath.Join(s.root, "lib"))
	s.env = newEnv(t, "LPM_SYS_ROOT="+s.root, "LPM_GENTOO_REPO="+s.srv.URL+"/gentoo")
	osr := filepath.Join(s.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\nVERSION_ID=13.1\n"), 0o644)
	s.vars = append(s.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_BUILD_ROOT="+filepath.Join(s.Root, "build"))
	s.rdirs = filepath.Join(s.Root, "etc", "recipes")
	s.run("list") // lpm's own directories
	return s
}

// release publishes tool NAME-VER (a tarball whose build installs
// /usr/bin/NAME printing VER, /etc/NAME.conf and, before 2.0, a library).
func (s *sysEnv) release(name, ver string) []byte {
	files := map[string]string{"version": ver + "\n", "conf": "level=" + ver + "\n"}
	b := tgz(s.t, name+"-"+ver, files)
	s.mu.Lock()
	s.dist[name+"-"+ver+".tar.gz"] = b
	s.mu.Unlock()
	return b
}

// recipe writes a system recipe for NAME at version ver.
func (s *sysEnv) recipe(name, ver string) {
	s.mu.Lock()
	b := s.dist[name+"-"+ver+".tar.gz"]
	s.mu.Unlock()
	sum := sha256.Sum256(b)
	d := filepath.Join(s.rdirs, name)
	os.MkdirAll(d, 0o755)
	os.WriteFile(filepath.Join(d, "recipe.toml"), []byte(`version = "`+ver+`"
source = "`+s.srv.URL+`/dl/`+name+`-`+ver+`.tar.gz"
sha256 = "`+hex.EncodeToString(sum[:])+`"
target = "system"
upstream = "gentoo:app-misc/`+name+`"
checksums = "gentoo:app-misc/`+name+`"
`), 0o644)
	os.WriteFile(filepath.Join(d, "build.toml"), []byte(`steps = """
v=$(cat version)
mkdir -p $DESTDIR$PREFIX/bin $DESTDIR/etc $DESTDIR$PREFIX/lib
printf '#!/bin/sh\necho %s\n' "$v" > $DESTDIR$PREFIX/bin/`+name+`
chmod 755 $DESTDIR$PREFIX/bin/`+name+`
cp conf $DESTDIR/etc/`+name+`.conf
case $v in 1.*) echo lib > $DESTDIR$PREFIX/lib/lib`+name+`.so.1 ;; esac
"""
`), 0o644)
}

func (s *sysEnv) file(p string) string {
	b, err := os.ReadFile(filepath.Join(s.root, p))
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

// TestSysInstallUpgradeUndoRemove: a system recipe installs into the root,
// lpm sys shows and checks it, lpm upgrade --builds upgrades it (verified,
// the dropped library goes, changed configuration stays), undo goes back,
// remove and its undo.
func TestSysInstallUpgradeUndoRemove(t *testing.T) {
	s := newSysEnv(t)
	s.release("tool", "1.0")
	s.recipe("tool", "1.0")
	before := sysTree(t, s.root)
	if out, err := s.try("sys", "install", "tool", "-n"); err != nil || !strings.Contains(out, "installs to   /usr, /etc, /var") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if d := treeDiff(before, sysTree(t, s.root)); len(d) > 0 {
		t.Fatalf("lpm sys install -n changed the system: %v", d)
	}
	out := s.run("sys", "install", "tool", "-y")
	mustContain(t, out, "tool 1.0: 3 added")
	mustContain(t, out, "`lpm sys undo")
	if !strings.Contains(s.file("usr/bin/tool"), "1.0") || s.file("etc/tool.conf") != "level=1.0\n" || s.file("usr/lib/libtool.so.1") != "lib\n" {
		t.Fatalf("not installed:\n%s", out)
	}
	mustContain(t, s.run("sys", "list"), "tool  1.0      recipe:tool")
	mustContain(t, s.run("sys", "files", "tool"), "/usr/lib/libtool.so.1")
	mustContain(t, s.run("sys", "owner", filepath.Join("/lib", "libtool.so.1")), "/usr/lib/libtool.so.1: tool")
	s.run("sys", "check")
	if out, err := s.try("sys", "install", "tool", "-y"); err == nil || !strings.Contains(out, "installed already") {
		t.Fatalf("installed the same version twice:\n%s", out)
	}
	v1 := sysTree(t, s.root)

	// the user changes the configuration; 2.0 is released and verified against Gentoo
	os.WriteFile(filepath.Join(s.root, "etc/tool.conf"), []byte("mine\n"), 0o644)
	out, _ = s.try("sys", "check")
	mustContain(t, out, "/etc/tool.conf (configuration you changed)")
	s.release("tool", "2.0")
	mustContain(t, s.run("upgrade", "--no-native"), "tool (system package from a recipe): 1.0 installed, Gentoo (app-misc/tool) released 2.0")
	out = s.run("upgrade", "--no-native", "--builds", "-y")
	mustContain(t, out, "SHA512 in Gentoo's Manifest")
	mustContain(t, out, "tool upgraded 1.0 → 2.0")
	if !strings.Contains(s.file("usr/bin/tool"), "2.0") || s.file("etc/tool.conf") != "mine\n" || s.file("etc/tool.conf.lpmnew") != "level=2.0\n" {
		t.Fatalf("upgrade: tool %q conf %q lpmnew %q\n%s", s.file("usr/bin/tool"), s.file("etc/tool.conf"), s.file("etc/tool.conf.lpmnew"), out)
	}
	if s.file("usr/lib/libtool.so.1") != "<missing>" {
		t.Error("the library 2.0 drops is still there")
	}
	mustContain(t, s.run("sys", "history"), "upgrade  tool     1.0 → 2.0")

	// undo: 1.0 exactly (the configuration was never 2.0's: still the user's)
	if out, _ := s.try("sys", "undo", "-n"); !strings.Contains(out, "back to 1.0") {
		t.Fatalf("undo -n:\n%s", out)
	}
	s.run("sys", "undo", "-y")
	os.WriteFile(filepath.Join(s.root, "etc/tool.conf"), []byte("level=1.0\n"), 0o644)
	if d := treeDiff(v1, sysTree(t, s.root)); len(d) > 0 {
		t.Errorf("undo left: %v", d)
	}
	mustContain(t, s.run("sys", "list"), "tool  1.0")

	// remove (sys:NAME through lpm remove), then undo the removal
	out = s.run("remove", "sys:tool", "-y")
	mustContain(t, out, "removed tool")
	if s.file("usr/bin/tool") != "<missing>" {
		t.Fatal("remove left the program")
	}
	s.run("sys", "undo", "-y")
	if d := treeDiff(v1, sysTree(t, s.root)); len(d) > 0 {
		t.Errorf("undo of the removal left: %v", d)
	}
	// a file of another package
	s.release("other", "1.0")
	s.recipe("other", "1.0")
	os.WriteFile(filepath.Join(s.rdirs, "other", "build.toml"), []byte("steps = \"mkdir -p $DESTDIR$PREFIX/bin && echo x > $DESTDIR$PREFIX/bin/tool\"\n"), 0o644)
	if out, err := s.try("sys", "install", "other", "-y"); err == nil || !strings.Contains(out, "/usr/bin/tool (owned by tool)") {
		t.Fatalf("overwrote another package's file:\n%s", out)
	}
	if d := treeDiff(v1, sysTree(t, s.root)); len(d) > 0 {
		t.Errorf("the refused install changed: %v", d)
	}
	_ = before
}

// TestSysAdopt: software installed before lpm becomes a system package
// without a change on disk; its upgrade then removes what the new version
// drops; an /opt recipe cannot be adopted.
func TestSysAdopt(t *testing.T) {
	s := newSysEnv(t)
	s.release("tool", "1.0")
	s.recipe("tool", "1.0")
	// installed by hand long ago (the program differs from a fresh build)
	os.WriteFile(filepath.Join(s.root, "usr/bin/tool"), []byte("#!/bin/sh\necho old build\n"), 0o755)
	os.WriteFile(filepath.Join(s.root, "usr/lib/libtool.so.1"), []byte("lib\n"), 0o755)
	os.WriteFile(filepath.Join(s.root, "etc/tool.conf"), []byte("level=1.0\n"), 0o644)
	before := sysTree(t, s.root)
	out := s.run("sys", "adopt", "tool", "-y")
	mustContain(t, out, "differs from the build (the installed file is recorded): /usr/bin/tool")
	mustContain(t, out, "adopted tool 1.0: 3 paths recorded")
	if d := treeDiff(before, sysTree(t, s.root)); len(d) > 0 {
		t.Fatalf("adopt changed the system: %v", d)
	}
	mustContain(t, s.run("sys", "list"), "(adopted)")
	s.run("sys", "check")
	if out, err := s.try("sys", "adopt", "tool", "-y"); err == nil || !strings.Contains(out, "a system package already") {
		t.Fatalf("adopted twice:\n%s", out)
	}
	s.release("tool", "2.0")
	out = s.run("upgrade", "--no-native", "--builds", "-y", "tool")
	mustContain(t, out, "tool upgraded 1.0 → 2.0")
	if s.file("usr/lib/libtool.so.1") != "<missing>" || !strings.Contains(s.file("usr/bin/tool"), "2.0") {
		t.Error("the upgrade of the adopted package did not replace its files")
	}
	// a name with an underscore (wpa_supplicant): built and recorded under the
	// recipe's name, adopted again under it too
	s.release("wpa_tool", "1.0")
	s.recipe("wpa_tool", "1.0")
	os.WriteFile(filepath.Join(s.root, "usr/bin/wpa_tool"), []byte("#!/bin/sh\necho 1.0\n"), 0o755)
	mustContain(t, s.run("sys", "adopt", "wpa_tool", "-y"), "adopted wpa_tool 1.0")
	out = s.run("sys", "adopt", "--again", "wpa_tool", "-y")
	mustContain(t, out, "adopted wpa_tool 1.0")
	mustLack(t, out, "another package owns")
	mustContain(t, s.run("sys", "files", "wpa_tool"), "/usr/bin/wpa_tool")
	// an /opt recipe
	d := filepath.Join(s.rdirs, "optone")
	os.MkdirAll(d, 0o755)
	os.WriteFile(filepath.Join(d, "recipe.toml"), []byte("version = \"1\"\nsource = \"http://127.0.0.1:9/x.tar.gz\"\nsha256 = \""+strings.Repeat("0", 64)+"\"\n"), 0o644)
	os.WriteFile(filepath.Join(d, "build.toml"), []byte("steps = \"true\"\n"), 0o644)
	if out, err := s.try("sys", "adopt", "optone", "-y"); err == nil || !strings.Contains(out, "builds into /opt") {
		t.Fatalf("adopted an /opt recipe:\n%s", out)
	}
}

// sysTree is tree() of a system root without lpm's own database in it.
func sysTree(t *testing.T, root string) map[string]string {
	m := tree(t, root)
	for p := range m {
		if strings.Contains(p, "/var/lib/lpm") {
			delete(m, p)
		}
	}
	return m
}

// TestDryRunSys: lpm sys install, adopt, remove and undo with -n change
// neither the system root nor lpm's state.
func TestDryRunSys(t *testing.T) {
	s := newSysEnv(t)
	s.release("tool", "1.0")
	s.recipe("tool", "1.0")
	s.release("old", "1.0")
	s.recipe("old", "1.0")
	os.WriteFile(filepath.Join(s.root, "usr/bin/old"), []byte("by hand"), 0o755)
	roots := []string{s.Root, s.root}
	mustContain(t, s.dryCheck("sys install", roots, "sys", "install", "tool"), "installs to   /usr, /etc, /var")
	mustContain(t, s.dryCheck("sys adopt", roots, "sys", "adopt", "old"), "adopts")
	s.run("sys", "install", "tool", "-y")
	mustContain(t, s.dryCheck("sys remove", roots, "sys", "remove", "tool"), "remove tool 1.0")
	mustContain(t, s.dryCheck("sys rm", roots, "sys", "rm", "tool"), "remove tool 1.0")
	mustContain(t, s.dryCheck("sys undo", roots, "sys", "undo"), "install of tool 1.0: it goes")
}

// TestFollows: an /opt recipe that follows a system package (introspection
// data for a library) is upgraded with it, after it, when only the library
// is named; its version is the library's; an unknown follows is reported.
func TestFollows(t *testing.T) {
	s := newSysEnv(t)
	s.release("lib", "1.0")
	s.recipe("lib", "1.0")
	s.run("sys", "install", "lib", "-y")
	// lib-gir: built from lib's tarball into /opt, follows lib (and is manual: naming lib is enough)
	d := filepath.Join(s.rdirs, "lib-gir")
	os.MkdirAll(d, 0o755)
	s.mu.Lock()
	sum := sha256.Sum256(s.dist["lib-1.0.tar.gz"])
	s.mu.Unlock()
	os.WriteFile(filepath.Join(d, "recipe.toml"), []byte(`version = "1.0"
source = "`+s.srv.URL+`/dl/lib-1.0.tar.gz"
sha256 = "`+hex.EncodeToString(sum[:])+`"
checksums = "gentoo:app-misc/lib"
follows = "lib"
upgrade = "manual"
`), 0o644)
	os.WriteFile(filepath.Join(d, "build.toml"), []byte(`steps = """
mkdir -p $DESTDIR$PREFIX/bin
cp version $DESTDIR$PREFIX/bin/gir-version
"""
`), 0o644)
	opt := filepath.Join(s.Root, "optroot")
	s.vars = append(s.vars, "LPM_OPT_ROOT="+opt)
	s.run("build", "--native", "recipe:lib-gir", "-y")
	gir := filepath.Join(opt, "opt", "lib-gir", "current", "bin", "gir-version")
	if b, _ := os.ReadFile(gir); string(b) != "1.0\n" {
		t.Fatalf("lib-gir 1.0: %q", b)
	}
	s.release("lib", "2.0")
	out := s.run("upgrade", "--no-native")
	mustContain(t, out, "lib (system package from a recipe): 1.0 installed, Gentoo (app-misc/lib) released 2.0")
	mustLack(t, out, "lib-gir (/opt build from a recipe): 1.0 installed") // follows the installed lib: nothing yet
	out = s.run("upgrade", "--no-native", "--builds", "-y", "lib")
	mustContain(t, out, "lib upgraded 1.0 → 2.0")
	if i, j := strings.Index(out, "lib upgraded 1.0 → 2.0"), strings.Index(out, "lib-gir: building 2.0"); j < i || j < 0 {
		t.Fatalf("lib-gir was not built after lib:\n%s", out)
	}
	if b, _ := os.ReadFile(gir); string(b) != "2.0\n" {
		t.Fatalf("lib-gir after the upgrade: %q\n%s", b, out)
	}
	rb, _ := os.ReadFile(filepath.Join(d, "recipe.toml"))
	mustContain(t, string(rb), `version = "2.0"`)
	// the library goes back: the follower is reported, not rebuilt behind the user's back
	s.run("sys", "undo", "-y")
	out = s.run("upgrade", "--no-native")
	mustContain(t, out, "lib-gir (/opt build from a recipe): 2.0 installed, but lib is 1.0")
	// a recipe that follows something not installed
	os.WriteFile(filepath.Join(d, "recipe.toml"), []byte(strings.Replace(string(rb), `follows = "lib"`, `follows = "nothere"`, 1)), 0o644)
	out = s.run("upgrade", "--no-native")
	mustContain(t, out, "nothere is not installed")
}
