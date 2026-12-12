package e2e

import (
	"crypto/md5"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// TestSysAdoptVersion: lpm sys adopt --from book takes the installed
// version from what the system shows (lpm sys versions): when it is not the
// book's, the recipe written from the book is pointed at it, downloaded and
// verified as lpm recipes bump does; when that cannot be verified the
// recipe is removed again and nothing is recorded. No evidence: --version
// is asked for.
func TestSysAdoptVersion(t *testing.T) {
	sha := func(b []byte) string { s := sha512.Sum512(b); return hex.EncodeToString(s[:]) }
	t10 := tgz(t, "tool-1.0", map[string]string{"v": "1.0\n"})
	t11 := tgz(t, "tool-1.1", map[string]string{"v": "1.1\n"})
	o10 := tgz(t, "other-1.0", map[string]string{"v": "1.0\n"})
	o11 := tgz(t, "other-1.1", map[string]string{"v": "1.1\n"})
	l30 := tgz(t, "libz-3.0", map[string]string{"v": "3.0\n"})
	l31 := tgz(t, "libz-3.1", map[string]string{"v": "3.1\n"})
	old20 := tgz(t, "old-2.0", map[string]string{"v": "2.0\n"})
	old19 := tgz(t, "old-1.9", map[string]string{"v": "1.9\n"})
	arc10 := tgz(t, "arc-1.0", map[string]string{"v": "1.0\n"})
	arc11 := tgz(t, "arc-1.1", map[string]string{"v": "1.1\n"})
	var missingManifest atomic.Int32 // requests for a Manifest Gentoo does not have
	var libz31 atomic.Int32          // downloads of libz-3.1 (the copy in the sources directory is used)
	files := map[string][]byte{"/dl/tool-1.0.tar.gz": t10, "/dl/tool-1.1.tar.gz": t11, "/dl/other-1.0.tar.gz": o10, "/dl/other-1.1.tar.gz": o11,
		"/dl/libz-3.0.tar.gz": l30, "/dl/libz-3.1.tar.gz": l31, "/dl/old-2.0.tar.gz": old20, "/dl/old-1.9.tar.gz": old19,
		"/dl/arc-1.0.tar.gz": arc10, "/dl/arc-1.1.tar.gz": arc11}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search":
			fmt.Fprintf(w, `<a href="/packages/app-misc/%s">x</a>`, r.URL.Query().Get("q"))
		case "/gentoo/app-misc/tool/Manifest":
			fmt.Fprintf(w, "DIST tool-1.0.tar.gz %d SHA512 %s\nDIST tool-1.1.tar.gz %d SHA512 %s\n", len(t10), sha(t10), len(t11), sha(t11))
		case "/gentoo/app-misc/other/Manifest": // not the installed 1.1
			fmt.Fprintf(w, "DIST other-1.0.tar.gz %d SHA512 %s\n", len(o10), sha(o10))
		case "/fedora/old/raw/rawhide/f/sources": // the book's 2.0; the installed 1.9 is in an older Fedora's branch
			fmt.Fprintf(w, "SHA512 (old-2.0.tar.gz) = %s\n", sha(old20))
		case "/arch/arc/-/raw/1.1-2/PKGBUILD": // only Arch has the installed 1.1 (its second build)
			fmt.Fprintf(w, "pkgname=arc\npkgver=1.1\npkgrel=2\nsha512sums=('%s'\n            'SKIP')\n", sha(arc11))
		case "/fedora/api/0/rpms/old/git/branches":
			fmt.Fprint(w, `{"branches": ["f39", "f41", "f42", "rawhide", "epel9"]}`)
		case "/fedora/old/raw/f41/f/sources":
			fmt.Fprintf(w, "SHA512 (old-1.9.tar.gz) = %s\n", sha(old19))
		case "/fedora/libz/raw/rawhide/f/sources": // only the installed 3.1, not the book's 3.0 (pcre2 10.49)
			fmt.Fprintf(w, "SHA512 (libz-3.1.tar.gz) = %s\n", sha(l31))
		case "/dl/libz-3.1.tar.gz":
			libz31.Add(1)
			w.Write(l31)
		case "/gentoo/app-misc/libz/Manifest":
			missingManifest.Add(1)
			http.NotFound(w, r)
		default:
			if b, ok := files[r.URL.Path]; ok {
				w.Write(b)
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	sources := t.TempDir()
	os.WriteFile(filepath.Join(sources, "libz-3.1.tar.gz"), l31, 0o644)
	e := newEnv(t, "LPM_NATIVE=lfs", "LPM_LFS_SOURCES="+sources, "LPM_GENTOO_SEARCH="+srv.URL+"/search", "LPM_GENTOO_REPO="+srv.URL+"/gentoo", "LPM_FEDORA_SRC="+srv.URL+"/fedora", "LPM_ARCH_PKG="+srv.URL+"/arch")
	root := t.TempDir()
	e.vars = append(e.vars, "LPM_SYS_ROOT="+root)
	for _, p := range []string{"/usr/bin/tool", "/usr/bin/other", "/usr/bin/plain", "/usr/share/doc/tool-1.1/README", "/usr/share/doc/other-1.1/README",
		"/usr/bin/libz", "/usr/share/doc/libz-3.1/README", "/usr/bin/old", "/usr/share/doc/old-1.9/README",
		"/usr/bin/arc", "/usr/share/doc/arc-1.1/README"} {
		os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(root, p), []byte(p), 0o755)
	}
	md := func(b []byte) string { m := md5.Sum(b); return hex.EncodeToString(m[:]) }
	steps := []blfs.Step{{Cmd: "./configure --prefix=/usr &&\nmake"}, {Cmd: "make install"}}
	book := &blfs.Book{Release: "13.1", Kind: "lfs", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"tool":  {ID: "tool", Name: "Tool", Version: "1.0", URL: srv.URL + "/dl/tool-1.0.tar.gz", MD5: md(t10), Programs: []string{"tool"}, Steps: steps},
		"other": {ID: "other", Name: "Other", Version: "1.0", URL: srv.URL + "/dl/other-1.0.tar.gz", MD5: md(o10), Programs: []string{"other"}, Steps: steps},
		"plain": {ID: "plain", Name: "Plain", Version: "2.0", URL: srv.URL + "/dl/plain-2.0.tar.gz", Programs: []string{"plain"}, Steps: steps},
		"libz":  {ID: "libz", Name: "Libz", Version: "3.0", URL: srv.URL + "/dl/libz-3.0.tar.gz", MD5: md(l30), Programs: []string{"libz"}, Steps: steps},
		"arc":   {ID: "arc", Name: "Arc", Version: "1.0", URL: srv.URL + "/dl/arc-1.0.tar.gz", MD5: md(arc10), Programs: []string{"arc"}, Steps: steps},
		"old":   {ID: "old", Name: "Old", Version: "2.0", URL: srv.URL + "/dl/old-2.0.tar.gz", MD5: md(old20), Programs: []string{"old"}, Steps: steps},
	}}
	for _, b := range []*blfs.Book{book, {Release: "1", Kind: "blfs", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{}}} {
		os.MkdirAll(filepath.Join(e.Root, "cache", b.Kind), 0o755)
		if err := b.Save(filepath.Join(e.Root, "cache", b.Kind, "index.gob.gz")); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(root, "var/lib"), 0o755)

	v := e.run("sys", "versions")
	mustContain(t, v, "1.1")
	mustContain(t, v, "/usr/share/doc/tool-1.1")
	mustContain(t, v, "no evidence")

	out := e.dryCheck("sys adopt", []string{e.Root, root}, "sys", "adopt", "--from", "book", "tool")
	mustContain(t, out, "point it at 1.1")

	out, err := e.try("sys", "adopt", "--from", "book", "tool", "other", "plain")
	if err == nil {
		t.Errorf("the batch with failures succeeded:\n%s", out)
	}
	mustContain(t, out, "the book has 1.0, this system 1.1")
	mustContain(t, out, "the recipe was removed again")
	mustContain(t, out, "give it with --version")
	rec, err := os.ReadFile(filepath.Join(e.Root, "etc", "recipes", "tool", "recipe.toml"))
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, string(rec), `version = "1.1"`)
	mustContain(t, string(rec), "tool-1.1.tar.gz")
	mustContain(t, e.run("sys", "info", "tool"), "1.1")
	if _, err := os.Stat(filepath.Join(e.Root, "etc", "recipes", "other")); err == nil {
		t.Error("the recipe that could not be pointed at the installed version was kept")
	}
	if _, err := e.try("sys", "info", "other"); err == nil {
		t.Error("other was recorded")
	}

	// the book (MD5 of its 3.0) cannot verify the installed 3.1; Fedora,
	// which lists 3.1, does and becomes the recipe's checksums
	out = e.run("sys", "adopt", "--from", "book", "libz")
	mustContain(t, out, "the book lists only 3.0; trying fedora:libz")
	mustContain(t, out, "libz-3.1.tar.gz (not downloaded; checked as a download)")
	if n := libz31.Load(); n != 0 {
		t.Errorf("libz-3.1 was downloaded %d times; the sources directory has it", n)
	}
	rec, err = os.ReadFile(filepath.Join(e.Root, "etc", "recipes", "libz", "recipe.toml"))
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, string(rec), `version = "3.1"`)
	mustContain(t, string(rec), `checksums = "fedora:libz"`)
	mustContain(t, string(rec), "SHA512 in Fedora")
	mustContain(t, e.run("sys", "info", "libz"), "3.1")
	// lpm sys audit: the recipe as adopted matches; one pointing at
	// another version does not
	mustContain(t, e.run("sys", "audit", "libz"), "libz 3.1")
	recFile := filepath.Join(e.Root, "etc", "recipes", "libz", "recipe.toml")
	b, _ := os.ReadFile(recFile)
	os.WriteFile(recFile, []byte(strings.Replace(string(b), `version = "3.1"`, `version = "3.2"`, 1)), 0o644)
	out, err = e.try("sys", "audit", "libz")
	if err == nil {
		t.Errorf("the audit of a recipe at another version succeeded:\n%s", out)
	}
	mustContain(t, out, "the recipe builds 3.2, the system has 3.1")
	os.WriteFile(recFile, b, 0o644)
	// older than the book, gone from Fedora's rawhide: an older release's branch has it
	out = e.run("sys", "adopt", "--from", "book", "old")
	mustContain(t, out, "Fedora's sources for old (f41)")
	mustContain(t, e.run("sys", "info", "old"), "1.9")
	// only Arch's PKGBUILD of that release (tagged 1.1-2) has its checksum
	out = e.run("sys", "adopt", "--from", "book", "arc")
	mustContain(t, out, "Arch's PKGBUILD of arc (1.1-2)")
	rec, _ = os.ReadFile(filepath.Join(e.Root, "etc", "recipes", "arc", "recipe.toml"))
	mustContain(t, string(rec), `checksums = "arch:arc"`)
	// looked up twice (writing the recipe, then the fallback), not retried
	if n := missingManifest.Load(); n > 2 {
		t.Errorf("a Manifest Gentoo does not have was asked for %d times (retried)", n)
	}
}
