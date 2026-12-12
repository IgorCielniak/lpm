package blfs

import (
	"path"
	"regexp"
	"sort"
	"strings"
)

// A group page (Xorg Libraries, XCB Utilities, Xorg Applications, Xorg
// Fonts…) downloads a list of packages and builds them in one loop:
//
//	cat > lib-7.md5 << "EOF"
//	b617a053d2003cc81309f4e13d01379c  libX11-1.8.13.tar.xz
//	EOF
//	for package in $(grep -v '^#' ../lib-7.md5 | awk '{print $2}')
//	do
//	  packagedir=${package%.tar.?z*}
//	  tar -xf $package
//	  pushd $packagedir
//	  ./configure $XORG_CONFIG; make; as_root make install
//	  popd
//	  rm -rf $packagedir
//	done
//
// splitDownloadList makes each listed file a package of its own: its
// version, download and MD5, the loop's body for its one file as steps,
// and the page's programs and libraries that are its by name.

var (
	loopRE = regexp.MustCompile(`(?s)^for package in \$\(grep -v '\^#' \.\./[\w.-]+ \| awk '\{print \$\d\}'\)\s*\ndo\n(.*)\ndone\s*$`)
	// lines of the loop's body lpm does itself (it unpacks into the source
	// directory) or that do not belong in one package (ldconfig: a trigger)
	loopDropRE  = regexp.MustCompile(`^\s*(?:as_root\s+)?(?:tar -xf \$package|pushd \$packagedir|popd|rm -rf \$packagedir|/sbin/ldconfig|ldconfig)\s*$`)
	caseStartRE = regexp.MustCompile(`^(\s*)case \$packagedir in\s*$`)
	casePatRE   = regexp.MustCompile(`^\s*([^()]+?)\s*\)\s*$`)
)

// asRootPrologue records what the book runs as root (as_root make install),
// with the directory it runs in, for the install step to run as root.
const asRootPrologue = `# the book's as_root: recorded here, run as root by the install step
LPM_AS_ROOT="$PWD/.lpm-as-root"
: > "$LPM_AS_ROOT"
as_root() { echo "cd '$PWD' && $*" >> "$LPM_AS_ROOT"; }
`

// AsRootInstall runs what the build recorded with as_root.
const AsRootInstall = `sh -e ./.lpm-as-root`

func splitDownloadList(b *Book, g *Package, sec string) {
	m := dlListRE.FindStringSubmatch(sec)
	if m == nil || g == nil {
		return
	}
	var loop string
	var after []Step
	for _, s := range g.Steps {
		switch {
		case loopRE.MatchString(s.Cmd):
			loop = loopRE.FindStringSubmatch(s.Cmd)[1]
		case loop != "" && !s.Test && strings.TrimSpace(s.Cmd) != "exit":
			after = append(after, s)
		}
	}
	var parts []*Package
	for _, line := range strings.Split(Text(m[2]), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || strings.HasPrefix(f[0], "#") || len(f[0]) != 32 {
			continue
		}
		file, dir := f[len(f)-1], ""
		if len(f) == 3 {
			dir = f[1]
		}
		stem := extRE.ReplaceAllString(file, "")
		vm := fileVersion(stem)
		if vm == nil {
			continue
		}
		id := strings.ToLower(vm[1])
		if _, dup := b.Pkgs[id]; dup {
			id = g.ID + "-" + id
		}
		if _, dup := b.Pkgs[id]; dup {
			continue
		}
		p := &Package{ID: id, Title: vm[1] + "-" + vm[2], Name: vm[1], Version: vm[2], Chapter: g.Chapter,
			URL: g.URL + dir + file, MD5: f[0], Group: g.ID, After: after,
			Required: g.Required, Recommended: g.Recommended, Optional: g.Optional, External: g.External}
		if loop != "" {
			p.Steps = []Step{{Cmd: "package=" + file + "\n" + asRootPrologue + loopBody(loop, stem)}, {Root: true, Cmd: AsRootInstall}}
		}
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		return
	}
	// the page keeps what no part is named after (xkbutils' xkbbell…)
	g.Programs = assign(g.Programs, parts, func(p *Package, s string) { p.Programs = append(p.Programs, s) }, false)
	g.Libraries = assign(g.Libraries, parts, func(p *Package, s string) { p.Libraries = append(p.Libraries, s) }, true)
	for _, p := range parts {
		b.Pkgs[p.ID] = p
		g.Parts = append(g.Parts, p.ID)
	}
}

