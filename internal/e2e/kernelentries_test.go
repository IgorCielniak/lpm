package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestKernelRemoveEntries: a kernel with hand-written grub.cfg entries is only
// removed with --entries, which removes those entries too (after a backup);
// a kernel the snapshot menu boots is never removed; nor are entries whose
// removal would move a positional default.
func TestKernelRemoveEntries(t *testing.T) {
	sys := t.TempDir()
	boot := filepath.Join(sys, "boot")
	grub := filepath.Join(boot, "grub")
	mods := filepath.Join(sys, "usr/lib/modules")
	os.MkdirAll(grub, 0o755)
	for _, rel := range []string{"7.3.8-luks-next", "7.3.4-luks-next", "7.3.4-luks-clang"} {
		os.MkdirAll(filepath.Join(mods, rel, "kernel"), 0o755)
		for _, f := range []string{"vmlinuz-", "initrd.img-", "config-"} {
			os.WriteFile(filepath.Join(boot, f+rel), []byte("x"), 0o644)
		}
	}
	entry := func(title, rel string) string {
		return "menuentry \"" + title + "\" {\n    linux /vmlinuz-" + rel + " root=/dev/mapper/r rw\n    initrd /initrd.img-" + rel + "\n}\n"
	}
	cfg := "set default=0\nset timeout=5\n\n" + entry("LFS (7.3.8-luks-next)", "7.3.8-luks-next") + "\n" +
		entry("LFS (7.3.4-luks-clang)", "7.3.4-luks-clang") + "\n" + entry("LFS (7.3.4-luks-next)", "7.3.4-luks-next") + "\n" +
		entry("Rescue (7.3.4-luks-next)", "7.3.4-luks-next") + "\nif [ -f /grub/snapshots.cfg ]; then\n    source /grub/snapshots.cfg\nfi\n"
	grubCfg := filepath.Join(grub, "grub.cfg")
	os.WriteFile(grubCfg, []byte(cfg), 0o644)
	snaps := filepath.Join(grub, "snapshots.cfg")
	os.WriteFile(snaps, []byte("submenu \"Snapshots\" {\n    menuentry \"root-1  [7.3.4-luks-next]\" {\n        linux  /vmlinuz-7.3.4-luks-next snap.boot=root-1\n    }\n}\n"), 0o644)
	e := newEnv(t, "LPM_KERNEL_ROOT="+sys, "LPM_KERNEL_RUNNING=7.3.8-luks-next")
	read := func() string { b, _ := os.ReadFile(grubCfg); return string(b) }

	// without --entries: refused, with the way out
	out, err := e.try("kernel", "remove", "7.3.4-luks-clang", "--force", "-y")
	if err == nil || !strings.Contains(out, "--entries") {
		t.Fatalf("removed without --entries: %v\n%s", err, out)
	}
	// with it: the entry and the files go, the default stays
	out = e.run("kernel", "remove", "7.3.4-luks-clang", "--entries", "--force", "-y")
	mustContain(t, out, `grub.cfg's entry "LFS (7.3.4-luks-clang)"`)
	if strings.Contains(read(), "luks-clang") || !strings.Contains(read(), "LFS (7.3.8-luks-next)") || !strings.Contains(read(), "Rescue (7.3.4-luks-next)") {
		t.Fatalf("grub.cfg:\n%s", read())
	}
	if _, err := os.Stat(filepath.Join(boot, "vmlinuz-7.3.4-luks-clang")); err == nil {
		t.Error("the kernel image is still there")
	}
	if b, _ := filepath.Glob(grubCfg + ".lpm-*"); len(b) != 1 {
		t.Errorf("backups %v", b)
	}
	mustContain(t, e.run("kernel", "default"), "7.3.8-luks-next")

	// the snapshot menu boots 7.3.4-luks-next: never removed, even with --force
	out, err = e.try("kernel", "remove", "7.3.4-luks-next", "--entries", "--force", "-y")
	if err == nil || !strings.Contains(out, "snapshots.cfg") {
		t.Fatalf("removed a kernel the snapshot menu boots: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(boot, "vmlinuz-7.3.4-luks-next")); err != nil {
		t.Fatal("files removed after all")
	}

	// a positional default that would move: refused, nothing changed
	os.Remove(snaps)
	moved := strings.Replace(read(), "set default=0", "set default=2", 1) // 2: the rescue entry, which would go
	os.WriteFile(grubCfg, []byte(moved), 0o644)
	if out, err := e.try("kernel", "remove", "7.3.4-luks-next", "--entries", "--force", "-y"); err == nil {
		t.Fatalf("removed the default's entry:\n%s", out)
	}
	if read() != moved {
		t.Fatalf("grub.cfg changed by a refused removal:\n%s", read())
	}
	// back to the 7.3.8 default: both 7.3.4-luks-next entries go
	os.WriteFile(grubCfg, []byte(strings.Replace(moved, "set default=2", "set default=0", 1)), 0o644)
	out = e.run("kernel", "remove", "7.3.4-luks-next", "--entries", "--force", "-y")
	mustContain(t, out, `grub.cfg's entry "Rescue (7.3.4-luks-next)"`)
	if strings.Contains(read(), "7.3.4") || !strings.Contains(read(), "source /grub/snapshots.cfg") {
		t.Fatalf("grub.cfg:\n%s", read())
	}
}
