package sysstore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// AdoptReport says how the build of the installed version compared with
// what is on disk.
type AdoptReport struct {
	Recorded int      // entries in the manifest
	Differ   []string // on disk, but not what the build made (recorded as on disk)
	Missing  []string // the build made them, the system does not have them (not recorded)
	Owned    []string // another package owns them (not recorded)
	// Generated: a trigger makes them (lpm sys triggers): no package's
	Generated []string
}

// Adopt records software that was installed before lpm (by the LFS book, by
// hand) as package pkg, from the staging tree of a build of the same
// version: the paths the build installs that are on disk become pkg's, with
// what is on disk (nothing on disk changes). An upgrade of an adopted
// package then replaces exactly those files and removes the ones the new
// version drops.
func (s *Store) Adopt(pkg *Package, stage string) (*AdoptReport, *Tx, error) {
	if err := s.canAdopt(pkg); err != nil {
		return nil, nil, err
	}
	st, err := s.scan(stage)
	if err != nil {
		return nil, nil, err
	}
	var built []Entry
	for _, e := range st {
		built = append(built, e.Entry)
	}
	pkg.Source = SourceBuild
	return s.record(pkg, built, true)
}

// AdoptPaths records software installed before lpm as package pkg from a
// list of its paths instead of a build: what the software recorded itself,
// an archive's contents, a book's lists (pkg.Source says which). A listed
// directory brings everything below it. Paths that are not on disk, or that
// another package owns, are left out (and reported); nothing on disk changes.
func (s *Store) AdoptPaths(pkg *Package, paths []string) (*AdoptReport, *Tx, error) {
	var all []string
	for _, p := range paths {
		all = append(all, p)
		c, err := s.Canonical(p)
		if err != nil {
			return nil, nil, err
		}
		if fi, err := os.Lstat(s.real(c)); err == nil && fi.IsDir() {
			err := filepath.WalkDir(s.real(c), func(q string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				rel, _ := filepath.Rel(s.Root, q)
				all = append(all, filepath.Join("/", rel))
				return nil
			})
			if err != nil {
				return nil, nil, err
			}
		}
	}
	return s.AdoptList(pkg, all)
}

// AdoptList is AdoptPaths without expanding directories: exactly the
// listed paths (a directory is recorded as one, not what is in it).
func (s *Store) AdoptList(pkg *Package, paths []string) (*AdoptReport, *Tx, error) {
	if pkg.Source == "" || pkg.Source == SourceBuild {
		return nil, nil, errors.New("adopting from a list needs the Source of the list")
	}
	if err := s.canAdopt(pkg); err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	var listed []Entry
	var missing []string
	for _, p := range paths {
		c, err := s.Canonical(p)
		if err != nil {
			return nil, nil, err
		}
		if seen[c] {
			continue
		}
		seen[c] = true
		e, there, err := s.onDisk(c)
		if err != nil {
			return nil, nil, err
		}
		if !there {
			missing = append(missing, c)
			continue
		}
		listed = append(listed, e)
	}
	rep, tx, err := s.record(pkg, listed, false)
	if rep != nil {
		rep.Missing = append(rep.Missing, missing...)
	}
	return rep, tx, err
}

func (s *Store) canAdopt(pkg *Package) error {
	if !ValidName(pkg.Name) {
		return fmt.Errorf("%q is not a system package name", pkg.Name)
	}
	if s.Installed(pkg.Name) {
		if !s.AdoptAgain {
			return fmt.Errorf("%s is a system package already", pkg.Name)
		}
		old, err := s.Load(pkg.Name)
		if err != nil {
			return err
		}
		if !old.Adopted {
			return fmt.Errorf("%s was installed by lpm, not adopted: lpm sys install --rebuild %s builds it again", pkg.Name, pkg.Name)
		}
		if old.Source == SourceLocal {
			return fmt.Errorf("%s is the machine's own files (lpm sys site)", pkg.Name)
		}
	}
	return nil
}

