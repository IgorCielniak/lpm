package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// TestInventory: lpm inventory counts /opt builds with and without a build
// record, system packages, and the LFS book's packages found in /usr that
// are not system packages (a page whose program another system package owns
// is that package's); it exits 1 while something is unmanaged.
func TestInventory(t *testing.T) {
	e := newEnv(t, "LPM_NATIVE=lfs")
	root := t.TempDir()
	kroot := t.TempDir() // a /boot with one kernel lpm did not install
	os.MkdirAll(filepath.Join(kroot, "boot"), 0o755)
	os.WriteFile(filepath.Join(kroot, "boot", "vmlinuz-6.1-distro"), []byte("k"), 0o644)
	e.vars = append(e.vars, "LPM_SYS_ROOT="+root, "LPM_KERNEL_ROOT="+kroot, "LPM_KERNEL_RUNNING=6.1-distro")
	opt := filepath.Join(e.Root, "optroot", "opt")
	for _, n := range []string{"recorded", "bare"} {
		os.MkdirAll(filepath.Join(opt, n, "1.0", "bin"), 0o755)
		os.WriteFile(filepath.Join(opt, n, "1.0", "bin", n), []byte("#!/bin/sh\n"), 0o755)
	}
	os.WriteFile(filepath.Join(opt, "recorded", "1.0", "BUILD-INFO"), []byte("origin   recipe:recorded\nref      1.0\n"), 0o644)
	e.run("opt", "switch", "recorded", "1.0")
	e.run("opt", "switch", "bare", "1.0")
	// the system has gzip's program, not sed's; man-pages lists nothing to find it by
	os.MkdirAll(filepath.Join(root, "usr", "bin"), 0o755)
	os.WriteFile(filepath.Join(root, "usr", "bin", "gzip"), []byte("#!/bin/sh\n"), 0o755)
	book := &blfs.Book{Release: "13.1", Kind: "lfs", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"gzip":      {ID: "gzip", Version: "1.14", URL: "https://x/gzip-1.14.tar.xz", Programs: []string{"gunzip", "gzip"}},
		"sed":       {ID: "sed", Version: "4.9", Programs: []string{"sed"}},
		"man-pages": {ID: "man-pages", Version: "6.0"},
	}}
	os.MkdirAll(filepath.Join(e.Root, "cache", "lfs"), 0o755)
	book.Save(filepath.Join(e.Root, "cache", "lfs", "index.gob.gz"))
	os.MkdirAll(filepath.Join(e.Root, "cache", "blfs"), 0o755)
	// the same software in the BLFS book (as Python and python3): one package
	(&blfs.Book{Release: "13.1", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"gzip-b": {ID: "gzip-b", Version: "1.14", URL: "https://y/gzip-1.14.tar.xz", Programs: []string{"gzip"}},
	}}).Save(filepath.Join(e.Root, "cache", "blfs", "index.gob.gz"))
	out, err := e.try("inventory", "--offline")
	if err == nil {
		t.Fatalf("exit 0 with unmanaged software:\n%s", out)
	}
	mustContain(t, out, "1 builds with a record")
	mustContain(t, out, "1 builds without a record")
	mustContain(t, out, "bare ")
	mustContain(t, out, "1 LFS packages in /usr that are not system packages yet")
	mustContain(t, out, "gzip")
	mustLack(t, out, "gzip-b")
	mustLack(t, out, " sed")
	mustContain(t, out, "1 LFS packages list no programs or libraries to find them by: man-pages")
	mustContain(t, out, "1 others in /boot [6.1-distro]")
	mustContain(t, out, "1 file in /usr and /etc no package owns yet, in 1 directory")
	mustContain(t, out, "total managed by lpm: 1; not yet: 4")
	// -v: the packages under their heading
	out, _ = e.try("inventory", "--offline", "-v")
	if i, j := strings.Index(out, "LFS packages in /usr"), strings.Index(out, "/usr/bin/gzip"); i < 0 || j < i {
		t.Errorf("-v: gzip (at %d) not under its heading (at %d):\n%s", j, i, out)
	}
	// adopted from the LFS book: the BLFS page of the same software is not left
	rdir := filepath.Join(e.Root, "etc", "recipes", "gzip")
	os.MkdirAll(rdir, 0o755)
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte("version = \"1.14\"\nsource = \"https://x/gzip-1.14.tar.xz\"\nsha256 = \""+strings.Repeat("0", 64)+"\"\ntarget = \"system\"\nupstream = \"lfs:gzip\"\nverified = \"test\"\n"), 0o644)
	os.MkdirAll(filepath.Join(root, "var/lib"), 0o755)
	e.run("sys", "adopt", "--from", "book", "gzip")
	out, _ = e.try("inventory", "--offline")
	mustLack(t, out, "packages in /usr that are not system packages yet")
	// a page whose program a system package owns is that package's (the LFS
	// book's systemd page lists udevadm, which eudev has)
	book.Pkgs["sysd"] = &blfs.Package{ID: "sysd", Version: "261", URL: "https://x/sysd-261.tar.gz", Programs: []string{"sysctl-x", "gzip"}}
	book.Save(filepath.Join(e.Root, "cache", "lfs", "index.gob.gz"))
	out, _ = e.try("inventory", "--offline")
	mustLack(t, out, "packages in /usr that are not system packages yet")
	mustLack(t, e.run("sys", "versions"), "sysd")
	// a BLFS page whose name has capitals (libXau) is the package libxau:
	// listed as that, adopted under either name, then not listed
	os.MkdirAll(filepath.Join(root, "usr", "lib"), 0o755)
	os.RemoveAll(filepath.Join(root, "usr", "lib64"))
	os.Symlink("lib", filepath.Join(root, "usr", "lib64")) // merged (lpm sys merge-lib64): the same file, not another one
	os.WriteFile(filepath.Join(root, "usr", "lib", "libXq.so.6"), []byte("q"), 0o755)
	(&blfs.Book{Release: "13.1", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"gzip-b": {ID: "gzip-b", Version: "1.14", URL: "https://y/gzip-1.14.tar.xz", Programs: []string{"gzip"}},
		"libXq":  {ID: "libXq", Version: "1.0", URL: "https://y/libXq-1.0.tar.xz", Libraries: []string{"libXq.so.6"}},
	}}).Save(filepath.Join(e.Root, "cache", "blfs", "index.gob.gz"))
	out, _ = e.try("inventory", "--offline")
	mustContain(t, out, "libxq")
	mustLack(t, out, "libXq")
	qdir := filepath.Join(e.Root, "etc", "recipes", "libxq")
	os.MkdirAll(qdir, 0o755)
	os.WriteFile(filepath.Join(qdir, "recipe.toml"), []byte("version = \"1.0\"\nsource = \"https://y/libXq-1.0.tar.xz\"\nsha256 = \""+strings.Repeat("0", 64)+"\"\ntarget = \"system\"\nupstream = \"blfs:libXq\"\nverified = \"test\"\n"), 0o644)
	e.run("sys", "adopt", "--from", "book", "--version", "1.0", "libXq")
	mustContain(t, e.run("sys", "files", "libxq"), "/usr/lib/libXq.so.6")
	out, _ = e.try("inventory", "--offline")
	mustContain(t, out, "libxq 1.0")
	mustLack(t, out, "packages in /usr that are not system packages yet")
}
