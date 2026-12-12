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
	"regexp"
	"strings"
	"sync"
	"testing"
)

// TestUpgradeDependsAndRebuild: lpm upgrade --builds builds a recipe's
// depends first (app 1.1 needs lib 2.0's library; alphabetically app comes
// first), and when an upgrade renames a library (libfoo.so.2 -> .3) the recipe
// builds that lost it are rebuilt against the new one.
func TestUpgradeDependsAndRebuild(t *testing.T) {
	for _, tool := range []string{"tar", "cc", "make", "pkg-config"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	var mu sync.Mutex
	files := map[string][]byte{}
	manifests := map[string]string{} // CAT/PN -> Manifest
	dist := func(atom, name string, b []byte) {
		s := sha512.Sum512(b)
		mu.Lock()
		manifests[atom] += fmt.Sprintf("DIST %s %d BLAKE2B 00 SHA512 %s\n", name, len(b), hex.EncodeToString(s[:]))
		files["/dl/"+name] = b
		mu.Unlock()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if atom, ok := strings.CutPrefix(r.URL.Path, "/gentoo/"); ok {
			w.Write([]byte(manifests[strings.TrimSuffix(atom, "/Manifest")]))
			return
		}
		if b, ok := files[r.URL.Path]; ok {
			w.Write(b)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	e := newEnv(t, "LPM_GENTOO_REPO="+srv.URL+"/gentoo")
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\n"), 0o644)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+sys, "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))
	sources := filepath.Join(e.Root, "sources")
	os.MkdirAll(sources, 0o755)
	locallib := filepath.Join(sys, "usr", "local", "lib")

	tars := map[string][]byte{} // one archive per version: tgz output differs between calls
	libTar := func(v, major string) []byte {
		if b, ok := tars["lib"+v]; ok {
			return b
		}
		tars["lib"+v] = tgz(t, "lib-"+v, map[string]string{"major": major + "\n", "foo.c": "int foo(void){return " + major + ";}\n"})
		return tars["lib"+v]
	}
	appTar := func(v string, needs string) []byte {
		files := map[string]string{"main.c": "int foo(void);\nint main(void){return foo() == 0;}\n"}
		if needs != "" {
			files["needs"] = needs + "\n"
		}
		if b, ok := tars["app"+v]; ok {
			return b
		}
		tars["app"+v] = tgz(t, "app-"+v, files)
		return tars["app"+v]
	}
	recipe := func(name, version string, tar []byte, extra string) {
		cache := filepath.Join(sources, name+"-"+version+".tar.gz")
		os.WriteFile(cache, tar, 0o644)
		s := sha256.Sum256(tar)
		d := filepath.Join(e.Root, "etc", "recipes", name)
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "recipe.toml"), []byte(`version = "`+version+`"
source = "`+srv.URL+`/dl/`+name+`-`+version+`.tar.gz"
sha256 = "`+hex.EncodeToString(s[:])+`"
cache = "`+cache+`"
upstream = "gentoo:test/`+name+`"
checksums = "gentoo:test/`+name+`"
`+extra), 0o644)
	}
	recipe("lib", "1.0", libTar("1.0", "1"), "")
	os.WriteFile(filepath.Join(e.Root, "etc", "recipes", "lib", "build.toml"), []byte(`steps = """
m=$(cat major)
cc -shared -fPIC -Wl,-soname,libfoo.so.$m -o libfoo.so.$m foo.c
mkdir -p $DESTDIR$PREFIX/lib
cp libfoo.so.$m $DESTDIR$PREFIX/lib/
ln -s libfoo.so.$m $DESTDIR$PREFIX/lib/libfoo.so
"""
`), 0o644)
	recipe("app", "1.0", appTar("1.0", ""), `depends = ["lib"]`+"\n")
	// a version that needs at least a library major (file needs) fails without it
	os.WriteFile(filepath.Join(e.Root, "etc", "recipes", "app", "build.toml"), []byte(`steps = """
if [ -f needs ]; then ok=; for f in `+locallib+`/libfoo.so.*; do [ "${f##*.}" -ge "$(cat needs)" ] && ok=1; done; test -n "$ok"; fi
cc -o prog main.c -L`+locallib+` -lfoo
mkdir -p $DESTDIR$PREFIX/bin
cp prog $DESTDIR$PREFIX/bin/
"""
`), 0o644)
	dist("test/lib", "lib-1.0.tar.gz", libTar("1.0", "1"))
	dist("test/app", "app-1.0.tar.gz", appTar("1.0", ""))
	e.run("build", "--native", "recipe:lib", "-y")
	e.run("build", "--native", "recipe:app", "-y")
	mustContain(t, e.run("opt", "check"), "consistent")
	// how the sources were verified: recorded in BUILD-INFO, shown by lpm opt builds
	builds := e.run("opt", "builds")
	if !regexp.MustCompile(`(?m)^lib\s+1\.0\s+recipe:lib\s+1\.0\s+pinned sha256$`).MatchString(builds) {
		t.Fatalf("opt builds:\n%s", builds)
	}

	current := func(n string) string { l, _ := os.Readlink(filepath.Join(sys, "opt", n, "current")); return l }
	// lib 2.0 (libfoo.so.2) and app 1.1 (needs it): lib must be built first
	dist("test/lib", "lib-2.0.tar.gz", libTar("2.0", "2"))
	dist("test/app", "app-1.1.tar.gz", appTar("1.1", "2"))
	out := e.run("upgrade", "--no-native", "--builds", "-y")
	if current("lib") != "2.0" || current("app") != "1.1" {
		t.Fatalf("lib %s, app %s after the upgrade:\n%s", current("lib"), current("app"), out)
	}
	if i, j := strings.Index(out, "lib: building 2.0"), strings.Index(out, "app: building 1.1"); i < 0 || j < 0 || i > j {
		t.Fatalf("lib was not built before app:\n%s", out)
	}
	mustContain(t, e.run("opt", "check"), "consistent")
	builds = e.run("opt", "builds")
	if !regexp.MustCompile(`(?m)^lib\s+2\.0\s+recipe:lib\s+2\.0\s+Gentoo$`).MatchString(builds) {
		t.Fatalf("opt builds after the upgrade:\n%s", builds)
	}
	info := e.run("opt", "builds", "lib")
	mustContain(t, info, "verified sha256 ")
	mustContain(t, info, "pinned in the recipe; that release: SHA512 in Gentoo's Manifest for test/lib (as lib-2.0.tar.gz) (")
	rb, _ := os.ReadFile(filepath.Join(e.Root, "etc", "recipes", "lib", "recipe.toml"))
	mustContain(t, string(rb), `verified = "SHA512 in Gentoo's Manifest for test/lib (as lib-2.0.tar.gz) (`)
	if _, err := e.try("opt", "builds", "nosuch"); err == nil {
		t.Error("opt builds nosuch: no error")
	}

	// lib 3.0 renames the library (libfoo.so.3); app has no new release: rebuilt
	dist("test/lib", "lib-3.0.tar.gz", libTar("3.0", "3"))
	out = e.run("upgrade", "--no-native", "--builds", "-y")
	mustContain(t, out, "needs libfoo.so.2")
	mustContain(t, out, "app: rebuilding 1.1 against the new libraries of lib")
	if current("lib") != "3.0" || current("app") != "1.1" {
		t.Fatalf("lib %s, app %s:\n%s", current("lib"), current("app"), out)
	}
	if chk := e.run("opt", "check"); !strings.Contains(chk, "consistent") {
		t.Fatalf("after the rebuild:\n%s\nupgrade:\n%s", chk, out)
	}
}
