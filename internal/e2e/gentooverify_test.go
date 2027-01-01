package e2e

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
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

// TestUpgradeGentooVerified: checksums = "gentoo:CAT/PN" verifies a new release
// against Gentoo's Manifest (SHA512 + size, any file name): lpm upgrade --builds
// waits (downloading nothing) until Gentoo lists the release, then builds it;
// a release whose file differs from Gentoo's is refused.
func TestUpgradeGentooVerified(t *testing.T) {
	for _, tool := range []string{"tar", "cc", "make", "pkg-config"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	var mu sync.Mutex
	files := map[string][]byte{}
	manifest := ""
	latest := "1.0"
	downloads := 0
	dist := func(name string, b []byte) string {
		s := sha512.Sum512(b)
		return fmt.Sprintf("DIST %s %d BLAKE2B 00 SHA512 %s\n", name, len(b), hex.EncodeToString(s[:]))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.URL.Path == "/gentoo/app-misc/tool/Manifest":
			w.Write([]byte(manifest))
		case r.URL.Path == "/product-details.json":
			json.NewEncoder(w).Encode(map[string]string{"LATEST_FIREFOX_VERSION": latest})
		default:
			if b, ok := files[r.URL.Path]; ok {
				downloads++
				w.Write(b)
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_GENTOO_REPO="+srv.URL+"/gentoo", "LPM_MOZILLA_PRODUCT_DETAILS="+srv.URL+"/product-details.json")
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\n"), 0o644)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+sys, "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))

	sources := filepath.Join(e.Root, "sources")
	os.MkdirAll(sources, 0o755)
	t10 := tgz(t, "tool-1.0", map[string]string{"version": "1.0\n"})
	t11 := tgz(t, "tool-1.1", map[string]string{"version": "1.1\n"})
	t12 := tgz(t, "tool-1.2", map[string]string{"version": "1.2\n"})
	mu.Lock()
	files["/dl/tool-1.1.tar.gz"], files["/dl/tool-1.2.tar.gz"] = t11, t12
	manifest = dist("tool-1.0.tar.gz", t10)
	mu.Unlock()
	os.WriteFile(filepath.Join(sources, "tool-1.0.tar.gz"), t10, 0o644)
	s0 := sha256.Sum256(t10)
	rdir := filepath.Join(e.Root, "etc", "recipes", "tool")
	os.MkdirAll(rdir, 0o755)
	recipeFile := filepath.Join(rdir, "recipe.toml")
	os.WriteFile(recipeFile, []byte(`version = "1.0"
source = "`+srv.URL+`/dl/tool-1.0.tar.gz"
sha256 = "`+hex.EncodeToString(s0[:])+`"
cache = "`+filepath.Join(sources, "tool-1.0.tar.gz")+`"
upstream = "mozilla:firefox"
checksums = "gentoo:app-misc/tool"
`), 0o644)
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte(`steps = """
v=$(cat version)
mkdir -p $DESTDIR$PREFIX/bin
printf '#!/bin/sh\necho %s\n' "$v" > $DESTDIR$PREFIX/bin/tool
chmod 755 $DESTDIR$PREFIX/bin/tool
"""
`), 0o644)
	read := func() string { b, _ := os.ReadFile(recipeFile); return string(b) }
	current := func() string { l, _ := os.Readlink(filepath.Join(sys, "opt", "tool", "current")); return l }
	e.run("build", "--native", "recipe:tool", "-y")

	// released, but Gentoo does not list it yet: wait, download nothing
	mu.Lock()
	latest = "1.1"
	mu.Unlock()
	out := e.run("upgrade", "--no-native", "--builds", "-y")
	mustContain(t, out, "waiting for Gentoo")
	if current() != "1.0" || downloads != 0 {
		t.Fatalf("built or downloaded before Gentoo listed it (current %q, %d downloads):\n%s", current(), downloads, out)
	}
	// Gentoo lists it (under its own file name): built
	mu.Lock()
	manifest += dist("tool-1.1-renamed.tar.gz", t11)
	mu.Unlock()
	out = e.run("upgrade", "--no-native", "--builds", "-y")
	mustContain(t, out, "Gentoo's Manifest for app-misc/tool")
	if current() != "1.1" || !strings.Contains(read(), `version = "1.1"`) {
		t.Fatalf("not built after Gentoo listed it (current %q):\n%s", current(), out)
	}
	// Gentoo lists 1.2 with other contents: refused, nothing changes
	mu.Lock()
	latest = "1.2"
	manifest += dist("tool-1.2.tar.gz", []byte("what Gentoo saw"))
	mu.Unlock()
	out, _ = e.try("upgrade", "--no-native", "--builds", "-y")
	if current() != "1.1" || !strings.Contains(read(), `version = "1.1"`) {
		t.Fatalf("a file Gentoo does not know was built (current %q):\n%s", current(), out)
	}
	mustContain(t, out, "no file with this hash")
	if _, err := os.Stat(filepath.Join(sources, "tool-1.2.tar.gz")); err == nil {
		t.Fatal("the refused download was kept")
	}
}