// loopBody is the loop's body for one package: without what lpm does
// itself, with only the branch of a case $packagedir that is this one's.
func loopBody(loop, packagedir string) string {
	lines := strings.Split(loop, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if loopDropRE.MatchString(l) {
			continue
		}
		if cm := caseStartRE.FindStringSubmatch(l); cm != nil {
			if branch, end, ok := caseBranch(lines, i, packagedir); ok {
				out = append(out, branch...)
				i = end
				continue
			}
		}
		out = append(out, l)
	}
	// common indentation off
	minIndent := -1
	for _, l := range out {
		if strings.TrimSpace(l) == "" {
			continue
		}
		n := len(l) - len(strings.TrimLeft(l, " "))
		if minIndent < 0 || n < minIndent {
			minIndent = n
		}
	}
	for i, l := range out {
		if len(l) >= minIndent && minIndent > 0 {
			out[i] = l[minIndent:]
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n")) + "\n"
}

// caseBranch reads case $packagedir in … esac from line start: the body of
// the first branch whose pattern matches packagedir, and the esac line.
// ok is false when it is not of the simple form (then it stays as it is).
func caseBranch(lines []string, start int, packagedir string) (branch []string, end int, ok bool) {
	var cur []string
	matched, inBranch, found := false, false, false
	for i := start + 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		switch {
		case t == "esac":
			if inBranch {
				return nil, 0, false // a branch without ;;
			}
			return branch, i, true
		case !inBranch && t == "":
		case !inBranch:
			pm := casePatRE.FindStringSubmatch(lines[i])
			if pm == nil {
				return nil, 0, false
			}
			inBranch, cur = true, nil
			matched = false
			for _, alt := range strings.Split(pm[1], "|") {
				if ok, err := path.Match(strings.TrimSpace(alt), packagedir); err == nil && ok {
					matched = true
				}
			}
		case t == ";;":
			inBranch = false
			if matched && !found {
				branch, found = cur, true
			}
		default:
			cur = append(cur, lines[i])
		}
	}
	return nil, 0, false
}

// assign gives each name of a group page's list to the part it is named
// after: the longest part name it starts with (libXmuu.so is libXmu's,
// libXtst.so is libXtst's, not libXt's), comparing without "lib", case and
// separators for libraries (libxcb-render-util.so is
// xcb-util-renderutil's). It returns the names that match no part.
func assign(names []string, parts []*Package, add func(*Package, string), lib bool) (left []string) {
	norm := func(s string) string {
		s = strings.ToLower(s)
		if lib {
			s = strings.TrimPrefix(s, "lib")
			s = strings.ReplaceAll(s, "util-", "")
			s = strings.NewReplacer("-", "", "_", "", ".", "").Replace(s)
		}
		return s
	}
	sorted := append([]*Package(nil), parts...)
	sort.Slice(sorted, func(i, j int) bool { return len(sorted[i].Name) > len(sorted[j].Name) })
	for _, n := range names {
		key := n
		if lib {
			key = strings.SplitN(n, ".so", 2)[0]
			key = strings.TrimSuffix(key, ".a")
		}
		k := norm(key)
		done := false
		for _, p := range sorted {
			pn := norm(p.Name)
			if lib {
				// the library's name starts with the part's (libXaw6, libXaw7 are libXaw's)
				if strings.HasPrefix(k, pn) {
					add(p, n)
					done = true
					break
				}
			} else if k == pn {
				add(p, n)
				done = true
				break
			}
		}
		if !done {
			left = append(left, n)
		}
	}
	return left
}

var plainVerRE = regexp.MustCompile(`^\d+(\.\w+)*$`)

// fileVersion splits a download's name into name and version: at the first
// "-" followed by a version without "-" (font-adobe-100dpi-1.0.4 is
// font-adobe-100dpi 1.0.4), else as verRE does.
func fileVersion(stem string) []string {
	for i := 0; i < len(stem); i++ {
		if stem[i] == '-' && i > 0 && plainVerRE.MatchString(stem[i+1:]) {
			return []string{stem, stem[:i], stem[i+1:]}
		}
	}
	return verRE.FindStringSubmatch(stem)
}
