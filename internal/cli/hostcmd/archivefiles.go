package hostcmd

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/IgorCielniak/lpm/internal/archive"
)

// sysFile is a file of the system, found by its name.
type sysFile struct {
	path string // system path
	size int64
}

// byName indexes the files of /usr and /etc by their base name (once).
func (x *sysIndex) byName() map[string][]sysFile {
	if x.names != nil {
		return x.names
	}
	x.names = map[string][]sysFile{}
	for _, top := range []string{"/usr", "/etc"} {
		filepath.WalkDir(filepath.Join(x.root, top), func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(x.root, p)
			sys := filepath.Join("/", rel)
			if d.IsDir() {
				if sys == "/usr/local" || sys == "/usr/src" {
					return filepath.SkipDir // lpm opt's links; sources
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return nil
			}
			x.names[d.Name()] = append(x.names[d.Name()], sysFile{sys, fi.Size()})
			return nil
		})
	}
	return x.names
}

// genericNameRE: names many packages have (licenses, build files, notes,
// the autotools helpers and macros every tarball carries a copy of, which
// automake installs): a file of an archive is matched by one of them only
// with more of its path.
var genericNameRE = regexp.MustCompile(`(?i)^(copying|license|licence|readme|authors|news|changelog|changes|install|thanks|todo|makefile|configure|meson\.build|cmakelists\.txt|` +
	`compile|config\.guess|config\.sub|depcomp|missing|mkinstalldirs|ltmain\.sh|test-driver|ar-lib|py-compile|ylwrap|texinfo\.tex|mdate-sh|.*\.m4)([._-].*)?$`)

// vendoredRE: directories of an archive that hold another project's copies
// (iproute2's include/uapi and mesa's include/drm-uapi have the kernel's
// headers, identical to the installed Linux API headers) or test data
// (libxkbcommon's test/data: xkeyboard-config's files): never this
// package's files.
var vendoredRE = regexp.MustCompile(`(^|/)([^/]*uapi|third[_-]party|3rdparty|vendor|vendored|bundled|tests?|testdata|test-data)/`)

// archiveMatch is an archive's file found on the system.
type archiveMatch struct {
	member, path string
	changed      int // lines the install changed (a version stamped in); 0: the same content
}

// archiveFiles finds the files of a (compressed) tar archive on the system:
// a system file with the same name and content, and with the longest tail
// of the member's path in common (man1/intro.1 is
// /usr/share/man/man1/intro.1). Failing that, one with at least two path
// components in common and the same lines but up to three (what an install
// stamps in: man-pages turns "(unreleased)" into its version). A member
// that more than one system file matches as well is left out, and so is
// one with a generic name (COPYING, README…) matched on its name alone.
// total is the archive's regular files.
func (x *sysIndex) archiveFiles(file string) (matches []archiveMatch, total int, err error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	dr, err := archive.Decompress(f)
	if err != nil {
		return nil, 0, err
	}
	defer dr.Close()
	names := x.byName()
	tr := tar.NewReader(dr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		total++
		member := archive.Clean(h.Name)
		if vendoredRE.MatchString(member) {
			continue
		}
		cands := names[path.Base(member)]
		if len(cands) == 0 {
			continue
		}
		const fuzzyMax = 1 << 20 // members compared line by line: up to 1 MiB
		var body []byte
		hh := sha256.New()
		if h.Size <= fuzzyMax {
			if body, err = io.ReadAll(tr); err != nil {
				return nil, 0, err
			}
			hh.Write(body)
		} else if _, err := io.Copy(hh, tr); err != nil {
			return nil, 0, err
		}
		sum := hex.EncodeToString(hh.Sum(nil))
		best, bestLen, tie := "", 0, false
		for _, c := range cands {
			if c.size != h.Size {
				continue
			}
			if s, err := fileHash(filepath.Join(x.root, c.path), sha256.New()); err != nil || s != sum {
				continue
			}
			switch n := commonTail(member, c.path); {
			case n > bestLen:
				best, bestLen, tie = c.path, n, false
			case n == bestLen:
				tie = true
			}
		}
		generic := genericNameRE.MatchString(path.Base(member))
		if best != "" {
			if !tie && !(bestLen < 2 && generic) {
				matches = append(matches, archiveMatch{member, best, 0})
			}
			continue
		}
		if body == nil {
			continue
		}
		// a version stamped in at install: the same lines but a few
		bestChanged := 0
		for _, c := range cands {
			n := commonTail(member, c.path)
			if n < 2 || c.size > fuzzyMax || abs64(c.size-h.Size) > 512 {
				continue
			}
			sys, err := os.ReadFile(filepath.Join(x.root, c.path))
			if err != nil {
				continue
			}
			changed := changedLines(body, sys)
			if changed < 0 || changed > 3 {
				continue
			}
			switch {
			case n > bestLen:
				best, bestLen, bestChanged, tie = c.path, n, changed, false
			case n == bestLen:
				tie = true
			}
		}
		if best != "" && !tie {
			matches = append(matches, archiveMatch{member, best, bestChanged})
		}
	}
	return matches, total, nil
}

// changedLines counts the lines two texts with as many lines differ in;
// -1 when they have not as many.
func changedLines(a, b []byte) int {
	la, lb := strings.Split(string(a), "\n"), strings.Split(string(b), "\n")
	if len(la) != len(lb) {
		return -1
	}
	n := 0
	for i := range la {
		if la[i] != lb[i] {
			n++
		}
	}
	return n
}

func abs64(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

// commonTail counts the path components two paths end with in common.
func commonTail(a, b string) int {
	as, bs := strings.Split(strings.Trim(a, "/"), "/"), strings.Split(strings.Trim(b, "/"), "/")
	n := 0
	for n < len(as) && n < len(bs) && as[len(as)-1-n] == bs[len(bs)-1-n] {
		n++
	}
	return n
}

// archiveSums returns the sha256 of each regular file of a (compressed) tar
// archive.
func archiveSums(file string) (map[string]bool, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dr, err := archive.Decompress(f)
	if err != nil {
		return nil, err
	}
	defer dr.Close()
	sums := map[string]bool{}
	tr := tar.NewReader(dr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return sums, nil
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		hh := sha256.New()
		if _, err := io.Copy(hh, tr); err != nil {
			return nil, err
		}
		sums[hex.EncodeToString(hh.Sum(nil))] = true
	}
}
