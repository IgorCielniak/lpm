package kernelcmd

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/IgorCielniak/lpm/internal/fsx"
	"github.com/IgorCielniak/lpm/internal/kernel"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func sameDevice(a, b string) bool {
	var x, y syscall.Stat_t
	if syscall.Stat(a, &x) != nil || syscall.Stat(b, &y) != nil {
		return true
	}
	return x.Dev == y.Dev
}

// writeGrub rewrites lpm's GRUB file from the state, checked with
// grub-script-check; offer says whether to offer adding the hook line.
func (k *kernelCtx) writeGrub(offer bool) error {
	st, err := k.loadState()
	if err != nil {
		return err
	}
	return k.writeGrubState(st, offer)
}

func (k *kernelCtx) writeGrubState(st *kernel.State, offer bool) error {
	entries := st.Entries()
	text := kernel.GrubFile(entries)
	if len(entries) > 0 { // grub-script-check rejects a file of comments only
		if ran, err := kernel.ScriptCheck(text); err != nil {
			return fmt.Errorf("the generated %s does not pass: %w", k.p.GrubFile, err)
		} else if !ran {
			k.a.Env.Logf("grub-script-check is not installed; %s is not checked", k.p.GrubFile)
		}
	}
	if k.dry {
		fmt.Printf("would write %s:\n%s", k.p.GrubFile, text)
	} else {
		if err := os.MkdirAll(filepath.Dir(k.p.GrubFile), 0o755); err != nil {
			return err
		}
		if err := writeFileAtomic(k.p.GrubFile, []byte(text), 0o644); err != nil {
			return err
		}
	}
	cfg, err := os.ReadFile(k.p.GrubCfg)
	if err != nil {
		ui.Warn("no %s: lpm's entries are in %s, which nothing reads", k.p.GrubCfg, k.p.GrubFile)
		return nil
	}
	name := filepath.Base(k.p.GrubFile)
	if kernel.HookedName(string(cfg), name) {
		return nil
	}
	fmt.Printf("%s does not read %s yet. This line at its end adds lpm's kernels to the menu:\n\n  %s\n\n", k.p.GrubCfg, name, kernel.HookLine(name))
	if !offer || k.dry {
		fmt.Println("(sudo lpm kernel grub --hook adds it, after a backup)")
		return nil
	}
	if !ui.Confirm("Add it to " + k.p.GrubCfg + " (a backup is made first)?") {
		fmt.Println("(sudo lpm kernel grub --hook adds it later)")
		return nil
	}
	return k.addHook()
}

func (k *kernelCtx) addHook() error {
	cfg, err := os.ReadFile(k.p.GrubCfg)
	if err != nil {
		return err
	}
	name := filepath.Base(k.p.GrubFile)
	if kernel.HookedName(string(cfg), name) {
		ui.Info("%s reads %s already", k.p.GrubCfg, name)
		return nil
	}
	return k.changeGrubCfg(kernel.AddHook(string(cfg), name), "added the line that reads "+name)
}

// changeGrubCfg replaces grub.cfg after checking the new text and backing up
// the old one.
func (k *kernelCtx) changeGrubCfg(text, what string) error {
	if ran, err := kernel.ScriptCheck(text); err != nil {
		return fmt.Errorf("the changed grub.cfg does not pass (nothing written): %w", err)
	} else if !ran {
		ui.Warn("grub-script-check is not installed: the change to grub.cfg is not checked")
	}
	if k.dry {
		fmt.Printf("would change %s: %s\n", k.p.GrubCfg, what)
		return nil
	}
	fi, err := os.Stat(k.p.GrubCfg)
	if err != nil {
		return err
	}
	backup := k.p.GrubCfg + ".lpm-" + time.Now().Format("20060102-150405")
	if err := fsx.CopyFile(k.p.GrubCfg, backup); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	os.Chmod(backup, fi.Mode().Perm())
	if err := writeFileAtomic(k.p.GrubCfg, []byte(text), fi.Mode().Perm()); err != nil {
		return err
	}
	ui.Info("%s: %s (backup: %s)", k.p.GrubCfg, what, backup)
	return nil
}

