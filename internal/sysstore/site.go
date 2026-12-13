package sysstore

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// TrackReport is what Track did with the paths it was given.
type TrackReport struct {
	Added     []string // tracked now
	Updated   []string // tracked already, recorded again as they are now
	Same      []string // tracked already, unchanged
	Secret    []string // of Added and Updated: recorded by checksum only
	Owned     []string // another package's (not tracked)
	Generated []string // a trigger makes them (not tracked)
	Missing   []string // not on this system
}

// Track records files that are the machine's own (configuration written
// for it, by hand or by the book) in the local package name, as they are
// now: a directory stands for the files below it; a path tracked already
// is recorded again (its change accepted). secret says which files hold a
// secret (Entry.Secret). Nothing on disk changes; the transaction (track)
// can be undone. A path another package owns, or a trigger makes, is not
// tracked.
func (s *Store) Track(name string, paths []string, secret func(path string) bool, dry bool) (*TrackReport, *Tx, error) {
	if !ValidName(name) {
		return nil, nil, fmt.Errorf("%q is not a system package name", name)
	}
	var old *Package
	if s.Installed(name) {
		p, err := s.Load(name)
		if err != nil {
			return nil, nil, err
		}
		if p.Source != SourceLocal {
			return nil, nil, fmt.Errorf("%s is a package of software (%s), not the machine's own files", name, p.SourceName())
		}
		old = p
		// a manifest from before the secrets' own record (readable by root
		// only, with their checksums): written again in two
		if fi, err := os.Stat(s.manifestPath(name)); err == nil && fi.Mode().Perm()&0o004 == 0 && !dry {
			if err := s.save(p); err != nil {
				return nil, nil, err
			}
		}
	}
	own, err := s.Owners()
	if err != nil {
		return nil, nil, err
	}
	cur := map[string]Entry{}
	if old != nil {
		for _, e := range old.Entries {
			cur[e.Path] = e
		}
	}
	rep := &TrackReport{}
	seen := map[string]bool{}
	add := func(c string) error {
		if seen[c] {
			return nil
		}
		seen[c] = true
		disk, there, err := s.onDisk(c)
		if err != nil {
			return err
		}
		switch {
		case !there:
			rep.Missing = append(rep.Missing, c)
			return nil
		case disk.Type == "d":
			return nil
		case own[c] != "" && own[c] != name:
			rep.Owned = append(rep.Owned, c+" ("+own[c]+")")
			return nil
		case s.other(c) != "":
			rep.Owned = append(rep.Owned, c+" ("+s.other(c)+")")
			return nil
		case Generated(c) != nil:
			rep.Generated = append(rep.Generated, c)
			return nil
		}
		disk.Config = true
		disk.Secret = secret != nil && secret(c)
		prev, had := cur[c]
		switch {
		case !had:
			rep.Added = append(rep.Added, c)
		case same(prev, disk) && prev.Secret == disk.Secret:
			rep.Same = append(rep.Same, c)
			return nil
		default:
			rep.Updated = append(rep.Updated, c)
		}
		if disk.Secret {
			rep.Secret = append(rep.Secret, c)
		}
		cur[c] = disk
		return nil
	}
	for _, p := range paths {
		c, err := s.Canonical(p)
		if err != nil {
			return nil, nil, err
		}
		if err := checkSitePath(c); err != nil {
			return nil, nil, err
		}
		disk, there, err := s.onDisk(c)
		if err != nil {
			return nil, nil, err
		}
		if !there || disk.Type != "d" {
			if err := add(c); err != nil {
				return nil, nil, err
			}
			continue
		}
		err = filepath.WalkDir(s.real(c), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(s.Root, p)
			return add(filepath.Join("/", rel))
		})
		if err != nil {
			return nil, nil, err
		}
	}
	if len(rep.Added)+len(rep.Updated) == 0 || dry {
		return rep, nil, nil
	}
	pkg := &Package{Name: name, Origin: "local", Source: SourceLocal, Adopted: true, Installed: time.Now()}
	pkg.Version = pkg.Installed.Format("2006.01.02")
	for _, e := range cur {
		pkg.Entries = append(pkg.Entries, e)
	}
	sort.Slice(pkg.Entries, func(i, j int) bool { return pkg.Entries[i].Path < pkg.Entries[j].Path })
	tx, err := s.saveLocal(old, pkg, "track")
	return rep, tx, err
}

// Untrack stops tracking paths (a directory: the files below it) in the
// local package name; the files stay. With none left, the package goes.
func (s *Store) Untrack(name string, paths []string) ([]string, *Tx, error) {
	old, err := s.Load(name)
	if err != nil {
		return nil, nil, err
	}
	if old.Source != SourceLocal {
		return nil, nil, fmt.Errorf("%s is a package of software, not the machine's own files (lpm sys remove)", name)
	}
	var gone []string
	pkg := *old
	pkg.Entries = nil
	for _, e := range old.Entries {
		drop := false
		for _, p := range paths {
			c, err := s.Canonical(p)
			if err != nil {
				return nil, nil, err
			}
			if e.Path == c || strings.HasPrefix(e.Path, strings.TrimSuffix(c, "/")+"/") {
				drop = true
			}
		}
		if drop {
			gone = append(gone, e.Path)
		} else {
			pkg.Entries = append(pkg.Entries, e)
		}
	}
	if len(gone) == 0 {
		return nil, nil, fmt.Errorf("%s tracks none of them", name)
	}
	tx := s.newTx("untrack", name)
	tx.From, tx.Before = old.Version, old
	if len(pkg.Entries) == 0 {
		if err := s.forget(name); err != nil {
			return nil, nil, err
		}
	} else {
		pkg.Installed = time.Now()
		pkg.Version = pkg.Installed.Format("2006.01.02")
		tx.To, tx.After = pkg.Version, &pkg
		if err := s.save(&pkg); err != nil {
			return nil, nil, err
		}
	}
	return gone, tx, s.saveTx(tx)
}

// saveLocal saves a new state of a local package with its transaction.
func (s *Store) saveLocal(old, pkg *Package, action string) (*Tx, error) {
	if err := s.save(pkg); err != nil {
		return nil, err
	}
	tx := s.newTx(action, pkg.Name)
	tx.To, tx.After = pkg.Version, pkg
	if old != nil {
		tx.From, tx.Before = old.Version, old
	}
	return tx, s.saveTx(tx)
}

// Same reports whether the disk has e as it is recorded.
func (s *Store) Same(e Entry) (bool, error) {
	disk, there, err := s.onDisk(e.Path)
	if err != nil {
		return false, err
	}
	return there && same(disk, e), nil
}

// checkSitePath: the site files are where packages install (/usr, /etc,
// /var) and the machine's own scripts in /opt/scripts (lpm opt links them
// into /usr/local; nothing builds them). /opt's packages are lpm builds.
func checkSitePath(p string) error {
	if strings.HasPrefix(p+"/", "/opt/scripts/") {
		return nil
	}
	if err := checkPath(p); err != nil {
		return fmt.Errorf("%w, or /opt/scripts (the machine's own scripts)", err)
	}
	return nil
}
