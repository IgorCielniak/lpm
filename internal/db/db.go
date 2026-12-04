// Package db persists lpm state as JSON with atomic writes and a global lock.
package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

// NativeRecord is a package lpm installed through the host package manager.
type NativeRecord struct {
	Name      string    `json:"name"`
	Manager   string    `json:"manager"`
	Requested string    `json:"requested,omitempty"` // what the user asked for, if mapped
	Time      time.Time `json:"time"`
	// Build is set for packages lpm built from source and installed natively
	// (lpm build --native), so upgrades can rebuild them.
	Build *NativeBuild `json:"build,omitempty"`
}

// NativeBuild records where a natively installed source build came from.
type NativeBuild struct {
	Origin  string `json:"origin"`  // github:owner/repo, codeberg:…, …
	Ref     string `json:"ref"`     // tag or branch@sha it was built from
	Version string `json:"version"` // the package version installed
	Store   string `json:"store"`   // build store (matches the host)
}

// Shim is an exported command.
type Shim struct {
	Name    string `json:"name"`
	Source  string `json:"source"`         // store name, or "program" for host programs
	Package string `json:"package"`        // package / program key
	Target  string `json:"target"`         // command inside the store
	Path    string `json:"path,omitempty"` // host executable (programs): run directly, no store
	Mode    string `json:"mode,omitempty"` // shim | symlink | alias ("" = shim)
}

// Program is software lpm installed outside the stores: a prebuilt release
// binary that runs directly on the host.
type Program struct {
	Key       string            `json:"key"`     // github:owner/repo
	Version   string            `json:"version"` // release tag or commit
	Dir       string            `json:"dir"`     // installation directory
	Commands  map[string]string `json:"commands"`
	Asset     string            `json:"asset,omitempty"`
	Installed time.Time         `json:"installed"`
	Kind      string            `json:"kind,omitempty"`   // "" (release binary), "appimage", "flatpak"
	Origin    string            `json:"origin,omitempty"` // appimage: github:owner/repo it updates from; flatpak: remote
}

// AURRecord remembers a package lpm built from the AUR into a store, so
// upgrades can check the AUR for it.
type AURRecord struct {
	Store   string    `json:"store"`
	Base    string    `json:"base"`
	Version string    `json:"version"`
	Built   time.Time `json:"built"`
}

// Global is the cross-store database.
type Global struct {
	Native   map[string]*NativeRecord `json:"native"`
	Shims    map[string]*Shim         `json:"shims"`
	Desktop  map[string]string        `json:"desktop"`       // exported file -> source:package
	Icons    map[string]string        `json:"icons"`         // exported icon path -> source:package
	Programs map[string]*Program      `json:"programs"`      // host programs by key
	AUR      map[string]*AURRecord    `json:"aur,omitempty"` // packages built from the AUR, by name
	Holds    map[string]string        `json:"holds"`         // source:package -> held version
}

// Load reads a JSON file into v; a missing file leaves v unchanged.
func Load(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// Save writes v as indented JSON atomically.
func Save(path string, v any) error { return save(path, v, true) }

// SaveCompact writes v as compact JSON atomically (large machine-read files).
func SaveCompact(path string, v any) error { return save(path, v, false) }

func save(path string, v any, indent bool) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var b []byte
	var err error
	if indent {
		b, err = json.MarshalIndent(v, "", "  ")
	} else {
		b, err = json.Marshal(v)
	}
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp%d", path, os.Getpid())
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadGlobal reads the global DB.
func LoadGlobal(path string) (*Global, error) {
	g := &Global{}
	if err := Load(path, g); err != nil {
		return nil, err
	}
	if g.Native == nil {
		g.Native = map[string]*NativeRecord{}
	}
	if g.Shims == nil {
		g.Shims = map[string]*Shim{}
	}
	if g.Desktop == nil {
		g.Desktop = map[string]string{}
	}
	if g.Icons == nil {
		g.Icons = map[string]string{}
	}
	if g.Programs == nil {
		g.Programs = map[string]*Program{}
	}
	if g.Holds == nil {
		g.Holds = map[string]string{}
	}
	if g.AUR == nil {
		g.AUR = map[string]*AURRecord{}
	}
	return g, nil
}

// SortedNative lists native records by name.
func (g *Global) SortedNative() []*NativeRecord {
	var out []*NativeRecord
	for _, r := range g.Native {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Lock is an exclusive advisory lock on a file.
type Lock struct{ f *os.File }

// Acquire takes the lock, waiting up to timeout.
func Acquire(path string, timeout time.Duration) (*Lock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			f.Truncate(0)
			fmt.Fprintf(f, "%d\n", os.Getpid())
			return &Lock{f: f}, nil
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("another lpm process holds %s", path)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// Release frees the lock.
func (l *Lock) Release() {
	if l != nil && l.f != nil {
		syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
		l.f.Close()
	}
}

// WriteFileAtomic writes data to path via a temporary file and rename.
func WriteFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp%d", path, os.Getpid())
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
