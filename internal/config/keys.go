package config

import (
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Kind is the type of a setting's value.
type Kind int

const (
	KindString Kind = iota
	KindBool
	KindInt
	KindDuration // a string holding a duration ("30s", "24h", "7d"); "" = unset
)

func (k Kind) String() string {
	return [...]string{"string", "bool", "int", "duration"}[k]
}

// SettingDef describes one key of the [settings] table.
type SettingDef struct {
	Key     string
	Kind    Kind
	Choices []string // allowed values (strings); nil = any
	Help    string
	get     func(*Settings) string
}

// Get returns the setting's value in s, formatted for display.
func (d *SettingDef) Get(s *Settings) string { return d.get(s) }

func str(f func(*Settings) *string) func(*Settings) string {
	return func(s *Settings) string { return *f(s) }
}
func boolean(f func(*Settings) *bool) func(*Settings) string {
	return func(s *Settings) string { return strconv.FormatBool(*f(s)) }
}
func integer(f func(*Settings) *int) func(*Settings) string {
	return func(s *Settings) string { return strconv.Itoa(*f(s)) }
}

// SettingDefs lists every known setting, in file order.
var SettingDefs = []SettingDef{
	{"runtime", KindString, []string{"auto", "bwrap", "proot", "direct"}, "default runtime", str(func(s *Settings) *string { return &s.Runtime })},
	{"native_fallback", KindBool, nil, "send drivers/kernels/services to the native package manager", boolean(func(s *Settings) *bool { return &s.NativeFallback })},
	{"prefer_native", KindBool, nil, "bare package names try the native package manager first", boolean(func(s *Settings) *bool { return &s.PreferNative })},
	{"search_native", KindBool, nil, "include native packages in search results", boolean(func(s *Settings) *bool { return &s.SearchNative })},
	{"color", KindString, []string{"auto", "always", "never"}, "coloured output", str(func(s *Settings) *string { return &s.Color })},
	{"parallel", KindInt, nil, "parallel downloads", integer(func(s *Settings) *int { return &s.Parallel })},
	{"export_desktop", KindBool, nil, "export .desktop launchers and icons", boolean(func(s *Settings) *bool { return &s.ExportDesktop })},
	{"escalate", KindString, []string{"auto", "sudo", "doas", "run0", "pkexec", "none"}, "privilege escalation for the native package manager", str(func(s *Settings) *string { return &s.Escalate })},
	{"home", KindString, nil, "stores, cache and programs (use `lpm setup --home` to move existing data)", str(func(s *Settings) *string { return &s.Home })},
	{"bin_dir", KindString, nil, "exported commands (use `lpm setup --bin` to move existing exports)", str(func(s *Settings) *string { return &s.BinDir })},
	{"export_mode", KindString, []string{"shim", "symlink", "alias"}, "how commands are exported (`lpm setup --export` converts existing ones)", str(func(s *Settings) *string { return &s.ExportMode })},
	{"build_source", KindString, nil, "store used for source builds; empty = automatic", str(func(s *Settings) *string { return &s.BuildSource })},
	{"offline", KindBool, nil, "never touch the network", boolean(func(s *Settings) *bool { return &s.Offline })},
	{"proxy", KindString, nil, "http://, https:// or socks5:// proxy; empty = environment", str(func(s *Settings) *string { return &s.Proxy })},
	{"timeout", KindDuration, nil, "connect/response/stall timeout; empty = built-in", str(func(s *Settings) *string { return &s.Timeout })},
	{"retries", KindInt, nil, "download retries per URL", integer(func(s *Settings) *int { return &s.Retries })},
	{"auto_update_age", KindDuration, nil, "refresh indexes older than this before install/upgrade; empty = off", str(func(s *Settings) *string { return &s.AutoUpdateAge })},
	{"snapshots", KindString, []string{"auto", "off"}, "btrfs snapshot of / before changes to the host (native installs, /opt)", str(func(s *Settings) *string { return &s.Snapshots })},
	{"snapshot_dir", KindString, nil, "where lpm's own snapshots go; empty = /.lpm-snapshots", str(func(s *Settings) *string { return &s.SnapshotDir })},
	{"snapshot_keep", KindInt, nil, "lpm's own snapshots kept", integer(func(s *Settings) *int { return &s.SnapshotKeep })},
}

// LookupSetting returns the definition of key, or nil.
func LookupSetting(key string) *SettingDef {
	for i := range SettingDefs {
		if SettingDefs[i].Key == key {
			return &SettingDefs[i]
		}
	}
	return nil
}

// Literal validates a value given on the command line and returns it as a
// TOML literal.
func (d *SettingDef) Literal(v string) (string, error) {
	switch d.Kind {
	case KindBool:
		switch strings.ToLower(v) {
		case "true", "yes", "on", "1":
			return "true", nil
		case "false", "no", "off", "0":
			return "false", nil
		}
		return "", fmt.Errorf("%s: expected true or false, got %q", d.Key, v)
	case KindInt:
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return "", fmt.Errorf("%s: expected a non-negative integer, got %q", d.Key, v)
		}
		if d.Key == "parallel" && n < 1 {
			return "", fmt.Errorf("parallel must be at least 1")
		}
		return strconv.Itoa(n), nil
	case KindDuration:
		if v == "off" || v == "none" {
			v = ""
		}
		if _, err := ParseDuration(v); err != nil {
			return "", fmt.Errorf("%s: %w", d.Key, err)
		}
		return tomlString(v), nil
	}
	if len(d.Choices) > 0 {
		ok := false
		for _, c := range d.Choices {
			ok = ok || c == v
		}
		if !ok {
			return "", fmt.Errorf("%s: expected one of %s, got %q", d.Key, strings.Join(d.Choices, ", "), v)
		}
	}
	if d.Key == "proxy" {
		if err := checkProxy(v); err != nil {
			return "", err
		}
	}
	return tomlString(v), nil
}