// record makes pkg from candidate entries: each that is on disk and no
// other package (or Others) owns, as it is on disk. compare: the candidates
// are what a build made, and differences from the disk are reported.
func (s *Store) record(pkg *Package, cands []Entry, compare bool) (*AdoptReport, *Tx, error) {
	own, err := s.Owners()
	if err != nil {
		return nil, nil, err
	}
	var before *Package // adopted again: the manifest it replaces
	if s.Installed(pkg.Name) {
		if before, err = s.Load(pkg.Name); err != nil {
			return nil, nil, err
		}
		for p, o := range own {
			if o == pkg.Name {
				delete(own, p) // its own files may be its again
			}
		}
	}
	rep := &AdoptReport{}
	pkg.Entries = nil
	for _, e := range cands {
		disk, there, err := s.onDisk(e.Path)
		if err != nil {
			return nil, nil, err
		}
		switch {
		case !there:
			if e.Type != "d" {
				rep.Missing = append(rep.Missing, e.Path)
			}
			continue
		case e.Type != "d" && Generated(e.Path) != nil:
			rep.Generated = append(rep.Generated, e.Path)
			continue
		case e.Type != "d" && own[e.Path] != "":
			rep.Owned = append(rep.Owned, e.Path+" ("+own[e.Path]+")")
			continue
		case e.Type != "d" && s.other(e.Path) != "":
			rep.Owned = append(rep.Owned, e.Path+" ("+s.other(e.Path)+")")
			continue
		case !compare:
		case disk.Type != e.Type:
			rep.Differ = append(rep.Differ, e.Path+" (a "+kindName(disk.Type)+" on disk)")
		case !same(disk, e):
			rep.Differ = append(rep.Differ, e.Path)
		}
		disk.Config = e.Config
		if !compare {
			disk.Config = isConfig(e.Path) && e.Type != "d"
		}
		pkg.Entries = append(pkg.Entries, disk)
	}
	if countFiles(pkg.Entries) == 0 {
		return rep, nil, fmt.Errorf("none of the files of %s %s are on this system (or they are other packages'): not adopted", pkg.Name, pkg.Version)
	}
	sort.Slice(pkg.Entries, func(i, j int) bool { return pkg.Entries[i].Path < pkg.Entries[j].Path })
	pkg.Adopted = true
	pkg.Installed = time.Now()
	if err := s.save(pkg); err != nil {
		return rep, nil, err
	}
	rep.Recorded = len(pkg.Entries)
	tx := s.newTx("adopt", pkg.Name)
	tx.To, tx.After = pkg.Version, pkg
	if before != nil {
		tx.From, tx.Before = before.Version, before
	}
	if err := s.saveTx(tx); err != nil {
		return rep, nil, err
	}
	return rep, tx, nil
}

func countFiles(es []Entry) int {
	n := 0
	for _, e := range es {
		if e.Type != "d" {
			n++
		}
	}
	return n
}

// Problem is a difference between a package's manifest and the disk.
type Problem struct {
	Path, What string // What: missing, changed, mode, type, target, config (a changed configuration file: fine)
}

// Verify compares the files of name with its manifest.
func (s *Store) Verify(name string) ([]Problem, error) {
	p, err := s.Load(name)
	if err != nil {
		return nil, err
	}
	var out []Problem
	for _, e := range p.Entries {
		disk, there, err := s.onDisk(e.Path)
		switch {
		case err != nil:
			out = append(out, Problem{e.Path, err.Error()})
		case !there:
			out = append(out, Problem{e.Path, "missing"})
		case disk.Type != e.Type:
			out = append(out, Problem{e.Path, "type"})
		case e.Type == "l" && disk.Target != e.Target:
			out = append(out, Problem{e.Path, "target"})
		case e.Type == "f" && disk.SHA256 != e.SHA256:
			if e.Config {
				out = append(out, Problem{e.Path, "config"})
			} else {
				out = append(out, Problem{e.Path, "changed"})
			}
		case e.Type == "f" && disk.Mode != e.Mode:
			out = append(out, Problem{e.Path, "mode"})
		}
	}
	return out, nil
}

// RemovePlan is what removing a package does.
type RemovePlan struct {
	Pkg        *Package
	Remove     []Entry  // files and symlinks
	KeptConfig []string // changed configuration, kept
	Shared     []string // paths another package owns too (not removed)
}

// PlanRemove computes the removal of name without changing anything.
func (s *Store) PlanRemove(name string) (*RemovePlan, error) {
	p, err := s.Load(name)
	if err != nil {
		return nil, err
	}
	own, err := s.Owners()
	if err != nil {
		return nil, err
	}
	if p.Source == SourceLocal {
		return nil, fmt.Errorf("%s is the machine's own files: they are not removed (lpm sys site forget PATH... stops tracking them)", name)
	}
	rp := &RemovePlan{Pkg: p}
	for _, e := range p.Entries {
		if e.Type == "d" {
			continue
		}
		if o := own[e.Path]; o != "" && o != name {
			rp.Shared = append(rp.Shared, e.Path)
			continue
		}
		disk, there, err := s.onDisk(e.Path)
		if err != nil {
			return nil, err
		}
		switch {
		case !there:
		case e.Config && !same(disk, e):
			rp.KeptConfig = append(rp.KeptConfig, e.Path)
		default:
			rp.Remove = append(rp.Remove, e)
		}
	}
	return rp, nil
}

