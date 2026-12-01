package config

import "github.com/IgorCielniak/lpm/internal/arch"

// DefaultSources returns the built-in source list for the given host.
// Sources whose distro does not build for the host arch are disabled.
func DefaultSources(a arch.Arch, termux bool) []*Source {
	ubuntuURL := "http://archive.ubuntu.com/ubuntu"
	if a != arch.X86_64 && a != arch.I686 {
		ubuntuURL = "http://ports.ubuntu.com/ubuntu-ports"
	}
	voidURL := "https://repo-default.voidlinux.org/current"
	if a == arch.AArch64 {
		voidURL += "/aarch64"
	}
	suseURL := "https://download.opensuse.org/tumbleweed/repo/oss"
	if a != arch.X86_64 && a != arch.I686 {
		suseURL = "https://download.opensuse.org/ports/{arch}/tumbleweed/repo/oss"
	}
	linux := []string{"linux"}
	srcs := []*Source{
		{Name: "alpine", Backend: "apk", Flavor: "alpine", URL: "https://dl-cdn.alpinelinux.org/alpine",
			Suite: "latest-stable", Components: []string{"main", "community"}, Priority: 40, Hosts: linux},
		{Name: "debian", Backend: "deb", Flavor: "debian", URL: "https://deb.debian.org/debian",
			Suite: "stable", Components: []string{"main"}, Priority: 60, Hosts: linux},
		{Name: "ubuntu", Backend: "deb", Flavor: "ubuntu", URL: ubuntuURL,
			Suite: "resolute", Components: []string{"main", "universe"}, Priority: 45, Hosts: linux},
		{Name: "arch", Backend: "pacman", Flavor: "arch", URL: "https://geo.mirror.pkgbuild.com/{repo}/os/{arch}",
			Mirrors:    []string{"https://mirrors.kernel.org/archlinux/{repo}/os/{arch}"},
			Components: []string{"core", "extra"}, Priority: 70, Hosts: linux},
		{Name: "archarm", Backend: "pacman", Flavor: "archarm", URL: "http://mirror.archlinuxarm.org/{arch}/{repo}",
			Components: []string{"core", "extra", "alarm"}, Priority: 70, Hosts: linux},
		{Name: "fedora", Backend: "rpm", Flavor: "fedora",
			URL:        "https://dl.fedoraproject.org/pub/fedora/linux/releases/{suite}/Everything/{arch}/os",
			Metalink:   "https://mirrors.fedoraproject.org/metalink?repo={repo}&arch={arch}",
			Components: []string{"fedora-{suite}", "updates-released-f{suite}"},
			Suite:      "45", Priority: 50, Hosts: linux},
		{Name: "opensuse", Backend: "rpm", Flavor: "opensuse", URL: suseURL, Priority: 45, Hosts: linux},
		{Name: "gentoo", Backend: "gentoo", Flavor: "gentoo", URL: "https://distfiles.gentoo.org/releases/{arch}/binpackages/23.0/{suite}",
			Suite: map[arch.Arch]string{arch.X86_64: "x86-64", arch.AArch64: "arm64"}[a], Priority: 30, Hosts: linux},
		{Name: "void", Backend: "xbps", Flavor: "void", URL: voidURL, Priority: 35, Hosts: linux},
		{Name: "termux", Backend: "deb", Flavor: "termux", URL: "https://packages-cf.termux.dev/apt/termux-main",
			Mirrors: []string{"https://packages.termux.dev/apt/termux-main"},
			Suite:   "stable", Components: []string{"main"}, Priority: 80, Hosts: []string{"android"}},
	}
	for _, s := range srcs {
		if s.Runtime == "" {
			s.Runtime = "auto"
		}
		if s.Verify == "" {
			s.Verify = "strict"
		}
		eco := arch.Ecosystem(s.Backend)
		if s.Flavor == "termux" {
			eco = arch.Termux
		}
		s.Enabled = arch.Supported(eco, a)
		switch s.Flavor {
		case "arch":
			s.Enabled = a == arch.X86_64
		case "archarm":
			s.Enabled = a == arch.AArch64 || a == arch.ARMv7
		case "fedora":
			s.Enabled = a == arch.X86_64 || a == arch.AArch64
		case "ubuntu", "opensuse", "gentoo":
			s.Enabled = false // overlaps other sources / large index: opt-in
			if s.Flavor == "opensuse" && a != arch.X86_64 && a != arch.AArch64 {
				s.Enabled = false
			}
		}
		// On Android only Termux is directly usable; glibc distros need proot.
		if termux {
			if s.Flavor == "termux" {
				s.Enabled = true
			} else if s.Enabled {
				s.Runtime = "proot"
			}
		} else if s.Flavor == "termux" {
			s.Enabled = false
		}
	}
	return srcs
}