// ParseDuration parses Go durations plus day ("7d") and week ("2w") units.
// "" and "0" mean zero (off).
func ParseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "0" {
		return 0, nil
	}
	mult := time.Duration(0)
	switch {
	case strings.HasSuffix(s, "d"):
		mult = 24 * time.Hour
	case strings.HasSuffix(s, "w"):
		mult = 7 * 24 * time.Hour
	}
	if mult != 0 {
		f, err := strconv.ParseFloat(s[:len(s)-1], 64)
		if err != nil || f < 0 {
			return 0, fmt.Errorf("bad duration %q (examples: 30s, 10m, 24h, 7d)", s)
		}
		return time.Duration(f * float64(mult)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("bad duration %q (examples: 30s, 10m, 24h, 7d)", s)
	}
	return d, nil
}

func checkProxy(v string) error {
	if v == "" {
		return nil
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" {
		return fmt.Errorf("proxy: bad URL %q (e.g. http://proxy:3128 or socks5://127.0.0.1:1080)", v)
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
		return nil
	}
	return fmt.Errorf("proxy: unsupported scheme %q (http, https, socks5)", u.Scheme)
}

// checkSettings validates values that are parsed lazily, so a typo in the
// file is reported instead of silently ignored.
func checkSettings(s *Settings) error {
	for _, kv := range [][2]string{{"timeout", s.Timeout}, {"auto_update_age", s.AutoUpdateAge}} {
		if _, err := ParseDuration(kv[1]); err != nil {
			return fmt.Errorf("settings.%s: %w", kv[0], err)
		}
	}
	if s.SnapshotDir != "" && !filepath.IsAbs(s.SnapshotDir) {
		return fmt.Errorf("settings.snapshot_dir: %q is not an absolute path", s.SnapshotDir)
	}
	if s.SnapshotKeep < 1 {
		return fmt.Errorf("settings.snapshot_keep: must be at least 1")
	}
	return checkProxy(s.Proxy)
}

// tomlKey quotes a key unless it is a bare TOML key.
func tomlKey(k string) string {
	for _, c := range k {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return strconv.Quote(k)
		}
	}
	if k == "" {
		return `""`
	}
	return k
}

func writePrefer(b *strings.Builder, m map[string]string) {
	if len(m) == 0 {
		return
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	b.WriteString("\n[prefer]\n")
	for _, k := range keys {
		fmt.Fprintf(b, "%s = %s\n", tomlKey(k), tomlString(m[k]))
	}
}
