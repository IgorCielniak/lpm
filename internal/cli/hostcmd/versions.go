package hostcmd

import (
	"bufio"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/blfs"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// verHint is one piece of evidence of the installed version of a package.
type verHint struct {
	ver, how string
	kind     string // "doc" (its versioned doc directory), "record" (Python/Perl), "pc", "src" (/sources)
}

// tarStem is the name part of a package's source file (llvm-project of
// llvm-project-23.1.5.src.tar.xz), as the file has it.
func tarStem(p *blfs.Package) string {
	if p.URL == "" {
		return ""
	}
	s := path.Base(p.URL)
	if p.Version != "" {
		if i := strings.Index(s, p.Version); i > 1 {
			return strings.TrimRight(s[:i], "-_.v")
		}
	}
	if i := strings.IndexAny(s, "0123456789"); i > 1 {
		return strings.TrimRight(s[:i], "-_.v")
	}
	return ""
}

var (
	versionRE   = regexp.MustCompile(`^v?([0-9][0-9A-Za-z.+_~]*?(?:-[0-9][0-9A-Za-z.]*)?)$`)
	tarSuffixRE = regexp.MustCompile(`(?:[.-]src|[.-]source)?\.(?:tar(?:\.[a-z0-9]+)?|tgz|tbz2|txz|zip)$`)
)

// versionHints gathers the evidence of the version of a book package on the
// system: its versioned doc directory, a Python or Perl install record, the
// Version of its .pc files, and its source files in /sources.
func (x *sysIndex) versionHints(p *blfs.Package) []verHint {
	var out []verHint
	add := func(v, how, kind string) {
		if m := versionRE.FindStringSubmatch(v); m != nil {
			out = append(out, verHint{m[1], how, kind})
		}
	}
	stem := tarStem(p)
	names := map[string]bool{}
	for _, n := range []string{stem, strings.ToLower(stem), p.ID, strings.ToLower(p.Name)} {
		if n != "" {
			names[n] = true
		}
	}
	pcs := map[string]bool{}
	for _, f := range x.bookFiles(p, p.Version) {
		if strings.HasSuffix(f, ".pc") {
			pcs[f] = true
		}
	}
	for n := range names { // its own NAME.pc, which the book's lists may not name
		for _, d := range uniqueDirs(x.root, []string{"/usr/lib/pkgconfig", "/usr/lib64/pkgconfig", "/usr/share/pkgconfig"}) {
			if fileExists(filepath.Join(x.root, d, n+".pc")) {
				pcs[filepath.Join(d, n+".pc")] = true
			}
		}
	}
	for f := range pcs {
		if v := pcVersion(filepath.Join(x.root, f)); v != "" {
			add(v, f, "pc")
		}
	}
	for n := range names {
		docs, _ := filepath.Glob(filepath.Join(x.root, "/usr/share/doc", n+"-[0-9v]*"))
		for _, d := range docs {
			if fi, err := os.Stat(d); err == nil && fi.IsDir() {
				add(strings.TrimPrefix(filepath.Base(d), n+"-"), "/usr/share/doc/"+filepath.Base(d), "doc")
			}
		}
	}
	for _, n := range []string{p.ID, p.Name, stem} {
		if r, ok := x.findRecord(n); ok && r.version != "" {
			add(r.version, "its "+r.kind+" install record", "record")
			break
		}
	}
	if stem != "" { // stem-1.2.tar.xz, stem_1.2…, stem1.2 (expect5.45.4)
		srcs, _ := filepath.Glob(filepath.Join(x.sources, stem+"*"))
		for _, s := range srcs {
			b := filepath.Base(s)
			if !tarSuffixRE.MatchString(b) {
				continue
			}
			v := strings.TrimLeft(strings.TrimPrefix(b, stem), "-_")
			if v == "" || !strings.ContainsAny(v[:1], "0123456789v") {
				continue
			}
			add(tarSuffixRE.ReplaceAllString(v, ""), "/sources/"+b, "src")
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].how < out[j].how })
	return out
}

// sameVersion: one version is the other or its beginning (3.14 of 3.14.7).
func sameVersion(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	if len(as) > len(bs) {
		as, bs = bs, as
	}
	for i := range as {
		if as[i] != bs[i] {
			return false
		}
	}
	return true
}

// firstPart is the first component of a version (2 of 2.90.1).
func firstPart(v string) string {
	f, _, _ := strings.Cut(v, ".")
	return f
}

