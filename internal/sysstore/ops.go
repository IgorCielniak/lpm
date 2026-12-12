package sysstore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
}

// Adopt records software that was installed before lpm (by the LFS book, by
// hand) as package pkg, from the staging tree of a build of the same
// version: the paths the build installs that are on disk become pkg's, with
// what is on disk (nothing on disk changes). An upgrade of an adopted
// package then replaces exactly those files and removes the ones the new
// version drops.
func (s *Store) Adopt(pkg *Package, stage string) (*AdoptReport, *Tx, error) {
	if !ValidName(pkg.Name) {
		return nil, nil, fmt.Errorf("%q is not a system package name", pkg.Name)
	}
	if s.Installed(pkg.Name) {
		return nil, nil, fmt.Errorf("%s is a system package already", pkg.Name)
	}
	st, err := s.scan(stage)
	if err != nil {
		return nil, nil, err
	}
	own, err := s.Owners()
	if err != nil {
		return nil, nil, err
	}
	rep := &AdoptReport{}
	pkg.Entries = nil
	for _, e := range st {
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
		case e.Type != "d" && own[e.Path] != "":
			rep.Owned = append(rep.Owned, e.Path+" ("+own[e.Path]+")")
			continue
		case disk.Type != e.Type:
			rep.Differ = append(rep.Differ, e.Path+" (a "+kindName(disk.Type)+" on disk)")
		case !same(disk, e.Entry):
			rep.Differ = append(rep.Differ, e.Path)
		}
		disk.Config = e.Config
		pkg.Entries = append(pkg.Entries, disk)
	}
	if len(pkg.Entries) == 0 {
		return rep, nil, fmt.Errorf("nothing the build of %s %s installs is on this system: not adopted", pkg.Name, pkg.Version)
	}
	pkg.Adopted = true
	pkg.Installed = time.Now()
	if err := s.save(pkg); err != nil {
		return rep, nil, err
	}
	rep.Recorded = len(pkg.Entries)
	tx := s.newTx("adopt", pkg.Name)
	tx.To, tx.After = pkg.Version, pkg
	if err := s.saveTx(tx); err != nil {
		return rep, nil, err
	}
	return rep, tx, nil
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
// system package owns and Owned does not claim. Directories are walked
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
			if own[sys] == "" && (s.Owned == nil || !s.Owned(sys)) {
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
