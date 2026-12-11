// Package native detects the host's own package manager and drives it.
package native

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// OSRelease holds the fields of /etc/os-release lpm cares about.
type OSRelease struct {
	ID, IDLike, Name, VersionID, PrettyName, Variant string
	Codename                                         string // VERSION_CODENAME (or UBUNTU_CODENAME)
}

// ReadOSRelease parses /etc/os-release (or /usr/lib/os-release).
func ReadOSRelease(root string) OSRelease {
	return readOSRelease(root+"/etc/os-release", root+"/usr/lib/os-release")
}

// ReadOSReleaseFile parses one os-release file.
func ReadOSReleaseFile(path string) OSRelease { return readOSRelease(path) }

func readOSRelease(paths ...string) OSRelease {
	var r OSRelease
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			k, v, ok := strings.Cut(sc.Text(), "=")
			if !ok {
				continue
			}
			v = strings.Trim(v, `"'`)
			switch k {
			case "ID":
				r.ID = v
			case "ID_LIKE":
				r.IDLike = v
			case "NAME":
				r.Name = v
			case "VERSION_ID":
				r.VersionID = v
			case "PRETTY_NAME":
				r.PrettyName = v
			case "VARIANT_ID":
				r.Variant = v
			case "VERSION_CODENAME":
				r.Codename = v
			case "UBUNTU_CODENAME":
				if r.Codename == "" {
					r.Codename = v
				}
			}
		}
		f.Close()
		break
	}
	return r
}

// Manager describes how to drive one package manager.
type Manager struct {
	Name      string // apt, dnf, yum, zypper, pacman, apk, xbps, emerge, eopkg, pkg, nix, rpm-ostree, swupd
	Family    string // deb, rpm, pacman, apk, xbps, other — matches lpm backends
	Bin       string // main binary
	NeedsRoot bool
	Immutable bool   // changes need a reboot / declarative config
	Note      string // hint shown to the user

	install, remove, update, upgrade, search, info []string
	hasCmd                                         []string // exit 0 if package exists in repos
	installedCmd                                   []string // exit 0 if package installed
	listCmd                                        []string // one installed package name per line
	yes                                            []string
}

func (m *Manager) String() string { return m.Name }

