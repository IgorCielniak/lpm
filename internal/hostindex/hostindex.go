// Package hostindex reads the host package manager's own repository metadata
// (apt lists, pacman sync dbs, apk/dnf/zypper/xbps caches) with getod's
// parsers, so native packages can be searched like any getod source.
package hostindex

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/getod/internal/archive"
	"github.com/IgorCielniak/getod/internal/backend/apk"
	"github.com/IgorCielniak/getod/internal/backend/deb"
	"github.com/IgorCielniak/getod/internal/backend/pacman"
	"github.com/IgorCielniak/getod/internal/backend/rpm"
	"github.com/IgorCielniak/getod/internal/backend/xbps"
	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/native"
	"github.com/IgorCielniak/getod/internal/pkg"
)

// ErrUnsupported means the manager keeps no metadata getod can read.
var ErrUnsupported = errors.New("native metadata not readable")

// Files returns the metadata files of manager m (root "" or the Termux prefix).
func Files(m *native.Manager, root string) []string {
	home, _ := os.UserHomeDir()
	var globs []string
	switch m.Name {
	case "apt", "pkg":
		globs = []string{root + "/var/lib/apt/lists/*_Packages", root + "/var/lib/apt/lists/*_Packages.gz",
			root + "/var/lib/apt/lists/*_Packages.xz", root + "/var/lib/apt/lists/*_Packages.zst"}
	case "pacman":
		globs = []string{root + "/var/lib/pacman/sync/*.db"}
	case "apk":
		globs = []string{root + "/var/cache/apk/APKINDEX.*.tar.gz", root + "/etc/apk/cache/APKINDEX.*.tar.gz"}
	case "dnf", "yum", "rpm-ostree":
		globs = []string{root + "/var/cache/libdnf5/*/repodata/*primary.xml*", root + "/var/cache/dnf/*/repodata/*primary.xml*",
			root + "/var/cache/yum/*/*/repodata/*primary.xml*", home + "/.cache/libdnf5/*/repodata/*primary.xml*"}
	case "zypper":
		globs = []string{root + "/var/cache/zypp/raw/*/repodata/*primary.xml*"}
	case "xbps":
		globs = []string{root + "/var/db/xbps/*/*-repodata"}
	}
	return globAll(globs)
}

