// Package fsx has small file system helpers shared by lpm's command packages.
package fsx

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// IsDir reports whether p is a directory (following symlinks).
func IsDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// TreeSize is the size of the regular files below dir.
func TreeSize(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// CopyFile copies src to dst through a temporary file next to dst, so dst
// is either the old or the whole new file; copying a file onto itself does
// nothing. The new file gets the default mode (0666 before the umask).
func CopyFile(src, dst string) error {
	if si, err := os.Stat(src); err == nil {
		if di, err := os.Stat(dst); err == nil && os.SameFile(si, di) {
			return nil
		}
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// NoFiles reports whether the tree below dir has no files (only directories,
// or nothing at all).
func NoFiles(dir string) bool {
	n := 0
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
			return filepath.SkipAll
		}
		return nil
	})
	return n == 0
}
