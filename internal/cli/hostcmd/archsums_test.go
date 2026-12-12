package hostcmd

import (
	"strings"
	"testing"
)

func TestParseArchSums(t *testing.T) {
	h512, h256 := strings.Repeat("ab", 64), strings.Repeat("cd", 32)
	pkgbuild := "pkgname=libx11\nsource=(x.tar.xz{,.sig})\nsha512sums=('" + h512 + "'\n            'SKIP')\nsha256sums_x86_64=(\"" + h256 + "\")\nb2sums=('" + strings.Repeat("ef", 64) + "')\n"
	got := parseArchSums(pkgbuild, "libx11-1.8.12")
	if len(got) != 2 || got[0].Algo != "SHA512" || got[0].Hex != h512 || got[1].Algo != "SHA256" || got[1].Hex != h256 || got[0].Name != "libx11-1.8.12" {
		t.Errorf("parseArchSums = %+v", got)
	}
}
