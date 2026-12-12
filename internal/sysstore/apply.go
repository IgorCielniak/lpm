package sysstore

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Tx is one recorded change of the root (lpm sys history).
type Tx struct {
	ID     string    `json:"id"`
	Time   time.Time `json:"time"`
	Action string    `json:"action"` // install, upgrade, remove, adopt
	Name   string    `json:"name"`
	From   string    `json:"from,omitempty"` // the version before ("" for a new package)
	To     string    `json:"to,omitempty"`   // the version after ("" when removed)
	// Created: paths that did not exist before (files, symlinks,
	// directories, PATH.lpmnew files)
	Created []string `json:"created,omitempty"`
	// Backed: paths that existed and were replaced or removed; their content
	// before is in the transaction's backup
	Backed   []string `json:"backed,omitempty"`
	LpmNew   []string `json:"lpmnew,omitempty"` // configuration kept; the new version is PATH.lpmnew
	Before   *Package `json:"before,omitempty"` // the manifest before (nil: none)
	After    *Package `json:"after,omitempty"`  // the manifest after (nil: removed)
	Snapshot string   `json:"snapshot,omitempty"`
	// Merge: what a merge of one directory into another did (lpm sys merge-lib64)
	Merge *MergeRecord `json:"merge,omitempty"`
	// Undone: when lpm sys undo reverted it
	Undone *time.Time `json:"undone,omitempty"`
}

func (s *Store) txDir(id string) string { return filepath.Join(s.DB, "tx", id) }

func (s *Store) newTx(action, name string) *Tx {
	now := time.Now()
	id := now.Format("20060102-150405.000000") + "-" + name
	return &Tx{ID: strings.Replace(id, ".", "-", 1), Time: now, Action: action, Name: name}
}

