package hostcmd

import (
	"testing"

	"github.com/IgorCielniak/lpm/internal/blfs"
)

func TestSoftwareKey(t *testing.T) {
	key := func(u string) string { return softwareKey(&blfs.Package{ID: "x", URL: u}) }
	if a, b := key("https://x/libXxf86vm-1.1.7.tar.xz"), key("https://x/libXxf86dga-1.1.6.tar.xz"); a == b {
		t.Errorf("libXxf86vm and libXxf86dga are one software: %s", a)
	}
	if a, b := key("https://x/pcre2-10.49.tar.bz2"), key("https://x/pcre-8.45.tar.bz2"); a == b {
		t.Errorf("pcre2 and pcre are one software: %s", a)
	}
	if a, b := key("https://lfs/Python-3.14.7.tar.xz"), key("https://blfs/Python-3.14.7.tar.xz"); a != b || a != "src:python" {
		t.Errorf("LFS python and BLFS python3: %s, %s", a, b)
	}
	if got := key("https://x/LVM2.2.03.44.tgz"); got != "src:lvm2" {
		t.Errorf("LVM2: %s", got)
	}
	if got := softwareKey(&blfs.Package{ID: "kernel-cfg"}); got != "id:kernel-cfg" {
		t.Errorf("no URL: %s", got)
	}
}
