package sysstore

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// staged is an entry and where its content is in the staging tree.
type staged struct {
	Entry
	src string // the file in the staging tree
}

// Scan lists a staging tree (a DESTDIR, or the upper layer of an overlay)
// as entries with the paths they get in the root: a staged /lib/libx.so is
// /usr/lib/libx.so when the root's /lib is a symlink to usr/lib. Paths
// outside /usr, /etc and /var (and their symlinked siblings), and two staged
// paths that land on the same one, are errors.
func (s *Store) Scan(stage string) ([]Entry, error) {
	st, err := s.scan(stage)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, len(st))
	for i, e := range st {
		out[i] = e.Entry
	}
	return out, nil
}

func (s *Store) scan(stage string) ([]staged, error) {
	var out []staged
	seen := map[string]string{}
	err := filepath.WalkDir(stage, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(stage, p)
		if rel == "." {
			return nil
		}
		sys := "/" + filepath.ToSlash(rel)
		if d.IsDir() && isTopLevel(sys) {
			return nil // /usr, /etc …: the root's own
		}
		if err := checkPath(sys); err != nil {
			return err
		}
		c, err := s.Canonical(sys)
		if err != nil {
			return err
		}
		if err := checkPath(c); err != nil {
			return err
		}
		if d.IsDir() && standardDir(c) {
			return nil // /usr/bin, /usr/share/man/man1 …: the system's, never a package's
		}
		if prev, ok := seen[c]; ok {
			if d.IsDir() {
				return nil // usr/lib and lib/ (a symlink to it) both staged as directories
			}
			return fmt.Errorf("%s and %s are both %s in this system", prev, sys, c)
		}
		seen[c] = sys
		e, err := entryOf(p)
		if err != nil {
			return err
		}
		e.Path = c
		e.Config = isConfig(c) && e.Type != "d"
		out = append(out, staged{Entry: e, src: p})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// standard are directories every system has: no package owns them, so
// none is removed with one, even when it becomes empty.
var standard = map[string]bool{}

func init() {
	for _, d := range []string{"bin", "sbin", "lib", "lib64", "libexec", "include", "share", "lib/pkgconfig", "lib64/pkgconfig",
		"share/pkgconfig", "share/man", "share/doc", "share/info", "share/locale", "share/applications", "share/icons",
		"share/icons/hicolor", "share/pixmaps", "share/mime", "share/glib-2.0", "share/glib-2.0/schemas", "share/gir-1.0",
		"lib/girepository-1.0", "lib64/girepository-1.0", "share/aclocal", "share/bash-completion", "share/bash-completion/completions",
		"share/zsh", "share/zsh/site-functions", "share/fonts", "share/xml", "share/dbus-1", "share/dbus-1/services",
		"share/dbus-1/system.d", "share/polkit-1", "share/polkit-1/actions", "share/metainfo", "share/vala", "share/vala/vapi",
		"lib/udev", "lib/udev/rules.d", "share/gtk-doc", "share/gtk-doc/html", "share/licenses"} {
		standard["/usr/"+d] = true
	}
	for i := 1; i <= 9; i++ {
		standard[fmt.Sprintf("/usr/share/man/man%d", i)] = true
	}
	for _, d := range []string{"/etc", "/etc/profile.d", "/etc/xdg", "/etc/xdg/autostart", "/etc/dbus-1", "/etc/dbus-1/system.d",
		"/etc/udev", "/etc/udev/rules.d", "/etc/ld.so.conf.d", "/etc/sysconfig", "/var", "/var/lib", "/var/cache", "/var/log",
		"/var/spool", "/var/mail", "/lib64"} {
		standard[d] = true
	}
}

func standardDir(p string) bool { return standard[p] }

func isTopLevel(p string) bool {
	switch p {
	case "/usr", "/etc", "/var", "/lib64", "/lib", "/bin", "/sbin":
		return true
	}
	return false
}

// entryOf describes the file at p (not following a symlink); Path is unset.
func entryOf(p string) (Entry, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return Entry{}, err
	}
	mode := uint32(fi.Mode().Perm())
	if fi.Mode()&fs.ModeSetuid != 0 {
		mode |= 0o4000
	}
	if fi.Mode()&fs.ModeSetgid != 0 {
		mode |= 0o2000
	}
	if fi.Mode()&fs.ModeSticky != 0 {
		mode |= 0o1000
	}
	switch {
	case fi.IsDir():
		return Entry{Type: "d", Mode: mode}, nil
	case fi.Mode()&fs.ModeSymlink != 0:
		t, err := os.Readlink(p)
		return Entry{Type: "l", Target: t}, err
	case fi.Mode().IsRegular():
		sum, err := hashFile(p)
		return Entry{Type: "f", Mode: mode, Size: fi.Size(), SHA256: sum}, err
	}
	return Entry{}, fmt.Errorf("%s: not a file, directory or symlink (%s)", p, fi.Mode().Type())
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// onDisk describes path in the root; ok is false when nothing is there.
func (s *Store) onDisk(path string) (Entry, bool, error) {
	e, err := entryOf(s.real(path))
	if errors.Is(err, fs.ErrNotExist) {
		return Entry{}, false, nil
	}
	if err != nil {
		return Entry{}, false, err
	}
	e.Path = path
	return e, true, nil
}

// same reports whether two entries have the same content: type, bytes and
// mode for files, target for symlinks (directories always match).
func same(a, b Entry) bool {
	if a.Type != b.Type {
		return false
	}
	switch a.Type {
	case "f":
		return a.SHA256 == b.SHA256 && a.Mode == b.Mode
	case "l":
		return a.Target == b.Target
	}
	return true
}
