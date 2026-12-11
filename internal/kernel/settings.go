package kernel

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/config"
)

// Settings are the defaults of lpm kernel, from <config>/kernel.toml
// (/etc/lpm/kernel.toml for root).
type Settings struct {
	File string // where they were read from ("" = defaults only)

	SourceDir    string   // downloaded tarballs
	BuildRoot    string   // unpacked trees and build directories
	Track        string   // stable | longterm | mainline
	LocalVersion string   // CONFIG_LOCALVERSION, e.g. "-luks-next"
	LocalSet     bool     // localversion was given (an empty one counts)
	Fragments    []string // applied in order, after the base configuration
	LLVM         string   // auto (when the base configuration was made by clang) | yes | no
	Jobs         int      // make -j (0 = the number of CPUs)
	MakeArgs     []string // extra make arguments, e.g. KCFLAGS=-march=native
	Initramfs    string   // hook command, {REL} is the kernel release; "" = none
	GrubCfg      string   // the hand-written grub.cfg (read; changed only on request)
	GrubFile     string   // lpm's generated menu entries
	Cmdline      string   // kernel command line; "" = copy it from the default entry
	Keep         int      // kernels per local version that clean keeps
	Snapshot     bool     // snapshots before and after install and remove
	Verify       string   // signature (sha256sums.asc and .tar.sign) | sha256 (sha256sums.asc only)
}

// DefaultSettings are used for keys kernel.toml does not set. On Linux From
// Scratch (a /sources directory) tarballs and builds go to /sources, next to
// the ones made by hand; elsewhere under lpm's cache and data directories.
func DefaultSettings(cacheDir, dataDir string) Settings {
	s := Settings{
		SourceDir: filepath.Join(cacheDir, "kernel"),
		BuildRoot: filepath.Join(dataDir, "kernel", "build"),
		Track:     "stable", LLVM: "auto", Keep: 2, Snapshot: true, Verify: "signature",
		GrubCfg: "/boot/grub/grub.cfg", GrubFile: "/boot/grub/lpm-kernels.cfg",
	}
	if fi, err := os.Stat("/sources"); err == nil && fi.IsDir() {
		s.SourceDir, s.BuildRoot = "/sources", "/sources"
	}
	return s
}

// SettingsKeys lists the keys of kernel.toml.
var SettingsKeys = []string{"source_dir", "build_root", "track", "localversion", "fragments", "llvm", "jobs",
	"make_args", "initramfs", "grub_cfg", "grub_file", "cmdline", "keep", "snapshot", "verify"}

// LoadSettings reads path over s; a missing file leaves s as it is.
func LoadSettings(path string, s *Settings) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := ParseSettings(string(b), filepath.Dir(path), s); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	s.File = path
	return nil
}

