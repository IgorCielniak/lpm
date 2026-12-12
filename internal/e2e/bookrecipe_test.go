package e2e

import (
	"crypto/md5"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// TestRecipeFromBook: lpm recipes new NAME --from lfs:ID writes a system
// recipe from the LFS book: the download checked against the book's MD5
// (a wrong one is refused), the patch in files/ with the steps pointing at
// it, the build as steps and the install as install.
func TestRecipeFromBook(t *testing.T) {
	src := tgz(t, "tool-1.0", map[string]string{"configure": "#!/bin/sh\n"})
	patch := []byte("--- a\n+++ b\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/tool-1.0.tar.xz":
			w.Write(src)
		case "/patches/tool-1.0-fix-1.patch":
			w.Write(patch)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	e := newEnv(t, "LPM_GENTOO_SEARCH="+srv.URL+"/none", "LPM_FEDORA_SRC="+srv.URL+"/none")
	e.run("list")
	m := md5.Sum(src)
	book := &blfs.Book{Release: "13.1-systemd", Kind: "lfs", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"tool": {ID: "tool", Name: "tool", Version: "1.0", Title: "8.1. Tool-1.0", URL: srv.URL + "/dl/tool-1.0.tar.xz", MD5: hex.EncodeToString(m[:]),
			Extra: []string{srv.URL + "/patches/tool-1.0-fix-1.patch"},
			Steps: []blfs.Step{{Cmd: "patch -Np1 -i ../tool-1.0-fix-1.patch"}, {Cmd: "./configure --prefix=/usr &&\nmake"},
				{Cmd: "meson setup build \\\n      --prefix=/usr &&\nninja -C build"},
				{Cmd: "make check", Test: true}, {Cmd: "make install"}, {Cmd: "mv -v /usr/bin/tool /usr/sbin"}}},
		"bad": {ID: "bad", Name: "bad", Version: "1.0", URL: srv.URL + "/dl/tool-1.0.tar.xz", MD5: strings.Repeat("0", 32),
			Steps: []blfs.Step{{Cmd: "make"}, {Cmd: "make install"}}},
	}}
	dir := filepath.Join(e.Root, "cache", "lfs")
	os.MkdirAll(dir, 0o755)
	if err := book.Save(filepath.Join(dir, "index.gob.gz")); err != nil {
		t.Fatal(err)
	}
	out := e.dryCheck("recipes new", []string{e.Root}, "recipes", "new", "tool", "--from", "lfs:tool")
	mustContain(t, out, `target = "system"`)
	out = e.run("recipes", "new", "tool", "--from", "lfs:tool")
	rdir := filepath.Join(e.Root, "etc", "recipes", "tool")
	rec, _ := os.ReadFile(filepath.Join(rdir, "recipe.toml"))
	bt, _ := os.ReadFile(filepath.Join(rdir, "build.toml"))
	for _, want := range []string{`version = "1.0"`, `target = "system"`, `checksums = "lfs:tool"`, `upstream = "lfs:tool"`, "MD5 in the LFS 13.1-systemd book"} {
		mustContain(t, string(rec), want)
	}
	if got, _ := os.ReadFile(filepath.Join(rdir, "files", "tool-1.0-fix-1.patch")); string(got) != string(patch) {
		t.Errorf("patch in files/: %q", got)
	}
	mustContain(t, string(bt), "patch -Np1 -i "+filepath.Join(rdir, "files", "tool-1.0-fix-1.patch"))
	mustContain(t, string(bt), "steps = '''\npatch")
	mustContain(t, string(bt), "install = '''\nmake install\n\nmv -v /usr/bin/tool /usr/sbin\n'''")
	mustLack(t, string(bt), "make check")
	mustContain(t, string(bt), "meson setup --libdir=lib build \\\n      --prefix=/usr") // the book leaves it to meson
	mustContain(t, e.run("recipes", "check", "tool"), "tool 1.0")
	// the book's MD5 does not match the download: nothing written
	if out, err := e.try("recipes", "new", "bad", "--from", "lfs:bad"); err == nil {
		t.Fatalf("a download with another MD5 made a recipe:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(e.Root, "etc", "recipes", "bad")); err == nil {
		t.Fatal("a recipe directory for the refused download")
	}
	if out, err := e.try("recipes", "new", "x", "--from", "lfs:nothere"); err == nil || !strings.Contains(out, "has no package nothere") {
		t.Fatalf("an unknown book package:\n%s", out)
	}
}

// TestSysOverlayInstall (as root only: namespaces): a system recipe with
// install steps that write absolute paths (as the books' do) is installed
// from what they wrote over an overlay of /, into the private root; the
// real /usr is untouched; adopt records it the same way.
func TestSysOverlayInstall(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root (a mount namespace)")
	}
	s := newSysEnv(t)
	s.release("ovl", "1.0")
	s.recipe("ovl", "1.0")
	name := "lpm-e2e-ovl-" + hex.EncodeToString([]byte(t.Name()))[:8]
	os.WriteFile(filepath.Join(s.rdirs, "ovl", "build.toml"), []byte(`steps = """
mkdir -p build && cd build && echo built > out
echo "DESTDIR=$DESTDIR" > destdir
"""
install = """
install -Dm755 /dev/null /usr/bin/`+name+`
cp out /usr/share/`+name+`.txt
echo conf > /etc/`+name+`.conf
cp destdir /usr/share/`+name+`.destdir
mkdir -v /usr/share
ln -sv `+name+`.txt /usr/share/`+name+`.link
ln -sv `+name+`.destdir /usr/share/`+name+`.link
"""
`), 0o644)
	out := s.run("sys", "install", "ovl", "-y")
	// mkdir of a directory that is there, ln over a link that is there (the books' steps
	// over a system that has the package already)
	mustContain(t, out, "ovl 1.0: 5 added")
	// no DESTDIR in the build's environment: one it recorded (bc's configure)
	// would send the install past the overlay
	if d := s.file("usr/share/" + name + ".destdir"); d != "DESTDIR=\n" {
		t.Errorf("the build saw %q", d)
	}
	if s.file("usr/share/"+name+".txt") != "built\n" || s.file("etc/"+name+".conf") != "conf\n" {
		t.Fatalf("not installed into the private root:\n%s", out)
	}
	for _, real := range []string{"/usr/bin/" + name, "/usr/share/" + name + ".txt", "/etc/" + name + ".conf"} {
		if _, err := os.Lstat(real); err == nil {
			os.Remove(real)
			t.Fatalf("the overlay install wrote the real %s", real)
		}
	}
	s.run("sys", "undo", "-y")
	if s.file("usr/share/"+name+".txt") != "<missing>" {
		t.Error("undo left the file")
	}
	// adopt from install steps: the private root has the files from before
	os.WriteFile(filepath.Join(s.root, "usr/share/"+name+".txt"), []byte("built\n"), 0o644)
	out = s.run("sys", "adopt", "ovl", "-y")
	mustContain(t, out, "adopted ovl 1.0: 1 path recorded")
	mustContain(t, out, "4 files the build has are not on this system")
}