// pcVersion reads the Version of a pkg-config file.
func pcVersion(file string) string {
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "Version:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// installedVersion decides the installed version from the evidence, in
// this order:
//  1. its doc directory and install record, when they agree;
//  2. a source file in /sources whose version a .pc file has too (a .pc
//     may have only the beginning: python-3.14.pc of Python-3.14.7);
//  3. the .pc files, when they agree and have the book's major version (a
//     .pc can carry a library's own version: libudev.pc 251 of systemd
//     261.2, freetype2.pc 26.7.20 of FreeType 2.15.0);
//  4. the one source file in /sources.
//
// Versions that are one another's beginning agree; the longest is taken.
// conflict lists the versions when the evidence of a step disagrees; ver is
// "" then, and when there is no evidence.
func installedVersion(hints []verHint, book string) (ver string, how []string, conflict []string) {
	of := func(kinds ...string) []verHint {
		var out []verHint
		for _, h := range hints {
			for _, k := range kinds {
				if h.kind == k {
					out = append(out, h)
				}
			}
		}
		return out
	}
	// agree: the longest version when all agree, else the conflict
	agree := func(hs []verHint) (string, []string) {
		best := ""
		for _, h := range hs {
			if best != "" && !sameVersion(best, h.ver) {
				m := map[string][]string{}
				for _, h := range hs {
					m[h.ver] = append(m[h.ver], h.how)
				}
				var c []string
				for v, hw := range m {
					c = append(c, v+" ("+strings.Join(hw, ", ")+")")
				}
				sort.Strings(c)
				return "", c
			}
			if len(h.ver) > len(best) {
				best = h.ver
			}
		}
		return best, nil
	}
	support := func(v string) []string { // the evidence that agrees with v, installed files first
		var out, srcs []string
		for _, h := range hints {
			switch {
			case !sameVersion(h.ver, v):
			case h.kind == "src":
				srcs = append(srcs, h.how)
			default:
				out = append(out, h.how)
			}
		}
		return append(out, srcs...)
	}
	if strong := of("doc", "record"); len(strong) > 0 {
		v, c := agree(strong)
		if c != nil {
			return "", nil, c
		}
		return v, support(v), nil
	}
	pcs, srcs := of("pc"), of("src")
	var both []verHint
	for _, s := range srcs {
		for _, p := range pcs {
			if sameVersion(s.ver, p.ver) {
				both = append(both, s)
				if len(p.ver) > len(s.ver) {
					both = append(both, p)
				}
				break
			}
		}
	}
	if len(both) > 0 {
		v, c := agree(both)
		if c != nil {
			return "", nil, c
		}
		return v, support(v), nil
	}
	var plausible []verHint
	for _, p := range pcs {
		if firstPart(p.ver) == firstPart(book) {
			plausible = append(plausible, p)
		}
	}
	if len(plausible) > 0 {
		v, c := agree(plausible)
		if c != nil {
			return "", nil, c
		}
		return v, support(v), nil
	}
	if len(srcs) > 0 {
		v, c := agree(srcs)
		if c != nil {
			return "", nil, c
		}
		return v, support(v), nil
	}
	return "", nil, nil
}

// sysVersions shows the installed version of book packages next to the
// book's (lpm sys versions [NAME...]): all present ones that are not system
// packages yet without names.
func (a app) sysVersions(names []string) error {
	s := a.sysStore()
	lb, lerr := a.lfsIndex()
	bb, berr := a.blfsIndex()
	if lerr != nil && berr != nil {
		return fmt.Errorf("no book: %v; %v", lerr, berr)
	}
	x := newSysIndex(s.Root)
	type row struct {
		name, kind string
		p          *blfs.Package
	}
	var rows []row
	if len(names) > 0 {
		for _, n := range names {
			found := false
			for _, bk := range []struct {
				kind string
				b    *blfs.Book
			}{{"lfs", lb}, {"blfs", bb}} {
				if bk.b == nil {
					continue
				}
				if p, err := bk.b.Find(n); err == nil {
					rows = append(rows, row{n, bk.kind, p})
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("%s: in neither book", n)
			}
		}
	} else {
		seen := map[string]bool{}
		owned, _ := s.Owners()
		for _, bk := range []struct {
			kind string
			b    *blfs.Book
		}{{"lfs", lb}, {"blfs", bb}} {
			if bk.b == nil {
				continue
			}
			ids := make([]string, 0, len(bk.b.Pkgs))
			for id := range bk.b.Pkgs {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			for _, id := range ids {
				p := bk.b.Pkgs[id]
				if len(p.Parts) > 0 || s.Installed(id) || bookPresent(p, s.Root, owned) == "" || seen[softwareKey(p)] {
					continue
				}
				seen[softwareKey(p)] = true
				rows = append(rows, row{id, bk.kind, p})
			}
		}
	}
	verbose := a.Opts.Bool("v", "verbose")
	w := ui.Table(os.Stdout)
	fmt.Fprintln(w, "NAME\tBOOK\tINSTALLED\tFROM")
	differ, unknown := 0, 0
	for _, r := range rows {
		book := strings.ToUpper(r.kind) + " " + r.p.Version
		if r.p.Version == "" {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.name, strings.ToUpper(r.kind), ui.Dim("-"), ui.Dim("a page of several packages, each with its own version"))
			continue
		}
		ver, how, conflict := installedVersion(x.versionHints(r.p), r.p.Version)
		switch {
		case len(conflict) > 0:
			unknown++
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.name, book, ui.Red("?"), "disagree: "+strings.Join(conflict, "; "))
		case ver == "":
			unknown++
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.name, book, ui.Dim("?"), ui.Dim("no evidence (the book's assumed; --version to say)"))
		default:
			shown := ver
			if ver != r.p.Version {
				differ++
				shown = ui.Yellow(ver)
			}
			from := how[0]
			if len(how) > 1 && !verbose {
				from += fmt.Sprintf(" (+%d)", len(how)-1)
			} else if verbose {
				from = strings.Join(how, ", ")
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.name, book, shown, from)
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	ui.Info("%d packages: %d not the book's version, %d unknown", len(rows), differ, unknown)
	return nil
}
