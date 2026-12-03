package store

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/getod/internal/archive"
)

// Issue kinds reported by Verify.
const (
	IssueMissing  = "missing"
	IssueNotDir   = "not a directory"
	IssueIsDir    = "is a directory"
	IssueDangling = "dangling symlink"
)

// Issue is one discrepancy between a package's recorded files and the store.
type Issue struct {
	Package string `json:"package"`
	Path    string `json:"path"` // store-relative
	Kind    string `json:"kind"`
}

// Serious reports whether the issue means the package is damaged (dangling
// symlinks are often harmless: optional targets from other packages).
func (i Issue) Serious() bool { return i.Kind != IssueDangling }

// VerifyResult summarises a verification run.
type VerifyResult struct {
	Packages int
	Files    int // files and directories checked
	Issues   []Issue
}

// runtime mounts: symlinks into them dangle in the store but work in a sandbox
var mountedDirs = []string{"proc", "dev", "sys", "run", "tmp"}

// Verify checks that every recorded file and directory of the named
// packages (all when names is empty) exists in the store root with the
// right type. Paths are resolved like the extractor does, so usr-merge
// symlinks count. Unknown names are ignored.
func (s *Store) Verify(names []string) (*VerifyResult, error) {
	if err := s.LoadDetails(); err != nil {
		return nil, err
	}
	if len(names) == 0 {
		names = s.Names()
	}
	res := &VerifyResult{}
	for _, n := range names {
		inst := s.State.Packages[n]
		if inst == nil {
			continue
		}
		res.Packages++
		for _, d := range inst.Dirs {
			res.Files++
			p, err := archive.Resolve(s.Root, d)
			if err != nil {
				res.Issues = append(res.Issues, Issue{n, d, IssueMissing})
				continue
			}
			fi, err := os.Stat(p) // a symlink to a directory is fine (usr-merge)
			switch {
			case err != nil:
				res.Issues = append(res.Issues, Issue{n, d, IssueMissing})
			case !fi.IsDir():
				res.Issues = append(res.Issues, Issue{n, d, IssueNotDir})
			}
		}
		for _, f := range inst.Files {
			res.Files++
			p, err := archive.Resolve(s.Root, f)
			if err != nil {
				res.Issues = append(res.Issues, Issue{n, f, IssueMissing})
				continue
			}
			fi, err := os.Lstat(p)
			switch {
			case err != nil:
				res.Issues = append(res.Issues, Issue{n, f, IssueMissing})
			case fi.IsDir():
				res.Issues = append(res.Issues, Issue{n, f, IssueIsDir})
			case fi.Mode()&os.ModeSymlink != 0:
				if s.dangling(f) {
					res.Issues = append(res.Issues, Issue{n, f, IssueDangling})
				}
			}
		}
	}
	sort.SliceStable(res.Issues, func(i, j int) bool {
		if res.Issues[i].Package != res.Issues[j].Package {
			return res.Issues[i].Package < res.Issues[j].Package
		}
		return res.Issues[i].Path < res.Issues[j].Path
	})
	return res, nil
}

// dangling reports whether the symlink rel points to nothing inside the
// store (targets in runtime mounts such as /proc are not judged).
func (s *Store) dangling(rel string) bool {
	p, err := archive.ResolveAll(s.Root, rel)
	if err != nil {
		return true
	}
	if _, err := os.Lstat(p); err == nil {
		return false
	}
	in, err := filepath.Rel(s.Root, p)
	if err != nil {
		return true
	}
	first, _, _ := strings.Cut(filepath.ToSlash(in), "/")
	for _, m := range mountedDirs {
		if first == m {
			return false
		}
	}
	return true
}
