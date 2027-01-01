package cli

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unsafe"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/btrfs"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/ui"
	"golang.org/x/sys/unix"
)

func init() {
	register(&command{Name: "dedupe", Dry: dryRun, Lock: true, Args: "[source...] [-n] [--no-hardlinks] [--min-size BYTES]",
		Help: `Store identical files of different stores (or packages) only once

Files packages installed under usr/, bin/, sbin/, lib*/ and opt/ with the same
content, mode and owner are shared. Configuration files and setuid programs are
never touched.

Where the filesystem supports it (btrfs, XFS, bcachefs) files become copy-on-write
clones (reflinks): each store still has its own file and a change to one never
shows in the other. Elsewhere they become hard links to one read-only file
(write permission removed; lpm replaces files on upgrade instead of writing into
them, so stores stay independent); --no-hardlinks only uses reflinks.
On btrfs, space a file still shares with a store's generation snapshots is
freed only once those generations are pruned (lpm gc --keep N).

  -n            show what would be saved
  --min-size N  ignore files smaller than N bytes (default 4096)`,
		Run: cmdDedupe})
	valueFlags["min-size"] = true
}

var dedupePrefixes = []string{"usr/", "bin/", "sbin/", "lib/", "lib32/", "lib64/", "libx32/", "opt/"}

type dedupeFile struct {
	path       string // real path on the host
	size       int64
	mode       os.FileMode
	uid, gid   uint32
	dev, inode uint64
	fs         string // filesystem (see filesystemID)
	data       string // what stores the content: the inode, or shared extents (a reflink)
}

func cmdDedupe(a *App) error {
	stores, err := a.existingStores()
	if err != nil {
		return err
	}
	minSize := int64(a.Opts.Int(4096, "min-size"))
	dry := a.dry()
	// candidates by size
	bySize := map[int64][]*dedupeFile{}
	seen := map[string]bool{}
	fsOf := map[uint64]string{}
	for _, st := range stores {
		if err := st.LoadDetails(); err != nil {
			return fmt.Errorf("%s: %w", st.Src.Name, err)
		}
		realRoot, err := filepath.EvalSymlinks(st.Root)
		if err != nil {
			continue
		}
		for _, inst := range st.State.Packages {
			for _, f := range inst.Files {
				rel := strings.TrimPrefix(filepath.Clean(f), "/")
				if _, conf := inst.Conffiles[rel]; conf {
					continue
				}
				if _, conf := inst.Conffiles["/"+rel]; conf {
					continue
				}
				p, err := archive.Resolve(st.Root, rel)
				if err != nil || seen[p] {
					continue
				}
				r, err := filepath.Rel(realRoot, p)
				if err != nil || !hasAnyPrefix(r+"/", dedupePrefixes) || strings.HasPrefix(r, "..") {
					continue
				}
				fi, err := os.Lstat(p)
				if err != nil || !fi.Mode().IsRegular() || fi.Size() < minSize || fi.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
					continue
				}
				sys, ok := fi.Sys().(*syscall.Stat_t)
				if !ok {
					continue
				}
				seen[p] = true
				dev := uint64(sys.Dev)
				if _, ok := fsOf[dev]; !ok {
					fsOf[dev] = filesystemID(p, dev)
				}
				bySize[fi.Size()] = append(bySize[fi.Size()], &dedupeFile{path: p, size: fi.Size(), mode: fi.Mode(),
					uid: sys.Uid, gid: sys.Gid, dev: dev, fs: fsOf[dev], inode: sys.Ino})
			}
		}
	}
	// groups of identical files
	var groups [][]*dedupeFile
	for _, fs := range bySize {
		if len(fs) < 2 {
			continue
		}
		byKey := map[string][]*dedupeFile{}
		for _, f := range fs {
			f.data = dataID(f)
			h, err := hashPath(f.path)
			if err != nil {
				continue
			}
			k := fmt.Sprintf("%s %o %d %d %s", h, f.mode.Perm(), f.uid, f.gid, f.fs)
			byKey[k] = append(byKey[k], f)
		}
		for _, g := range byKey {
			if distinctData(g) > 1 {
				sort.Slice(g, func(i, j int) bool { return g[i].path < g[j].path })
				groups = append(groups, g)
			}
		}
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i][0].path < groups[j][0].path })
	var files int
	var saved int64
	for _, g := range groups {
		n := distinctData(g) - 1
		files += n
		saved += int64(n) * g[0].size
	}
	if files == 0 {
		ui.Info("no duplicate files (of at least %s) in %s", fetch.HumanSize(minSize), ui.NOf(len(stores), "store"))
		return nil
	}
	if dry {
		ui.Info("%s in %s could be shared, saving %s", ui.NOf(files, "file"), ui.NOf(len(groups), "group"), fetch.HumanSize(saved))
		return nil
	}
	d := &deduper{noHardlinks: a.Opts.Bool("no-hardlinks"), noReflink: map[uint64]bool{}}
	for _, g := range groups {
		d.group(g)
	}
	switch {
	case d.reflinked+d.linked == 0:
		ui.Info("nothing shared: this filesystem has no reflinks (--no-hardlinks)")
	default:
		ui.Info("shared %s, saving %s (%d reflinked, %d hard-linked)", ui.NOf(d.reflinked+d.linked, "file"),
			fetch.HumanSize(d.saved), d.reflinked, d.linked)
	}
	for _, e := range d.errs {
		ui.Warn("%s", e)
	}
	return nil
}

