package blfs

import (
	"errors"
	"path"
	"regexp"
	"strings"
)

// LFSBookURL is the single-page edition of an LFS release ("13.1",
// "13.1-systemd"); the systemd edition's file is named after the plain
// release number.
func LFSBookURL(release string) string {
	num := strings.TrimSuffix(release, "-systemd")
	return "https://www.linuxfromscratch.org/lfs/downloads/" + release + "/LFS-BOOK-" + num + "-NOCHUNKS.html"
}

var (
	// a chapter 3 list entry: its Download link and MD5 sum
	materialRE = regexp.MustCompile(`(?s)Download:\s*<a class="ulink"\s+href=\s*"([^"]+)".*?MD5 sum:\s*<code class=\s*"literal">([0-9a-f]{32})</code>`)
	// where chapter 3's package list and patch list start, and chapter 8
	materialsRE = regexp.MustCompile(`<a id="ch-materials-(packages|patches)"`)
	patchUseRE  = regexp.MustCompile(`\.\./([A-Za-z0-9._+-]+\.patch)\b`)
)

// ParseLFS reads the single-page LFS book: the packages of chapter 8
// (ids ch-system-NAME, here NAME in lower case: acl, bash, python …) with
// the download and MD5 sum of chapter 3's package list, and as Extra the
// patches of chapter 3 their steps apply (../NAME.patch). Every step of the
// book runs as root in the chroot; Root is not set.
func ParseLFS(page string) (*Book, error) {
	b, err := Parse(page)
	if err != nil {
		return nil, err
	}
	type material struct{ url, md5 string }
	var pkgs, patches []material
	locs := materialsRE.FindAllStringSubmatchIndex(page, -1)
	for i, l := range locs {
		end := len(page)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		section := page[l[0]:end]
		if j := strings.Index(section, `<a id="chapter-`); j > 0 && i+1 == len(locs) {
			section = section[:j] // the patch list ends where the next chapter starts
		}
		kind := page[l[2]:l[3]]
		for _, m := range materialRE.FindAllStringSubmatch(section, -1) {
			if kind == "packages" {
				pkgs = append(pkgs, material{m[1], m[2]})
			} else {
				patches = append(patches, material{m[1], m[2]})
			}
		}
	}
	if len(pkgs) == 0 {
		return nil, errors.New("no package list (chapter 3): not an LFS single-page book?")
	}
	out := &Book{Release: b.Release, Pkgs: map[string]*Package{}, Parser: ParserVersion, Kind: "lfs"}
	for id, p := range b.Pkgs {
		name, ok := strings.CutPrefix(id, "ch-system-")
		if !ok {
			continue // the temporary tools of chapters 5 to 7, the kernel, the bootloader setup
		}
		name = strings.ToLower(name)
		p.ID = name
		squash := strings.NewReplacer("-", "", "_", "")
		var withVersion []material
		for _, m := range pkgs {
			base := strings.ToLower(path.Base(m.url))
			if p.Version == "" || !strings.Contains(base, strings.ToLower(p.Version)) {
				continue
			}
			withVersion = append(withVersion, m)
			if strings.HasPrefix(squash.Replace(base), squash.Replace(name)) {
				p.URL, p.MD5 = m.url, m.md5
				break
			}
		}
		if p.URL == "" && len(withVersion) == 1 { // libelf comes from elfutils-0.195
			p.URL, p.MD5 = withVersion[0].url, withVersion[0].md5
		}
		for _, s := range p.Steps {
			for _, u := range patchUseRE.FindAllStringSubmatch(s.Cmd, -1) {
				for _, m := range patches {
					if path.Base(m.url) == u[1] && !contains(p.Extra, m.url) {
						p.Extra = append(p.Extra, m.url)
					}
				}
			}
		}
		out.Pkgs[name] = p
	}
	if len(out.Pkgs) == 0 {
		return nil, errors.New("no chapter 8 packages (ch-system-…): not an LFS book?")
	}
	return out, nil
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// installRE finds a step that installs: the build ends before it.
var installRE = regexp.MustCompile(`(?m)(\bmake\b[^\n]*\binstall\b|\bninja\b[^\n]*\binstall\b|\bmeson install\b|\bcmake --install\b|^install\s|\binstall -[a-zA-Z]|\bpip3 install\b|\binstaller\b)`)

// SplitInstall divides a package's steps (tests left out; a step with text
// to fill in kept, so the recipe fails until it is filled rather than lacking
// it: groff's PAGE=<paper_size> ./configure) into the build
// and the install: for a BLFS package root's steps are the install; for an
// LFS package (all root) the install starts at the first step that installs
// (make install, ninja install, install -v …); with no such step (Iana-Etc
// only copies two files to /etc) every step is the install.
func (p *Package) SplitInstall(lfs bool) (build, install []string) {
	inInstall := false
	for _, s := range p.Steps {
		if s.Test {
			continue
		}
		if lfs {
			if !inInstall && installRE.MatchString(s.Cmd) {
				inInstall = true
			}
		} else {
			inInstall = s.Root
		}
		if inInstall {
			install = append(install, s.Cmd)
		} else {
			build = append(build, s.Cmd)
		}
	}
	if lfs && len(install) == 0 {
		return nil, build
	}
	return build, install
}
