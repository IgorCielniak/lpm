package sysnap

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/IgorCielniak/lpm/internal/btrfs"
	"github.com/IgorCielniak/lpm/internal/kconfig"
)

// Booting a snapshot (lpm's own backend; snap(1) and grub-btrfs have their
// own menus): a read-only snapshot cannot be booted as it is, so lpm makes a
// writable copy, lpm-boot next to the snapshots, points the / line of that
// copy's fstab at it, and writes one GRUB menu entry into
// GRUBDIR/lpm-snapshot.cfg: the running kernel's entry from grub.cfg with
// rootflags=subvol= changed. lpm never edits grub.cfg: on grub-mkconfig
// systems it installs a /etc/grub.d hook that sources the file (run
// update-grub once); elsewhere it shows the lines to add.

// BootName is the writable copy that is booted.
const BootName = "lpm-boot"

// BootCfg is the GRUB file with the menu entry.
const BootCfg = "lpm-snapshot.cfg"

// GrubHook is the snippet that makes grub.cfg read BootCfg when it exists.
const GrubHook = `if [ -n "${config_directory}" ]; then lpm_dir="${config_directory}"; else lpm_dir="${prefix}"; fi
if [ -f "${lpm_dir}/` + BootCfg + `" ]; then source "${lpm_dir}/` + BootCfg + `"; fi`

// BootPaths are the system locations boot planning reads (tests change them).
type BootPaths struct {
	Proc   string // /proc
	Boot   string // /boot
	GrubD  string // /etc/grub.d
	Fstab  string // relative to the booted tree: etc/fstab
	Kernel string // release of the running kernel ("" = uname -r)
}

// DefaultBootPaths are the real ones.
func DefaultBootPaths() BootPaths {
	return BootPaths{Proc: "/proc", Boot: "/boot", GrubD: "/etc/grub.d", Fstab: "etc/fstab"}
}

// BootPlan says what Boot will do.
type BootPlan struct {
	Snapshot   string   // the snapshot booted (its path)
	Copy       string   // the writable copy (path on this system)
	SubvolPath string   // the copy's path from the filesystem top, for rootflags
	GrubCfg    string   // grub.cfg the entry was taken from
	CfgFile    string   // GRUBDIR/lpm-snapshot.cfg
	Entry      string   // its content
	HookFile   string   // /etc/grub.d/42_lpm_snapshot to install ("" = none)
	Hooked     bool     // grub.cfg already reads CfgFile
	Warnings   []string // e.g. no modules for the kernel in the snapshot
}

type mountEntry struct{ root, point, fstype string }

