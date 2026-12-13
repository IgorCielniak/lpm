// Package sysstore keeps track of the software lpm installs into the system
// directories (/usr, /etc, /var) of a host without a distribution package
// manager (Linux From Scratch): a manifest of every file per package, an
// ownership index, installs and upgrades that swap files in by rename, a
// transaction log with a backup of everything a change overwrote or removed
// (so undo restores the state before it exactly), configuration files that
// are never overwritten once changed, adoption of software installed before
// lpm, verification, and an inventory of the files nothing owns.
package sysstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Entry is one path a package installs.
type Entry struct {
	Path   string `json:"path"`             // absolute, through the real directories (/lib/x is /usr/lib/x)
	Type   string `json:"type"`             // "f" file, "l" symlink, "d" directory
	Mode   uint32 `json:"mode,omitempty"`   // permission bits with setuid, setgid and sticky (files, directories)
	Size   int64  `json:"size,omitempty"`   // files
	SHA256 string `json:"sha256,omitempty"` // files
	Target string `json:"target,omitempty"` // symlinks
	// Config: under /etc or /var; a file there that differs from what the
	// package last installed is the system's own and is never overwritten
	Config bool `json:"config,omitempty"`
	// Secret: the machine's own file with a secret in it (a password hash,
	// a private key, a Wi-Fi passphrase): its checksum is recorded here and
	// it is never copied anywhere
	Secret bool `json:"secret,omitempty"`
}

// Package is an installed system package.
type Package struct {
	Name      string    `json:"name"`
	Version   string    `json:"version"`
	Origin    string    `json:"origin,omitempty"`   // what it was built from: recipe:harfbuzz, blfs:harfbuzz
	Verified  string    `json:"verified,omitempty"` // how its sources were checked
	Installed time.Time `json:"installed"`
	// Adopted: recorded from what was installed before lpm (lpm sys adopt);
	// the files on disk were not changed
	Adopted bool `json:"adopted,omitempty"`
	// Source: how the list of files was obtained (one of the Source*
	// constants; "" is SourceBuild)
	Source  string  `json:"source,omitempty"`
	Entries []Entry `json:"entries"`
}

// How a package's list of files was obtained.
const (
	SourceBuild   = "build"   // the staging tree of a build: exact
	SourceRecords = "records" // a list the software installed itself (Python RECORD, Perl .packlist): exact
	SourceArchive = "archive" // the contents of an archive that is only copied: exact
	SourceBook    = "book"    // the programs, libraries and directories a book lists: may be incomplete
	SourceLocal   = "local"   // the machine's own files (configuration written for it): tracked as they are
)

// Approximate reports whether the package's list of files may be wrong in
// places (taken from a book's lists, not from what was installed): files it
// lists are not removed without asking.
func (p *Package) Approximate() bool { return p.Source == SourceBook }

// SourceName describes Source for people.
func (p *Package) SourceName() string {
	switch p.Source {
	case SourceRecords:
		return "the list the software installed itself"
	case SourceArchive:
		return "the contents of its archive"
	case SourceBook:
		return "the programs, libraries and directories the book lists (may be incomplete)"
	case SourceLocal:
		return "the machine's own files, tracked as they are (lpm sys site)"
	}
	return "a build"
}

// Hooks are run by the store around changes; nil hooks are skipped.
type Hooks struct {
	Snapshot func(reason string) string // before a change; returns a message to show
	After    func(changed []string)     // after a change: ldconfig, caches (the changed paths)
}

// Store is the system store of one root.
type Store struct {
	Root   string // "/" on the host; tests use a directory
	DB     string // manifests and transactions (Root/var/lib/lpm/sys)
	Hooks  Hooks
	KeepTx int // transactions kept for undo (0: 20)
	// Others names what else owns a path ("" for nothing): the links of
	// /opt builds in system directories. No system package may replace
	// those, and they are not "unowned".
	Others func(path string) string
	// AdoptAgain lets an adoption replace the manifest of a package that was
	// adopted before (lpm sys adopt --again): nothing on disk changes, and
	// undoing it brings the old manifest back. Packages lpm installed are
	// never adopted over.
	AdoptAgain bool
}

