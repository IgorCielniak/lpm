package sysstore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
)

// Merging a directory into another: /usr/lib64 into /usr/lib, which then
// becomes a symlink (lib64 -> lib), as on distributions with one library
// directory. What only the first has moves (a rename: the same files, the
// same inodes); what both have and is the same (identical files, a symlink
// to the other's file) is dropped from the first, kept in the transaction's
// backup; what both have and differs stops the merge, unless KeepInto
// keeps the second's. The manifests follow (/usr/lib64/x becomes
// /usr/lib/x), and lpm sys undo reverts all of it.

// MergePlan is a merge computed against the root as it is.
type MergePlan struct {
	From, Into string   // absolute: "/usr/lib64", "/usr/lib"
	Moves      []string // paths relative to From that move (whole subtrees)
	Drops      []string // relative paths both have alike: From's copy goes (to the backup)
	Differ     []string // relative paths both have that differ (KeepInto drops From's)
	KeepInto   bool
	Before     map[string]*Package // packages whose manifests change: before
	After      map[string]*Package // and after
}

// MergeRecord is what a merge transaction did, for undo.
type MergeRecord struct {
	From    string              `json:"from"`
	Into    string              `json:"into"`
	Moved   []string            `json:"moved,omitempty"`   // relative paths renamed From -> Into
	Dropped []string            `json:"dropped,omitempty"` // relative paths moved From -> backup
	Linked  bool                `json:"linked,omitempty"`  // From became the symlink
	Before  map[string]*Package `json:"before,omitempty"`
	After   map[string]*Package `json:"after,omitempty"`
}

// PlanMerge computes the merge of from into into (absolute paths in the
// root) without changing anything.
func (s *Store) PlanMerge(from, into string, keepInto bool) (*MergePlan, error) {
	from, into = filepath.Clean(from), filepath.Clean(into)
	fi, err := os.Lstat(s.real(from))
	if err != nil {
		return nil, err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s is a symlink already (merged)", from)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", from)
	}
	if fi, err := os.Lstat(s.real(into)); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", into)
	}
	if filepath.Dir(from) != filepath.Dir(into) {
		return nil, fmt.Errorf("%s and %s are not in the same directory", from, into)
	}
	p := &MergePlan{From: from, Into: into, KeepInto: keepInto, Before: map[string]*Package{}, After: map[string]*Package{}}
	var walk func(rel string) error
	walk = func(rel string) error {
		ents, err := os.ReadDir(filepath.Join(s.real(from), rel))
		if err != nil {
			return err
		}
		for _, e := range ents {
			r := filepath.Join(rel, e.Name())
			src, dst := filepath.Join(s.real(from), r), filepath.Join(s.real(into), r)
			sfi, err := os.Lstat(src)
			if err != nil {
				return err
			}
			dfi, err := os.Lstat(dst)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				p.Moves = append(p.Moves, r)
			case err != nil:
				return err
			case sfi.IsDir() && dfi.IsDir():
				if err := walk(r); err != nil {
					return err
				}
			case s.alike(from, into, r, sfi, dfi):
				p.Drops = append(p.Drops, r)
			default:
				p.Differ = append(p.Differ, r)
			}
		}
		return nil
	}
	if err := walk(""); err != nil {
		return nil, err
	}
	for _, d := range p.Differ {
		if fi, err := os.Lstat(filepath.Join(s.real(from), d)); err == nil && fi.IsDir() {
			return nil, fmt.Errorf("%s/%s is a directory where %s has a file (or the other way round): merge it by hand", from, d, into)
		}
	}
	// the manifests: paths below from are paths below into
	pkgs, err := s.List()
	if err != nil {
		return nil, err
	}
	owner := map[string]string{}
	for _, pk := range pkgs {
		for _, e := range pk.Entries {
			if e.Type != "d" {
				owner[e.Path] = pk.Name
			}
		}
	}
	for _, pk := range pkgs {
		changed := false
		have := map[string]bool{}
		for _, e := range pk.Entries {
			have[e.Path] = true
		}
		after := *pk
		after.Entries = nil
		for _, e := range pk.Entries {
			if e.Path == from {
				changed = true // the directory becomes a symlink no package owns
				continue
			}
			rel, ok := strings.CutPrefix(e.Path, from+"/")
			if !ok {
				after.Entries = append(after.Entries, e)
				continue
			}
			changed = true
			np := filepath.Join(into, rel)
			if have[np] {
				continue // the package lists it in into too (glibc's ld-linux link)
			}
			if o := owner[np]; o != "" && o != pk.Name && e.Type != "d" {
				return nil, fmt.Errorf("%s (%s) would be %s, which %s owns", e.Path, pk.Name, np, o)
			}
			e.Path = np
			have[np] = true
			after.Entries = append(after.Entries, e)
		}
		if changed {
			p.Before[pk.Name], p.After[pk.Name] = pk, &after
		}
	}
	return p, nil
}

// alike: both have rel and it is the same (identical file or symlink, or
// from's is a symlink that leads to into's).
func (s *Store) alike(from, into, rel string, sfi, dfi fs.FileInfo) bool {
	src, dst := filepath.Join(s.real(from), rel), filepath.Join(s.real(into), rel)
	if sfi.Mode()&fs.ModeSymlink != 0 {
		a, err1 := filepath.EvalSymlinks(src)
		b, err2 := filepath.EvalSymlinks(dst)
		if err1 == nil && err2 == nil && a == b {
			return true
		}
	}
	se, err1 := entryOf(src)
	de, err2 := entryOf(dst)
	return err1 == nil && err2 == nil && same(se, de)
}

