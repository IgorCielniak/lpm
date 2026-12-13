// Package blfs reads Beyond Linux From Scratch: the book's single-page HTML
// edition is parsed into packages with their download, MD5 sum, extra
// downloads (patches), dependencies, kernel options and installation
// commands, in the order the book gives them and marked as the user's or
// root's.
package blfs

import (
	"compress/gzip"
	"encoding/gob"
	"fmt"
	"html"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// BookURL is the single-page edition of a BLFS release ("13.1" or
// "13.1-systemd"), xz-compressed.
func BookURL(release string) string {
	return "https://www.linuxfromscratch.org/blfs/downloads/" + release + "/BLFS-BOOK-" + release + "-nochunks.html.xz"
}

// Step is one block of commands.
type Step struct {
	Root bool   // run as root (the book's "as the root user")
	Test bool   // the book's "to test the results" block
	Cmd  string // shell commands
	// Placeholder: the block has text the reader must fill in (<username>, a
	// version to choose); it cannot run as written.
	Placeholder bool
}

// KernelOpt is an option the package needs in the kernel.
type KernelOpt struct {
	Sym    string
	Module bool // =m is enough
}

// Package is one BLFS package page.
type Package struct {
	ID, Title, Name, Version string
	Chapter                  string
	URL, MD5                 string
	Extra                    []string // required/recommended additional downloads (patches)
	Required                 []string // package IDs
	Recommended              []string
	Optional                 []string
	External                 []string // required dependencies outside the book
	Kernel                   []KernelOpt
	Steps                    []Step
	Programs                 []string // the "Installed Programs" list
	Libraries                []string // the "Installed Libraries" list: file names (libc.so, libc.a, ld-linux-x86-64.so.2)
	Directories              []string // the "Installed Directories" list (absolute)
	Paths                    []string // absolute paths written in the programs or libraries lists
	// a page of several packages: Parts are their IDs (each in Pkgs with
	// Group set to the page's ID). Its sections with their own download
	// (Xorg Input Drivers: libevdev, libinput…), or the list of downloads it
	// builds in a loop (Xorg Libraries: lib-7.md5), each part with the loop's
	// steps for its one file.
	Parts []string
	Group string
	// After: what the group page runs after building all its parts (one of
	// them may need it: xorg7-app removes xrandr's xkeystone)
	After []Step
}

// ParserVersion goes up whenever Parse finds more or different things in the
// same book; an index saved by an older parser is Stale and gets parsed again.
// 2: headings whose anchor the book wraps (177 packages were missing).
// 3: the "Installed Libraries" list (Package.Libraries).
// 4: a step is a test by the paragraph right before it (bash's make install
// was taken for one), and test preparation (chown -R tester) is one.
// 5: "Installed programs:" in any case (the LFS book writes them in lower case).
// 6: brace forms in the lists (libc.{a,so}: glibc and gcc lost most of their
// libraries), static and versioned library names, the "Installed
// Directories" list, absolute paths in the lists.
// 7: no section number in an LFS package's name ("8.80. Procps-ng").
// 8: pages of several packages are split into them (Package.Parts); two
// names without a comma in a list ("cxpm and sxpm") are both read.
const ParserVersion = 12

// testParaRE: a paragraph that introduces a test block ("To test the
// results", "the test suite", "shut down the server during the tests",
// "the number of tests which passed"); not one that only mentions tests
// ("a dependency only used if you are running the unit tests" is a build fix).
var testParaRE = regexp.MustCompile(`test.*results|results.*test|test ?suite|\bthe tests\b|\btests which\b|\brun the test|\bbefore running (the )?tests\b|\btests that are known to fail\b`)

// rootTestParaRE: a paragraph that says outright that the block runs the
// tests, a root block too ("To test the results, issue (as the root user):",
// btrfs-progs' suite, which makes loop devices and filesystems); a root
// block after a looser mention of tests is an install step.
var rootTestParaRE = regexp.MustCompile(`^to test the (results|package)\b`)

// admonRE: a note, tip, warning or caution box (no nested divs inside).
var admonRE = regexp.MustCompile(`(?s)<div class="admon [a-z]+">.*?</div>`)

// testCmdRE: commands that only run, prepare or clean up after a test suite,
// on any line of a block (LFS's util-linux block starts with touch
// /etc/fstab, then chown -R tester and su tester; coreutils removes its
// test group with groupdel dummy; binutils checks the results with grep
// '^FAIL:', which fails when there are none).
var testCmdRE = regexp.MustCompile(`(?m)^\s*(chown -R tester\b|make (-k )?(check|test)\b|ninja test\b|su tester\b|python3 -m venv [^\n]*\btestenv\b|groupdel dummy\b|groupadd [^\n]*\bdummy\b|grep [^\n]*\^FAIL)`)

// Book is a parsed edition.
type Book struct {
	Release string
	Pkgs    map[string]*Package
	Parser  int    // the ParserVersion that made it (0: before versions)
	Kind    string // "lfs" for the LFS book (ParseLFS), "" for BLFS
}

// Stale reports an index made by an older parser than this one.
func (b *Book) Stale() bool { return b.Parser < ParserVersion }

var (
	// the book wraps long lines, also inside the anchor: name=\n "id"
	h1RE    = regexp.MustCompile(`(?s)<h1 class="title">\s*<a id="([^"]+)"\s+name=\s*"[^"]*"></a>(.*?)</h1>`)
	h2RE    = regexp.MustCompile(`(?s)<h2 class="title">\s*<a id="([^"]+)"\s+name=\s*"[^"]*"></a>(.*?)</h2>`)
	sect2RE = regexp.MustCompile(`(?s)<h3 class="sect2">\s*<a id="([^"]+)"\s+name=\s*"[^"]*"></a>(.*?)</h3>`)
	// the list of downloads of a group page: cat > lib-7.md5 << "EOF" (MD5 and
	// file, or MD5, directory and file: legacy.dat)
	dlListRE   = regexp.MustCompile(`(?s)cat &gt; ([\w.-]+\.(?:md5|dat)) &lt;&lt; "EOF"\n(.*?)\nEOF`)
	tagRE      = regexp.MustCompile(`(?s)<[^>]*>`)
	spaceRE    = regexp.MustCompile(`\s+`)
	dlRE       = regexp.MustCompile(`(?s)Download \((?:HTTPS?|FTP)\):\s*<a class="ulink"\s+href=\s*"([^"]+)"`)
	md5RE      = regexp.MustCompile(`Download MD5 sum:\s*([0-9a-f]{32})`)
	liRE       = regexp.MustCompile(`(?s)<li class="listitem">(.*?)</li>`)
	hrefRE     = regexp.MustCompile(`(?s)<a class="ulink"\s+href=\s*"([^"]+)"`)
	depRE      = regexp.MustCompile(`(?s)<p class="(required|recommended|optional)">(.*?)</p>`)
	xrefRE     = regexp.MustCompile(`(?s)<a class="xref"\s+href=\s*"#([^"]+)"`)
	ulinkTxRE  = regexp.MustCompile(`(?s)<a class="ulink"\s+href=\s*"[^"]*">(.*?)</a>`)
	preRE      = regexp.MustCompile(`(?s)<pre class="(userinput|root)">(.*?)</pre>`)
	screenRE   = regexp.MustCompile(`(?s)<pre class="screen">(.*?)</pre>`)
	kOptRE     = regexp.MustCompile(`(<\*/M>|<\*>|<M>|<M/\*>|\[\*\]|<\*/M/ >)[^\n]*?\[([A-Z0-9_]+)\]\s*$`)
	progRE     = regexp.MustCompile(`(?si)Installed Programs?:</strong>\s*<span class="segbody">(.*?)</span>`)
	libsRE     = regexp.MustCompile(`(?si)Installed Librar(?:y|ies):</strong>\s*<span class="segbody">(.*?)</span>`)
	sectNumRE  = regexp.MustCompile(`^[0-9.]+[\s\x{00a0}]+`)
	dirsRE     = regexp.MustCompile(`(?si)Installed Director(?:y|ies):</strong>\s*<span class="segbody">(.*?)</span>`)
	libNameRE  = regexp.MustCompile(`^(?:lib|ld-)[\w+.-]*?\.(?:a|so)(?:\.[\w.]+)?$`)
	soRE       = regexp.MustCompile(`\blib[\w+.-]*?\.so\b`)
	verRE      = regexp.MustCompile(`^(.+?)-(\d[\w.+~-]*)$`)
	spaceVerRE = regexp.MustCompile(`^(.+?)\s+(\d[\w.+~-]*)$`)
	replRE     = regexp.MustCompile(`class=\s*"replaceable"`)
	extRE      = regexp.MustCompile(`(\.tar)?\.(xz|gz|bz2|zst|lz|tgz|zip)$`)
	divOpenRE  = regexp.MustCompile(`<div class="(installation|kernel|configuration|package|commands|content)"`)
)

// Text turns an HTML fragment into text.
func Text(s string) string {
	return html.UnescapeString(tagRE.ReplaceAllString(s, ""))
}

// listItems splits a book's "Installed …" list ("a, b, and c.{x,y}
// (symlink to b)") into its items, brace forms expanded and notes after
// the name dropped; "None" is no item.
func listItems(html string) []string {
	var out []string
	var items []string
	for _, f := range splitTop(oneLine(html)) {
		f = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(f), "and "))
		// two names without a comma: "cxpm and sxpm" (not a note: "x (and y)")
		for {
			i := strings.Index(f, " and ")
			if i <= 0 || strings.Contains(f[:i], " ") {
				break
			}
			items, f = append(items, f[:i]), strings.TrimSpace(f[i+len(" and "):])
		}
		items = append(items, f)
	}
	for _, f := range items {
		if f, _, _ = strings.Cut(f, " "); f == "" || strings.EqualFold(f, "none") {
			continue
		}
		out = append(out, ExpandBraces(f)...)
	}
	return out
}

