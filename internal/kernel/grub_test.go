package kernel

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// like the hand-written grub.cfg of the LFS this is for
const grubCfg = `set default=0
set timeout=5

insmod part_msdos
insmod ext2
set root=(hd0,msdos1)

menuentry "Linux From Scratch 13.1 - Dinit (7.3.4-luks-next)" --class lfs {
    linux /vmlinuz-7.3.4-luks-next luks.uuid=0b9c luks.name=lfs2root root=/dev/mapper/lfs2root rootfstype=btrfs rootflags=subvol=@,noatime,compress=zstd:1,space_cache=v2 rw init=/usr/bin/dinit intel_iommu=on,igfx_off
    initrd /initrd.img-7.3.4-luks-next
}

menuentry "Linux From Scratch 13.1 - Dinit (7.3.4-luks-clang)" {
    echo 'Loading 7.3.4-luks-clang ...'
    linux (hd0,msdos1)/vmlinuz-7.3.4-luks-clang luks.uuid=0b9c root=/dev/mapper/lfs2root rw init=/usr/bin/dinit
    initrd (hd0,msdos1)/initrd.img-7.3.4-luks-clang
}

submenu "Snapshots" {
    menuentry "snapshot 1" {
        linux /vmlinuz-7.3.4-luks-next root=/dev/mapper/lfs2root rootflags=subvol=@snapshots/1
    }
}

menuentry 'Rescue (7.3.4-luks-next)' --id rescue {
    linux /vmlinuz-7.3.4-luks-next root=/dev/mapper/lfs2root ro init=/bin/sh
    initrd /initrd.img-7.3.4-luks-next
}

if [ -f ${config_directory}/snapshots.cfg ]; then
  source ${config_directory}/snapshots.cfg
fi
`

