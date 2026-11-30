// Package pkg is the ecosystem-neutral package model shared by all backends.
package pkg

import (
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/version"
)

// Dep is a disjunction: any one alternative satisfies it.
type Dep []version.Constraint

func (d Dep) String() string {
	s := make([]string, len(d))
	for i, c := range d {
		s[i] = c.String()
	}
	return strings.Join(s, " | ")
}

// Package is one binary package from a repository.
type Package struct {
	Name          string
	Version       string
	Arch          string
	Source        string // lpm source name
	Repo          string // component / repo inside the source
	Description   string
	URL           string
	License       string
	Maintainer    string
	Section       string
	Groups        []string
	Size          int64 // download size
	InstalledSize int64
	Filename      string // path relative to the repo base URL
	BaseURL       string // repo base URL the Filename is relative to
	Checksum      string // "sha256:<hex>" (or sha1/md5/sha512)
	Depends       []Dep
	Provides      []version.Constraint
	Conflicts     []version.Constraint
	Replaces      []version.Constraint
	Files         []string // optional file list (for routing / owns)
	Essential     bool
	Priority      string
	Origin        string // source package name
	MultiArch     string // deb Multi-Arch field
}

// ID returns "source:name".
func (p *Package) ID() string { return p.Source + ":" + p.Name }

// NV returns "name-version".
func (p *Package) NV() string { return p.Name + "-" + p.Version }

func (p *Package) String() string { return fmt.Sprintf("%s:%s %s", p.Source, p.Name, p.Version) }

// Index is the parsed repository metadata of one source.
type Index struct {
	Source   string
	Backend  string
	Flavor   string
	Arch     string
	Updated  time.Time
	Packages []*Package

	byName    map[string][]*Package
	byProvide map[string][]*Package
}

// Build creates lookup tables. Call after loading or modifying Packages.
func (ix *Index) Build() {
	ix.byName = make(map[string][]*Package, len(ix.Packages))
	ix.byProvide = make(map[string][]*Package)
	for _, p := range ix.Packages {
		ix.byName[p.Name] = append(ix.byName[p.Name], p)
		for _, pr := range p.Provides {
			ix.byProvide[pr.Name] = append(ix.byProvide[pr.Name], p)
		}
	}
	s := version.ForBackend(ix.Backend)
	for _, l := range ix.byName {
		sort.SliceStable(l, func(i, j int) bool { return s.Compare(l[i].Version, l[j].Version) > 0 })
	}
}

// Lookup returns packages named exactly name, newest first.
func (ix *Index) Lookup(name string) []*Package {
	if ix.byName == nil {
		ix.Build()
	}
	return ix.byName[name]
}

// Providers returns packages that provide name (not counting real names).
func (ix *Index) Providers(name string) []*Package {
	if ix.byName == nil {
		ix.Build()
	}
	return ix.byProvide[name]
}

// Newest returns the newest package called name, or nil.
func (ix *Index) Newest(name string) *Package {
	if l := ix.Lookup(name); len(l) > 0 {
		return l[0]
	}
	return nil
}

// Save writes the index as gob.
func (ix *Index) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if err := gob.NewEncoder(f).Encode(ix); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadIndex reads a gob index.
func LoadIndex(path string) (*Index, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var ix Index
	if err := gob.NewDecoder(f).Decode(&ix); err != nil {
		return nil, fmt.Errorf("corrupt index %s: %w (run lpm update)", path, err)
	}
	ix.Build()
	return &ix, nil
}

// ParseDepList parses a deb-style comma list with | alternatives.
func ParseDepList(s string) []Dep {
	var out []Dep
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		var d Dep
		for _, alt := range strings.Split(part, "|") {
			alt = strings.TrimSpace(alt)
			if i := strings.IndexByte(alt, '['); i >= 0 { // arch restriction (source pkgs only)
				alt = strings.TrimSpace(alt[:i])
			}
			if i := strings.IndexByte(alt, '<'); i >= 0 && !strings.Contains(alt, "(") { // build profiles
				alt = strings.TrimSpace(alt[:i])
			}
			if alt != "" {
				d = append(d, version.ParseAtom(alt))
			}
		}
		if len(d) > 0 {
			out = append(out, d)
		}
	}
	return out
}

// ParseAtomList parses a comma list of atoms (Provides, Conflicts…).
func ParseAtomList(s string) []version.Constraint {
	var out []version.Constraint
	for _, d := range ParseDepList(s) {
		out = append(out, d...)
	}
	return out
}

// Single wraps a list of atoms into one-alternative deps.
func Single(cs []version.Constraint) []Dep {
	out := make([]Dep, len(cs))
	for i, c := range cs {
		out[i] = Dep{c}
	}
	return out
}
