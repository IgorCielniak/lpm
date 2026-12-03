package xbps

import (
	"testing"

	"github.com/IgorCielniak/getod/internal/version"
)

const plist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple Computer//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>jq</key>
	<dict>
		<key>architecture</key><string>x86_64</string>
		<key>filename-sha256</key><string>abc</string>
		<key>filename-size</key><integer>224347</integer>
		<key>pkgver</key><string>jq-1.8.2_1</string>
		<key>run_depends</key>
		<array><string>glibc>=2.39_1</string><string>oniguruma-6.9.10_1</string></array>
		<key>shlib-requires</key><array><string>libonig.so.5</string></array>
		<key>short_desc</key><string>JSON &amp; stuff</string>
		<key>preserve</key><true/>
	</dict>
</dict>
</plist>`

func TestParseIndex(t *testing.T) {
	ps, err := ParseIndex([]byte(plist))
	if err != nil {
		t.Fatal(err)
	}
	p := ps[0]
	if p.Name != "jq" || p.Version != "1.8.2_1" || p.Filename != "jq-1.8.2_1.x86_64.xbps" || p.Description != "JSON & stuff" {
		t.Fatalf("%+v", p)
	}
	if len(p.Depends) != 3 || p.Depends[1][0].Op != version.EQ || p.Depends[1][0].Name != "oniguruma" || p.Depends[2][0].Name != "so:libonig.so.5" {
		t.Errorf("depends %v", p.Depends)
	}
}

func TestSplitPkgver(t *testing.T) {
	for in, want := range map[string][2]string{
		"jq-1.8.2_1": {"jq", "1.8.2_1"}, "font-misc-misc-1.1.2_6": {"font-misc-misc", "1.1.2_6"}, "noversion": {"noversion", ""},
	} {
		n, v := SplitPkgver(in)
		if n != want[0] || v != want[1] {
			t.Errorf("SplitPkgver(%q)=%q,%q", in, n, v)
		}
	}
}
