package store

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/getod/internal/backend"
	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/version"
)

// writeNativeDB mirrors getod's state into the distro's own package database
// inside the store, so maintainer scripts (dpkg-query, apk info, pacman -Q)
// and the distro's tools see what is installed.
func (s *Store) writeNativeDB(explicit map[string]bool) {
	var err error
	switch s.Src.Backend {
	case "deb":
		if s.Src.Flavor != "termux" {
			err = s.writeDpkgDB()
		}
	case "apk":
		err = s.writeApkDB()
	case "pacman":
		err = s.writePacmanDB()
	case "xbps":
		err = s.writeXbpsDB()
	}
	if err != nil {
		s.Env.Warnf("%s: could not update the store's package database: %v", s.Src.Name, err)
	}
}

func (s *Store) sortedInstalled() []*Installed {
	var l []*Installed
	for _, i := range s.State.Packages {
		if i.IsBuilt() {
			continue // source builds are not the distribution's packages
		}
		l = append(l, i)
	}
	sort.Slice(l, func(a, b int) bool { return l[a].Pkg.Name < l[b].Pkg.Name })
	return l
}

func writeAtomic(p string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".getodtmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// ---------------------------------------------------------------- dpkg

func debOp(o version.Op) string {
	switch o {
	case version.LT:
		return "<<"
	case version.GT:
		return ">>"
	}
	return string(o)
}

func debAtom(c version.Constraint) string {
	n := c.Name
	if c.Arch != "" {
		n += ":" + c.Arch
	}
	if c.Op == version.Any {
		return n
	}
	return fmt.Sprintf("%s (%s %s)", n, debOp(c.Op), c.Version)
}

func debDeps(ds []pkg.Dep) string {
	var parts []string
	for _, d := range ds {
		var alts []string
		for _, c := range d {
			alts = append(alts, debAtom(c))
		}
		parts = append(parts, strings.Join(alts, " | "))
	}
	return strings.Join(parts, ", ")
}

func debAtoms(cs []version.Constraint) string {
	var parts []string
	for _, c := range cs {
		parts = append(parts, debAtom(c))
	}
	return strings.Join(parts, ", ")
}

func (s *Store) writeDpkgDB() error {
	var b strings.Builder
	info := filepath.Join(s.Root, "var/lib/dpkg/info")
	if err := os.MkdirAll(info, 0o755); err != nil {
		return err
	}
	// remove stale .list files of packages no longer installed
	if ents, err := os.ReadDir(info); err == nil {
		for _, e := range ents {
			n := strings.TrimSuffix(e.Name(), ".list")
			if n == e.Name() {
				continue
			}
			base, _, _ := strings.Cut(n, ":")
			if s.State.Packages[base] == nil {
				os.Remove(filepath.Join(info, e.Name()))
			}
		}
	}
	for _, i := range s.sortedInstalled() {
		p := i.Pkg
		fmt.Fprintf(&b, "Package: %s\nStatus: install ok installed\n", p.Name)
		if p.Essential {
			b.WriteString("Essential: yes\n")
		}
		if p.Priority != "" {
			fmt.Fprintf(&b, "Priority: %s\n", p.Priority)
		}
		if p.Section != "" {
			fmt.Fprintf(&b, "Section: %s\n", p.Section)
		}
		if p.InstalledSize > 0 {
			fmt.Fprintf(&b, "Installed-Size: %d\n", p.InstalledSize/1024)
		}
		if p.Maintainer != "" {
			fmt.Fprintf(&b, "Maintainer: %s\n", p.Maintainer)
		}
		fmt.Fprintf(&b, "Architecture: %s\n", p.Arch)
		if p.MultiArch != "" {
			fmt.Fprintf(&b, "Multi-Arch: %s\n", p.MultiArch)
		}
		if p.Origin != "" && p.Origin != p.Name {
			fmt.Fprintf(&b, "Source: %s\n", p.Origin)
		}
		fmt.Fprintf(&b, "Version: %s\n", p.Version)
		if len(p.Provides) > 0 {
			fmt.Fprintf(&b, "Provides: %s\n", debAtoms(p.Provides))
		}
		if len(p.Depends) > 0 {
			fmt.Fprintf(&b, "Depends: %s\n", debDeps(p.Depends))
		}
		if len(i.Conffiles) > 0 {
			b.WriteString("Conffiles:\n")
			for _, c := range sortedKeys(i.Conffiles) {
				fmt.Fprintf(&b, " /%s newconffile\n", c)
			}
		}
		desc := p.Description
		if desc == "" {
			desc = p.Name
		}
		fmt.Fprintf(&b, "Description: %s\n\n", desc)
		listName := p.Name
		if p.MultiArch == "same" {
			listName += ":" + p.Arch
		}
		var l strings.Builder
		l.WriteString("/.\n")
		paths := append(append([]string{}, i.Dirs...), i.Files...)
		sort.Strings(paths)
		for _, f := range paths {
			l.WriteString("/" + f + "\n")
		}
		if err := writeAtomic(filepath.Join(info, listName+".list"), []byte(l.String())); err != nil {
			return err
		}
	}
	if err := writeAtomic(filepath.Join(s.Root, "var/lib/dpkg/status"), []byte(b.String())); err != nil {
		return err
	}
	// apt sources so the store's own apt works (`getod shell debian --root`)
	if fileExists(filepath.Join(s.Root, "usr/bin/apt-get")) {
		src := filepath.Join(s.Root, "etc/apt/sources.list.d/getod.sources")
		os.Rename(filepath.Join(s.Root, "etc/apt/sources.list.d/lpm.sources"), src) // before the rename: no duplicate
		if _, err := os.Stat(src); err != nil {
			keyring := "/usr/share/keyrings/" + s.Src.Flavor + "-archive-keyring.gpg"
			text := fmt.Sprintf("Types: deb\nURIs: %s\nSuites: %s\nComponents: %s\nSigned-By: %s\n",
				s.Src.Expand(s.Src.URL, ""), s.Src.Suite, strings.Join(s.Src.Components, " "), keyring)
			writeAtomic(src, []byte(text))
		}
	}
	return nil
}

func hasActiveLine(text, key string) bool {
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), key) {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]string) []string {
	var k []string
	for x := range m {
		k = append(k, x)
	}
	sort.Strings(k)
	return k
}