// globAll expands patterns, listing each directory only once when only
// the last path element has wildcards (the usual case).
func globAll(globs []string) []string {
	var out []string
	byDir := map[string][]string{}
	var dirs []string
	for _, g := range globs {
		dir, base := filepath.Split(g)
		if strings.ContainsAny(dir, "*?[") {
			m, _ := filepath.Glob(g)
			out = append(out, m...)
			continue
		}
		if _, ok := byDir[dir]; !ok {
			dirs = append(dirs, dir)
		}
		byDir[dir] = append(byDir[dir], base)
	}
	for _, dir := range dirs {
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			for _, pat := range byDir[dir] {
				if ok, _ := filepath.Match(pat, e.Name()); ok {
					out = append(out, dir+e.Name())
					break
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func fingerprint(files []string) string {
	h := sha256.New()
	for _, f := range files {
		if fi, err := os.Stat(f); err == nil {
			fmt.Fprintf(h, "%s:%d:%d\n", f, fi.Size(), fi.ModTime().UnixNano())
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Summary returns a summary of the native repositories, cached in the getod
// index directory and rebuilt when the host metadata changes.
func Summary(m *native.Manager, p config.Paths) (*pkg.Index, error) {
	root := ""
	if m.Name == "pkg" {
		root = p.TermuxPrefix
	}
	files := Files(m, root)
	if len(files) == 0 {
		return nil, ErrUnsupported
	}
	fp := fingerprint(files)
	lixPath := filepath.Join(p.IndexDir(), "native-"+m.Name+".lix")
	fpPath := lixPath + ".fp"
	old := filepath.Join(p.IndexDir(), "native-"+m.Name+".sum") // older format
	os.Remove(old)
	os.Remove(old + ".fp")
	if old, err := os.ReadFile(fpPath); err == nil && string(old) == fp {
		if ix, err := pkg.OpenLix(lixPath); err == nil && !ix.OldFormat() {
			return ix, nil
		}
	}
	ix := &pkg.Index{Source: "native", Backend: m.Family}
	if ix.Backend == "other" {
		ix.Backend = "deb"
	}
	for _, f := range files {
		ps, err := parse(m, f)
		if err != nil {
			continue // one unreadable list should not hide the rest
		}
		ix.Packages = append(ix.Packages, ps...)
	}
	if len(ix.Packages) == 0 {
		return nil, ErrUnsupported
	}
	if err := pkg.WriteLix(ix, lixPath); err == nil {
		os.WriteFile(fpPath, []byte(fp), 0o644)
		if lx, err := pkg.OpenLix(lixPath); err == nil {
			return lx, nil
		}
	}
	ix.Build()
	return ix, nil
}

func parse(m *native.Manager, path string) ([]*pkg.Package, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	switch m.Name {
	case "apt", "pkg":
		r, err := archive.Decompress(f)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return deb.ParsePackages(r)
	case "pacman":
		return pacman.ParseDB(f)
	case "apk":
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return apk.ParseIndex(data, false)
	case "dnf", "yum", "rpm-ostree", "zypper":
		r, err := archive.Decompress(f)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return rpm.ParsePrimary(r, nil)
	case "xbps":
		files, err := archive.ReadTarFiles(f, func(n string) bool { return n == "index.plist" })
		if err != nil || files["index.plist"] == nil {
			return nil, fmt.Errorf("bad repodata %s", path)
		}
		return xbps.ParseIndex(files["index.plist"])
	}
	return nil, ErrUnsupported
}

// Installed returns the set of natively installed package names.
func Installed(m *native.Manager) map[string]bool {
	names, err := m.ListInstalled()
	if err != nil {
		return nil
	}
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[strings.TrimSpace(n)] = true
	}
	return set
}

// dbPath is the host package database whose change invalidates caches.
func dbPath(m *native.Manager, termuxPrefix string) string {
	switch m.Name {
	case "apt":
		return "/var/lib/dpkg/status"
	case "pkg":
		return termuxPrefix + "/var/lib/dpkg/status"
	case "pacman":
		return "/var/lib/pacman/local"
	case "apk":
		return "/lib/apk/db/installed"
	case "dnf", "yum", "zypper", "rpm-ostree":
		for _, p := range []string{"/usr/lib/sysimage/rpm", "/var/lib/rpm"} {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	case "xbps":
		return "/var/db/xbps"
	}
	return ""
}

// InstalledCached returns the natively installed package names, reading the
// host database directly where its format is simple (dpkg, apk, pacman) and
// caching the manager's own listing otherwise, until the database changes.
func InstalledCached(m *native.Manager, p config.Paths) map[string]bool {
	db := dbPath(m, p.TermuxPrefix)
	switch m.Name {
	case "apt", "pkg":
		if set := dpkgStatus(db); set != nil {
			return set
		}
	case "apk":
		if set := apkInstalled(db); set != nil {
			return set
		}
	case "pacman":
		if set := pacmanLocal(db); set != nil {
			return set
		}
	}
	if db == "" {
		return Installed(m)
	}
	fi, err := os.Stat(db)
	if err != nil {
		return Installed(m)
	}
	key := fmt.Sprintf("%s %d %d", db, fi.Size(), fi.ModTime().UnixNano())
	cache := filepath.Join(p.IndexDir(), "native-"+m.Name+".installed")
	if b, err := os.ReadFile(cache); err == nil {
		if head, rest, ok := strings.Cut(string(b), "\n"); ok && head == key {
			set := map[string]bool{}
			for _, n := range strings.Fields(rest) {
				set[n] = true
			}
			return set
		}
	}
	set := Installed(m)
	names := make([]string, 0, len(set))
	for n := range set {
		names = append(names, n)
	}
	sort.Strings(names)
	os.WriteFile(cache, []byte(key+"\n"+strings.Join(names, "\n")+"\n"), 0o644)
	return set
}

// dpkgStatus parses dpkg's status file for "install ok installed" packages.
func dpkgStatus(path string) map[string]bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	set := map[string]bool{}
	var name string
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		line := b
		if i >= 0 {
			line, b = b[:i], b[i+1:]
		} else {
			b = nil
		}
		switch {
		case len(line) == 0:
			name = ""
		case bytes.HasPrefix(line, []byte("Package: ")):
			name = string(line[9:])
		case bytes.HasPrefix(line, []byte("Status: ")) && name != "":
			// "want flag status": installed when the status word is "installed"
			// (want may be install or hold)
			if f := bytes.Fields(line[8:]); len(f) == 3 && string(f[2]) == "installed" {
				set[name] = true
			}
		}
	}
	return set
}

func apkInstalled(path string) map[string]bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	set := map[string]bool{}
	for _, line := range bytes.Split(b, []byte("\n")) {
		if bytes.HasPrefix(line, []byte("P:")) {
			set[string(line[2:])] = true
		}
	}
	return set
}

func pacmanLocal(dir string) map[string]bool {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	set := map[string]bool{}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		n := e.Name() // name-pkgver-pkgrel
		for k := 0; k < 2; k++ {
			if i := strings.LastIndexByte(n, '-'); i > 0 {
				n = n[:i]
			}
		}
		set[n] = true
	}
	return set
}
