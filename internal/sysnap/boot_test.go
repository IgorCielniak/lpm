package sysnap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IgorCielniak/lpm/internal/btrfs"
)

const grubCfgText = `set default=0
menuentry 'Other' {
	linux /vmlinuz-old root=/dev/sda2 ro
}
submenu 'Advanced' {
	menuentry 'Linux 7.3' --class gnu {
		insmod btrfs
		search --no-floppy --fs-uuid --set=root 1234
		if [ x$feature = xy ]; then
			echo nested
		fi
		linux /@/boot/vmlinuz-7.3 root=UUID=abcd ro rootflags=compress=zstd,subvol=@ quiet
		initrd /@/boot/initrd-7.3
	}
}
`

func TestBootPieces(t *testing.T) {
	body, li, err := findEntry(grubCfgText, "(hd0,gpt2)/@/boot/vmlinuz-7.3")
	if err != nil {
		t.Fatal(err)
	}
	if len(body) != 7 || !strings.HasPrefix(body[li], "linux /@/boot/vmlinuz-7.3") || body[len(body)-1] != "initrd /@/boot/initrd-7.3" {
		t.Fatalf("body %q", body)
	}
	if _, _, err := findEntry(grubCfgText, "/vmlinuz-missing"); err == nil {
		t.Error("found an entry for a missing kernel")
	}
	for in, want := range map[string]string{
		"linux /k root=x rootflags=compress=zstd,subvol=@ quiet": "linux /k root=x rootflags=compress=zstd,subvol=/@/s/lpm-boot quiet",
		"linux /k root=x rootflags=subvolid=256":                 "linux /k root=x rootflags=subvol=/@/s/lpm-boot",
		"linux /k root=x ro":                                     "linux /k root=x ro rootflags=subvol=/@/s/lpm-boot",
	} {
		if got := setRootSubvol(in, "/@/s/lpm-boot"); got != want {
			t.Errorf("setRootSubvol(%q) = %q", in, got)
		}
	}
	fstab := "# comment / btrfs\nUUID=a / btrfs defaults,subvol=@,compress=zstd 0 0\nUUID=a /home btrfs subvol=@home 0 0\n"
	out, changed := fstabForCopy(fstab, "/@/s/lpm-boot")
	if !changed || !strings.Contains(out, "UUID=a\t/\tbtrfs\tdefaults,compress=zstd,subvol=/@/s/lpm-boot\t0\t0") || !strings.Contains(out, "subvol=@home") {
		t.Errorf("fstab:\n%s", out)
	}
	mounts := []mountEntry{{"/", "/", "ext4"}, {"/@", "/mnt/x", "btrfs"}, {"/@snaps", "/mnt/x/.snapshots", "btrfs"}}
	for dir, want := range map[string]string{"/mnt/x/.lpm-snapshots/lpm-boot": "/@/.lpm-snapshots/lpm-boot", "/mnt/x/.snapshots/a": "/@snaps/a", "/mnt/x": "/@"} {
		if got, err := subvolPath(mounts, dir); err != nil || got != want {
			t.Errorf("subvolPath(%s) = %s, %v", dir, got, err)
		}
	}
	if _, err := subvolPath(mounts, "/etc"); err == nil {
		t.Error("ext4 path accepted")
	}
	if !runningFromCopy([]mountEntry{{"/@/.lpm-snapshots/lpm-boot", "/", "btrfs"}}, "/") || runningFromCopy(mounts, "/mnt/x") {
		t.Error("runningFromCopy")
	}
}

// the whole flow on a real btrfs, as root (LPM_BTRFS_TEST_DIR)
func TestBootOnBtrfs(t *testing.T) {
	base := os.Getenv("LPM_BTRFS_TEST_DIR")
	if base == "" || os.Geteuid() != 0 {
		t.Skip("needs LPM_BTRFS_TEST_DIR and root")
	}
	dir, _ := os.MkdirTemp(base, "boot-")
	t.Cleanup(func() { btrfs.RemoveAll(dir) })
	root := filepath.Join(dir, "root")
	if err := btrfs.Create(root); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(root, "etc/fstab"), "UUID=a / btrfs defaults,subvol=@ 0 0\n")
	os.MkdirAll(filepath.Join(root, "lib/modules/7.3"), 0o755)
	m := &Manager{Kind: Native, Root: root, Dir: filepath.Join(root, ".lpm-snapshots"), Keep: 5, now: time.Now}
	name, err := m.createNative("before-test")
	if err != nil {
		t.Fatal(err)
	}
	proc, boot, grubd := filepath.Join(dir, "proc"), filepath.Join(dir, "boot"), filepath.Join(dir, "grub.d")
	put(t, filepath.Join(proc, "self/mountinfo"), "22 1 0:21 / / rw - ext4 /dev/sda1 rw\n36 22 0:50 /@ "+root+" rw,relatime - btrfs /dev/loop0 rw\n")
	put(t, filepath.Join(proc, "cmdline"), "BOOT_IMAGE=/@/boot/vmlinuz-7.3 root=UUID=abcd ro rootflags=subvol=@\n")
	put(t, filepath.Join(boot, "grub/grub.cfg"), grubCfgText)
	os.MkdirAll(grubd, 0o755)
	bp := BootPaths{Proc: proc, Boot: boot, GrubD: grubd, Fstab: "etc/fstab", Kernel: "7.3"}
	p, err := m.PlanBoot(name, bp)
	if err != nil {
		t.Fatal(err)
	}
	if p.SubvolPath != "/@/.lpm-snapshots/lpm-boot" || p.HookFile != filepath.Join(grubd, "42_lpm_snapshot") || p.Hooked || len(p.Warnings) != 0 {
		t.Fatalf("plan %+v", p)
	}
	if !strings.Contains(p.Entry, "rootflags=compress=zstd,subvol=/@/.lpm-snapshots/lpm-boot quiet") || !strings.Contains(p.Entry, "menuentry 'lpm snapshot "+name+"'") {
		t.Errorf("entry:\n%s", p.Entry)
	}
	for i := 0; i < 2; i++ { // a second boot replaces the copy
		if err := m.Boot(p, bp); err != nil {
			t.Fatal(err)
		}
	}
	if !btrfs.IsSubvolume(p.Copy) {
		t.Fatal("no copy")
	}
	if ro, _ := btrfs.ReadOnly(p.Copy); ro {
		t.Error("the copy is read-only")
	}
	if b, _ := os.ReadFile(filepath.Join(p.Copy, "etc/fstab")); !strings.Contains(string(b), "subvol=/@/.lpm-snapshots/lpm-boot") {
		t.Errorf("copy fstab: %s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(m.Dir, name, "etc/fstab")); !strings.Contains(string(b), "subvol=@ ") {
		t.Errorf("the snapshot itself changed: %s", b)
	}
	if b, _ := os.ReadFile(p.HookFile); !strings.Contains(string(b), GrubHook) {
		t.Errorf("hook: %s", b)
	}
	if l, _ := m.List(); len(l) != 1 {
		t.Errorf("the boot copy is listed as a snapshot: %v", l)
	}
	if err := m.ClearBoot(bp); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.CfgFile); !os.IsNotExist(err) || btrfs.IsSubvolume(p.Copy) {
		t.Error("clear left things behind")
	}
}