// ---------------------------------------------------------------- apk

func apkAtom(c version.Constraint) string {
	if c.Op == version.Any {
		return c.Name
	}
	return c.Name + string(c.Op) + c.Version
}

func (s *Store) writeApkDB() error {
	var b, world strings.Builder
	for _, i := range s.sortedInstalled() {
		p := i.Pkg
		if strings.HasPrefix(p.Checksum, "apkq1:") {
			// Q1 is base64 of sha1; we store hex — convert back.
			if raw, err := hexToB64(strings.TrimPrefix(p.Checksum, "apkq1:")); err == nil {
				fmt.Fprintf(&b, "C:Q1%s\n", raw)
			}
		}
		fmt.Fprintf(&b, "P:%s\nV:%s\nA:%s\nS:%d\nI:%d\nT:%s\nU:%s\nL:%s\n", p.Name, p.Version, p.Arch,
			p.Size, p.InstalledSize, p.Description, p.URL, p.License)
		if p.Origin != "" {
			fmt.Fprintf(&b, "o:%s\n", p.Origin)
		}
		var deps []string
		for _, d := range p.Depends {
			if len(d) > 0 {
				deps = append(deps, apkAtom(d[0]))
			}
		}
		for _, c := range p.Conflicts {
			deps = append(deps, "!"+apkAtom(c))
		}
		if len(deps) > 0 {
			fmt.Fprintf(&b, "D:%s\n", strings.Join(deps, " "))
		}
		var provs []string
		for _, c := range p.Provides {
			provs = append(provs, apkAtom(c))
		}
		if len(provs) > 0 {
			fmt.Fprintf(&b, "p:%s\n", strings.Join(provs, " "))
		}
		// F: directory, followed by R: files in it
		byDir := map[string][]string{}
		for _, f := range i.Files {
			d, n := filepath.Split(f)
			byDir[strings.TrimSuffix(d, "/")] = append(byDir[strings.TrimSuffix(d, "/")], n)
		}
		for _, d := range i.Dirs {
			if _, ok := byDir[d]; !ok {
				byDir[d] = nil
			}
		}
		dirs := make([]string, 0, len(byDir))
		for d := range byDir {
			dirs = append(dirs, d)
		}
		sort.Strings(dirs)
		for _, d := range dirs {
			if d != "" {
				fmt.Fprintf(&b, "F:%s\n", d)
			}
			files := byDir[d]
			sort.Strings(files)
			for _, f := range files {
				fmt.Fprintf(&b, "R:%s\n", f)
			}
		}
		b.WriteString("\n")
		if i.Explicit || i.Base {
			world.WriteString(p.Name + "\n")
		}
	}
	if err := writeAtomic(filepath.Join(s.Root, "lib/apk/db/installed"), []byte(b.String())); err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(s.Root, "etc/apk/world"), []byte(world.String())); err != nil {
		return err
	}
	var repos strings.Builder
	for _, c := range s.Src.Components {
		fmt.Fprintf(&repos, "%s/%s/%s\n", strings.TrimRight(s.Src.URL, "/"), s.Src.Suite, c)
	}
	return writeAtomic(filepath.Join(s.Root, "etc/apk/repositories"), []byte(repos.String()))
}