// Merge carries out a plan: drops, moves, the empty directory swapped for a
// symlink (atomically: renameat2 RENAME_EXCHANGE), the manifests. Each step
// is recorded as it is done, so an interrupted merge can be undone.
func (s *Store) Merge(p *MergePlan) (*Tx, error) {
	if len(p.Differ) > 0 && !p.KeepInto {
		return nil, fmt.Errorf("both %s and %s have, differently: %s", p.From, p.Into, strings.Join(p.Differ, ", "))
	}
	tx := s.newTx("merge", filepath.Base(p.From))
	tx.Merge = &MergeRecord{From: p.From, Into: p.Into, Before: p.Before}
	if s.Hooks.Snapshot != nil {
		tx.Snapshot = s.Hooks.Snapshot("lpm-sys-merge-" + filepath.Base(p.From))
	}
	if err := s.saveTx(tx); err != nil {
		return nil, err
	}
	backup := filepath.Join(s.txDir(tx.ID), "dropped")
	var changed []string
	fail := func(err error) (*Tx, error) {
		s.saveTx(tx)
		return tx, fmt.Errorf("%w (the merge stopped part way: lpm sys undo %s reverts what it did)", err, tx.ID)
	}
	drops := append(append([]string{}, p.Drops...), p.Differ...)
	for _, r := range drops {
		dst := filepath.Join(backup, r)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return fail(err)
		}
		if err := os.Rename(filepath.Join(s.real(p.From), r), dst); err != nil {
			return fail(err)
		}
		tx.Merge.Dropped = append(tx.Merge.Dropped, r)
		changed = append(changed, filepath.Join(p.From, r))
	}
	for _, r := range p.Moves {
		dst := filepath.Join(s.real(p.Into), r)
		if _, err := os.Lstat(dst); err == nil {
			return fail(fmt.Errorf("%s appeared since the plan", filepath.Join(p.Into, r)))
		}
		if err := os.Rename(filepath.Join(s.real(p.From), r), dst); err != nil {
			return fail(err)
		}
		tx.Merge.Moved = append(tx.Merge.Moved, r)
		changed = append(changed, filepath.Join(p.Into, r))
	}
	if err := s.saveTx(tx); err != nil {
		return fail(err)
	}
	// what is left of from: directories both had, now empty
	if err := removeEmptyDirs(s.real(p.From)); err != nil {
		return fail(err)
	}
	link := s.real(p.From) + ".lpm-merge"
	os.Remove(link)
	if err := os.Symlink(filepath.Base(p.Into), link); err != nil {
		return fail(err)
	}
	if err := unix.Renameat2(unix.AT_FDCWD, link, unix.AT_FDCWD, s.real(p.From), unix.RENAME_EXCHANGE); err != nil {
		os.Remove(link)
		return fail(fmt.Errorf("swapping %s for a symlink: %w", p.From, err))
	}
	tx.Merge.Linked = true
	if err := os.Remove(link); err != nil { // the old, empty directory
		return fail(err)
	}
	for _, pk := range p.After {
		if err := s.save(pk); err != nil {
			return fail(err)
		}
	}
	tx.Merge.After = p.After
	if err := s.saveTx(tx); err != nil {
		return tx, err
	}
	s.after(changed)
	return tx, nil
}

// removeEmptyDirs removes the directories below dir, deepest first; one
// that is not empty is an error (something was not moved).
func removeEmptyDirs(dir string) error {
	var dirs []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		if !d.IsDir() {
			return fmt.Errorf("%s is still there", p)
		}
		dirs = append(dirs, p)
		return nil
	})
	if err != nil {
		return err
	}
	sort.Sort(sort.Reverse(sort.StringSlice(dirs)))
	for _, d := range dirs {
		if err := os.Remove(d); err != nil {
			return err
		}
	}
	return nil
}

// revertMerge undoes a merge as far as it got: the symlink becomes a
// directory again, the moved paths go back, the dropped ones come back from
// the backup, and the manifests are the ones before.
func (s *Store) revertMerge(tx *Tx) error {
	m := tx.Merge
	from, into := s.real(m.From), s.real(m.Into)
	if m.Linked {
		tmp := from + ".lpm-unmerge"
		os.Remove(tmp)
		if err := os.Mkdir(tmp, 0o755); err != nil {
			return err
		}
		if err := unix.Renameat2(unix.AT_FDCWD, tmp, unix.AT_FDCWD, from, unix.RENAME_EXCHANGE); err != nil {
			os.Remove(tmp)
			return fmt.Errorf("swapping %s back for a directory: %w", m.From, err)
		}
		if err := os.Remove(tmp); err != nil { // the symlink
			return err
		}
	}
	var errs []error
	for i := len(m.Moved) - 1; i >= 0; i-- {
		r := m.Moved[i]
		dst := filepath.Join(from, r)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := os.Rename(filepath.Join(into, r), dst); err != nil {
			errs = append(errs, err)
		}
	}
	backup := filepath.Join(s.txDir(tx.ID), "dropped")
	for _, r := range m.Dropped {
		dst := filepath.Join(from, r)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := os.Rename(filepath.Join(backup, r), dst); err != nil {
			errs = append(errs, err)
		}
	}
	for _, pk := range m.Before {
		if err := s.save(pk); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// mergeKeep: merge transactions are not pruned (their backup is small and
// undoing one needs it).
func mergeKeep(tx *Tx) bool { return tx.Merge != nil }