func (k *kernelCtx) cmdDefault(args []string) error {
	m := k.menu()
	if m == nil {
		return fmt.Errorf("no %s", k.p.GrubCfg)
	}
	if len(args) == 0 {
		e := k.defaultEntry(m)
		if e == nil {
			return errors.New("GRUB's default entry is not known")
		}
		fmt.Printf("%s (%q, entry %s, %s)\n", ui.Bold(cmp.Or(e.Release(), "?")), e.Title, e.Index, e.File)
		return nil
	}
	if len(args) != 1 {
		return errors.New("usage: lpm kernel default [RELEASE]")
	}
	if err := k.needRoot("default"); err != nil {
		return err
	}
	rel := args[0]
	e, err := k.menuEntryFor(m, rel)
	if err != nil {
		return err
	}
	value := cmp.Or(e.ID, e.Path)
	cfg, err := os.ReadFile(k.p.GrubCfg)
	if err != nil {
		return err
	}
	text, err := kernel.SetDefault(string(cfg), value)
	if err != nil {
		return err
	}
	if cur := k.defaultEntry(m); cur != nil && cur.Release() == rel && m.Default == value {
		ui.Info("%s is the default already", rel)
		return nil
	}
	fmt.Printf("GRUB default → %s (set default=%s in %s)\n", ui.Bold(rel), kernel.GrubQuote(value), k.p.GrubCfg)
	if k.dry || !ui.Confirm("Change it (a backup is made first)?") {
		return nil
	}
	return k.changeGrubCfg(text, "default is now "+value)
}

// menuEntryFor finds the GRUB menu entry that boots rel (lpm's own first) and
// checks its kernel image is there.
func (k *kernelCtx) menuEntryFor(m *kernel.Menu, rel string) (*kernel.MenuEntry, error) {
	entries := m.Find(rel)
	if len(entries) == 0 {
		if st, err := k.loadState(); err == nil && st.Find(rel) != nil && !m.Hooked {
			return nil, fmt.Errorf("%s's entry is in %s, which grub.cfg does not read yet (sudo lpm kernel grub --hook)", rel, k.p.GrubFile)
		}
		return nil, fmt.Errorf("no GRUB menu entry boots %s (lpm kernel list)", rel)
	}
	e := entries[0]
	for _, x := range entries { // lpm's entry first, then the first in grub.cfg
		if x.ID == kernel.EntryID(rel) {
			e = x
		}
	}
	if len(entries) > 1 {
		ui.Info("%d entries boot %s; using %q", len(entries), rel, e.Title)
	}
	if !fileExists(filepath.Join(k.p.Boot, "vmlinuz-"+rel)) {
		return nil, fmt.Errorf("%s has no kernel image in %s", rel, k.p.Boot)
	}
	return e, nil
}

func (k *kernelCtx) cmdGrub() error {
	m := k.menu()
	if m == nil {
		return fmt.Errorf("no %s", k.p.GrubCfg)
	}
	st, err := k.loadState()
	if err != nil {
		return err
	}
	name := filepath.Base(k.p.GrubFile)
	fmt.Printf("grub.cfg   %s\n", k.p.GrubCfg)
	fmt.Printf("lpm's file %s (%d entr%s)\n", k.p.GrubFile, len(st.Entries()), map[bool]string{true: "y", false: "ies"}[len(st.Entries()) == 1])
	if m.Hooked {
		fmt.Printf("hooked     %s grub.cfg reads it\n", ui.Mark(true))
	} else {
		fmt.Printf("hooked     %s grub.cfg does not read it; the line to add:\n  %s\n", ui.Mark(false), kernel.HookLine(name))
	}
	if e := k.defaultEntry(m); e != nil {
		fmt.Printf("default    %s (%q)\n", cmp.Or(e.Release(), "?"), e.Title)
	}
	w := ui.Table(os.Stdout)
	for _, e := range m.Entries {
		fmt.Fprintf(w, "  %s\t%s\t%s\t%s\n", e.Index, e.Title, cmp.Or(e.Release(), "-"), ui.Dim(e.File))
	}
	w.Flush()
	if err := k.needRoot("grub"); err != nil {
		if k.a.Opts.Bool("hook") || k.a.Opts.Bool("write") {
			return err
		}
		return nil
	}
	if k.a.Opts.Bool("write") {
		if err := k.writeGrub(false); err != nil {
			return err
		}
	}
	if k.a.Opts.Bool("hook") {
		if !m.Hooked {
			fmt.Printf("Add to the end of %s:\n  %s\n", k.p.GrubCfg, kernel.HookLine(name))
			if !k.dry && !ui.Confirm("Proceed (a backup is made first)?") {
				return nil
			}
		}
		return k.addHook()
	}
	return nil
}

// grubEnvPath is grubenv next to grub.cfg (GRUB's ${prefix}/grubenv).
func (k *kernelCtx) grubEnvPath() string { return filepath.Join(filepath.Dir(k.p.GrubCfg), "grubenv") }

