package archive

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Kind of an extracted entry.
type Kind byte

const (
	KFile Kind = 'f'
	KDir  Kind = 'd'
	KLink Kind = 'l'
)

// Entry is one extracted path, relative to the root ("usr/bin/foo").
type Entry struct {
	Path string
	Kind Kind
}

// Extractor writes archive members into Root, never escaping it.
type Extractor struct {
	Root string
	// Map rewrites (or drops, by returning "") a cleaned relative path.
	Map func(rel string) string
	// Overwrite controls replacing existing files; default true.
	NoOverwrite bool
	Entries     []Entry
	// Skipped collects paths that could not be created (devices, conflicts).
	Skipped []string
	// Capture, if set, selects members (by cleaned name) to keep in memory
	// instead of writing them.
	Capture  func(rel string) bool
	Captured map[string][]byte
	// KeepTimes gives extracted files the modification times of the archive
	// (source trees: make compares them, e.g. Makefile.am with Makefile.in).
	KeepTimes bool
	rootOK    bool

	// Place caches resolved parent directories (relative dir -> host path),
	// for the root and the staging tree; cleared whenever Place replaces or
	// removes an existing entry.
	placeDirs map[string]string
	stageDirs map[string]string
	stageRoot string // staging tree stageDirs belongs to
}

// Clean normalises an archive member name to a root-relative path, or "" if
// it is the root itself or unsafe.
func Clean(name string) string {
	name = strings.TrimPrefix(name, "./")
	p := path.Clean("/" + name)
	if p == "/" {
		return ""
	}
	return p[1:]
}

// Resolve maps rel into an absolute host path under root, following symlinks
// in intermediate components as if root were "/". The final component is not
// followed.
func Resolve(root, rel string) (string, error) {
	parts := strings.Split(rel, "/")
	cur := root
	links := 0
	for i := 0; i < len(parts); i++ {
		p := parts[i]
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			if cur != root {
				cur = filepath.Dir(cur)
			}
			continue
		}
		next := filepath.Join(cur, p)
		if i == len(parts)-1 {
			return next, nil
		}
		fi, err := os.Lstat(next)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			cur = next
			continue
		}
		links++
		if links > 40 {
			return "", fmt.Errorf("too many symlinks resolving %s", rel)
		}
		tgt, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		rest := parts[i+1:]
		var base string
		if strings.HasPrefix(tgt, "/") {
			base = ""
		} else {
			rp, _ := filepath.Rel(root, cur)
			if rp == "." {
				rp = ""
			}
			base = rp
		}
		joined := path.Clean("/" + path.Join(base, tgt))
		newParts := append(strings.Split(strings.TrimPrefix(joined, "/"), "/"), rest...)
		parts = newParts
		i = -1
		cur = root
	}
	return cur, nil
}

// target creates rel's parent directory in the root and returns rel's host
// path, caching resolved parent directories.
func (x *Extractor) target(rel string) (string, error) {
	pdir, base := parent(rel), rel[strings.LastIndexByte(rel, '/')+1:]
	cacheable := !strings.Contains(rel, "..") && base != "" && base != "."
	if hd, ok := x.placeDirs[pdir]; ok && cacheable {
		return hd + "/" + base, nil
	}
	if err := x.mkdirAll(pdir); err != nil {
		return "", fmt.Errorf("mkdir for %s: %w", rel, err)
	}
	d, err := x.dest(rel)
	if err != nil {
		return "", err
	}
	if cacheable {
		if hd, err := ResolveAll(x.Root, pdir); err == nil {
			if x.placeDirs == nil {
				x.placeDirs = map[string]string{}
			}
			x.placeDirs[pdir] = hd
		}
	}
	return d, nil
}

// replacing notes that an existing entry is about to be replaced: unless it
// is a regular file, paths through it may now resolve differently.
func (x *Extractor) replacing(fi fs.FileInfo) {
	if !fi.Mode().IsRegular() {
		x.placeDirs = nil
	}
}

func (x *Extractor) dest(rel string) (string, error) {
	return Resolve(x.Root, rel)
}

