// Package route decides whether a package belongs to the host's native
// package manager (drivers, kernels, services, …) and maps package names
// between distribution families.
package route

import (
	"path"
	"strings"

	"github.com/IgorCielniak/getod/internal/pkg"
)

// Decision explains a routing choice.
type Decision struct {
	Native bool
	Reason string
}

// System package name patterns (shell globs).
var namePatterns = []string{
	"linux", "linux-*", "linux[0-9]*", "kernel", "kernel-*", "*-dkms", "dkms",
	"nvidia*", "*-nvidia*", "libnvidia*", "*-firmware", "firmware-*", "linux-firmware*", "*-microcode", "microcode*", "*-ucode",
	"mesa*", "libgl1-mesa*", "vulkan-*driver*", "*-vulkan-driver*", "vulkan-intel", "vulkan-radeon", "amdvlk",
	"xorg-server*", "xserver-xorg*", "xf86-*", "xorg-x11-drv-*", "xwayland",
	"systemd", "systemd-*", "udev", "eudev", "openrc", "runit", "runit-*", "sysvinit*", "init", "dinit*", "s6*",
	"grub*", "grub2*", "shim*", "efibootmgr", "systemd-boot*", "refind", "syslinux", "u-boot*", "*-bootloader",
	"pam", "libpam*", "pam-*", "sudo", "doas", "opendoas", "polkit*", "policykit*", "shadow", "login", "util-linux", "passwd",
	"networkmanager*", "network-manager*", "NetworkManager*", "wpa_supplicant", "wpasupplicant", "iwd", "dhcpcd", "connman*",
	"pipewire", "pipewire-pulse", "wireplumber", "pulseaudio", "bluez", "bluez-*",
	"dbus", "dbus-broker*", "dbus-daemon", "elogind", "seatd", "acpid", "tlp", "thermald", "power-profiles-daemon",
	"gdm*", "sddm*", "lightdm*", "greetd*", "lxdm*", "ly",
	"snapd", "flatpak", "docker*", "containerd*", "podman", "libvirt*", "qemu-system*", "virtualbox*", "open-vm-tools*",
	"cups", "cups-*", "sane", "sane-backends", "fwupd*", "zfs*", "btrfs-progs", "lvm2", "mdadm", "cryptsetup*",
	"e2fsprogs", "dosfstools", "xfsprogs", "ntfs-3g", "fuse", "fuse3",
	"openssh-server", "openssh", "ssh", "sshd", "cronie", "cron", "chrony*", "ntp", "ntpsec", "apparmor*", "selinux*",
	"firewalld", "ufw", "iptables*", "nftables",
	"glibc", "libc6", "musl", "base-files", "filesystem", "base", "base-devel", "build-essential",
	"ca-certificates", "tzdata", "locales", "glibc-locales", "glibc-langpack-*",
}

// System file locations: a package that installs here needs the real system.
var filePrefixes = []string{
	"boot/", "lib/modules/", "usr/lib/modules/", "lib/firmware/", "usr/lib/firmware/",
	"usr/lib/systemd/system/", "lib/systemd/system/", "etc/systemd/system/", "usr/lib/systemd/user/",
	"etc/pam.d/", "usr/lib/pam.d/", "etc/udev/rules.d/", "usr/lib/udev/rules.d/", "lib/udev/rules.d/",
	"etc/X11/xorg.conf.d/", "usr/share/X11/xorg.conf.d/", "usr/lib/xorg/modules/drivers/",
	"usr/share/dbus-1/system.d/", "etc/dbus-1/system.d/", "usr/share/dbus-1/system-services/",
	"etc/modprobe.d/", "usr/lib/modprobe.d/", "etc/modules-load.d/", "usr/lib/modules-load.d/",
	"usr/lib/sysusers.d/", "usr/lib/tmpfiles.d/", "etc/init.d/", "etc/sv/", "etc/runit/",
	"usr/src/", "usr/lib/dkms/", "etc/polkit-1/", "usr/share/polkit-1/actions/",
	"usr/share/vulkan/icd.d/", "etc/OpenCL/vendors/", "usr/share/glvnd/egl_vendor.d/",
	"usr/lib/dri/", "usr/lib64/dri/", "usr/lib/x86_64-linux-gnu/dri/", "usr/lib/aarch64-linux-gnu/dri/",
}

var sections = map[string]bool{
	"kernel": true, "admin": false, "oldlibs": false, "System Environment/Kernel": true,
	"System/Kernel": true, "Hardware": true, "drivers": true,
}

// Rules holds user overrides.
type Rules struct {
	ForceNative  []string
	ForceForeign []string
}

func match(patterns []string, name string) (string, bool) {
	for _, p := range patterns {
		if ok, _ := path.Match(p, name); ok {
			return p, true
		}
	}
	return "", false
}

// Classify decides where name (with optional metadata p) should go.
func Classify(name string, p *pkg.Package, r Rules) Decision {
	if pat, ok := match(r.ForceForeign, name); ok {
		return Decision{false, "matches force_foreign " + pat}
	}
	if pat, ok := match(r.ForceNative, name); ok {
		return Decision{true, "matches force_native " + pat}
	}
	if pat, ok := match(namePatterns, name); ok {
		return Decision{true, "system package (" + pat + ")"}
	}
	if p != nil {
		if sections[p.Section] {
			return Decision{true, "section " + p.Section}
		}
		for _, f := range p.Files {
			f = strings.TrimPrefix(f, "/")
			for _, pre := range filePrefixes {
				if strings.HasPrefix(f, pre) {
					return Decision{true, "installs /" + f}
				}
			}
		}
	}
	return Decision{false, ""}
}

// ClassifyFiles is Classify for packages whose file list became known only
// after extraction (most repos do not publish full file lists).
func ClassifyFiles(files []string) (bool, string) {
	for _, f := range files {
		for _, pre := range filePrefixes {
			if strings.HasPrefix(f, pre) && pre != "usr/lib/tmpfiles.d/" && pre != "usr/lib/sysusers.d/" &&
				pre != "usr/lib/systemd/user/" && pre != "usr/lib/systemd/system/" && pre != "lib/systemd/system/" {
				return true, "/" + f
			}
		}
	}
	return false, ""
}
