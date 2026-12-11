// Package btrfs creates, snapshots and deletes btrfs subvolumes with the
// kernel's ioctls directly, so lpm needs neither btrfs-progs nor cgo.
//
// Unprivileged users can create subvolumes and snapshot subvolumes they own.
// Deleting needs root (or the user_subvol_rm_allowed mount option); without
// it Delete falls back to what an owner may do: clear the read-only flag,
// empty the subvolume and rmdir it (Linux 4.18+).
package btrfs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	superMagic     = 0x9123683E
	firstFreeObjID = 256 // inode number of every subvolume root
	subvolNameMax  = 4039
	subvolRdonly   = 1 << 1

	// _IOW(0x94, nr, struct btrfs_ioctl_vol_args_v2) with sizeof == 4096
	iocSnapCreateV2   = 0x50009417
	iocSubvolCreateV2 = 0x50009418
	iocSnapDestroyV2  = 0x5000943f
	// _IOW(0x94, 15, struct btrfs_ioctl_vol_args) with sizeof == 4096 (kernels before 5.7)
	iocSnapDestroy = 0x5000940f
	// _IOR(0x94, 31, struct btrfs_ioctl_fs_info_args) with sizeof == 1024
	iocFsInfo = 0x8400941f
	// _IOR/_IOW(0x94, 25/26, __u64)
	iocSubvolGetflags = 0x80089419
	iocSubvolSetflags = 0x4008941a
)

// volArgsV2 is struct btrfs_ioctl_vol_args_v2.
type volArgsV2 struct {
	Fd      int64
	Transid uint64
	Flags   uint64
	Unused  [4]uint64
	Name    [subvolNameMax + 1]byte
}

// volArgs is struct btrfs_ioctl_vol_args.
type volArgs struct {
	Fd   int64
	Name [4087 + 1]byte
}

func init() {
	if unsafe.Sizeof(volArgsV2{}) != 4096 || unsafe.Sizeof(volArgs{}) != 4096 {
		panic("btrfs: ioctl argument layout")
	}
}

// IsBtrfs reports whether path is on a btrfs filesystem.
func IsBtrfs(path string) bool {
	var st unix.Statfs_t
	return unix.Statfs(path, &st) == nil && uint32(st.Type) == superMagic
}

// FSID returns the UUID of the btrfs filesystem holding path. Unlike st_dev,
// which differs between subvolumes, it is the same for the whole filesystem.
func FSID(path string) (string, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer unix.Close(fd)
	var args [1024]byte // struct btrfs_ioctl_fs_info_args: max_id, num_devices, fsid[16], …
	if err := ioctl(fd, iocFsInfo, unsafe.Pointer(&args[0])); err != nil {
		return "", &os.PathError{Op: "btrfs fs info", Path: path, Err: err}
	}
	return fmt.Sprintf("%x", args[16:32]), nil
}

// IsSubvolume reports whether path is the root of a btrfs subvolume.
func IsSubvolume(path string) bool {
	var st unix.Stat_t
	if unix.Lstat(path, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Ino != firstFreeObjID {
		return false
	}
	return IsBtrfs(path)
}

func setName(dst []byte, name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') || strings.ContainsRune(name, 0) {
		return fmt.Errorf("invalid subvolume name %q", name)
	}
	if len(name) > len(dst)-1 {
		return fmt.Errorf("subvolume name too long: %q", name)
	}
	copy(dst, name)
	return nil
}

func ioctl(fd int, req uintptr, arg unsafe.Pointer) error {
	_, _, e := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), req, uintptr(arg))
	if e != 0 {
		return e
	}
	return nil
}

func openDir(path string) (int, error) {
	return unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
}

// Create makes a new empty subvolume at path (its parent must exist).
func Create(path string) error {
	parent, name := filepath.Split(filepath.Clean(path))
	var args volArgsV2
	if err := setName(args.Name[:], name); err != nil {
		return err
	}
	fd, err := openDir(parent)
	if err != nil {
		return &os.PathError{Op: "btrfs create", Path: path, Err: err}
	}
	defer unix.Close(fd)
	if err := ioctl(fd, iocSubvolCreateV2, unsafe.Pointer(&args)); err != nil {
		return &os.PathError{Op: "btrfs create", Path: path, Err: err}
	}
	return nil
}

// Snapshot makes dst a snapshot of the subvolume src (read-only when
// readOnly). Both must be on the same btrfs filesystem.
func Snapshot(src, dst string, readOnly bool) error {
	parent, name := filepath.Split(filepath.Clean(dst))
	var args volArgsV2
	if err := setName(args.Name[:], name); err != nil {
		return err
	}
	sfd, err := openDir(src)
	if err != nil {
		return &os.PathError{Op: "btrfs snapshot", Path: src, Err: err}
	}
	defer unix.Close(sfd)
	dfd, err := openDir(parent)
	if err != nil {
		return &os.PathError{Op: "btrfs snapshot", Path: dst, Err: err}
	}
	defer unix.Close(dfd)
	args.Fd = int64(sfd)
	if readOnly {
		args.Flags = subvolRdonly
	}
	if err := ioctl(dfd, iocSnapCreateV2, unsafe.Pointer(&args)); err != nil {
		return &os.PathError{Op: "btrfs snapshot " + src, Path: dst, Err: err}
	}
	return nil
}