func (s *Store) saveTx(tx *Tx) error {
	b, err := json.MarshalIndent(tx, "", " ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.txDir(tx.ID), "tx.json"), append(b, '\n'), recordMode(tx.Before, tx.After))
}

// LoadTx reads a transaction.
func (s *Store) LoadTx(id string) (*Tx, error) {
	if strings.ContainsAny(id, "/\\") || id == "" || id == "." || id == ".." {
		return nil, fmt.Errorf("%q is not a transaction id", id)
	}
	b, err := os.ReadFile(filepath.Join(s.txDir(id), "tx.json"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("no transaction %s (lpm sys history)", id)
		}
		return nil, err
	}
	var tx Tx
	if err := json.Unmarshal(b, &tx); err != nil {
		return nil, err
	}
	return &tx, nil
}

// History returns the recorded transactions, oldest first.
func (s *Store) History() ([]*Tx, error) {
	ds, err := os.ReadDir(filepath.Join(s.DB, "tx"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*Tx
	for _, d := range ds {
		if tx, err := s.LoadTx(d.Name()); err == nil {
			out = append(out, tx)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Apply carries out a plan. New files are first written next to their
// targets, then renamed into place one after the other (a program that
// starts meanwhile sees the old or the new file, never half of one);
// everything replaced or removed is saved in the transaction's backup first.
// A failure puts back what was already changed.
func (s *Store) Apply(p *Plan) (*Tx, error) {
	action := "install"
	tx := s.newTx(action, p.Pkg.Name)
	if p.Old != nil {
		tx.Action, tx.From, tx.Before = "upgrade", p.Old.Version, p.Old
		if p.Old.Version == p.Pkg.Version {
			tx.Action = "reinstall"
		}
	}
	tx.To = p.Pkg.Version
	if s.Hooks.Snapshot != nil {
		tx.Snapshot = s.Hooks.Snapshot("lpm-sys-" + tx.Action + "-" + p.Pkg.Name)
	}
	// what is backed up: replaced files, .lpmnew files that are there, removals
	var backup []string
	for _, a := range p.Actions {
		switch a.Kind {
		case Replace:
			backup = append(backup, a.Path)
		case Keep:
			if _, there, _ := s.onDisk(a.Path + ".lpmnew"); there {
				backup = append(backup, a.Path+".lpmnew")
			}
		}
	}
	for _, e := range p.Remove {
		backup = append(backup, e.Path)
	}
	if err := os.MkdirAll(s.txDir(tx.ID), 0o700); err != nil {
		return nil, err
	}
	if err := s.writeBackup(tx.ID, backup); err != nil {
		os.RemoveAll(s.txDir(tx.ID))
		return nil, fmt.Errorf("backing up what the change replaces: %w (nothing was changed)", err)
	}
	tx.Backed = backup
	// directories first (parents before children: the actions are sorted)
	var temps [][2]string // temporary file → target
	undoTemps := func() {
		for _, t := range temps {
			os.Remove(t[0])
		}
	}
	fail := func(err error) (*Tx, error) {
		undoTemps()
		if rerr := s.revert(tx); rerr != nil {
			return nil, fmt.Errorf("%w; putting the system back failed too: %v (the backup is %s)", err, rerr, s.txDir(tx.ID))
		}
		os.RemoveAll(s.txDir(tx.ID))
		return nil, fmt.Errorf("%w (nothing was changed)", err)
	}
	for _, a := range p.Actions {
		if a.Kind != MkDir {
			continue
		}
		if _, there, _ := s.onDisk(a.Path); there {
			continue
		}
		if err := os.Mkdir(s.real(a.Path), 0o700); err != nil {
			return fail(err)
		}
		tx.Created = append(tx.Created, a.Path)
		if err := setOwnerMode(s.real(a.Path), a.Entry); err != nil {
			return fail(err)
		}
	}
	// phase 1: every new file next to its target
	for _, a := range p.Actions {
		target := a.Path
		switch a.Kind {
		case Add, Replace:
		case Keep:
			target = a.Path + ".lpmnew"
		default:
			continue
		}
		tmp, err := s.stageFile(a, target)
		if err != nil {
			return fail(fmt.Errorf("%s: %w", target, err))
		}
		temps = append(temps, [2]string{tmp, target})
	}
	// phase 2: into place
	for i, t := range temps {
		_, there, _ := s.onDisk(t[1])
		if err := os.Rename(t[0], s.real(t[1])); err != nil {
			temps = temps[i:]
			return fail(err)
		}
		if !there {
			tx.Created = append(tx.Created, t[1])
		}
		if strings.HasSuffix(t[1], ".lpmnew") {
			tx.LpmNew = append(tx.LpmNew, strings.TrimSuffix(t[1], ".lpmnew"))
		}
	}
	temps = nil
	for _, e := range p.Remove {
		if err := os.Remove(s.real(e.Path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fail(err)
		}
	}
	if p.Old != nil {
		s.removeEmptyDirs(p.Old, p.Pkg)
	}
	p.Pkg.Installed = time.Now()
	if err := s.save(p.Pkg); err != nil {
		return fail(err)
	}
	tx.After = p.Pkg
	if err := s.saveTx(tx); err != nil {
		return tx, fmt.Errorf("the change is done, but recording it failed: %w", err)
	}
	s.after(changedPaths(tx))
	s.pruneTx()
	return tx, nil
}

// stageFile writes the content of a into a temporary file next to target
// and returns its path (in the root).
func (s *Store) stageFile(a Action, target string) (string, error) {
	dir := filepath.Dir(s.real(target))
	tmp := filepath.Join(dir, ".lpm-new."+filepath.Base(target))
	os.Remove(tmp)
	switch a.Type {
	case "l":
		if err := os.Symlink(a.Target, tmp); err != nil {
			return "", err
		}
		if os.Geteuid() == 0 {
			os.Lchown(tmp, 0, 0)
		}
		return tmp, nil
	case "f":
		in, err := os.Open(a.src)
		if err != nil {
			return "", err
		}
		defer in.Close()
		out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return "", err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			os.Remove(tmp)
			return "", err
		}
		if err := out.Sync(); err != nil {
			out.Close()
			os.Remove(tmp)
			return "", err
		}
		if err := out.Close(); err != nil {
			os.Remove(tmp)
			return "", err
		}
		if err := setOwnerMode(tmp, a.Entry); err != nil {
			os.Remove(tmp)
			return "", err
		}
		if sum, err := hashFile(tmp); err != nil || sum != a.SHA256 {
			os.Remove(tmp)
			return "", fmt.Errorf("the staged file changed while it was copied")
		}
		return tmp, nil
	}
	return "", fmt.Errorf("cannot install a %s", kindName(a.Type))
}

// setOwnerMode makes p root's (when lpm runs as root) with e's mode; chown
// comes first, since it clears setuid and setgid.
func setOwnerMode(p string, e Entry) error {
	if os.Geteuid() == 0 {
		if err := os.Chown(p, 0, 0); err != nil {
			return err
		}
	}
	return os.Chmod(p, fileMode(e.Mode))
}

func fileMode(m uint32) fs.FileMode {
	fm := fs.FileMode(m & 0o777)
	if m&0o4000 != 0 {
		fm |= fs.ModeSetuid
	}
	if m&0o2000 != 0 {
		fm |= fs.ModeSetgid
	}
	if m&0o1000 != 0 {
		fm |= fs.ModeSticky
	}
	return fm
}

// removeEmptyDirs removes the directories of old that are empty now and
// belong to no other package (nor to the new version).
func (s *Store) removeEmptyDirs(old, cur *Package) {
	keep := map[string]bool{}
	if cur != nil {
		for _, e := range cur.Entries {
			keep[e.Path] = true
		}
	}
	if pkgs, err := s.List(); err == nil {
		for _, p := range pkgs {
			if p.Name == old.Name {
				continue
			}
			for _, e := range p.Entries {
				if e.Type == "d" {
					keep[e.Path] = true
				}
			}
		}
	}
	var dirs []string
	for _, e := range old.Entries {
		if e.Type == "d" && !keep[e.Path] {
			dirs = append(dirs, e.Path)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(dirs))) // children first
	for _, d := range dirs {
		os.Remove(s.real(d)) // fails when not empty: kept
	}
}

// writeBackup saves the paths (files and symlinks in the root) in the
// transaction's backup.tar.zst.
func (s *Store) writeBackup(id string, paths []string) error {
	f, err := os.OpenFile(filepath.Join(s.txDir(id), "backup.tar.zst"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	zw, err := zstd.NewWriter(f)
	if err != nil {
		f.Close()
		return err
	}
	tw := tar.NewWriter(zw)
	for _, p := range paths {
		if err := addToTar(tw, s.real(p), strings.TrimPrefix(p, "/")); err != nil {
			tw.Close()
			zw.Close()
			f.Close()
			return err
		}
	}
	if err := tw.Close(); err != nil {
		zw.Close()
		f.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func addToTar(tw *tar.Writer, p, name string) error {
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	link := ""
	if fi.Mode()&fs.ModeSymlink != 0 {
		if link, err = os.Readlink(p); err != nil {
			return err
		}
	}
	h, err := tar.FileInfoHeader(fi, link)
	if err != nil {
		return err
	}
	h.Name = name
	if err := tw.WriteHeader(h); err != nil {
		return err
	}
	if fi.Mode().IsRegular() {
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		if _, err := io.Copy(tw, in); err != nil {
			return err
		}
	}
	return nil
}

// restoreBackup puts the files of a transaction's backup back (each through
// a temporary file and a rename), with their owner and mode.
func (s *Store) restoreBackup(id string) error {
	f, err := os.Open(filepath.Join(s.txDir(id), "backup.tar.zst"))
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return err
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if strings.Contains(h.Name, "..") || filepath.IsAbs(h.Name) {
			return fmt.Errorf("%s: a path out of the root in the backup", h.Name)
		}
		dst := s.real("/" + h.Name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		tmp := filepath.Join(filepath.Dir(dst), ".lpm-restore."+filepath.Base(dst))
		os.Remove(tmp)
		switch h.Typeflag {
		case tar.TypeSymlink:
			if err := os.Symlink(h.Linkname, tmp); err != nil {
				return err
			}
			if os.Geteuid() == 0 {
				os.Lchown(tmp, h.Uid, h.Gid)
			}
		case tar.TypeReg:
			out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
			if os.Geteuid() == 0 {
				if err := os.Chown(tmp, h.Uid, h.Gid); err != nil {
					return err
				}
			}
			if err := os.Chmod(tmp, h.FileInfo().Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)); err != nil {
				return err
			}
		default:
			continue
		}
		if err := os.Rename(tmp, dst); err != nil {
			return err
		}
	}
}

// revert undoes a transaction as far as it got: what it created goes, what
// it backed up comes back, and the manifest is the one before.
func (s *Store) revert(tx *Tx) error {
	var firstErr error
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	var dirs []string
	for _, p := range tx.Created {
		if fi, err := os.Lstat(s.real(p)); err == nil && fi.IsDir() {
			dirs = append(dirs, p)
			continue
		}
		if err := os.Remove(s.real(p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			keep(err)
		}
	}
	if len(tx.Backed) > 0 {
		keep(s.restoreBackup(tx.ID))
	}
	sort.Sort(sort.Reverse(sort.StringSlice(dirs)))
	for _, d := range dirs {
		os.Remove(s.real(d))
	}
	if tx.Before != nil {
		keep(s.save(tx.Before))
	} else {
		keep(s.forget(tx.Name))
	}
	return firstErr
}

// Undo reverts a transaction: the files it created go, the ones it replaced
// or removed come back from its backup, and the package's manifest is the
// one before. It refuses when a file the transaction installed changed
// since (a later transaction, or by hand), unless force.
func (s *Store) Undo(id string, force bool) (*Tx, error) {
	tx, err := s.LoadTx(id)
	if err != nil {
		return nil, err
	}
	if tx.Undone != nil {
		return nil, fmt.Errorf("transaction %s was undone already (%s)", id, tx.Undone.Format("2006-01-02 15:04"))
	}
	if tx.Merge != nil {
		if s.Hooks.Snapshot != nil {
			s.Hooks.Snapshot("lpm-sys-undo-merge-" + tx.Name)
		}
		if err := s.revertMerge(tx); err != nil {
			return tx, err
		}
		now := time.Now()
		tx.Undone = &now
		if err := s.saveTx(tx); err != nil {
			return tx, err
		}
		s.after([]string{tx.Merge.From, tx.Merge.Into})
		return tx, nil
	}
	if !force {
		if changed := s.changedSince(tx); len(changed) > 0 {
			if len(changed) > 10 {
				changed = append(changed[:10], fmt.Sprintf("… and %d more", len(changed)-10))
			}
			return nil, fmt.Errorf("files of transaction %s changed since (a later change, or by hand); undoing it would lose that:\n  %s\n(--force undoes it anyway)", id, strings.Join(changed, "\n  "))
		}
	}
	if s.Hooks.Snapshot != nil {
		s.Hooks.Snapshot("lpm-sys-undo-" + tx.Name)
	}
	if err := s.revert(tx); err != nil {
		return tx, err
	}
	now := time.Now()
	tx.Undone = &now
	if err := s.saveTx(tx); err != nil {
		return tx, err
	}
	s.after(changedPaths(tx))
	return tx, nil
}

// changedSince lists the paths a transaction installed that are not what it
// installed any more, and the paths it removed that are there again: undoing
// it would lose those changes.
func (s *Store) changedSince(tx *Tx) []string {
	var out []string
	want := map[string]Entry{}
	if tx.After != nil {
		for _, e := range tx.After.Entries {
			want[e.Path] = e
		}
	}
	for _, p := range append(append([]string{}, tx.Created...), tx.Backed...) {
		if strings.HasSuffix(p, ".lpmnew") {
			continue // the new version of kept configuration: lpm's to drop
		}
		disk, there, err := s.onDisk(p)
		if err != nil {
			out = append(out, p+": "+err.Error())
			continue
		}
		e, installed := want[p]
		switch {
		case !installed: // the transaction removed it
			if there {
				out = append(out, p+" (removed, there again)")
			}
		case e.Type == "d":
		case !there:
			out = append(out, p+" (gone)")
		case !same(disk, e):
			out = append(out, p+" (changed)")
		}
	}
	sort.Strings(out)
	return out
}

func changedPaths(tx *Tx) []string {
	return append(append([]string{}, tx.Created...), tx.Backed...)
}

func (s *Store) after(changed []string) {
	if s.Hooks.After != nil && len(changed) > 0 {
		s.Hooks.After(changed)
	}
}

// pruneTx keeps the newest KeepTx transactions (with their backups).
func (s *Store) pruneTx() {
	keep := s.KeepTx
	if keep <= 0 {
		keep = 20
	}
	all, err := s.History()
	if err != nil || len(all) <= keep {
		return
	}
	for _, tx := range all[:len(all)-keep] {
		if mergeKeep(tx) {
			continue
		}
		os.RemoveAll(s.txDir(tx.ID))
	}
}