// ---------------------------------------------------------------- pacman

func (s *Store) writePacmanDB() error {
	local := filepath.Join(s.Root, "var/lib/pacman/local")
	if err := os.MkdirAll(local, 0o755); err != nil {
		return err
	}
	want := map[string]*Installed{}
	for _, i := range s.sortedInstalled() {
		want[i.Pkg.Name+"-"+i.Pkg.Version] = i
	}
	if ents, err := os.ReadDir(local); err == nil {
		for _, e := range ents {
			if e.IsDir() && want[e.Name()] == nil {
				os.RemoveAll(filepath.Join(local, e.Name()))
			}
		}
	}
	writeAtomic(filepath.Join(local, "ALPM_DB_VERSION"), []byte("9\n"))
	// repo databases getod already downloaded make `pacman -Ss/-Si` work offline
	for _, repo := range s.Src.Components {
		if b, err := os.ReadFile(backend.HTTPCache(s.Env.Paths, s.Src.Name, repo+".db")); err == nil {
			writeAtomic(filepath.Join(s.Root, "var/lib/pacman/sync", repo+".db"), b)
		}
	}
	ml := filepath.Join(s.Root, "etc/pacman.d/mirrorlist")
	if b, err := os.ReadFile(ml); err != nil || !hasActiveLine(string(b), "Server") {
		var m strings.Builder
		m.WriteString("# written by getod\n")
		for _, u := range s.Src.BaseURLs() {
			u = strings.NewReplacer("{repo}", "$repo", "{arch}", "$arch").Replace(u)
			fmt.Fprintf(&m, "Server = %s\n", u)
		}
		writeAtomic(ml, []byte(m.String()))
	}
	for dir, i := range want {
		p := i.Pkg
		var b strings.Builder
		sec := func(k string, vals ...string) {
			var nz []string
			for _, v := range vals {
				if v != "" {
					nz = append(nz, v)
				}
			}
			if len(nz) > 0 {
				fmt.Fprintf(&b, "%%%s%%\n%s\n\n", k, strings.Join(nz, "\n"))
			}
		}
		sec("NAME", p.Name)
		sec("VERSION", p.Version)
		sec("BASE", p.Origin)
		sec("DESC", p.Description)
		sec("URL", p.URL)
		sec("ARCH", p.Arch)
		sec("INSTALLDATE", fmt.Sprint(i.Time.Unix()))
		sec("PACKAGER", p.Maintainer)
		sec("SIZE", fmt.Sprint(p.InstalledSize))
		reason := "1"
		if i.Explicit {
			reason = "0"
		}
		sec("REASON", reason)
		sec("LICENSE", p.License)
		sec("VALIDATION", "sha256")
		var deps, provs, confl []string
		for _, d := range p.Depends {
			if len(d) > 0 {
				deps = append(deps, apkAtom(d[0]))
			}
		}
		for _, c := range p.Provides {
			provs = append(provs, apkAtom(c))
		}
		for _, c := range p.Conflicts {
			confl = append(confl, apkAtom(c))
		}
		sec("DEPENDS", deps...)
		sec("PROVIDES", provs...)
		sec("CONFLICTS", confl...)
		if err := writeAtomic(filepath.Join(local, dir, "desc"), []byte(b.String())); err != nil {
			return err
		}
		paths := append(append([]string{}, i.Files...), i.Dirs...)
		for k, d := range paths {
			if contains(i.Dirs, d) {
				paths[k] = d + "/"
			}
		}
		sort.Strings(paths)
		files := "%FILES%\n" + strings.Join(paths, "\n") + "\n\n"
		if err := writeAtomic(filepath.Join(local, dir, "files"), []byte(files)); err != nil {
			return err
		}
	}
	return nil
}

