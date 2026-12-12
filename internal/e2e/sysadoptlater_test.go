package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// TestSysAdoptBookLater: a book package's directory has files other
// software put there later (D-Bus's services directory, glibc's
// /usr/include/sys): those, much newer than the files the book names, are
// left out (reported, -v lists them) and stay unowned; one another
// package's list names goes to that package alone. A file the lists name is
// recorded whatever its age (and does not move what counts as the package's
// install time), and so is one of the package's own install. A file much
// older than the package's is its own when its source archive or one of its
// recipe's [extra] archives has it (an
// install that kept the archive's times), else left out (other software's
// that kept its own time). A program's man pages are sections 1, 6 and 8.
// Nothing in /boot.
func TestSysAdoptBookLater(t *testing.T) {
	e := newEnv(t, "LPM_NATIVE=lfs")
	root := t.TempDir()
	e.vars = append(e.vars, "LPM_SYS_ROOT="+root)
	install := time.Date(2026, 11, 14, 14, 0, 0, 0, time.Local)
	files := map[string]time.Time{
		"/usr/bin/dbus-daemon":                            install,
		"/usr/share/man/man1/dbus-daemon.1":               install,
		"/usr/bin/dbus-late-named":                        install.Add(30 * 24 * time.Hour), // named: its age does not matter
		"/usr/share/dbus-1/session.conf":                  install.Add(-time.Minute),
		"/usr/share/dbus-1/system.conf":                   install.Add(2 * time.Hour), // the same install
		"/usr/share/dbus-1/services/org.a11y.Bus.service": install.Add(4 * 24 * time.Hour),
		"/usr/share/dbus-1/services/blueman.service":      install.Add(27 * 24 * time.Hour),
		"/usr/bin/at-spi-bus-launcher":                    install.Add(4 * 24 * time.Hour),
		"/usr/share/doc/dbus-1.16.2/README":               install, // the installed versions
		"/usr/share/doc/at-spi2-core-2.62.0/README":       install.Add(4 * 24 * time.Hour),
		"/usr/include/dbus-1.0/dbus/dbus-bus.h":           install.Add(-60 * 24 * time.Hour),  // its archive's time: in its archive
		"/usr/share/dbus-1/its/gtkbuilder.its":            install.Add(-200 * 24 * time.Hour), // gtk3's, its own time
		"/usr/share/man/man8/dbus-daemon.8":               install,
		"/usr/share/man/man2/dbus-daemon.2":               install,                           // a man-pages page of the same name
		"/boot/dbus/grubenv":                              install,                           // /boot: grub-install's, the kernels'
		"/usr/share/dbus-1/early.conf":                    install.Add(-3 * 24 * time.Hour),  // installed in two goes: its own
		"/usr/include/dbus-1.0/dbus/doc.html":             install.Add(-90 * 24 * time.Hour), // in its [extra] archive
	}
	for p, mt := range files {
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(p), 0o644)
		os.Chtimes(full, mt, mt)
	}
	lfs := &blfs.Book{Release: "13.1", Kind: "lfs", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"dbus": {ID: "dbus", Name: "D-Bus", Version: "1.16.2", URL: "https://x/dbus-1.16.2.tar.xz",
			Programs: []string{"dbus-daemon", "dbus-late-named"}, Directories: []string{"/usr/share/dbus-1", "/usr/include/dbus-1.0", "/boot/dbus"}},
	}}
	blfsBook := &blfs.Book{Release: "13.1", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"at-spi2-core": {ID: "at-spi2-core", Name: "At-Spi2 Core", Version: "2.62.0", URL: "https://y/at-spi2-core-2.62.0.tar.xz",
			Programs: []string{"at-spi-bus-launcher"}, Paths: []string{"/usr/share/dbus-1/services/org.a11y.Bus.service"}},
	}}
	for kind, b := range map[string]*blfs.Book{"lfs": lfs, "blfs": blfsBook} {
		os.MkdirAll(filepath.Join(e.Root, "cache", kind), 0o755)
		if err := b.Save(filepath.Join(e.Root, "cache", kind, "index.gob.gz")); err != nil {
			t.Fatal(err)
		}
	}
	arc := filepath.Join(t.TempDir(), "dbus-1.16.2.tar.gz")
	tarball := tgz(t, "dbus-1.16.2", map[string]string{"dbus/dbus-bus.h": "/usr/include/dbus-1.0/dbus/dbus-bus.h", "dbus/other.h": "x"})
	os.WriteFile(arc, tarball, 0o644)
	arcSum := sha256.Sum256(tarball)
	docs := filepath.Join(t.TempDir(), "dbus-docs-1.16.2.tar.gz")
	docBall := tgz(t, "html", map[string]string{"doc.html": "/usr/include/dbus-1.0/dbus/doc.html"})
	os.WriteFile(docs, docBall, 0o644)
	docSum := sha256.Sum256(docBall)
	rdir := filepath.Join(e.Root, "etc", "recipes")
	for name, up := range map[string]string{"dbus": "lfs:dbus", "at-spi2-core": "blfs:at-spi2-core"} {
		ver := map[string]string{"dbus": "1.16.2", "at-spi2-core": "2.62.0"}[name]
		os.MkdirAll(filepath.Join(rdir, name), 0o755)
		src, sum := "https://x/"+name+"-"+ver+".tar.xz", strings.Repeat("0", 64)
		if name == "dbus" {
			src, sum = "https://x/dbus-1.16.2.tar.gz\"\ncache = \""+arc, hex.EncodeToString(arcSum[:])
		}
		extra := ""
		if name == "dbus" {
			extra = "[extra]\ndocs = [\"https://x/dbus-docs-1.16.2.tar.gz\", \"" + hex.EncodeToString(docSum[:]) + "\", \"" + docs + "\"]\n"
		}
		os.WriteFile(filepath.Join(rdir, name, "recipe.toml"), []byte(`version = "`+ver+`"
source = "`+src+`"
sha256 = "`+sum+`"
target = "system"
upstream = "`+up+`"
verified = "test"
`+extra), 0o644)
	}
	os.MkdirAll(filepath.Join(root, "var/lib"), 0o755)
	before := treeOf(t, root)

	out := e.run("sys", "adopt", "--from", "book", "-n", "-v", "dbus")
	mustContain(t, out, "left out, installed later than its files: /usr/share/dbus-1/services/blueman.service")
	mustContain(t, out, "2 paths below its directories installed later than its files (other software's), left out")
	mustContain(t, out, "left out, older than its files and not in its source archive: /usr/share/dbus-1/its/gtkbuilder.its")
	mustContain(t, out, "1 path below its directories older than its files and not in its source archive, left out")
	out = e.run("sys", "adopt", "--from", "book", "dbus", "at-spi2-core")
	mustContain(t, out, "adopted 2 of 2")
	if d := treeOf(t, root); d != before {
		t.Fatalf("adopting changed the system:\nbefore:\n%s\nafter:\n%s", before, d)
	}
	dbus := e.run("sys", "files", "dbus")
	for _, want := range []string{"/usr/bin/dbus-daemon", "/usr/bin/dbus-late-named", "/usr/share/dbus-1/session.conf", "/usr/share/dbus-1/system.conf",
		"/usr/include/dbus-1.0/dbus/dbus-bus.h", "/usr/share/man/man8/dbus-daemon.8", "/usr/share/dbus-1/early.conf",
		"/usr/include/dbus-1.0/dbus/doc.html"} {
		mustContain(t, dbus, want)
	}
	mustLack(t, dbus, "gtkbuilder.its")
	mustLack(t, dbus, "dbus-daemon.2")
	mustLack(t, dbus, "/boot")
	mustLack(t, dbus, "blueman.service")
	mustLack(t, dbus, "org.a11y.Bus.service")
	mustContain(t, e.run("sys", "files", "at-spi2-core"), "/usr/share/dbus-1/services/org.a11y.Bus.service")
	mustContain(t, e.run("sys", "unowned", "/usr/share/dbus-1"), "blueman.service")
}
