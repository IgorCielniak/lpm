package e2e

import (
	"crypto/md5"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// TestSysAdoptParts: a package of a BLFS page of several packages (Xorg
// Libraries) is adopted on its own, with --from book+archive: the book's
// lists for what is built (the library), its verified source archive for
// what is copied (the header); not the autotools helper automake installed
// too. Its recipe is written from the part: its own download, the loop's
// steps with what runs as root recorded for the install step. The page
// itself is not adopted.
func TestSysAdoptParts(t *testing.T) {
	header := "/* foo.h */\n#define FOO 1\n"
	guess := "#! /bin/sh\n# config.guess\n"
	src := tgz(t, "libFoo-1.0", map[string]string{"include/X11/foo.h": header, "config.guess": guess, "src/foo.c": "int foo;\n"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/lib/libFoo-1.0.tar.gz" {
			w.Write(src)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_NATIVE=lfs", "LPM_GENTOO_SEARCH="+srv.URL+"/none", "LPM_FEDORA_SRC="+srv.URL+"/none")
	root := t.TempDir()
	e.vars = append(e.vars, "LPM_SYS_ROOT="+root)
	for p, c := range map[string]string{"/usr/lib/libFoo.so.1.0.0": "elf", "/usr/include/X11/foo.h": header, "/usr/share/automake-1.18/config.guess": guess,
		"/usr/lib/pkgconfig/foo.pc": "Name: foo\nVersion: 1.0\nLibs: -L${libdir} -lFoo\n"} {
		os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(root, p), []byte(c), 0o644)
	}
	os.Symlink("libFoo.so.1.0.0", filepath.Join(root, "usr/lib/libFoo.so.1"))
	m := md5.Sum(src)
	book := &blfs.Book{Release: "13.1", Kind: "blfs", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"xorg7-lib": {ID: "xorg7-lib", Name: "Xorg Libraries", Title: "Xorg Libraries", URL: srv.URL + "/lib/", Parts: []string{"libfoo"}},
		"libfoo": {ID: "libfoo", Name: "libFoo", Version: "1.0", Title: "libFoo-1.0", Group: "xorg7-lib", URL: srv.URL + "/lib/libFoo-1.0.tar.gz",
			MD5: hex.EncodeToString(m[:]), Libraries: []string{"libFoo.so"},
			Steps: []blfs.Step{{Cmd: "package=libFoo-1.0.tar.gz\nas_root() { echo \"cd '$PWD' && $*\" >> .lpm-as-root; }\n./configure $XORG_CONFIG\nmake\nas_root make install"},
				{Root: true, Cmd: blfs.AsRootInstall}},
			After: []blfs.Step{{Root: true, Cmd: "rm -f $XORG_PREFIX/bin/xkeystone"}}},
	}}
	for _, b := range []*blfs.Book{book, {Release: "13.1", Kind: "lfs", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{}}} {
		os.MkdirAll(filepath.Join(e.Root, "cache", b.Kind), 0o755)
		if err := b.Save(filepath.Join(e.Root, "cache", b.Kind, "index.gob.gz")); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(root, "var/lib"), 0o755)

	if out, err := e.try("sys", "adopt", "--from", "book", "xorg7-lib"); err == nil {
		t.Errorf("the page of several packages was adopted:\n%s", out)
	} else {
		mustContain(t, out, "a page of several packages, each with its own version: adopt them one by one (libfoo)")
	}
	// the book alone: what it lists (the library, its .pc), not the header
	mustContain(t, e.run("sys", "adopt", "--from", "book", "-n", "libfoo"), "would record 3 paths from the BLFS book's lists (3)")
	out := e.run("sys", "adopt", "--from", "book+archive", "libfoo")
	mustContain(t, out, "recorded 4 paths from the BLFS book's lists (3) and its archive (1 of its 3 files")
	files := e.run("sys", "files", "libfoo")
	mustContain(t, files, "/usr/lib/libFoo.so.1.0.0")
	mustContain(t, files, "/usr/include/X11/foo.h")
	mustLack(t, files, "config.guess")
	bt, _ := os.ReadFile(filepath.Join(e.Root, "etc", "recipes", "libfoo", "build.toml"))
	mustContain(t, string(bt), "as_root make install")
	mustContain(t, string(bt), "install = '''\n"+blfs.AsRootInstall)
	rec, _ := os.ReadFile(filepath.Join(e.Root, "etc", "recipes", "libfoo", "recipe.toml"))
	mustContain(t, string(rec), "libFoo-1.0.tar.gz")
}
