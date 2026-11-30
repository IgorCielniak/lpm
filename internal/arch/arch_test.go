package arch

import "testing"

func TestMapping(t *testing.T) {
	cases := []struct {
		eco  Ecosystem
		a    Arch
		want string
	}{
		{Deb, X86_64, "amd64"}, {Deb, AArch64, "arm64"}, {Deb, ARMv7, "armhf"},
		{Pacman, ARMv7, "armv7h"}, {RPM, AArch64, "aarch64"}, {APK, I686, "x86"},
		{XBPS, ARMv7, "armv7l"}, {Termux, ARMv7, "arm"}, {RPM, ARMv6, ""},
	}
	for _, c := range cases {
		if got := For(c.eco, c.a); got != c.want {
			t.Errorf("For(%s,%s)=%q want %q", c.eco, c.a, got, c.want)
		}
	}
}

func TestParseRoundTrip(t *testing.T) {
	for eco, m := range table {
		for a, name := range m {
			if p := Parse(name); p != a && !(a == ARMv6 && eco == Termux) && !(a == ARMv6 && eco == APK) {
				t.Errorf("%s: Parse(%q)=%s want %s", eco, name, p, a)
			}
		}
	}
}