// cmdTry boots a kernel once (lpm kernel try REL): grubenv's lpm_next names
// its entry; lpm's GRUB file makes it the default and clears it in grubenv
// before booting it.
func (k *kernelCtx) cmdTry(args []string) error {
	m := k.menu()
	if m == nil {
		return fmt.Errorf("no %s", k.p.GrubCfg)
	}
	envPath := k.grubEnvPath()
	envB, _ := os.ReadFile(envPath)
	next := kernel.EnvGet(string(envB), "lpm_next")
	if len(args) == 0 && !k.a.Opts.Bool("cancel") {
		if next == "" {
			fmt.Println("the next boot is GRUB's default (no lpm kernel try pending)")
		} else {
			fmt.Printf("the next boot is %s, once (lpm kernel try --cancel undoes it)\n", ui.Bold(next))
		}
		return nil
	}
	if err := k.needRoot("try"); err != nil {
		return err
	}
	if k.a.Opts.Bool("cancel") {
		if next == "" {
			ui.Info("no lpm kernel try pending")
			return nil
		}
		return k.writeGrubEnv(envPath, string(envB), "", "no kernel try pending; the next boot is GRUB's default")
	}
	if len(args) != 1 {
		return errors.New("usage: lpm kernel try [RELEASE] [--cancel]")
	}
	rel := args[0]
	if !m.Hooked {
		return fmt.Errorf("grub.cfg does not read %s, where the code that boots a kernel once is (sudo lpm kernel grub --hook)", filepath.Base(k.p.GrubFile))
	}
	gf, err := os.ReadFile(k.p.GrubFile)
	if err != nil || !strings.Contains(string(gf), "load_env lpm_next") {
		return fmt.Errorf("%s does not have the code that boots a kernel once yet (sudo lpm kernel grub --write)", k.p.GrubFile)
	}
	if k.root == "" { // a fake system (tests) is wherever the test's temporary directory is
		if err := grubCanWrite(filepath.Dir(envPath)); err != nil {
			return err
		}
	}
	e, err := k.menuEntryFor(m, rel)
	if err != nil {
		return err
	}
	value := cmp.Or(e.ID, e.Path)
	if cur := k.defaultEntry(m); cur != nil && cur.Release() == rel {
		ui.Info("%s is GRUB's default already: it boots anyway", rel)
		return nil
	}
	fmt.Printf("next boot only → %s (%q); the boot after it is GRUB's default again\n", ui.Bold(rel), e.Title)
	if k.dry || !ui.Confirm("Boot it once at the next boot?") {
		return nil
	}
	return k.writeGrubEnv(envPath, string(envB), value, "the next boot is "+rel+", once (then lpm kernel default "+rel+" keeps it)")
}

func (k *kernelCtx) writeGrubEnv(path, env, value, done string) error {
	text, err := kernel.EnvSet(env, "lpm_next", value)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := writeFileAtomic(path, []byte(text), mode); err != nil {
		return err
	}
	ui.Info("%s", done)
	return nil
}

// grubCanWrite refuses directories where GRUB's save_env cannot write grubenv
// (btrfs, or a device-mapper, RAID or LVM device): lpm_next would never be
// cleared, and the kernel tried would stay the default.
func grubCanWrite(dir string) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return err
	}
	const btrfsMagic, zfsMagic = 0x9123683E, 0x2FC12FC1
	if t := uint32(st.Type); t == btrfsMagic || t == zfsMagic { // Type is int32 on 32-bit systems
		return fmt.Errorf("%s is on btrfs or ZFS, where GRUB cannot write grubenv: lpm kernel try needs /boot on a plain filesystem", dir)
	}
	if src := mountSource(dir); strings.HasPrefix(src, "/dev/mapper/") || strings.HasPrefix(src, "/dev/dm-") || strings.HasPrefix(src, "/dev/md") {
		return fmt.Errorf("%s is on %s (device-mapper/RAID), where GRUB cannot write grubenv: lpm kernel try needs /boot on a plain partition", dir, src)
	}
	return nil
}

// mountSource is the device of the mount that holds dir (/proc/self/mountinfo).
func mountSource(dir string) string {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	dir, _ = filepath.EvalSymlinks(dir)
	best, src := "", ""
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 10 {
			continue
		}
		mp := f[4]
		sep := 6
		for sep < len(f) && f[sep] != "-" {
			sep++
		}
		if sep+2 >= len(f) {
			continue
		}
		if (dir == mp || strings.HasPrefix(dir, strings.TrimSuffix(mp, "/")+"/")) && len(mp) >= len(best) {
			best, src = mp, f[sep+2]
		}
	}
	return src
}
