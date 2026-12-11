package kernel

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Record is what lpm remembers about a kernel it built and installed.
type Record struct {
	Release      string    `json:"release"`
	Version      string    `json:"version"`
	LocalVersion string    `json:"localversion"`
	Track        string    `json:"track,omitempty"` // stable | longterm | mainline, when installed by track
	ConfigSource string    `json:"config_source"`   // the base configuration (file it was read from)
	Fragments    []string  `json:"fragments,omitempty"`
	LLVM         bool      `json:"llvm,omitempty"`
	MakeArgs     []string  `json:"make_args,omitempty"`
	SourceTree   string    `json:"source_tree"`
	BuildDir     string    `json:"build_dir"`
	Tarball      string    `json:"tarball"`
	SHA256       string    `json:"sha256,omitempty"`
	Verified     string    `json:"verified"` // signature | sha256 | none
	BuiltAs      string    `json:"built_as,omitempty"`
	Installed    time.Time `json:"installed"`
	Entry        string    `json:"grub_entry,omitempty"` // its menu entry in lpm's GRUB file
}

// State is the list of lpm's kernels.
type State struct {
	Kernels []Record `json:"kernels"`
}

// LoadState reads the state file; a missing one is empty.
func LoadState(path string) (*State, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &State{}, nil
	}
	if err != nil {
		return nil, err
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &s, nil
}

// Save writes the state file atomically.
func (s *State) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	s.sort()
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// sort orders the records newest version first.
func (s *State) sort() {
	sort.SliceStable(s.Kernels, func(i, j int) bool {
		a, b := s.Kernels[i], s.Kernels[j]
		if c := CompareVersions(a.Version, b.Version); c != 0 {
			return c > 0
		}
		if !a.Installed.Equal(b.Installed) {
			return a.Installed.After(b.Installed)
		}
		return a.Release < b.Release
	})
}

// Find returns the record of a release.
func (s *State) Find(rel string) *Record {
	for i := range s.Kernels {
		if s.Kernels[i].Release == rel {
			return &s.Kernels[i]
		}
	}
	return nil
}

// Put adds or replaces a record.
func (s *State) Put(r Record) {
	if old := s.Find(r.Release); old != nil {
		*old = r
	} else {
		s.Kernels = append(s.Kernels, r)
	}
	s.sort()
}

// Remove drops a record.
func (s *State) Remove(rel string) {
	out := s.Kernels[:0]
	for _, r := range s.Kernels {
		if r.Release != rel {
			out = append(out, r)
		}
	}
	s.Kernels = out
}

// Entries are the menu entries of lpm's GRUB file, newest first.
func (s *State) Entries() []string {
	s.sort()
	var out []string
	for _, r := range s.Kernels {
		if r.Entry != "" {
			out = append(out, r.Entry)
		}
	}
	return out
}

// Newest returns the newest record of each local version (what upgrade
// rebuilds), in state order.
func (s *State) Newest() []Record {
	s.sort()
	seen := map[string]bool{}
	var out []Record
	for _, r := range s.Kernels {
		if !seen[r.LocalVersion] {
			seen[r.LocalVersion] = true
			out = append(out, r)
		}
	}
	return out
}