var managers = map[string]*Manager{
	"apt": {Name: "apt", Family: "deb", Bin: "apt-get", NeedsRoot: true,
		install: []string{"apt-get", "install"}, remove: []string{"apt-get", "remove"},
		update: []string{"apt-get", "update"}, upgrade: []string{"apt-get", "upgrade"},
		search: []string{"apt-cache", "search"}, info: []string{"apt-cache", "show"},
		hasCmd: []string{"apt-cache", "show", "--no-all-versions"}, installedCmd: []string{"dpkg", "-s"},
		listCmd: []string{"sh", "-c", `dpkg-query -W -f='${db:Status-Abbrev} ${Package}\n' | awk '$1=="ii"{print $2}'`}, yes: []string{"-y"}},
	"dnf": {Name: "dnf", Family: "rpm", Bin: "dnf", NeedsRoot: true,
		install: []string{"dnf", "install"}, remove: []string{"dnf", "remove"},
		update: []string{"dnf", "makecache"}, upgrade: []string{"dnf", "upgrade"},
		search: []string{"dnf", "search"}, info: []string{"dnf", "info"},
		hasCmd: []string{"dnf", "-q", "info"}, installedCmd: []string{"rpm", "-q"},
		listCmd: []string{"rpm", "-qa", "--qf", "%{NAME}\\n"}, yes: []string{"-y"}},
	"yum": {Name: "yum", Family: "rpm", Bin: "yum", NeedsRoot: true,
		install: []string{"yum", "install"}, remove: []string{"yum", "remove"},
		update: []string{"yum", "makecache"}, upgrade: []string{"yum", "update"},
		search: []string{"yum", "search"}, info: []string{"yum", "info"},
		hasCmd: []string{"yum", "-q", "info"}, installedCmd: []string{"rpm", "-q"},
		listCmd: []string{"rpm", "-qa", "--qf", "%{NAME}\\n"}, yes: []string{"-y"}},
	"zypper": {Name: "zypper", Family: "rpm", Bin: "zypper", NeedsRoot: true,
		install: []string{"zypper", "--non-interactive", "install"}, remove: []string{"zypper", "--non-interactive", "remove"},
		update: []string{"zypper", "refresh"}, upgrade: []string{"zypper", "--non-interactive", "update"},
		search: []string{"zypper", "search"}, info: []string{"zypper", "info"},
		hasCmd: []string{"zypper", "--quiet", "info"}, installedCmd: []string{"rpm", "-q"},
		listCmd: []string{"rpm", "-qa", "--qf", "%{NAME}\\n"}},
	"pacman": {Name: "pacman", Family: "pacman", Bin: "pacman", NeedsRoot: true,
		install: []string{"pacman", "-S", "--needed"}, remove: []string{"pacman", "-R"},
		update: []string{"pacman", "-Sy"}, upgrade: []string{"pacman", "-Syu"},
		search: []string{"pacman", "-Ss"}, info: []string{"pacman", "-Si"},
		hasCmd: []string{"pacman", "-Si"}, installedCmd: []string{"pacman", "-Q"},
		listCmd: []string{"pacman", "-Qq"}, yes: []string{"--noconfirm"}},
	"apk": {Name: "apk", Family: "apk", Bin: "apk", NeedsRoot: true,
		install: []string{"apk", "add"}, remove: []string{"apk", "del"},
		update: []string{"apk", "update"}, upgrade: []string{"apk", "upgrade"},
		search: []string{"apk", "search"}, info: []string{"apk", "info", "-a"},
		hasCmd: []string{"sh", "-c", `apk search -x "$0" | grep -q .`}, installedCmd: []string{"apk", "info", "-e"},
		listCmd: []string{"apk", "info"}},
	"xbps": {Name: "xbps", Family: "xbps", Bin: "xbps-install", NeedsRoot: true,
		install: []string{"xbps-install"}, remove: []string{"xbps-remove"},
		update: []string{"xbps-install", "-S"}, upgrade: []string{"xbps-install", "-Su"},
		search: []string{"xbps-query", "-Rs"}, info: []string{"xbps-query", "-R"},
		hasCmd: []string{"xbps-query", "-R"}, installedCmd: []string{"xbps-query"},
		listCmd: []string{"sh", "-c", "xbps-query -l | awk '{print $2}' | sed 's/-[^-]*$//'"}, yes: []string{"-y"}},
	"emerge": {Name: "emerge", Family: "other", Bin: "emerge", NeedsRoot: true,
		install: []string{"emerge", "--noreplace"}, remove: []string{"emerge", "--depclean"},
		update: []string{"emerge", "--sync"}, upgrade: []string{"emerge", "-uDN", "@world"},
		search: []string{"emerge", "--search"}, info: []string{"emerge", "--search"},
		hasCmd: []string{"sh", "-c", `emerge -p "$0" >/dev/null 2>&1`}, installedCmd: []string{"sh", "-c", `ls -d /var/db/pkg/*/"$0"-[0-9]* >/dev/null 2>&1`},
		listCmd: []string{"sh", "-c", "ls -d /var/db/pkg/*/* | sed 's#.*/##; s/-[0-9].*//'"}},
	"eopkg": {Name: "eopkg", Family: "other", Bin: "eopkg", NeedsRoot: true,
		install: []string{"eopkg", "install"}, remove: []string{"eopkg", "remove"},
		update: []string{"eopkg", "update-repo"}, upgrade: []string{"eopkg", "upgrade"},
		search: []string{"eopkg", "search"}, info: []string{"eopkg", "info"},
		hasCmd: []string{"eopkg", "info"}, installedCmd: []string{"sh", "-c", `eopkg list-installed | grep -q "^$0 "`},
		listCmd: []string{"sh", "-c", "eopkg list-installed | awk '{print $1}'"}, yes: []string{"-y"}},
	"pkg": {Name: "pkg", Family: "deb", Bin: "pkg", NeedsRoot: false,
		install: []string{"pkg", "install"}, remove: []string{"pkg", "uninstall"},
		update: []string{"pkg", "update"}, upgrade: []string{"pkg", "upgrade"},
		search: []string{"pkg", "search"}, info: []string{"pkg", "show"},
		hasCmd: []string{"apt-cache", "show"}, installedCmd: []string{"dpkg", "-s"},
		listCmd: []string{"sh", "-c", `dpkg-query -W -f='${db:Status-Abbrev} ${Package}\n' | awk '$1=="ii"{print $2}'`}, yes: []string{"-y"}},
	"nix": {Name: "nix", Family: "other", Bin: "nix", NeedsRoot: false,
		install: []string{"sh", "-c", `for p; do nix profile install "nixpkgs#$p" || exit 1; done`, "nix-install"},
		remove:  []string{"sh", "-c", `for p; do nix profile remove "$p" || exit 1; done`, "nix-remove"},
		update:  []string{"true"}, upgrade: []string{"nix", "profile", "upgrade", "--all"},
		search: []string{"nix", "search", "nixpkgs"}, info: []string{"nix", "search", "nixpkgs"},
		hasCmd: []string{"sh", "-c", `nix eval --raw "nixpkgs#$0.name" >/dev/null 2>&1`}, installedCmd: []string{"sh", "-c", `nix profile list | grep -q "$0"`},
		listCmd: []string{"sh", "-c", "nix profile list --json 2>/dev/null | tr ',' '\\n' | sed -n 's/.*\"\\([^\"]*\\)\":{\"active.*/\\1/p'"}},
	"rpm-ostree": {Name: "rpm-ostree", Family: "rpm", Bin: "rpm-ostree", NeedsRoot: true, Immutable: true,
		Note:    "image-based system: changes apply after a reboot",
		install: []string{"rpm-ostree", "install"}, remove: []string{"rpm-ostree", "uninstall"},
		update: []string{"rpm-ostree", "refresh-md"}, upgrade: []string{"rpm-ostree", "upgrade"},
		search: []string{"rpm-ostree", "search"}, info: []string{"rpm", "-qi"},
		hasCmd: []string{"sh", "-c", "true"}, installedCmd: []string{"rpm", "-q"},
		listCmd: []string{"rpm", "-qa", "--qf", "%{NAME}\\n"}, yes: []string{"-y"}},
	"swupd": {Name: "swupd", Family: "other", Bin: "swupd", NeedsRoot: true,
		install: []string{"swupd", "bundle-add"}, remove: []string{"swupd", "bundle-remove"},
		update: []string{"true"}, upgrade: []string{"swupd", "update"},
		search: []string{"swupd", "search"}, info: []string{"swupd", "bundle-info"},
		hasCmd: []string{"swupd", "bundle-info"}, installedCmd: []string{"sh", "-c", `swupd bundle-list | grep -qx "$0"`},
		listCmd: []string{"swupd", "bundle-list"}},
}

