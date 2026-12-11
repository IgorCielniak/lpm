package sysnap

import (
	"bufio"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
)

// Resolve finds a snapshot by name or path: lpm's own, snap(1)'s and
// snapper's (/.snapshots/N/snapshot) are looked for.
func (m *Manager) Resolve(name string) (string, error) {
	if filepath.IsAbs(name) {
		if fi, err := os.Stat(name); err == nil && fi.IsDir() {
			return name, nil
		}
		return "", fmt.Errorf("no snapshot at %s", name)
	}
	if name == "" || strings.Contains(name, "/") || name == "." || name == ".." {
		return "", fmt.Errorf("%q is not a snapshot name", name)
	}
	for _, p := range []string{
		filepath.Join(m.Dir, name),
		filepath.Join(m.Root, ".snapshots", name),
		filepath.Join(m.Root, ".snapshots", name, "snapshot"),
	} {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() && !isSnapperDir(p) {
			return p, nil
		}
	}
	return "", fmt.Errorf("no snapshot %q (lpm snapshots list)", name)
}

// isSnapperDir: snapper's /.snapshots/N holds info.xml and the tree in snapshot/.
func isSnapperDir(p string) bool {
	_, err := os.Stat(filepath.Join(p, "info.xml"))
	return err == nil
}

// Packages maps a package database (opt, dpkg, pacman, apk, xbps, rpm) to its
// packages (name → version) in a root.
type Packages map[string]map[string]string

// ReadPackages reads every package database found under root.
func ReadPackages(root string) Packages {
	out := Packages{}
	add := func(db string, m map[string]string) {
		if len(m) > 0 {
			out[db] = m
		}
	}
	add("/opt", readOpt(root))
	add("dpkg", readDpkg(filepath.Join(root, "var/lib/dpkg/status")))
	add("pacman", readPacman(filepath.Join(root, "var/lib/pacman/local")))
	add("apk", readApk(filepath.Join(root, "lib/apk/db/installed")))
	add("xbps", readXbps(filepath.Join(root, "var/db/xbps")))
	add("rpm", readRpm(root))
	return out
}

func readOpt(root string) map[string]string {
	m := map[string]string{}
	ents, _ := os.ReadDir(filepath.Join(root, "opt"))
	for _, e := range ents {
		if cur, err := os.Readlink(filepath.Join(root, "opt", e.Name(), "current")); err == nil {
			m[e.Name()] = filepath.Base(cur)
		}
	}
	scripts, _ := os.ReadDir(filepath.Join(root, "opt/scripts"))
	for _, e := range scripts {
		if e.IsDir() {
			m["scripts/"+e.Name()] = "script"
		}
	}
	return m
}

// stanzas calls fn with the "Key: value" fields of each blank-line separated stanza.
func stanzas(path string, fn func(map[string]string)) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	cur := map[string]string{}
	flush := func() {
		if len(cur) > 0 {
			fn(cur)
		}
		cur = map[string]string{}
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			flush()
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			continue
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			cur[k] = strings.TrimSpace(v)
		}
	}
	flush()
}

func readDpkg(path string) map[string]string {
	m := map[string]string{}
	stanzas(path, func(s map[string]string) {
		if strings.HasSuffix(s["Status"], " installed") {
			name := s["Package"]
			if a := s["Architecture"]; a != "" && a != "all" && m[name] != "" {
				name += ":" + a
			}
			m[name] = s["Version"]
		}
	})
	return m
}

func readApk(path string) map[string]string {
	m := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		return m
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	name := ""
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "P:"):
			name = line[2:]
		case strings.HasPrefix(line, "V:") && name != "":
			m[name] = line[2:]
		case line == "":
			name = ""
		}
	}
	return m
}

func readPacman(dir string) map[string]string {
	m := map[string]string{}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(dir, e.Name(), "desc"))
		if err != nil {
			continue
		}
		lines := strings.Split(string(b), "\n")
		var name, ver string
		for i := 0; i+1 < len(lines); i++ {
			switch lines[i] {
			case "%NAME%":
				name = lines[i+1]
			case "%VERSION%":
				ver = lines[i+1]
			}
		}
		if name != "" {
			m[name] = ver
		}
	}
	return m
}

var pkgverRE = regexp.MustCompile(`<key>pkgver</key>\s*<string>([^<]+)</string>`)