// ParseSettings reads kernel.toml text over s. Relative paths are relative
// to dir. Unknown keys and tables are errors.
func ParseSettings(src, dir string, s *Settings) error {
	tabs, err := config.ParseTOML(src)
	if err != nil {
		return err
	}
	for t := range tabs {
		if t != "" {
			return fmt.Errorf("unknown table [%s]", t)
		}
	}
	abs := func(p string) string {
		if p == "" || filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(dir, p)
	}
	keys := make([]string, 0, len(tabs[""]))
	for k := range tabs[""] {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := tabs[""][k]
		str := func(dst *string) error {
			x, ok := v.(string)
			if !ok {
				return fmt.Errorf("%s: want a string", k)
			}
			*dst = x
			return nil
		}
		var err error
		switch k {
		case "source_dir", "build_root", "grub_cfg", "grub_file":
			var p string
			if err = str(&p); err == nil {
				if p == "" {
					return fmt.Errorf("%s: empty", k)
				}
				p = abs(p)
				switch k {
				case "source_dir":
					s.SourceDir = p
				case "build_root":
					s.BuildRoot = p
				case "grub_cfg":
					s.GrubCfg = p
				case "grub_file":
					s.GrubFile = p
				}
			}
		case "track":
			if err = str(&s.Track); err == nil && !IsTrack(s.Track) {
				err = fmt.Errorf("track: want one of %s", strings.Join(Tracks, ", "))
			}
		case "localversion":
			if err = str(&s.LocalVersion); err == nil {
				s.LocalSet = true
				err = CheckLocalVersion(s.LocalVersion)
			}
		case "initramfs":
			err = str(&s.Initramfs)
		case "cmdline":
			err = str(&s.Cmdline)
		case "verify":
			if err = str(&s.Verify); err == nil && s.Verify != "signature" && s.Verify != "sha256" {
				err = errors.New("verify: want \"signature\" or \"sha256\"")
			}
		case "llvm":
			switch x := v.(type) {
			case bool:
				s.LLVM = map[bool]string{true: "yes", false: "no"}[x]
			case string:
				if x != "auto" {
					err = errors.New("llvm: want true, false or \"auto\"")
				}
				s.LLVM = "auto"
			default:
				err = errors.New("llvm: want true, false or \"auto\"")
			}
		case "snapshot":
			b, ok := v.(bool)
			if !ok {
				err = errors.New("snapshot: want true or false")
			}
			s.Snapshot = b
		case "jobs", "keep":
			n, ok := v.(int64)
			if !ok || n < 0 || (k == "keep" && n < 1) {
				err = fmt.Errorf("%s: want a number (keep: at least 1)", k)
			} else if k == "jobs" {
				s.Jobs = int(n)
			} else {
				s.Keep = int(n)
			}
		case "fragments", "make_args":
			l, ok := v.([]any)
			if !ok {
				return fmt.Errorf("%s: want a list of strings", k)
			}
			var out []string
			for _, x := range l {
				xs, ok := x.(string)
				if !ok {
					return fmt.Errorf("%s: want a list of strings", k)
				}
				if k == "fragments" {
					xs = abs(xs)
				}
				out = append(out, xs)
			}
			if k == "fragments" {
				s.Fragments = out
			} else {
				s.MakeArgs = out
			}
		default:
			return fmt.Errorf("unknown key %q (keys: %s)", k, strings.Join(SettingsKeys, ", "))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// CheckLocalVersion accepts what a kernel release may carry: "" or a string
// starting with - or + of letters, digits, '.', '_', '-' and '+'.
func CheckLocalVersion(lv string) error {
	if lv == "" {
		return nil
	}
	if lv[0] != '-' && lv[0] != '+' {
		return fmt.Errorf("local version %q must start with - (e.g. -luks-next)", lv)
	}
	for _, c := range lv {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._-+", c)) {
			return fmt.Errorf("local version %q: only letters, digits, . _ - and +", lv)
		}
	}
	if len(lv) > 64 {
		return fmt.Errorf("local version %q is too long", lv)
	}
	return nil
}

// HookCommand fills {REL} into the initramfs hook (shell-quoted).
func HookCommand(tmpl, rel string) string {
	q := ShellQuote(rel)
	return strings.NewReplacer("{REL}", q, "{rel}", q).Replace(tmpl)
}

// ShellQuote quotes s for /bin/sh when it needs it.
func ShellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-+=/:,@%") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Template is a commented kernel.toml with the defaults.
func (s Settings) Template() string {
	return fmt.Sprintf(`# lpm kernel settings (see lpm help kernel); every key is optional.
# source_dir = %q      # downloaded tarballs
# build_root = %q      # unpacked trees and build directories (linux-VER-build-LOCAL)
# track = "stable"               # stable | longterm | mainline: install's default, upgrade's fallback
# localversion = "-luks-next"    # CONFIG_LOCALVERSION; unset = keep the base configuration's
# fragments = ["/sources/kernel-next.config"]   # applied in order on top of the base configuration
# llvm = "auto"                  # true: make LLVM=1; auto: when the base configuration was built by clang
# jobs = 0                       # make -j; 0 = number of CPUs
# make_args = []                 # e.g. ["KCFLAGS=-march=native"]
# initramfs = "mkinitramfs-luks {REL}"   # run as root after the install; must write /boot/initrd.img-REL
# grub_cfg = %q
# grub_file = %q   # lpm's own menu entries, sourced from grub.cfg
# cmdline = ""                   # "" = copy the command line of grub.cfg's default entry
# keep = 2                       # lpm kernel clean keeps this many per local version
# snapshot = true                # snapshots before and after install and remove
# verify = "signature"           # signature: sha256sums.asc and the developer's .tar.sign; sha256: only the first
`, s.SourceDir, s.BuildRoot, s.GrubCfg, s.GrubFile)
}