func (s *Store) other(path string) string {
	if s.Others == nil {
		return ""
	}
	return s.Others(path)
}

// New returns the store of root (/ on the host).
func New(root string) *Store {
	root = filepath.Clean(root)
	return &Store{Root: root, DB: filepath.Join(root, "var/lib/lpm/sys")}
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9+._-]*$`)

// ValidName reports whether n can name a system package.
func ValidName(n string) bool { return nameRE.MatchString(n) && len(n) <= 100 }

// real is the path of p (absolute in the system) in the store's root.
func (s *Store) real(p string) string { return filepath.Join(s.Root, p) }

func (s *Store) manifestPath(name string) string {
	return filepath.Join(s.DB, "packages", name+".json")
}

// Load reads the manifest of an installed package.
func (s *Store) Load(name string) (*Package, error) {
	if !ValidName(name) {
		return nil, fmt.Errorf("%q is not a system package name", name)
	}
	b, err := os.ReadFile(s.manifestPath(name))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s is not installed (lpm sys list)", name)
		}
		return nil, err
	}
	var p Package
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("%s: %w", s.manifestPath(name), err)
	}
	// the secrets' checksums, for root (others see their paths only)
	if b, err := os.ReadFile(s.secretsPath(name)); err == nil {
		var sec []Entry
		if err := json.Unmarshal(b, &sec); err != nil {
			return nil, fmt.Errorf("%s: %w", s.secretsPath(name), err)
		}
		by := map[string]Entry{}
		for _, e := range sec {
			by[e.Path] = e
		}
		for i, e := range p.Entries {
			if full, ok := by[e.Path]; ok && e.Secret {
				p.Entries[i] = full
			}
		}
	}
	return &p, nil
}

// secretsPath is the root-only record of a package's secret files (their
// checksums): the manifest itself stays readable by everyone.
func (s *Store) secretsPath(name string) string {
	return filepath.Join(s.DB, "secrets", name+".json")
}

// Installed reports whether name has a manifest.
func (s *Store) Installed(name string) bool {
	_, err := os.Stat(s.manifestPath(name))
	return err == nil
}

func (s *Store) save(p *Package) error {
	sort.Slice(p.Entries, func(i, j int) bool { return p.Entries[i].Path < p.Entries[j].Path })
	// a secret's checksum goes to the root-only secrets record; the
	// manifest has its path and kind
	pub := *p
	pub.Entries = make([]Entry, len(p.Entries))
	var sec []Entry
	for i, e := range p.Entries {
		pub.Entries[i] = e
		if e.Secret {
			sec = append(sec, e)
			pub.Entries[i] = Entry{Path: e.Path, Type: e.Type, Mode: e.Mode, Config: e.Config, Secret: true}
		}
	}
	if len(sec) > 0 {
		b, err := json.MarshalIndent(sec, "", " ")
		if err != nil {
			return err
		}
		if err := writeAtomic(s.secretsPath(p.Name), append(b, '\n'), 0o600); err != nil {
			return err
		}
	} else if err := os.Remove(s.secretsPath(p.Name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	b, err := json.MarshalIndent(&pub, "", " ")
	if err != nil {
		return err
	}
	return writeAtomic(s.manifestPath(p.Name), append(b, '\n'), 0o644)
}

func (s *Store) forget(name string) error {
	if err := os.Remove(s.secretsPath(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	err := os.Remove(s.manifestPath(name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// List returns every installed package, by name.
func (s *Store) List() ([]*Package, error) {
	ms, err := filepath.Glob(filepath.Join(s.DB, "packages", "*.json"))
	if err != nil {
		return nil, err
	}
	var out []*Package
	for _, m := range ms {
		p, err := s.Load(strings.TrimSuffix(filepath.Base(m), ".json"))
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Owners maps every file and symlink of the installed packages to its
// package (directories are shared and not in it).
func (s *Store) Owners() (map[string]string, error) {
	pkgs, err := s.List()
	if err != nil {
		return nil, err
	}
	own := map[string]string{}
	for _, p := range pkgs {
		for _, e := range p.Entries {
			if e.Type != "d" {
				own[e.Path] = p.Name
			}
		}
	}
	return own, nil
}

// Owner returns the package that installed path (a system path, followed
// through symlinked directories: /lib/libx.so is /usr/lib/libx.so).
func (s *Store) Owner(path string) (string, error) {
	c, err := s.Canonical(path)
	if err != nil {
		return "", err
	}
	own, err := s.Owners()
	if err != nil {
		return "", err
	}
	if n, ok := own[c]; ok {
		return n, nil
	}
	if o := s.other(c); o != "" {
		return o, nil
	}
	if t := Generated(c); t != nil {
		return "made by the trigger " + t.Name + " (lpm sys triggers)", nil
	}
	return "", fmt.Errorf("no system package owns %s", c)
}

// Canonical is p through the real directories of the root: the directory
// part is resolved as far as it exists (/lib → /usr/lib when /lib is a
// symlink), the last element is kept as it is (it may be a symlink itself).
// The result never leaves the root.
func (s *Store) Canonical(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("%s is not an absolute path", p)
	}
	p = filepath.Clean(p)
	if p == "/" {
		return p, nil
	}
	dir, base := filepath.Dir(p), filepath.Base(p)
	// the longest existing prefix of dir
	rest := ""
	for {
		if fi, err := os.Stat(s.real(dir)); err == nil && fi.IsDir() {
			break
		}
		if dir == "/" {
			break
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = filepath.Dir(dir)
	}
	realDir, err := filepath.EvalSymlinks(s.real(dir))
	if err != nil {
		return "", err
	}
	rootReal, err := filepath.EvalSymlinks(s.Root)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(rootReal, realDir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("%s leads out of %s", p, s.Root)
	}
	return filepath.Join("/", rel, rest, base), nil
}

// allowed are the system directories packages install into; /lib, /bin and
// /sbin are usually symlinks into /usr and resolve there.
var allowed = []string{"/usr/", "/etc/", "/var/", "/lib64/", "/lib/", "/bin/", "/sbin/"}

// managed are system directories nothing installs below: lpm's own data,
// /usr/local (where /opt builds are linked), runtime and temporary files.
var managed = []string{"/usr/local/", "/var/lib/lpm/", "/var/tmp/", "/var/run/", "/var/lock/", "/var/cache/lpm/", "/etc/lpm/"}

func checkPath(p string) error {
	for _, m := range managed {
		if strings.HasPrefix(p+"/", m) {
			return fmt.Errorf("%s: system packages do not install below %s", p, m)
		}
	}
	for _, a := range allowed {
		if strings.HasPrefix(p+"/", a) {
			return nil
		}
	}
	return fmt.Errorf("%s: system packages install into /usr, /etc and /var only", p)
}

// isConfig reports whether p is configuration or state: never overwritten
// once it differs from what the package installed.
func isConfig(p string) bool { return strings.HasPrefix(p, "/etc/") || strings.HasPrefix(p, "/var/") }

// writeAtomic writes data to p through a temporary file in its directory.
// recordMode is the mode of a transaction's record of packages: readable by
// root only when one has a secret's checksum (a small secret, such as a
// Wi-Fi passphrase, can be found from it by trying). A manifest keeps those
// apart (secretsPath).
func recordMode(ps ...*Package) os.FileMode {
	for _, p := range ps {
		if p == nil {
			continue
		}
		for _, e := range p.Entries {
			if e.Secret {
				return 0o600
			}
		}
	}
	return 0o644
}

func writeAtomic(p string, data []byte, mode os.FileMode) error {
	dirMode := os.FileMode(0o755)
	if mode&0o004 == 0 {
		dirMode = 0o700
	}
	if err := os.MkdirAll(filepath.Dir(p), dirMode); err != nil {
		return err
	}
	tmp := p + ".lpm-tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
