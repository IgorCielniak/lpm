package hostcmd

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

// sysIndex is what the system has in the places a book package's files are
// looked up by name: man and info pages, translations, library directories
// and pkg-config files, each read once.
type sysIndex struct {
	root    string
	man     map[string][]string // program name → its man pages
	info    map[string][]string // manual name → its info files
	locale  map[string][]string // text domain → its .mo files
	libs    []string            // the files in the library directories (system paths)
	pc      map[string][]string // libX → the .pc files that describe it
	recs    *[]swRecord         // the install records (records)
	names   map[string][]sysFile
	sources string // the LFS sources directory (/sources)
}

// progManSect are the man sections of programs (commands, games, system
// administration): chown(2), kill(2), ip(7), man(7) are man-pages' pages of
// the same names, and POSIX's are in man1p.
var progManSect = map[string]bool{"man1": true, "man6": true, "man8": true}

var (
	binDirs = []string{"/usr/bin", "/usr/sbin", "/usr/libexec"}
	libDirs = []string{"/usr/lib", "/usr/lib64"}
	compExt = []string{".gz", ".xz", ".bz2", ".zst"}
)

// uniqueDirs drops the directories that are another one of the list under
// another name (/usr/lib64 -> lib after lpm sys merge-lib64): their files
// would be listed twice.
func uniqueDirs(root string, dirs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range dirs {
		key := filepath.Join(root, d)
		if r, err := filepath.EvalSymlinks(key); err == nil {
			key = r
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, d)
		}
	}
	return out
}

func newSysIndex(root string) *sysIndex {
	x := &sysIndex{root: root, sources: filepath.Join(root, "/sources"), man: map[string][]string{}, info: map[string][]string{}, locale: map[string][]string{}, pc: map[string][]string{}}
	sys := func(p string) string {
		rel, _ := filepath.Rel(root, p)
		return filepath.Join("/", rel)
	}
	// man pages: /usr/share/man[/LANG]/manS/NAME.S[.gz]
	filepath.WalkDir(filepath.Join(root, "/usr/share/man"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		sect := strings.TrimPrefix(filepath.Base(filepath.Dir(p)), "man")
		if sect == "" || sect[0] < '0' || sect[0] > '9' {
			return nil
		}
		name := filepath.Base(p)
		for _, c := range compExt {
			name = strings.TrimSuffix(name, c)
		}
		if i := strings.LastIndex(name, "."); i > 0 && strings.HasPrefix(name[i+1:], sect[:1]) {
			x.man[name[:i]] = append(x.man[name[:i]], sys(p))
		}
		return nil
	})
	if ents, err := os.ReadDir(filepath.Join(root, "/usr/share/info")); err == nil {
		for _, e := range ents {
			if n, _, ok := strings.Cut(e.Name(), ".info"); ok {
				x.info[n] = append(x.info[n], filepath.Join("/usr/share/info", e.Name()))
			}
		}
	}
	if langs, err := os.ReadDir(filepath.Join(root, "/usr/share/locale")); err == nil {
		for _, l := range langs {
			dir := filepath.Join("/usr/share/locale", l.Name(), "LC_MESSAGES")
			ents, _ := os.ReadDir(filepath.Join(root, dir))
			for _, e := range ents {
				if d, ok := strings.CutSuffix(e.Name(), ".mo"); ok {
					x.locale[d] = append(x.locale[d], filepath.Join(dir, e.Name()))
				}
			}
		}
	}
	seen := map[string]bool{}
	for _, d := range libDirs {
		real, err := filepath.EvalSymlinks(filepath.Join(root, d))
		if err != nil || seen[real] {
			continue
		}
		seen[real] = true
		ents, _ := os.ReadDir(real)
		for _, e := range ents {
			if !e.IsDir() {
				x.libs = append(x.libs, filepath.Join(d, e.Name()))
			}
		}
	}
	for _, d := range uniqueDirs(root, []string{"/usr/lib/pkgconfig", "/usr/lib64/pkgconfig", "/usr/share/pkgconfig"}) {
		ents, _ := os.ReadDir(filepath.Join(root, d))
		for _, e := range ents {
			if !strings.HasSuffix(e.Name(), ".pc") {
				continue
			}
			pc := filepath.Join(d, e.Name())
			for _, l := range pcLibs(filepath.Join(root, pc)) {
				x.pc["lib"+l] = append(x.pc["lib"+l], pc)
			}
		}
	}
	return x
}

