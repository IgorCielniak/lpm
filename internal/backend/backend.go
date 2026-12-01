// Package backend defines the interface every repository format implements
// and a registry of the available backends.
package backend

import (
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/pkg"
)

// Env carries shared services.
type Env struct {
	Fetch    *fetch.Client
	Paths    config.Paths
	Parallel int
	Log      io.Writer
	Verbose  bool
	// Force makes Sync re-parse metadata even when nothing changed.
	Force       bool
	metaChanged bool
}

// ErrUnchanged is returned by Sync when no metadata changed upstream and the
// cached index is still valid.
var ErrUnchanged = errors.New("metadata unchanged")

// FetchMeta downloads repository metadata and records whether it changed.
func (e *Env) FetchMeta(ctx context.Context, urls []string, dest string, o fetch.Opts) error {
	changed, err := e.Fetch.Fetch(ctx, urls, dest, o)
	if changed {
		e.metaChanged = true
	}
	return err
}

// Unchanged reports whether all metadata fetched so far was unchanged (and
// re-parsing may be skipped).
func (e *Env) Unchanged() bool { return !e.metaChanged && !e.Force }

// Logf prints a verbose message.
func (e *Env) Logf(format string, a ...any) {
	if e.Verbose && e.Log != nil {
		fmt.Fprintf(e.Log, format+"\n", a...)
	}
}

// Warnf prints a warning.
func (e *Env) Warnf(format string, a ...any) {
	if e.Log != nil {
		fmt.Fprintf(e.Log, "warning: "+format+"\n", a...)
	}
}

// Script is a maintainer script extracted from a package.
type Script struct {
	Phase string   // pre-install, post-install, pre-upgrade, post-upgrade, pre-remove, post-remove
	Body  string   // full script text (shebang optional; /bin/sh assumed)
	Args  []string // arguments to pass
}

// Extracted is the result of unpacking a package into a root.
type Extracted struct {
	Entries   []archive.Entry
	Scripts   []Script
	Conffiles []string
	Skipped   []string
}

// Backend is a repository/package format implementation.
type Backend interface {
	Name() string
	// Sync downloads and verifies metadata and returns the parsed index.
	Sync(ctx context.Context, env *Env, src *config.Source) (*pkg.Index, error)
	// Extract unpacks a downloaded package file into root.
	Extract(env *Env, src *config.Source, p *pkg.Package, file, root string) (*Extracted, error)
	// BaseSet returns the packages needed for a minimal usable store.
	BaseSet(src *config.Source) []string
}

// PackageVerifier is implemented by backends whose packages carry their own
// signatures. It is called after download when the source's verify level is
// "strict" (repository metadata hashes are always checked).
type PackageVerifier interface {
	VerifyPackage(ctx context.Context, env *Env, src *config.Source, p *pkg.Package, file string) error
}

var registry = map[string]Backend{}

// Register adds a backend (called from init functions).
func Register(b Backend) { registry[b.Name()] = b }

// Get returns a backend by name.
func Get(name string) (Backend, error) {
	b, ok := registry[name]
	if !ok {
		return nil, fmt.Errorf("unknown backend %q", name)
	}
	return b, nil
}

// Names lists registered backends.
func Names() []string {
	var n []string
	for k := range registry {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

// IndexPath is where a source's parsed index is cached.
func IndexPath(p config.Paths, src string) string {
	return filepath.Join(p.IndexDir(), src+".gob")
}

// SummaryPath is where a source's summary index is cached.
func SummaryPath(p config.Paths, src string) string {
	return filepath.Join(p.IndexDir(), src+".sum")
}

// SaveIndex writes the full index, its summary and (unless full file lists
// are maintained for the source) the metadata-derived command index.
func SaveIndex(p config.Paths, ix *pkg.Index) error {
	if err := ix.Save(IndexPath(p, ix.Source)); err != nil {
		return err
	}
	if err := pkg.SaveGob(SummaryPath(p, ix.Source), ix.Summarize()); err != nil {
		return err
	}
	if _, ok := LoadFileLists(p, ix.Source); !ok {
		return SaveCommands(p, ix.Source, IndexCommands(ix))
	}
	return nil
}

func gobDecode(r io.Reader, v any) error { return gob.NewDecoder(r).Decode(v) }

// LoadSummary loads a source's summary, rebuilding it from the full index
// when missing.
func LoadSummary(p config.Paths, src string) (*pkg.Summary, error) {
	if sm, err := pkg.LoadSummary(SummaryPath(p, src)); err == nil {
		return sm, nil
	}
	ix, err := LoadIndex(p, src)
	if err != nil {
		return nil, err
	}
	sm := ix.Summarize()
	pkg.SaveGob(SummaryPath(p, src), sm)
	return sm, nil
}

// LoadIndex loads a cached index, or returns an error asking for update.
func LoadIndex(p config.Paths, src string) (*pkg.Index, error) {
	ix, err := pkg.LoadIndex(IndexPath(p, src))
	if os.IsNotExist(err) {
		return nil, fmt.Errorf("no index for %s; run `lpm update`", src)
	}
	return ix, err
}

// PackageURLs returns candidate download URLs for p, using mirrors.
func PackageURLs(src *config.Source, p *pkg.Package) []string {
	primary := strings.TrimRight(p.BaseURL, "/") + "/" + strings.TrimLeft(p.Filename, "/")
	urls := []string{primary}
	main := src.Expand(src.URL, p.Repo)
	for _, m := range src.Mirrors {
		alt := src.Expand(m, p.Repo)
		if strings.HasPrefix(primary, main) {
			urls = append(urls, alt+primary[len(main):])
		}
	}
	return urls
}

// CacheFile is where a downloaded package is stored.
func CacheFile(p config.Paths, src string, pk *pkg.Package) string {
	return filepath.Join(p.PkgCacheDir(), src, filepath.Base(pk.Filename))
}

// HTTPCache returns a path for a cached metadata file of a source.
func HTTPCache(p config.Paths, src string, name string) string {
	return filepath.Join(p.HTTPCacheDir(), src, strings.NewReplacer("/", "_", ":", "_").Replace(name))
}