// splitTop splits s at the commas outside braces.
func splitTop(s string) []string {
	var out []string
	depth, start := 0, 0
	for k := 0; k < len(s); k++ {
		switch s[k] {
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				out = append(out, s[start:k])
				start = k + 1
			}
		}
	}
	return append(out, s[start:])
}

// ExpandBraces expands shell brace forms: libc.{a,so} is libc.a and
// libc.so, /usr/{include,lib}/x is /usr/include/x and /usr/lib/x.
func ExpandBraces(s string) []string {
	i := strings.Index(s, "{")
	if i < 0 {
		return []string{s}
	}
	depth, j := 0, -1
	for k := i; k < len(s); k++ {
		if s[k] == '{' {
			depth++
		} else if s[k] == '}' {
			if depth--; depth == 0 {
				j = k
				break
			}
		}
	}
	if j < 0 {
		return []string{s} // unbalanced: as it is
	}
	// the alternatives, split at top-level commas
	var alts []string
	depth, start := 0, i+1
	for k := i + 1; k < j; k++ {
		switch s[k] {
		case '{':
			depth++
		case '}':
			depth--
		case ',':
			if depth == 0 {
				alts = append(alts, s[start:k])
				start = k + 1
			}
		}
	}
	alts = append(alts, s[start:j])
	var out []string
	for _, a := range alts {
		out = append(out, ExpandBraces(s[:i]+a+s[j+1:])...)
	}
	return out
}