// ByName returns a manager definition.
func ByName(n string) *Manager { return managers[n] }

var idMap = map[string]string{
	"debian": "apt", "ubuntu": "apt", "linuxmint": "apt", "pop": "apt", "elementary": "apt", "kali": "apt",
	"raspbian": "apt", "devuan": "apt", "zorin": "apt", "neon": "apt", "deepin": "apt", "mx": "apt",
	"fedora": "dnf", "rhel": "dnf", "centos": "dnf", "rocky": "dnf", "almalinux": "dnf", "ol": "dnf", "amzn": "dnf",
	"nobara": "dnf", "ultramarine": "dnf",
	"opensuse": "zypper", "opensuse-leap": "zypper", "opensuse-tumbleweed": "zypper", "sles": "zypper", "suse": "zypper",
	"arch": "pacman", "archarm": "pacman", "manjaro": "pacman", "endeavouros": "pacman", "garuda": "pacman",
	"artix": "pacman", "cachyos": "pacman", "steamos": "pacman", "arcolinux": "pacman",
	"alpine": "apk", "postmarketos": "apk", "chimera": "apk", "void": "xbps", "gentoo": "emerge", "funtoo": "emerge",
	"solus": "eopkg", "nixos": "nix", "clear-linux-os": "swupd",
}

// Detection is the result of Detect.
type Detection struct {
	Manager *Manager
	OS      OSRelease
	Termux  bool
	LFS     bool // Linux From Scratch: no distribution package manager; software in /opt (lpm opt)
	Reason  string
}

func lookPath(bin string) bool { _, err := exec.LookPath(bin); return err == nil }

// Detect finds the native package manager. termux forces Termux's pkg.
func Detect(termux bool) *Detection {
	if v := os.Getenv("LPM_NATIVE"); v != "" {
		if v == "none" {
			return &Detection{Reason: "disabled by LPM_NATIVE=none"}
		}
		if v == "lfs" { // tests: behave as on Linux From Scratch
			return &Detection{LFS: true, OS: ReadOSRelease(""), Reason: "LPM_NATIVE=lfs"}
		}
		if m := managers[v]; m != nil {
			return &Detection{Manager: m, Reason: "LPM_NATIVE"}
		}
	}
	if termux {
		return &Detection{Manager: managers["pkg"], Termux: true, Reason: "Termux environment"}
	}
	osr := ReadOSRelease("")
	d := &Detection{OS: osr}
	// immutable systems first: rpm-ostree based Fedora variants
	if lookPath("rpm-ostree") && fileExists("/run/ostree-booted") {
		d.Manager, d.Reason = managers["rpm-ostree"], "ostree-booted system"
		return d
	}
	// Linux From Scratch has no package manager of its own; a stray apt-get or
	// dnf binary in PATH must not be taken for one. Software lives in /opt.
	if osr.ID == "lfs" || fileExists("/etc/lfs-release") {
		d.LFS = true
		d.Reason = "Linux From Scratch: no distribution package manager; software built from source lives in /opt (lpm opt)"
		return d
	}
	ids := append([]string{osr.ID}, strings.Fields(osr.IDLike)...)
	for _, id := range ids {
		if n, ok := idMap[id]; ok {
			m := managers[n]
			if lookPath(m.Bin) {
				d.Manager, d.Reason = m, "os-release ID "+id
				if id == "nixos" {
					d.Manager = withNote(m, "NixOS: prefer declaring packages in configuration.nix")
				}
				if id == "steamos" {
					d.Manager = withNote(m, "SteamOS has a read-only /usr; run `steamos-readonly disable` first")
				}
				return d
			}
		}
	}
	for _, n := range []string{"apt", "dnf", "yum", "zypper", "pacman", "apk", "xbps", "emerge", "eopkg", "swupd", "nix"} {
		if lookPath(managers[n].Bin) {
			d.Manager, d.Reason = managers[n], "found "+managers[n].Bin+" in PATH"
			return d
		}
	}
	d.Reason = "no supported package manager found"
	return d
}