func contains(l []string, x string) bool {
	for _, y := range l {
		if y == x {
			return true
		}
	}
	return false
}

func hexToB64(h string) (string, error) {
	raw, err := hex.DecodeString(h)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

// ---------------------------------------------------------------- xbps

func xmlEsc(v string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(v))
	return b.String()
}

func (s *Store) writeXbpsDB() error {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" +
		`<!DOCTYPE plist PUBLIC "-//Apple Computer//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` +
		"\n<plist version=\"1.0\">\n<dict>\n")
	str := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "\t\t<key>%s</key>\n\t\t<string>%s</string>\n", k, xmlEsc(v))
		}
	}
	for _, i := range s.sortedInstalled() {
		p := i.Pkg
		fmt.Fprintf(&b, "\t<key>%s</key>\n\t<dict>\n", xmlEsc(p.Name))
		str("architecture", p.Arch)
		if !i.Explicit {
			b.WriteString("\t\t<key>automatic-install</key>\n\t\t<true/>\n")
		}
		str("install-date", i.Time.Format("2006-01-02 15:04 MST"))
		fmt.Fprintf(&b, "\t\t<key>installed_size</key>\n\t\t<integer>%d</integer>\n", p.InstalledSize)
		str("pkgver", p.Name+"-"+p.Version)
		var deps []string
		for _, d := range p.Depends {
			if len(d) > 0 && !strings.HasPrefix(d[0].Name, "so:") {
				deps = append(deps, apkAtom(d[0]))
			}
		}
		if len(deps) > 0 {
			b.WriteString("\t\t<key>run_depends</key>\n\t\t<array>\n")
			for _, d := range deps {
				fmt.Fprintf(&b, "\t\t\t<string>%s</string>\n", xmlEsc(d))
			}
			b.WriteString("\t\t</array>\n")
		}
		str("short_desc", p.Description)
		str("state", "installed")
		b.WriteString("\t</dict>\n")
	}
	b.WriteString("</dict>\n</plist>\n")
	dir := filepath.Join(s.Root, "var/db/xbps")
	if err := writeAtomic(filepath.Join(dir, "pkgdb-0.38.plist"), []byte(b.String())); err != nil {
		return err
	}
	// per-package file lists (used by xbps-query -f / -o)
	for _, i := range s.sortedInstalled() {
		var f strings.Builder
		f.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n<plist version=\"1.0\">\n<dict>\n\t<key>files</key>\n\t<array>\n")
		for _, path := range i.Files {
			fmt.Fprintf(&f, "\t\t<dict>\n\t\t\t<key>file</key>\n\t\t\t<string>/%s</string>\n\t\t</dict>\n", xmlEsc(path))
		}
		f.WriteString("\t</array>\n</dict>\n</plist>\n")
		writeAtomic(filepath.Join(dir, "."+i.Pkg.Name+"-files.plist"), []byte(f.String()))
	}
	return nil
}