func appendNew(l []string, s string) []string {
	if slices.Contains(l, s) {
		return l
	}
	return append(l, s)
}

func oneLine(s string) string { return strings.TrimSpace(spaceRE.ReplaceAllString(Text(s), " ")) }

// divs returns the bodies of the top-level <div class="kind"> blocks of a
// package section (up to the next such block).
func divs(sec, kind string) []string {
	var out []string
	locs := divOpenRE.FindAllStringSubmatchIndex(sec, -1)
	for i, l := range locs {
		if sec[l[2]:l[3]] != kind {
			continue
		}
		end := len(sec)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		out = append(out, sec[l[1]:end])
	}
	return out
}

// Parse reads the single-page book.
func Parse(page string) (*Book, error) {
	b := &Book{Pkgs: map[string]*Package{}, Parser: ParserVersion}
	if m := regexp.MustCompile(`Version (\d+\.\d+[\w.-]*)`).FindStringSubmatch(page); m != nil {
		b.Release = m[1]
	}
	chapters := h1RE.FindAllStringSubmatchIndex(page, -1)
	chapterAt := func(pos int) string {
		c := ""
		for _, l := range chapters {
			if l[0] > pos {
				break
			}
			c = oneLine(page[l[4]:l[5]])
		}
		return c
	}
	heads := h2RE.FindAllStringSubmatchIndex(page, -1)
	lists := map[string]string{} // group pages with a list of downloads: their section
	for i, h := range heads {
		end := len(page)
		if i+1 < len(heads) {
			end = heads[i+1][0]
		}
		sec := page[h[1]:end]
		if !strings.Contains(sec, `<div class="package"`) {
			continue
		}
		id, title, chapter := page[h[2]:h[3]], page[h[4]:h[5]], chapterAt(h[0])
		// sections with their own download: packages of their own
		type sub struct {
			id, title string
			from, to  int
		}
		var subs []sub
		locs := sect2RE.FindAllStringSubmatchIndex(sec, -1)
		for k, l := range locs {
			to := len(sec)
			if k+1 < len(locs) {
				to = locs[k+1][0]
			}
			if strings.Contains(sec[l[1]:to], `<div class="package"`) {
				subs = append(subs, sub{sec[l[2]:l[3]], sec[l[4]:l[5]], l[0], to})
			}
		}
		if len(subs) >= 2 && !dlRE.MatchString(sec[:subs[0].from]) { // an introduction, then the packages
			parent := parseSection(id, title, sec[:subs[0].from], chapter)
			for _, s := range subs {
				if _, dup := b.Pkgs[s.id]; dup || s.id == id {
					continue
				}
				q := parseSection(s.id, s.title, sec[s.from:s.to], chapter)
				q.Group = id
				b.Pkgs[q.ID] = q
				parent.Parts = append(parent.Parts, q.ID)
			}
			b.Pkgs[id] = parent
			continue
		}
		p := parseSection(id, title, sec, chapter)
		if p.Version == "" && strings.HasSuffix(p.URL, "/") {
			lists[p.ID] = sec
		}
		b.Pkgs[p.ID] = p
	}
	// the packages a group page downloads and builds in a loop
	for id, sec := range lists {
		splitDownloadList(b, b.Pkgs[id], sec)
	}
	if len(b.Pkgs) == 0 {
		return nil, fmt.Errorf("no packages found: not a BLFS single-page book?")
	}
	return b, nil
}

