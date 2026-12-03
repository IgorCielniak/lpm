package route

import (
	"github.com/IgorCielniak/getod/internal/lazyre"
	"strings"
)

// Families: deb, rpm, pacman, apk, xbps, termux(deb), other.

// aliases lists the same software under each family's package name.
// Columns: deb, rpm, pacman, apk, xbps.
var aliases = [][5]string{
	{"build-essential", "@development-tools", "base-devel", "build-base", "base-devel"},
	{"nvidia-driver", "akmod-nvidia", "nvidia", "", "nvidia"},
	{"nvidia-kernel-dkms", "akmod-nvidia", "nvidia-dkms", "", "nvidia-dkms"},
	{"firmware-linux", "linux-firmware", "linux-firmware", "linux-firmware", "linux-firmware"},
	{"linux-image-generic", "kernel", "linux", "linux-lts", "linux"},
	{"linux-headers-generic", "kernel-devel", "linux-headers", "linux-lts-dev", "linux-headers"},
	{"intel-microcode", "microcode_ctl", "intel-ucode", "intel-ucode", "intel-ucode"},
	{"amd64-microcode", "amd-ucode-firmware", "amd-ucode", "amd-ucode", "linux-firmware-amd"},
	{"mesa-vulkan-drivers", "mesa-vulkan-drivers", "vulkan-radeon", "mesa-vulkan-ati", "mesa-vulkan-radeon"},
	{"libgl1-mesa-dri", "mesa-dri-drivers", "mesa", "mesa-dri-gallium", "mesa-dri"},
	{"xserver-xorg", "xorg-x11-server-Xorg", "xorg-server", "xorg-server", "xorg-server"},
	{"network-manager", "NetworkManager", "networkmanager", "networkmanager", "NetworkManager"},
	{"openssh-client", "openssh-clients", "openssh", "openssh-client", "openssh"},
	{"openssh-server", "openssh-server", "openssh", "openssh-server", "openssh"},
	{"python3", "python3", "python", "python3", "python3"},
	{"python3-pip", "python3-pip", "python-pip", "py3-pip", "python3-pip"},
	{"nodejs", "nodejs", "nodejs", "nodejs", "nodejs"},
	{"g++", "gcc-c++", "gcc", "g++", "gcc"},
	{"docker.io", "moby-engine", "docker", "docker", "docker"},
	{"bluez", "bluez", "bluez", "bluez", "bluez"},
	{"cups", "cups", "cups", "cups", "cups"},
	{"pipewire", "pipewire", "pipewire", "pipewire", "pipewire"},
	{"pulseaudio", "pulseaudio", "pulseaudio", "pulseaudio", "pulseaudio"},
	{"fd-find", "fd-find", "fd", "fd", "fd"},
	{"ripgrep", "ripgrep", "ripgrep", "ripgrep", "ripgrep"},
	{"vim", "vim-enhanced", "vim", "vim", "vim"},
	{"neovim", "neovim", "neovim", "neovim", "neovim"},
	{"man-db", "man-db", "man-db", "man-db", "man-db"},
	{"iproute2", "iproute", "iproute2", "iproute2", "iproute2"},
	{"dnsutils", "bind-utils", "bind", "bind-tools", "bind-utils"},
	{"netcat-openbsd", "nmap-ncat", "openbsd-netcat", "netcat-openbsd", "openbsd-netcat"},
	{"xz-utils", "xz", "xz", "xz", "xz"},
	{"libssl-dev", "openssl-devel", "openssl", "openssl-dev", "openssl-devel"},
	{"zlib1g-dev", "zlib-devel", "zlib", "zlib-dev", "zlib-devel"},
	{"pkg-config", "pkgconf-pkg-config", "pkgconf", "pkgconf", "pkgconf"},
	{"virtualbox", "VirtualBox", "virtualbox", "virtualbox-guest-additions", "virtualbox-ose"},
	{"qemu-system-x86", "qemu-system-x86", "qemu-system-x86", "qemu-system-x86_64", "qemu"},
	{"policykit-1", "polkit", "polkit", "polkit", "polkit"},
	{"grub-efi-amd64", "grub2-efi-x64", "grub", "grub-efi", "grub-x86_64-efi"},
	{"systemd-timesyncd", "chrony", "systemd", "chrony", "chrony"},
	{"wpasupplicant", "wpa_supplicant", "wpa_supplicant", "wpa_supplicant", "wpa_supplicant"},
	{"fonts-noto", "google-noto-fonts-common", "noto-fonts", "font-noto", "noto-fonts-ttf"},
}

func col(family string) int {
	switch family {
	case "deb", "termux":
		return 0
	case "rpm":
		return 1
	case "pacman":
		return 2
	case "apk":
		return 3
	case "xbps":
		return 4
	}
	return -1
}

var (
	debDev   = lazyre.New(`^lib(.+?)(\d+(\.\d+)*)?-dev$`)
	rpmDevel = lazyre.New(`^(.+)-devel$`)
	apkDev   = lazyre.New(`^(.+)-dev$`)
)

// Candidates returns names to try in the target family for a package known
// as name (in family from, "" = unknown). The first entry is always name.
func Candidates(name, from, to string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	add(name)
	tc := col(to)
	if tc >= 0 {
		for _, row := range aliases {
			for c, n := range row {
				if n == name && (from == "" || c == col(from) || col(from) < 0) {
					add(row[tc])
				}
			}
		}
	}
	// python modules
	for _, pre := range []string{"python3-", "python-", "py3-"} {
		if strings.HasPrefix(name, pre) {
			mod := strings.TrimPrefix(name, pre)
			switch to {
			case "pacman":
				add("python-" + mod)
			case "apk":
				add("py3-" + mod)
			default:
				add("python3-" + mod)
			}
		}
	}
	// perl modules
	if strings.HasPrefix(name, "lib") && strings.HasSuffix(name, "-perl") && to == "pacman" {
		add("perl-" + strings.TrimSuffix(strings.TrimPrefix(name, "lib"), "-perl"))
	}
	// development headers
	if m := debDev().FindStringSubmatch(name); m != nil {
		base := m[1]
		switch to {
		case "rpm", "xbps":
			add(base + "-devel")
			add("lib" + base + "-devel")
		case "pacman":
			add(base)
			add("lib" + base)
		case "apk":
			add(base + "-dev")
			add("lib" + base + "-dev")
		}
	}
	if m := rpmDevel().FindStringSubmatch(name); m != nil {
		switch to {
		case "deb", "termux":
			add("lib" + strings.TrimPrefix(m[1], "lib") + "-dev")
		case "pacman":
			add(m[1])
		case "apk":
			add(m[1] + "-dev")
		}
	}
	if m := apkDev().FindStringSubmatch(name); m != nil && to == "pacman" {
		add(m[1])
	}
	// kernel headers & dkms naming
	if strings.HasSuffix(name, "-dkms") && to == "deb" {
		add(strings.TrimSuffix(name, "-dkms") + "-kernel-dkms")
	}
	if strings.HasSuffix(name, "-kernel-dkms") && to != "deb" {
		add(strings.TrimSuffix(name, "-kernel-dkms") + "-dkms")
	}
	return out
}