func withNote(m *Manager, note string) *Manager {
	c := *m
	c.Note = note
	return &c
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// ---------------------------------------------------------------- execution

// Escalator returns the privilege-escalation prefix ("" when not needed).
func Escalator(pref string) ([]string, error) {
	if os.Geteuid() == 0 || pref == "none" {
		return nil, nil
	}
	order := []string{"sudo", "doas", "run0", "pkexec"}
	if pref != "" && pref != "auto" {
		order = []string{pref}
	}
	for _, e := range order {
		if lookPath(e) {
			return []string{e}, nil
		}
	}
	return nil, errors.New("root required but no sudo/doas/run0/pkexec found")
}

// Runner executes manager commands.
type Runner struct {
	M        *Manager
	Escalate string
	Yes      bool
	DryRun   bool
	Out      *os.File
	// Before runs before an action that changes the system (install, remove,
	// upgrade): lpm takes a btrfs snapshot there.
	Before func(action string)
}

func (r *Runner) argv(base []string, args []string, mutate bool) ([]string, error) {
	a := append([]string{}, base...)
	if mutate && r.Yes {
		a = append(a, r.M.yes...)
	}
	a = append(a, args...)
	if mutate && r.M.NeedsRoot {
		pre, err := Escalator(r.Escalate)
		if err != nil {
			return nil, err
		}
		a = append(pre, a...)
	}
	return a, nil
}

// Command returns the command line for an action (for display / dry-run).
func (r *Runner) Command(action string, args ...string) ([]string, error) {
	base, mutate := r.action(action)
	if base == nil {
		return nil, fmt.Errorf("%s: action %s unsupported", r.M.Name, action)
	}
	return r.argv(base, args, mutate)
}

func (r *Runner) action(a string) ([]string, bool) {
	switch a {
	case "install":
		return r.M.install, true
	case "remove":
		return r.M.remove, true
	case "update":
		return r.M.update, true
	case "upgrade":
		return r.M.upgrade, true
	case "search":
		return r.M.search, false
	case "info":
		return r.M.info, false
	}
	return nil, false
}

// Run executes an action interactively (stdio attached).
func (r *Runner) Run(action string, args ...string) error {
	argv, err := r.Command(action, args...)
	if err != nil {
		return err
	}
	if r.DryRun {
		fmt.Fprintln(r.out(), "would run:", strings.Join(argv, " "))
		return nil
	}
	if r.Before != nil && (action == "install" || action == "remove" || action == "upgrade") {
		r.Before(action)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, r.out(), os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
	}
	return nil
}

func (r *Runner) out() *os.File {
	if r.Out != nil {
		return r.Out
	}
	return os.Stdout
}

func quiet(argv []string) bool {
	cmd := exec.Command(argv[0], argv[1:]...)
	return cmd.Run() == nil
}

// Has reports whether name exists in the native repositories.
func (m *Manager) Has(name string) bool {
	if m.hasCmd == nil || !lookPath(m.hasCmd[0]) {
		return false
	}
	return quiet(append(append([]string{}, m.hasCmd...), name))
}

// IsInstalled reports whether name is installed natively.
func (m *Manager) IsInstalled(name string) bool {
	if m.installedCmd == nil || !lookPath(m.installedCmd[0]) {
		return false
	}
	return quiet(append(append([]string{}, m.installedCmd...), name))
}

// ListInstalled returns natively installed package names.
func (m *Manager) ListInstalled() ([]string, error) {
	if m.listCmd == nil {
		return nil, errors.New("unsupported")
	}
	out, err := exec.Command(m.listCmd[0], m.listCmd[1:]...).Output()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, l := range strings.Split(string(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			names = append(names, l)
		}
	}
	return names, nil
}