// Remove removes a package's files (after backing them up for undo), its
// empty directories and its manifest.
func (s *Store) Remove(rp *RemovePlan) (*Tx, error) {
	tx := s.newTx("remove", rp.Pkg.Name)
	tx.From, tx.Before = rp.Pkg.Version, rp.Pkg
	if s.Hooks.Snapshot != nil {
		tx.Snapshot = s.Hooks.Snapshot("lpm-sys-remove-" + rp.Pkg.Name)
	}
	var paths []string
	for _, e := range rp.Remove {
		paths = append(paths, e.Path)
	}
	if err := os.MkdirAll(s.txDir(tx.ID), 0o700); err != nil {
		return nil, err
	}
	if err := s.writeBackup(tx.ID, paths); err != nil {
		os.RemoveAll(s.txDir(tx.ID))
		return nil, fmt.Errorf("backing up the files: %w (nothing was removed)", err)
	}
	tx.Backed = paths
	for _, p := range paths {
		if err := os.Remove(s.real(p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			if rerr := s.revert(tx); rerr != nil {
				return nil, fmt.Errorf("%v; putting the files back failed too: %v (the backup is %s)", err, rerr, s.txDir(tx.ID))
			}
			os.RemoveAll(s.txDir(tx.ID))
			return nil, fmt.Errorf("%w (nothing was removed)", err)
		}
	}
	s.removeEmptyDirs(rp.Pkg, nil)
	if err := s.forget(rp.Pkg.Name); err != nil {
		return tx, err
	}
	if err := s.saveTx(tx); err != nil {
		return tx, err
	}
	s.after(paths)
	s.pruneTx()
	return tx, nil
}

// Unowned lists the files and symlinks below dirs (system paths) that no
// system package owns, Others does not claim and no trigger makes. Directories are walked
// through their real paths; lpm's own data and the managed directories
// (/usr/local …) are left out.
func (s *Store) Unowned(dirs []string) ([]string, error) {
	own, err := s.Owners()
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	var walked []string
	for _, d := range dirs {
		c, err := s.Canonical(d)
		if err != nil {
			return nil, err
		}
		if fi, err := os.Stat(s.real(c)); err == nil && fi.IsDir() {
			if r, err := filepath.EvalSymlinks(s.real(c)); err == nil {
				if rel, err := filepath.Rel(s.Root, r); err == nil && !strings.HasPrefix(rel, "..") {
					c = filepath.Join("/", rel)
				}
			}
		}
		inside := false
		for _, w := range walked {
			if c == w || strings.HasPrefix(c+"/", strings.TrimSuffix(w, "/")+"/") {
				inside = true
			}
		}
		if inside {
			continue
		}
		walked = append(walked, c)
		err = filepath.WalkDir(s.real(c), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // unreadable: skipped
			}
			rel, _ := filepath.Rel(s.Root, p)
			sys := filepath.Join("/", rel)
			for _, m := range managed {
				if strings.HasPrefix(sys+"/", m) {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
			}
			if d.IsDir() {
				return nil
			}
			if own[sys] == "" && s.other(sys) == "" && Generated(sys) == nil {
				set[sys] = true
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

// DocDirs are the documentation directories whose files a build's install
// steps are shown without (Hideable): a program that makes a man page link
// only when there is none (OpenSSL's write-man-symlinks: Perl's symlink)
// leaves the system's in place, and the build would seem not to have it.
var DocDirs = []string{"/usr/share/man", "/usr/share/info", "/usr/share/doc", "/usr/share/gtk-doc"}

// Hideable lists the files and symlinks below dirs that the install steps
// of package name may be shown without: those no package owns (and no
// trigger makes) and name's own. Other packages' files stay.
func (s *Store) Hideable(name string, dirs []string) ([]string, error) {
	out, err := s.Unowned(dirs)
	if err != nil {
		return nil, err
	}
	if p, err := s.Load(name); err == nil {
		for _, e := range p.Entries {
			if e.Type == "d" {
				continue
			}
			for _, d := range dirs {
				if strings.HasPrefix(e.Path, d+"/") {
					out = append(out, e.Path)
					break
				}
			}
		}
	}
	sort.Strings(out)
	return slices.Compact(out), nil
}