func hasAnyPrefix(s string, ps []string) bool {
	for _, p := range ps {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func distinctData(g []*dedupeFile) int {
	m := map[string]bool{}
	for _, f := range g {
		m[f.data] = true
	}
	return len(m)
}

// dataID names the storage of f's content: files with the same id already
// share it. Hard links share the inode; reflinked copies have their own
// inodes but share extents, which FIEMAP shows (the first extent's physical
// address, flagged shared).
func dataID(f *dedupeFile) string {
	if phys, ok := sharedFirstExtent(f.path); ok {
		return fmt.Sprintf("x%s:%d", f.fs, phys)
	}
	return fmt.Sprintf("i%d:%d", f.dev, f.inode)
}

// filesystemID names the filesystem holding p. Files can share data only
// within one; on btrfs that spans subvolumes (every store root is one), which
// have st_dev numbers of their own.
func filesystemID(p string, dev uint64) string {
	if btrfs.IsBtrfs(p) {
		if id, err := btrfs.FSID(p); err == nil {
			return "btrfs:" + id
		}
	}
	return fmt.Sprintf("dev:%d", dev)
}

// sharedFirstExtent returns the physical address of the file's first
// extent when the filesystem reports it as shared.
func sharedFirstExtent(p string) (uint64, bool) {
	fd, err := unix.Open(p, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return 0, false
	}
	defer unix.Close(fd)
	const (
		fsIocFiemap        = 0xC020660B
		fiemapFlagSync     = 0x1
		fiemapExtentShared = 0x2000
		headerSize         = 32
		extentSize         = 56
	)
	// struct fiemap { u64 start, length; u32 flags, mapped, count, reserved; struct fiemap_extent extents[1] }
	var buf [headerSize + extentSize]byte
	binary.NativeEndian.PutUint64(buf[8:], ^uint64(0)) // length: the whole file
	binary.NativeEndian.PutUint32(buf[16:], fiemapFlagSync)
	binary.NativeEndian.PutUint32(buf[24:], 1) // extent_count
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), fsIocFiemap, uintptr(unsafe.Pointer(&buf[0]))); e != 0 {
		return 0, false
	}
	if binary.NativeEndian.Uint32(buf[20:]) == 0 { // mapped_extents
		return 0, false
	}
	ext := buf[headerSize:]
	phys := binary.NativeEndian.Uint64(ext[8:])
	flags := binary.NativeEndian.Uint32(ext[40:])
	if phys == 0 || flags&fiemapExtentShared == 0 {
		return 0, false
	}
	return phys, true
}

func hashPath(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return string(h.Sum(nil)), nil
}

type deduper struct {
	noHardlinks       bool
	noReflink         map[uint64]bool // devices without FICLONE
	reflinked, linked int
	saved             int64
	errs              []string
}

// group makes every file of g share g[0]'s data.
func (d *deduper) group(g []*dedupeFile) {
	src := g[0]
	hardlinked := false
	for _, f := range g[1:] {
		if f.data == src.data {
			continue
		}
		if !d.noReflink[f.dev] {
			err := reflink(src.path, f.path)
			if err == nil {
				d.reflinked++
				d.saved += f.size
				continue
			}
			if !errors.Is(err, errNoReflink) {
				d.errs = append(d.errs, fmt.Sprintf("%s: reflink: %v", f.path, err))
				continue
			}
			d.noReflink[f.dev] = true
		}
		if d.noHardlinks {
			continue
		}
		tmp := f.path + ".lpm-dedupe"
		os.Remove(tmp)
		if err := os.Link(src.path, tmp); err != nil {
			d.errs = append(d.errs, fmt.Sprintf("%s: hard link: %v", f.path, err))
			continue
		}
		if err := os.Rename(tmp, f.path); err != nil {
			os.Remove(tmp)
			d.errs = append(d.errs, fmt.Sprintf("%s: %v", f.path, err))
			continue
		}
		hardlinked = true
		d.linked++
		d.saved += f.size
	}
	if hardlinked {
		// one file now backs several stores: nobody writes into it in place
		os.Chmod(src.path, src.mode.Perm()&^0o222)
	}
}

var errNoReflink = errors.New("reflinks unsupported")

// reflink replaces dst with a copy-on-write clone of src (same mode,
// owner and modification time as dst had).
func reflink(src, dst string) error {
	fi, err := os.Lstat(dst)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".lpm-dedupe"
	os.Remove(tmp)
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fi.Mode().Perm())
	if err != nil {
		return err
	}
	if err := unix.IoctlFileClone(int(out.Fd()), int(in.Fd())); err != nil {
		out.Close()
		os.Remove(tmp)
		// EPERM: a container (LXC on ext4) refuses the clone itself; tmp is a file just made, so it
		// is never that the file may not be written
		if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EXDEV) || errors.Is(err, unix.EINVAL) ||
			errors.Is(err, unix.ENOTTY) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM) {
			return errNoReflink
		}
		return err
	}
	out.Close()
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		os.Lchown(tmp, int(sys.Uid), int(sys.Gid))
	}
	os.Chmod(tmp, fi.Mode().Perm())
	os.Chtimes(tmp, fi.ModTime(), fi.ModTime())
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
