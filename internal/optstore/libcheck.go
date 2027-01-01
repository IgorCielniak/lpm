package optstore

import (
	"bufio"
	"debug/elf"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// The library check: every ELF file of the packages' current versions must
// find the shared libraries it needs (DT_NEEDED) the way the dynamic loader
// would: in its RPATH/RUNPATH ($ORIGIN expanded), in the system's library
// directories (/etc/ld.so.conf and the defaults), or, for programs that bring
// their own libraries (Firefox), in a library directory of the same package.
// An upgrade that renames a library (libplacebo.so.360 -> .387) shows up here
// before a program that still needs the old one fails to start.

// MissingLib is one library an ELF file needs and does not find.
type MissingLib struct {
	Package string // NAME of /opt/NAME
	File    string // the ELF file
	Lib     string // the DT_NEEDED name
}

// MissingLibs checks the current versions of the named packages (all when
// none are given; scripts are skipped).
func (l *Layout) MissingLibs(names ...string) ([]MissingLib, error) {
	if len(names) == 0 {
		pkgs, err := l.List()
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		for _, p := range pkgs {
			if !p.Script {
				names = append(names, p.Name)
			}
		}
	}
	sysDirs := l.libDirs()
	var out []MissingLib
	for _, name := range names {
		root, err := filepath.EvalSymlinks(filepath.Join(l.Opt, name, "current"))
		if err != nil {
			continue // no current version: nothing that runs
		}
		var elfs []string
		own := map[string]bool{} // directories of this package with shared libraries
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return nil
			}
			// only programs (executable) and shared libraries (.so in the name) can need
			// libraries: opening every header, source and icon is what makes this slow
			if !strings.Contains(d.Name(), ".so") {
				fi, err := d.Info()
				if err != nil || fi.Mode()&0o111 == 0 {
					return nil
				}
			}
			if isELF(p) {
				elfs = append(elfs, p)
				if strings.Contains(d.Name(), ".so") {
					own[filepath.Dir(p)] = true
				}
			}
			return nil
		})
		var ownDirs []string
		for d := range own {
			ownDirs = append(ownDirs, d)
		}
		sort.Strings(ownDirs)
		for _, f := range elfs {
			for _, lib := range missingFor(f, sysDirs, ownDirs) {
				out = append(out, MissingLib{Package: name, File: f, Lib: lib})
			}
		}
	}
	return out, nil
}

// IsELF reports whether p starts like an ELF file.
func IsELF(p string) bool { return isELF(p) }

func isELF(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	var m [4]byte
	n, _ := f.Read(m[:])
	return n == 4 && string(m[:]) == "\x7fELF"
}

// missingFor returns the DT_NEEDED libraries of an executable or shared
// library that are found nowhere.
func missingFor(file string, sysDirs, ownDirs []string) []string {
	_, missing := resolveNeeded(file, sysDirs, ownDirs)
	return missing
}

// resolveNeeded finds the DT_NEEDED libraries of an executable or shared
// library as the dynamic loader would (run paths, then ownDirs and the
// system's directories): the paths found, and the names found nowhere.
func resolveNeeded(file string, sysDirs, ownDirs []string) (found, missing []string) {
	f, err := elf.Open(file)
	if err != nil {
		return nil, nil
	}
	defer f.Close()
	if f.Type != elf.ET_EXEC && f.Type != elf.ET_DYN {
		return nil, nil // objects, kernel modules
	}
	needed, err := f.DynString(elf.DT_NEEDED)
	if err != nil || len(needed) == 0 {
		return nil, nil
	}
	var dirs []string
	for _, tag := range []elf.DynTag{elf.DT_RUNPATH, elf.DT_RPATH} {
		vals, _ := f.DynString(tag)
		for _, v := range vals {
			for _, d := range strings.Split(v, ":") {
				d = strings.ReplaceAll(strings.ReplaceAll(d, "${ORIGIN}", "$ORIGIN"), "$ORIGIN", filepath.Dir(file))
				if d != "" {
					dirs = append(dirs, d)
				}
			}
		}
	}
	dirs = append(append(dirs, sysDirs...), ownDirs...)
	for _, lib := range needed {
		if strings.Contains(lib, "/") {
			if _, err := os.Stat(lib); err != nil {
				missing = append(missing, lib)
			} else {
				found = append(found, lib)
			}
			continue
		}
		hit := ""
		for _, d := range dirs {
			if _, err := os.Stat(filepath.Join(d, lib)); err == nil {
				hit = filepath.Join(d, lib)
				break
			}
		}
		if hit == "" {
			missing = append(missing, lib)
		} else {
			found = append(found, hit)
		}
	}
	return found, missing
}

