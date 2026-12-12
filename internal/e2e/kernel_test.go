package e2e

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// A kernel "source tree" whose Makefile does what lpm kernel needs from
// kbuild (olddefconfig, a build that writes include/config/kernel.release and
// an image, image_name, modules_install into INSTALL_MOD_PATH), so the whole
// install runs in seconds. olddefconfig drops CONFIG_DROPPED, as it drops
// options whose dependencies are missing.
const fakeKbuild = `VERSION := $(shell cat $(CURDIR)/VERSION)
B := $(O)
KREL = $(VERSION)$(shell sed -n 's/^CONFIG_LOCALVERSION="\(.*\)"/\1/p' $(B)/.config)

all:
	test -z "$(LOCALVERSION)"
	mkdir -p $(B)/include/config $(B)/arch/x86/boot
	echo "$(KREL)" > $(B)/include/config/kernel.release
	echo "IMAGE $(KREL) LLVM=$(LLVM)" > $(B)/arch/x86/boot/bzImage
	echo "map $(KREL)" > $(B)/System.map

olddefconfig:
	echo "CONFIG_FROM_OLDDEFCONFIG=y" >> $(B)/.config
	sed -i '/^CONFIG_DROPPED=/d' $(B)/.config

image_name:
	@echo arch/x86/boot/bzImage

modules_install:
	mkdir -p $(INSTALL_MOD_PATH)/lib/modules/$(KREL)/kernel
	echo mod > $(INSTALL_MOD_PATH)/lib/modules/$(KREL)/kernel/m.ko
`

const fakeGrubCfg = `set default=0
set timeout=5
insmod ext2
set root=(hd0,msdos1)

menuentry "Linux From Scratch 13.1 - Dinit (7.3.4-luks-next)" {
    linux /vmlinuz-7.3.4-luks-next luks.uuid=0b9c root=/dev/mapper/lfs2root rootflags=subvol=@ rw init=/usr/bin/dinit
    initrd /initrd.img-7.3.4-luks-next
}

menuentry "Rescue (7.3.4-luks-next)" {
    linux /vmlinuz-7.3.4-luks-next root=/dev/mapper/lfs2root ro init=/bin/sh
    initrd /initrd.img-7.3.4-luks-next
}
`

type kernelOrg struct {
	mu       sync.Mutex
	srv      *httptest.Server
	tarballs map[string][]byte // version → .tar.xz
	stable   string
}

func (k *kernelOrg) handler(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if r.URL.Path == "/releases.json" {
		fmt.Fprintf(w, `{"latest_stable": {"version": %q}, "releases": [
{"moniker": "stable", "version": %q, "iseol": false, "released": {"timestamp": 1, "isodate": "2026-12-06"},
 "source": "%s/v7.x/linux-%s.tar.xz", "pgp": null}]}`, k.stable, k.stable, k.srv.URL, k.stable)
		return
	}
	for v, b := range k.tarballs {
		if r.URL.Path == "/v7.x/linux-"+v+".tar.xz" {
			w.Write(b)
			return
		}
	}
	http.NotFound(w, r)
}

func fakeKernelTarball(t *testing.T, version string) []byte {
	t.Helper()
	d := t.TempDir()
	tree := filepath.Join(d, "linux-"+version)
	os.MkdirAll(tree, 0o755)
	os.WriteFile(filepath.Join(tree, "Makefile"), []byte(fakeKbuild), 0o644)
	os.WriteFile(filepath.Join(tree, "VERSION"), []byte(version+"\n"), 0o644)
	out := filepath.Join(d, "linux.tar.xz")
	if b, err := exec.Command("tar", "-cJf", out, "-C", d, "linux-"+version).CombinedOutput(); err != nil {
		t.Fatalf("tar: %v: %s", err, b)
	}
	b, _ := os.ReadFile(out)
	return b
}