// parseSection reads one package's section of the book.
func parseSection(id, titleHTML, sec, chapter string) *Package {
	p := &Package{ID: id, Title: oneLine(titleHTML), Chapter: chapter}
	p.Name, p.Version = p.Title, ""
	if m := verRE.FindStringSubmatch(p.Title); m != nil {
		p.Name, p.Version = m[1], m[2]
	}
	p.Name = sectNumRE.ReplaceAllString(p.Name, "") // the LFS book's "8.80. Procps-ng"
	info := strings.Join(divs(sec, "package"), "")
	main, extra, _ := strings.Cut(info, "Additional Downloads")
	if m := dlRE.FindStringSubmatch(main); m != nil {
		p.URL = html.UnescapeString(m[1])
	}
	if p.Version == "" && p.URL != "" { // "libevdev 1.13.6": the download has that version
		if m := spaceVerRE.FindStringSubmatch(p.Title); m != nil && strings.Contains(path.Base(p.URL), m[2]) {
			p.Name, p.Version = m[1], m[2]
		}
	}
	if p.Version == "" && p.URL != "" { // "Which-2.25 and Alternatives"
		base := extRE.ReplaceAllString(filepath.Base(p.URL), "")
		if m := verRE.FindStringSubmatch(base); m != nil && strings.HasPrefix(strings.ToLower(p.Title), strings.ToLower(m[1])+"-"+m[2]) {
			p.Name, p.Version = m[1], m[2]
		}
	}
	if m := md5RE.FindStringSubmatch(main); m != nil {
		p.MD5 = m[1]
	}
	if extra != "" {
		extra, _, _ = strings.Cut(extra, "Dependencies")
		for _, li := range liRE.FindAllStringSubmatch(extra, -1) {
			t := oneLine(li[1])
			if !strings.HasPrefix(t, "Required") && !strings.HasPrefix(t, "Recommended") {
				continue
			}
			if m := hrefRE.FindStringSubmatch(li[1]); m != nil {
				p.Extra = append(p.Extra, html.UnescapeString(m[1]))
			}
		}
	}
	for _, d := range depRE.FindAllStringSubmatch(info, -1) {
		var ids []string
		for _, x := range xrefRE.FindAllStringSubmatch(d[2], -1) {
			ids = append(ids, x[1])
		}
		switch d[1] {
		case "required":
			p.Required = append(p.Required, ids...)
			for _, x := range ulinkTxRE.FindAllStringSubmatch(d[2], -1) {
				p.External = append(p.External, oneLine(x[1]))
			}
		case "recommended":
			p.Recommended = append(p.Recommended, ids...)
		case "optional":
			p.Optional = append(p.Optional, ids...)
		}
	}
	for _, k := range divs(sec, "kernel") {
		// the first screen lists what the package needs; later ones are
		// for tests or optional features
		if m := screenRE.FindStringSubmatch(k); m != nil {
			for _, line := range strings.Split(Text(m[1]), "\n") {
				if km := kOptRE.FindStringSubmatch(strings.TrimRight(line, " ")); km != nil {
					p.Kernel = append(p.Kernel, KernelOpt{Sym: km[2], Module: strings.Contains(km[1], "M")})
				}
			}
		}
	}
	for _, inst := range divs(sec, "installation") {
		prev := 0
		// a note or warning box holds alternatives and special cases (gmp's
		// "ABI=32 ./configure ...", openldap's client-only build, upgrade
		// precautions): its commands are not the package's steps
		var boxes [][]int
		for _, b := range admonRE.FindAllStringIndex(inst, -1) {
			boxes = append(boxes, b)
		}
		inBox := func(at int) bool {
			for _, b := range boxes {
				if at >= b[0] && at < b[1] {
					return true
				}
			}
			return false
		}
		for _, m := range preRE.FindAllStringSubmatchIndex(inst, -1) {
			if inBox(m[0]) {
				continue
			}
			// the paragraph right before the block says what it is ("To test the
			// results, issue:", "Install the package:"); text further up may
			// talk about tests without this block being one
			gap := admonRE.ReplaceAllString(inst[prev:m[0]], "") // a note or warning is an aside
			if i := strings.LastIndex(gap, "<p"); i >= 0 {
				gap = gap[i:]
			}
			before := strings.ToLower(oneLine(gap))
			prev = m[1]
			body := inst[m[4]:m[5]]
			st := Step{Root: inst[m[2]:m[3]] == "root", Cmd: strings.TrimSpace(Text(body)),
				Placeholder: replRE.MatchString(body)}
			st.Test = !st.Root && testParaRE.MatchString(before) || testCmdRE.MatchString(st.Cmd) ||
				st.Root && rootTestParaRE.MatchString(strings.TrimSpace(before))
			if st.Cmd != "" {
				p.Steps = append(p.Steps, st)
			}
		}
	}
	if m := progRE.FindStringSubmatch(sec); m != nil {
		for _, f := range listItems(m[1]) {
			if strings.HasPrefix(f, "/") {
				p.Paths = appendNew(p.Paths, f)
			} else {
				p.Programs = appendNew(p.Programs, f)
			}
		}
	}
	if m := libsRE.FindStringSubmatch(sec); m != nil {
		for _, l := range listItems(m[1]) {
			switch {
			case strings.HasPrefix(l, "/"):
				p.Paths = appendNew(p.Paths, l)
			case libNameRE.MatchString(l):
				p.Libraries = appendNew(p.Libraries, l)
			default: // "the foo module", "libfoo.so (symlink …)": a library name in it
				for _, so := range soRE.FindAllString(l, -1) {
					p.Libraries = appendNew(p.Libraries, so)
				}
			}
		}
	}
	if m := dirsRE.FindStringSubmatch(sec); m != nil {
		for _, d := range listItems(m[1]) {
			if strings.HasPrefix(d, "/") && d != "/" {
				p.Directories = appendNew(p.Directories, strings.TrimSuffix(d, "/"))
			}
		}
	}
	return p
}

