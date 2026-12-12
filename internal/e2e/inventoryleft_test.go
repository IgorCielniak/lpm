package e2e

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// TestInventoryLeftovers: besides the book packages, lpm inventory names
// software with an install record no package has, real files in
// /usr/local (not an /opt build's links, not a trigger's), and the files no
// package owns by directory; the modules of a kernel in /boot are the
// kernel's, lpm's own /etc/lpm is lpm's. lpm doctor shows the triggers and
// the site files.
func TestInventoryLeftovers(t *testing.T) {
	e := newEnv(t, "LPM_NATIVE=lfs")
	root := t.TempDir()
	kroot := t.TempDir()
	e.vars = append(e.vars, "LPM_SYS_ROOT="+root, "LPM_KERNEL_ROOT="+kroot, "LPM_KERNEL_RUNNING=7.0-x")
	site := "/usr/lib/python3.14/site-packages"
	for p, c := range map[string]string{
		site + "/pip-26.0.dist-info/METADATA":             "Name: pip\nVersion: 26.0\n",
		site + "/pip-26.0.dist-info/RECORD":               "pip/__init__.py,,\npip-26.0.dist-info/METADATA,,\npip-26.0.dist-info/RECORD,,\n",
		site + "/pip/__init__.py":                         "",
		"/usr/local/man/man1/tree.1":                      "by hand",
		"/usr/local/share/icons/hicolor/icon-theme.cache": "made",
		"/usr/share/zoneinfo/UTC":                         "z",
		"/usr/share/zoneinfo/Europe/Warsaw":               "z",
		"/usr/lib/modules/7.0-x/kernel/a.ko":              "m",
		"/usr/lib/modules/6.0-gone/kernel/b.ko":           "m",
		"/boot/vmlinuz-7.0-x":                             "k",
		"/etc/lpm/recipes/x/recipe.toml":                  "r",
		"/etc/ld.so.cache":                                "c",
		"/usr/lib/libz.so.1":                              "l",
	} {
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(c), 0o644)
	}
	later := time.Now().Add(time.Minute) // made after the library (the map has no order)
	os.Chtimes(filepath.Join(root, "etc/ld.so.cache"), later, later)
	os.MkdirAll(filepath.Join(root, "usr/local/bin"), 0o755)
	os.Symlink("/opt/tool/current/bin/tool", filepath.Join(root, "usr/local/bin/tool"))
	for _, k := range []string{"lfs", "blfs"} {
		os.MkdirAll(filepath.Join(e.Root, "cache", k), 0o755)
		(&blfs.Book{Release: "13.1", Kind: k, Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{}}).Save(filepath.Join(e.Root, "cache", k, "index.gob.gz"))
	}
	out, _ := e.try("inventory", "--offline")
	mustContain(t, out, "1 Python packages with a RECORD (lpm sys adopt --from records NAME...):\n      pip")
	mustContain(t, out, "1 real file in /usr/local not linked from an /opt build")
	mustContain(t, out, "      /usr/local/man/man1/tree.1\n")
	mustLack(t, out, "icon-theme.cache")
	mustContain(t, out, "files in /usr and /etc no package owns yet, in 4 directories")
	mustContain(t, out, "      2  /usr/share/zoneinfo\n")
	mustContain(t, out, "      1  /usr/lib/modules\n") // the gone kernel's module
	mustLack(t, out, "/etc/lpm")
	mustLack(t, out, "/etc/ld.so.cache")
	e.run("sys", "adopt", "--from", "records", "pip") // its RECORD names directories too: no package's alone
	out, _ = e.try("inventory", "--offline")
	mustLack(t, out, "Python packages with a RECORD")
	mustContain(t, e.run("sys", "owner", "/usr/lib/modules/7.0-x/kernel/a.ko"), "kernel 7.0-x (lpm kernel)")
	if out, err := e.try("sys", "owner", "/usr/lib/modules/6.0-gone/kernel/b.ko"); err == nil {
		t.Errorf("the module of a kernel not in /boot has an owner: %s", out)
	}

	doc, _ := e.try("doctor", "--offline")
	mustContain(t, doc, "system packages: 1") // pip
	mustContain(t, doc, "triggers: what they make is current")
	os.WriteFile(filepath.Join(root, "usr/lib/libnew.so.1"), []byte("l"), 0o644)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(root, "etc/ld.so.cache"), old, old)
	mustContain(t, func() string { d, _ := e.try("doctor", "--offline"); return d }(), "triggers stale or not made: ldconfig")
	os.MkdirAll(filepath.Join(root, "etc"), 0o755)
	os.WriteFile(filepath.Join(root, "etc/fstab"), []byte("f"), 0o644)
	e.run("sys", "site", "add", "/etc/fstab")
	os.WriteFile(filepath.Join(root, "etc/fstab"), []byte("f2"), 0o644)
	mustContain(t, func() string { d, _ := e.try("doctor", "--offline"); return d }(), "site files: 1 file changed since tracked")
}
