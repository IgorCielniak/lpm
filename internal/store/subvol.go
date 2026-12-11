package store

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/btrfs"
)

// On btrfs a store's root is a subvolume of its own, and every generation
// keeps a read-only snapshot of it (generations/N.root) next to its file lists
// (generations/N.details, a hard link to that generation's details.gob, which
// is always replaced, never rewritten). A rollback to such a generation swaps
// the trees in one rename instead of re-extracting packages from the cache, so
// it works after `lpm clean` and also restores files packages' scripts wrote.
// Snapshots share their data with the live tree; only what changed costs space.
// LPM_STORE_SUBVOLUMES=0 turns this off for new stores and new generations.

func subvolumesWanted() bool { return os.Getenv("LPM_STORE_SUBVOLUMES") != "0" }

func (s *Store) genRoot(n int) string {
	return filepath.Join(s.Dir, "generations", strconv.Itoa(n)+".root")
}

func (s *Store) genDetails(n int) string {
	return filepath.Join(s.Dir, "generations", strconv.Itoa(n)+".details")
}

// createRoot makes the store root a subvolume when the store is on btrfs.
func (s *Store) createRoot() error {
	if _, err := os.Lstat(s.Root); err == nil || !subvolumesWanted() {
		return nil
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	if !btrfs.IsBtrfs(s.Dir) {
		return nil
	}
	if err := btrfs.Create(s.Root); err != nil {
		return nil // a plain directory then (prepareRoot creates it)
	}
	return os.Chmod(s.Root, 0o755)
}

// Subvolume reports whether the store root is a btrfs subvolume.
func (s *Store) Subvolume() bool { return btrfs.IsSubvolume(s.Root) }

// snapshotRoot keeps a read-only snapshot of the root for the current
// generation. It is best effort: without one, a rollback re-extracts packages.
func (s *Store) snapshotRoot() {
	if !subvolumesWanted() || !s.Subvolume() {
		return
	}
	n := s.State.Generation
	dst, det := s.genRoot(n), s.genDetails(n)
	btrfs.RemoveAll(dst) // left over from an interrupted run
	os.Remove(det)
	if _, err := os.Stat(s.detailsPath()); err == nil {
		if err := os.Link(s.detailsPath(), det); err != nil {
			return
		}
	} else if len(s.State.Packages) > 0 {
		return // file lists unknown: the snapshot could not be used
	}
	if err := btrfs.Snapshot(s.Root, dst, true); err != nil {
		os.Remove(det)
	}
}

// CanRestore reports whether generation n can be restored by swapping
// subvolumes (instantly, without the package cache).
func (s *Store) CanRestore(n int) bool {
	if !s.Subvolume() || !btrfs.IsSubvolume(s.genRoot(n)) {
		return false
	}
	if _, err := os.Stat(s.genDetails(n)); err == nil {
		return true
	}
	st, err := s.LoadGeneration(n)
	return err == nil && len(st.Packages) == 0
}

// restoreGeneration makes generation n's snapshot the live tree, as a new
// generation (like any other rollback).
func (s *Store) restoreGeneration(n int, plan *Plan, o ApplyOpts) error {
	op := o.Op
	if op == "" {
		op = "rollback"
	}
	return s.transaction(op, plan, func() error { return s.restoreTx(n, plan) })
}

func (s *Store) restoreTx(n int, plan *Plan) error {
	target, err := s.LoadGeneration(n)
	if err != nil {
		return err
	}
	// a crash before the new state is saved leaves the journal: lpm repair
	j := &Journal{Started: time.Now(), Remove: plan.Remove}
	for _, p := range plan.Install {
		j.Install = append(j.Install, p.Name)
	}
	s.State.Pending = j
	if err := s.Save(); err != nil {
		return err
	}
	// config files the user changed stay as they are now, as in any rollback
	saved := map[string][]byte{}
	for _, inst := range s.State.Packages {
		for c, data := range s.saveConffiles(inst) {
			saved[c] = data
		}
	}
	next := s.Root + ".lpm-next"
	btrfs.RemoveAll(next)
	if err := btrfs.Snapshot(s.genRoot(n), next, false); err != nil {
		return err
	}
	// one atomic step: the root is never missing
	if err := unix.Renameat2(unix.AT_FDCWD, next, unix.AT_FDCWD, s.Root, unix.RENAME_EXCHANGE); err != nil {
		btrfs.Delete(next)
		return fmt.Errorf("swapping %s: %w", s.Root, err)
	}
	tmp := s.detailsPath() + ".tmp"
	os.Remove(tmp)
	if _, err := os.Stat(s.genDetails(n)); err == nil {
		if err := os.Link(s.genDetails(n), tmp); err != nil {
			return err
		}
		if err := os.Rename(tmp, s.detailsPath()); err != nil {
			return err
		}
	} else if err := os.Remove(s.detailsPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	s.keepConffiles(saved, target)
	s.State.Packages = target.Packages
	if s.State.Packages == nil {
		s.State.Packages = map[string]*Installed{}
	}
	s.State.Bootstrapped = target.Bootstrapped || s.State.Bootstrapped
	s.detailsLoaded, s.detailsDirty = false, false
	s.State.Pending = nil
	s.State.Generation++
	if err := s.Save(); err != nil {
		return err
	}
	if err := s.snapshot(); err != nil {
		return err
	}
	return btrfs.Delete(next) // the tree we left
}

// keepConffiles puts the user's config files back into the restored tree:
// over the restored one (kept as .lpmnew) when a package of the generation
// owns it, else as .lpmsave, as removing the package would have.
func (s *Store) keepConffiles(saved map[string][]byte, target *State) {
	owned := map[string]bool{}
	for _, inst := range target.Packages {
		for c := range inst.Conffiles {
			owned[c] = true
		}
	}
	keep := map[string][]byte{}
	for c, data := range saved {
		p, err := archive.Resolve(s.Root, c)
		if err != nil {
			continue
		}
		if cur, err := os.ReadFile(p); err == nil && bytes.Equal(cur, data) {
			continue
		}
		if owned[c] {
			keep[c] = data
		} else if os.MkdirAll(filepath.Dir(p), 0o755) == nil {
			os.WriteFile(p+".lpmsave", data, 0o644)
			s.Env.Warnf("%s: your modified %s was kept as %s.lpmsave", s.Src.Name, "/"+c, "/"+c)
		}
	}
	s.restoreConffiles(keep, nil)
}

// ConvertToSubvolume turns an existing store root into a subvolume (copying
// with reflinks where possible) so later generations get snapshots. It needs
// as much free space as the store only where reflinks are unavailable.
func (s *Store) ConvertToSubvolume() error {
	if s.Subvolume() {
		return nil
	}
	if !btrfs.IsBtrfs(s.Dir) {
		return fmt.Errorf("%s is not on btrfs", s.Dir)
	}
	if s.State.Pending != nil {
		return fmt.Errorf("a transaction in %s was interrupted; run lpm repair first", s.Src.Name)
	}
	next := s.Root + ".lpm-next"
	btrfs.RemoveAll(next)
	if err := btrfs.Create(next); err != nil {
		return err
	}
	if fi, err := os.Stat(s.Root); err == nil {
		os.Chmod(next, fi.Mode().Perm())
	}
	if out, err := exec.Command("cp", "-a", "--reflink=auto", "--", s.Root+"/.", next+"/").CombinedOutput(); err != nil {
		btrfs.Delete(next)
		return fmt.Errorf("copying %s: %v: %s", s.Root, err, out)
	}
	if err := unix.Renameat2(unix.AT_FDCWD, next, unix.AT_FDCWD, s.Root, unix.RENAME_EXCHANGE); err != nil {
		btrfs.Delete(next)
		return err
	}
	makeWritable(next)
	if err := os.RemoveAll(next); err != nil {
		return err
	}
	s.snapshotRoot()
	return nil
}

// makeWritable lets the owner delete a tree (packages ship read-only dirs).
func makeWritable(dir string) {
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.IsDir() && fi.Mode().Perm()&0o700 != 0o700 {
			os.Chmod(p, fi.Mode().Perm()|0o700)
		}
		return nil
	})
}

// SnapshotGenerations lists the generations that have a tree snapshot.
func (s *Store) SnapshotGenerations() []int {
	var out []int
	for _, g := range s.Generations() {
		if btrfs.IsSubvolume(s.genRoot(g)) {
			out = append(out, g)
		}
	}
	sort.Ints(out)
	return out
}

// removeGenerationTree deletes generation n's snapshot and file lists.
func (s *Store) removeGenerationTree(n int) error {
	os.Remove(s.genDetails(n))
	return btrfs.RemoveAll(s.genRoot(n))
}
