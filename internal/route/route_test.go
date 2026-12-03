package route

import (
	"testing"

	"github.com/IgorCielniak/getod/internal/pkg"
)

func TestClassify(t *testing.T) {
	native := []string{"nvidia-dkms", "linux", "linux-image-6.8.0-generic", "mesa-vulkan-drivers", "systemd",
		"grub-efi-amd64", "intel-ucode", "linux-firmware", "xserver-xorg-video-amdgpu", "firmware-iwlwifi", "pipewire"}
	foreign := []string{"jq", "neovim", "htop", "ripgrep", "firefox", "python3-requests", "gimp"}
	for _, n := range native {
		if d := Classify(n, nil, Rules{}); !d.Native {
			t.Errorf("%s should be native", n)
		}
	}
	for _, n := range foreign {
		if d := Classify(n, nil, Rules{}); d.Native {
			t.Errorf("%s should be foreign (%s)", n, d.Reason)
		}
	}
	p := &pkg.Package{Name: "foo", Files: []string{"usr/lib/modules/6.1/extra/foo.ko"}}
	if d := Classify("foo", p, Rules{}); !d.Native {
		t.Error("kernel module package should be native")
	}
	if d := Classify("nvidia-settings", nil, Rules{ForceForeign: []string{"nvidia-settings"}}); d.Native {
		t.Error("force_foreign ignored")
	}
	if d := Classify("htop", nil, Rules{ForceNative: []string{"ht*"}}); !d.Native {
		t.Error("force_native ignored")
	}
}

func TestCandidates(t *testing.T) {
	has := func(l []string, x string) bool {
		for _, y := range l {
			if y == x {
				return true
			}
		}
		return false
	}
	cases := []struct{ name, from, to, want string }{
		{"nvidia-dkms", "pacman", "deb", "nvidia-kernel-dkms"},
		{"build-essential", "deb", "pacman", "base-devel"},
		{"libssl-dev", "deb", "rpm", "openssl-devel"},
		{"libcurl4-openssl-dev", "deb", "pacman", "curl4-openssl"},
		{"zlib-devel", "rpm", "deb", "zlib1g-dev"},
		{"python3-requests", "deb", "pacman", "python-requests"},
		{"python3-requests", "deb", "apk", "py3-requests"},
		{"openssh-client", "", "rpm", "openssh-clients"},
	}
	for _, c := range cases {
		got := Candidates(c.name, c.from, c.to)
		if got[0] != c.name {
			t.Errorf("%s: first candidate must be the name itself: %v", c.name, got)
		}
		if !has(got, c.want) {
			t.Errorf("Candidates(%s,%s,%s)=%v, want %s", c.name, c.from, c.to, got, c.want)
		}
	}
}
