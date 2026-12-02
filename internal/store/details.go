package store

import (
	"bufio"
	"encoding/gob"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/db"
)

// details are the bulky parts of installed packages, kept out of state.json
// so that opening a store (search, list, run) stays cheap.
type details struct {
	Files   []string
	Dirs    []string
	Scripts []backend.Script
}

func (s *Store) detailsPath() string { return filepath.Join(s.Dir, "details.gob") }

// NeedsMigration reports whether state.json still carries the file lists
// (written by an older lpm); Save moves them to details.gob.
func (s *Store) NeedsMigration() bool { return s.detailsDirty }

// LoadDetails reads file lists and scripts (once).
func (s *Store) LoadDetails() error {
	if s.detailsLoaded {
		return nil
	}
	f, err := os.Open(s.detailsPath())
	if errors.Is(err, os.ErrNotExist) {
		s.detailsLoaded = true
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	var m map[string]details
	if err := gob.NewDecoder(bufio.NewReaderSize(f, 1<<20)).Decode(&m); err != nil {
		return err
	}
	for name, d := range m {
		if i := s.State.Packages[name]; i != nil {
			i.Files, i.Dirs, i.Scripts = d.Files, d.Dirs, d.Scripts
		}
	}
	s.detailsLoaded = true
	return nil
}

func (s *Store) saveDetails() error {
	m := make(map[string]details, len(s.State.Packages))
	for n, i := range s.State.Packages {
		m[n] = details{Files: i.Files, Dirs: i.Dirs, Scripts: i.Scripts}
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	tmp := s.detailsPath() + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(f, 1<<20)
	if err := gob.NewEncoder(w).Encode(m); err != nil {
		f.Close()
		return err
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	s.detailsDirty = false
	return os.Rename(tmp, s.detailsPath())
}

// lightState is State without file lists, scripts or repository file lists.
func (s *Store) lightState() *State {
	l := *s.State
	l.Packages = make(map[string]*Installed, len(s.State.Packages))
	for n, i := range s.State.Packages {
		c := *i
		c.Files, c.Dirs, c.Scripts = nil, nil, nil
		if c.Pkg != nil && c.Pkg.Files != nil {
			p := *c.Pkg
			p.Files = nil
			c.Pkg = &p
		}
		l.Packages[n] = &c
	}
	return &l
}

func (s *Store) saveInstalledTSV() error {
	names := make([]string, 0, len(s.State.Packages))
	for n := range s.State.Packages {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		i := s.State.Packages[n]
		flag := "d"
		if i.Explicit {
			flag = "e"
		}
		b.WriteString(n + "\t" + i.Pkg.Version + "\t" + flag + "\n")
	}
	return db.WriteFileAtomic(filepath.Join(s.Dir, "installed.tsv"), []byte(b.String()))
}

// InstalledVersions returns name -> version for a store without opening it
// (nil if the store does not exist).
func InstalledVersions(p config.Paths, src string) map[string]string {
	dir := p.StoreDir(src)
	b, err := os.ReadFile(filepath.Join(dir, "installed.tsv"))
	if err != nil {
		if _, serr := os.Stat(filepath.Join(dir, "state.json")); serr != nil {
			return nil
		}
		// older store: derive from state.json once
		st := &State{}
		if db.Load(filepath.Join(dir, "state.json"), st) != nil {
			return nil
		}
		m := map[string]string{}
		for n, i := range st.Packages {
			m[n] = i.Pkg.Version
		}
		return m
	}
	m := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.SplitN(line, "\t", 3)
		if len(f) >= 2 {
			m[f[0]] = f[1]
		}
	}
	return m
}
