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
}

// Shim is an exported command.
type Shim struct {
	Name    string `json:"name"`
	Source  string `json:"source"`
	Package string `json:"package"`
	Target  string `json:"target"` // command inside the store
}

// Global is the cross-store database.
type Global struct {
	Native  map[string]*NativeRecord `json:"native"`
	Shims   map[string]*Shim         `json:"shims"`
	Desktop map[string]string        `json:"desktop"` // exported file -> source:package
	Icons   map[string]string        `json:"icons"`   // exported icon path -> source:package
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

// Save writes v as JSON atomically.
func Save(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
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
