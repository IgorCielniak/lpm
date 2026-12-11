// Package kconfig reads kernel configurations and checks them against what
// lpm's features (and packages) need.
package kconfig

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
)

// Config maps symbols without the CONFIG_ prefix to y, m or a value;
// options that are not set are absent.
type Config struct {
	Path string
	Syms map[string]string
}

// Release returns the running kernel's release (uname -r).
func Release() string {
	var u unix.Utsname
	if unix.Uname(&u) != nil {
		return ""
	}
	return unix.ByteSliceToString(u.Release[:])
}

// Candidates are the places the running kernel's configuration is looked for.
func Candidates(root string) []string {
	rel := Release()
	return []string{
		filepath.Join(root, "/proc/config.gz"),
		filepath.Join(root, "/boot/config-"+rel),
		filepath.Join(root, "/lib/modules", rel, "build/.config"),
		filepath.Join(root, "/usr/src/linux-"+rel, ".config"),
	}
}

// Running loads the configuration of the running kernel.
func Running() (*Config, error) {
	for _, p := range Candidates("/") {
		if c, err := Load(p); err == nil {
			return c, nil
		}
	}
	return nil, fmt.Errorf("no configuration for kernel %s (looked for /proc/config.gz, /boot/config-%s, …; CONFIG_IKCONFIG_PROC provides the first)", Release(), Release())
}

// Load reads a .config file, gzip-compressed or not.
func Load(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r io.Reader = bufio.NewReader(f)
	head := make([]byte, 2)
	if n, _ := io.ReadFull(r.(*bufio.Reader), head); n == 2 && head[0] == 0x1f && head[1] == 0x8b {
		f.Seek(0, io.SeekStart)
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		r = gz
	} else {
		f.Seek(0, io.SeekStart)
		r = f
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return Parse(path, data)
}

// Parse reads .config text.
func Parse(path string, data []byte) (*Config, error) {
	c := &Config{Path: path, Syms: map[string]string{}}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		k, v, ok := strings.Cut(line, "=")
		if !ok || !strings.HasPrefix(k, "CONFIG_") {
			continue
		}
		c.Syms[strings.TrimPrefix(k, "CONFIG_")] = strings.Trim(v, `"`)
	}
	if len(c.Syms) == 0 {
		return nil, fmt.Errorf("%s: not a kernel configuration", path)
	}
	return c, nil
}

// Req is one required option: Sym must be y, or y or m when Module is true.
type Req struct {
	Sym    string
	Module bool
}

// ParseReq reads "FOO", "CONFIG_FOO", "FOO=y" or "FOO=m" (=m: a module will do).
func ParseReq(s string) (Req, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "CONFIG_")
	sym, val, _ := strings.Cut(s, "=")
	if !symRE.MatchString(sym) {
		return Req{}, false
	}
	return Req{Sym: sym, Module: val == "m" || val == "y/m" || val == "M"}, true
}

var symRE = regexp.MustCompile(`^[A-Z0-9_]+$`)

func (r Req) String() string {
	if r.Module {
		return "CONFIG_" + r.Sym + "=y/m"
	}
	return "CONFIG_" + r.Sym + "=y"
}

// Met reports whether c satisfies r, and the symbol's value.
func (c *Config) Met(r Req) (bool, string) {
	v := c.Syms[r.Sym]
	return v == "y" || (r.Module && v == "m"), v
}

// Sysctl is a runtime setting a feature also needs: the value in /proc/sys
// must not be Bad.
type Sysctl struct {
	Key, Bad, Why string
}

// Feature is something lpm (or a package) needs from the kernel.
type Feature struct {
	Name, Desc string
	Reqs       []Req
	Sysctls    []Sysctl
}

func reqs(spec string) []Req {
	var out []Req
	for _, f := range strings.Fields(spec) {
		r, _ := ParseReq(f)
		out = append(out, r)
	}
	return out
}

var userns = Sysctl{"user/max_user_namespaces", "0", "user namespaces are switched off"}

// Features are the checks lpm knows by name.
var Features = []Feature{
	{"sandbox", "bwrap sandbox for store programs and package scripts",
		reqs("NAMESPACES USER_NS PID_NS NET_NS IPC_NS UTS_NS"), []Sysctl{userns,
			{"kernel/unprivileged_userns_clone", "0", "unprivileged user namespaces are switched off"}}},
	{"flatpak", "Flatpak applications (bwrap, seccomp, FUSE for the document portal)",
		reqs("NAMESPACES USER_NS PID_NS NET_NS IPC_NS UTS_NS SECCOMP SECCOMP_FILTER FUSE_FS=m"), []Sysctl{userns}},
	{"appimage", "AppImages (mounted with FUSE)", reqs("FUSE_FS=m"), nil},
	{"snapshots", "btrfs snapshots before changes and snapshot store generations", reqs("BTRFS_FS=m"), nil},
	{"staging", "overlay staging of system builds (lpm blfs)", reqs("OVERLAY_FS=m"), nil},
	{"namespaces", "mount namespaces (lpm blfs, chroot-style builds)", reqs("NAMESPACES"), nil},
	{"ikconfig", "the running kernel's configuration in /proc/config.gz", reqs("IKCONFIG IKCONFIG_PROC"), nil},
}

// Lookup returns a feature by name.
func Lookup(name string) (Feature, bool) {
	for _, f := range Features {
		if f.Name == name {
			return f, true
		}
	}
	return Feature{}, false
}

// Result of checking one requirement.
type Result struct {
	Req   Req
	OK    bool
	Value string // y, m, a value, or "" (not set)
}

// Check checks requirements against c.
func (c *Config) Check(rs []Req) []Result {
	out := make([]Result, 0, len(rs))
	for _, r := range rs {
		ok, v := c.Met(r)
		out = append(out, Result{Req: r, OK: ok, Value: v})
	}
	return out
}

// SysctlProblems returns the runtime settings of f that are off now.
func SysctlProblems(f Feature, procSys string) []string {
	var out []string
	for _, s := range f.Sysctls {
		b, err := os.ReadFile(filepath.Join(procSys, s.Key))
		if err != nil {
			continue
		}
		if strings.TrimSpace(string(b)) == s.Bad {
			out = append(out, fmt.Sprintf("%s = %s: %s", strings.ReplaceAll(s.Key, "/", "."), s.Bad, s.Why))
		}
	}
	sort.Strings(out)
	return out
}