func TestKernelInstallRemove(t *testing.T) {
	for _, tool := range []string{"make", "tar", "xz", "sed", "cp"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	ko := &kernelOrg{tarballs: map[string][]byte{"7.3.8": fakeKernelTarball(t, "7.3.8"), "7.3.9": fakeKernelTarball(t, "7.3.9")}, stable: "7.3.8"}
	ko.srv = httptest.NewServer(http.HandlerFunc(ko.handler))
	defer ko.srv.Close()

	sys := t.TempDir() // the fake system
	boot := filepath.Join(sys, "boot")
	mods := filepath.Join(sys, "usr/lib/modules")
	os.MkdirAll(filepath.Join(boot, "grub"), 0o755)
	os.MkdirAll(filepath.Join(mods, "7.3.4-luks-next/kernel"), 0o755)
	for _, f := range []string{"vmlinuz-", "initrd.img-", "System.map-"} {
		os.WriteFile(filepath.Join(boot, f+"7.3.4-luks-next"), []byte("old"), 0o644)
	}
	os.WriteFile(filepath.Join(boot, "config-7.3.4-luks-next"), []byte("CONFIG_LOCALVERSION=\"-luks-next\"\nCONFIG_MODULES=y\nCONFIG_CC_IS_GCC=y\n# CONFIG_CFI is not set\n"), 0o644)
	grubCfg := filepath.Join(boot, "grub/grub.cfg")
	os.WriteFile(grubCfg, []byte(fakeGrubCfg), 0o644)
	frag := filepath.Join(sys, "kernel-next.config")
	os.WriteFile(frag, []byte("CONFIG_CFI=y\nCONFIG_DROPPED=y\n"), 0o644)
	sources := filepath.Join(sys, "sources")

	e := newEnv(t, "LPM_KERNEL_ROOT="+sys, "LPM_KERNEL_RUNNING=7.3.4-luks-next",
		"LPM_KERNEL_RELEASES_URL="+ko.srv.URL+"/releases.json", "LPM_KERNEL_CDN="+ko.srv.URL)
	os.MkdirAll(filepath.Join(e.Root, "etc"), 0o755)
	os.WriteFile(filepath.Join(e.Root, "etc", "kernel.toml"), []byte(fmt.Sprintf(`source_dir = %q
build_root = %q
initramfs = "echo initramfs > %s/initrd.img-{REL}"
fragments = [%q]
keep = 1
`, sources, sources, boot, frag)), 0o644)

	// the dry run shows the plan and changes nothing
	out := e.run("kernel", "install", "7.3.8", "-n", "--unverified")
	mustContain(t, out, "linux 7.3.8 → 7.3.8-luks-next")
	mustContain(t, out, "LOCALVERSION= olddefconfig")
	mustContain(t, out, "$ echo initramfs > "+boot+"/initrd.img-7.3.8-luks-next")
	mustContain(t, out, "menuentry 'Linux From Scratch 13.1 - Dinit (7.3.8-luks-next)' --id lpm-7.3.8-luks-next {")
	if _, err := os.Stat(sources); err == nil {
		t.Fatal("the dry run created the source directory")
	}
	// unsigned sources need --unverified (there is no sha256sums.asc here)
	if out, err := e.try("kernel", "install", "7.3.8", "-y"); err == nil {
		t.Fatalf("installed without verification:\n%s", out)
	}

	// --prepare: download, configure, show the changes, build and install nothing
	out = e.run("kernel", "install", "7.3.8", "-y", "--unverified", "--prepare")
	mustContain(t, out, "+FROM_OLDDEFCONFIG y")
	mustContain(t, out, "prepared 7.3.8-luks-next")
	if _, err := os.Stat(filepath.Join(boot, "vmlinuz-7.3.8-luks-next")); err == nil {
		t.Fatal("--prepare installed the kernel")
	}
	if _, err := os.Stat(filepath.Join(sources, "linux-7.3.8-build-luks-next", ".lpm", "build.log")); err == nil {
		t.Fatal("--prepare built the kernel")
	}

	out = e.run("kernel", "install", "7.3.8", "-y", "--unverified")
	mustContain(t, out, "CONFIG_DROPPED: asked for y")
	mustContain(t, out, "+FROM_OLDDEFCONFIG y")
	mustContain(t, out, "installed 7.3.8-luks-next")
	img, _ := os.ReadFile(filepath.Join(boot, "vmlinuz-7.3.8-luks-next"))
	if string(img) != "IMAGE 7.3.8-luks-next LLVM=\n" {
		t.Errorf("image %q", img)
	}
	cfg, _ := os.ReadFile(filepath.Join(boot, "config-7.3.8-luks-next"))
	if !strings.Contains(string(cfg), "CONFIG_CFI=y") || !strings.Contains(string(cfg), "CONFIG_FROM_OLDDEFCONFIG=y") {
		t.Errorf("config-7.3.8-luks-next:\n%s", cfg)
	}
	for _, f := range []string{filepath.Join(boot, "System.map-7.3.8-luks-next"), filepath.Join(boot, "initrd.img-7.3.8-luks-next"),
		filepath.Join(mods, "7.3.8-luks-next/kernel/m.ko")} {
		if _, err := os.Stat(f); err != nil {
			t.Error(err)
		}
	}
	build := filepath.Join(sources, "linux-7.3.8-build-luks-next")
	if fi, err := os.Stat(build); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("build dir: %v %v", fi.Mode(), err)
	}
	for _, f := range []string{"build.log", "config.log", "config.diff", "modules_install.log"} {
		if _, err := os.Stat(filepath.Join(build, ".lpm", f)); err != nil {
			t.Error(err)
		}
	}
	lpmCfg, _ := os.ReadFile(filepath.Join(boot, "grub/lpm-kernels.cfg"))
	mustContain(t, string(lpmCfg), "menuentry 'Linux From Scratch 13.1 - Dinit (7.3.8-luks-next)' --id lpm-7.3.8-luks-next {\n"+
		"\tlinux /vmlinuz-7.3.8-luks-next luks.uuid=0b9c root=/dev/mapper/lfs2root rootflags=subvol=@ rw init=/usr/bin/dinit\n"+
		"\tinitrd /initrd.img-7.3.8-luks-next\n}")
	// -y added the hook line to grub.cfg after a backup; nothing else changed
	gc, _ := os.ReadFile(grubCfg)
	if !strings.HasPrefix(string(gc), fakeGrubCfg) || !strings.Contains(string(gc), `source "${config_directory}/lpm-kernels.cfg"`) {
		t.Errorf("grub.cfg:\n%s", gc)
	}
	backups, _ := filepath.Glob(grubCfg + ".lpm-*")
	if len(backups) != 1 {
		t.Errorf("backups %v", backups)
	}
	// installed already
	if out, err := e.try("kernel", "install", "7.3.8", "-y", "--unverified"); err == nil || !strings.Contains(out, "--force") {
		t.Fatalf("installed twice: %v\n%s", err, out)
	}

	out = e.run("kernel", "list", "--no-color")
	mustContain(t, out, "7.3.8-luks-next")
	if !strings.Contains(out, "running, default, grub.cfg") || !strings.Contains(out, "lpm, lpm entry") {
		t.Errorf("list:\n%s", out)
	}
	out = e.run("kernel", "available", "--no-color")
	mustContain(t, out, "installed 7.3.8-luks-next")

	// default: one line in grub.cfg; the default kernel cannot be removed
	e.run("kernel", "default", "7.3.8-luks-next", "-y")
	gc, _ = os.ReadFile(grubCfg)
	if !strings.HasPrefix(string(gc), "set default=lpm-7.3.8-luks-next\nset timeout=5\n") {
		t.Errorf("grub.cfg after default:\n%s", gc)
	}
	mustContain(t, e.run("kernel", "default"), "7.3.8-luks-next")
	if out, err := e.try("kernel", "remove", "7.3.8-luks-next", "-y"); err == nil || !strings.Contains(out, "default") {
		t.Fatalf("removed the default: %v\n%s", err, out)
	}
	for _, rel := range []string{"7.3.4-luks-next"} { // running, and in grub.cfg
		if out, err := e.try("kernel", "remove", rel, "-y", "--force"); err == nil || !strings.Contains(out, "running") {
			t.Fatalf("removed %s: %v\n%s", rel, err, out)
		}
	}
	e.run("kernel", "default", "7.3.4-luks-next", "-y")

	// try: boot 7.3.8 once; lpm's GRUB file has the code, grubenv the entry
	mustContain(t, e.run("kernel", "try"), "no lpm kernel try pending")
	gf, _ := os.ReadFile(filepath.Join(boot, "grub/lpm-kernels.cfg"))
	mustContain(t, string(gf), "load_env lpm_next")
	mustContain(t, string(gf), "save_env lpm_next")
	e.run("kernel", "try", "7.3.8-luks-next", "-y")
	env, _ := os.ReadFile(filepath.Join(boot, "grub/grubenv"))
	if len(env) != 1024 || !strings.Contains(string(env), "\nlpm_next=lpm-7.3.8-luks-next\n") || !strings.HasPrefix(string(env), "# GRUB Environment Block\n") {
		t.Fatalf("grubenv (%d bytes):\n%s", len(env), env)
	}
	mustContain(t, e.run("kernel", "try"), "the next boot is lpm-7.3.8-luks-next, once")
	gc, _ = os.ReadFile(grubCfg)
	if !strings.HasPrefix(string(gc), "set default=lpm-7.3.4-luks-next\n") && !strings.HasPrefix(string(gc), "set default=") {
		t.Errorf("try changed grub.cfg's default:\n%s", gc)
	}
	if out, err := e.try("kernel", "try", "7.9.9-nope", "-y"); err == nil {
		t.Fatalf("tried a kernel with no entry:\n%s", out)
	}
	e.run("kernel", "try", "--cancel", "-y")
	env, _ = os.ReadFile(filepath.Join(boot, "grub/grubenv"))
	if len(env) != 1024 || strings.Contains(string(env), "lpm_next") {
		t.Fatalf("grubenv after --cancel:\n%s", env)
	}
	// the default kernel boots anyway: nothing to try
	mustContain(t, e.run("kernel", "try", "7.3.4-luks-next", "-y"), "default already")

	// upgrade: 7.3.9 appears; built from config-7.3.8-luks-next with the same local version and fragment
	ko.mu.Lock()
	ko.stable = "7.3.9"
	ko.mu.Unlock()
	out = e.run("kernel", "upgrade", "-y", "--unverified")
	mustContain(t, out, "7.3.8-luks-next: 7.3.8 → 7.3.9")
	mustContain(t, out, "base config   "+filepath.Join(boot, "config-7.3.8-luks-next"))
	if _, err := os.Stat(filepath.Join(boot, "vmlinuz-7.3.9-luks-next")); err != nil {
		t.Fatal(err)
	}
	mustContain(t, e.run("kernel", "upgrade"), "up to date")

	// clean --trees: a named kernel's build directory goes, the kernel stays; -n changes nothing
	build9 := filepath.Join(sources, "linux-7.3.9-build-luks-next")
	if out, err := e.try("kernel", "clean", "--trees", "7.9.9-nope", "-y"); err == nil {
		t.Fatalf("clean --trees of an unknown kernel:\n%s", out)
	}
	out = e.run("kernel", "clean", "--trees", "-n")
	mustContain(t, out, build+"/ (7.3.8-luks-next's build directory")
	if _, err := os.Stat(build); err != nil {
		t.Fatal("-n removed a build directory")
	}
	out = e.run("kernel", "clean", "--trees", "7.3.8-luks-next", "-y")
	mustContain(t, out, "removed "+build)
	mustLack(t, out, build9)
	if _, err := os.Stat(build); err == nil {
		t.Error("the build directory is still there")
	}
	if _, err := os.Stat(build9); err != nil {
		t.Error("the other kernel's build directory is gone")
	}
	if _, err := os.Stat(filepath.Join(boot, "vmlinuz-7.3.8-luks-next")); err != nil {
		t.Error("clean --trees removed the kernel")
	}
	mustContain(t, e.run("kernel", "list", "--no-color"), "7.3.8-luks-next")

	// clean keeps 1 per local version: 7.3.8 goes, with --purge its build directory
	out = e.run("kernel", "clean", "-y", "--purge")
	mustContain(t, out, "removed 7.3.8-luks-next")
	for _, gone := range []string{filepath.Join(boot, "vmlinuz-7.3.8-luks-next"), filepath.Join(mods, "7.3.8-luks-next"), build} {
		if _, err := os.Stat(gone); err == nil {
			t.Errorf("%s is still there", gone)
		}
	}
	lpmCfg, _ = os.ReadFile(filepath.Join(boot, "grub/lpm-kernels.cfg"))
	if strings.Contains(string(lpmCfg), "7.3.8-luks-next") || !strings.Contains(string(lpmCfg), "lpm-7.3.9-luks-next") {
		t.Errorf("lpm-kernels.cfg after clean:\n%s", lpmCfg)
	}
	e.run("kernel", "remove", "7.3.9-luks-next", "-y")
	if _, err := os.Stat(filepath.Join(boot, "vmlinuz-7.3.4-luks-next")); err != nil {
		t.Error("the hand-built kernel is gone")
	}
	out = e.run("kernel", "list", "--no-color")
	mustLack(t, out, "7.3.9")
}