func TestParseMenu(t *testing.T) {
	m := ParseMenu(grubCfg, "lpm-kernels.cfg", "")
	if m.Hooked || m.Default != "0" {
		t.Errorf("hooked %v default %q", m.Hooked, m.Default)
	}
	var got []string
	for _, e := range m.Entries {
		got = append(got, e.Index+"|"+e.Path+"|"+e.Release()+"|"+e.ID)
	}
	want := []string{
		"0|Linux From Scratch 13.1 - Dinit (7.3.4-luks-next)|7.3.4-luks-next|",
		"1|Linux From Scratch 13.1 - Dinit (7.3.4-luks-clang)|7.3.4-luks-clang|",
		"2>0|Snapshots>snapshot 1|7.3.4-luks-next|",
		"3|Rescue (7.3.4-luks-next)|7.3.4-luks-next|rescue",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("entries:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	e := m.Entries[0]
	if len(e.Args) != 8 || e.Args[0] != "luks.uuid=0b9c" || len(e.Initrd) != 1 || e.Initrd[0] != "/initrd.img-7.3.4-luks-next" {
		t.Errorf("entry 0: %+v", e)
	}
	if m.Entries[1].Image != "/vmlinuz-7.3.4-luks-clang" {
		t.Errorf("device prefix kept: %q", m.Entries[1].Image)
	}
	for def, rel := range map[string]string{"0": "7.3.4-luks-next", "1": "7.3.4-luks-clang", "rescue": "7.3.4-luks-next",
		"Linux From Scratch 13.1 - Dinit (7.3.4-luks-clang)": "7.3.4-luks-clang", "2>0": "7.3.4-luks-next"} {
		m.Default = def
		d, err := m.DefaultEntry("")
		if err != nil || d.Release() != rel {
			t.Errorf("default %q: %v %v", def, d, err)
		}
	}
	m.Default = "${saved_entry}"
	if d, err := m.DefaultEntry("# GRUB Environment Block\nsaved_entry=1\n"); err != nil || d.Index != "1" {
		t.Errorf("saved_entry: %v %v", d, err)
	}
	if d, err := m.DefaultEntry(""); err != nil || d.Index != "0" {
		t.Errorf("no saved entry: %v %v", d, err)
	}
	m.Default = "${chosen}"
	if _, err := m.DefaultEntry(""); err == nil {
		t.Error("a variable default resolved")
	}
	m.Default = "9"
	if _, err := m.DefaultEntry(""); err == nil {
		t.Error("a missing default resolved")
	}
}

func TestEntryAndFile(t *testing.T) {
	m := ParseMenu(grubCfg, "lpm-kernels.cfg", "")
	tmpl, _ := m.DefaultEntry("")
	title := EntryTitle(tmpl, "7.3.8-luks-next", "")
	if title != "Linux From Scratch 13.1 - Dinit (7.3.8-luks-next)" {
		t.Errorf("title %q", title)
	}
	e, err := NewEntry(tmpl, "7.3.8-luks-next", title, "", "initrd.img-7.3.8-luks-next", "")
	if err != nil {
		t.Fatal(err)
	}
	want := "menuentry 'Linux From Scratch 13.1 - Dinit (7.3.8-luks-next)' --id lpm-7.3.8-luks-next {\n" +
		"\tlinux /vmlinuz-7.3.8-luks-next luks.uuid=0b9c luks.name=lfs2root root=/dev/mapper/lfs2root rootfstype=btrfs rootflags=subvol=@,noatime,compress=zstd:1,space_cache=v2 rw init=/usr/bin/dinit intel_iommu=on,igfx_off\n" +
		"\tinitrd /initrd.img-7.3.8-luks-next\n}\n"
	if e != want {
		t.Errorf("entry:\n%s\nwant\n%s", e, want)
	}
	// the command line from the settings; no initramfs; a device prefix stays
	e2, err := NewEntry(m.Entries[1], "7.3.8-x", "T's kernel", "root=/dev/sda2 quiet", "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"menuentry 'T'\\''s kernel' --id lpm-7.3.8-x {", "\techo 'Loading 7.3.8-x ...'", "\tlinux (hd0,msdos1)/vmlinuz-7.3.8-x root=/dev/sda2 quiet\n"} {
		if !strings.Contains(e2, s) {
			t.Errorf("entry lacks %q:\n%s", s, e2)
		}
	}
	if strings.Contains(e2, "initrd") {
		t.Errorf("an initrd line without an initramfs:\n%s", e2)
	}
	// no template
	if _, err := NewEntry(nil, "7.3.8", "x", "", "", ""); err == nil {
		t.Error("no template and no command line")
	}
	e3, _ := NewEntry(nil, "7.3.8", "Linux (7.3.8)", "root=/dev/sda1 ro", "initrd.img-7.3.8", "/boot")
	if !strings.Contains(e3, "\tlinux /boot/vmlinuz-7.3.8 root=/dev/sda1 ro\n\tinitrd /boot/initrd.img-7.3.8\n") {
		t.Errorf("synthesized entry:\n%s", e3)
	}

	file := GrubFile([]string{e, e2})
	// lpm's file spliced in where grub.cfg sources it
	cfg := AddHook(grubCfg, "lpm-kernels.cfg")
	if !HookedName(cfg, "lpm-kernels.cfg") || HookedName(grubCfg, "lpm-kernels.cfg") {
		t.Error("HookedName")
	}
	m2 := ParseMenu(cfg, "lpm-kernels.cfg", file)
	if !m2.Hooked || len(m2.Entries) != 6 {
		t.Fatalf("hooked %v, %d entries", m2.Hooked, len(m2.Entries))
	}
	if x := m2.Entries[4]; x.Index != "4" || x.ID != "lpm-7.3.8-luks-next" || x.File != "lpm-kernels.cfg" || x.Release() != "7.3.8-luks-next" {
		t.Errorf("spliced entry %+v", x)
	}
	if f := m2.Find("7.3.8-x"); len(f) != 1 || f[0].Index != "5" {
		t.Errorf("Find %v", f)
	}
	// valid GRUB script (when GRUB's tools are installed)
	for name, text := range map[string]string{"lpm file": file, "grub.cfg with the hook": cfg} {
		ran, err := ScriptCheck(text)
		if err != nil {
			t.Errorf("%s: %v\n%s", name, err, text)
		}
		if !ran {
			if _, lerr := exec.LookPath("grub-script-check"); lerr == nil {
				t.Errorf("grub-script-check is installed but did not run")
			}
		}
	}
	if ran, err := ScriptCheck("menuentry 'x' {\n"); ran && err == nil {
		t.Error("grub-script-check accepted an unclosed block")
	}
}

func TestSetDefault(t *testing.T) {
	out, err := SetDefault(grubCfg, "lpm-7.3.8-luks-next")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "set default=lpm-7.3.8-luks-next\nset timeout=5\n") || strings.Count(out, "default=") != 1 {
		t.Errorf("changed:\n%s", out[:80])
	}
	if strings.Replace(out, "set default=lpm-7.3.8-luks-next", "set default=0", 1) != grubCfg {
		t.Error("other lines changed")
	}
	out, _ = SetDefault(grubCfg, "Linux From Scratch 13.1 - Dinit (7.3.4-luks-clang)")
	if !strings.HasPrefix(out, "set default='Linux From Scratch 13.1 - Dinit (7.3.4-luks-clang)'\n") {
		t.Errorf("quoted title: %s", out[:80])
	}
	m := ParseMenu(out, "", "")
	if d, err := m.DefaultEntry(""); err != nil || d.Release() != "7.3.4-luks-clang" {
		t.Errorf("parsed back: %v %v", d, err)
	}
	// none: added before the first entry
	noDef := strings.Replace(grubCfg, "set default=0\n", "", 1)
	out, err = SetDefault(noDef, "rescue")
	if err != nil || !strings.Contains(out, "set root=(hd0,msdos1)\n\nset default=rescue\n\nmenuentry") {
		t.Errorf("added: %v\n%s", err, out)
	}
	for name, cfg := range map[string]string{
		"twice":      "set default=0\nset default=1\n" + grubCfg,
		"variable":   strings.Replace(grubCfg, "set default=0", `set default="${saved_entry}"`, 1),
		"in a block": "if [ x ]; then\n  set default=1\nfi\n" + strings.Replace(grubCfg, "set default=0\n", "", 1),
	} {
		if _, err := SetDefault(cfg, "x"); err == nil {
			t.Errorf("%s: changed", name)
		}
	}
}

func TestSplitWords(t *testing.T) {
	got := splitWords(`menuentry 'a b' "c \"d\" \$e" f\ g '' {`)
	want := []string{"menuentry", "a b", `c "d" $e`, "f g", "", "{"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("%q", got)
	}
	if braces(`source ${prefix}/x.cfg`) != 0 || braces(`menuentry 'x {' {`) != 1 || braces("}") != -1 {
		t.Error("braces")
	}
}

// TestEnvSet: lpm writes grubenv as grub-editenv does (1024 bytes, '#'
// padding); grub-editenv reads what lpm wrote and lpm reads what it wrote.
func TestEnvSet(t *testing.T) {
	env, err := EnvSet("", "lpm_next", "lpm-7.3.8-luks-next")
	if err != nil || len(env) != EnvSize || EnvGet(env, "lpm_next") != "lpm-7.3.8-luks-next" {
		t.Fatalf("%q %v", env, err)
	}
	env2, _ := EnvSet(env, "saved_entry", "0")
	env2, _ = EnvSet(env2, "lpm_next", "")
	if EnvGet(env2, "lpm_next") != "" || EnvGet(env2, "saved_entry") != "0" || len(env2) != EnvSize {
		t.Fatalf("%q", env2)
	}
	if _, err := EnvSet("", "lpm_next", "a\nb"); err == nil {
		t.Error("newline accepted")
	}
	if _, err := EnvSet("", "x", strings.Repeat("v", EnvSize)); err == nil {
		t.Error("oversized accepted")
	}
	editenv, err := exec.LookPath("grub-editenv")
	if err != nil {
		t.Skip("no grub-editenv to compare with")
	}
	p := filepath.Join(t.TempDir(), "grubenv")
	os.WriteFile(p, []byte(env), 0o644)
	out, err := exec.Command(editenv, p, "list").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "lpm_next=lpm-7.3.8-luks-next" {
		t.Fatalf("grub-editenv list: %v %q", err, out)
	}
	if out, err := exec.Command(editenv, p, "set", "other=1").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	b, _ := os.ReadFile(p)
	if EnvGet(string(b), "other") != "1" || EnvGet(string(b), "lpm_next") != "lpm-7.3.8-luks-next" {
		t.Fatalf("reading grub-editenv's file: %q", b)
	}
}

// TestRemoveEntries: top-level entries booting rel go (with the blank line
// after them), others stay; one inside a submenu is refused.
func TestRemoveEntries(t *testing.T) {
	cfg := "set default=0\n\nmenuentry 'A (7.3.8)' {\n  linux /vmlinuz-7.3.8 ro\n}\n\nmenuentry \"B (7.3.4)\" --class x {\n  linux /vmlinuz-7.3.4 ro\n  if true; then echo; fi\n}\n\nmenuentry 'C' {\n  linux /vmlinuz-7.3.40 ro\n}\n"
	out, titles, err := RemoveEntries(cfg, "7.3.4")
	if err != nil || strings.Join(titles, "|") != "B (7.3.4)" {
		t.Fatalf("%v %v", titles, err)
	}
	if strings.Contains(out, "vmlinuz-7.3.4 ") || !strings.Contains(out, "vmlinuz-7.3.40") || !strings.Contains(out, "A (7.3.8)") || strings.Contains(out, "\n\n\n") {
		t.Fatalf("%q", out)
	}
	sub := "submenu 'old' {\n  menuentry 'B' {\n    linux /vmlinuz-7.3.4 ro\n  }\n}\n"
	if _, _, err := RemoveEntries(sub, "7.3.4"); err == nil {
		t.Error("removed from a submenu")
	}
}
