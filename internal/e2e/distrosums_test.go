package e2e

import (
	"crypto/md5"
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

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// TestDistroChecksums: checksums = "fedora:PKG" verifies a new release against
// Fedora's dist-git sources file (SHA512): lpm upgrade --builds waits until
// Fedora lists it, builds it, and refuses a file Fedora lists with another
// hash. checksums = "blfs:ID" verifies against the BLFS book's MD5.
func TestDistroChecksums(t *testing.T) {
	for _, tool := range []string{"tar", "cc", "make", "pkg-config"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s", tool)
		}
	}
	var mu sync.Mutex
	files := map[string][]byte{}
	sources := ""  // Fedora's sources file for "tool"
	manifest := "" // Gentoo's Manifest (the release source: upstream = gentoo:)
	sha := func(b []byte) string { s := sha512.Sum512(b); return hex.EncodeToString(s[:]) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/fedora/tool/raw/rawhide/f/sources":
			w.Write([]byte(sources))
		case "/gentoo/app-misc/tool/Manifest":
			w.Write([]byte(manifest))
		default:
			if b, ok := files[r.URL.Path]; ok {
				w.Write(b)
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_GENTOO_REPO="+srv.URL+"/gentoo", "LPM_FEDORA_SRC="+srv.URL+"/fedora")
	osr := filepath.Join(e.Root, "os-release")
	os.WriteFile(osr, []byte("ID=lfs\nNAME=\"Linux From Scratch\"\n"), 0o644)
	sys := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_OS_RELEASE="+osr, "LPM_NATIVE=lfs", "LPM_OPT_ROOT="+sys, "LPM_BUILD_ROOT="+filepath.Join(e.Root, "build"))
	srcdir := filepath.Join(e.Root, "sources")
	os.MkdirAll(srcdir, 0o755)

	t10 := tgz(t, "tool-1.0", map[string]string{"version": "1.0\n"})
	t11 := tgz(t, "tool-1.1", map[string]string{"version": "1.1\n"})
	t12 := tgz(t, "tool-1.2", map[string]string{"version": "1.2\n"})
	gdist := func(name string, b []byte) string { return fmt.Sprintf("DIST %s %d SHA512 %s\n", name, len(b), sha(b)) }
	mu.Lock()
	files["/dl/tool-1.1.tar.gz"], files["/dl/tool-1.2.tar.gz"] = t11, t12
	manifest = gdist("tool-1.0.tar.gz", t10)
	sources = fmt.Sprintf("SHA512 (tool-1.0.tar.gz) = %s\n", sha(t10))
	mu.Unlock()
	os.WriteFile(filepath.Join(srcdir, "tool-1.0.tar.gz"), t10, 0o644)
	s0 := sha256.Sum256(t10)
	rdir := filepath.Join(e.Root, "etc", "recipes", "tool")
	os.MkdirAll(rdir, 0o755)
	recipeFile := filepath.Join(rdir, "recipe.toml")
	os.WriteFile(recipeFile, []byte(`version = "1.0"
source = "`+srv.URL+`/dl/tool-1.0.tar.gz"
sha256 = "`+hex.EncodeToString(s0[:])+`"
cache = "`+filepath.Join(srcdir, "tool-1.0.tar.gz")+`"
upstream = "gentoo:app-misc/tool"
checksums = "fedora:tool"
`), 0o644)
	os.WriteFile(filepath.Join(rdir, "build.toml"), []byte(`steps = """
mkdir -p $DESTDIR$PREFIX/bin
printf '#!/bin/sh\necho %s\n' "$(cat version)" > $DESTDIR$PREFIX/bin/tool
chmod 755 $DESTDIR$PREFIX/bin/tool
"""
`), 0o644)
	read := func() string { b, _ := os.ReadFile(recipeFile); return string(b) }
	current := func() string { l, _ := os.Readlink(filepath.Join(sys, "opt", "tool", "current")); return l }
	e.run("build", "--native", "recipe:tool", "-y")

	// 1.1 released (Gentoo lists it), Fedora not yet: wait
	mu.Lock()
	manifest += gdist("tool-1.1.tar.gz", t11)
	mu.Unlock()
	out := e.run("upgrade", "--no-native", "--builds", "-y")
	mustContain(t, out, "waiting for Fedora's sources for tool")
	if current() != "1.0" {
		t.Fatalf("built before Fedora listed it:\n%s", out)
	}
	// Fedora lists it: built, and recorded
	mu.Lock()
	sources += fmt.Sprintf("SHA512 (tool-1.1.tar.gz) = %s\n", sha(t11))
	mu.Unlock()
	out = e.run("upgrade", "--no-native", "--builds", "-y")
	mustContain(t, out, "SHA512 in Fedora's sources for tool (as tool-1.1.tar.gz)")
	if current() != "1.1" {
		t.Fatalf("not built after Fedora listed it:\n%s", out)
	}
	mustContain(t, e.run("opt", "builds"), "Fedora")
	// Fedora lists 1.2 with other contents: refused
	mu.Lock()
	manifest += gdist("tool-1.2.tar.gz", t12)
	sources += fmt.Sprintf("SHA512 (tool-1.2.tar.gz) = %s\n", sha([]byte("what Fedora saw")))
	mu.Unlock()
	out, _ = e.try("upgrade", "--no-native", "--builds", "-y")
	mustContain(t, out, "Fedora's sources for tool has no file with this hash")
	if current() != "1.1" || !strings.Contains(read(), `version = "1.1"`) {
		t.Fatalf("a file Fedora does not know was built:\n%s", out)
	}

	// blfs:ID: the book's MD5 (the book as lpm blfs update leaves it)
	m := md5.Sum(t12)
	book := &blfs.Book{Release: "12.9", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"tool": {ID: "tool", Name: "tool", Version: "1.2", URL: srv.URL + "/dl/tool-1.2.tar.gz", MD5: hex.EncodeToString(m[:])},
	}}
	if err := book.Save(filepath.Join(e.Root, "cache", "blfs", "index.gob.gz")); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(recipeFile, []byte(strings.Replace(read(), `checksums = "fedora:tool"`, `checksums = "blfs:tool"`, 1)), 0o644)
	out = e.run("recipes", "bump", "tool", "1.2")
	mustContain(t, out, "MD5 in the BLFS 12.9 book (tool) (as tool-1.2.tar.gz) (MD5: a weak hash)")
	mustContain(t, read(), `version = "1.2"`)
	// a bad id is refused when the recipe is read
	os.WriteFile(recipeFile, []byte(strings.Replace(read(), `checksums = "blfs:tool"`, `checksums = "fedora:bad/name"`, 1)), 0o644)
	if out, err := e.try("recipes", "check", "tool"); err == nil || !strings.Contains(out, "want fedora:PACKAGE") {
		t.Fatalf("fedora:bad/name accepted:\n%s", out)
	}
}