func (x *Extractor) mkdirAll(rel string) error {
	if rel == "" {
		return nil
	}
	d, err := x.dest(rel)
	if err != nil {
		return err
	}
	if t, err := ResolveAll(x.Root, rel); err == nil {
		if fi, err := os.Lstat(t); err == nil && fi.IsDir() {
			return nil
		}
	}
	if err := x.mkdirAll(parent(rel)); err != nil {
		return err
	}
	if fi, err := os.Lstat(d); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		// dangling symlink to a directory: create its (re-rooted) target
		t, err := ResolveAll(x.Root, rel)
		if err != nil {
			return err
		}
		return os.MkdirAll(t, 0o755)
	}
	if err := os.Mkdir(d, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	x.Entries = append(x.Entries, Entry{rel, KDir}) // implicitly created
	return nil
}

func parent(rel string) string {
	if i := strings.LastIndexByte(rel, '/'); i >= 0 {
		return rel[:i]
	}
	return ""
}

// Add writes one member.
func (x *Extractor) Add(name string, mode fs.FileMode, typ byte, linkname string, r io.Reader) error {
	rel := Clean(name)
	if x.Map != nil && rel != "" {
		rel = x.Map(rel)
	}
	if rel == "" {
		return nil
	}
	if !x.rootOK {
		if err := os.MkdirAll(x.Root, 0o755); err != nil {
			return err
		}
		x.rootOK = true
	}
	d, err := x.target(rel)
	if err != nil {
		return err
	}
	perm := mode.Perm() | (mode & fs.ModeSticky)
	switch typ {
	case tar.TypeDir:
		fi, err := os.Lstat(d)
		if err == nil && fi.Mode()&os.ModeSymlink != 0 {
			// existing symlink to a directory (usrmerge): keep it.
			x.Entries = append(x.Entries, Entry{rel, KDir})
			return nil
		}
		if err == nil && !fi.IsDir() {
			x.replacing(fi)
			os.Remove(d)
		}
		if err := os.Mkdir(d, perm|0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		os.Chmod(d, perm|0o700)
		x.Entries = append(x.Entries, Entry{rel, KDir})
	case tar.TypeReg, tar.TypeRegA:
		if fi, err := os.Lstat(d); err == nil {
			if x.NoOverwrite {
				x.Skipped = append(x.Skipped, rel)
				return nil
			}
			if fi.IsDir() {
				return fmt.Errorf("%s: is a directory", rel)
			}
			x.replacing(fi)
			os.Remove(d)
		}
		f, err := os.OpenFile(d, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm|0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, r); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		os.Chmod(d, perm|0o600)
		x.Entries = append(x.Entries, Entry{rel, KFile})
	case tar.TypeSymlink:
		if fi, err := os.Lstat(d); err == nil {
			x.replacing(fi)
			if fi.IsDir() && fi.Mode()&os.ModeSymlink == 0 {
				// directory where a symlink should go (e.g. usrmerge): merge by keeping dir
				// if non-empty; replace if empty.
				if err := os.Remove(d); err != nil {
					x.Skipped = append(x.Skipped, rel)
					return nil
				}
			} else {
				os.Remove(d)
			}
		}
		if err := os.Symlink(linkname, d); err != nil {
			return err
		}
		x.Entries = append(x.Entries, Entry{rel, KLink})
	case tar.TypeLink:
		trel := Clean(linkname)
		if x.Map != nil && trel != "" {
			trel = x.Map(trel)
		}
		src, err := x.dest(trel)
		if err != nil {
			return err
		}
		if fi, err := os.Lstat(d); err == nil {
			x.replacing(fi)
			os.Remove(d)
		}
		if err := os.Link(src, d); err != nil {
			// fall back to a copy (cross-device or missing perms); resolve
			// the target fully inside the root so a symlink cannot make us
			// copy a host file into the store
			real, rerr := ResolveAll(x.Root, trel)
			if rerr != nil {
				return fmt.Errorf("hardlink %s -> %s: %w", rel, trel, rerr)
			}
			if fi, err := os.Lstat(real); err != nil || !fi.Mode().IsRegular() {
				return fmt.Errorf("hardlink %s -> %s: target is not a regular file", rel, trel)
			}
			if err := copyFile(real, d); err != nil {
				return fmt.Errorf("hardlink %s -> %s: %w", rel, trel, err)
			}
		}
		x.Entries = append(x.Entries, Entry{rel, KFile})
	default: // devices, fifos: cannot be created rootless
		x.Skipped = append(x.Skipped, rel)
	}
	return nil
}

func copyFile(src, dst string) error {
	// a new file, not a write into the old one: the old one may be a hard
	// link shared with another store (lpm dedupe)
	if fi, err := os.Lstat(dst); err == nil && !fi.IsDir() {
		os.Remove(dst)
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode().Perm()|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// MoveFile moves the file src to dst like rename(2), also when dst is on
// another filesystem or another btrfs subvolume (a store root is one): there
// the data is cloned (a reflink: nothing is copied) where the filesystem can,
// else copied, keeping mode, owner (as root) and times, and src is removed.
func MoveFile(src, dst string) error {
	rerr := os.Rename(src, dst)
	if rerr == nil {
		return nil
	}
	fi, err := os.Lstat(src)
	if err != nil || !fi.Mode().IsRegular() {
		return rerr
	}
	if cur, err := os.Lstat(dst); err == nil && !cur.IsDir() {
		os.Remove(dst) // a new file: the old one may be a hard link shared with another store
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if unix.IoctlFileClone(int(out.Fd()), int(in.Fd())) != nil {
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			os.Remove(dst)
			return err
		}
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		if os.Geteuid() == 0 {
			os.Lchown(dst, int(st.Uid), int(st.Gid)) // before chmod: chown clears set-id bits
		}
		os.Chtimes(dst, time.Unix(st.Atim.Unix()), time.Unix(st.Mtim.Unix()))
	}
	if err := os.Chmod(dst, fi.Mode()&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky)); err != nil {
		return err
	}
	return os.Remove(src)
}

// Tar extracts a (possibly compressed) tar stream. skip returns true for
// member names that must not be written (metadata files).
func (x *Extractor) Tar(r io.Reader, skip func(name string) bool) error {
	dr, err := Decompress(r)
	if err != nil {
		return err
	}
	defer dr.Close()
	tr := tar.NewReader(dr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if skip != nil && skip(h.Name) {
			continue
		}
		if h.Typeflag == tar.TypeXGlobalHeader || h.Typeflag == tar.TypeXHeader {
			continue
		}
		if x.Capture != nil && h.Typeflag == tar.TypeReg && x.Capture(Clean(h.Name)) {
			b, err := io.ReadAll(tr)
			if err != nil {
				return err
			}
			if x.Captured == nil {
				x.Captured = map[string][]byte{}
			}
			x.Captured[Clean(h.Name)] = b
			continue
		}
		if err := x.Add(h.Name, h.FileInfo().Mode(), h.Typeflag, h.Linkname, tr); err != nil {
			return fmt.Errorf("%s: %w", h.Name, err)
		}
		if x.KeepTimes && h.Typeflag == tar.TypeReg {
			x.SetTime(h.Name, h.ModTime)
		}
	}
}

// SetTime sets the modification time of an extracted regular file (the path
// is resolved inside Root, as Add does).
func (x *Extractor) SetTime(name string, t time.Time) {
	rel := Clean(name)
	if x.Map != nil && rel != "" {
		rel = x.Map(rel)
	}
	if rel == "" || t.IsZero() {
		return
	}
	if p, err := Resolve(x.Root, rel); err == nil {
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
			os.Chtimes(p, t, t)
		}
	}
}

// ReadTarFiles returns the contents of the named members (exact names after
// stripping "./") from a possibly compressed tar stream.
func ReadTarFiles(r io.Reader, want func(name string) bool) (map[string][]byte, error) {
	dr, err := Decompress(r)
	if err != nil {
		return nil, err
	}
	defer dr.Close()
	out := map[string][]byte{}
	tr := tar.NewReader(dr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		n := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag == tar.TypeReg && want(n) {
			b, err := io.ReadAll(tr)
			if err != nil {
				return out, err
			}
			out[n] = b
		}
	}
}

// CpioMode converts a cpio mode to a tar typeflag and fs.FileMode.
func CpioMode(m uint32) (byte, fs.FileMode) {
	perm := fs.FileMode(m & 0o7777)
	switch m & 0o170000 {
	case 0o040000:
		return tar.TypeDir, perm
	case 0o120000:
		return tar.TypeSymlink, perm
	case 0o100000:
		return tar.TypeReg, perm
	}
	return tar.TypeChar, perm
}

// ResolveAll is Resolve followed by resolving the final component too, so the
// result is a non-symlink host path inside root (if the target exists).
func ResolveAll(root, rel string) (string, error) {
	p, err := Resolve(root, rel)
	if err != nil {
		return "", err
	}
	for i := 0; i < 40; i++ {
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			return p, nil
		}
		tgt, err := os.Readlink(p)
		if err != nil {
			return "", err
		}
		var next string
		if strings.HasPrefix(tgt, "/") {
			next = tgt
		} else {
			dir, _ := filepath.Rel(root, filepath.Dir(p))
			next = path.Join("/", dir, tgt)
		}
		p, err = Resolve(root, strings.TrimPrefix(path.Clean(next), "/"))
		if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("too many symlinks resolving %s", rel)
}

// Place moves an entry already extracted under staging into x.Root,
// applying the same rules as Add (root-confined resolution, usr-merge
// symlinks kept, replacing what is there). Regular files are renamed, so
// hard links made in the staging tree survive.
func (x *Extractor) Place(staging string, e Entry) error {
	rel := e.Path
	if !x.rootOK {
		if err := os.MkdirAll(x.Root, 0o755); err != nil {
			return err
		}
		x.rootOK = true
	}
	pdir, base := parent(rel), rel[strings.LastIndexByte(rel, '/')+1:]
	cacheable := !strings.Contains(rel, "..") && base != "" && base != "."
	if staging != x.stageRoot {
		x.stageDirs, x.stageRoot = nil, staging
	}
	var src string
	if sd, ok := x.stageDirs[pdir]; ok && cacheable {
		src = sd + "/" + base
	} else {
		var err error
		if src, err = Resolve(staging, rel); err != nil {
			return err
		}
		if cacheable {
			if x.stageDirs == nil {
				x.stageDirs = map[string]string{}
			}
			x.stageDirs[pdir] = filepath.Dir(src)
		}
	}
	fi, err := os.Lstat(src)
	if err != nil {
		if e.Kind == KDir { // implicit directory already moved with a parent
			return x.mkdirAll(rel)
		}
		return err
	}
	d, err := x.target(rel)
	if err != nil {
		return err
	}
	switch {
	case fi.IsDir():
		cur, err := os.Lstat(d)
		if err == nil && cur.Mode()&os.ModeSymlink != 0 {
			x.Entries = append(x.Entries, Entry{rel, KDir})
			return nil
		}
		if err == nil && !cur.IsDir() {
			x.replacing(cur)
			os.Remove(d)
		}
		perm := fi.Mode().Perm() | (fi.Mode() & fs.ModeSticky) | 0o700
		if err := os.Mkdir(d, perm); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		os.Chmod(d, perm)
		x.Entries = append(x.Entries, Entry{rel, KDir})
	case fi.Mode()&os.ModeSymlink != 0:
		t, err := os.Readlink(src)
		if err != nil {
			return err
		}
		if cur, err := os.Lstat(d); err == nil {
			x.replacing(cur)
			if cur.IsDir() && cur.Mode()&os.ModeSymlink == 0 {
				if err := os.Remove(d); err != nil {
					x.Skipped = append(x.Skipped, rel)
					return nil
				}
			} else {
				os.Remove(d)
			}
		}
		if err := os.Symlink(t, d); err != nil {
			return err
		}
		x.Entries = append(x.Entries, Entry{rel, KLink})
	default:
		if cur, err := os.Lstat(d); err == nil {
			if x.NoOverwrite {
				x.Skipped = append(x.Skipped, rel)
				return nil
			}
			if cur.IsDir() {
				return fmt.Errorf("%s: is a directory", rel)
			}
		}
		if err := MoveFile(src, d); err != nil {
			return err
		}
		x.Entries = append(x.Entries, Entry{rel, KFile})
	}
	return nil
}