// TestGentooReleaseSource: upstream = "gentoo:CAT/PN" finds new versions in
// Gentoo's Manifest, using Gentoo's name for the recipe's current file as the
// pattern (pre-releases left out); --builds then builds the newest one. A
// recipe whose extra archive carries the version too is refused.
func TestGentooReleaseSource(t *testing.T) {
	for _, tool := range []string{"tar", "cc", "make", "pkg-config"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	dist := func(name string, b []byte) string {
		s := sha512.Sum512(b)
		return fmt.Sprintf("DIST %s %d BLAKE2B 00 SHA512 %s\n", name, len(b), hex.EncodeToString(s[:]))
	}
	t10 := tgz(t, "tool-1.0", map[string]string{"version": "1.0\n"})
	t11 := tgz(t, "tool-1.1", map[string]string{"version": "1.1\n"})
	// Gentoo names the files gentoo-tool-V.tgz; 1.3_rc1 is a pre-release, othertool unrelated
	manifest := dist("gentoo-tool-1.0.tgz", t10) + dist("gentoo-tool-1.1.tgz", t11) +
		dist("gentoo-tool-1.3_rc1.tgz", []byte("rc")) + dist("gentoo-tool-1.4b1.tgz", []byte("beta")) +
		dist("othertool-9.0.tgz", []byte("other"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gentoo/app-misc/tool/Manifest":
			w.Write([]byte(manifest))
		case "/dl/tool-1.1.tar.gz":
			w.Write(t11)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_GENTOO_REPO="+srv.URL+"/gentoo")
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\n"), 0o644)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+sys, "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))
	sources := filepath.Join(e.Root, "sources")
	os.MkdirAll(sources, 0o755)
	os.WriteFile(filepath.Join(sources, "tool-1.0.tar.gz"), t10, 0o644)
	s0 := sha256.Sum256(t10)
	rdir := filepath.Join(e.Root, "etc", "recipes", "tool")
	os.MkdirAll(rdir, 0o755)
	recipe := `version = "1.0"
source = "` + srv.URL + `/dl/tool-1.0.tar.gz"
sha256 = "` + hex.EncodeToString(s0[:]) + `"
cache = "` + filepath.Join(sources, "tool-1.0.tar.gz") + `"
upstream = "gentoo:app-misc/tool"
checksums = "gentoo:app-misc/tool"
`
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(recipe), 0o644)
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte(`steps = """
v=$(cat version)
mkdir -p $DESTDIR$PREFIX/bin
printf '#!/bin/sh\necho %s\n' "$v" > $DESTDIR$PREFIX/bin/tool
chmod 755 $DESTDIR$PREFIX/bin/tool
"""
`), 0o644)
	e.run("build", "--native", "recipe:tool", "-y")
	out := e.run("upgrade", "--no-native")
	mustContain(t, out, "Gentoo (app-misc/tool) released 1.1")
	mustLack(t, out, "1.3")
	mustLack(t, out, "1.4")
	e.run("upgrade", "--no-native", "--builds", "-y")
	if l, _ := os.Readlink(filepath.Join(sys, "opt", "tool", "current")); l != "1.1" {
		t.Fatalf("current %q after --builds", l)
	}

	// an extra archive with the same version: bump refuses
	b, _ := os.ReadFile(filepath.Join(rdir, "recipe.toml"))
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(string(b)+"\n[extra]\nplugin = [\""+srv.URL+"/dl/plugin-1.1.tar.gz\", \""+strings.Repeat("0", 64)+"\"]\n"), 0o644)
	out, err := e.try("recipes", "bump", "tool", "1.2")
	if err == nil || !strings.Contains(out, "extra archive plugin") {
		t.Fatalf("bump with a versioned extra archive was not refused:\n%s", out)
	}
}