func readXbps(dir string) map[string]string {
	m := map[string]string{}
	files, _ := filepath.Glob(filepath.Join(dir, "pkgdb-*.plist"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, sm := range pkgverRE.FindAllStringSubmatch(string(b), -1) {
			pv := sm[1] // name-version_revision
			if i := strings.LastIndexByte(pv, '-'); i > 0 {
				m[pv[:i]] = pv[i+1:]
			}
		}
	}
	return m
}

func readRpm(root string) map[string]string {
	m := map[string]string{}
	if _, err := os.Stat(filepath.Join(root, "var/lib/rpm")); err != nil {
		if _, err := os.Stat(filepath.Join(root, "usr/lib/sysimage/rpm")); err != nil {
			return m
		}
	}
	rpm, err := exec.LookPath("rpm")
	if err != nil {
		return m
	}
	out, err := exec.Command(rpm, "--root", root, "-qa", "--qf", `%{NAME}.%{ARCH} %{EPOCHNUM}:%{VERSION}-%{RELEASE}\n`).Output()
	if err != nil {
		return m
	}
	for _, l := range strings.Split(string(out), "\n") {
		if n, v, ok := strings.Cut(l, " "); ok {
			m[n] = strings.TrimPrefix(v, "0:")
		}
	}
	return m
}

// Change is one package difference.
type Change struct {
	DB, Name, From, To string // From "" = added, To "" = removed
}

// DiffPackages compares two package sets.
func DiffPackages(old, cur Packages) []Change {
	var out []Change
	dbs := map[string]bool{}
	for d := range old {
		dbs[d] = true
	}
	for d := range cur {
		dbs[d] = true
	}
	for d := range dbs {
		o, c := old[d], cur[d]
		for n, v := range o {
			if cv, ok := c[n]; !ok {
				out = append(out, Change{d, n, v, ""})
			} else if cv != v {
				out = append(out, Change{d, n, v, cv})
			}
		}
		for n, v := range c {
			if _, ok := o[n]; !ok {
				out = append(out, Change{d, n, "", v})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DB != out[j].DB {
			return out[i].DB < out[j].DB
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// FileChange is one difference between two trees: A(dded), D(eleted), M(odified).
type FileChange struct {
	Kind byte
	Path string
	How  string // for M: what differs
}

type entry struct {
	mode  fs.FileMode
	size  int64
	mtime int64
	link  string
}

// scan lists a tree (one filesystem / subvolume: nested mounts and
// subvolumes are not entered).
func scan(root string) (map[string]entry, error) {
	out := map[string]entry{}
	var dev uint64
	if fi, err := os.Lstat(root); err != nil {
		return nil, err
	} else if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		dev = uint64(st.Dev)
	}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && d.IsDir() && uint64(st.Dev) != dev {
			return filepath.SkipDir
		}
		e := entry{mode: fi.Mode(), size: fi.Size(), mtime: fi.ModTime().UnixNano()}
		if fi.IsDir() {
			e.size, e.mtime = 0, 0
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			e.link, _ = os.Readlink(p)
		}
		out[rel] = e
		return nil
	})
	return out, err
}

// DiffFiles compares the tree at oldRoot/rel with curRoot/rel.
func DiffFiles(oldRoot, curRoot, rel string) ([]FileChange, error) {
	rel = strings.TrimPrefix(filepath.Clean("/"+rel), "/")
	o, err := scan(filepath.Join(oldRoot, rel))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	c, err := scan(filepath.Join(curRoot, rel))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var out []FileChange
	name := func(p string) string { return "/" + filepath.Join(rel, p) }
	for p, oe := range o {
		ce, ok := c[p]
		switch {
		case !ok:
			out = append(out, FileChange{'D', name(p), ""})
		case oe.mode.Type() != ce.mode.Type():
			out = append(out, FileChange{'M', name(p), "type"})
		case oe.link != ce.link:
			out = append(out, FileChange{'M', name(p), "link target"})
		case oe.size != ce.size || oe.mtime != ce.mtime:
			out = append(out, FileChange{'M', name(p), "content"})
		case oe.mode != ce.mode:
			out = append(out, FileChange{'M', name(p), "mode"})
		}
	}
	for p := range c {
		if _, ok := o[p]; !ok {
			out = append(out, FileChange{'A', name(p), ""})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}