// ELFFiles lists the programs and shared libraries below root, and the
// directories with shared libraries among them.
func ELFFiles(root string) (elfs, libDirs []string) {
	own := map[string]bool{}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if !strings.Contains(d.Name(), ".so") {
			fi, err := d.Info()
			if err != nil || fi.Mode()&0o111 == 0 {
				return nil
			}
		}
		if isELF(p) {
			elfs = append(elfs, p)
			if strings.Contains(d.Name(), ".so") {
				own[filepath.Dir(p)] = true
			}
		}
		return nil
	})
	for d := range own {
		libDirs = append(libDirs, d)
	}
	sort.Strings(libDirs)
	return elfs, libDirs
}

// Linked returns the real paths (symlinks followed: /usr/local/lib/libx.so.1
// is /opt/x/1.0/lib/libx.so.1) of the libraries the ELF files need, found as
// the dynamic loader would; libraries inside ownDirs are left out.
func (l *Layout) Linked(elfs, ownDirs []string) []string {
	sysDirs := l.libDirs()
	set := map[string]bool{}
	for _, f := range elfs {
		found, _ := resolveNeeded(f, sysDirs, ownDirs)
		for _, p := range found {
			if slices.Contains(ownDirs, filepath.Dir(p)) {
				continue
			}
			if r, err := filepath.EvalSymlinks(p); err == nil {
				p = r
			}
			set[p] = true
		}
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// libDirs are the directories the dynamic loader searches: /usr/local/lib
// (lpm's links), the ones in /etc/ld.so.conf (and the files it includes) and
// the defaults, all under System.
func (l *Layout) libDirs() []string {
	if l.LibDirs != nil {
		return l.LibDirs
	}
	return append([]string{l.Local + "/lib"}, LoaderDirs(l.System)...)
}

// LoaderDirs are the directories the dynamic loader searches by default,
// under system ("" is /): the ones /etc/ld.so.conf (and what it includes)
// lists, then /lib64, /usr/lib64, /lib and /usr/lib. With a system other
// than /, the real ones follow too (the C library is still the system's).
func LoaderDirs(system string) []string {
	var dirs []string
	// read adds what the ld.so.conf p lists (and what it includes), its paths under root
	var read func(root, p string, depth int)
	read = func(root, p string, depth int) {
		if depth > 5 {
			return
		}
		f, err := os.Open(p)
		if err != nil {
			return
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if i := strings.IndexByte(line, '#'); i >= 0 {
				line = strings.TrimSpace(line[:i])
			}
			if line == "" {
				continue
			}
			if inc, ok := strings.CutPrefix(line, "include"); ok && (strings.HasPrefix(inc, " ") || strings.HasPrefix(inc, "\t")) {
				pat := strings.TrimSpace(inc)
				if !filepath.IsAbs(pat) {
					pat = filepath.Join(filepath.Dir(p), pat)
				} else {
					pat = root + pat
				}
				ms, _ := filepath.Glob(pat)
				sort.Strings(ms)
				for _, m := range ms {
					read(root, m, depth+1)
				}
				continue
			}
			for _, d := range strings.FieldsFunc(line, func(r rune) bool { return r == ':' || r == ',' || r == ' ' || r == '\t' }) {
				if filepath.IsAbs(d) && !slices.Contains(dirs, root+d) {
					dirs = append(dirs, root+d)
				}
			}
		}
	}
	read(system, system+"/etc/ld.so.conf", 0)
	for _, d := range []string{"/lib64", "/usr/lib64", "/lib", "/usr/lib"} {
		dirs = append(dirs, system+d)
		if system != "" {
			dirs = append(dirs, d) // a test or staging root: the C library is still the system's
		}
	}
	if system != "" {
		// and the system's own directories for it: on Debian and the like the C library is in
		// /lib/x86_64-linux-gnu, which only its ld.so.conf names
		read("", "/etc/ld.so.conf", 0)
	}
	return dirs
}