func readMountinfo(proc string) ([]mountEntry, error) {
	f, err := os.Open(filepath.Join(proc, "self/mountinfo"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	var out []mountEntry
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		left, right, ok := strings.Cut(sc.Text(), " - ")
		lf, rf := strings.Fields(left), strings.Fields(right)
		if !ok || len(lf) < 5 || len(rf) < 1 {
			continue
		}
		out = append(out, mountEntry{root: unescape.Replace(lf[3]), point: unescape.Replace(lf[4]), fstype: rf[0]})
	}
	return out, sc.Err()
}

// subvolPath returns the path of dir from the top of its btrfs filesystem,
// using the mount that holds it.
func subvolPath(mounts []mountEntry, dir string) (string, error) {
	var best *mountEntry
	for i := range mounts {
		m := &mounts[i]
		if m.point == dir || m.point == "/" || strings.HasPrefix(dir, m.point+"/") {
			if best == nil || len(m.point) >= len(best.point) {
				best = m
			}
		}
	}
	if best == nil || best.fstype != "btrfs" {
		return "", fmt.Errorf("%s is not on a mounted btrfs", dir)
	}
	rel, err := filepath.Rel(best.point, dir)
	if err != nil {
		return "", err
	}
	return filepath.Clean(filepath.Join("/", best.root, rel)), nil
}

// grubCfg finds grub.cfg under the boot directory.
func grubCfg(boot string) (string, error) {
	for _, d := range []string{"grub", "grub2"} {
		p := filepath.Join(boot, d, "grub.cfg")
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("no grub.cfg in %s/grub or %s/grub2 (lpm boots snapshots with GRUB only)", boot, boot)
}

// stripDevice turns "(hd0,gpt2)/vmlinuz" into "/vmlinuz".
func stripDevice(p string) string {
	if strings.HasPrefix(p, "(") {
		if i := strings.IndexByte(p, ')'); i > 0 {
			return p[i+1:]
		}
	}
	return p
}

// findEntry returns the body of the first menuentry in cfg whose linux line
// loads image, and that line.
func findEntry(cfg, image string) (body []string, linux int, err error) {
	lines := strings.Split(cfg, "\n")
	image = stripDevice(image)
	for i := 0; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(t, "menuentry ") || !strings.HasSuffix(t, "{") {
			continue
		}
		depth, j := 1, i+1
		var b []string
		li := -1
		for ; j < len(lines) && depth > 0; j++ {
			s := strings.TrimSpace(lines[j])
			depth += strings.Count(s, "{") - strings.Count(s, "}")
			if depth <= 0 {
				break
			}
			f := strings.Fields(s)
			if len(f) >= 2 && (f[0] == "linux" || f[0] == "linuxefi" || f[0] == "linux16") && stripDevice(f[1]) == image {
				li = len(b)
			}
			b = append(b, s)
		}
		if li >= 0 {
			return b, li, nil
		}
		i = j
	}
	return nil, 0, fmt.Errorf("no menu entry in grub.cfg loads %s (the running kernel)", image)
}

var rootflagsRE = regexp.MustCompile(`(^|\s)rootflags=(\S*)`)

// setRootSubvol sets subvol= in the rootflags of a kernel command line.
func setRootSubvol(line, subvol string) string {
	if m := rootflagsRE.FindStringSubmatchIndex(line); m != nil {
		var keep []string
		for _, o := range strings.Split(line[m[4]:m[5]], ",") {
			if o != "" && !strings.HasPrefix(o, "subvol=") && !strings.HasPrefix(o, "subvolid=") {
				keep = append(keep, o)
			}
		}
		keep = append(keep, "subvol="+subvol)
		return line[:m[4]] + strings.Join(keep, ",") + line[m[5]:]
	}
	return line + " rootflags=subvol=" + subvol
}

// fstabForCopy rewrites the btrfs / line of an fstab to mount subvol.
func fstabForCopy(fstab, subvol string) (string, bool) {
	lines := strings.Split(fstab, "\n")
	changed := false
	for i, l := range lines {
		f := strings.Fields(l)
		if len(f) < 4 || strings.HasPrefix(f[0], "#") || f[1] != "/" || f[2] != "btrfs" {
			continue
		}
		var opts []string
		for _, o := range strings.Split(f[3], ",") {
			if !strings.HasPrefix(o, "subvol=") && !strings.HasPrefix(o, "subvolid=") {
				opts = append(opts, o)
			}
		}
		f[3] = strings.Join(append(opts, "subvol="+subvol), ",")
		lines[i] = strings.Join(f, "\t")
		changed = true
	}
	return strings.Join(lines, "\n"), changed
}

// PlanBoot works out how to boot snapshot name; nothing is changed.
func (m *Manager) PlanBoot(name string, bp BootPaths) (*BootPlan, error) {
	switch m.Kind {
	case Snap:
		return nil, errors.New("snapshots here are made by snap(1): boot them from its GRUB menu (snap help)")
	case Snapper:
		return nil, errors.New("snapshots here are made by snapper: boot them with grub-btrfs or snapper's own tools")
	case None:
		return nil, errors.New("no snapshots: " + m.Reason)
	}
	if !nameRE.MatchString(name) {
		return nil, fmt.Errorf("%s is not an lpm snapshot (lpm snapshots list)", name)
	}
	p := &BootPlan{Snapshot: filepath.Join(m.Dir, name), Copy: filepath.Join(m.Dir, BootName)}
	if !btrfs.IsSubvolume(p.Snapshot) {
		return nil, fmt.Errorf("no snapshot %s", p.Snapshot)
	}
	mounts, err := readMountinfo(bp.Proc)
	if err != nil {
		return nil, err
	}
	if p.SubvolPath, err = subvolPath(mounts, p.Copy); err != nil {
		return nil, err
	}
	if runningFromCopy(mounts, m.Root) {
		return nil, fmt.Errorf("the system is running from %s; boot the normal entry before booting another snapshot", BootName)
	}
	if a, err1 := btrfs.FSID(m.Root); err1 == nil {
		if b, err2 := btrfs.FSID(m.Dir); err2 == nil && a != b {
			return nil, fmt.Errorf("%s is on another filesystem than /; it cannot be booted", m.Dir)
		}
	}
	cmdline, err := os.ReadFile(filepath.Join(bp.Proc, "cmdline"))
	if err != nil {
		return nil, err
	}
	image := ""
	for _, f := range strings.Fields(string(cmdline)) {
		if v, ok := strings.CutPrefix(f, "BOOT_IMAGE="); ok {
			image = v
		}
	}
	if image == "" {
		return nil, errors.New("the kernel was not booted by GRUB (no BOOT_IMAGE= on its command line)")
	}
	if p.GrubCfg, err = grubCfg(bp.Boot); err != nil {
		return nil, err
	}
	cfg, err := os.ReadFile(p.GrubCfg)
	if err != nil {
		return nil, err
	}
	body, li, err := findEntry(string(cfg), image)
	if err != nil {
		return nil, err
	}
	body[li] = setRootSubvol(body[li], p.SubvolPath)
	var b strings.Builder
	fmt.Fprintf(&b, "# written by lpm snapshots boot; lpm snapshots boot --clear removes it\n")
	fmt.Fprintf(&b, "menuentry 'lpm snapshot %s' --id lpm-snapshot {\n", name)
	for _, l := range body {
		fmt.Fprintf(&b, "\t%s\n", l)
	}
	b.WriteString("}\n")
	p.Entry = b.String()
	p.CfgFile = filepath.Join(filepath.Dir(p.GrubCfg), BootCfg)
	p.Hooked = strings.Contains(string(cfg), BootCfg)
	if !p.Hooked {
		if fi, err := os.Stat(bp.GrubD); err == nil && fi.IsDir() {
			p.HookFile = filepath.Join(bp.GrubD, "42_lpm_snapshot")
		}
	}
	rel := bp.Kernel
	if rel == "" {
		rel = kconfig.Release()
	}
	found := false
	for _, d := range []string{"lib/modules", "usr/lib/modules"} {
		if _, err := os.Stat(filepath.Join(p.Snapshot, d, rel)); err == nil {
			found = true
		}
	}
	if !found {
		p.Warnings = append(p.Warnings, fmt.Sprintf("the snapshot has no modules for kernel %s (taken before it was installed?): drivers built as modules will be missing", rel))
	}
	if _, err := os.Stat(filepath.Join(p.Snapshot, bp.Fstab)); err != nil {
		p.Warnings = append(p.Warnings, "the snapshot has no "+bp.Fstab)
	}
	return p, nil
}

// HookScript is the /etc/grub.d script that adds GrubHook to grub.cfg.
const HookScript = "#!/bin/sh\n# installed by lpm: boot entries of lpm snapshots (lpm snapshots boot)\ncat <<'EOF'\n" + GrubHook + "\nEOF\n"

// Boot carries out a plan: the writable copy (replacing an earlier one), its
// fstab, the GRUB file and, on grub-mkconfig systems, the hook script.
func (m *Manager) Boot(p *BootPlan, bp BootPaths) error {
	if btrfs.IsSubvolume(p.Copy) {
		if err := btrfs.Delete(p.Copy); err != nil {
			return err
		}
	}
	if err := btrfs.Snapshot(p.Snapshot, p.Copy, false); err != nil {
		return err
	}
	fstab := filepath.Join(p.Copy, bp.Fstab)
	if data, err := os.ReadFile(fstab); err == nil {
		if out, changed := fstabForCopy(string(data), p.SubvolPath); changed {
			if err := os.WriteFile(fstab, []byte(out), 0o644); err != nil {
				return err
			}
		}
	}
	if err := writeAtomic(p.CfgFile, []byte(p.Entry), 0o644); err != nil {
		return err
	}
	if p.HookFile != "" {
		if err := writeAtomic(p.HookFile, []byte(HookScript), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// ClearBoot removes the writable copy and the GRUB entry (the hook stays:
// without the file it adds nothing).
func (m *Manager) ClearBoot(bp BootPaths) error {
	if cfg, err := grubCfg(bp.Boot); err == nil {
		if err := os.Remove(filepath.Join(filepath.Dir(cfg), BootCfg)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	c := filepath.Join(m.Dir, BootName)
	if btrfs.IsSubvolume(c) {
		return btrfs.Delete(c)
	}
	return nil
}

// runningFromCopy reports whether root is mounted from a boot copy. Seen from
// inside the copy, the snapshot directory is an empty placeholder (snapshots
// do not include nested subvolumes), so the mount's own path decides.
func runningFromCopy(mounts []mountEntry, root string) bool {
	p, err := subvolPath(mounts, root)
	return err == nil && filepath.Base(p) == BootName
}

// BootedCopy reports whether the running system is a writable boot copy.
func BootedCopy(proc, root string) bool {
	mounts, err := readMountinfo(proc)
	return err == nil && runningFromCopy(mounts, root)
}

func writeAtomic(p string, data []byte, mode os.FileMode) error {
	tmp := p + ".lpm-tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
