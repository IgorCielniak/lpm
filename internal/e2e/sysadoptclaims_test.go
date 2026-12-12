package e2e

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// TestSysAdoptSettledClaims: a file two book lists name (LFS inetutils and
// BLFS traceroute both list /usr/bin/traceroute) goes to the package whose
// own files were installed when it was; installed at another time it stays
// left out. lpm sys adopt --again records an adopted package anew (nothing
// on disk changes) and lpm sys undo brings its old manifest back; a
// package lpm installed is not adopted over.
func TestSysAdoptSettledClaims(t *testing.T) {
	e := newEnv(t, "LPM_NATIVE=lfs")
	root := t.TempDir()
	e.vars = append(e.vars, "LPM_SYS_ROOT="+root)
	install := time.Date(2026, 11, 14, 14, 26, 19, 0, time.Local)
	files := map[string]time.Time{
		"/usr/bin/ping":                     install,
		"/usr/bin/telnet":                   install,
		"/usr/bin/traceroute":               install.Add(-5 * 24 * time.Hour), // first: not when inetutils was installed
		"/usr/share/doc/inetutils-2.8/NEWS": install,
		"/usr/lib/locale/locale-archive":    install, // a trigger's (not a package's): the dry run leaves it out too
	}
	for p, mt := range files {
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(p), 0o755)
		os.Chtimes(full, mt, mt)
	}
	lfs := &blfs.Book{Release: "13.1", Kind: "lfs", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"inetutils": {ID: "inetutils", Name: "Inetutils", Version: "2.8", URL: "https://x/inetutils-2.8.tar.xz", Programs: []string{"ping", "telnet", "traceroute"}, Paths: []string{"/usr/lib/locale/locale-archive"}},
	}}
	bb := &blfs.Book{Release: "13.1", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"traceroute": {ID: "traceroute", Name: "Traceroute", Version: "2.1.6", URL: "https://y/traceroute-2.1.6.tar.gz", Programs: []string{"traceroute"}},
	}}
	for kind, b := range map[string]*blfs.Book{"lfs": lfs, "blfs": bb} {
		os.MkdirAll(filepath.Join(e.Root, "cache", kind), 0o755)
		if err := b.Save(filepath.Join(e.Root, "cache", kind, "index.gob.gz")); err != nil {
			t.Fatal(err)
		}
	}
	rdir := filepath.Join(e.Root, "etc", "recipes", "inetutils")
	os.MkdirAll(rdir, 0o755)
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte("version = \"2.8\"\nsource = \"https://x/inetutils-2.8.tar.xz\"\nsha256 = \""+strings.Repeat("0", 64)+
		"\"\ntarget = \"system\"\nupstream = \"lfs:inetutils\"\nverified = \"test\"\n"), 0o644)
	os.MkdirAll(filepath.Join(root, "var/lib"), 0o755)
	files0 := e.run("sys", "adopt", "--from", "book", "inetutils")
	mustContain(t, files0, "1 path the lists of other installed software name too, left out")
	if strings.Contains(e.run("sys", "files", "inetutils"), "/usr/bin/traceroute") {
		t.Fatal("a file both lists name, installed days before inetutils, went to inetutils")
	}
	out, _ := e.try("sys", "adopt", "--from", "book", "inetutils")
	mustContain(t, out, "--again adopts it again")

	// installed with inetutils: its
	os.Chtimes(filepath.Join(root, "usr/bin/traceroute"), install, install)
	before := treeOf(t, root)
	// the dry run counts what the adoption records: not another package's file
	dry := e.run("sys", "adopt", "--from", "book", "--again", "-n", "inetutils")
	m := regexp.MustCompile(`would record (\d+) path`).FindStringSubmatch(dry)
	if m == nil {
		t.Fatalf("no count in the dry run:\n%s", dry)
	}
	out = e.run("sys", "adopt", "--from", "book", "--again", "inetutils")
	if !regexp.MustCompile(`recorded ` + m[1] + ` path`).MatchString(out) {
		t.Errorf("the dry run said %s paths; the adoption:\n%s", m[1], out)
	}
	mustContain(t, out, "inetutils 2.8")
	mustLack(t, out, "name too, left out")
	again := e.run("sys", "files", "inetutils")
	mustContain(t, again, "/usr/bin/traceroute")
	mustContain(t, again, "/usr/bin/ping") // its files of before are its again
	if treeOf(t, root) != before {
		t.Fatal("adopting again changed the system")
	}
	e.run("sys", "undo", "-y")
	if strings.Contains(e.run("sys", "files", "inetutils"), "/usr/bin/traceroute") {
		t.Fatal("undo did not bring the old manifest back")
	}
	mustContain(t, e.run("sys", "files", "inetutils"), "/usr/bin/ping")
}
