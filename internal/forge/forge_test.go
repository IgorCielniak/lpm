package forge

import (
	"testing"

	"github.com/IgorCielniak/getod/internal/arch"
)

func TestParse(t *testing.T) {
	cases := map[string]Ref{
		"github:BurntSushi/ripgrep":                      {Host: "github", Owner: "BurntSushi", Repo: "ripgrep"},
		"github:junegunn/fzf@v0.56.0":                    {Host: "github", Owner: "junegunn", Repo: "fzf", Ref: "v0.56.0"},
		"gitlab:gnachman/iterm":                          {Host: "gitlab", Owner: "gnachman", Repo: "iterm"},
		"https://github.com/sharkdp/fd":                  {Host: "github", Owner: "sharkdp", Repo: "fd"},
		"https://github.com/sharkdp/fd.git":              {Host: "github", Owner: "sharkdp", Repo: "fd"},
		"https://github.com/sharkdp/fd/releases/tag/v10": {Host: "github", Owner: "sharkdp", Repo: "fd", Ref: "v10"},
		"https://codeberg.org/dnkl/foot":                 {Host: "codeberg", Owner: "dnkl", Repo: "foot"},
		"git+https://git.sr.ht/~sircmpwn/hare@v0.24":     {Host: "git", URL: "https://git.sr.ht/~sircmpwn/hare", Ref: "v0.24"},
	}
	for in, want := range cases {
		got, ok := Parse(in)
		if !ok || *got != want {
			t.Errorf("Parse(%q)=%+v,%v want %+v", in, got, ok, want)
		}
	}
	for _, bad := range []string{"jq", "arch:jq", "github:noslash", "native:foo"} {
		if _, ok := Parse(bad); ok {
			t.Errorf("Parse(%q) should fail", bad)
		}
	}
}

func names(l ...string) []Asset {
	var out []Asset
	for _, n := range l {
		out = append(out, Asset{Name: n})
	}
	return out
}

func TestPickAsset(t *testing.T) {
	rg := names("ripgrep-14.1.1-aarch64-unknown-linux-gnu.tar.gz", "ripgrep-14.1.1-x86_64-unknown-linux-musl.tar.gz",
		"ripgrep-14.1.1-x86_64-unknown-linux-musl.tar.gz.sha256", "ripgrep-14.1.1-x86_64-pc-windows-msvc.zip",
		"ripgrep-14.1.1-i686-unknown-linux-gnu.tar.gz", "ripgrep-14.1.1-armv7-unknown-linux-gnueabihf.tar.gz",
		"ripgrep_14.1.1-1_amd64.deb", "ripgrep-14.1.1-x86_64-apple-darwin.tar.gz")
	fzf := names("fzf-0.56.0-linux_amd64.tar.gz", "fzf-0.56.0-linux_arm64.tar.gz", "fzf-0.56.0-linux_armv7.tar.gz",
		"fzf-0.56.0-darwin_arm64.tar.gz", "fzf_0.56.0_checksums.txt", "fzf-0.56.0-windows_amd64.zip")
	nvim := names("nvim-linux-x86_64.tar.gz", "nvim-linux-x86_64.appimage", "nvim-linux-arm64.tar.gz", "nvim-macos-arm64.tar.gz", "nvim-win64.zip")
	gh := names("gh_2.62.0_linux_amd64.tar.gz", "gh_2.62.0_linux_amd64.deb", "gh_2.62.0_linux_386.tar.gz", "gh_2.62.0_linux_arm64.tar.gz", "gh_2.62.0_linux_armv6.tar.gz")
	lg := names("lazygit_0.44.1_Linux_x86_64.tar.gz", "lazygit_0.44.1_Linux_32-bit.tar.gz", "lazygit_0.44.1_Linux_arm64.tar.gz", "lazygit_0.44.1_Darwin_arm64.tar.gz")
	cases := []struct {
		assets []Asset
		a      arch.Arch
		want   string
	}{
		{rg, arch.X86_64, "ripgrep-14.1.1-x86_64-unknown-linux-musl.tar.gz"},
		{rg, arch.AArch64, "ripgrep-14.1.1-aarch64-unknown-linux-gnu.tar.gz"},
		{rg, arch.ARMv7, "ripgrep-14.1.1-armv7-unknown-linux-gnueabihf.tar.gz"},
		{rg, arch.I686, "ripgrep-14.1.1-i686-unknown-linux-gnu.tar.gz"},
		{fzf, arch.X86_64, "fzf-0.56.0-linux_amd64.tar.gz"},
		{fzf, arch.AArch64, "fzf-0.56.0-linux_arm64.tar.gz"},
		{nvim, arch.X86_64, "nvim-linux-x86_64.tar.gz"},
		{nvim, arch.AArch64, "nvim-linux-arm64.tar.gz"},
		{gh, arch.X86_64, "gh_2.62.0_linux_amd64.tar.gz"},
		{gh, arch.I686, "gh_2.62.0_linux_386.tar.gz"},
		{lg, arch.X86_64, "lazygit_0.44.1_Linux_x86_64.tar.gz"},
		{names("tool-darwin-amd64.zip", "tool-windows-amd64.zip"), arch.X86_64, ""},
		{names("tool.tar.gz"), arch.X86_64, ""}, // no architecture named: never guess
	}
	for _, c := range cases {
		got, why := PickAsset(c.assets, c.a, false)
		name := ""
		if got != nil {
			name = got.Name
		}
		if name != c.want {
			t.Errorf("%s: got %q want %q (%v)", c.a, name, c.want, why)
		}
	}
}