// pcLibs lists the library a .pc file describes: the first -lNAME of its
// Libs line (the others are what it links against: libmpdec.pc has -lm,
// and is not glibc's).
func pcLibs(file string) []string {
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "Libs:") {
			continue
		}
		for _, w := range strings.Fields(strings.TrimPrefix(line, "Libs:")) {
			if l, ok := strings.CutPrefix(w, "-l"); ok && l != "" {
				return []string{l}
			}
		}
	}
	return out
}

func (x *sysIndex) exists(p string) bool {
	_, err := os.Lstat(filepath.Join(x.root, p))
	return err == nil
}

// bookFiles lists the paths on the system that book package p, installed
// at version ver, has by the book's lists: its programs (and the files
// their symlinks point to next to them), their man pages, its libraries
// (with their versioned names, .la files and the pkg-config files that link
// them), its directories (the book's version in their names replaced by
// ver), the paths the lists name, its info manual, translations and
// documentation directory. Only what exists is listed, and nothing in /boot
// (GRUB's /boot/grub is what grub-install wrote for this machine).
func (x *sysIndex) bookFiles(p *blfs.Package, ver string) []string {
	set := map[string]bool{}
	add := func(path string) {
		if x.exists(path) {
			set[path] = true
		}
	}
	for _, prog := range p.Programs {
		for _, d := range binDirs {
			path := filepath.Join(d, prog)
			if !x.exists(path) {
				continue
			}
			set[path] = true
			// a symlink to a file beside it (python3 → python3.14)
			if t, err := os.Readlink(filepath.Join(x.root, path)); err == nil && !strings.Contains(t, "/") {
				add(filepath.Join(d, t))
			}
		}
		for _, m := range x.man[prog] {
			if progManSect[filepath.Base(filepath.Dir(m))] {
				set[m] = true
			}
		}
	}
	for _, lib := range p.Libraries {
		stem := strings.TrimSuffix(lib, ".a")
		so := strings.HasSuffix(lib, ".so") || strings.Contains(lib, ".so.")
		for _, f := range x.libs {
			b := filepath.Base(f)
			if b == lib || so && strings.HasPrefix(b, lib+".") {
				set[f] = true
			}
		}
		if so {
			base, _, _ := strings.Cut(lib, ".so")
			for _, d := range uniqueDirs(x.root, libDirs) {
				add(filepath.Join(d, base+".la"))
			}
			for _, pc := range x.pc[base] {
				set[pc] = true
			}
		} else {
			for _, pc := range x.pc[stem] {
				set[pc] = true
			}
		}
	}
	for _, d := range p.Directories {
		if ver != "" && p.Version != "" && ver != p.Version {
			d = strings.ReplaceAll(d, p.Version, ver)
		}
		if !x.exists(d) { // the book's /usr/lib/python3 is /usr/lib/python3.14
			d = x.versionedSibling(d)
		}
		add(d)
	}
	for _, path := range p.Paths {
		add(path)
	}
	names := map[string]bool{strings.ToLower(p.ID): true}
	if p.Name != "" {
		names[strings.ToLower(p.Name)] = true
	}
	for n := range names {
		for _, f := range x.info[n] {
			set[f] = true
		}
		for _, f := range x.locale[n] {
			set[f] = true
		}
		add(filepath.Join("/usr/share/doc", n+"-"+ver))
	}
	out := make([]string, 0, len(set))
	for p := range set {
		if !strings.HasPrefix(p, "/boot/") { // what grub-install writes for this machine; the kernels' (lpm kernel)
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// olderSlack is how much older than the files a book package's lists name
// (the median of their times) a file below one of its directories may be
// and still count as its own without more (GCC was installed in two goes,
// three days apart; a release's files are dated months before it): an older one kept the time of its source archive (headers
// gcc copies, data an install copies with its time) or is other software's
// (gtk3's gtkbuilder.its in gettext's /usr/share/gettext/its): it is the
// package's when the package's source archive has it (archiveSums).
const olderSlack = 30 * 24 * time.Hour

// laterSlack is how much newer than the files a book package's lists name
// (the median of their times) a file below one of its directories may be
// and still count as its own: the files of one install are minutes apart
// (stripping only makes the named ones newer).
const laterSlack = 6 * time.Hour

// bookPaths expands what bookFiles lists for p into the paths it claims.
// Below its directories it leaves out the files much newer than the files
// the lists name (the median of their times: one named file changed later,
// a symlink made by hand, does not move it): other software installed them there later (D-Bus's
// /usr/share/dbus-1/services has the service files of every package that
// has one, glibc's /usr/include/sys has alsa-lib's asoundlib.h); those come
// back as later. Those more than olderSlack older come back as older, for
// the caller to check against the package's archive. A path the lists name
// is always claimed, whatever its age.
func (x *sysIndex) bookPaths(p *blfs.Package, ver string) (paths, later, older []string) {
	files := x.bookFiles(p, ver)
	named := map[string]bool{}
	var times []time.Time
	for _, f := range files {
		named[f] = true
		if fi, err := os.Lstat(filepath.Join(x.root, f)); err == nil && !fi.IsDir() {
			times = append(times, fi.ModTime())
		}
	}
	var usual time.Time
	if len(times) > 0 {
		sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
		usual = times[(len(times)-1)/2]
	}
	seen := map[string]bool{}
	for _, f := range files {
		for _, path := range x.expand(f) {
			if seen[path] || path != f && named[path] {
				continue // listed by name: added as itself
			}
			seen[path] = true
			if path != f && !usual.IsZero() {
				if fi, err := os.Lstat(filepath.Join(x.root, path)); err == nil && !fi.IsDir() {
					switch t := fi.ModTime(); {
					case t.After(usual.Add(laterSlack)):
						later = append(later, path)
						continue
					case t.Before(usual.Add(-olderSlack)):
						older = append(older, path)
						continue
					}
				}
			}
			paths = append(paths, path)
		}
	}
	return paths, later, older
}

// softwareKey names the software a book package builds, so that the same
// software in the LFS and the BLFS book (Python in LFS, python3 in BLFS)
// counts as one claimant: its source archive's name without the version,
// else its ID.
func softwareKey(p *blfs.Package) string {
	if p.URL == "" {
		return "id:" + p.ID
	}
	s := strings.ToLower(filepath.Base(p.URL))
	// the archive's name before its version: libxxf86vm of libXxf86vm-1.1.7 (not
	// "libxxf", which libXxf86dga would share), libx11 of libX11-1.8.13
	if m := archiveVersionRE.FindStringSubmatch(s); m != nil && m[1] != "" {
		return "src:" + m[1]
	}
	if i := strings.IndexAny(s, "0123456789"); i > 1 {
		s = strings.TrimRight(s[:i], "-_.v")
	}
	return "src:" + s
}

// bookClaims maps each path to the software (softwareKey) whose book lists
// claim it, over the book packages present on the system (and the IDs in
// extra). A path below a claimed directory is claimed by it too, unless it
// is much newer than the package's named files (bookPaths). vers gives
// the installed version of a package by ID ("" is the book's).
func (x *sysIndex) bookClaims(books []*blfs.Book, extra map[string]bool, vers func(id string) string) map[string][]string {
	claims := map[string][]string{}
	owned := map[string][]string{} // each software's paths
	// what software recorded itself installing is its own: a book package
	// that lists it too (python lists pip3, pip's RECORD has it) does not get it
	for _, r := range x.records() {
		for _, p := range r.paths {
			claims[p] = append(claims[p], "rec:"+r.key())
		}
	}
	for _, b := range books {
		if b == nil {
			continue
		}
		for id, p := range b.Pkgs {
			if len(p.Parts) > 0 { // a page of several packages: its parts claim their files
				continue
			}
			if !extra[id] && bookPresent(p, x.root, nil) == "" {
				continue
			}
			key := softwareKey(p)
			ver := cmpOr(vers(id), p.Version)
			paths, _, older := x.bookPaths(p, ver)
			for _, path := range append(paths, older...) { // older: perhaps its (shared when another list names it)
				if !containsStr(claims[path], key) {
					claims[path] = append(claims[path], key)
				}
			}
			owned[key] = append(owned[key], paths...)
		}
	}
	x.settleClaims(claims, owned)
	return claims
}

// claimSlack is how close to a package's own files a file two book lists
// name must have been installed to be that package's.
const claimSlack = time.Hour

// settleClaims gives a file two book lists name (LFS inetutils and BLFS
// traceroute both list /usr/bin/traceroute) to the one whose files were
// installed when it was: each claimant's time is the median of its files
// no other list names (a page whose only file is the contested one has
// none), and the file goes to the single claimant within claimSlack of it.
// Otherwise it stays shared (left out). Install records are never settled
// against.
func (x *sysIndex) settleClaims(claims map[string][]string, owned map[string][]string) {
	when := map[string]time.Time{}
	for key, paths := range owned {
		var times []time.Time
		for _, p := range paths {
			if len(claims[p]) != 1 {
				continue
			}
			if fi, err := os.Lstat(filepath.Join(x.root, p)); err == nil && !fi.IsDir() {
				times = append(times, fi.ModTime())
			}
		}
		if len(times) > 0 {
			sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
			when[key] = times[(len(times)-1)/2]
		}
	}
	for path, c := range claims {
		if len(c) < 2 || slices.ContainsFunc(c, func(k string) bool { return strings.HasPrefix(k, "rec:") }) {
			continue
		}
		fi, err := os.Lstat(filepath.Join(x.root, path))
		if err != nil || fi.IsDir() {
			continue
		}
		hit := ""
		for _, k := range c {
			w, ok := when[k]
			if !ok {
				continue
			}
			if d := fi.ModTime().Sub(w); d <= claimSlack && d >= -claimSlack {
				if hit != "" {
					hit = ""
					break
				}
				hit = k
			}
		}
		if hit != "" {
			claims[path] = []string{hit}
		}
	}
}

// versionedSibling finds the one directory next to d whose name is d's
// followed by a version (python3 → python3.14); d itself when there is
// not exactly one.
func (x *sysIndex) versionedSibling(d string) string {
	ents, err := os.ReadDir(filepath.Join(x.root, filepath.Dir(d)))
	if err != nil {
		return d
	}
	base, hit := filepath.Base(d), ""
	for _, e := range ents {
		n := e.Name()
		if !e.IsDir() || !strings.HasPrefix(n, base) || len(n) < len(base)+2 {
			continue
		}
		if sep := n[len(base)]; (sep == '.' || sep == '-') && n[len(base)+1] >= '0' && n[len(base)+1] <= '9' {
			if hit != "" {
				return d
			}
			hit = filepath.Join(filepath.Dir(d), n)
		}
	}
	return cmpOr(hit, d)
}

// sharedDirs are where other software installs modules into a language's
// tree: a book package that lists the tree does not get what is in them
// (each module's own record says whose a file is).
var sharedDirs = map[string]bool{"site-packages": true, "dist-packages": true, "site_perl": true, "vendor_perl": true}

// expand lists a path and, for a directory, everything below it except
// what is in the shared module directories.
func (x *sysIndex) expand(path string) []string {
	out := []string{path}
	full := filepath.Join(x.root, path)
	if fi, err := os.Lstat(full); err != nil || !fi.IsDir() {
		return out
	}
	filepath.WalkDir(full, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == full {
			return nil
		}
		rel, _ := filepath.Rel(x.root, p)
		out = append(out, filepath.Join("/", rel))
		if d.IsDir() && sharedDirs[d.Name()] {
			return filepath.SkipDir // the directory, not its contents
		}
		return nil
	})
	return out
}

func containsStr(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
