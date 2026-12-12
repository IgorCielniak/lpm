package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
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
	mustContain(t, out, "a system package already (skipped; --again adopts it again)")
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
		"/usr/lib/perl5/5.44/site_perl/Class/Insp.pm":             "package Class::Insp;\nour $VERSION = '1.36';\n",
		"/usr/lib/perl5/5.44/site_perl/auto/Class/Insp/.packlist": "/usr/lib/perl5/5.44/site_perl/Class/Insp.pm\n",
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
	os.MkdirAll(filepath.Join(e.Root, "cache", "blfs"), 0o755)
	if err := (&blfs.Book{Release: "1", Kind: "blfs", Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{
		"perl-class-insp": {ID: "perl-class-insp", Name: "Class::Insp", Version: "1.36", URL: "https://x/Class-Insp-1.36.tar.gz"},
	}}).Save(filepath.Join(e.Root, "cache", "blfs", "index.gob.gz")); err != nil {
		t.Fatal(err)
	}
	rdir := filepath.Join(e.Root, "etc", "recipes")
	for name, ver := range map[string]string{"pip": "26.0", "python": "3.14.7", "perl": "5.44.0", "xml-parser": "2.60", "perl-class-insp": "1.36"} {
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

	// a module named as Perl names it: the package is its BLFS page's
	out = e.run("sys", "adopt", "--from", "records", "Class::Insp")
	mustContain(t, out, "perl-class-insp 1.36")
	mustContain(t, e.run("sys", "files", "perl-class-insp"), "/usr/lib/perl5/5.44/site_perl/Class/Insp.pm")
	if _, err := os.Stat(filepath.Join(rdir, "Class::Insp")); err == nil {
		t.Error("a recipe named Class::Insp was written")
	}

}

// TestSysAdoptArchive: lpm sys adopt --from archive records the files of a
// recipe's verified source archive that the system has: the same content
// (a/man1/x.1 is /usr/share/man/man1/x.1), or the same lines but a version
// stamped in at install; not a file whose content two system files have,
// not a generic name (COPYING) matched on its name alone, not a file whose
// content differs more.
func TestSysAdoptArchive(t *testing.T) {
	e := newEnv(t, "LPM_NATIVE=lfs")
	root := t.TempDir()
	e.vars = append(e.vars, "LPM_SYS_ROOT="+root)
	page := func(name, rel string) string {
		return ".TH " + name + " 1 2026-02-08 \"Linux man-pages " + rel + "\"\n.SH NAME\n" + name + " \\- does things\n.SH DESCRIPTION\nLine one.\nLine two.\n"
	}
	members := map[string]string{
		"mp-1.0/man/man1/same.1":          page("same", "1.0"),
		"mp-1.0/man/man1/stamped.1":       page("stamped", "(unreleased)"),
		"mp-1.0/man/man1/other.1":         page("other", "(unreleased)"),
		"mp-1.0/man/man7/twice.7":         "twice\n",
		"mp-1.0/COPYING":                  "GPL\n",
		"mp-1.0/Makefile":                 "all:\n",
		"mp-1.0/include/uapi/linux/pkt.h": "the kernel's header, copied\n", // another project's copy
	}
	system := map[string]string{
		"/usr/share/man/man1/same.1":      page("same", "1.0"),
		"/usr/share/man/man1/stamped.1":   page("stamped", "1.0"),
		"/usr/share/man/man1/other.1":     "entirely\nother\ncontent\nof\nthe\nsame\nlength\nmaybe\nnot\n",
		"/usr/share/man/man7/twice.7":     "twice\n",
		"/usr/share/doc/man/man7/twice.7": "twice\n", // as much path in common: which?
		"/usr/share/licenses/COPYING":     "GPL\n",
		"/usr/include/linux/pkt.h":        "the kernel's header, copied\n",
	}
	for p, c := range system {
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(c), 0o644)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for n, c := range members {
		tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(c)), Typeflag: tar.TypeReg})
		tw.Write([]byte(c))
	}
	tw.Close()
	zw.Close()
	arc := filepath.Join(t.TempDir(), "mp-1.0.tar.gz")
	os.WriteFile(arc, buf.Bytes(), 0o644)
	sum := sha256.Sum256(buf.Bytes())
	rdir := filepath.Join(e.Root, "etc", "recipes", "mp")
	os.MkdirAll(rdir, 0o755)
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(`version = "1.0"
cache = "`+arc+`"
sha256 = "`+hex.EncodeToString(sum[:])+`"
target = "system"
verified = "test"
`), 0o644)
	for _, kind := range []string{"lfs", "blfs"} { // no book has it
		os.MkdirAll(filepath.Join(e.Root, "cache", kind), 0o755)
		b := &blfs.Book{Release: "1", Kind: kind, Parser: blfs.ParserVersion, Pkgs: map[string]*blfs.Package{}}
		if err := b.Save(filepath.Join(e.Root, "cache", kind, "index.gob.gz")); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(root, "var/lib"), 0o755)
	before := treeOf(t, root)

	out := e.run("sys", "adopt", "--from", "archive", "mp")
	mustContain(t, out, "recorded 2 paths from its archive (2 of its 7 files: 1 the same, 1 with a few lines changed at install)")
	if treeOf(t, root) != before {
		t.Fatal("adopting changed the system")
	}
	files := e.run("sys", "files", "mp")
	mustContain(t, files, "/usr/share/man/man1/same.1")
	mustContain(t, files, "/usr/share/man/man1/stamped.1")
	for _, no := range []string{"other.1", "twice.7", "COPYING", "pkt.h"} {
		mustLack(t, files, no)
	}
	mustContain(t, e.run("sys", "info", "mp"), "listed from")

	// a recipe whose archive copy does not match its sha256
	rdir = filepath.Join(e.Root, "etc", "recipes", "mp-bad")
	os.MkdirAll(rdir, 0o755)
	os.WriteFile(filepath.Join(rdir, "recipe.toml"), []byte(`version = "1.0"
cache = "`+arc+`"
sha256 = "`+strings.Repeat("1", 64)+`"
target = "system"
verified = "test"
`), 0o644)
	if out, err := e.try("sys", "adopt", "--from", "archive", "mp-bad"); err == nil {
		t.Errorf("an archive that does not match its sha256 was used:\n%s", out)
	}
}
