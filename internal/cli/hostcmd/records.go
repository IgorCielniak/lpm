package hostcmd

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// swRecord is software that recorded its own files when it was installed:
// a Python distribution's RECORD, a Perl module's .packlist (Perl's own in
// core_perl).
type swRecord struct {
	kind    string // "python", "perl"
	name    string // as the software calls itself: Jinja2, XML::Parser, perl
	version string
	paths   []string // system paths, as recorded (plus the record itself)
}

// key is the name a recipe or a book package has for it (normName).
func (r swRecord) key() string { return normName(r.name) }

var nameSepRE = regexp.MustCompile(`[-_.:]+`)

// normName makes names comparable across Python, Perl, the books and
// recipes: lower case, runs of - _ . : as one -, no perl-/python- prefix
// (flit_core, Flit-Core and flit-core are one; XML::Parser is xml-parser).
func normName(s string) string {
	s = nameSepRE.ReplaceAllString(strings.ToLower(s), "-")
	for _, p := range []string{"perl-", "python-", "python3-", "py3-"} {
		s = strings.TrimPrefix(s, p)
	}
	return s
}

// records reads the install records on the system (once per index).
func (x *sysIndex) records() []swRecord {
	if x.recs != nil {
		return *x.recs
	}
	var out []swRecord
	sys := func(p string) string {
		rel, _ := filepath.Rel(x.root, p)
		return filepath.Join("/", rel)
	}
	// Python: site-packages/NAME-VER.dist-info/{METADATA,RECORD}
	infos, _ := filepath.Glob(filepath.Join(x.root, "/usr/lib/python3*/site-packages/*.dist-info"))
	for _, di := range infos {
		meta := readHeaders(filepath.Join(di, "METADATA"), "Name", "Version")
		rec := swRecord{kind: "python", name: meta["Name"], version: meta["Version"]}
		if rec.name == "" {
			continue
		}
		site := filepath.Dir(di)
		f, err := os.Open(filepath.Join(di, "RECORD"))
		if err != nil {
			continue
		}
		set := map[string]bool{sys(di): true}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			p, _, _ := strings.Cut(sc.Text(), ",")
			if p == "" {
				continue
			}
			full := filepath.Clean(filepath.Join(site, p))
			if !strings.HasPrefix(full, x.root) {
				continue
			}
			set[sys(full)] = true
			// the directories it made below site-packages (foo/ of foo/x.py)
			for d := filepath.Dir(full); strings.HasPrefix(d, site+"/"); d = filepath.Dir(d) {
				set[sys(d)] = true
			}
			// the byte code Python writes next to a module later
			if strings.HasSuffix(full, ".py") {
				stem := strings.TrimSuffix(filepath.Base(full), ".py")
				pyc, _ := filepath.Glob(filepath.Join(filepath.Dir(full), "__pycache__", stem+".cpython-*.pyc"))
				for _, c := range pyc {
					set[sys(c)] = true
					set[sys(filepath.Dir(c))] = true
				}
			}
		}
		f.Close()
		for p := range set {
			rec.paths = append(rec.paths, p)
		}
		sort.Strings(rec.paths)
		out = append(out, rec)
	}
	// Perl: .../auto/A/B/.packlist for module A::B; core_perl/.packlist for perl
	filepath.WalkDir(filepath.Join(x.root, "/usr/lib/perl5"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != ".packlist" {
			return nil
		}
		rec := swRecord{kind: "perl"}
		dir := filepath.Dir(p)
		if i := strings.Index(dir, "/auto/"); i >= 0 {
			rec.name = strings.ReplaceAll(dir[i+len("/auto/"):], "/", "::")
		} else if filepath.Base(dir) == "core_perl" {
			rec.name = "perl"
		} else {
			return nil
		}
		set := map[string]bool{sys(p): true}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			path, _, _ := strings.Cut(strings.TrimSpace(sc.Text()), " ")
			if !strings.HasPrefix(path, "/") {
				continue
			}
			set[path] = true
			// the directories it made in Perl's library tree (a .packlist lists files)
			for d := filepath.Dir(path); ; d = filepath.Dir(d) {
				lib := filepath.Base(filepath.Dir(d))
				if !strings.HasPrefix(d, "/usr/lib/perl5/") || perlLibDirs[filepath.Base(d)] {
					break
				}
				set[d] = true
				if perlLibDirs[lib] {
					break
				}
			}
		}
		f.Close()
		if rec.name == "perl" { // the log every module install appends to, and the tree's roots
			if lp := filepath.Join(dir, "perllocal.pod"); fileExists(lp) {
				set[sys(lp)] = true
			}
			ver := filepath.Dir(dir) // /usr/lib/perl5/5.44
			for _, d := range []string{filepath.Dir(ver), ver, dir, filepath.Join(ver, "site_perl"), filepath.Join(ver, "vendor_perl")} {
				if fileExists(d) {
					set[sys(d)] = true
				}
			}
		}
		for q := range set {
			rec.paths = append(rec.paths, q)
		}
		sort.Strings(rec.paths)
		rec.version = x.perlVersion(rec)
		out = append(out, rec)
		return nil
	})
	x.recs = &out
	return out
}

// perlLibDirs are the roots of Perl's library tree: the directories below
// them are the modules'.
var perlLibDirs = map[string]bool{"core_perl": true, "site_perl": true, "vendor_perl": true}

func fileExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

var (
	pmVersionRE     = regexp.MustCompile(`(?m)^\s*(?:our\s+)?\$VERSION\s*=\s*['"]?v?([0-9][0-9._]*)`)
	configVersionRE = regexp.MustCompile(`(?m)^\s*version\s*=>\s*'([0-9.]+)'`)
)

// perlVersion reads a Perl module's $VERSION from its main .pm file (A/B.pm
// for A::B), Perl's from its Config.pm.
func (x *sysIndex) perlVersion(r swRecord) string {
	want, re := "/"+strings.ReplaceAll(r.name, "::", "/")+".pm", pmVersionRE
	if r.name == "perl" {
		want, re = "/core_perl/Config.pm", configVersionRE
	}
	for _, p := range r.paths {
		if !strings.HasSuffix(p, want) {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(x.root, p)); err == nil {
			if m := re.FindSubmatch(b); m != nil {
				return string(m[1])
			}
		}
	}
	if r.name == "perl" { // Config.pm is not in the list: next to it
		for _, p := range r.paths {
			if i := strings.Index(p, "/core_perl/"); i >= 0 {
				if b, err := os.ReadFile(filepath.Join(x.root, p[:i], "core_perl/Config.pm")); err == nil {
					if m := configVersionRE.FindSubmatch(b); m != nil {
						return string(m[1])
					}
				}
				break
			}
		}
	}
	return ""
}

// readHeaders reads "Key: value" lines of a metadata file up to the first
// blank line.
func readHeaders(file string, keys ...string) map[string]string {
	out := map[string]string{}
	f, err := os.Open(file)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			break
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		for _, want := range keys {
			if k == want && out[k] == "" {
				out[k] = strings.TrimSpace(v)
			}
		}
	}
	return out
}

// findRecord finds the install record of the software name (normName).
func (x *sysIndex) findRecord(name string) (swRecord, bool) {
	want := normName(name)
	for _, r := range x.records() {
		if r.key() == want {
			return r, true
		}
	}
	return swRecord{}, false
}
