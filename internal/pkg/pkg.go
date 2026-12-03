// Package pkg is the ecosystem-neutral package model shared by all backends.
package pkg

import (
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/IgorCielniak/getod/internal/version"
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
	Name          string               `json:",omitempty"`
	Version       string               `json:",omitempty"`
	Arch          string               `json:",omitempty"`
	Source        string               `json:",omitempty"` // getod source name
	Repo          string               `json:",omitempty"` // component / repo inside the source
	Description   string               `json:",omitempty"`
	URL           string               `json:",omitempty"`
	License       string               `json:",omitempty"`
	Maintainer    string               `json:",omitempty"`
	Section       string               `json:",omitempty"`
	Groups        []string             `json:",omitempty"`
	Size          int64                `json:",omitempty"` // download size
	InstalledSize int64                `json:",omitempty"`
	Filename      string               `json:",omitempty"` // path relative to the repo base URL
	BaseURL       string               `json:",omitempty"` // repo base URL the Filename is relative to
	Checksum      string               `json:",omitempty"` // "sha256:<hex>" (or sha1/md5/sha512)
	Depends       []Dep                `json:",omitempty"`
	Provides      []version.Constraint `json:",omitempty"`
	Conflicts     []version.Constraint `json:",omitempty"`
	Replaces      []version.Constraint `json:",omitempty"`
	Files         []string             `json:",omitempty"` // optional file list (for routing / owns)
	Essential     bool                 `json:",omitempty"`
	Priority      string               `json:",omitempty"`
	Origin        string               `json:",omitempty"` // source package name
	MultiArch     string               `json:",omitempty"` // deb Multi-Arch field
	Signature     string               `json:",omitempty"` // detached package signature from the index (pacman %PGPSIG%, base64)
}

// ProvideKeys returns every name p provides besides its own: explicit
// provides plus absolute file paths (rpm file dependencies like /bin/sh).
func (p *Package) ProvideKeys() []string {
	keys := make([]string, 0, len(p.Provides))
	for _, pr := range p.Provides {
		keys = append(keys, pr.Name)
	}
	for _, f := range p.Files {
		if strings.HasPrefix(f, "/") {
			keys = append(keys, f)
		}
	}
	return keys
}

// ProvidesFile reports whether p ships the absolute path f.
func (p *Package) ProvidesFile(f string) bool {
	for _, x := range p.Files {
		if x == f {
			return true
		}
	}
	return false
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

	view     *lixView // set when loaded from a .lix file (lazy)
	lazyMu   sync.Mutex
	lazyName map[string][]*Package
	lazyProv map[string][]*Package
}

// Build creates lookup tables. Call after loading or modifying Packages.
func (ix *Index) Build() {
	if ix.view != nil {
		return // lazily indexed: lookups go to the mapped file
	}
	ix.byName = make(map[string][]*Package, len(ix.Packages))
	ix.byProvide = make(map[string][]*Package)
	for _, p := range ix.Packages {
		ix.byName[p.Name] = append(ix.byName[p.Name], p)
		for _, k := range p.ProvideKeys() {
			ix.byProvide[k] = append(ix.byProvide[k], p)
		}
	}
	s := version.ForBackend(ix.Backend)
	for _, l := range ix.byName {
		sort.SliceStable(l, func(i, j int) bool { return s.Compare(l[i].Version, l[j].Version) > 0 })
	}
}

// Lookup returns packages named exactly name, newest first.
func (ix *Index) Lookup(name string) []*Package {
	if ix.view != nil {
		ix.lazyMu.Lock()
		defer ix.lazyMu.Unlock()
		if l, ok := ix.lazyName[name]; ok {
			return l
		}
		if ix.lazyName == nil {
			ix.lazyName = map[string][]*Package{}
		}
		l := ix.view.lookup(name)
		ix.lazyName[name] = l
		return l
	}
	if ix.byName == nil {
		ix.Build()
	}
	return ix.byName[name]
}

// Providers returns packages that provide name (not counting real names).
func (ix *Index) Providers(name string) []*Package {
	if ix.view != nil {
		ix.lazyMu.Lock()
		defer ix.lazyMu.Unlock()
		if l, ok := ix.lazyProv[name]; ok {
			return l
		}
		if ix.lazyProv == nil {
			ix.lazyProv = map[string][]*Package{}
		}
		l := ix.view.providers(name)
		ix.lazyProv[name] = l
		return l
	}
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
		return nil, fmt.Errorf("corrupt index %s: %w (run getod update)", path, err)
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

// Summary is the light-weight per-source index used by search and lookups.
type Summary struct {
	Source  string
	Total   int            // number of packages (all versions)
	Entries []SummaryEntry // newest version of each name, sorted by name
}

// SummaryEntry describes one package name.
type SummaryEntry struct {
	Name, Version, Description string
}

// Summarize builds a Summary from a full index.
func (ix *Index) Summarize() *Summary {
	if ix.byName == nil {
		ix.Build()
	}
	sm := &Summary{Source: ix.Source, Total: ix.Len()}
	for name, l := range ix.byName {
		sm.Entries = append(sm.Entries, SummaryEntry{Name: name, Version: l[0].Version, Description: l[0].Description})
	}
	sort.Slice(sm.Entries, func(i, j int) bool { return sm.Entries[i].Name < sm.Entries[j].Name })
	return sm
}

// Has reports whether the summary lists name.
func (sm *Summary) Has(name string) bool {
	i := sort.Search(len(sm.Entries), func(i int) bool { return sm.Entries[i].Name >= name })
	return i < len(sm.Entries) && sm.Entries[i].Name == name
}

// SaveGob writes v as gob atomically.
func SaveGob(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if err := gob.NewEncoder(f).Encode(v); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadSummary reads a summary file.
func LoadSummary(path string) (*Summary, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var sm Summary
	if err := gob.NewDecoder(f).Decode(&sm); err != nil {
		return nil, err
	}
	return &sm, nil
}
