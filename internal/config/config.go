// Package config loads lpm's configuration and the list of package sources.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/arch"
)

// Source is one repository (or group of repositories of one distro).
type Source struct {
	Name       string   // unique id, used as prefix "name:pkg"
	Backend    string   // apk | deb | pacman | rpm | xbps
	Flavor     string   // distro flavour: alpine, debian, ubuntu, termux, arch, archarm, fedora, void, void-musl
	URL        string   // base URL; may contain {arch}, {suite}, {repo}
	Mirrors    []string // fallback base URLs
	Metalink   string   // MirrorManager metalink template (rpm); may contain {repo} {arch} {suite}
	Suite      string   // release/branch (deb suite, alpine branch, fedora version)
	Components []string // deb components, apk repos, pacman repos
	Arch       string   // override host arch (ecosystem spelling)
	Priority   int      // higher wins when a package exists in several sources
	Enabled    bool
	Runtime    string   // auto | bwrap | proot | direct | host
	Emulator   string   // programs of another architecture (arch =): auto | qemu | box64
	Verify     string   // strict | hash | none
	Hosts      []string // linux, android — where installs make sense
	Keys       []string // extra OpenPGP key files trusted for this source
}

// Settings are global options.
type Settings struct {
	Runtime        string // default runtime: auto|bwrap|proot|direct
	NativeFallback bool   // route system packages to the native PM
	PreferNative   bool   // prefer native PM for bare names when it has the package
	SearchNative   bool   // include the native PM's packages in search results
	Color          string // auto|always|never
	Parallel       int    // parallel downloads
	ExportDesktop  bool
	Escalate       string // auto | sudo | doas | run0 | pkexec | none
	Home           string // where stores, cache and programs live (e.g. /opt/lpm); "" = XDG/system default
	BinDir         string // where exported commands go; "" = default (~/.local/bin, /usr/local/bin, $PREFIX/bin)
	ExportMode     string // shim | symlink | alias
	BuildSource    string // store used for source builds; "" = automatic
	Offline        bool   // never touch the network
	Proxy          string // http(s):// or socks5:// proxy; "" = environment (https_proxy, …)
	Timeout        string // connect / response / stall timeout ("30s"); "" = built-in
	Retries        int    // download retries per URL
	AutoUpdateAge  string // refresh indexes older than this before install/upgrade ("24h", "7d"); "" = off
	Snapshots      string // auto | off: btrfs snapshot of / before changes to the host
	SnapshotDir    string // where lpm's own snapshots go; "" = /.lpm-snapshots
	SnapshotKeep   int    // lpm's own snapshots kept (older ones are deleted)
}

// Route holds user overrides for native/foreign routing.
type Route struct {
	ForceNative  []string
	ForceForeign []string
}

// Config is the whole configuration.
type Config struct {
	Settings Settings
	Route    Route
	Sources  []*Source
	Paths    Paths
	Prefer   map[string]string // package name -> source (or "native") for bare names
}

