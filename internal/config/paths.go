package config

import (
	"os"
	"path/filepath"
	"strings"
)

// Paths holds every filesystem location lpm uses.
type Paths struct {
	Config       string // directory with lpm.toml
	Data         string // stores, db
	Cache        string // downloads, parsed indexes
	Bin          string // shim directory
	Apps         string // .desktop export directory
	Icons        string // icon export directory
	Termux       bool
	Root         bool // system-wide mode
	TermuxPrefix string
}

// IsTermux reports whether lpm runs inside Termux on Android.
func IsTermux() bool {
	if os.Getenv("LPM_FAKE_TERMUX") == "1" {
		return true
	}
	if os.Getenv("TERMUX_VERSION") != "" {
		return true
	}
	return strings.Contains(os.Getenv("PREFIX"), "com.termux")
}

// TermuxPrefix is Termux's usr prefix.
const TermuxPrefix = "/data/data/com.termux/files/usr"

// DefaultPaths resolves paths for the current environment. LPM_ROOT puts
// everything under a single directory (used by tests and portable installs).
func DefaultPaths() Paths { return pathsFor("lpm") }

// pathsFor resolves the default locations for a program called name.
func pathsFor(name string) Paths {
	home, _ := os.UserHomeDir()
	if r := os.Getenv("LPM_ROOT"); r != "" {
		r, _ = filepath.Abs(r)
		return Paths{
			Config: filepath.Join(r, "etc"), Data: filepath.Join(r, "data"), Cache: filepath.Join(r, "cache"),
			Bin: filepath.Join(r, "bin"), Apps: filepath.Join(r, "share/applications"), Icons: filepath.Join(r, "share/icons"),
			Termux: IsTermux(), TermuxPrefix: termuxPrefix(),
		}
	}
	if IsTermux() {
		p := termuxPrefix()
		return Paths{
			Config: filepath.Join(p, "etc", name), Data: filepath.Join(p, "var/lib", name), Cache: filepath.Join(p, "var/cache", name),
			Bin: filepath.Join(p, "bin"), Apps: filepath.Join(p, "share/applications"), Icons: filepath.Join(p, "share/icons"),
			Termux: true, TermuxPrefix: p,
		}
	}
	if os.Geteuid() == 0 && os.Getenv("LPM_USER_MODE") == "" {
		return rootPaths(name)
	}
	// a command root's lpm exported (/usr/local/bin) run by another user: its
	// package is in the system's stores, not the user's
	if os.Getenv("LPM_SYSTEM") == "1" {
		return rootPaths(name)
	}
	return Paths{
		Config: xdg("XDG_CONFIG_HOME", filepath.Join(home, ".config"), name),
		Data:   xdg("XDG_DATA_HOME", filepath.Join(home, ".local/share"), name),
		Cache:  xdg("XDG_CACHE_HOME", filepath.Join(home, ".cache"), name),
		Bin:    filepath.Join(home, ".local/bin"),
		Apps:   xdg("XDG_DATA_HOME", filepath.Join(home, ".local/share"), "applications"),
		Icons:  xdg("XDG_DATA_HOME", filepath.Join(home, ".local/share"), "icons"),
	}
}

// rootPaths are the system-wide locations (root's).
func rootPaths(name string) Paths {
	return Paths{
		Config: "/etc/" + name, Data: "/var/lib/" + name, Cache: "/var/cache/" + name,
		Bin: "/usr/local/bin", Apps: "/usr/local/share/applications", Icons: "/usr/local/share/icons",
		Root: true,
	}
}

// SystemPaths are the system-wide locations whoever runs lpm: what belongs
// to the machine (its kernels) is there, not in a user's directories.
// With LPM_ROOT, or in Termux, they are the default ones.
func SystemPaths() Paths {
	if os.Getenv("LPM_ROOT") != "" || IsTermux() {
		return pathsFor("lpm")
	}
	return rootPaths("lpm")
}

func termuxPrefix() string {
	if p := os.Getenv("PREFIX"); p != "" {
		return p
	}
	return TermuxPrefix
}

func xdg(env, def, sub string) string {
	if v := os.Getenv(env); v != "" {
		return filepath.Join(v, sub)
	}
	return filepath.Join(def, sub)
}

// Ensure creates all directories.
func (p Paths) Ensure() error {
	for _, d := range []string{p.Config, p.Data, p.Cache, p.Bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func (p Paths) ConfigFile() string         { return filepath.Join(p.Config, "lpm.toml") }
func (p Paths) StoresDir() string          { return filepath.Join(p.Data, "stores") }
func (p Paths) StoreDir(src string) string { return filepath.Join(p.Data, "stores", src) }
func (p Paths) DBFile() string             { return filepath.Join(p.Data, "db.json") }
func (p Paths) LockFile() string           { return filepath.Join(p.Data, "lock") }
func (p Paths) IndexDir() string           { return filepath.Join(p.Cache, "index") }
func (p Paths) PkgCacheDir() string        { return filepath.Join(p.Cache, "pkgs") }
func (p Paths) HTTPCacheDir() string       { return filepath.Join(p.Cache, "http") }
func (p Paths) ProgramsDir() string        { return filepath.Join(p.Data, "programs") }
func (p Paths) BuildDir() string           { return filepath.Join(p.Cache, "build") }