// ReadOnly reports whether the subvolume at path is read-only.
func ReadOnly(path string) (bool, error) {
	fd, err := openDir(path)
	if err != nil {
		return false, err
	}
	defer unix.Close(fd)
	var flags uint64
	if err := ioctl(fd, iocSubvolGetflags, unsafe.Pointer(&flags)); err != nil {
		return false, &os.PathError{Op: "btrfs getflags", Path: path, Err: err}
	}
	return flags&subvolRdonly != 0, nil
}

// SetReadOnly sets or clears the read-only flag of the subvolume at path.
func SetReadOnly(path string, ro bool) error {
	fd, err := openDir(path)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var flags uint64
	if err := ioctl(fd, iocSubvolGetflags, unsafe.Pointer(&flags)); err != nil {
		return &os.PathError{Op: "btrfs getflags", Path: path, Err: err}
	}
	if ro {
		flags |= subvolRdonly
	} else {
		flags &^= subvolRdonly
	}
	if err := ioctl(fd, iocSubvolSetflags, unsafe.Pointer(&flags)); err != nil {
		return &os.PathError{Op: "btrfs setflags", Path: path, Err: err}
	}
	return nil
}

// Delete removes the subvolume at path, including subvolumes nested in it.
func Delete(path string) error {
	path = filepath.Clean(path)
	if !IsSubvolume(path) {
		return fmt.Errorf("%s is not a btrfs subvolume", path)
	}
	// nested subvolumes first: the ioctl refuses a subvolume that contains others
	nested, _ := nestedSubvolumes(path)
	for i := len(nested) - 1; i >= 0; i-- {
		if err := deleteOne(nested[i]); err != nil {
			return err
		}
	}
	return deleteOne(path)
}

func deleteOne(path string) error {
	parent, name := filepath.Split(path)
	fd, err := openDir(parent)
	if err != nil {
		return &os.PathError{Op: "btrfs delete", Path: path, Err: err}
	}
	var args volArgsV2
	if err := setName(args.Name[:], name); err != nil {
		unix.Close(fd)
		return err
	}
	err = ioctl(fd, iocSnapDestroyV2, unsafe.Pointer(&args))
	if errors.Is(err, unix.ENOTTY) || errors.Is(err, unix.EINVAL) { // kernel before 5.7
		var old volArgs
		copy(old.Name[:], name)
		err = ioctl(fd, iocSnapDestroy, unsafe.Pointer(&old))
	}
	unix.Close(fd)
	if err == nil {
		return nil
	}
	if !errors.Is(err, unix.EPERM) && !errors.Is(err, unix.EACCES) {
		return &os.PathError{Op: "btrfs delete", Path: path, Err: err}
	}
	// unprivileged: what the owner may do
	if ro, rerr := ReadOnly(path); rerr == nil && ro {
		if serr := SetReadOnly(path, false); serr != nil {
			return &os.PathError{Op: "btrfs delete", Path: path, Err: err}
		}
	}
	filepath.Walk(path, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.IsDir() && fi.Mode().Perm()&0o700 != 0o700 {
			os.Chmod(p, fi.Mode().Perm()|0o700) // packages ship read-only dirs
		}
		return nil
	})
	if rerr := os.RemoveAll(path); rerr != nil {
		return fmt.Errorf("btrfs delete %s: %v (and removing its files: %v)", path, err, rerr)
	}
	return nil
}

// nestedSubvolumes lists the subvolumes below root (not root itself), parents
// first. Every subvolume has its own device number, so a directory is compared
// with its parent: inode 256 is a subvolume, another device without it is a
// different mount and is not entered.
func nestedSubvolumes(root string) ([]string, error) {
	var out []string
	var st unix.Stat_t
	if err := unix.Lstat(root, &st); err != nil {
		return nil, err
	}
	var walk func(dir string, dev uint64)
	walk = func(dir string, dev uint64) {
		ents, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(dir, e.Name())
			var s unix.Stat_t
			if unix.Lstat(p, &s) != nil {
				continue
			}
			switch {
			case s.Ino == firstFreeObjID:
				out = append(out, p)
				walk(p, uint64(s.Dev))
			case uint64(s.Dev) == dev:
				walk(p, dev)
			}
		}
	}
	walk(root, uint64(st.Dev))
	return out, nil
}

// RemoveAll removes path like os.RemoveAll, deleting btrfs subvolumes in it
// (read-only snapshots included) with Delete.
func RemoveAll(path string) error {
	if _, err := os.Lstat(path); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if IsSubvolume(path) {
		return Delete(path)
	}
	if IsBtrfs(path) {
		nested, _ := nestedSubvolumes(path)
		for i := len(nested) - 1; i >= 0; i-- {
			if _, err := os.Lstat(nested[i]); err == nil {
				if err := Delete(nested[i]); err != nil {
					return err
				}
			}
		}
	}
	return os.RemoveAll(path)
}