// Load reads lpm.toml, creating it with defaults on first use.
func Load() (*Config, error) {
	p := DefaultPaths()
	migrateGetod(p)
	if err := os.MkdirAll(p.Config, 0o755); err != nil {
		return nil, err
	}
	cfg := &Config{Paths: p}
	data, err := os.ReadFile(p.ConfigFile())
	if errors.Is(err, os.ErrNotExist) {
		cfg.Settings = DefaultSettings()
		cfg.Sources = DefaultSources(arch.Host(), p.Termux)
		if err := cfg.Save(); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else if err := cfg.parse(string(data)); err != nil {
		return nil, fmt.Errorf("%s: %w", p.ConfigFile(), err)
	}
	cfg.ApplyLocations()
	if err := cfg.Paths.Ensure(); err != nil {
		return nil, fmt.Errorf("%w (check `home` in %s, or run `lpm setup --home DIR`)", err, p.ConfigFile())
	}
	return cfg, nil
}

// ApplyLocations applies the home / bin_dir settings to Paths. LPM_ROOT
// (tests, portable installs) takes precedence.
func (c *Config) ApplyLocations() {
	if os.Getenv("LPM_ROOT") != "" {
		return
	}
	if c.Settings.Home != "" {
		c.Paths.Data = c.Settings.Home
		c.Paths.Cache = filepath.Join(c.Settings.Home, "cache")
	}
	if c.Settings.BinDir != "" {
		c.Paths.Bin = c.Settings.BinDir
	}
}

// DefaultSettings returns built-in settings.
func DefaultSettings() Settings {
	return Settings{Runtime: "auto", NativeFallback: true, PreferNative: true, SearchNative: true, Color: "auto",
		Parallel: 6, ExportDesktop: true, Escalate: "auto", ExportMode: "shim", Retries: 3,
		Snapshots: "auto", SnapshotKeep: 10}
}

func (c *Config) parse(src string) error {
	doc, err := parseTOML(src)
	if err != nil {
		return err
	}
	c.Settings = DefaultSettings()
	if s := doc.Tables["settings"]; s != nil {
		getStr(s, "runtime", &c.Settings.Runtime)
		getBool(s, "native_fallback", &c.Settings.NativeFallback)
		getBool(s, "prefer_native", &c.Settings.PreferNative)
		getBool(s, "search_native", &c.Settings.SearchNative)
		getStr(s, "color", &c.Settings.Color)
		getInt(s, "parallel", &c.Settings.Parallel)
		getBool(s, "export_desktop", &c.Settings.ExportDesktop)
		getStr(s, "escalate", &c.Settings.Escalate)
		getStr(s, "home", &c.Settings.Home)
		getStr(s, "bin_dir", &c.Settings.BinDir)
		getStr(s, "export_mode", &c.Settings.ExportMode)
		getStr(s, "build_source", &c.Settings.BuildSource)
		getBool(s, "offline", &c.Settings.Offline)
		getStr(s, "proxy", &c.Settings.Proxy)
		getStr(s, "timeout", &c.Settings.Timeout)
		getInt(s, "retries", &c.Settings.Retries)
		getStr(s, "auto_update_age", &c.Settings.AutoUpdateAge)
		getStr(s, "snapshots", &c.Settings.Snapshots)
		getStr(s, "snapshot_dir", &c.Settings.SnapshotDir)
		getInt(s, "snapshot_keep", &c.Settings.SnapshotKeep)
		if err := checkSettings(&c.Settings); err != nil {
			return err
		}
	}
	c.Prefer = getMap(doc.Tables["prefer"])
	if r := doc.Tables["route"]; r != nil {
		c.Route.ForceNative = getList(r, "force_native")
		c.Route.ForceForeign = getList(r, "force_foreign")
	}
	seen := map[string]bool{}
	for i, t := range doc.Arrays["source"] {
		s := &Source{Enabled: true, Runtime: "auto", Verify: "strict", Priority: 50}
		getStr(t, "name", &s.Name)
		getStr(t, "backend", &s.Backend)
		getStr(t, "flavor", &s.Flavor)
		getStr(t, "url", &s.URL)
		getStr(t, "metalink", &s.Metalink)
		getStr(t, "suite", &s.Suite)
		getStr(t, "arch", &s.Arch)
		getInt(t, "priority", &s.Priority)
		getBool(t, "enabled", &s.Enabled)
		getStr(t, "runtime", &s.Runtime)
		getStr(t, "emulator", &s.Emulator)
		getStr(t, "verify", &s.Verify)
		s.Components = getList(t, "components")
		s.Mirrors = getList(t, "mirrors")
		s.Hosts = getList(t, "hosts")
		s.Keys = getList(t, "keys")
		if s.Name == "" || s.Backend == "" || s.URL == "" {
			return fmt.Errorf("source #%d: name, backend and url are required", i+1)
		}
		if seen[s.Name] {
			return fmt.Errorf("duplicate source %q", s.Name)
		}
		seen[s.Name] = true
		if s.Flavor == "" {
			s.Flavor = s.Name
		}
		c.Sources = append(c.Sources, s)
	}
	return nil
}

// Save writes the configuration atomically.
func (c *Config) Save() error {
	var b strings.Builder
	b.WriteString("# lpm configuration\n\n[settings]\n")
	fmt.Fprintf(&b, "runtime = %s          # auto | bwrap | proot | direct\n", tomlString(c.Settings.Runtime))
	fmt.Fprintf(&b, "native_fallback = %v     # send drivers/kernels/services to the native package manager\n", c.Settings.NativeFallback)
	fmt.Fprintf(&b, "prefer_native = %v       # bare package names try the native package manager first\n", c.Settings.PreferNative)
	fmt.Fprintf(&b, "search_native = %v       # include native packages in search results\n", c.Settings.SearchNative)
	fmt.Fprintf(&b, "color = %s\n", tomlString(c.Settings.Color))
	fmt.Fprintf(&b, "parallel = %d\n", c.Settings.Parallel)
	fmt.Fprintf(&b, "export_desktop = %v\n", c.Settings.ExportDesktop)
	fmt.Fprintf(&b, "escalate = %s          # auto | sudo | doas | run0 | pkexec | none\n", tomlString(c.Settings.Escalate))
	fmt.Fprintf(&b, "home = %s                # stores, cache and programs (e.g. \"/opt/lpm\"); empty = default\n", tomlString(c.Settings.Home))
	fmt.Fprintf(&b, "bin_dir = %s             # exported commands; empty = default\n", tomlString(c.Settings.BinDir))
	fmt.Fprintf(&b, "export_mode = %s     # shim | symlink | alias\n", tomlString(c.Settings.ExportMode))
	fmt.Fprintf(&b, "build_source = %s        # store used for source builds; empty = automatic\n", tomlString(c.Settings.BuildSource))
	fmt.Fprintf(&b, "offline = %v              # never touch the network (also: --offline)\n", c.Settings.Offline)
	fmt.Fprintf(&b, "proxy = %s               # http://, https:// or socks5:// proxy; empty = $https_proxy etc.\n", tomlString(c.Settings.Proxy))
	fmt.Fprintf(&b, "timeout = %s             # connect/response/stall timeout, e.g. \"20s\"; empty = built-in\n", tomlString(c.Settings.Timeout))
	fmt.Fprintf(&b, "retries = %d               # download retries per URL\n", c.Settings.Retries)
	fmt.Fprintf(&b, "auto_update_age = %s     # refresh indexes older than this before install/upgrade (\"24h\", \"7d\"); empty = off\n", tomlString(c.Settings.AutoUpdateAge))
	fmt.Fprintf(&b, "snapshots = %s         # auto | off: btrfs snapshot of / before changes to the host\n", tomlString(c.Settings.Snapshots))
	fmt.Fprintf(&b, "snapshot_dir = %s        # lpm's own snapshots; empty = /.lpm-snapshots (snap(1) or snapper are used when installed)\n", tomlString(c.Settings.SnapshotDir))
	fmt.Fprintf(&b, "snapshot_keep = %d         # lpm's own snapshots kept\n", c.Settings.SnapshotKeep)
	b.WriteString("\n[route]\n")
	fmt.Fprintf(&b, "force_native = %s\n", tomlList(c.Route.ForceNative))
	fmt.Fprintf(&b, "force_foreign = %s\n", tomlList(c.Route.ForceForeign))
	writePrefer(&b, c.Prefer)
	for _, s := range c.Sources {
		b.WriteString("\n")
		writeSource(&b, s)
	}
	tmp := c.Paths.ConfigFile() + ".tmp"
	if err := os.MkdirAll(filepath.Dir(tmp), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, c.Paths.ConfigFile())
}

// writeSource formats one [[source]] block.
func writeSource(b *strings.Builder, s *Source) {
	b.WriteString("[[source]]\n")
	fmt.Fprintf(b, "name = %s\n", tomlString(s.Name))
	fmt.Fprintf(b, "backend = %s\n", tomlString(s.Backend))
	fmt.Fprintf(b, "flavor = %s\n", tomlString(s.Flavor))
	fmt.Fprintf(b, "url = %s\n", tomlString(s.URL))
	if len(s.Mirrors) > 0 {
		fmt.Fprintf(b, "mirrors = %s\n", tomlList(s.Mirrors))
	}
	if s.Metalink != "" {
		fmt.Fprintf(b, "metalink = %s\n", tomlString(s.Metalink))
	}
	if s.Suite != "" {
		fmt.Fprintf(b, "suite = %s\n", tomlString(s.Suite))
	}
	if len(s.Components) > 0 {
		fmt.Fprintf(b, "components = %s\n", tomlList(s.Components))
	}
	if s.Arch != "" {
		fmt.Fprintf(b, "arch = %s\n", tomlString(s.Arch))
	}
	if len(s.Hosts) > 0 {
		fmt.Fprintf(b, "hosts = %s\n", tomlList(s.Hosts))
	}
	if len(s.Keys) > 0 {
		fmt.Fprintf(b, "keys = %s\n", tomlList(s.Keys))
	}
	fmt.Fprintf(b, "priority = %d\n", s.Priority)
	fmt.Fprintf(b, "enabled = %v\n", s.Enabled)
	fmt.Fprintf(b, "runtime = %s\n", tomlString(s.Runtime))
	if s.Emulator != "" {
		fmt.Fprintf(b, "emulator = %s\n", tomlString(s.Emulator))
	}
	fmt.Fprintf(b, "verify = %s\n", tomlString(s.Verify))
}

// Source returns the source with the given name.
func (c *Config) Source(name string) *Source {
	for _, s := range c.Sources {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// EnabledSources returns enabled sources sorted by descending priority.
func (c *Config) EnabledSources() []*Source {
	var out []*Source
	for _, s := range c.Sources {
		if s.Enabled {
			out = append(out, s)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Priority > out[j].Priority })
	return out
}

// Installable reports whether packages from s can run on this host.
func (s *Source) Installable(termux bool) bool {
	if len(s.Hosts) == 0 {
		return true
	}
	want := "linux"
	if termux {
		want = "android"
	}
	for _, h := range s.Hosts {
		if h == want {
			return true
		}
	}
	return false
}

// ArchName returns the ecosystem arch spelling for this source.
func (s *Source) ArchName() string {
	if s.Arch != "" {
		return s.Arch
	}
	eco := arch.Ecosystem(s.Backend)
	if s.Flavor == "termux" {
		eco = arch.Termux
	}
	return arch.For(eco, arch.Host())
}

// Expand substitutes {arch}, {suite} and {repo} in a URL template, plus
// placeholders for distributions that lay out non-x86 ports differently,
// so a configuration works unchanged on any architecture:
//
//	{ubuntu}   archive.ubuntu.com/ubuntu | ports.ubuntu.com/ubuntu-ports
//	{opensuse} tumbleweed | ports/<arch>/tumbleweed
//	{void}     "" | /aarch64  (Void's aarch64 repository subdirectory)
//	{gentoo}   x86-64 | arm64 (binhost profile directory)
func (s *Source) Expand(tmpl, repo string) string {
	h := arch.Host()
	if s.Arch != "" {
		h = arch.Parse(s.Arch)
	}
	ubuntu, suse, void, gentoo := "archive.ubuntu.com/ubuntu", "tumbleweed", "", "x86-64"
	if h != arch.X86_64 && h != arch.I686 {
		ubuntu = "ports.ubuntu.com/ubuntu-ports"
		suse = "ports/" + s.ArchName() + "/tumbleweed"
	}
	if h == arch.AArch64 {
		void, gentoo = "/aarch64", "arm64"
	}
	suite := strings.NewReplacer("{gentoo}", gentoo).Replace(s.Suite)
	r := strings.NewReplacer("{arch}", s.ArchName(), "{suite}", suite, "{repo}", repo,
		"{ubuntu}", ubuntu, "{opensuse}", suse, "{void}", void, "{gentoo}", gentoo)
	return strings.TrimRight(r.Replace(tmpl), "/")
}

// BaseURLs returns the primary URL followed by mirrors.
func (s *Source) BaseURLs() []string { return append([]string{s.URL}, s.Mirrors...) }

func getStr(m map[string]any, k string, dst *string) {
	if v, ok := m[k].(string); ok {
		*dst = v
	}
}
func getBool(m map[string]any, k string, dst *bool) {
	if v, ok := m[k].(bool); ok {
		*dst = v
	}
}
func getInt(m map[string]any, k string, dst *int) {
	if v, ok := m[k].(int64); ok {
		*dst = int(v)
	}
}
func getMap(m map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}
func getList(m map[string]any, k string) []string {
	l, _ := m[k].([]any)
	var out []string
	for _, x := range l {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
