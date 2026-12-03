package gentoo

import (
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/version"
)

func TestSplitCPV(t *testing.T) {
	for in, want := range map[string][2]string{
		"app-misc/tmux-3.6a":             {"app-misc/tmux", "3.6a"},
		"dev-libs/libevent-2.1.12-r1":    {"dev-libs/libevent", "2.1.12-r1"},
		"sys-libs/ncurses-6.5_p20250125": {"sys-libs/ncurses", "6.5_p20250125"},
		"dev-lang/python-3.14.0_rc2":     {"dev-lang/python", "3.14.0_rc2"},
		"x11-libs/gtk+-3.24.43":          {"x11-libs/gtk+", "3.24.43"},
		"dev-util/b2-5.2.1":              {"dev-util/b2", "5.2.1"},
	} {
		n, v := SplitCPV(in)
		if n != want[0] || v != want[1] {
			t.Errorf("SplitCPV(%q)=%q,%q", in, n, v)
		}
	}
}

func TestParseAtomAndDeps(t *testing.T) {
	c, blk, ok := ParseAtom(">=sys-libs/glibc-2.43-r2")
	if !ok || blk || c.Name != "sys-libs/glibc" || c.Op != version.GE || c.Version != "2.43-r2" {
		t.Fatalf("%+v %v %v", c, blk, ok)
	}
	c, _, _ = ParseAtom("dev-libs/libevent:0/2.1-7=")
	if c.Name != "dev-libs/libevent" || c.Op != version.Any {
		t.Fatalf("slot atom: %+v", c)
	}
	c, _, _ = ParseAtom("=dev-lang/python-3.14*")
	if c.Op != version.Fuz || c.Version != "3.14" {
		t.Fatalf("glob atom: %+v", c)
	}
	c, _, _ = ParseAtom("dev-libs/openssl:0/3[-bindist(-)]")
	if c.Name != "dev-libs/openssl" {
		t.Fatalf("usedep atom: %+v", c)
	}
	deps, conf := ParseDeps("dev-libs/libevent:0/2.1-7= || ( app-misc/foo >=app-misc/bar-2 ) !app-misc/old !sys-libs/glibc[vanilla(+)] ssl? ( dev-libs/openssl ) >=sys-libs/glibc-2.43")
	var got []string
	for _, d := range deps {
		var alts []string
		for _, a := range d {
			alts = append(alts, a.String())
		}
		got = append(got, strings.Join(alts, "|"))
	}
	want := "dev-libs/libevent,app-misc/foo|app-misc/bar>=2,sys-libs/glibc>=2.43"
	if strings.Join(got, ",") != want {
		t.Fatalf("deps %s want %s", strings.Join(got, ","), want)
	}
	if len(conf) != 1 || conf[0].Name != "app-misc/old" {
		t.Fatalf("blockers %v", conf)
	}
}

const index = `ARCH: amd64
PACKAGES: 3

CPV: app-misc/tmux-3.6a
BUILD_ID: 1
PATH: app-misc/tmux/tmux-3.6a-1.gpkg.tar
RDEPEND: dev-libs/libevent:0/2.1-7= >=sys-libs/glibc-2.43-r2
SHA1: aaaa
SIZE: 501760
USE: abi_x86_64 amd64

CPV: app-misc/tmux-3.6a
BUILD_ID: 2
PATH: app-misc/tmux/tmux-3.6a-2.gpkg.tar
RDEPEND: sec-policy/selinux-screen
SHA1: bbbb
USE: amd64 selinux

CPV: dev-libs/libevent-2.1.12-r1
BUILD_ID: 1
PATH: dev-libs/libevent/libevent-2.1.12-r1-1.gpkg.tar
PROVIDES: x86_64: libevent_core-2.1.so.7
SHA1: cccc
`

func TestParsePackages(t *testing.T) {
	ps, err := ParsePackages(strings.NewReader(index))
	if err != nil || len(ps) != 2 {
		t.Fatalf("%v %d", err, len(ps))
	}
	tmux := ps[0]
	if tmux.Name != "app-misc/tmux" || tmux.Filename != "app-misc/tmux/tmux-3.6a-1.gpkg.tar" || tmux.Checksum != "sha1:aaaa" {
		t.Fatalf("selinux build must not win: %+v", tmux)
	}
	if tmux.Provides[0].Name != "tmux" {
		t.Errorf("short-name provide missing: %v", tmux.Provides)
	}
	if ps[1].Provides[1].Name != "so:libevent_core-2.1.so.7" {
		t.Errorf("soname provide: %v", ps[1].Provides)
	}
}
