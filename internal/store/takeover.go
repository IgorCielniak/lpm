package store

import (
	"os"
	"path/filepath"
	"sort"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/backend"
)

// release notes that path, which the current transaction removed, had been
// taken over from prev ("" = it was never taken over).
func (s *Store) release(path, prev string) {
	if prev == "" {
		return
	}
	if s.released == nil {
		s.released = map[string]string{}
	}
	s.released[path] = prev
}

// giveBack returns files released in this transaction to the packages they
// were taken over from: each previous owner that is still installed (and
// whose file nobody else has claimed meanwhile) gets its own version of the
// file, extracted from its cached package. Only those files are touched, so
// other takeovers from the same package stay in place.
func (s *Store) giveBack() {
	if len(s.released) == 0 {
		return
	}
	owners := s.owners()
	byOwner := map[string][]string{}
	for path, prev := range s.released {
		if s.State.Packages[prev] == nil || owners[path] != "" {
			continue
		}
		byOwner[prev] = append(byOwner[prev], path)
	}
	s.released = nil
	names := make([]string, 0, len(byOwner))
	for n := range byOwner {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		paths := byOwner[n]
		sort.Strings(paths)
		if err := s.restoreFiles(s.State.Packages[n], paths); err != nil {
			s.Env.Warnf("%s: %s lost %d file(s) another package had taken over (%v); `lpm reinstall %s:%s` restores them",
				s.Src.Name, n, len(paths), err, s.Src.Name, n)
			continue
		}
		s.Env.Logf("%s: gave %d file(s) back to %s", s.Src.Name, len(paths), n)
	}
}

// restoreFiles extracts inst's cached package into a scratch tree and moves
// paths from it into the root.
func (s *Store) restoreFiles(inst *Installed, paths []string) error {
	file := backend.CacheFile(s.Env.Paths, s.Src.Name, inst.Pkg)
	if _, err := os.Stat(file); err != nil {
		return errNotCached
	}
	tmp, err := os.MkdirTemp(s.Dir, "giveback-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	ex, err := s.B.Extract(s.Env, s.Src, inst.Pkg, file, tmp)
	if err != nil {
		return err
	}
	shipped := map[string]bool{}
	for _, e := range ex.Entries {
		if e.Kind != archive.KDir {
			shipped[e.Path] = true
		}
	}
	for _, p := range paths {
		if !shipped[p] {
			continue // a newer version of it no longer ships the file
		}
		dst, err := archive.Resolve(s.Root, p)
		if err != nil {
			return err
		}
		os.MkdirAll(filepath.Dir(dst), 0o755)
		os.Remove(dst)
		if err := os.Rename(filepath.Join(tmp, p), dst); err != nil {
			return err
		}
		inst.Files = append(inst.Files, p)
	}
	return nil
}

type cacheError string

func (e cacheError) Error() string { return string(e) }

const errNotCached = cacheError("its package is no longer in the cache")
