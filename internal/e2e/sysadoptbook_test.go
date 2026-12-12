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
	mustContain(t, out, "1 path the lists of other installed software name too, left out")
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

// TestSysAdoptRecords: lpm sys adopt --from records records Python and Perl
// software from what it recorded installing: a RECORD (paths relative to
// site-packages, ../../../bin/x too; with its directories and the byte code
// written later), a .packlist (with the module's directories; its version
// from the .pm); Perl's own .packlist for perl. The version is the
// record's: a recipe with another one is refused. Without recipe or book
// page it is still recorded. The book method leaves an install record's
// files to it.
func TestSysAdoptRecords(t *testing.T) {
	e := newEnv(t, "LPM_NATIVE=lfs")
	root := t.TempDir()
	e.vars = append(e.vars, "LPM_SYS_ROOT="+root)
	site := "/usr/lib/python3.14/site-packages"
	files := map[string]string{
		"/usr/bin/python3": "py", "/usr/bin/pip3": "pip",
		site + "/pip/__init__.py": "x", site + "/pip/__pycache__/__init__.cpython-314.pyc": "c",
		site + "/pip-26.0.dist-info/METADATA":                     "Metadata-Version: 2.1\nName: pip\nVersion: 26.0\n\nlong text\nVersion: 9\n",
		site + "/pip-26.0.dist-info/RECORD":                       "pip/__init__.py,sha256=x,1\n../../../bin/pip3,sha256=y,3\npip-26.0.dist-info/METADATA,,\npip-26.0.dist-info/RECORD,,\n",
		site + "/Odd_Mod-1.0.dist-info/METADATA":                  "Name: Odd_Mod\nVersion: 1.0\n",
		site + "/Odd_Mod-1.0.dist-info/RECORD":                    "odd_mod.py,,\n",
		site + "/odd_mod.py":                                      "o",
		"/usr/lib/perl5/5.44/site_perl/XML/Parser.pm":             "package XML::Parser;\nour $VERSION = '2.61';\n",
		"/usr/lib/perl5/5.44/site_perl/XML/Parser/Expat.pm":       "e",
		"/usr/lib/perl5/5.44/site_perl/auto/XML/Parser/.packlist": "/usr/lib/perl5/5.44/site_perl/XML/Parser.pm\n/usr/lib/perl5/5.44/site_perl/XML/Parser/Expat.pm type=file\n",
		"/usr/lib/perl5/5.44/core_perl/strict.pm":                 "s", "/usr/lib/perl5/5.44/core_perl/Config.pm": "our %Config = (\n    version => '5.44.0',\n);\n",
		"/usr/lib/perl5/5.44/core_perl/.packlist": "/usr/lib/perl5/5.44/core_perl/strict.pm type=file\n/usr/bin/perl type=file\n",
		"/usr/bin/perl": "perl",
	}
	for p, c := range files {
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(c), 0o644)
	}
	lfs := &blfs.Book{Release: "13.1", Kind: "lfs", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"python": {ID: "python", Name: "Python", Version: "3.14.7", URL: "https://x/Python-3.14.7.tar.xz", Programs: []string{"pip3", "python3"}},
		"perl":   {ID: "perl", Name: "Perl", Version: "5.44.0", URL: "https://x/perl-5.44.0.tar.xz", Programs: []string{"perl"}, Directories: []string{"/usr/lib/perl5"}},
	}}
	os.MkdirAll(filepath.Join(e.Root, "cache", "lfs"), 0o755)
	if err := lfs.Save(filepath.Join(e.Root, "cache", "lfs", "index.gob.gz")); err != nil {
		t.Fatal(err)
	}
	rdir := filepath.Join(e.Root, "etc", "recipes")
	for name, ver := range map[string]string{"pip": "26.0", "python": "3.14.7", "perl": "5.44.0", "xml-parser": "2.60"} {
		os.MkdirAll(filepath.Join(rdir, name), 0o755)
		os.WriteFile(filepath.Join(rdir, name, "recipe.toml"), []byte(`version = "`+ver+`"
source = "https://x/`+name+`-`+ver+`.tar.xz"
sha256 = "`+strings.Repeat("0", 64)+`"
target = "system"
verified = "test"
`), 0o644)
	}
	os.MkdirAll(filepath.Join(root, "var/lib"), 0o755)
	before := treeOf(t, root)

	// python from the book first: pip3 is pip's (its RECORD lists it), python3 is python's
	e.run("sys", "adopt", "--from", "book", "python")
	py := e.run("sys", "files", "python")
	mustContain(t, py, "/usr/bin/python3")
	mustLack(t, py, "/usr/bin/pip3")
	before = treeOf(t, root)

	out, err := e.try("sys", "adopt", "--from", "records", "pip", "odd-mod", "perl", "xml-parser", "nothing")
	if err == nil {
		t.Errorf("the batch with failures succeeded:\n%s", out)
	}
	mustContain(t, out, "recorded 8 paths from its RECORD (pip)") // 2 files, the byte code, 3 directories, METADATA, RECORD
	mustContain(t, out, "no recipe yet")
	mustContain(t, out, "its recipe is version 2.60, the installed one 2.61")
	mustContain(t, out, "nothing")
	mustContain(t, out, "no install record of it")
	if treeOf(t, root) != before {
		t.Fatal("adopting changed the system")
	}
	pip := e.run("sys", "files", "-v", "pip")
	for _, want := range []string{"/usr/bin/pip3", site + "/pip/__init__.py", site + "/pip/__pycache__/__init__.cpython-314.pyc", site + "/pip/\n", site + "/pip-26.0.dist-info/RECORD"} {
		mustContain(t, pip, want)
	}
	mustContain(t, e.run("sys", "info", "odd-mod"), "python:Odd_Mod")
	perl := e.run("sys", "files", "perl")
	mustContain(t, perl, "/usr/lib/perl5/5.44/core_perl/strict.pm")
	mustContain(t, perl, "/usr/bin/perl")
	mustContain(t, e.run("sys", "info", "perl"), "5.44.0")

	// xml-parser with its recipe at the installed version: the module's directories too
	os.WriteFile(filepath.Join(rdir, "xml-parser", "recipe.toml"), []byte(`version = "2.61"
source = "https://x/XML-Parser-2.61.tar.gz"
sha256 = "`+strings.Repeat("0", 64)+`"
target = "system"
verified = "test"
`), 0o644)
	e.run("sys", "adopt", "--from", "records", "xml-parser")
	xp := e.run("sys", "files", "-v", "xml-parser")
	mustContain(t, xp, "/usr/lib/perl5/5.44/site_perl/XML/Parser/Expat.pm")
	mustContain(t, xp, "/usr/lib/perl5/5.44/site_perl/XML/Parser/\n")
	mustLack(t, xp, "/usr/lib/perl5/5.44/site_perl/\n") // the tree's root is perl's

}
