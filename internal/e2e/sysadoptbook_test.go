package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// TestSysAdoptBook: lpm sys adopt --from book records a package from the
// book's lists without building it: programs (and their man, info and
// translation files), libraries with their versioned names and their own
// .pc file, the documentation directory; not a path another installed book
// package lists too, not what is in site-packages, nothing on disk changed.
// The same software in both books is one claimant. Adopted packages are
// skipped when run again; removing one asks (and -y does not answer).
func TestSysAdoptBook(t *testing.T) {
	e := newEnv(t, "LPM_NATIVE=lfs")
	root := t.TempDir()
	e.vars = append(e.vars, "LPM_SYS_ROOT="+root)
	files := map[string]string{
		"/usr/bin/gzip": "gz", "/usr/bin/gunzip": "->gzip", "/usr/bin/shared": "sh", "/usr/bin/sed": "sed",
		"/usr/share/man/man1/gzip.1.gz": "m", "/usr/share/man/de/man1/gunzip.1": "m", "/usr/share/man/man1/sed.1": "m",
		"/usr/share/info/gzip.info": "i", "/usr/share/locale/de/LC_MESSAGES/gzip.mo": "l",
		"/usr/share/doc/gzip-1.14/README": "r",
		"/usr/lib/libgz.so.1.2":           "so", "/usr/lib/libgz.so.1": "->libgz.so.1.2", "/usr/lib/libgz.so": "->libgz.so.1",
		"/usr/lib/pkgconfig/gz.pc":    "Name: gz\nLibs: -L${libdir} -lgz -lm\n",
		"/usr/lib/pkgconfig/other.pc": "Name: other\nLibs: -lother -lgz\n",
		"/usr/bin/python3":            "py", "/usr/lib/python3.14/os.py": "os",
		"/usr/lib/python3.14/site-packages/foo/x.py": "x",
	}
	for p, c := range files {
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if t, ok := strings.CutPrefix(c, "->"); ok {
			os.Symlink(t, full)
		} else {
			os.WriteFile(full, []byte(c), 0o644)
		}
	}
	lfs := &blfs.Book{Release: "13.1", Kind: "lfs", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"gzip": {ID: "gzip", Name: "Gzip", Version: "1.14", URL: "https://x/gzip-1.14.tar.xz",
			Programs: []string{"gunzip", "gzip", "shared"}, Libraries: []string{"libgz.so"}, Directories: []string{"/usr/share/doc/gzip-1.14"}},
		"sed":       {ID: "sed", Name: "Sed", Version: "4.9", URL: "https://x/sed-4.9.tar.xz", Programs: []string{"sed", "shared"}},
		"python":    {ID: "python", Name: "Python", Version: "3.14.7", URL: "https://x/Python-3.14.7.tar.xz", Programs: []string{"python3"}, Directories: []string{"/usr/lib/python3"}},
		"man-pages": {ID: "man-pages", Name: "Man-pages", Version: "6.0", URL: "https://x/man-pages-6.0.tar.xz"},
	}}
	blfsBook := &blfs.Book{Release: "13.1", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"python3": {ID: "python3", Name: "Python", Version: "3.14.7", URL: "https://y/Python-3.14.7.tar.xz", Programs: []string{"python3"}},
	}}
	for kind, b := range map[string]*blfs.Book{"lfs": lfs, "blfs": blfsBook} {
		os.MkdirAll(filepath.Join(e.Root, "cache", kind), 0o755)
		if err := b.Save(filepath.Join(e.Root, "cache", kind, "index.gob.gz")); err != nil {
			t.Fatal(err)
		}
	}
	rdir := filepath.Join(e.Root, "etc", "recipes")
	for name, ver := range map[string]string{"gzip": "1.14", "sed": "4.9", "python": "3.14.7", "man-pages": "6.0"} {
		os.MkdirAll(filepath.Join(rdir, name), 0o755)
		os.WriteFile(filepath.Join(rdir, name, "recipe.toml"), []byte(`version = "`+ver+`"
source = "https://x/`+name+`-`+ver+`.tar.xz"
sha256 = "`+strings.Repeat("0", 64)+`"
target = "system"
upstream = "lfs:`+name+`"
verified = "test"
`), 0o644)
	}
	os.MkdirAll(filepath.Join(root, "var/lib"), 0o755) // as on a system: lpm keeps its records in /var/lib/lpm
	before := treeOf(t, root)

	out := e.run("sys", "adopt", "--from", "book", "-n", "gzip")
	mustContain(t, out, "would record")
	if _, err := os.Stat(filepath.Join(root, "var/lib/lpm/sys/manifests/gzip.json")); err == nil {
		t.Fatal("-n recorded gzip")
	}
	out, err := e.try("sys", "adopt", "--from", "book", "gzip", "python", "man-pages")
	if err == nil {
		t.Errorf("man-pages (no lists) did not fail the batch:\n%s", out)
	}
	mustContain(t, out, "1 path the lists of other installed packages name too, left out")
	mustContain(t, out, "lists no programs, libraries or directories")
	mustContain(t, out, "adopted 2 of 3")
	if d := treeOf(t, root); d != before {
		t.Fatalf("adopting changed the system:\nbefore:\n%s\nafter:\n%s", before, d)
	}
	gz := e.run("sys", "files", "gzip")
	for _, want := range []string{"/usr/bin/gzip", "/usr/bin/gunzip", "/usr/share/man/man1/gzip.1.gz", "/usr/share/man/de/man1/gunzip.1",
		"/usr/share/info/gzip.info", "/usr/share/locale/de/LC_MESSAGES/gzip.mo", "/usr/share/doc/gzip-1.14/README",
		"/usr/lib/libgz.so.1.2", "/usr/lib/libgz.so.1", "/usr/lib/libgz.so", "/usr/lib/pkgconfig/gz.pc"} {
		mustContain(t, gz, want)
	}
	mustLack(t, gz, "/usr/bin/shared")
	mustLack(t, gz, "other.pc")
	py := e.run("sys", "files", "python")
	mustContain(t, py, "/usr/lib/python3.14/os.py") // the book's /usr/lib/python3
	mustContain(t, py, "/usr/bin/python3")          // both books list it: python3 in BLFS is the same software
	mustLack(t, py, "site-packages/foo")
	mustContain(t, e.run("sys", "info", "gzip"), "the book lists")

	out = e.run("sys", "adopt", "--from", "book", "gzip")
	mustContain(t, out, "a system package already (skipped)")
	out, err = e.try("sys", "adopt", "--from", "book", "--version", "4.8", "sed")
	if err == nil || !strings.Contains(out, "its recipe is version 4.9") {
		t.Errorf("a version other than the recipe's was adopted (%v):\n%s", err, out)
	}
	if _, err := e.try("sys", "remove", "gzip", "-y"); err == nil {
		t.Error("removing a package with the book's list went ahead on -y")
	}
	mustContain(t, e.run("sys", "list"), "gzip")
}

// treeOf describes a directory tree (paths, kinds, contents) as one string.
func treeOf(t *testing.T, root string) string {
	var b strings.Builder
	filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || strings.Contains(p, "/var/lib/lpm") {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		b.WriteString(rel + " " + fi.Mode().String())
		if fi.Mode().IsRegular() {
			c, _ := os.ReadFile(p)
			b.Write(c)
		}
		b.WriteString("\n")
		return nil
	})
	return b.String()
}
