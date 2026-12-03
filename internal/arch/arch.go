// Package arch detects the host CPU architecture and maps it to the
// naming conventions used by each packaging ecosystem.
package arch

import (
	"bufio"
	"os"
	"runtime"
	"strings"
)

// Arch is getod's canonical architecture name.
type Arch string

const (
	X86_64  Arch = "x86_64"
	AArch64 Arch = "aarch64"
	ARMv7   Arch = "armv7"
	ARMv6   Arch = "armv6"
	I686    Arch = "i686"
	RISCV64 Arch = "riscv64"
	Unknown Arch = "unknown"
)

// Ecosystem identifies a family of package naming conventions.
type Ecosystem string

const (
	Deb    Ecosystem = "deb"
	Pacman Ecosystem = "pacman"
	RPM    Ecosystem = "rpm"
	APK    Ecosystem = "apk"
	XBPS   Ecosystem = "xbps"
	Termux Ecosystem = "termux"
	Gentoo Ecosystem = "gentoo"
)

var table = map[Ecosystem]map[Arch]string{
	Deb:    {X86_64: "amd64", AArch64: "arm64", ARMv7: "armhf", ARMv6: "armel", I686: "i386", RISCV64: "riscv64"},
	Pacman: {X86_64: "x86_64", AArch64: "aarch64", ARMv7: "armv7h", ARMv6: "armv6h", I686: "i686", RISCV64: "riscv64"},
	RPM:    {X86_64: "x86_64", AArch64: "aarch64", ARMv7: "armv7hl", I686: "i686", RISCV64: "riscv64"},
	APK:    {X86_64: "x86_64", AArch64: "aarch64", ARMv7: "armv7", ARMv6: "armhf", I686: "x86", RISCV64: "riscv64"},
	XBPS:   {X86_64: "x86_64", AArch64: "aarch64", ARMv7: "armv7l", ARMv6: "armv6l", I686: "i686"},
	Termux: {X86_64: "x86_64", AArch64: "aarch64", ARMv7: "arm", ARMv6: "arm", I686: "i686"},
	Gentoo: {X86_64: "amd64", AArch64: "arm64"},
}

// For returns the ecosystem-specific name of a, or "" if unsupported.
func For(eco Ecosystem, a Arch) string { return table[eco][a] }

// Supported reports whether the ecosystem has packages for a.
func Supported(eco Ecosystem, a Arch) bool { return For(eco, a) != "" }

// Parse converts any known ecosystem or kernel spelling into an Arch.
func Parse(s string) Arch {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "x86_64", "amd64", "x64":
		return X86_64
	case "aarch64", "arm64", "armv8", "armv8l":
		return AArch64
	case "armv7", "armv7l", "armv7h", "armv7hl", "armhf", "arm":
		return ARMv7
	case "armv6", "armv6l", "armv6h", "armel":
		return ARMv6
	case "i386", "i486", "i586", "i686", "x86", "386":
		return I686
	case "riscv64":
		return RISCV64
	}
	return Unknown
}

// Host returns the architecture of the running machine. GETOD_ARCH overrides it.
func Host() Arch {
	if v := os.Getenv("GETOD_ARCH"); v != "" {
		return Parse(v)
	}
	switch runtime.GOARCH {
	case "amd64":
		return X86_64
	case "arm64":
		return AArch64
	case "386":
		return I686
	case "riscv64":
		return RISCV64
	case "arm":
		if armVersion() >= 7 {
			return ARMv7
		}
		return ARMv6
	}
	return Unknown
}

// armVersion inspects /proc/cpuinfo for the CPU architecture version.
func armVersion() int {
	f, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return 7
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "CPU architecture") {
			v := strings.TrimSpace(line[strings.IndexByte(line, ':')+1:])
			if strings.HasPrefix(v, "6") {
				return 6
			}
			return 7
		}
	}
	return 7
}
