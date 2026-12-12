package e2e

import (
	"crypto/md5"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// TestAdoptPushesRecipes: lpm opt adopt and lpm sys adopt push the recipes
// as a build does, once every changed recipe is in use at its version: after
// the /opt build is adopted the system recipe is not installed yet (not
// pushed); after it is adopted, both go.
func TestAdoptPushesRecipes(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	sources := t.TempDir()
	lateTar := tgz(t, "late-1.0", map[string]string{"x": "1"})
	e := newEnv(t, "LPM_NATIVE=lfs", "LPM_LFS_SOURCES="+sources, "LPM_GENTOO_SEARCH=http://127.0.0.1:1/s", "LPM_FEDORA_SRC=http://127.0.0.1:1/f")
	root := filepath.Join(e.Root, "sys")
	e.vars = append(e.vars, "LPM_SYS_ROOT="+root, "LPM_OPT_ROOT="+root)
	for p, c := range map[string]string{"/opt/foo/2.0/bin/foo": "#!/bin/sh\n", "/usr/bin/gzip": "gz", "/usr/share/doc/gzip-1.14/README": "r",
		"/usr/bin/late": "l", "/usr/share/doc/late-2.0/README": "r"} {
		os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
		os.WriteFile(filepath.Join(root, p), []byte(c), 0o755)
	}
	os.Symlink("2.0", filepath.Join(root, "opt/foo/current"))
	os.MkdirAll(filepath.Join(root, "var/lib"), 0o755)
	lfs := &blfs.Book{Release: "13.1", Kind: "lfs", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"gzip": {ID: "gzip", Name: "Gzip", Version: "1.14", URL: "https://x/gzip-1.14.tar.xz", Programs: []string{"gzip"}},
		"late": {ID: "late", Name: "Late", Version: "1.0", URL: "http://127.0.0.1:1/late-1.0.tar.gz", MD5: md5hex(lateTar), Programs: []string{"late"},
			Steps: []blfs.Step{{Cmd: "./configure --prefix=/usr &&\nmake"}, {Cmd: "make install"}}},
	}}
	for _, kind := range []string{"lfs", "blfs"} {
		os.MkdirAll(filepath.Join(e.Root, "cache", kind), 0o755)
		b := lfs
		if kind == "blfs" {
			b = &blfs.Book{Release: "13.1", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{}}
		}
		if err := b.Save(filepath.Join(e.Root, "cache", kind, "index.gob.gz")); err != nil {
			t.Fatal(err)
		}
	}
	rdir := filepath.Join(e.Root, "etc", "recipes")
	for name, extra := range map[string]string{"foo": "", "gzip": "target = \"system\"\nupstream = \"lfs:gzip\"\n"} {
		ver := map[string]string{"foo": "2.0", "gzip": "1.14"}[name]
		os.MkdirAll(filepath.Join(rdir, name), 0o755)
		os.WriteFile(filepath.Join(rdir, name, "recipe.toml"), []byte(`version = "`+ver+`"
source = "https://x/`+name+`-`+ver+`.tar.xz"
sha256 = "`+strings.Repeat("0", 64)+`"
verified = "test"
`+extra), 0o644)
	}
	bare := filepath.Join(t.TempDir(), "recipes.git")
	if out, err := exec.Command("git", "init", "-q", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	remote := func() string {
		out, _ := exec.Command("git", "-C", bare, "log", "--format=%s", "main").CombinedOutput()
		return string(out)
	}
	e.run("recipes", "repo", "init")
	e.run("recipes", "repo", "remote", bare)

	out := e.run("opt", "adopt", "foo")
	mustContain(t, out, "recipes not pushed: recipe gzip 1.14 is not installed yet")
	mustLack(t, remote(), "the recipes of this machine")
	out = e.run("sys", "adopt", "--from", "book", "gzip")
	mustContain(t, out, "recipes pushed to "+bare)
	mustContain(t, remote(), "the recipes of this machine")

	// a recipe written from the book and removed again (the installed
	// version cannot be verified): the removal is committed too, the
	// repository stays clean
	os.WriteFile(filepath.Join(sources, "late-1.0.tar.gz"), lateTar, 0o644)
	out, _ = e.try("sys", "adopt", "--from", "book", "late")
	mustContain(t, out, "the recipe was removed again")
	if st, _ := exec.Command("git", "-C", rdir, "status", "--porcelain").CombinedOutput(); len(st) != 0 {
		t.Errorf("the recipes repository is not clean after the removal:\n%s", st)
	}
	if lg, _ := exec.Command("git", "-C", rdir, "log", "--format=%s", "-1").CombinedOutput(); !strings.Contains(string(lg), "late: removed again") {
		t.Errorf("last commit: %s", lg)
	}
}

func md5hex(b []byte) string { s := md5.Sum(b); return hex.EncodeToString(s[:]) }