// TestGentooLocalSuffix: a recipe version with a local suffix (1.0-bt, built
// from tool-1.0.tar.gz) is found in Gentoo's Manifest by its release, sees
// 1.1 as newer and upgrades to 1.1-bt (the suffix kept, /opt/tool/1.1-bt).
func TestGentooLocalSuffix(t *testing.T) {
	for _, tool := range []string{"tar", "cc", "make", "pkg-config"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	dist := func(name string, b []byte) string {
		s := sha512.Sum512(b)
		return fmt.Sprintf("DIST %s %d BLAKE2B 00 SHA512 %s\n", name, len(b), hex.EncodeToString(s[:]))
	}
	t10 := tgz(t, "tool-1.0", map[string]string{"version": "1.0\n"})
	t11 := tgz(t, "tool-1.1", map[string]string{"version": "1.1\n"})
	manifest := dist("tool-1.0.tar.gz", t10) + dist("tool-1.1.tar.gz", t11)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gentoo/app-misc/tool/Manifest":
			w.Write([]byte(manifest))
		case "/dl/tool-1.1.tar.gz":
			w.Write(t11)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_GENTOO_REPO="+srv.URL+"/gentoo")
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\n"), 0o644)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+sys, "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))
	sources := filepath.Join(e.Root, "sources")
	os.MkdirAll(sources, 0o755)
	os.WriteFile(filepath.Join(sources, "tool-1.0.tar.gz"), t10, 0o644)
	s0 := sha256.Sum256(t10)
	rdir := filepath.Join(e.Root, "etc", "recipes", "tool")
	os.MkdirAll(rdir, 0o755)
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(`version = "1.0-bt"
source = "`+srv.URL+`/dl/tool-1.0.tar.gz"
sha256 = "`+hex.EncodeToString(s0[:])+`"
cache = "`+filepath.Join(sources, "tool-1.0.tar.gz")+`"
upstream = "gentoo:app-misc/tool"
checksums = "gentoo:app-misc/tool"
`), 0o644)
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte(`steps = """
mkdir -p $DESTDIR$PREFIX/bin
printf '#!/bin/sh\necho %s\n' "$(cat version)" > $DESTDIR$PREFIX/bin/tool
chmod 755 $DESTDIR$PREFIX/bin/tool
"""
`), 0o644)
	e.run("build", "--native", "recipe:tool", "-y")
	out := e.run("upgrade", "--no-native")
	mustLack(t, out, "could not check")
	mustContain(t, out, "1.0-bt installed, Gentoo (app-misc/tool) released 1.1")
	e.run("upgrade", "--no-native", "--builds", "-y")
	if l, _ := os.Readlink(filepath.Join(sys, "opt", "tool", "current")); l != "1.1-bt" {
		t.Fatalf("current %q after --builds, want 1.1-bt", l)
	}
	b, _ := os.ReadFile(filepath.Join(rdir, "recipe.toml"))
	mustContain(t, string(b), `version = "1.1-bt"`)
	mustContain(t, string(b), `/dl/tool-1.1.tar.gz"`)
	// now current: nothing more to do
	mustLack(t, e.run("upgrade", "--no-native"), "released")
	// lpm recipes bump with the release itself: already there (not a bump to 1.1 again)
	mustContain(t, e.run("recipes", "bump", "tool", "1.1"), "tool is already at 1.1-bt")
}

// TestGentooDroppedRelease: Gentoo's Manifest no longer lists the recipe's
// release, only newer ones named like it: the newest is still found (by the
// recipe's own file name); nothing named like it is an error.
func TestGentooDroppedRelease(t *testing.T) {
	dist := func(name string, b []byte) string {
		s := sha512.Sum512(b)
		return fmt.Sprintf("DIST %s %d BLAKE2B 00 SHA512 %s\n", name, len(b), hex.EncodeToString(s[:]))
	}
	t10 := tgz(t, "tool-1.0", map[string]string{"v": "1.0\n"})
	var mu sync.Mutex // the server answers on its own goroutines, and the test changes the Manifest
	manifest := dist("tool-1.2.tar.gz", []byte("1.2")) + dist("tool-1.3.tar.gz", []byte("1.3")) + dist("other-9.tar.gz", []byte("o"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gentoo/app-misc/tool/Manifest":
			mu.Lock()
			m := manifest
			mu.Unlock()
			w.Write([]byte(m))
		case "/dl/tool-1.0.tar.gz":
			w.Write(t10)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_GENTOO_REPO="+srv.URL+"/gentoo")
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\n"), 0o644)
	opt := filepath.Join(e.Root, "optroot")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+opt)
	s0 := sha256.Sum256(t10)
	rdir := filepath.Join(e.Root, "etc", "recipes", "tool")
	os.MkdirAll(rdir, 0o755)
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(`version = "1.0"
source = "`+srv.URL+`/dl/tool-1.0.tar.gz"
sha256 = "`+hex.EncodeToString(s0[:])+`"
upstream = "gentoo:app-misc/tool"
checksums = "gentoo:app-misc/tool"
`), 0o644)
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte("steps = \"true\"\n"), 0o644)
	os.MkdirAll(filepath.Join(opt, "opt", "tool", "1.0", "bin"), 0o755)
	os.WriteFile(filepath.Join(opt, "opt", "tool", "1.0", "bin", "tool"), []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(filepath.Join(opt, "opt", "tool", "1.0", "BUILD-INFO"), []byte("origin   recipe:tool\nref      1.0\n"), 0o644)
	e.run("opt", "switch", "tool", "1.0")
	mustContain(t, e.run("upgrade", "--no-native"), "tool (/opt build from a recipe): 1.0 installed, Gentoo (app-misc/tool) released 1.3")
	mu.Lock()
	manifest = dist("other-9.tar.gz", []byte("o"))
	mu.Unlock()
	out := e.run("upgrade", "--no-native")
	mustLack(t, out, "released")
}