// Find returns a package by ID, or by name when that is unique.
func (b *Book) Find(name string) (*Package, error) {
	if p := b.Pkgs[name]; p != nil {
		return p, nil
	}
	var hits []*Package
	for _, p := range b.Pkgs {
		if strings.EqualFold(p.Name, name) {
			hits = append(hits, p)
		}
	}
	if len(hits) == 1 {
		return hits[0], nil
	}
	if len(hits) > 1 {
		var ids []string
		for _, p := range hits {
			ids = append(ids, p.ID)
		}
		sort.Strings(ids)
		return nil, fmt.Errorf("%q is ambiguous: %s", name, strings.Join(ids, ", "))
	}
	return nil, fmt.Errorf("no BLFS package %q (lpm blfs search)", name)
}

// Search returns packages whose ID, title or chapter has every term.
func (b *Book) Search(terms []string) []*Package {
	var out []*Package
	for _, p := range b.Pkgs {
		hay := strings.ToLower(p.ID + " " + p.Title + " " + p.Chapter)
		ok := true
		for _, t := range terms {
			if !strings.Contains(hay, strings.ToLower(t)) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (b *Book) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(f)
	if err := gob.NewEncoder(zw).Encode(b); err != nil {
		f.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func Load(path string) (*Book, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	b := &Book{}
	if err := gob.NewDecoder(zr).Decode(b); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return b, nil
}

// prefixRE matches install locations under /usr in options and variables:
// --prefix=/usr, --prefix /usr, --docdir=/usr/share/doc/x, -D
// CMAKE_INSTALL_PREFIX=/usr, -D CMAKE_INSTALL_DOCDIR=…, make PREFIX=/usr,
// meson's -D prefix=/usr. Options naming dependencies (--with-tcl=/usr/lib,
// -D PYTHON_EXECUTABLE=/usr/bin/python3) are not install locations.
var prefixRE = regexp.MustCompile(`((?:^|[\s"'])(?:--(?:prefix|exec-prefix|[a-z]*dir)[= ]|-D ?\w*(?:PREFIX|DIR|prefix|dir)=|[A-Z_]*(?:PREFIX|DIR)=|(?:prefix|[a-z]*dir)=))/usr(/|\s|$|["';&|)])`)

// Relocate rewrites the /usr install locations in a block of commands to
// prefix, and /usr/share/doc/ everywhere (steps move and fill doc
// directories). Other mentions of /usr are kept: files a root step writes
// there are moved into the prefix afterwards.
func Relocate(cmd, prefix string) string {
	var out []string
	for _, line := range strings.Split(cmd, "\n") {
		for i := 0; i < 4; i++ { // adjacent options share a separator: repeat
			n := prefixRE.ReplaceAllString(line, "${1}"+prefix+"${2}")
			if n == line {
				break
			}
			line = n
		}
		out = append(out, strings.ReplaceAll(line, "/usr/share/doc/", prefix+"/share/doc/"))
	}
	return strings.Join(out, "\n")
}
